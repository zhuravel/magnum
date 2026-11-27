package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// wholeLister is the GitHub capability the poll reads a file list the
// Details cut with (*github.Client has it): every file a PR changes at its
// head, through REST, in the pages the Details' count of files needs
// (ListFilesAt).
type wholeLister interface {
	ListFilesAt(ctx context.Context, owner, repo string, number int, head string, count int) (github.FileList, error)
}

var _ wholeLister = (*github.Client)(nil)

// wholeReadCalls is what a whole read of a list the Details count count
// files of counts against the poll's file calls (maxFileCallsPerRepo): its
// pages and the head, as many calls as ListFilesAt makes at most.
func wholeReadCalls(count int) int { return github.PullFilesPages(count) + 1 }

// wholeRetryMax is the longest a whole read that failed waits for its
// next try (wholeRetry.dueAt).
const wholeRetryMax = 30 * time.Minute

// wholeKey names a PR among the whole reads the poll tries again
// (Engine.wholeRetry).
type wholeKey struct {
	repo   string // owner/name
	number int
}

// wholeRetry is a PR's whole read (withWholeFiles) that the poll tries
// again (Engine.wholeRetry), kept in memory: the head and base branch it is
// for, the reads of them that failed in a row (0: one the poll's file reads
// could not fit, which the next poll makes), the polls of its repository
// since the last try, when that one failed, and whether this poll tries it
// (withWholeDue). A read that works, a list kept for the head that serves,
// and a new head or base branch end it. A daemon restart forgets it, and
// the first poll of each repository after the start puts it back
// (seedWholeRetry): every open PR whose registry list is cut at its head
// is tried again at once, its backoff starting over.
type wholeRetry struct {
	head, base string
	fails      int
	polls      int
	at         time.Time
	due        bool
}

// dueAt reports whether the poll at now tries r again: a read the file
// reads put off at once, one that failed at the next poll after its first
// failure, then 2, 4, 8 ... polls after the last, and never later than
// wholeRetryMax after it.
func (r *wholeRetry) dueAt(now time.Time) bool {
	return r.fails == 0 || r.polls >= 1<<min(r.fails-1, 16) || !now.Before(r.at.Add(wholeRetryMax))
}

// seedWholeRetry fills the whole reads the poll tries again
// (Engine.wholeRetry) on the first poll of repo since the daemon started
// (Engine.wholeSeeded), when a restart emptied them: every open PR of
// stored, the poll's rows, whose list in the registry (pr_files) is cut at
// the row's head is due at this poll (fails 0). So a read that failed
// before the restart is not left until the PR moves, whether or not a
// record of the head was read whole before it (one that no longer serves,
// after a sync of the base or a count that moved, is what left the list
// cut). Every such PR is seeded: at its Details read, a record that still
// serves is served without a call (withWholeFiles, a list GitHub cut at
// its cap among them), a PR past GitHub's cap or whose Details list it
// whole ends its try (withRESTFiles), and the others are read. One
// registry query for the repository's lists (PRsWithFiles); the poll's
// file calls (maxFileCallsPerRepo) bound the reads. A query that fails
// seeds nothing and is tried at the next poll.
func (e *Engine) seedWholeRetry(ctx context.Context, repo store.Repo, stored []store.PR) {
	if e.wholeSeeded[repo.ID] {
		return
	}
	lists, err := e.st.PRsWithFiles(ctx, repo.ID, 0, e.now(), time.Time{})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "whole file lists to read again", "repo", repo.FullName())
		return
	}
	if e.wholeSeeded == nil {
		e.wholeSeeded = map[int64]bool{}
	}
	e.wholeSeeded[repo.ID] = true
	cut := map[int64]store.PRFiles{}
	for _, l := range lists {
		if l.GHState == store.GHOpen && l.Files.Truncated {
			cut[l.ID] = l.Files
		}
	}
	for _, pr := range stored {
		if f, ok := cut[pr.ID]; ok && pr.GHState == store.GHOpen && f.HeadSHA == pr.HeadSHA {
			e.retryWhole(wholeKey{repo.FullName(), pr.Number}, pr.HeadSHA, deref(pr.BaseRef))
		}
	}
}

