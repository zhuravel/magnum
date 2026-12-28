package cli

// The actions the status dashboard and the PR board share: both screens'
// keys run the act commands' own code paths.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// screenActions runs the keys of the dashboard and the PR board through the
// act commands' code paths (reviewMain, openMain, targetMain, stopMain,
// fixMain, attentionMain). What they print is captured and returned as text,
// with the daemon requests they queued: nothing may write to the terminal
// while the screen owns it. The act dependencies are built on the first action.
type screenActions struct {
	mu   sync.Mutex // one action at a time
	c    *Context   // the caller's Context printing into all and errs
	all  actCapture // stdout and stderr, in order
	errs actCapture // stderr only
	d    *actDeps
	sent []tui.Request // the requests the action in flight queued
	// fsent are the requests the action in flight sent the factory daemon
	// (a fix action on a PR it fixes: fix_route.go), as last read: the
	// sender waited for each, so the screens follow none of them.
	fsent []registry.Request
	// withdrawn are the requests of sent and fsent the CLI failed itself, no
	// daemon answering its wake-up (reqOutcome.Withdrawn,
	// factoryOutcome.Withdrawn): no daemon refused them.
	withdrawn map[askRef]bool
	// retired are the act deps a move of magnum's panes replaced (deps):
	// a reader that took them before (Runtime, daemonState) may still use
	// them, so they close with the screens.
	retired []*actDeps

	stMu sync.Mutex
	st   *store.Store // the registry the actions queue into, once built
}

var _ tui.DashboardActions = (*screenActions)(nil)

func newScreenActions(c *Context) *screenActions {
	s := &screenActions{}
	cc := *c
	cc.Stdout, cc.Stderr = &s.all, io.MultiWriter(&s.all, &s.errs)
	s.c = &cc
	return s
}

// Close releases the act dependencies.
func (s *screenActions) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var errs []error
	for _, d := range append(s.retired, s.d) {
		errs = append(errs, d.Close())
	}
	s.retired = nil
	return errors.Join(errs...)
}

// deps are the act dependencies, built on the first use and again once the
// daemon moved magnum's panes to another herdr session (panesMoved):
// the App's clients, the focus and the reveal follow the panes where the
// registry records them now, as a command run now would.
func (s *screenActions) deps() (*actDeps, error) {
	if s.d != nil {
		if !panesMoved(context.Background(), s.d.Store, s.d.Binding) {
			return s.d, nil
		}
	}
	d, err := actNewDeps(s.c, actFull)
	if err != nil {
		return nil, err
	}
	if s.d != nil {
		s.retired = append(s.retired, s.d)
	}
	// The screen owns the terminal: no prompt, confirmation or key wait.
	d.Stdin, d.in, d.StdinTTY, d.StdoutTTY = strings.NewReader(""), nil, false, false
	d.sent = func(o reqOutcome) { // under s.mu, as the action runs
		s.sent = append(s.sent, screenRequest(o.Req))
		s.withdraw(tui.AskMagnum, o.Req.ID, o.Withdrawn)
	}
	d.factorySent = func(o factoryOutcome) {
		s.fsent = append(s.fsent, o.Req)
		s.withdraw(tui.AskFactory, o.Req.ID, o.Withdrawn)
	}
	s.d = d
	s.stMu.Lock()
	s.st = d.Store
	s.stMu.Unlock()
	return d, nil
}

// askRef names a request at a daemon (tui.AskMagnum, tui.AskFactory).
type askRef struct {
	daemon string
	id     int64
}

// withdraw notes request id of daemon as one the CLI withdrew itself, when
// it is.
func (s *screenActions) withdraw(daemon string, id int64, withdrawn bool) {
	if !withdrawn {
		return
	}
	if s.withdrawn == nil {
		s.withdrawn = map[askRef]bool{}
	}
	s.withdrawn[askRef{daemon, id}] = true
}

// screenRequest is a request as the screens follow it.
func screenRequest(q store.Request) tui.Request {
	return tui.Request{ID: q.ID, Kind: q.Kind, State: q.State, Result: strings.TrimSpace(store.Deref(q.Result))}
}

