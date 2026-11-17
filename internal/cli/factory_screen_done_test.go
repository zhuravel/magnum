package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// The factory screen's d is the board's: its rows' facts carry what the
// board's row has for it, why the PR needs attention (its recorded kind)
// and the digest of its stored error, and d sends `magnum fix --done` with
// that digest through the board's actions, routed by owner.

// The rows' facts carry the attention's kind and the digest of the PR's
// stored error, as the board fills its rows: a fix attention's, another
// kind's, and none for a PR that needs nothing of you.
func TestFactoryScreenFactsCarryTheAttentionsKindAndDigest(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	cfg := *dt.ctx.preset
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"widget"}, Identity: "zhuravel"}}
	dt.ctx.preset = &cfg
	ctx := context.Background()
	st := storetest.OpenFile(t, dt.ctx.Layout.DB())
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_widget", Owner: "example", Name: "widget", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	const fixMsg = "fix: 2 findings need your call: /state/reviews/example/widget/12/abc1234def56/claude-fix.md"
	const blockedMsg = "judge blocked: the slot's database is gone"
	var states []factory.PRState
	for n, a := range map[int]struct{ kind, msg string }{12: {"fix", fixMsg}, 13: {"blocked", blockedMsg}, 14: {}} {
		up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: fmt.Sprintf("PR_%d", n), Number: n,
			URL: fmt.Sprintf("https://github.com/example/widget/pull/%d", n), HeadSHA: strings.Repeat("b2", 20), GHState: store.GHOpen,
			InitialState: store.PRReviewed, Identity: "zhuravel"})
		if err != nil {
			t.Fatal(err)
		}
		if a.msg != "" {
			if err := st.TransitionPR(ctx, up.PR.ID, nil, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", a.msg) }); err != nil {
				t.Fatal(err)
			}
			if err := st.SetKV(ctx, engine.KVPRAttention(up.PR.ID), a.kind); err != nil {
				t.Fatal(err)
			}
		}
		states = append(states, factory.PRState{Ref: factory.PRRef{Repo: "example/widget", Number: n}, ID: up.PR.ID, Title: "a PR",
			Found: true, DaemonUp: true, Watched: true, GHState: store.GHOpen, State: store.PRReviewed, AuthorLogin: "zhuravel"})
	}
	src := &factoryScreenSource{c: loaded(t, dt.ctx), now: time.Now, magnum: ownOnlyMagnum{own: states}}
	defer src.close()
	d, err := src.Frame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	facts := map[string]*tui.FactoryPRFacts{}
	for _, r := range d.Rows {
		if r.PR != nil {
			facts[r.PR.Ref] = r.PR.Facts
		}
	}
	for ref, want := range map[string][2]string{"example/widget#12": {"fix", attentionSum(fixMsg)},
		"example/widget#13": {"blocked", attentionSum(blockedMsg)}, "example/widget#14": {"", ""}} {
		f := facts[ref]
		if f == nil || f.AttentionKind != want[0] || f.AttentionSum != want[1] {
			t.Errorf("%s: facts %+v, want the attention %q with its digest %q", ref, f, want[0], want[1])
		}
	}
}

// The factory screen's d on a PR the factory fixes reaches the factory's
// fix_done through the route, as the board's d does: the factory's raise
// as the attention you saw (its digest the screen read), from the screen;
// one read before the attention changed is refused, nothing sent. On
// magnum's PR it is magnum's fix --done.
func TestTheFactoryScreensDReachesFixDoneThroughTheRoute(t *testing.T) {
	fh := newFactoryHarness(t)
	pr := fh.ownPR(store.PRNeedsAttention)
	const msg = "fix: 2 findings need your call: /state/reviews/factory-fix/fix/1/c3c3c3c/fx-fixer.md"
	fh.setPR(pr.ID, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", msg) })
	fh.f.work(trialRepo, 5, registry.PRWorkHeld, 1, nil)
	fh.loopRecord(msg)
	fh.answerAll(registry.RequestDone, "the factory lifted the attention of zhuravel/trial#5: you did what the fixer left")
	board := newScreenActions(fh.c)
	defer board.Close()
	a := &factoryActions{c: fh.c, board: board}
	ctx := context.Background()
	if _, err := a.FixDone(ctx, shopRef, attentionSum("fix: 1 finding needs your call")); err == nil {
		t.Error("d on a row read before the attention changed was not refused")
	}
	if reqs := fh.freqs(); len(reqs) != 0 {
		t.Fatalf("a changed attention queued %v", freqKinds(reqs))
	}
	if _, err := a.FixDone(ctx, shopRef, attentionSum(msg)); err != nil {
		t.Fatalf("d = %v (%s)", err, fh.errb.String())
	}
	reqs := fh.freqs()
	if len(reqs) != 1 || reqs[0].Kind != factory.ReqFixDone {
		t.Fatalf("the factory's requests %v, want its fix_done", freqKinds(reqs))
	}
	if p := actDecode[factory.FixDonePayload](t, reqs[0].Payload); p.Seen != msg || p.DryRun || p.Surface != screenSurface {
		t.Errorf("the payload %+v, want Seen the attention you saw, from the screen", p)
	}
	if mreqs := fh.requests(); len(mreqs) != 0 {
		t.Errorf("magnum's requests %+v, want none", mreqs)
	}

	h := newActHarness(t)
	h.pid = 4242
	mpr := h.seedPR("talkable/talkable", 5, store.PRNeedsAttention)
	const mmsg = "fix: 2 findings need your call: /state/reviews/talkable/talkable/5/abc1234def56/claude-fix.md"
	if err := h.st.UpdatePR(h.ctx, mpr.ID, func(u *store.PRUpdate) { u.Set("last_error", mmsg) }); err != nil {
		t.Fatal(err)
	}
	h.onSleep = func(h *actHarness) { h.completePending(store.RequestDone, "PR #5 is back to reviewed at abc1234") }
	mboard := newScreenActions(h.c)
	defer mboard.Close()
	ma := &factoryActions{c: h.c, board: mboard}
	if _, err := ma.FixDone(ctx, "talkable#5", attentionSum(mmsg)); err != nil {
		t.Fatalf("magnum's d = %v", err)
	}
	if mreqs := h.requests(); len(mreqs) != 1 || mreqs[0].Kind != engine.ReqFix ||
		!actDecode[engine.FixPayload](t, mreqs[0].Payload).Done || actDecode[engine.FixPayload](t, mreqs[0].Payload).Seen != mmsg {
		t.Errorf("magnum's requests %+v, want its fix --done with the attention you saw", mreqs)
	}
}
