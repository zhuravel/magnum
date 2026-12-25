package engine

// What the user sees of the daemon besides the registry: toasts (urgent ones
// in their own goroutines, informational ones batched) and the tab-bar file
// herdr shows.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	// newRepoWindow: a new repository is announced at most once a day.
	newRepoWindow = 24 * time.Hour
	// toastDrain bounds how long shutdown waits for urgent toasts still
	// retrying through herdr's rate limit before it cancels them, and
	// toastCancelWait how long it then waits for them to return.
	toastDrain      = 10 * time.Second
	toastCancelWait = 2 * time.Second
	// tabBarStaleTicks is how many poll intervals the tab-bar file may age
	// before the herdr tab-bar command shows "magnum down" instead of it.
	tabBarStaleTicks = 3
)

// urgent shows an alert that must reach the user (notify.ToastUrgent: retried
// through herdr's rate limit, osascript after) in its own goroutine, so a
// retrying toast never holds up the tick or a round. The goroutines run on
// the engine's toast context, which shutdown cancels after a bounded wait
// (toastDrain). Dry runs and a missing notifier only log.
func (e *Engine) urgent(key, title, body string, window time.Duration) {
	e.toastAside(key, title, body, func(ctx context.Context) error {
		_, err := e.d.Notifier.ToastUrgent(ctx, key, title, body, window)
		return err
	})
}

// mustAct is urgent for an alert only you can end (needyou.AlertLogin and
// the others) about subject ("pause:claude", "example/shop#7"): its phone
// message says words, fixed words, in place of body, which can hold an
// error's or a screen's line, and is checked, tried again and recorded. The
// nudge job sends it instead while it is at work (notify.ToastMustAct).
func (e *Engine) mustAct(alert, subject, key, title, body, words string, window time.Duration) {
	e.toastAside(key, title, body, func(ctx context.Context) error {
		_, err := e.d.Notifier.ToastMustAct(ctx, key, title, body, words, window, e.notePhone(ctx, alert, subject))
		return err
	})
}

// notePhone records each try of an alert's message to the phone.
func (e *Engine) notePhone(ctx context.Context, alert, subject string) func(int, notify.PhoneResult, bool) {
	return func(try int, r notify.PhoneResult, gaveUp bool) {
		t := store.PhoneTry{Alert: alert, Key: subject, Try: try, Result: string(r)}
		if err := e.st.RecordPhoneTries(ctx, []store.PhoneTry{t}, gaveUp); err != nil {
			e.warnUnlessStopped(ctx, err, "a phone alert is not recorded", "alert", alert)
		}
		if r != notify.PhoneAccepted {
			e.log.Warn("a phone alert failed", "alert", alert, "key", subject, "try", try, "result", string(r))
		}
	}
}

// repeatLogin sends a login pause of tool, since since, to the phone again
// on the nudges' schedule and up to their limit (nudge.Settings.PushDue),
// quiet hours included, for as long as it stands, while no nudge job does.
// The schedule is in the registry, so a restart goes on with it, and
// clearToolPause ends it.
func (e *Engine) repeatLogin(ctx context.Context, tool string) {
	n := e.d.Notifier
	if e.d.DryRun || n == nil || !n.HasPhone() || n.NudgeSends(time.Now()) {
		return
	}
	now, entry := e.now(), nudge.PushEntry{}
	if v, ok := e.getKV(ctx, kvPhoneRepeat(tool)); !ok || json.Unmarshal([]byte(v), &entry) != nil {
		entry = nudge.PushEntry{First: now, Last: now, Times: 1, Got: 1} // the pause's own toast was its first
	} else if e.cfg.Nudge.Settings().PushDue(entry, now, time.Time{}) {
		entry, _ = entry.Sent(now, true)
		reasons, _ := e.st.KVSince(ctx, store.KVToolPausedReason(tool))
		words := needyou.PauseWords(tool, needyou.CauseLogin, reasons[store.KVToolPausedReason(tool)].At, now)
		e.toastAside("phone:"+tool, "magnum needs you", words, func(ctx context.Context) error {
			n.AlertTries(ctx, "magnum needs you", words, e.notePhone(ctx, needyou.AlertLogin, needyou.PauseKey(tool)))
			return nil
		})
	} else {
		return
	}
	if b, err := json.Marshal(entry); err == nil {
		e.setKV(ctx, kvPhoneRepeat(tool), string(b))
	}
}

// kvPhoneRepeat holds the schedule of tool's login pause on the phone
// (repeatLogin: a nudge.PushEntry), absent while tool is not paused.
func kvPhoneRepeat(tool string) string { return "phone.repeat." + tool }

// toastAside runs send, the toast key, on a goroutine of its own (urgent).
func (e *Engine) toastAside(key, title, body string, send func(ctx context.Context) error) {
	if e.d.DryRun || e.d.Notifier == nil {
		e.log.Info("toast", "title", title, "body", body)
		return
	}
	e.toastMu.Lock()
	if e.toastsClosed {
		e.toastMu.Unlock()
		e.log.Warn("toast after shutdown began; not shown", "key", key, "title", title)
		return
	}
	e.toastWG.Add(1)
	e.toastMu.Unlock()
	go func() {
		defer e.toastWG.Done()
		e.safely(e.toastCtx, "urgent toast "+key, "", func() {
			if err := send(e.toastCtx); err != nil {
				e.warnUnlessStopped(e.toastCtx, err, "urgent toast failed", "key", key)
			}
		}, nil)
	}()
}

