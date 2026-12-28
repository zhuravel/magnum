package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

const (
	missingHeader = "fatal error: 'jemalloc/jemalloc.h' file not found"
	missingGem    = "Gems are absent: ruby-jemalloc-0.4.2 (Bundler::GemNotFound)"
	setupPool     = "talkable/talkable"
)

// pooled is a harness whose pool has slots review1 to review<n>.
func pooled(t *testing.T, n int, mods ...func(*harness)) *harness {
	t.Helper()
	h := newHarness(t, append([]func(*harness){func(h *harness) {
		p := &h.cfg.Pools[0]
		p.Max = n
		p.SchemaPaths, p.ResetDB = []string{"db/"}, []string{"bin/rails db:schema:load"}
	}}, mods...)...)
	for i := 2; i <= n; i++ {
		addPoolSlot(h, i)
	}
	return h
}

// depsFails is a dependency step's error in slot sl, whose bundler output
// ends a gem's native build with the compiler's error.
func depsFails(t *testing.T, sl store.Slot) error {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "attention", "testdata", "bundler_native.txt"))
	if err != nil {
		t.Error(err)
	}
	return fmt.Errorf("slots: deps %s: bin/setup-deps: %w", sl.Name, &execx.ExitError{
		Cmd:  execx.Cmd{Name: "mise", Args: []string{"-C", sl.Path, "exec", "--", "env", "SECRET_SETTING=hunter2", "bin/setup-deps"}},
		Code: 5, Stderr: strings.ReplaceAll(string(b), "/pool/example", sl.Path)})
}

// machineTools is what every slot's dependency step depends on: broken until
// it is fixed.
type machineTools struct {
	mu    sync.Mutex
	fixed bool
	runs  []string // "<step>:<slot>"
}

func (m *machineTools) fix() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fixed = true
}

func (m *machineTools) all() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.runs)
}

// breakTools makes each step of steps fail its dependency step in every slot.
func breakTools(t *testing.T, h *harness, steps ...string) *machineTools {
	t.Helper()
	m := &machineTools{}
	h.sl.mu.Lock()
	defer h.sl.mu.Unlock()
	h.sl.setup = func(step string, sl store.Slot) (string, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if !slices.Contains(steps, step) {
			return "", nil
		}
		m.runs = append(m.runs, step+":"+sl.Name)
		if m.fixed {
			return stepDeps, nil
		}
		return stepDeps, depsFails(t, sl)
	}
	return m
}

// passes makes the dependency step of every slot run and pass.
func passes(h *harness) {
	h.sl.mu.Lock()
	defer h.sl.mu.Unlock()
	h.sl.setup = func(string, store.Slot) (string, error) { return stepDeps, nil }
}

// setupOf is the pool's shared setup failure in the registry, nil for none.
func (h *harness) setupOf() *SharedSetup {
	h.t.Helper()
	raw, _ := h.kvOf(KVSharedSetup)
	all := ParseSharedSetups(raw)
	if len(all) == 0 {
		return nil
	}
	return all[0]
}

// failSetup makes step of slot name fail with text, for pr (nil: none).
func (h *harness) failSetup(name, step, text string, pr *store.PR) {
	h.t.Helper()
	_ = h.e.setups.step(h.ctx, h.slot(name), h.cfg.Pools[0], pr, step, func(ctx context.Context) error {
		err := errors.New(text)
		if strings.Contains(text, "deps "+name+":") {
			slots.NoteScripts(ctx, stepDeps, err)
		}
		return err
	})
	h.settle()
}

// setupEvents are the events of kind, with their data.
func (h *harness) setupEvents(kind string) []store.Event {
	h.t.Helper()
	evs, err := h.st.EventsOfKindsSince(h.ctx, time.Time{}, kind)
	if err != nil {
		h.t.Fatal(err)
	}
	return evs
}

// linedUp opens PRs numbers beside the baseline, each at its first head, and
// queues them.
func (h *harness) linedUp(numbers ...int) {
	h.t.Helper()
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	specs := []prSpec{{n: 1, head: "base1"}}
	for _, n := range numbers {
		specs = append(specs, prSpec{n: n, head: fmt.Sprintf("%c1", 'a'+n)})
	}
	h.open(specs...)
	h.tick()
}

// stallRelease leaves slot name in releasing, long ago.
func stallRelease(h *harness, name string) {
	h.t.Helper()
	sl := h.slot(name)
	if err := h.st.TransitionSlot(h.ctx, sl.ID, []string{sl.State}, store.SlotReleasing, nil); err != nil {
		h.t.Fatal(err)
	}
}

// The night of 2026-12-25: two rounds of two PRs fail the schema load, then a
// repair and a release fail their dependency step, all for one missing
// header. The operator gets one toast, magnum one try at a time, no PR pays
// an attempt, and once the header is there one try passes and everything
// goes on with no command.
func TestOneCauseInEverySlotIsOneAlertAndHealsByItself(t *testing.T) {
	h := pooled(t, 3)
	tools := breakTools(t, h, "prove", "repair", "release")
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if in.Readiness.ResetFailed != nil {
			in.Readiness.ResetFailed(h.ctx, missingGem)
		}
		return posted(in.TargetSHA, 0), nil
	}
	h.linedUp(2, 3)
	h.advance(5 * time.Minute)
	h.tick()
	h.wantState(2, store.PRReviewed)
	h.wantState(3, store.PRReviewed)
	r := h.setupOf()
	if !r.Open() || len(r.Slots) != 2 || len(r.PRs) != 2 || r.Causes() != missingGem {
		t.Fatalf("shared failure = %+v, want one of two slots and two PRs that names the gem", r)
	}
	if got := toastsWith(h, missingGem); len(got) != 1 {
		t.Fatalf("toasts = %q, want one that names the cause", got)
	}
	names := r.SlotNames()
	breakSlot(h, names[0], "schema reset failed in two rounds: "+missingGem)
	stallRelease(h, names[1])

	// One try at a time: half an hour after the opening, then an hour later.
	h.advance(29 * time.Minute)
	h.tick()
	if got := tools.all(); len(got) != 0 {
		t.Fatalf("tried %q within half an hour of the opening", got)
	}
	h.advance(time.Minute)
	h.tick()
	h.tick()
	if got := tools.all(); len(got) != 1 {
		t.Fatalf("tries = %q, want one", got)
	}
	for range 40 { // twenty hours; the first tick of each may queue the reconcile
		h.advance(30 * time.Minute)
		h.tick()
		h.tick()
	}
	if r = h.setupOf(); !r.Open() || len(r.Faults) != 2 || !strings.Contains(r.Causes(), missingHeader) || len(r.Slots) != 2 {
		t.Fatalf("shared failure = %+v, want the header's cause joined and both slots", r)
	}
	runs := tools.all()
	if len(runs) > 8 || !slices.Contains(runs, "prove:"+names[0]) || !slices.Contains(runs, "release:"+names[1]) {
		t.Fatalf("tries in twenty hours = %q, want both slots, a few of each", runs)
	}
	if got := h.nh.shown(); len(slices.DeleteFunc(slices.Clone(got), func(s string) bool {
		return strings.Contains(s, "reviewed") || strings.Contains(s, "review") && !strings.Contains(s, "setup")
	})) != 1 {
		t.Fatalf("toasts = %q, want the one of the shared failure beside the reviews'", got)
	}

	tools.fix()
	before := len(tools.all())
	for range 20 {
		h.advance(30 * time.Minute)
		h.tick()
		h.tick()
	}
	if r = h.setupOf(); r.Open() {
		t.Fatalf("still open after a slot passed: %+v", r)
	}
	for _, n := range names {
		if sl := h.slot(n); sl.State != store.SlotFree {
			t.Errorf("%s is %s, want free with no command", n, sl.State)
		}
	}
	if got := tools.all()[before:]; len(got) != 2 {
		t.Errorf("after the fix: %q, want the try that passed and the other slot", got)
	}
	evs := h.setupEvents(eventSharedSetupEnded)
	if len(evs) != 1 || evs[0].Level != "info" || !strings.Contains(string(evs[0].Data), `"ended_by":"code"`) {
		t.Fatalf("end events = %+v, want one, by code", evs)
	}
	if h.pr(2).Attempts != 0 || h.pr(3).Attempts != 0 || h.pr(2).State != store.PRReviewed || h.pr(3).State != store.PRReviewed {
		t.Errorf("PRs: %+v, %+v, want both reviewed with no attempt", h.pr(2), h.pr(3))
	}
	if n := len(h.events(eventSharedSetup)); n != 1 {
		t.Errorf("%d openings, want 1", n)
	}
}

