package cli

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// The screens' d on an attention the factory's loop kept itself, which
// magnum's row of the PR does not hold (an ineligible PR of a manual
// repository): the rows carry the kept attention and its digest as the
// attention you saw, and d sends it to the factory through the route.

// The board's row of a PR the factory fixes, ineligible in magnum's
// registry, whose factory loop kept an attention that stands, carries it
// (KeptAttention, kept_attention in `magnum prs --json`) and its digest as
// the attention d sends (AttentionSum), never the digest of magnum's row,
// which holds none; and the board's d with that digest reaches the
// factory's fix_done with the kept attention as the one you saw, while a
// digest of something else is refused and sends nothing. Mutants: the
// row's digest taken from magnum's row (HZ2: "" on such a PR); --done's
// seen taken from magnum's row.
func TestTheBoardsDOnAnAttentionTheFactoryKeptSendsItsWords(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRIneligible)
	fh.f.work(trialRepo, 5, registry.PRWorkHeld, 1, nil)
	fh.keptLoop(nil)
	kept := fixwork.AttentionMessage(keptRaise)
	row, ok := boardRowsOf(t, fh.actHarness)[5]
	if !ok {
		t.Fatal("the board has no row of the trial PR")
	}
	if row.KeptAttention != kept || row.AttentionSum != attentionSum(kept) {
		t.Fatalf("the board's row: kept %q, sum %q; want the kept attention and its digest %q", row.KeptAttention, row.AttentionSum,
			attentionSum(kept))
	}
	if j := prsJSONOf(row); j.KeptAttention != kept || j.AttentionSum != attentionSum(kept) {
		t.Errorf("magnum prs --json: kept_attention %q, attention_sum %q", j.KeptAttention, j.AttentionSum)
	}
	fh.answerAll(registry.RequestDone, "you did what the fixer's loop left on "+shopRef+": the factory lifts the attention it kept, with no "+
		"new round")
	board := newScreenActions(fh.c)
	defer board.Close()
	if _, err := board.FixDone(context.Background(), shopRef, attentionSum("fix: something else")); err == nil {
		t.Error("d with a digest of another attention was not refused")
	}
	if reqs := fh.freqs(); len(reqs) != 0 {
		t.Fatalf("a stale digest queued %v", freqKinds(reqs))
	}
	if _, err := board.FixDone(context.Background(), shopRef, row.AttentionSum); err != nil {
		t.Fatalf("d = %v (%s)", err, fh.errb.String())
	}
	reqs := fh.freqs()
	if len(reqs) != 1 || reqs[0].Kind != factory.ReqFixDone {
		t.Fatalf("the factory's requests %v, want its fix_done", freqKinds(reqs))
	}
	if p := actDecode[factory.FixDonePayload](t, reqs[0].Payload); p.Seen != kept || p.Surface != screenSurface {
		t.Errorf("the payload %+v, want the kept attention as the one you saw, from the screen", p)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}
}

// The factory screen's facts of a PR whose factory loop kept an attention
// (tui.FactoryPR.KeptAttention, from factory.PRState.KeptAttention) have
// its digest as the attention d sends, since magnum's row holds none; a PR
// whose row needs you keeps the digest of magnum's attention. Mutant: the
// digest taken from magnum's row alone (HZ2).
func TestFactoryScreenFactsCarryTheDigestOfAKeptAttention(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	cfg := *dt.ctx.preset
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"widget"}, Identity: "zhuravel", ManualRepos: []string{"widget"}}}
	dt.ctx.preset = &cfg
	ctx := context.Background()
	st := storetest.OpenFile(t, dt.ctx.Layout.DB())
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_widget", Owner: "example", Name: "widget", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	const kept = "fix: the fixer of the loop on example/widget#12 failed (its run ended with no report)"
	const mine = "fix: 1 finding needs your call: /state/reviews/example/widget/13/abc1234def56/claude-fix.md"
	var states []factory.PRState
	for _, n := range []int{12, 13} {
		up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_" + strconv.Itoa(n), Number: n,
			URL: "https://github.com/example/widget/pull/" + strconv.Itoa(n), HeadSHA: "b2b2b2b2b2", GHState: store.GHOpen,
			InitialState: store.PRIneligible, Identity: "zhuravel"})
		if err != nil {
			t.Fatal(err)
		}
		state := store.PRIneligible
		if n == 13 {
			state = store.PRNeedsAttention
			if err := st.TransitionPR(ctx, up.PR.ID, nil, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", mine) }); err != nil {
				t.Fatal(err)
			}
		}
		states = append(states, factory.PRState{Ref: factory.PRRef{Repo: "example/widget", Number: n}, ID: up.PR.ID, Title: "a PR",
			Found: true, DaemonUp: true, Watched: true, GHState: store.GHOpen, State: state, AuthorLogin: "zhuravel", KeptAttention: kept})
	}
	src := &factoryScreenSource{c: loaded(t, dt.ctx), now: time.Now, magnum: ownOnlyMagnum{own: states}}
	defer src.close()
	d, err := src.Frame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	prs := map[string]*tui.FactoryPR{}
	for _, r := range d.Rows {
		if r.PR != nil {
			prs[r.PR.Ref] = r.PR
		}
	}
	if pr := prs["example/widget#12"]; pr == nil || pr.KeptAttention != kept || pr.Facts == nil || pr.Facts.AttentionSum != attentionSum(kept) {
		t.Errorf("#12: %+v, want the kept attention with its digest %q", pr, attentionSum(kept))
	}
	if pr := prs["example/widget#13"]; pr == nil || pr.Facts == nil || pr.Facts.AttentionSum != attentionSum(mine) {
		t.Errorf("#13: %+v, want magnum's attention's digest %q", pr, attentionSum(mine))
	}
}
