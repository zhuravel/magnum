package factory

// The look's check of a PR's head against its base (DECISIONS "The
// factory's open verdict"; the port of the engine's openConflictCheck,
// with its fetch off the loop). The check is due every openConflictEvery,
// whenever the head or the base moved, and openReadRetry after one that
// failed. The base is fetched off the factory's loop, one fetch per clone
// at a time, into the clone the PR's fix works from (Copies.FixClone, the
// main clone of its fix copies or its per-PR checkout), its tip recorded
// (lookFetch); the merge is checked at a later tick against that recorded
// tip through gitx (merge-tree: no ref, index or work tree written), on a
// fetch that started once the check was due. Until such a fetch lands,
// the merge of a head or a base the look has not checked is unchecked: no
// conflict item, and the verdict is never idle (an earlier check of the
// same head and base stands while its next fetch runs). A check that fails
// leaves the merge unchecked too, and is tried again openReadRetry later.
// A PR nothing can check (no git, no clone, a base name a shell would read)
// has no conflict item and is not unknown for it.
//
// The check needs the head's commit in the clone: magnum's review fetched
// it there for a clone magnum's slots share, and the factory's claim of the
// PR fetched it into its fix ref. Where the clone lacks it, the fetch off
// the loop fetches the PR's head too, into refs/magnum/look/<number>
// (lookRef), which each such fetch moves; it fetches nothing else.

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// lookFetchFor bounds the look's fetch of a base (and of a PR's head) off
// the loop, unless a test shortens it (Engine.lookFetch; P3-4 of T4d.1's
// review).
const lookFetchFor = 2 * time.Minute

// lookFetchBound is the bound of the look's fetch: lookFetchFor, or the
// engine's lookFetch when a test set one.
func (e *Engine) lookFetchBound() time.Duration { return cmp.Or(e.lookFetch, lookFetchFor) }

// lookRef is the ref the look fetches PR number's head into when the
// clone lacks the head's commit.
func lookRef(number int) string { return "refs/magnum/look/" + strconv.Itoa(number) }

// lookState is the look's work off the loop, guarded by mu: the clones a
// fetch runs in (running), the last fetch of each base that landed, by
// lookKey (fetches), and the checks that wait for a fetch, by PR work id
// (waits).
type lookState struct {
	mu      sync.Mutex
	running map[string]bool
	fetches map[string]lookFetch
	waits   map[int64]lookWait
}

// lookFetch is a fetch of a base into a clone: when it started and landed,
// the base's tip it recorded, and its error.
type lookFetch struct {
	started, landed time.Time
	tip             string
	err             error
}

// lookWait is a check of PR number's head against base in clone that waits
// for a fetch that started at since or later.
type lookWait struct {
	head, base, clone string
	number            int
	since             time.Time
}

// lookKey is the key of a base's fetch into a clone.
func lookKey(clone, base string) string { return clone + "\x00" + base }

// openConflictCheck is the step's check of its PR's head against the tip
// of the base it merges into (its own base ref: a stacked PR's feature
// branch), when due (this file's doc).
func (e *Engine) openConflictCheck(ctx context.Context, s *lookStep) {
	w, pr, l, now := s.c.in.w, s.f.PR, &s.l, s.f.Now
	base := cmp.Or(store.Deref(pr.BaseRef), s.c.look.Repo.DefaultBranch)
	wait, waiting := e.lookWaitOf(w.ID, pr.HeadSHA, base)
	if !waiting {
		every := openConflictEvery
		if l.Conflict.Unchecked {
			every = openReadRetry
		}
		if c := l.Conflict; c.Head == pr.HeadSHA && c.Base == base && now.Sub(c.At) < every {
			return
		}
	}
	next := fixwork.LedgerConflict{Head: pr.HeadSHA, Base: base, At: now}
	clone := e.lookClone(ctx, s)
	if e.d.Git == nil || clone == "" || !gitx.ShellSafeRef(base) { // nothing can check it: no conflict, and not unknown
		e.dropLookWait(w.ID)
		l.Conflict = next
		return
	}
	// The engine's baseConflict refuses a PR whose base magnum's poll has not
	// written yet ("its base branch is not known yet"), and its look keeps the
	// merge unchecked (P3-5 of T4d.1's review): no check against the default
	// branch, no fetch for it, tried again openReadRetry later.
	if store.Deref(pr.BaseRef) == "" {
		e.dropLookWait(w.ID)
		next.Unchecked = true
		l.Conflict = next
		return
	}
	if !waiting || wait.clone != clone {
		wait = lookWait{head: pr.HeadSHA, base: base, clone: clone, number: w.Number, since: now}
		e.setLookWait(w.ID, wait)
	}
	if f, ok := e.lookFetched(clone, base, wait.since); ok {
		e.dropLookWait(w.ID)
		if f.err != nil {
			next.Unchecked = true
		} else if c, err := mergeConflictsAt(ctx, e.d.Git, clone, pr.HeadSHA, base, f.tip); err != nil { // fix_base.go
			next.Unchecked = true
		} else {
			next.Tip, next.Paths = f.tip, c.Paths
		}
		l.Conflict = next
		return
	}
	e.startLookFetch(clone, base)
	if c := l.Conflict; c.Head != pr.HeadSHA || c.Base != base { // until a fetch of its base lands, a new head's merge is unchecked
		next.Unchecked = true
		l.Conflict = next
	}
}

