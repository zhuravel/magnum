package staging

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
)

// The files of the live shape: PR 4 (C, on staging-void first) and PR 5
// (A) each add a line at the same place of a method; the resolver's merge
// of A keeps both and adds a guard of its own (in neither parent); the
// default branch later takes both in another combination, without the
// guard.
var (
	staleBase   = []string{"class Credit", "  def amount(x)", "    log(x)", "    x", "  end", "end"}
	staleC      = []string{"class Credit", "  def amount(x)", "    log(x)", "    x = x + fee", "    x", "  end", "end"}
	staleA      = []string{"class Credit", "  def amount(x)", "    log(x)", "    x = x * rate", "    x", "  end", "end"}
	staleGuard  = `    raise ArgumentError, "no amount" if x.nil?`
	staleMerged = []string{"class Credit", "  def amount(x)", staleGuard, "    log(x)", "    x = x * rate", "    x = x + fee", "    x", "  end", "end"}
	staleMaster = []string{"class Credit", "  def amount(x)", "    log(x)", "    x = x * rate", "    x = x + fee", "    x", "  end", "end"}
)

// text is a file of ls.
func text(ls []string) string { return string(lines(ls...)) }

// staleWorld is a deploy world where magnum deployed PR 5 to void over
// PR 4 (on void already, open) through the resolver, whose merge holds the
// guard; Tend has recorded it.
type staleWorld struct {
	*deployWorld
	path   string
	merged []string // the resolver's file
	m1     string   // master with the base file
	merge  string   // the resolver's merge, pushed
	c      *Client

	smu    sync.Mutex
	states map[int]PRState
	// logs is what the world's clients log, from Debug up.
	logs *lockedBuffer
}

// lockedBuffer is a buffer safe for the clients' goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// newStaleWorld makes the live shape at path, up to the record.
func newStaleWorld(t *testing.T, path string) *staleWorld {
	t.Helper()
	return newStaleWorldWith(t, path, staleMerged)
}

