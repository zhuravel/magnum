// Package notify is magnum's user-facing status surface: toasts and herdr
// sidebar tokens. The tab-bar file is the engine's (engine.WriteTabBarFile).
//
//   - Toast shows a deduplicated message through herdr's notification.show and
//     falls back to `osascript display notification` when herdr cannot show it
//     (socket unreachable, timeout, or no terminal client attached). A herdr
//     session whose socket file does not exist is no session: the toast goes
//     to osascript at once, said once at Info, never warned (noSocket).
//   - ToastUrgent is Toast for alerts that must not be lost (identity leak,
//     login required, usage paused, needs attention): it retries through
//     herdr's rate limit with backoff and falls back to osascript after, a
//     banner with a sound. With UrgentPush set it also runs that program
//     (`<prog> notify ...`, a phone push), beside the banner.
//   - Off macOS there is no osascript: a toast herdr cannot show is not
//     shown, and an urgent one reaches you by its push alone. With no herdr
//     session either (a server) that is a normal setup, no failure: said once
//     at Info, and the toast counts as done, unless its push failed.
//   - Batcher coalesces informational toasts (reviews posted, new
//     repositories) into one summary per minute; an urgent one (the
//     factory's alerts) flushes through ToastUrgent, unless it sends news
//     alone (Item.News), which goes through Toast.
//   - Sidebar publishes display-only tokens for a workspace under the source
//     "magnum" with a 24 h TTL, so stale tokens disappear on their own.
//
// Everything is best effort and never decides pipeline behavior: callers log
// the returned errors and carry on. All subprocesses go through execx.Runner;
// toast text and token values are passed through execx.Redact first.
package notify

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// SidebarSource is the metadata source id magnum reports under.
	SidebarSource = "magnum"
	// SidebarTTL is how long herdr keeps reported tokens without a refresh.
	SidebarTTL = 24 * time.Hour
	// MaxTitleRunes and MaxBodyRunes bound toast text (clipped with an
	// ellipsis) so a runaway error message cannot flood the screen.
	MaxTitleRunes = 80
	MaxBodyRunes  = 400

	defaultTitle     = "Magnum"
	osascriptTimeout = 10 * time.Second
	releaseTimeout   = 5 * time.Second
	osascriptPath    = "/usr/bin/osascript"   // absolute: never resolved through $PATH
	reasonNoClient   = "no_foreground_client" // herdr.NotificationResult.Reason
	reasonRateLimit  = "rate_limited"
	reasonBusy       = "busy"
	reasonDisabled   = "disabled"
	// urgentSound is the built-in macOS sound an urgent toast's osascript
	// banner plays (/System/Library/Sounds), so it is heard; a plain one is
	// silent.
	urgentSound = "Glass"
	// pushTimeout bounds an urgent toast's push (UrgentPush), pushSource is
	// the source it names.
	pushTimeout = 45 * time.Second
	pushSource  = "magnum"
)

// Urgent toast retries: herdr's rate_limited (or busy) answer is retried after
// UrgentRetryFirst, doubling each time, until UrgentRetryBudget of waiting is
// spent; then the toast goes to osascript.
const (
	UrgentRetryFirst  = time.Second
	UrgentRetryBudget = 60 * time.Second
)

// HerdrClient is the part of *herdr.Client this package uses.
type HerdrClient interface {
	NotificationShow(ctx context.Context, title, body string) (herdr.NotificationResult, error)
	WorkspaceReportMetadata(ctx context.Context, workspaceID, source string, tokens map[string]string, ttl time.Duration) error
}

// DedupeStore is the part of *store.Store this package uses. ShouldSend
// reserves key for the window; ForgetSend releases a reservation whose toast
// was never delivered.
type DedupeStore interface {
	ShouldSend(ctx context.Context, key string, window time.Duration) (bool, error)
	ForgetSend(ctx context.Context, key string) error
}