// lookClone is the clone the step's PR's fix works from (Copies.FixClone);
// "" for none yet (the next fix's claim clones it, never the look) or no
// copies.
func (e *Engine) lookClone(ctx context.Context, s *lookStep) string {
	if e.d.Copies == nil {
		return ""
	}
	clone, err := e.d.Copies.FixClone(ctx, s.c.in.w)
	if _, wait := errors.AsType[noCopy](err); wait { // none yet: the next fix's claim clones it
		return ""
	}
	if err != nil {
		e.log.Info("fix lane: the look: no clone to check the PR's merge in", "work", s.c.in.w.ID, "err", err)
		return ""
	}
	return clone
}

// lookWaitOf is PR work id's check that waits for a fetch, when it is one of
// head and base.
func (e *Engine) lookWaitOf(id int64, head, base string) (lookWait, bool) {
	e.look.mu.Lock()
	defer e.look.mu.Unlock()
	wt, ok := e.look.waits[id]
	return wt, ok && wt.head == head && wt.base == base
}

// setLookWait records PR work id's check that waits for a fetch.
func (e *Engine) setLookWait(id int64, wt lookWait) {
	e.look.mu.Lock()
	defer e.look.mu.Unlock()
	if e.look.waits == nil {
		e.look.waits = map[int64]lookWait{}
	}
	e.look.waits[id] = wt
}

// dropLookWait ends PR work id's wait for a fetch.
func (e *Engine) dropLookWait(id int64) {
	e.look.mu.Lock()
	defer e.look.mu.Unlock()
	delete(e.look.waits, id)
}

// lookFetched is the last fetch of base into clone that landed, when it
// started at since or later (ok).
func (e *Engine) lookFetched(clone, base string, since time.Time) (lookFetch, bool) {
	e.look.mu.Lock()
	defer e.look.mu.Unlock()
	f, ok := e.look.fetches[lookKey(clone, base)]
	return f, ok && !f.landed.IsZero() && !f.started.Before(since)
}

// startLookFetch starts, off the loop, a fetch of base into clone, unless
// one runs in the clone (one at a time per clone: the next look starts the
// next once it ended). After the base it fetches the head of each PR whose
// check waits on that clone and base, when the clone lacks the head's
// commit (lookRef), and records the base's tip (lookFetch).
func (e *Engine) startLookFetch(clone, base string) {
	e.look.mu.Lock()
	if e.look.running[clone] {
		e.look.mu.Unlock()
		return
	}
	if e.look.running == nil {
		e.look.running = map[string]bool{}
	}
	e.look.running[clone] = true
	heads := map[int]string{}
	for _, wt := range e.look.waits {
		if wt.clone == clone && wt.base == base {
			heads[wt.number] = wt.head
		}
	}
	e.look.mu.Unlock()
	started := e.now()
	e.goBackground("the look's fetch of "+base, func(ctx context.Context) {
		f := lookFetch{started: started}
		f.tip, f.err = e.lookFetchBase(ctx, clone, base, heads)
		f.landed = e.now()
		e.look.mu.Lock()
		if e.look.fetches == nil {
			e.look.fetches = map[string]lookFetch{}
		}
		e.look.fetches[lookKey(clone, base)] = f
		delete(e.look.running, clone)
		e.look.mu.Unlock()
		e.Kick() // the next tick checks the merges that waited for it
	})
}

// lookFetchBase fetches base into clone within lookFetchFor and reads its
// tip (fetchBaseTip, fix_base.go: the fix lane's one fetch of a base, the
// merge of the parent's too), then fetches, within lookFetchFor again, the
// heads (by PR number) the clone lacks (lookRef). A head that cannot be
// fetched is no error here: its check fails at the merge, and is tried
// again.
func (e *Engine) lookFetchBase(ctx context.Context, clone, base string, heads map[int]string) (string, error) {
	git := e.d.Git
	tip, err := fetchBaseTip(ctx, git, clone, clone, base, e.lookFetchBound())
	if err != nil {
		e.log.Info("fix lane: the look: the base's fetch failed; the merge stays unchecked and is checked again soon", "base", base, "err", err)
		return "", err
	}
	fctx, cancel := context.WithTimeout(ctx, e.lookFetchBound())
	defer cancel()
	for number, head := range heads {
		if _, err := git.RevParse(fctx, clone, head); errors.Is(err, gitx.ErrNoSuchRef) {
			if _, err := git.FetchPRInto(fctx, clone, number, lookRef(number)); err != nil {
				e.log.Info("fix lane: the look: fetch a PR's head for its merge check", "pr", number, "err", err)
			}
		}
	}
	return tip, nil
}
