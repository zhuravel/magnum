package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// gitWorld is a real origin of the harness's repository in a temp dir
// (master, and a PR branch a test builds) and the treeless mirror of it in
// which a staging client checks base merges (Deps.Merges), cloned from the
// origin's master by the world itself: nothing reaches the network.
type gitWorld struct {
	t      *testing.T
	run    *execx.Real
	origin string
	mirror string
	gate   *gitGate
	// steering is the client's Deps.Steering when set (else the default
	// kinds' steeringOf).
	steering func(context.Context, gitx.Tree, func([]string) (map[string]string, error)) (map[string]string, error)
}

// gitGate is the world's client's runner: real git, except that a command
// whose args hold hang waits until the test releases it or its context
// ends (a git that does not answer).
type gitGate struct {
	execx.Runner
	mu      sync.Mutex
	hang    string
	release chan struct{}
	// fails makes the commands whose args hold it fail at once.
	fails string
}

// hold makes the commands whose args hold arg wait until release.
func (g *gitGate) hold(arg string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hang, g.release = arg, make(chan struct{})
}

// let lets the held commands run.
func (g *gitGate) let() {
	g.mu.Lock()
	defer g.mu.Unlock()
	close(g.release)
	g.hang = ""
}

// fail makes the commands whose args hold arg fail at once, as a git that
// cannot read.
func (g *gitGate) fail(arg string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fails = arg
}

func (g *gitGate) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	g.mu.Lock()
	hang, release, fails := g.hang, g.release, g.fails
	g.mu.Unlock()
	if fails != "" && slices.Contains(c.Args, fails) {
		return execx.Result{}, errors.New("fatal: unable to read the patch")
	}
	if hang != "" && slices.Contains(c.Args, hang) {
		select {
		case <-ctx.Done():
			return execx.Result{}, ctx.Err()
		case <-release:
		}
	}
	return g.Runner.Run(ctx, c)
}

func newGitWorld(t *testing.T) *gitWorld {
	t.Helper()
	home := t.TempDir()
	global := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(global, []byte("[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := &execx.Real{BaseEnv: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_GLOBAL=" + global, "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com", "LC_ALL=C"}}
	w := &gitWorld{t: t, run: run, origin: t.TempDir(), mirror: filepath.Join(t.TempDir(), "talkable", "talkable.git"), gate: &gitGate{Runner: run}}
	w.git("init", "-q", "-b", "master")
	w.git("config", "uploadpack.allowFilter", "true")
	w.git("config", "uploadpack.allowAnySHA1InWant", "true")
	return w
}

// out is git's stdout in dir, untrimmed but for its last newline.
func (w *gitWorld) out(dir string, args ...string) (string, error) {
	res, err := w.run.Run(context.Background(), execx.Cmd{Name: "git", Args: append([]string{"-C", dir}, args...), Probe: true, Quiet: true})
	return strings.TrimSuffix(string(res.Stdout), "\n"), err
}

func (w *gitWorld) git(args ...string) string {
	w.t.Helper()
	s, err := w.out(w.origin, args...)
	if err != nil {
		w.t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(s)
}

// commit writes files (path to text) on the branch checked out and
// commits them.
func (w *gitWorld) commit(msg string, files map[string]string) string {
	w.t.Helper()
	for p, text := range files {
		full := filepath.Join(w.origin, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			w.t.Fatal(err)
		}
	}
	w.git("add", "-A")
	w.git("commit", "-qm", msg)
	return w.git("rev-parse", "HEAD")
}

// mergeMaster merges master into the branch checked out, as an author
// does: false on a conflict, which the test resolves and commits.
func (w *gitWorld) mergeMaster() bool {
	_, err := w.out(w.origin, "merge", "-q", "--no-edit", "master")
	return err == nil
}

// pr builds master's base, the PR's commit and master's next one on path:
// b1 (base), h1 (the PR on b1: the reviewed commit) and b2 (master's on
// b1), the PR's branch checked out at h1.
func (w *gitWorld) pr(path, base, pr, master string) (b1, h1, b2 string) {
	w.t.Helper()
	b1 = w.commit("b1", map[string]string{path: base})
	w.git("checkout", "-qb", "pr")
	h1 = w.commit("h1", map[string]string{path: pr})
	w.git("checkout", "-q", "master")
	b2 = w.commit("b2", map[string]string{path: master})
	w.git("checkout", "-q", "pr")
	return b1, h1, b2
}

// client clones the mirror from the origin's master, as staging's clone
// does (bare, treeless, that branch alone), and returns a staging client
// on it, which reads where a head's links lead with the default kinds;
// mirror, when not nil, replaces where the client finds it, and timeout,
// when set, bounds a check.
func (w *gitWorld) client(mirror func(string) (string, bool), timeout ...time.Duration) *staging.Client {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(w.mirror), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if _, err := os.Stat(w.mirror); err != nil {
		prev := w.git("rev-parse", "--abbrev-ref", "HEAD")
		w.git("checkout", "-q", "master")
		if _, err := w.out(filepath.Dir(w.mirror), "clone", "-q", "--bare", "--filter=tree:0", "--single-branch", "--no-tags", "file://"+w.origin, w.mirror); err != nil {
			w.t.Fatal(err)
		}
		w.git("checkout", "-q", prev)
	}
	if mirror == nil {
		mirror = func(string) (string, bool) { return w.mirror, true }
	}
	origin := w.origin
	steering := w.steering
	if steering == nil {
		steering = steeringOf(defaultKinds)
	}
	c := staging.New(staging.Deps{
		Git:          staging.NewGitFrom(w.gate, func(string) string { return "file://" + origin }),
		Mirror:       mirror,
		GitEnv:       func(string) map[string]string { return map[string]string{} },
		Steering:     steering,
		MergeTimeout: append(timeout, 0)[0],
	})
	w.t.Cleanup(c.Close)
	return c
}

// freshClient is a staging client on a mirror not cloned yet, on the clock
// now: its first check starts the clone in the background and cannot run
// until it is done, as a daemon's first base merge of a repository. It
// returns the mirror's dir too.
func (w *gitWorld) freshClient(now func() time.Time) (*staging.Client, string) {
	w.t.Helper()
	dir := filepath.Join(w.t.TempDir(), "staging", "talkable", "talkable.git")
	origin := w.origin
	c := staging.New(staging.Deps{
		Git:      staging.NewGitFrom(w.gate, func(string) string { return "file://" + origin }),
		Mirror:   func(string) (string, bool) { return dir, true },
		GitEnv:   func(string) map[string]string { return map[string]string{} },
		Steering: steeringOf(defaultKinds),
		Now:      now,
	})
	w.t.Cleanup(c.Close)
	return c, dir
}

// syncMerges is a check of base merges that waits (at most 30 seconds) for
// each check's final outcome before it answers: for rows about what the
// engine asks git, not when.
type syncMerges struct{ c *staging.Client }

func (s syncMerges) Merge(repo string, q staging.MergeQuery) (staging.MergeResult, bool) {
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if res, done := s.c.Merge(repo, q); done || time.Now().After(end) {
			return res, done
		}
	}
}

// listConflict is the review's probe of a resolution: the PR's method and
// master's, inserted at the same place in list.rb, so git's merge conflicts
// there, and the author's merge keeps both, the PR's own diff in that file
// the same before and after it.
var listConflict = struct{ base, pr, master, resolved string }{
	base:     "class List\nend\n",
	pr:       "class List\n  def a; 1; end\nend\n",
	master:   "class List\n  def b; 2; end\nend\n",
	resolved: "class List\n  def a; 1; end\n  def b; 2; end\nend\n",
}

// keepBoth builds the probe: b1 with list.rb and rate.rb, the PR's h1 on
// it changing both, master's b2 adding its method to list.rb, and the PR's
// merge of master keeping both methods; with rate, a commit after it
// changes one line of rate.rb. It returns h1, b2 and the head.
func keepBoth(w *gitWorld, rate bool) (h1, b2, head string) {
	w.t.Helper()
	w.commit("b1", map[string]string{"app/models/list.rb": listConflict.base, "app/models/rate.rb": "class Rate\nend\n"})
	w.git("checkout", "-qb", "pr")
	h1 = w.commit("h1", map[string]string{"app/models/list.rb": listConflict.pr, "app/models/rate.rb": "class Rate\n  def value\n    0.1\n  end\nend\n"})
	w.git("checkout", "-q", "master")
	b2 = w.commit("b2", map[string]string{"app/models/list.rb": listConflict.master})
	w.git("checkout", "-q", "pr")
	if w.mergeMaster() {
		w.t.Fatal("the merge is clean")
	}
	head = w.commit("merge master", map[string]string{"app/models/list.rb": listConflict.resolved})
	if rate {
		head = w.commit("rate", map[string]string{"app/models/rate.rb": "class Rate\n  def value\n    0.2\n  end\nend\n"})
	}
	return h1, b2, head
}

// awaitTry waits, at most 30 seconds, until the first try of q's check has
// ended without an answer it could give (the mirror being cloned): Merge
// then reports its failure, the check not final.
func awaitTry(t *testing.T, c *staging.Client, q staging.MergeQuery) error {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		res, done := c.Merge("talkable/talkable", q)
		if done {
			t.Fatalf("git's check is final (%+v), want a try that could not run", res)
		}
		if res.Err != nil {
			return res.Err
		}
	}
	t.Fatal("git's check has no try ended after 30 seconds")
	return nil
}

// awaitUnlocked waits, at most 30 seconds, until the mirror dir's flock is
// free: a clone holds it until it has ended and said so.
func awaitUnlocked(t *testing.T, dir string) {
	t.Helper()
	f, err := os.OpenFile(dir+".lock", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			return
		}
	}
	t.Fatal("the mirror's flock is still held after 30 seconds")
}

// beyondMerge is what head changes beyond git's merge of reviewed and
// base, made in the origin (a full clone): the head against merge-tree's
// tree, conflict markers and all, a patch per file.
func (w *gitWorld) beyondMerge(reviewed, base, head string) []github.FileDelta {
	w.t.Helper()
	out, _ := w.out(w.origin, "merge-tree", "--write-tree", "--name-only", reviewed, base)
	tree, _, _ := strings.Cut(out, "\n")
	return w.ghFiles(tree, head)
}

// ghFiles is GitHub's comparison a...b of the origin: what b changes since
// its merge base with a, a patch per file without its header lines.
func (w *gitWorld) ghFiles(a, b string) []github.FileDelta {
	w.t.Helper()
	mb := a
	if w.git("cat-file", "-t", a) == "commit" {
		mb = w.git("merge-base", a, b)
	}
	var out []github.FileDelta
	for line := range strings.Lines(w.git("diff", "--no-renames", "--name-status", mb, b)) {
		st, path, _ := strings.Cut(strings.TrimSpace(line), "\t")
		patch, err := w.out(w.origin, "diff", "--no-renames", mb, b, "--", path)
		if err != nil {
			w.t.Fatal(err)
		}
		if i := strings.Index(patch, "\n@@ "); i >= 0 {
			patch = patch[i+1:]
		} else {
			patch = ""
		}
		out = append(out, github.FileDelta{Path: path, Status: map[string]string{"A": "added", "D": "removed", "M": "modified"}[st], Patch: patch})
	}
	return out
}