// Requests re-reads the requests the screens follow. It does not wait for
// the action in flight: that one may wait half a minute for its own answer.
func (s *screenActions) Requests(ctx context.Context, ids []int64) ([]tui.Request, error) {
	s.stMu.Lock()
	st := s.st
	s.stMu.Unlock()
	switch {
	case len(ids) == 0:
		return nil, nil
	case st == nil: // no action opened the registry: say so rather than call the requests gone
		return nil, errors.New("the registry is not open yet")
	}
	out := make([]tui.Request, 0, len(ids))
	for _, id := range ids {
		q, err := st.RequestByID(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound):
			continue
		case err != nil:
			return out, err
		}
		out = append(out, screenRequest(q))
	}
	return out, nil
}

// do runs one command body and returns everything it printed (the footer
// shows the last line, the action log all of it) with the requests it
// queued; a failure's error is its last stderr line, without the
// "magnum <cmd>: " prefix.
func (s *screenActions) do(ctx context.Context, cmd string, body func(ctx context.Context, c *Context, d *actDeps) int) (tui.ActionResult, error) {
	res, _, err := s.run(ctx, cmd, body)
	return res, err
}

// run is do, which also returns the requests the action sent the factory
// daemon (fsent), as last read: a plan's answer is in them.
func (s *screenActions) run(ctx context.Context, cmd string, body func(ctx context.Context, c *Context, d *actDeps) int) (tui.ActionResult,
	[]registry.Request, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.deps()
	if err != nil {
		return tui.ActionResult{}, nil, err
	}
	s.all.take()
	s.errs.take()
	s.sent, s.fsent, s.withdrawn = nil, nil, nil
	code := body(ctx, s.c, d)
	all, errs := s.all.take(), s.errs.take()
	res, fsent := tui.ActionResult{Text: strings.TrimSpace(all), Requests: s.sent}, s.fsent
	// A daemon refused the action when it answered one of its requests
	// failed: magnum's (Requests say so too) or the factory's, which a fix
	// action routes there (fsent); never one the CLI withdrew itself, which
	// no daemon answered.
	res.Refused = slices.ContainsFunc(s.sent, func(q tui.Request) bool {
		return q.State == tui.RequestFailed && !s.withdrawn[askRef{tui.AskMagnum, q.ID}]
	}) || slices.ContainsFunc(fsent, func(q registry.Request) bool {
		return q.State == registry.RequestFailed && !s.withdrawn[askRef{tui.AskFactory, q.ID}]
	})
	s.sent, s.fsent, s.withdrawn = nil, nil, nil
	if code == 0 {
		return res, fsent, nil
	}
	msg := lastLine(errs)
	if msg == "" {
		msg = lastLine(all)
	}
	if msg == "" {
		msg = fmt.Sprintf("exit status %d", code)
	}
	return res, fsent, errors.New(strings.TrimPrefix(msg, "magnum "+cmd+": "))
}

func (s *screenActions) Open(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.do(ctx, "open", func(ctx context.Context, c *Context, d *actDeps) int {
		return openMain(ctx, c, d, ref, openOpts{timeout: 5 * time.Minute})
	})
}

func (s *screenActions) Review(ctx context.Context, ref string, o tui.ReviewOpts) (tui.ActionResult, error) {
	return s.do(ctx, "review", func(ctx context.Context, c *Context, d *actDeps) int {
		return reviewMain(ctx, c, d, ref, reviewOpts{fresh: o.Fresh, simplify: o.Simplify, replies: o.Replies})
	})
}

// target runs pin, unpin, release, mute or unmute. The dashboard asked
// before a release, so release does not ask again.
func (s *screenActions) target(ctx context.Context, name, ref string) (tui.ActionResult, error) {
	k := targetKindByName(name)
	return s.do(ctx, name, func(ctx context.Context, c *Context, d *actDeps) int {
		return targetMain(ctx, c, d, k, ref, targetOpts{yes: true})
	})
}

func (s *screenActions) Pin(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.target(ctx, "pin", ref)
}

