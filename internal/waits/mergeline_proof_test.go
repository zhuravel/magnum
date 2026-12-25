package waits

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every state the types of the merge line allow, by its literal, so that a
// state added to them is missing here until someone says what it means for
// a "yes" (TestTheProofsStatesAreAllOfTheTypes).
var (
	mlRounds = []string{"", "due", "runs", "unknown"}
	mlFixes  = []string{"", "works", "pushed", "queued", "held", "capped", "stopped", "failed", "off", "paused", "no_fixer", "daily_cap", "restart",
		"unread", "stale"}
	mlProofs = []string{"", "soon", "counted", "settling"}
	mlCI     = []string{"", "passed", "none", "failed", "runs", "missing"}
	mlStage  = []string{"", "first", "deploying", "retrying", "unread", "unlisted", "cut"}
)

// "yes" is one positive proof: over every combination of the round, the fix
// loop, the count, its proof, the checks and the staging deploy that the
// types allow, and of a state no build knows yet, the answer is "yes" only
// where a look counted nothing open and the combinations listed here say
// that no review and no fixer comes. Without the proof the same combination
// is never "yes": "not known yet" while a look comes, else the author's
// call.
func TestYesIsOnlyForTheListedStates(t *testing.T) {
	t.Parallel()
	const later = "a_later_builds"
	rests := []string{"", "capped", "stopped", "failed", "off", "paused", "no_fixer", "daily_cap"}
	seen := map[MergeAnswer]int{}
	one := func(round, fix, proof, ci, stage string, optional, due bool, open MergeOpen) {
		l := MergeLineOf(mlWith(func(f *MergeLineFacts) {
			f.Round, f.Proof, f.CI, f.Staging = MergeRound(round), MergeProof(proof), MergeCI(ci), MergeStaging(stage)
			f.Fix, f.Due, f.Open = MergeFix{State: MergeFixState(fix), Cycle: 2, Cap: 5, Optional: optional}, due, open
		}))
		free := round == "" && !due && open == (MergeOpen{}) && (slices.Contains(rests, fix) || fix == "held" && optional) &&
			(ci == "passed" || ci == "none") && (stage == "" || stage == "cut")
		if got, want := l.Answer == MergeYes, free && proof == "counted" && stage == ""; got != want {
			t.Fatalf("round %q, loop %q (optional %v), due %v, proof %q, open %+v, checks %q, staging %q: %q, want a yes: %v", round, fix, optional,
				due, proof, open, ci, stage, l.Public, want)
		}
		if got, want := l.Answer == MergeYourCall, free && proof != "soon" && proof != "settling" && (proof != "counted" || stage == "cut"); got != want {
			t.Fatalf("round %q, loop %q (optional %v), due %v, proof %q, open %+v, checks %q, staging %q: %q, want your call: %v", round, fix,
				optional, due, proof, open, ci, stage, l.Public, want)
		}
		seen[l.Answer]++
	}
	for _, round := range append(slices.Clone(mlRounds), later) {
		for _, fix := range append(slices.Clone(mlFixes), later) {
			for _, proof := range append(slices.Clone(mlProofs), later) {
				for _, ci := range append(slices.Clone(mlCI), later) {
					for _, stage := range append(slices.Clone(mlStage), later) {
						for _, open := range []MergeOpen{{}, {Others: 1}, {Magnum: 1}, {Conflict: true}} {
							for bits := range 4 {
								one(round, fix, proof, ci, stage, bits&1 != 0, bits&2 != 0, open)
							}
						}
					}
				}
			}
		}
	}
	for _, a := range []MergeAnswer{MergeYes, MergeYourCall, MergeNotYet, MergeNotKnown} {
		if seen[a] == 0 {
			t.Errorf("no combination answers %q", a)
		}
	}
	for name, change := range map[string]func(*MergeLineFacts){
		"a round": func(f *MergeLineFacts) { f.Round = later },
		"a loop":  func(f *MergeLineFacts) { f.Fix.State = later },
	} {
		const want = "**Merge:** not known yet. Magnum cannot tell who works on it: Magnum cannot tell whether a review or a fix of `a1b2c3d` still comes. 2 optional left."
		if l := MergeLineOf(mlWith(change)); l.Public != want || l.Short != "looking" {
			t.Errorf("%s of a later build: %q, %q\nwant %q", name, l.Public, l.Short, want)
		}
		if l := MergeLineOf(mlWith(func(f *MergeLineFacts) { change(f); f.Problems = 1 })); strings.Contains(l.Public, "Nobody") {
			t.Errorf("%s of a later build beside a problem says that nobody works on the PR: %q", name, l.Public)
		}
	}
}

