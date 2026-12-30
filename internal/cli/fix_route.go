package cli

// The fix actions on a PR the factory fixes (DECISIONS "The fix actions on
// a PR the factory fixes go to the factory daemon"): `magnum fix` and its
// flags, `magnum merge-parent`, `magnum abort` and `magnum ignore`, and the
// screens' f, F, d, c, P, K and I, which run the same code, read who fixes
// the PR (its owner row, fixwork.KVPRFixOwner) and send the factory
// daemon's request for a PR whose row names the factory (factory.ReqFix,
// ReqFixOff, ReqFixOn, ReqFixDone, ReqFixDecide, ReqFixCI, ReqMergeParent,
// ReqFixStop), magnum's for every other PR, whose paths stay as they were.
// A row that does not parse refuses the action (ruling R3 of T7: a reader
// takes it as magnum's, an action cannot tell where to go). With no factory
// daemon running nothing is queued (ruling R1: as magnum's NeedDaemon
// refuses a fix with no review daemon), checked before the request is
// written, as `magnum factory install` trusts a daemon (factoryDaemonRuns).
// The sender waits for the factory's answer as fixMain waits for magnum's
// and prints it; one that has not come stays queued, says so, and expires
// at the factory's TTL. magnum's own stay magnum's: `--drop-push`,
// `--handover` and `--drained` (the arbiter's), and a `--done` of an
// attention magnum raised itself before the flip (factoryRaised). A
// `--done` of the look's raise goes to neither: the CLI refuses it in the
// look's words (lookRaiseDone). A `--done` of an attention the factory kept
// itself, which magnum's row does not hold (an ineligible PR of a manual
// repository), goes to the factory, with the kept attention as the one you
// saw (factoryKept).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

// daemonFactoryWord is actRequestJSON.Daemon of a request the factory
// daemon answers.
const daemonFactoryWord = "factory"

// factoryRequestTTL is how long a request waits for the factory daemon
// before it fails as expired (the factory's requestTTL), in the words the
// senders say it.
const factoryRequestTTL = "30 minutes"

// errNoFactoryDaemon is a fix action's refusal on a PR the factory fixes
// while no factory daemon runs (ruling R1 of T7): nothing is queued, as
// magnum queues no fix while no review daemon runs.
var errNoFactoryDaemon = errors.New("the factory fixes this PR, and no factory daemon is running: nothing was queued " +
	"(`magnum factory install` loads it)")

// fixOwnerOf reads who fixes PR prID for an action (ruling R3 of T7): factory
// is true when its owner row parses and names the factory; no row, and a
// row of the way back, are magnum's, whose daemon is the arbiter; a row
// that does not parse, or a registry that cannot say, is the error, since
// the action cannot tell which daemon to ask.
func fixOwnerOf(ctx context.Context, st *store.Store, prID int64) (factory bool, err error) {
	if st == nil {
		return false, nil
	}
	raw, found, err := st.GetKV(ctx, fixwork.KVPRFixOwner(prID))
	if err != nil {
		return false, fmt.Errorf("who fixes this PR cannot be read (%w): nothing was sent to either daemon", err)
	}
	if !found {
		return false, nil
	}
	o, err := fixwork.ParseFixOwner(raw)
	if err != nil {
		return false, fmt.Errorf("who fixes this PR cannot be read: its owner row does not parse (%w): nothing was sent to either daemon", err)
	}
	return o.Factory(), nil
}