// A PR that failed alone paid its three attempts and was parked. When a
// second slot fails the same way for another PR, the first goes back in line
// with its attempts, and neither pays again; the dispatch of everything else
// goes on (no infrastructure pause).
func TestAPRParkedOnASharedSetupFailureGoesBackInLineWithItsAttempts(t *testing.T) {
	h := pooled(t, 2)
	tools := breakTools(t, h, "checkout")
	h.linedUp(2)
	for range 4 {
		h.advance(10 * time.Minute)
		h.tick()
	}
	pr := h.wantState(2, store.PRNeedsAttention)
	if h.setupOf() != nil {
		t.Fatalf("one PR alone opened %+v", h.setupOf())
	}
	if !strings.Contains(deref(pr.LastError), "3 attempts") {
		t.Fatalf("last error = %q", deref(pr.LastError))
	}
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "c1"}, prSpec{n: 3, head: "d1"})
	h.tick()
	h.advance(6 * time.Minute)
	h.tick()
	if r := h.setupOf(); !r.Open() || r.Causes() != missingHeader {
		t.Fatalf("shared failure = %+v, want the header's", r)
	}
	h.tick() // the look after the round that opened it
	if pr := h.wantState(2, store.PRQueued); pr.Attempts != 0 {
		t.Errorf("PR 2 has %d attempts used, want them back", pr.Attempts)
	}
	if _, ok := h.kvOf(KVPRAttention(pr.ID)); ok {
		t.Error("PR 2 still needs attention")
	}
	if _, ok := h.kvOf(KVInfraPausedUntil); ok {
		t.Error("one pool's setup failure paused the dispatch of everything")
	}
	for range 6 { // rounds go on failing on it, and wait longer each time
		h.advance(5 * time.Minute)
		h.tick()
	}
	for n := 2; n <= 3; n++ {
		pr := h.wantState(n, store.PRQueued)
		if pr.Attempts != 0 || pr.NextAttemptAt == nil || !strings.Contains(deref(pr.LastError), "no attempt charged") {
			t.Errorf("PR %d: attempts %d, next %v, %q", n, pr.Attempts, pr.NextAttemptAt, deref(pr.LastError))
		}
	}
	if got := len(tools.all()); got > 14 {
		t.Errorf("%d rounds failed in half an hour, want a backoff", got)
	}
	if got := toastsWith(h, "setup"); len(slices.DeleteFunc(got, func(s string) bool { return strings.Contains(s, "needs attention") })) != 1 {
		t.Errorf("toasts = %q, want one of the shared failure", got)
	}
	tools.fix()
	h.advance(31 * time.Minute)
	h.tick()
	if h.setupOf().Open() {
		t.Error("a round that installed its gems did not end it")
	}
	h.wantState(2, store.PRReviewed)
	h.wantState(3, store.PRReviewed)
}

// What opens a shared failure, and what does not.
func TestWhatOpensASharedSetupFailure(t *testing.T) {
	storetest.Parallel(t)
	const cause = "error: no such file: libfoo.dylib"
	for _, tc := range []struct {
		name string
		do   func(h *harness, a, b *store.PR)
		open bool
	}{
		{"two slots for two PRs", func(h *harness, a, b *store.PR) {
			h.failSetup("review1", stepCheckout, cause, a)
			h.failSetup("review2", stepCheckout, cause, b)
		}, true},
		{"two repairs, which are no PR's", func(h *harness, _, _ *store.PR) {
			h.failSetup("review1", stepRepair, cause, nil)
			h.failSetup("review2", stepRepair, cause, nil)
		}, true},
		{"one PR in two slots", func(h *harness, a, _ *store.PR) {
			h.failSetup("review1", stepCheckout, cause, a)
			h.failSetup("review2", stepCheckout, cause, a)
		}, false},
		{"two PRs in one slot", func(h *harness, a, b *store.PR) {
			h.failSetup("review1", stepCheckout, cause, a)
			h.failSetup("review1", stepCheckout, cause, b)
		}, false},
		{"two faults in two slots", func(h *harness, a, b *store.PR) {
			h.failSetup("review1", stepCheckout, cause, a)
			h.failSetup("review2", stepCheckout, "error: no such table: offers", b)
		}, false},
		{"six hours apart", func(h *harness, a, b *store.PR) {
			h.failSetup("review1", stepCheckout, cause, a)
			h.advance(sharedSetupWindow + time.Minute)
			h.failSetup("review2", stepCheckout, cause, b)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pooled(t, 2)
			h.linedUp(2, 3)
			a, b := h.pr(2), h.pr(3)
			tc.do(h, &a, &b)
			if got := h.setupOf().Open(); got != tc.open {
				t.Fatalf("open = %v, want %v (%+v)", got, tc.open, h.setupOf())
			}
			want := 0
			if tc.open {
				want = 1
			}
			if n := len(h.events(eventSharedSetup)); n != want {
				t.Errorf("%d openings, want %d", n, want)
			}
			if n := len(h.events(eventSetupStepFailed)); n != 2 {
				t.Errorf("%d records, want both failures", n)
			}
		})
	}
}

// A guard's refusal, a full disk, a network failure, a lost race and a
// service of the machine that is down say nothing of the pool's setup.
func TestAFailureThatIsNotTheSetupsIsNotRecorded(t *testing.T) {
	storetest.Parallel(t)
	h, m, _ := serviceHarness(t, true)
	h.cfg.Pools[0].Max = 2
	addPoolSlot(h, 2)
	fail := func(err error) {
		h.sl.mu.Lock()
		h.sl.setup = func(string, store.Slot) (string, error) { return "", err }
		h.sl.mu.Unlock()
		for _, n := range []string{"review1", "review2"} {
			if got := h.e.d.Slots.Repair(h.ctx, h.slot(n), h.cfg.Pools[0]); !errors.Is(got, err) {
				t.Fatalf("repair = %v, want %v", got, err)
			}
		}
	}
	fail(fmt.Errorf("repair: %w", store.ErrConflict))
	fail(fmt.Errorf("repair: %w", slots.ErrLowDisk))
	fail(fmt.Errorf("park: %w", agents.ErrHumanActive))
	fail(slots.ErrHold{Reason: "head_drift"})
	fail(fmt.Errorf("%w: review1 schema reset failed in two rounds: error: no such file: libfoo.dylib", slots.ErrBroken)) // the rounds recorded it
	fail(errors.New("fetch_base: ssh: Could not resolve hostname github.com"))
	m.set(mysqlAddr, true)
	fail(errors.New("error: Can't connect to MySQL server on '127.0.0.1'"))
	if n := len(h.events(eventSetupStepFailed)); n != 0 || h.setupOf() != nil {
		t.Fatalf("%d records, %+v, want none", n, h.setupOf())
	}
	m.set(mysqlAddr, false)
	h.advance(2 * time.Minute)
	fail(errors.New("error: no such file: libfoo.dylib"))
	if !h.setupOf().Open() {
		t.Fatal("the same path does not record a setup's own failure")
	}
}

// openSetup opens a shared failure of review1 and review2, both broken by a
// repair.
func openSetup(t *testing.T, mods ...func(*harness)) (*harness, *machineTools) {
	t.Helper()
	h := pooled(t, 3, mods...)
	tools := breakTools(t, h, "repair", "release", "checkout")
	for _, n := range []string{"review1", "review2"} {
		breakSlot(h, n, "checks failed")
		h.failSetup(n, stepRepair, depsFails(t, h.slot(n)).Error(), nil)
	}
	if !h.setupOf().Open() {
		t.Fatal("two repairs that fail alike opened nothing")
	}
	return h, tools
}

