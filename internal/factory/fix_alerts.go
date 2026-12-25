package factory

// The fix lane's alerts in the delivery (DECISIONS "The fix lane's alerts
// toast while their PR waits on you"). The lane alerts as a PR's work, not
// as a task: its alert names the PR by its key (owner/repo#N), at its start
// or after "merged the parent of ", and its event carries the work's task
// (0 for a PR magnum handed over, a published task's for a factory PR),
// which says nothing of the PR's wait. So the delivery reads the work from
// the alert's words, the one thing an event keeps that a restart reads
// again (no migration gives the event the work's id), and asks the work
// whether the alert still stands, by its kind:
//
//   - held (a loop's end that needs you, raiseAgain's new attention): the
//     work is held, its loop's attention not lifted, and the alert's words
//     are that attention's;
//   - held push (the push of a held merge that pushed nothing, the merge
//     kept for P): the work is held and its held merge's record stands;
//   - the look's raise of what loops left you: the look's record still has
//     it raised, in the alert's words;
//   - magnum's late review of a head: that head is still the PR's in
//     magnum's registry, and magnum has no review of it;
//   - the fixer's dialog: the work is at work on that run, and the runtime
//     says its fixer's pane is still blocked;
//   - a carry's move that something in the checkout has held for 30 minutes
//     (fix_carry_wait.go): the turn's carry still waits for its move, in the
//     wait that alerted;
//   - an outage that has held a fixer's turn for 30 minutes
//     (fix_outage_wait.go): the work's loop still waits for its end, in the
//     wait that alerted;
//   - failed starts that wait on you (fix_start_trouble.go): the work's
//     ledger still has the run of the alert's class at its head waiting on
//     you (fixwork.StartFail.OnYou), and you did not take the PR out of the
//     factory's fixes;
//   - the heartbeat's ask about a person's review work behind a hold (the
//     PR's attention, your stop, the day's cap: heartbeat.go): the look's
//     verdict still names the same review work behind the same hold;
//   - news (the parent's merge, a loop that ended before its fixer's turn,
//     the CI fix's end, a held push that dropped the merge, a fix that did
//     not start): its PR is open in magnum's registry and no loop began on
//     the work since. News waits on nobody: a toast counts none of it, and
//     it goes in silence.
//
// An alert whose work cannot be read (a key the scrub masked, a read that
// failed) is delivered, never dropped. What waits on you (needs.go) counts
// each PR whose alert stands, news aside, once by its key, while the alert
// can still be acted on (fixAlertCounts): its work exists, and magnum's
// registry does not read its PR merged or closed. A toast names it by its
// key and its short wait ("example/shop#7 merge ready").

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
)

// The lane's words its alerts' kinds are read by, which the alerts write.
const (
	// mergedParentLead starts the alert of a merge of the parent that ended
	// (news), before the PR's key.
	mergedParentLead = "merged the parent of "
	// fixNeedsYouWords follow the PR's key in an alert that needs you.
	fixNeedsYouWords = " needs you: "
	// ciFixEndsLead starts, after the key, the alert of a CI fix's end.
	ciFixEndsLead = "the CI fix ends: "
	// endedEarlyLead starts, after the key, the alert of a loop that ended
	// before its fixer's turn.
	endedEarlyLead = "the fix loop ended before its fixer's turn: "
	// lateLead and lateWords frame, after "needs you: ", the head of
	// magnum's late review (lookLate).
	lateLead  = "magnum's review of "
	lateWords = " is late: "
	// dialogLead starts, after the key, the alert of a fixer's dialog
	// (fixObserved), and dialogWords end its role and run.
	dialogLead  = "its fixer ("
	dialogWords = ") waits on a dialog the factory does not answer: "
	// nothingPushedWords end the alert of a held merge's push that pushed
	// nothing, and heldDroppedWords those of one that dropped the merge
	// too (heldPushEnd); heldPanickedLead starts one whose push panicked.
	nothingPushedWords = ": nothing was pushed"
	heldDroppedWords   = "; magnum dropped the held merge" + nothingPushedWords
	heldPanickedLead   = "the push of the held merge panicked: "
)

// fixAlertKind is the kind of wait a fix lane's alert names.
type fixAlertKind int