// errNoSurface is a delivery's answer where nothing can show a banner: no
// osascript, and no herdr session or no client that watches it. No caller of Toast sees it (settle).
var errNoSurface = errors.New("notify: nothing here shows a banner")

// errNoPush is a push that did not run, since the toast has none.
var errNoPush = errors.New("notify: no push")

// noSocketMu guards every Notifier's noSocket. A lock in the struct would
// make a copy of a Notifier copy a lock, and the factory's alerts toast
// through a copy of its notifier.
var noSocketMu sync.Mutex

// Notifier delivers toasts and status tokens. Its methods are safe for
// concurrent use as long as the injected clients are.
type Notifier struct {
	// Herdr shows toasts and reports sidebar tokens. Nil means herdr is not
	// available (Toast goes straight to osascript, Sidebar fails). A session
	// whose socket file does not exist is none either: a toast finds that
	// out from its own call and goes to osascript at once (noSocket).
	Herdr HerdrClient
	// Store dedupes toasts by key. Nil disables deduplication.
	Store DedupeStore
	// Runner runs the osascript fallback (and the urgent push). Nil disables
	// the fallback, and so does a system other than macOS, which has no
	// osascript (osascriptFallback).
	Runner execx.Runner
	// Enabled is the [herdr] notify switch. When false Toast (and every
	// Batcher flush) is a silent no-op. Sidebar is a display surface, not a
	// notification, and ignores it.
	Enabled bool
	// Log, when set, receives one redacted line per fallback or suppression.
	Log execx.Logger
	// Sleep waits between urgent retries; nil means a timer that stops early
	// when ctx is done (returning ctx.Err()). Tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
	// UrgentBudget is how much of herdr's rate limit an urgent toast waits
	// out before osascript; zero means UrgentRetryBudget. A caller that bounds
	// a toast's time keeps it below the bound, so osascript runs within it.
	UrgentBudget time.Duration
	// UrgentPush is [herdr] urgent_push: a program's name (found on PATH)
	// or absolute path that every urgent toast the dedupe lets through also
	// runs, beside its banner and never in its place, as `<prog> notify
	// --source magnum --title <title> -- <message>` (a phone push through
	// a notify CLI). "" runs none. Best effort: its failure is logged, never
	// the toast's error (push).
	UrgentPush string
	// NudgeState is the path of nudge.json, where the nudge job says that
	// it sends what only you can end to the phone (NudgeSends); "" for none.
	NudgeState string

	// noSocket: the last toast found no socket file of Herdr's session
	// (sessionGone). Guarded by noSocketMu.
	noSocket bool
	// noBanner: said once that nothing here shows a banner (settle). Guarded
	// by noSocketMu.
	noBanner bool
}

// priority selects how hard a toast tries to reach the user.
type priority int

const (
	normal priority = iota // one herdr attempt; herdr declining is final
	urgent                 // retried through rate limits, osascript after
)

// Toast shows title/body to the user and reports whether a toast was actually
// delivered.
//
// With a non-empty key, a positive window and a Store, Toast first asks
// Store.ShouldSend(key, window): a repeat inside the window is counted and
// dropped (false, nil). Otherwise it calls herdr's notification.show. If herdr
// is unreachable or times out, or has no terminal client attached
// ("no_foreground_client"), it falls back to osascript; a session whose
// socket file does not exist is none, and its toast goes to osascript as with
// no herdr (said once at Info, not warned). If herdr itself chose
// not to show the toast (disabled, rate_limited, busy) that is respected:
// (false, nil). Any other herdr error is returned and nothing falls back.
//
// ShouldSend records the send before delivery, so it works as a reservation:
// when delivery fails with an error (every surface failed), Toast releases it
// with Store.ForgetSend and a retry of the same key inside the window is
// delivered. A herdr decision not to show the toast is not an error and keeps
// the reservation, so the window stays consumed.
func (n *Notifier) Toast(ctx context.Context, key, title, body string, window time.Duration) (bool, error) {
	return n.toast(ctx, normal, key, title, body, window, nil)
}