// The registry holds the failure, so a daemon that restarts keeps it with no
// second alert and no early try; one that starts with another config, or
// another build, tries at once, and what passes then was not the code's work.
func TestARestartKeepsASharedSetupFailureAndANewConfigTriesAtOnce(t *testing.T) {
	h, tools := openSetup(t)
	h.advance(10 * time.Minute)
	h.e = New(h.d)
	h.e.trySharedSetups(h.ctx)
	h.settle()
	if r := h.setupOf(); !r.Open() || len(r.Slots) != 2 || len(tools.all()) != 0 {
		t.Fatalf("after a restart: %+v, tries %q; want it as it was", r, tools.all())
	}
	h.cfg.Daemon.MaxRoundsPerPRPerDay++
	h.e = New(h.d)
	tools.fix()
	h.e.trySharedSetups(h.ctx)
	h.settle()
	if got := tools.all(); len(got) != 1 {
		t.Fatalf("tries after a new config = %q, want one at once", got)
	}
	evs := h.setupEvents(eventSharedSetupEnded)
	if len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"ended_by":"build"`) {
		t.Fatalf("end = %+v, want one that names the new config", evs)
	}
	if n := len(toastsWith(h, "one setup failure")); n != 1 {
		t.Errorf("%d toasts, want 1", n)
	}
}

// The tries double from half an hour up to slot_auto_repair_every, one slot
// after the other; with the key at 0 there are none.
func TestTheTriesOfASharedSetupFailureWaitLongerEachTime(t *testing.T) {
	storetest.Parallel(t)
	h, tools := openSetup(t)
	var at []time.Duration
	start := h.clock.Now()
	for range 20 * 12 { // every five minutes for twenty hours
		n := len(tools.all())
		h.e.autoRepairSlots(h.ctx) // which leaves these slots alone
		h.e.trySharedSetups(h.ctx)
		h.settle()
		if len(tools.all()) > n {
			at = append(at, h.clock.Now().Sub(start))
		}
		h.advance(5 * time.Minute)
	}
	m := time.Minute
	if want := []time.Duration{30 * m, 90 * m, 210 * m, 450 * m, 810 * m, 1170 * m}; !slices.Equal(at, want) {
		t.Errorf("tries at %v, want %v", at, want)
	}
	if got := tools.all()[:4]; !slices.Equal(got, []string{"repair:review1", "repair:review2", "repair:review1", "repair:review2"}) {
		t.Errorf("tries = %q, want one slot after the other", got)
	}
	for _, ev := range h.setupEvents("slot.auto_repair_failed") {
		if !strings.Contains(string(ev.Data), `"try_of":"shared_setup"`) { // the incidents' rule reads it
			t.Fatalf("a failed try is on record as the slot's own: %s", ev.Data)
		}
	}

	h, tools = openSetup(t, func(h *harness) { h.cfg.Daemon.SlotAutoRepairEvery.Duration = 0 })
	h.advance(48 * time.Hour)
	h.e.trySharedSetups(h.ctx)
	h.settle()
	if len(tools.all()) != 0 || h.setupOf().How != setupEndNothing {
		t.Errorf("slot_auto_repair_every 0: tries %q, %+v; want none, and an end once nothing keeps it", tools.all(), h.setupOf())
	}
}

// Only a slot of it that passes the step it failed ends it.
func TestWhatEndsASharedSetupFailure(t *testing.T) {
	storetest.Parallel(t)
	pool := func(h *harness) config.Pool { return h.cfg.Pools[0] }
	heldRelease := func(h *harness) {
		sl := h.slot("review1")
		if err := h.st.TransitionSlot(h.ctx, sl.ID, nil, store.SlotHeld, nil); err != nil {
			t.Error(err)
		}
		if err := h.e.d.Slots.Release(h.ctx, h.slot("review1"), pool(h), "x"); err != nil {
			t.Error(err)
		}
	}
	for _, tc := range []struct {
		name string
		do   func(h *harness)
		how  string // "" = it stays open
	}{
		{"a repair somebody asked for", func(h *harness) {
			passes(h)
			_, _ = h.e.repairSlot(h.ctx, "review1", false)
		}, setupEndCommand},
		{"another slot's repair", func(h *harness) {
			h.sl.setup = nil
			_, _ = h.e.repairSlot(h.ctx, "review3", false)
		}, ""},
		{"a checkout that ran no dependency step", func(h *harness) {
			h.sl.setup = nil
			_ = h.e.d.Slots.Checkout(h.ctx, h.slot("review1"), h.pr(2), pool(h), "c1")
		}, ""},
		{"a checkout that installed", func(h *harness) {
			h.sl.setup = func(string, store.Slot) (string, error) { return stepDeps, nil }
			_ = h.e.d.Slots.Checkout(h.ctx, h.slot("review1"), h.pr(2), pool(h), "c1")
		}, setupEndRound},
		{"a release that ran no dependency step", func(h *harness) {
			h.sl.setup = nil
			heldRelease(h)
		}, ""},
		{"a release that installed", func(h *harness) {
			h.sl.setup = func(string, store.Slot) (string, error) { return stepDeps, nil }
			heldRelease(h)
		}, setupEndRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pooled(t, 3)
			h.linedUp(2, 3)
			for _, n := range []string{"review1", "review2"} { // each failed its dependency step
				h.failSetup(n, stepRelease, depsFails(t, h.slot(n)).Error(), nil)
			}
			if r := h.setupOf(); !r.Open() || r.Slots["review1"].Step != stepDeps {
				t.Fatalf("%+v, want one open on the dependency step", r)
			}
			tc.do(h)
			if r := h.setupOf(); r.Open() != (tc.how == "") || r.How != tc.how {
				t.Errorf("open %v, how %q; want how %q", r.Open(), r.How, tc.how)
			}
		})
	}
	t.Run("the operation that failed", func(t *testing.T) { // no script of the pool: git, say
		h := pooled(t, 3)
		h.linedUp(2, 3)
		a, b := h.pr(2), h.pr(3)
		h.failSetup("review1", stepCheckout, "error: no space in the index of offers", &a)
		h.failSetup("review2", stepCheckout, "error: no space in the index of offers", &b)
		h.sl.setup = nil
		if heldRelease(h); !h.setupOf().Open() {
			t.Fatal("a release ended a failure of the checkout")
		}
		_ = h.e.d.Slots.Checkout(h.ctx, h.slot("review1"), a, pool(h), "c1")
		if r := h.setupOf(); r.Open() || r.How != setupEndRound {
			t.Fatalf("%+v, want it ended", r)
		}
	})
	t.Run("a schema load that passes", func(t *testing.T) {
		h := pooled(t, 3)
		h.linedUp(2, 3)
		a, b := h.pr(2), h.pr(3)
		h.failSetup("review1", stepResetDB, missingGem, &a)
		h.failSetup("review2", stepResetDB, missingGem, &b)
		h.sl.setup = func(string, store.Slot) (string, error) { return stepDeps, nil }
		_ = h.e.d.Slots.Checkout(h.ctx, h.slot("review1"), a, pool(h), "c1")
		if !h.setupOf().Open() {
			t.Fatal("a checkout ended a failure of the schema load")
		}
		h.sl.ensureNote = "the schema is current"
		if _, err := h.e.d.Slots.EnsureSchema(h.ctx, h.slot("review1"), pool(h)); err != nil || !h.setupOf().Open() {
			t.Fatalf("a look that loaded nothing ended it (%v)", err)
		}
		h.sl.ensureNote = "loaded the schema of c1"
		if _, err := h.e.d.Slots.EnsureSchema(h.ctx, h.slot("review1"), pool(h)); err != nil {
			t.Fatal(err)
		}
		if r := h.setupOf(); r.Open() || r.How != setupEndRound {
			t.Fatalf("%+v, want it ended", r)
		}
	})
}

// With none of its slots broken, releasing or failed within six hours there
// is nothing to try, and a failure that nothing can end is no alert: it ends.
// A broken slot you pinned is yours, and one that is not keeps it open.
func TestASharedSetupFailureWithNothingToTryEnds(t *testing.T) {
	h, _ := openSetup(t)
	look := func() { h.e.trySharedSetups(h.ctx); h.settle() }
	set := func(n string, pinned bool) {
		if err := h.st.UpdateSlotFields(h.ctx, h.slot(n).ID, func(u *store.SlotUpdate) { u.Set("pinned", pinned) }); err != nil {
			t.Fatal(err)
		}
	}
	set("review1", true)
	set("review2", true)
	h.advance(5 * time.Hour)
	look()
	if r := h.setupOf(); !r.Open() || !r.NextTry.IsZero() {
		t.Fatalf("%+v, want it open with no try while its failures are recent", r)
	}
	set("review2", false)
	h.advance(2 * time.Hour)
	look()
	if !h.setupOf().Open() {
		t.Fatal("it ended with a broken slot of it left")
	}
	set("review2", true)
	look()
	if r := h.setupOf(); r.Open() || r.How != setupEndNothing {
		t.Fatalf("%+v, want it ended with nothing to try", r)
	}
	if evs := h.setupEvents(eventSharedSetupEnded); len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"ended_by":"nothing"`) {
		t.Errorf("end = %+v", evs)
	}
}

// The same failure within a day of its end opens again, and is in the needs
// list, without a second toast; a day later it is news. A single PR that
// fails alone does not open it again.
func TestASharedSetupFailureThatComesBackWithinADayOpensAgainSilently(t *testing.T) {
	h, tools := openSetup(t)
	h.linedUp(2)
	pr := h.pr(2)
	h.advance(30 * time.Hour) // open for longer than a toast's own dedupe
	passes(h)
	if _, err := h.e.repairSlot(h.ctx, "review1", false); err != nil || h.setupOf().Open() {
		t.Fatalf("not ended: %v", err)
	}
	_ = tools
	h.advance(time.Hour)
	text := func(n string) string { return depsFails(t, h.slot(n)).Error() }
	h.failSetup("review3", stepCheckout, text("review3"), &pr)
	if h.setupOf().Open() {
		t.Fatal("one PR's round opened it again")
	}
	h.failSetup("review1", stepRepair, text("review1"), nil)
	if !h.setupOf().Open() {
		t.Fatal("it did not open again")
	}
	if n := len(toastsWith(h, "one setup failure")); n != 1 {
		t.Fatalf("%d toasts, want the first alone", n)
	}
	if _, err := h.e.repairSlot(h.ctx, "review1", false); err != nil {
		t.Fatal(err)
	}
	h.advance(25 * time.Hour)
	h.failSetup("review1", stepRepair, text("review1"), nil)
	if h.setupOf().Open() {
		t.Fatal("one slot opened it a day later")
	}
	h.failSetup("review2", stepRepair, text("review2"), nil)
	if n := len(toastsWith(h, "one setup failure")); n != 2 || !h.setupOf().Open() {
		t.Fatalf("%d toasts, want a second one a day later", n)
	}
}

// A slot of it that now fails on something else leaves it: its own repairs
// and alerts say so. The failure stays open for the others.
func TestASlotThatFailsOnSomethingElseLeavesTheSharedFailure(t *testing.T) {
	h, _ := openSetup(t)
	h.failSetup("review1", stepRepair, "error: no such table: offers", nil)
	r := h.setupOf()
	if !r.Open() || r.Has("review1") || !r.Has("review2") {
		t.Fatalf("%+v, want review2 alone", r)
	}
	if !h.e.setups.holdsLine(h.ctx, h.slot("review1"), missingHeader) ||
		h.e.setups.holdsLine(h.ctx, h.slot("review1"), "error: no such table: offers") {
		t.Error("it holds back an alert of another cause, or not its own")
	}
}

// While it is open no slot of the pool is provisioned, repaired or released
// beside its tries, and no alert of a slot repeats it.
func TestASharedSetupFailuresSlotsGetNoWorkOrToastOfTheirOwn(t *testing.T) {
	h, tools := openSetup(t)
	h.cfg.Pools[0].Min, h.cfg.Pools[0].Max = 5, 5
	stallRelease(h, "review2")
	for range 3 {
		h.advance(2 * time.Minute)
		reconcileNow(h)
		h.e.autoRepairSlots(h.ctx)
		_ = h.e.needSlot(h.ctx, h.cfg.Pools[0], "talkable#2")
		h.settle()
	}
	for _, c := range h.sl.all() {
		if strings.HasPrefix(c, "provision:") || strings.HasPrefix(c, "release:review2") {
			t.Errorf("%s ran beside the tries", c)
		}
	}
	if got := tools.all(); len(got) != 0 {
		t.Errorf("%q before a try was due", got)
	}
	for range releaseResumeCap {
		h.e.noteResumedRelease(h.ctx, h.slot("review2").ID, depsFails(t, h.slot("review2")))
	}
	if n := len(h.events("slot.release_given_up")); n != 0 {
		t.Error("a release was given up for the shared failure")
	}
	for range releaseResumeCap {
		h.e.noteResumedRelease(h.ctx, h.slot("review2").ID, errors.New("park sessions: the pane is gone"))
	}
	if n := len(h.events("slot.release_given_up")); n != 1 {
		t.Errorf("%d give-ups for another cause, want one", n)
	}
	h.e.resetFailed(h.ctx, h.slot("review1"), h.cfg.Pools[0], "talkable/talkable#2", missingHeader)
	h.e.resetFailed(h.ctx, h.slot("review1"), h.cfg.Pools[0], "talkable/talkable#2", missingHeader)
	h.settle()
	if n := len(h.events("slot.schema_reset_failed")); n != 2 {
		t.Errorf("%d events of the failed resets, want both", n)
	}
	if got := toastsWith(h, "schema reset failing"); len(got) != 0 {
		t.Errorf("toasts = %q, want none of the slot", got)
	}
	h.e.resetFailed(h.ctx, h.slot("review3"), h.cfg.Pools[0], "talkable/talkable#2", "error: no such table: offers")
	h.e.resetFailed(h.ctx, h.slot("review3"), h.cfg.Pools[0], "talkable/talkable#2", "error: no such table: offers")
	h.settle()
	if got := toastsWith(h, "schema reset failing"); len(got) != 1 {
		t.Errorf("toasts = %q, want the one of another cause", got)
	}
}

