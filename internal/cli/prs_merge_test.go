package cli

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The board's merge mark (tui.PROpen.Merge: the deploy before the merge
// needs you, the unread stagings line shows) follows the merge judge over
// the facts magnum read, as the look's verdict and the factory's rows do:
// your own approved PR, idle, whose merge GitHub marks BLOCKED is your merge
// only once magnum read, at its head, that you can merge past the block
// (pr.<id>.merge_past, beside the rules: repo.<o>/<r>.rules); a merge GitHub
// allows is yours as before.
func TestTheBoardsMergeMarkFollowsTheMergeJudge(t *testing.T) {
	h := newActHarness(t)
	now := time.Now()
	approved := &store.ReviewGate{Decision: "APPROVED"}
	mark := func(n int, merge string) store.PR {
		pr := h.seedPR("talkable/talkable", n, store.PRReviewed)
		res, err := h.st.UpsertPRFromGitHub(h.ctx, store.GitHubPR{RepoID: pr.RepoID, NodeID: pr.NodeID, Number: n, URL: pr.URL,
			HeadSHA: pr.HeadSHA, AuthorLogin: new("zhuravel"), GHState: store.GHOpen, ReviewGate: approved, BaseRef: new("master"),
			CI: &store.CIStatus{SHA: pr.HeadSHA, Total: 1, Passed: 1, Complete: true, Merge: merge,
				Checks: []store.CheckResult{{Name: "Completion", State: store.CheckPassed, At: now.Add(-time.Hour)}}}})
		if err != nil {
			t.Fatal(err)
		}
		h.setOpenVerdict(res.PR, engine.OpenVerdict{Verdict: engine.OpenIdle, Why: "nothing open at abc1234 · approved, merge is yours",
			Head: pr.HeadSHA, At: now})
		return res.PR
	}
	blocked, past, clean := mark(5, "BLOCKED"), mark(6, "BLOCKED"), mark(7, "CLEAN")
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
		TriedAt: now.Add(-30 * time.Minute), Rules: github.BranchRules{RequiredChecks: []string{"Completion"}, Approvals: 1}})
	put(engine.KVPRMergePast(past.ID), engine.MergePast{Head: past.HeadSHA, Can: true, At: now.Add(-10 * time.Minute)})
	if err := h.st.SetKV(h.ctx, store.KVDaemonLastTick, store.FormatTime(now)); err != nil {
		t.Fatal(err)
	}
	out, err := prsOptions{}.source(prsSource(h.st, h.d.Cfg, store.BoardFilter{}, []string{"zhuravel"}, h.d.Layout))(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int]bool{blocked.Number: false, past.Number: true, clean.Number: true}
	for _, r := range out {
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
