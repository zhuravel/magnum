package factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/scrub"
)

// gitCloneErr is git's clone of the shop failing with stderr, as gitx
// returns it through slots' clone step: git's answer (execx.ExitError,
// exit 128) under gitx's words.
func gitCloneErr(stderr string) error {
	url := gitx.GitHubHTTPSURL("example", "shop")
	return fmt.Errorf("gitx: clone %s: %w", url, &execx.ExitError{Cmd: execx.Cmd{Name: "git",
		Args: []string{"clone", "--quiet", "--", url, "/clones/.magnum-cloning/shop"}}, Code: 128, Stderr: stderr})
}

// shopCloneFails is the real copies' answer of a fix claim whose clone of
// the shop into /clones/shop failed with err.
func shopCloneFails(err error) cloneFailed {
	return cloneFailed{repo: "example/shop", path: "/clones/shop", err: err}
}

// What git prints when it cannot reach GitHub over https (DNS).
const (
	dnsLine = "unable to access 'https://github.com/example/shop.git/': Could not resolve host: github.com"
	dnsFail = "fatal: " + dnsLine + "\n"
)

// cloneLoop is the settle rig with `magnum fix` asked on your own PR of a
// manual repository (a colleague's thread waits for an answer), whose
// loop's claims answer err, and the loop's PR work.
func cloneLoop(t *testing.T, err error) (*settleRig, int64) {
	t.Helper()
	r := newSettleRig(t)
	r.manual(nil)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.refusesIneligible()
	r.threads.set(7, r.colleaguesMinor())
	r.failingClaimsWith(err)
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	return r, w.ID
}

// tryWords are the words of a fix's wait after try n of the shop's clone
// failed on the network for cause (git's last line, line) at now, the next
// try after backoff, in the code's own clock words (fixwork.WaitClock).
func tryWords(n int, cause, line string, now time.Time, backoff time.Duration) string {
	return fmt.Sprintf("no clone of example/shop yet: try %d of %d failed on the network (%s: %s); the next try at %s", n, cloneTries, cause,
		line, fixwork.WaitClock(now.Add(backoff), now))
}

// A clone that fails on the network is tried again (P3-5 of manualclone's
// review, the operator's call; MF1): git's answer of a network that cannot
// reach GitHub over https or SSH, a transfer it cut short ("early EOF"), or
// a server error of GitHub's is no end but a wait of the clone: the loop
// keeps waiting to start for the clone (fixwork.StartWaitClone, the status
// comment's fixed words), the claim's wait names the try, the network's
// cause, git's last "fatal:" line and the next try, nothing ends or needs
// you, and the next claim, after the claim's backoff, clones and starts the
// turn. Mutant: no retry (the loop ends needing you at the first failure).
func TestAFixClaimsCloneTheNetworkFailedIsTriedAgainAndTheTurnStarts(t *testing.T) {
	for name, c := range map[string]struct{ stderr, cause, line string }{
		"DNS over https": {dnsFail, "DNS lookup failed", dnsLine},
		"DNS over SSH": {"ssh: Could not resolve hostname github.com: nodename nor servname provided, or not known\n" +
			"fatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.\n",
			"DNS lookup failed", "Could not read from remote repository."},
		"early EOF": {"fatal: early EOF\nfatal: fetch-pack: invalid index-pack output\n", "transfer cut", "fetch-pack: invalid index-pack output"},
		"GitHub's 502": {"fatal: unable to access 'https://github.com/example/shop.git/': The requested URL returned error: 502\n",
			"GitHub server error", "unable to access 'https://github.com/example/shop.git/': The requested URL returned error: 502"},
	} {
		t.Run(name, func(t *testing.T) {
			r, id := cloneLoop(t, shopCloneFails(gitCloneErr(c.stderr)))
			r.fixTick()
			want := tryWords(1, c.cause, c.line, r.clock.Now(), time.Minute)
			if got := r.work(id); got.Phase != registry.PRWorkFixing || len(r.events(0, "fix.failed")) != 0 {
				t.Fatalf("the loop is %s (fix.failed %+v) after a clone the network failed, want it waiting to start", got.Phase,
					r.events(0, "fix.failed"))
			}
			if why, _ := r.startWaitOf(id); why != fixwork.StartWaitClone {
				t.Fatalf("the loop waits to start for %q, want the clone", why)
			}
			if evs := r.eventsWith("fix.waits", scrub.Text(want)); len(evs) != 1 {
				t.Fatalf("fix.waits %+v, want one saying %q", r.events(0, "fix.waits"), want)
			}
			r.failingClaimsWith(nil)
			r.clock.Add(time.Minute)
			r.fixTick()
			if n := len(r.rt.fixerStarts()); n != 1 || r.copies.fixClaims() != 2 {
				t.Fatalf("%d fixer starts after %d claims, want the turn after the second", n, r.copies.fixClaims())
			}
		})
	}
}

