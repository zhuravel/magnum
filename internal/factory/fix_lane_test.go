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
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// fakeFixer is the fixers' side of fakeRuntime: the StartFixer calls, the
// state of each fixer's run (FixerRun), the time-up lines (TellFixer) and
// the parks (ParkFixer). StartFixer records its run as the runtime does
// (FixerStart.Record, before the prompt) and leaves it working. A next
// cycle's side: the ResumeFixer calls (resumed scripts what the n-th
// answers, from 0; nil: the parked conversation resumed), the PromptFixer
// calls, the reads of the fixer's pane (pane scripts what the n-th shows;
// nil: 20% shown, idle; reads are the clock's times of them), the
// CompactFixer calls (onCompact runs at each, compactErr is their answer,
// compactHang has them wait for their context's end, as a compaction a
// restart cuts) and the FreshFixer calls (freshErr their answer; notQuit,
// the fixer would not quit, so it goes on in its conversation: fresh false,
// no error). turns are every turn's first prompt, StartFixer's and
// PromptFixer's, in order; calls the order of the fixer's calls ("start",
// "resume", "pane", "compact", "fresh", "prompt", "continue"). identity is
// the identity each work's fixer pane acts as (StartFixer's role, a renewed
// resume's), which ContinueFixer and PromptFixer refuse to go on as another
// (ErrFixerIdentity; refused, the prompts PromptFixer refused), and which
// ResumeFixer renews (Renewed) when the resume's role acts as another, as
// the runtime does; renewStale leaves a renewed pane acting as the old
// identity; resumeWait, when it answers an error for the n-th resume (from
// 0), has that resume answer it before it acts (a wait: the drain, a
// memory hold, a new pause); startRenewed has StartFixer say the fixer it
// parked acted as another identity; startErr and promptErr are what every
// StartFixer and PromptFixer call answers before it acts (a hold: the
// Mac's memory, the drain).
type fakeFixer struct {
	starts       []runtime.FixerStart
	runs         map[string]runtime.FixerRunState
	tells        []string
	tellErr      error // what TellFixer answers
	parks        []int64
	tidied       []int64 // the works whose fixer's scratch a cycle's end tidied (TidyFixer)
	startErr     error
	seq          int
	continues    []string // the prompts of the ContinueFixer calls
	continueEnvs []map[string]string
	continueGone bool     // ContinueFixer finds the fixer's session gone
	marked       []string // the runs ContinueFixer marked continued (FixerContinue.Paused), in order
	markErr      error    // ContinueFixer's answer when the mark cannot be written (the runtime's: a *runtime.WaitError)
	reportDir    string   // where the runs' reports go ("" : the root, never written)
	resumes      []runtime.FixerResume
	resumed      func(n int) runtime.FixerResumed
	prompts      []runtime.FixerStart
	pane         func(n int) runtime.FixerPane
	reads        []time.Time
	compacts     int
	onCompact    func()
	compactErr   error
	compactHang  bool
	freshes      int
	freshErr     error
	notQuit      bool
	turns        []runtime.FixerStart
	calls        []string
	identity     map[int64]string
	refused      []runtime.FixerStart
	renewStale   bool
	resumeWait   func(n int) error
	startRenewed bool // StartFixer parked an earlier loop's fixer of another identity
	promptErr    error
	typed        map[string]bool          // by run: someone typed into the fixer's pane during it (FixerTyped)
	onStart      func(runtime.FixerStart) // runs at each StartFixer call, before it acts (with f.mu free)
	// retells are RetellFixer's texts ("<run>: <text>"); retellErr fails it,
	// as a session that is gone does; onRetell runs once the run is back at
	// work, with its id.
	retells   []string
	retellErr error
	onRetell  func(id string)
	// onTell runs at each TellFixer call, after it recorded the text (with
	// f.mu free): the time a time-up line takes to go.
	onTell func()
	// mayStart is the engine's holds as the runtime's ContinueFixer passes
	// them (runtime.Deps.MayStart: a drain is a *runtime.WaitError of its
	// who); nil holds nothing. onContinue runs at each ContinueFixer call
	// that would go on, before its new run (with f.mu free).
	mayStart   func() (who, what string, ok bool)
	onContinue func()
	// live is the run of each work's live fixer, its pane in the work's
	// checkout (StartFixer's, a next cycle's, a continue's), until a park
	// (ParkFixer, ParkLeft) parks it; ParkLeft finds it at work while that
	// run works, you in its pane while you is set, answers leftErr (an
	// agents.ErrBusy: herdr shows it busy) before it parks, and counts its
	// calls (leftCalls); onLeft runs at each ParkLeft call, before it acts
	// (with f.mu free).
	live      map[int64]string
	you       bool
	leftErr   error
	leftCalls int
	onLeft    func(work int64)
	onParked  func(work int64) // runs at each park that parks (ParkFixer, ParkLeft), with f.mu held
}

