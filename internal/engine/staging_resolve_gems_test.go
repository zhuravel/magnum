package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// gemsRun is the fake slots' record of an install of gems
// in slot review1 (Slots.InstallGems).
const gemsRun = "gems:review1"

// withBundler gives h's pool a command that installs gems.
func withBundler(h *harness) {
	h.cfg.Pools[0].PostCheckout = []string{"bundle install"}
}

// A staging branch locked newer gems than the slot had, the agent may
// install nothing, and so its first command failed and the deploy ended
// (2026-12-28, twice on one PR). Magnum installs the gems of the staging branch's
// tip before its agent starts and before the databases' load.
func TestTheResolverInstallsTheStagingBranchsGemsBeforeItsAgent(t *testing.T) {
	storetest.Parallel(t)
	f := newResolveFixture(t, resetLoad, withBundler)
	f.reviewed()
	f.resolves("a = 2\nb = 1\n")
	resolve := f.agent.onPrompt
	f.agent.onPrompt = func(a *fakeStagingAgent, n int, p string) {
		calls := f.h.sl.all()
		if at := slices.Index(calls, gemsRun); at < 0 || slices.Index(calls, emptied) < at {
			t.Errorf("when the agent's prompt is sent the slot calls are %q; want %q before the databases' load", calls, gemsRun)
		}
		resolve(a, n, p)
	}
	if res := f.await(f.start(1)); res.State != staging.ResolveDone {
		t.Fatalf("Result = %+v, want done", res)
	}
	f.awaitIdle()
	if calls := f.h.sl.all(); countOf(calls, gemsRun) != 1 {
		t.Errorf("the gems were installed more than once: %q", calls)
	}
}

// An install that fails ends no deploy: the slot gets a warning with the
// reason, and the agent goes on.
func TestAResolveGoesOnWhenItsGemsCannotBeInstalled(t *testing.T) {
	storetest.Parallel(t)
	f := newResolveFixture(t, resetLoad, withBundler, func(h *harness) { h.sl.gemsErr = errors.New("rubygems.org did not answer") })
	f.reviewed()
	f.resolves("a = 2\nb = 1\n")
	if res := f.await(f.start(1)); res.State != staging.ResolveDone {
		t.Fatalf("Result = %+v, want done", res)
	}
	evs, err := f.h.st.EventsBySubject(f.h.ctx, "slot:review1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(evs, func(e store.Event) bool {
		return e.Kind == "slot.gems_failed" && strings.Contains(e.Message, "could not install the gems of staging-void: rubygems.org did not answer")
	}) {
		t.Errorf("no warning says why the gems are missing: %+v", evs)
	}
}

// An installer may rewrite a tracked file, which is no part of the resolution
// and may not stop its commit; and a lockfile that is
// itself in conflict is installed as the staging branch has it, before the
// merge writes markers into it.
func TestWhatTheInstallerLeavesStopsNoResolution(t *testing.T) {
	storetest.Parallel(t)
	f := newResolveFixture(t, withBundler)
	f.moreConflicts(func(dir, side string) { writeFile(t, dir, "Gemfile.lock", "puma "+side+"\n") })
	f.reviewed()
	saw := ""
	f.h.sl.onGems = func() {
		b, err := os.ReadFile(filepath.Join(f.slot, "Gemfile.lock"))
		if err != nil {
			t.Error(err)
		}
		saw = string(b)
		writeFile(t, f.slot, "README.md", "rewritten by the installer\n")
	}
	f.resolves("a = 2\nb = 1\n")
	resolve := f.agent.onPrompt
	f.agent.onPrompt = func(a *fakeStagingAgent, n int, p string) {
		writeFile(t, f.slot, "Gemfile.lock", "puma both\n")
		resolve(a, n, p)
	}
	id := f.start(1)
	res := f.await(id)
	if saw == "" || strings.Contains(saw, "<<<<") {
		t.Errorf("the gems were installed from this lockfile, want the tip's: %q", saw)
	}
	if res.State != staging.ResolveDone {
		t.Fatalf("Result = %+v, want done", res)
	}
	if got := f.gitIn(f.clone, "show", f.job(id).Merge+":README.md"); strings.Contains(got, "installer") {
		t.Errorf("the merge holds the installer's own change: %q", got)
	}
}

// A Cancel marks the job's row and stops its worker's context. A save the
// worker makes right then must still see the mark: one that wrote its own
// copy over it let a restart take the cancelled job up again.
func TestASaveOnACancelledContextKeepsTheCancel(t *testing.T) {
	storetest.Parallel(t)
	f := newResolveFixture(t)
	now := f.h.e.now()
	id, err := newResolveID("void-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	job := resolveJob{ID: id, Repo: "talkable/talkable", Number: 1, State: resolveRunning, Phase: resolvePhaseSlot, Started: now, Updated: now}
	marked := job
	marked.Cancel = true
	if err := f.h.e.saveResolveJob(f.h.ctx, marked); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(f.h.ctx)
	cancel()
	if err := f.r.save(ctx, f.h.e, &job); err != nil {
		t.Fatal(err)
	}
	if !f.job(job.ID).Cancel {
		t.Error("the save lost the job's Cancel")
	}
}
