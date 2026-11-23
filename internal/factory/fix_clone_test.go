package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/dblock"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/slots"
)

// addUncloned adds owner/name to the rig as a repository of its watch's
// manual_repos that magnum's review never cloned: a bare origin (which a
// clone of its GitHub URL clones: routeRunner's clones) and a [[watch]]
// whose clone_root, <root>/manual-<owner>, holds no clone of it. It returns
// the origin and the path its clone goes to; clone discovery finds a clone
// there by its GitHub origin once one is made.
func (r *copiesRig) addUncloned(owner, name string) (origin, clone string) {
	r.t.Helper()
	root := filepath.Join(r.root, "manual-"+owner)
	origin, work := filepath.Join(r.root, "origins", name+"-origin.git"), filepath.Join(r.root, "origins", name+"-work")
	for _, d := range []string{root, origin, work} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	r.gitIn(origin, "init", "--quiet", "--bare", "--template=", "-b", "master")
	r.gitIn(work, "init", "--quiet", "--template=", "-b", "master")
	r.write(filepath.Join(work, "README"), name+"\n")
	r.gitIn(work, "add", "-A")
	r.gitIn(work, "commit", "--quiet", "-m", "init")
	r.gitIn(work, "remote", "add", "origin", origin)
	r.gitIn(work, "push", "--quiet", "origin", "master")
	url := gitx.GitHubHTTPSURL(owner, name)
	clone = filepath.Join(root, name)
	r.clones[url], r.origins[clone] = origin, url
	r.cfg.Watches = append(r.cfg.Watches, config.Watch{Owner: owner, Include: []string{name}, ManualRepos: []string{name}, CloneRoot: root})
	return origin, clone
}

// clonesRan records the git clones the rig's runner runs from now on, as
// the code wrote them.
func (r *copiesRig) clonesRan() func() []execx.Cmd {
	r.t.Helper()
	var ran []execx.Cmd
	r.onGit(func(c execx.Cmd) {
		if slices.Contains(c.Args, "clone") {
			r.mu.Lock()
			ran = append(ran, c)
			r.mu.Unlock()
		}
	})
	return func() []execx.Cmd {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Clone(ran)
	}
}

// The live case (manualclone): a fix of your own PR in a manual repository,
// which magnum's review never cloned, waited 2.5 days for a clone nobody
// made. The fix claim now makes it, as magnum's review makes one (over
// https with gh as the only credential helper, which the clone's config
// keeps for the fetches after it), and claims the per-PR checkout at the
// PR's head. Mutant: today's wait (noCopy "magnum's review clones it").
// Mutant of MC4: no credential helper in the clone's config.
func TestAFixClaimClonesAManualRepositoryWithNoClone(t *testing.T) {
	r := newFixRig(t, 1, 0)
	origin, clone := r.addUncloned("example", "shop")
	head := r.pushPR(origin, 7, "fix.txt", "v1\n")
	ran := r.clonesRan()
	w := r.prWork("example/shop", 7)
	fc := r.claimFix(w)
	if fc.Head != head || fc.MainClone != clone || !fc.PerPR() {
		t.Fatalf("the claim = %+v, want the per-PR checkout of %s at %s", fc, clone, head)
	}
	if got, _ := r.head(fc.Path); got != head {
		t.Fatalf("the checkout is at %s, want %s", got, head)
	}
	clones := ran()
	if len(clones) != 1 || !slices.Contains(clones[0].Args, gitx.GitHubHTTPSURL("example", "shop")) ||
		!slices.Contains(clones[0].Args, "credential.helper=!gh auth git-credential") {
		t.Fatalf("clones %+v, want one of the GitHub URL through gh", clones)
	}
	if cfg := r.gitIn(clone, "config", "--local", "--list"); !strings.Contains(cfg, "\ncredential.helper=\ncredential.helper=!gh auth git-credential\n") {
		t.Errorf("the clone's config:\n%s\nwant gh as its only credential helper, as magnum's review's clones", cfg)
	}
	if fsx.Exists(filepath.Join(filepath.Dir(clone), ".magnum-cloning")) {
		t.Error("the clone's own folder is left in the clone_root")
	}
	r.releaseFix(w)
	if again := r.claimFix(r.prWork("example/shop", 7)); again.MainClone != clone || len(ran()) != 1 {
		t.Fatalf("the next claim = %+v after %d clones, want the clone made before and no other", again, len(ran()))
	}
}