// fixRouteOf says whether fix action o on PR t goes to the factory daemon:
// it does when the PR's owner row names the factory (fixOwnerOf, whose
// error refuses the action), but for --drop-push, magnum's own record of a
// fixer's push before the flip, and a --done of an attention the factory's
// loop did not raise (factoryRaised); a --done of the look's raise is
// refused (lookRaiseDone). kept is, for a --done that goes to the factory,
// the attention the factory's loop kept itself (factoryKept), which
// magnum's row does not hold: the attention --done lifts, as you saw it.
func fixRouteOf(ctx context.Context, d *actDeps, t actTarget, o fixOpts) (factory bool, kept string, err error) {
	if o.dropPush {
		return false, "", nil
	}
	owned, err := fixOwnerOf(ctx, d.Store, t.PR.ID)
	if err != nil || !owned || !o.done {
		return owned, "", err
	}
	if err := lookRaiseDone(t); err != nil {
		return false, "", err
	}
	loop, _ := factoryLoopOf(ctx, d, t) // a registry or a loop.json that does not read gives no attention: magnum's
	if kept := factoryKept(t, loop); kept != "" {
		return true, kept, nil
	}
	return factoryRaised(t, loop), "", nil
}

// factoryKept is the attention the factory's loop of PR t, which it fixes,
// kept for you itself (factoryread.FixLoop.KeptAttention: held for you with
// it, not lifted), when magnum's row of the PR holds no attention: an
// ineligible PR of a manual repository, whose row takes none of the
// factory's (the factory's fix_manual.go). `magnum fix --done` lifts it at
// the factory, with its message as the one you saw; magnum's daemon would
// say the PR needs nothing of you. "" for none, and while magnum's row
// needs you: that attention is the one --done lifts.
func factoryKept(t actTarget, loop factoryread.FixLoop) string {
	if t.PR.State == store.PRNeedsAttention {
		return ""
	}
	return loop.KeptAttention()
}

// lookRaiseDone is `magnum fix --done`'s refusal on PR t, which the factory
// fixes, of the look's raise: the PR needs you, and its last_error is the
// look's (attention.LookRaise: items fix loops left open on GitHub), which
// the look lifts once GitHub shows each item answered (attention.LookLift),
// never --done. Both daemons refuse it so (the factory's lookRaisedSeen
// whoever's look raised it, the engine's fixDone), but magnum's daemon
// answers its mark of the factory's raise first, in words that send you to
// the factory; the CLI tells the raise by its words alone, so it refuses
// it at once in the look's: whoever's look raised it (the factory's, or
// magnum's own before the flip), with nothing sent to either daemon and no
// daemon needed. nil for any other attention.
func lookRaiseDone(t actTarget) error {
	if t.PR.State != store.PRNeedsAttention || !attention.LookRaise(store.Deref(t.PR.LastError)) {
		return nil
	}
	return fmt.Errorf("it needs you for items fix loops left open on GitHub, which `magnum fix --done` does not take: %s; "+
		"nothing was sent to either daemon", attention.LookLift)
}

// factoryRaised says who raised the attention `magnum fix --done` on PR t,
// which the factory fixes, would lift, loop being the factory's loop of it:
// the factory (true) when the PR's attention (its last_error) is the one
// the factory's loop raised and that still stands (factoryread.FixAttention:
// not lifted, and not refused by magnum, which then kept its own); magnum
// (false) for any other, which is magnum's own from before the flip
// (engine/fix.go lifts it on a PR the factory fixes), for none (magnum says
// the PR needs nothing of you), and when the factory's record of its loop
// cannot be read (the zero loop): magnum's daemon is the arbiter of its PR
// rows, and it refuses an attention its own mark says the factory raised
// (factoryAttentionRefusal), so nothing of the factory's is lifted there.
// The look's raise never comes here, nor an attention the factory kept:
// the CLI refuses the one (lookRaiseDone) and sends the other to the
// factory first (factoryKept).
func factoryRaised(t actTarget, loop factoryread.FixLoop) bool {
	msg := store.Deref(t.PR.LastError)
	if msg == "" {
		return false
	}
	a := loop.Attention
	return a != nil && a.Lifted.IsZero() && a.Refused == "" && fixwork.AttentionMessage(a.Why) == msg
}