// push answers the fake GitHub's comparisons of the push from the reviewed
// commit from to head to, a merge of master (merge) or a rebase
// ("diverged"), as GitHub would from the origin: from...to, and master...from
// and master...to, the PR's own diff before and after it (master at its
// tip), the latter naming its merge base.
func (w *gitWorld) push(h *harness, from, to string, merge bool) {
	w.t.Helper()
	key, status := from+"..."+to, "ahead"
	if !merge {
		status = "diverged"
	}
	commits, err := strconv.Atoi(w.git("rev-list", "--count", from+".."+to))
	if err != nil {
		w.t.Fatal(err)
	}
	before, after := w.ghFiles("master", from), w.ghFiles("master", to)
	files := w.ghFiles(from, to)
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	if h.gh.files == nil {
		h.gh.files = map[string][]github.FileDelta{}
	}
	h.gh.files[key], h.gh.files["master..."+from], h.gh.files["master..."+to] = files, before, after
	h.gh.compare[key] = github.CompareStats{Commits: commits}
	h.gh.merges = map[string]bool{key: merge}
	h.gh.statuses = map[string]string{key: status}
	h.gh.mergeBases = map[string]string{"master..." + to: w.git("merge-base", "master", to)}
}

// settleGit reviews PR #2 at from with merges as the daemon's check of
// base merges (nil: none), and pushes to: a merge of master, or a rebase.
// git's check of the push runs in the background: once its outcome is in
// (awaitMerge), one more poll reads it (settleGitAnswer).
func settleGit(t *testing.T, w *gitWorld, merges *staging.Client, from, to string, merge bool, mods ...func(*harness)) (*harness, store.PR) {
	t.Helper()
	h := newHarness(t, append([]func(*harness){func(h *harness) {
		if merges != nil {
			h.d.Merges = merges
		}
	}}, mods...)...)
	h.reviewedPR(2, from)
	w.push(h, from, to, merge)
	pollPR(h, time.Minute, 2, to)
	if merges != nil {
		awaitMerge(t, merges, staging.MergeQuery{Reviewed: from, Base: w.git("merge-base", "master", to), Head: to})
		pollPR(h, time.Minute, 2, to)
	}
	pr := h.pr(2)
	return h, pr
}

// awaitMerge waits, at most 30 seconds, until the check of q has a final
// outcome.
func awaitMerge(t *testing.T, c *staging.Client, q staging.MergeQuery) staging.MergeResult {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if res, done := c.Merge("talkable/talkable", q); done {
			return res
		}
	}
	t.Fatal("git's check of the push has no outcome after 30 seconds")
	return staging.MergeResult{}
}

// baseMergeEvents are PR #2's pr.base_merge events.
func baseMergeEvents(t *testing.T, h *harness) []store.Event {
	t.Helper()
	return kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "pr.base_merge")
}

// wantSettled fails unless pr's review stands for head with classes, said
// by one pr.trivial_delta event.
func wantSettled(t *testing.T, h *harness, pr store.PR, head string, classes ...string) {
	t.Helper()
	if pr.State != store.PRReviewed || deref(pr.ReviewedSHA) != head {
		t.Fatalf("state %s reviewed_sha %q, want the review standing for %s", pr.State, deref(pr.ReviewedSHA), head)
	}
	evs := trivialEvents(t, h)
	var data struct{ Classes []string }
	if len(evs) != 1 || json.Unmarshal(evs[0].Data, &data) != nil || !slices.Equal(data.Classes, classes) {
		t.Fatalf("pr.trivial_delta events %+v, want one of %q", evs, classes)
	}
}

// wantDelta fails unless pr waits for its re-review of from with a delta
// of at least one code line, and returns the delta's record.
func wantDelta(t *testing.T, h *harness, pr store.PR, from, to string) DeltaRecord {
	t.Helper()
	if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != from || len(trivialEvents(t, h)) != 0 {
		t.Fatalf("state %s reviewed_sha %q trivial events %d, want a re-review", pr.State, deref(pr.ReviewedSHA), len(trivialEvents(t, h)))
	}
	rec, ok := h.e.deltaRecord(h.ctx, pr.ID)
	if !ok || rec.From != from || rec.To != to || rec.Lines < 1 {
		t.Fatalf("delta record %+v, want lines since %s", rec, from)
	}
	return rec
}

// wantRule fails unless PR #2's last pr.base_merge event names rule
// ("git", "own_diff" or "pending") and holds words, and is its only event
// by that rule.
func wantRule(t *testing.T, h *harness, rule, words string) {
	t.Helper()
	evs := baseMergeEvents(t, h)
	var data struct{ Rule string }
	if len(evs) == 0 || json.Unmarshal(evs[len(evs)-1].Data, &data) != nil || data.Rule != rule || !strings.Contains(evs[len(evs)-1].Message, words) {
		t.Fatalf("pr.base_merge events %+v, want the last by %s saying %q", evs, rule, words)
	}
	n := 0
	for _, ev := range evs {
		if json.Unmarshal(ev.Data, &data) == nil && data.Rule == rule {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("pr.base_merge events %+v, want one by %s", evs, rule)
	}
}

// slidJS is a clean merge whose GitHub patches move a run of the PR's
// lines (the live case's kind, talkable#12058: git placed a blank line of
// the PR's block at its other end once master changed the lines next to
// it): master adds a line above the PR's block, separated from it by one
// unchanged line, and git's diff of the merged head puts the PR's blank
// line last instead of first.
var slidJS = struct{ base, pr, master string }{
	base:   "  })\n  })\n})\n  it('reads the rate', () => {\n",
	pr:     "  })\n\n})\n  })\n  })\n})\n  it('reads the rate', () => {\n",
	master: "})\n  })\n  })\n})\n  it('reads the rate', () => {\n",
}

// (a) A merge of master that git makes cleanly and that is the head's
// tree settles as base, though the PR's own diff before and after it
// differ in order: on the rule before it, a small delta of 0 lines that
// waited and then got a full round.
func TestACleanMergeWhoseOwnDiffSlidSettlesAsBase(t *testing.T) {
	w := newGitWorld(t)
	_, h1, _ := w.pr("app/javascript/rate.test.js", slidJS.base, slidJS.pr, slidJS.master)
	if !w.mergeMaster() {
		t.Fatal("the merge conflicts")
	}
	h2 := w.git("rev-parse", "HEAD")
	own, ok := compareOwnDiffs(w.ghFiles("master", h1), w.ghFiles("master", h2))
	if !ok || len(own.changed) != 1 || own.size.Lines != 0 {
		t.Fatalf("own diff comparison %+v, want the file changed with 0 lines (the slide)", own)
	}
	h, pr := settleGit(t, w, nil, h1, h2, true)
	if rec := wantPending(t, h, pr, h1); rec.Lines != 0 {
		t.Fatalf("without git: delta record %+v, want the small delta of 0 lines", rec)
	}
	wantRule(t, h, "own_diff", "no mirror checks base merges in this run")

	h, pr = settleGit(t, w, w.client(nil), h1, h2, true)
	wantSettled(t, h, pr, h2, DeltaBase)
	wantRule(t, h, "git", "adds nothing: git's merge of the reviewed "+h1[:7]+" and master's")
	if evs := trivialEvents(t, h); !strings.Contains(evs[0].Message, "only merges master") {
		t.Fatalf("pr.trivial_delta %q", evs[0].Message)
	}
	if s := h.pr(2).SinceReview; s == nil || s.Head != h2 || s.Files != 0 || s.Additions != 0 || s.Deletions != 0 || !s.BaseMerged {
		t.Fatalf("since review %+v, want no file beyond git's merge", s)
	}

	// A watch that does not skip base merges re-reviews it all the same.
	h, pr = settleGit(t, w, w.client(nil), h1, h2, true, func(h *harness) {
		h.cfg.Daemon.SkipTrivialDeltas = []string{DeltaComments, DeltaWhitespace, DeltaDocs, DeltaEmpty}
	})
	wantPending(t, h, pr, h1)
	wantRule(t, h, "git", "adds nothing")
}

// wantPending fails unless pr waits for its re-review of from, and returns
// its delta's record.
func wantPending(t *testing.T, h *harness, pr store.PR, from string) DeltaRecord {
	t.Helper()
	if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != from || len(trivialEvents(t, h)) != 0 {
		t.Fatalf("state %s reviewed_sha %q, want a re-review", pr.State, deref(pr.ReviewedSHA))
	}
	rec, ok := h.e.deltaRecord(h.ctx, pr.ID)
	if !ok {
		t.Fatal("no delta record")
	}
	return rec
}

// (b) The slide reviews' counterexamples, each a merge of master followed
// by a commit that moves the PR's own lines: the PR's own diff before and
// after compares equal for each (blind to where its lines sit), and git's
// merge, which keeps them where the review saw them, tells the head apart:
// a delta, never base.
func TestAMergeThatMovesThePRsLinesIsADelta(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name                  string
		base, reviewed, moved string
	}{
		{"a reorder along an equal line", "x()\nend\n", "x()\nlog()\nx()\nend\n", "x()\nx()\nlog()\nend\n"},
		{"a run moved beside other lines", "def run\n  setup\n  x()\n  check\n  more\n  done\nend\n",
			"def run\n  setup\n  x()\n  y()\n  x()\n  check\n  more\n  done\nend\n",
			"def run\n  setup\n  x()\n  x()\n  check\n  y()\n  more\n  done\nend\n"},
		{"a block moved to the same neighbours elsewhere", "def one\n  setup\n  x()\n    deeper\nend\n\ndef two\n  setup\n  x()\n  check\nend\n",
			"def one\n  setup\n  x()\n  y()\n  x()\n    deeper\nend\n\ndef two\n  setup\n  x()\n  check\nend\n",
			"def one\n  setup\n  x()\n    deeper\nend\n\ndef two\n  setup\n  x()\n  y()\n  x()\n  check\nend\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			w.commit("b1", map[string]string{"app/models/run.rb": tc.base, "lib/master.rb": "a = 1\n"})
			w.git("checkout", "-qb", "pr")
			h1 := w.commit("h1", map[string]string{"app/models/run.rb": tc.reviewed})
			w.git("checkout", "-q", "master")
			w.commit("b2", map[string]string{"lib/master.rb": "a = 2\n"})
			w.git("checkout", "-q", "pr")
			if !w.mergeMaster() {
				t.Fatal("the merge conflicts")
			}
			h2 := w.commit("move", map[string]string{"app/models/run.rb": tc.moved})
			h, pr := settleGit(t, w, w.client(nil), h1, h2, true)
			wantDelta(t, h, pr, h1, h2)
			wantRule(t, h, "git", "changes 1 file beyond git's merge")
		})
	}
}

// (c) A merge whose head also changes one comment line of the PR's code
// is trivial with base and comments when the watch skips both, and a delta
// when it does not skip comments.
func TestAMergeThatAlsoChangesACommentIsTrivialOnlyWithComments(t *testing.T) {
	storetest.Parallel(t)
	const reviewed = "class Rate\n  # The default rate.\n  def value\n    0.1\n  end\nend\n"
	for _, tc := range []struct {
		name    string
		allowed []string
		trivial bool
	}{
		{"comments skipped", nil, true},
		{"comments not skipped", []string{DeltaBase, DeltaWhitespace, DeltaDocs, DeltaEmpty}, false},
		{"base not skipped", []string{DeltaComments, DeltaWhitespace, DeltaDocs, DeltaEmpty}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", reviewed, "require 'json'\nclass Rate\nend\n")
			if !w.mergeMaster() {
				t.Fatal("the merge conflicts")
			}
			merged := w.git("show", "HEAD:app/models/rate.rb")
			h2 := w.commit("comment", map[string]string{"app/models/rate.rb": strings.Replace(merged, "# The default rate.", "# The rate when none is set.", 1) + "\n"})
			h, pr := settleGit(t, w, w.client(nil), h1, h2, true, func(h *harness) {
				if tc.allowed != nil {
					h.cfg.Daemon.SkipTrivialDeltas = tc.allowed
				}
			})
			if tc.trivial {
				wantSettled(t, h, pr, h2, DeltaBase, DeltaComments)
				if evs := trivialEvents(t, h); !strings.Contains(evs[0].Message, "merges master and changes comments only beyond that (3 commits, 1 file)") {
					t.Fatalf("pr.trivial_delta %q", evs[0].Message)
				}
				wantRule(t, h, "git", "changes 1 file beyond git's merge of the reviewed "+h1[:7]+" and master's")
				return
			}
			if rec := wantPending(t, h, pr, h1); rec.Lines != 0 || !rec.Complete {
				t.Fatalf("delta record %+v, want the comment's 0 code lines", rec)
			}
		})
	}
}

