package engine

// What a PR's status comment says once magnum gave up on its review
// (statusFailed). Most failures are magnum's own, and the comment says so. A
// checkout that failed is the one that may be the PR's: then the comment says
// what failed and whose it is, as far as magnum can tell, as the alert's card
// does (waitact.ReviewAgain).

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// failedLinesMax and failedLineMax bound the error a status comment shows:
// its lines, and the characters of one.
const (
	failedLinesMax = 8
	failedLineMax  = 200
)

// statusFailure is what the event that parked a PR says of its failure. Error
// is failedLines, "" unless the PR's change is to blame; it is for the PR
// alone, so it is no part of attention.Failure, which the cards show.
type statusFailure struct {
	attention.Failure
	Error string `json:"error"`
}

// statusFailureOf is the failure that parked pr in needs_attention, the zero
// one when no event says what it was.
func (e *Engine) statusFailureOf(ctx context.Context, pr store.PR) (statusFailure, error) {
	data, err := e.st.AttentionRaiseData(ctx, pr.ID)
	var f statusFailure
	if err != nil || len(data) == 0 || json.Unmarshal(data, &f) != nil {
		return statusFailure{}, err
	}
	return f, nil
}

// words are the comment's, for the review of the commit sha. byHand: the next
// push starts no review.
func (f statusFailure) words(sha string, byHand bool) string {
	did, told := f.SetUp(), " The operator was told. A new push starts a new review."
	if byHand {
		told = " The operator was told, and starts the next review."
	}
	switch {
	case f.Stage == "": // no event says it
		return "Magnum failed to finish the review of " + sha + "." + told
	case did == "":
		return "Magnum failed to finish the review of " + sha + ". The fault is on its side, not in your PR." + told
	case f.Blame != attention.BlameChange:
		return "Magnum could not " + did + " of " + sha + ", so it did not review it. Magnum cannot tell whether this PR or its own server is the cause." + told
	}
	s := "Magnum could not " + did + " of " + sha + ", in two separate checkouts. One of them works with the base branch, so a change in this PR is the likely cause."
	fix := "Push a fix, and a new review starts."
	if byHand {
		fix = "It needs a fix. The operator was told, and starts the next review."
	}
	if f.Error == "" {
		return s + " " + fix
	}
	return s + " The error:\n\n```\n" + f.Error + "\n```\n\n" + fix
}

// failedLines are the lines of job's failed checkout for the PR's author,
// from the one that names the failure on: all, or the first and the last
// ones. They are for a private repository alone ("" in any other one): what a
// build prints may hold a secret in a form that no filter knows. Who reads a
// private repository's PRs reads its CI's logs too, so known secrets,
// addresses and hosts are masked and the folders of the server shortened, and
// nothing ends their code block or reads as a marker of magnum's.
func (e *Engine) failedLines(job *roundJob) string {
	exit, ok := errors.AsType[*execx.ExitError](job.checkoutErr)
	if !ok || !e.repoPrivate(job.repo.ID) {
		return ""
	}
	pairs := []string{job.slot.Path + "/", "", job.slot.Path, "."}
	if home, err := os.UserHomeDir(); err == nil && home != "/" {
		pairs = append(pairs, home, "~")
	}
	out := textx.StripTerminal(attention.FromFailure(exit.Stderr))
	out = scrub.Text(strings.NewReplacer(pairs...).Replace(scrub.Output(out)))
	out = strings.NewReplacer("```", "'''", "<!--", "<! --").Replace(out) // last: the others join what stood apart
	var lines []string
	for l := range strings.Lines(out) {
		if l = strings.TrimRight(l, " \t\n"); l != "" {
			lines = append(lines, textx.Clip(l, failedLineMax))
		}
	}
	if len(lines) > failedLinesMax {
		lines = slices.Concat(lines[:failedLinesMax/2], []string{"…"}, lines[len(lines)-failedLinesMax/2:])
	}
	return strings.Join(lines, "\n")
}

// repoPrivate reports whether the last poll found the repository private; not
// before the first one.
func (e *Engine) repoPrivate(id int64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.privateRepos[id]
}