func (s *screenActions) Unpin(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.target(ctx, "unpin", ref)
}

func (s *screenActions) Release(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.target(ctx, "release", ref)
}

func (s *screenActions) Mute(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.target(ctx, "mute", ref)
}

func (s *screenActions) Unmute(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.target(ctx, "unmute", ref)
}

// Snooze holds the PR's automatic reviews for d, as "the board"; the
// screen asked first.
func (s *screenActions) Snooze(ctx context.Context, ref string, d time.Duration) (tui.ActionResult, error) {
	return s.do(ctx, "snooze", func(ctx context.Context, c *Context, deps *actDeps) int {
		return snoozeMain(ctx, c, deps, ref, snoozeOpts{dur: d, by: "the board"})
	})
}

// Unsnooze lifts the PR's snooze; the screen asked first.
func (s *screenActions) Unsnooze(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.do(ctx, "snooze", func(ctx context.Context, c *Context, deps *actDeps) int {
		return snoozeMain(ctx, c, deps, ref, snoozeOpts{off: true, by: "the board"})
	})
}

// Approve posts the reviewer's APPROVE on the reviewed head, as identity as
// ("" = the PR's posting identity); the screen asked first.
func (s *screenActions) Approve(ctx context.Context, ref, as string) (tui.ActionResult, error) {
	return s.do(ctx, "approve", func(ctx context.Context, c *Context, d *actDeps) int {
		return verdictMain(ctx, c, d, "approve", engine.ReqApprove, ref, verdictOpts{as: as})
	})
}

// RequestChanges posts the reviewer's REQUEST_CHANGES on the reviewed head;
// the screen asked first.
func (s *screenActions) RequestChanges(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.do(ctx, "request-changes", func(ctx context.Context, c *Context, d *actDeps) int {
		return verdictMain(ctx, c, d, "request-changes", engine.ReqRequestChanges, ref, verdictOpts{})
	})
}

// Unapprove withdraws the approval magnum posted as the operator and stops
// it approving the PR as them; the screen asked first.
func (s *screenActions) Unapprove(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.do(ctx, "unapprove", func(ctx context.Context, c *Context, d *actDeps) int {
		return unapproveMain(ctx, c, d, ref, unapproveOpts{yes: true})
	})
}

// Fix has the PR's findings fixed as the operator (magnum fix): the daemon
// starts the loop and answers with its first line, and the loop's request goes
// back for the screen to follow, since the screen never waits for a loop; the
// screen asked first.
func (s *screenActions) Fix(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.do(ctx, "fix", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{yes: true, surface: screenSurface})
	})
}

// MergeParentPlan asks the daemon in a dry run what a merge of the PR's
// parent into it as the fixer App's bot would do (magnum merge-parent
// --dry-run) and returns its plan as the result's Ask ("Merge the parent of
// <ref>: magnum merges <base> at <tip> into <branch> as <bot>, with no
// conflict?"), the y/N the screen puts before the merge, and what the plan
// asks about as Parent; an answer that is no plan (nothing to merge) has
// neither, and the words of a daemon from before the plan are the error
// (errMergePlanPredates), as on the command's terminal.
func (s *screenActions) MergeParentPlan(ctx context.Context, ref string) (tui.ActionResult, error) {
	res, fsent, err := s.run(ctx, "merge-parent", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{merge: true, dryRun: true, yes: true, surface: screenSurface})
	})
	if err != nil {
		return res, err
	}
	for _, r := range res.Requests {
		plan, ok := engine.ParseMergePlan(r.Result)
		switch {
		case r.State != tui.RequestDone:
		case ok:
			a := plan.Asked
			res.Ask, res.Parent = mergeParentQuestion(plan), &tui.MergeAsked{Ref: plan.Ref, Head: a.Head, Base: a.Base, Tip: a.Tip,
				Conflicts: a.Conflicts, Merge: a.Merge, At: a.At}
		case mergePlanPredates(r.Result):
			return res, errMergePlanPredates
		}
	}
	if plan, ok := factoryPlanOf(fsent); ok { // a PR the factory fixes: its plan, with its own Ref and Kind
		a := plan.Asked
		res.Ask, res.Parent = factoryQuestion(plan.Kind, plan), &tui.MergeAsked{Ref: a.Ref, Kind: a.Kind, Head: a.Head, Base: a.Base, Tip: a.Tip,
			Conflicts: a.Conflicts, Merge: a.Merge, At: a.At}
	}
	return res, nil
}