// factoryLoopOf is the factory's fix loop of PR t (the zero loop when the
// factory has no work of it); the error is a factory registry that cannot
// be read.
func factoryLoopOf(ctx context.Context, d *actDeps, t actTarget) (factoryread.FixLoop, error) {
	loops, err := readFactoryLoops(ctx, d.Layout, []factoryread.PR{{Repo: t.full(), Number: t.PR.Number}})
	if err != nil {
		return factoryread.FixLoop{}, err
	}
	loop, _ := loops.Of(t.full(), t.PR.Number)
	return loop, nil
}

// factoryDaemonRuns is the pid of the factory daemon as `magnum factory
// install` trusts it (factoryInFlight): the process of its pidfile, which ps
// shows as a factory daemon (controlSys.FactoryPID), whose work record
// (work.json, written as it starts and removed as it stops) names that pid;
// 0 when none runs, or the record names another (a stale pidfile, a
// daemon that stopped). A record that does not read is the error: the
// caller fails closed.
func factoryDaemonRuns(ctx context.Context, l paths.Layout) (int, error) {
	pid, err := controlSys.FactoryPID(ctx, l)
	if err != nil || pid == 0 {
		return 0, err
	}
	rec, ok, err := factory.ReadWork(l)
	switch {
	case err != nil:
		return 0, fmt.Errorf("the factory daemon's record of its work cannot be read: %w", err)
	case !ok || rec.PID != pid:
		return 0, nil
	}
	return pid, nil
}

// factoryRunning is the factory daemon's pid (FactoryRunning, else
// factoryDaemonRuns).
func (d *actDeps) factoryRunning(ctx context.Context) (int, error) {
	if d.FactoryRunning != nil {
		return d.FactoryRunning(ctx)
	}
	return factoryDaemonRuns(ctx, d.Layout)
}

// factoryRegistry is the factory's registry, opened once (freg).
func (d *actDeps) factoryRegistry() (*registry.Registry, error) {
	if d.freg == nil {
		reg, err := openFactoryRegistry(d.Layout)
		if err != nil {
			return nil, err
		}
		d.freg = reg
	}
	return d.freg, nil
}

// factoryOutcome is a request to the factory daemon as the sender last read
// it: the daemon that answered the kick (PID; 0 = none did), why waking it
// failed (KickErr), and how long the sender waited.
type factoryOutcome struct {
	Req     registry.Request
	PID     int
	KickErr error
	Waited  time.Duration
	// Withdrawn says the CLI failed the request itself: no factory daemon
	// answered its wake-up, so nothing ran it and no daemon refused it.
	Withdrawn bool
}

// Pending reports that the factory daemon has not answered yet.
func (o factoryOutcome) Pending() bool { return o.Req.State == registry.RequestPending }

// Failed reports that the factory daemon refused the request.
func (o factoryOutcome) Failed() bool { return o.Req.State == registry.RequestFailed }

// Result is the factory daemon's answer ("" while pending).
func (o factoryOutcome) Result() string { return strings.TrimSpace(o.Req.Result) }

// view is the outcome as --json prints it.
func (o factoryOutcome) view() actRequestJSON {
	return actRequestJSON{ID: o.Req.ID, Kind: o.Req.Kind, State: o.Req.State, Result: o.Req.Result, DaemonPID: o.PID, Daemon: daemonFactoryWord}
}

// printNotes prints a failed wake-up on ew.
func (o factoryOutcome) printNotes(ew io.Writer) {
	if o.KickErr != nil {
		fmt.Fprintf(ew, "magnum: could not wake the factory daemon: %v (it picks request %d up on its next tick)\n", o.KickErr, o.Req.ID)
	}
}

// print renders the outcome: the answer on w, a refusal on ew (exit 1),
// or, unanswered within the wait, that the request stays queued, runs when
// the factory takes it and expires at the factory's TTL (amendment C4 of
// T7c): nothing is withdrawn and nothing is said to be done. label names
// the PR whose status shows what it did.
func (o factoryOutcome) print(w, ew io.Writer, label string) int {
	o.printNotes(ew)
	switch o.Req.State {
	case registry.RequestDone:
		fmt.Fprintln(w, cmp.Or(o.Result(), "done"))
		return 0
	case registry.RequestFailed:
		fmt.Fprintln(ew, o.Result())
		return 1
	}
	fmt.Fprintln(w, o.pendingWords(label))
	return 0
}

