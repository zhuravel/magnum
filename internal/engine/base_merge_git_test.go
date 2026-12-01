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
}

// gitGate is the world's client's runner: real git, except that a command
// whose args hold hang waits for its context to end, at most 5 seconds (a
// git that does not answer).
type gitGate struct {
	execx.Runner
	mu   sync.Mutex
	hang string
}

func (g *gitGate) Run(ctx context.Context, c execx.Cmd) (execx.Result, error) {
	g.mu.Lock()
	hang := g.hang
	g.mu.Unlock()
	if hang != "" && slices.Contains(c.Args, hang) {
		select {
		case <-ctx.Done():
			return execx.Result{}, ctx.Err()
		case <-time.After(5 * time.Second):
			return execx.Result{}, errors.New("the gate held " + hang + " for 5 seconds")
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
// on it; mirror, when not nil, replaces where the client finds it.
func (w *gitWorld) client(mirror func(string) (string, bool)) *staging.Client {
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
	c := staging.New(staging.Deps{
		Git:    staging.NewGitFrom(w.gate, func(string) string { return "file://" + origin }),
		Mirror: mirror,
		GitEnv: func(string) map[string]string { return map[string]string{} },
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
func settleGit(t *testing.T, w *gitWorld, merges BaseMerges, from, to string, merge bool, mods ...func(*harness)) (*harness, store.PR) {
	t.Helper()
	h := newHarness(t, append([]func(*harness){func(h *harness) { h.d.Merges = merges }}, mods...)...)
	h.reviewedPR(2, from)
	w.push(h, from, to, merge)
	pollPR(h, time.Minute, 2, to)
	pr := h.pr(2)
	return h, pr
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

// wantRule fails unless PR #2's one pr.base_merge event names rule ("git"
// or "own_diff") and holds words.
func wantRule(t *testing.T, h *harness, rule, words string) {
	t.Helper()
	evs := baseMergeEvents(t, h)
	var data struct{ Rule string }
	if len(evs) != 1 || json.Unmarshal(evs[0].Data, &data) != nil || data.Rule != rule || !strings.Contains(evs[0].Message, words) {
		t.Fatalf("pr.base_merge events %+v, want one by %s saying %q", evs, rule, words)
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
	wantRule(t, h, "own_diff", "no mirror is configured")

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

// (f) A file that steers the review agents, changed beyond git's merge
// only in a comment or a page's text, is a delta, never trivial: an
// AGENTS.md, a .claude/ hook, and a file a link of the reviewed commit's
// .claude/skills leads to.
func TestAMergeThatChangesTheAgentsInstructionsIsADelta(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name, path, text, edited string
		links                    bool
	}{
		{"AGENTS.md", "AGENTS.md", "# Agents\n\nRun the specs.\n", "# Agents\n\nRun every spec.\n", false},
		{"a .claude hook", ".claude/hooks/check.sh", "#!/bin/sh\n# Checks the specs.\nexit 0\n", "#!/bin/sh\n# Checks every spec.\nexit 0\n", false},
		{"a skill a link leads to", ".agents/skills/x/SKILL.md", "# Skill\n\nRun the specs.\n", "# Skill\n\nRun every spec.\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			_, h1, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
			w.git("checkout", "-q", "master")
			w.commit("b3", map[string]string{tc.path: tc.text})
			w.git("checkout", "-q", "pr")
			if !w.mergeMaster() {
				t.Fatal("the merge conflicts")
			}
			h2 := w.commit("edit", map[string]string{tc.path: tc.edited})
			var mods []func(*harness)
			if tc.links {
				mods = append(mods, func(h *harness) {
					h.d.Git = fakeGit{links: map[string]map[string]string{h1: {".claude/skills": "../.agents/skills"}}}
				})
			}
			h, pr := settleGit(t, w, w.client(nil), h1, h2, true, mods...)
			if pr.State != store.PRRereviewPending || deref(pr.ReviewedSHA) != h1 || len(trivialEvents(t, h)) != 0 {
				t.Fatalf("state %s reviewed_sha %q, want a re-review", pr.State, deref(pr.ReviewedSHA))
			}
			wantRule(t, h, "git", "changes 1 file beyond git's merge")
		})
	}
}

// (g) When git cannot answer, the rule before it decides, unchanged, and
// the event says why: no mirror, its volume not mounted, a fetch that
// fails, a reviewed commit the remote lacks (a force push), a merge-tree
// that does not answer in time, and a tick whose time for git is spent.
// The PR's own diff after the merge changed one line of the PR's code
// (ownAfterConflict): a delta of its 2 lines, never base.
func TestAMergeGitCannotCheckIsMeasuredByTheOwnDiff(t *testing.T) {
	storetest.Parallel(t)
	gone := strings.Repeat("ab", 20)
	for _, tc := range []struct {
		name string
		// set gives the daemon's check of base merges, and the reviewed
		// commit when it is not the PR's real one.
		set func(t *testing.T, w *gitWorld, h *harness) (BaseMerges, string)
		why string
	}{
		{"no mirror", func(*testing.T, *gitWorld, *harness) (BaseMerges, string) { return nil, "" }, "no mirror is configured ([staging] mirror_dir)"},
		{"a volume not mounted", func(_ *testing.T, w *gitWorld, _ *harness) (BaseMerges, string) {
			return w.client(func(string) (string, bool) { return "/Volumes/Gone/m/talkable/talkable.git", false }), ""
		}, staging.WhyVolumeNotMounted},
		{"a fetch that fails", func(t *testing.T, w *gitWorld, _ *harness) (BaseMerges, string) {
			t.Helper()
			c := w.client(nil)
			if err := os.RemoveAll(w.origin); err != nil {
				t.Fatal(err)
			}
			return c, ""
		}, "the mirror cannot fetch "},
		{"a reviewed commit the remote lacks", func(_ *testing.T, w *gitWorld, _ *harness) (BaseMerges, string) {
			return w.client(nil), gone
		}, "the mirror cannot fetch abababababab (the reviewed commit)"},
		{"a merge-tree that does not answer", func(_ *testing.T, w *gitWorld, h *harness) (BaseMerges, string) {
			w.gate.hang, h.e.merges.timeout = "merge-tree", 300*time.Millisecond
			return w.client(nil), ""
		}, "git did not answer within"},
		{"a tick whose time for git is spent", func(_ *testing.T, w *gitWorld, h *harness) (BaseMerges, string) {
			h.e.merges.budget = 0
			return w.client(nil), ""
		}, "this tick's time for git (0s) is spent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			_, from, _ := w.pr("app/models/rate.rb", "class Rate\nend\n", "class Rate\n  def value\n    0.1\n  end\nend\n", "require 'json'\nclass Rate\nend\n")
			if !w.mergeMaster() {
				t.Fatal("the merge conflicts")
			}
			h2, mb := w.git("rev-parse", "HEAD"), w.git("merge-base", "master", "HEAD")
			h := newHarness(t)
			merges, reviewed := tc.set(t, w, h)
			h.e.d.Merges, from = merges, cmp.Or(reviewed, from)
			h.reviewedPR(2, from)
			setPushFiles2(h, from, h2, ownBefore, ownAfterConflict, mb)
			pollPR(h, time.Minute, 2, h2)
			if rec := wantPending(t, h, h.pr(2), from); rec.Lines != 2 || !rec.Complete {
				t.Fatalf("delta record %+v, want the own diff's 2 lines", rec)
			}
			wantRule(t, h, "own_diff", tc.why)
		})
	}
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
	h, pr := settleGit(t, w, w.client(nil), h1, h2, true)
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
