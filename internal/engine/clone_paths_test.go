package engine

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// cloneGit's clones hold the heads in has, by clone: the tree of a head is
// read only in a clone that holds it, and fails elsewhere as git's ls-tree
// does (a nil has: every clone holds every head). While treeErr is set,
// every read fails with it instead: git itself fails, whatever the clones
// hold. It finds a repository's clone only under the clone root that holds
// it (found: root -> owner/name -> clone), and records each read and each
// search.
type cloneGit struct {
	fakeGit
	mu       sync.Mutex
	has      map[string][]string          // clone -> the heads it holds
	treeErr  error                        // every Tree fails with it
	found    map[string]map[string]string // clone root -> owner/name -> clone
	reads    []string                     // "<clone>@<head>", each Tree
	searches []string                     // "<clone root>:<owner>/<name>", each FindClone
}

func (g *cloneGit) Tree(ctx context.Context, dir, rev string, keep func(string) bool) (gitx.Tree, error) {
	g.mu.Lock()
	g.reads = append(g.reads, dir+"@"+rev)
	holds, treeErr := g.has == nil || slices.Contains(g.has[dir], rev), g.treeErr
	g.mu.Unlock()
	if treeErr != nil {
		return gitx.Tree{}, treeErr
	}
	if !holds {
		return gitx.Tree{}, fmt.Errorf("gitx: ls-tree -r %s: exit status 128: fatal: not a tree object", rev)
	}
	return g.fakeGit.Tree(ctx, dir, rev, keep)
}

func (g *cloneGit) FindClone(_ context.Context, root, owner, name string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.searches = append(g.searches, root+":"+owner+"/"+name)
	if p, ok := g.found[root][owner+"/"+name]; ok {
		return p, nil
	}
	return "", fmt.Errorf("%w: %s/%s under %s", gitx.ErrNoClone, owner, name, root)
}

func (g *cloneGit) read() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.reads)
}

func (g *cloneGit) searched() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.searches)
}

// A round fetches a PR's head into the main clone of the PR's slot. Four
// repositories recorded another folder as their main clone (an older clone
// root's, still a repository), and the gates read every head there: 1,358
// "not a tree object" warnings in three days, three approvals refused and
// every session that reloads its config quit before each move. The head's
// links are read in the main clone of the slot the PR holds; the recorded
// clone serves a PR that holds none.
func TestTheHeadsLinksAreReadInTheSlotsMainCloneWhenTheRecordedCloneIsAnotherFolder(t *testing.T) {
	g := &cloneGit{}
	h := newHarness(t, func(h *harness) { h.d.Git = g })
	pr := h.reviewedPR(2, "b1")
	sl, err := h.st.SlotByPR(h.ctx, pr.ID)
	if err != nil || sl.MainClone == "" {
		t.Fatalf("the reviewed PR's slot = %+v, %v; want one with a main clone", sl, err)
	}
	other := filepath.Join(t.TempDir(), "talkable")
	if err := h.st.SetRepoClonePath(h.ctx, pr.RepoID, other); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.has = map[string][]string{sl.MainClone: {"b2"}}
	g.reads = nil
	g.mu.Unlock()

	pr.HeadSHA = "b2"
	if _, err := h.e.configLinks(h.ctx, pr); err != nil {
		t.Fatalf("configLinks of b2, which the slot's main clone holds: %v (reads %q)", err, g.read())
	}
	if want := []string{sl.MainClone + "@b2"}; !slices.Equal(g.read(), want) {
		t.Fatalf("reads = %q, want %q: the slot's main clone, not the recorded %s", g.read(), want, other)
	}
	if got := h.e.headClone(h.ctx, store.PR{ID: pr.ID + 1000, RepoID: pr.RepoID}); got != other {
		t.Fatalf("the clone of a PR that holds no slot = %q, want the recorded %q", got, other)
	}
}