// (d) A merge with one changed code line beyond git's merge is a delta of
// that line's size, as a plain push of it would be measured.
func TestAMergeThatAlsoChangesACodeLineIsADeltaOfItsSize(t *testing.T) {
	w := newGitWorld(t)
	_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
	if !w.mergeMaster() {
		t.Fatal("the merge conflicts")
	}
	merged := w.git("show", "HEAD:app/models/rate.rb")
	h2 := w.commit("change", map[string]string{"app/models/rate.rb": strings.Replace(merged, "0.1", "0.2", 1) + "\n"})
	beyond := w.ghFiles(w.git("rev-parse", "HEAD~1"), h2) // what a plain push of the change lists
	h, pr := settleGit(t, w, w.client(nil), h1, h2, true)
	rec := wantDelta(t, h, pr, h1, h2)
	if want := MeasureDelta(beyond); rec.Lines != want.Lines || rec.Lines != 2 || !rec.Complete {
		t.Fatalf("delta record %+v, want %+v", rec, want)
	}
	wantRule(t, h, "git", "changes 1 file beyond git's merge of the reviewed "+h1[:7]+" and master's")
}

// liveWidget is the live case's file as its own diffs showed it: the PR
// inserts a test, blank line first, after "  })", and master adds a test
// at the same place. git's merge conflicts there, so the author's merge,
// both tests kept, is a resolution; it keeps the PR's own lines (its blank
// line now at the other end of its block). reworded is that merge with the
// PR's comment reworded in it.
var liveWidget = struct{ base, pr, master, resolved, reworded string }{
	base: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n})\n",
	pr: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n\n  // A wrong rate falls back to the default.\n" +
		"  it('falls back on a wrong rate', () => {\n    expect(rate('x')).toBe(0.1)\n  })\n})\n",
	master: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n\n" +
		"  it('rounds the rate', () => {\n    expect(rate(0.123)).toBe(0.12)\n  })\n})\n",
	resolved: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n\n  // A wrong rate falls back to the default.\n" +
		"  it('falls back on a wrong rate', () => {\n    expect(rate('x')).toBe(0.1)\n  })\n\n" +
		"  it('rounds the rate', () => {\n    expect(rate(0.123)).toBe(0.12)\n  })\n})\n",
	reworded: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n\n  // A wrong rate reads as the default.\n" +
		"  it('falls back on a wrong rate', () => {\n    expect(rate('x')).toBe(0.1)\n  })\n\n" +
		"  it('rounds the rate', () => {\n    expect(rate(0.123)).toBe(0.12)\n  })\n})\n",
}

// docConflict is liveWidget's conflict in a documentation file: the PR's
// paragraph and master's inserted at the same place, both kept (resolved),
// or the PR's reworded in the merge (reworded).
var docConflict = struct{ base, pr, master, resolved, reworded string }{
	base:     "# Rates\n",
	pr:       "# Rates\n\nThe default is 0.1.\n",
	master:   "# Rates\n\nRates round to cents.\n",
	resolved: "# Rates\n\nThe default is 0.1.\n\nRates round to cents.\n",
	reworded: "# Rates\n\nThe default rate is 0.1.\n\nRates round to cents.\n",
}

// liveComment is the live case of 2026-12-03: the PR rewrites the
// three-line comment above a method (and a string further down), master
// rewrites the method right under the comment, so git's merge of the two
// conflicts there, and the author's merge keeps the PR's comment and
// master's code (resolved): the PR's own patch before the merge and after
// it has the same lines, only their context differs. The others are
// resolutions that change it: a line the reviewed patch did not have
// (added), a line the PR added left out (dropped), and master's guard line,
// which the PR never touched, taken out again (reverted: the own patch
// gains a removed line and no added one).
var liveComment = func() (c struct{ base, pr, master, resolved, added, dropped, reverted string }) {
	const (
		head    = "class Rate\n"
		old     = "  # The rate of a referral,\n  # read from the campaign,\n  # zero without one.\n"
		comment = "  # The rate a referral earns: the campaign's,\n  # or zero when the campaign sets none.\n  # Never nil.\n"
		value   = "  def value\n    campaign.rate || 0\n  end\n"
		guard   = "    return 0.0 unless campaign\n"
		rate    = "  def rate\n" + guard + "    campaign.rate.to_f\n  end\n"
		label   = "\n  def label\n    \"rate\"\n  end\nend\n"
		labelPR = "\n  def label\n    \"referral rate\"\n  end\nend\n"
	)
	c.base, c.pr, c.master = head+old+value+label, head+comment+value+labelPR, head+old+rate+label
	c.resolved = head + comment + rate + labelPR
	c.added = head + comment + rate + "  alias value rate\n" + labelPR
	c.dropped = head + strings.Replace(comment, "  # Never nil.\n", "", 1) + rate + labelPR
	c.reverted = head + comment + strings.Replace(rate, guard, "", 1) + labelPR
	return c
}()

// conflictPush builds a merge of master into the PR that conflicts in
// path: b0 with lib/master.rb, the file at base on b1, the PR's h1 (pr:
// the reviewed commit) and master's b2 (master) on it, master's b3 with a
// code line of lib/master.rb beside (so the push is not trivial by its own
// files; beside, when given, are more files b3 writes), and the PR's merge
// of master, resolved as resolved: the head. It returns h1, b3 and the
// head.
func conflictPush(t *testing.T, w *gitWorld, path, base, pr, master, resolved string, beside ...map[string]string) (h1, b3, head string) {
	t.Helper()
	w.commit("b0", map[string]string{"lib/master.rb": "a = 1\n"})
	_, h1, _ = w.pr(path, base, pr, master)
	w.git("checkout", "-q", "master")
	files := map[string]string{"lib/master.rb": "a = 2\n"}
	for _, m := range beside {
		maps.Copy(files, m)
	}
	b3 = w.commit("b3", files)
	w.git("checkout", "-q", "pr")
	if w.mergeMaster() {
		t.Fatal("the merge is clean")
	}
	return h1, b3, w.commit("merge master", map[string]string{path: resolved})
}

// (e) A conflict whose resolution changes the PR's own lines is code no
// review saw: a delta, never base and never trivial, at least one line per
// conflicted path, also where the resolution is in a documentation file
// (whose lines count nothing).
func TestAConflictResolvedByKeepingBothSidesIsADelta(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name, path                 string
		base, pr, master, resolved string
		doc                        bool
	}{
		{"the live case's test file", "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.reworded, false},
		{"a documentation file", "docs/rates.md", docConflict.base, docConflict.pr, docConflict.master, docConflict.reworded, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			h1, b2, h2 := conflictPush(t, w, tc.path, tc.base, tc.pr, tc.master, tc.resolved)
			lines := MeasureDelta(w.beyondMerge(h1, b2, h2)).Lines
			if tc.doc != (lines == 0) {
				t.Fatalf("the resolution counts %d code lines of its own", lines)
			}
			h, pr := settleGit(t, w, w.client(nil), h1, h2, true)
			if rec := wantDelta(t, h, pr, h1, h2); rec.Lines != max(lines, 1) {
				t.Fatalf("delta record %+v, want %d lines", rec, max(lines, 1))
			}
			wantRule(t, h, "git", "conflicts in "+tc.path+": the resolution is code no review has seen")
		})
	}
}

