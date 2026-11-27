package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
)

// filesPages serves GET repos/o/r/pulls/N/files?per_page=100&page=P from pages
// (page 1 first); a page beyond the list is empty.
func filesPages(t *testing.T, pages ...[]map[string]string) *execx.Fake {
	t.Helper()
	return &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		var page int
		if _, err := fmt.Sscanf(c.Args[1][strings.Index(c.Args[1], "&page=")+1:], "page=%d", &page); err != nil {
			t.Errorf("no page in %q", c.Args[1])
		}
		body := []map[string]string{}
		if page <= len(pages) {
			body = pages[page-1]
		}
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return okResult(b)
	}}}}
}

// filePage is n entries named <prefix>0..<prefix>n-1.
func filePage(prefix string, n int) []map[string]string {
	out := make([]map[string]string, n)
	for i := range out {
		out[i] = map[string]string{"filename": fmt.Sprintf("%s%d", prefix, i), "status": "modified"}
	}
	return out
}

func TestListFilesSinglePage(t *testing.T) {
	f := filesPages(t, []map[string]string{{"filename": "docs/a.md"}, {"filename": "src/b.go"}})
	files, complete, err := (&Client{Run: f}).ListFiles(context.Background(), "talkable", "talkable", 42)
	if err != nil {
		t.Fatal(err)
	}
	if !complete || !reflect.DeepEqual(files, []string{"docs/a.md", "src/b.go"}) {
		t.Errorf("files = %q complete = %v", files, complete)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(f.Calls))
	}
	want := []string{"api", "repos/talkable/talkable/pulls/42/files?per_page=100&page=1", "--hostname", "github.com"}
	if c := f.Calls[0]; !reflect.DeepEqual(c.Args, want) || c.Mutates {
		t.Errorf("call = %v mutates=%v", c.Args, c.Mutates)
	}
}

func TestListFilesNoFiles(t *testing.T) {
	files, complete, err := (&Client{Run: filesPages(t)}).ListFiles(context.Background(), "talkable", "talkable", 1)
	if err != nil || !complete || len(files) != 0 {
		t.Errorf("files = %q complete = %v err = %v", files, complete, err)
	}
}

func TestListFilesStopsAtShortPage(t *testing.T) {
	f := filesPages(t, filePage("a", 100), filePage("b", 7), filePage("c", 100))
	files, complete, err := (&Client{Run: f}).ListFiles(context.Background(), "talkable", "talkable", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !complete || len(files) != 107 || files[0] != "a0" || files[106] != "b6" {
		t.Errorf("len = %d complete = %v", len(files), complete)
	}
	if len(f.Calls) != 2 {
		t.Errorf("calls = %d, want 2 (no third request after a short page)", len(f.Calls))
	}
}

func TestListFilesThreeFullPagesIsIncomplete(t *testing.T) {
	f := filesPages(t, filePage("a", 100), filePage("b", 100), filePage("c", 100), filePage("d", 100))
	files, complete, err := (&Client{Run: f}).ListFiles(context.Background(), "talkable", "talkable", 5)
	if err != nil {
		t.Fatal(err)
	}
	if complete {
		t.Error("complete = true after three full pages")
	}
	if len(files) != 300 || files[299] != "c99" {
		t.Errorf("len = %d", len(files))
	}
	if len(f.Calls) != 3 {
		t.Fatalf("calls = %d, want 3 (pages 1..3 only)", len(f.Calls))
	}
	for i, c := range f.Calls {
		if want := fmt.Sprintf("repos/talkable/talkable/pulls/5/files?per_page=100&page=%d", i+1); c.Args[1] != want {
			t.Errorf("call %d = %q, want %q", i, c.Args[1], want)
		}
	}
}

func TestListFilesExactlyThreePagesThenShortStillStops(t *testing.T) {
	// 250 files: two full pages and a short third.
	f := filesPages(t, filePage("a", 100), filePage("b", 100), filePage("c", 50))
	files, complete, err := (&Client{Run: f}).ListFiles(context.Background(), "talkable", "talkable", 5)
	if err != nil || !complete || len(files) != 250 {
		t.Errorf("len = %d complete = %v err = %v", len(files), complete, err)
	}
}

func TestListFilesRenameIncludesPreviousName(t *testing.T) {
	f := filesPages(t, []map[string]string{
		{"filename": "docs/main.go", "previous_filename": "src/main.go", "status": "renamed"},
		{"filename": "README.md", "previous_filename": "README.md", "status": "renamed"},
		{"filename": "new.txt", "status": "added"},
	})
	files, complete, err := (&Client{Run: f}).ListFiles(context.Background(), "talkable", "talkable", 9)
	if err != nil || !complete {
		t.Fatalf("complete = %v err = %v", complete, err)
	}
	want := []string{"docs/main.go", "src/main.go", "README.md", "new.txt"}
	if !slices.Equal(files, want) {
		t.Errorf("files = %q, want %q", files, want)
	}
}

func TestListFilesAPIErrorPropagates(t *testing.T) {
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		return failResult(c, []byte(`{"message":"Not Found","status":"404"}`), []byte("gh: Not Found (HTTP 404)\n"))
	}}}}
	files, complete, err := (&Client{Run: f}).ListFiles(context.Background(), "talkable", "talkable", 9)
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if files != nil || complete {
		t.Errorf("files = %q complete = %v on error", files, complete)
	}
}

