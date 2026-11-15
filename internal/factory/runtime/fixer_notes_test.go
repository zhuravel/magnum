package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// The fixer gets the repository notes too (the port of the engine's test of
// this name): a copy beside its run's report, frozen when its prompt is
// written, in the parts every role reads, so a judge's rewrite of the live
// file while it works changes nothing it was given. A repository without
// notes gives it none.
func TestTheFixerReadsAFrozenCopyOfTheNotesInParts(t *testing.T) {
	text := strings.Repeat("- a standing decision of the repository, with the author's reason and the PR that settled it --------------------\n", 400)
	for _, withNotes := range []bool{true, false} {
		t.Run(map[bool]string{true: "notes", false: "no notes"}[withNotes], func(t *testing.T) {
			g := newRig(t)
			g.fixerIdentity()
			g.fixRow(7, "example/shop", 41, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
			role := g.role(config.FactoryFixerRole)
			role.Identity = "fixer-app"
			live := filepath.Join(t.TempDir(), "notes", "example", "shop.md")
			if withNotes {
				if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(live, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			turn, err := g.r.StartFixer(g.ctx, FixerStart{Work: 7, Key: "example/shop#41", Checkout: g.copy, Role: role, Cycle: 1,
				Input: agents.FixPromptInput{HeadRef: "fix-totals", OwnPR: true}, Notes: live})
			if err != nil {
				t.Fatalf("StartFixer: %v", err)
			}
			if withNotes {
				if err := os.WriteFile(live, []byte("# Notes for example/shop (updated 2026-10-22)\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			prompts := g.h.promptTexts()
			if len(prompts) != 1 {
				t.Fatalf("%d prompts", len(prompts))
			}
			frozen := filepath.Join(filepath.Dir(turn.Report), agents.NotesReadFile)
			if !withNotes {
				if strings.Contains(prompts[0], agents.NotesReadFile) {
					t.Fatalf("no notes: the prompt names a copy of them: %q", prompts[0])
				}
				return
			}
			want := agents.SplitNotes(frozen, []byte(text))
			if !strings.Contains(prompts[0], frozen) || len(want.Parts) < 2 {
				t.Fatalf("the prompt %q, want it to name the frozen copy %s in %d parts", prompts[0][strings.Index(prompts[0], "Repository notes"):], frozen, len(want.Parts))
			}
			if got, err := os.ReadFile(frozen); err != nil || string(got) != text {
				t.Fatalf("the fixer's copy holds %d bytes, %v; want the notes as its prompt found them", len(got), err)
			}
		})
	}
}

// A file of the other reviewers' items the lane could not write (a
// directory stands where it goes) is named nowhere: the fixer answers
// magnum's findings alone (the runtime's half of the engine's
// TestAFixWithFindingsGoesOnWhenTheOtherReviewersFileCannotBeWritten).
func TestAnExternalFileThatIsNoFileIsNamedNowhere(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	g.fixRow(7, "example/shop", 41, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	role := g.role(config.FactoryFixerRole)
	role.Identity = "fixer-app"
	var dir string
	turn, err := g.r.StartFixer(g.ctx, FixerStart{Work: 7, Key: "example/shop#41", Checkout: g.copy, Role: role, Cycle: 1,
		Input: agents.FixPromptInput{HeadRef: "fix-totals", OwnPR: true}, External: "external-threads.json",
		Record: func(_ context.Context, run store.Run) error {
			dir = filepath.Join(filepath.Dir(store.Deref(run.ReportPath)), "external-threads.json")
			return os.MkdirAll(filepath.Join(dir, "x"), 0o700)
		}})
	if err != nil {
		t.Fatalf("StartFixer: %v", err)
	}
	if prompts := g.h.promptTexts(); len(prompts) != 1 || strings.Contains(prompts[0], dir) || turn.Run == "" {
		t.Fatalf("the prompt %q names %s, a directory, as the other reviewers' file", prompts, dir)
	}
}
