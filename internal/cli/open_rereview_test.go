package cli

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// newRereviewOpen is a factory harness whose PR the factory fixes, its fix
// work in phase reviewing at cycle 1 of 3 (it pushed c3c3c3c3c3c3 and waits
// on magnum's re-review of it), magnum's judge (codex-judge) and its own
// fixer from before the flip live in magnum's session.
func newRereviewOpen(t *testing.T) *factoryOpen {
	t.Helper()
	fo := newFactoryOpen(t, false)
	fo.w = fo.f.work(trialRepo, 5, registry.PRWorkReviewing, 1, nil)
	return fo
}

// sessionOf is the session of role on PR pr in magnum's registry.
func (fo *factoryOpen) sessionOf(t *testing.T, role string) store.Session {
	t.Helper()
	all, err := fo.st.SessionsByPR(fo.ctx, fo.pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(s store.Session) bool { return s.Role == role })
	if i < 0 {
		t.Fatalf("no %s session of the PR", role)
	}
	return all[i]
}

// park parks magnum's session of role on the PR.
func (fo *factoryOpen) park(t *testing.T, role string) {
	t.Helper()
	if err := fo.st.TransitionSession(fo.ctx, fo.sessionOf(t, role).ID, nil, store.SessionParked, nil); err != nil {
		t.Fatal(err)
	}
}

// rests are the words of a factory fixer that rests while magnum re-reviews
// the push of its loop, in the harness's PR.
const rests = "zhuravel/trial#5: the factory's fixer fx-fixer rests while magnum re-reviews c3c3c3c, and the loop goes on by itself after the review"

// While the factory's fix loop on a PR waits on magnum's re-review of its
// push, its fixer rests: `magnum open` with no --role, and the screens' o,
// which run its code, open the pane of magnum's review, as --role <the
// watch's judge> does for a PR the factory fixes: the judge's live pane,
// else the first live pane of the PR's review roles (never magnum's own
// fixer from before the flip), never a restore and nothing queued. With no
// live pane it says that the fixer rests while magnum re-reviews the head
// and that the loop goes on by itself after the review, and what magnum's
// round waits for while it waits to start (the status card's words); never
// `magnum fix`. Before, open went to the factory's fixer, whose pane is not
// open in this phase, and said "`magnum fix …` brings it back".
func TestOpenOfAFactoryPRInReviewingOpensMagnumsReview(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(t *testing.T, fo *factoryOpen)
		code    int
		focused []string // magnum's session
		want    string
	}{
		{name: "the judge's live pane", code: 0, focused: []string{"mg-trial-5-judge"},
			want: "zhuravel/trial#5 codex-judge: focused mg-trial-5-judge; "},
		{name: "the judge's pane gone, another review role live", code: 0, focused: []string{"mg-trial-5-claude"},
			want: "(magnum's re-review of c3c3c3c: the codex-judge has no live pane; focused claude-review)",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				fo.session(fo.pr.ID, "claude-review", store.SessionLive, "mg-trial-5-claude", "p_3", "w_1")
				fo.hd.focusErr = map[string]error{"mg-trial-5-judge": &herdr.Error{Code: herdr.CodeAgentNotFound, Message: "no agent"}}
			}},
		{name: "the judge parked, another review role live", code: 0, focused: []string{"mg-trial-5-claude"},
			want: "focused claude-review)",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				fo.park(t, "codex-judge")
				fo.session(fo.pr.ID, "claude-review", store.SessionLive, "mg-trial-5-claude", "p_3", "w_1")
			}},
		{name: "the judge parked, only magnum's fixer live", code: 1, want: rests + "; no pane of magnum's review is live",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				fo.park(t, "codex-judge")
			}},
		{name: "the round waits for a slot", code: 1, want: rests + "; magnum's round: waiting for a slot",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				fo.park(t, "codex-judge")
				fo.setPR(fo.pr.ID, store.PRRereviewPending, nil)
			}},
		{name: "the round waits as the daemon recorded", code: 1, want: rests + "; forced re-review waits: a free slot of the pool",
			setup: func(t *testing.T, fo *factoryOpen) {
				t.Helper()
				fo.park(t, "codex-judge")
				fo.setPR(fo.pr.ID, store.PRQueued, nil)
				fo.f.kv(engine.KVPRWait(fo.pr.ID), engine.Wait{Reason: engine.WaitSlot, Rereview: true, Forced: true, Detail: "a free slot of the pool"})
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fo := newRereviewOpen(t)
			if tc.setup != nil {
				tc.setup(t, fo)
			}
			code := fo.cmd("open", shopRef)
			got := fo.out.String() + fo.errb.String()
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s", code, tc.code, got)
			}
			actContains(t, got, tc.want)
			if strings.Contains(got, "magnum fix") {
				t.Errorf("open in phase reviewing names `magnum fix`: %s", got)
			}
			if !slices.Equal(fo.hd.focused, tc.focused) || len(fo.fake.focused) != 0 || len(fo.sessions) != 0 {
				t.Errorf("magnum's session focused %v, the factory's %v (clients %v); want magnum's %v", fo.hd.focused, fo.fake.focused,
					fo.sessions, tc.focused)
			}
			if mreqs, freqs := fo.requests(), fo.freqs(); len(mreqs) != 0 || len(freqs) != 0 {
				t.Errorf("magnum's requests %+v and the factory's %v, want none queued", mreqs, freqKinds(freqs))
			}
		})
	}
}