// withWholeDue is always, the radar PRs fetchDetails reads the Details of
// whatever changed, with those of repository full whose whole read the poll
// tries again at this one (Engine.wholeRetry): their Details are read, and
// their list with them (withWholeFiles). It counts this poll for each read
// of the repository it keeps, marks the due ones (wholeRetry.due), and ends
// the read of a PR the radar no longer lists or lists at another head or
// base branch (the move reads its Details, and its list with them).
func (e *Engine) withWholeDue(always map[int]bool, full string, prs []github.PRRadar, now time.Time) map[int]bool {
	out, cloned := always, false
	for k, r := range e.wholeRetry {
		if k.repo != full {
			continue
		}
		i := slices.IndexFunc(prs, func(p github.PRRadar) bool { return p.Number == k.number })
		if i < 0 || prs[i].HeadRefOid != r.head || (prs[i].BaseRefName != "" && prs[i].BaseRefName != r.base) {
			delete(e.wholeRetry, k)
			continue
		}
		r.polls++
		if r.due = r.dueAt(now); !r.due {
			continue
		}
		if !cloned {
			out, cloned = maps.Clone(always), true
			if out == nil {
				out = map[int]bool{}
			}
		}
		out[k.number] = true
	}
	return out
}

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
	delete(e.wholeRetry, wholeKey{repo.FullName(), in.Number}) // nothing to read whole, so nothing to try again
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
// (ListFilesAt: every page the Details' count needs, a rename by both its
// names, the head checked after them),
// after the Details' own paths. What reads the registry's list (pr_files)
// then decides on every file: the auto-approval's gates and the judge's
// approval gates, the review's line on its approval, the status comment's,
// the reload check of a session's project config, skip_paths, the related
// PRs, the CI starts and the staging's migrations. It reads once per head
// and base GitHub compares it with: the list read for the same head, base
// branch and base of the PR's last sync (BaseRefOid, the record's BaseOid;
// kvPRRenamedFiles of prID, 0 for a PR the registry does not know yet; a
// record read whole, keptWhole) serves again without a call while the
// Details also list the same first 100 and give the count of files it was
// read for (renamedFiles.Count; a list that named more files than that
// count, Entries, serves as well) and the same size of the PR (additions
// and deletions, sameSize: a list recomputed with the count, the first 100
// and the base as they were, a file past 100 swapped, changes it). GitHub
// moves that base at the syncs known to change the list of an unchanged
// head (a rewritten base, a retarget), not when the base branch's tip moves
// ahead, and a push of the head leaves it (the record is per head, and a
// new head is read anyway): a moved master reads nothing again, while such
// a sync, which can change the list past the first 100 with the count and
// the first 100 as they were, reads it again. The
// list stays cut where GitHub's REST list is (complete false: more files
// than it lists), so the gates refuse the head as one of more files than
// GitHub lists, as they do a list the Details cut. When it reads no whole
// list (readWhole: a read that failed, one put off), a whole list kept for
// the same head, base branch and base of the last sync that still holds
// what the Details list (renamedFiles.covers: every path of their first
// 100, and at least their count of files) stays in place, never the cut
// one; else the Details' cut
// list stands, with the same refusal, until the poll reads the list again
// (Engine.wholeRetry). It returns the record to keep once the PR is
// upserted (nil: none new).
func (e *Engine) withWholeFiles(ctx context.Context, lister wholeLister, repo store.Repo, prID int64, d github.PRDetails, in *store.GitHubPR,
	budget *int) *renamedFiles {
	head, key := in.Files.HeadSHA, wholeKey{repo.FullName(), in.Number}
	kept, hasKept := e.keptWhole(ctx, prID, head, d.BaseRefName)
	if hasKept && kept.BaseOid == d.BaseRefOid && kept.Count == d.ChangedFiles && kept.sameSize(d) && slices.Equal(kept.Listed, d.Files) {
		delete(e.wholeRetry, key)
		in.Files.Paths, in.Files.Truncated = slices.Clone(kept.Paths), kept.Cut
		return nil
	}
	list, ok := e.readWhole(ctx, lister, repo, key, d, head, budget)
	if !ok {
		if hasKept && kept.covers(d) {
			in.Files.Paths, in.Files.Truncated = slices.Clone(kept.Paths), false
		}
		return nil
	}
	paths := slices.Clone(in.Files.Paths)
	for _, f := range list.Paths {
		if !slices.Contains(paths, f) {
			paths = append(paths, f)
		}
	}
	in.Files.Paths, in.Files.Truncated = paths, !list.Complete
	return &renamedFiles{Head: head, Base: d.BaseRefName, BaseOid: d.BaseRefOid, Listed: slices.Clone(d.Files),
		Paths: slices.Clone(paths), Cut: !list.Complete, Whole: true, Entries: list.Entries, Count: d.ChangedFiles,
		Additions: d.Additions, Deletions: d.Deletions}
}

// keptWhole is the record of head read whole for an earlier poll
// (kvPRRenamedFiles of prID, renamedFiles.Whole) against base, the base
// branch the Details name now; ok false when there is none (prID 0: a PR
// the registry does not know yet).
func (e *Engine) keptWhole(ctx context.Context, prID int64, head, base string) (r renamedFiles, ok bool) {
	if prID == 0 {
		return renamedFiles{}, false
	}
	v, found := e.getKV(ctx, kvPRRenamedFiles(prID))
	if !found || json.Unmarshal([]byte(v), &r) != nil {
		return renamedFiles{}, false
	}
	return r, r.Whole && r.Head == head && r.Base != "" && r.Base == base
}

