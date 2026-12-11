package fixwork

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// The day's cap of loops (autofix_max_loops) and a conflict of the head
// with its base alone (FreeConflict): the base moved, not a fixer that goes
// round in circles, so a loop on that conflict alone starts past the cap,
// once per head.

// conflictAt is the item of a conflict of head with its base.
func conflictAt(head string) Item {
	return Item{Key: conflictKey(head), Class: ClassConflict, Kind: ItemConflict}
}

// startsBefore are n autofix starts in the 24 hours before now, an hour
// apart.
func startsBefore(now time.Time, n int) []time.Time {
	var out []time.Time
	for i := range n {
		out = append(out, now.Add(-time.Duration(i+1)*time.Hour))
	}
	return out
}

// conflictAlone is idleFacts with the day's three loops used and a
// conflict of the head with its base the only item: magnum's review at the
// head found nothing.
func conflictAlone() Facts {
	f := idleFacts()
	f.Items = []Item{conflictAt(fixHead)}
	f.Ledger.Starts = startsBefore(f.Now, 3)
	return f
}

// Live case: a loop on a review thread pushed a head that conflicts with
// master, which moved during the loop, and three loops had started on the
// PR that day. The day's cap held the merge as "3 loops today" for two more
// hours. A conflict alone starts its loop past the cap. Mutant: the cap's
// case without the FreeConflict exception.
func TestAConflictAloneStartsALoopPastTheDaysCap(t *testing.T) {
	f := conflictAlone()
	v, work, needs := DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "starts a fix loop on 1 conflict with the base")
	if len(work) != 1 || work[0].Kind != ItemConflict || len(needs) != 0 {
		t.Errorf("work %v, needs %v; want the conflict alone", work, needs)
	}
	if !FreeConflict(f, work, needs) {
		t.Error("the conflict alone is not free of the day's cap")
	}
}

// A conflict beside other work (a person's thread, magnum's review with
// findings) is a loop like any other: the day's cap holds it as before.
func TestAConflictBesideOtherWorkKeepsTheDaysCap(t *testing.T) {
	for name, edit := range map[string]func(f *Facts){
		"a person's thread": func(f *Facts) { f.Items = append(f.Items, personThread(4100)) },
		"magnum's findings": func(f *Facts) {
			f.Sum.Counts = [4]int{0, 0, 1, 0}
			f.Items = append(f.Items, Item{Key: ReviewKey(f.Sum.RunID), Class: ClassMagnum, Kind: ItemFindings, URL: f.Sum.URL})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := conflictAlone()
			edit(&f)
			v, work, needs := DecideOpen(f)
			wantVerdict(t, v, OpenNeedsYou, "3 loops today: f starts another")
			if len(work) != 0 {
				t.Errorf("work %v under the day's cap", work)
			}
			if w, _ := SortOpen(f.Items, f.Ledger); FreeConflict(f, w, needs) {
				t.Errorf("the conflict beside %s is free of the day's cap", name)
			}
		})
	}
}

// The conflict is free once per head: a loop on it that ended without
// handing it (its run failed, the daemon refused the fixer's merge) leaves
// the same conflict at the same head, and the next loop on it waits for
// the day's cap as any other. A conflict at a head the fixer pushed since is
// free again. Mutant: FreeConflict without the head's check.
func TestASecondConflictLoopOnTheSameHeadKeepsTheDaysCap(t *testing.T) {
	f := conflictAlone()
	f.Ledger.ConflictLoop = fixHead
	v, work, _ := DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "3 loops today: f starts another")
	if len(work) != 0 {
		t.Errorf("work %v: a second free loop on the conflict at the same head", work)
	}
	f.Ledger.Starts = startsBefore(f.Now, 2) // under the cap it starts, and counts as any loop does
	v, work, needs := DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "starts a fix loop on 1 conflict with the base")
	if FreeConflict(f, work, needs) {
		t.Error("the second loop on the conflict at the same head is free of the day's cap")
	}
	f = conflictAlone()
	f.Ledger.ConflictLoop = fixPushed // the last free loop was at an earlier head
	v, _, _ = DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "starts a fix loop on 1 conflict with the base")
}

// A handed conflict (a loop that ended final at the head was handed it: the
// fixer aborted the merge, or the base moved again on the same head) needs
// you, cap or no cap: it is never work again at that head.
func TestAHandedConflictNeedsYouPastTheDaysCap(t *testing.T) {
	f := conflictAlone()
	f.Ledger.Handed = map[string]time.Time{conflictKey(fixHead): f.Now.Add(-time.Hour)}
	v, work, _ := DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "conflict with the base")
	if len(work) != 0 || len(v.Needs) != 1 || v.Needs[0].Reason != ReasonConflict {
		t.Errorf("work %v, needs %+v; want the conflict needing you", work, v.Needs)
	}
}

