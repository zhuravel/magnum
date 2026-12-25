package factory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/prstatus"
	"github.com/zhuravel/magnum/internal/store"
)

// magnumFlag is magnum's Codex flag of a PR after a refused round of its
// own, with claude-judge as the fallback judge.
var magnumFlag = engine.CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Run: "r-magnum-3", Head: headA, At: t0, By: "round 3",
	Fallback: "claude-judge"}

// flag makes magnum's registry hold f as ref's Codex flag (nil: none).
func (f *fakeMagnum) flag(ref PRRef, flag *engine.CodexFlag) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.flags == nil {
		f.flags = map[PRRef]engine.CodexFlag{}
	}
	if flag == nil {
		delete(f.flags, ref)
		return
	}
	f.flags[ref] = *flag
}

// failFlags makes every read of magnum's flags fail with err (nil: they
// read again).
func (f *fakeMagnum) failFlags(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flagErr = err
}

// failFlagsOf makes every read of magnum's flags that asks for PR ref fail
// with err (nil: it reads again), the other PRs' reads going on.
func (f *fakeMagnum) failFlagsOf(ref PRRef, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.flagErrOf == nil {
		f.flagErrOf = map[PRRef]error{}
	}
	f.flagErrOf[ref] = err
}

// refusedRound is a local round Codex refused: codex-judge's run
// r-local-1, as the round's refusal names it.
func refusedRound(evalrun.LocalCase) evalrun.LocalResult {
	return evalrun.LocalResult{Outcome: pipeline.OutcomeRefused, Refused: config.KindCodex, RefusedRole: "codex-judge", RefusedRun: "r-local-1",
		Error: "codex-judge was refused: this content was flagged for possible cybersecurity risk"}
}

// kindsOf are the agent kinds of a round's roles, by name.
func kindsOf(t *testing.T, cfg *config.Config, roles []string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range roles {
		r, ok := cfg.RoleByNameOrAlias(nil, name)
		if !ok {
			t.Fatalf("the round runs %q, which is no role", name)
		}
		out[name] = r.AgentKind()
	}
	return out
}

// wantNoCodex fails unless round c runs no Codex role and claude-judge
// judges it.
func wantNoCodex(t *testing.T, cfg *config.Config, c evalrun.LocalCase) {
	t.Helper()
	kinds := kindsOf(t, cfg, c.Roles)
	for name, kind := range kinds {
		if kind == config.KindCodex {
			t.Fatalf("the round's roles %v run %s on Codex", c.Roles, name)
		}
	}
	if _, ok := kinds["claude-judge"]; !ok {
		t.Fatalf("the round's roles %v, want claude-judge as its judge", c.Roles)
	}
}

// wantCodex fails unless round c runs the watch's Codex roles.
func wantCodex(t *testing.T, c evalrun.LocalCase) {
	t.Helper()
	if !slices.Contains(c.Roles, "codex-judge") || !slices.Contains(c.Roles, "codex-review") || slices.Contains(c.Roles, "claude-judge") {
		t.Fatalf("the round's roles %v, want the watch's, Codex's among them", c.Roles)
	}
}

// codexFixer makes the factory's fixer run on Codex (a configuration the
// live one is not: fx-fixer is Claude).
func codexFixer(d *Deps) {
	for i := range d.Config.Factory.Roles {
		if d.Config.Factory.Roles[i].Name == config.FactoryFixerRole {
			d.Config.Factory.Roles[i].Kind = config.KindCodex
		}
	}
}

// codexRequests are the codex-flag requests the factory wrote to magnum.
func (r *settleRig) codexRequests() []engine.CodexFlagPayload {
	r.t.Helper()
	r.reqs.mu.Lock()
	defer r.reqs.mu.Unlock()
	var out []engine.CodexFlagPayload
	for _, q := range r.reqs.reqs {
		if q.kind != engine.ReqCodexFlag {
			continue
		}
		var p engine.CodexFlagPayload
		if err := json.Unmarshal([]byte(q.payload), &p); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// alertsOf are the alerts of PR work w.
func (r *settleRig) alertsOf(w registry.PRWork) []registry.Event {
	r.t.Helper()
	return r.eventsWith("alert", workKey(w))
}

// A fix cycle's local round on a PR magnum flagged runs no Codex role, and
// claude-judge (the watch's judge_fallback) judges it in codex-judge's
// place; the round names the PR (LocalCase.PR), so its runner checks the
// flag too. A PR without a flag runs the watch's roles, Codex's among them.
func TestAFlaggedPRsFixRoundRunsNoCodexRole(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.magnum.flag(shopPR, &magnumFlag)
	_, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	calls := r.review.calls()
	if len(calls) != 1 {
		t.Fatalf("local rounds %d, want one", len(calls))
	}
	wantNoCodex(t, r.cfg, calls[0])
	if calls[0].PR != shopPR.Number || calls[0].Repo != shopPR.Repo {
		t.Fatalf("the round names PR %s#%d, want the PR its runner checks", calls[0].Repo, calls[0].PR)
	}
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "found them clean") {
		t.Fatalf("the cycle's later turns %q, want the push after the clean round", conts)
	}

	p := newLocalFixRig(t, cleanRound) // no flag: the watch's roles
	_, prun := p.fixerAtWork(p.fixes, shopPR)
	p.heldTurn(prun, headB)
	if calls := p.review.calls(); len(calls) != 1 {
		t.Fatalf("local rounds %d without a flag, want one", len(calls))
	} else {
		wantCodex(t, calls[0])
	}
}

// A fixer of Codex kind never starts on a flagged PR's work, which no
// non-Codex fixer can take (codex_fallback names none for the fixer): a
// queued fix is dropped, saying the flag, with an alert, and `magnum fix`
// (and so the CI fix, the merge of the parent and autofix, which ask the
// same) is refused naming it; no fixer started.
func TestACodexFixerDoesNotStartOnAFlaggedPR(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	codexFixer(&r.deps)
	r.magnum.flag(shopPR, &magnumFlag)
	r.fixes.handOver(shopPR)
	w := r.queueFix(shopPR, headA)
	r.fixTick()
	if starts := r.rt.fixerStarts(); len(starts) != 0 {
		t.Fatalf("a Codex fixer started on a flagged PR: %+v", starts)
	}
	const words = "no fixer starts: fx-fixer runs on Codex, and example/shop#7 is flagged (Codex flagged · judge claude-judge): " +
		"Codex never works on it again"
	if evs := r.eventsWith("fix.refused", words); len(evs) != 1 {
		t.Fatalf("fix.refused %+v, want the flag named", r.events(0, "fix.refused"))
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Fatalf("the queued fix is %s, want it dropped", got.Phase)
	}
	if alerts := r.alertsOf(w); len(alerts) != 1 || !strings.Contains(alerts[0].Text, "fx-fixer runs on Codex") {
		t.Fatalf("alerts %+v, want one naming the flag", alerts)
	}
	if _, err := r.e.fixQueue(r.ctx, shopPR); err == nil || !strings.Contains(err.Error(), "fx-fixer runs on Codex, and example/shop#7 is flagged") {
		t.Fatalf("magnum fix on the flagged PR = %v, want it refused naming the flag", err)
	}
	if starts := r.rt.fixerStarts(); len(starts) != 0 {
		t.Fatalf("a Codex fixer started on a flagged PR: %+v", starts)
	}
}

// `magnum factory status` names a PR magnum flagged only while no judge of
// another kind reviews it: a fallback judge that refused it too (the flag's
// own fallback is empty) counts as none, whatever the config names.
func TestTheStatusNamesAFlagOnlyWhileNoOtherJudgeReviewsThePR(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	if _, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number); err != nil {
		t.Fatal(err)
	}
	lines := func() []string { return CodexFlagLines(r.ctx, r.e.cfg, r.reg, r.magnum) }
	r.magnum.flag(shopPR, &magnumFlag)
	if got := lines(); len(got) != 0 {
		t.Fatalf("status lines %q for a PR its fallback judge reviews, want none", got)
	}
	held := magnumFlag
	held.Fallback = ""
	r.magnum.flag(shopPR, &held)
	if got, want := lines(), []string{"example/shop#7: Codex flagged · never reviewed again"}; !slices.Equal(got, want) {
		t.Fatalf("status lines %q for a PR nobody reviews, want %q", got, want)
	}
}