// ToastUrgent is Toast for alerts that must reach the user: an identity leak,
// a login that needs the user, a paused agent kind, a PR that needs attention.
// Dedupe works as in Toast (the key is reserved once for all attempts,
// released when nothing was delivered, consumed when something was). Delivery
// differs: when herdr answers rate_limited or busy, the toast is retried after
// 1s, 2s, 4s… until UrgentRetryBudget (or the notifier's UrgentBudget) of
// waiting is spent and then shown with osascript; when herdr is unreachable,
// has no client, has no socket or fails the request, osascript is used at
// once. Only herdr's "disabled" (the user turned toasts off in herdr) is
// respected as final. An osascript banner of an urgent toast plays a sound.
//
// With UrgentPush set, a toast the dedupe lets through also runs that
// program, on a goroutine of its own beside the delivery (push): neither
// waits for the other, and ToastUrgent returns once both ended. Whatever
// the push does, the result is the banner's, except where nothing can show a
// banner (settle): there a push that failed is the toast's failure.
//
// ToastUrgent can block for up to that budget plus the osascript timeout
// (or the push's 45 s, if longer); a caller on a latency-sensitive loop runs
// it in a goroutine, or bounds it with a budget below its own deadline. The
// push runs on ctx, so a caller's deadline bounds it too: the factory's
// alert flush, on its 15 s context, cuts the push at 15 s, not 45 s. A
// cancelled ctx stops the waiting and the push, releases the key and
// returns ctx's error.
func (n *Notifier) ToastUrgent(ctx context.Context, key, title, body string, window time.Duration) (bool, error) {
	return n.toast(ctx, urgent, key, title, body, window, func() error {
		if n.UrgentPush == "" || n.Runner == nil {
			return errNoPush
		}
		return n.push(ctx, cmp.Or(cleanText(title, false, MaxTitleRunes), defaultTitle), cleanText(body, true, MaxBodyRunes))
	})
}

// toast is Toast, ToastUrgent and ToastMustAct: push sends an urgent one to
// the phone, beside the banner.
func (n *Notifier) toast(ctx context.Context, p priority, key, title, body string, window time.Duration, push func() error) (bool, error) {
	if !n.Enabled {
		return false, nil
	}
	title = cleanText(title, false, MaxTitleRunes)
	if title == "" {
		title = defaultTitle
	}
	body = cleanText(body, true, MaxBodyRunes)

	reserved := false
	if key != "" && window > 0 && n.Store != nil {
		ok, err := n.Store.ShouldSend(ctx, key, window)
		if err != nil {
			return false, fmt.Errorf("toast %q: %w", key, err)
		}
		if !ok {
			n.logf("notify: toast %q suppressed (sent within %s)", key, window)
			return false, nil
		}
		reserved = true
	}
	deliver, pushed := n.deliver, func() error { return errNoPush }
	if p == urgent {
		deliver, pushed = n.deliverUrgent, startPush(push)
	}
	sent, err := deliver(ctx, title, body)
	perr, unheard := pushed(), false
	if errors.Is(err, errNoSurface) {
		unheard = errors.Is(perr, errNoPush) // no banner and no push: the next one with this key may show
		n.settle()
		if err = nil; !unheard {
			err = perr
		}
	}
	if (err != nil || unheard) && reserved {
		n.release(ctx, key)
	}
	return sent, err
}

// settle notes a toast that nothing here can show as a banner, which is no
// failure (its push is then the only way it could reach you). It says once
// that no banner shows; sessionGone says it for a session with no socket.
func (n *Notifier) settle() {
	noSocketMu.Lock()
	first := !n.noSocket && !n.noBanner
	n.noBanner = n.noBanner || first
	noSocketMu.Unlock()
	if first {
		n.logf("notify: no banner shows here (no herdr that a client watches, and no osascript): an urgent toast goes to [herdr] urgent_push alone, any other to nobody")
	}
}