// clonePath kept any recorded clone that was still a git repository, so a
// repository whose clone moved under a new clone root kept the old folder
// for good (discovery never ran again). A recorded repository outside the
// watch's clone root gives way to the clone found under that root; one under
// the root stays, and so does one outside it while the root holds no clone
// of the repository. A head the old folder lacked is read again, in the new
// one, right after the poll replaced the clone, not once its wait ends
// (cloneMoved); while the recorded clone stays, so does the head's wait.
func TestARecordedCloneOutsideTheCloneRootIsReplacedByTheFoundOne(t *testing.T) {
	storetest.Parallel(t)
	repoDir := func(t *testing.T, dir string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for _, tc := range []struct {
		name     string
		recorded func(root, elsewhere string) string
		found    bool // the clone root holds a clone of the repository
		want     func(root, recorded string) string
		searches int
	}{
		{name: "outside the root, a clone under it",
			recorded: func(_, elsewhere string) string { return filepath.Join(elsewhere, "app") }, found: true,
			want: func(root, _ string) string { return filepath.Join(root, "app") }, searches: 1},
		{name: "outside the root, no clone under it",
			recorded: func(_, elsewhere string) string { return filepath.Join(elsewhere, "app") },
			want:     func(_, recorded string) string { return recorded }, searches: 1},
		{name: "under the root",
			recorded: func(root, _ string) string { return filepath.Join(root, "zhuravel-app") }, found: true,
			want: func(_, recorded string) string { return recorded }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, elsewhere := filepath.Join(t.TempDir(), "clones"), t.TempDir()
			recorded := repoDir(t, tc.recorded(root, elsewhere))
			g := &cloneGit{}
			if tc.found {
				g.found = map[string]map[string]string{root: {"zhuravel/app": repoDir(t, filepath.Join(root, "app"))}}
			}
			h := newHarness(t, func(h *harness) {
				h.d.Git = g
				for i := range h.cfg.Watches {
					if h.cfg.Watches[i].Owner == "zhuravel" {
						h.cfg.Watches[i].CloneRoot = root
					}
				}
			})
			row, err := h.st.UpsertRepo(h.ctx, store.Repo{NodeID: "R_zhuravel/app", Owner: "zhuravel", Name: "app",
				WatchOwner: "zhuravel", Mode: store.RepoModePerPR, ClonePath: new(recorded)})
			if err != nil {
				t.Fatal(err)
			}
			// A head of the repository that no clone holds yet is asked before the poll: a PR
			// that holds no slot is read in the recorded clone, and its failure is kept.
			lacked := store.PR{ID: 9001, RepoID: row.ID, HeadSHA: "z9"}
			holds := func(has map[string][]string) {
				g.mu.Lock()
				g.has = has
				g.mu.Unlock()
			}
			holds(map[string][]string{})
			if _, err := h.e.configLinks(h.ctx, lacked); err == nil || !slices.Equal(g.read(), []string{recorded + "@z9"}) {
				t.Fatalf("configLinks of a head no clone holds = %v (reads %q), want a failed read in the recorded %s", err, g.read(), recorded)
			}
			holds(nil)
			h.open(prSpec{n: 1, head: "a1"})
			h.gh.set("zhuravel/app", prSpec{n: 1, head: "x1", updated: h.clock.Now()})
			h.startup()
			h.tick()
			h.advance(time.Minute)
			h.tick()

			repo, err := h.st.RepoByFullName(h.ctx, "zhuravel/app")
			want := tc.want(root, recorded)
			if err != nil || deref(repo.ClonePath) != want {
				t.Fatalf("recorded clone = %q, %v; want %q", deref(repo.ClonePath), err, want)
			}
			var searches int
			for _, s := range g.searched() {
				if s != root+":zhuravel/app" {
					t.Fatalf("searched %q, want only the watch's clone root %s", s, root)
				}
				searches++
			}
			if (searches > 0) != (tc.searches > 0) {
				t.Fatalf("%d searches of the clone root, want %v", searches, tc.searches > 0)
			}
			// The head's wait (linkRetryAfter) has not ended. Only the clone under the root holds it now.
			holds(map[string][]string{filepath.Join(root, "app"): {"z9"}})
			reads := len(g.read())
			_, linksErr := h.e.configLinks(h.ctx, lacked)
			switch again := g.read()[reads:]; {
			case want == recorded && (linksErr == nil || len(again) != 0):
				t.Fatalf("the recorded clone stays, yet configLinks of the head it lacks = %v with the reads %q before its wait ended; want the kept failure",
					linksErr, again)
			case want != recorded && (linksErr != nil || !slices.Equal(again, []string{want + "@z9"})):
				t.Fatalf("after the poll replaced the clone, configLinks of the head the old folder lacked = %v with the reads %q; want it read at once in %s",
					linksErr, again, want)
			}
			evs := h.events("repo.clone_found")
			if want == recorded {
				if len(evs) != 0 {
					t.Fatalf("events = %+v, want none: the recorded clone stays", evs)
				}
				return
			}
			wantMsg := "main clone: " + want + " (it replaces " + recorded + ", a repository outside clone_root " + root + ")"
			if len(evs) != 1 || evs[0].Message != wantMsg {
				t.Fatalf("events = %+v, want one saying %q", evs, wantMsg)
			}
		})
	}
}