// ParkLeft parks the fake fixer an earlier loop left as the runtime's
// does: none live parks nothing; its run at work, or you in its pane, keep
// it (AtWork, You); leftErr is herdr's busy; else it is parked (parks),
// Renewed when its pane acted as another identity than the role's.
func (f *fakeRuntime) ParkLeft(_ context.Context, l runtime.FixerLeft) (runtime.FixerParked, error) {
	f.mu.Lock()
	on := f.fixer.onLeft
	f.fixer.leftCalls++
	f.mu.Unlock()
	if on != nil {
		on(l.Work)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	run, ok := f.fixer.live[l.Work]
	if !ok {
		return runtime.FixerParked{}, nil
	}
	switch st := f.fixer.runs[run].State; {
	case st == store.RunPending || st == store.RunSubmitted || st == store.RunWorking:
		return runtime.FixerParked{AtWork: config.FactoryFixerRole}, nil
	case f.fixer.you:
		return runtime.FixerParked{AtWork: config.FactoryFixerRole, You: true}, nil
	case f.fixer.leftErr != nil:
		return runtime.FixerParked{}, f.fixer.leftErr
	}
	delete(f.fixer.live, l.Work)
	f.fixer.parks = append(f.fixer.parks, l.Work)
	if f.fixer.onParked != nil {
		f.fixer.onParked(l.Work)
	}
	was := f.fixer.identity[l.Work]
	return runtime.FixerParked{Parked: true, Renewed: l.Role.Name != "" && was != "" && was != l.Role.Identity}, nil
}

// liveRunLocked notes run as work's live fixer (with f.mu held).
func (f *fakeRuntime) liveRunLocked(work int64, run string) {
	if f.fixer.live == nil {
		f.fixer.live = map[int64]string{}
	}
	f.fixer.live[work] = run
}

// newFixerRun records a new working run of the fake fixer and returns its
// id and report (with f.mu held).
func (f *fakeRuntime) newFixerRunLocked() (string, string) {
	f.fixer.seq++
	id := fmt.Sprintf("r-fix-%d", f.fixer.seq)
	return id, f.fixer.reportDir + "/reviews/factory-fix/fix/" + id + "/fix-report.md"
}

func (f *fakeRuntime) StartFixer(ctx context.Context, s runtime.FixerStart) (runtime.FixerTurn, error) {
	if err := f.mayFixer(ctx, s.Work, s.Role); err != nil {
		return runtime.FixerTurn{}, err
	}
	f.mu.Lock()
	on := f.fixer.onStart
	f.mu.Unlock()
	if on != nil {
		on(s)
	}
	f.mu.Lock()
	f.fixer.starts = append(f.fixer.starts, s)
	f.fixer.calls = append(f.fixer.calls, "start")
	if err := f.fixer.startErr; err != nil {
		f.mu.Unlock()
		return runtime.FixerTurn{}, err
	}
	if f.fixer.identity == nil {
		f.fixer.identity = map[int64]string{}
	}
	f.fixer.identity[s.Work] = s.Role.Identity
	renewed := f.fixer.startRenewed
	f.mu.Unlock()
	turn, err := f.promptFixer(ctx, s)
	turn.Renewed = renewed
	return turn, err
}

// promptFixer is a turn's first prompt to the fake fixer: its run recorded
// before the prompt, then at work.
func (f *fakeRuntime) promptFixer(ctx context.Context, s runtime.FixerStart) (runtime.FixerTurn, error) {
	f.mu.Lock()
	id, report := f.newFixerRunLocked()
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
	f.fixer.turns = append(f.fixer.turns, s)
	f.liveRunLocked(s.Work, id)
	return runtime.FixerTurn{Run: id, Report: report, Pane: "p_fix_" + id}, nil
}

// ResumeFixer brings the fake fixer back for a next cycle, as resumed
// scripts it, under its kind's pause: a pane acting as another identity
// than the resume's role is renewed (parked first, Renewed), as the
// runtime's, and acts as the resume's identity from then on (unless
// renewStale).
func (f *fakeRuntime) ResumeFixer(ctx context.Context, r runtime.FixerResume) (runtime.FixerResumed, error) {
	if err := f.mayFixer(ctx, r.Work, r.Role); err != nil {
		return runtime.FixerResumed{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.calls = append(f.fixer.calls, "resume")
	if w := f.pauses[r.Role.AgentKind()]; w != nil {
		return runtime.FixerResumed{}, w
	}
	n := len(f.fixer.resumes)
	if f.fixer.resumeWait != nil {
		if err := f.fixer.resumeWait(n); err != nil {
			return runtime.FixerResumed{}, err
		}
	}
	f.fixer.resumes = append(f.fixer.resumes, r)
	out := runtime.FixerResumed{Pane: "p_fix_resumed", Resumed: true}
	if f.fixer.resumed != nil {
		out = f.fixer.resumed(n)
	}
	if f.fixer.identity == nil {
		f.fixer.identity = map[int64]string{}
	}
	if was := f.fixer.identity[r.Work]; was != "" && was != r.Role.Identity {
		out.Renewed, out.Live = true, false
		if f.fixer.renewStale {
			return out, nil
		}
	}
	if f.fixer.identity[r.Work] == "" || out.Renewed || !out.Resumed {
		f.fixer.identity[r.Work] = r.Role.Identity
	}
	return out, nil
}

// PromptFixer sends a next cycle's prompt to the fake fixer, under its
// kind's pause, unless its pane acts as another identity than the role's
// now (ErrFixerIdentity, nothing sent: refused), as the runtime's.
func (f *fakeRuntime) PromptFixer(ctx context.Context, s runtime.FixerStart) (runtime.FixerTurn, error) {
	if err := f.mayFixer(ctx, s.Work, s.Role); err != nil {
		return runtime.FixerTurn{}, err
	}
	f.mu.Lock()
	f.fixer.calls = append(f.fixer.calls, "prompt")
	if w := f.pauses[s.Role.AgentKind()]; w != nil {
		f.mu.Unlock()
		return runtime.FixerTurn{}, w
	}
	if err := f.fixer.promptErr; err != nil {
		f.mu.Unlock()
		return runtime.FixerTurn{}, err
	}
	if was := f.fixer.identity[s.Work]; was != "" && was != s.Role.Identity {
		f.fixer.refused = append(f.fixer.refused, s)
		f.mu.Unlock()
		return runtime.FixerTurn{}, fmt.Errorf("the fixer of %s: %w, %s", s.Key, runtime.ErrFixerIdentity, s.Role.Identity)
	}
	f.fixer.prompts = append(f.fixer.prompts, s)
	f.mu.Unlock()
	return f.promptFixer(ctx, s)
}

// FixerPane is the fake fixer's pane as pane scripts it, the clock's time
// of each read recorded.
func (f *fakeRuntime) FixerPane(context.Context, int64, string) (runtime.FixerPane, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.calls = append(f.fixer.calls, "pane")
	n := len(f.fixer.reads)
	f.fixer.reads = append(f.fixer.reads, f.now())
	if f.fixer.pane != nil {
		return f.fixer.pane(n), nil
	}
	return runtime.FixerPane{Used: 20, Shown: true, Idle: true}, nil
}

// CompactFixer is the fake fixer's /compact: onCompact runs, then it
// answers compactErr, or waits for its context's end (compactHang).
func (f *fakeRuntime) CompactFixer(ctx context.Context, _ int64, _ string) error {
	f.mu.Lock()
	f.fixer.calls = append(f.fixer.calls, "compact")
	f.fixer.compacts++
	on, err, hang := f.fixer.onCompact, f.fixer.compactErr, f.fixer.compactHang
	f.mu.Unlock()
	if on != nil {
		on()
	}
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

// FreshFixer starts the fake fixer fresh, or answers freshErr, or finds it
// would not quit (notQuit: fresh false, no error).
func (f *fakeRuntime) FreshFixer(ctx context.Context, work int64, role config.Role) (bool, error) {
	if err := f.mayFixer(ctx, work, role); err != nil {
		return false, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.calls = append(f.fixer.calls, "fresh")
	f.fixer.freshes++
	if f.fixer.freshErr != nil {
		return false, f.fixer.freshErr
	}
	return !f.fixer.notQuit, nil
}

// fixerTurns are every turn's first prompt to the fake fixer, a loop's
// first cycle's (StartFixer) and a next cycle's (PromptFixer), in order.
func (f *fakeRuntime) fixerTurns() []runtime.FixerStart {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.fixer.turns)
}

// fixerCalls are the fake fixer's calls in order.
func (f *fakeRuntime) fixerCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.fixer.calls)
}

// paneReads are the clock's times of the fake fixer's pane reads.
func (f *fakeRuntime) paneReads() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.fixer.reads)
}

