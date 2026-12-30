package slots

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	bundle      = "bundle check >/dev/null || bundle install --jobs 4"
	schemaLoad  = "SKIP_TEST_DATABASE=1 bin/rails db:schema:load"
	readyProbe  = "bin/rails runner 1"
	headerError = "compiling stats.c\nstats.c:3:10: fatal error: 'jemalloc/jemalloc.h' file not found\n1 error generated.\n" +
		"An error occurred while installing example_gem (1.2.3), and Bundler cannot continue."
)

// rubyPool is the harness on mise_tools ruby = "4" with 4.0.9 and 4.0.10
// installed, and a login shell that runs every ready probe.
func rubyPool(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.pool.MiseTools = map[string]string{"ruby": "4"}
	h.ready = config.Readiness{Ready: []string{readyProbe}, Timeout: time.Minute}
	h.installed = map[string][]string{"ruby": {"4.0.9", "4.0.10"}}
	h.fake.Rules = append(h.fake.Rules, execx.Rule{Prefix: []string{execx.LoginShell()}, Fn: func(c execx.Cmd) (execx.Result, error) {
		h.miseRuby = c.Env["MISE_RUBY_VERSION"]
		if s := h.fails; s != nil {
			if out := s(c.Args[1], c.Dir); out != "" {
				return execx.Result{Code: 1}, &execx.ExitError{Cmd: c, Code: 1, Stderr: out}
			}
		}
		if c.Args[1] == RubyCheckCommand {
			return execx.Result{Stdout: []byte("ruby " + cmp.Or(h.shellRuby, rubyAt(t, c.Dir)) + " (2026-12-25) [arm64]\n")}, nil
		}
		return execx.Result{}, nil
	}})
	return h
}

// rubyAt is the ruby the checkout at dir runs, by its local mise file.
func rubyAt(t *testing.T, dir string) string {
	t.Helper()
	return miseToolVersions([]byte(readFile(t, filepath.Join(dir, MiseLocalDotted))))["ruby"]
}

// failsOn makes script fail with out when it runs on ruby version.
func (h *harness) failsOn(version, script, out string) {
	h.fails = func(s, dir string) string {
		if s == script && cmp.Or(h.miseRuby, rubyAt(h.t, dir)) == version {
			return out
		}
		return ""
	}
}

func (h *harness) candidate() (ToolCandidate, bool) {
	h.t.Helper()
	c, ok, err := h.m.ToolCandidate(h.ctx, h.pool)
	if err != nil {
		h.t.Fatalf("ToolCandidate: %v", err)
	}
	return c, ok
}

func (h *harness) wantCandidate(version string) ToolCandidate {
	h.t.Helper()
	c, ok := h.candidate()
	if !ok || c.Version != version || c.Tool != "ruby" {
		h.t.Fatalf("candidate = %+v %v, want ruby %s", c, ok, version)
	}
	return c
}

func (h *harness) kinds(kind string) []store.Event {
	h.t.Helper()
	var out []store.Event
	for _, subject := range []string{"pool:" + h.pool.Repo, "slot:review1", "slot:review2"} {
		evs, err := h.st.EventsBySubject(h.ctx, subject, 0)
		if err != nil {
			h.t.Fatal(err)
		}
		for _, e := range evs {
			if e.Kind == kind {
				out = append(out, e)
			}
		}
	}
	return out
}

// pushBase commits file to master and pushes it to an origin of the test's
// own: the fixture's is shared.
func (h *harness) pushBase(file, content string) {
	h.t.Helper()
	h.pushRemote(file, content)
	gitT(h.t, h.main, "fetch", "origin", "master")
}

// pushRemote is pushBase that the main clone does not know of yet.
func (h *harness) pushRemote(file, content string) {
	h.t.Helper()
	origin := filepath.Join(h.root, "origin.git")
	if missing(origin) {
		gitT(h.t, h.root, "clone", "--bare", h.origin, origin)
		gitT(h.t, h.main, "remote", "set-url", "origin", origin)
	}
	work := filepath.Join(h.t.TempDir(), "work")
	gitT(h.t, h.root, "clone", "-b", "master", origin, work)
	writeFile(h.t, filepath.Join(work, file), content)
	gitT(h.t, work, "add", "-A")
	gitT(h.t, work, "commit", "-m", "base")
	gitT(h.t, work, "push", "origin", "master")
}

func (h *harness) try(slot string, c ToolCandidate) (string, error) {
	h.t.Helper()
	return h.tryCtx(h.ctx, slot, c)
}

// tryCtx tries c in slot, with another free slot in the pool (spare).
func (h *harness) tryCtx(ctx context.Context, slot string, c ToolCandidate) (string, error) {
	h.t.Helper()
	h.spare()
	return h.m.TryTool(ctx, h.slot(slot), h.pool, c)
}

// spare is a free slot of the pool that no test works in.
func (h *harness) spare() store.Slot {
	h.t.Helper()
	sl, err := h.st.CreateSlot(h.ctx, store.Slot{Name: "review9", RepoFullName: h.pool.Repo, Kind: store.SlotKindPool,
		Path: h.pool.Path(9), MainClone: h.main, State: store.SlotFree})
	if errors.Is(err, store.ErrConflict) {
		return h.slot("review9")
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return sl
}

// atFetch runs do once, as git fetches the base for the trial.
func (h *harness) atFetch(do func()) {
	h.run.fakeGit = func(c execx.Cmd) bool {
		if slices.Contains(c.Args, "fetch") && do != nil {
			run := do
			do = nil
			run()
		}
		return false
	}
}

// commitIn commits a person's file in the checkout at dir, on its branch.
func commitIn(t *testing.T, dir string) string {
	t.Helper()
	writeFile(t, filepath.Join(dir, "mine.txt"), "mine\n")
	gitT(t, dir, "add", "mine.txt")
	gitT(t, dir, "commit", "-m", "mine")
	return strings.TrimSpace(gitT(t, dir, "rev-parse", "HEAD"))
}

func TestASelectorSelectsWholeVersionParts(t *testing.T) {
	for _, tc := range []struct {
		sel, version string
		want         bool
	}{
		{"4", "4.1.0", true}, {"4", "40.0.1", false}, {"4", "3.4.0", false}, {"4", "4.1.0-preview1", false},
		{"4.0", "4.0.10", true}, {"4.0", "4.01.0", false}, {"4.0", "4.1.0", false}, {"17.2", "17.2", true},
		{"latest", "4.1.0", true}, {"latest", "4.2.0-rc1", false}, {"latest", "", false}, {"4", "", false},
	} {
		if got := selects(tc.sel, tc.version); got != tc.want {
			t.Errorf("selects(%q, %q) = %v", tc.sel, tc.version, got)
		}
	}
	for sel, want := range map[string]string{"4": "4.0.10", "4.0.9": "4.0.9", "latest": "40.0.1", "3": ""} {
		if got := newestMatch(sel, []string{"4.0.10", "4.0.9", "40.0.1", "5.0.0-rc1"}); got != want {
			t.Errorf("newestMatch(%q) = %q, want %q", sel, got, want)
		}
	}
}

// A pool with no version yet adopts the one its base pins when it is
// installed and selected, else the newest installed match; with none
// installed, or an exact selector, the file gets the selector.
func TestThePoolsFirstVersion(t *testing.T) {
	for name, tc := range map[string]struct {
		pin, sel  string
		installed []string
		want      string
		recorded  bool
	}{
		"the newest installed":       {"", "4", []string{"4.0.9", "4.0.10", "40.0.0", "4.1.0-rc1"}, "4.0.10", true},
		"the base's pin":             {`"4.0.10"`, "4", []string{"4.0.9", "4.0.10", "4.1.0"}, "4.0.10", true},
		"a base's pin in part":       {`{ version = "4.0" }`, "latest", []string{"4.0.9", "4.0.10", "4.1.0"}, "4.0.10", true},
		"a pin that is not there":    {`"4.0.7"`, "4", []string{"4.0.9", "4.1.0"}, "4.1.0", true},
		"a pin the selector refuses": {`"3.4.1"`, "4", []string{"3.4.1", "4.1.0"}, "4.1.0", true},
		"none installed":             {"", "4", []string{"3.4.1"}, "4", false},
		"an exact selector":          {"", "4.0.8", []string{"4.0.9"}, "4.0.8", false},
	} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			if tc.pin != "" {
				h.pushBase("mise.toml", "[tools]\nruby = "+tc.pin+"\n")
			}
			h.pool.MiseTools["ruby"] = tc.sel
			h.installed = map[string][]string{"ruby": tc.installed}
			sl := h.provisioned(1)
			if got := rubyAt(t, sl.Path); got != tc.want {
				t.Errorf("rendered ruby = %q, want %q", got, tc.want)
			}
			if _, ok, err := h.st.GetKV(h.ctx, KVPoolTool(h.pool.Repo, "ruby")); err != nil || ok != tc.recorded {
				t.Errorf("recorded = %v (%v), want %v", ok, err, tc.recorded)
			}
		})
	}
}

