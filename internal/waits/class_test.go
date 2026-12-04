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
			c := MergeWaitClass(MergeVerdict{Class: m}, asked)
			if Info(c).Actor == "" {
				t.Errorf("%s (asked %v): class %q is not in the table", m, asked, c)
			}
		}
	}
	if MergeWaitClass(MergeVerdict{Class: NewApproval}, false) != ClassNewApproval ||
		MergeWaitClass(MergeVerdict{Class: NewApproval}, true) != ClassNewApprovalAsked {
		t.Error("a new approval is not yours to ask while nobody is asked, or not the reviewers' once someone is")
	}
	for m, want := range map[MergeClass]Actor{MergeYours: ActorYou, MergePast: ActorYou, ChecksOwed: ActorCI, Conflicts: ActorYou,
		BlockedUnknown: ActorYou, NoApproval: ActorReviewers} {
		if got := Info(MergeWaitClass(MergeVerdict{Class: m}, false)).Actor; got != want {
			t.Errorf("%s waits on %s, want %s", m, got, want)
		}
	}
	if got := Info(MergeWaitClass(MergeVerdict{Class: MergeYours}, false)).NotAuto; got != "magnum never merges" {
		t.Errorf("a merge left to you is not automatic because %q", got)
	}
}

// A merge GitHub blocks for a cause magnum cannot see past takes the class
// of the judge's cause, each with its own true words: a branch behind its
// base (yours: magnum never updates a branch), a merge state GitHub is
// still computing or magnum read at another head (magnum reads it again at
// its next poll: on magnum), a draft (yours: magnum never marks a PR
// ready), and a block it cannot read the rule of.
func TestABlockedMergeTakesTheClassOfItsCause(t *testing.T) {
	head, other := "a1b2c3d4e5f6", "9f8e7d6c5b4a"
	for _, c := range []struct {
		name  string
		f     MergeFacts
		want  Class
		actor Actor
	}{
		{"behind its base", MergeFacts{Decision: "APPROVED", MergeState: "BEHIND", Head: head}, ClassBehind, ActorYou},
		{"GitHub still computing", MergeFacts{Decision: "APPROVED", MergeState: "UNKNOWN", Head: head}, ClassMergeUnread, ActorMagnum},
		{"read at another head", MergeFacts{Decision: "APPROVED", MergeState: "CLEAN", MergeStateHead: other, Head: head}, ClassMergeUnread,
			ActorMagnum},
		{"a draft", MergeFacts{Decision: "APPROVED", Draft: true, Head: head}, ClassMergeDraft, ActorYou},
		{"blocked, the rule unread", MergeFacts{Decision: "APPROVED", MergeState: "BLOCKED", Head: head}, ClassBlockedUnknown, ActorYou},
	} {
		v := JudgeMerge(c.f, mergeNow)
		if v.Class != BlockedUnknown {
			t.Fatalf("%s: the judge says %s, not blocked", c.name, v.Class)
		}
		if got := MergeWaitClass(v, false); got != c.want || Info(got).Actor != c.actor {
			t.Errorf("%s: class %s on %s, want %s on %s", c.name, got, Info(got).Actor, c.want, c.actor)
		}
	}
	if got := Info(ClassBehind).NotAuto; got != "magnum never updates a branch with its base by itself" {
		t.Errorf("behind its base is not automatic because %q", got)
	}
	if got := Info(ClassMergeUnread).Now; got != "magnum reads the merge state at the head again in a few minutes" {
		t.Errorf("an unread merge state: now %q", got)
	}
}

// The actors in the why's words: "waits on the factory", never "waits on
// factory" or a column word.
func TestActorsSayTheirWords(t *testing.T) {
	for a, want := range map[Actor]string{ActorYou: "you", ActorMagnum: "magnum", ActorFactory: "the factory", ActorCI: "CI",
		ActorGitHub: "GitHub", ActorReviewers: "the reviewers", ActorAuthor: "the person you asked", ActorNobody: "nobody"} {
		if got := a.Words(); got != want {
			t.Errorf("%s says %q, want %q", a, got, want)
		}
	}
}
