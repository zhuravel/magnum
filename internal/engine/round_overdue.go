package engine

// The round alarm. On 2026-12-13 a PR's re-review came due and did not
// start for about 40 hours: an agent of a finished round ran a shell loop,
// so it read "working", and dispatch skipped the PR at every tick ("an
// agent of the PR is working or blocked"). The day before, another PR's
// setup failed at every try and retried uncharged. The board said why each
// time, but nothing told the operator. So after noteWaits recorded every
// waiting PR's wait, noteOverdue keeps a stall per PR whose round is due
// and has not started (KVPROverdue): since when, and what holds it in the
// board's words. Once the stall's time outside [daemon] quiet_hours
// reaches round_overdue_after, the PR's alarm goes off once: an urgent
// toast, a pr.round_overdue event and a round_overdue record of the alert
// spool; `magnum status` lists it while it lasts. The stall ends by itself
// when the round starts, when the PR stops waiting, or when a wait the
// alarm does not count takes over (overdueClass).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/eligibility"
	"github.com/zhuravel/magnum/internal/store"
)

// KVPROverdue holds a waiting PR's stall: its round due and not started
// (Overdue as JSON). noteOverdue writes it, and deletes it when the stall
// ends.
func KVPROverdue(prID int64) string { return fmt.Sprintf("pr.%d.overdue", prID) }

// overdueToastWindow dedupes the alarm's toast; its key names the PR and
// the stall's start, so a stall toasts once and a new stall again.
const overdueToastWindow = 30 * 24 * time.Hour

// Overdue is a waiting PR's stall (KVPROverdue).
type Overdue struct {
	// Since is the first tick that found the round due and not started.
	Since time.Time `json:"since"`
	// Kind is the round in words: "re-review", "forced review", "delta
	// check", ...
	Kind string `json:"kind"`
	// Why is what holds it, as the board says it (overdueWhy), of the last
	// wait the alarm counted.
	Why string `json:"why"`
	// Alerted is when the alarm went off; zero until it does.
	Alerted time.Time `json:"alerted,omitzero"`
}

// ParseOverdue reads a KVPROverdue value; ok is false for "" or a value it
// cannot read.
func ParseOverdue(s string) (Overdue, bool) {
	var o Overdue
	if s == "" || json.Unmarshal([]byte(s), &o) != nil || o.Since.IsZero() {
		return Overdue{}, false
	}
	return o, true
}

// Sentence is the alarm in words: "re-review due 40h ago and not started:
// an agent of the PR is working or blocked".
func (o Overdue) Sentence(now time.Time) string {
	return o.Kind + " due " + pauseAge(now.Sub(o.Since)) + " ago and not started: " + o.Why
}

// overdueClass is what a waiting PR's wait does to its stall.
type overdueClass int

const (
	// overdueEnds: the round is not due yet (a timing rule), or what holds
	// it is the operator's own (a mute, a snooze, a pin, a pause, a drain,
	// a paused or unwatched watch, a codex flag, their typing in its panes),
	// or a wait that is expected or has an alert of its own (a fix or a
	// whiteboard at work, a paused agent kind, the Codex or GitHub budget,
	// an identity, a service, herdr, memory, an infrastructure pause, a move
	// of the panes): no stall.
	overdueEnds overdueClass = iota
	// overdueKeeps: review capacity, the pool's free slots or quiet hours,
	// which hold every PR in turn, neither start a stall nor end one.
	overdueKeeps
	// overdueCounts: the round is due and something else holds it (an
	// agent of the PR at work, a setup that fails and retries, a broken or
	// guarded slot, a gate that does not lift), or nothing does and still
	// no dispatch starts it.
	overdueCounts
)