// The screens' o on such a PR runs `magnum open`'s code (the board's Open,
// the factory screen's OpenPR), so it opens the review's pane as the CLI
// does, and says the same when none is live.
func TestTheScreensOOfAFactoryPRInReviewingOpensMagnumsReview(t *testing.T) {
	fo := newRereviewOpen(t)
	board := newScreenActions(fo.c)
	defer board.Close()
	act := newFactoryActions(loaded(t, fo.c), &factoryScreenSource{c: loaded(t, fo.c), now: inspNow}, board)
	res, err := act.OpenPR(context.Background(), shopRef)
	if err != nil || !strings.Contains(res.Text, "codex-judge: focused mg-trial-5-judge") {
		t.Fatalf("o: %q, %v; want magnum's judge focused", res.Text, err)
	}
	if !slices.Equal(fo.hd.focused, []string{"mg-trial-5-judge"}) || len(fo.fake.focused) != 0 {
		t.Errorf("magnum's session focused %v, the factory's %v; want magnum's judge", fo.hd.focused, fo.fake.focused)
	}
	fo.park(t, "codex-judge")
	_, err = act.OpenPR(context.Background(), shopRef)
	if err == nil || err.Error() != rests+"; no pane of magnum's review is live" {
		t.Errorf("o with no live pane of the review: %v, want %q", err, rests+"; no pane of magnum's review is live")
	}
}

// --role fx-fixer names the factory's fixer, which rests in this phase: its
// pane is focused if open, and with none open open says it rests while
// magnum re-reviews, never `magnum fix`.
func TestOpenOfTheFactorysFixerInReviewingSaysItRests(t *testing.T) {
	fo := newRereviewOpen(t)
	fo.fixerAt(t, store.SessionParked, "")
	if code := fo.cmd("open", shopRef, "--role", config.FactoryFixerRole); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, fo.out.String())
	}
	got := fo.errb.String()
	actContains(t, got, "zhuravel/trial#5: the factory's fixer fx-fixer is not at work: no pane of it is open; it rests while magnum "+
		"re-reviews c3c3c3c, and the loop goes on by itself after the review")
	if strings.Contains(got, "magnum fix") || len(fo.hd.focused) != 0 {
		t.Errorf("open of the resting fixer: %s, magnum's session focused %v", got, fo.hd.focused)
	}
}

// magnum's own fix loop in phase reviewing keeps its rule: open with no
// --role moves to the fixer's pane only while the fixer works (phase
// fixing), so while magnum re-reviews the loop's push it opens the judge's
// pane, as for any review (the twin of TestOpenFocusesTheFixerWhileItWorks).
func TestOpenOfMagnumsOwnLoopInReviewingFocusesTheJudge(t *testing.T) {
	h := newActHarness(t)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewing)
	h.session(pr.ID, store.RoleJudge, store.SessionLive, "mg-talkable-5-judge", "p_1", "w_1")
	h.session(pr.ID, "claude-fix", store.SessionLive, "mg-talkable-5-fix", "p_4", "w_1")
	b, err := json.Marshal(engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseReviewing, Role: "claude-fix", Head: "abc1234", Since: "abc1234",
		By: "magnum fix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetKV(context.Background(), engine.KVPRFix(pr.ID), string(b)); err != nil {
		t.Fatal(err)
	}
	if code := h.cmd("open", "5", "--no-reveal"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	if !slices.Equal(h.hd.focused, []string{"mg-talkable-5-judge"}) {
		t.Errorf("focused %v, want the judge's pane while magnum re-reviews the loop's push", h.hd.focused)
	}
}