// A conflict of a base merge keeps its review when the author's resolution
// keeps the PR's own change line for line (the operator's ruling of
// 2026-12-03): the PR's own patch before the push and after it has the same
// added and removed lines in every file, wherever they sit and whatever
// context master put around them. The review stands for the head as after
// a clean merge (base, the card's base-merge note), the App's approval of
// the reviewed commit stands on it at once (never dismissed, compared or
// kept for a check), and no round runs: the live shape (the PR's comment
// kept, master's code under it), the widget test file whose merge kept
// both tests (the PR's blank line now at the other end of its block), a
// documentation file, and the live shape in a file where the PR also adds
// a line git merged cleanly, left where it was (the resolution inside git's
// conflict region alone). Before, each was a resolution no review had
// seen, a delta whose check ran after the quiet period.
func TestAResolutionThatKeepsThePRsOwnPatchKeepsTheReview(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct{ name, path, base, pr, master, resolved string }{
		{"the live shape", "app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master, liveComment.resolved},
		{"both tests kept", "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.resolved},
		{"a documentation file", "docs/rates.md", docConflict.base, docConflict.pr, docConflict.master, docConflict.resolved},
		{"a PR line away from the conflict, left in place", "app/models/rate.rb", regionShape.base, regionShape.pr, regionShape.master, regionShape.right},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			h1, b3, h2 := conflictPush(t, w, tc.path, tc.base, tc.pr, tc.master, tc.resolved)
			if len(w.beyondMerge(h1, b3, h2)) == 0 {
				t.Fatal("the head is git's merge: no resolution beyond it")
			}
			h, app := newApprovalHarness(t, func(h *harness) { h.d.Merges = syncMerges{w.client(nil)} })
			approvedPR(h, 2, h1)
			w.push(h, h1, h2, true)
			pollPR(h, time.Minute, 2, h2)
			pr := h.pr(2)
			wantSettled(t, h, pr, h2, DeltaBase)
			if evs := trivialEvents(t, h); !strings.Contains(evs[0].Message, "only merges master") {
				t.Fatalf("pr.trivial_delta %q", evs[0].Message)
			}
			wantRule(t, h, "own_patch", "the push to "+h2[:7]+" merges master; git's merge of the reviewed "+h1[:7]+" and master's "+b3[:7]+
				" conflicts in "+tc.path+", and the resolution keeps the PR's own change line for line: the review stands")
			if v, _ := h.e.getKV(h.ctx, KVPRTrivial(pr.ID)); !strings.HasPrefix(mustTrivial(t, v).Note(), "base-merge push skipped") {
				t.Fatalf("the card's note %q", v)
			}
			if deref(pr.LastReviewEvent) != "APPROVED" || deref(pr.LastReviewID) != approvalID {
				t.Fatalf("review %v %q, want the approval carried to the head", pr.LastReviewID, deref(pr.LastReviewEvent))
			}
			pollPR(h, 45*time.Minute, 2, h2) // past the quiet period and the re-review interval
			if n := len(h.rd.all()); n != 1 {
				t.Fatalf("%d rounds, want the review alone", n)
			}
			h.wantState(2, store.PRReviewed)
			if got := dismissCalls(h); len(got) != 0 || len(app.comparesMade()) != 0 {
				t.Fatalf("dismissals %q, App compares %q", got, app.comparesMade())
			}
			if kept := approvalEvents(t, h, 2, "review.approval_kept_for_check"); len(kept) != 0 {
				t.Fatalf("review.approval_kept_for_check events %+v, want the approval standing, not kept for a check", kept)
			}
		})
	}

	// A watch that does not skip base merges re-reviews it all the same, as
	// it does a clean one.
	t.Run("a watch without base", func(t *testing.T) {
		w := newGitWorld(t)
		h1, _, h2 := conflictPush(t, w, "app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master, liveComment.resolved)
		h, pr := settleGit(t, w, w.client(nil), h1, h2, true, func(h *harness) {
			h.cfg.Daemon.SkipTrivialDeltas = []string{DeltaComments, DeltaWhitespace, DeltaDocs, DeltaEmpty}
		})
		wantPending(t, h, pr, h1)
		wantRule(t, h, "own_patch", "keeps the PR's own change line for line: the watch re-reviews base merges all the same")
	})

	// Such a push is the class base alone: it leaves the PR's own changes
	// as they were, so the review stands for it whatever it leaves to fix,
	// as for a clean base merge (delta_open.go's rule is for a push that
	// changes the PR's own files).
	t.Run("after a review with a P2 to fix", func(t *testing.T) {
		w := newGitWorld(t)
		h1, _, h2 := conflictPush(t, w, "app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master, liveComment.resolved)
		h := newHarness(t, func(h *harness) { h.d.Merges = syncMerges{w.client(nil)} })
		recordReviewResult(h, h.reviewedPR(2, h1), reviewFixP2)
		w.push(h, h1, h2, true)
		pollPR(h, time.Minute, 2, h2)
		wantSettled(t, h, h.pr(2), h2, DeltaBase)
		wantRule(t, h, "own_patch", "keeps the PR's own change line for line: the review stands")
		if evs := rereviewEvents(t, h); len(evs) != 0 {
			t.Fatalf("pr.trivial_delta_rereview events %+v, want none", evs)
		}
	})
}

// mustTrivial reads a KVPRTrivial value.
func mustTrivial(t *testing.T, v string) TrivialSkip {
	t.Helper()
	s, ok := ParseTrivialSkip(v)
	if !ok {
		t.Fatalf("no trivial skip in %q", v)
	}
	return s
}

// A conflict whose resolution changes the PR's own patch keeps the rule
// before the ruling: a delta of the head against git's merge, whose check
// runs after the quiet period: a line the reviewed patch did not have, a
// line the PR added left out, and a code line of master's the PR never
// touched taken out again (the own patch gains a removed line and no added
// one). So does the live shape when the PR's own patch cannot be compared
// in full: a read of it that fails (GitHub's master...reviewed: without
// that read git has no base commit either, and the push is measured since
// the review) and a patch GitHub does not send.
func TestAResolutionThatChangesThePRsOwnPatchGetsADeltaCheck(t *testing.T) {
	storetest.Parallel(t)
	const path = "app/models/rate.rb"
	conflicts := "conflicts in " + path + ": the resolution is code no review has seen"
	for _, tc := range []struct {
		name, resolved string
		// github changes the fake GitHub's own diffs before the poll
		// (h1 the reviewed commit, h2 the head; its lock held).
		github      func(h *harness, h1, h2 string)
		rule, words string
	}{
		{"a line the reviewed patch did not have", liveComment.added, nil, "git", conflicts},
		{"a line the PR added dropped", liveComment.dropped, nil, "git", conflicts},
		{"a code line of master's reverted", liveComment.reverted, nil, "git", conflicts},
		{"a read of the own diff that fails", liveComment.resolved, func(h *harness, h1, _ string) { delete(h.gh.files, "master..."+h1) },
			"own_diff", "GitHub did not say which base commit the head is built on"},
		{"a patch GitHub does not send", liveComment.resolved, func(h *harness, _, h2 string) {
			fs := slices.Clone(h.gh.files["master..."+h2])
			for i := range fs {
				fs[i].Truncated = fs[i].Path == path
			}
			h.gh.files["master..."+h2] = fs
		}, "git", conflicts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			h1, _, h2 := conflictPush(t, w, path, liveComment.base, liveComment.pr, liveComment.master, tc.resolved)
			h := newHarness(t, func(h *harness) { h.d.Merges = syncMerges{w.client(nil)} })
			h.reviewedPR(2, h1)
			w.push(h, h1, h2, true)
			if tc.github != nil {
				h.gh.mu.Lock()
				tc.github(h, h1, h2)
				h.gh.mu.Unlock()
			}
			pollPR(h, time.Minute, 2, h2)
			wantDelta(t, h, h.pr(2), h1, h2)
			wantRule(t, h, tc.rule, tc.words)
			pollPR(h, 45*time.Minute, 2, h2) // past the quiet period and the re-review interval: the delta check runs
			if ins := h.rd.all(); len(ins) != 2 || ins[1].DeltaCheck == nil {
				t.Fatalf("%d rounds, the last's delta check %+v, want a delta check", len(ins), ins[len(ins)-1].DeltaCheck)
			}
		})
	}
}

// listMove is a second file of the PR beside the live shape's conflict:
// the PR adds a log line to one method (pr), and the author's push puts
// that line in the other method (moved). The PR's own patch keeps its
// lines; only git's clean merge of the file, which keeps the line where
// the review saw it, tells the move.
var listMove = struct{ base, pr, moved string }{
	base:  "class List\n  def a\n    1\n  end\n\n  def b\n    2\n  end\nend\n",
	pr:    "class List\n  def a\n    log\n    1\n  end\n\n  def b\n    2\n  end\nend\n",
	moved: "class List\n  def a\n    1\n  end\n\n  def b\n    log\n    2\n  end\nend\n",
}

// movedBeside builds the live shape's conflict in app/models/rate.rb with
// listMove beside it: the PR's h1 changes both files, master rewrites
// rate.rb's method (and a line of lib/master.rb), and the author's merge
// resolves rate.rb keeping the PR's own change and moves the PR's line in
// list.rb, in the merge itself or (later) in a commit after it. It returns
// h1 and the head.
func movedBeside(t *testing.T, w *gitWorld, later bool) (h1, head string) {
	t.Helper()
	const rate, list = "app/models/rate.rb", "app/models/list.rb"
	w.commit("b1", map[string]string{rate: liveComment.base, list: listMove.base, "lib/master.rb": "a = 1\n"})
	w.git("checkout", "-qb", "pr")
	h1 = w.commit("h1", map[string]string{rate: liveComment.pr, list: listMove.pr})
	w.git("checkout", "-q", "master")
	w.commit("b2", map[string]string{rate: liveComment.master, "lib/master.rb": "a = 2\n"})
	w.git("checkout", "-q", "pr")
	if w.mergeMaster() {
		t.Fatal("the merge is clean")
	}
	if later {
		w.commit("merge master", map[string]string{rate: liveComment.resolved})
		return h1, w.commit("move", map[string]string{list: listMove.moved})
	}
	return h1, w.commit("merge master", map[string]string{rate: liveComment.resolved, list: listMove.moved})
}

// A resolution that keeps the PR's own patch keeps the review only when
// the head differs from git's merge in the conflicted paths alone (the
// operator's ruling of 2026-12-03 on the first build's concern): the live
// shape's conflict with a second file whose PR line the push moved to the
// other method, in the merge itself or in a commit after it (the PR's own
// patch the same, so only git's merge tells), and the keep-both conflict
// whose head git cannot read against its merge (no file of the change
// known), are each a delta of the head against git's merge, never base.
func TestASameOwnPatchWithAChangeBeyondTheConflictsIsADelta(t *testing.T) {
	storetest.Parallel(t)
	moved := "conflicts in app/models/rate.rb: the resolution is code no review has seen"
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, w *gitWorld) (h1, h2 string)
		words string
		check bool // its delta check runs after the quiet period
	}{
		{"a PR line moved in the merge", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			return movedBeside(t, w, false)
		}, moved, true},
		{"a PR line moved after the merge", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			return movedBeside(t, w, true)
		}, moved, true},
		{"a head git cannot read against its merge", func(_ *testing.T, w *gitWorld) (string, string) {
			h1, _, h2 := keepBoth(w, false)
			w.gate.fail("-p")
			return h1, h2
		}, "conflicts in app/models/list.rb: the resolution is code no review has seen (its size unknown", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			h1, h2 := tc.build(t, w)
			if own, ok := compareOwnDiffs(w.ghFiles("master", h1), w.ghFiles("master", h2)); !ok || !own.samePatch {
				t.Fatalf("own diff comparison %+v, want the PR's own patch the same", own)
			}
			h := newHarness(t, func(h *harness) { h.d.Merges = syncMerges{w.client(nil)} })
			h.reviewedPR(2, h1)
			w.push(h, h1, h2, true)
			pollPR(h, time.Minute, 2, h2)
			wantDelta(t, h, h.pr(2), h1, h2)
			wantRule(t, h, "git", tc.words)
			if !tc.check {
				return
			}
			pollPR(h, 45*time.Minute, 2, h2) // past the quiet period and the re-review interval: the delta check runs
			if ins := h.rd.all(); len(ins) != 2 || ins[1].DeltaCheck == nil {
				t.Fatalf("%d rounds, the last's delta check %+v, want a delta check", len(ins), ins[len(ins)-1].DeltaCheck)
			}
		})
	}
}

// regionShape is the live shape's conflict in app/models/rate.rb (the PR's
// comment, master's rewrite of the code under it) in a file where the PR
// also changes lines that git merges cleanly, away from the conflict: its
// guard in label (pr; right keeps it there), its guard and a destroy_all in
// label (pr2; swapped runs destroy_all first), its early return taken out
// of a (prA; elsewhere puts it back in a and takes b's identical one out).
// moved puts pr's guard in other instead. Each wrong resolution keeps the
// PR's own patch line for line; only git's merge, which keeps the PR's
// lines where the review saw them, tells.
var regionShape = func() (s struct{ base, pr, master, right, moved, pr2, swapped, baseA, prA, masterA, elsewhere string }) {
	const (
		head    = "class Rate\n"
		old     = "  # The rate of a referral,\n  # read from the campaign,\n  # zero without one.\n"
		comment = "  # The rate a referral earns: the campaign's,\n  # or zero when the campaign sets none.\n  # Never nil.\n"
		value   = "  def value\n    campaign.rate || 0\n  end\n"
		rate    = "  def rate\n    return 0.0 unless campaign\n    campaign.rate.to_f\n  end\n"
		label   = "\n  def label\n    \"rate\"\n  end\n"
		other   = "\n  def other\n    :x\n  end\n\n  def third\n    :y\n  end\n\n  def fourth\n    :z\n  end\nend\n"
		methods = "\n  def a\n    return if done?\n    :a\n  end\n\n  def b\n    return if done?\n    :b\n  end\n\n  def c\n    :c\n  end\nend\n"
	)
	guarded := strings.Replace(label, "    \"rate\"", "    authorize!\n    \"rate\"", 1)
	s.base, s.master = head+old+value+label+other, head+old+rate+label+other
	s.pr, s.right = head+comment+value+guarded+other, head+comment+rate+guarded+other
	s.moved = head + comment + rate + label + strings.Replace(other, "    :x", "    authorize!\n    :x", 1)
	s.pr2 = head + comment + value + strings.Replace(label, "    \"rate\"", "    authorize!\n    destroy_all\n    \"rate\"", 1) + other
	s.swapped = head + comment + rate + strings.Replace(label, "    \"rate\"", "    destroy_all\n    authorize!\n    \"rate\"", 1) + other
	withoutA := strings.Replace(methods, "    return if done?\n    :a", "    :a", 1)
	s.baseA, s.masterA = head+old+value+methods, head+old+rate+methods
	s.prA = head + comment + value + withoutA
	s.elsewhere = head + comment + rate + strings.Replace(methods, "    return if done?\n    :b", "    :b", 1)
	return s
}()