const (
	fixAlertNews fixAlertKind = iota
	fixAlertHeld
	fixAlertHeldPush
	fixAlertLook
	fixAlertLate
	// fixAlertOutage is an outage that has held a fixer's turn for long
	// (fix_outage_wait.go).
	fixAlertOutage
	fixAlertDialog
	// fixAlertRetake is a retake that failed (retake.go): the factory's own
	// wait, never your call.
	fixAlertRetake
	// fixAlertStartFails is failed starts of one class that wait on you
	// (fix_start_trouble.go: startFailsText).
	fixAlertStartFails
	// fixAlertBehind is the heartbeat's ask about a person's review work
	// behind a hold: the PR's attention, your stop, the day's cap
	// (heartbeat.go).
	fixAlertBehind
	// fixAlertHeldMove is a carry's move that something in the checkout has
	// held for long (fix_carry_wait.go).
	fixAlertHeldMove
)

// startFailsShort is the short wait of failed starts that wait on you: a
// toast's line after the PR's key, and what waits on you.
const startFailsShort = "fix won't start"

// startFailsRe reads the head and the class of failed starts that wait on
// you (fixwork.StartFail.OnYouWords), after "needs you: ".
var startFailsRe = regexp.MustCompile(`^` + regexp.QuoteMeta(fixwork.StartFailsLead) + `\d+ times? in a row at ([0-9a-f]+) since [^(]*\(([^)]*)\)`)

// fixAlert is a fix lane's alert as its words read: its PR (key, repo,
// number), its kind, its short wait (a toast's line after the key), and
// what its stand is checked against: a late review's or failed starts'
// head (short), a dialog's run, failed starts' class (cause).
type fixAlert struct {
	key, repo string
	number    int
	kind      fixAlertKind
	short     string
	head, run string
	cause     string
}

// fixAlertRe reads a fix lane's alert: the parent's merge lead, the PR's
// key, "needs you" or not, and the rest. A task's key (a Jira key, "task
// <id>") and the factory's ("factory") have no "/" before a ":".
var fixAlertRe = regexp.MustCompile(`(?s)^(` + mergedParentLead + `)?([^\s/#:]+/[^\s#:]+)#(\d+)(` + fixNeedsYouWords + `|: )(.*)$`)

// dialogRunRe reads the run of a fixer's dialog alert.
var dialogRunRe = regexp.MustCompile(`, run (\S+)` + regexp.QuoteMeta(dialogWords))

// readFixAlert reads text, an alert's, as a fix lane's (false: it is not
// one).
func readFixAlert(text string) (fixAlert, bool) {
	m := fixAlertRe.FindStringSubmatch(text)
	if m == nil {
		return fixAlert{}, false
	}
	n, err := strconv.Atoi(m[3])
	if err != nil {
		return fixAlert{}, false
	}
	a := fixAlert{key: m[2] + "#" + m[3], repo: m[2], number: n}
	rest := m[5]
	switch {
	case m[1] != "":
		a.short = "merged the parent"
	case m[4] == fixNeedsYouWords && startFailsRe.MatchString(rest):
		f := startFailsRe.FindStringSubmatch(rest)
		a.kind, a.short, a.head, a.cause = fixAlertStartFails, startFailsShort, f[1], f[2]
	case m[4] == fixNeedsYouWords && strings.HasPrefix(rest, lateLead) && strings.Contains(rest, lateWords):
		a.kind, a.short = fixAlertLate, "review late"
		a.head, _, _ = strings.Cut(strings.TrimPrefix(rest, lateLead), lateWords)
	case m[4] == fixNeedsYouWords && strings.HasPrefix(rest, outageLead):
		a.kind, a.short = fixAlertOutage, "outage"
	case m[4] == fixNeedsYouWords && attention.LookRaise(rest):
		a.kind, a.short = fixAlertLook, "items left"
	case m[4] == fixNeedsYouWords && strings.HasPrefix(rest, behindLead):
		a.kind, a.short = fixAlertBehind, "review waits"
	case m[4] == fixNeedsYouWords && strings.HasPrefix(rest, heldMoveLead):
		a.kind, a.short = fixAlertHeldMove, "fix held up"
	case m[4] == fixNeedsYouWords:
		a.kind, a.short = fixAlertHeld, fixWaitShort(rest)
	case m[4] != fixNeedsYouWords && strings.HasPrefix(rest, retakeFailedLead):
		a.kind, a.short = fixAlertRetake, "retake failed"
	case strings.HasPrefix(rest, ciFixEndsLead):
		a.short = "CI fix ended"
	case strings.HasPrefix(rest, endedEarlyLead):
		a.short = "fix failed"
	case strings.HasPrefix(rest, dialogLead) && dialogRunRe.MatchString(rest):
		a.kind, a.short, a.run = fixAlertDialog, "fixer dialog", dialogRunRe.FindStringSubmatch(rest)[1]
	case strings.HasSuffix(rest, heldDroppedWords):
		a.short = "merge dropped"
	case strings.HasSuffix(rest, nothingPushedWords) || strings.HasPrefix(rest, heldPanickedLead):
		a.kind, a.short = fixAlertHeldPush, "push failed"
	default: // a fix that did not start ("no fixer starts", "fix dropped"), or words of a later build
		a.short = alertShort(rest)
	}
	return a, true
}