// MergeParent merges the PR's parent into it as the fixer App's bot
// (magnum merge-parent), bound to asked, what the plan's question the
// screen asked y/N for named (MergeParentPlan's Parent): the daemon
// refuses the merge when that moved since.
func (s *screenActions) MergeParent(ctx context.Context, ref string, asked tui.MergeAsked) (tui.ActionResult, error) {
	a := engine.MergeAsked{Head: asked.Head, Base: asked.Base, Tip: asked.Tip, Conflicts: asked.Conflicts, Merge: asked.Merge, At: asked.At}
	fa := factory.FixAsked{Ref: asked.Ref, Kind: asked.Kind, Head: asked.Head, Base: asked.Base, Tip: asked.Tip, Conflicts: asked.Conflicts,
		Merge: asked.Merge, At: asked.At}
	return s.do(ctx, "merge-parent", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{merge: true, yes: true, asked: &a, factoryAsked: &fa, surface: screenSurface})
	})
}

// FixCIPlan asks the daemon in a dry run what a CI fix of the PR would do
// (magnum fix --ci --dry-run) and returns its plan as the result's Ask
// ("Fix the failed CI of <ref>: claude-fix fixes required check Completion
// at a1a1a1a (2 failed jobs) in review1 as <login>, CI fix 1 of 3?"), the
// y/N the screen puts before the start, and what the plan asks about as
// CIFix; a refusal (nothing failed, red on the base, the cap) is the
// request's failure, and the words of a daemon from before the plan the
// error (errCIFixPlanPredates).
func (s *screenActions) FixCIPlan(ctx context.Context, ref string) (tui.ActionResult, error) {
	res, fsent, err := s.run(ctx, "fix", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{ci: true, dryRun: true, yes: true, surface: screenSurface})
	})
	if err != nil {
		return res, err
	}
	for _, r := range res.Requests {
		plan, ok := engine.ParseCIFixPlan(r.Result)
		switch {
		case r.State != tui.RequestDone:
		case ok:
			a := plan.Asked
			res.Ask, res.CIFix = ciFixQuestion(plan), &tui.CIFixAsked{Ref: plan.Ref, Head: a.Head, Entries: a.Entries, Count: a.Count, At: a.At}
		default:
			return res, errCIFixPlanPredates
		}
	}
	if plan, ok := factoryPlanOf(fsent); ok { // a PR the factory fixes: its plan, with its own Ref and Kind
		a := plan.Asked
		res.Ask, res.CIFix = factoryQuestion(plan.Kind, plan), &tui.CIFixAsked{Ref: a.Ref, Kind: a.Kind, Head: a.Head, Entries: a.Entries,
			Count: a.Count, At: a.At}
	}
	return res, nil
}

// factoryPlanOf is the factory daemon's plan among the requests an action
// sent it (the dry run it answered), false for none.
func factoryPlanOf(sent []registry.Request) (factory.FixPlan, bool) {
	for _, q := range sent {
		if plan, ok := factory.ParseFixPlan(q.Result); ok && q.State == registry.RequestDone {
			return plan, true
		}
	}
	return factory.FixPlan{}, false
}

// FixCI starts the CI fix of the PR (magnum fix --ci), bound to asked, what
// the plan's question the screen asked y/N for named (FixCIPlan's CIFix):
// the daemon refuses it when that moved since.
func (s *screenActions) FixCI(ctx context.Context, ref string, asked tui.CIFixAsked) (tui.ActionResult, error) {
	a := engine.CIFixAsked{Head: asked.Head, Entries: asked.Entries, Count: asked.Count, At: asked.At}
	fa := factory.FixAsked{Ref: asked.Ref, Kind: asked.Kind, Head: asked.Head, Entries: asked.Entries, Count: asked.Count, At: asked.At}
	return s.do(ctx, "fix", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{ci: true, yes: true, ciAsked: &a, factoryAsked: &fa, surface: screenSurface})
	})
}