// pendingWords say that the factory daemon has not answered the request
// yet: it stays queued, runs when the factory takes it, and expires
// factoryRequestTTL after it was queued.
func (o factoryOutcome) pendingWords(label string) string {
	return fmt.Sprintf("the factory daemon (pid %d) has not answered request %d (%s) within %s: it stays queued and runs when the factory "+
		"takes it, unless it expires %s after it was queued (`magnum status %s` shows what it did)", o.PID, o.Req.ID, o.Req.Kind, o.Waited,
		factoryRequestTTL, label)
}

// sendFactory sends the factory daemon a request of kind with payload for a
// fix action on a PR it fixes, and waits up to wait for its answer (d's
// clock and poll, as magnum's requests wait). A factory daemon must run as
// install trusts it, checked before the request is written (ruling R1,
// amendment C3 of T7c): with none, nothing is queued (errNoFactoryDaemon).
// One that stopped between the check and the kick has the request
// withdrawn, as magnum's NeedDaemon send withdraws its own. The error is
// for a request that was not queued, or stays pending though withdrawn;
// anything else is in the outcome.
func (d *actDeps) sendFactory(ctx context.Context, kind string, payload any, wait time.Duration) (factoryOutcome, error) {
	pid, err := d.factoryRunning(ctx)
	switch {
	case err != nil:
		return factoryOutcome{}, fmt.Errorf("whether a factory daemon runs cannot be read (%w): nothing was queued", err)
	case pid == 0:
		return factoryOutcome{}, errNoFactoryDaemon
	}
	reg, err := d.factoryRegistry()
	if err != nil {
		return factoryOutcome{}, fmt.Errorf("the factory's registry: %w: nothing was queued", err)
	}
	id, err := reg.EnqueueRequest(ctx, kind, payload)
	if err != nil {
		return factoryOutcome{}, fmt.Errorf("queue the factory's %s request: %w", kind, err)
	}
	out := factoryOutcome{Req: registry.Request{ID: id, Kind: kind, State: registry.RequestPending}, Waited: wait}
	if d.factorySent != nil {
		defer func() { d.factorySent(out) }()
	}
	out.PID, out.KickErr = controlSys.FactoryKick(d.Layout)
	if out.PID == 0 { // it stopped since the check: nothing runs it now
		why := factoryWithdrawnWords
		switch err := reg.CompleteRequest(context.WithoutCancel(ctx), id, registry.RequestFailed, why); {
		case err == nil:
			out.Req.State, out.Req.Result, out.Withdrawn = registry.RequestFailed, why, true
			return out, errNoFactoryDaemon
		case errors.Is(err, registry.ErrConflict): // a factory daemon took it meanwhile: its answer
		default:
			return out, fmt.Errorf("request %d may still run when a factory daemon starts: withdrawing it failed: %w", id, err)
		}
	}
	deadline := d.now().Add(wait)
	for {
		q, err := reg.RequestByID(ctx, id)
		if err != nil {
			return out, nil // the outcome says pending
		}
		out.Req = q
		if !out.Pending() || !d.now().Before(deadline) || d.sleep(ctx, d.quickPoll()) != nil {
			return out, nil
		}
	}
}

// factoryFixReq is a fix action as the factory daemon takes it: its kind,
// the payload the action sends, the same request as a dry run that binds
// nothing (the plan a y/N names), and bind, which binds the payload to the
// plan its y/N asked about (nil for a kind whose y binds nothing: a fix,
// off and on, done, a drop).
type factoryFixReq struct {
	kind    string
	payload any
	dry     func() any
	bind    func(*factory.FixAsked)
}