// A head the clone lacks was read again every two minutes for good (four
// heads, 720 failed `git ls-tree` a day each), and a PR whose head and
// reviewed head both failed was logged again at every read, since the last
// error was kept by PR. Each failed read in a row doubles the head's wait,
// up to linkRetryMax, a fetch that brings the head starts it over, and the
// failure is logged once per head.
func TestAHeadTheCloneLacksIsReadAgainWithAGrowingWait(t *testing.T) {
	var logs syncBuffer
	g := &cloneGit{has: map[string][]string{}}
	h := newHarness(t, func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		h.d.Git = g
	})
	head, reviewed := store.PR{ID: 7, HeadSHA: "b2"}, store.PR{ID: 7, HeadSHA: "b1"}
	ask := func() {
		t.Helper()
		for _, pr := range []store.PR{head, reviewed} {
			if _, err := h.e.configLinks(h.ctx, pr); err == nil {
				t.Fatalf("configLinks of %s, which the clone lacks: no error", pr.HeadSHA)
			}
		}
	}
	reads := func() int { return len(g.read()) / 2 } // of each head
	ask()
	if reads() != 1 {
		t.Fatalf("reads = %q, want one of each head", g.read())
	}
	// 2, 4, 8, 16 and 32 minutes, then linkRetryMax: no read before a wait ends, one right after.
	n := 1
	for _, wait := range []time.Duration{linkRetryAfter, 2 * linkRetryAfter, 4 * linkRetryAfter, 8 * linkRetryAfter, 16 * linkRetryAfter,
		linkRetryMax, linkRetryMax} {
		h.advance(wait - time.Second)
		ask()
		if reads() != n {
			t.Fatalf("read %d of each head came before its wait of %s ended: %q", n+1, wait, g.read())
		}
		h.advance(2 * time.Second)
		ask()
		if n++; reads() != n {
			t.Fatalf("after a wait of %s: %d reads of each head, want %d", wait, reads(), n)
		}
	}
	if linkRetryMax <= 16*linkRetryAfter || linkRetryMax > 2*time.Hour {
		t.Fatalf("linkRetryMax = %s, want more than %s and at most 2h", linkRetryMax, 16*linkRetryAfter)
	}
	for _, sha := range []string{"b1", "b2"} {
		if got := strings.Count(logs.String(), "head="+sha+" "); got != 1 {
			t.Fatalf("head %s was logged %d times in %d reads, want once:\n%s", sha, got, n, logs.String())
		}
	}

	// A fetch that brings the head starts its wait over; the other head's stays.
	h.e.headFetched("b2")
	ask()
	h.advance(linkRetryAfter + time.Second)
	ask()
	want := []string{"@b2", "@b2"}
	if got := g.read()[2*n:]; !slices.Equal(got, want) {
		t.Fatalf("reads after the fetch of b2 = %q, want %q: at once, and again after %s", got, want, linkRetryAfter)
	}
}

// The growing wait is for a head the clone lacks, which only a fetch brings.
// It applied to every failure a fetch or a working git may heal, so while
// git failed for another cause (the clone's volume away, a git that timed
// out under load) every open PR's head climbed to an hour's wait, and once
// git worked again the gates still answered "cannot read where the head's
// links lead" for up to an hour (an auto-approval refused, a trivial push
// reviewed again). Such a failure is read again every linkRetryAfter,
// however many reads failed, and heals with the first read that works.
func TestAHeadWhoseReadFailsForAnotherCauseIsReadAgainEveryTwoMinutes(t *testing.T) {
	storetest.Parallel(t)
	const clone = "/clones/app"
	for name, cause := range map[string]error{
		"git timed out": fmt.Errorf("gitx: ls-tree -r b1: %w",
			&execx.RunError{Cmd: execx.Cmd{Name: "git", Args: []string{"-C", clone, "ls-tree"}}, Err: context.DeadlineExceeded}),
		"the clone's folder is away": fmt.Errorf("gitx: ls-tree -r b1: %w",
			&execx.RunError{Cmd: execx.Cmd{Name: "git", Args: []string{"-C", clone, "ls-tree"}},
				Err: &fs.PathError{Op: "chdir", Path: clone, Err: syscall.ENOENT}}),
		"the folder is no repository": fmt.Errorf("gitx: ls-tree -r b1: %w",
			&execx.ExitError{Cmd: execx.Cmd{Name: "git", Args: []string{"-C", clone, "ls-tree"}}, Code: 128,
				Stderr: "fatal: not a git repository (or any of the parent directories): .git"}),
	} {
		t.Run(name, func(t *testing.T) {
			g := &cloneGit{treeErr: cause}
			h := newHarness(t, func(h *harness) { h.d.Git = g })
			pr := store.PR{ID: 7, HeadSHA: "b1"}
			fails := func() {
				t.Helper()
				if _, err := h.e.configLinks(h.ctx, pr); err == nil {
					t.Fatal("configLinks while git fails: no error")
				}
			}
			fails()
			for n := 1; n <= 6; n++ { // the 7th failure waits as long as the 1st
				h.advance(linkRetryAfter - time.Second)
				fails()
				if got := len(g.read()); got != n {
					t.Fatalf("read %d came before %s passed: %d reads", n+1, linkRetryAfter, got)
				}
				h.advance(2 * time.Second)
				fails()
				if got := len(g.read()); got != n+1 {
					t.Fatalf("%s after failure %d: %d reads, want %d (the wait must not grow)", linkRetryAfter+time.Second, n, got, n+1)
				}
			}
			g.mu.Lock()
			g.treeErr = nil
			g.mu.Unlock()
			h.advance(linkRetryAfter + time.Second)
			if _, err := h.e.configLinks(h.ctx, pr); err != nil {
				t.Fatalf("configLinks %s after git works again: %v", linkRetryAfter+time.Second, err)
			}
		})
	}
}

