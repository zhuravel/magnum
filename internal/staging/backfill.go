package staging

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
)

// The backfill: the resolved merges magnum's deploys pushed before the
// records existed have none, so Tend reads each env's once, in a full clone
// of the repository (Deps.FullClone, the main clone magnum's slots use),
// never in the treeless mirror: remerge-diff merges a merge's parents again,
// which needs every blob of the files they touch, and the mirror fetches
// none lazily in the hand-off. It fetches the env's branch into a ref of
// its own there (refs/magnum/staging/<env>, deleted after), lists its
// first-parent merges of the last backfillSince, at most backfillMax, whose
// committer is the bot (CommitIdentity) and whose message is a deploy's,
// and records each one whose remerge-diff is not empty, from the files the
// clone holds. The fetch holds the clone's fetch lock (Deps.FetchLock),
// the one the slots' fetches of the same clone take; while one of them
// holds it, the backfill waits only busyLockWait and tries again at the
// next check, its state unwritten. A merge whose resolution holds no line
// of its own leaves a closed record. The env's state file
// (resolutions/<env>.backfill.json) marks it read; a backfill that failed
// tries again after backfillRetry. One env per Tend.
//
// Its cost: the fetch brings into the full clone the objects of the env's
// branch it lacks (the PR branches merged into staging that the clone never
// fetched), once per env; each read is a local git command.

// The bounds of the backfill.
const (
	backfillSince  = 60 * 24 * time.Hour
	backfillMax    = 200
	backfillRetry  = time.Hour
	backfillSuffix = ".backfill.json"
	// backfillVersion is the state file's version.
	backfillVersion = 1
)

// backfillState is an env's backfill: when it ran, what it read and
// recorded, and why it failed ("" = it did not); busy, never written: it
// did not run, the clone's fetch lock being held (lockClone).
type backfillState struct {
	V        int       `json:"v"`
	At       time.Time `json:"at"`
	Since    time.Time `json:"since"`
	Merges   int       `json:"merges"`
	Resolved []string  `json:"resolved,omitempty"`
	Err      string    `json:"err,omitempty"`
	busy     bool
}

// errCloneBusy is lockClone's answer when the clone's fetch lock stayed
// held.
var errCloneBusy = errors.New("a fetch into the full clone holds its fetch lock")

// lockClone takes the full clone's fetch lock (Deps.FetchLock) for the
// backfill's fetch, waiting at most busyLockWait: Tend runs on the steps'
// goroutine, so a slot's fetch that holds the lock makes the backfill try
// again at the next check (errCloneBusy) instead of holding the deploys'
// steps. No FetchLock: no lock.
func (c *Client) lockClone(ctx context.Context, clone string) (func(), error) {
	if c.d.FetchLock == nil {
		return func() {}, nil
	}
	wait, cancel := context.WithTimeout(ctx, cmp.Or(c.busyLockWait, busyLockWait))
	defer cancel()
	unlock, err := c.d.FetchLock(wait, clone)
	switch {
	case err == nil:
		return unlock, nil
	case ctx.Err() == nil && wait.Err() != nil:
		return nil, errCloneBusy
	}
	return nil, err
}

// deployMessageRe is a deploy's merge message: "Merge branch '<ref>' into
// staging-<env>" or "Merge pull request #N into staging-<env>".
var deployMessageRe = regexp.MustCompile(`^Merge (?:branch '([^']+)'|pull request #([0-9]+)) into (staging-[a-z0-9-]+)$`)

// backfillRepo backfills repo's first env not backfilled yet (its state
// file absent, or a failure older than backfillRetry).
func (c *Client) backfillRepo(ctx context.Context, repo, dir string, rr *os.Root, g cleanGit) error {
	if c.d.FullClone == nil || c.d.Stagings == nil || c.d.CommitIdentity == nil {
		return nil
	}
	clone, ok := c.d.FullClone(repo)
	if !ok {
		return nil
	}
	now := c.d.Now()
	for _, e := range c.d.Stagings(repo) {
		if !envNameRe.MatchString(e.Name) || e.Branch != "staging-"+e.Name {
			continue
		}
		var prev backfillState
		if data, err := fsx.ReadRegularIn(rr, e.Name+backfillSuffix, maxRecord); err == nil && json.Unmarshal(data, &prev) == nil &&
			prev.V == backfillVersion && (prev.Err == "" || now.Sub(prev.At) < backfillRetry) {
			continue
		}
		st := c.backfillEnv(ctx, repo, dir, clone, rr, g, e)
		if st.busy {
			return nil // a slot fetches into the clone: the next check tries again
		}
		data, err := json.MarshalIndent(st, "", "  ")
		if err == nil {
			err = fsx.WriteFileAtomicIn(rr, e.Name+backfillSuffix, data, 0o600)
		}
		if st.Err != "" {
			err = errors.Join(err, fmt.Errorf("the backfill of %s: %s", e.Name, st.Err))
		}
		return err
	}
	return nil
}