// The refusal's words name what keeps Codex off the PR's work and what
// lifts each (a flag whose fallback judge reviews the PR asks for no clear),
// never promising that `magnum codex-flag clear` lifts a mark
// it does not: magnum's flag, which clear lifts; the factory's own mark on
// the PR's work, which goes once magnum's flag reads back (or once you flag
// a PR magnum would not); and the mark never for Codex of a task tied to
// the PR, which stays for good. On a PR whose only source is that task's
// mark, `magnum fix` is refused with the task's words, and none says clear
// lifts it.
func TestARefusalNamesWhatKeepsCodexOffAndWhatLiftsIt(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	codexFixer(&r.deps)
	r.fixes.handOver(shopPR)
	ask := func() string {
		t.Helper()
		_, err := r.e.fixQueue(r.ctx, shopPR)
		if err == nil {
			t.Fatal("magnum fix on a PR Codex is kept off was not refused")
		}
		return err.Error()
	}
	const lead = "fx-fixer runs on Codex, and example/shop#7 is flagged ("

	r.magnum.flag(shopPR, &magnumFlag)
	if got := ask(); !strings.Contains(got, lead+"Codex flagged · judge claude-judge): Codex never works on it again; magnum's flag keeps it off") ||
		strings.Contains(got, "codex-flag clear") {
		t.Fatalf("magnum's flag alone: %q, want it named and no clear asked for: its fallback judge reviews the PR", got)
	}
	held := magnumFlag
	held.Fallback = ""
	r.magnum.flag(shopPR, &held)
	if got := ask(); !strings.Contains(got, lead+"Codex flagged · never reviewed again): Codex never works on it again; magnum's flag keeps it "+
		"off (`magnum codex-flag clear example/shop#7` lifts that flag)") {
		t.Fatalf("magnum's flag with no fallback judge: %q, want it named with the clear that lifts it", got)
	}
	r.magnum.flag(shopPR, nil)

	w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	mark := fixwork.CodexMark{Kind: config.KindCodex, Role: "codex-judge", Run: "r-local-1", Head: headB, At: t0, Request: 101}
	if _, _, err := r.reg.MarkCodex(r.ctx, w.ID, mark); err != nil {
		t.Fatal(err)
	}
	if got := ask(); !strings.Contains(got, lead+"Codex flagged by the factory · judge claude-judge): Codex never works on it again; the "+
		"factory's own mark on the PR's work keeps it off until magnum's flag of the PR reads back") || strings.Contains(got, "clear") {
		t.Fatalf("the factory's mark alone: %q, want it named, with no clear that would lift it", got)
	}
	mark.Refused = "example/shop#7 is not watched"
	if err := r.reg.SetCodexMark(r.ctx, w.ID, &mark); err != nil {
		t.Fatal(err)
	}
	if got := ask(); !strings.Contains(got, "the factory's own mark on the PR's work keeps it off: magnum did not flag the PR (example/shop#7 is "+
		"not watched), and the mark goes once `magnum codex-flag set example/shop#7` flags it") || strings.Contains(got, "clear") {
		t.Fatalf("a mark whose request magnum refused: %q, want the set that lets it go", got)
	}
	if err := r.reg.SetCodexMark(r.ctx, w.ID, nil); err != nil {
		t.Fatal(err)
	}

	task := r.task("PR-99070", registry.TaskPublished, "")
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 7}); err != nil {
		t.Fatal(err)
	}
	if err := r.e.markCodexNever(r.ctx, task, "Codex refused round 2 of the local review"); err != nil {
		t.Fatal(err)
	}
	got := ask()
	if !strings.Contains(got, lead+"Codex flagged by the factory · judge claude-judge): Codex never works on it again; the mark never for "+
		"Codex of PR-99070, a task tied to the PR, keeps it off for good (`magnum codex-flag clear` does not lift it)") {
		t.Fatalf("the task's mark alone: %q, want the task's mark named, kept for good", got)
	}
	if strings.Contains(got, "lifts") {
		t.Fatalf("the task's mark alone: %q promises that something lifts it", got)
	}
}

// The flag fails closed: a flag record that cannot be parsed is a flag (the
// round runs without Codex), and a magnum registry that cannot be read
// holds the round (a wait, said once while it lasts), which runs once the
// read works again.
func TestAnUnparsableFlagCountsAndAnUnreadableRegistryHoldsTheRound(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	unparsable := engine.ParseCodexFlag("{not json")
	r.magnum.flag(shopPR, &unparsable)
	_, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	if calls := r.review.calls(); len(calls) != 1 {
		t.Fatalf("local rounds %d, want one", len(calls))
	} else {
		wantNoCodex(t, r.cfg, calls[0])
	}

	p := newLocalFixRig(t, cleanRound)
	_, prun := p.fixerAtWork(p.fixes, shopPR)
	p.magnum.failFlags(errors.New("database is locked"))
	p.heldTurn(prun, headB)
	p.fixTick()
	if n := len(p.review.calls()); n != 0 {
		t.Fatalf("%d local rounds while magnum's registry cannot say whether the PR is flagged", n)
	}
	if evs := p.eventsWith("fix.waits", "whether Codex flagged example/shop#7 cannot be read"); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the hold said once", p.events(0, "fix.waits"))
	}
	p.magnum.failFlags(nil)
	p.fixTick()
	if calls := p.review.calls(); len(calls) != 1 {
		t.Fatalf("local rounds %d once the flag reads, want one", len(calls))
	} else {
		wantCodex(t, calls[0])
	}
}