// A resolution that keeps the PR's own patch keeps the review only when
// the head differs from git's merge inside git's conflict regions alone
// (fix round 1, P2-2): in the conflicted file itself, a PR line moved to
// another method, in the merge or in a commit after it, two PR lines
// swapped, an early return the PR took out put back and an identical one
// taken out elsewhere, the file made executable after the merge (no line
// moved, its mode changed), and the move in a rebase onto master instead
// of a merge, are each a delta of the head against git's merge, never
// base, whose delta check runs after the quiet period.
func TestASameOwnPatchWithAChangeOutsideTheConflictRegionsIsADelta(t *testing.T) {
	storetest.Parallel(t)
	const path = "app/models/rate.rb"
	s := regionShape
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, w *gitWorld) (h1, h2 string)
		merge bool
	}{
		{"a PR line moved in the merge", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			h1, _, h2 := conflictPush(t, w, path, s.base, s.pr, s.master, s.moved)
			return h1, h2
		}, true},
		{"a PR line moved in a commit after the merge", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			h1, _, _ := conflictPush(t, w, path, s.base, s.pr, s.master, s.right)
			return h1, w.commit("move the guard", map[string]string{path: s.moved})
		}, true},
		{"two PR lines swapped", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			h1, _, h2 := conflictPush(t, w, path, s.base, s.pr2, s.master, s.swapped)
			return h1, h2
		}, true},
		{"a removed line put back and an identical one removed elsewhere", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			h1, _, h2 := conflictPush(t, w, path, s.baseA, s.prA, s.masterA, s.elsewhere)
			return h1, h2
		}, true},
		{"the conflicted file made executable after the merge", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			h1, _, _ := conflictPush(t, w, path, s.base, s.pr, s.master, s.right)
			if err := os.Chmod(filepath.Join(w.origin, path), 0o755); err != nil {
				t.Fatal(err)
			}
			return h1, w.commit("make it a script", nil)
		}, true},
		{"a PR line moved in a rebase", func(_ *testing.T, w *gitWorld) (string, string) {
			w.commit("b0", map[string]string{"lib/master.rb": "a = 1\n"})
			_, h1, _ := w.pr(path, s.base, s.pr, s.master)
			w.git("checkout", "-q", "master")
			w.commit("b3", map[string]string{"lib/master.rb": "a = 2\n"})
			w.git("checkout", "-q", "-b", "rebased", "master")
			return h1, w.commit("h1 rebased", map[string]string{path: s.moved})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			h1, h2 := tc.build(t, w)
			if own, ok := compareOwnDiffs(w.ghFiles("master", h1), w.ghFiles("master", h2)); !ok || !own.samePatch {
				t.Fatalf("own diff comparison %+v, want the PR's own patch the same", own)
			}
			h := newHarness(t, func(h *harness) { h.d.Merges = syncMerges{w.client(nil)} })
			h.reviewedPR(2, h1)
			w.push(h, h1, h2, tc.merge)
			pollPR(h, time.Minute, 2, h2)
			wantDelta(t, h, h.pr(2), h1, h2)
			wantRule(t, h, "git", "conflicts in "+path+": the resolution is code no review has seen")
			pollPR(h, 45*time.Minute, 2, h2) // past the quiet period and the re-review interval: the delta check runs
			if ins := h.rd.all(); len(ins) != 2 || ins[1].DeltaCheck == nil {
				t.Fatalf("%d rounds, the last's delta check %+v, want a delta check", len(ins), ins[len(ins)-1].DeltaCheck)
			}
		})
	}
}

// A binary file both sides changed, resolved with the PR's version, reverts
// master's change to it while the PR's own diff lists the same blob before
// and after the push, with no line to compare: the rule cannot tell that
// the resolution kept the PR's change, and the push is a delta of the head
// against git's merge, as before the rule (fix round 1, P2-1).
func TestABinaryConflictResolvedWithThePRsBlobIsADelta(t *testing.T) {
	const path = "public/logo.png"
	base, pr, master := "\x89PNG\x00\x01base\x00", "\x89PNG\x00\x01pr\x00", "\x89PNG\x00\x01master\x00"
	w := newGitWorld(t)
	h1, b3, h2 := conflictPush(t, w, path, base, pr, master, pr)
	if beyond := w.beyondMerge(h1, b3, h2); len(beyond) != 0 {
		t.Fatalf("the head against git's merge %+v, want git's merge to have kept the PR's blob", beyond)
	}
	h, got := settleGit(t, w, w.client(nil), h1, h2, true)
	wantDelta(t, h, got, h1, h2)
	wantRule(t, h, "git", "conflicts in "+path+": the resolution is code no review has seen")
}

// inRegions reads a conflicted file's patch against git's merge: a
// resolution that replaces a region, keeps one side's lines as context,
// spans two hunks or ends without a newline stays inside; a line removed or
// added away from the regions, a closing marker with none open, a longer
// run of '<' that is not git's marker, and a patch with no line (a binary
// file) do not.
func TestInRegionsSaysWhetherAResolutionStaysInsideTheConflicts(t *testing.T) {
	region := "-<<<<<<< 1a2b3c4\n-  # ours\n-=======\n-  # theirs\n->>>>>>> 5d6e7f8\n"
	for _, tc := range []struct {
		name, patch string
		want        bool
	}{
		{"a region replaced", "@@ -1,7 +1,3 @@ class Rate\n class Rate\n" + region + "+  # ours\n+  # theirs\n   def value", true},
		{"one side kept as context", "@@ -1,6 +1,2 @@\n-<<<<<<< 1a2b3c4\n   # ours\n-=======\n-  # theirs\n->>>>>>> 5d6e7f8\n   def value", true},
		{"a region over two hunks", "@@ -1,5 +1,4 @@\n-<<<<<<< 1a2b3c4\n   a\n   b\n   c\n   d\n@@ -20,4 +19,2 @@\n   e\n-=======\n-  f\n->>>>>>> 5d6e7f8", true},
		{"markers without labels", "@@ -1,5 +1,1 @@\n-<<<<<<<\n-a\n-=======\n-b\n->>>>>>>\n+a", true},
		{"no newline at the end", "@@ -1,5 +1,2 @@\n" + region + "\\ No newline at end of file\n+  # ours\n+  # theirs\n\\ No newline at end of file", true},
		{"a line removed away from the regions", "@@ -1,7 +1,3 @@\n" + region + "+  # ours\n@@ -20,3 +16,2 @@\n   def label\n-    authorize!\n     \"rate\"", false},
		{"a line added away from the regions", "@@ -1,7 +1,3 @@\n" + region + "+  # ours\n@@ -20,2 +16,3 @@\n   def other\n+    authorize!\n     :x", false},
		{"a line removed ahead of a region in its run", "@@ -1,8 +1,1 @@\n-  done\n" + region + "+  # ours", false},
		{"a closing marker with none open", "@@ -3,2 +3,1 @@\n   a\n->>>>>>> 5d6e7f8", false},
		{"not git's marker", "@@ -1,3 +1,1 @@\n-<<<<<<<<\n-a\n->>>>>>>>", false},
		{"no line", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := inRegions(tc.patch); got != tc.want {
				t.Fatalf("inRegions = %v, want %v for\n%s", got, tc.want, tc.patch)
			}
		})
	}
}

// agentsConflict is a conflict in an instruction file: the PR's rule and
// master's inserted at the same place, both kept (the PR's own patch the
// same).
var agentsConflict = struct{ base, pr, master, resolved string }{
	base:     "# Agents\n",
	pr:       "# Agents\n\nRun the specs.\n",
	master:   "# Agents\n\nKeep it short.\n",
	resolved: "# Agents\n\nRun the specs.\n\nKeep it short.\n",
}

// A resolution that keeps the PR's own patch is re-reviewed for what
// steers the review agents, checked as for a clean merge's change beyond
// git's merge (the operator's ruling of 2026-12-03 on the first build's
// concern): a conflict in AGENTS.md, one in a .claude/ file, one in an
// AGENTS.md that GitHub's listing of the push left out (the resolution's
// own files tell), the live shape's conflict with an AGENTS.md the merge
// brings beside it (the push's range tells, as gitSteering reads it), and a
// conflict in a skill that a link of the head leads to (the head's links,
// read in the mirror). Each waits for its re-review, never base, measured
// at git's size of the resolution, and the event names what steers the
// agents.
func TestASameOwnPatchThatTouchesTheAgentsInstructionsIsReReviewed(t *testing.T) {
	storetest.Parallel(t)
	const skill = ".agents/skills/x/SKILL.md"
	for _, tc := range []struct {
		name, path, label          string
		base, pr, master, resolved string
		beside                     map[string]string // more files master's commit beside writes
		unlisted                   bool              // GitHub's listing of the push leaves path out
		link                       bool              // master's first commit adds .claude/skills -> ../.agents/skills
	}{
		{"a conflict in AGENTS.md", "AGENTS.md", "AGENTS.md",
			agentsConflict.base, agentsConflict.pr, agentsConflict.master, agentsConflict.resolved, nil, false, false},
		{"a conflict in a .claude file", ".claude/commands/review.md", ".claude/commands/review.md",
			agentsConflict.base, agentsConflict.pr, agentsConflict.master, agentsConflict.resolved, nil, false, false},
		{"a conflict in an AGENTS.md GitHub's listing left out", "AGENTS.md", "AGENTS.md",
			agentsConflict.base, agentsConflict.pr, agentsConflict.master, agentsConflict.resolved, nil, true, false},
		{"an AGENTS.md the merge brings beside the live shape", "app/models/rate.rb", "AGENTS.md",
			liveComment.base, liveComment.pr, liveComment.master, liveComment.resolved, map[string]string{"AGENTS.md": "# Agents\n\nRun every spec.\n"}, false, false},
		// The link is in the reviewed commit's tree too, which the clone
		// (fakeGit) does not show: only the head's, read in the mirror for
		// a merge with conflicts too, tells (fix round 1, P3-1).
		{"a conflict in a skill a link of the head leads to", skill, ".claude/skills",
			agentsConflict.base, agentsConflict.pr, agentsConflict.master, agentsConflict.resolved, nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			var beside []map[string]string
			if tc.beside != nil {
				beside = append(beside, tc.beside)
			}
			if tc.link {
				if err := os.MkdirAll(filepath.Join(w.origin, ".claude"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("../.agents/skills", filepath.Join(w.origin, ".claude", "skills")); err != nil {
					t.Fatal(err)
				}
			}
			h1, b3, h2 := conflictPush(t, w, tc.path, tc.base, tc.pr, tc.master, tc.resolved, beside...)
			h := newHarness(t, func(h *harness) { h.d.Merges = syncMerges{w.client(nil)} })
			h.reviewedPR(2, h1)
			w.push(h, h1, h2, true)
			if tc.unlisted {
				h.gh.mu.Lock()
				h.gh.files[h1+"..."+h2] = slices.DeleteFunc(slices.Clone(h.gh.files[h1+"..."+h2]), func(f github.FileDelta) bool { return f.Path == tc.path })
				h.gh.mu.Unlock()
			}
			pollPR(h, time.Minute, 2, h2)
			// Measured at git's size of the resolution, never at the push's
			// (master's commits included).
			if rec, lines := wantDelta(t, h, h.pr(2), h1, h2), max(MeasureDelta(w.beyondMerge(h1, b3, h2)).Lines, 1); rec.Lines != lines {
				t.Fatalf("delta record %+v, want git's %d lines", rec, lines)
			}
			wantRule(t, h, "own_patch", "keeps the PR's own change line for line: re-reviewed for what steers the review agents: "+tc.label)
		})
	}
}

// The live case's resolution with the PR's comment reworded in it, once it
// waited its quiet period, gets a delta check of that file at git's size:
// the PR's own diff, whose only change is that comment, would count 0
// lines, drop the check and run a full round (what the live case got).
func TestAResolutionsDeltaCheckRunsAtGitsSize(t *testing.T) {
	w := newGitWorld(t)
	const path = "app/javascript/__tests__/widget.test.js"
	h1, b3, h2 := conflictPush(t, w, path, liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.reworded)
	lines := MeasureDelta(w.beyondMerge(h1, b3, h2)).Lines
	if own, ok := compareOwnDiffs(w.ghFiles("master", h1), w.ghFiles("master", h2)); !ok || own.size.Lines != 0 || len(own.changed) != 1 {
		t.Fatalf("own diff comparison %+v, want the file changed at 0 lines", own)
	}
	h, pr := settleGit(t, w, w.client(nil), h1, h2, true)
	wantDelta(t, h, pr, h1, h2)
	pollPR(h, 45*time.Minute, 2, h2) // past the quiet period and the re-review interval: the delta check runs
	ins := h.rd.all()
	if len(ins) != 2 || ins[1].DeltaCheck == nil || ins[1].DeltaCheck.Lines != lines || len(ins[1].DeltaCheck.Files) != 1 ||
		ins[1].DeltaCheck.Files[0].Path != path {
		t.Fatalf("rounds %d, the second's delta check %+v, want one of %s at %d lines", len(ins), ins[len(ins)-1].DeltaCheck, path, lines)
	}
	if evs := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "round.delta_check_dropped"); len(evs) != 0 {
		t.Fatalf("round.delta_check_dropped events: %+v", evs)
	}
}