// ContinueFixer goes on with a paused fixer's turn as the runtime does: the
// run its pause ended marked continued (marked), then a new working run
// recorded before its prompt, unless the engine's holds stop it (mayStart:
// a drain), the fixer's session is gone (continueGone), a pause holds the
// kind, its pane acts as another identity than the role's now
// (ErrFixerIdentity), or the mark cannot be written (markErr).
func (f *fakeRuntime) ContinueFixer(ctx context.Context, c runtime.FixerContinue) (runtime.FixerTurn, error) {
	if err := f.mayFixer(ctx, c.Work, c.Role); err != nil {
		return runtime.FixerTurn{}, err
	}
	f.mu.Lock()
	f.fixer.calls = append(f.fixer.calls, "continue")
	may, on := f.fixer.mayStart, f.fixer.onContinue
	f.mu.Unlock()
	if may != nil {
		if who, what, ok := may(); !ok {
			return runtime.FixerTurn{}, &runtime.WaitError{Who: who, What: what}
		}
	}
	f.mu.Lock()
	if w := f.pauses[c.Role.AgentKind()]; w != nil {
		f.mu.Unlock()
		return runtime.FixerTurn{}, w
	}
	if f.fixer.continueGone {
		f.mu.Unlock()
		return runtime.FixerTurn{}, fmt.Errorf("the fixer of %s: %w", c.Key, runtime.ErrFixerGone)
	}
	if was := f.fixer.identity[c.Work]; was != "" && was != c.Role.Identity {
		f.mu.Unlock()
		return runtime.FixerTurn{}, fmt.Errorf("the fixer of %s: %w, %s", c.Key, runtime.ErrFixerIdentity, c.Role.Identity)
	}
	if err := f.fixer.markErr; err != nil {
		f.mu.Unlock()
		return runtime.FixerTurn{}, err
	}
	if on != nil {
		f.mu.Unlock()
		on()
		f.mu.Lock()
	}
	if c.Paused != "" && !slices.Contains(f.fixer.marked, c.Paused) {
		f.fixer.marked = append(f.fixer.marked, c.Paused)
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
	f.fixer.continueEnvs = append(f.fixer.continueEnvs, c.Env)
	f.fixer.runs[id] = runtime.FixerRunState{State: store.RunWorking}
	f.liveRunLocked(c.Work, id)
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
	f.fixer.tells = append(f.fixer.tells, id+": "+text)
	hook, err := f.fixer.onTell, f.fixer.tellErr
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (f *fakeRuntime) RetellFixer(_ context.Context, id, text string) error {
	f.mu.Lock()
	f.fixer.retells = append(f.fixer.retells, id+": "+text)
	if err := f.fixer.retellErr; err != nil {
		f.mu.Unlock()
		return err
	}
	if st := f.fixer.runs[id]; st.State != store.RunEnded {
		f.mu.Unlock()
		return fmt.Errorf("retell %s: the run is %s, not ended", id, st.State)
	}
	f.fixer.runs[id] = runtime.FixerRunState{State: store.RunWorking}
	hook := f.fixer.onRetell
	f.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	return nil
}

func (f *fakeRuntime) ParkFixer(_ context.Context, work int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.parks = append(f.fixer.parks, work)
	delete(f.fixer.live, work)
	if f.fixer.onParked != nil {
		f.fixer.onParked(work)
	}
	return nil
}

// TidyFixer notes a fix cycle's end's tidy of its fixer's scratch
// (fakeFixer.tidied).
func (f *fakeRuntime) TidyFixer(_ context.Context, work int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fixer.tidied = append(f.fixer.tidied, work)
	return nil
}

// SweepScratch notes the checkouts of a scratch sweep (fakeRuntime.swept)
// and, with sweepGate, waits for it.
func (f *fakeRuntime) SweepScratch(_ context.Context, checkouts []string) error {
	f.mu.Lock()
	f.swept = append(f.swept, slices.Clone(checkouts))
	gate, started := f.sweepGate, f.sweepStarted
	f.mu.Unlock()
	if started != nil {
		started <- struct{}{}
	}
	if gate != nil {
		<-gate
	}
	return nil
}

// scratchCalls are the fixers' tidies and the sweeps so far.
func (f *fakeRuntime) scratchCalls() (tidied []int64, swept [][]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.fixer.tidied), slices.Clone(f.swept)
}

// FixerTyped says whether someone typed into the pane of the fixer's run
// id while it ran (fakeFixer.typed).
func (f *fakeRuntime) FixerTyped(_ context.Context, id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fixer.typed[id]
}

// FixKeptRefs lists the kept refs the fake's clone has (fakeFixes.keptRefs);
// a clone with no entry is not there.
func (f *fakeCopies) FixKeptRefs(_ context.Context, clone string) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	refs, ok := f.fix.keptRefs[clone]
	return refs, ok, nil
}