// A round of a fix cycle's local review that Codex refused flags the PR at
// once: the factory's mark on the PR's work is written first (in the
// registry, with the refused role, run and head), then magnum is asked to
// flag the PR (by the factory, with the role, run and head), then the
// round runs again without Codex, claude-judge judging, with no alert
// and no needs you, and its clean run sends the fixer to its
// push (DECISIONS "The factory resolves people's reviews", amending CF7).
// The next loop on the PR runs no Codex, before magnum's flag reads back,
// and so does one after a restart, which asks magnum nothing again.
func TestARefusedFixRoundFlagsThePRAndTheNextLoopRunsNoCodex(t *testing.T) {
	r := newLocalFixRig(t, refusedRound, cleanRound)
	var marked bool
	r.reqs.onEnqueue = func(kind string) {
		if kind == engine.ReqCodexFlag {
			w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
			marked = err == nil && w.CodexMark != nil
		}
	}
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.fixTick() // its run again
	if calls := r.review.calls(); len(calls) != 2 {
		t.Fatalf("local rounds %d, want the refused one and its run again", len(calls))
	} else {
		wantCodex(t, calls[0])
		wantNoCodex(t, r.cfg, calls[1])
	}
	if evs := r.eventsWith("fix.local_again", "round 1 of the fix's local review runs again without Codex, which refused it: the PR is flagged"); len(evs) != 1 {
		t.Fatalf("fix.local_again %+v, want the round's run again without Codex", r.events(0, "fix.local_again"))
	}
	if conts := r.continues(); len(conts) != 1 || !strings.Contains(conts[0], "found them clean") {
		t.Fatalf("the cycle's later turns %q, want the push after the clean run again", conts)
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Fatalf("fix.needs_you %+v: the refusal ended the loop", evs)
	}
	m := r.work(w.ID).CodexMark
	if m == nil || m.Kind != config.KindCodex || m.Role != "codex-judge" || m.Run != "r-local-1" || m.Head != headB || m.Request == 0 {
		t.Fatalf("the factory's mark %+v, want codex-judge's refused run r-local-1 at %s with its request", m, headB[:7])
	}
	reqs := r.codexRequests()
	if len(reqs) != 1 || reqs[0].By != "the factory" || reqs[0].Repo != "example/shop" || reqs[0].Number != 7 || reqs[0].Role != "codex-judge" ||
		reqs[0].Run != "r-local-1" || reqs[0].Head != headB || reqs[0].Kind != config.KindCodex || reqs[0].Clear {
		t.Fatalf("codex-flag requests %+v, want one by the factory naming the refused role, run and head", reqs)
	}
	if !marked {
		t.Fatal("magnum was asked to flag the PR before the factory's mark was written")
	}
	alerts := r.alertsOf(w)
	if len(alerts) != 0 {
		t.Fatalf("alerts %+v, want none: the other judge reviews it at once", alerts)
	}
	if _, err := r.e.stopFix(r.ctx, shopPR); err != nil { // you stop it at its push turn: the next loop fixes the review again
		t.Fatal(err)
	}

	r.restart()
	r.tick()
	r.nextLoop() // magnum has not flagged the PR yet: the factory's mark holds
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	calls := r.review.calls()
	if len(calls) != 3 {
		t.Fatalf("local rounds %d, want the next loop's", len(calls))
	}
	wantNoCodex(t, r.cfg, calls[2])
	if reqs := r.codexRequests(); len(reqs) != 1 {
		t.Fatalf("codex-flag requests %+v after a restart and a new loop, want the one", reqs)
	}
}

// The factory's mark lives in the PR work's row, which nothing but the
// mark's own writes touches: it survives the loop's end, a new loop, an
// import of magnum's records (its ledger included), a release of the
// work's checkout and a restart.
func TestTheCodexMarkSurvivesTheLoopsEndANewLoopAnImportAReleaseAndARestart(t *testing.T) {
	r := newLocalFixRig(t, refusedRound, unavailableRound, cleanRound) // its run again does not finish: the loop ends
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.fixTick() // its run again
	want := r.work(w.ID).CodexMark
	if want == nil {
		t.Fatal("no mark after the refused round")
	}
	still := func(what string) {
		t.Helper()
		if got := r.work(w.ID).CodexMark; got == nil || *got != *want {
			t.Fatalf("after %s the mark is %+v, want %+v", what, got, want)
		}
	}
	still("the loop's end")
	r.nextLoop()
	still("a new loop")
	r.fixes.mu.Lock()
	r.fixes.imports[shopPR] = FixImport{Ledger: &fixwork.Ledger{Reviews: []string{"r-review"}, Raised: []string{"rthread:1"}}}
	r.fixes.mu.Unlock()
	if err := r.e.importFix(r.ctx, r.work(w.ID), FixOwned{Ref: shopPR, Owner: fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: t0}}); err != nil {
		t.Fatal(err)
	}
	if l := r.work(w.ID).Ledger; !slices.Contains(l.Raised, "rthread:1") {
		t.Fatalf("the import did not take magnum's ledger: %+v", l)
	}
	still("an import of magnum's records")
	r.e.releaseFix(r.ctx, r.work(w.ID), "", "a test's release")
	still("a release")
	r.restart()
	r.tick()
	still("a restart")
}

// The mark goes once magnum's flag of the PR reads back: magnum's flag
// rules from then on, so `magnum codex-flag clear` lifts both, and the next
// round runs the watch's roles again.
func TestTheCodexMarkDropsWhenMagnumsFlagReadsBack(t *testing.T) {
	r := newLocalFixRig(t, refusedRound, unavailableRound, cleanRound) // its run again does not finish: the loop ends
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.fixTick() // its run again
	if r.work(w.ID).CodexMark == nil {
		t.Fatal("no mark after the refused round")
	}
	r.tick()
	if r.work(w.ID).CodexMark == nil {
		t.Fatal("the mark went before magnum flagged the PR")
	}
	flag := magnumFlag
	flag.By, flag.Role, flag.Run, flag.Head = "the factory", "codex-judge", "r-local-1", headB
	r.magnum.flag(shopPR, &flag)
	r.tick()
	if m := r.work(w.ID).CodexMark; m != nil {
		t.Fatalf("the mark %+v stayed after magnum's flag read back", m)
	}
	if evs := r.eventsWith("fix.codex_mark", "magnum flagged the PR (Codex flagged · judge claude-judge): its flag rules from now on"); len(evs) != 1 {
		t.Fatalf("fix.codex_mark %+v, want the hand-over to magnum's flag said", r.events(0, "fix.codex_mark"))
	}
	r.magnum.flag(shopPR, nil) // `magnum codex-flag clear`
	r.nextLoop()
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	calls := r.review.calls()
	if len(calls) != 3 {
		t.Fatalf("local rounds %d, want the next loop's", len(calls))
	}
	wantCodex(t, calls[2])
}

// One request for each refusal, across a restart: a request that could not
// be written is asked again at a later tick, once, and none after it.
func TestOneCodexFlagRequestPerRefusalAcrossARestart(t *testing.T) {
	r := newLocalFixRig(t, refusedRound)
	r.reqs.mu.Lock()
	r.reqs.err = errors.New("magnum's registry is at schema 40 and this build needs 41")
	r.reqs.mu.Unlock()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	if m := r.work(w.ID).CodexMark; m == nil || m.Request != 0 {
		t.Fatalf("the mark %+v, want one whose request was not written", m)
	}
	r.fixTick()
	if evs := r.eventsWith("fix.codex_mark", "magnum could not be asked to flag the PR"); len(evs) != 1 {
		t.Fatalf("fix.codex_mark %+v, want the failed request said once", r.events(0, "fix.codex_mark"))
	}
	r.reqs.mu.Lock()
	r.reqs.err = nil
	r.reqs.mu.Unlock()
	r.tick()
	if reqs := r.codexRequests(); len(reqs) != 1 {
		t.Fatalf("codex-flag requests %+v, want the one asked again", reqs)
	}
	r.restart()
	for range 3 {
		r.tick()
	}
	if reqs := r.codexRequests(); len(reqs) != 1 {
		t.Fatalf("codex-flag requests %+v after a restart and three ticks, want one", reqs)
	}
	if m := r.work(w.ID).CodexMark; m == nil || m.Request == 0 {
		t.Fatalf("the mark %+v, want its request kept", m)
	}
}

