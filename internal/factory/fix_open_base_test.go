package factory

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's check of a PR's head against its base (fix_open_base.go): the
// port of the engine's base check tests, its fetch off the loop (V3 of the
// reviewer's T4d.1 check).

// lookBaseTip is the tip of the base the look's fetch records.
const lookBaseTip = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"

// lookGit is git as the look's base check runs it in the clone: each fetch
// of a base (fetches, its refspec) or a PR's head (prFetches) is recorded,
// waits for gate when set and fails with fetchErr; a rev-parse of
// origin/<base> answers lookBaseTip and of a head answers it, but for the
// heads the clone lacks (missing); merge-tree answers conflicts (none: a
// clean merge), or fails with mergeErr; rev-list (the commits after an
// approval) answers after, each call counted (revLists).
type lookGit struct {
	mu        sync.Mutex
	fetches   []string
	prFetches []string
	fetchErr  error
	gate      chan struct{}
	conflicts []string
	missing   map[string]bool
	mergeErr  error
	after     []string
	revLists  int
	// tip, when set, is the base's tip a fetch records (else lookBaseTip).
	tip string
}

func (g *lookGit) run(c execx.Cmd) (execx.Result, error) {
	args := c.Args
	switch {
	case slices.Contains(args, "fetch"):
		g.mu.Lock()
		gate := g.gate
		g.mu.Unlock()
		if gate != nil {
			<-gate
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		spec := args[len(args)-1]
		if strings.HasPrefix(spec, "+refs/pull/") {
			g.prFetches = append(g.prFetches, spec)
			return execx.Result{}, nil
		}
		g.fetches = append(g.fetches, spec)
		if g.fetchErr != nil {
			return execx.Result{Code: 128}, &execx.ExitError{Cmd: c, Code: 128, Stderr: g.fetchErr.Error()}
		}
		return execx.Result{}, nil
	case slices.Contains(args, "rev-parse"):
		ref := strings.TrimSuffix(args[len(args)-1], "^{commit}")
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case strings.HasPrefix(ref, "refs/remotes/origin/"):
			return execx.Result{Stdout: []byte(cmp.Or(g.tip, lookBaseTip) + "\n")}, nil
		case g.missing[ref]:
			return execx.Result{Code: 1}, &execx.ExitError{Cmd: c, Code: 1}
		}
		return execx.Result{Stdout: []byte(ref + "\n")}, nil
	case slices.Contains(args, "rev-list"):
		g.mu.Lock()
		defer g.mu.Unlock()
		g.revLists++
		var out strings.Builder
		for _, c := range g.after {
			out.WriteString(c + "\n")
		}
		return execx.Result{Stdout: []byte(out.String())}, nil
	case slices.Contains(args, "merge-tree"):
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.mergeErr != nil {
			return execx.Result{Code: 128}, &execx.ExitError{Cmd: c, Code: 128, Stderr: g.mergeErr.Error()}
		}
		tree := strings.Repeat("e", 40)
		if len(g.conflicts) == 0 {
			return execx.Result{Stdout: []byte(tree + "\x00")}, nil
		}
		out := tree + "\x00" + strings.Join(g.conflicts, "\x00") + "\x00"
		return execx.Result{Code: 1, Stdout: []byte(out)}, &execx.ExitError{Cmd: c, Code: 1}
	}
	return execx.Result{}, errors.New("the look runs no git " + strings.Join(args, " "))
}

// fetchesOf are the fetches of bases made so far.
func (g *lookGit) fetchesOf() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.fetches)
}

// newLookGitRig is a lookRig whose look checks the merge with git (lookGit)
// in the clone the fake copies name.
func newLookGitRig(t *testing.T) (*lookRig, *lookGit) {
	t.Helper()
	git := &lookGit{missing: map[string]bool{}}
	r := newLookRig(t, func(d *Deps) {
		d.Git = gitx.New(&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: git.run}}})
	})
	r.copies.mu.Lock()
	r.copies.fix.clone = t.TempDir()
	r.copies.mu.Unlock()
	return r, git
}

// lookAndFetch runs a tick, lets the look's fetch it started land, and runs
// another, which checks the merge against the tip it recorded.
func (r *lookRig) lookAndFetch() {
	r.t.Helper()
	r.tick()
	r.e.waitBackground()
	r.tick()
}