func TestListFilesErrorOnLaterPageDropsPartialList(t *testing.T) {
	calls := 0
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		calls++
		if calls == 2 {
			return failResult(c, []byte(`{"message":"Server Error"}`), []byte("gh: Server Error (HTTP 502)\n"))
		}
		b, _ := json.Marshal(filePage("a", 100))
		return okResult(b)
	}}}}
	files, complete, err := (&Client{Run: f}).ListFiles(context.Background(), "talkable", "talkable", 9)
	if err == nil || files != nil || complete {
		t.Errorf("files = %d complete = %v err = %v", len(files), complete, err)
	}
}

func TestListFilesBadResponse(t *testing.T) {
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Result: execx.Result{Stdout: []byte(`{"message":"not a list"}`)}}}}
	if _, _, err := (&Client{Run: f}).ListFiles(context.Background(), "talkable", "talkable", 9); err == nil {
		t.Error("an object instead of a list was accepted")
	}
}

func TestListFilesRejectsBadArguments(t *testing.T) {
	f := &execx.Fake{}
	c := &Client{Run: f}
	if _, _, err := c.ListFiles(context.Background(), "talk able", "talkable", 1); err == nil {
		t.Error("bad owner accepted")
	}
	if _, _, err := c.ListFiles(context.Background(), "talkable", "..", 1); err == nil {
		t.Error("bad repo accepted")
	}
	if _, _, err := c.ListFiles(context.Background(), "talkable", "talkable", 0); err == nil {
		t.Error("number 0 accepted")
	}
	if len(f.Calls) != 0 {
		t.Errorf("calls = %d", len(f.Calls))
	}
}

// wholePages serves example/shop#7's files from pages (page 1 first; a page
// beyond them is empty, a nil page fails with a 502) and the pull request
// with its head after them (head "": that read fails with a 502).
func wholePages(t *testing.T, head string, pages ...[]map[string]string) *execx.Fake {
	t.Helper()
	return &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if c.Args[1] == "repos/example/shop/pulls/7" {
			if head == "" {
				return failResult(c, []byte(`{"message":"Server Error"}`), []byte("gh: Server Error (HTTP 502)\n"))
			}
			return okResult([]byte(`{"base":{"sha":"base1"},"head":{"sha":"` + head + `"}}`))
		}
		var page int
		if _, err := fmt.Sscanf(c.Args[1], "repos/example/shop/pulls/7/files?per_page=100&page=%d", &page); err != nil {
			t.Errorf("unexpected call %q", c.Args[1])
			return failResult(c, nil, []byte("gh: Not Found (HTTP 404)\n"))
		}
		body := []map[string]string{}
		if page <= len(pages) {
			if body = pages[page-1]; body == nil {
				return failResult(c, []byte(`{"message":"Server Error"}`), []byte("gh: Server Error (HTTP 502)\n"))
			}
		}
		b, err := json.Marshal(body)
		if err != nil {
			t.Error(err)
		}
		return okResult(b)
	}}}}
}

// callPaths are the paths of the fake's calls, in order.
func callPaths(f *execx.Fake) []string {
	var out []string
	for _, c := range f.Calls {
		out = append(out, c.Args[1])
	}
	return out
}

// A list past the Details' first 100 is read whole: every page, a rename
// by both its names, then the pull request's head, which is the one the
// caller named.
func TestListFilesAtReadsEveryPageThenTheHead(t *testing.T) {
	page2 := filePage("b", 26)
	page2 = append(page2, map[string]string{"filename": ".github/workflows/ci.yml", "previous_filename": "ci/old.yml", "status": "renamed"})
	f := wholePages(t, "abc123", filePage("a", 100), page2)
	list, err := (&Client{Run: f}).ListFilesAt(context.Background(), "example", "shop", 7, "abc123", 127)
	if err != nil || !list.Complete || list.Entries != 127 || list.Base != "base1" {
		t.Fatalf("complete = %v, entries = %d, base = %q, err = %v: want 127 entries, complete, base1 (the head read's)",
			list.Complete, list.Entries, list.Base, err)
	}
	files := list.Paths
	if len(files) != 128 || files[0] != "a0" || !slices.Contains(files, ".github/workflows/ci.yml") || !slices.Contains(files, "ci/old.yml") {
		t.Fatalf("files = %d, want the 127 entries and the path the rename leaves", len(files))
	}
	want := []string{"repos/example/shop/pulls/7/files?per_page=100&page=1", "repos/example/shop/pulls/7/files?per_page=100&page=2",
		"repos/example/shop/pulls/7"}
	if got := callPaths(f); !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	for _, c := range f.Calls {
		if c.Mutates {
			t.Errorf("%q marked as a write", c.Args[1])
		}
	}
}