// info queues an informational toast (a posted review, a new repository) on
// the batcher, which coalesces a burst into one summary per minute. Without
// a batcher (dry run, no notifier) it only logs.
func (e *Engine) info(it notify.Item) {
	if e.batch == nil {
		e.log.Info("toast", "title", it.Title, "body", it.Body)
		return
	}
	e.batch.Add(it)
}

// stopToasts waits up to toastDrain for urgent toasts in flight, then
// cancels them (their dedupe keys are released) and waits briefly for them
// to return. Toasts asked for afterwards are only logged.
func (e *Engine) stopToasts() {
	e.toastMu.Lock()
	e.toastsClosed = true
	e.toastMu.Unlock()
	done := make(chan struct{})
	go func() { e.toastWG.Wait(); close(done) }()
	wait := e.toastWait
	if wait <= 0 {
		wait = toastDrain
	}
	select {
	case <-done:
	case <-time.After(wait):
		e.log.Warn("urgent toasts still retrying; cancelling them", "after", wait)
		e.toastStop()
		select {
		case <-done:
		case <-time.After(toastCancelWait):
		}
	}
	e.toastStop()
}

// surface flushes coalesced toasts and rewrites the tab-bar line.
func (e *Engine) surface(ctx context.Context) {
	if e.d.DryRun {
		return
	}
	if e.batch != nil {
		if _, err := e.batch.FlushDue(ctx); err != nil {
			e.warnUnlessStopped(ctx, err, "flush toasts")
		}
	}
	e.lastTabBar = e.tabBar(ctx)
	e.writeTabBar()
}

// heartbeat rewrites the tab-bar file with the last line and a fresh
// timestamp at the start of a tick, so a slow poll does not read as a dead
// daemon.
func (e *Engine) heartbeat() {
	if e.d.DryRun || e.lastTabBar == "" {
		return
	}
	e.writeTabBar()
}

// writeTabBar writes the tab-bar file (WriteTabBarFile) with the last line
// tabBar built.
func (e *Engine) writeTabBar() {
	if !e.d.Layout.Valid() {
		return
	}
	interval := e.cfg.Daemon.PollInterval.Duration // Config.Validate keeps it positive
	if err := WriteTabBarFile(e.d.Layout.TabBar(), e.now(), tabBarStaleTicks*interval, e.lastTabBar); err != nil {
		e.log.Warn("tab bar", "err", err)
	}
}

// WriteTabBarFile replaces the tab-bar file with two lines: when it was
// written and how long it stays fresh (unix seconds and seconds,
// "1791710538 90"), then text flattened to one plain line (secrets
// redacted). herdr renders only the last line a tab-bar command prints, so
// `cat` of the file still shows the status; the command magnum suggests
// (TabBarCommand in the cli) prints "magnum down" once the first line is
// older than its own max age. The write is fsx.ReplaceFile, with no disk
// sync: the file is written at the start and the end of every tick, a reader
// sees the old file or the new, and a file a crash loses (missing, empty or
// without a timestamp) reads as "magnum down" as well.
func WriteTabBarFile(path string, at time.Time, maxAge time.Duration, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("tab bar: %w", err)
	}
	line := strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, execx.Redact(text)))
	data := fmt.Sprintf("%d %d\n%s\n", at.Unix(), int64(maxAge/time.Second), line)
	if err := fsx.ReplaceFile(path, []byte(data), 0o644); err != nil {
		return fmt.Errorf("tab bar: %w", err)
	}
	return nil
}

// tabBar is the short status line herdr shows in its tab bar.
func (e *Engine) tabBar(ctx context.Context) string {
	parts := []string{"magnum"}
	if v, _ := e.getKV(ctx, KVDaemonDraining); v != "" || e.rebootDraining(ctx) {
		parts = append(parts, "draining")
	}
	if n := e.reviewRounds(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d reviewing", n))
	}
	if prs, err := e.st.ListPRs(ctx, store.PRFilter{States: []string{store.PRNeedsAttention}}); err == nil && len(prs) > 0 {
		parts = append(parts, fmt.Sprintf("%d attention", len(prs)))
	}
	if v, _ := e.getKV(ctx, store.KVDaemonPaused); v == "1" {
		parts = append(parts, e.pauseTabBar(ctx)...) // "paused 19h · 6 requests held"
	}
	if _, ok := e.infraPause(ctx); ok {
		parts = append(parts, "infra paused")
	}
	now := e.now()
	for _, tool := range e.kinds() {
		if p, ok := e.toolPause(ctx, tool); ok && now.Before(p.Until) {
			parts = append(parts, tool+" paused")
		}
	}
	if len(parts) == 1 {
		parts = append(parts, "idle")
	}
	if g := e.codexGauge(); g != "" {
		parts = append(parts, g)
	}
	return strings.Join(parts, " · ")
}