// The look never clones (MC3): FixClone of a watched repository with no
// clone is a wait that names the claim as what clones it, it runs no clone
// and writes nothing at the clone's path; only the claim clones. Mutant:
// FixClone clones.
func TestTheLookAtARepositoryWithNoCloneClonesNothing(t *testing.T) {
	r := newFixRig(t, 1, 0)
	_, clone := r.addUncloned("example", "shop")
	ran := r.clonesRan()
	got, err := r.c.FixClone(r.ctx, r.prWork("example/shop", 7))
	if !errors.Is(err, ErrNoCopy) || got != "" || !strings.Contains(err.Error(), "no clone of example/shop under "+filepath.Dir(clone)+" yet (a fix's claim clones it)") {
		t.Fatalf("FixClone = %q, %v; want the wait for the claim's clone", got, err)
	}
	if n := len(ran()); n != 0 || fsx.Exists(clone) {
		t.Fatalf("the look ran %d clones (the path written: %v), want none", n, fsx.Exists(clone))
	}
}

// A folder at the clone's path that is no clone of the repository is
// refused (CheckClone), never used, cloned over or removed: the claim
// fails with words that name the path and the check's fix, and the folder
// keeps what it held. Mutants: the folder used (a checkout added from it),
// or cloned over.
func TestAFixClaimRefusesAFolderAtTheClonePathThatIsNoClone(t *testing.T) {
	r := newFixRig(t, 1, 0)
	origin, clone := r.addUncloned("example", "shop")
	r.pushPR(origin, 7, "fix.txt", "v1\n")
	r.write(filepath.Join(clone, "notes.txt"), "yours\n")
	r.write(filepath.Join(filepath.Dir(clone), "example-shop", "notes.txt"), "yours too\n") // so the clone's path stays at <root>/shop
	ran := r.clonesRan()
	_, err := r.c.ClaimFix(r.ctx, r.prWork("example/shop", 7))
	f, ok := errors.AsType[cloneFailed](err)
	if !ok || !errors.Is(err, slots.ErrOriginMismatch) || !strings.Contains(err.Error(), clone+" exists but is not a git clone") ||
		!strings.Contains(err.Error(), "move it away") {
		t.Fatalf("ClaimFix = %v, want the refusal of %s, naming it", err, clone)
	}
	if f.path != clone {
		t.Errorf("the failure names %s, want %s", f.path, clone)
	}
	entries, _ := os.ReadDir(clone)
	if n := len(ran()); n != 0 || len(entries) != 1 || entries[0].Name() != "notes.txt" {
		t.Fatalf("%d clones, and the folder holds %v: want it as it was", n, entries)
	}
	if res, err := r.c.FixReserved(r.ctx); err != nil || len(res) != 0 {
		t.Fatalf("FixReserved = %+v, %v: want no checkout added from the folder", res, err)
	}
}

// A clone git fails (here the rig's runner refuses the URL, as GitHub
// refuses a login with no access) is the claim's failure, no wait: its
// words name the repository, the path and git's error, and nothing is left
// at the path or in the clone_root. Mutant: the wait kept.
func TestAFixClaimWhoseGitCloneFailsNamesThePathAndTheError(t *testing.T) {
	r := newFixRig(t, 1, 0)
	origin, clone := r.addUncloned("example", "shop")
	r.pushPR(origin, 7, "fix.txt", "v1\n")
	delete(r.clones, gitx.GitHubHTTPSURL("example", "shop"))
	_, err := r.c.ClaimFix(r.ctx, r.prWork("example/shop", 7))
	if _, ok := errors.AsType[cloneFailed](err); !ok || errors.Is(err, ErrHeld) ||
		!strings.HasPrefix(err.Error(), "the factory could not clone example/shop into "+clone+" for its fix: gitx: clone ") ||
		!strings.Contains(err.Error(), "the rig clones no GitHub URL it does not know") {
		t.Fatalf("ClaimFix = %v, want the clone's failure naming %s and git's error", err, clone)
	}
	if entries, _ := os.ReadDir(filepath.Dir(clone)); fsx.Exists(clone) || len(entries) != 0 {
		t.Fatalf("the clone_root holds %v after the failed clone, want nothing", entries)
	}
}

