package factory

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// The card drawn from a held loop's own record (fillLoopNeeds) shows only
// while the loop ended needing you, its work is held and its attention is
// not lifted: a lifted attention (you answered it), work that is no longer
// held (the loop went back to idle), and an attention or an end for another
// cause than needs_you show nothing, though magnum's row holds no attention
// of the loop's yet. Mutants: each condition of the gate dropped.
func TestAHeldLoopsRecordShowsNoCardOnceItsAttentionIsLiftedOrItsEndIsNotAHeldNeed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase string
		edit  func(*fixLoop)
	}{
		{"its attention is lifted", registry.PRWorkHeld, func(l *fixLoop) { l.Attention.Lifted = time.Now() }},
		{"its work is idle", registry.PRWorkIdle, func(*fixLoop) {}},
		{"its attention is for another cause", registry.PRWorkHeld, func(l *fixLoop) { l.Attention.Cause, l.Ended = causeFailed, causeFailed }},
		{"it ended for another cause", registry.PRWorkHeld, func(l *fixLoop) { l.Ended = causeFailed }},
		{"it ended needing you (the live case)", registry.PRWorkHeld, func(*fixLoop) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, st := magnumLayout(t)
			reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
			_, carried := carriedCycle(t, l)
			head := strings.Repeat("ab", 20)
			pr := magnumPR(t, st, 23, head, nil)
			setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
			w := factoryWork(t, reg, 23, tc.phase, 2, nil)
			last := filepath.Join(l.ReviewDir("factory-fix", "fix", int(w.ID), head), "fx-fixer.md")
			writeReport(t, last, reportText("r-cycle-2"))
			loop := fixLoop{StartedAt: time.Now().Add(-time.Hour), By: "autofix", Carried: carried, Ended: causeNeedsYou,
				Attention: &loopAttention{Why: callsMsg(last, 23, carried), Cause: causeNeedsYou, At: time.Now().Add(-time.Minute)}}
			tc.edit(&loop)
			writeWorkFile(t, l, 23, fixLoopFile, loop)
			if err := st.TransitionPR(t.Context(), pr.ID, nil, store.PRReviewing, nil); err != nil {
				t.Fatal(err)
			}
			c := callsData(t, l).Cards[-pr.ID].Question
			if live := tc.name == "it ended needing you (the live case)"; live != (c != nil) {
				t.Fatalf("a card %+v, want one only for a held loop that ended needing you with its attention up", c)
			}
		})
	}
}