// The product above covers every constant of its types: a state added to
// mergeline.go fails here until the lists, and so the proof, name it.
func TestTheProofsStatesAreAllOfTheTypes(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "mergeline.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][]string{}
	for _, d := range file.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			typ, ok := v.Type.(*ast.Ident)
			if !ok {
				continue
			}
			for _, x := range v.Values {
				lit, ok := x.(*ast.BasicLit)
				if !ok {
					t.Fatalf("a constant of %s is no literal", typ.Name)
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				found[typ.Name] = append(found[typ.Name], text)
			}
		}
	}
	for typ, want := range map[string][]string{"MergeRound": mlRounds, "MergeFixState": mlFixes, "MergeProof": mlProofs, "MergeCI": mlCI,
		"MergeStaging": mlStage} {
		if got := slices.Sorted(slices.Values(found[typ])); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
			t.Errorf("%s has the states %q, the proof's test lists %q: say what the new one means for a yes", typ, got, want)
		}
	}
}

// "Your call" says what magnum knows (its own review, the checks, the
// approval) and that nobody checked the other reviewers' threads, in the
// local form too.
func TestYourCallSaysWhatWasNotChecked(t *testing.T) {
	t.Parallel()
	l := MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Proof = MergeProofNone }))
	if want := "merge: your call · magnum's review has no open problem, CI passed, approved · threads of other reviewers were not checked · 2 optional left"; l.Local != want {
		t.Errorf("local\n  %s\nwant\n  %s", l.Local, want)
	}
	l = MergeLineOf(mlWith(func(f *MergeLineFacts) {
		f.Verdict, f.Staging = MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy}, "cut"
	}))
	if want := "merge: your call · magnum's review has no open problem, CI passed, approved · GitHub blocks the merge and does not say why · " +
		"magnum read only a part of the list of its files, which can miss a migration that needs a staging deploy first · 2 optional left"; l.Local != want {
		t.Errorf("local\n  %s\nwant\n  %s", l.Local, want)
	}
	// A link beside a count of nothing is no open item.
	if l = MergeLineOf(mlWith(func(f *MergeLineFacts) { f.Open.URL = mlThread })); l.Answer != MergeYes {
		t.Errorf("a link left beside no open item: %s", l.Public)
	}
}