// A clone another clone step runs now (magnum's review, here) is a wait in
// the factory's claim, at once: its words name who clones the repository
// where, and the claim clones nothing meanwhile; once the lock is free the
// claim finds that clone, or makes it. Mutant: the claim blocks on the
// lock (it ends with the test's deadline).
func TestAFixClaimWaitsWhileAnotherStepClonesItsRepository(t *testing.T) {
	r := newFixRig(t, 1, 0)
	origin, clone := r.addUncloned("example", "shop")
	head := r.pushPR(origin, 7, "fix.txt", "v1\n")
	lock, err := dblock.Acquire(r.ctx, r.cfg.Layout.CloneLock(clone), dblock.Holder{Role: "magnum", Command: "clone example/shop", PID: os.Getpid()}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	ran := r.clonesRan()
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	_, err = r.c.ClaimFix(ctx, r.prWork("example/shop", 7))
	nc, ok := errors.AsType[noCopy](err)
	if !ok || !errors.Is(err, ErrHeld) || nc.clone == nil || nc.what != "no clone of example/shop yet: magnum clones it into "+clone+" now" {
		t.Fatalf("ClaimFix under magnum's clone lock = %v, want the wait for magnum's clone", err)
	}
	if n := len(ran()); n != 0 || fsx.Exists(clone) {
		t.Fatalf("%d clones under magnum's lock, want none", n)
	}
	lock.Release()
	if fc := r.claimFix(r.prWork("example/shop", 7)); fc.Head != head || fc.MainClone != clone || len(ran()) != 1 {
		t.Fatalf("the claim once the lock is free = %+v after %d clones, want the checkout at %s", fc, len(ran()), head)
	}
}

// cloningAt is the claim's note of the clone of the shop the fake copies
// make.
const cloningAt = "no clone of example/shop yet: the factory clones it into /clones/shop"

// A loop whose claim clones its repository waits to start saying so: the
// loop's state names the clone (fixwork.StartWaitClone), and past the
// fixer's time limit the start trouble names the clone, the path and who
// clones, never a checkout that is not free or being prepared; once the
// clone and the claim end, the fixer's turn starts. Mutant: today's words.
func TestTheStartTroubleWhileACloneRunsNamesTheClone(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.threads.set(7, r.colleaguesMinor())
	block := make(chan struct{})
	r.copies.mu.Lock()
	r.copies.fix.cloning, r.copies.fix.block = cloningAt, block
	r.copies.mu.Unlock()
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.tick() // the claim starts, off the loop, and blocks in its clone
	waitNoted(t, r, w.ID)
	r.clock.Add(time.Hour)
	r.tick()
	if why, _ := r.startWaitOf(w.ID); why != fixwork.StartWaitClone {
		t.Fatalf("the loop waits to start for %q, want the clone", why)
	}
	want := "the fix loop has waited 1 hour to start (" + cloningAt + ")"
	if evs := r.eventsWith("fix.cannot_start", want); len(evs) != 1 {
		t.Fatalf("fix.cannot_start %+v, want one naming the clone: %q", r.events(0, "fix.cannot_start"), want)
	}
	for _, kind := range []string{"fix.cannot_start", "fix.waits", "alert"} {
		for _, ev := range r.events(0, kind) {
			if strings.Contains(ev.Text, "not free yet") || strings.Contains(ev.Text, "being prepared") {
				t.Errorf("%s says %q: the claim clones", ev.Kind, ev.Text)
			}
		}
	}
	if evs := r.eventsWith("fix.waits", cloningAt+" ("); len(evs) == 0 {
		t.Errorf("fix.waits %+v, want the clone's words", r.events(0, "fix.waits"))
	}
	r.tick()
	v, ok := readOpenFile(r.e.openPath(r.work(w.ID)))
	if !ok || v.Verdict != fixwork.OpenWaits || !strings.Contains(v.Why, "no clone of its repository yet: it is being cloned") {
		t.Errorf("verdict %+v, %v: want it to wait to start for the clone", v, ok)
	}
	close(block)
	r.e.waitBackground()
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once the clone and the claim ended, want the loop's turn", n)
	}
}

// waitNoted waits until PR work id's claim noted its clone (the claim's
// goroutine runs off the tick).
func waitNoted(t *testing.T, r *settleRig, id int64) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		r.e.claimMu.Lock()
		run := r.e.fixClaims[id]
		noted := run != nil && run.cloning.Load() != nil
		r.e.claimMu.Unlock()
		if noted {
			return
		}
	}
	t.Fatal("the claim never noted its clone")
}