// The conflict alone is free of the cap only where the loop is the merge
// alone: a review of magnum's at the head that leaves the fixer work (a
// loop already worked on it, so it is no item) makes the loop's start a fix
// of that review, and a person's handed item beside it needs you at the cap
// (rule 8), as before.
func TestAConflictWhoseLoopIsNoMergeAloneKeepsTheDaysCap(t *testing.T) {
	f := conflictAlone()
	f.Sum.Counts = [4]int{0, 0, 1, 0}
	f.Ledger.Reviews = []string{ReviewKey(f.Sum.RunID)}
	v, _, _ := DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "3 loops today: f starts another")
	f = conflictAlone()
	th := personThread(4100)
	f.Items = append(f.Items, th)
	f.Ledger.Handed = map[string]time.Time{th.Key: f.Now.Add(-2 * time.Hour)}
	v, work, _ := DecideOpen(f)
	wantVerdict(t, v, OpenNeedsYou, "1 item needs you")
	if len(work) != 0 {
		t.Errorf("work %v beside a person's item at the day's cap", work)
	}
}

// The holds before the cap (your stop, the backoff after loops that failed
// before their first turn) and after it (`magnum pause`, quiet hours, the
// hands off after your push, the settle) hold the free conflict as any
// start.
func TestAConflictAloneWaitsForTheOtherHolds(t *testing.T) {
	quiet := func(f *Facts) {
		f.Settle.QuietHours = "03:00-10:00"
		f.Now = time.Date(2026, 11, 7, 4, 0, 0, 0, time.Local)
		f.PR.HeadChangedAt, f.Ledger.Spell = f.Now.Add(-time.Hour), Spell{}
		f.PR.ActivityAt = new(f.Now.Add(-30 * time.Minute))
		f.Ledger.Starts = startsBefore(f.Now, 3)
	}
	for name, c := range map[string]struct {
		edit func(f *Facts)
		why  string
	}{
		"your stop": {func(f *Facts) { f.Ledger.Stopped = &StopHold{Head: fixHead, At: f.Now.Add(-time.Minute)} }, "you stopped its fix loop"},
		"the start-failure backoff": {func(f *Facts) {
			f.Ledger.StartFail = &StartFail{Head: fixHead, Fails: 1, At: f.Now.Add(-time.Minute), Next: f.Now.Add(10 * time.Minute)}
		}, "the fix loop's start failed at a1a1a1a"},
		"magnum pause": {func(f *Facts) { f.Pause = "magnum paused" }, "magnum paused: 1 conflict with the base waits"},
		"quiet hours":  {quiet, "quiet hours (03:00-10:00): 1 conflict with the base waits until 10:00"},
		"hands off": {func(f *Facts) {
			f.Ledger.FixerHeads = nil
			f.PR.HeadChangedAt, f.PR.ActivityAt = f.Now.Add(-10*time.Minute), new(f.Now.Add(-10*time.Minute))
		}, "hands off until"},
		"the settle": {func(f *Facts) {
			f.PR.HeadChangedAt, f.PR.ActivityAt = f.Now.Add(-10*time.Minute), new(f.Now.Add(-time.Minute))
		}, "settling: 1 conflict with the base waits"},
	} {
		t.Run(name, func(t *testing.T) {
			f := conflictAlone()
			c.edit(&f)
			v, work, _ := DecideOpen(f)
			wantVerdict(t, v, OpenWaits, c.why)
			if len(work) != 0 {
				t.Errorf("work %v under %s", work, name)
			}
		})
	}
}

// A manual repository's head no review of magnum's stands at (no review:
// nothing for the loop but the merge) frees its conflict alone too.
func TestAConflictAloneOnAManualHeadStartsPastTheDaysCap(t *testing.T) {
	f := conflictAlone()
	f.Manual, f.Sum = true, nil
	f.PR.ReviewedSHA, f.PR.State = nil, store.PRReviewed
	v, work, needs := DecideOpen(f)
	wantVerdict(t, v, OpenFixing, "starts a fix loop on 1 conflict with the base")
	if !FreeConflict(f, work, needs) {
		t.Error("the conflict alone of a manual head is not free of the day's cap")
	}
}