// A cause line longer than a screen shows is compared whole: its slot's
// broken schema gets no toast either.
func TestALongCauseOfASharedSetupFailureIsComparedWhole(t *testing.T) {
	h := pooled(t, 2)
	long := "error: cannot load " + strings.Repeat("lib/extension ", 30) + "of offers"
	for _, n := range []string{"review1", "review2", "review1", "review2"} {
		h.e.resetFailed(h.ctx, h.slot(n), h.cfg.Pools[0], "talkable/talkable#2", long)
	}
	h.settle()
	if r := h.setupOf(); !r.Open() || len([]rune(r.Faults[0].Cause)) > setupCauseRunes {
		t.Fatalf("%+v, want it open with a cause a screen can show", r)
	}
	if got := toastsWith(h, "schema reset failing"); len(got) != 0 {
		t.Errorf("toasts = %q, want none of the slots", got)
	}
}

// The phone gets one message for the group, in fixed words, and one for a PR
// of it that then needs you for something else.
func TestThePhoneGetsOneMessageForASharedSetupFailureAndOneForAPRThatLeavesIt(t *testing.T) {
	h := pooled(t, 2)
	h.e.cfg.Nudge.QuietHours = ""
	pushed := h.phone()
	tools := breakTools(t, h, "checkout")
	h.linedUp(2, 3)
	h.advance(5 * time.Minute)
	h.tick()
	h.tick()
	want := "Magnum: one setup failure in 2 slots of talkable | one setup failure stops several slots of talkable: `magnum status` names the cause"
	if got := pushed(); !slices.Equal(got, []string{want}) {
		t.Fatalf("pushed %q, want one for the group", got)
	}
	key := phoneSetup(h.setupOf()).Key
	if got := h.alertsOn(); !slices.Equal(got, []string{key}) {
		t.Fatalf("alerts %q", got)
	}
	row := phoneRow{phoneAlert: phoneSetup(h.setupOf())}
	if row.Key += "x"; h.e.phoneStands(h.ctx, row) {
		t.Error("another cause's message still stands")
	}
	tools.fix()
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeBlocked, Round: 1, Error: "waits"}, nil
	}
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "c1"})
	h.advance(31 * time.Minute)
	h.tick()
	h.tick()
	if got := h.alertsOn(); len(got) == 0 || slices.Contains(got, key) {
		t.Errorf("alerts %q, want the PR's and not the group's", got)
	}
	if got := pushed(); !slices.ContainsFunc(got, func(s string) bool {
		return strings.Contains(s, "talkable#2 needs") && strings.Contains(s, "its judge is blocked") // alone, or with another PR
	}) {
		t.Errorf("pushed %q, want PR 2's own", got)
	}
}

// A tool trial that fails is no setup failure of its slot. One whose way back
// fails too leaves the slot broken on the pool's own version, as a failed
// provisioning does: that is on record with the way back's cause. No trial
// starts beside a shared failure.
func TestAToolTrialIsNoSetupFailureUnlessItsWayBackFails(t *testing.T) {
	h := trialHarness(t)
	h.sl.tryCause = "deps: " + missingHeader
	lookForTools(h)
	h.sl.tryCause, h.sl.tryErr = "", errors.New("no answer")
	lookForTools(h)
	if n, evs := len(triesOf(h)), h.setupEvents(eventSetupStepFailed); n != 2 || len(evs) != 0 {
		t.Fatalf("%d trials left %+v on record", n, evs)
	}
	const wayBack = "error: no such table: offers"
	env := execx.Cmd{Name: "mise", Args: []string{"exec", "--", "env", "SECRET_SETTING=hunter2", "bin/rails db:schema:load"}}
	h.sl.onTry = func(sl store.Slot) {
		breakSlot(h, sl.Name, "slots: "+sl.Name+" after a tool trial: reset_db: "+wayBack)
	}
	h.sl.tryErr = errors.Join(depsFails(t, h.slot("review2")), &slots.WayBackError{Script: stepResetDB, Err: &execx.ExitError{Cmd: env, Code: 1, Stderr: wayBack}})
	lookForTools(h)
	evs := h.setupEvents(eventSetupStepFailed)
	if len(evs) != 1 || !strings.Contains(string(evs[0].Data), wayBack) || !strings.Contains(string(evs[0].Data), `"step":"reset_db"`) {
		t.Fatalf("records %+v, want the way back's failure", evs)
	}
	h = trialHarness(t)
	h.sl.onTry = func(sl store.Slot) { breakSlot(h, sl.Name, "x") }
	h.sl.tryErr = errors.Join(depsFails(t, h.slot("review2")), &slots.WayBackError{Err: &execx.RunError{Cmd: env, Err: context.DeadlineExceeded}})
	lookForTools(h)
	if evs = h.setupEvents(eventSetupStepFailed); len(evs) != 1 || strings.Contains(evs[0].Message+string(evs[0].Data), "hunter2") ||
		!strings.Contains(string(evs[0].Data), `"cause":"repair timed out"`) {
		t.Fatalf("records %+v, want the way back's own timeout and no env value", evs)
	}

	h = trialHarness(t)
	h.linedUp(2, 3)
	tried := len(triesOf(h))
	a, b := h.pr(2), h.pr(3)
	h.failSetup("review1", stepCheckout, missingGem, &a)
	h.failSetup("review2", stepCheckout, missingGem, &b)
	if _, ok := h.e.toolTrialSlot(h.ctx, h.cfg.Pools[0]); ok || !h.setupOf().Open() || tried == 0 {
		t.Errorf("a trial may start beside %+v (%d before)", h.setupOf(), tried)
	}
}

// Two slots that fail the same way have one signature; versions, codes and
// names of things stay in it.
func TestASetupSignatureLeavesOutWhatDiffersBetweenSlots(t *testing.T) {
	sl := func(n string) store.Slot { return store.Slot{Name: n, Path: "/pool/app." + n, DBSlug: &n} }
	for _, tc := range []struct{ a, b string }{
		{"ERROR: /pool/app.review1/tmp/a.sock is busy (pid 4312)", "ERROR: /pool/app.review12/tmp/a.sock is busy (pid 99)"},
		{"Mysql2::Error: Unknown database 'app_test__review1'", "Mysql2::Error: Unknown database 'app_test__review12'"},
		{"error: lock .gem.20261225-48213-x7k2pq at 2026-12-25 22:44:01 +0200", "error: lock .gem.20261226-7-zz at 2026-12-26 04:00:59 +0200"},
		{"fatal: bad object 0a1b2c3d4e5f after 12.5s", "fatal: bad object 99aabbccdd11 after 3s"},
	} {
		a, b := slotSignature(tc.a, sl("review1")), slotSignature(tc.b, sl("review12"))
		if a != b {
			t.Errorf("signatures differ:\n%q\n%q", a, b)
		}
	}
	long := "error: " + strings.Repeat("x ", 150)
	for _, tc := range [][2]string{
		{"cp: /pool/app.review1/Gemfile.lock: Permission denied", "cp: /pool/app.review1/db/schema.rb: Permission denied"},
		{"fatal error: /opt/inc/foo.h: No such file", "fatal error: /opt/inc/bar.h: No such file"},
		{long + "one", long + "two"},
	} {
		if a, b := slotSignature(tc[0], sl("review1")), slotSignature(tc[1], sl("review1")); a == b || a == "" {
			t.Errorf("two causes have one signature %q", a)
		}
	}
	fresh := func(n string) store.Slot { return store.Slot{Name: "example-" + n, Path: "/pool/x." + n} } // no slug on record yet
	if a, b := slotSignature("Unknown database 'app__example_review1'", fresh("review1")), slotSignature("Unknown database 'app__example_review2'", fresh("review2")); a != b {
		t.Errorf("signatures of two new slots differ: %q, %q", a, b)
	}
	if slotSignature("Could not find json-2.9.1 (exit 5)", sl("review1")) == slotSignature("Could not find json-2.9.2 (exit 5)", sl("review1")) {
		t.Error("two versions have one signature")
	}
	for _, n := range []string{"review1", "review2"} {
		if got := signatureOf(depsFails(t, sl(n)), sl(n)); got != missingHeader {
			t.Errorf("the native build's signature = %q, want %q", got, missingHeader)
		}
	}
}

// The incidents read the events under these names.
func TestTheSharedSetupEventsAreTheIncidents(t *testing.T) {
	if eventSharedSetup != incidents.SharedSetupOpened || eventSharedSetupEnded != incidents.SharedSetupEnded {
		t.Error("the engine and the incidents name the events differently")
	}
	raw, err := json.Marshal(setupFailure{Pool: setupPool, Slot: "review1", Signature: "x"})
	if err != nil || eventSetupStepFailed != incidents.SetupStepFailed || !strings.Contains(string(raw), `"signature":"x"`) {
		t.Errorf("a failure's record = %s, %v", raw, err)
	}
}

