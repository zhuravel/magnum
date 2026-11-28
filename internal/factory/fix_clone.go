package factory

// A fix claim clones a watched repository with no clone (DECISIONS "A fix
// claim clones a watched repository with no clone"). The per-PR checkout of
// a repository a [[watch]] covers is added from the clone under the watch's
// clone_root, which magnum's review makes when it first reviews a PR there;
// in a repository of the watch's manual_repos magnum reviews nothing by
// itself, so a fix loop there waited for a clone that never came. The fix
// claim now makes it (copySet.cloneFix), off the loop as the rest of the
// claim: slots' clone step (TryClone), the one magnum's review runs, under
// the path's lock both daemons take, which the claim never waits on (a clone
// another step runs now is a wait). The look never clones: FixClone answers
// a repository with no clone as a wait, as before. While the claim clones,
// or waits for another step's clone, the loop that waits to start says so
// (fixwork.StartWaitClone; the claim's words name the repository, the path
// and who clones it); a clone that fails or a folder at the path that is no
// clone of the repository ends the loop needing you (cloneEnd), naming the
// path and the error. A clone that fails on the network (cloneNetwork: git's
// answer of a network that cannot reach GitHub or cut the transfer short,
// or a server error of GitHub's) is tried again by the next claims after
// the claim's backoff, up to cloneTries within cloneSpan (cloneRetry), the
// loop waiting to start for the clone meanwhile, before it ends needing you
// naming the tries (the operator's call on P3-5 of manualclone's review).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/textx"
)

// CloneBy is who the factory's clone steps are in a clone's lock
// (slots.Deps.CloneBy of the copies' slot manager), as a clone step that
// finds the lock held names its holder: "the factory clones example/shop
// into … now".
const CloneBy = "the factory"

// cloneTarget is where the main clone of a watched repository with no clone
// yet goes (fixPlaceOf): the watch whose clone_root holds it and the path
// (slots.MainClonePath).
type cloneTarget struct {
	watch config.Watch
	path  string
}

// cloneFailed is a fix claim's clone that failed: git's clone (no access,
// no network, its limit), or slots' refusal of the folder at its path
// (slots.CloneRefusal: no clone of the repository, which is left as it
// is). It is no wait, but for the network's failures while their tries
// last (cloneRetry): the loop ends needing you (cloneEnd). tries is how
// many tries in a row failed on the network when they are spent (0: a
// failure that is no network's, which ends at once).
type cloneFailed struct {
	repo, path string
	err        error
	tries      int
}

// Error names the repository, the path and the clone's error, or the
// refusal's words (which name the path) and its fix; once the tries on
// the network are spent, how many failed and git's last line.
func (f cloneFailed) Error() string {
	if r, ok := errors.AsType[*slots.CloneRefusal](f.err); ok {
		return fmt.Sprintf("the factory cannot clone %s for its fix: %s; %s", f.repo, r.What, r.Fix)
	}
	if _, line := cloneNetwork(f.err); f.tries > 0 && line != "" {
		return fmt.Sprintf("the factory could not clone %s into %s for its fix: %s failed on the network; the last: %s", f.repo, f.path,
			textx.Count(f.tries, "try", "tries"), line)
	}
	return fmt.Sprintf("the factory could not clone %s into %s for its fix: %s", f.repo, f.path, strings.TrimPrefix(f.err.Error(), "slots: "))
}

func (f cloneFailed) Unwrap() error { return f.err }

// The tries of a fix claim's clone that fails on the network (cloneRetry):
// at most cloneTries in a row, the next one after the claim's backoff
// (claimBackoff: 1, 2, 4, then 5 minutes, 12 minutes of waits for five
// tries that fail at once), and none that would begin more than cloneSpan
// after the first of them began. The last try then ends, within gitx's
// clone limit (30 minutes), less than startLimit's hour after the loop's
// start: its start trouble never raises while the tries still run.
const (
	cloneTries = 5
	cloneSpan  = 20 * time.Minute
)

// cloneCuts are git's words for a transfer the network cut short, which
// github.NetworkCause does not name (what a remote that cannot be reached
// prints): the clone's own patterns, never the engine's identity checks or
// its infrastructure pause.
var cloneCuts = []string{
	"early eof",
	"the remote end hung up unexpectedly",
	"rpc failed",
	"transfer closed with outstanding read data remaining",
	"unexpected disconnect while reading sideband packet",
}

// cloneServerErrors are GitHub's server errors as git over https prints
// them ("The requested URL returned error: 502"); a 401, 403 or 404 there
// is GitHub's answer about the login or the repository, never the
// network's, and "unable to access", which git prints before either kind,
// counts for nothing alone.
var cloneServerErrors = []string{
	"the requested url returned error: 500",
	"the requested url returned error: 502",
	"the requested url returned error: 503",
	"the requested url returned error: 504",
}

