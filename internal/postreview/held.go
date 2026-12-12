package postreview

// A strict round's review that asks for a split, a new start or a product
// decision waits for the operator (DECISIONS "The strict review that asks
// for a split, a new start or a decision waits for your key"): the judge
// runs its post_review line with --hold, which checks the review as a post
// does and keeps the planned review in held-review.json beside the review
// file, posting nothing. The daemon posts it on the operator's key (the
// board's P) with the same line without --hold, naming the run in
// PostHeldEnv; any other post of the run is refused (HeldFor).

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
)

// HeldReviewFile is the file a hold keeps the planned review in, beside the
// judge's review file in the round's report directory.
const HeldReviewFile = "held-review.json"

// PostHeldEnv names, in the environment of the daemon's post of a held
// review (the board's P), the run whose held review it posts: post-review
// without --hold refuses a run that has a held copy unless this variable
// names that run.
const PostHeldEnv = "MAGNUM_POST_HELD"

// Held is a held review as its file keeps it: the round's run (the marker
// the review carries), the reviewed head and the planned review.
type Held struct {
	RunID  string               `json:"run_id"`
	Head   string               `json:"head"`
	Review github.ReviewRequest `json:"review"`
}

// WriteHeld keeps req, the review a hold planned for the run o names, in
// dir's HeldReviewFile (0600, written atomically) and returns its path.
func WriteHeld(dir string, o Options, req github.ReviewRequest) (string, error) {
	b, err := json.MarshalIndent(Held{RunID: o.RunID, Head: o.HeadSHA, Review: req}, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, HeldReviewFile)
	if err := fsx.WriteFileAtomic(path, append(b, '\n'), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// ReadHeld reads the held review at path; ok is false when there is none or
// it does not read.
func ReadHeld(path string) (Held, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Held{}, false
	}
	var h Held
	if json.Unmarshal(b, &h) != nil || h.RunID == "" {
		return Held{}, false
	}
	return h, true
}

// HeldFor reports whether dir holds a held review of the run runID: its
// review waits for the operator, and a post from an agent's pane is
// refused.
func HeldFor(dir, runID string) bool {
	h, ok := ReadHeld(filepath.Join(dir, HeldReviewFile))
	return ok && h.RunID == runID
}