// A request magnum answers with an error keeps the mark, and the work needs
// you, naming it, once.
func TestACodexFlagRequestMagnumRefusedKeepsTheMark(t *testing.T) {
	r := newLocalFixRig(t, refusedRound, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	m := r.work(w.ID).CodexMark
	r.fixes.mu.Lock()
	r.fixes.answers[m.Request] = MagnumAnswer{State: store.RequestFailed, Answer: "talkable/talkable#7 is not watched"}
	r.fixes.mu.Unlock()
	r.tick()
	r.tick()
	got := r.work(w.ID).CodexMark
	if got == nil || !strings.Contains(got.Refused, "is not watched") {
		t.Fatalf("the mark %+v, want it kept with magnum's refusal", got)
	}
	if alerts := r.eventsWith("alert", "magnum did not flag the PR (talkable/talkable#7 is not watched)"); len(alerts) != 1 {
		t.Fatalf("alerts %+v, want magnum's refusal said once", r.events(0, "alert"))
	}
}

// A refused Codex fixer on a PR's work (no task: the event names the work)
// marks the work and asks magnum to flag the PR, as a refused round does.
func TestARefusedCodexFixerMarksTheWorkAndAsksForTheFlag(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	codexFixer(&r.deps)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.rt.mu.Lock()
	r.rt.events = append(r.rt.events, runtime.Event{Kind: runtime.EventRefused, Work: w.ID, Role: config.FactoryFixerRole, RunID: run,
		Reason: "codex: this content was flagged for possible cybersecurity risk"})
	r.rt.mu.Unlock()
	r.e.observe(r.ctx) // the observe pass hands the fixer's refusal to the fix lane
	r.tick()
	m := r.work(w.ID).CodexMark
	if m == nil || m.Kind != config.KindCodex || m.Role != config.FactoryFixerRole || m.Run != run || m.Request == 0 {
		t.Fatalf("the mark %+v, want the refused fixer's", m)
	}
	if reqs := r.codexRequests(); len(reqs) != 1 || reqs[0].Role != config.FactoryFixerRole || reqs[0].Run != run {
		t.Fatalf("codex-flag requests %+v, want one naming the fixer's run", reqs)
	}
}

// The live join: a task's published PR is tied to it by pr_links, and the
// PR's work has no task (pr_work.task_id empty). magnum's flag of the PR
// marks the task never for Codex at the next tick, and the PR's fix round
// runs no Codex; the other way, a task marked never for Codex makes its
// PR's fix round run no Codex, with no flag of magnum's.
func TestTheLiveJoinOfAPublishedTaskAndItsPRsWork(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	task := r.task("PR-99070", registry.TaskPublished, "")
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "Example/Shop", Number: 7}); err != nil {
		t.Fatal(err)
	}
	r.magnum.flag(shopPR, &magnumFlag)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	if w.TaskID != 0 {
		t.Fatalf("the PR's work has task %d, want none (the live shape)", w.TaskID)
	}
	if got := r.reload(task.ID); !got.CodexNever {
		t.Fatal("magnum's flag of the task's PR did not mark the task never for Codex")
	}
	if evs := r.events(task.ID, "codex_never"); len(evs) != 1 || !strings.Contains(strings.ToLower(evs[0].Text), "magnum flagged its pr example/shop#7 (codex flagged") {
		t.Fatalf("codex_never events %+v, want the PR's flag named", evs)
	}
	r.heldTurn(run, headB)
	if calls := r.review.calls(); len(calls) != 1 {
		t.Fatalf("local rounds %d, want one", len(calls))
	} else {
		wantNoCodex(t, r.cfg, calls[0])
	}

	p := newLocalFixRig(t, cleanRound) // the task's mark, no flag of magnum's
	ptask := p.task("PR-99070", registry.TaskPublished, "")
	if err := p.reg.LinkPR(p.ctx, registry.PRLink{TaskID: ptask.ID, Repo: "example/shop", Number: 7}); err != nil {
		t.Fatal(err)
	}
	if err := p.e.markCodexNever(p.ctx, ptask, "Codex refused round 2 of the local review"); err != nil {
		t.Fatal(err)
	}
	_, prun := p.fixerAtWork(p.fixes, shopPR)
	p.heldTurn(prun, headB)
	if calls := p.review.calls(); len(calls) != 1 {
		t.Fatalf("local rounds %d, want one", len(calls))
	} else {
		wantNoCodex(t, p.cfg, calls[0])
	}
}

// A flag that appears while a fix round with a Codex role runs cancels the
// round, which writes nothing and runs again in its cycle without Codex.
func TestAFlagSeenWhileAFixRoundRunsCancelsIt(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	r.review.mu.Lock()
	r.review.block = make(chan struct{})
	r.review.mu.Unlock()
	t.Cleanup(func() {
		r.review.mu.Lock()
		defer r.review.mu.Unlock()
		if r.review.block != nil {
			close(r.review.block)
			r.review.block = nil
		}
	})
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.settleRig.mu.Lock()
	r.head = headB
	r.settleRig.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.tick() // the round launches and waits
	waitFor(t, "the round's review call", func() bool { return len(r.review.calls()) == 1 })
	wantCodex(t, r.review.calls()[0])
	r.magnum.flag(shopPR, &magnumFlag)
	r.tick() // the flag cancels the round, and the tick's lane starts it again without Codex
	if evs := r.eventsWith("fix.local_round", "is cancelled: codex-judge runs on Codex, and example/shop#7 is flagged"); len(evs) != 1 {
		t.Fatalf("fix.local_round %+v, want the round cancelled naming the flag", r.events(0, "fix.local_round"))
	}
	waitFor(t, "the round run again", func() bool { // a tick reads the cancelled round's end, and runs it again
		if len(r.review.calls()) == 2 {
			return true
		}
		r.tick()
		return false
	})
	r.review.mu.Lock()
	close(r.review.block)
	r.review.block = nil
	r.review.mu.Unlock()
	r.fixTick()
	calls := r.review.calls()
	if len(calls) != 2 {
		t.Fatalf("local rounds %d, want the cancelled one run again", len(calls))
	}
	wantNoCodex(t, r.cfg, calls[1])
	if calls[1].Round != calls[0].Round {
		t.Fatalf("the round ran again as round %d, want its cycle's %d", calls[1].Round, calls[0].Round)
	}
	if cs := r.workCycles(w.ID); len(cs) != 1 {
		t.Fatalf("the work's local rounds %+v, want the one cycle", cs)
	}
	// the cancel's run again is the round's one (fix_local.go: offRerun)
	if evs := r.eventsWith("fix.local_again", "round 1 of the fix's local review runs again (cancelled: codex-judge runs on Codex"); len(evs) != 1 {
		t.Errorf("fix.local_again %+v, want the cancel taken as the round's run again", r.events(0, "fix.local_again"))
	}
	if tn := r.turnNow(w.ID); tn.Local == nil || tn.Local.last() == nil || !tn.Local.last().Rerun {
		t.Errorf("the turn's local review %+v, want its round marked as its run again", tn.Local)
	}
}

// The engine gives the runtime its one check of the fixers (New): a fixer
// of Codex kind on a flagged PR's work is refused naming the flag, one of
// Claude passes, and an unreadable flag holds the Codex one (a wait).
func TestTheEngineGuardsTheRuntimesFixers(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	guard := r.rt.fixerGuard()
	if guard == nil {
		t.Fatal("New gave the runtime no check of its fixers")
	}
	w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	codexRole := config.Role{Name: config.FactoryFixerRole, Kind: config.KindCodex, Fix: true}
	claudeRole := config.Role{Name: config.FactoryFixerRole, Kind: config.KindClaude, Fix: true}
	if err := guard(r.ctx, w.ID, codexRole); err != nil {
		t.Fatalf("a Codex fixer on a PR without a flag: %v", err)
	}
	r.magnum.flag(shopPR, &magnumFlag)
	if err := guard(r.ctx, w.ID, codexRole); err == nil || !strings.Contains(err.Error(), "fx-fixer runs on Codex, and example/shop#7 is flagged") {
		t.Fatalf("a Codex fixer on a flagged PR: %v, want it refused naming the flag", err)
	}
	if err := guard(r.ctx, w.ID, claudeRole); err != nil {
		t.Fatalf("a Claude fixer on a Codex-flagged PR: %v", err)
	}
	r.magnum.flag(shopPR, nil)
	r.magnum.failFlags(errors.New("database is locked"))
	var wait *runtime.WaitError
	if err := guard(r.ctx, w.ID, codexRole); !errors.As(err, &wait) {
		t.Fatalf("a Codex fixer while the flag cannot be read: %v, want a wait", err)
	}
}