// cloneNetwork is the network's cause of err, a fix claim's clone that
// failed, and git's last line ("" for none): git's answer alone
// (execx.ExitError's stderr, never the command line, which names the URL
// and the path), read with fixed, case-insensitive patterns:
// github.NetworkCause (DNS, timeouts, refused or reset connections, an
// unreachable network or server, TLS), then git's cuts of a transfer
// (cloneCuts, "transfer cut") and GitHub's server errors (cloneServerErrors,
// "GitHub server error"). The clone's own limit (gitx's 30 minutes) and an
// ended context are no answer of git's (execx.RunError): never the
// network's, as another try would take as long again; nor is slots'
// refusal of the folder.
func cloneNetwork(err error) (cause, line string) {
	if _, refused := errors.AsType[*slots.CloneRefusal](err); refused {
		return "", ""
	}
	ee, ok := errors.AsType[*execx.ExitError](err)
	if !ok {
		return "", ""
	}
	low := strings.ToLower(ee.Stderr)
	cause = github.NetworkCause(ee.Stderr)
	switch {
	case cause != "":
	case slices.ContainsFunc(cloneCuts, func(p string) bool { return strings.Contains(low, p) }):
		cause = "transfer cut"
	case slices.ContainsFunc(cloneServerErrors, func(p string) bool { return strings.Contains(low, p) }):
		cause = "GitHub server error"
	default:
		return "", ""
	}
	return cause, gitLastLine(ee.Stderr)
}

// gitLastLine is the last "fatal:" line of git's stderr, its label cut
// (else its last line that is not blank), clipped.
func gitLastLine(stderr string) string {
	fatal, last := "", ""
	for l := range strings.Lines(stderr) {
		l = strings.TrimSpace(l)
		if rest, ok := strings.CutPrefix(l, "fatal: "); ok {
			fatal = rest
		}
		if l != "" {
			last = l
		}
	}
	return textx.Clip(cmp.Or(fatal, last), 200)
}

// cloneNote is what a fix claim tells its run about the clone it makes
// (withCloneNote): cloning, its words when it starts to clone; made, once
// the clone is made.
type cloneNote struct {
	cloning func(what string)
	made    func()
}

// cloneNoteKey is the context key of a fix claim's note of the clone it
// makes (withCloneNote).
type cloneNoteKey struct{}

// withCloneNote is ctx carrying the note of a fix claim's clone: cloning,
// which the claim calls with its words when it starts to clone its
// repository (noteClone), and made, once the clone is made (noteCloned):
// the engine's claim run keeps them for the loop's wait and its count of
// the clone's tries on the network.
func withCloneNote(ctx context.Context, cloning func(what string), made func()) context.Context {
	return context.WithValue(ctx, cloneNoteKey{}, cloneNote{cloning: cloning, made: made})
}

// noteClone tells the claim's run, when ctx carries its note, that the
// claim clones now, in what words.
func noteClone(ctx context.Context, what string) {
	if note, _ := ctx.Value(cloneNoteKey{}).(cloneNote); note.cloning != nil {
		note.cloning(what)
	}
}

// noteCloned tells the claim's run, when ctx carries its note, that the
// claim made its clone.
func noteCloned(ctx context.Context) {
	if note, _ := ctx.Value(cloneNoteKey{}).(cloneNote); note.made != nil {
		note.made()
	}
}

// cloneFix makes the main clone of PR work w's repository at to, which it
// has none of, and returns where the fix works then (fixPlaceOf): slots'
// clone step, which never waits on another's lock. Another clone step that
// clones there now is a wait (noCopy, the clone's: "no clone of
// example/shop yet: magnum clones it into … now"); a claim a release or a
// stop cut ends with its context; any other failure is cloneFailed.
func (c *copySet) cloneFix(ctx context.Context, w registry.PRWork, to cloneTarget) (fixPlace, error) {
	noteClone(ctx, fmt.Sprintf("no clone of %s yet: the factory clones it into %s", w.Repo, to.path))
	err := c.slots.TryClone(ctx, to.watch, w.Repo, to.path)
	if busy, ok := errors.AsType[*slots.CloneBusy](err); ok {
		return fixPlace{}, noCopy{what: fmt.Sprintf("no clone of %s yet: %s clones it into %s now", w.Repo, cmp.Or(busy.By, "another clone step"),
			to.path), clone: &to}
	}
	if err != nil {
		if ctx.Err() != nil {
			return fixPlace{}, fmt.Errorf("clone %s into %s: %w", w.Repo, to.path, ctx.Err())
		}
		return fixPlace{}, cloneFailed{repo: w.Repo, path: to.path, err: err}
	}
	noteCloned(ctx) // the count of the clone's tries on the network ends (cloneRetry)
	place, err := c.fixPlaceOf(ctx, w)
	if nc, ok := errors.AsType[noCopy](err); ok && nc.clone != nil {
		return fixPlace{}, cloneFailed{repo: w.Repo, path: to.path,
			err: fmt.Errorf("the clone made at %s is not found as the clone of %s under clone_root %s", to.path, w.Repo, slots.CloneRoot(to.watch))}
	}
	return place, err
}