// factoryFixRequest is fix action o on PR pr as the factory daemon takes it,
// seen the attention --done lifts (the PR's last_error). A screen's binding
// (o.factoryAsked) goes on a merge, a CI fix or a decide as the plan named
// it; with none (the terminal, --yes) a decide stays unbound until its y.
func factoryFixRequest(pr factory.PRRef, o fixOpts, seen string) factoryFixReq {
	surface := cmp.Or(o.surface, "cli")
	switch {
	case o.merge:
		p := &factory.MergeParentPayload{PRRef: pr, DryRun: o.dryRun, Drop: o.drop, Surface: surface}
		r := factoryFixReq{kind: factory.ReqMergeParent, payload: p,
			dry: func() any { return factory.MergeParentPayload{PRRef: pr, DryRun: true, Drop: o.drop, Surface: surface} }}
		if !o.drop { // the drop goes alone, never bound (the factory's dropCheck)
			p.Asked, r.bind = o.factoryAsked, func(a *factory.FixAsked) { p.Asked = a }
		}
		return r
	case o.ci:
		p := &factory.FixCIPayload{PRRef: pr, DryRun: o.dryRun, Asked: o.factoryAsked, Surface: surface}
		return factoryFixReq{kind: factory.ReqFixCI, payload: p, bind: func(a *factory.FixAsked) { p.Asked = a },
			dry: func() any { return factory.FixCIPayload{PRRef: pr, DryRun: true, Surface: surface} }}
	case len(o.decisions) > 0:
		ds := make([]factory.FixDecision, 0, len(o.decisions))
		for _, d := range o.decisions { // magnum's {Thread, Text} is the factory's {Thread, Reply}
			ds = append(ds, factory.FixDecision{Thread: d.Thread, Reply: d.Text})
		}
		p := &factory.FixDecidePayload{PRRef: pr, Decide: ds, DryRun: o.dryRun, Asked: o.factoryAsked, Surface: surface}
		return factoryFixReq{kind: factory.ReqFixDecide, payload: p, bind: func(a *factory.FixAsked) { p.Asked = a },
			dry: func() any { return factory.FixDecidePayload{PRRef: pr, Decide: ds, DryRun: true, Surface: surface} }}
	case o.off || o.on:
		kind := factory.ReqFixOn
		if o.off {
			kind = factory.ReqFixOff
		}
		return factoryFixReq{kind: kind, payload: &factory.FixSwitchPayload{PRRef: pr, DryRun: o.dryRun, Surface: surface, Session: o.session}}
	case o.done:
		return factoryFixReq{kind: factory.ReqFixDone, payload: &factory.FixDonePayload{PRRef: pr, Seen: seen, DryRun: o.dryRun, Surface: surface}}
	}
	return factoryFixReq{kind: factory.ReqFix, payload: &factory.FixPayload{PRRef: pr, DryRun: o.dryRun, RecreateDBs: o.recreateDBs, Surface: surface}}
}

// factoryMergeDry is how the words of the factory's plan of a merge of the
// parent start (its mergeParentPlan, heldPlan).
const factoryMergeDry = "would merge the parent of "

// factoryQuestion is the y/N of the factory's plan of a request of kind: a
// merge's and a CI fix's name the plan, as magnum's do
// (mergeParentQuestion, ciFixQuestion); a decide keeps fixConfirm's own
// question, the plan only binding its y ("").
func factoryQuestion(kind string, plan factory.FixPlan) string {
	switch kind {
	case factory.ReqMergeParent:
		return "Merge the parent of " + actClean(strings.TrimPrefix(plan.Text, factoryMergeDry)) + "?"
	case factory.ReqFixCI:
		return "Fix the failed CI of " + actClean(strings.TrimPrefix(plan.Text, engine.CIFixDry)) + "?"
	}
	return ""
}