// `magnum fix … brings it back` is said only where a fix is what brings the
// factory's fixer back: no loop runs (its work idle). A running loop whose
// fixer has no pane names its step and says the factory brings the fixer
// back at its next turn (fixing while the claim of its copy and the merge
// of the parent run first, its local review, its push, a next cycle in
// line); a first cycle in line says when it starts (the verdict's words); a
// loop held for you names what waits for you, and `magnum fix` only as the
// way to start a new fix in its place. Before, every one of them said
// "`magnum fix zhuravel/trial#5` brings it back".
func TestOpenOfAFactoryPRWithoutAFixerPaneSaysWhatBringsItBack(t *testing.T) {
	const notAtWork = "zhuravel/trial#5: the factory's fixer fx-fixer is not at work: no pane of it is open; "
	const next = ", and the factory brings the fixer back at its next turn"
	for _, tc := range []struct {
		name, phase string
		cycle       int
		setup       func(fo *factoryOpen)
		want        string
	}{
		{name: "no loop", phase: registry.PRWorkIdle, want: notAtWork + "`magnum fix zhuravel/trial#5` brings it back"},
		{name: "a first cycle in line", phase: registry.PRWorkQueued, cycle: 1,
			want: notAtWork + "its fix waits in line: it starts at the factory's next tick"},
		{name: "fixing", phase: registry.PRWorkFixing, cycle: 1,
			want: notAtWork + "its loop's cycle 1 of 3 is fixing: the claim of its copy and the merge of the parent come before the " +
				"fixer's turn" + next},
		{name: "its local review", phase: registry.PRWorkLocalReview, cycle: 1, want: notAtWork + "its loop's cycle 1 of 3 is at its local review" + next},
		{name: "its push", phase: registry.PRWorkPushing, cycle: 1, want: notAtWork + "its loop's cycle 1 of 3 pushes its fix" + next},
		{name: "a next cycle in line", phase: registry.PRWorkQueued, cycle: 2, want: notAtWork + "its loop's cycle 2 of 3 waits in line" + next},
		{name: "held", phase: registry.PRWorkHeld, cycle: 1,
			want: notAtWork + "its loop is held for you: `magnum status zhuravel/trial#5` says what; `magnum fix zhuravel/trial#5` starts a new " +
				"fix in its place"},
		{name: "held with calls", phase: registry.PRWorkHeld, cycle: 1,
			setup: func(fo *factoryOpen) {
				fo.f.file(trialRepo, 5, "loop.json", map[string]any{"needs_you": []string{"one", "two"}})
			},
			want: notAtWork + "its loop is held for you: its fixer left you 2 calls (`magnum status zhuravel/trial#5` lists them); " +
				"`magnum fix zhuravel/trial#5` starts a new fix in its place"},
		{name: "held for a merge", phase: registry.PRWorkHeld, cycle: 1, setup: func(fo *factoryOpen) { fo.f.held(trialRepo, 5) },
			want: notAtWork + "its loop is held for you: the merge of the parent waits for your y; `magnum fix zhuravel/trial#5` starts a " +
				"new fix in its place"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fo := newFactoryOpen(t, false)
			fo.w = fo.f.work(trialRepo, 5, tc.phase, tc.cycle, nil)
			if tc.setup != nil {
				tc.setup(fo)
			}
			fo.fixerAt(t, store.SessionParked, "")
			if code := fo.cmd("open", shopRef); code != 1 {
				t.Fatalf("exit %d, want 1: %s", code, fo.out.String())
			}
			actContains(t, fo.errb.String(), tc.want)
			if len(fo.hd.focused) != 0 || len(fo.fake.focused) != 0 {
				t.Errorf("focused magnum's %v, the factory's %v; want none", fo.hd.focused, fo.fake.focused)
			}
		})
	}
}