// (f) A base merge that touches what steers the review agents is a delta,
// never trivial, though its change beyond git's merge is only a comment or
// a page's text: an AGENTS.md or a .claude hook it changes (and so an
// AGENTS.md GitHub's listing of the push left out); a file the merge
// brings that steers them, beside a comment beyond it; the review's case,
// master adding a .claude/skills link and a skill that the author's merge
// edits; a skill a link of the reviewed commit leads to; a skill a link of
// the head leads to, read in the mirror alone; and a head whose links
// cannot be read there. The pr.base_merge event names what steers them,
// not the change's 0 code lines.
func TestAMergeThatTouchesTheAgentsInstructionsIsADelta(t *testing.T) {
	storetest.Parallel(t)
	const rate, ratePR, rateMaster = "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n"
	skillLink := func(w *gitWorld) {
		w.t.Helper()
		if err := os.MkdirAll(filepath.Join(w.origin, ".claude"), 0o755); err != nil {
			w.t.Fatal(err)
		}
		if err := os.Symlink("../.agents/skills", filepath.Join(w.origin, ".claude", "skills")); err != nil {
			w.t.Fatal(err)
		}
	}
	// beside builds a base merge whose master commit b3 writes files (and
	// runs more), and whose merge commit is then followed by one that
	// writes edits, when there are any.
	beside := func(w *gitWorld, more func(*gitWorld), files, edits map[string]string) (string, string) {
		w.t.Helper()
		_, h1, _ := w.pr("app/models/rate.rb", rate, ratePR, rateMaster)
		w.git("checkout", "-q", "master")
		if more != nil {
			more(w)
		}
		w.commit("b3", files)
		w.git("checkout", "-q", "pr")
		if !w.mergeMaster() {
			w.t.Fatal("the merge conflicts")
		}
		if len(edits) == 0 {
			return h1, w.git("rev-parse", "HEAD")
		}
		return h1, w.commit("edit", edits)
	}
	for _, tc := range []struct {
		name, label string
		build       func(w *gitWorld) (h1, h2 string)
		mod         func(h *harness, w *gitWorld, h1 string)
	}{
		{name: "AGENTS.md", label: "AGENTS.md", build: func(w *gitWorld) (string, string) {
			return beside(w, nil, map[string]string{"AGENTS.md": "# Agents\n\nRun the specs.\n"}, map[string]string{"AGENTS.md": "# Agents\n\nRun every spec.\n"})
		}},
		{name: "AGENTS.md GitHub's listing left out", label: "AGENTS.md", build: func(w *gitWorld) (string, string) {
			return beside(w, nil, map[string]string{"AGENTS.md": "# Agents\n\nRun the specs.\n"}, map[string]string{"AGENTS.md": "# Agents\n\nRun every spec.\n"})
		}, mod: func(h *harness, _ *gitWorld, _ string) {
			h.gh.mu.Lock()
			defer h.gh.mu.Unlock()
			for k, files := range h.gh.files {
				if !strings.HasPrefix(k, "master...") {
					h.gh.files[k] = slices.DeleteFunc(files, func(f github.FileDelta) bool { return f.Path == "AGENTS.md" })
				}
			}
		}},
		{name: "a .claude hook", label: ".claude/hooks/check.sh", build: func(w *gitWorld) (string, string) {
			return beside(w, nil, map[string]string{".claude/hooks/check.sh": "#!/bin/sh\n# Checks the specs.\nexit 0\n"},
				map[string]string{".claude/hooks/check.sh": "#!/bin/sh\n# Checks every spec.\nexit 0\n"})
		}},
		{name: "an instruction file the merge brings, beside a comment", label: "AGENTS.md", build: func(w *gitWorld) (string, string) {
			h1, h2 := beside(w, nil, map[string]string{"AGENTS.md": "# Agents\n\nRun every spec.\n"}, nil)
			_ = h2
			merged := w.git("show", "HEAD:app/models/rate.rb")
			return h1, w.commit("comment", map[string]string{"app/models/rate.rb": strings.Replace(merged, "  def value", "  # The rate.\n  def value", 1) + "\n"})
		}},
		{name: "a link and a skill the merge brings, the skill edited", label: ".claude/skills", build: func(w *gitWorld) (string, string) {
			return beside(w, skillLink, map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun the specs.\n"},
				map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun every spec.\n"})
		}},
		{name: "a skill a link of the reviewed commit leads to", label: ".claude/skills", build: func(w *gitWorld) (string, string) {
			return beside(w, nil, map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun the specs.\n"},
				map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun every spec.\n"})
		}, mod: func(h *harness, _ *gitWorld, h1 string) {
			h.e.d.Git = fakeGit{links: map[string]map[string]string{h1: {".claude/skills": "../.agents/skills"}}}
		}},
		{name: "a skill a link of the head leads to", label: ".claude/skills", build: func(w *gitWorld) (string, string) {
			// The link is the reviewed commit's, which the clone (fakeGit)
			// does not show: only the head's, read in the mirror, tells.
			skillLink(w)
			w.commit("b1", map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun the specs.\n", "app/models/rate.rb": rate})
			w.git("checkout", "-qb", "pr")
			h1 := w.commit("h1", map[string]string{"app/models/rate.rb": ratePR})
			w.git("checkout", "-q", "master")
			w.commit("b2", map[string]string{"lib/master.rb": "a = 1\n"})
			w.git("checkout", "-q", "pr")
			if !w.mergeMaster() {
				w.t.Fatal("the merge conflicts")
			}
			return h1, w.commit("edit", map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun every spec.\n"})
		}},
		{name: "a head whose links cannot be read", label: "unread links of the head", build: func(w *gitWorld) (string, string) {
			w.steering = func(context.Context, gitx.Tree, func([]string) (map[string]string, error)) (map[string]string, error) {
				return nil, errors.New("git broke")
			}
			h1, h2 := beside(w, nil, map[string]string{"lib/master.rb": "a = 1\n"}, nil)
			_ = h2
			merged := w.git("show", "HEAD:app/models/rate.rb")
			return h1, w.commit("comment", map[string]string{"app/models/rate.rb": strings.Replace(merged, "  def value", "  # The rate.\n  def value", 1) + "\n"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			h1, h2 := tc.build(w)
			c := w.client(nil)
			h := newHarness(t, func(h *harness) { h.d.Merges = c })
			h.reviewedPR(2, h1)
			w.push(h, h1, h2, true)
			if tc.mod != nil {
				tc.mod(h, w, h1)
			}
			pollPR(h, time.Minute, 2, h2)
			awaitMerge(t, c, staging.MergeQuery{Reviewed: h1, Base: w.git("merge-base", "master", h2), Head: h2})
			pollPR(h, time.Minute, 2, h2)
			if pr := h.pr(2); pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != h1 || len(trivialEvents(t, h)) != 0 {
				t.Fatalf("state %s reviewed_sha %q, want a re-review", pr.State, deref(pr.ReviewedSHA))
			}
			wantRule(t, h, "git", "beyond git's merge of the reviewed "+h1[:7]+" and master's ")
			if evs := baseMergeEvents(t, h); !strings.Contains(evs[len(evs)-1].Message, "(re-reviewed for what steers the review agents: "+tc.label) {
				t.Fatalf("pr.base_merge %q, want it naming %s", evs[len(evs)-1].Message, tc.label)
			}
		})
	}
}

// (g) When git cannot answer for good, the rule before it decides,
// unchanged, and the event says why: no mirror in this run, its volume not
// mounted, a fetch that fails, a reviewed commit the remote lacks (a force
// push), a merge-tree that does not answer within the check's time. The
// PR's own diff after the merge changed one line of the PR's code
// (ownAfterConflict): a delta of its 2 lines, never base.
func TestAMergeGitCannotCheckIsMeasuredByTheOwnDiff(t *testing.T) {
	storetest.Parallel(t)
	gone := strings.Repeat("ab", 20)
	for _, tc := range []struct {
		name string
		// set gives the daemon's check of base merges, and the reviewed
		// commit when it is not the PR's real one.
		set func(t *testing.T, w *gitWorld) (*staging.Client, string)
		why string
	}{
		{"no mirror", func(*testing.T, *gitWorld) (*staging.Client, string) { return nil, "" }, "no mirror checks base merges in this run"},
		{"a volume not mounted", func(_ *testing.T, w *gitWorld) (*staging.Client, string) {
			return w.client(func(string) (string, bool) { return "/Volumes/Gone/m/talkable/talkable.git", false }), ""
		}, staging.WhyVolumeNotMounted},
		{"a fetch that fails", func(t *testing.T, w *gitWorld) (*staging.Client, string) {
			t.Helper()
			c := w.client(nil)
			if err := os.RemoveAll(w.origin); err != nil {
				t.Fatal(err)
			}
			return c, ""
		}, "the mirror cannot fetch "},
		{"a reviewed commit the remote lacks", func(_ *testing.T, w *gitWorld) (*staging.Client, string) {
			return w.client(nil), gone
		}, "the mirror cannot fetch abababababab (the reviewed commit)"},
		{"a merge-tree that does not answer", func(_ *testing.T, w *gitWorld) (*staging.Client, string) {
			w.gate.hold("merge-tree")
			return w.client(nil, 300*time.Millisecond), ""
		}, "git did not answer within 300ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			_, from, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
			if !w.mergeMaster() {
				t.Fatal("the merge conflicts")
			}
			h2, mb := w.git("rev-parse", "HEAD"), w.git("merge-base", "master", "HEAD")
			c, reviewed := tc.set(t, w)
			from = cmp.Or(reviewed, from)
			h := newHarness(t, func(h *harness) {
				if c != nil {
					h.d.Merges = c
				}
			})
			h.reviewedPR(2, from)
			setPushFiles2(h, from, h2, ownBefore, ownAfterConflict, mb)
			pollPR(h, time.Minute, 2, h2)
			if c != nil {
				awaitMerge(t, c, staging.MergeQuery{Reviewed: from, Base: mb, Head: h2})
				pollPR(h, time.Minute, 2, h2)
			}
			rec := wantPending(t, h, h.pr(2), from)
			if rec.Lines != 2 || !rec.Complete || rec.GitPending {
				t.Fatalf("delta record %+v, want the own diff's 2 lines, git's outcome in", rec)
			}
			wantRule(t, h, "own_diff", tc.why)
		})
	}
}

// git never runs on the tick: the poll of a base merge starts git's check
// in the background and returns while it runs (the check still in flight
// after the poll); meanwhile the push is measured by the PR's own diff,
// which here calls it unchanged, but never settled on it (a delta of 0
// lines, pending); once the check's answer is in, the next poll measures
// the push again by it: the one changed code line beyond git's merge, a
// delta of its size, never base.
func TestABaseMergeIsCheckedOffTheTick(t *testing.T) {
	w := newGitWorld(t)
	_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
	if !w.mergeMaster() {
		t.Fatal("the merge conflicts")
	}
	merged := w.git("show", "HEAD:app/models/rate.rb")
	h2 := w.commit("change", map[string]string{"app/models/rate.rb": strings.Replace(merged, "0.1", "0.2", 1) + "\n"})
	q := staging.MergeQuery{Reviewed: h1, Base: w.git("merge-base", "master", h2), Head: h2}
	c := w.client(nil, 30*time.Second)
	w.gate.hold("merge-tree")
	h := newHarness(t, func(h *harness) { h.d.Merges = c })
	h.reviewedPR(2, h1)
	setPushFiles2(h, h1, h2, ownBefore, ownAfterMerge, q.Base) // the PR's own diff: unchanged
	pollPR(h, time.Minute, 2, h2)
	if _, done := c.Merge("talkable/talkable", q); done {
		t.Fatal("git's check is done after the poll: it ran on the tick")
	}
	rec := wantPending(t, h, h.pr(2), h1)
	if !rec.GitPending || rec.GitBase != q.Base || rec.Lines != 0 {
		t.Fatalf("delta record %+v, want the own diff's 0 lines pending on git", rec)
	}
	wantRule(t, h, "pending", "git's answer is not in yet")

	pollPR(h, time.Minute, 2, h2) // still running: nothing changes
	if rec := wantPending(t, h, h.pr(2), h1); !rec.GitPending {
		t.Fatalf("delta record %+v, want it still pending", rec)
	}
	w.gate.let()
	awaitMerge(t, c, q)
	pollPR(h, time.Minute, 2, h2)
	if rec := wantDelta(t, h, h.pr(2), h1, h2); rec.Lines != 2 || rec.GitPending {
		t.Fatalf("delta record %+v, want git's 2 lines", rec)
	}
	wantRule(t, h, "git", "changes 1 file beyond git's merge")
}

// While git's check runs, a push the PR's own diff calls unchanged is not
// settled; once git's answer says it added nothing, the next poll settles
// it as base.
func TestABaseMergeSettlesWhenGitsAnswerComesIn(t *testing.T) {
	w := newGitWorld(t)
	_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
	if !w.mergeMaster() {
		t.Fatal("the merge conflicts")
	}
	h2 := w.git("rev-parse", "HEAD")
	q := staging.MergeQuery{Reviewed: h1, Base: w.git("merge-base", "master", h2), Head: h2}
	c := w.client(nil)
	w.gate.hold("merge-tree")
	h := newHarness(t, func(h *harness) { h.d.Merges = c })
	h.reviewedPR(2, h1)
	setPushFiles2(h, h1, h2, ownBefore, ownAfterMerge, q.Base)
	pollPR(h, time.Minute, 2, h2)
	if rec := wantPending(t, h, h.pr(2), h1); !rec.GitPending {
		t.Fatalf("delta record %+v, want it pending on git", rec)
	}
	w.gate.let()
	awaitMerge(t, c, q)
	pollPR(h, time.Minute, 2, h2)
	wantSettled(t, h, h.pr(2), h2, DeltaBase)
	wantRule(t, h, "git", "adds nothing")
}

// setPushFiles2 is setPushFiles for a push from from to to: master's files
// between them, and the PR's own diff before and after (to's merge base
// named).
func setPushFiles2(h *harness, from, to string, before, after []github.FileDelta, mergeBase string) {
	h.gh.mu.Lock()
	defer h.gh.mu.Unlock()
	key := from + "..." + to
	if h.gh.files == nil {
		h.gh.files = map[string][]github.FileDelta{}
	}
	h.gh.files[key] = masterFiles()
	h.gh.compare[key] = github.CompareStats{Commits: 13}
	h.gh.merges = map[string]bool{key: true}
	h.gh.files["master..."+from], h.gh.files["master..."+to] = before, after
	h.gh.mergeBases = map[string]string{"master..." + to: mergeBase}
}

// (h) The since-review size of a base merge is what the head changes
// beyond git's merge (the changed code line, its two lines), not the PR's
// own diff's change; while git's check runs, a poll neither stores a size
// nor compares the pair; and a size an older build stored for the same
// pair (SinceReviewVersion 2) is measured again once.
func TestTheSinceReviewSizeOfABaseMergeIsGitsAnswer(t *testing.T) {
	w := newGitWorld(t)
	_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
	if !w.mergeMaster() {
		t.Fatal("the merge conflicts")
	}
	merged := w.git("show", "HEAD:app/models/rate.rb")
	h2 := w.commit("change", map[string]string{"app/models/rate.rb": strings.Replace(merged, "0.1", "0.2", 1) + "\n"})
	c := w.client(nil)
	w.gate.hold("merge-tree")
	h := newHarness(t, func(h *harness) { h.d.Merges = c })
	h.reviewedPR(2, h1)
	w.push(h, h1, h2, true)
	pollPR(h, time.Minute, 2, h2)
	if s := h.pr(2).SinceReview; s != nil && s.Head == h2 {
		t.Fatalf("since review %+v while git's check runs, want none of the pair", *s)
	}
	compares := h.gh.count("compare_files:")
	pollPR(h, time.Minute, 2, h2)
	if s := h.pr(2).SinceReview; s != nil && s.Head == h2 {
		t.Fatalf("since review %+v at the next poll, the check still running", *s)
	}
	if now := h.gh.count("compare_files:"); now != compares {
		t.Fatalf("%d comparisons at the next poll, the check still running: want none", now-compares)
	}
	w.gate.let()
	awaitMerge(t, c, staging.MergeQuery{Reviewed: h1, Base: w.git("merge-base", "master", h2), Head: h2})
	pollPR(h, time.Minute, 2, h2)
	pr := h.pr(2)
	want := store.SinceReview{Source: store.SinceFromReviewed, Base: h1, Head: h2, Commits: 3, Files: 1, Additions: 1, Deletions: 1,
		BaseMerged: true, BaseRef: "master", Version: store.SinceReviewVersion}
	got := h.pr(2).SinceReview
	if got == nil {
		t.Fatal("no since review")
	}
	got.ComputedAt = time.Time{}
	if *got != want {
		t.Fatalf("since review %+v\nwant %+v", *got, want)
	}

	// An old record of the pair, from before git's answer.
	old := want
	old.Version, old.Files, old.Additions, old.Deletions = 2, 9, 9, 9
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("since_review_json", old) }); err != nil {
		t.Fatal(err)
	}
	pollPR(h, time.Minute, 2, h2)
	got = h.pr(2).SinceReview
	got.ComputedAt = time.Time{}
	if *got != want {
		t.Fatalf("since review after an old record %+v\nwant %+v", *got, want)
	}
}

// The review's probe of the dispatch (fix round 2, P2-1): a merge of master
// whose conflict in list.rb the author resolved by keeping both sides (the
// PR's own diff the same there), and one changed line of rate.rb beyond it.
// git's answer is 5 lines in both files; the PR's own diff, 2 lines in
// rate.rb alone. The daemon restarts with that answer recorded, so at the
// dispatch git's check runs again: the delta check does not start at the
// own diff's size, the PR waits (its gate says for what) while other ticks
// ask the check alone, and once git answers the round is a delta check of
// git's 5 lines naming both files, and a later dispatch of that range
// measures nothing again. A delta check that meets the check running all
// the same (a newer head the checkout found) runs in full.
func TestADeltaCheckWaitsAtDispatchForGitsAnswer(t *testing.T) {
	w := newGitWorld(t)
	h1, b2, h3 := keepBoth(w, true)
	lines := MeasureDelta(w.beyondMerge(h1, b2, h3)).Lines
	if own, ok := compareOwnDiffs(w.ghFiles("master", h1), w.ghFiles("master", h3)); !ok || own.size.Lines != 2 || len(own.files) != 1 || lines != 5 {
		t.Fatalf("own diff comparison %+v, git's %d lines: want the own diff's 2 lines in rate.rb alone, git's 5", own, lines)
	}
	h, pr := settleGit(t, w, w.client(nil), h1, h3, true)
	if rec := wantDelta(t, h, pr, h1, h3); rec.Lines != lines {
		t.Fatalf("delta record %+v, want git's %d lines", rec, lines)
	}

	// A restart: git's answers lived in the old daemon's memory.
	h.d.Merges = w.client(nil)
	h.e = New(h.d)
	h.startup()
	w.gate.hold("merge-tree")
	pollPR(h, 45*time.Minute, 2, h3) // past the quiet period and the re-review interval: the delta check is due
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("%d rounds while git's check of the base merge runs, want the review alone", n)
	}
	if g, _ := h.e.getKV(h.ctx, store.KVPRGate(pr.ID)); !strings.Contains(g, "waits for git's check of the base merge") {
		t.Fatalf("the PR's gate %q, want it waiting for git's check", g)
	}
	compares := h.gh.count("compare_files:")
	for i := range 2 { // each tick of the hold asks the check alone
		pollPR(h, time.Minute, 2, h3)
		if n, now := len(h.rd.all()), h.gh.count("compare_files:"); n != 1 || now != compares {
			t.Fatalf("poll %d: %d rounds, %d comparisons while the check still runs, want none of either", i+1, n, now-compares)
		}
	}

	repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	if dc := h.e.confirmDeltaCheck(h.ctx, &roundJob{pr: h.pr(2), repo: repo, watch: *h.cfg.WatchFor(repo.FullName())}, h3); dc != nil {
		t.Fatalf("a delta check %+v while git's check runs, want a full round", *dc)
	}
	if evs := kindOf(subjectEvents(t, h, "pr:talkable/talkable#2"), "round.delta_check_dropped"); len(evs) != 1 ||
		!strings.Contains(evs[0].Message, "git's check of the base merge up to "+h3[:7]+" has no answer yet") {
		t.Fatalf("round.delta_check_dropped events %+v", evs)
	}

	held := h.pr(2)
	w.gate.let()
	awaitMerge(t, h.d.Merges.(*staging.Client), staging.MergeQuery{Reviewed: h1, Base: b2, Head: h3})
	pollPR(h, time.Minute, 2, h3)
	ins := h.rd.all()
	if len(ins) != 2 || ins[1].DeltaCheck == nil || ins[1].DeltaCheck.Lines != lines {
		t.Fatalf("%d rounds, the last's delta check %+v, want one of git's %d lines", len(ins), ins[len(ins)-1].DeltaCheck, lines)
	}
	var paths []string
	for _, f := range ins[1].DeltaCheck.Files {
		paths = append(paths, f.Path)
	}
	if !slices.Equal(paths, []string{"app/models/list.rb", "app/models/rate.rb"}) {
		t.Fatalf("the delta check's files %v, want both", paths)
	}

	// A later dispatch of the same range (its round held by a slot, say)
	// measures nothing again: git's outcome was final.
	h.e.compares.reset()
	compares = h.gh.count("compare_files:")
	job := &roundJob{pr: held, repo: repo, watch: *h.cfg.WatchFor(repo.FullName()), kind: pipeline.KindRereview, deltaCheck: true}
	if g, wait := h.e.gitWait(h.ctx, job); wait || g.text != "" || h.gh.count("compare_files:") != compares {
		t.Fatalf("a later dispatch: wait %v gate %q, %d comparisons; want none of them", wait, g.text, h.gh.count("compare_files:")-compares)
	}
}

// A check whose try could not run yet (the mirror being cloned, at a
// repository's first base merge) keeps the push pending, never decided by
// the PR's own diff, which calls the keep-both resolution unchanged: the
// poll records a delta pending on git, the dispatch's look at the small
// delta waits for the check, and once the clone is done git decides: a
// conflict whose resolution keeps the PR's own change line for line, so
// the review stands, and no round runs.
func TestATryThatCouldNotRunKeepsThePushPending(t *testing.T) {
	w := newGitWorld(t)
	h1, b2, h2 := keepBoth(w, false)
	if own, ok := compareOwnDiffs(w.ghFiles("master", h1), w.ghFiles("master", h2)); !ok || len(own.changed) != 0 {
		t.Fatalf("own diff comparison %+v, want it unchanged", own)
	}
	q := staging.MergeQuery{Reviewed: h1, Base: b2, Head: h2}
	var (
		c   *staging.Client
		dir string
	)
	w.gate.hold("clone")
	h := newHarness(t, func(h *harness) {
		c, dir = w.freshClient(h.clock.Now)
		h.d.Merges = c
	})
	h.reviewedPR(2, h1)
	w.push(h, h1, h2, true)
	pollPR(h, time.Minute, 2, h2)
	if err := awaitTry(t, c, q); !strings.Contains(err.Error(), "the mirror is being cloned") {
		t.Fatalf("the first try: %v, want the clone in progress", err)
	}
	if rec := wantPending(t, h, h.pr(2), h1); !rec.GitPending || rec.Lines != 0 {
		t.Fatalf("delta record %+v, want the own diff's 0 lines pending on git", rec)
	}

	pollPR(h, 3*time.Hour, 2, h2) // past rereview_max_wait: dispatch would look at the small delta again
	if rec := wantPending(t, h, h.pr(2), h1); !rec.GitPending {
		t.Fatalf("delta record %+v, want it pending on git", rec)
	}
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("%d rounds while git's check cannot run, want the review alone", n)
	}
	if g, _ := h.e.getKV(h.ctx, store.KVPRGate(h.pr(2).ID)); !strings.Contains(g, "waits for git's check of the base merge: git's answer is not in yet (its last try: the mirror is being cloned") {
		t.Fatalf("the PR's gate %q, want it waiting for git's check", g)
	}

	w.gate.let()
	awaitUnlocked(t, dir)
	// The next try, a minute on, runs on the mirror (asked here, as the
	// next poll would ask it, so that its answer is in before that poll).
	h.advance(time.Minute)
	c.Merge("talkable/talkable", q)
	awaitMerge(t, c, q)
	pollPR(h, time.Minute, 2, h2)
	wantSettled(t, h, h.pr(2), h2, DeltaBase)
	wantRule(t, h, "own_patch", "conflicts in app/models/list.rb, and the resolution keeps the PR's own change line for line: the review stands")
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("%d rounds, want the review alone", n)
	}
}