// factoryFixPlan asks the factory daemon, in a dry run, for the plan of
// request r, for its y/N: a refusal, an answer still pending or one that is
// no plan (a factory too old for it) is the error, and nothing is sent. A
// merge with nothing to merge (factoryNothingToMerge) is the answer, as
// magnum's mergeParentPlan gives it: no plan, and nothing is sent.
func factoryFixPlan(ctx context.Context, ew io.Writer, d *actDeps, r factoryFixReq) (plan factory.FixPlan, answer string, err error) {
	res, err := d.sendFactory(ctx, r.kind, r.dry(), d.Quick)
	if err != nil {
		return factory.FixPlan{}, "", err
	}
	if plan, ok := factory.ParseFixPlan(res.Req.Result); ok && res.Req.State == registry.RequestDone {
		return plan, "", nil
	}
	res.printNotes(ew)
	switch {
	case factoryNothingToMerge(res):
		return factory.FixPlan{}, actClean(res.Result()), nil
	case res.Failed():
		return factory.FixPlan{}, "", errors.New(res.Result())
	case res.Pending():
		return factory.FixPlan{}, "", fmt.Errorf("the factory daemon has not planned it within %s (request %d): ask again later; nothing was sent",
			d.Quick, res.Req.ID)
	}
	return factory.FixPlan{}, "", fmt.Errorf("the factory daemon answered no plan (%s): `magnum factory install` restarts it on this build; "+
		"nothing was sent", actClean(res.Result()))
}

// nothingToMerge starts the factory daemon's refusals of a merge of the
// parent that the CLI takes as answers (factoryNothingToMerge).
const nothingToMerge = "nothing to merge: "

// factoryNothingToMerge reports whether res, the factory daemon's answer,
// is its refusal of a merge of the parent whose head has what the merge
// would bring, the only answers of the factory's that start so: "nothing
// to merge: <ref> has the tip of <base> already" (its mergePlan), or
// "nothing to merge: <the merge it held> is on GitHub already …" (its
// heldOnGitHub). Magnum's daemon answers both as done, so the CLI takes
// them as answers too: their words on stdout, exit 0. A refusal that only
// ends in the words, "<ref> is not open (GitHub …): nothing to merge",
// stays a refusal (exit 1), as magnum's prepareMerge refuses a PR that is
// not open.
func factoryNothingToMerge(res factoryOutcome) bool {
	return strings.HasPrefix(res.Result(), nothingToMerge)
}