// A version that cannot be looked up is an error to try again: a selector in
// its place would run whatever is installed next, and a base whose pin could
// not be read would adopt another version for good.
func TestAVersionThatCannotBeLookedUpStopsTheRender(t *testing.T) {
	for name, set := range map[string]func(h *harness) func(){
		"mise cannot list": func(h *harness) func() {
			was := h.installed
			h.installed = nil
			return func() { h.installed = was }
		},
		"git cannot read the base": func(h *harness) func() {
			h.run.fakeGit = func(c execx.Cmd) bool { return slices.Contains(c.Args, "ls-tree") }
			h.fake.Rules = append(h.fake.Rules, execx.Rule{Prefix: []string{"git"}, Err: errors.New("git: broken pipe")})
			return func() { h.run.fakeGit = nil }
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			h.pushBase("mise.toml", "[tools]\nruby = \"4.0.9\"\n")
			mend := set(h)
			if err := h.m.ProvisionPool(h.ctx, h.pool, 1); err == nil {
				t.Fatal("provisioned with no version to render")
			}
			sl := h.slot("review1")
			if _, ok, err := h.st.GetKV(h.ctx, KVPoolTool(h.pool.Repo, "ruby")); err != nil || ok {
				t.Fatalf("recorded = %v (%v)", ok, err)
			}
			if !missing(filepath.Join(sl.Path, MiseLocalDotted)) || len(h.scriptCalls("")) != 0 {
				t.Fatal("a mise file was rendered, or a script ran")
			}
			mend()
			if got := rubyAt(t, h.provisioned(1).Path); got != "4.0.9" {
				t.Fatalf("the next try rendered %q", got)
			}
		})
	}
}

// A version spelled as the selector is the one mise takes, so the pool
// starts on it; a newer match is still a candidate.
func TestAVersionSpelledAsItsSelectorHidesNoNewerOne(t *testing.T) {
	h := rubyPool(t)
	h.pool.MiseTools["ruby"] = "1.20"
	h.installed["ruby"] = []string{"1.20", "1.20.1", "1.20.2"}
	if got := rubyAt(t, h.provisioned(1).Path); got != "1.20" {
		t.Fatalf("rendered %q", got)
	}
	h.wantCandidate("1.20.2")
}

// A changed selector drops the version it no longer selects, an exact one
// always.
func TestAChangedSelectorDropsTheAdoptedVersion(t *testing.T) {
	h := rubyPool(t)
	version := func(sel string) string {
		t.Helper()
		h.pool.MiseTools["ruby"] = sel
		v, err := h.m.tools().Versions(h.ctx, h.pool)
		if err != nil {
			t.Fatal(err)
		}
		return v["ruby"]
	}
	if got := version("4"); got != "4.0.10" {
		t.Fatalf("4 = %q", got)
	}
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0", "3.4.1")
	if got := version("4.0"); got != "4.0.10" {
		t.Fatalf("4.0 = %q, want the version kept", got)
	}
	if got := version("3"); got != "3.4.1" {
		t.Fatalf("3 = %q", got)
	}
	if got := version("3.4.0"); got != "3.4.0" {
		t.Fatalf("3.4.0 = %q", got)
	}
	if _, ok, _ := h.st.GetKV(h.ctx, KVPoolTool(h.pool.Repo, "ruby")); ok {
		t.Fatal("an exact selector left the record")
	}
}

// The incident of 2026-12-25: a round of another repository installed a
// newer Ruby while one slot was held and the others free. No slot runs it
// before a trial passed, whatever renders; the trial moves its own slot, and
// the others at their next checkout, which installs their dependencies again.
func TestANewerInstalledVersionReachesNoSlotBeforeItsTrialPassed(t *testing.T) {
	h := rubyPool(t)
	held, pr := h.claimedCheckout(7, h.shaPR7)
	other := h.provisioned(2)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.clearScripts()
	if err := h.m.Checkout(h.ctx, held, pr, h.pool, h.shaPR7); err != nil {
		t.Fatal(err)
	}
	if a, b := rubyAt(t, held.Path), rubyAt(t, other.Path); a != "4.0.10" || b != "4.0.10" {
		t.Fatalf("slots run %s and %s before any trial", a, b)
	}
	if n := len(h.scriptCalls(bundle)); n != 0 {
		t.Fatalf("post_checkout ran %d times with nothing changed", n)
	}

	var seen []string
	h.onScript = func(script, dir string) { seen = append(seen, script+" on "+rubyAt(t, dir)) }
	if cause, err := h.try("review2", h.wantCandidate("4.1.0")); err != nil || cause != "" {
		t.Fatalf("TryTool = %q, %v", cause, err)
	}
	want := []string{"bin/worktree-setup on 4.1.0", bundle + " on 4.1.0", schemaLoad + " on 4.1.0", "bin/rails db:seed on 4.1.0"}
	if !slices.Equal(seen, want) {
		t.Fatalf("the trial ran %q, want %q", seen, want)
	}
	if sl := h.slot("review2"); sl.State != store.SlotFree || sl.SchemaFP == nil || sl.LockSHA == nil || rubyAt(t, sl.Path) != "4.1.0" {
		t.Fatalf("slot after its trial: %+v on %s", sl, rubyAt(t, sl.Path))
	}
	if evs := h.kinds("pool.tool_adopted"); len(evs) != 1 || evs[0].Level != "info" {
		t.Fatalf("pool.tool_adopted events = %+v", evs)
	}
	if got := rubyAt(t, held.Path); got != "4.0.10" {
		t.Fatalf("the held slot moved to %s before its next checkout", got)
	}
	h.clearScripts()
	if err := h.m.Checkout(h.ctx, h.slot("review1"), pr, h.pool, h.shaPR7); err != nil {
		t.Fatal(err)
	}
	if got := rubyAt(t, held.Path); got != "4.1.0" || len(h.scriptCalls(bundle)) != 1 {
		t.Fatalf("the held slot runs %s, its dependencies installed %d times; want 4.1.0 and once", got, len(h.scriptCalls(bundle)))
	}
	if c, ok := h.candidate(); ok {
		t.Fatalf("candidate %+v after the adoption", c)
	}
}

// A trial that fails at any of its parts leaves the pool on the old version
// with the slot free on it, one info event, and no failure of the slot; it
// is not repeated until the base's lockfiles or pins changed, a day later at
// the soonest.
func TestAFailedTrialLeavesThePoolOnItsVersion(t *testing.T) {
	for _, tc := range []struct{ script, out, cause string }{
		{"bin/worktree-setup", "boom", "setup: boom"},
		{bundle, headerError, "post_checkout: fatal error: 'jemalloc/jemalloc.h' file not found"},
		{schemaLoad, "bin/rails:3:in '<main>': cannot load such file -- example (LoadError)\n\tfrom bin/rails:3:in '<main>'",
			"reset_db: cannot load such file -- example (LoadError)"},
		{readyProbe, "\n", "ready: exit 1"},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			h := rubyPool(t)
			h.provisioned(1)
			h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
			h.failsOn("4.1.0", tc.script, tc.out)
			cause, err := h.try("review1", h.wantCandidate("4.1.0"))
			if err != nil || cause != tc.cause {
				t.Fatalf("TryTool = %q, %v; want %q", cause, err, tc.cause)
			}
			sl := h.slot("review1")
			if sl.State != store.SlotFree || sl.LastError != nil || rubyAt(t, sl.Path) != "4.0.10" || sl.LockSHA == nil {
				t.Fatalf("slot after a failed trial: %+v on %s", sl, rubyAt(t, sl.Path))
			}
			want := "ruby 4.1.0 does not work for talkable/talkable yet (" + tc.cause + "): slots stay on 4.0.10"
			if evs := h.kinds("pool.tool_trial_failed"); len(evs) != 1 || evs[0].Level != "info" || evs[0].Message != want {
				t.Fatalf("pool.tool_trial_failed events = %+v, want %q", evs, want)
			}
			if notes, err := ToolNotes(h.ctx, h.st, h.pool); err != nil || !slices.Equal(notes, []string{want}) {
				t.Fatalf("notes = %q %v", notes, err)
			}
			evs, err := h.st.EventsBySubject(h.ctx, "slot:review1", 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range evs {
				if e.Level == "warn" || e.Level == "error" {
					t.Errorf("the trial's failure reads as the slot's: %+v", e)
				}
			}
		})
	}
}

