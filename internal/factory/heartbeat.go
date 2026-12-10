package factory

// The heartbeat (DECISIONS "The factory's heartbeat rechecks what holds the
// fix loops each tick"): each tick, before the fix lane, the daemon checks
// what holds its fix loops by the rules of a registry (beatRules), with no
// agent and no read of GitHub: the factory's registry, the loops' records
// and magnum's registry alone. A rule checks the PR works of its kind and
// says, for each, what it finds: a hold whose cause it proves gone is
// lifted, a lease of a daemon that no longer runs is freed, a person's
// review that waits behind a hold is asked about once, and anything else
// is left with the reason, which only `magnum heartbeat --dry-run` prints.
// Each lift, free and ask writes a heartbeat event with its rule and the
// facts it checked. A rule proves its cause gone by facts it can check
// exactly, or leaves the hold where it is: the PR's attention and the
// fix lane's alert already ask you about it, in the loop's own words.
// [factory.heartbeat] turns the heartbeat off (enabled) and each rule off
// (off).
//
//   - dead_lease: a loop at work whose lease another daemon holds, while
//     that daemon's process is gone (no process has its pid, or the pid's
//     process started after it): the lease is freed, so the fix lane takes
//     the loop in the same tick instead of at the lease's end.
//   - rereview_posted: a loop that ended because magnum's re-review did not
//     post, or did not come in time, and carries no call: once magnum's
//     registry shows that re-review posted at the loop's head after the end,
//     magnum lifts the PR's attention, and the look reads the review.
//   - default_proven: a loop held for you only on defaults the fixer took
//     on a local review's findings (fix_defaults.go): once the round the
//     cycle handed the fixer proves each one the author's call
//     (localDefaultOf, as the settle proves them now), magnum lifts it.
//   - moved_on: a loop held for you whose PR's head moved after the hold,
//     and whose attention magnum's row no longer holds: the factory lifts
//     it, with no request (magnum holds nothing to lift).
//   - review_waits: a person's review work that waits behind the PR's
//     attention, your stop of a loop or the day's cap of loops (the look's
//     verdict: Behind, BehindHold): one alert asks you, once per set of
//     reviews and hold (beat.json), what to do.
//   - raise_gone: an idle PR's raise of the look's own (Ledger.Raised)
//     that outlived its cause: magnum's row no longer holds its attention,
//     the look's verdict at the head is idle with nothing open, and none of
//     the raised items is open in the look's latest read at the head. The
//     look lifts only a raise magnum's row still holds, so such a raise
//     stayed and every toast counted it: the heartbeat clears it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// ReqHeartbeat asks the daemon for a sweep of the heartbeat now: what it
// does, or with DryRun what it would do.
const ReqHeartbeat = "heartbeat"

// HeartbeatPayload is a ReqHeartbeat. Surface is where you asked.
type HeartbeatPayload struct {
	DryRun  bool
	Surface string
}

// What a rule does with a PR's work.
const (
	beatLift  = "lift"
	beatFree  = "free"
	beatAsk   = "ask"
	beatLeave = "leave"
)

// beatRule is a rule of the heartbeat's registry: its name (config's
// Beat*), the phases of the PR works it checks, and its check of one,
// which says what it finds there (false: nothing of its kind).
type beatRule struct {
	name   string
	phases []string
	check  func(e *Engine, ctx context.Context, w registry.PRWork) (beatStep, bool)
}

// beatRules are the heartbeat's rules, in config.HeartbeatRules' order.
var beatRules = []beatRule{
	{config.BeatDeadLease, []string{registry.PRWorkFixing, registry.PRWorkLocalReview, registry.PRWorkPushing}, (*Engine).beatLease},
	{config.BeatRereviewPosted, []string{registry.PRWorkHeld}, (*Engine).beatRereview},
	{config.BeatDefaultProven, []string{registry.PRWorkHeld}, (*Engine).beatDefault},
	{config.BeatMovedOn, []string{registry.PRWorkHeld}, (*Engine).beatMovedOn},
	{config.BeatReviewWaits, []string{registry.PRWorkIdle, registry.PRWorkHeld}, (*Engine).beatBehind},
	{config.BeatRaiseGone, []string{registry.PRWorkIdle}, (*Engine).beatRaiseGone},
}

// beatStep is what a rule finds on PR work w: what it does (act), the
// facts it checked, and do, which does it and says what it did (nil for a
// leave, whose facts are its reason).
type beatStep struct {
	w     registry.PRWork
	rule  string
	act   string
	facts string
	do    func(ctx context.Context) (string, error)
}

