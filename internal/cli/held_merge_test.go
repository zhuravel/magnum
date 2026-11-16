package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

const (
	// heldMergeSHA is the merge the daemon holds for your y in these tests.
	heldMergeSHA = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	// heldPlan is the daemon's plan of its push, and heldQuestion the
	// y/N the command and the screens put.
	heldPlan = "dry run: would merge the parent of talkable/talkable#5: magnum pushes claude-fix's merge d3d3d3d of master at c0c0c0c into feature as " +
		"fixer-app[bot] with the Workflows token; it changes .github/workflows/ci.yml and pronto.yml (held-merge.diff)"
	heldQuestion = "Merge the parent of talkable/talkable#5: magnum pushes claude-fix's merge d3d3d3d of master at c0c0c0c into feature as " +
		"fixer-app[bot] with the Workflows token; it changes .github/workflows/ci.yml and pronto.yml (held-merge.diff)?"
	heldAnswer = "pushing claude-fix's merge d3d3d3d of master at c0c0c0c into feature as fixer-app[bot] with the Workflows token; " +
		"`magnum abort talkable/talkable#5` stops it"
)

// heldAsked is what the plan of the held merge's push asks about: the
// head, master at c0c0c0c, its five conflicts and the merge.
var heldAsked = engine.MergeAsked{Head: "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", Base: "master",
	Tip: "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0", Conflicts: 5, Merge: heldMergeSHA, At: time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)}

// heldDaemon answers each pending request as the daemon does while it
// holds a merge: a dry run with the plan of its push, the y's push with
// heldAnswer.
func (h *actHarness) heldDaemon() { h.onSleep = (*actHarness).heldDaemonStep }

// heldDaemonStep is heldDaemon's answer to the requests pending now.
func (h *actHarness) heldDaemonStep() {
	for _, r := range h.requests() {
		if r.State != store.RequestPending {
			continue
		}
		res := heldAnswer
		if actDecode[engine.FixPayload](h.t, r.Payload).DryRun {
			b, err := json.Marshal(engine.MergePlan{Ref: "talkable/talkable#5", Asked: heldAsked, Text: heldPlan})
			if err != nil {
				h.t.Fatal(err)
			}
			res = string(b) + "\n" + heldPlan
		}
		if err := h.st.CompleteRequest(h.ctx, r.ID, store.RequestDone, res); err != nil {
			h.t.Fatal(err)
		}
	}
}

// While the daemon holds a merge the fixer resolved, `magnum merge-parent`
// and the screens' P ask the y/N of its push, which names the workflow
// files, the bot and the Workflows token, and the y sends the push bound
// to the merge's SHA besides the head and the tip.
func TestAHeldMergesQuestionNamesTheFilesTheBotAndTheToken(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	h.heldDaemon()
	h.stdin("y\n")
	if code := h.cmd("merge-parent", "5"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.out.String(), heldQuestion+" [y/N]", heldAnswer)
	reqs := h.requests()
	if len(reqs) != 2 {
		t.Fatalf("requests = %+v, want the plan and the push", reqs)
	}
	if p := actDecode[engine.FixPayload](t, reqs[1].Payload); p.Asked == nil || p.Asked.Merge != heldMergeSHA || !sameAsked(*p.Asked, heldAsked) {
		t.Errorf("the push is bound to %+v, want the held merge %s", p.Asked, heldMergeSHA)
	}

	acts := newScreenActions(h.c)
	defer acts.Close()
	ctx := context.Background()
	res, err := acts.MergeParentPlan(ctx, "talkable#5")
	if err != nil || res.Ask != heldQuestion || res.Parent == nil || res.Parent.Merge != heldMergeSHA {
		t.Fatalf("the screens' plan = %q %+v, %v; want %q bound to %s", res.Ask, res.Parent, err, heldQuestion, heldMergeSHA)
	}
	if _, err := acts.MergeParent(ctx, "talkable#5", *res.Parent); err != nil {
		t.Fatal(err)
	}
	reqs = h.requests()
	if p := actDecode[engine.FixPayload](t, reqs[len(reqs)-1].Payload); p.Asked == nil || p.Asked.Merge != heldMergeSHA {
		t.Errorf("the screens' push is bound to %+v, want the held merge %s", p.Asked, heldMergeSHA)
	}
}