// The tries end (MF3, MF4): a clone that keeps failing on the network ends
// the loop needing you at its fifth failure, naming how many tries failed
// and git's last line; the waits between the tries follow the claim's
// backoff (1, 2, 4, then 5 minutes), 12 minutes in all, within cloneSpan, so
// the count alone ends them here. A new loop's claim counts from 1 again
// (the end released the work). Mutant: an endless retry (no count: the
// loop still waits after the fifth).
func TestAFixClaimsCloneThatKeepsFailingOnTheNetworkEndsNeedingYouNamingTheTries(t *testing.T) {
	r, id := cloneLoop(t, shopCloneFails(gitCloneErr(dnsFail)))
	for try, backoff := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute} {
		r.fixTick()
		if got := r.work(id); got.Phase != registry.PRWorkFixing {
			t.Fatalf("try %d: the loop is %s, want it waiting to start", try+1, got.Phase)
		}
		if want := tryWords(try+1, "DNS lookup failed", dnsLine, r.clock.Now(), backoff); len(r.eventsWith("fix.waits", scrub.Text(want))) != 1 {
			t.Fatalf("try %d: fix.waits %+v, want %q", try+1, r.events(0, "fix.waits"), want)
		}
		r.clock.Add(backoff)
	}
	r.fixTick()
	const want = "the factory could not clone example/shop into /clones/shop for its fix: 5 tries failed on the network; the last: " + dnsLine
	got := r.work(id)
	if a := r.loop(id).Attention; got.Phase != registry.PRWorkHeld || a == nil || a.Why != want {
		t.Fatalf("after the fifth failure the loop is %s, its attention %+v: want it held for you, naming %q", got.Phase, a, want)
	}
	if evs := r.eventsWith("fix.failed", scrub.Text(want)); len(evs) != 1 {
		t.Errorf("fix.failed %+v, want the end's", r.events(0, "fix.failed"))
	}
	if evs := r.eventsWith("alert", scrub.Text("example/shop#7"+fixNeedsYouWords+want)); len(evs) != 1 {
		t.Errorf("alerts %+v, want the end's, which needs you", r.events(0, "alert"))
	}
	if n := r.copies.fixClaims(); n != cloneTries {
		t.Errorf("%d claims, want %d", n, cloneTries)
	}
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixer starts, want none", n)
	}
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix after the end: %s %q", q.State, q.Result)
	}
	r.fixTick()
	if want := tryWords(1, "DNS lookup failed", dnsLine, r.clock.Now(), time.Minute); len(r.eventsWith("fix.waits", scrub.Text(want))) != 1 {
		t.Fatalf("fix.waits %+v, want the new loop's first try counted from 1 (%q)", r.events(0, "fix.waits"), want)
	}
}