// The review's probe of the dispatch (the GO review of ad9f8198, P3-1): a
// clean merge of master that is the head's tree, measured while git's
// check of it ran by the PR's own diff (2 lines, so a delta check is due),
// whose check turns final between the tick's poll and its dispatch. The
// dispatch settles the push as base, as the poll would have, and starts no
// round; before, the round started on the record's plan, a full round once
// its delta check dropped at 0 lines. Both ways in: the round held at an
// earlier dispatch, and the check's outcome in at the round's first.
func TestADispatchSettlesABaseMergeGitAnswersMeanwhile(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		held bool
	}{{"held at an earlier dispatch", true}, {"at the first dispatch", false}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
			if !w.mergeMaster() {
				t.Fatal("the merge conflicts")
			}
			h2 := w.git("rev-parse", "HEAD")
			q := staging.MergeQuery{Reviewed: h1, Base: w.git("merge-base", "master", h2), Head: h2}
			c := w.client(nil)
			w.gate.hold("merge-tree")
			h := newHarness(t, func(h *harness) { h.d.Merges = c })
			h.reviewedPR(2, h1)
			setPushFiles2(h, h1, h2, ownBefore, ownAfterConflict, q.Base)
			pollPR(h, time.Minute, 2, h2)
			if rec := wantPending(t, h, h.pr(2), h1); !rec.GitPending || rec.Lines != 2 {
				t.Fatalf("delta record %+v, want the own diff's 2 lines pending on git", rec)
			}
			if tc.held {
				pollPR(h, 45*time.Minute, 2, h2) // past the quiet period and the re-review interval: the delta check is due
				if g, _ := h.e.getKV(h.ctx, store.KVPRGate(h.pr(2).ID)); !strings.Contains(g, "waits for git's check of the base merge") {
					t.Fatalf("the PR's gate %q, want it waiting for git's check", g)
				}
			} else {
				h.advance(45 * time.Minute)
			}
			w.gate.let()
			awaitMerge(t, c, q)
			h.e.dispatch(h.ctx, h.e.observe(h.ctx)) // the tick's dispatch: its poll ran before git's answer came in
			h.settle()
			if n := len(h.rd.all()); n != 1 {
				t.Fatalf("%d rounds, want the review alone", n)
			}
			wantSettled(t, h, h.pr(2), h2, DeltaBase)
			wantRule(t, h, "git", "adds nothing")
		})
	}
}