// seedHeld records a merge the daemon holds for your y on PR n, needing
// you with its attention.
func seedHeld(t *testing.T, h *actHarness, n int) store.PR {
	t.Helper()
	pr := h.seedPR("talkable/talkable", n, store.PRNeedsAttention)
	h.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("last_error", attention.MergeReadyText("claude-fix merged master at c0c0c0c and resolved 5 conflicts. It changes "+
			".github/workflows/ci.yml and pronto.yml. fixer-app[bot] pushes it only after your y: P asks (e shows held-merge.diff)."))
	})
	b, err := json.Marshal(engine.HeldMerge{Repo: "talkable/talkable", Number: n, Merge: heldMergeSHA, Head: heldAsked.Head, Base: "master",
		Tip: heldAsked.Tip, Workflows: []string{".github/workflows/ci.yml"}, Role: "claude-fix", Diff: "/elsewhere/held-merge.diff"})
	if err != nil {
		t.Fatal(err)
	}
	for key, v := range map[string]string{engine.KVPRHeldMerge(pr.ID): string(b), engine.KVPRAttention(pr.ID): attention.KindFix} {
		if err := h.st.SetKV(h.ctx, key, v); err != nil {
			t.Fatal(err)
		}
	}
	writeHeldDiff(t, h.c.Layout, n)
	return pr
}