// No flag word reaches GitHub: the status file of a flagged PR whose loop
// ended on a refusal (magnum's status comment renders it) holds the fixed
// words alone.
func TestTheStatusOfAFlaggedPRsLoopHoldsNoFlagWord(t *testing.T) {
	r := newLocalFixRig(t, refusedRound)
	task := r.task("PR-99070", registry.TaskPublished, "")
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 7, Branch: "zhuravel-PR-99070"}); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("pr_number", 7) }); err != nil {
		t.Fatal(err)
	}
	r.magnum.mu.Lock()
	r.magnum.prs = map[PRRef]PRState{shopPR: {Ref: shopPR, Found: true, DaemonUp: true, GHState: store.GHOpen, Head: headA,
		CodexFlag: magnumFlag.Short()}}
	r.magnum.mu.Unlock()
	_, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.magnum.flag(shopPR, &magnumFlag)
	r.fixTick()
	path, err := prstatus.Path(r.layout, "example", "shop", 7)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the PR's status file: %v", err)
	}
	for _, word := range []string{"Codex", "codex", "flag", "cybersecurity", "refused"} {
		if strings.Contains(string(b), word) {
			t.Fatalf("the PR's status file holds %q: %s", word, b)
		}
	}
}

// The factory screen's PR row names the PR's Codex flag in the board's
// words, and only who reviews the PR while its fallback judge does: magnum's registry's flag (PRStates reads it: a record that does
// not parse counts) on its long form and its help line; a PR without one
// says nothing of it.
func TestTheFactoryScreensPRRowNamesTheCodexFlag(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	head := strings.Repeat("ab", 20)
	flagged := magnumPR(t, st, 7, head, nil)
	unparsed := magnumPR(t, st, 8, head, nil)
	magnumPR(t, st, 9, head, nil)
	b, err := json.Marshal(magnumFlag)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, store.KVPRCodexFlag(flagged.ID), string(b)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, store.KVPRCodexFlag(unparsed.ID), "{not json"); err != nil {
		t.Fatal(err)
	}
	refs := []PRRef{{"example/shop", 7}, {"example/shop", 8}, {"example/shop", 9}}
	views, err := NewMagnum(l, openWatchConfig()).PRStates(ctx, refs)
	if err != nil {
		t.Fatal(err)
	}
	for ref, want := range map[PRRef]string{refs[0]: "Claude reviews this one", refs[1]: "Codex flagged · never reviewed again", refs[2]: ""} {
		v := views[ref]
		if v.CodexFlag != want {
			t.Fatalf("#%d's flag %q, want %q", ref.Number, v.CodexFlag, want)
		}
		w := magnumWait(v, ref.Number, clockOf(openWatchConfig(), time.Now()))
		long := cmp.Or(w.on.Long, w.on.What)
		if (want == "" && strings.Contains(long, "Codex")) || (want != "" && !strings.HasSuffix(long, " · "+want)) {
			t.Fatalf("#%d's row says %q, want the flag %q named last", ref.Number, long, want)
		}
		if want != "" && w.help != "" && !strings.HasSuffix(w.help, " · "+want) {
			t.Fatalf("#%d's help line %q, want the flag named", ref.Number, w.help)
		}
	}
}

// The factory's own mark on a PR's work reads the same on the row: who
// reviews the PR, or, with no judge of another kind, that none does.
func TestTheFactorysMarkReadsAsTheFallbackJudgeOnThePRRow(t *testing.T) {
	cfg := openWatchConfig()
	o := prOff{ref: shopPR, mark: &fixwork.CodexMark{Kind: config.KindCodex}}
	if got := o.rowWords(cfg); got != "Claude reviews this one" {
		t.Errorf("a marked PR with a fallback judge: %q", got)
	}
	if got := o.rowWords(nil); got != "Codex flagged by the factory · no judge of another kind" {
		t.Errorf("a marked PR without one: %q", got)
	}
}

// publishedRound ties review task task to its published PR example/shop#7
// (pr_links and its pr_number, the live shape), so its rounds name the PR.
func (r *reviewRig) publishedRound(task registry.Task) registry.Task {
	r.t.Helper()
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 7}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("pr_number", 7) }); err != nil {
		r.t.Fatal(err)
	}
	return r.reload(task.ID)
}

// markShop writes the factory's own mark (codex-judge's refused run) on
// example/shop#7's work, as a refused fix round does, with no flag of
// magnum's.
func (h *harness) markShop() {
	h.t.Helper()
	w, err := h.reg.EnsurePRWork(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		h.t.Fatal(err)
	}
	m := fixwork.CodexMark{Kind: config.KindCodex, Role: "codex-judge", Run: "r-local-1", Head: headB, At: t0}
	if _, _, err := h.reg.MarkCodex(h.ctx, w.ID, m); err != nil {
		h.t.Fatal(err)
	}
}

// A published task's round of its PR reads every source that keeps a kind
// off the PR's work before it starts, as a fix round does, not magnum's
// flag alone (the runner's): a mark of the factory's on the PR's work that
// lands once the round's roles were chosen (its task not marked yet) holds
// the round at its wait, naming the mark, and no pane starts; the next
// tick marks the task never for Codex, and the round runs without Codex.
func TestAPublishedTasksRoundWaitsOnAMarkOfItsPRsWork(t *testing.T) {
	r := newReviewRig(t, result())
	task, _ := r.reviewTask("PR-12381")
	task = r.publishedRound(task)
	var once sync.Once
	r.magnum.mu.Lock()
	r.magnum.onBusy = func() { once.Do(r.markShop) } // the round's wait, after its roles
	r.magnum.mu.Unlock()
	const words = "the local review's round waits: codex-judge runs on Codex, and example/shop#7 is flagged (Codex flagged by the factory · " +
		"judge claude-judge): Codex never works on it again; the factory's own mark on the PR's work keeps it off until magnum's flag of the " +
		"PR reads back"
	r.run(4, func() bool { return r.reload(task.ID).WaitsWhat == words })
	if got := r.reload(task.ID); got.WaitsWho != waitReview || got.WaitsWhat != words {
		t.Fatalf("the task waits %s: %q, want the round held naming the mark", got.WaitsWho, got.WaitsWhat)
	}
	if calls := r.rv.calls(); len(calls) != 0 {
		t.Fatalf("a round started on the marked PR: %+v", calls)
	}
	if evs := r.events(task.ID, "review"); slices.ContainsFunc(evs, func(ev registry.Event) bool { return ev.Phase == registry.PhaseBegin }) {
		t.Fatalf("review events %+v, want no round begun", evs)
	}
	r.run(6, func() bool { return len(r.rv.calls()) > 0 })
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the mark of the task's PR's work did not mark the task never for Codex")
	}
	calls := r.rv.calls()
	if len(calls) != 1 {
		t.Fatalf("local rounds %d, want the held one run", len(calls))
	}
	wantNoCodex(t, r.cfg, calls[0])
	if calls[0].PR != 7 {
		t.Fatalf("the round names PR %d, want the task's", calls[0].PR)
	}
}

