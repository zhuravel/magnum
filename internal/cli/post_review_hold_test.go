package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/postreview"
)

// A hold checks the review, keeps it beside the review file and prints
// held with that path; GitHub is asked only for the marker, never posted
// to.
func TestPostReviewHoldKeepsTheReviewBesideItsFile(t *testing.T) {
	f := fakePostReview(t)
	file := writeReviewFile(t, `{"event":"REQUEST_CHANGES","body":"Blocking: 1 problem must be fixed before merging.","comments":[]}`)
	c, out, errb := bareContext(t)
	if code := execute(c, postReviewArgs(file, "--hold")); code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", code, out, errb)
	}
	var got postreview.Outcome
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Dir(file), postreview.HeldReviewFile)
	if got.Status != postreview.StatusHeld || got.HeldReview != want {
		t.Fatalf("stdout = %s", out)
	}
	if h, ok := postreview.ReadHeld(want); !ok || h.RunID != "r-20261006T120000-7" || h.Review.Event != "REQUEST_CHANGES" {
		t.Errorf("held = %+v, %v", h, ok)
	}
	if !strings.HasPrefix(errb.String(), "magnum post-review: held: nothing posted") {
		t.Errorf("stderr = %q", errb)
	}
	for _, call := range f.Calls {
		if call.Mutates {
			t.Errorf("a hold wrote to GitHub: %v", call.Args)
		}
	}
}

// A review held for its run is the operator's to post: the same line
// without --hold refuses it in a review agent's pane (exit 1, nothing asked
// of GitHub), while a hold again (the judge's check after an edit) and a
// line for another run still run.
func TestPostReviewRefusesAHeldReviewInAnAgentsPane(t *testing.T) {
	f := fakePostReview(t)
	file := writeReviewFile(t, `{"event":"COMMENT","body":"Non-blocking: 1 suggestion.","comments":[]}`)
	c, out, errb := bareContext(t)
	if code := execute(c, postReviewArgs(file, "--hold")); code != 0 {
		t.Fatalf("hold: exit %d\nstdout: %s\nstderr: %s", code, out, errb)
	}
	t.Setenv("MAGNUM_REPORT_DIR", filepath.Dir(file))
	calls := len(f.Calls)
	c, out, errb = bareContext(t)
	if code := execute(c, postReviewArgs(file)); code != 1 || !strings.Contains(out.String(), "waits for the operator") || len(f.Calls) != calls {
		t.Fatalf("post in the pane: exit %d, %d calls\nstdout: %s\nstderr: %s", code, len(f.Calls)-calls, out, errb)
	}
	c, out, errb = bareContext(t)
	if code := execute(c, postReviewArgs(file, "--hold")); code != 0 {
		t.Fatalf("a hold again in the pane: exit %d\nstdout: %s\nstderr: %s", code, out, errb)
	}
	other := postBaseArgs("--review", file)
	for i, a := range other {
		if a == "r-20261006T120000-7" {
			other[i] = "r-20261006T130000-8"
		}
	}
	c, out, errb = bareContext(t)
	if code := execute(c, append(other, "--dry-run")); code != 0 {
		t.Fatalf("another run's line: exit %d\nstdout: %s\nstderr: %s", code, out, errb)
	}
}

// --hold is a review's alone, and never a dry run.
func TestPostReviewHoldRefusesRepliesAndADryRun(t *testing.T) {
	fakePostReview(t)
	file := writeReviewFile(t, `{"replies":[]}`)
	for name, args := range map[string][]string{
		"replies": postRepliesArgs(file, "--hold"),
		"dry run": postReviewArgs(file, "--hold", "--dry-run"),
	} {
		c, out, _ := bareContext(t)
		if code := execute(c, args); code != 1 || !strings.Contains(out.String(), `"status": "error"`) {
			t.Errorf("%s: exit %d, stdout %s", name, code, out)
		}
	}
}