// cloneEnd ends PR work w's loop, whose claim could not clone its
// repository (f), needing you: the failure's end (fix.failed, the loop's
// attention raised on magnum's row, or kept in a manual repository, and an
// alert), its words naming the path and the clone's error. A CI fix whose
// turn never went out does not count (ciUnstarted).
func (e *Engine) cloneEnd(ctx context.Context, w registry.PRWork, f cloneFailed) {
	e.ciUnstarted(ctx, w)
	e.endFixLoop(ctx, w, loopEnding{kind: "fix.failed", cause: causeFailed, msg: f.Error()})
}

// cloneNet is the count of a fix's clone's tries that failed on the network
// in a row (cloneRetry), in memory beside the claim's wait (claimRun.net,
// claimWait.net), apart from the claim's own count of its waits
// (claimWait.tries): fails, and when the first of them began. A wait of
// another kind between two of them (another step's clone, no checkout
// free) keeps it (waitAfter), a clone that is made ends it (the claim's
// noteCloned), and a release of the work drops it with the claim's wait; a
// restart of the factory starts it again.
type cloneNet struct {
	fails int
	first time.Time
}

// fixClaimWait is the wait after run, a fix claim that ended with an
// error: a wait that costs nothing (claimWaitWhat: waitAfter), or a clone
// that failed on the network while its tries last (cloneRetry); else nil
// and the error the loop ends on (run's, or the clone's failure naming its
// tries).
func (e *Engine) fixClaimWait(run *claimRun) (*claimWait, error) {
	if f, ok := errors.AsType[cloneFailed](run.err); ok {
		if cause, _ := cloneNetwork(f.err); cause != "" {
			return e.cloneRetry(run, f)
		}
	}
	if what := claimWaitWhat(run.err); what != "" {
		return e.waitAfter(run, what), nil
	}
	return nil, run.err
}

// cloneRetry is the wait after run, a fix claim whose clone failed on the
// network (f), while the tries last: fewer than cloneTries of them failed
// in a row, and the next claim, after the claim's backoff (claimBackoff),
// begins no more than cloneSpan after the first of them did. The wait is
// the clone's (a noCopy of it: the loop waits to start for the clone,
// fixwork.StartWaitClone, whose fixed words the PR's status comment says),
// in the factory's own words, which name the try, the network's cause,
// git's last line and the next try: "no clone of example/shop yet: try 2 of
// 5 failed on the network (DNS lookup failed: …); the next try at 14:05".
// Once the tries are spent: nil, and f naming how many failed (cloneEnd).
// Each try is a claim of its own, which takes the clone's lock and leaves
// nothing at the path when it fails (slots' cloneInto); none waits with the
// lock held.
func (e *Engine) cloneRetry(run *claimRun, f cloneFailed) (*claimWait, error) {
	net := run.net
	if net.fails == 0 {
		net.first = run.started
	}
	net.fails++
	f.tries = net.fails
	now, tries := e.now(), run.tries+1
	next := now.Add(claimBackoff(tries))
	if net.fails >= cloneTries || next.Sub(net.first) > cloneSpan {
		return nil, f
	}
	cause, line := cloneNetwork(f.err)
	what := fmt.Sprintf("no clone of %s yet: try %d of %d failed on the network (%s: %s); the next try at %s", f.repo, net.fails, cloneTries,
		cause, line, fixwork.WaitClock(next, now))
	return &claimWait{what: what, clone: true, tries: tries, next: next, net: net, err: noCopy{what: what, clone: &cloneTarget{path: f.path}}}, nil
}

// cloneWhat is the clone PR work w's claim makes or waits for, in its
// words ("no clone of example/shop yet: the factory clones it into …");
// "" when it neither clones nor waits for a clone. A claim the engine still
// keeps is read whether its goroutine runs or ended since, as
// claimWaitKind reads it.
func (e *Engine) cloneWhat(w registry.PRWork) string {
	e.claimMu.Lock()
	defer e.claimMu.Unlock()
	run, wait := e.fixClaims[w.ID], e.fixWaits[w.ID]
	switch {
	case run != nil:
		if what := run.cloning.Load(); what != nil {
			return *what
		}
		if run.waitClone {
			return run.waitWhat
		}
	case wait != nil && wait.clone:
		return wait.what
	}
	return ""
}
