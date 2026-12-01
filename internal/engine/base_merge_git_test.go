package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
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

func (g *gitGate) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	g.mu.Lock()
	hang, release := g.hang, g.release
	g.mu.Unlock()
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
// both tests kept, is a resolution.
var liveWidget = struct{ base, pr, master, resolved string }{
	base: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n})\n",
	pr: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n\n  // A wrong rate falls back to the default.\n" +
		"  it('falls back on a wrong rate', () => {\n    expect(rate('x')).toBe(0.1)\n  })\n})\n",
	master: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n\n" +
		"  it('rounds the rate', () => {\n    expect(rate(0.123)).toBe(0.12)\n  })\n})\n",
	resolved: "describe('widget', () => {\n  it('reads the rate', () => {\n    expect(rate()).toBe(0.1)\n  })\n\n  // A wrong rate falls back to the default.\n" +
		"  it('falls back on a wrong rate', () => {\n    expect(rate('x')).toBe(0.1)\n  })\n\n" +
		"  it('rounds the rate', () => {\n    expect(rate(0.123)).toBe(0.12)\n  })\n})\n",
}

// (e) A conflict resolved by keeping both sides is code no review saw: a
// delta, never base and never trivial, at least one line per conflicted
// path, even where the PR's own diff is unchanged in its lines and where
// the resolution is in a documentation file (whose lines count nothing).
func TestAConflictResolvedByKeepingBothSidesIsADelta(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name, path                 string
		base, pr, master, resolved string
		doc                        bool
	}{
		{"the live case's test file", "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.resolved, false},
		{"a documentation file", "docs/rates.md", "# Rates\n", "# Rates\n\nThe default is 0.1.\n", "# Rates\n\nRates round to cents.\n",
			"# Rates\n\nThe default is 0.1.\n\nRates round to cents.\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			w.commit("b0", map[string]string{"lib/master.rb": "a = 1\n"})
			_, h1, _ := w.pr(tc.path, tc.base, tc.pr, tc.master)
			w.git("checkout", "-q", "master")
			b2 := w.commit("b3", map[string]string{"lib/master.rb": "a = 2\n"}) // code beside, so the push is not trivial by its own files
			w.git("checkout", "-q", "pr")
			if w.mergeMaster() {
				t.Fatal("the merge is clean")
			}
			h2 := w.commit("merge master", map[string]string{tc.path: tc.resolved})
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

// The live case's resolution, once it waited its quiet period, gets a
// delta check of that file at git's size: the PR's own diff, whose lines
// are the same, would count 0 lines, drop the check and run a full round
// (what the live case got).
func TestAResolutionsDeltaCheckRunsAtGitsSize(t *testing.T) {
	w := newGitWorld(t)
	const path = "app/javascript/__tests__/widget.test.js"
	w.commit("b0", map[string]string{"lib/master.rb": "a = 1\n"})
	_, h1, _ := w.pr(path, liveWidget.base, liveWidget.pr, liveWidget.master)
	w.git("checkout", "-q", "master")
	b3 := w.commit("b3", map[string]string{"lib/master.rb": "a = 2\n"})
	w.git("checkout", "-q", "pr")
	if w.mergeMaster() {
		t.Fatal("the merge is clean")
	}
	h2 := w.commit("merge master", map[string]string{path: liveWidget.resolved})
	lines := MeasureDelta(w.beyondMerge(h1, b3, h2)).Lines
	if own, ok := compareOwnDiffs(w.ghFiles("master", h1), w.ghFiles("master", h2)); !ok || own.size.Lines != 0 {
		t.Fatalf("own diff comparison %+v, want 0 lines", own)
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
// cannot be read there.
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
		name  string
		build func(w *gitWorld) (h1, h2 string)
		mod   func(h *harness, w *gitWorld, h1 string)
	}{
		{name: "AGENTS.md", build: func(w *gitWorld) (string, string) {
			return beside(w, nil, map[string]string{"AGENTS.md": "# Agents\n\nRun the specs.\n"}, map[string]string{"AGENTS.md": "# Agents\n\nRun every spec.\n"})
		}},
		{name: "AGENTS.md GitHub's listing left out", build: func(w *gitWorld) (string, string) {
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
		{name: "a .claude hook", build: func(w *gitWorld) (string, string) {
			return beside(w, nil, map[string]string{".claude/hooks/check.sh": "#!/bin/sh\n# Checks the specs.\nexit 0\n"},
				map[string]string{".claude/hooks/check.sh": "#!/bin/sh\n# Checks every spec.\nexit 0\n"})
		}},
		{name: "an instruction file the merge brings, beside a comment", build: func(w *gitWorld) (string, string) {
			h1, h2 := beside(w, nil, map[string]string{"AGENTS.md": "# Agents\n\nRun every spec.\n"}, nil)
			_ = h2
			merged := w.git("show", "HEAD:app/models/rate.rb")
			return h1, w.commit("comment", map[string]string{"app/models/rate.rb": strings.Replace(merged, "  def value", "  # The rate.\n  def value", 1) + "\n"})
		}},
		{name: "a link and a skill the merge brings, the skill edited", build: func(w *gitWorld) (string, string) {
			return beside(w, skillLink, map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun the specs.\n"},
				map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun every spec.\n"})
		}},
		{name: "a skill a link of the reviewed commit leads to", build: func(w *gitWorld) (string, string) {
			return beside(w, nil, map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun the specs.\n"},
				map[string]string{".agents/skills/x/SKILL.md": "# Skill\n\nRun every spec.\n"})
		}, mod: func(h *harness, _ *gitWorld, h1 string) {
			h.e.d.Git = fakeGit{links: map[string]map[string]string{h1: {".claude/skills": "../.agents/skills"}}}
		}},
		{name: "a skill a link of the head leads to", build: func(w *gitWorld) (string, string) {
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
		{name: "a head whose links cannot be read", build: func(w *gitWorld) (string, string) {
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
			wantRule(t, h, "git", "beyond git's merge")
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
	c := w.client(nil, 3*time.Second)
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
// own diff's change; and a size an older build stored for the same pair
// (SinceReviewVersion 2) is measured again once.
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
	pollPR(h, time.Minute, 2, h2)
	if s := h.pr(2).SinceReview; s != nil && s.Head == h2 {
		t.Fatalf("since review %+v at the next poll, the check still running", *s)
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