// fixWaitShort is the short wait of an attention a loop raised (words,
// with its "fix: "): a held merge's, a dropped one's, the fixer's calls,
// else "needs you".
func fixWaitShort(words string) string {
	switch {
	case attention.MergeReady(words):
		return "merge ready"
	case attention.MergeDropped(words):
		return "merge dropped"
	case attention.FixAsks(words):
		return "your call"
	}
	return "needs you"
}

// line is the alert's line in a toast: its key and its short wait.
func (a fixAlert) line() string { return a.key + " " + a.short }

// news reports whether the alert waits on nobody.
func (a fixAlert) news() bool { return a.kind == fixAlertNews }

// fixAlertStands reports whether a, the fix lane's alert ev, still stands
// (the file's doc); an alert whose work, or what its kind is checked
// against, cannot be read stands.
func (e *Engine) fixAlertStands(ctx context.Context, a fixAlert, ev registry.Event) bool {
	w, err := e.reg.PRWorkOf(ctx, a.repo, a.number)
	if err != nil {
		if !errors.Is(err, registry.ErrNotFound) {
			e.log.Warn("the alerts' delivery: read the PR work of a fix lane's alert", "pr", a.key, "err", err)
		}
		return true
	}
	return e.fixAlertStandsOn(ctx, a, ev, w)
}

// fixAlertCounts reports whether a, the fix lane's alert ev, counts as a
// wait on you (alertCounts): it stands on its PR's work (fixAlertStandsOn),
// that work exists, and magnum's registry does not read the PR merged or
// closed (fixAlertPR). An alert of no work (a key the scrub masked) is
// delivered but counts for nothing, since nothing says when it ends; an
// alert on a PR that merged or closed waits on nothing you can do, though
// no step of the lane lifts the look's raise then (a held loop's work goes
// back to idle, healClosedHeld, unless a held merge's record or a settle
// keeps it held). A read that fails counts: what stops counting is pruned
// for good (standingAlerts).
func (e *Engine) fixAlertCounts(ctx context.Context, a fixAlert, ev registry.Event) bool {
	w, err := e.reg.PRWorkOf(ctx, a.repo, a.number)
	switch {
	case errors.Is(err, registry.ErrNotFound):
		return false
	case err != nil:
		e.log.Warn("what waits on you: read the PR work of a fix lane's alert", "pr", a.key, "err", err)
		return true
	case !e.fixAlertStandsOn(ctx, a, ev, w):
		return false
	case a.kind == fixAlertLate: // its stand read the PR open
		return true
	}
	_, open, known := e.fixAlertPR(ctx, w)
	return !known || open
}

// fixPRClosed reports whether ev is a fix lane's alert, news aside, whose
// PR magnum's registry reads merged or closed: dropStale drops such a
// pending alert, which waits on nothing you can do. One whose work cannot
// be read (a key the scrub masked) is on no PR it can tell, and is
// delivered.
func (e *Engine) fixPRClosed(ctx context.Context, ev registry.Event) bool {
	a, ok := readFixAlert(ev.Text)
	if !ok || a.news() {
		return false
	}
	w, err := e.reg.PRWorkOf(ctx, a.repo, a.number)
	if err != nil {
		return false
	}
	_, open, known := e.fixAlertPR(ctx, w)
	return known && !open
}