// The count is the clone's own (MF3): a wait of another kind between two
// failures on the network (here magnum's clone of the path, the lock's
// wait, whose claim clones nothing) does not reset it, and the claim's
// backoff goes on over it. Mutant: the count reset by the other wait.
func TestAWaitBetweenTwoFailuresOnTheNetworkKeepsTheClonesCount(t *testing.T) {
	r, id := cloneLoop(t, shopCloneFails(gitCloneErr(dnsFail)))
	r.fixTick()
	r.clock.Add(time.Minute)
	r.failingClaimsWith(noCopy{what: "no clone of example/shop yet: magnum clones it into /clones/shop now", clone: &cloneTarget{path: "/clones/shop"}})
	r.fixTick()
	if why, _ := r.startWaitOf(id); why != fixwork.StartWaitClone {
		t.Fatalf("the loop waits to start for %q, want the clone", why)
	}
	r.clock.Add(2 * time.Minute)
	r.failingClaimsWith(shopCloneFails(gitCloneErr(dnsFail)))
	r.fixTick()
	if got := r.work(id); got.Phase != registry.PRWorkFixing {
		t.Fatalf("the loop is %s, want it waiting to start", got.Phase)
	}
	if want := tryWords(2, "DNS lookup failed", dnsLine, r.clock.Now(), 4*time.Minute); len(r.eventsWith("fix.waits", scrub.Text(want))) != 1 {
		t.Fatalf("fix.waits %+v, want the second failure counted as the second try (%q)", r.events(0, "fix.waits"), want)
	}
}

// The tries span at most cloneSpan (MF3): a try that would begin more than
// 20 minutes after the first failed one began is not made, so the tries
// end within startLimit's hour even when they run long (a transfer cut late
// in a big clone) or the claims come late; the end names how many failed.
// Mutant: no span (the loop still waits after the third failure).
func TestAFixClaimsCloneTriesOnTheNetworkEndWithinTheirSpan(t *testing.T) {
	r, id := cloneLoop(t, shopCloneFails(gitCloneErr(dnsFail)))
	r.fixTick()
	r.clock.Add(9 * time.Minute) // the try ran long
	r.fixTick()
	if got := r.work(id); got.Phase != registry.PRWorkFixing {
		t.Fatalf("the loop is %s after the second failure 9 minutes on, want it waiting to start", got.Phase)
	}
	r.clock.Add(9 * time.Minute)
	r.fixTick() // the third fails 18 minutes after the first began: a fourth would begin past the span
	const want = "the factory could not clone example/shop into /clones/shop for its fix: 3 tries failed on the network; the last: " + dnsLine
	if a := r.loop(id).Attention; r.work(id).Phase != registry.PRWorkHeld || a == nil || a.Why != want {
		t.Fatalf("the loop is %s, its attention %+v: want it held for you, naming %q", r.work(id).Phase, a, want)
	}
}

// A clone that is made ends the count (MF3): the clone of a claim that then
// waits for its checkout (no checkout free) leaves the next failure on the
// network the first of a new count. Mutant: the count kept past the clone.
func TestAFixsCloneMadeEndsItsCountOfTriesOnTheNetwork(t *testing.T) {
	r, id := cloneLoop(t, shopCloneFails(gitCloneErr(dnsFail)))
	r.fixTick()
	r.clock.Add(time.Minute)
	r.copies.mu.Lock()
	r.copies.fix.cloned, r.copies.fix.claimErr = true, noCopy{what: "all 2 busy"}
	r.copies.mu.Unlock()
	r.fixTick()
	r.clock.Add(2 * time.Minute)
	r.copies.mu.Lock()
	r.copies.fix.cloned, r.copies.fix.claimErr = false, shopCloneFails(gitCloneErr(dnsFail))
	r.copies.mu.Unlock()
	r.fixTick()
	if got := r.work(id); got.Phase != registry.PRWorkFixing {
		t.Fatalf("the loop is %s, want it waiting to start", got.Phase)
	}
	if want := tryWords(1, "DNS lookup failed", dnsLine, r.clock.Now(), 4*time.Minute); len(r.eventsWith("fix.waits", scrub.Text(want))) != 1 {
		t.Fatalf("fix.waits %+v, want the failure after the clone counted as the first (%q)", r.events(0, "fix.waits"), want)
	}
}

