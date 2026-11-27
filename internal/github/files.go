package github

import (
	"context"
	"fmt"
	"strings"
)

const (
	filesPerPage  = 100
	filesMaxPages = 3
)

// PullFilesCap is the most files GitHub lists of a pull request through
// REST (PullFilesMaxPages pages of 100): ListFilesAt cannot read a longer
// list whole.
const PullFilesCap = PullFilesMaxPages * filesPerPage

// ListFiles reads the files a pull request changes: GET
// /repos/{o}/{r}/pulls/{n}/files, up to three pages of 100. A rename
// contributes both its new and its previous name (moving a file out of src/
// into docs/ still touches src/). complete is false when the third page is
// full: the PR changes more files than were read and a caller must not draw
// conclusions from the list (GitHub itself caps this endpoint at 3000 files).
// A missing repository or pull request is an error matching ErrNotFound.
func (c *Client) ListFiles(ctx context.Context, owner, repo string, number int) (files []string, complete bool, err error) {
	list, err := c.listFiles(ctx, owner, repo, number, filesMaxPages)
	return list.Paths, list.Complete, err
}

// FileList is the files a pull request changes at a head, as ListFilesAt
// read them.
type FileList struct {
	// Paths are the files, a rename by both its names (as ListFiles gives
	// them).
	Paths []string
	// Entries is how many files GitHub listed: a rename once, as the
	// Details count them (PRDetails.ChangedFiles).
	Entries int
	// Base is the pull request's base as its read after the pages gave it
	// (PullSHAs' base.sha: the base of its last sync, PRDetails.BaseRefOid
	// in the Details): a caller holds it against the base it read the
	// Details at, since a sync while the pages were read can change the
	// list past the pages already read.
	Base string
	// Complete is false when the last page read was full: GitHub may list
	// more files than were read, past its cap (PullFilesCap) or past the
	// pages the caller's count of files needed (PullFilesPages).
	Complete bool
}

// PullFilesPages is how many pages of 100 ListFilesAt reads of a pull
// request the caller counts count files of: the pages that hold them and
// the one that shows the list ends there, at most PullFilesMaxPages. With
// the read of the head after them, such a read makes at most
// PullFilesPages(count)+1 calls (3 for 127 files, 31 for 3,000).
func PullFilesPages(count int) int {
	return min(max(count, 0)/filesPerPage+1, PullFilesMaxPages)
}

// ListFilesAt reads every file a pull request changes at head, as ListFiles
// names them (a rename by both its names), in at most PullFilesPages(count)
// pages of 100, count being the files the caller expects (the Details'
// ChangedFiles), and then the pull request's head (PullSHAs): the endpoint
// names no commit, so pages read while the head moved would be another
// head's list, and a head other than head after the pages is an error; the
// base the same read gives is the list's Base, for the caller to hold
// against its own. The list is not Complete when the last page read was full: GitHub's cap
// (PullFilesCap), or more files than count. A page or a read of the head
// that fails is an error, and no list: a caller never takes part of the
// pages for the whole. A missing repository or pull request is an error
// matching ErrNotFound.
func (c *Client) ListFilesAt(ctx context.Context, owner, repo string, number int, head string, count int) (FileList, error) {
	if head == "" {
		return FileList{}, fmt.Errorf("github: list files %s/%s#%d: no head named", owner, repo, number)
	}
	list, err := c.listFiles(ctx, owner, repo, number, PullFilesPages(count))
	if err != nil {
		return FileList{}, err
	}
	base, now, err := c.PullSHAs(ctx, owner, repo, number)
	if err != nil {
		return FileList{}, err
	}
	if !strings.EqualFold(now, head) {
		return FileList{}, fmt.Errorf("github: list files %s/%s#%d: its head is %s now, not %s, so the pages may be another head's",
			owner, repo, number, shortRef(now), shortRef(head))
	}
	list.Base = base
	return list, nil
}

// listFiles reads up to maxPages pages of the files a pull request changes
// (ListFiles, ListFilesAt): not Complete when the last one was full.
func (c *Client) listFiles(ctx context.Context, owner, repo string, number, maxPages int) (FileList, error) {
	if err := checkRepo(owner, repo); err != nil {
		return FileList{}, err
	}
	if number < 1 {
		return FileList{}, fmt.Errorf("github: invalid pull request number %d", number)
	}
	var list FileList
	for page := 1; page <= maxPages; page++ {
		var entries []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		path := fmt.Sprintf("repos/%s/%s/pulls/%d/files?per_page=%d&page=%d", owner, repo, number, filesPerPage, page)
		op := fmt.Sprintf("list files %s/%s#%d page %d", owner, repo, number, page)
		if err := c.rest(ctx, op, "GET", path, nil, false, &entries); err != nil {
			return FileList{}, err
		}
		list.Entries += len(entries)
		for _, e := range entries {
			if e.Filename != "" {
				list.Paths = append(list.Paths, e.Filename)
			}
			if e.PreviousFilename != "" && e.PreviousFilename != e.Filename {
				list.Paths = append(list.Paths, e.PreviousFilename)
			}
		}
		if len(entries) < filesPerPage {
			list.Complete = true
			return list, nil
		}
	}
	return list, nil
}
