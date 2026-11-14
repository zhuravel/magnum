package factory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// fakeFixer is the fixers' side of fakeRuntime: the StartFixer calls, the
// state of each fixer's run (FixerRun), the time-up lines (TellFixer) and
// the parks (ParkFixer). StartFixer records its run as the runtime does
// (FixerStart.Record, before the prompt) and leaves it working.
type fakeFixer struct {
	starts       []runtime.FixerStart
	runs         map[string]runtime.FixerRunState
	tells        []string
	parks        []int64
	startErr     error
	seq          int
	continues    []string // the prompts of the ContinueFixer calls
	continueGone bool     // ContinueFixer finds the fixer's session gone
	reportDir    string   // where the runs' reports go ("" : the root, never written)
}

func (f *fakeRuntime) StartFixer(ctx context.Context, s runtime.FixerStart) (runtime.FixerTurn, error) {
	f.mu.Lock()
	f.fixer.starts = append(f.fixer.starts, s)
	if err := f.fixer.startErr; err != nil {
		f.mu.Unlock()
		return runtime.FixerTurn{}, err
	}
	f.fixer.seq++
	id := fmt.Sprintf("r-fix-%d", f.fixer.seq)
	report := f.fixer.reportDir + "/reviews/factory-fix/fix/" + id + "/fix-report.md"
	f.mu.Unlock()
	if s.Record != nil {
		if err := s.Record(ctx, store.Run{ID: id, ReportPath: &report, Kind: store.RunFix}); err != nil {
			return runtime.FixerTurn{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fixer.runs == nil {
		f.fixer.runs = map[string]runtime.FixerRunState{}
	}
	f.fixer.runs[id] = runtime.FixerRunState{State: store.RunWorking}
	return runtime.FixerTurn{Run: id, Report: report, Pane: "p_fix_" + id}, nil
}

// ContinueFixer goes on with a paused fixer's turn as the runtime does: a
// new working run recorded before its prompt, unless the fixer's session is
// gone (continueGone) or a pause holds the kind.
func (f *fakeRuntime) ContinueFixer(ctx context.Context, c runtime.FixerContinue) (runtime.FixerTurn, error) {
	f.mu.Lock()
	if w := f.pauses[c.Role.AgentKind()]; w != nil {
		f.mu.Unlock()
		return runtime.FixerTurn{}, w
	}
	if f.fixer.continueGone {
		f.mu.Unlock()
		return runtime.FixerTurn{}, fmt.Errorf("the fixer of %s: %w", c.Key, runtime.ErrFixerGone)
	}
	f.fixer.seq++
	id := fmt.Sprintf("r-fix-%d", f.fixer.seq)
	report := f.fixer.reportDir + "/reviews/factory-fix/fix/" + id + "/fix-report.md"
	f.mu.Unlock()
	run := store.Run{ID: id, ReportPath: &report, Kind: store.RunFix}
	if c.Record != nil {
		if err := c.Record(ctx, run); err != nil {
			return runtime.FixerTurn{}, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.continues = append(f.fixer.continues, c.Text(run))
	f.fixer.runs[id] = runtime.FixerRunState{State: store.RunWorking}
	return runtime.FixerTurn{Run: id, Report: report, Pane: "p_fix_" + id}, nil
}

func (f *fakeRuntime) FixerRun(_ context.Context, id string) (runtime.FixerRunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.fixer.runs[id]
	if !ok {
		return runtime.FixerRunState{}, store.ErrNotFound
	}
	return st, nil
}

func (f *fakeRuntime) TellFixer(_ context.Context, id, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.tells = append(f.fixer.tells, id+": "+text)
	return nil
}

func (f *fakeRuntime) ParkFixer(_ context.Context, work int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.parks = append(f.fixer.parks, work)
	return nil
}

// PruneFixKept deletes nothing: the copies' prune is tested over git
// (fix_kept_test.go).
func (f *fakeCopies) PruneFixKept(context.Context, registry.PRWork) ([]string, error) {
	return nil, nil
}

// fixerStarts are the StartFixer calls.
func (f *fakeRuntime) fixerStarts() []runtime.FixerStart {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.fixer.starts)
}

// endFixer ends the fixer's run id with state (store.RunEnded: its turn
// ended; failed, abandoned: it did not), lost its session gone.
func (f *fakeRuntime) endFixer(id, state, why string, lost bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.runs[id] = runtime.FixerRunState{State: state, Why: why, Lost: lost}
}

// fakeMagnumFixes is magnum's registry as the fix lane reads it: the owner rows
// (owners; ownerErr fails every read), the PRs and the records the import
// takes. Each FixOwner call is recorded with whether magnum, reading the
// factory's lease then, would see the factory fixing the PR (reads), and
// answer, when set, decides the read instead (a flip that lands in
// between).
type fakeMagnumFixes struct {
	mu       sync.Mutex
	reg      *registry.Registry
	now      func() time.Time
	owners   map[PRRef]fixwork.FixOwner
	ownerErr error
	prs      map[PRRef]FixPR
	imports  map[PRRef]FixImport
	reads    []ownerRead
	answer   func(ref PRRef, leased bool) (fixwork.FixOwner, bool, error)
	imported int
	// rereviews are magnum's side of the factory's re-reviews, by FixRef
	// (fakeMagnumRequests registers each review request it takes);
	// rereviewErr fails every read of them, onReReview runs at each.
	rereviews   map[fixwork.FixRef]*fakeReReview
	rereviewErr error
	onReReview  func()
}

// fakeReReview is a re-review the factory asked of magnum: its request,
// magnum's answer (state, its words) and the end of its round (nil: none
// yet).
type fakeReReview struct {
	request       int64
	state, answer string
	end           *FixRoundEnd
}

func (f *fakeMagnumFixes) FixReReview(_ context.Context, _ PRRef, fix fixwork.FixRef, request int64, _ time.Time) (FixReReview, error) {
	f.mu.Lock()
	on := f.onReReview
	f.mu.Unlock()
	if on != nil {
		on()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rereviewErr != nil {
		return FixReReview{}, f.rereviewErr
	}
	rr := f.rereviews[fix]
	if rr == nil {
		if request > 0 {
			return FixReReview{Request: request, Gone: true}, nil
		}
		return FixReReview{}, nil
	}
	out := FixReReview{Request: rr.request, State: rr.state, Answer: rr.answer}
	if rr.end != nil {
		end := *rr.end
		out.End = &end
	}
	return out, nil
}

// endReReview makes magnum's round of the re-review of fix end with
// outcome, at target.
func (f *fakeMagnumFixes) endReReview(fix fixwork.FixRef, outcome, by string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rr := f.rereviews[fix]
	if rr == nil {
		rr = &fakeReReview{}
		f.rereviews[fix] = rr
	}
	rr.state = store.RequestDone
	rr.end = &FixRoundEnd{Outcome: outcome, TargetSHA: fix.Head, By: by, Round: 2}
}

// ownerRead is one read of an owner row: the PR, and whether its work
// showed the factory fixing it then (leased: the condition under which
// magnum's return keeps the row, factoryread's Lease.Fixing).
type ownerRead struct {
	ref    PRRef
	leased bool
}

func newFakeMagnumFixes(reg *registry.Registry) *fakeMagnumFixes {
	return &fakeMagnumFixes{reg: reg, now: time.Now, owners: map[PRRef]fixwork.FixOwner{}, prs: map[PRRef]FixPR{},
		imports: map[PRRef]FixImport{}, rereviews: map[fixwork.FixRef]*fakeReReview{}}
}

func (f *fakeMagnumFixes) FixOwner(ctx context.Context, ref PRRef) (fixwork.FixOwner, bool, error) {
	// magnum's condition, not the holder alone (the reviewer's P3-1 on
	// T4a.1): its return reads the factory as fixing the PR only in a busy
	// phase under a lease that still runs, so a read after the lease's
	// write but before phase fixing is a read magnum sees no work at.
	leased := false
	if w, err := f.reg.PRWorkOf(ctx, ref.Repo, ref.Number); err == nil {
		leased = registry.PRWorkBusy(w.Phase) && w.Leased(f.now())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, ownerRead{ref, leased})
	if f.answer != nil {
		return f.answer(ref, leased)
	}
	if f.ownerErr != nil {
		return fixwork.FixOwner{}, false, f.ownerErr
	}
	o, ok := f.owners[ref]
	return o, ok, nil
}

func (f *fakeMagnumFixes) FactoryOwned(context.Context) ([]FixOwned, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ownerErr != nil {
		return nil, f.ownerErr
	}
	var out []FixOwned
	for ref, o := range f.owners {
		if o.Factory() {
			out = append(out, FixOwned{Ref: ref, Owner: o})
		}
	}
	slices.SortFunc(out, func(a, b FixOwned) int { return a.Ref.Number - b.Ref.Number })
	return out, nil
}

func (f *fakeMagnumFixes) FixImport(_ context.Context, ref PRRef) (FixImport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imported++
	return f.imports[ref], nil
}

func (f *fakeMagnumFixes) FixPR(_ context.Context, ref PRRef) (FixPR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prs[ref], nil
}

func (f *fakeMagnumFixes) ownerReads() []ownerRead {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reads)
}

// flipAt is when magnum handed the fix lane's PRs to the factory.
var flipAt = t0.Add(-time.Hour)

// fixHarness is a harness with the fix lane on: [factory] fix "on", a
// [[watch]] of example whose fix identity is the fixer App, magnum's
// registry (fakeMagnumFixes) holding PR example/shop#7 open at headA with a
// review of 2 findings, and a checkout its claim gets.
func fixHarness(t *testing.T, edit ...func(d *Deps)) (*harness, *fakeMagnumFixes) {
	t.Helper()
	var fixes *fakeMagnumFixes
	h := newHarness(t, append([]func(d *Deps){func(d *Deps) {
		fixes = newFakeMagnumFixes(d.Registry)
		d.Fixes = fixes
	}}, edit...)...)
	fixes.reg, fixes.now = h.reg, h.clock.Now
	h.rt.fixer.reportDir = t.TempDir()
	h.cfg.Factory.Fix = config.FactoryFixOn
	h.cfg.Identities = append(h.cfg.Identities,
		config.Identity{Name: "zhuravel", Kind: "gh", Login: "zhuravel"},
		config.Identity{Name: "fixer-app", Kind: "app", Login: "fixer-app[bot]", AppID: 5, UserID: 99, TokenRepositories: []string{"shop"}},
		config.Identity{Name: "talkable-app", Kind: "app", Login: "talkable[bot]", AppID: 6, UserID: 98})
	h.cfg.Watches = append(h.cfg.Watches, config.Watch{Owner: "example", Include: []string{"*"}, Identity: "talkable-app", FixIdentity: "fixer-app"})
	fixes.prs[shopPR] = FixPR{Found: true, Open: true, URL: "https://github.com/example/shop/pull/7", Head: headA, HeadRef: "fix-totals",
		BaseRef: "master", DefaultBranch: "master", Author: "zhuravel", Identity: "talkable-app", HasReview: true,
		Review: store.ReviewSummary{RunID: "r-review", SHA: headA, URL: "https://github.com/example/shop/pull/7#pullrequestreview-1",
			Counts: [4]int{0, 1, 1, 0}, Event: "REQUEST_CHANGES"}}
	h.copies.fix.claimed = FixCheckout{Name: "fix-example/shop#7", Path: h.layout.FactoryCheckout("example/shop", 7), Head: headA}
	return h, fixes
}

// handOver makes ref the factory's in magnum's registry (its owner row,
// flipped at flipAt).
func (f *fakeMagnumFixes) handOver(ref PRRef) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owners[ref] = fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: flipAt, By: "magnum fix --handover"}
}

// queueFix queues a fix of ref's work as imported for its flip at flipAt,
// cycle 1 of 3, at head.
func (h *harness) queueFix(ref PRRef, head string) registry.PRWork {
	h.t.Helper()
	w, err := h.reg.EnsurePRWork(h.ctx, ref.Repo, ref.Number)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.reg.UpdatePRWork(h.ctx, w.ID, nil, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 3)
		u.Set("head", head)
		u.Set("flipped_at", flipAt)
		u.Set("imported_at", flipAt)
	}); err != nil {
		h.t.Fatal(err)
	}
	return h.work(w.ID)
}

