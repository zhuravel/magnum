package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// wholeLister is the GitHub capability the poll reads a file list the
// Details cut with (*github.Client has it): every file a PR changes at its
// head, through REST (ListFilesAt).
type wholeLister interface {
	ListFilesAt(ctx context.Context, owner, repo string, number int, head string) ([]string, bool, error)
}

var _ wholeLister = (*github.Client)(nil)

// withRESTFiles completes in's file list, as the Details d name it, from
// GitHub's REST list of the PR's files: every file of a list the Details
// cut where the poll can read it whole (readsWhole, withWholeFiles), else
// the paths its renames leave (withRenamedFrom). It returns the record to
// keep once the PR is upserted (keepRenamedFiles; nil: none new).
func (e *Engine) withRESTFiles(ctx context.Context, gh GitHub, repo store.Repo, prID int64, d github.PRDetails, in *store.GitHubPR,
	budget *int) *renamedFiles {
	if lister, ok := readsWhole(gh, d, in); ok {
		return e.withWholeFiles(ctx, lister, repo, prID, d, in, budget)
	}
	return e.withRenamedFrom(ctx, gh, repo, prID, d, in, budget)
}

// readsWhole reports whether the poll reads the file list of in, which the
// Details d name, whole (withWholeFiles) rather than add the paths its
// renames leave to it (withRenamedFrom), and gh's lister to read it with:
// GitHub cut the Details' list (one page of 100: d.FilesComplete false), gh
// can read a list whole, and GitHub's REST list can hold every file
// (d.ChangedFiles at most github.PullFilesCap; past it the list stays cut,
// and no call is made).
func readsWhole(gh GitHub, d github.PRDetails, in *store.GitHubPR) (wholeLister, bool) {
	if in.Files == nil || d.FilesComplete || d.ChangedFiles > github.PullFilesCap {
		return nil, false
	}
	lister, ok := gh.(wholeLister)
	return lister, ok
}

// withWholeFiles puts in place of in's file list, the first page of 100 of
// a head the Details d cut (readsWhole), every file the PR changes at that
// head: GitHub's REST list read whole by lister, the poll's identity
// (ListFilesAt: every page, a rename by both its names, the head checked
// after them),
// after the Details' own paths. What reads the registry's list (pr_files)
// then decides on every file: the auto-approval's gates and the judge's
// approval gates, the review's line on its approval, the status comment's,
// the reload check of a session's project config, skip_paths, the related
// PRs, the CI starts and the staging's migrations. It reads once per head:
// the list read for the same head, base branch, base tip and Details' list
// (kvPRRenamedFiles of prID, 0 for a PR the registry does not know yet; a
// record read whole, renamedFiles.Whole) serves again without a call. The
// list stays cut where GitHub's REST list is (complete false: more files
// than it lists), so the gates refuse the head as one of more files than
// GitHub lists, as they do a list the Details cut. A read that fails (a
// page, a head that moved while the pages were read, the poll's file reads
// spent) keeps the Details' cut list, with the same refusal, spends the
// poll's file reads (budget), as fetchChangedFiles' failure does, and names
// no updatedAt: the next poll reads the Details again when the PR moved
// since the stored one (a new head, a review), and this list with them. It
// returns the record to keep once the PR is upserted (nil: none new).
func (e *Engine) withWholeFiles(ctx context.Context, lister wholeLister, repo store.Repo, prID int64, d github.PRDetails, in *store.GitHubPR,
	budget *int) *renamedFiles {
	head := in.Files.HeadSHA
	if prID != 0 {
		var r renamedFiles
		if v, ok := e.getKV(ctx, kvPRRenamedFiles(prID)); ok && json.Unmarshal([]byte(v), &r) == nil && r.Whole && r.serves(d, head) {
			in.Files.Paths, in.Files.Truncated = slices.Clone(r.Paths), r.Cut
			return nil
		}
	}
	full := repo.FullName()
	var files []string
	complete := false
	err := fmt.Errorf("the poll's %d file lists are spent", maxFileFetchesPerRepo)
	if *budget > 0 {
		*budget--
		files, complete, err = lister.ListFilesAt(ctx, repo.Owner, repo.Name, in.Number, head)
	}
	if err != nil {
		*budget = 0 // as fetchChangedFiles: the rest of the poll asks a GitHub that just failed nothing more
		in.GHUpdatedAt = nil
		if e.changed("whole:"+full, err.Error()) {
			e.event(ctx, "warn", "repo:"+full, "poll.files_error",
				fmt.Sprintf("the whole file list of #%d (GitHub's Details listed %d of its %d files): %v "+
					"(it stays cut until a later poll reads it)", in.Number, len(d.Files), d.ChangedFiles, err), nil)
		}
		return nil
	}
	e.changed("whole:"+full, "")
	paths := slices.Clone(in.Files.Paths)
	for _, f := range files {
		if !slices.Contains(paths, f) {
			paths = append(paths, f)
		}
	}
	in.Files.Paths, in.Files.Truncated = paths, !complete
	return &renamedFiles{Head: head, Base: d.BaseRefName, BaseOid: d.BaseRefOid, Listed: slices.Clone(d.Files),
		Paths: slices.Clone(paths), Cut: !complete, Whole: true}
}

// wholeFilesOf is pr's file list in the registry (pr_files) when it lists
// every file the PR's head changes: of the head, not cut, read against the
// base branch the PR names (or a list stored without one); ok false
// otherwise, and when it cannot be read.
func (e *Engine) wholeFilesOf(ctx context.Context, pr store.PR) (paths []string, ok bool) {
	f, listed, err := e.st.PRFilesOf(ctx, pr.ID)
	base := deref(pr.BaseRef)
	if err != nil || !listed || f.Truncated || f.HeadSHA != pr.HeadSHA || (f.BaseRef != "" && base != "" && f.BaseRef != base) {
		return nil, false
	}
	return f.Paths, true
}