// A closed PR's release that stalled on the shared failure is one of its
// tries, not one more try at each cleanup; the cleanup then finishes the PR.
func TestACleanupLeavesAReleaseStalledOnASharedFailureToItsTries(t *testing.T) {
	h := pooled(t, 2)
	h.linedUp(2)
	h.advance(5 * time.Minute)
	h.tick()
	pr := h.wantState(2, store.PRReviewed)
	sl, err := h.st.SlotByPR(h.ctx, pr.ID)
	if err != nil {
		t.Fatal(err)
	}
	other := map[string]string{"review1": "review2", "review2": "review1"}[sl.Name]
	stallRelease(h, sl.Name)
	for _, to := range []string{store.PRClosed, store.PRReleasing} {
		if err := h.st.TransitionPR(h.ctx, pr.ID, nil, to, nil); err != nil {
			t.Fatal(err)
		}
	}
	tools := breakTools(t, h, "release")
	if err := h.e.reconcile(h.ctx); err == nil {
		t.Fatal("the cleanup's release passed")
	}
	if got := tools.all(); len(got) != 1 {
		t.Fatalf("releases = %q, want the cleanup's, seen by the watch", got)
	}
	breakSlot(h, other, "checks failed")
	h.failSetup(other, stepRepair, depsFails(t, h.slot(other)).Error(), nil)
	if r := h.setupOf(); !r.Open() || len(r.Slots) != 2 {
		t.Fatalf("%+v, want both slots", r)
	}
	for range 2 {
		h.advance(10 * time.Minute)
		reconcileNow(h)
	}
	if got := tools.all(); len(got) != 1 {
		t.Fatalf("releases = %q: the cleanup tried beside the shared failure", got)
	}
	tools.fix()
	h.advance(11 * time.Minute)
	h.e.trySharedSetups(h.ctx)
	h.settle()
	if h.setupOf().Open() || h.slot(sl.Name).State != store.SlotFree {
		t.Fatalf("%+v, slot %s; want the release to end it", h.setupOf(), h.slot(sl.Name).State)
	}
	reconcileNow(h)
	h.wantState(2, store.PRReleased)
}

// A round whose restart fails its checkout on the shared failure pays no
// attempt either; one that fails on anything else does.
func TestARestartsCheckoutThatFailsOnASharedFailureChargesNoAttempt(t *testing.T) {
	h, _ := openSetup(t) // review3 is the slot left
	h.sl.setup = nil
	var fails error // of the restart's checkout, which a round's slot manager runs
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		h.sl.mu.Lock()
		h.sl.setup = func(string, store.Slot) (string, error) { return stepDeps, fails }
		h.sl.mu.Unlock()
		err := h.e.d.Slots.Checkout(h.ctx, h.slot("review3"), h.pr(2), h.cfg.Pools[0], in.TargetSHA)
		h.sl.mu.Lock()
		h.sl.setup = nil
		h.sl.mu.Unlock()
		return pipeline.RoundResult{Outcome: pipeline.OutcomeError, Round: 1, Error: fmt.Sprintf("restart: checkout in review3: %v", err)}, nil
	}
	fails = depsFails(t, h.slot("review3"))
	h.linedUp(2)
	h.advance(5 * time.Minute)
	h.tick()
	if pr := h.wantState(2, store.PRQueued); pr.Attempts != 0 || !strings.Contains(deref(pr.LastError), "no attempt charged") {
		t.Fatalf("attempts %d, %q; want none charged", pr.Attempts, deref(pr.LastError))
	}
	fails = errors.New("error: no such table: offers")
	h.advance(5 * time.Minute)
	h.tick()
	if pr := h.wantState(2, store.PRQueued); pr.Attempts != 1 {
		t.Fatalf("attempts = %d, want one for another cause", pr.Attempts)
	}
}

// While it is open, a PR of it whose last error is its gets the attempts of
// its head back, once, and goes back in line if it was parked on it; one that
// was reviewed at that head is reviewed again, with no new round. A PR that
// failed on something else since, or that a round has, stays as it is.
func TestAPROfASharedFailureGetsItsAttemptsBack(t *testing.T) {
	storetest.Parallel(t)
	const other = "slots: checkout review1: error: no such table: offers"
	const waitsForYou = "its judge waits for you"
	mine := depsFails(t, store.Slot{Name: "review1", Path: "/pool/app.review1"}).Error()
	for _, tc := range []struct {
		name, state, lastError string
		attempts               int
		reviewed, busy         bool
		wantState              string
		want                   int
	}{
		{"in line", store.PRQueued, mine, 2, false, false, store.PRQueued, 0},
		{"none paid", store.PRQueued, mine, 0, false, false, store.PRQueued, 0},
		{"parked on it", store.PRNeedsAttention, "3 attempts on c1: " + mine, 3, false, false, store.PRQueued, 0},
		{"parked at a head it reviewed", store.PRNeedsAttention, mine, 3, true, false, store.PRReviewed, 0},
		{"parked on something else since", store.PRNeedsAttention, other, 3, false, false, store.PRNeedsAttention, 3},
		{waitsForYou, store.PRNeedsAttention, mine, 3, false, false, store.PRNeedsAttention, 3},
		{"in line for something else", store.PRQueued, other, 2, false, false, store.PRQueued, 2},
		{"a round has it", store.PRQueued, mine, 2, false, true, store.PRQueued, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pooled(t, 2)
			h.linedUp(2, 3)
			a, b := h.pr(2), h.pr(3)
			h.failSetup("review1", stepCheckout, depsFails(t, h.slot("review1")).Error(), &a)
			if err := h.st.TransitionPR(h.ctx, a.ID, nil, tc.state, func(u *store.PRUpdate) {
				u.Set("attempts", tc.attempts)
				u.Set("last_error", tc.lastError)
				if tc.reviewed {
					u.Set("reviewed_sha", a.HeadSHA)
				}
			}); err != nil {
				t.Fatal(err)
			}
			if tc.state == store.PRNeedsAttention {
				kind := attention.KindFailed
				if tc.name == waitsForYou {
					kind = attention.KindBlocked
				}
				h.e.setKV(h.ctx, KVPRAttention(a.ID), kind)
			}
			if tc.busy {
				h.e.reserve(a.ID, &roundHandle{cancel: func() {}})
			}
			h.failSetup("review2", stepCheckout, depsFails(t, h.slot("review2")).Error(), &b)
			for range 2 {
				h.e.trySharedSetups(h.ctx)
			}
			if pr := h.pr(2); pr.State != tc.wantState || pr.Attempts != tc.want {
				t.Errorf("%s with %d attempts, want %s with %d", pr.State, pr.Attempts, tc.wantState, tc.want)
			}
			moved := 0
			if tc.want != tc.attempts {
				moved = 1
			}
			if n := len(h.events(eventAttemptsRefunded)); n != moved {
				t.Errorf("%d refunds, want %d", n, moved)
			}
		})
	}
}