// leave is s left, for why.
func (s beatStep) leave(why string) beatStep {
	s.act, s.facts, s.do = beatLeave, why, nil
	return s
}

// line is s in the dry run's words.
func (s beatStep) line() string {
	return fmt.Sprintf("%s: %s: %s: %s", workKey(s.w), s.rule, s.act, s.facts)
}

// heartbeat is the heartbeat's sweep at a tick (the file's doc), while
// [factory.heartbeat] has it on and magnum's registry is wired; a daemon
// that drains leaves it to the next one.
func (e *Engine) heartbeat(ctx context.Context) {
	if !e.cfg.Factory.Heartbeat.Enabled || e.d.Fixes == nil || e.draining.Load() {
		return
	}
	for _, s := range e.beatSteps(ctx, false) {
		if s.do == nil {
			continue
		}
		did, err := s.do(ctx)
		if err != nil {
			e.log.Warn("heartbeat: "+s.rule, "work", s.w.ID, "err", err)
			continue
		}
		e.event(ctx, s.w.TaskID, "heartbeat."+s.act, registry.PhaseInfo, fmt.Sprintf("%s: %s: %s: %s", workKey(s.w), s.rule, s.facts, did))
	}
}

// beatSteps are what the heartbeat's rules find on the PR works now: the
// rules [factory.heartbeat] has on, or every rule for a dry run (all).
func (e *Engine) beatSteps(ctx context.Context, all bool) []beatStep {
	var out []beatStep
	for _, r := range beatRules {
		if !all && !e.cfg.Factory.Heartbeat.On(r.name) {
			continue
		}
		rows, err := e.reg.PRWorkIn(ctx, r.phases...)
		if err != nil {
			e.log.Warn("heartbeat: read the PR works", "rule", r.name, "err", err)
			continue
		}
		for _, w := range rows {
			if s, ok := r.check(e, ctx, w); ok {
				s.w, s.rule = w, r.name
				out = append(out, s)
			}
		}
	}
	return out
}

// heartbeatRequest answers `magnum heartbeat`: a sweep now, or with
// p.DryRun what the next sweep would do, a line per PR work a rule finds,
// with the rules [factory.heartbeat] has off marked so.
func (e *Engine) heartbeatRequest(ctx context.Context, p HeartbeatPayload) (string, error) {
	if e.d.Fixes == nil {
		return "", errors.New("this factory daemon reads no registry of magnum's, so the heartbeat has nothing to check")
	}
	hb := e.cfg.Factory.Heartbeat
	if !p.DryRun {
		if !hb.Enabled {
			return "", errors.New("the heartbeat is off ([factory.heartbeat] enabled = false): nothing ran")
		}
		e.heartbeat(ctx)
		return "the heartbeat swept: `magnum factory status` and the factory's events say what it did", nil
	}
	var lines []string
	for _, s := range e.beatSteps(ctx, true) {
		line := s.line()
		if !hb.On(s.rule) {
			line += " (the rule is off: it does nothing)"
		}
		lines = append(lines, line)
	}
	head := "dry run: the heartbeat's next sweep"
	if !hb.Enabled {
		head += " (off: [factory.heartbeat] enabled = false, so it does nothing)"
	}
	if len(lines) == 0 {
		return head + " finds nothing to do", nil
	}
	return head + ":\n" + strings.Join(lines, "\n"), nil
}

// holderRe reads the name of a fix lease's holder (newFixHolder): its pid
// and when its engine started.
var holderRe = regexp.MustCompile(`^factory pid (\d+) #\d+ since (\S+)$`)

// psStart is the layout of a process's start as execx.ProcessStart reads
// it from ps (lstart, in UTC, its fields single-spaced).
const psStart = "Mon Jan 2 15:04:05 2006"