// A failure of another cause is no step of a missing head's growing wait:
// it is kept for linkRetryAfter whatever wait the head had reached, and the
// head, if the clone still lacks it once git works, starts at linkRetryAfter
// again.
func TestAnotherFailureStartsAMissingHeadsWaitOver(t *testing.T) {
	g := &cloneGit{has: map[string][]string{}}
	h := newHarness(t, func(h *harness) { h.d.Git = g })
	pr := store.PR{ID: 7, HeadSHA: "b1"}
	fails := func() {
		t.Helper()
		if _, err := h.e.configLinks(h.ctx, pr); err == nil {
			t.Fatal("configLinks of a head that cannot be read: no error")
		}
	}
	setErr := func(err error) {
		g.mu.Lock()
		g.treeErr = err
		g.mu.Unlock()
	}
	// The clone lacks the head: 2 and 4 minutes, and the third failed read would wait 8.
	fails()
	h.advance(linkRetryAfter + time.Second)
	fails()
	h.advance(2*linkRetryAfter + time.Second)
	setErr(fmt.Errorf("gitx: ls-tree -r b1: %w", context.DeadlineExceeded))
	fails()
	if got := len(g.read()); got != 3 {
		t.Fatalf("reads = %d, want 3: two of a head the clone lacks, one that timed out", got)
	}
	// The timeout is kept for linkRetryAfter, not for the 8 minutes of the missing head's next step.
	setErr(nil)
	h.advance(linkRetryAfter + time.Second)
	fails()
	if got := len(g.read()); got != 4 {
		t.Fatalf("%s after a timeout: %d reads, want 4", linkRetryAfter+time.Second, got)
	}
	// The clone still lacks the head: its wait starts at linkRetryAfter again, then doubles.
	h.advance(linkRetryAfter + time.Second)
	fails()
	if got := len(g.read()); got != 5 {
		t.Fatalf("%s after the first read of the missing head since the timeout: %d reads, want 5", linkRetryAfter+time.Second, got)
	}
	h.advance(linkRetryAfter + time.Second)
	fails()
	if got := len(g.read()); got != 5 {
		t.Fatalf("the second failed read in a row waits %s, but the head was read %s into it", 2*linkRetryAfter, linkRetryAfter+time.Second)
	}
}

// A longer wait still ends: a head the clone gets with no fetch of magnum's
// (another PR's fetch, a fetch by hand) is read once its wait is over, and
// its answer is kept as any head's.
func TestAHeadTheCloneGetsWithoutAFetchIsReadOnceItsWaitEnds(t *testing.T) {
	g := &cloneGit{has: map[string][]string{}}
	h := newHarness(t, func(h *harness) { h.d.Git = g })
	pr := store.PR{ID: 7, HeadSHA: "b1"}
	for range 2 {
		if _, err := h.e.configLinks(h.ctx, pr); err == nil {
			t.Fatal("configLinks of a head the clone lacks: no error")
		}
		h.advance(linkRetryAfter + time.Second)
	}
	g.mu.Lock()
	g.has = map[string][]string{"": {"b1"}} // the PR holds no slot and its repository records no clone
	g.mu.Unlock()
	if _, err := h.e.configLinks(h.ctx, pr); err == nil {
		t.Fatalf("configLinks %s into a wait of %s: read again", linkRetryAfter+time.Second, 2*linkRetryAfter)
	}
	h.advance(linkRetryAfter)
	for range 3 {
		if _, err := h.e.configLinks(h.ctx, pr); err != nil {
			t.Fatalf("configLinks once the clone holds the head: %v", err)
		}
	}
	if n := len(g.read()); n != 3 {
		t.Fatalf("reads = %d, want 3: two that failed and the one that read it", n)
	}
}