// A push between the look and the write keeps the new head's attempts.
func TestAPushKeepsItsAttemptsFromASharedFailuresRefund(t *testing.T) {
	h, _ := openSetup(t)
	h.linedUp(2)
	pr := h.pr(2)
	repo, err := h.st.RepoByID(h.ctx, pr.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.TransitionPR(h.ctx, pr.ID, nil, pr.State, func(u *store.PRUpdate) { u.Set("attempts", 1) }); err != nil {
		t.Fatal(err)
	}
	seen := h.pr(2)
	seen.HeadSHA = "c0"
	h.e.setups.refund(h.ctx, h.setupOf(), seen, repo)
	if n := h.pr(2).Attempts; n != 1 || len(h.events(eventAttemptsRefunded)) != 0 {
		t.Errorf("%d attempts, want the new head's one", n)
	}
}

// A slot whose latest failure is another one is evidence of the shared cause,
// and no slot of it: its own repair and its own line go on.
func TestASlotWhoseLatestFailureIsAnotherIsNoMember(t *testing.T) {
	h := pooled(t, 3)
	text := func(n string) string { return depsFails(t, h.slot(n)).Error() }
	h.failSetup("review1", stepRepair, text("review1"), nil)
	h.failSetup("review1", stepRepair, "error: no such table: offers", nil)
	breakSlot(h, "review1", "error: no such table: offers")
	h.failSetup("review2", stepRepair, text("review2"), nil)
	r := h.setupOf()
	if !r.Open() || r.Has("review1") || !r.Has("review2") {
		t.Fatalf("%+v, want it open with review2 alone", r)
	}
	if pick, ok := h.e.autoRepairPick(h.ctx, time.Hour); !ok || pick.Name != "review1" {
		t.Errorf("the next repair is %q, want review1's own", pick.Name)
	}
	h.failSetup("review1", stepRepair, text("review1"), nil)
	if !h.setupOf().Has("review1") {
		t.Error("it fails the same way again, and is not back")
	}

	h = pooled(t, 2)
	h.linedUp(2, 3)
	a, b := h.pr(2), h.pr(3)
	h.failSetup("review1", stepCheckout, text("review1"), &a)
	h.failSetup("review1", stepCheckout, "error: no such table: offers", &a)
	h.failSetup("review2", stepCheckout, text("review2"), &b)
	if r := h.setupOf(); len(r.PRs) != 1 || r.PRs[setupPool+"#3"] != (SetupPR{}) {
		t.Errorf("PRs %+v, want PR 3 alone", r.PRs)
	}
}

// A slot whose schema load failed is tried with the load: a repair that
// passes says nothing of it. While the load runs the slot is out of the pool,
// and one that fails leaves it broken.
func TestATryOfAFailedSchemaLoadRunsTheLoad(t *testing.T) {
	h := pooled(t, 2)
	h.linedUp(2, 3)
	a, b := h.pr(2), h.pr(3)
	h.failSetup("review1", stepResetDB, missingGem, &a)
	h.failSetup("review2", stepResetDB, missingGem, &b)
	breakSlot(h, "review1", missingGem)
	var steps []string
	loads := errors.New(missingGem)
	h.sl.setup = func(step string, sl store.Slot) (string, error) {
		steps = append(steps, step+":"+sl.Name)
		if step != "prove" {
			return stepDeps, nil
		}
		return stepResetDB, loads
	}
	try := func() {
		t.Helper()
		h.advance(2 * time.Hour)
		h.e.trySharedSetups(h.ctx)
		h.settle()
	}
	try()
	if want := []string{"prove:review1"}; !slices.Equal(steps, want) {
		t.Fatalf("steps %q, want %q", steps, want)
	}
	if !h.setupOf().Open() || h.slot("review1").State != store.SlotBroken {
		t.Fatalf("%+v, slot %s; want it open and the slot broken", h.setupOf(), h.slot("review1").State)
	}
	loads = nil
	try()
	if r := h.setupOf(); r.Open() || r.How != setupEndTry || h.slot("review1").State != store.SlotFree {
		t.Fatalf("%+v, slot %s; want it ended and the slot free", r, h.slot("review1").State)
	}
	if n, m := len(h.events("slot.auto_repair_failed")), len(h.events("slot.auto_repaired")); n != 1 || m != 1 {
		t.Errorf("%d failed and %d passed repairs on record, want one of each", n, m)
	}
	if raw, _ := h.kvOf(KVSlotAutoRepair(h.slot("review1").ID)); strings.Contains(raw, "failed") {
		t.Errorf("the repaired slot still records %s", raw)
	}
}

// One PR's retries alone do not keep it open: once the other slot's failure
// is six hours old and no slot is left to repair, it ends, and the PR's next
// failure is its own.
func TestOnePRsRetriesDoNotKeepASharedFailureOpen(t *testing.T) {
	h := pooled(t, 2)
	h.linedUp(2, 3)
	a, b := h.pr(2), h.pr(3)
	h.failSetup("review1", stepCheckout, depsFails(t, h.slot("review1")).Error(), &a)
	h.failSetup("review2", stepCheckout, depsFails(t, h.slot("review2")).Error(), &b)
	for range 11 {
		h.advance(30 * time.Minute)
		h.failSetup("review1", stepCheckout, depsFails(t, h.slot("review1")).Error(), &a)
		h.e.trySharedSetups(h.ctx)
	}
	if !h.setupOf().Open() {
		t.Fatal("it ended while both failures were recent")
	}
	h.advance(30 * time.Minute)
	h.e.trySharedSetups(h.ctx)
	if r := h.setupOf(); r.How != setupEndNothing {
		t.Fatalf("%+v, want it ended", r)
	}
	h.failSetup("review1", stepCheckout, depsFails(t, h.slot("review1")).Error(), &a)
	if h.setupOf().Open() {
		t.Fatal("one PR's failure opened it again")
	}
}

// A stop between the record and its event or toast loses neither, and a stop
// right after them repeats neither.
func TestAStopAroundASharedFailuresEventLosesAndRepeatsNothing(t *testing.T) {
	h, _ := openSetup(t)
	again := func(change func(r *SharedSetup)) {
		t.Helper()
		r := h.setupOf()
		change(r)
		raw, err := json.Marshal(map[string]*SharedSetup{setupPool: r})
		if err != nil {
			t.Fatal(err)
		}
		h.e.setKV(h.ctx, KVSharedSetup, string(raw))
		h.e = New(h.d)
		h.e.trySharedSetups(h.ctx)
		h.settle()
	}
	count := func(kind string, want int) {
		t.Helper()
		if n := len(h.events(kind)); n != want {
			t.Errorf("%d %s, want %d", n, kind, want)
		}
	}
	again(func(r *SharedSetup) { r.Faults[0].Told = false }) // stopped after the event
	count(eventSharedSetup, 1)
	if n := len(toastsWith(h, "one setup failure")); n != 1 || !h.setupOf().Faults[0].Told {
		t.Errorf("%d toasts, want 1", n)
	}
	other := "error: no such file: libfoo.dylib"
	again(func(r *SharedSetup) { r.Faults = append(r.Faults, SetupFault{Signature: other, Cause: other}) }) // before it
	count(eventSharedSetupJoin, 1)
	again(func(r *SharedSetup) {
		r.Ended, r.How, r.By = h.clock.Now(), setupEndTry, "review1"
		r.Quiet = map[string]time.Time{other: r.Ended}
	})
	count(eventSharedSetupEnded, 1)
	again(func(r *SharedSetup) { r.EndTold = false })
	count(eventSharedSetupEnded, 1)
}

// What a cause line says comes from the command's output alone: the command
// itself holds the pool's env values. With no output it is the step and the
// exit code, and such a line, or one that names nothing, is never shared.
func TestAFailureThatNamesNoCauseIsNeverShared(t *testing.T) {
	storetest.Parallel(t)
	cmd := execx.Cmd{Name: "mise", Args: []string{"exec", "--", "env", "SECRET_SETTING=hunter2", "bin/setup-deps"}}
	for _, stderr := range []string{"", "\n", "Permission denied\n", "sh: Permission denied\n", "command failed\n", "ERROR: Failed to build gem native extension.\n", "rake aborted!\n", "Command failed with exit code 1\n", "Installing dependencies\n"} {
		h := pooled(t, 2)
		for _, n := range []string{"review1", "review2"} {
			err := fmt.Errorf("slots: deps %s: bin/setup-deps: %w", n, &execx.ExitError{Cmd: cmd, Code: 5, Stderr: stderr})
			_ = h.e.setups.step(h.ctx, h.slot(n), h.cfg.Pools[0], nil, stepRepair, func(ctx context.Context) error {
				slots.NoteScripts(ctx, "post_checkout", err)
				return err
			})
		}
		if h.setupOf() != nil {
			t.Errorf("%q opened %+v", stderr, h.setupOf())
		}
		evs := h.setupEvents(eventSetupStepFailed)
		if len(evs) != 2 || strings.Contains(evs[0].Message+string(evs[0].Data), "hunter2") {
			t.Errorf("%q: %d records, or one with an env value: %+v", stderr, len(evs), evs)
		}
		if strings.TrimSpace(stderr) == "" && !strings.Contains(evs[0].Message, "deps exited 5") {
			t.Errorf("message %q, want the step and the exit code", evs[0].Message)
		}
	}
	for want, err := range map[string]error{
		"deps timed out":         &execx.RunError{Cmd: cmd, Err: context.DeadlineExceeded},
		"deps did not run":       &execx.RunError{Cmd: cmd, Err: os.ErrNotExist},
		"deps ended by a signal": &execx.ExitError{Cmd: cmd, Code: -1},
		"deps failed":            errors.New((&execx.RunError{Cmd: cmd, Err: context.DeadlineExceeded}).Error()),
	} {
		if line := setupCause(fmt.Errorf("slots: %w", err), stepDeps); line != want || !bareLine(line) {
			t.Errorf("cause %q (bare %v), want %q and bare", line, bareLine(line), want)
		}
	}
}

// An error that some code rendered into another one keeps the command out too.
func TestARenderedCommandIsNoCause(t *testing.T) {
	cmd := execx.Cmd{Name: "mise", Args: []string{"exec", "--", "env", "SECRET_SETTING=hunter2", "bin/setup-deps"}}
	for stderr, want := range map[string]string{"": "deps exited 5", "error: no such table: offers\n": "error: no such table: offers"} {
		err := errors.New("slots: deps review1: " + (&execx.ExitError{Cmd: cmd, Code: 5, Stderr: stderr}).Error())
		if got := setupCause(err, stepDeps); got != want {
			t.Errorf("cause %q, want %q", got, want)
		}
	}
}

// The heavy worker looks again before a queued job starts: a try whose slot
// is free by then repairs nothing, and an automatic repair picked before the
// failure opened leaves the slot to the tries.
func TestQueuedSlotWorkLooksAgainBeforeItStarts(t *testing.T) {
	h, tools := openSetup(t)
	pool, r := h.cfg.Pools[0], h.setupOf()
	if err := h.e.autoRepairJob(h.ctx, h.slot("review1").ID); err != nil || len(tools.all()) != 0 {
		t.Fatalf("%q beside the shared failure (%v)", tools.all(), err)
	}
	try := func(n string, since time.Time) {
		t.Helper()
		_ = h.e.setups.trySlot(h.ctx, pool, h.slot(n).ID, since)
	}
	try("review1", r.Since)
	if got := tools.all(); len(got) != 0 {
		t.Fatalf("%q before it was due", got)
	}
	h.advance(time.Hour)
	breakSlot(h, "review3", "error: no such table: offers")
	try("review3", r.Since)
	if got := tools.all(); len(got) != 0 {
		t.Fatalf("%q in a slot that is none of it", got)
	}
	try("review1", r.Since.Add(-time.Hour))
	if got := tools.all(); len(got) != 0 {
		t.Fatalf("%q for an older failure", got)
	}
	sl := h.slot("review1")
	if err := h.st.TransitionSlot(h.ctx, sl.ID, nil, store.SlotFree, nil); err != nil {
		t.Fatal(err)
	}
	try("review1", r.Since)
	if got := tools.all(); len(got) != 0 {
		t.Fatalf("%q in a free slot", got)
	}
	try("review2", r.Since)
	if got := tools.all(); !slices.Equal(got, []string{"repair:review2"}) {
		t.Fatalf("%q, want the due try", got)
	}
}

// Each cause has a quiet day of its own: one that comes back after another
// one's failure is still no news, and brings no other cause back with it. The
// phone knows the two apart, and one that is back by its first key.
func TestEachCauseOfASharedFailureHasItsOwnQuietDay(t *testing.T) {
	h := pooled(t, 2)
	const one, two = "error: no such file: libfoo.dylib", "error: no such file: libbar.dylib"
	round := func(cause string) (key string, again bool) {
		t.Helper()
		for _, n := range []string{"review1", "review2"} {
			h.failSetup(n, stepRepair, cause, nil)
		}
		r := h.setupOf()
		if !r.Open() || len(r.Faults) != 1 {
			t.Fatalf("%+v, want one open with one cause", r)
		}
		h.sl.setup = nil
		if _, err := h.e.repairSlot(h.ctx, "review1", false); err != nil || h.setupOf().Open() {
			t.Fatalf("not ended: %v", err)
		}
		h.settle()
		h.advance(2 * time.Hour)
		return phoneSetup(r).Key, r.Faults[0].Again
	}
	first, _ := round(one)
	second, again := round(two)
	third, back := round(one)
	if first == second || first != third {
		t.Errorf("phone keys %q, %q, %q", first, second, third)
	}
	if again || !back {
		t.Errorf("known again: the other cause %v, the first one %v", again, back)
	}
	if got := toastsWith(h, "one setup failure"); len(got) != 2 {
		t.Errorf("toasts %q, want one per cause", got)
	}
}

// The settle asks again: a round whose third failure was the PR's own when
// its checkout failed is not parked when the other slot failed meanwhile. No
// toast says that its requested review failed.
func TestALateSettleSeesTheSharedFailure(t *testing.T) {
	h := pooled(t, 2)
	h.linedUp(2, 3)
	a, b := h.pr(2), h.pr(3)
	err := depsFails(t, h.slot("review1"))
	h.failSetup("review1", stepCheckout, err.Error(), &a)
	if terr := h.st.TransitionPR(h.ctx, a.ID, nil, store.PRClaiming, func(u *store.PRUpdate) { u.Set("attempts", 2); u.Set("forced", true) }); terr != nil {
		t.Fatal(terr)
	}
	repo, rerr := h.st.RepoByID(h.ctx, a.RepoID)
	if rerr != nil {
		t.Fatal(rerr)
	}
	job := &roundJob{pr: h.pr(2), repo: repo, pool: &h.cfg.Pools[0], slot: h.slot("review1")}
	se := h.e.checkoutFailed(fmt.Errorf("checkout in review1: %w", err), job)
	h.failSetup("review2", stepCheckout, depsFails(t, h.slot("review2")).Error(), &b)
	later := *job
	later.dispatchedAt = h.clock.Now().Add(time.Second)
	for err, j := range map[error]*roundJob{ // neither is on record as this round's failure
		errors.New("error: no such table: offers"):                                 &later,
		errors.New("ssh: connect to host example.com port 22: Connection refused"): job,
	} {
		if own := (&setupError{err: err, checkout: true}); h.e.sharedSetupChecked(h.ctx, j, own) != own {
			t.Errorf("%v settles as the shared failure", err)
		}
	}
	h.e.setupFailed(h.ctx, job, se)
	h.settle()
	if pr := h.pr(2); pr.State != store.PRQueued || pr.Attempts != 2 || !strings.Contains(deref(pr.LastError), "no attempt charged") {
		t.Fatalf("%s with %d attempts, %q; want it in line and uncharged", pr.State, pr.Attempts, deref(pr.LastError))
	}
	if got := append(toastsWith(h, "needs attention"), toastsWith(h, "requested review failed")...); len(got) != 0 {
		t.Errorf("toasts %q", got)
	}
	h.e.trySharedSetups(h.ctx)
	if n := h.pr(2).Attempts; n != 0 {
		t.Errorf("%d attempts, want them back", n)
	}
}

// A round that passes on a new build before the tick looked at the build is
// not the code's own work.
func TestARoundThatPassesOnANewBuildIsCreditedToIt(t *testing.T) {
	h, _ := openSetup(t)
	h.linedUp(2)
	h.cfg.Daemon.MaxRoundsPerPRPerDay++
	h.e = New(h.d)
	passes(h)
	if err := h.e.d.Slots.Checkout(h.ctx, h.slot("review1"), h.pr(2), h.cfg.Pools[0], "c1"); err != nil {
		t.Fatal(err)
	}
	evs := h.setupEvents(eventSharedSetupEnded)
	if len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"ended_by":"build"`) {
		t.Fatalf("end = %+v, want it credited to the build", evs)
	}
}

// The failure is one pool's: another pool's slots with the same line do not
// open it, and a slot outside a pool is none of it.
func TestASharedSetupFailureIsOnePoolsOwn(t *testing.T) {
	h := pooled(t, 2)
	const cause = "error: no such file: libfoo.dylib"
	other := setupFailure{Pool: "talkable/other", Slot: "other1", Step: stepRepair, Base: true, Cause: cause, Signature: cause}
	h.e.setups.record(h.ctx, other)
	h.failSetup("review1", stepRepair, cause, nil)
	if h.setupOf() != nil {
		t.Fatalf("another pool's failure opened %+v", h.setupOf())
	}
	perPR := store.Slot{Name: "talkable-pr-2", Path: "/x/talkable-pr-2", RepoFullName: setupPool, Kind: store.SlotKindPerPR}
	_ = h.e.setups.step(h.ctx, perPR, h.cfg.Pools[0], nil, stepRelease, func(context.Context) error { return errors.New(cause) })
	if h.setupOf() != nil || len(h.setupEvents(eventSetupStepFailed)) != 2 {
		t.Fatalf("a PR's own worktree counts: %+v", h.setupOf())
	}
}

// A slot that a person pinned stays out of what the end sets going: its
// release would park the sessions of the person's PR before its guard looks.
// One pinned while it waits for its turn stays out too.
func TestTheEndOfASharedFailureLeavesAPinnedSlotAlone(t *testing.T) {
	h := pooled(t, 3)
	tools := breakTools(t, h, "repair", "release")
	pin := func(n string) {
		if err := h.st.UpdateSlotFields(h.ctx, h.slot(n).ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"review1", "review2", "review3"} {
		if n == "review1" {
			breakSlot(h, n, "checks failed")
		} else {
			stallRelease(h, n)
			h.e.setKV(h.ctx, kvSlotReleaseResumes(h.slot(n).ID), "given up")
		}
		h.failSetup(n, stepRepair, depsFails(t, h.slot(n)).Error(), nil)
	}
	pin("review2")
	tools.fix()
	if _, err := h.e.repairSlot(h.ctx, "review1", false); err != nil {
		t.Fatal(err)
	}
	_, givenUp := h.kvOf(kvSlotReleaseResumes(h.slot("review2").ID))
	if r := h.setupOf(); r.Open() || !slices.Equal(r.Heal, []string{"review3"}) || !givenUp {
		t.Fatalf("%+v, want it ended and the pinned slot as it was (given up %t)", r, givenUp)
	}
	pin("review3")
	done := len(tools.all())
	h.e.trySharedSetups(h.ctx)
	h.settle()
	if got := tools.all()[done:]; len(got) != 0 {
		t.Errorf("%q, want no release of a pinned slot", got)
	}
}

// After its end the other slots go on at once, one after the other: a broken
// one whose last repair was a moment ago, and the releases magnum had given
// up.
func TestTheOtherSlotsOfAnEndedSharedFailureGoOnOneAfterTheOther(t *testing.T) {
	h := pooled(t, 4)
	tools := breakTools(t, h, "repair", "release")
	for _, n := range []string{"review1", "review2", "review3", "review4"} {
		if n <= "review2" {
			breakSlot(h, n, "checks failed")
		} else {
			stallRelease(h, n)
			h.e.setKV(h.ctx, kvSlotReleaseResumes(h.slot(n).ID), "given up")
		}
		h.failSetup(n, stepRepair, depsFails(t, h.slot(n)).Error(), nil)
	}
	h.e.saveAutoRepair(h.ctx, h.slot("review2").ID, SlotAutoRepair{Started: h.clock.Now(), Ended: h.clock.Now(), Failed: "x"})
	tools.fix()
	if _, err := h.e.repairSlot(h.ctx, "review1", false); err != nil {
		t.Fatal(err)
	}
	if r := h.setupOf(); r.Open() || !slices.Equal(r.Heal, []string{"review3", "review4"}) {
		t.Fatalf("%+v, want it ended with two releases to resume", r)
	}
	for _, n := range []string{"review3", "review4"} {
		if _, ok := h.kvOf(kvSlotReleaseResumes(h.slot(n).ID)); ok {
			t.Errorf("%s is still given up", n)
		}
	}
	done := len(tools.all())
	h.e.autoRepairSlots(h.ctx)
	h.settle()
	if got := tools.all()[done:]; !slices.Equal(got, []string{"repair:review2"}) {
		t.Fatalf("%q, want the broken slot at once", got)
	}
	for _, n := range []string{"review3", "review4"} {
		h.e.trySharedSetups(h.ctx)
		h.settle()
		done++
		if got := tools.all()[done:]; !slices.Equal(got, []string{"release:" + n}) {
			t.Fatalf("%q, want the release of %s alone", got, n)
		}
	}
	for _, n := range []string{"review1", "review2", "review3", "review4"} {
		if sl := h.slot(n); sl.State != store.SlotFree {
			t.Errorf("%s is %s", n, sl.State)
		}
	}
}

// A due try waits while the daemon's other slot work does, and new prompts
// are no reason to try early: no setup reads them.
func TestATryOfASharedSetupFailureWaitsAsARepairDoes(t *testing.T) {
	h, tools := openSetup(t)
	look := func() { h.e.trySharedSetups(h.ctx); h.settle() }
	r := h.setupOf()
	r.Run.Prompts = "older"
	raw, err := json.Marshal(map[string]*SharedSetup{setupPool: r})
	if err != nil {
		t.Fatal(err)
	}
	h.e.setKV(h.ctx, KVSharedSetup, string(raw))
	look()
	if got := tools.all(); len(got) != 0 {
		t.Fatalf("%q at once after new prompts", got)
	}
	h.advance(31 * time.Minute)
	h.e.setKV(h.ctx, KVInfraPausedUntil, store.FormatTime(h.clock.Now().Add(time.Hour)))
	look()
	if got := tools.all(); len(got) != 0 {
		t.Fatalf("%q in an infrastructure pause", got)
	}
	h.e.delKV(h.ctx, KVInfraPausedUntil)
	look()
	if got := tools.all(); len(got) != 1 {
		t.Fatalf("%q, want the due try once the pause is over", got)
	}
}

// A repair you asked for that failed too may still have been a part of the
// fix, so what passes after it is not counted as the code's own work.
func TestASharedSetupFailureYouWorkedOnIsNotEndedByCode(t *testing.T) {
	h, tools := openSetup(t)
	if _, err := h.e.repairSlot(h.ctx, "review1", false); err == nil {
		t.Fatal("the repair passed")
	}
	h.settle()
	tools.fix()
	h.advance(2 * time.Hour)
	h.e.trySharedSetups(h.ctx)
	h.settle()
	evs := h.setupEvents(eventSharedSetupEnded)
	if r := h.setupOf(); r.How != setupEndTry || len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"ended_by":"command"`) {
		t.Fatalf("%+v, %+v; want magnum's try, credited to the command", r, evs)
	}
}