// The last check before a task's round of a real PR starts its panes
// refuses a role of a kind off the PR's work, whatever chose the roles: a
// round launched with Codex roles while the PR's work holds the factory's
// mark (no flag of magnum's, the task not marked) starts no pane, writes
// nothing and runs again in its cycle.
func TestATasksRoundLaunchedWithAKindOffItsPRStartsNoPane(t *testing.T) {
	r := newReviewRig(t, result())
	task, head := r.reviewTask("PR-12382")
	task = r.publishedRound(task)
	r.markShop()
	cy, err := r.reg.BeginCycle(r.ctx, task.ID, head, "")
	if err != nil {
		t.Fatal(err)
	}
	lc := evalrun.LocalCase{HeadSHA: head, Roles: []string{"codex-review", "codex-judge"}, Round: 1, TaskID: task.ID, Repo: "example/shop", PR: 7}
	r.e.launchRound(r.ctx, task, cy, lc, roundJudge{}, roundScope{}, func() {})
	r.e.waitBackground()
	if calls := r.rv.calls(); len(calls) != 0 {
		t.Fatalf("a round of Codex roles started on the marked PR: %+v", calls)
	}
	want := "round 1 (cycle 1) does not start: codex-review runs on Codex, and example/shop#7 is flagged (Codex flagged by the factory"
	evs := r.events(task.ID, "review")
	if !slices.ContainsFunc(evs, func(ev registry.Event) bool {
		return ev.Phase == registry.PhaseFail && strings.HasPrefix(ev.Text, want)
	}) {
		t.Fatalf("review events %+v, want the round refused naming the mark", evs)
	}
	if rd := r.e.roundOf(task.ID); rd == nil || !rd.ended() || !rd.drained {
		t.Fatalf("the round %+v, want it ended as a drain ends one: it runs again", rd)
	}
	if _, ok, err := readRoundResult(r.layout.FactoryTaskDir(task.ID), cy.N); err != nil || ok {
		t.Fatalf("the refused round wrote a result (%v, %v)", ok, err)
	}
}

// A fix round whose roles were chosen before the PR's work was marked (the
// mark lands between the round's choice of roles and its start, before any
// tick's cancel pass) does not start: its last check (roundOff) refuses it
// naming the mark, it writes nothing, and it runs again without Codex.
func TestAFixRoundWhoseRolesPredateAMarkDoesNotStart(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	_, run := r.fixerAtWork(r.fixes, shopPR)
	var once sync.Once
	r.magnum.mu.Lock()
	r.magnum.onBusy = func() { once.Do(r.markShop) } // the round's wait (fixRoundWait), after its roles
	r.magnum.mu.Unlock()
	r.heldTurn(run, headB)
	r.e.waitBackground()
	if evs := r.eventsWith("fix.local_round", "round 1 of the fix's local review does not start: codex-"); len(evs) != 1 {
		t.Fatalf("fix.local_round %+v, want the round refused naming the mark", r.events(0, "fix.local_round"))
	}
	waitFor(t, "the round run again", func() bool {
		if len(r.review.calls()) > 0 {
			return true
		}
		r.tick()
		r.e.waitBackground()
		return false
	})
	calls := r.review.calls()
	if len(calls) != 1 {
		t.Fatalf("local rounds %d, want the refused one run again, once", len(calls))
	}
	wantNoCodex(t, r.cfg, calls[0])
}

// The factory's own mark on a PR's work marks the task tied to the PR never
// for Codex at the next tick by itself, with no flag of magnum's, and so
// does a mark whose request magnum refused.
func TestTheFactorysMarkAloneMarksTheLinkedTask(t *testing.T) {
	for _, refused := range []string{"", "example/shop#7 is not watched"} {
		t.Run(cmp.Or(refused, "asked"), func(t *testing.T) {
			r := newLocalFixRig(t, cleanRound)
			task := r.task("PR-99073", registry.TaskPublished, "")
			if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 7}); err != nil {
				t.Fatal(err)
			}
			w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			m := fixwork.CodexMark{Kind: config.KindCodex, Role: "codex-judge", Run: "r-local-1", Head: headB, At: t0, Request: 101, Refused: refused}
			if _, _, err := r.reg.MarkCodex(r.ctx, w.ID, m); err != nil {
				t.Fatal(err)
			}
			r.tick()
			if !r.reload(task.ID).CodexNever {
				t.Fatal("the factory's mark on the PR's work did not mark its task never for Codex")
			}
			if evs := r.events(task.ID, "codex_never"); len(evs) != 1 || !strings.Contains(evs[0].Text, "the factory marked the work of its PR example/shop#7") {
				t.Fatalf("codex_never events %+v, want the PR's mark named", evs)
			}
		})
	}
}

// magnumFlagsFrom is the rig's fake magnum with its Codex flags read by
// flags: the daemon's reader of a real registry.
type magnumFlagsFrom struct {
	*fakeMagnum
	flags Magnum
}

func (m magnumFlagsFrom) CodexFlags(ctx context.Context, refs []PRRef) (map[PRRef]engine.CodexFlag, error) {
	return m.flags.CodexFlags(ctx, refs)
}

// The daemon's reader of magnum's registry (NewMagnum's CodexFlags) fails
// closed: a read of a PR's flag that fails (here magnum's kv table is gone)
// is an error, never no flag, and the PR's fix round waits for it, said
// once, with no Codex role run.
func TestMagnumsFlagReaderFailsClosedAndTheRoundWaits(t *testing.T) {
	l, st := magnumLayout(t)
	magnumPR(t, st, 7, headA, nil)
	if _, err := st.DB().ExecContext(t.Context(), "DROP TABLE kv"); err != nil {
		t.Fatal(err)
	}
	reader := NewMagnum(l, openWatchConfig())
	if flags, err := reader.CodexFlags(t.Context(), []PRRef{shopPR}); err == nil {
		t.Fatalf("magnum's registry without its kv table read as %v, want an error", flags)
	}
	r := newLocalFixRig(t, cleanRound)
	r.e.d.Magnum = magnumFlagsFrom{fakeMagnum: r.magnum, flags: reader}
	_, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	r.fixTick()
	if n := len(r.review.calls()); n != 0 {
		t.Fatalf("%d local rounds while magnum's registry cannot say whether the PR is flagged", n)
	}
	if evs := r.eventsWith("fix.waits", "whether Codex flagged example/shop#7 cannot be read (magnum's registry: "); len(evs) != 1 {
		t.Fatalf("fix.waits %+v, want the hold said once", r.events(0, "fix.waits"))
	}
}

// A PR work that names its task (pr_work.task_id), that task marked never
// for Codex, runs no Codex on its fix round: the join reads the work's own
// task as well as pr_links, which here hold nothing.
func TestAPRWorksOwnMarkedTaskKeepsCodexOffItsRound(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	task := r.task("PR-99074", registry.TaskPublished, "")
	if err := r.e.markCodexNever(r.ctx, task, "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	w, err := r.reg.EnsurePRWork(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(task.ID) }); err != nil {
		t.Fatal(err)
	}
	_, run := r.fixerAtWork(r.fixes, shopPR)
	if got := r.work(w.ID); got.TaskID != task.ID {
		t.Fatalf("the PR's work names task %d, want %d", got.TaskID, task.ID)
	}
	r.heldTurn(run, headB)
	calls := r.review.calls()
	if len(calls) != 1 {
		t.Fatalf("local rounds %d, want one", len(calls))
	}
	wantNoCodex(t, r.cfg, calls[0])
}