// overdueClass classifies the wait w of the waiting PR pr at now.
func (e *Engine) overdueClass(ctx context.Context, pr store.PR, w Wait, now time.Time) overdueClass {
	if !pr.Forced && pr.NextEligibleAt != nil && pr.NextEligibleAt.After(now) {
		return overdueEnds // not due yet
	}
	switch w.Reason {
	case WaitNext, WaitCIRed, WaitRetry:
		return overdueCounts
	case WaitRequested:
		if w.Until.After(now) {
			return overdueEnds // the request's debounce
		}
		return overdueCounts
	case WaitCapacity, WaitQuietHours:
		return overdueKeeps
	case WaitSlot:
		switch {
		case strings.HasPrefix(w.Detail, gateNoFreeSlot):
			return overdueKeeps
		case strings.Contains(w.Detail, " is pinned"): // an older daemon's pin
			return overdueEnds
		}
		return overdueCounts
	case WaitOther:
		return e.otherOverdueClass(ctx, pr, now)
	}
	return overdueEnds
}

// otherOverdueClass classifies a gate of no reason of its own (WaitOther):
// the operator's typing in the PR's panes, a codex flag that holds its
// rounds, a repository no watch covers and a paused watch are the
// operator's; any other such gate counts.
func (e *Engine) otherOverdueClass(ctx context.Context, pr store.PR, now time.Time) overdueClass {
	if now.Before(e.cfg.Daemon.CooldownUntil(pr.HumanActiveAt)) {
		return overdueEnds
	}
	if f, flagged := e.codexFlag(ctx, pr.ID); flagged {
		if _, fallback := e.fallbackRole(f); !fallback {
			return overdueEnds
		}
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return overdueKeeps
	}
	if e.cfg.WatchFor(repo.FullName()) == nil {
		return overdueEnds
	}
	if v, ok := e.getKV(ctx, store.KVWatchPaused(repo.WatchOwner)); ok && v != "" {
		return overdueEnds
	}
	return overdueCounts
}

// overdueWhy is what holds a wait the alarm counts, as the board says it:
// the dispatcher's sentence, a retry's cause, or that nothing does.
func overdueWhy(w Wait) string {
	if w.fromGate() || w.Reason == WaitRetry {
		return w.Detail
	}
	return "nothing holds it, yet no dispatch started it"
}

// overduePageWhy is stall o at now, whose wait is w, in one sentence for a
// page of the alert spool: what holds it as the board says it, but for the
// waits whose words can hold a command's output (a retry's error, a slot's
// hold, what follows ": " in any other), which have words of their own.
func overduePageWhy(o Overdue, w Wait, now time.Time) string {
	switch w.Reason {
	case WaitRetry:
		o.Why = "its last try failed"
	case WaitSlot:
		o.Why = "its review slot cannot be used now"
	default:
		o.Why, _, _ = strings.Cut(o.Why, ": ")
	}
	s := []rune(o.Sentence(now) + ".")
	s[0] = unicode.ToUpper(s[0])
	return string(s)
}

// overdueKind is the round w waits for in words, "forced" when it is.
func overdueKind(w Wait) string {
	if w.Forced {
		return "forced " + w.kind()
	}
	return w.kind()
}

