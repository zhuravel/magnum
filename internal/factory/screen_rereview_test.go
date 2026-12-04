package factory

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// rereviewHead is the head a fix loop pushed in the re-review rows: b2c3d4e,
// short.
var rereviewHead = "b2c3d4e" + strings.Repeat("0", 33)

// rereviewPR makes magnum's registry say of the published task's PR #4530
// that the factory's fix loop pushed rereviewHead in cycle 1 of 5 and waits
// on magnum's re-review of it, magnum's row in state at head.
func (r *screenRig) rereviewPR(state, head string, edit func(*PRState)) {
	r.t.Helper()
	r.pr(4530, func(v *PRState) {
		v.OpenWatch, v.State, v.Head = false, state, head
		v.Fixing, v.Fix = true, engine.FixState{Cycle: 1, Cap: 5, Phase: engine.FixPhaseReviewing, Role: "fx-fixer", Head: rereviewHead,
			StartedAt: screenNow.Add(-20 * time.Minute)}
		if edit != nil {
			edit(v)
		}
	})
}

// A fix loop that pushed and waits on magnum's re-review of its push waits
// on magnum, not on an agent: its fixer rests until the review ends. Its
// words lead with the review and keep "re-reviews" and the pushed head in
// the short form the narrow column shows; the moving mark is on only while
// magnum's round runs at the loop's head, and the row's PR tells o to open
// the review's pane. Before, the row said "agent: magnum fixes #4530" with
// the moving mark in every state of the review, so the column read as the
// fixer at work, and o tried the fixer, whose pane is not open.
func TestAFixLoopThatWaitsOnMagnumsReReviewWaitsOnMagnum(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12320", 4530)
	for _, state := range []string{store.PRClaiming, store.PRReviewing, store.PRVerifying} {
		r.rereviewPR(state, rereviewHead, nil)
		row := rowOf(t, r.data(time.Time{}), "PR-12320")
		want := tui.WaitsOn{Who: "magnum", What: "magnum re-reviews #4530 at b2c3d4e (fix cycle 1 of 5)", Short: "magnum re-reviews #4530 at b2c3d4e"}
		if row.Group != tui.GroupWaits || row.Mark != tui.MarkWorking || len(row.WaitsOn) != 1 || row.WaitsOn[0] != want {
			t.Errorf("%s: the row %+v, mark %v; want magnum at work with %+v", state, row.WaitsOn, row.Mark, want)
		}
		if row.PR == nil || !row.PR.Fixing || !row.PR.Rereview || !row.PR.ReviewRuns {
			t.Errorf("%s: the row's PR %+v, want a loop that waits on a review that runs", state, row.PR)
		}
	}
}

// While magnum's re-review of the loop's push has not started, the row
// says that it waits to start, with the reason the screen knows, and has
// no moving mark: nothing works on the PR. Once magnum's row moves into its
// round at the loop's head, the row's words and mark change, so the frame
// (cached by the data's fingerprint) is drawn again.
func TestAReReviewThatWaitsToStartSaysSoWithoutTheMovingMark(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12320", 4530)
	for _, tc := range []struct {
		name, state, head, reviewed string
		want                        tui.WaitsOn
	}{
		{name: "queued", state: store.PRQueued, head: rereviewHead,
			want: tui.WaitsOn{Who: "magnum", What: "magnum re-reviews #4530 at b2c3d4e next: its round waits to start (fix cycle 1 of 5)",
				Short: "magnum re-reviews #4530 at b2c3d4e next"}},
		{name: "re-review pending", state: store.PRRereviewPending, head: rereviewHead,
			want: tui.WaitsOn{Who: "magnum", What: "magnum re-reviews #4530 at b2c3d4e next: its round waits to start (fix cycle 1 of 5)",
				Short: "magnum re-reviews #4530 at b2c3d4e next"}},
		{name: "paused", state: store.PRPaused, head: rereviewHead,
			want: tui.WaitsOn{Who: "magnum", What: "magnum re-reviews #4530 at b2c3d4e next: magnum's reviews are paused (fix cycle 1 of 5)",
				Short: "magnum re-reviews #4530 at b2c3d4e next"}},
		{name: "a round on another head", state: store.PRReviewing, head: prHead,
			want: tui.WaitsOn{Who: "magnum", What: "magnum re-reviews #4530 at b2c3d4e next: magnum reviews a1b2c3d first (fix cycle 1 of 5)",
				Short: "magnum re-reviews #4530 at b2c3d4e next"}},
		{name: "reviewed", state: store.PRReviewed, head: rereviewHead, reviewed: rereviewHead,
			want: tui.WaitsOn{Who: "magnum", What: "magnum re-reviewed #4530 at b2c3d4e: the fix loop goes on at its next turn (fix cycle 1 of 5)",
				Short: "magnum re-reviewed #4530 at b2c3d4e"}},
	} {
		r.rereviewPR(tc.state, tc.head, func(v *PRState) { v.ReviewedSHA = tc.reviewed })
		row := rowOf(t, r.data(time.Time{}), "PR-12320")
		if row.Group != tui.GroupWaits || row.Mark != tui.MarkWaits || len(row.WaitsOn) != 1 || row.WaitsOn[0] != tc.want {
			t.Errorf("%s: the row %+v, mark %v; want it waiting, no moving mark, with %+v", tc.name, row.WaitsOn, row.Mark, tc.want)
		}
		if row.PR == nil || !row.PR.Rereview || row.PR.ReviewRuns {
			t.Errorf("%s: the row's PR %+v, want a loop that waits on a review that does not run", tc.name, row.PR)
		}
	}

	r.rereviewPR(store.PRQueued, rereviewHead, nil)
	queued := rowOf(t, r.data(time.Time{}), "PR-12320")
	r.rereviewPR(store.PRReviewing, rereviewHead, nil)
	running := rowOf(t, r.data(time.Time{}), "PR-12320")
	if queued.Mark == running.Mark || reflect.DeepEqual(queued.WaitsOn, running.WaitsOn) || reflect.DeepEqual(queued.PR, running.PR) {
		t.Errorf("magnum's row from queued to reviewing changed nothing the frame draws: %+v %v %+v, then %+v %v %+v", queued.WaitsOn,
			queued.Mark, queued.PR, running.WaitsOn, running.Mark, running.PR)
	}
}