// An end with nothing passed leaves each slot's own waits: a release that was
// given up stays so, and none is resumed.
func TestAnEndWithNothingResumesNothing(t *testing.T) {
	h, _ := openSetup(t, func(h *harness) { h.cfg.Daemon.SlotAutoRepairEvery.Duration = 0 })
	stallRelease(h, "review2")
	sl := h.slot("review2")
	h.e.saveReleaseRecord(h.ctx, sl.ID, releaseResumes{State: sl.State, UpdatedAt: sl.UpdatedAt, Failed: releaseResumeCap, GivenUp: true})
	h.advance(7 * time.Hour)
	h.e.trySharedSetups(h.ctx)
	if r := h.setupOf(); r.How != setupEndNothing || len(r.Heal) != 0 {
		t.Fatalf("%+v, want it ended with nothing to resume", r)
	}
	if rec, _ := h.e.readReleaseRecord(h.ctx, sl.ID); !rec.GivenUp {
		t.Error("the release is no longer given up")
	}
}

// A try whose slot fails the same way keeps the slot, whatever the repair
// wraps around the error.
func TestATryJudgesTheFailureTheStepHad(t *testing.T) {
	h := pooled(t, 2)
	const fault = "slots: verify: databases missing"
	for _, n := range []string{"review1", "review2"} {
		breakSlot(h, n, fault)
		h.failSetup(n, stepRepair, fault, nil)
	}
	h.sl.setup = func(string, store.Slot) (string, error) { return "", errors.New(fault) }
	h.advance(time.Hour)
	h.e.trySharedSetups(h.ctx)
	h.settle()
	if r := h.setupOf(); r.Tries != 1 || !r.Has("review1") || !r.Has("review2") {
		t.Fatalf("%+v, want one failed try and both slots", r)
	}
}