// beatLease is the dead_lease rule on PR work w, a loop at work: a lease
// another daemon holds while it runs, whose holder's process is gone.
func (e *Engine) beatLease(_ context.Context, w registry.PRWork) (beatStep, bool) {
	if w.LeaseHolder == "" || w.LeaseHolder == e.fixHolder || !w.Leased(e.now()) {
		return beatStep{}, false // the fix lane takes a lease that ran out by itself
	}
	s := beatStep{}
	m := holderRe.FindStringSubmatch(w.LeaseHolder)
	if m == nil {
		return s.leave(fmt.Sprintf("its lease's holder %q is no daemon's name the heartbeat reads", w.LeaseHolder)), true
	}
	pid, err := strconv.Atoi(m[1])
	since, terr := time.Parse(time.RFC3339, m[2])
	switch {
	case err != nil || terr != nil:
		return s.leave(fmt.Sprintf("its lease's holder %q is no daemon's name the heartbeat reads", w.LeaseHolder)), true
	case pid == os.Getpid():
		return s.leave("its lease's holder is another engine of this process"), true
	}
	gone := ""
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		gone = fmt.Sprintf("no process has pid %d", pid)
	} else {
		raw, err := e.procStart(pid)
		start, perr := time.Parse(psStart, raw)
		switch {
		case err != nil || perr != nil:
			return s.leave(fmt.Sprintf("pid %d runs, and when it started cannot be read", pid)), true
		case !start.After(since):
			return s.leave(fmt.Sprintf("its holder, pid %d, still runs", pid)), true
		}
		gone = fmt.Sprintf("pid %d is a process that started at %s, after its holder", pid, start.UTC().Format(time.RFC3339))
	}
	s.act = beatFree
	s.facts = fmt.Sprintf("its loop (%s, cycle %d) has the lease of %s until %s, and %s", w.Phase, w.Cycle, w.LeaseHolder,
		w.LeaseUntil.UTC().Format(time.RFC3339), gone)
	s.do = func(ctx context.Context) (string, error) {
		if err := e.reg.ReleasePRWorkLease(ctx, w.ID, w.LeaseHolder); err != nil {
			return "", err
		}
		return "the lease is freed: the fix lane takes the loop now", nil
	}
	return s, true
}

// beatHeld is the record of PR work w's loop held for you, when its
// attention stands as magnum's row took it: not lifted, not one the
// factory kept, answered and not refused by magnum; never while a merge is
// held for your y or the held turn waits for its settle (their own paths
// end those).
func (e *Engine) beatHeld(w registry.PRWork) (fixLoop, bool) {
	if w.Phase != registry.PRWorkHeld || e.settleDue(w) || e.heldStands(w) {
		return fixLoop{}, false
	}
	l, ok, err := e.readLoop(w)
	if err != nil || !ok {
		return fixLoop{}, false
	}
	a := l.Attention
	if a == nil || !a.Lifted.IsZero() || a.Kept != "" || a.Answered.IsZero() || a.Refused != "" {
		return fixLoop{}, false
	}
	return l, true
}

// lifts is a step's do that lifts PR work w's held loop l (liftLoop; ask:
// magnum's row holds the attention), saying so in did.
func (e *Engine) lifts(w registry.PRWork, l fixLoop, ask bool, did string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		if err := e.liftLoop(ctx, w, l, ask); err != nil {
			return "", err
		}
		return did, nil
	}
}