// GitHub lists at most 3,000 files of a pull request: thirty full pages
// leave the list cut (complete false), and no page past them is asked.
func TestListFilesAtStopsAtGitHubsCap(t *testing.T) {
	pages := make([][]map[string]string, PullFilesMaxPages+1)
	for i := range pages {
		pages[i] = filePage(fmt.Sprintf("p%d-", i), 100)
	}
	f := wholePages(t, "abc123", pages...)
	list, err := (&Client{Run: f}).ListFilesAt(context.Background(), "example", "shop", 7, "abc123", PullFilesCap)
	if err != nil || list.Complete || len(list.Paths) != PullFilesCap {
		t.Fatalf("files = %d, complete = %v, err = %v: want %d, cut", len(list.Paths), list.Complete, err, PullFilesCap)
	}
	if n := len(f.Calls); n != PullFilesMaxPages+1 {
		t.Fatalf("calls = %d, want %d pages and the head", n, PullFilesMaxPages)
	}
}

// A read makes no more calls than the caller's count of files needs: the
// pages that hold them, the one that shows the list ends there, and the
// head. A list longer than the count is cut at those pages (not
// Complete), and no page past them is asked.
func TestListFilesAtReadsNoPagePastTheCount(t *testing.T) {
	for _, tc := range []struct{ count, pages int }{{0, 1}, {99, 1}, {100, 2}, {127, 2}, {2999, 30}, {3000, 30}, {5000, 30}} {
		if got := PullFilesPages(tc.count); got != tc.pages {
			t.Errorf("PullFilesPages(%d) = %d, want %d", tc.count, got, tc.pages)
		}
	}
	f := wholePages(t, "abc123", filePage("a", 100), filePage("b", 100), filePage("c", 100))
	list, err := (&Client{Run: f}).ListFilesAt(context.Background(), "example", "shop", 7, "abc123", 150)
	if err != nil || list.Complete || len(list.Paths) != 200 {
		t.Fatalf("files = %d, complete = %v, err = %v: want the two pages, cut", len(list.Paths), list.Complete, err)
	}
	want := []string{"repos/example/shop/pulls/7/files?per_page=100&page=1", "repos/example/shop/pulls/7/files?per_page=100&page=2",
		"repos/example/shop/pulls/7"}
	if got := callPaths(f); !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
}

// The pages name no commit: a head that moved while they were read makes
// them no list of the head asked for, so the call fails and gives none.
func TestListFilesAtRefusesPagesOfAHeadThatMoved(t *testing.T) {
	f := wholePages(t, "def456", filePage("a", 100), filePage("b", 27))
	list, err := (&Client{Run: f}).ListFilesAt(context.Background(), "example", "shop", 7, "abc123", 127)
	if err == nil || list.Paths != nil || list.Complete {
		t.Fatalf("files = %d, complete = %v, err = %v: want an error and no list", len(list.Paths), list.Complete, err)
	}
	if !strings.Contains(err.Error(), "def456") {
		t.Errorf("err = %v, want it to name the head GitHub has", err)
	}
}

// A page that fails gives no list, never the pages before it, and asks no
// head.
func TestListFilesAtGivesNoListWhenAPageFails(t *testing.T) {
	f := wholePages(t, "abc123", filePage("a", 100), nil)
	list, err := (&Client{Run: f}).ListFilesAt(context.Background(), "example", "shop", 7, "abc123", 127)
	if err == nil || list.Paths != nil || list.Complete {
		t.Fatalf("files = %d, complete = %v, err = %v: want an error and no list", len(list.Paths), list.Complete, err)
	}
	if n := len(f.Calls); n != 2 {
		t.Fatalf("calls = %q, want the two pages alone", callPaths(f))
	}
}

// The head is read after the pages, and a read of it that fails gives no
// list either: the pages name no commit, and without the head nothing
// says they are the list of the head asked for.
func TestListFilesAtGivesNoListWhenTheHeadReadFails(t *testing.T) {
	f := wholePages(t, "", filePage("a", 100), filePage("b", 27))
	list, err := (&Client{Run: f}).ListFilesAt(context.Background(), "example", "shop", 7, "abc123", 127)
	if err == nil || list.Paths != nil || list.Complete {
		t.Fatalf("files = %d, complete = %v, err = %v: want an error and no list", len(list.Paths), list.Complete, err)
	}
	want := []string{"repos/example/shop/pulls/7/files?per_page=100&page=1", "repos/example/shop/pulls/7/files?per_page=100&page=2",
		"repos/example/shop/pulls/7"}
	if got := callPaths(f); !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want the pages and the head", got)
	}
}