// factoryFixMain is fixMain for PR t, which the factory fixes (fixRouteOf):
// the same flags, questions and refusals, its request the factory daemon's
// (factoryFixRequest), seen the attention --done lifts. On a terminal a
// merge, a CI fix and a decide ask y/N on the factory's plan, asked in a
// dry run first, and y sends the request bound to it (the plan's own Ref
// and Kind with it, which the factory checks: askedFor); --yes and a
// script bind nothing. A dry run, and the answer to any request of a
// factory run with --dry-run, prints the plan's words. --wait follows the
// factory's loop from the factory's records (factoryFollow), never from
// magnum's, which say nothing of it; a fix the factory holds in line says
// when it starts instead (fixHeldForRestart).
func factoryFixMain(ctx context.Context, c *Context, d *actDeps, t actTarget, label string, o fixOpts, out fixJSON, seen string) int {
	r := factoryFixRequest(factory.PRRef{Repo: t.full(), Number: t.PR.Number}, o, seen)
	if o.dryRun {
		out.FactoryPayload = r.payload
		b, _ := json.Marshal(r.payload)
		changed := "nothing is changed"
		if o.ci {
			changed = "nothing starts"
		}
		fmt.Fprintf(fixProgress(c, o), "dry run: the factory daemon is asked what would happen (request %s %s); %s\n", r.kind, b, changed)
	}
	question := ""
	if o.drop {
		question = fmt.Sprintf("Drop the merge of the parent the factory holds for your y on %s (nothing is pushed)?", label)
	}
	if r.bind != nil && fixAsks(d, o) && !o.json { // the y/N names the factory's plan, and binds the request to it
		plan, answer, err := factoryFixPlan(ctx, c.Stderr, d, r)
		if err != nil {
			return fixFail(c, o, out, fmt.Errorf("%s: %w", label, err))
		}
		if answer != "" { // nothing to merge, said as an answer
			fmt.Fprintln(c.Stdout, answer)
			return 0
		}
		question = factoryQuestion(r.kind, plan)
		r.bind(&plan.Asked)
	}
	_, login := factoryFixer(d.Cfg, t.full())
	if code, ok := fixConfirm(ctx, c, d, label, cmp.Or(login, "you"), question, o); !ok {
		return code
	}
	// --wait follows the loop from the factory's events after the newest
	// one before the request: what the request starts comes after it. A
	// registry that does not read leaves the cursor at its start; only an
	// end after the loop came to rest ends it (factoryEndOf).
	start, cursor := d.now(), int64(0)
	if o.wait && !o.dryRun {
		cursor, _ = factoryread.LastEvent(ctx, d.Layout)
	}
	res, err := d.sendFactory(ctx, r.kind, r.payload, d.Quick)
	if err != nil {
		return fixFail(c, o, out, fmt.Errorf("%s: %w", label, err))
	}
	rv := res.view()
	out.Request = &rv
	nothing := factoryNothingToMerge(res) // an answer, as magnum's: nothing starts
	if res.Failed() && !nothing {
		res.printNotes(c.Stderr)
		return fixFail(c, o, out, errors.New(res.Result()))
	}
	plan, planned := factory.ParseFixPlan(res.Req.Result)
	if planned = planned && !res.Pending(); planned {
		out.FactoryPlan, rv.Result = &plan, plan.Text
	}
	if !o.json {
		switch {
		case planned:
			res.printNotes(c.Stderr)
			fmt.Fprintln(c.Stdout, actClean(plan.Text))
		case nothing:
			res.printNotes(c.Stderr)
			fmt.Fprintln(c.Stdout, actClean(res.Result()))
		default:
			res.print(c.Stdout, c.Stderr, label)
		}
	}
	if o.wait && !o.dryRun && !planned && !nothing && !res.Pending() && !fixHeldForRestart(ctx, c, d, t, label, o) {
		return factoryFollow(ctx, c, d, t, label, cursor, start, o, out)
	}
	if o.json {
		if pr, err := d.Store.PRByID(ctx, t.PR.ID); err == nil {
			out.State = pr.State
		}
		_ = writeJSON(c.Stdout, out)
	}
	return 0
}

// factoryLoopTarget says whether the factory's fix loop of a PR it fixes is
// a target of `magnum abort` and `magnum ignore` (ruling R4 of T7,
// amendment C1 of T7c): any phase but idle (at work, waiting for its
// re-review, its next cycle or a held fix in line, held for you), a loop
// record that does not read (Unread: the factory's stop clears it in any
// phase, so FixBad's "`magnum abort` clears it" holds), and a factory
// registry that cannot be read (lerr: only the factory can tell, and its
// stop of no loop changes nothing).
func factoryLoopTarget(loop factoryread.FixLoop, lerr error) bool {
	return lerr != nil || loop.Unread != "" || loop.Phase != "" && loop.Phase != registry.PRWorkIdle
}

// stopFactoryJSON is what `magnum abort --json` and `magnum ignore --json`
// print for a PR whose factory loop they stop: each request sent, the
// factory's first, and why the command failed.
type stopFactoryJSON struct {
	PR       string           `json:"pr"`
	Requests []actRequestJSON `json:"requests"`
	Error    string           `json:"error,omitempty"`
}

