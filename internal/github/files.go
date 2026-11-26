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
	return c.listFiles(ctx, owner, repo, number, filesMaxPages)
}

// ListFilesAt reads every file a pull request changes at head, as ListFiles
// names them (a rename by both its names), up to PullFilesMaxPages pages of
// 100 (GitHub's own cap, PullFilesCap), and then the pull request's head
// (PullSHAs): the endpoint names no commit, so pages read while the head
// moved would be another head's list, and a head other than head after the
// pages is an error. complete is false when the last page read was full:
// GitHub lists no more. A page that fails is an error, and no list: a
// caller never takes part of the pages for the whole. A missing
// repository or pull request is an error matching ErrNotFound.
func (c *Client) ListFilesAt(ctx context.Context, owner, repo string, number int, head string) (files []string, complete bool, err error) {
	if head == "" {
		return nil, false, fmt.Errorf("github: list files %s/%s#%d: no head named", owner, repo, number)
	}
	files, complete, err = c.listFiles(ctx, owner, repo, number, PullFilesMaxPages)
	if err != nil {
		return nil, false, err
	}
	_, now, err := c.PullSHAs(ctx, owner, repo, number)
	if err != nil {
		return nil, false, err
	}
	if !strings.EqualFold(now, head) {
		return nil, false, fmt.Errorf("github: list files %s/%s#%d: its head is %s now, not %s, so the pages may be another head's",
			owner, repo, number, shortRef(now), shortRef(head))
	}
	return files, complete, nil
}

// listFiles reads up to maxPages pages of the files a pull request changes
// (ListFiles, ListFilesAt): complete is false when the last one was full.
func (c *Client) listFiles(ctx context.Context, owner, repo string, number, maxPages int) (files []string, complete bool, err error) {
	if err := checkRepo(owner, repo); err != nil {
		return nil, false, err
	}
	if number < 1 {
		return nil, false, fmt.Errorf("github: invalid pull request number %d", number)
	}
	for page := 1; page <= maxPages; page++ {
		var entries []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		}
		path := fmt.Sprintf("repos/%s/%s/pulls/%d/files?per_page=%d&page=%d", owner, repo, number, filesPerPage, page)
		op := fmt.Sprintf("list files %s/%s#%d page %d", owner, repo, number, page)
		if err := c.rest(ctx, op, "GET", path, nil, false, &entries); err != nil {
			return nil, false, err
		}
		for _, e := range entries {
			if e.Filename != "" {
				files = append(files, e.Filename)
			}
			if e.PreviousFilename != "" && e.PreviousFilename != e.Filename {
				files = append(files, e.PreviousFilename)
			}
		}
		if len(entries) < filesPerPage {
			return files, true, nil
		}
	}
	return files, false, nil
}