// A clone's failure that is no network's ends the loop needing you at once,
// as before (MF1, MF2): GitHub's 403 over https (after git's "unable to
// access", which counts for nothing alone), its 404, SSH's refused key, and
// the clone's own 30-minute limit (an execx.RunError, never git's answer;
// another try would take as long), each named as git or the runner said
// it, with no count of tries. Mutants: every failure retried; the limit
// retried.
func TestAFixClaimsCloneFailureThatIsNoNetworksEndsAtOnce(t *testing.T) {
	url := gitx.GitHubHTTPSURL("example", "shop")
	limit := fmt.Errorf("gitx: clone %s: %w", url, &execx.RunError{Cmd: execx.Cmd{Name: "git", Args: []string{"clone", "--quiet", "--", url,
		"/clones/.magnum-cloning/shop"}}, Err: context.DeadlineExceeded})
	for name, err := range map[string]error{
		"GitHub's 403": gitCloneErr("remote: Permission to example/shop.git denied to alice.\n" +
			"fatal: unable to access 'https://github.com/example/shop.git/': The requested URL returned error: 403\n"),
		"GitHub's 404": gitCloneErr("remote: Repository not found.\nfatal: repository 'https://github.com/example/shop.git/' not found\n"),
		"SSH's refused key": gitCloneErr("git@github.com: Permission denied (publickey).\nfatal: Could not read from remote repository.\n\n" +
			"Please make sure you have the correct access rights\nand the repository exists.\n"),
		"the clone's limit": limit,
	} {
		t.Run(name, func(t *testing.T) {
			r, id := cloneLoop(t, shopCloneFails(err))
			r.fixTick()
			want := "the factory could not clone example/shop into /clones/shop for its fix: " + err.Error()
			got := r.work(id)
			if a := r.loop(id).Attention; got.Phase != registry.PRWorkHeld || a == nil || a.Why != want {
				t.Fatalf("the loop is %s, its attention %+v: want it held for you at once, naming %q", got.Phase, a, want)
			}
			if n := r.copies.fixClaims(); n != 1 || len(r.eventsWith("fix.waits", "failed on the network")) != 0 {
				t.Fatalf("%d claims, fix.waits %+v: want one, and no try counted", n, r.events(0, "fix.waits"))
			}
		})
	}
}

// The real clone step's network failure reaches the classifier (MF1): a
// clone git fails on the network (here the rig's runner answers as git
// does when DNS fails) comes back from ClaimFix as the clone's failure with
// git's answer in it, which cloneNetwork reads as the network's, and leaves
// nothing at the path or in the clone_root. Mutant: gitx's clone wraps
// git's error as text (%v), which ends every such clone at once.
func TestAFixClaimsCloneThatFailsOnTheNetworkReadsAsTheNetworks(t *testing.T) {
	r := newFixRig(t, 1, 0)
	origin, clone := r.addUncloned("example", "shop")
	r.pushPR(origin, 7, "fix.txt", "v1\n")
	r.cloneFails[gitx.GitHubHTTPSURL("example", "shop")] = dnsFail
	_, err := r.c.ClaimFix(r.ctx, r.prWork("example/shop", 7))
	f, ok := errors.AsType[cloneFailed](err)
	if !ok || f.path != clone {
		t.Fatalf("ClaimFix = %v, want the clone's failure at %s", err, clone)
	}
	if cause, line := cloneNetwork(f.err); cause != "DNS lookup failed" || line != dnsLine {
		t.Fatalf("cloneNetwork = %q, %q; want the DNS failure and git's line", cause, line)
	}
	if entries, _ := os.ReadDir(filepath.Dir(clone)); fsx.Exists(clone) || len(entries) != 0 {
		t.Fatalf("the clone_root holds %v after the failed clone, want nothing", entries)
	}
}
