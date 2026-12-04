package waits

import (
	"slices"
	"testing"
)

// Every class of the table has an actor; a class whose actor is you says
// why magnum did not do it (NotAuto) and what happens after your move
// (After); a class that waits on someone else says what they do now (Now);
// a class left alone says why magnum leaves it (NotAuto). No class is
// listed twice, and a class the table does not know has no words.
func TestEveryClassHasItsWords(t *testing.T) {
	cs := Classes()
	if len(cs) < 40 {
		t.Fatalf("the table holds %d classes, fewer than today's screen has causes", len(cs))
	}
	seen := map[Class]bool{}
	for _, c := range cs {
		if c == "" || seen[c] {
			t.Errorf("class %q is empty or listed twice", c)
		}
		seen[c] = true
		i := Info(c)
		switch {
		case i.Actor == "":
			t.Errorf("%s: no actor", c)
		case i.LeftAlone && i.NotAuto == "":
			t.Errorf("%s: left alone without why magnum leaves it", c)
		case i.Actor == ActorYou && (i.NotAuto == "" || i.After == ""):
			t.Errorf("%s: on you without its not-automatic words (%q) or what follows the move (%q)", c, i.NotAuto, i.After)
		case i.Actor != ActorYou && !i.LeftAlone && i.Now == "":
			t.Errorf("%s: on %s without what they do now", c, i.Actor)
		}
		if i.Actor == ActorYou && i.Now != "" {
			t.Errorf("%s: on you, yet it says what someone else does now: %q", c, i.Now)
		}
	}
	if i := Info("no_such_class"); i != (ClassInfo{}) {
		t.Errorf("an unknown class has words: %+v", i)
	}
}

// The classes left alone are the spec's (5.2, rule 3 of 5.3): muted, a
// draft, a head in a fork, opened before magnum watched, not watched, not
// reviewed; none of them waits on you, and no other class is left alone.
func TestLeftAloneClassesNeverWaitOnYou(t *testing.T) {
	var alone []Class
	for _, c := range Classes() {
		i := Info(c)
		if !i.LeftAlone {
			continue
		}
		alone = append(alone, c)
		if i.Actor == ActorYou {
			t.Errorf("%s is left alone, yet it waits on you", c)
		}
	}
	want := []Class{ClassMuted, ClassDraft, ClassFork, ClassNotWatched, ClassBaseline, ClassNotReviewed}
	slices.Sort(alone)
	slices.Sort(want)
	if !slices.Equal(alone, want) {
		t.Errorf("left alone: %q, want %q", alone, want)
	}
}

// The merge judge's classes map onto the table: each one the judge gives
// has its class, a new approval on you while nobody is asked and on the
// reviewers once someone is.
func TestEveryMergeClassHasItsWaitClass(t *testing.T) {
	for _, m := range []MergeClass{MergeYours, MergePast, NewApproval, ChecksOwed, Conflicts, BlockedUnknown, NoApproval} {
		for _, asked := range []bool{false, true} {
			c := MergeWaitClass(m, asked)
			if Info(c).Actor == "" {
				t.Errorf("%s (asked %v): class %q is not in the table", m, asked, c)
			}
		}
	}
	if MergeWaitClass(NewApproval, false) != ClassNewApproval || MergeWaitClass(NewApproval, true) != ClassNewApprovalAsked {
		t.Error("a new approval is not yours to ask while nobody is asked, or not the reviewers' once someone is")
	}
	for m, want := range map[MergeClass]Actor{MergeYours: ActorYou, MergePast: ActorYou, ChecksOwed: ActorCI, Conflicts: ActorYou,
		BlockedUnknown: ActorYou, NoApproval: ActorReviewers} {
		if got := Info(MergeWaitClass(m, false)).Actor; got != want {
			t.Errorf("%s waits on %s, want %s", m, got, want)
		}
	}
	if got := Info(MergeWaitClass(MergeYours, false)).NotAuto; got != "magnum never merges" {
		t.Errorf("a merge left to you is not automatic because %q", got)
	}
}