func TestAFailedVersionIsTriedAgainOnceTheBaseChanged(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.failsOn("4.1.0", bundle, headerError)
	if _, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(time.Hour)
	if c, ok := h.candidate(); ok {
		t.Fatalf("candidate %+v an hour after its last trial", c)
	}
	// A day later the job fetches the base, and leaves the slot alone when
	// its lockfiles and pins are the same.
	h.now = h.now.Add(47 * time.Hour)
	h.pushRemote("README.md", "other\n")
	h.clearScripts()
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil || cause != "" || len(h.scriptCalls("")) != 0 || h.slot("review1").LockSHA == nil {
		t.Fatalf("a trial at the same lockfiles: %q, %v, %d scripts", cause, err, len(h.scriptCalls("")))
	}
	if notes, err := ToolNotes(h.ctx, h.st, h.pool); err != nil || len(notes) != 1 {
		t.Fatalf("notes = %q %v", notes, err)
	}
	h.now = h.now.Add(time.Hour)
	h.pushRemote("Gemfile.lock", "GEM fixed\n")
	if c, ok := h.candidate(); ok {
		t.Fatalf("candidate %+v an hour after its last look", c)
	}
	h.now = h.now.Add(23 * time.Hour)
	h.fails = nil
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil || cause != "" {
		t.Fatalf("second trial = %q, %v", cause, err)
	}
	if got := readFile(t, filepath.Join(h.slot("review1").Path, "Gemfile.lock")); got != "GEM fixed\n" {
		t.Fatalf("the trial ran at an old base: %q", got)
	}
	if notes, err := ToolNotes(h.ctx, h.st, h.pool); err != nil || len(notes) != 0 {
		t.Fatalf("notes after the adoption = %q %v", notes, err)
	}
	// Another newer version needs no changed base.
	h.failsOn("4.1.1", bundle, headerError)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.1", "4.1.2")
	h.wantCandidate("4.1.2")
}

// A version that failed on another machine (a library that was missing there)
// is tried again on this one, at the same base: the registry moves with the
// daemon, the machine's libraries do not. A record of an older build names no
// machine, and may be another's. One of this system is not tried again.
func TestAVersionThatFailedOnAnotherMachineIsTriedAgain(t *testing.T) {
	here := runtime.GOOS + "/" + runtime.GOARCH
	for name, machine := range map[string][]string{"an older build's record": nil, "another system's": {"plan9/mips"}, "this system's": {here}} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			h.provisioned(1)
			h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
			files, err := h.m.git.TreeFiles(h.ctx, h.pool.MainClone, "origin/"+h.pool.Base, slices.Concat(LockFiles, toolPinFiles)...)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.m.saveTrial(h.ctx, h.pool, "ruby", ToolTrial{Version: "4.1.0", Cause: "setup: " + headerError,
				Fingerprint: hashLines(slices.Concat(files, machine)), At: h.now.Add(-toolRetryAfter)}); err != nil {
				t.Fatal(err)
			}
			if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil || cause != "" {
				t.Fatalf("the trial on this machine = %q, %v", cause, err)
			}
			want := "4.1.0"
			if slices.Contains(machine, here) {
				want = "4.0.10"
			}
			if got := rubyAt(t, h.slot("review1").Path); got != want {
				t.Fatalf("the slot runs %s, want %s", got, want)
			}
		})
	}
}

// A failure that names another machine, from before the registry moved, holds
// nothing back here: no note says that the version does not work, and it is
// tried at once, not a day later. One of this machine does both.
func TestAFailureOnAnotherMachineIsNoneHere(t *testing.T) {
	for name, tc := range map[string]struct {
		machine string
		here    bool
	}{"another machine": {"plan9/mips", false}, "this one": {thisMachine, true}, "an older build's record": {"", true}} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			h.provisioned(1)
			h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
			if err := h.m.saveTrial(h.ctx, h.pool, "ruby", ToolTrial{Version: "4.1.0", Cause: "setup: x", Fingerprint: "f", Machine: tc.machine, At: h.now}); err != nil {
				t.Fatal(err)
			}
			notes, err := ToolNotes(h.ctx, h.st, h.pool)
			if err != nil || (len(notes) == 1) != tc.here {
				t.Errorf("notes = %q, %v; want one: %v", notes, err, tc.here)
			}
			if _, ok := h.candidate(); ok == tc.here {
				t.Errorf("a candidate at once: %v, want %v", ok, !tc.here)
			}
		})
	}
}

// The proof of a failure is one machine's: a slot whose way back passes after
// the registry moved confirms nothing of the machine before.
func TestAWayBackConfirmsNoFailureOfAnotherMachine(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	ctx, stop := context.WithCancel(h.ctx)
	h.fails = func(script, dir string) string {
		if script != bundle {
			return ""
		}
		if rubyAt(t, dir) == "4.0.10" {
			stop()
		}
		return "boom"
	}
	if _, err := h.tryCtx(ctx, "review1", h.wantCandidate("4.1.0")); err == nil {
		t.Fatal("no error")
	}
	h.fails = nil
	trial, err := h.m.failedTrial(h.ctx, h.pool, "ruby", "4.1.0")
	if err != nil || trial == nil || !trial.Unproven {
		t.Fatalf("the record = %+v, %v; want an unproven one", trial, err)
	}
	trial.Machine = "plan9/mips"
	if err := h.m.saveTrial(h.ctx, h.pool, "ruby", *trial); err != nil {
		t.Fatal(err)
	}
	if sl := h.provisioned(1); sl.State != store.SlotFree || rubyAt(t, sl.Path) != "4.0.10" {
		t.Fatalf("slot = %+v on %s", sl, rubyAt(t, sl.Path))
	}
	if got := h.kinds("pool.tool_trial_failed"); len(got) != 0 {
		t.Fatalf("a failure of another machine is said here: %v", got)
	}
	h.wantCandidate("4.1.0")
}

// WorthTrying is the look before slots are taken back for a trial: no for a
// version that failed on the base as it is, yes once the base changed, and no
// for one that is no longer installed or without room on the disk.
func TestATrialIsWorthItOnlyForANewAnswer(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	c := h.wantCandidate("4.1.0")
	worth := func(want bool) {
		t.Helper()
		if got, err := h.m.WorthTrying(h.ctx, h.pool, c, []string{h.slot("review1").Path}); err != nil || got != want {
			t.Fatalf("worth it: %v, %v; want %v", got, err, want)
		}
	}
	worth(true)
	h.failsOn("4.1.0", bundle, headerError)
	if cause, err := h.try("review1", c); err != nil || cause == "" {
		t.Fatalf("the trial = %q, %v; want a failure", cause, err)
	}
	if trial, err := h.m.failedTrial(h.ctx, h.pool, "ruby", "4.1.0"); err != nil || trial == nil || trial.Machine != thisMachine {
		t.Fatalf("the record = %+v, %v; want this machine named", trial, err)
	}
	worth(false)
	h.pushRemote("Gemfile.lock", "GEM\n  changed\n")
	worth(true)
	h.installed["ruby"] = h.installed["ruby"][:len(h.installed["ruby"])-1]
	worth(false)
}

// A slot that fails on the adopted version too, at its installs, its
// databases or the ready probes, is broken as any slot, and the trial proves
// nothing: the version is tried again a day later.
func TestATrialWhoseSlotFailsOnTheOldVersionTooProvesNothing(t *testing.T) {
	for _, failing := range []string{bundle, schemaLoad, readyProbe} {
		t.Run(failing, func(t *testing.T) { failsOnBothVersions(t, failing) })
	}
}

func failsOnBothVersions(t *testing.T, failing string) {
	t.Helper()
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.fails = func(script, _ string) string {
		if script == failing {
			return "no space left on device"
		}
		return ""
	}
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err == nil || cause != "" {
		t.Fatalf("TryTool = %q, %v; want an error and no cause", cause, err)
	}
	sl := h.slot("review1")
	if sl.State != store.SlotBroken || !strings.Contains(store.Deref(sl.LastError), "no space left") {
		t.Fatalf("slot = %+v", sl)
	}
	if notes, _ := ToolNotes(h.ctx, h.st, h.pool); len(notes) != 0 || len(h.kinds("pool.tool_trial_failed")) != 0 {
		t.Fatalf("the version is blamed: %q", notes)
	}
	if _, ok := h.candidate(); ok {
		t.Fatal("tried again at once")
	}
	h.now = h.now.Add(24 * time.Hour)
	h.wantCandidate("4.1.0")
}