// A second refusal on a PR whose mark stands (the fixer refused after a
// refused round) keeps the first mark, its run and its request, and asks
// magnum nothing again.
func TestASecondRefusalOnAMarkedPRKeepsTheFirstMarkAndAsksNoMore(t *testing.T) {
	r := newLocalFixRig(t, refusedRound, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	first := r.work(w.ID).CodexMark
	if first == nil || first.Run != "r-local-1" || first.Request == 0 {
		t.Fatalf("the first mark %+v, want the refused round's with its request", first)
	}
	r.rt.mu.Lock()
	r.rt.events = append(r.rt.events, runtime.Event{Kind: runtime.EventRefused, Work: w.ID, Role: config.FactoryFixerRole, RunID: "r-fixer-2",
		Reason: "codex: this content was flagged for possible cybersecurity risk"})
	r.rt.mu.Unlock()
	r.e.observe(r.ctx)
	r.tick()
	if got := r.work(w.ID).CodexMark; got == nil || *got != *first {
		t.Fatalf("after a second refusal the mark is %+v, want the first %+v", got, first)
	}
	if reqs := r.codexRequests(); len(reqs) != 1 || reqs[0].Run != "r-local-1" {
		t.Fatalf("codex-flag requests %+v, want the first refusal's alone", reqs)
	}
}

// refuseTask hands the observe pass a Codex refusal of task's stage agent
// fx-cause, run run.
func (h *harness) refuseTask(task registry.Task, run string) {
	h.t.Helper()
	h.rt.mu.Lock()
	h.rt.events = append(h.rt.events, runtime.Event{TaskID: task.ID, Role: "fx-cause", RunID: run, Kind: runtime.EventRefused,
		Reason: "codex: this content was flagged for possible cybersecurity risk"})
	h.rt.mu.Unlock()
	h.e.observe(h.ctx)
}

// codexAsks are the factory's effects that ask magnum to flag a task's PR.
func (h *harness) codexAsks() []registry.Effect {
	h.t.Helper()
	efs, err := h.reg.EffectsOfKind(h.ctx, effectCodexFlag)
	if err != nil {
		h.t.Fatal(err)
	}
	return efs
}

// flagTaken is magnum's answer to a codex-flag request on a PR it knows:
// done (requestCodexFlag), the flag set or the first one standing.
func flagTaken(p engine.CodexFlagPayload) (string, string) {
	return store.RequestDone, fmt.Sprintf("flagged %s#%d: magnum reviews it without Codex from now on, with claude-judge as judge", p.Repo, p.Number)
}

// A Codex refusal of a task's own stage agent marks the task, then asks
// magnum to flag each PR the task is tied to (its pr_links row, and a PR
// work that names it), once for each, by the factory with the refused
// role, run and head, so magnum's own reviews of them never meet Codex
// again. The request's id stays with the task (its effect), so a second
// refusal and a restart ask nothing more; the request raises no alert.
func TestARefusedStageAgentAsksMagnumToFlagEachPROfItsTaskOnce(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	task := r.task("PR-99075", registry.TaskPublished, "")
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("head_sha", headC) }); err != nil {
		t.Fatal(err)
	}
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 7}); err != nil {
		t.Fatal(err)
	}
	other, err := r.reg.EnsurePRWork(r.ctx, "example/shop", 8)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, other.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(task.ID) }); err != nil {
		t.Fatal(err)
	}
	r.reqs.mu.Lock()
	r.reqs.codexFlag = flagTaken
	r.reqs.mu.Unlock()
	r.refuseTask(task, "r-cause-1")
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the refused task is not marked never for Codex")
	}
	reqs := r.codexRequests()
	if len(reqs) != 2 {
		t.Fatalf("codex-flag requests %+v, want one for each of the task's two PRs", reqs)
	}
	for i, n := range []int{7, 8} {
		if q := reqs[i]; q.Repo != "example/shop" || q.Number != n || q.By != "the factory" || q.Kind != config.KindCodex || q.Role != "fx-cause" ||
			q.Run != "r-cause-1" || q.Head != headC || q.Clear {
			t.Fatalf("the request for #%d is %+v, want the factory's naming fx-cause's refused run r-cause-1 at %s", n, q, headC[:7])
		}
	}
	for _, ef := range r.codexAsks() {
		if ef.TaskID != task.ID || ef.State != registry.EffectBegin || !strings.HasPrefix(ef.Result, "magnum request ") {
			t.Fatalf("the request's effect %+v, want the task's, begun with magnum's request id until magnum answers", ef)
		}
	}
	r.tick() // magnum's answers read back
	for _, ef := range r.codexAsks() {
		if ef.TaskID != task.ID || ef.State != registry.EffectOK || !strings.HasPrefix(ef.Result, "magnum request ") {
			t.Fatalf("the request's effect %+v, want the task's, settled with magnum's request id", ef)
		}
	}
	r.refuseTask(task, "r-cause-2")
	r.restart()
	for range 3 {
		r.tick()
	}
	if reqs := r.codexRequests(); len(reqs) != 2 {
		t.Fatalf("codex-flag requests %+v after a second refusal and a restart, want the first two", reqs)
	}
	if alerts := r.events(task.ID, "alert"); len(alerts) != 0 {
		t.Fatalf("alerts %+v, want none: the request raises no alert", alerts)
	}
	evs := r.events(task.ID, "codex_flag")
	if len(evs) != 4 || !strings.Contains(evs[0].Text, "magnum was asked to flag its PR example/shop#7") ||
		evs[2].Phase != registry.PhaseOK || !strings.Contains(evs[2].Text, "magnum took the request to flag example/shop#7") {
		t.Fatalf("codex_flag events %+v, want one for each request and one for each answer", evs)
	}
}

// A task with no PR asks magnum nothing when Codex refuses its agent: it is
// marked never for Codex alone.
func TestARefusedStageAgentOfATaskWithNoPRAsksMagnumNothing(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	task := r.task("PR-99076", registry.TaskActive, "investigate")
	r.refuseTask(task, "r-cause-1")
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the refused task is not marked never for Codex")
	}
	if reqs := r.codexRequests(); len(reqs) != 0 {
		t.Fatalf("codex-flag requests %+v for a task with no PR, want none", reqs)
	}
	if efs := r.codexAsks(); len(efs) != 0 {
		t.Fatalf("effects %+v for a task with no PR, want none", efs)
	}
}

// A refused stage agent of a task marked never for Codex before (its first
// refusal came while it had no PR) and tied to a PR since (a PR work that
// names it) asks magnum to flag that PR at once, by the factory with the
// refused role, run and head: the marked branch of codexRefused asks too,
// not only the first mark, and once per task and PR, so a later refusal
// asks nothing more.
func TestARefusedStageAgentOfAMarkedTaskTiedToAPRSinceAsksMagnumToFlagIt(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	task := r.task("PR-99078", registry.TaskActive, "investigate")
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("head_sha", headC) }); err != nil {
		t.Fatal(err)
	}
	r.refuseTask(task, "r-cause-1")
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the refused task is not marked never for Codex")
	}
	if reqs := r.codexRequests(); len(reqs) != 0 {
		t.Fatalf("codex-flag requests %+v while the task has no PR, want none", reqs)
	}
	w, err := r.reg.EnsurePRWork(r.ctx, "example/shop", 8)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Task(task.ID) }); err != nil {
		t.Fatal(err)
	}
	r.rt.mu.Lock()
	r.rt.events = nil // the first refusal was seen: the runtime hands each event once
	r.rt.mu.Unlock()
	r.refuseTask(task, "r-cause-2")
	reqs := r.codexRequests()
	if len(reqs) != 1 || reqs[0].Repo != "example/shop" || reqs[0].Number != 8 || reqs[0].By != "the factory" || reqs[0].Kind != config.KindCodex ||
		reqs[0].Role != "fx-cause" || reqs[0].Run != "r-cause-2" || reqs[0].Head != headC {
		t.Fatalf("codex-flag requests %+v, want one for example/shop#8 naming fx-cause's refused run r-cause-2 at %s", reqs, headC[:7])
	}
	r.refuseTask(task, "r-cause-3")
	if reqs := r.codexRequests(); len(reqs) != 1 {
		t.Fatalf("codex-flag requests %+v after another refusal, want the one", reqs)
	}
}