// backfillEnv reads e's old merges in the full clone at clone and records
// the resolved ones.
func (c *Client) backfillEnv(ctx context.Context, repo, dir, clone string, rr *os.Root, g cleanGit, e Env) backfillState {
	now := c.d.Now()
	st := backfillState{V: backfillVersion, At: now, Since: now.Add(-backfillSince)}
	fail := func(what string, err error) backfillState {
		st.Err = what + ": " + gitReason(err)
		return st
	}
	name, email, err := c.d.CommitIdentity(ctx, repo)
	if err != nil {
		return fail("the bot's identity", err)
	}
	gitDir, err := g.cloneDir(ctx, clone, dir)
	if err != nil {
		return fail("the full clone", err)
	}
	env, err := c.gitEnv(repo)
	if err != nil {
		return fail("the fetch", err)
	}
	ref := "refs/magnum/staging/" + e.Name
	unlock, err := c.lockClone(ctx, clone)
	switch {
	case errors.Is(err, errCloneBusy):
		st.busy = true
		return st
	case err != nil:
		return fail("the full clone's fetch lock", err)
	}
	defer func() {
		if err := g.cloneDropRef(context.WithoutCancel(ctx), gitDir, dir, ref); err != nil {
			c.d.Log.Warn("staging: the backfill's ref not deleted", "repo", repo, "ref", ref, "err", errLine(err))
		}
	}()
	err = g.cloneFetch(ctx, gitDir, dir, repo, env, e.Branch, ref)
	unlock()
	if err != nil {
		return fail("the fetch of "+e.Branch, err)
	}
	merges, err := g.cloneMerges(ctx, gitDir, dir, ref, st.Since, backfillMax)
	if err != nil {
		return fail("the merges of "+e.Branch, err)
	}
	st.Merges = len(merges)
	for _, m := range merges {
		msg := deployMessageRe.FindStringSubmatch(m.Subject)
		if m.Name != name || m.Email != email || len(m.Parents) != 2 || msg == nil || msg[3] != e.Branch {
			continue
		}
		if _, err := rr.Lstat(recordName(e.Name, m.SHA)); err == nil {
			continue
		}
		paths, err := g.cloneRemerged(ctx, gitDir, dir, m.SHA)
		if err != nil {
			return fail("the remerge-diff of "+short(m.SHA), err)
		}
		if len(paths) == 0 {
			continue // a clean merge: nothing of the resolution's own
		}
		read := func(rev, path string) (blob, error) { return g.cloneBlob(ctx, gitDir, dir, rev, path) }
		rec, err := recordOf(read, repo, e, m.SHA, m.Parents[0], m.Parents[1], paths)
		if err != nil {
			return fail("the files of "+short(m.SHA), err)
		}
		rec.Backfilled, rec.At, rec.HeadRef = true, now, msg[1]
		rec.PR = c.backfilledPR(ctx, repo, msg[1], msg[2], m.Parents[1])
		if rec.State != recClosed {
			if err := c.underMirror(ctx, dir, func() error {
				rec.Others, rec.OthersUnknown = c.othersOf(ctx, dir, env, repo, e, rec.PR, rec.paths())
				return nil
			}); err != nil {
				return fail("the other PRs of "+short(m.SHA), err) // the env is read again after backfillRetry
			}
		}
		if err := writeRecord(rr, rec); err != nil {
			return fail("the record of "+short(m.SHA), err)
		}
		st.Resolved = append(st.Resolved, m.SHA)
		c.d.Log.Info("staging: an old resolved merge recorded", "repo", repo, "env", e.Name, "merge", short(m.SHA), "pr", rec.PR,
			"paths", len(rec.Paths), "state", rec.State)
	}
	return st
}

// backfilledPR is the PR a backfilled merge deployed: the number its
// message names, else FindPR's for its head branch and head; 0 when
// neither tells.
func (c *Client) backfilledPR(ctx context.Context, repo, branch, number, head string) int {
	if n, err := strconv.Atoi(number); err == nil && n > 0 {
		return n
	}
	if c.d.FindPR == nil || !validBranch(branch) {
		return 0
	}
	n, err := c.d.FindPR(ctx, repo, branch, head)
	if err != nil {
		c.d.Log.Info("staging: a backfilled merge's PR not found", "repo", repo, "branch", branch, "err", errLine(err))
		return 0
	}
	return max(n, 0)
}