// One fetch of a base serves every PR of the clone whose check waits for
// it: the look fetches once, and checks each PR's head against the tip it
// recorded at the next look; 30 minutes later every check is due again,
// and one more fetch serves them all.
func TestOneBaseFetchServesEveryPROfAClone(t *testing.T) {
	r, git := newLookGitRig(t)
	refs := []PRRef{shopPR}
	for n := 8; n <= 9; n++ {
		ref := PRRef{Repo: "example/shop", Number: n}
		r.handedOver(ref, strings.Repeat(string(rune('0'+n)), 40))
		refs = append(refs, ref)
	}
	gate := make(chan struct{}) // the fetch runs while every PR's check is due
	git.mu.Lock()
	git.gate = gate
	git.mu.Unlock()
	r.tick()
	close(gate)
	r.e.waitBackground()
	r.tick()
	if got := git.fetchesOf(); len(got) != 1 {
		t.Fatalf("%d base fetches (%v), want one for the clone and its base", len(got), got)
	}
	for _, ref := range refs {
		w, err := r.reg.PRWorkOf(r.ctx, ref.Repo, ref.Number)
		if err != nil {
			t.Fatal(err)
		}
		if c := w.Ledger.Conflict; c.Head != r.fixes.looks[ref].PR.HeadSHA || c.Unchecked || c.Tip != lookBaseTip {
			t.Errorf("PR #%d's conflict check = %+v", ref.Number, c)
		}
	}
	r.clock.Add(31 * time.Minute)
	r.lookAndFetch()
	if got := git.fetchesOf(); len(got) != 2 {
		t.Errorf("%d base fetches after 30 minutes (%v), want one more", len(got), got)
	}
}

// A failed fetch of the base leaves the head's merge unknown, never idle,
// and the look checks again 5 minutes later, as a failed read is tried
// again, not 30 minutes later.
func TestAFailedBaseCheckIsNeverIdleAndIsTriedAgainSoon(t *testing.T) {
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.fetchErr = errors.New("fatal: unable to access the remote")
	git.mu.Unlock()
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	git.mu.Lock()
	git.fetchErr = nil
	git.mu.Unlock()
	r.clock.Add(time.Minute)
	r.lookAndFetch()
	if n := len(git.fetchesOf()); n != 1 {
		t.Errorf("%d fetches a minute after the failed one, want none more", n)
	}
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	r.clock.Add(5 * time.Minute)
	r.lookAndFetch()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
}

// The look's fetch of the base runs off the factory's loop (V3): while it
// hangs on git, the tick that started it returns and answers its requests,
// and so does the next; the merge stays unchecked (unknown, never idle)
// until the fetch lands, and is checked at the look after it.
func TestTheLooksBaseFetchRunsOffTheLoop(t *testing.T) {
	r, git := newLookGitRig(t)
	gate := make(chan struct{})
	git.mu.Lock()
	git.gate = gate
	git.mu.Unlock()
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	ticked := func() {
		t.Helper()
		id, err := r.reg.EnqueueRequest(r.ctx, ReqFixOn, FixSwitchPayload{PRRef: shopPR})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			r.tick()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the tick waited for the look's fetch")
		}
		if q := r.request(id); q.State != store.RequestDone {
			t.Errorf("request %d is %s while the look's fetch runs, want answered", id, q.State)
		}
	}
	ticked()
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	r.clock.Add(time.Minute)
	ticked()
	r.wantOpen(fixwork.OpenUnknown, "the merge with master could not be checked")
	close(gate)
	r.e.waitBackground()
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
	if got := git.fetchesOf(); len(got) != 1 {
		t.Errorf("fetches = %v, want the one that hung", got)
	}
}

// The look checks the head against the base the PR merges into (its own
// base: a stacked PR's feature branch), never the default branch, and a
// conflict it finds there is an item of the head.
func TestTheLookChecksTheMergeWithThePRsOwnBase(t *testing.T) {
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.conflicts = []string{"app/models/offer.rb"}
	git.mu.Unlock()
	r.edit(shopPR, func(l *FixLook) { l.PR.BaseRef = new("feature") })
	r.lookAndFetch()
	if got := git.fetchesOf(); len(got) != 1 || !strings.HasSuffix(got[0], ":refs/remotes/origin/feature") {
		t.Errorf("fetches = %v, want the PR's own base alone", got)
	}
	if c := r.ledger().Conflict; c.Base != "feature" || !slices.Equal(c.Paths, []string{"app/models/offer.rb"}) || c.Tip != lookBaseTip {
		t.Errorf("conflict = %+v, want the conflict with feature at its tip", c)
	}
	r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 conflict with the base")
}

// The check needs the head's commit in the clone: one the clone lacks is
// fetched with the base, off the loop, into the look's ref of the PR, and
// a clone that has it fetches no head.
func TestTheLookFetchesAHeadTheCloneLacksForItsMergeCheck(t *testing.T) {
	r, git := newLookGitRig(t)
	git.mu.Lock()
	git.missing[headA] = true
	git.mu.Unlock()
	r.lookAndFetch()
	git.mu.Lock()
	got := slices.Clone(git.prFetches)
	git.mu.Unlock()
	if !slices.Equal(got, []string{"+refs/pull/7/head:refs/magnum/look/7"}) {
		t.Errorf("PR fetches = %v, want the head into the look's ref", got)
	}
	r2, git2 := newLookGitRig(t)
	r2.lookAndFetch()
	if len(git2.prFetches) != 0 {
		t.Errorf("PR fetches = %v with the head in the clone, want none", git2.prFetches)
	}
}
