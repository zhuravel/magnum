package engine

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// cloneGit's clones hold the heads in has, by clone: the tree of a head is
// read only in a clone that holds it, and fails elsewhere as git's ls-tree
// does (a nil has: every clone holds every head). It finds a repository's
// clone only under the clone root that holds it (found: root -> owner/name
// -> clone), and records each read and each search.
type cloneGit struct {
	fakeGit
	mu       sync.Mutex
	has      map[string][]string          // clone -> the heads it holds
	found    map[string]map[string]string // clone root -> owner/name -> clone
	reads    []string                     // "<clone>@<head>", each Tree
	searches []string                     // "<clone root>:<owner>/<name>", each FindClone
}

func (g *cloneGit) Tree(ctx context.Context, dir, rev string, keep func(string) bool) (gitx.Tree, error) {
	g.mu.Lock()
	g.reads = append(g.reads, dir+"@"+rev)
	holds := g.has == nil || slices.Contains(g.has[dir], rev)
	g.mu.Unlock()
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
// of the repository.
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
			if _, err := h.st.UpsertRepo(h.ctx, store.Repo{NodeID: "R_zhuravel/app", Owner: "zhuravel", Name: "app",
				WatchOwner: "zhuravel", Mode: store.RepoModePerPR, ClonePath: new(recorded)}); err != nil {
				t.Fatal(err)
			}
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