// work is PR work id as the registry has it.
func (h *harness) work(id int64) registry.PRWork {
	h.t.Helper()
	w, err := h.reg.PRWorkByID(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return w
}

// fixTick runs a tick, lets the claims it began end, and runs another.
func (h *harness) fixTick() {
	h.t.Helper()
	h.tick()
	h.e.waitBackground()
	h.tick()
}

// eventsWith are the daemon's own events of kind whose text has words.
func (h *harness) eventsWith(kind, words string) []registry.Event {
	h.t.Helper()
	var out []registry.Event
	for _, ev := range h.events(0, kind) {
		if strings.Contains(ev.Text, words) {
			out = append(out, ev)
		}
	}
	return out
}

// No fixer starts on a PR without a fresh owner row in magnum's registry
// that names the factory (the engine owner's rule: the fixer side fails
// closed). Fresh means read after the start wrote the factory's lease on
// the PR's work (P1 of the reviewer's T4a.1 brief), never a poll's cache:
// no row (magnum fixes the PR), a failed read, a row that names returning
// and a row that does not parse each start no fixer and claim no checkout,
// release the lease and leave worked_at unset (a PR the factory has not
// worked may go back to magnum), and say why. With a row naming the
// factory, read after the lease, the fixer starts.
func TestTheFactoryStartsNoFixerWithoutAFreshOwnerRow(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(f *fakeMagnumFixes)
		want string
	}{
		{"no owner row", func(*fakeMagnumFixes) {}, "magnum fixes the PR"},
		{"a failed read", func(f *fakeMagnumFixes) { f.ownerErr = errors.New("database is locked") }, "cannot be read (database is locked)"},
		{"a returning row", func(f *fakeMagnumFixes) {
			f.owners[shopPR] = fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: flipAt, Flipped: flipAt}
		}, "returning"},
		{"a row that does not parse", func(f *fakeMagnumFixes) {
			f.answer = func(PRRef, bool) (fixwork.FixOwner, bool, error) {
				return fixwork.FixOwner{}, false, errors.New(`fix owner "{": unexpected end of JSON input`)
			}
		}, "cannot be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, fixes := fixHarness(t)
			tc.set(fixes)
			w := h.queueFix(shopPR, headA)
			h.fixTick()
			if got := h.rt.fixerStarts(); len(got) != 0 {
				t.Fatalf("%d fixers started without a fresh owner row naming the factory", len(got))
			}
			if n := h.copies.fixClaims(); n != 0 {
				t.Fatalf("%d checkouts claimed without a fresh owner row naming the factory", n)
			}
			got := h.work(w.ID)
			if got.LeaseHolder != "" || !got.WorkedAt.IsZero() || got.Phase == registry.PRWorkFixing {
				t.Fatalf("the PR's work after a refused start: phase %s, lease %q, worked %v", got.Phase, got.LeaseHolder, got.WorkedAt)
			}
			if evs := h.eventsWith("fix.refused", tc.want); len(evs) == 0 {
				t.Fatalf("no fix.refused event says %q: %+v", tc.want, h.events(0, "fix.refused"))
			}
		})
	}

	h, fixes := fixHarness(t)
	fixes.handOver(shopPR)
	w := h.queueFix(shopPR, headA)
	h.fixTick()
	starts := h.rt.fixerStarts()
	if len(starts) != 1 || starts[0].Work != w.ID || starts[0].Role.Identity != "fixer-app" {
		t.Fatalf("fixer starts %+v, want one for PR work %d as the watch's fix identity", starts, w.ID)
	}
	reads := fixes.ownerReads()
	if len(reads) == 0 || slices.ContainsFunc(reads, func(r ownerRead) bool { return !r.leased }) {
		t.Fatalf("owner reads %+v, want every read that let the fixer start made under the factory's lease", reads)
	}
	if got := h.work(w.ID); got.Phase != registry.PRWorkFixing || got.WorkedAt.IsZero() || !got.Leased(h.clock.Now()) {
		t.Fatalf("the PR's work at its fixer's turn: phase %s, worked %v, lease %q until %v", got.Phase, got.WorkedAt, got.LeaseHolder,
			got.LeaseUntil)
	}
}