// stopFactoryLoop is stopMain for PR t, which the factory fixes and whose
// loop is a target (factoryLoopTarget), in two halves that are never a
// silent half (ruling R4 of T7): the factory's stop of its loop
// (factory.ReqFixStop, which also takes back the re-review it forced)
// first, since it is the half that can fail (no factory daemon, its
// refusal), then magnum's own request: an ignore's always (it mutes, parks
// and frees the PR, and stops no loop of the factory's), an abort's only
// for a round of magnum's in flight that is not the loop's re-review
// (round). When the factory's half does not happen nothing of magnum's is
// sent, and the command says so; when magnum's half does not happen after
// the factory's stop, it says that the loop is stopped and the PR not
// ignored or aborted, and how to finish it. Either way it exits 1.
func stopFactoryLoop(ctx context.Context, c *Context, d *actDeps, k stopKind, t actTarget, label string, round bool, o stopOpts) int {
	out := stopFactoryJSON{PR: label, Requests: []actRequestJSON{}}
	fail := func(err error) int {
		if o.json {
			out.Error = err.Error()
			_ = writeJSON(c.Stdout, out)
			return 1
		}
		return cmdFail(c, k.name, err)
	}
	magnumToo := !k.running || round
	notSent := ""
	if magnumToo {
		notSent = fmt.Sprintf("; magnum's %s of %s was not sent", k.name, label)
	}
	res, err := d.sendFactory(ctx, factory.ReqFixStop, factory.FixStopPayload{PRRef: factory.PRRef{Repo: t.full(), Number: t.PR.Number},
		Surface: cmp.Or(o.surface, "cli")}, o.timeout)
	if err != nil {
		return fail(fmt.Errorf("the factory's fix loop of %s was not stopped: %w%s", label, err, notSent))
	}
	out.Requests = append(out.Requests, res.view())
	if !o.json {
		fmt.Fprintf(c.Stderr, "asked the factory daemon (pid %d) to stop the fix loop of %s (request %d)…\n", res.PID, label, res.Req.ID)
		res.printNotes(c.Stderr)
	}
	switch {
	case res.Failed():
		return fail(fmt.Errorf("the factory did not stop the fix loop of %s: %s%s%s", label, res.Result(), notSent, fixOffWayOut(res, label)))
	case res.Pending():
		return fail(fmt.Errorf("%s%s", res.pendingWords(label), notSent))
	}
	if !o.json {
		fmt.Fprintln(c.Stdout, cmp.Or(res.Result(), "done"))
	}
	if !magnumToo {
		if o.json {
			_ = writeJSON(c.Stdout, out)
		}
		return 0
	}
	code, view, why := stopMagnum(ctx, c, d, k, t, label, o, true)
	if view != nil {
		out.Requests = append(out.Requests, *view)
	}
	if code != 0 {
		return fail(fmt.Errorf("the factory's fix loop of %s is stopped, but magnum's %s of it did not happen (%s): `magnum %s %s` again "+
			"finishes it", label, k.name, why, k.name, label))
	}
	if o.json {
		_ = writeJSON(c.Stdout, out)
	}
	return 0
}

// fixOffWayOut is the way out of the factory's refusal of its stop while
// [factory] fix is off (P3-3 of T7c's review, amendment N3 of T7d): told by
// factory.FixOffRefusal's words alone, so a factory of another build, whose
// words differ, gets the plain refusal. Its loop stays as it is until fix
// is on, and magnum's half is not sent either: magnum's ignore alone would
// leave the factory's queued fix, or its next cycle, to start on the PR
// magnum ignored once fix is on (the factory's start reads no mute), and a
// loop in reviewing to wait on its re-review, which runs on a muted PR. So
// `magnum mute` stops magnum's reviews now, and ignore or abort works once
// fix is on. "" for any other refusal.
func fixOffWayOut(res factoryOutcome, label string) string {
	if res.Result() != factory.FixOffRefusal {
		return ""
	}
	return fmt.Sprintf("; `magnum mute %s` stops magnum's reviews now; `magnum ignore %s` (or abort) works once [factory] fix is on", label, label)
}

// abortsRound says whether `magnum abort` on PR t, which the factory fixes
// and whose loop is a target, also sends magnum's abort: a round of
// magnum's in flight or in line (abortable) that is not the loop's own
// re-review, which the factory's stop takes back itself (a loop in phase
// reviewing waits for it).
func abortsRound(t actTarget, loop factoryread.FixLoop) bool {
	return slices.Contains(abortable, t.PR.State) && loop.Phase != registry.PRWorkReviewing
}