// beatRereview is the rereview_posted rule on PR work w, held: a loop that
// ended because magnum's re-review did not post, or did not come in time,
// and carries no call, whose re-review magnum's registry shows posted at
// the loop's head after the end.
func (e *Engine) beatRereview(ctx context.Context, w registry.PRWork) (beatStep, bool) {
	l, ok := e.beatHeld(w)
	if !ok || l.Attention.Cause != causeFailed || l.ReReview == nil ||
		!strings.HasPrefix(l.Attention.Why, rereviewUnpostedLead) && !strings.HasPrefix(l.Attention.Why, rereviewLateLead) {
		return beatStep{}, false
	}
	a, head, s := l.Attention, l.ReReview.Ref.Head, beatStep{}
	if l.calls() {
		return s.leave("the loop carries calls for you, which a lift would drop"), true
	}
	fp, err := e.d.Fixes.FixPR(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	switch {
	case err != nil:
		return s.leave("magnum's registry cannot be read (" + err.Error() + ")"), true
	case !fp.Found || !fp.Open:
		return s.leave("the PR is not open in magnum's registry"), true
	case fp.Head != head:
		return s.leave(fmt.Sprintf("the PR's head moved from %s to %s", textx.ShortSHA(head), textx.ShortSHA(fp.Head))), true
	case !fp.HasReview || fp.Review.SHA != head || fp.Review.ReviewID == 0 || !fp.Review.At.After(a.At):
		return s.leave(fmt.Sprintf("magnum's re-review of %s has not posted since the loop ended at %s", textx.ShortSHA(head),
			a.At.UTC().Format(time.RFC3339))), true
	}
	s.act = beatLift
	s.facts = fmt.Sprintf("the loop ended at %s for want of magnum's re-review of %s (%q), and magnum's registry shows its review %d "+
		"of %s posted at %s", a.At.UTC().Format(time.RFC3339), textx.ShortSHA(head), textx.Clip(a.Why, 120), fp.Review.ReviewID,
		textx.ShortSHA(head), fp.Review.At.UTC().Format(time.RFC3339))
	s.do = e.lifts(w, l, true, "magnum lifts the PR's attention, and the look reads the review")
	return s, true
}

// beatDefault is the default_proven rule on PR work w, held: a loop held
// for you on its calls alone (heldOnCalls: no end whose words name another
// cause, such as the re-review's unmatched defaults, with the entries after
// them), entries of a local review's findings alone, none carried from
// an earlier cycle, each a default its last cycle's fixer took (under "##
// Defaults taken" and not "## Needs you" of the turn's report) that the
// round the cycle handed the fixer proves the author's call now
// (localDefaultOf).
func (e *Engine) beatDefault(_ context.Context, w registry.PRWork) (beatStep, bool) {
	l, ok := e.beatHeld(w)
	if !ok || !l.heldOnCalls() || len(l.Carried) > 0 || len(l.NeedsYou) == 0 {
		return beatStep{}, false
	}
	var local []fixwork.LocalEntry
	for _, entry := range l.NeedsYou {
		f, ok := fixwork.ReadLocalEntry(entry)
		if !ok {
			return beatStep{}, false
		}
		local = append(local, f)
	}
	s := beatStep{}
	if l.OthersUnread != "" {
		return s.leave("its fixer did not get the other reviewers' items (" + l.OthersUnread + ")"), true
	}
	t, ok, err := e.readTurn(w)
	if err != nil || !ok || t.Cycle != w.Cycle || t.Report != l.Report {
		return s.leave("the record of its last cycle's turn is gone, so no default can be proven"), true
	}
	rep, err := e.readFixReport(t)
	if err != nil {
		return s.leave("the fixer's report does not read (" + err.Error() + ")"), true
	}
	var names []string
	for i, entry := range l.NeedsYou {
		f := local[i]
		if !slices.Contains(rep.Defaults, entry) || slices.Contains(rep.NeedsYou, entry) {
			return s.leave(f.Name() + " is no default the fixer took: it asks you"), true
		}
		if why := e.localDefaultOf(w, t, f); why != "" {
			return s.leave("the default on " + f.Name() + " is still your call: " + why), true
		}
		names = append(names, f.Name())
	}
	s.act = beatLift
	s.facts = fmt.Sprintf("the loop is held for you on %s alone, defaults the fixer took (its report %s says the other option), and the "+
		"local review's round it was handed leaves each choice to the author", strings.Join(names, ", "), l.Report)
	s.do = e.lifts(w, l, true, "magnum lifts the PR's attention: a default holds nothing")
	return s, true
}

// beatMovedOn is the moved_on rule on PR work w, held: a loop held for you
// whose PR's head changed after the hold, open in magnum's registry, whose
// row no longer holds the loop's attention (a closed PR is
// healClosedHeld's).
func (e *Engine) beatMovedOn(ctx context.Context, w registry.PRWork) (beatStep, bool) {
	l, ok := e.beatHeld(w)
	if !ok {
		return beatStep{}, false
	}
	a := l.Attention
	ci, err := e.heldCI(ctx, PRRef{Repo: w.Repo, Number: w.Number})
	if err != nil || !ci.Found || ci.PR.GHState != store.GHOpen || !ci.PR.HeadChangedAt.After(a.At) {
		return beatStep{}, false
	}
	s, pr := beatStep{}, ci.PR
	if pr.State == store.PRNeedsAttention && store.Deref(pr.LastError) == fixwork.AttentionMessage(a.Why) {
		return s.leave(fmt.Sprintf("the PR's head moved to %s, and magnum's row still holds the loop's attention", textx.ShortSHA(pr.HeadSHA))), true
	}
	s.act = beatLift
	s.facts = fmt.Sprintf("the loop held for you at %s; the PR's head moved to %s at %s, and magnum's row (%s) no longer holds its attention",
		a.At.UTC().Format(time.RFC3339), textx.ShortSHA(pr.HeadSHA), pr.HeadChangedAt.UTC().Format(time.RFC3339), pr.State)
	s.do = e.lifts(w, l, false, "the factory lifts the hold: nothing of it asks you any more")
	return s, true
}

// beatFile is the heartbeat's record of a PR's work (beatRecord), in its
// folder.
const beatFile = "beat.json"

// beatRecord is what the heartbeat asked you about a PR's work: the words
// of its last ask (review_waits), so it asks once per set of reviews.
type beatRecord struct {
	Asked string    `json:"asked,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

// beatPath is PR work w's beat.json.
func (e *Engine) beatPath(w registry.PRWork) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(w.Repo, w.Number), beatFile)
}

// readBeat is PR work w's heartbeat record; a missing or unreadable one is
// empty (the ask then comes again, once).
func (e *Engine) readBeat(w registry.PRWork) beatRecord {
	var r beatRecord
	if b, err := os.ReadFile(e.beatPath(w)); err == nil {
		_ = json.Unmarshal(b, &r)
	}
	return r
}

// behindLead starts, after "needs you: ", the heartbeat's ask about a
// person's review work behind a hold (review_waits).
const behindLead = "a person's review work waits behind "

// behindWords are the alert of PR work w whose look's verdict v names a
// person's review work behind a hold (v.BehindHold), worded as what you
// do: `magnum fix` starts the loop past any of them, and an answer to the
// PR's attention lets the look start it.
func behindWords(w registry.PRWork, v fixwork.OpenVerdict) string {
	key := workKey(w)
	move := "`magnum fix " + key + "` starts one now"
	if v.BehindHold == fixwork.BehindAttention {
		move = "answer the attention (`magnum status " + key + "` says what it asks) and the look starts a loop on the review, or " + move
	}
	return key + fixNeedsYouWords + behindLead + v.BehindHold + ": " + strings.Join(v.Behind, ", ") + "; " + move
}

// behindOf is the look's verdict of PR work w while it names a person's
// review work behind a hold (fixwork's OpenVerdict.Behind), of the head
// magnum's registry has for the open PR.
func (e *Engine) behindOf(ctx context.Context, w registry.PRWork) (fixwork.OpenVerdict, bool) {
	v, ok := readOpenFile(e.openPath(w))
	if !ok || len(v.Behind) == 0 || v.BehindHold == "" {
		return fixwork.OpenVerdict{}, false
	}
	pr, open, known := e.fixAlertPR(ctx, w)
	if !known || !open || pr.HeadSHA != v.Head {
		return fixwork.OpenVerdict{}, false
	}
	return v, true
}

// beatBehind is the review_waits rule on PR work w: the look's verdict
// holds the start of a person's review work behind a hold (the PR's
// attention, your stop of a loop, the day's cap of loops), which one alert
// asks you about, once per set of reviews and hold, while [factory] fix is
// "on" (with it off no loop starts on the review, as the ask says).
func (e *Engine) beatBehind(ctx context.Context, w registry.PRWork) (beatStep, bool) {
	if !e.cfg.Factory.Fixes() {
		return beatStep{}, false
	}
	v, ok := e.behindOf(ctx, w)
	if !ok {
		return beatStep{}, false
	}
	text, s := behindWords(w, v), beatStep{}
	if r := e.readBeat(w); r.Asked == text {
		return s.leave(fmt.Sprintf("asked you at %s already", r.At.UTC().Format(time.RFC3339))), true
	}
	s.act = beatAsk
	s.facts = fmt.Sprintf("the look's verdict on %s (%s) holds the start of %s behind %s: %s", textx.ShortSHA(v.Head), v.Why,
		textx.Count(len(v.Behind), "review item of a person", "review items of a person"), v.BehindHold, strings.Join(v.Behind, ", "))
	s.do = func(ctx context.Context) (string, error) {
		b, err := json.MarshalIndent(beatRecord{Asked: text, At: e.now().UTC()}, "", "  ")
		if err == nil {
			err = os.MkdirAll(filepath.Dir(e.beatPath(w)), 0o700)
		}
		if err == nil {
			err = fsx.WriteFileAtomic(e.beatPath(w), b, 0o600)
		}
		if err != nil {
			return "", err
		}
		e.alert(ctx, w.TaskID, text)
		return "an alert asks you", nil
	}
	return s, true
}

// behindStands reports whether the heartbeat's ask ev about PR work w
// stands: the look's verdict still names the same review work behind the
// same hold.
func (e *Engine) behindStands(ctx context.Context, w registry.PRWork, ev registry.Event) bool {
	v, ok := e.behindOf(ctx, w)
	return ok && scrub.Text(behindWords(w, v)) == ev.Text
}

// beatRaiseGone is the raise_gone rule on PR work w, idle: the look's own
// raise (Ledger.Raised) whose attention magnum's row no longer holds, while
// the look's verdict at the PR's head is idle with nothing open and none of
// the raised items is open in the look's latest read of that head
// (raisedOpen). A raise whose lift the look asked magnum for is the look's.
func (e *Engine) beatRaiseGone(ctx context.Context, w registry.PRWork) (beatStep, bool) {
	l := w.Ledger
	if len(l.Raised) == 0 {
		return beatStep{}, false
	}
	s := beatStep{}
	if l.Asked.Waiting() {
		return s.leave("the look's request to magnum waits for its answer"), true
	}
	pr, open, known := e.fixAlertPR(ctx, w)
	switch {
	case !known:
		return s.leave("magnum's registry cannot be read"), true
	case !open:
		return s.leave("the PR is not open in magnum's registry"), true
	case l.RaisedHere(pr, attention.KindFix):
		return s.leave("magnum's row still holds the raise's attention"), true
	}
	v, ok := readOpenFile(e.openPath(w))
	r := l.Read
	switch {
	case !ok:
		return s.leave("the look has no verdict on the PR"), true
	case v.Head != pr.HeadSHA:
		return s.leave(fmt.Sprintf("the look's verdict is of %s, not of the PR's head %s", textx.ShortSHA(v.Head), textx.ShortSHA(pr.HeadSHA))), true
	case v.Verdict != fixwork.OpenIdle || v.Open > 0:
		return s.leave(fmt.Sprintf("the look's verdict on %s is %s with %d open", textx.ShortSHA(v.Head), v.Verdict, v.Open)), true
	case r.At.IsZero() || r.Head != pr.HeadSHA:
		return s.leave("the look's latest read is not of the PR's head"), true
	case r.FailedAt.After(r.At) || len(r.Cut) > 0:
		return s.leave("the look's latest read failed or was cut"), true
	}
	if k := raisedOpen(l, pr.HeadSHA); k != "" {
		return s.leave(k + " is still open in the look's latest read"), true
	}
	s.act = beatLift
	s.facts = fmt.Sprintf("the look raised %s (%q); magnum's row (%s) no longer holds that attention, the look's verdict on %s is idle with "+
		"nothing open, and its read of %s at %s shows none of them open", strings.Join(l.Raised, ", "), textx.Clip(l.RaisedMsg, 120), pr.State,
		textx.ShortSHA(v.Head), textx.ShortSHA(r.Head), r.At.UTC().Format(time.RFC3339))
	s.do = func(ctx context.Context) (string, error) {
		cur, err := e.reg.PRWorkByID(ctx, w.ID)
		if err != nil {
			return "", err
		}
		if !slices.Equal(cur.Ledger.Raised, l.Raised) || cur.Ledger.RaisedMsg != l.RaisedMsg || cur.Ledger.Asked.Waiting() {
			return "", errors.New("the look changed its raise since the check")
		}
		nl := cur.Ledger
		nl.Raised, nl.RaisedMsg = nil, ""
		if err := e.reg.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkIdle}, "", func(u *registry.PRWorkUpdate) { u.Ledger(nl) }); err != nil {
			return "", err
		}
		return "the look's raise is cleared: its alert stops standing and the toasts stop counting it", nil
	}
	return s, true
}

// raisedOpen is the first of l's raised keys that the look's latest read
// (l.Read) of head shows open, "" for none: another reviewer's item the
// look counts as work or needs (fixwork.SortOpen: a handed bot's comment
// or a remark its fixer judged to ask for nothing is not), a thread of
// magnum's (a rebuttal or a skipped finding) the read shows unanswered, or
// the head's conflict.
func raisedOpen(l fixwork.Ledger, head string) string {
	work, needs := fixwork.SortOpen(l.Read.Others, l)
	open := map[string]bool{}
	for _, it := range slices.Concat(work, needs) {
		open[it.Key] = true
	}
	for _, k := range l.Raised {
		root, mine := fixwork.SkippedRoot(k)
		if rest, ok := strings.CutPrefix(k, "mthread:"); ok {
			id, _, _ := strings.Cut(rest, "@")
			n, err := strconv.ParseInt(id, 10, 64)
			root, mine = n, err == nil
		}
		switch {
		case open[k]:
			return k
		case mine && slices.ContainsFunc(l.Read.Mine, func(mt fixwork.MagnumThread) bool { return mt.RootID == root && !mt.Answered }):
			return k
		case strings.HasPrefix(k, "conflict:") && len(openFixConflict(l.Conflict, head).Paths) > 0:
			return k
		}
	}
	return ""
}