// A trial that fails while a service of the machine is down is no answer.
func TestATrialDuringAnOutageIsNoAnswer(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.failsOn("4.1.0", schemaLoad, "Can't connect")
	h.m = h.newManager(Deps{ServiceDown: func(context.Context, config.Pool) string { return "MySQL refuses" }})
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err == nil || cause != "" {
		t.Fatalf("TryTool = %q, %v", cause, err)
	}
	if sl := h.slot("review1"); sl.State != store.SlotFree || rubyAt(t, sl.Path) != "4.0.10" {
		t.Fatalf("slot = %+v", sl)
	}
	h.wantCandidate("4.1.0")
}

// A stop in the middle of a trial, wherever it cuts, leaves a slot no round
// can claim, and the provisioning the next start resumes sets it up again on
// the pool's version, from the start.
func TestAStopInTheMiddleOfATrialIsPutRightByTheNextProvisioning(t *testing.T) {
	for _, cut := range []string{"bin/worktree-setup", bundle, schemaLoad} {
		t.Run(cut, func(t *testing.T) {
			h := rubyPool(t)
			h.provisioned(1)
			h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
			c := h.wantCandidate("4.1.0")
			ctx, stop := context.WithCancel(h.ctx)
			h.fails = func(script, _ string) string {
				if script == cut {
					stop()
					return "killed"
				}
				return ""
			}
			if _, err := h.tryCtx(ctx, "review1", c); !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want the stop's", err)
			}
			if sl := h.slot("review1"); sl.State != store.SlotProvisioning || rubyAt(t, sl.Path) != "4.1.0" {
				t.Fatalf("slot after the stop: %s on %s", sl.State, rubyAt(t, sl.Path))
			}
			// Its databases and probes failed there too: broken, never free.
			h.clearScripts()
			h.failsOn("4.0.10", readyProbe, "boom")
			if err := h.m.ProvisionPool(h.ctx, h.pool, 1); err == nil || h.slot("review1").State != store.SlotBroken {
				t.Fatalf("a slot that is not ready on its version: %v, %s", err, h.slot("review1").State)
			}
			for _, script := range []string{"bin/worktree-setup", bundle, schemaLoad} {
				if n := len(h.scriptCalls(script)); n != 1 {
					t.Fatalf("%s ran %d times", script, n)
				}
			}
			// Its repair proves it as well, and only then it is free.
			h.fails = nil
			h.clearScripts()
			if err := h.m.Repair(h.ctx, h.slot("review1"), h.pool); err != nil {
				t.Fatal(err)
			}
			sl := h.slot("review1")
			if sl.State != store.SlotFree || rubyAt(t, sl.Path) != "4.0.10" || len(h.scriptCalls(schemaLoad)) != 1 {
				t.Fatalf("slot after its repair: %+v on %s, scripts %d", sl, rubyAt(t, sl.Path), len(h.scriptCalls("")))
			}
			// The next repair is an ordinary one again.
			h.clearScripts()
			if err := h.m.Repair(h.ctx, sl, h.pool); err != nil || len(h.scriptCalls(schemaLoad)) != 0 {
				t.Fatalf("a later repair: %v, reset_db ran %d times", err, len(h.scriptCalls(schemaLoad)))
			}
			h.wantCandidate("4.1.0") // no answer was recorded
		})
	}
}

// A stop that cuts the slot's return to the adopted version resumes on it.
func TestAStopAfterAFailedTrialKeepsTheOldVersion(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	ctx, stop := context.WithCancel(h.ctx)
	h.fails = func(script, dir string) string {
		if script != bundle {
			return ""
		}
		if rubyAt(t, dir) == "4.0.10" {
			stop()
		}
		return "boom"
	}
	if _, err := h.tryCtx(ctx, "review1", h.wantCandidate("4.1.0")); err == nil {
		t.Fatal("no error")
	}
	if notes, _ := ToolNotes(h.ctx, h.st, h.pool); len(notes) != 0 {
		t.Fatalf("the version is blamed before the slot passed on the old one: %q", notes)
	}
	h.fails = nil
	if sl := h.provisioned(1); sl.State != store.SlotFree || rubyAt(t, sl.Path) != "4.0.10" {
		t.Fatalf("slot = %+v on %s", sl, rubyAt(t, sl.Path))
	}
	if _, ok := h.candidate(); ok {
		t.Fatal("the failed trial was forgotten")
	}
	if notes, _ := ToolNotes(h.ctx, h.st, h.pool); len(notes) != 1 || len(h.kinds("pool.tool_trial_failed")) != 1 {
		t.Fatalf("the resumed way back passed, and the failure is not confirmed: %q", notes)
	}
}

// A resumed way back that fails on the adopted version too confirms nothing,
// also once the machine is put right and the slot is repaired.
func TestAResumedWayBackThatFailsProvesNothing(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	ctx, stop := context.WithCancel(h.ctx)
	h.fails = func(script, dir string) string {
		if script != bundle {
			return ""
		}
		if rubyAt(t, dir) == "4.0.10" {
			stop()
		}
		return "boom"
	}
	if _, err := h.tryCtx(ctx, "review1", h.wantCandidate("4.1.0")); err == nil {
		t.Fatal("no error")
	}
	if err := h.m.ProvisionPool(h.ctx, h.pool, 1); err == nil || h.slot("review1").State != store.SlotBroken {
		t.Fatalf("ProvisionPool = %v, slot %s", err, h.slot("review1").State)
	}
	h.fails = nil
	if err := h.m.Repair(h.ctx, h.slot("review1"), h.pool); err != nil {
		t.Fatal(err)
	}
	if notes, _ := ToolNotes(h.ctx, h.st, h.pool); len(notes) != 0 || len(h.kinds("pool.tool_trial_failed")) != 0 {
		t.Fatalf("the version is blamed: %q", notes)
	}
	h.now = h.now.Add(24 * time.Hour)
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil || cause != "" || rubyAt(t, h.slot("review1").Path) != "4.1.0" {
		t.Fatalf("the version was not tried again: %q, %v", cause, err)
	}
}

// A setup that writes the main clone's local mise file over the rendered one
// must not make the trial pass on another version.
func TestATrialStaysOnItsVersionAfterASetupThatWritesTheMiseFile(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.onScript = func(script, dir string) {
		if script == "bin/worktree-setup" {
			writeFile(t, filepath.Join(dir, MiseLocalDotted), "[tools]\nruby = \"4.0.9\"\n")
		}
	}
	h.failsOn("4.1.0", bundle, headerError)
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil || cause == "" {
		t.Fatalf("TryTool = %q, %v: post_checkout did not run on 4.1.0", cause, err)
	}
	if got := rubyAt(t, h.slot("review1").Path); got != "4.0.10" {
		t.Fatalf("the slot's file after its setup = %q", got)
	}
}

// A trial takes only a free slot nobody is in, and changes nothing else.
func TestATrialTakesOnlyAFreeSlot(t *testing.T) {
	h := rubyPool(t)
	held, _ := h.claimedCheckout(7, h.shaPR7)
	free := h.provisioned(2)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	c := h.wantCandidate("4.1.0")
	if _, err := h.try(held.Name, c); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("a held slot: %v", err)
	}
	h.snap = herdr.Snapshot{Agents: []herdr.AgentInfo{{PaneID: "p1", Name: "mine", Agent: "claude", Cwd: free.Path}}}
	if _, err := h.try(free.Name, c); err == nil {
		t.Fatal("a slot with a person's agent was taken")
	} else {
		wantHold(t, err, HoldForeignAgent)
	}
	h.snap = herdr.Snapshot{}
	h.freeDisk = 1 << 30
	if _, err := h.try(free.Name, c); !errors.Is(err, ErrLowDisk) {
		t.Fatalf("low disk: %v", err)
	}
	if h.slot(free.Name).State != store.SlotFree || rubyAt(t, free.Path) != "4.0.10" || rubyAt(t, held.Path) != "4.0.10" {
		t.Fatal("a refused trial changed a slot")
	}
}

// A release that stopped at deps, or after it, renders the file again when
// it resumes: a corrected config reached none of the stuck slots before.
func TestAResumedReleaseRendersTheMiseFileAgain(t *testing.T) {
	for name, script := range map[string]string{"at deps": bundle, "at the schema": schemaLoad} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			h.pool.MiseTools["ruby"] = "4.1.0"
			h.pool.ResetDBOnSchemaChange = new(false)
			sl, _ := h.claimedCheckout(7, h.shaPR7)
			h.m = h.newManager(Deps{ServiceDown: func(context.Context, config.Pool) string { return "MySQL refuses" }}) // no break
			h.failsOn("4.1.0", script, "boom")
			if err := h.m.Release(h.ctx, sl, h.pool, "released"); err == nil {
				t.Fatal("the release passed")
			}
			h.pool.MiseTools["ruby"] = "4.0"
			h.clearScripts()
			if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "released"); err != nil {
				t.Fatalf("resumed: %v", err)
			}
			if got := rubyAt(t, sl.Path); got != "4.0.10" || h.slot(sl.Name).State != store.SlotFree || len(h.scriptCalls(bundle)) != 1 {
				t.Fatalf("resumed on %s, slot %s, deps ran %d times", got, h.slot(sl.Name).State, len(h.scriptCalls(bundle)))
			}
		})
	}
}