// A claim that waits for another step's clone (magnum's) keeps the loop
// waiting to start for the clone, and its start trouble names who clones
// where; it claims again after its backoff and starts the turn once the
// clone is there. Mutant: the claim's wait read as a checkout that is not
// free.
func TestALoopWaitsToStartWhileMagnumClonesItsRepository(t *testing.T) {
	r := newSettleRig(t)
	r.manual(nil)
	r.cfg.Pipeline.Autofix = config.AutofixOpen
	r.threads.set(7, r.colleaguesMinor())
	busy := noCopy{what: "no clone of example/shop yet: magnum clones it into /clones/shop now",
		clone: &cloneTarget{path: "/clones/shop"}}
	r.failingClaimsWith(busy)
	if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
		t.Fatalf("magnum fix: %s %q", q.State, q.Result)
	}
	w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
	if err != nil {
		t.Fatal(err)
	}
	r.fixTick()
	r.e.waitBackground()
	r.fixTick()
	if why, _ := r.startWaitOf(w.ID); why != fixwork.StartWaitClone {
		t.Fatalf("the loop waits to start for %q, want the clone", why)
	}
	r.clock.Add(time.Hour)
	r.fixTick()
	r.e.waitBackground()
	r.fixTick()
	if why, _ := r.startWaitOf(w.ID); why != fixwork.StartWaitClone {
		t.Fatalf("after a retry the loop waits to start for %q, want the clone", why)
	}
	want := "the fix loop has waited 1 hour to start (no clone of example/shop yet: magnum clones it into /clones/shop now)"
	if evs := r.eventsWith("fix.cannot_start", want); len(evs) != 1 {
		t.Fatalf("fix.cannot_start %+v, want one naming magnum's clone", r.events(0, "fix.cannot_start"))
	}
	r.failingClaimsWith(nil)
	r.clock.Add(claimRetryMax)
	r.fixTick()
	r.e.waitBackground()
	r.fixTick()
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixer starts once the clone is there, want the loop's turn", n)
	}
}

// failingClaimsWith has every fix claim of the settle rig answer err (nil:
// take the checkout).
func (r *settleRig) failingClaimsWith(err error) {
	r.copies.mu.Lock()
	defer r.copies.mu.Unlock()
	r.copies.fix.claimErr = err
}

// A clone that fails ends the loop needing you (no longer a wait), naming
// the path and the clone's error: a folder at the path that is no clone of
// the repository (slots' refusal, whose words say what to do), or git's
// clone (no access, no network). In a manual repository the factory keeps
// the attention (magnum's row takes none), its verdict needs you, and its
// alert says so. Mutant: the wait kept (today's noCopy), or the loop's
// plain failure (an alert of news, autofix starting it again).
func TestAFixClaimWhoseCloneFailsEndsTheLoopNeedingYou(t *testing.T) {
	refusal := &slots.CloneRefusal{What: "/clones/shop exists but is not a git clone, so it cannot be the clone of example/shop (clone_root /clones)",
		Fix: "move it away, or clone example/shop next to it as example-shop"}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"a folder that is no clone": {refusal, "the factory cannot clone example/shop for its fix: /clones/shop exists but is not a git clone, " +
			"so it cannot be the clone of example/shop (clone_root /clones); move it away, or clone example/shop next to it as example-shop"},
		"git's clone failed": {errors.New("gitx: clone example/shop: exited 128: fatal: Authentication failed"),
			"the factory could not clone example/shop into /clones/shop for its fix: gitx: clone example/shop: exited 128: fatal: Authentication failed"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSettleRig(t)
			r.manual(nil)
			r.cfg.Pipeline.Autofix = config.AutofixOpen
			r.refusesIneligible()
			r.threads.set(7, r.colleaguesMinor())
			r.failingClaimsWith(cloneFailed{repo: "example/shop", path: "/clones/shop", err: c.err})
			if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				t.Fatalf("magnum fix: %s %q", q.State, q.Result)
			}
			w, err := r.reg.PRWorkOf(r.ctx, shopPR.Repo, shopPR.Number)
			if err != nil {
				t.Fatal(err)
			}
			r.fixTick()
			r.e.waitBackground()
			r.fixTick()
			got := r.work(w.ID)
			a := r.loop(w.ID).Attention
			if got.Phase != registry.PRWorkHeld || a == nil || a.Why != c.want || a.Kept != headA {
				t.Fatalf("the loop is %s, its attention %+v: want it held for you, kept, naming %q", got.Phase, a, c.want)
			}
			if evs := r.eventsWith("alert", "example/shop#7"+fixNeedsYouWords+c.want); len(evs) != 1 {
				t.Errorf("alerts %+v, want the end's, which needs you", r.events(0, "alert"))
			}
			if evs := r.eventsWith("fix.failed", c.want); len(evs) != 1 {
				t.Errorf("fix.failed %+v, want the end's", r.events(0, "fix.failed"))
			}
			if n := len(r.rt.fixerStarts()); n != 0 {
				t.Errorf("%d fixer starts, want none", n)
			}
			r.clock.Add(time.Hour) // past the settle and the hands off
			r.editLook(func(l *FixLook) { l.PR.GHUpdatedAt, l.PR.UpdatedAt = new(r.clock.Now()), r.clock.Now() })
			for range 2 {
				r.fixTick()
			}
			if v, ok := readOpenFile(r.e.openPath(r.work(w.ID))); !ok || v.Verdict != fixwork.OpenNeedsYou {
				t.Fatalf("verdict %+v, %v: want it to need you", v, ok)
			}
			if n := r.copies.fixClaims(); n != 1 {
				t.Errorf("%d claims: autofix started the loop again over the failed clone", n)
			}
		})
	}
}