// fixAlertStandsOn reports whether a, the fix lane's alert ev, still stands
// on its PR's work w (fixAlertStands).
func (e *Engine) fixAlertStandsOn(ctx context.Context, a fixAlert, ev registry.Event, w registry.PRWork) bool {
	switch a.kind {
	case fixAlertHeld:
		l, ok, err := e.readLoop(w)
		if err != nil {
			return true
		}
		at := l.Attention
		return w.Phase == registry.PRWorkHeld && ok && at != nil && at.Lifted.IsZero() && scrub.Text(workKey(w)+fixNeedsYouWords+at.Why) == ev.Text
	case fixAlertHeldPush:
		return w.Phase == registry.PRWorkHeld && e.heldStands(w)
	case fixAlertLook:
		l := w.Ledger
		return len(l.Raised) > 0 && scrub.Text(workKey(w)+fixNeedsYouWords+strings.TrimPrefix(l.RaisedMsg, attention.KindFix+": ")) == ev.Text
	case fixAlertLate:
		pr, ok, known := e.fixAlertPR(ctx, w)
		return !known || ok && strings.HasPrefix(strings.ToLower(pr.HeadSHA), strings.ToLower(a.head)) && store.Deref(pr.ReviewedSHA) != pr.HeadSHA
	case fixAlertOutage:
		return e.outageStands(w, ev) // fix_outage_wait.go
	case fixAlertDialog:
		return e.dialogStands(ctx, w, a.run)
	case fixAlertStartFails: // fix_start_trouble.go: until a turn goes out, the head moves, your fix, fix off, or the PR leaves autofix
		f := e.startFailWaits(ctx, w)
		return f != nil && f.Cause == a.cause && strings.HasPrefix(f.Head, a.head)
	case fixAlertBehind:
		return e.behindStands(ctx, w, ev) // heartbeat.go
	case fixAlertHeldMove:
		return e.heldMoveStands(w, ev) // fix_carry_wait.go
	case fixAlertRetake: // retake.go: until a later retake of the PR begins or ends well
		rec, ok, err := e.readRetake(w)
		return err != nil || ok && rec.Step == retakeFailed
	}
	if l, ok, err := e.readLoop(w); err == nil && ok && l.StartedAt.After(ev.At) {
		return false // a loop began on the work since: the news is behind it
	}
	_, ok, known := e.fixAlertPR(ctx, w)
	return !known || ok
}

// fixAlertPR is PR work w's PR as magnum's registry has it while it is open
// there (ok); known is false when the registry cannot say.
func (e *Engine) fixAlertPR(ctx context.Context, w registry.PRWork) (pr store.PR, ok, known bool) {
	if e.d.Fixes == nil {
		return store.PR{}, false, false
	}
	ci, err := e.heldCI(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	if err != nil {
		e.log.Info("the alerts' delivery: magnum's registry of a fix lane's alert", "work", w.ID, "err", err)
		return store.PR{}, false, false
	}
	return ci.PR, ci.Found && ci.PR.GHState == store.GHOpen, true
}

// dialogStands reports whether PR work w's fixer still waits on the dialog
// its run's alert named: the work is at work on that run (its turn's
// record), and the runtime says the run is in flight, its pane live and
// blocked (FixerRunState.Blocked: herdr's status of the pane). A record or
// a run that cannot be read says it still waits.
func (e *Engine) dialogStands(ctx context.Context, w registry.PRWork, run string) bool {
	if !registry.PRWorkBusy(w.Phase) {
		return false
	}
	t, ok, err := e.readTurn(w)
	switch {
	case err != nil:
		return true
	case !ok || t.Run != run:
		return false
	}
	st, err := e.d.Runtime.FixerRun(ctx, run)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false
	case err != nil:
		return true
	}
	switch st.State {
	case store.RunEnded, store.RunVerified, store.RunFailed, store.RunAbandoned:
		return false
	}
	return !st.Lost && st.Blocked
}