// A step that a resumed release runs again has rows of its own: the last one
// says how it ended, and the step counts as done only when that was ok.
func TestAStepThatAResumedReleaseRunsAgainIsRecorded(t *testing.T) {
	h := rubyPool(t)
	h.pool.ResetDBOnSchemaChange = new(false)
	sl, _ := h.claimedCheckout(7, h.shaPR7)
	h.m = h.newManager(Deps{ServiceDown: func(context.Context, config.Pool) string { return "MySQL refuses" }}) // no break
	const subject = "slot:review1:release"
	deps := func() (phases []string, done bool) {
		t.Helper()
		evs, err := h.st.EventsBySubject(h.ctx, subject, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			if e.Kind == store.KindStep && store.Deref(e.Step) == "deps" {
				phases = append(phases, store.Deref(e.Phase))
			}
		}
		if done, err = h.st.StepDone(h.ctx, subject, "deps"); err != nil {
			t.Fatal(err)
		}
		return phases, done
	}
	h.failsOn("4.0.10", schemaLoad, "boom")
	if err := h.m.Release(h.ctx, sl, h.pool, "released"); err == nil {
		t.Fatal("the release passed")
	}
	if got, done := deps(); !slices.Equal(got, []string{"begin", "ok"}) || !done {
		t.Fatalf("deps rows %q, done %v", got, done)
	}
	h.pool.MiseTools["ruby"] = "4.1.0" // another version: deps has work again, and fails
	h.failsOn("4.1.0", bundle, "boom")
	if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "released"); err == nil {
		t.Fatal("the resumed release passed")
	}
	if got, done := deps(); !slices.Equal(got, []string{"begin", "ok", "begin", "fail"}) || done {
		t.Fatalf("after a second run that failed: deps rows %q, done %v", got, done)
	}
	h.fails = nil
	if err := h.m.Release(h.ctx, h.slot(sl.Name), h.pool, "released"); err != nil {
		t.Fatal(err)
	}
	if got, done := deps(); !slices.Equal(got, []string{"begin", "ok", "begin", "fail", "begin", "ok"}) || !done {
		t.Fatalf("after a run that passed: deps rows %q, done %v", got, done)
	}
}

// An adopted version that is gone stays adopted, said once.
func TestAnAdoptedVersionThatIsNoLongerInstalledStays(t *testing.T) {
	h := rubyPool(t)
	sl, pr := h.claimedCheckout(7, h.shaPR7)
	h.installed["ruby"] = []string{"4.0.9"}
	for range 3 {
		if c, ok := h.candidate(); ok {
			t.Fatalf("candidate %+v older than the adopted version", c)
		}
	}
	if evs := h.kinds("pool.tool_missing"); len(evs) != 1 || evs[0].Level != "warn" || !strings.Contains(evs[0].Message, "4.0.10") {
		t.Fatalf("pool.tool_missing events = %+v", evs)
	}
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, h.shaPR7); err != nil {
		t.Fatal(err)
	}
	if got := rubyAt(t, sl.Path); got != "4.0.10" {
		t.Fatalf("the slot moved to %s", got)
	}
	h.installed["ruby"] = []string{"4.0.9", "4.0.10"}
	h.candidate()
	h.installed["ruby"] = []string{"4.0.9"}
	h.candidate()
	if evs := h.kinds("pool.tool_missing"); len(evs) != 2 {
		t.Fatalf("a second loss: %d events", len(evs))
	}
}

func TestATrialsCauseLine(t *testing.T) {
	for out, want := range map[string]string{
		headerError: "fatal error: 'jemalloc/jemalloc.h' file not found",
		"Gem::Ext::BuildError: ERROR: Failed to build gem native extension.\nAn error occurred while installing example_gem (1.2.3), and Bundler cannot continue.\nIn Gemfile:\n  example_gem": "An error occurred while installing example_gem (1.2.3)",
		"rails aborted!\nMissing table\n\nTasks: TOP => db:seed\n(See full trace by running task with --trace)":                                                                                "Missing table",
		"": "exit 1",
	} {
		if got := trialCause(&execx.ExitError{Code: 1, Stderr: out}); got != want {
			t.Errorf("trialCause(%q) = %q, want %q", out, got, want)
		}
	}
	if got := trialCause(context.DeadlineExceeded); got != "timed out" {
		t.Errorf("a timeout = %q", got)
	}
}

// The render right before post_checkout puts back the mise file alone: a
// copied file that the setup made the slot's own stays as the setup left it.
func TestTheRenderBeforePostCheckoutKeepsWhatTheSetupWrote(t *testing.T) {
	h := rubyPool(t)
	h.pool.CopyFiles = append(h.pool.CopyFiles, "slot.yml")
	writeFile(t, filepath.Join(h.main, "slot.yml"), "db: main\n")
	h.onScript = func(script, dir string) {
		if script == "bin/worktree-setup" {
			writeFile(t, filepath.Join(dir, "slot.yml"), "db: review1\n")
		}
	}
	if got := readFile(t, filepath.Join(h.provisioned(1).Path, "slot.yml")); got != "db: review1\n" {
		t.Fatalf("the slot's file = %q", got)
	}
}

// Another version runs post_checkout again whatever the rendered file looks
// like: the hash is that of the versions rendered, not of the file read back.
func TestAnotherVersionRunsPostCheckoutAgainWithALargeMiseFile(t *testing.T) {
	h := rubyPool(t)
	writeFile(t, filepath.Join(h.main, MiseLocalDotted), "[env]\nBIG = \""+strings.Repeat("x", 2<<20)+"\"\n")
	sl, pr := h.claimedCheckout(7, h.shaPR7)
	h.clearScripts()
	for i, sel := range []string{"4", "4.0.9", "4.0.9"} {
		h.pool.MiseTools["ruby"] = sel
		if err := h.m.Checkout(h.ctx, sl, pr, h.pool, h.shaPR7); err != nil {
			t.Fatal(err)
		}
		if got, want := len(h.scriptCalls(bundle)), min(i, 1); got != want {
			t.Fatalf("checkout %d on %s: post_checkout ran %d times, want %d", i, sel, got, want)
		}
	}
}

// The trial ends with a round's own Ruby check: a login shell that runs
// another version than the checkout's fails it, though every command passed.
func TestATrialFailsOnALoginShellThatRunsAnotherRuby(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.shellRuby = "4.0.10"
	cause, err := h.try("review1", h.wantCandidate("4.1.0"))
	if err != nil || !strings.HasPrefix(cause, "ready: the checkout pins Ruby 4.1.0") || !strings.HasSuffix(cause, "runs 4.0.10") {
		t.Fatalf("TryTool = %q, %v", cause, err)
	}
	if got := rubyAt(t, h.slot("review1").Path); got != "4.0.10" {
		t.Fatalf("the pool moved to %s", got)
	}
}

// A round or an operator that comes while the trial fetches the base wins:
// the trial takes no pool's last free slot, and no pinned one.
func TestATrialYieldsToWhatCameDuringItsFetch(t *testing.T) {
	for name, meanwhile := range map[string]func(h *harness){
		"a round took the other slot": func(h *harness) {
			pr := h.pr(h.repo().ID, 7, h.shaPR7, store.PRQueued)
			if _, err := h.st.ClaimSlot(h.ctx, pr.ID, h.slot("review9").ID); err != nil {
				h.t.Error(err)
			}
		},
		"the slot was pinned": func(h *harness) {
			if err := h.m.Pin(h.ctx, h.slot("review1")); err != nil {
				h.t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			h.provisioned(1)
			h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
			c := h.wantCandidate("4.1.0")
			var before store.Slot
			h.atFetch(func() { meanwhile(h); before = h.slot("review1") })
			h.clearScripts()
			if _, err := h.try("review1", c); !errors.Is(err, store.ErrConflict) {
				t.Fatalf("TryTool = %v, want a conflict", err)
			}
			got := h.slot("review1")
			if got.State != store.SlotFree || got.Pinned != before.Pinned || store.Deref(got.LockSHA) != store.Deref(before.LockSHA) || len(h.scriptCalls("")) != 0 {
				t.Fatalf("slot = %+v, want it as it was", got)
			}
		})
	}
}

