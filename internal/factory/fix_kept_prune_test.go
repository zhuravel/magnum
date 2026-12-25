package factory

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// mergedAgo makes magnum's registry say that the rig's PR merged ago.
func (k *keptRig) mergedAgo(ago time.Duration) {
	at := k.r.clock.Now().Add(-ago)
	k.h.e.d.Magnum = &fakeMagnum{prs: map[PRRef]PRState{k.pr: {Ref: k.pr, Found: true, GHState: store.GHMerged, MergedAt: &at}}}
}

// pruneIn runs the hourly pass after d.
func (k *keptRig) pruneIn(d time.Duration) {
	now := k.r.clock.Now().Add(d)
	k.r.clock.Set(now)
	k.h.e.pruneKept(k.h.ctx, now)
}

const keptDay = 24 * time.Hour

// A commit the end of a loop kept just now stays 14 days from its keep,
// however long ago its PR merged: a factory that was off for two weeks
// ends the loop at its first tick, and that tick's prune deleted the ref
// fix.ended had just named (real git).
func TestACommitKeptLongAfterThePRMergedStaysFourteenDays(t *testing.T) {
	k := newKeptRig(t)
	k.h.e.d.Fixes = newFakeMagnumFixes(k.r.reg)
	k.mergedAgo(15 * keptDay)
	mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
	k.h.e.fixLane(k.h.ctx)
	ref := fixKeptRef(5, mine)
	if got := k.r.ref(k.clone, ref); got != mine {
		t.Fatalf("the loop's end kept %q, want the fixer's commit", got)
	}
	k.pruneIn(0)
	if got := k.r.ref(k.clone, ref); got != mine || len(k.kept()) != 1 {
		t.Fatalf("after the same tick's prune the ref is %q, the ledger %+v; want the commit kept", got, k.kept())
	}
	k.pruneIn(13 * keptDay)
	if got := k.r.ref(k.clone, ref); got != mine {
		t.Fatalf("13 days after the keep the ref is %q, want the commit kept", got)
	}
	k.pruneIn(keptDay)
	if got := k.r.ref(k.clone, ref); got != "" || len(k.kept()) != 0 {
		t.Errorf("14 days after the keep the ref is %q, the ledger %+v; want both gone", got, k.kept())
	}
}

// A kept ref whose keep has no time, one with no record and one whose
// record an older build adopted, starts its 14 days when the pass finds
// it; a ref whose commit the PR's head holds has nothing to keep, and goes
// with its PR's 14 days alone (real git).
func TestAKeptRefWithNoTimeStaysFourteenDaysFromItsAdoption(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recorded bool
	}{{"no record", false}, {"a record with no time", true}} {
		t.Run(tc.name, func(t *testing.T) {
			k := newKeptRig(t)
			held := k.r.gitIn(k.pc.Path, "rev-parse", "HEAD") // the PR's head, which a remote holds
			mine := k.r.commit(k.pc.Path, "fix.txt", "the fixer's\n")
			ref, covered := fixKeptRef(5, mine), fixKeptRef(5, held)
			k.r.gitIn(k.pc.Path, "update-ref", ref, mine)
			k.r.gitIn(k.pc.Path, "update-ref", covered, held)
			if tc.recorded {
				k.h.e.noteKept(k.h.ctx, k.w, []fixwork.KeptCommit{{Ref: ref, SHA: mine, Commits: 1, Clone: k.clone}})
			}
			k.mergedAgo(15 * keptDay)
			k.pruneIn(0)
			if got := k.r.ref(k.clone, ref); got != mine || len(k.kept()) != 1 || !k.kept()[0].At.IsZero() {
				t.Fatalf("after the first pass the ref is %q, the ledger %+v; want it kept, adopted with no time of a keep", got, k.kept())
			}
			if got := k.r.ref(k.clone, covered); got != "" {
				t.Errorf("the ref of a commit the PR's head holds is %q, want it gone with its PR's 14 days", got)
			}
			k.pruneIn(13 * keptDay)
			if got := k.r.ref(k.clone, ref); got != mine {
				t.Fatalf("13 days after its adoption the ref is %q, want it kept", got)
			}
			k.pruneIn(keptDay)
			if got := k.r.ref(k.clone, ref); got != "" || len(k.kept()) != 0 {
				t.Errorf("14 days after its adoption the ref is %q, the ledger %+v; want both gone", got, k.kept())
			}
		})
	}
}