// newStaleBase is the live shape's start at path: master with the base
// file and merged into staging-void, PR 4 made and merged into it as a
// coworker would, PR 5 made; both open.
func newStaleBase(t *testing.T, path string, merged []string) *staleWorld {
	t.Helper()
	w := &staleWorld{deployWorld: newDeployWorld(t), path: path, merged: merged, states: map[int]PRState{}, logs: &lockedBuffer{}}
	w.deps.Log = slog.New(slog.NewTextHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w.deps.PRStates = func(_ context.Context, repo string, numbers []int) (map[int]PRState, error) {
		w.smu.Lock()
		defer w.smu.Unlock()
		out := map[int]PRState{}
		for _, n := range numbers {
			if s, ok := w.states[n]; ok {
				out[n] = s
			}
		}
		return out, nil
	}
	w.m1 = w.onMaster(map[string]string{path: text(staleBase)}, "m1")
	w.mergeIntoStaging("master")
	w.prOn(4, "pr4", w.m1, map[string]string{path: text(staleC)})
	w.mergeIntoStaging("pr4")
	w.prOn(5, "pr5", w.m1, map[string]string{path: text(staleA)})
	w.setState(4, PRState{State: PROpen, Head: w.heads[4]})
	w.setState(5, PRState{State: PROpen, Head: w.heads[5]})
	return w
}

// newStaleWorldWith is newStaleWorld with the resolver's file merged.
func newStaleWorldWith(t *testing.T, path string, merged []string) *staleWorld {
	t.Helper()
	w := newStaleDeployed(t, path, merged)
	w.tend()
	if rec := w.record(); rec == nil || len(rec.Paths) != 1 || !slices.Equal(rec.Others, []int{4}) || rec.PR != 5 {
		t.Fatalf("the record: %+v, want the guard's path, PR 5 with PR 4 as the other", rec)
	}
	return w
}

// newStaleDeployed is the live shape up to the resolver's merge of PR 5
// pushed to void and its deploy done, before Tend records it.
func newStaleDeployed(t *testing.T, path string, merged []string) *staleWorld {
	t.Helper()
	w := newStaleBase(t, path, merged)
	res := w.withResolver()
	w.c = w.client()
	t.Cleanup(w.c.Close)
	w.refresh(4, 5)
	id := w.deploy(w.c, 5)
	e := w.drive(w.c, id, func(e Effect) bool { return len(res.requests()) == 1 || ended(e) })
	if ended(e) {
		t.Fatalf("before the resolver's job: %+v", e)
	}
	tip := w.journalAt(id).Tip
	dir, merge := w.resolverRepo(5, []string{tip, w.heads[5]}, map[string]string{path: text(merged)})
	w.merge = merge
	res.answer(ResolveResult{State: ResolveDone, MergeSHA: merge, Dir: dir})
	if e := w.finish(w.c, id); e.State != EffectDone || e.Merge != w.merge {
		t.Fatalf("the deploy of PR 5: %+v, want done with the resolver's merge", e)
	}
	return w
}

// onMaster commits files onto origin's master and returns the commit.
func (w *staleWorld) onMaster(files map[string]string, msg string) string {
	w.t.Helper()
	git := func(args ...string) string { w.t.Helper(); return gitIn(w.t, w.r, w.work, args...) }
	git("fetch", "-q", "origin", "master")
	git("checkout", "-q", "--detach", "FETCH_HEAD")
	for name, body := range files {
		writeIn(w.t, w.work, name, body)
	}
	git("add", "-A")
	git("commit", "-qm", msg)
	sha := git("rev-parse", "HEAD")
	git("push", "-q", "origin", "HEAD:refs/heads/master")
	git("checkout", "-q", "master")
	git("reset", "-q", "--hard", sha)
	return sha
}

// mergeIntoStaging merges origin's branch into origin's staging-void as a
// coworker would (a two-parent merge with opts, no conflict left) and
// returns the new tip.
func (w *staleWorld) mergeIntoStaging(branch string, opts ...string) string {
	w.t.Helper()
	git := func(args ...string) string { w.t.Helper(); return gitIn(w.t, w.r, w.work, args...) }
	git("fetch", "-q", "origin", "+refs/heads/staging-void:refs/remotes/origin/staging-void", "+refs/heads/"+branch+":refs/remotes/origin/"+branch)
	git("checkout", "-q", "--detach", "origin/staging-void")
	git(append(append([]string{"merge", "-q", "--no-ff"}, opts...), "-m", "Merge branch '"+branch+"' into staging-void", "origin/"+branch)...)
	tip := git("rev-parse", "HEAD")
	git("push", "-q", "origin", "HEAD:refs/heads/staging-void")
	git("checkout", "-q", "master")
	return tip
}

// botMerge merges PR n's head into origin's staging-void as magnum's old
// deploys did, by the bot with a deploy's message: its file at path is
// file when it conflicts (nil: a clean merge). It returns the merge.
func (w *staleWorld) botMerge(n int, file []string) string {
	w.t.Helper()
	return w.mergeAs(n, file, botName, botEmail)
}

// mergeAs is botMerge by name <email> as the author and the committer,
// with git's own message for the merge of PR n's branch, the deploy's.
func (w *staleWorld) mergeAs(n int, file []string, name, email string) string {
	w.t.Helper()
	git := func(args ...string) string { w.t.Helper(); return gitIn(w.t, w.r, w.work, args...) }
	git("fetch", "-q", "origin", "+refs/heads/staging-void:refs/remotes/origin/staging-void")
	git("checkout", "-q", "--detach", "origin/staging-void")
	_, _ = w.r.Run(context.Background(), execx.Cmd{Name: "git", Args: []string{"-C", w.work, "merge", "-q", "--no-commit", "--no-ff", w.heads[n]}})
	if file != nil {
		writeIn(w.t, w.work, w.path, text(file))
		git("add", "-A")
	}
	who := map[string]string{"GIT_AUTHOR_NAME": name, "GIT_AUTHOR_EMAIL": email, "GIT_COMMITTER_NAME": name, "GIT_COMMITTER_EMAIL": email}
	msg := fmt.Sprintf("Merge branch 'pr%d' into staging-void", n)
	if _, err := w.r.Run(context.Background(), execx.Cmd{Name: "git", Args: []string{"-C", w.work, "commit", "-q", "--no-edit", "-m", msg}, Env: who}); err != nil {
		w.t.Fatalf("%s's merge of PR %d: %v", name, n, err)
	}
	merge := git("rev-parse", "HEAD")
	git("push", "-q", "origin", "HEAD:refs/heads/staging-void")
	git("checkout", "-q", "master")
	return merge
}

// withFullClone gives the clients made after it a full clone of the
// origin, as the main clone the slots use, for the backfill, and a FindPR
// that knows PR 5's branch; it returns the clone.
func (w *staleWorld) withFullClone() string {
	w.t.Helper()
	full := filepath.Join(w.t.TempDir(), "app")
	gitIn(w.t, w.r, filepath.Dir(full), "clone", "-q", w.origin, full)
	w.deps.FullClone = func(string) (string, bool) { return full, true }
	w.deps.FindPR = func(_ context.Context, _, branch, _ string) (int, error) {
		if branch == "pr5" {
			return 5, nil
		}
		return 0, nil
	}
	return full
}

// fetchesInto counts the fetches started into the full clone at full.
func (w *staleWorld) fetchesInto(full string) int {
	n := 0
	for _, c := range w.run.started() {
		if subcommand(c.Args) == "fetch" && slices.Contains(c.Args, "--git-dir="+filepath.Join(full, ".git")) {
			n++
		}
	}
	return n
}

// backfilled is void's backfill state, nil before the backfill wrote it.
func (w *staleWorld) backfilled() *backfillState {
	w.t.Helper()
	root, err := openDeploys(w.mirror, false)
	if err != nil {
		return nil
	}
	defer root.Close()
	rr, err := openRecords(root, false)
	if err != nil {
		return nil
	}
	defer rr.Close()
	data, err := fsx.ReadRegularIn(rr, "void"+backfillSuffix, maxRecord)
	if err != nil {
		return nil
	}
	var st backfillState
	if err := json.Unmarshal(data, &st); err != nil {
		w.t.Fatalf("void's backfill state: %v", err)
	}
	return &st
}

// land squashes PR n onto origin's master as the default branch's own
// commit holding file, and marks it merged with that commit.
func (w *staleWorld) land(n int, file []string) string {
	w.t.Helper()
	sha := w.onMaster(map[string]string{w.path: text(file)}, fmt.Sprintf("PR #%d squashed", n))
	w.setState(n, PRState{State: PRMerged, Head: w.heads[n], MergeCommit: sha})
	return sha
}

// setState sets PR n's state as Deps.PRStates answers it.
func (w *staleWorld) setState(n int, s PRState) {
	w.smu.Lock()
	defer w.smu.Unlock()
	w.states[n] = s
}

// refresh refreshes w.c a minute on with open PRs open.
func (w *staleWorld) refresh(open ...int) {
	w.t.Helper()
	w.advance(RefreshEvery)
	var prs []OpenPR
	for _, n := range open {
		prs = append(prs, OpenPR{Number: n, Base: "master"})
	}
	if err := w.c.Refresh(context.Background(), "acme/app", prs); err != nil {
		w.t.Fatalf("Refresh: %v", err)
	}
}

// tend runs w.c's Tend a minute on, failing the test on an error.
func (w *staleWorld) tend() {
	w.t.Helper()
	w.advance(RefreshEvery)
	if err := w.c.Tend(context.Background(), []string{"acme/app"}); err != nil {
		w.t.Fatalf("Tend: %v", err)
	}
}

// check refreshes with open PRs open, then tends.
func (w *staleWorld) check(open ...int) {
	w.t.Helper()
	w.refresh(open...)
	w.tend()
}

// record is the record of the resolver's merge, nil when there is none.
func (w *staleWorld) record() *resolution { return w.recordOf(w.merge) }

// recordOf is merge's record on void, nil when there is none.
func (w *staleWorld) recordOf(merge string) *resolution {
	root, err := openDeploys(w.mirror, false)
	if err != nil {
		return nil
	}
	defer root.Close()
	rr, err := openRecords(root, false)
	if err != nil {
		return nil
	}
	defer rr.Close()
	r, _ := readRecord(rr, recordName("void", merge))
	return r
}

// cleanups are the cleanup effects of c, the newest first.
func (w *staleWorld) cleanups(c *Client) []Effect {
	var out []Effect
	es, _ := c.Effects("acme/app")
	for _, e := range es {
		if e.Kind == KindCleanup {
			out = append(out, e)
		}
	}
	return out
}

// cleanup is the one cleanup effect, failing the test without one.
func (w *staleWorld) cleanup(c *Client) Effect {
	w.t.Helper()
	cs := w.cleanups(c)
	if len(cs) != 1 {
		w.t.Fatalf("cleanup effects: %+v, want one", cs)
	}
	return cs[0]
}

// fileAt is path at origin's rev.
func (w *staleWorld) fileAt(rev string) string {
	w.t.Helper()
	return gitIn(w.t, w.r, w.origin, "show", rev+":"+w.path) + "\n"
}

// pushedAfter is the pushes since n.
func (w *staleWorld) pushedAfter(n int) int { return w.run.pushed() - n }

// liveShape lands both PRs in master (A, then C's combination) and merges
// master into staging-void, as the live case did: the env's file is the
// resolver's, guard and all, and master's is the same without it.
func (w *staleWorld) liveShape() {
	w.t.Helper()
	w.landBoth()
	if got := w.fileAt("refs/heads/staging-void"); got != text(w.merged) {
		w.t.Fatalf("staging-void's file after master's merge:\n%s\nwant the resolver's", got)
	}
}

// landBoth lands both PRs in master (A, then C's combination) and merges
// master into staging-void.
func (w *staleWorld) landBoth() {
	w.t.Helper()
	w.land(5, staleA)
	w.land(4, staleMaster)
	w.mergeIntoStaging("master")
}

// eventsWith are the world's events that hold text.
func (w *staleWorld) eventsWith(text string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, ev := range w.events {
		if strings.Contains(ev, text) {
			out = append(out, ev)
		}
	}
	return out
}

// noCode fails the test where code, a word only the resolution's own
// lines hold, shows outside the record: in an event (its effect, every
// field the engine puts into the registry, its log line and its toast,
// and its words), a cleanup's Why or journal, the client's log, or the
// record's words (Why, Reported). Only ReadCleanup gives the lines out.
func (w *staleWorld) noCode(code string) {
	w.t.Helper()
	w.mu.Lock()
	for _, ev := range w.delivered {
		if strings.Contains(ev, code) {
			w.t.Errorf("an event holds the repository's code %q: %s", code, ev)
		}
	}
	w.mu.Unlock()
	for _, e := range w.cleanups(w.c) {
		if strings.Contains(e.Why, code) {
			w.t.Errorf("cleanup %s's Why holds the repository's code %q: %s", e.ID, code, e.Why)
		}
		if data, err := json.Marshal(w.journalAt(e.ID)); err != nil || bytes.Contains(data, []byte(code)) {
			w.t.Errorf("cleanup %s's journal holds the repository's code %q (%v): %s", e.ID, code, err, data)
		}
	}
	if logs := w.logs.String(); strings.Contains(logs, code) {
		w.t.Errorf("the log holds the repository's code %q:\n%s", code, logs)
	}
	if rec := w.record(); rec != nil && (strings.Contains(rec.Why, code) || strings.Contains(rec.Reported, code)) {
		w.t.Errorf("the record's words hold the repository's code %q: %q, %q", code, rec.Why, rec.Reported)
	}
}

// shown is ReadCleanup of effect id in the world's mirror, failing the
// test on an error.
func (w *staleWorld) shown(id EffectID) CleanupLines {
	w.t.Helper()
	cl, err := ReadCleanup(w.mirror, id)
	if err != nil {
		w.t.Fatalf("ReadCleanup(%s): %v", id, err)
	}
	return cl
}

// noCleanupPushed steps w.c a while, then fails the test when a push
// started since n or a cleanup effect but a report or one waiting for the
// word exists.
func (w *staleWorld) noCleanupPushed(n int) {
	w.t.Helper()
	for range 8 {
		if err := w.c.Step(context.Background()); err != nil {
			w.t.Fatalf("Step: %v", err)
		}
	}
	if got := w.pushedAfter(n); got != 0 {
		w.t.Errorf("pushes: %d, want none", got)
	}
	for _, e := range w.cleanups(w.c) {
		if e.State != EffectNeedsYou {
			w.t.Errorf("a cleanup that does not wait for you: %+v", e)
		}
	}
}