// A person's commit made while the trial fetches the base, or in the slot of
// a trial a stop cut, stays: the guard runs right before each reset.
func TestATrialNeverResetsAPersonsCommit(t *testing.T) {
	t.Run("during the fetch", func(t *testing.T) {
		h := rubyPool(t)
		sl := h.provisioned(1)
		h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
		mine := ""
		h.atFetch(func() { mine = commitIn(t, sl.Path) })
		_, err := h.try("review1", h.wantCandidate("4.1.0"))
		wantHold(t, err, HoldUnpushed)
		got := h.slot("review1")
		if head := strings.TrimSpace(gitT(t, sl.Path, "rev-parse", "HEAD")); head != mine || got.State != store.SlotFree || got.LockSHA == nil {
			t.Fatalf("HEAD %s, want %s; slot %+v", head, mine, got)
		}
	})
	t.Run("after a stop", func(t *testing.T) {
		h := rubyPool(t)
		sl := h.provisioned(1)
		h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
		c := h.wantCandidate("4.1.0")
		ctx, stop := context.WithCancel(h.ctx)
		h.fails = func(string, string) string { stop(); return "killed" }
		if _, err := h.tryCtx(ctx, "review1", c); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		h.fails = nil
		mine := commitIn(t, sl.Path)
		h.clearScripts()
		wantHold(t, h.m.ProvisionPool(h.ctx, h.pool, 1), HoldUnpushed)
		if head := strings.TrimSpace(gitT(t, sl.Path, "rev-parse", "HEAD")); head != mine || len(h.scriptCalls("")) != 0 {
			t.Fatalf("HEAD %s, want %s; %d scripts ran", head, mine, len(h.scriptCalls("")))
		}
		if got := h.slot("review1"); got.State != store.SlotProvisioning {
			t.Fatalf("slot %s, want it to wait", got.State)
		}
	})
}

// A way back that a service's outage cut waits for the service: the next
// provisioning proves the slot.
func TestAWayBackDuringAnOutageWaits(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	down := "MySQL refuses"
	h.m = h.newManager(Deps{ServiceDown: func(context.Context, config.Pool) string { return down }})
	h.fails = func(script, _ string) string {
		if script == schemaLoad && down != "" {
			return "Can't connect"
		}
		return ""
	}
	if _, err := h.try("review1", h.wantCandidate("4.1.0")); err == nil || h.slot("review1").State != store.SlotProvisioning {
		t.Fatalf("TryTool = %v, slot %s", err, h.slot("review1").State)
	}
	down = ""
	h.clearScripts()
	if sl := h.provisioned(1); sl.State != store.SlotFree || len(h.scriptCalls(schemaLoad)) != 1 || rubyAt(t, sl.Path) != "4.0.10" {
		t.Fatalf("slot = %+v", sl)
	}
}

// Every setup command of a trial runs on the candidate, also after one that
// wrote another version into the mise file.
func TestEverySetupCommandOfATrialRunsOnTheCandidate(t *testing.T) {
	h := rubyPool(t)
	h.pool.Setup = append(h.pool.Setup, "bin/second")
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.onScript = func(script, dir string) {
		if script == "bin/worktree-setup" {
			writeFile(t, filepath.Join(dir, MiseLocalDotted), "[tools]\nruby = \"4.0.10\"\n")
		}
	}
	h.failsOn("4.1.0", "bin/second", "boom")
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil || cause != "setup: boom" {
		t.Fatalf("TryTool = %q, %v", cause, err)
	}
}

// A trial installs nothing: mise's automatic install of the tool is off for all it runs,
// and only for that.
func TestATrialInstallsNoVersion(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	c := h.wantCandidate("4.1.0")
	ran := func(want string) {
		t.Helper()
		n := 0
		for _, call := range h.run.calls {
			if _, script := parseMiseExec(call); !script && call.Name != execx.LoginShell() {
				continue
			}
			n++
			if got := call.Env[noInstallKey]; got != want {
				t.Errorf("%s: %s = %q, want %q", call.Label, noInstallKey, got, want)
			}
		}
		if n == 0 {
			t.Error("nothing ran")
		}
		h.run.reset()
	}
	ran("")
	if cause, err := h.try("review1", c); err != nil || cause != "" {
		t.Fatalf("TryTool = %q, %v", cause, err)
	}
	ran("ruby")
	if err := h.m.Repair(h.ctx, h.slot("review1"), h.pool); err != nil {
		t.Fatal(err)
	}
	ran("")
}

// A candidate that is gone, before its trial or in the middle of it, is no
// answer about the version.
func TestACandidateThatIsUninstalledIsNotTried(t *testing.T) {
	h := rubyPool(t)
	before := h.provisioned(1)
	gone := h.installed["ruby"]
	h.installed["ruby"] = append(slices.Clone(gone), "4.1.0")
	c := h.wantCandidate("4.1.0")
	h.installed["ruby"] = gone
	h.clearScripts()
	if _, err := h.try("review1", c); !errors.Is(err, store.ErrConflict) || len(h.scriptCalls("")) != 0 {
		t.Fatalf("TryTool = %v, %d scripts ran", err, len(h.scriptCalls("")))
	}
	if got := h.slot("review1"); got.State != store.SlotFree || store.Deref(got.LockSHA) != store.Deref(before.LockSHA) {
		t.Fatalf("slot = %+v", got)
	}
	h.installed["ruby"] = append(slices.Clone(gone), "4.1.0")
	h.fails = func(script, dir string) string {
		if script == bundle && rubyAt(t, dir) == "4.1.0" {
			h.installed["ruby"] = gone
			return "ruby: command not found"
		}
		return ""
	}
	if cause, err := h.try("review1", c); err == nil || cause != "" || h.slot("review1").State != store.SlotFree {
		t.Fatalf("TryTool = %q, %v; slot %s", cause, err, h.slot("review1").State)
	}
	h.installed["ruby"] = append(slices.Clone(gone), "4.1.0")
	h.wantCandidate("4.1.0")
}

// A failure counts for the commit it was tried at: a fix that reaches the
// clone while the trial runs is a changed base.
func TestAFixThatLandsDuringATrialIsTried(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.failsOn("4.1.0", bundle, headerError)
	fixed := false
	h.onScript = func(script, _ string) {
		if script == "bin/worktree-setup" && !fixed {
			fixed = true
			h.pushBase("Gemfile.lock", "GEM fixed\n")
		}
	}
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil || cause == "" {
		t.Fatalf("TryTool = %q, %v", cause, err)
	}
	h.fails = nil
	h.now = h.now.Add(24 * time.Hour)
	if _, err := h.try("review1", h.wantCandidate("4.1.0")); err != nil {
		t.Fatal(err)
	}
	if got := rubyAt(t, h.slot("review1").Path); got != "4.1.0" {
		t.Fatalf("the slot runs %s: the fixed base was not tried", got)
	}
}

// A slot in use since before the pool's versions were exact still names the
// selector in its mise file, and a continued round runs no checkout: its
// file gets the adopted version. A person's file, a slot of theirs and an
// exact older version, whose installs are the slot's, stay.
func TestASlotInUseWithASelectorInItsFileGetsTheAdoptedVersion(t *testing.T) {
	floating := func(h *harness, dir string) {
		out, err := RenderMiseLocal([]byte(readFile(h.t, filepath.Join(dir, MiseLocalDotted))), nil, nil, map[string]string{"ruby": "4"})
		if err != nil {
			h.t.Fatal(err)
		}
		writeFile(h.t, filepath.Join(dir, MiseLocalDotted), string(out))
	}
	for name, tc := range map[string]struct {
		set  func(h *harness, sl store.Slot)
		want string
	}{
		"held": {func(h *harness, sl store.Slot) { floating(h, sl.Path) }, "4.0.10"},
		"busy": {func(h *harness, sl store.Slot) {
			floating(h, sl.Path)
			if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{sl.State}, store.SlotBusy, nil); err != nil {
				h.t.Fatal(err)
			}
		}, "4.0.10"},
		"pinned": {func(h *harness, sl store.Slot) {
			floating(h, sl.Path)
			if err := h.m.Pin(h.ctx, sl); err != nil {
				h.t.Fatal(err)
			}
		}, "4"},
		"a person's agent": {func(h *harness, sl store.Slot) {
			floating(h, sl.Path)
			h.snap = herdr.Snapshot{Agents: []herdr.AgentInfo{{PaneID: "p1", Name: "mine", Agent: "claude", Cwd: sl.Path}}}
		}, "4"},
		"a person's file": {func(h *harness, sl store.Slot) {
			writeFile(h.t, filepath.Join(sl.Path, MiseLocalDotted), "[tools]\nruby = \"4\"\n")
		}, "4"},
		"an exact version": {func(h *harness, _ store.Slot) {
			if err := h.st.SetKV(h.ctx, KVPoolTool(h.pool.Repo, "ruby"), `{"version":"4.1.0"}`); err != nil {
				h.t.Fatal(err)
			}
		}, "4.0.10"},
	} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			sl, _ := h.claimedCheckout(7, h.shaPR7)
			h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
			tc.set(h, sl)
			h.clearScripts()
			if err := h.m.PinTools(h.ctx, h.pool); err != nil {
				t.Fatal(err)
			}
			if got := rubyAt(t, sl.Path); got != tc.want || len(h.scriptCalls("")) != 0 {
				t.Fatalf("the slot's file names %s, %d scripts ran; want %s and none", got, len(h.scriptCalls("")), tc.want)
			}
		})
	}
}