// A posted line stands over an activity nobody looked at only where the
// look is all the line waits for (Keeps), and only where it says that nobody
// works on the PR and does not leave the merge to the author (MergeStands).
func TestALineKeepsThePostedOneOnlyForTheLookAlone(t *testing.T) {
	t.Parallel()
	soon := func(f *MergeLineFacts) { f.Proof, f.Moved = MergeProofSoon, true }
	for _, c := range []struct {
		name   string
		change func(*MergeLineFacts)
		keeps  bool
	}{
		{"only the look", func(*MergeLineFacts) {}, true},
		{"a look that never decided on the head", func(f *MergeLineFacts) { f.Moved = false }, false},
		{"a count that has not settled", func(f *MergeLineFacts) { f.Proof, f.Moved = "settling", false }, true},
		{"the checks are not read either", func(f *MergeLineFacts) { f.CI = MergeCIUnknown }, false},
		{"something blocks", func(f *MergeLineFacts) { f.CI = MergeCIFailed }, false},
	} {
		if l := MergeLineOf(mlWith(func(f *MergeLineFacts) { soon(f); c.change(f) })); l.Keeps != c.keeps {
			t.Errorf("%s: keeps %v, want %v: %s", c.name, l.Keeps, c.keeps, l.Public)
		}
	}
	for _, c := range []struct {
		name   string
		change func(*MergeLineFacts)
		want   bool
	}{
		{"a yes", func(*MergeLineFacts) {}, false},
		{"the author's call", func(f *MergeLineFacts) { f.Proof = MergeProofNone }, false},
		{"a look that comes", soon, true},
		{"an activity that settles", func(f *MergeLineFacts) { f.Proof = "settling" }, true},
		{"a block", func(f *MergeLineFacts) { f.CI = MergeCIFailed }, true},
		{"a fixer at work", func(f *MergeLineFacts) { f.Fix = MergeFix{State: MergeFixWorks, Cycle: 1, Cap: 5} }, false},
		{"a fixer in line", func(f *MergeLineFacts) { f.Due = true }, false},
		{"a fixer that waits for the restart", func(f *MergeLineFacts) { f.Fix.State = MergeFixRestart }, false},
		{"a push under review", func(f *MergeLineFacts) { f.Fix, f.Reviewed = MergeFix{State: MergeFixPushed}, false }, false},
		{"a review that runs", func(f *MergeLineFacts) { f.Round = MergeRoundRuns }, false},
		{"a review in line", func(f *MergeLineFacts) { f.Round = MergeRoundDue }, false},
		{"records nobody keeps", func(f *MergeLineFacts) { f.Fix.State = MergeFixStale }, false},
		{"facts that are not current", func(f *MergeLineFacts) { f.Fresh = false }, false},
	} {
		if l := MergeLineOf(mlWith(c.change)); MergeStands(l.Public) != c.want {
			t.Errorf("%s: stands %v, want %v: %s", c.name, !c.want, c.want, l.Public)
		}
	}
	if MergeStands("") {
		t.Error("a comment with no line has one that stands")
	}
}

// A block whose rules magnum has not read yet is not known yet, in the words
// the line has for that, and names no cause; it never makes a "yes", over
// every proof and decision, and once the reads came or failed the line
// says what it said before. Beside a look that comes it costs no edit of its
// own.
func TestABlockNotReadYetIsNotKnownAndNoYes(t *testing.T) {
	t.Parallel()
	const words = "Magnum cannot tell yet whether GitHub allows the merge"
	for _, proof := range mlProofs {
		for _, decision := range []string{"APPROVED", ""} {
			blocked := func(unread bool) MergeLine {
				return MergeLineOf(mlWith(func(f *MergeLineFacts) {
					f.Proof, f.Moved, f.Decision = MergeProof(proof), proof == "soon", decision
					f.Verdict, f.MergeUnread = MergeVerdict{Class: BlockedUnknown, Why: BlockedWhy}, unread
				}))
			}
			l := blocked(true)
			if l.Answer != MergeNotKnown || !strings.Contains(l.Public, words) || strings.Contains(l.Public, "does not say why") {
				t.Errorf("proof %q, decision %q, not read: %s", proof, decision, l.Public)
			}
			if want := proof == "soon" || proof == "settling"; l.Keeps != want {
				t.Errorf("proof %q, decision %q, not read: keeps %v, want %v", proof, decision, l.Keeps, want)
			}
			if l := blocked(false); l.Answer == MergeYes || strings.Contains(l.Public, words) {
				t.Errorf("proof %q, decision %q, read: %s", proof, decision, l.Public)
			}
		}
	}
	unread := mlWith(func(f *MergeLineFacts) { f.MergeUnread = true })
	if l := MergeLineOf(unread); l.Answer != MergeYes {
		t.Errorf("a merge GitHub allows needs no such read: %s", l.Public)
	}
}