// A release that fails before its slot's own steps began is no failure of the
// setup: it counts toward its give-up, and the slot leaves the shared one.
func TestAReleaseThatFailsAtTheParkIsCountedAsItsOwn(t *testing.T) {
	h, _ := openSetup(t)
	h.linedUp(2)
	id := h.pr(2).ID
	if err := h.st.TransitionSlot(h.ctx, h.slot("review1").ID, nil, store.SlotReleasing, func(u *store.SlotUpdate) { u.Set("pr_id", id) }); err != nil {
		t.Fatal(err)
	}
	h.ag.mu.Lock()
	h.ag.parkErr = errors.New("dial unix: connect: connection refused")
	h.ag.mu.Unlock()
	h.advance(time.Hour)
	_ = h.e.setups.trySlot(h.ctx, h.cfg.Pools[0], h.slot("review1").ID, h.setupOf().Since)
	if r := h.setupOf(); r.Has("review1") || r.Tries != 1 {
		t.Errorf("%+v, want review1 out of it", r)
	}
	if rec, _ := h.e.readReleaseRecord(h.ctx, h.slot("review1").ID); rec.Failed != 1 {
		t.Errorf("release record %+v, want one failure", rec)
	}
}

// A stored error is compared as the cause was: without colors, and however
// long its line is.
func TestAStoredErrorIsComparedAsTheCauseWas(t *testing.T) {
	h := pooled(t, 2)
	for _, line := range []string{
		"./x.h:1: \x1b[31mfatal error: \x1b[0m'\x1b[1mfoo.h\x1b[0m' file not found",
		"error: cannot load " + strings.Repeat("lib/extension ", 300),
	} {
		sl := h.slot("review1")
		err := &execx.ExitError{Cmd: execx.Cmd{Name: "x"}, Code: 1, Stderr: line + "\n"}
		r := &SharedSetup{Pool: setupPool, Since: h.clock.Now(), Slots: map[string]SetupSlot{"review1": {}},
			Faults: []SetupFault{{Signature: slotSignature(setupCause(err, stepDeps), sl)}}}
		if r.Faults[0].Signature == "" || !h.e.setups.heldError(r, "checkout in review1: "+err.Error()) {
			t.Errorf("%.60q does not match itself: %q", line, r.Faults[0].Signature)
		}
	}
}

// A round that settles after the end still gets its attempts back: at the
// first tick on which no round has the PR.
func TestARoundThatSettlesAfterTheEndGetsItsAttemptsBack(t *testing.T) {
	h := pooled(t, 2)
	h.linedUp(2, 3)
	a, b := h.pr(2), h.pr(3)
	fails := depsFails(t, h.slot("review1")).Error()
	h.failSetup("review1", stepCheckout, fails, &a)
	h.failSetup("review2", stepCheckout, depsFails(t, h.slot("review2")).Error(), &b)
	h.e.reserve(a.ID, &roundHandle{cancel: func() {}})
	if err := h.st.TransitionPR(h.ctx, b.ID, nil, b.State, func(u *store.PRUpdate) { u.Set("attempts", 2); u.Set("last_error", fails) }); err != nil {
		t.Fatal(err)
	}
	passes(h)
	if err := h.e.d.Slots.Checkout(h.ctx, h.slot("review2"), b, h.cfg.Pools[0], "d1"); err != nil || h.setupOf().Open() {
		t.Fatalf("not ended: %v", err)
	}
	if n := h.pr(3).Attempts; n != 0 {
		t.Errorf("PR 3 has %d attempts used at the end, want them back", n)
	}
	h.e.trySharedSetups(h.ctx)
	if err := h.st.TransitionPR(h.ctx, a.ID, nil, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("attempts", 3); u.Set("last_error", fails) }); err != nil {
		t.Fatal(err)
	}
	h.e.setKV(h.ctx, KVPRAttention(a.ID), attention.KindFailed)
	h.e.unreserve(a.ID)
	h.e.trySharedSetups(h.ctx)
	if pr := h.pr(2); pr.State != store.PRQueued || pr.Attempts != 0 {
		t.Errorf("%s with %d attempts, want it back in line with none", pr.State, pr.Attempts)
	}
	if h.setupOf().Settling {
		t.Error("it still waits for a round")
	}
}

// What the registry refused to record is not said.
func TestASharedFailureSaysOnlyWhatIsOnRecord(t *testing.T) {
	h, _ := openSetup(t)
	if _, err := h.st.DB().ExecContext(h.ctx, `CREATE TRIGGER no_setup BEFORE UPDATE ON kv WHEN NEW.key = 'daemon.shared_setup'
BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"review1", "review2"} {
		if err := h.st.UpdateSlotFields(h.ctx, h.slot(n).ID, func(u *store.SlotUpdate) { u.Set("pinned", true) }); err != nil {
			t.Fatal(err)
		}
	}
	h.advance(7 * time.Hour)
	h.e.trySharedSetups(h.ctx)
	if n := len(h.events(eventSharedSetupEnded)); n != 0 || !h.setupOf().Open() {
		t.Fatalf("%d ends said while it is on record as open", n)
	}
	if _, err := h.st.DB().ExecContext(h.ctx, "DROP TRIGGER no_setup"); err != nil {
		t.Fatal(err)
	}
	h.e.trySharedSetups(h.ctx)
	if n := len(h.events(eventSharedSetupEnded)); n != 1 {
		t.Errorf("%d ends, want one", n)
	}
}

// The look at a slot's schema is not its load: a load that passes says
// nothing of a look that fails.
func TestALoadDoesNotEndAFailedSchemaCheck(t *testing.T) {
	h := pooled(t, 2)
	const fault = "fatal: could not read db/schema.rb"
	for _, n := range []string{"review1", "review2"} {
		_ = h.e.setups.step(h.ctx, h.slot(n), h.cfg.Pools[0], nil, stepSchema, func(context.Context) error { return errors.New(fault) })
	}
	h.e.setups.passed(h.ctx, h.slot("review1"), "", map[string]error{stepResetDB: nil})
	if r := h.setupOf(); !r.Open() || r.Slots["review1"].Step != stepSchema {
		t.Fatalf("%+v, want it open on the check", r)
	}
	if _, err := h.e.d.Slots.EnsureSchema(h.ctx, h.slot("review1"), h.cfg.Pools[0]); err != nil || h.setupOf().Open() {
		t.Fatalf("a check that passed did not end it (%v)", err)
	}
}

// signatureOf is the signature a failure err of sl is recorded with.
func signatureOf(err error, sl store.Slot) string {
	return slotSignature(setupCause(err, stepDeps), sl)
}