// Every setup command runs on the versions the slot is proved on, whatever
// an earlier one wrote into the mise file: the trial on all of the pool's
// tools, and the way back, whose slot would else fail on the version that
// was just refused.
func TestTheWayBackRunsEveryCommandOnTheAdoptedVersions(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		h := rubyPool(t)
		h.pool.MiseTools["go"] = "1"
		h.installed["go"] = []string{"1.25.0"}
		h.pool.Setup = append(h.pool.Setup, "bin/second")
		h.provisioned(1)
		h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
		h.onScript = func(script, dir string) {
			if script == "bin/worktree-setup" {
				writeFile(t, filepath.Join(dir, MiseLocalDotted), "[tools]\nruby = \"4.1.0\"\ngo = \"1\"\n")
			}
		}
		c := h.wantCandidate("4.1.0")
		ctx, stop := context.WithCancel(h.ctx)
		h.failsOn("4.1.0", "bin/second", "boom")
		if fails := h.fails; stopped {
			h.fails = func(script, dir string) string { stop(); return fails(script, dir) }
		}
		h.run.reset()
		cause, err := h.tryCtx(ctx, "review1", c)
		if stopped {
			h.failsOn("4.1.0", "bin/second", "boom")
			h.provisioned(1)
		} else if err != nil || cause != "setup: boom" {
			t.Fatalf("TryTool = %q, %v", cause, err)
		}
		stop()
		if sl := h.slot("review1"); sl.State != store.SlotFree || rubyAt(t, sl.Path) != "4.0.10" {
			t.Fatalf("stopped %v: slot = %+v on %s", stopped, sl, rubyAt(t, sl.Path))
		}
		for _, call := range h.run.calls {
			if _, script := parseMiseExec(call); script && call.Env["MISE_GO_VERSION"] != "1.25.0" {
				t.Errorf("%s ran on go %q", call.Label, call.Env["MISE_GO_VERSION"])
			}
		}
	}
}

// The Ruby check holds the login shell to the version tried, also when a
// later command, of the setup or of the round's own, wrote the old one back
// into the mise file.
func TestATrialsRubyCheckIsOfTheVersionTried(t *testing.T) {
	for _, writer := range []string{schemaLoad, "bin/prepare"} {
		h := rubyPool(t)
		h.provisioned(1)
		h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
		h.ready.Prepare = []string{"bin/prepare"}
		h.fails = func(script, dir string) string {
			if script == writer {
				writeFile(t, filepath.Join(dir, MiseLocalDotted), "[tools]\nruby = \"4.0.10\"\n")
			}
			return ""
		}
		cause, err := h.try("review1", h.wantCandidate("4.1.0"))
		if err != nil || !strings.HasPrefix(cause, "ready: the checkout pins Ruby 4.1.0") {
			t.Fatalf("%s: TryTool = %q, %v: the old Ruby passed for the new one", writer, cause, err)
		}
	}
}

// The Ruby check has the time the ready commands left of their budget.
func TestATrialsRubyCheckHasTheTimeLeft(t *testing.T) {
	for spent, passes := range map[time.Duration]bool{58 * time.Second: true, time.Minute: false} {
		h := rubyPool(t)
		h.provisioned(1)
		h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
		c := h.wantCandidate("4.1.0")
		slow := true
		h.fails = func(script, _ string) string {
			if script == readyProbe && slow {
				slow = false
				h.now = h.now.Add(spent)
			}
			return ""
		}
		h.run.reset()
		cause, err := h.try("review1", c)
		if err != nil || (cause == "") != passes {
			t.Fatalf("after %s: TryTool = %q, %v", spent, cause, err)
		}
		for _, call := range h.run.calls {
			if passes && call.Name == execx.LoginShell() && call.Args[1] == RubyCheckCommand && call.Timeout != 2*time.Second {
				t.Errorf("the check had %s, want the 2s left", call.Timeout)
			}
		}
	}
}

// A candidate that went while its trial passed was not what ran: nothing is
// adopted, and nothing is held against it.
func TestATrialThatPassedWithoutItsVersionAdoptsNothing(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	gone := h.installed["ruby"]
	h.installed["ruby"] = append(slices.Clone(gone), "4.1.0")
	h.onScript = func(script, _ string) {
		if script == bundle {
			h.installed["ruby"] = gone
		}
	}
	if cause, err := h.try("review1", h.wantCandidate("4.1.0")); err == nil || cause != "" || strings.Contains(err.Error(), "%!") {
		t.Fatalf("TryTool = %q, %v; want an error", cause, err)
	}
	if sl := h.slot("review1"); sl.State != store.SlotFree || rubyAt(t, sl.Path) != "4.0.10" {
		t.Fatalf("slot = %+v on %s", sl, rubyAt(t, sl.Path))
	}
	h.onScript = nil
	h.installed["ruby"] = append(slices.Clone(gone), "4.1.0")
	h.wantCandidate("4.1.0")
}

// PinTools writes what a checkout would render, and only where that changes
// nothing but the open selectors: a round may be at work in the slot, whose
// installs are for the rest of its file. Any other difference waits for the
// next checkout, and a file too large to read is an error.
func TestPinToolsChangesNothingButTheOpenSelectors(t *testing.T) {
	h := rubyPool(t)
	sl, _ := h.claimedCheckout(7, h.shaPR7)
	h.pool.MiseTools["node"] = "22"
	h.installed["node"] = []string{"22.2.0"}
	file, main := filepath.Join(sl.Path, MiseLocalDotted), filepath.Join(sl.MainClone, MiseLocalDotted)
	src := readFile(t, main)
	render := func(ruby, node, extra string) string {
		out, err := RenderMiseLocal([]byte(src), StripKeys(h.pool.StripEnv), h.pool.SlotEnv(sl.Name), map[string]string{"ruby": ruby, "node": node})
		if err != nil {
			t.Fatal(err)
		}
		return string(out) + extra
	}
	pinned := render("4.0.10", "22.2.0", "")
	for name, tc := range map[string]struct {
		file, main string
		pins       bool
	}{
		"an open selector":                         {file: render("4", "22.2.0", ""), main: src, pins: true},
		"two open selectors":                       {file: render("4", "22", ""), main: src, pins: true},
		"another exact version of a sibling":       {file: render("4", "22.1.0", ""), main: src},
		"a sibling that names no version":          {file: render("4", "path:/elsewhere", ""), main: src},
		"a task of its own":                        {file: render("4", "22.2.0", "\n[tasks.later]\nrun = \"true\"\n"), main: src},
		"the main clone's file changed since then": {file: render("4", "22.2.0", ""), main: src + "\n[settings]\njobs = 3\n"},
	} {
		t.Run(name, func(t *testing.T) {
			writeFile(t, file, tc.file)
			writeFile(t, main, tc.main)
			if err := h.m.PinTools(h.ctx, h.pool); err != nil {
				t.Fatal(err)
			}
			want := tc.file
			if tc.pins {
				want = pinned
			}
			if got := readFile(t, file); got != want {
				t.Fatalf("file = %q, want %q", got, want)
			}
		})
	}
	large := render("4", "22.2.0", "\n# "+strings.Repeat("x", pinFileMax))
	writeFile(t, file, large)
	if err := h.m.PinTools(h.ctx, h.pool); err == nil || readFile(t, file) != large {
		t.Fatalf("PinTools on a large file = %v", err)
	}
}