// FixKeptRead says a kept ref as git has it now (fakeFixes.keptRead): one
// with no entry carries one commit, named by the ref, that nothing else
// holds.
func (f *fakeCopies) FixKeptRead(_ context.Context, clone, ref, _ string) (fixwork.KeptCommit, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if k, ok := f.fix.keptRead[ref]; ok {
		return k, nil
	}
	return fixwork.KeptCommit{Ref: ref, SHA: ref[strings.LastIndex(ref, "/")+1:], Commits: 1, Clone: clone}, nil
}

// PruneFixKept deletes nothing: the copies' prune is tested over git
// (fix_kept_test.go).

func (f *fakeCopies) PruneFixKept(context.Context, string, []string) ([]string, error) {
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
	// lows is magnum's record of each identity's run of low GitHub budget
	// (engine.KVGitHubLow).
	lows map[string]engine.GitHubLow
	// answers are magnum's answers to the other requests the lane wrote,
	// by id (fakeMagnumRequests.attention writes them); a request with
	// none is pending; answerReads counts MagnumAnswer's reads.
	answers     map[int64]MagnumAnswer
	answerReads int
	// ci is magnum's CI of each PR as the CI fix reads it (FixCI); ciErr
	// fails every read of it.
	ci    map[PRRef]FixCIPR
	ciErr error
	// looks are magnum's facts of each PR as the look reads them (FixLook,
	// its owner row taken from owners), lookErr fails the reads of a PR,
	// and lookReads counts them; polls are the watches' poll records
	// (LookPass; nil: every watch asked polled well at the fake's now),
	// pauses magnum's pauses that ended, passErr fails the read.
	looks     map[PRRef]FixLook
	lookErr   map[PRRef]error
	lookReads int
	polls     map[string]engine.WatchPoll
	pauses    []fixwork.Hold
	passErr   error
	// reports are magnum's fixer reports of each PR (FixReports), which
	// reportReads counts.
	reports     map[PRRef][]fixwork.CallReport
	reportReads int
}

// FixReports is magnum's fixer reports of ref as the fake holds them.
func (f *fakeMagnumFixes) FixReports(_ context.Context, ref PRRef) ([]fixwork.CallReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reportReads++
	return slices.Clone(f.reports[ref]), nil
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
		imports: map[PRRef]FixImport{}, rereviews: map[fixwork.FixRef]*fakeReReview{}, lows: map[string]engine.GitHubLow{},
		answers: map[int64]MagnumAnswer{}, ci: map[PRRef]FixCIPR{}, looks: map[PRRef]FixLook{}, lookErr: map[PRRef]error{}}
}

// MagnumAnswer is magnum's answer to request id (answers), pending when it
// has none.
func (f *fakeMagnumFixes) MagnumAnswer(_ context.Context, id int64) (MagnumAnswer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answerReads++
	if a, ok := f.answers[id]; ok {
		return a, nil
	}
	return MagnumAnswer{State: store.RequestPending}, nil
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
	h.e.d.Services.Wait() // services.go: the probes the tick started answer, so the next tick reads them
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