// readWhole reads the whole list of head, which the Details d name, of the
// PR key names (lister.ListFilesAt), unless the poll tries it later
// (Engine.wholeRetry): a read that failed waits out its backoff
// (withWholeDue), and one the poll's file calls left (budget) cannot fit
// (wholeReadCalls) is put off to the next poll. The CLI's and the screen's
// requests are answered between its calls (betweenCalls), as during the
// Details read: the PR's upsert, which reads its row afresh, comes after.
// A read that fails (a page, a head that moved while the pages were read,
// a list GitHub's Details belie: wholeMismatch) spends the poll's file
// calls, as fetchChangedFiles' failure does, warns once per distinct
// error, and is tried again: at the next poll, then 2, 4, 8 ... polls after
// the last try, never more than wholeRetryMax after it. ok is false when it
// read no list.
func (e *Engine) readWhole(ctx context.Context, lister wholeLister, repo store.Repo, key wholeKey, d github.PRDetails, head string,
	budget *int) (list github.FileList, ok bool) {
	r := e.wholeRetry[key]
	if r != nil && (r.head != head || r.base != d.BaseRefName) {
		delete(e.wholeRetry, key)
		r = nil
	}
	calls := wholeReadCalls(d.ChangedFiles)
	switch {
	case r != nil && !r.due:
		return github.FileList{}, false
	case *budget < calls:
		e.retryWhole(key, head, d.BaseRefName)
		return github.FileList{}, false
	}
	*budget -= calls
	full := repo.FullName()
	list, err := lister.ListFilesAt(e.betweenCalls(ctx), repo.Owner, repo.Name, key.number, head, d.ChangedFiles)
	if err == nil {
		err = wholeMismatch(list, d)
	}
	if err != nil {
		*budget = 0 // as fetchChangedFiles: the rest of the poll asks a GitHub that just failed nothing more
		r = e.retryWhole(key, head, d.BaseRefName)
		r.fails++
		r.polls, r.at, r.due = 0, e.now(), false
		if e.changed("whole:"+full, err.Error()) {
			e.event(ctx, "warn", "repo:"+full, "poll.files_error",
				fmt.Sprintf("the whole file list of #%d (GitHub's Details listed %d of its %d files): %v "+
					"(it stays cut until a later poll reads it)", key.number, len(d.Files), d.ChangedFiles, err), nil)
		}
		return github.FileList{}, false
	}
	e.changed("whole:"+full, "")
	delete(e.wholeRetry, key)
	return list, true
}

// wholeMismatch is why list, read whole for the head the Details d name,
// is no list of it (nil: it is one): a base the read after the pages gave
// other than the Details' (list.Base, BaseRefOid) is a sync while the pages
// or the Details were read, which can change the list past the pages
// already read, so it is read again, as a head that moved is. A last page
// that was full stops the
// read short of GitHub's list only at GitHub's cap (PullFilesMaxPages
// pages: the list is cut then, not wrong); before it, GitHub lists more
// files than its Details count. A list read to its end counts as whole
// only when it holds at least the files the Details count of the same head
// (list.Entries, a rename once, as they count it) and every path they list:
// a shorter one, or one without a path of theirs, says GitHub's two answers
// disagree, and the list stays cut until a later read agrees (no short list
// from GitHub is known: a defence in depth).
func wholeMismatch(list github.FileList, d github.PRDetails) error {
	switch {
	case d.BaseRefOid != "" && list.Base != d.BaseRefOid:
		return fmt.Errorf("GitHub synced its base while its pages were read")
	case !list.Complete && github.PullFilesPages(d.ChangedFiles) < github.PullFilesMaxPages:
		return fmt.Errorf("GitHub lists more of its files than the %d its Details count", d.ChangedFiles)
	case !list.Complete:
		return nil
	case list.Entries < d.ChangedFiles:
		return fmt.Errorf("GitHub lists %d of the %d files its Details count", list.Entries, d.ChangedFiles)
	case slices.ContainsFunc(d.Files, func(p string) bool { return !slices.Contains(list.Paths, p) }):
		return fmt.Errorf("GitHub's list of its files lacks one of the %d its Details list", len(d.Files))
	}
	return nil
}

// retryWhole is the PR's whole read the poll tries again
// (Engine.wholeRetry), a new one for head and base when there is none,
// which the next poll tries.
func (e *Engine) retryWhole(key wholeKey, head, base string) *wholeRetry {
	if r := e.wholeRetry[key]; r != nil {
		return r
	}
	if e.wholeRetry == nil {
		e.wholeRetry = map[wholeKey]*wholeRetry{}
	}
	r := &wholeRetry{head: head, base: base}
	e.wholeRetry[key] = r
	return r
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
