package factory

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// qaBugsJSON is a staging QA run's bugs file, as the fixer reads it.
var qaBugsJSON = `{"env":"void","head":"` + headA + `","bugs":[{"class":"check_failed","severity":"P1","check":"A1",` +
	`"path":"/settings/security","state":"signed_in","shot":"/tmp/shot.png","title":"the date shows as a raw timestamp"}]}` + "\n"

// writeQABugs writes the rig's bugs file in a folder of the test's own and
// returns its path.
func writeQABugs(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), QABugsFile)
	if err := os.WriteFile(path, []byte(qaBugsJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// shopWorkOf is the shop PR's fix work in h's registry.
func (h *harness) shopWorkOf() registry.PRWork {
	h.t.Helper()
	w, err := h.reg.PRWorkOf(h.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

// Staging QA's bugs go to the PR's fixer as a QA-only fix: its first cycle
// is queued at the head QA walked, and its fixer starts in the fix prompt's
// QA-only mode, with qa-bugs.json beside its report, the staging env named,
// no other reviewer's items and the plain push line (magnum's re-review
// follows the push), on a head magnum's review found nothing to fix at: the
// bugs are the fix's work, no finding of magnum's. The loop's record keeps
// the QA fix, staging QA asked it, and its ask goes once the loop took it.
func TestAQAFixStartsInQAOnlyModeWithItsBugsFile(t *testing.T) {
	r := newSettleRig(t)
	r.fixes.setFixPR(shopPR, func(pr *FixPR) {
		pr.Review = store.ReviewSummary{RunID: "r-review", SHA: headA, URL: "https://github.com/example/shop/pull/7#pullrequestreview-1",
			Event: "APPROVE", At: t0.Add(-2 * time.Hour)}
	})
	r.fixes.handOver(shopPR)
	r.tick() // the import of the handover
	words, err := r.e.queueQAFix(r.ctx, 0, shopPR, "void", headA, 1, writeQABugs(t))
	if err != nil {
		t.Fatalf("queueQAFix: %v", err)
	}
	if !strings.Contains(words, "a QA fix of staging QA's bugs on void at "+headA[:7]+" is queued (cycle 1 of") {
		t.Fatalf("queueQAFix's words %q", words)
	}
	if w := r.shopWorkOf(); w.Phase != registry.PRWorkQueued || w.Head != headA || w.Cycle != 1 {
		t.Fatalf("the PR work after the hand: %s at %s, cycle %d", w.Phase, w.Head, w.Cycle)
	}
	r.fixTick()
	starts := r.rt.fixerStarts()
	if len(starts) != 1 {
		t.Fatalf("%d fixer starts", len(starts))
	}
	s := starts[0]
	if !s.Input.QAOnly || s.Input.QAEnv != "void" || s.QA != QABugsFile || s.External != "" || s.CI != "" || s.Input.CIOnly ||
		s.Input.PushCommand == "" || strings.Contains(s.Input.PushCommand, "--ci") || s.Input.TakeDefaults {
		t.Fatalf("the QA fix's start: QA-only %v env %q, QA file %q, external %q, CI %q, push %q, defaults %v", s.Input.QAOnly, s.Input.QAEnv,
			s.QA, s.External, s.CI, s.Input.PushCommand, s.Input.TakeDefaults)
	}
	w, run := r.turnOf(r.shopWorkOf().ID)
	if b, err := os.ReadFile(filepath.Join(filepath.Dir(r.reportOf(run)), QABugsFile)); err != nil || string(b) != qaBugsJSON {
		t.Fatalf("the bugs file beside the report: %q, %v", b, err)
	}
	if l := r.loop(w.ID); l.QAHead != headA || l.QAEnv != "void" || l.By != qaFixBy || l.CIHead != "" {
		t.Fatalf("the loop's record %+v, want it a QA fix at %s on void by staging QA", l, headA)
	}
	if _, err := os.Stat(r.e.qaFixPath(w)); !os.IsNotExist(err) {
		t.Fatalf("the QA fix's ask stays after its loop took it: %v", err)
	}
	if evs := r.eventsWith("fix.start", "fixes staging QA's bugs on void"); len(evs) != 1 {
		t.Fatalf("fix.start %+v", r.events(0, "fix.start"))
	}
}

// A QA-only fix whose fixer would run on Codex on a PR Codex never works on
// again (magnum's flag) is refused when staging QA hands it, naming the flag:
// nothing is queued, no ask is kept and no fixer starts.
func TestACodexOffPRGetsNoCodexQAFix(t *testing.T) {
	r := newLocalFixRig(t, cleanRound)
	codexFixer(&r.deps)
	r.magnum.flag(shopPR, &magnumFlag)
	r.fixes.handOver(shopPR)
	r.tick()
	_, err := r.e.queueQAFix(r.ctx, 0, shopPR, "void", headA, 1, writeQABugs(t))
	const words = "fx-fixer runs on Codex, and example/shop#7 is flagged (Codex flagged · judge claude-judge): Codex never works on it again"
	if err == nil || !strings.Contains(err.Error(), words) {
		t.Fatalf("queueQAFix on a flagged PR = %v, want it refused with %q", err, words)
	}
	r.fixTick()
	if starts := r.rt.fixerStarts(); len(starts) != 0 {
		t.Fatalf("a Codex fixer started on a flagged PR: %+v", starts)
	}
	w := r.shopWorkOf()
	if w.Phase != registry.PRWorkIdle {
		t.Fatalf("the PR work is %s, want nothing queued", w.Phase)
	}
	if _, err := os.Stat(r.e.qaFixPath(w)); !os.IsNotExist(err) {
		t.Fatalf("a refused QA fix left its ask: %v", err)
	}
}

// A QA-only fix queued at a head the PR moved off before it started is
// dropped, as any first cycle is, and its ask with it: the new head gets a
// staging walk of its own. Staging QA's record of the task marks that hand
// dropped, with why, so it counts toward none of the env's QA fixes.
func TestAQAFixWhoseHeadMovedIsDropped(t *testing.T) {
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	r.tick()
	task := r.task("PR-12362", registry.TaskPublished, "publish")
	dir := r.layout.FactoryTaskDir(task.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, stagingQAFile), stagingQARecord{Version: stagingQAVersion, Envs: []stagingQAEnv{{Env: "void",
		State: StagingQABugs, Head: headA, Fixes: []stagingQAFixed{{Head: headA, Run: 1, At: t0}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.queueQAFix(r.ctx, task.ID, shopPR, "void", headA, 1, writeQABugs(t)); err != nil {
		t.Fatal(err)
	}
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headB })
	r.fixTick()
	if starts := r.rt.fixerStarts(); len(starts) != 0 {
		t.Fatalf("a QA fix started at a head that moved: %+v", starts)
	}
	w := r.shopWorkOf()
	if w.Phase != registry.PRWorkIdle {
		t.Fatalf("the PR work is %s, want the QA fix dropped", w.Phase)
	}
	if _, err := os.Stat(r.e.qaFixPath(w)); !os.IsNotExist(err) {
		t.Fatalf("a dropped QA fix left its ask: %v", err)
	}
	if evs := r.eventsWith("fix.dropped", "the head moved to "+headB[:7]); len(evs) != 1 {
		t.Fatalf("fix.dropped %+v", r.events(0, "fix.dropped"))
	}
	rec := readStagingQA(dir).find("void")
	if rec == nil || len(rec.Fixes) != 1 || !strings.Contains(rec.Fixes[0].Dropped, "the head moved to "+headB[:7]) || len(rec.fixes()) != 0 {
		t.Fatalf("staging QA's record after the drop: %+v, want its hand dropped with why, counted toward none", rec)
	}
}

// The fix lane's refusal of a QA fix says whether only you clear it
// (fixRefusalClass): magnum still fixes the PR (hand it over), you took
// the PR out of the factory's fixes, the fix lane is off, staging QA's
// bugs file cannot be read (only a walk again writes one). A refusal that
// clears by itself (records not imported yet, a fix queued, the drain) has
// no class: staging QA hands the bugs again at a next tick.
func TestAQAFixRefusalSaysWhetherOnlyYouClearIt(t *testing.T) {
	imported := func(r *settleRig) {
		r.fixes.handOver(shopPR)
		r.tick()
	}
	missing := filepath.Join(t.TempDir(), "staging-qa", "void", "2-a1b2c3d", QABugsFile)
	for _, tc := range []struct {
		name  string
		setup func(r *settleRig)
		class string
		bugs  string
	}{
		{"staging QA's bugs file cannot be read", imported, fixRefusedBugs, missing},
		{"magnum fixes the PR", func(*settleRig) {}, fixRefusedHandover, ""},
		{"you took it out of the factory's fixes", func(r *settleRig) {
			imported(r)
			if q := r.ask(ReqFixOff, FixSwitchPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				r.t.Fatalf("fix --off: %s %q", q.State, q.Result)
			}
		}, fixRefusedFixOff, ""},
		{"the fix lane is off", func(r *settleRig) {
			imported(r)
			r.cfg.Factory.Fix = config.FactoryFixOff
		}, fixRefusedLaneOff, ""},
		{"its records are not imported yet", func(r *settleRig) { r.fixes.handOver(shopPR) }, "", ""},
		{"a fix is queued", func(r *settleRig) {
			imported(r)
			if _, err := r.e.queueQAFix(r.ctx, 0, shopPR, "void", headA, 1, writeQABugs(r.t)); err != nil {
				r.t.Fatal(err)
			}
		}, "", ""},
		{"the daemon drains", func(r *settleRig) {
			imported(r)
			r.e.draining.Store(true)
		}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			tc.setup(r)
			_, err := r.e.queueQAFix(r.ctx, 0, shopPR, "void", headA, 2, cmp.Or(tc.bugs, writeQABugs(t)))
			if err == nil {
				t.Fatal("the QA fix was handed, want it refused")
			}
			if got := fixRefusalClass(err); got != tc.class {
				t.Fatalf("the refusal %q: class %q, want %q", err, got, tc.class)
			}
			if tc.bugs != "" && strings.Contains(err.Error(), tc.bugs) {
				t.Fatalf("the refusal %q names the file's path", err)
			}
		})
	}
}

// Your own PR's QA fix (task 0) names its PR in its ask, and a drop of it
// before its loop began (its head moved) marks the hand dropped in the QA
// record in the PR's work folder, with why: it counts toward none of the
// env's QA fixes.
func TestYourOwnPRsQAFixDroppedAtItsStartIsMarkedInItsRecord(t *testing.T) {
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	r.tick()
	dir := r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, stagingQAFile), stagingQARecord{Version: stagingQAVersion, Envs: []stagingQAEnv{{Env: "void",
		State: StagingQABugs, Head: headA, Fixes: []stagingQAFixed{{Head: headA, Run: 1, At: t0}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.queueQAFix(r.ctx, 0, shopPR, "void", headA, 1, writeQABugs(t)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(r.e.qaFixPath(r.shopWorkOf()))
	if err != nil {
		t.Fatal(err)
	}
	var ask qaFixAsk
	if err := json.Unmarshal(b, &ask); err != nil || ask.Task != 0 || ask.Repo != shopPR.Repo || ask.Number != shopPR.Number {
		t.Fatalf("the ask %s (%v), want task 0 naming %s", b, err, prLabel(shopPR))
	}
	r.fixes.setFixPR(shopPR, func(pr *FixPR) { pr.Head = headB })
	r.fixTick()
	if w := r.shopWorkOf(); w.Phase != registry.PRWorkIdle {
		t.Fatalf("the PR work is %s, want the QA fix dropped", w.Phase)
	}
	rec := readStagingQA(dir).find("void")
	if rec == nil || len(rec.Fixes) != 1 || !strings.Contains(rec.Fixes[0].Dropped, "the head moved to "+headB[:7]) || len(rec.fixes()) != 0 {
		t.Fatalf("your PR's QA record after the drop: %+v, want its hand dropped with why, counted toward none", rec)
	}
}