// magnum's own fix loop shares the words: its loop in phase reviewing waits
// on magnum's re-review of its push too (fixingWait serves both owners), on
// a task's row and on your own PR's.
func TestMagnumsOwnFixLoopInReviewingWaitsOnMagnumToo(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12320", 4530)
	own := func(v *PRState) {
		v.State, v.Head = store.PRReviewing, rereviewHead
		v.Fixing, v.Fix = true, engine.FixState{Cycle: 2, Cap: 3, Phase: engine.FixPhaseReviewing, Role: "claude-fix", Head: rereviewHead}
	}
	r.pr(4530, own)
	r.own(82, 4612, own)
	d := r.data(time.Time{})
	for key, n := range map[string]string{"PR-12320": "4530", "#4612": "4612"} {
		row := rowOf(t, d, key)
		want := tui.WaitsOn{Who: "magnum", What: "magnum re-reviews #" + n + " at b2c3d4e (fix cycle 2 of 3)", Short: "magnum re-reviews #" + n + " at b2c3d4e"}
		if row.Mark != tui.MarkWorking || len(row.WaitsOn) != 1 || row.WaitsOn[0] != want || row.PR == nil || !row.PR.Rereview || !row.PR.ReviewRuns {
			t.Errorf("%s: the row %+v, mark %v, PR %+v; want magnum at work with %+v", key, row.WaitsOn, row.Mark, row.PR, want)
		}
	}
}

// Every other phase of a loop keeps its words and its fixer: the row of a
// loop at work is the agent's, and its PR says no re-review.
func TestAFixLoopAtWorkKeepsItsWords(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12320", 4530)
	r.rereviewPR(store.PRReviewed, prHead, func(v *PRState) { v.Fix.Phase = engine.FixPhaseFixing })
	row := rowOf(t, r.data(time.Time{}), "PR-12320")
	want := tui.WaitsOn{Who: "agent", What: "magnum fixes #4530 (cycle 1 of 5)", Short: "magnum fixes #4530"}
	if row.Mark != tui.MarkWorking || row.WaitsOn[0] != want || row.PR == nil || row.PR.Rereview || row.PR.ReviewRuns {
		t.Errorf("a loop at work: the row %+v, mark %v, PR %+v; want the agent's %+v", row.WaitsOn, row.Mark, row.PR, want)
	}
}

// A PR the factory fixes whose loop waits on magnum's re-review never makes
// o ask the restore's question, its judge parked or not: open's rule for
// such a PR focuses a live pane of magnum's review and never restores one
// (cli/open_factory.go), so PRStates says open restores nothing
// (openFacts) and the row's PR carries no restore. Its PR tells o the
// re-review, which magnum's row runs now at the loop's head.
func TestAReReviewRowOfAPRTheFactoryFixesAsksNoRestore(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	head := strings.Repeat("ab", 20)
	pr := magnumPR(t, st, 7, head, nil)
	if err := st.TransitionPR(ctx, pr.ID, nil, store.PRReviewing, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateSession(ctx, store.Session{PRID: pr.ID, Role: store.RoleJudge, State: store.SessionParked, AgentName: new("mg-judge")}); err != nil {
		t.Fatal(err)
	}
	setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour), By: "magnum fix --handover"})
	factoryWork(t, registrytest.OpenFile(t, l.FactoryDB(), registry.Options{}), 7, registry.PRWorkReviewing, 1, nil)
	ref := PRRef{"example/shop", 7}
	views, err := NewMagnum(l, openWatchConfig()).PRStates(ctx, []PRRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	v := views[ref]
	if v.OpenRestores || !v.Fixing || v.Fix.Phase != engine.FixPhaseReviewing {
		t.Fatalf("a PR the factory fixes, its loop in reviewing, its judge parked: restores %v, loop %v %+v; want no restore, the loop "+
			"in reviewing", v.OpenRestores, v.Fixing, v.Fix)
	}
	if p := screenPR(v, clockOf(nil, screenNow)); p == nil || p.Restores || !p.Rereview || !p.ReviewRuns {
		t.Errorf("its row's PR %+v, want a re-review that runs and no restore", p)
	}
}