// FixDecidePlan asks the daemon that fixes the PR, in a dry run, what
// `magnum fix --decide` with replies (in their order) would do, as the
// factory screen's call card plans their post: its plan's words as the
// result's Ask, the y/N the screen puts before the post ("Reply in 2 threads
// as zhuravel, then start fixing …?": the plan's own words, "dry run: would
// " of magnum's or "would " of the factory's cut, the first letter put up),
// and, for a PR the factory fixes, what the plan binds the post to (Decide:
// its Ref, Kind, head, threads and time, as the factory gave them; the CLI
// fills none). Magnum's plan binds nothing, as on the terminal. A refusal
// is the error; an answer that is no plan too: the factory's ("answered
// no plan …"), or magnum's of a daemon from before the
// plan's words (errDecidePlanPredates), or its dry run of a fix it would
// hold, which posts nothing (its words).
func (s *screenActions) FixDecidePlan(ctx context.Context, ref string, replies []tui.CallReply) (tui.ActionResult, error) {
	res, fsent, err := s.run(ctx, "fix", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{decisions: decisionsOf(replies), dryRun: true, yes: true, surface: screenSurface})
	})
	if err != nil {
		return res, err
	}
	if plan, ok := factoryPlanOf(fsent); ok { // a PR the factory fixes: its plan, with its own Ref and Kind
		a := plan.Asked
		res.Ask = decideQuestion(strings.TrimPrefix(actClean(plan.Text), factoryDecideDry))
		res.Decide = &tui.DecideAsked{Ref: a.Ref, Kind: a.Kind, Head: a.Head, Threads: a.Threads, At: a.At}
		return res, nil
	}
	for _, q := range fsent {
		if q.State == registry.RequestDone {
			return res, fmt.Errorf("the factory daemon answered no plan (%s): `magnum factory install` restarts it on this build; nothing was sent",
				actClean(strings.TrimSpace(q.Result)))
		}
	}
	for _, r := range res.Requests {
		switch {
		case r.State != tui.RequestDone:
		case strings.HasPrefix(r.Result, decideDry):
			res.Ask = decideQuestion(strings.TrimPrefix(actClean(r.Result), magnumWould))
		case strings.HasPrefix(r.Result, decideHeldDry):
			return res, fmt.Errorf("magnum holds the fix rather than post your replies now (%s); nothing was posted", actClean(r.Result))
		default:
			return res, errDecidePlanPredates
		}
	}
	return res, nil
}

// FixDecide posts the replies (magnum fix --decide), the same ones in the
// same order as their plan, as you in their threads, and has the fixer
// build them; asked is the factory's plan the screen's y/N named
// (FixDecidePlan's Decide), which the factory checks again (its threads,
// head and time; askedFor its Ref and Kind), nil for magnum's, which binds
// nothing. The screen asked first.
func (s *screenActions) FixDecide(ctx context.Context, ref string, replies []tui.CallReply, asked *tui.DecideAsked) (tui.ActionResult, error) {
	o := fixOpts{decisions: decisionsOf(replies), yes: true, surface: screenSurface}
	if asked != nil {
		o.factoryAsked = &factory.FixAsked{Ref: asked.Ref, Kind: asked.Kind, Head: asked.Head, Threads: asked.Threads, At: asked.At}
	}
	return s.do(ctx, "fix", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, o)
	})
}

// decisionsOf are a call card's replies as `magnum fix --decide` takes them.
func decisionsOf(replies []tui.CallReply) []engine.FixDecision {
	out := make([]engine.FixDecision, len(replies))
	for i, r := range replies {
		out[i] = engine.FixDecision{Thread: r.Thread, Text: r.Text}
	}
	return out
}

// The words a decide's plan starts with: magnum's dry run (decideDry, the
// plan; decideHeldDry, a fix it would hold, which posts nothing, after
// magnumWould) and the factory's (factoryDecideDry, its FixPlan's text).
const (
	magnumWould      = "dry run: would "
	decideDry        = magnumWould + "reply in "
	decideHeldDry    = magnumWould + "hold "
	factoryDecideDry = "would "
)