// release gives back the dedupe reservation of a toast that was not delivered.
// It runs on a context detached from ctx (which may be the very reason the
// delivery failed) and only logs a failure: the delivery error is what the
// caller needs.
func (n *Notifier) release(ctx context.Context, key string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	if err := n.Store.ForgetSend(ctx, key); err != nil {
		n.logAt(slog.LevelWarn, "notify: toast %q: releasing the dedupe key after a failed delivery: %v", key, err)
	}
}

func (n *Notifier) deliver(ctx context.Context, title, body string) (bool, error) {
	var herdrErr error
	reason := ""
	session := n.Herdr != nil
	if session {
		res, err := n.Herdr.NotificationShow(ctx, title, body)
		switch {
		case n.sessionGone(err):
			session = false // no socket, no session: osascript, as with no herdr
		case err == nil && res.Shown:
			return true, nil
		case err == nil && res.Reason == reasonNoClient:
			reason = "herdr has no foreground client"
		case err == nil:
			n.logf("notify: herdr did not show %q: %s", title, res.Reason)
			return false, nil
		case errors.Is(err, herdr.ErrUnavailable) || herdr.IsTimeout(err):
			herdrErr = err
			reason = "herdr unavailable: " + err.Error()
		default:
			return false, fmt.Errorf("herdr notification: %w", err)
		}
	}
	if !n.osascriptFallback() {
		switch {
		case herdrErr != nil:
			return false, fmt.Errorf("toast not delivered, no osascript fallback: %w", herdrErr)
		default: // no session, or nobody watches it
			return false, errNoSurface
		}
	}
	if reason != "" {
		level := slog.LevelInfo // herdr is up with no client watching: osascript is the way
		if herdrErr != nil {
			level = execx.FailLevel(ctx, herdrErr)
		}
		n.logAt(level, "notify: %s; falling back to osascript", reason)
	}
	if err := n.osascript(ctx, normal, title, body); err != nil {
		if herdrErr != nil {
			return false, fmt.Errorf("toast not delivered: herdr: %w; osascript: %w", herdrErr, err)
		}
		return false, fmt.Errorf("toast not delivered: osascript: %w", err)
	}
	return true, nil
}

// deliverUrgent shows an urgent toast: herdr first, retried through its rate
// limit, osascript (a banner with a sound) when herdr cannot or will not show
// it in time, or has no socket. It never returns (false, nil) except for
// herdr's "disabled".
func (n *Notifier) deliverUrgent(ctx context.Context, title, body string) (bool, error) {
	var herdrErr error
	if n.Herdr != nil {
		budget := cmp.Or(n.UrgentBudget, UrgentRetryBudget)
		wait, waited := UrgentRetryFirst, time.Duration(0)
		for {
			res, err := n.Herdr.NotificationShow(ctx, title, body)
			if n.sessionGone(err) {
				break // no socket, no session: osascript at once, as with no herdr
			}
			if err == nil && res.Shown {
				return true, nil
			}
			if err == nil && res.Reason == reasonDisabled {
				n.logf("notify: herdr did not show urgent %q: toasts are disabled in herdr", title)
				return false, nil
			}
			if err == nil && (res.Reason == reasonRateLimit || res.Reason == reasonBusy) && waited < budget {
				d := min(wait, budget-waited)
				n.logf("notify: herdr answered %s for urgent %q; retrying in %s", res.Reason, title, d)
				if err := n.sleep(ctx, d); err != nil {
					return false, fmt.Errorf("urgent toast not delivered: %w", err)
				}
				waited += d
				wait *= 2
				continue
			}
			switch {
			case err == nil && res.Reason == reasonNoClient && !n.osascriptFallback():
				return false, errNoSurface // nobody watches herdr
			case err != nil:
				herdrErr = fmt.Errorf("herdr notification: %w", err)
			case res.Reason == reasonRateLimit || res.Reason == reasonBusy:
				herdrErr = fmt.Errorf("herdr answered %s for %s", res.Reason, budget)
			default:
				herdrErr = fmt.Errorf("herdr did not show it: %s", res.Reason)
			}
			break
		}
	}
	if !n.osascriptFallback() {
		if herdrErr == nil {
			return false, errNoSurface
		}
		return false, fmt.Errorf("urgent toast not delivered, no osascript fallback: %w", herdrErr)
	}
	if herdrErr != nil {
		n.logErr(ctx, herdrErr, "notify: urgent %q: %v; falling back to osascript", title, herdrErr)
	}
	if err := n.osascript(ctx, urgent, title, body); err != nil {
		if herdrErr != nil {
			return false, fmt.Errorf("urgent toast not delivered: %w; osascript: %w", herdrErr, err)
		}
		return false, fmt.Errorf("urgent toast not delivered: osascript: %w", err)
	}
	return true, nil
}