// noteOverdue keeps the stalls of the waiting PRs (waits, as noteWaits
// recorded them) and of the PRs that stopped waiting: a stall starts at the
// first wait it counts, takes the newest counted wait's words, and goes off
// once its time outside quiet hours reaches round_overdue_after
// (alarmOverdue). It ends when the PR records a round's start after it,
// when a wait it does not count takes over, and when the PR stops waiting
// other than for a round's setup (claiming: a setup that fails sends it
// back to wait, and the stall goes on). The setup runs beside the tick, so
// it can fail after noteWaits listed the waiting PRs: a PR that is not in
// waits but reads as waiting now still waits, and the next tick's list has
// it. round_overdue_after 0 ends every stall.
func (e *Engine) noteOverdue(ctx context.Context, waits []prWait, now time.Time) {
	recs, err := e.st.KVValues(ctx, "pr.*.overdue")
	if err != nil {
		e.warnUnlessStopped(ctx, err, "round stalls")
		return
	}
	bound := e.cfg.Daemon.RoundOverdueAfter.Duration
	waiting := map[int64]bool{}
	for _, pw := range waits {
		pr, w := pw.pr, pw.wait
		waiting[pr.ID] = true
		raw, had := recs[KVPROverdue(pr.ID)]
		o, has := ParseOverdue(raw)
		switch {
		case had && !has:
			e.delKV(ctx, KVPROverdue(pr.ID))
		case has && pr.LastRoundStartedAt != nil && pr.LastRoundStartedAt.After(o.Since):
			e.endOverdue(ctx, pr, o, "its round started")
			has = false
		}
		class := overdueEnds
		if bound > 0 {
			class = e.overdueClass(ctx, pr, w, now)
		}
		switch {
		case class == overdueEnds && has:
			why := "round_overdue_after is 0"
			if bound > 0 {
				why = "it now waits as the board says: " + w.Short(now)
			}
			e.endOverdue(ctx, pr, o, why)
			continue
		case class != overdueCounts:
			continue
		}
		next := o
		if !has {
			next = Overdue{Since: now}
		}
		next.Kind, next.Why = overdueKind(w), overdueWhy(w)
		if next.Alerted.IsZero() && eligibility.OutsideQuietHours(e.cfg.Daemon.QuietHours, next.Since.Local(), now.Local()) >= bound {
			next.Alerted = now
			e.alarmOverdue(ctx, pr, next, overduePageWhy(next, w, now), now)
		}
		if !has || next != o {
			if b, err := json.Marshal(next); err == nil {
				e.setKV(ctx, KVPROverdue(pr.ID), string(b))
			}
		}
	}
	for key, raw := range recs {
		id, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(key, "pr."), ".overdue"), 10, 64)
		if err != nil || waiting[id] {
			continue
		}
		pr, err := e.st.PRByID(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			e.delKV(ctx, key)
			continue
		case err != nil, pr.State == store.PRClaiming:
			continue
		}
		o, _ := ParseOverdue(raw)
		started := roundPastStart(pr.State) || pr.LastRoundStartedAt != nil && pr.LastRoundStartedAt.After(o.Since)
		if !started && slices.Contains(waitingStates, pr.State) {
			continue // its round's setup failed since noteWaits listed the waiting PRs
		}
		why := "it no longer waits for a round (" + pr.State + ")"
		if started {
			why = "its round started"
		}
		e.endOverdue(ctx, pr, o, why)
	}
}

// roundPastStart reports whether state is a round's past its start.
func roundPastStart(state string) bool {
	switch state {
	case store.PRReviewing, store.PRVerifying, store.PRPaused:
		return true
	}
	return false
}

// alarmOverdue sets off the alarm of pr's stall o: a pr.round_overdue event,
// an urgent toast keyed by the stall's start, and a round_overdue record of
// the alert spool with the PR's number and the whole hours since the round
// came due, with why (overduePageWhy) for the page.
func (e *Engine) alarmOverdue(ctx context.Context, pr store.PR, o Overdue, why string, now time.Time) {
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "round alarm: repo", "pr", pr.ID)
		return
	}
	sentence := o.Sentence(now)
	e.event(ctx, "warn", prSubject(repo, pr.Number), "pr.round_overdue", sentence,
		map[string]any{"since": o.Since, "kind": o.Kind, "why": o.Why})
	label := fmt.Sprintf("%s#%d", repo.Name, pr.Number)
	e.urgent(fmt.Sprintf("round-overdue:%d:%d", pr.ID, o.Since.Unix()), "Magnum: "+label+": "+o.Kind+" overdue",
		sentence+"\n"+pr.URL, overdueToastWindow)
	e.spoolPR(alertspool.Record{Kind: alertspool.RoundOverdue, Count: new(min(int(now.Sub(o.Since)/time.Hour), 10000))}, repo.FullName(), pr, why)
}

// endOverdue ends pr's stall o (why: in words), with a pr.round_overdue_ended
// event when its alarm had gone off.
func (e *Engine) endOverdue(ctx context.Context, pr store.PR, o Overdue, why string) {
	e.delKV(ctx, KVPROverdue(pr.ID))
	if o.Alerted.IsZero() {
		return
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.round_overdue_ended",
		fmt.Sprintf("the %s due since %s is no longer overdue: %s", o.Kind, pastClock(o.Since, e.now()), why),
		map[string]any{"since": o.Since, "alerted": o.Alerted})
}
