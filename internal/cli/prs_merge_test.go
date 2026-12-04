package cli

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// The board's merge mark (tui.PROpen.Merge: the deploy before the merge
// needs you, the unread stagings line shows) follows the merge judge over
// the facts magnum read, as the look's verdict and the factory's rows do:
// your own approved PR, idle, whose merge GitHub marks BLOCKED is your merge
// only once magnum read, at its head, that you can merge past the block
// (pr.<id>.merge_past, beside the rules: repo.<o>/<r>.rules); a merge GitHub
// allows is yours as before. The card's block line says the judge's words
// of your own PR (the review of df217837, P3-8), and keeps "a rule magnum
// does not read" for a colleague's, whose merge magnum does not judge.
func TestTheBoardsMergeMarkFollowsTheMergeJudge(t *testing.T) {
	h := newActHarness(t)
	now := time.Now()
	approved := &store.ReviewGate{Decision: "APPROVED"}
	mark := func(n int, merge string, author ...string) store.PR {
		pr := h.seedPR("talkable/talkable", n, store.PRReviewed)
		res, err := h.st.UpsertPRFromGitHub(h.ctx, store.GitHubPR{RepoID: pr.RepoID, NodeID: pr.NodeID, Number: n, URL: pr.URL,
			HeadSHA: pr.HeadSHA, AuthorLogin: new(append(author, "zhuravel")[0]), GHState: store.GHOpen, ReviewGate: approved, BaseRef: new("master"),
			CI: &store.CIStatus{SHA: pr.HeadSHA, Total: 1, Passed: 1, Complete: true, Merge: merge,
				Checks: []store.CheckResult{{Name: "Completion", State: store.CheckPassed, At: now.Add(-time.Hour)}}}})
		if err != nil {
			t.Fatal(err)
		}
		h.setOpenVerdict(res.PR, engine.OpenVerdict{Verdict: engine.OpenIdle, Why: "nothing open at abc1234 · approved, merge is yours",
			Head: pr.HeadSHA, At: now})
		return res.PR
	}
	blocked, past, clean, colleagues := mark(5, "BLOCKED"), mark(6, "BLOCKED"), mark(7, "CLEAN"), mark(8, "BLOCKED", "alice")
	put := func(key string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.st.SetKV(h.ctx, key, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	put(engine.KVRepoRules("talkable/talkable"), engine.RepoRules{Branch: "master", ReadAt: now.Add(-30 * time.Minute),
		TriedAt: now.Add(-30 * time.Minute), Rules: github.BranchRules{Approvals: 1}})
	put(engine.KVPRMergePast(past.ID), engine.MergePast{Head: past.HeadSHA, Can: true, At: now.Add(-10 * time.Minute)})
	if err := h.st.SetKV(h.ctx, store.KVDaemonLastTick, store.FormatTime(now)); err != nil {
		t.Fatal(err)
	}
	out, err := prsOptions{}.source(prsSource(h.st, h.d.Cfg, store.BoardFilter{}, []string{"zhuravel"}, h.d.Layout))(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]bool{blocked.Number: false, past.Number: true, clean.Number: true}
	line := map[int]string{blocked.Number: waits.BlockedWhy, past.Number: waits.MergePastWhy, clean.Number: "",
		colleagues.Number: "GitHub blocks the merge: a rule magnum does not read"}
	for _, r := range out {
		if l, ok := line[r.Number]; ok && (r.CI == nil || r.CI.Blocked != l) {
			t.Errorf("#%d: the card's block line %+v, want %q", r.Number, r.CI, l)
		}
		w, ok := want[r.Number]
		if !ok {
			continue
		}
		delete(want, r.Number)
		if r.Open == nil || r.Open.Merge != w || !r.Open.Approved { // approved whatever the judge says: rule 8's deploy comes first
			t.Errorf("#%d: verdict %+v, want the merge yours = %v, approved", r.Number, r.Open, w)
		}
	}
	if len(want) > 0 {
		t.Errorf("rows missing from the board: %v", want)
	}
}