func (n *Notifier) sleep(ctx context.Context, d time.Duration) error {
	if n.Sleep != nil {
		return n.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// noSocket reports whether err says that the socket file of the herdr
// session the toast was sent to does not exist: no server made one there (as
// with your old herdr session once magnum's panes run on herdr-core), so
// there is no session to show it in. A socket file that is there but does
// not answer (a stale one, a stalled server; herdr.NoServer's ECONNREFUSED
// too) is not this: that stays herdr's failure, which the fallback warns of.
func noSocket(err error) bool {
	return errors.Is(err, herdr.ErrUnavailable) && errors.Is(err, syscall.ENOENT)
}

// sessionGone reports whether err, the answer of a toast's
// NotificationShow, says that Herdr's session has no socket (noSocket), and
// keeps that in noSocket: the first toast of an absence says so at Info, the
// next ones at Debug, and any answer of the session ends the absence. So a
// session that is none costs one line, never a WARN per toast.
func (n *Notifier) sessionGone(err error) bool {
	gone := noSocket(err)
	noSocketMu.Lock()
	first := gone && !n.noSocket
	n.noSocket = gone
	noSocketMu.Unlock()
	switch {
	case first:
		how := "they show with osascript until it has one"
		if !n.osascriptFallback() {
			how = "no banner shows until it has one"
		}
		n.logf("notify: the herdr session of the toasts has no socket (%v): %s", err, how)
	case gone:
		n.logAt(slog.LevelDebug, "notify: the herdr session of the toasts still has no socket")
	}
	return gone
}

// startPush runs an urgent toast's push on a goroutine of its own, beside
// the delivery: the banner never waits for the push, nor the push for
// herdr's retries. The func it returns waits for the push to end and returns
// its error.
func startPush(push func() error) (wait func() error) {
	done := make(chan error, 1)
	go func() { done <- push() }()
	return func() error { return <-done }
}

// push sends an urgent toast through UrgentPush's program (runPush). A
// program that is not there or fails is logged; what its error does to the
// toast is toast's to say.
func (n *Notifier) push(ctx context.Context, title, body string) error {
	err := n.runPush(ctx, title, body)
	if err != nil {
		n.logErr(ctx, err, "notify: urgent %q: %v", title, err)
	}
	return err
}

// runPush runs UrgentPush's program (a phone push): it is found on PATH
// unless the key is a path, and runs by its absolute path, never through a
// shell, as `<prog> notify --source magnum --title <title> -- <message>`
// (phoneArgs), the message the body (the title when there is none), both
// already cleaned (cleanText). A dry run prints it (Mutates).
func (n *Notifier) runPush(ctx context.Context, title, body string) error {
	prog, err := exec.LookPath(n.UrgentPush)
	if err != nil {
		return fmt.Errorf("no push: [herdr] urgent_push: %w", err)
	}
	if _, err = n.Runner.Run(ctx, phoneCmd(prog, false, title, body)); err != nil {
		return fmt.Errorf("the push through %s failed: %w", prog, err)
	}
	return nil
}

// osascriptFallback says whether a toast herdr cannot show goes to
// osascript: with a Runner, on macOS alone (execx.OnMac). Elsewhere such a
// toast is not shown, and an urgent one reaches you by its push alone.
func (n *Notifier) osascriptFallback() bool { return n.Runner != nil && execx.OnMac() }

// osascript shows a macOS notification, with a sound for an urgent toast.
// Title and body are placed in AppleScript string literals with backslash,
// quote and newline escaped, so their content can never become script code.
func (n *Notifier) osascript(ctx context.Context, p priority, title, body string) error {
	script := "display notification " + appleScriptString(body) + " with title " + appleScriptString(title)
	if p == urgent {
		script += " sound name " + appleScriptString(urgentSound)
	}
	_, err := n.Runner.Run(ctx, execx.Cmd{
		Name:    osascriptPath,
		Args:    []string{"-e", script},
		Mutates: true, // user-visible side effect: --dry-run prints it instead
		Timeout: osascriptTimeout,
		Label:   "osascript toast",
	})
	return err
}

// appleScriptString renders s (already cleaned: no control characters except
// newline) as a double-quoted AppleScript string literal.
func appleScriptString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Sidebar publishes tokens for the herdr workspace under source "magnum" with
// a 24 h TTL (see SidebarSource and SidebarTTL). Values are redacted and
// flattened to one line; the caller's map is not modified. Errors from herdr
// (for example workspace_not_found) are wrapped, so match them with
// herdr.IsCode.
func (n *Notifier) Sidebar(ctx context.Context, workspaceID string, tokens map[string]string) error {
	if workspaceID == "" {
		return errors.New("notify: sidebar needs a workspace id")
	}
	if n.Herdr == nil {
		return fmt.Errorf("notify: sidebar: %w", herdr.ErrUnavailable)
	}
	clean := make(map[string]string, len(tokens))
	for k, v := range tokens {
		clean[k] = cleanText(v, false, 0)
	}
	if err := n.Herdr.WorkspaceReportMetadata(ctx, workspaceID, SidebarSource, clean, SidebarTTL); err != nil {
		return fmt.Errorf("notify: sidebar %s: %w", workspaceID, err)
	}
	return nil
}

func (n *Notifier) logf(format string, args ...any) { n.logAt(slog.LevelInfo, format, args...) }

// logErr logs a line that reports err, a failure the notifier goes on
// after: at Warn, or at Info when err is the daemon stopping
// (execx.FailLevel).
func (n *Notifier) logErr(ctx context.Context, err error, format string, args ...any) {
	n.logAt(execx.FailLevel(ctx, err), format, args...)
}

// logAt logs one redacted line at level (execx.LogAt).
func (n *Notifier) logAt(level slog.Level, format string, args ...any) {
	if n.Log != nil {
		execx.LogAt(n.Log, level, "%s", execx.Redact(fmt.Sprintf(format, args...)))
	}
}

// product finds the product's name where a sentence follows it, which no command does ("magnum unpin", "magnum status").
var product = regexp.MustCompile(`(^|[^\w./` + "`" + `-])magnum('s?\b|’s\b| (?:is|has|had|does|did|was|will|can|cannot|could|would|may|must|then|now|` +
	`gave|holds|keeps|leaves|looks|makes|merged|pushed|pushes|reads|removed|removes|restarts|reviewed|reviews|sees|starts|stops|takes|tries|waits|works)\b)`)

// cleanText makes s safe to show: secrets redacted, CRLF/CR normalised to LF,
// tabs to spaces, other control characters (ESC included) dropped, surrounding
// space trimmed. Without multiline every newline becomes a space. max > 0
// clips to that many runes with a trailing ellipsis. The product is Magnum in
// it (product), whatever the log or the screen that shares the words says.
func cleanText(s string, multiline bool, max int) string {
	s = product.ReplaceAllString(execx.Redact(s), "${1}Magnum$2")
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			if multiline {
				b.WriteRune(r)
			} else {
				b.WriteByte(' ')
			}
		case r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r):
			// drop
		default:
			b.WriteRune(r)
		}
	}
	return textx.Clip(strings.TrimSpace(b.String()), max)
}
