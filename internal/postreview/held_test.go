package postreview

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A held review (--hold) is checked as a post is, then planned and kept
// for the operator: status held, exit 0, nothing posted on GitHub.
func TestRunHoldChecksTheReviewAndPostsNothing(t *testing.T) {
	w := newWorld(t)
	o := opts()
	o.Hold = true
	out := w.run(o, review("REQUEST_CHANGES", "Blocking: 1 problem must be fixed before merging.", comment("app/x.rb", 12, "")))
	if out.Status != StatusHeld || out.ExitCode() != 0 || out.PlannedReview == nil {
		t.Fatalf("outcome = %+v", out)
	}
	if p := out.PlannedReview; p.CommitID != head || p.Event != "REQUEST_CHANGES" || len(p.Comments) != 1 || !strings.HasSuffix(p.Body, RunMarker(runID, head)) {
		t.Errorf("planned = %+v", p)
	}
	if w.postCount() != 0 {
		t.Errorf("a held review posted %d times", w.postCount())
	}
	if !strings.HasPrefix(out.Summary(), "held: nothing posted") {
		t.Errorf("summary = %q", out.Summary())
	}
}

// The hold checks the anchors as a post does: a comment off the diff is
// refused with exit 2 and nothing is held.
func TestRunHoldRefusesAnAnchorOffTheDiff(t *testing.T) {
	w := newWorld(t)
	o := opts()
	o.Hold = true
	out := w.run(o, review("REQUEST_CHANGES", "Blocking: 1 problem must be fixed before merging.", comment("app/x.rb", 99, "")))
	if out.Status != StatusInvalidAnchors || out.ExitCode() != 2 || out.PlannedReview != nil {
		t.Fatalf("outcome = %+v", out)
	}
}

// A hold is neither a dry run nor a blind replay's: the options refuse
// both together.
func TestHoldRefusesADryRunBesideIt(t *testing.T) {
	for name, set := range map[string]func(o *Options){
		"dry run":    func(o *Options) { o.DryRun = true },
		"local base": func(o *Options) { o.DryRun, o.LocalBase = true, base },
	} {
		o := opts()
		o.Hold = true
		set(&o)
		if err := o.Check(); err == nil {
			t.Errorf("%s: a hold beside it passed the check", name)
		}
	}
}

// The held file keeps the run and the planned review, and names only its
// own run as held.
func TestTheHeldFileNamesItsRunAlone(t *testing.T) {
	dir := t.TempDir()
	w := newWorld(t)
	o := opts()
	o.Hold = true
	out := w.run(o, review("COMMENT", "Non-blocking: 1 suggestion.", comment("app/x.rb", 12, "")))
	path, err := WriteHeld(dir, o, *out.PlannedReview)
	if err != nil || path != filepath.Join(dir, HeldReviewFile) {
		t.Fatalf("WriteHeld = %q, %v", path, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("held file: %v %v", fi, err)
	}
	h, ok := ReadHeld(path)
	if !ok || h.RunID != runID || h.Head != head || h.Review.Event != "COMMENT" || len(h.Review.Comments) != 1 {
		t.Errorf("held = %+v, %v", h, ok)
	}
	if !HeldFor(dir, runID) || HeldFor(dir, "r-other") || HeldFor(t.TempDir(), runID) {
		t.Error("HeldFor names another run, or a folder without the file")
	}
}