// decideQuestion is the y/N of a decide's plan, its words after "would":
// "Reply in 2 threads as zhuravel, then start fixing …?".
func decideQuestion(words string) string {
	words = strings.TrimSuffix(strings.TrimSpace(words), ".")
	r, n := utf8.DecodeRuneInString(words)
	return string(unicode.ToUpper(r)) + words[n:] + "?"
}

// errDecidePlanPredates refuses the answer to a dry run of `magnum fix
// --decide` that is no plan of the replies: a daemon from before the
// plan's words, which binds nothing it names.
var errDecidePlanPredates = errors.New("this daemon predates the plan of your replies: restart it (`magnum daemon-restart`), then ask again; nothing was posted")

// FixOff takes the PR out of autofix (off) or puts it back (magnum fix --off
// and --on); the screen asked first.
func (s *screenActions) FixOff(ctx context.Context, ref string, off bool) (tui.ActionResult, error) {
	return s.do(ctx, "fix", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{yes: true, off: off, on: !off, surface: screenSurface})
	})
}

// FixDone says that the operator did what the PR's fix loop left them
// (magnum fix --done, with seen, the digest of the attention the row showed,
// PRBoardRow.AttentionSum, as the one they saw: one that changed since is
// refused): the PR goes back to reviewed with no review; the screen asked
// first.
func (s *screenActions) FixDone(ctx context.Context, ref, seen string) (tui.ActionResult, error) {
	return s.do(ctx, "fix", func(ctx context.Context, c *Context, d *actDeps) int {
		return fixMain(ctx, c, d, ref, fixOpts{yes: true, done: true, seenSum: &seen, surface: screenSurface})
	})
}

// OpenWhiteboard opens the PR's whiteboard in Whiteboard Desktop (magnum
// whiteboard --open); the screen asked first, and refused a row without one.
func (s *screenActions) OpenWhiteboard(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.do(ctx, "whiteboard", func(ctx context.Context, c *Context, d *actDeps) int {
		return whiteboardMain(ctx, c, d, ref, whiteboardOpts{open: true, yes: true})
	})
}

// Star stars the PR (on) or unstars it (magnum star [--off]) as "the
// board": the screen asks nothing, since the same key undoes it.
func (s *screenActions) Star(ctx context.Context, ref string, on bool) (tui.ActionResult, error) {
	return s.do(ctx, "star", func(ctx context.Context, c *Context, d *actDeps) int {
		return starMain(ctx, c, d, ref, starOpts{off: !on, by: "the board"})
	})
}

// Abort kills the PR's running review; the screen asked first.
func (s *screenActions) Abort(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.stop(ctx, stopAbort, ref)
}

// Ignore aborts, mutes and frees the PR; the screen asked first.
func (s *screenActions) Ignore(ctx context.Context, ref string) (tui.ActionResult, error) {
	return s.stop(ctx, stopIgnore, ref)
}

func (s *screenActions) stop(ctx context.Context, k stopKind, ref string) (tui.ActionResult, error) {
	return s.do(ctx, k.name, func(ctx context.Context, c *Context, d *actDeps) int {
		return stopMain(ctx, c, d, k, ref, stopOpts{timeout: stopTimeout, surface: screenSurface})
	})
}

// Attention focuses the pane that needs the user. "nothing needs you" (exit
// 1 for the herdr plugin's toast) is news here, not a failure.
func (s *screenActions) Attention(ctx context.Context) (tui.ActionResult, error) {
	return s.do(ctx, "attention", func(ctx context.Context, c *Context, d *actDeps) int {
		code := attentionMain(ctx, c, d, attentionOpts{})
		if code == 1 && s.errs.empty() {
			return 0
		}
		return code
	})
}

func (s *screenActions) OpenBrowser(ctx context.Context, url string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.deps()
	if err != nil {
		return err
	}
	return actOpenURL(ctx, d.Run, d.Layout, url)
}