// A task's request that cannot be written (magnum's registry refuses it)
// is said once while it fails and goes out at a later tick, once, and
// none after it, across a restart too.
func TestATasksFlagRequestThatCannotBeWrittenGoesOutOnceLater(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	task := r.task("PR-99077", registry.TaskPublished, "")
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: 7}); err != nil {
		t.Fatal(err)
	}
	r.reqs.mu.Lock()
	r.reqs.err = errors.New("magnum's registry is at schema 40 and this build needs 41")
	r.reqs.mu.Unlock()
	r.refuseTask(task, "r-cause-1")
	r.tick()
	if reqs := r.codexRequests(); len(reqs) != 0 {
		t.Fatalf("codex-flag requests %+v while magnum's registry refuses them", reqs)
	}
	if evs := r.events(task.ID, "codex_flag"); len(evs) != 1 || evs[0].Phase != registry.PhaseFail ||
		!strings.Contains(evs[0].Text, "magnum could not be asked to flag example/shop#7") {
		t.Fatalf("codex_flag events %+v, want the failed request said once", evs)
	}
	r.reqs.mu.Lock()
	r.reqs.err = nil
	r.reqs.mu.Unlock()
	r.tick()
	if reqs := r.codexRequests(); len(reqs) != 1 || reqs[0].Role != "fx-cause" || reqs[0].Run != "r-cause-1" {
		t.Fatalf("codex-flag requests %+v, want the one asked again", reqs)
	}
	r.restart()
	for range 3 {
		r.tick()
	}
	if reqs := r.codexRequests(); len(reqs) != 1 {
		t.Fatalf("codex-flag requests %+v after a restart and three ticks, want one", reqs)
	}
}

// A Codex refusal of a published task's local round of its PR asks magnum
// to flag the PR, once, with the refused role, run and head, as a stage
// agent's does.
func TestACodexRefusalInAPublishedTasksRoundAsksMagnumToFlagItsPR(t *testing.T) {
	r := newReviewRig(t, refusedRound, result())
	reqs := &fakeMagnumRequests{}
	r.deps.MagnumRequests, r.e.d.MagnumRequests = reqs, reqs
	task, head := r.reviewTask("PR-12383")
	task = r.publishedRound(task)
	r.run(8, func() bool { return len(r.rv.calls()) >= 2 })
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the task is not Codex-never after a Codex refusal")
	}
	got := reqs.ofKind(engine.ReqCodexFlag)
	if len(got) != 1 {
		t.Fatalf("codex-flag requests %+v, want one", got)
	}
	var p engine.CodexFlagPayload
	if err := json.Unmarshal([]byte(got[0].payload), &p); err != nil {
		t.Fatal(err)
	}
	if p.Repo != "example/shop" || p.Number != 7 || p.By != "the factory" || p.Role != "codex-judge" || p.Run != "r-local-1" || p.Head != head {
		t.Fatalf("the request %+v, want the factory's naming codex-judge's refused run r-local-1 at the round's head", p)
	}
}

// codexFlags are the codex-flag requests the factory wrote to magnum.
func (m *fakeMagnumRequests) codexFlags(t *testing.T) []engine.CodexFlagPayload {
	t.Helper()
	var out []engine.CodexFlagPayload
	for _, q := range m.ofKind(engine.ReqCodexFlag) {
		var p engine.CodexFlagPayload
		if err := json.Unmarshal([]byte(q.payload), &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// notKnown is magnum's answer to a codex-flag request for a PR its poll has
// not recorded yet (app.LookupPR's words).
func notKnown(p engine.CodexFlagPayload) (string, string) {
	return store.RequestFailed, fmt.Sprintf("%s#%d is not in the registry (open PRs appear after the next poll): not found", p.Repo, p.Number)
}

// A task marked never for Codex before it had a PR (Codex refused its local
// round) asks magnum to flag the PR it publishes, at the publish, by the
// factory, at the published head, so magnum's own first round of the PR
// runs no Codex: magnum's answer that it does not know the PR yet (its poll
// records a PR after the publish opened it) sends the request again once
// magnum's registry has the PR, and only then, at the factory's first tick
// after magnum recorded it, inside the push quiet period magnum's first
// round waits from then. Taken, the ask is settled once and for good: no
// tick, refusal or restart asks again, so a later `magnum codex-flag clear`
// stands; the task's own mark stays.
func TestATaskMarkedNeverForCodexAsksMagnumToFlagThePRItPublishes(t *testing.T) {
	r := newReadyRig(t)
	reqs := &fakeMagnumRequests{fixes: newFakeMagnumFixes(r.reg), codexFlag: notKnown}
	for _, d := range []*Deps{&r.deps, &r.e.d} {
		d.MagnumRequests, d.Fixes = reqs, reqs.fixes
	}
	task, head := r.toCard("PR-12389")
	if err := r.e.markCodexNever(r.ctx, task, "Codex refused round 1 of the local review"); err != nil {
		t.Fatal(err)
	}
	if got := reqs.codexFlags(t); len(got) != 0 {
		t.Fatalf("codex-flag requests %+v before the task has a PR, want none", got)
	}
	if q := r.decideOn(task.ID, r.card(task.ID), ChoicePush, "", ""); q.State != registry.RequestDone {
		t.Fatalf("push request %s: %q", q.State, q.Result)
	}
	if got := r.published(task.ID); got.State != registry.TaskPublished || got.PRNumber != 4501 {
		t.Fatalf("task %s waits %q, PR %d; want published as #4501", got.State, got.WaitsWhat, got.PRNumber)
	}
	got := reqs.codexFlags(t)
	if len(got) != 1 || got[0].Repo != "example/shop" || got[0].Number != 4501 || got[0].By != "the factory" || got[0].Kind != config.KindCodex ||
		got[0].Head != head || got[0].Role != "" || got[0].Run != "" || got[0].Clear ||
		!strings.Contains(got[0].Reason, "is marked never for Codex") {
		t.Fatalf("codex-flag requests %+v, want one at the publish: the factory's for example/shop#4501 at %s, naming the task's mark",
			got, short(head))
	}
	if efs := r.codexAsks(); len(efs) != 1 || efs[0].State != registry.EffectBegin || efs[0].Result != "magnum request 100" {
		t.Fatalf("the ask's effects %+v, want one begun with magnum's request", efs)
	}

	// magnum does not know the PR yet: nothing more goes out until its
	// registry has it, said once.
	r.tick()
	r.tick()
	if n := len(reqs.codexFlags(t)); n != 1 {
		t.Fatalf("%d codex-flag requests while magnum's registry lacks the PR, want the publish's alone", n)
	}
	ref := PRRef{Repo: "example/shop", Number: 4501}
	reqs.mu.Lock()
	reqs.codexFlag = flagTaken
	reqs.mu.Unlock()
	r.magnum.setPR(ref, &PRState{Found: true, DaemonUp: true, State: store.PRQueued, Head: head})
	r.tick()
	if got := reqs.codexFlags(t); len(got) != 2 || got[1] != got[0] {
		t.Fatalf("codex-flag requests %+v once magnum has the PR, want the publish's sent again", got)
	}
	r.tick()
	if efs := r.codexAsks(); len(efs) != 1 || efs[0].State != registry.EffectOK || efs[0].Result != "magnum request 101" {
		t.Fatalf("the ask's effects %+v, want it settled with the request magnum took", efs)
	}
	evs := r.events(task.ID, "codex_flag")
	waits := slices.DeleteFunc(slices.Clone(evs), func(e registry.Event) bool { return !strings.Contains(e.Text, "has not flagged") })
	if len(waits) != 1 || !strings.Contains(waits[0].Text, "magnum has not flagged example/shop#4501 yet (magnum request 100: "+
		"example/shop#4501 is not in the registry") {
		t.Fatalf("codex_flag events %+v, want magnum's first answer said once", evs)
	}

	// Taken once and for good: a refusal, a restart and more ticks ask
	// nothing (magnum's flag cleared since stays cleared), and the task's
	// mark stays.
	r.magnum.flag(ref, nil)
	r.refuseTask(task, "r-cause-1")
	r.restart()
	for range 3 {
		r.tick()
	}
	if n := len(reqs.codexFlags(t)); n != 2 {
		t.Fatalf("%d codex-flag requests after a refusal, a restart and three ticks, want the two before", n)
	}
	if !r.reload(task.ID).CodexNever {
		t.Fatal("the task's mark never for Codex went")
	}
}