// A delta check stopped during its judge's turn continues at once at the
// next daemon while git's check of its base merge runs there: the continue
// finishes a round that measured the push, so it neither waits for git nor
// compares (the GO review of ad9f8198, P3-4).
func TestAPausedDeltaCheckContinuesWhileGitsCheckRuns(t *testing.T) {
	w := newGitWorld(t)
	h1, b2, h3 := keepBoth(w, true)
	h, pr := settleGit(t, w, w.client(nil), h1, h3, true)
	wantDelta(t, h, pr, h1, h3)
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if in.DeltaCheck == nil {
			return failRound(t, errors.New("the round is no delta check"))
		}
		round, err := nextRound(h, in.PR.ID)
		if err == nil {
			err = sentJudge(h, in, round)
		}
		if err == nil {
			err = shutDown(h, in.PR.ID)
		}
		if err != nil {
			return failRound(t, err)
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomeStopped, Round: round, Error: "pipeline: round cancelled: context canceled"}, nil
	}
	pollPR(h, 45*time.Minute, 2, h3) // the delta check is due; the daemon stops during its judge's turn
	if n := len(h.rd.all()); n != 2 {
		t.Fatalf("%d rounds, want the review and the delta check", n)
	}

	// The next daemon: git's answers lived in the old one's memory, and
	// its check of the base merge runs (held).
	c := w.client(nil)
	w.gate.hold("merge-tree")
	q := staging.MergeQuery{Reviewed: h1, Base: b2, Head: h3}
	if _, done := c.Merge("talkable/talkable", q); done {
		t.Fatal("git's check is final at its start")
	}
	h.d.Merges = c
	var started int // the comparisons made when the continue starts
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		started = h.gh.count("compare_files:")
		if _, done := c.Merge("talkable/talkable", q); done {
			return failRound(t, errors.New("git's check is final, want it still running when the continue starts"))
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomePosted, Round: in.Round, ReviewID: 202, Event: "COMMENTED", ReviewCommit: h3}, nil
	}
	h.e = New(h.d)
	h.startup()
	h.wantState(2, store.PRPaused)
	compares := h.gh.count("compare_files:")
	pollPR(h, time.Minute, 2, h3)
	ins := h.rd.all()
	if len(ins) != 3 || ins[2].Kind != pipeline.KindContinue {
		t.Fatalf("%d rounds, the last a %s round; want the continue", len(ins), ins[len(ins)-1].Kind)
	}
	if n := started - compares; n != 0 {
		t.Fatalf("%d comparisons before the continue started, want none", n)
	}
	h.wantState(2, store.PRReviewed)
}

// A conflict git reported stands when the head against git's merge cannot
// be read after it (here its patch read fails): a delta of at least one
// line, its size marked incomplete, never decided by the PR's own diff,
// which calls the resolution unchanged; the since-review size is the PR's
// own diff's, not an empty answer of git's.
func TestAConflictWhoseResolutionGitCannotReadStaysADelta(t *testing.T) {
	w := newGitWorld(t)
	h1, _, h2 := keepBoth(w, true)
	w.gate.fail("-p")
	h, pr := settleGit(t, w, w.client(nil), h1, h2, true)
	if rec := wantDelta(t, h, pr, h1, h2); rec.Lines != 1 || rec.Complete || rec.GitPending {
		t.Fatalf("delta record %+v, want one line for the conflict, incomplete", rec)
	}
	wantRule(t, h, "git", "conflicts in app/models/list.rb: the resolution is code no review has seen (its size unknown: the head against the merge: ")
	// The own diff's change: the one line of rate.rb the last commit
	// changed (the resolution of list.rb is the same in it).
	want := store.SinceReview{Source: store.SinceFromReviewed, Base: h1, Head: h2, Commits: 3, Files: 1, Additions: 1, Deletions: 1,
		BaseMerged: true, BaseRef: "master", Version: store.SinceReviewVersion}
	got := pr.SinceReview
	if got == nil {
		t.Fatal("no since review")
	}
	got.ComputedAt = time.Time{}
	if *got != want {
		t.Fatalf("since review %+v\nwant %+v", *got, want)
	}
}

// A recorded delta is not measured again by later polls (settleGitAnswer
// reads only a record pending on git): after git's answer is recorded, and
// for a plain push, the polls that follow make no GitHub comparison and
// write no event. Nor by the dispatch: its look for a check of git
// (gitWait) measures the range once, and a later dispatch of the same
// range (its round held by a slot, say) asks nothing.
func TestARecordedDeltaIsNotMeasuredAgain(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		merge bool
	}{{"git's answer recorded", true}, {"a plain push", false}} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
			if tc.merge && !w.mergeMaster() {
				t.Fatal("the merge conflicts")
			}
			merged := w.git("show", "HEAD:app/models/rate.rb")
			h2 := w.commit("change", map[string]string{"app/models/rate.rb": strings.Replace(merged, "0.1", "0.2", 1) + "\n"})
			c := w.client(nil)
			h := newHarness(t, func(h *harness) { h.d.Merges = syncMerges{c} })
			h.reviewedPR(2, h1)
			if tc.merge {
				w.push(h, h1, h2, true)
			} else {
				h.gh.mu.Lock()
				h.gh.files = map[string][]github.FileDelta{h1 + "..." + h2: w.ghFiles(h1, h2)}
				h.gh.compare[h1+"..."+h2] = github.CompareStats{Commits: 1}
				h.gh.mu.Unlock()
			}
			pollPR(h, time.Minute, 2, h2)
			if rec := wantDelta(t, h, h.pr(2), h1, h2); rec.Lines != 2 || rec.GitPending {
				t.Fatalf("delta record %+v, want its 2 lines", rec)
			}
			compares, events := h.gh.count("compare_files:"), len(subjectEvents(t, h, "pr:talkable/talkable#2"))
			pollPR(h, time.Minute, 2, h2)
			pollPR(h, time.Minute, 2, h2) // within the quiet period: no dispatch
			if now := h.gh.count("compare_files:"); now != compares {
				t.Fatalf("%d comparisons in the later polls, want none", now-compares)
			}
			if evs := subjectEvents(t, h, "pr:talkable/talkable#2"); len(evs) != events {
				t.Fatalf("events %+v after the later polls, want none new", evs[events:])
			}

			repo, err := h.st.RepoByID(h.ctx, h.pr(2).RepoID)
			if err != nil {
				t.Fatal(err)
			}
			job := &roundJob{pr: h.pr(2), repo: repo, watch: *h.cfg.WatchFor(repo.FullName()), kind: pipeline.KindRereview, deltaCheck: true}
			for i, want := range []bool{true, false} {
				h.e.compares.reset()
				before := h.gh.count("compare_files:")
				if g, wait := h.e.gitWait(h.ctx, job); wait || g.text != "" || (h.gh.count("compare_files:") > before) != want {
					t.Fatalf("dispatch %d: wait %v gate %q, %d comparisons; want them only at the first", i+1, wait, g.text, h.gh.count("compare_files:")-before)
				}
			}
		})
	}
}