// writeHeldDiff writes PR n's held-merge.diff, as the daemon does.
func writeHeldDiff(t *testing.T, l paths.Layout, n int) {
	t.Helper()
	path := filepath.Join(l.PRReviews("talkable", "talkable", n), engine.HeldMergeFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("Held merge d3d3d3d…\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The board's row of a PR whose merge magnum holds for your y names its
// held-merge.diff in magnum's report directory of the PR (never the path
// the registry's row names), which e opens, and its state cell says
// "merge ready" on its one line; a PR without one names none, and neither
// does one whose file is a link (e would follow it out of the reviews
// directory).
func TestTheBoardRowOfAHeldMergeSaysMergeReadyAndNamesItsDiff(t *testing.T) {
	h := newActHarness(t)
	seedHeld(t, h, 12510)
	h.seedPR("talkable/talkable", 12511, store.PRReviewed)
	seedHeld(t, h, 12512)
	link := filepath.Join(h.c.Layout.PRReviews("talkable", "talkable", 12512), engine.HeldMergeFile)
	outside := filepath.Join(t.TempDir(), "elsewhere.diff")
	if err := os.WriteFile(outside, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	rows := boardRowsOf(t, h)
	if got := rows[12512].HeldMerge; got != "" {
		t.Errorf("#12512: HeldMerge = %q, want none for a link", got)
	}
	want := filepath.Join(h.c.Layout.PRReviews("talkable", "talkable", 12510), engine.HeldMergeFile)
	if got := rows[12510].HeldMerge; got != want {
		t.Errorf("#12510: HeldMerge = %q, want %q", got, want)
	}
	if got := rows[12511].HeldMerge; got != "" {
		t.Errorf("#12511: HeldMerge = %q, want none", got)
	}
	if line := boardLine(t, rows, 12510); !strings.Contains(line, "merge ready") {
		t.Errorf("the row = %q, want it to say merge ready", line)
	}
}

// The board's row of a PR whose merge of the parent the factory holds for
// your y (the twin of TestTheBoardRowOfAHeldMergeSaysMergeReadyAndNamesItsDiff)
// names the factory's held-merge.diff in the PR work's folder (never the
// path its record names), which e opens, and its state cell says "merge
// ready"; one whose diff is a link names none, and magnum's held merge of a
// PR the factory fixes is not read.
func TestTheBoardRowOfAFactorysHeldMergeSaysMergeReadyAndNamesItsDiff(t *testing.T) {
	h := newActHarness(t)
	f := newFixFactory(t, h.st, h.c.Layout)
	ready, linked, magnums := h.seedPR(trialRepo, 12510, store.PRNeedsAttention), h.seedPR(trialRepo, 12512, store.PRNeedsAttention),
		h.seedPR(trialRepo, 12513, store.PRNeedsAttention)
	for _, pr := range []store.PR{ready, linked, magnums} {
		f.own(pr)
		h.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) {
			u.Set("last_error", attention.MergeReadyText("fx-fixer merged master at c0c0c0c. It changes .github/workflows/ci.yml. "+
				"fixer-app[bot] pushes it only after your y: P asks (e shows held-merge.diff)."))
		})
		f.kv(engine.KVPRAttention(pr.ID), attention.KindFix)
		f.work(trialRepo, pr.Number, registry.PRWorkHeld, 1, nil)
	}
	diff := f.held(trialRepo, 12510)
	link := f.held(trialRepo, 12512)
	outside := filepath.Join(t.TempDir(), "elsewhere.diff")
	if err := os.WriteFile(outside, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	f.kv(engine.KVPRHeldMerge(magnums.ID), engine.HeldMerge{Repo: trialRepo, Number: 12513, Merge: heldMergeSHA, Head: heldAsked.Head,
		Base: "master", Tip: heldAsked.Tip})
	writeDiffAt(t, filepath.Join(h.c.Layout.PRReviews("zhuravel", "trial", 12513), engine.HeldMergeFile))
	rows := boardRowsOf(t, h)
	if got := rows[12510].HeldMerge; got != diff {
		t.Errorf("#12510: HeldMerge = %q, want the factory's %q", got, diff)
	}
	if got := rows[12512].HeldMerge; got != "" {
		t.Errorf("#12512: HeldMerge = %q, want none for a link", got)
	}
	if got := rows[12513].HeldMerge; got != "" {
		t.Errorf("#12513: HeldMerge = %q, want none: magnum's held merge of a PR the factory fixes", got)
	}
	if line := boardLine(t, rows, 12510); !strings.Contains(line, "merge ready") {
		t.Errorf("the row = %q, want it to say merge ready", line)
	}
}

// The dashboard's rows carry the held merge's diff too: the slot row of
// the PR (it holds its slot) and a queue row, so its e opens it.
func TestStatusDashDataCarriesTheHeldMerge(t *testing.T) {
	_, st, d, _ := statusFixture(t)
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{11920, 11931} {
		pr, err := st.PRByRepoNumber(ctx, repo.ID, n)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(engine.HeldMerge{Repo: "talkable/talkable", Number: n, Merge: heldMergeSHA, Head: heldAsked.Head, Base: "master", Tip: heldAsked.Tip})
		if err := st.SetKV(ctx, engine.KVPRHeldMerge(pr.ID), string(b)); err != nil {
			t.Fatal(err)
		}
		writeHeldDiff(t, d.Layout, n)
	}
	r, err := statusGather(ctx, d, statusOptions{All: true})
	if err != nil {
		t.Fatal(err)
	}
	got := statusDashData(r, "talkable/talkable")
	diff := func(n int) string {
		return filepath.Join(d.Layout.PRReviews("talkable", "talkable", n), engine.HeldMergeFile)
	}
	if len(got.Slots) != 1 || got.Slots[0].PRHeldMerge != diff(11920) {
		t.Errorf("the slot row: %+v, want the held merge %s", got.Slots, diff(11920))
	}
	for _, q := range got.Queue {
		if want := map[bool]string{true: diff(11931)}[q.Ref == "talkable#11931"]; q.HeldMerge != want {
			t.Errorf("queue row %s: held merge %q, want %q", q.Ref, q.HeldMerge, want)
		}
	}
}

// The twin of TestStatusDashDataCarriesTheHeldMerge for the PRs the factory
// fixes: the dashboard's queue rows carry the factory's held-merge.diff, a
// loop it runs (K), its opt-out (F) and its fixer (f's question), never
// magnum's rows of such a PR from before the flip; one `magnum status`
// reads the factory's registry once.
func TestStatusDashDataCarriesTheFactorysHeldMergeAndLoop(t *testing.T) {
	storetest.Serial(t)
	_, st, d, now := statusFixture(t)
	withFactoryFixer(t, d.Config)
	reads := countLoopReads(t)
	f := newFixFactory(t, st, d.Layout)
	prs := map[int]store.PR{}
	for n := 1; n <= 3; n++ {
		_, prs[n] = inspSeedPR(t, st, trialRepo, n, store.PRQueued, nil)
		f.own(prs[n])
	}
	f.work(trialRepo, 1, registry.PRWorkHeld, 1, nil)
	held := f.held(trialRepo, 1)
	f.work(trialRepo, 2, registry.PRWorkReviewing, 2, nil)
	f.work(trialRepo, 3, registry.PRWorkIdle, 0, func(u *registry.PRWorkUpdate) { u.FixOff(&fixwork.FixOff{Since: now, By: "magnum fix --off"}) })
	f.kv(engine.KVPRHeldMerge(prs[3].ID), engine.HeldMerge{Repo: trialRepo, Number: 3, Merge: heldMergeSHA, Head: heldAsked.Head, Base: "master",
		Tip: heldAsked.Tip})
	writeDiffAt(t, filepath.Join(d.Layout.PRReviews("zhuravel", "trial", 3), engine.HeldMergeFile))
	f.fixRow(prs[1], engine.FixPhaseReviewing, 1)
	r, err := statusGather(context.Background(), d, statusOptions{All: true, Ref: trialRepo + "#1"})
	if err != nil {
		t.Fatal(err)
	}
	got := statusDashData(r, "talkable/talkable")
	want := map[string]tui.PRRow{
		trialRepo + "#1": {HeldMerge: held, Fixer: "fixer-app[bot]"},
		trialRepo + "#2": {FixLoop: true, Fixer: "fixer-app[bot]"},
		trialRepo + "#3": {FixOff: true, Fixer: "fixer-app[bot]"},
	}
	seen := 0
	for _, q := range got.Queue {
		w, ok := want[q.Ref]
		if !ok {
			continue
		}
		seen++
		if q.HeldMerge != w.HeldMerge || q.FixLoop != w.FixLoop || q.FixOff != w.FixOff || q.Fixer != w.Fixer {
			t.Errorf("queue row %s: held merge %q, loop %v, off %v, fixer %q; want %q, %v, %v, %q", q.Ref, q.HeldMerge, q.FixLoop, q.FixOff, q.Fixer,
				w.HeldMerge, w.FixLoop, w.FixOff, w.Fixer)
		}
	}
	if seen != len(want) {
		t.Errorf("the queue has %d of the factory's PRs, want %d: %+v", seen, len(want), got.Queue)
	}
	if len(*reads) != 1 {
		t.Errorf("one `magnum status` read the factory's fix loops %d times, want once", len(*reads))
	}
}

// The y of a held merge starts its push off the daemon's loop and answers
// that it started; --wait follows it as it follows any merge of the
// parent: the push's loop row, then the merge's fix.ended (exit 0).
func TestMergeParentWaitFollowsAHeldMergesPush(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242
	pr := h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	h.d.StdinTTY, h.d.StdoutTTY = true, true
	step := 0
	h.onSleep = func(h *actHarness) {
		switch step++; step {
		case 1, 2:
			h.heldDaemonStep()
			if step == 2 {
				h.setFixRow(pr, engine.FixPhaseFixing, 1)
			}
		case 4:
			h.fixLoopGone(pr)
			h.fixEvent("fix.ended", "the merge of the parent ends: magnum pushed claude-fix's merge d3d3d3d of master at c0c0c0c into "+
				"talkable/talkable#5 as fixer-app[bot] with Workflows after your y: the head is d3d3d3d", map[string]any{"held": true})
		}
	}
	h.stdin("y\n")
	if code := h.cmd("merge-parent", "5", "--wait"); code != 0 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	actContains(t, h.out.String(), heldQuestion, heldAnswer, "talkable#5: magnum pushed claude-fix's merge d3d3d3d")
}