// A trial that failed before the version ran anything is no answer about it,
// though the slot then passed on the old one.
func TestATrialThatRanNothingProvesNothing(t *testing.T) {
	h := rubyPool(t)
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	c := h.wantCandidate("4.1.0")
	file := filepath.Join(h.main, MiseLocalDotted)
	good := readFile(t, file)
	writeFile(t, file, "not toml")
	h.m = h.newManager(Deps{ServiceDown: func(context.Context, config.Pool) string {
		writeFile(t, file, good) // put right between the trial and the way back
		return ""
	}})
	if cause, err := h.try("review1", c); err == nil || cause != "" || h.slot("review1").State != store.SlotFree {
		t.Fatalf("TryTool = %q, %v; slot %s", cause, err, h.slot("review1").State)
	}
	if notes, _ := ToolNotes(h.ctx, h.st, h.pool); len(notes) != 0 {
		t.Fatalf("the version is blamed: %q", notes)
	}
}

// A PR that moves the repository to another version of a tool is reviewed on
// that one: on the pool's, every spec would run on the version it replaces.
// The version has to be installed and one the pool's selector allows, and the
// slot is the pool's again for the next PR.
func TestAPRThatChangesItsRubyRunsOnIt(t *testing.T) {
	for name, tc := range map[string]struct {
		base, moved string // what master pins where the PR branched, and later
		pin         string // what the PR pins; "" = it changes another file
		want, says  string
	}{
		"installed":                 {pin: "4.1.0", want: "4.1.0", says: "PR #7: it pins ruby 4.1.0: the slot runs 4.1.0, not the pool's 4.0.10"},
		"a selector":                {pin: "4.1", want: "4.1.0", says: "PR #7: it pins ruby 4.1: the slot runs 4.1.0, not the pool's 4.0.10"},
		"an older one":              {base: "4.0.10", pin: "4.0.9", want: "4.0.9", says: "PR #7: it pins ruby 4.0.9: the slot runs 4.0.9, not the pool's 4.0.10"},
		"not installed":             {pin: "4.2.0", want: "4.0.10", says: "PR #7: it pins ruby 4.2.0, which is not installed: the slot runs 4.0.10"},
		"another range":             {pin: "3.4.1", want: "4.0.10", says: `PR #7: it pins ruby 3.4.1, which mise_tools ("4") does not allow: the slot runs 4.0.10`},
		"spelled as a range":        {pin: "4.2", want: "4.0.10", says: "PR #7: it pins ruby 4.2, which reads as a range here: the slot runs 4.0.10"},
		"no version":                {pin: "$(reboot)", want: "4.0.10"},
		"the pool's":                {pin: "4.0.10", want: "4.0.10"},
		"untouched":                 {want: "4.0.10"},
		"untouched, and base moved": {base: "4.0.9", moved: "4.0.10", want: "4.0.10"},
	} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			work := h.ownOrigin(t)
			master := func(version string) string {
				gitT(t, work, "switch", "--quiet", "--detach", "origin/master")
				writeFile(t, filepath.Join(work, ".ruby-version"), version+"\n")
				gitT(t, work, "add", "--", ".ruby-version")
				gitT(t, work, "commit", "--quiet", "-m", "ruby "+version)
				gitT(t, work, "push", "--quiet", "origin", "HEAD:refs/heads/master")
				gitT(t, work, "fetch", "--quiet", "origin")
				return gitT(t, work, "rev-parse", "HEAD")
			}
			fork := gitT(t, work, "rev-parse", "origin/master")
			if tc.base != "" {
				fork = master(tc.base)
			}
			if tc.moved != "" {
				master(tc.moved)
			}
			gitT(t, h.main, "fetch", "--quiet", "origin")
			file, content := ".ruby-version", tc.pin+"\n"
			if tc.pin == "" {
				file, content = "README", "a change\n"
			}
			sha := pushPR(t, work, 7, fork, file, content)
			h.provisioned(1)
			h.installed["ruby"] = append(h.installed["ruby"], "4.1.0", "3.4.1", "4.2")
			sl, _ := h.claimedCheckout(7, sha)
			if got := rubyAt(t, sl.Path); got != tc.want {
				t.Errorf("the slot runs ruby %s, want %s", got, tc.want)
			}
			says := ""
			for _, e := range h.kinds("slot.tool_pin") {
				says += e.Message
			}
			if says != tc.says {
				t.Errorf("the event = %q, want %q", says, tc.says)
			}
			if err := h.m.Release(h.ctx, sl, h.pool, "closed"); err != nil {
				t.Fatal(err)
			}
			if got := rubyAt(t, sl.Path); got != "4.0.10" {
				t.Errorf("the released slot runs ruby %s, want the pool's 4.0.10", got)
			}
		})
	}
}

// A version that does not set up in the slot leaves the PR on the pool's: a
// review on the version before says more than none.
func TestAPRWhoseRubyDoesNotSetUpIsReviewedOnThePools(t *testing.T) {
	h := rubyPool(t)
	work := h.ownOrigin(t)
	sha := pushPR(t, work, 7, gitT(t, work, "rev-parse", "origin/master"), ".ruby-version", "4.1.0\n")
	h.provisioned(1)
	h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
	h.failsOn("4.1.0", bundle, headerError)
	fails, installs := h.fails, []string(nil)
	h.fails = func(s, dir string) string {
		if s == bundle {
			installs = append(installs, rubyAt(t, dir))
		}
		return fails(s, dir)
	}
	sl, _ := h.claimedCheckout(7, sha)
	if got := rubyAt(t, sl.Path); got != "4.0.10" || store.Deref(sl.CheckedOutSHA) != sha {
		t.Fatalf("the slot runs ruby %s at %s, want 4.0.10 at %s", got, store.Deref(sl.CheckedOutSHA), sha)
	}
	// The install that failed may have taken packages away: the pool's runs again, though its lockfiles are those recorded.
	if !slices.Equal(installs, []string{"4.1.0", "4.0.10"}) || sl.LockSHA == nil {
		t.Errorf("installs = %q, lock %v; want one on the PR's version, then one on the pool's", installs, store.Deref(sl.LockSHA))
	}
	evs := h.kinds("slot.tool_pin")
	if len(evs) != 2 || evs[1].Level != "warn" || !strings.Contains(evs[1].Message, "goes back to the pool's: ") || !strings.Contains(evs[1].Message, "jemalloc") {
		t.Fatalf("events = %+v", evs)
	}
}

// What a PR changes is read from the branch it merges into, and once it
// merged from that branch before it: from the pool's base, a PR into a
// release branch would take the branch's pin for its own, and a merged PR
// changes nothing.
func TestAPRsPinIsReadFromItsOwnBase(t *testing.T) {
	for name, tc := range map[string]struct {
		merged, noBase, old bool
		want                string
	}{
		"into a release branch":                {want: "4.0.10"},
		"into one the clone has as it was":     {old: true, want: "4.0.10"},
		"into a branch the clone has not":      {noBase: true, want: "4.1.0"},
		"merged":                               {merged: true, want: "4.1.0"},
		"merged, its base not in the registry": {merged: true, noBase: true, want: "4.0.10"},
	} {
		t.Run(name, func(t *testing.T) {
			h := rubyPool(t)
			work := h.ownOrigin(t)
			before := gitT(t, work, "rev-parse", "origin/master")
			pinned := pushPR(t, work, 7, before, ".ruby-version", "4.1.0\n")
			base, branch := &before, "master"
			sha := pinned
			if tc.merged {
				gitT(t, work, "push", "--quiet", "origin", pinned+":refs/heads/master")
			} else { // the release branch moved to 4.1.0, and the PR changes another file of it
				if tc.old {
					gitT(t, work, "push", "--quiet", "origin", before+":refs/heads/release-4")
					gitT(t, h.main, "fetch", "--quiet", "origin")
				}
				gitT(t, work, "push", "--quiet", "origin", pinned+":refs/heads/release-4")
				sha, branch, base = pushPR(t, work, 7, pinned, "README", "a change\n"), "release-4", &pinned
			}
			if tc.noBase {
				base, branch = nil, "gone"
			}
			if !tc.old {
				gitT(t, h.main, "fetch", "--quiet", "origin")
			}
			h.provisioned(1)
			h.installed["ruby"] = append(h.installed["ruby"], "4.1.0")
			pr := h.pr(h.repo().ID, 7, sha, store.PRQueued)
			pr.BaseRef, pr.BaseSHA = &branch, base
			if tc.merged {
				pr.GHState = store.GHMerged
			}
			sl, err := h.m.Claim(h.ctx, pr, h.pool)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.m.Checkout(h.ctx, sl, pr, h.pool, sha); err != nil {
				t.Fatal(err)
			}
			if got := rubyAt(t, sl.Path); got != tc.want {
				t.Errorf("the slot runs ruby %s, want %s", got, tc.want)
			}
		})
	}
}
