package engine

// Setup failures shared across a pool's slots (DECISIONS "The same setup
// failure in several slots is one alert that names the cause, and it ends by
// itself"): on 2026-12-25 one new tool version made every slot of a pool fail
// for 13 hours, and the operator got an alert per slot and per PR, none of
// which named the cause. Every step that sets a pool slot up goes through
// setupWatch, which records each failure with its cause line; two slots that
// fail the same way, not all for one PR, open one shared failure of the pool.
// While it is open magnum tries one of its slots at a time, charges no PR for
// it, and a slot that passes the step it failed on ends it. shared_failure.go
// does the same for agent launches.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/cleanup"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The events of a pool's shared setup failure, their subject the pool's
// ("pool:<repo>") but for the first: each failed step of a slot (info, under
// the slot), the failure opened (warn) or opened again, a second cause that
// joined it, a try of one slot, its end, and a round that failed on it
// (under the PR).
const (
	eventSetupStepFailed  = "slot.setup_step_failed"
	eventSharedSetup      = "slot.shared_failure" // incidents.SharedSetupOpened
	eventSharedSetupJoin  = "slot.shared_failure_joined"
	eventSharedSetupTry   = "slot.shared_failure_try"
	eventSharedSetupEnded = "slot.shared_failure_ended" // incidents.SharedSetupEnded
	eventRoundSetupShared = "round.setup_shared"
)

const (
	// sharedSetupWindow is how close in time two slots' failures come to be
	// one, and how long a slot's failure keeps the shared one open once
	// nothing of it can be tried.
	sharedSetupWindow = 6 * time.Hour
	// sharedSetupQuiet is how long after its end the same failure opens
	// again without a second toast.
	sharedSetupQuiet = 24 * time.Hour
	// sharedSetupFirstTry is the wait before the first try of a slot; it
	// doubles up to [daemon] slot_auto_repair_every.
	sharedSetupFirstTry = 30 * time.Minute
	sharedSetupKey      = "shared_setup" // its heavy job
	setupCauseRunes     = 200
)

// The steps a pool slot's setup fails at, as its failures record them: a
// script list of the pool (slots.ScriptRun), else the operation around it.
const (
	stepCheckout = "checkout"
	stepDeps     = "deps"
	stepResetDB  = "reset_db"
	stepRelease  = "release"
	stepRepair   = "repair"       // a provisioning too
	stepSchema   = "schema_check" // the look at what a slot's databases carry
)

// How a shared setup failure ended (SharedSetup.How).
const (
	setupEndTry     = "try"      // magnum's own try of a slot
	setupEndRound   = "round"    // a round's checkout or schema load
	setupEndRelease = "release"  // an eviction's or a cleanup's release
	setupEndAgent   = "operator" // a step the operator agent asked for (operator_steps.go)
	setupEndCommand = "command"  // a repair or release somebody asked for
	setupEndNothing = "nothing"  // nothing of it was left to try
)

// KVSharedSetup holds the pools' shared setup failures (JSON: SharedSetup by
// the pool's repository), an ended one for sharedSetupQuiet.
const KVSharedSetup = "daemon.shared_setup"

// SharedSetup is one setup failure that several slots of a pool share.
type SharedSetup struct {
	Pool   string               `json:"pool"`
	Faults []SetupFault         `json:"faults"` // in the order they joined
	Slots  map[string]SetupSlot `json:"slots"`
	PRs    map[string]SetupPR   `json:"prs,omitempty"` // by owner/name#N
	Since  time.Time            `json:"since"`
	Ended  time.Time            `json:"ended,omitzero"`
	How    string               `json:"how,omitempty"`
	By     string               `json:"by,omitempty"` // the slot that passed
	// EndTold says that the end's event is written (tell).
	EndTold bool `json:"end_told,omitempty"`
	// Run is the daemon's build and config when it was last looked at;
	// Changed names the parts that changed while it was open, and Commanded
	// that a repair or a release was asked for meanwhile.
	Run       runFingerprint `json:"run"`
	Changed   []string       `json:"changed,omitempty"`
	Commanded bool           `json:"commanded,omitempty"`
	// Tries counts the failed tries in a row; LastTry is when the last one
	// began, at first the opening. NextTry is zero when no slot can be tried.
	Tries   int       `json:"tries,omitempty"`
	LastTry time.Time `json:"last_try,omitzero"`
	NextTry time.Time `json:"next_try,omitzero"`
	// Quiet is when each signature of the pool's earlier shared failures
	// ended, for sharedSetupQuiet: failures from before it count no more.
	Quiet map[string]time.Time `json:"quiet,omitempty"`
	// Settling says that a PR of it may still settle a round that failed on
	// it before the end (giveBack).
	Settling bool `json:"settling,omitempty"`
	// Heal are the slots whose release resumes once it ended.
	Heal []string `json:"heal,omitempty"`
	// Operator is what the operator agent found, while it is open
	// (operator_agent.go).
	Operator *OperatorNote `json:"operator,omitempty"`
}

// SetupFault is one cause of a shared setup failure. Again says that it is
// back within sharedSetupQuiet of its end, which is no news, and Told that
// its event and toast are out (tell).
type SetupFault struct {
	Signature string `json:"signature"`
	Cause     string `json:"cause"`
	Again     bool   `json:"again,omitempty"`
	Told      bool   `json:"told,omitempty"`
}

// SetupSlot is a slot that failed on it: the step, whether that was on the
// pool's base (a repair, a provisioning, a release) rather than on a PR's
// checkout, for which PR, when last, and when magnum last tried it. Left says
// that its latest failure is another one: the slot is evidence only, and its
// own alerts and repairs go on.
type SetupSlot struct {
	Step  string    `json:"step"`
	Base  bool      `json:"base,omitempty"`
	PR    string    `json:"pr,omitempty"`
	At    time.Time `json:"at"`
	Tried time.Time `json:"tried,omitzero"`
	Left  bool      `json:"left,omitempty"`
}

// SetupPR is a PR whose latest setup failure is a shared one: how many of its
// rounds ended on it while it was open.
type SetupPR struct {
	Fails int `json:"fails,omitempty"`
}

// Open reports whether it still stands.
func (r *SharedSetup) Open() bool { return r != nil && !r.Since.IsZero() && r.Ended.IsZero() }

// Has reports whether slot name is one of it now: it is open, and the slot's
// latest setup failure is its.
func (r *SharedSetup) Has(name string) bool {
	_, ok := r.member(name)
	return ok
}

func (r *SharedSetup) member(name string) (SetupSlot, bool) {
	if !r.Open() {
		return SetupSlot{}, false
	}
	m, ok := r.Slots[name]
	return m, ok && !m.Left
}

// ID tells its first cause from the pool's other ones: a failure that comes
// back has the ID it had.
func (r *SharedSetup) ID() string {
	if len(r.Faults) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(r.Faults[0].Signature))
	return hex.EncodeToString(sum[:4])
}

// SlotNames are the slots that failed on it, by name.
func (r *SharedSetup) SlotNames() []string { return slices.Sorted(maps.Keys(r.Slots)) }

// Causes are its cause lines.
func (r *SharedSetup) Causes() string {
	var out []string
	for _, f := range r.Faults {
		out = append(out, f.Cause)
	}
	return strings.Join(out, "; and ")
}

// Size is "3 slots (review1, review2, review3) and 2 PRs".
func (r *SharedSetup) Size() string {
	s := textx.Count(len(r.Slots), "slot", "slots") + " (" + strings.Join(r.SlotNames(), ", ") + ")"
	if len(r.PRs) > 0 {
		s += " and " + textx.Count(len(r.PRs), "PR", "PRs")
	}
	return s
}

// Line is what `magnum status` says of it at now: the slots, the cause and
// the next try.
func (r *SharedSetup) Line(now time.Time) string {
	s := fmt.Sprintf("one setup failure in %s of %s since %s: %s; ", r.Size(), r.Pool, textx.Clock(r.Since, now), r.Causes())
	switch {
	case r.NextTry.IsZero():
		return s + "the next round or repair in one of them tries it again"
	case !now.Before(r.NextTry):
		return s + "magnum tries one of them next"
	}
	return s + "magnum tries one of them at " + textx.Clock(r.NextTry, now)
}

func (r *SharedSetup) holds(signature string) bool {
	return r.Open() && signature != "" && slices.ContainsFunc(r.Faults, func(f SetupFault) bool { return f.Signature == signature })
}

// onBase reports whether a slot of it failed on the pool's base: a new slot
// of the pool would fail too.
func (r *SharedSetup) onBase() bool {
	for name, s := range r.Slots {
		if s.Base && r.Has(name) {
			return true
		}
	}
	return false
}

// fresh reports whether what opened it still holds at now: two slots failed
// on it within sharedSetupWindow, not all for one PR. The retries of one PR
// alone never keep it open.
func (r *SharedSetup) fresh(now time.Time) bool {
	var fs []setupFailure
	for name, s := range r.Slots {
		if now.Sub(s.At) < sharedSetupWindow {
			fs = append(fs, setupFailure{Slot: name, PR: s.PR})
		}
	}
	return sharedBySlots(fs)
}

// take adds the failure f to it.
func (r *SharedSetup) take(f setupFailure) {
	if r.Slots == nil {
		r.Slots = map[string]SetupSlot{}
	}
	r.Slots[f.Slot] = SetupSlot{Step: f.Step, Base: f.Base, PR: f.PR, At: f.at, Tried: r.Slots[f.Slot].Tried}
	if f.PR == "" {
		return
	}
	if r.PRs == nil {
		r.PRs = map[string]SetupPR{}
	}
	if _, ok := r.PRs[f.PR]; !ok {
		r.PRs[f.PR] = SetupPR{}
	}
}

// drop lets slot name and PR pr ("" for none) go: their latest failure is
// another one.
func (r *SharedSetup) drop(name, pr string) {
	if m, ok := r.Slots[name]; ok {
		m.Left = true
		r.Slots[name] = m
	}
	delete(r.PRs, pr)
}

// ParseSharedSetups reads KVSharedSetup's value, by pool (nil for "" or a
// value that cannot be read).
func ParseSharedSetups(v string) []*SharedSetup {
	all := map[string]*SharedSetup{}
	if v == "" || json.Unmarshal([]byte(v), &all) != nil {
		return nil
	}
	var out []*SharedSetup
	for _, k := range slices.Sorted(maps.Keys(all)) {
		if all[k] != nil {
			out = append(out, all[k])
		}
	}
	return out
}

// setupFailure is one failed setup step, the data of its event. Signature is
// "" for a failure whose output names no cause: it is never a shared one.
type setupFailure struct {
	Pool      string `json:"pool"`
	Slot      string `json:"slot"`
	PR        string `json:"pr,omitempty"`
	Step      string `json:"step"`
	Base      bool   `json:"base,omitempty"`
	Cause     string `json:"cause"`
	Signature string `json:"signature,omitempty"`

	at time.Time
}

// sharedBySlots reports two slots or more that failed, not all for one PR:
// one PR that fails wherever it goes is that PR's own.
func sharedBySlots(fs []setupFailure) bool {
	names, prs := map[string]bool{}, map[string]bool{}
	for _, f := range fs {
		names[f.Slot], prs[f.PR] = true, true
	}
	return len(names) >= 2 && (len(prs) >= 2 || prs[""])
}

// setupWatch is the slot manager the engine drives, which tells the shared
// setup failures how each step of a pool slot's setup ended.
type setupWatch struct {
	Slots
	e *Engine

	mu       sync.Mutex // guards KVSharedSetup's read and write, trying, agent and recorded
	trying   string     // the slot of the try that runs
	agent    bool       // the try is a step of the operator agent's
	recorded bool       // the try's failure is on record (failed)
}

// watchSetups puts the watch around the engine's slot manager, and around the
// one of its cleanup's planner, which releases slots of its own.
func (e *Engine) watchSetups() {
	e.setups = &setupWatch{e: e}
	if e.d.Slots == nil {
		return
	}
	e.setups.Slots, e.d.Slots = e.d.Slots, e.setups
	if p, ok := e.d.Cleanup.(*cleanup.Planner); ok && p != nil && p.Slots != nil {
		watched := *p
		watched.Slots = cleanupSlots{p.Slots, e.setups}
		e.d.Cleanup = &watched
	}
}

type cleanupSlots struct {
	cleanup.Slots
	w *setupWatch
}

func (c cleanupSlots) Release(ctx context.Context, sl store.Slot, pool config.Pool, reason string) error {
	return c.w.step(ctx, sl, pool, nil, stepRelease, func(ctx context.Context) error { return c.Slots.Release(ctx, sl, pool, reason) })
}

func (w *setupWatch) Release(ctx context.Context, sl store.Slot, pool config.Pool, reason string) error {
	return w.step(ctx, sl, pool, nil, stepRelease, func(ctx context.Context) error { return w.Slots.Release(ctx, sl, pool, reason) })
}

func (w *setupWatch) Checkout(ctx context.Context, sl store.Slot, pr store.PR, pool config.Pool, sha string) error {
	return w.step(ctx, sl, pool, &pr, stepCheckout, func(ctx context.Context) error { return w.Slots.Checkout(ctx, sl, pr, pool, sha) })
}

func (w *setupWatch) CheckoutFetched(ctx context.Context, sl store.Slot, pr store.PR, pool config.Pool, sha, fetched string) error {
	return w.step(ctx, sl, pool, &pr, stepCheckout, func(ctx context.Context) error {
		return w.Slots.CheckoutFetched(ctx, sl, pr, pool, sha, fetched)
	})
}

func (w *setupWatch) Repair(ctx context.Context, sl store.Slot, pool config.Pool) error {
	return w.step(ctx, sl, pool, nil, stepRepair, func(ctx context.Context) error { return w.Slots.Repair(ctx, sl, pool) })
}

func (w *setupWatch) ProvisionPool(ctx context.Context, pool config.Pool, n int) error {
	sl := store.Slot{Name: pool.Slot(n), Path: pool.Path(n), RepoFullName: pool.Repo, Kind: store.SlotKindPool}
	return w.step(ctx, sl, pool, nil, stepRepair, func(ctx context.Context) error { return w.Slots.ProvisionPool(ctx, pool, n) })
}

// TryTool tries a newer tool version in sl. A failed trial is the version's
// and no setup failure of the slot. A slot that its way back left broken
// failed on the pool's own version, as a provisioning does.
func (w *setupWatch) TryTool(ctx context.Context, sl store.Slot, pool config.Pool, c slots.ToolCandidate) (string, error) {
	cause, err := w.Slots.TryTool(ctx, sl, pool, c)
	if back, ok := errors.AsType[*slots.WayBackError](err); ok && ctx.Err() == nil && !notSetups(back.Err) {
		at := cmp.Or(back.Script, stepRepair)
		w.failed(ctx, w.row(ctx, sl), nil, stepRepair, at, setupCause(back.Err, at))
	}
	return cause, err
}

func (w *setupWatch) EnsureSchema(ctx context.Context, sl store.Slot, pool config.Pool) (note string, err error) {
	err = w.step(ctx, sl, pool, nil, stepSchema, func(ctx context.Context) error {
		note, err = w.Slots.EnsureSchema(ctx, sl, pool)
		return err
	})
	return note, err
}

// RecordSchema records the schema of a round's load that passed.
func (w *setupWatch) RecordSchema(ctx context.Context, sl store.Slot, c slots.SchemaCheck) error {
	err := w.Slots.RecordSchema(ctx, sl, c)
	w.passed(ctx, sl, "", map[string]error{stepResetDB: nil})
	return err
}

// ResetFailed counts a round's schema reset that failed with cause, the whole
// line; its caller asked the machine's services first.
func (w *setupWatch) ResetFailed(ctx context.Context, sl store.Slot, cause string) (int, error) {
	n, err := w.Slots.ResetFailed(ctx, sl, clipCause(cause))
	if pool := w.e.cfg.PoolFor(sl.RepoFullName); pool != nil && !w.e.d.DryRun && cause != "" {
		w.failed(ctx, w.row(ctx, sl), nil, stepResetDB, stepResetDB, cause)
	}
	return n, err
}

// row is sl as the registry has it, sl itself when it has none.
func (w *setupWatch) row(ctx context.Context, sl store.Slot) store.Slot {
	if cur, err := w.e.st.SlotByName(ctx, sl.Name); err == nil {
		return cur
	}
	return sl
}

// step runs one operation of pool slot sl's setup and notes how it ended. pr
// is the PR it checks out (nil: the slot's own, if any).
func (w *setupWatch) step(ctx context.Context, sl store.Slot, pool config.Pool, pr *store.PR, op string, run func(context.Context) error) error {
	if w.e.d.DryRun || sl.Kind != store.SlotKindPool || pool.Repo == "" {
		return run(ctx)
	}
	before := w.row(ctx, sl)
	watched, scripts := slots.WatchScripts(ctx)
	err := run(watched)
	if ctx.Err() != nil {
		return err // a stop cut it
	}
	if op == stepRepair || (op == stepRelease && stalled(before)) {
		w.asked(ctx, before)
	}
	if err == nil {
		w.passed(ctx, before, op, scripts.Last())
		return nil
	}
	if notSetups(err) {
		return err
	}
	if _, _, down := w.e.poolServiceDownNow(ctx, pool); down { // services.go says it once
		return err
	}
	at := cmp.Or(scripts.Failed(), op)
	w.failed(ctx, before, pr, op, at, setupCause(err, at))
	return err
}

func stalled(sl store.Slot) bool {
	return sl.State == store.SlotReleasing || sl.State == store.SlotDirtySchema
}

// kept reports a slot that a person pinned or holds.
func kept(sl store.Slot) bool { return sl.Pinned || sl.HoldReason != nil }

// load reads the shared setup failures; the caller holds mu.
func (w *setupWatch) load(ctx context.Context) (map[string]*SharedSetup, error) {
	all, _, err := readKVJSON[map[string]*SharedSetup](ctx, w.e, KVSharedSetup, "the shared setup failures")
	if err != nil {
		w.e.warnUnlessStopped(ctx, err, "read the shared setup failures")
		return nil, err
	}
	if all == nil {
		all = map[string]*SharedSetup{}
	}
	return all, nil
}

// save records all; false when the registry refused it.
func (w *setupWatch) save(ctx context.Context, all map[string]*SharedSetup) bool {
	ctx = context.WithoutCancel(ctx)
	if err := writeKVJSON(ctx, w.e, KVSharedSetup, "the shared setup failures", all); err != nil {
		w.e.warnUnlessStopped(ctx, err, "record the shared setup failures")
		return false
	}
	return true
}

// commit records all, then says what is new in r: a stop between the two
// leaves it to the next tick (trySharedSetups).
func (w *setupWatch) commit(ctx context.Context, all map[string]*SharedSetup, r *SharedSetup) {
	if w.save(ctx, all) && w.tell(ctx, r) {
		w.save(ctx, all)
	}
}

// openIn is the pool's shared setup failure while it is open, else nil. It is
// one read, without mu: the phone's lock is held around it, and an opening
// takes that one under mu.
func (w *setupWatch) openIn(ctx context.Context, repo string) *SharedSetup {
	all, err := w.load(ctx)
	if err != nil || !all[repo].Open() {
		return nil
	}
	return all[repo]
}

// has reports a slot of the pool's open shared setup failure.
func (w *setupWatch) has(ctx context.Context, sl store.Slot) bool {
	return w.openIn(ctx, sl.RepoFullName).Has(sl.Name)
}

// holdsProvisioning reports a pool whose open shared failure is its base's:
// a slot it would provision now fails the same way.
func (w *setupWatch) holdsProvisioning(ctx context.Context, repo string) bool {
	r := w.openIn(ctx, repo)
	return r != nil && r.onBase()
}

// holdsLine reports a cause line of sl that its pool's open shared failure
// says already: it gets no toast of its own.
func (w *setupWatch) holdsLine(ctx context.Context, sl store.Slot, cause string) bool {
	return w.openIn(ctx, sl.RepoFullName).holds(slotSignature(cause, sl))
}

// holdsError reports an error of work on sl whose cause its pool's open
// shared failure has: any other one is counted and said as ever.
func (w *setupWatch) holdsError(ctx context.Context, sl store.Slot, err error) bool {
	if err == nil || notSetups(err) {
		return false
	}
	return w.holdsLine(ctx, sl, setupCause(err, stepCheckout))
}

// asked notes that a person's command worked on a slot of the open shared
// failure: the daemon's own paths leave its broken and stalled slots to the
// tries.
func (w *setupWatch) asked(ctx context.Context, sl store.Slot) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.trying == sl.Name {
		return
	}
	all, err := w.load(ctx)
	if err != nil {
		return
	}
	if r := all[sl.RepoFullName]; r.Has(sl.Name) && !r.Commanded {
		r.Commanded = true
		w.save(ctx, all)
	}
}

// proves reports whether an operation op that passed, in which the scripts of
// ran ran, passed what the slot failed at: a step it skipped, or that an
// earlier run completed, says nothing.
func (s SetupSlot) proves(op string, ran map[string]error) bool {
	switch s.Step {
	case stepCheckout, stepRelease, stepRepair, stepSchema:
		return s.Step == op
	}
	err, ok := ran[s.Step]
	return ok && err == nil
}

// passed notes an operation of slot sl (as it was before it) that passed: the
// slot of an open shared failure that passed what it failed at ends it.
func (w *setupWatch) passed(ctx context.Context, sl store.Slot, op string, ran map[string]error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	all, err := w.load(ctx)
	if err != nil {
		return
	}
	r := all[sl.RepoFullName]
	m, member := r.member(sl.Name)
	if !member || !m.proves(op, ran) {
		return
	}
	how := setupEndRound
	switch {
	case w.trying == sl.Name && w.agent:
		how = setupEndAgent
	case w.trying == sl.Name:
		how = setupEndTry
	case op == stepRepair, op == stepRelease && stalled(sl):
		how = setupEndCommand
	case op == stepRelease:
		how = setupEndRelease
	}
	w.end(ctx, r, how, sl.Name)
	w.commit(ctx, all, r)
}

// failed notes that operation op on slot sl failed, at what part of it, with
// its whole cause line: one record of it, and with the others the pool's
// shared failure.
func (w *setupWatch) failed(ctx context.Context, sl store.Slot, pr *store.PR, op, at, cause string) {
	e := w.e
	f := setupFailure{Pool: sl.RepoFullName, Slot: sl.Name, Step: at, Base: op == stepRepair || op == stepRelease,
		Cause: clipCause(cause), Signature: slotSignature(cause, sl), at: e.now()}
	if pr == nil && sl.PRID != nil && op != stepRepair {
		if own, err := e.st.PRByID(ctx, *sl.PRID); err == nil {
			pr = &own
		}
	}
	if pr != nil {
		if repo, err := e.st.RepoByID(ctx, pr.RepoID); err == nil {
			f.PR = prLabel(repo, pr.Number)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.recorded = w.recorded || w.trying == f.Slot
	all, err := w.load(ctx)
	if err != nil {
		return
	}
	r := all[f.Pool]
	if r.holds(f.Signature) {
		r.take(f)
		w.record(ctx, f)
		w.save(ctx, all)
		return
	}
	past := w.past(ctx, f, r) // before f's own record
	w.record(ctx, f)
	again := r != nil && f.Signature != "" && f.at.Sub(r.Quiet[f.Signature]) <= sharedSetupQuiet
	if f.Signature != "" && (sharedBySlots(append(past, f)) || (again && f.Base)) {
		all[f.Pool] = w.open(ctx, r, f, past, again)
		w.commit(ctx, all, all[f.Pool])
		return
	}
	if r.Open() { // it fails on something else now, and says so on its own
		r.drop(f.Slot, f.PR)
		w.save(ctx, all)
	}
}

func prLabel(repo store.Repo, number int) string { return repo.FullName() + "#" + strconv.Itoa(number) }

// record writes f's event.
func (w *setupWatch) record(ctx context.Context, f setupFailure) {
	raw, _ := json.Marshal(f)
	data := map[string]any{}
	_ = json.Unmarshal(raw, &data)
	msg := f.Slot + " failed at " + f.Step
	if f.PR != "" {
		msg += " (" + f.PR + ")"
	}
	w.e.event(ctx, "info", "slot:"+f.Slot, eventSetupStepFailed, msg+": "+f.Cause, data)
}

// failures are the pool's recorded failures since since, oldest first.
func (w *setupWatch) failures(ctx context.Context, pool string, since time.Time) []setupFailure {
	evs, err := w.e.st.EventsOfKindsSince(ctx, since, eventSetupStepFailed)
	if err != nil {
		w.e.warnUnlessStopped(ctx, err, "read the failed setup steps")
		return nil
	}
	var out []setupFailure
	for _, ev := range evs {
		var p setupFailure
		if json.Unmarshal(ev.Data, &p) == nil && p.Pool == pool {
			p.at = ev.At
			out = append(out, p)
		}
	}
	return out
}

// past are the failures of f's pool that prove, with f, that its cause is
// shared: of its signature, within sharedSetupWindow, since that one's last
// end.
func (w *setupWatch) past(ctx context.Context, f setupFailure, r *SharedSetup) []setupFailure {
	var ended time.Time
	if r != nil {
		ended = r.Quiet[f.Signature]
	}
	return slices.DeleteFunc(w.failures(ctx, f.Pool, f.at.Add(-sharedSetupWindow)), func(p setupFailure) bool {
		return p.Signature != f.Signature || !p.at.After(ended)
	})
}

// open puts f, which the failures of past prove shared, into the pool's shared
// failure: into the open one as one more cause, else into a new one after old.
// again: it ended within the day. A slot of past whose latest failure is
// another one is evidence only.
func (w *setupWatch) open(ctx context.Context, old *SharedSetup, f setupFailure, past []setupFailure, again bool) *SharedSetup {
	r := old
	if !old.Open() {
		r = &SharedSetup{Pool: f.Pool, Since: f.at, LastTry: f.at, Run: w.e.runFingerprint()}
		if old != nil {
			r.Quiet = old.Quiet
		}
	}
	r.Faults = append(r.Faults, SetupFault{Signature: f.Signature, Cause: f.Cause, Again: again})
	for _, p := range append(past, f) {
		r.take(p)
	}
	bySlot, byPR := map[string]setupFailure{}, map[string]setupFailure{} // the latest ones; f's own record is among them
	for _, p := range w.failures(ctx, f.Pool, f.at.Add(-sharedSetupWindow)) {
		bySlot[p.Slot], byPR[p.PR] = p, p
	}
	for name, p := range bySlot {
		if _, ok := r.Slots[name]; !ok {
			continue
		}
		if r.holds(p.Signature) {
			r.take(p)
		} else {
			r.drop(name, "")
		}
	}
	maps.DeleteFunc(r.PRs, func(pr string, _ SetupPR) bool {
		p, ok := byPR[pr]
		return ok && !r.holds(p.Signature)
	})
	return r
}

// tell writes the events of what is new in r and shows its toast, once each:
// an event that a stop left untold is looked up first, and the toast has its
// own key. It reports whether r changed.
func (w *setupWatch) tell(ctx context.Context, r *SharedSetup) (changed bool) {
	e, subject := w.e, "pool:"+r.Pool
	for i := range r.Faults {
		f := &r.Faults[i]
		if f.Told {
			continue
		}
		data := r.data()
		data["cause"], data["again"] = f.Cause, f.Again
		kind, msg := eventSharedSetup, fmt.Sprintf("the same setup failure in %s of %s: %s", r.Size(), r.Pool, f.Cause)
		if f.Again {
			msg = "again: " + msg
		}
		if i > 0 {
			kind, msg = eventSharedSetupJoin, fmt.Sprintf("another cause joins the setup failure of %s, now %s: %s", r.Pool, r.Size(), f.Cause)
		}
		if !w.written(ctx, kind, subject, f.Cause, r.Since) {
			e.event(ctx, "warn", subject, kind, msg, data)
		}
		if i == 0 && !f.Again && r.Open() {
			title := "magnum: one setup failure in " + textx.Count(len(r.Slots), "slot", "slots") + " of " + repoShort(r.Pool)
			e.mustAct(ctx, phoneSetup(r), "shared_setup:"+r.Pool+":"+f.Signature, title,
				textx.Clip(f.Cause, sharedToastRunes)+". Fix it once for the pool (its tools, its config, its base branch), not slot by slot: "+
					"magnum tries one slot at a time, and the others and their PRs go on once one passes.", sharedSetupQuiet)
		}
		f.Told, changed = true, true
	}
	if r.Since.IsZero() || r.Ended.IsZero() || r.EndTold {
		return changed
	}
	if !w.written(ctx, eventSharedSetupEnded, subject, "", r.Ended) {
		msg, data := r.ended()
		e.event(ctx, "info", subject, eventSharedSetupEnded, msg, data)
	}
	r.EndTold = true
	return true
}

// written reports an event of kind under subject since since, with cause in
// its data ("": any).
func (w *setupWatch) written(ctx context.Context, kind, subject, cause string, since time.Time) bool {
	evs, err := w.e.st.EventsOfKindsSince(ctx, since, kind)
	return err == nil && slices.ContainsFunc(evs, func(ev store.Event) bool {
		var d struct{ Cause string }
		_ = json.Unmarshal(ev.Data, &d)
		return deref(ev.Subject) == subject && (cause == "" || d.Cause == cause)
	})
}

func (r *SharedSetup) data() map[string]any {
	var signatures []string
	for _, f := range r.Faults {
		signatures = append(signatures, f.Signature)
	}
	return map[string]any{"pool": r.Pool, "cause": r.Causes(), "signatures": signatures, "slots": r.SlotNames(), "prs": slices.Sorted(maps.Keys(r.PRs))}
}

// noteRun compares the daemon's build and config with those r was last looked
// at under: another one may be the fix, so a try is due at once, and a slot
// that passes from here on is not the code's own work.
func (e *Engine) noteRun(r *SharedSetup) {
	cur := e.runFingerprint()
	if r.Run == cur {
		return
	}
	if parts := slices.DeleteFunc(r.Run.changes(cur), func(p string) bool { return p == "prompts" }); len(parts) > 0 {
		r.Changed = slices.Compact(slices.Sorted(slices.Values(append(r.Changed, parts...))))
		r.Tries, r.LastTry = 0, time.Time{}
	}
	r.Run = cur
}

// end ends r, which slot name passed ("" for none): its broken slots are due
// for their repair at once, one after the other (autoRepairSlots), and its
// stalled releases resume the same way (heal). The caller commits it.
func (w *setupWatch) end(ctx context.Context, r *SharedSetup, how, name string) {
	e, now := w.e, w.e.now()
	e.noteRun(r)
	w.giveBack(ctx, r)
	r.Settling = true
	for _, n := range r.SlotNames() {
		sl, err := e.st.SlotByName(ctx, n)
		if err != nil || n == name || !r.Has(n) || how == setupEndNothing { // nothing passed: their own waits go on
			continue
		}
		switch {
		case sl.State == store.SlotBroken:
			e.delKV(ctx, KVSlotAutoRepair(sl.ID))
		case stalled(sl) && !kept(sl): // its release would park the sessions of the person's PR
			r.Heal = append(r.Heal, n)
			e.delKV(ctx, kvSlotReleaseResumes(sl.ID))
		}
	}
	r.Ended, r.How, r.By, r.NextTry, r.Operator = now, how, name, time.Time{}, nil
	if r.Quiet == nil {
		r.Quiet = map[string]time.Time{}
	}
	for _, f := range r.Faults {
		r.Quiet[f.Signature] = now
	}
}

// ended is the end's event.
func (r *SharedSetup) ended() (msg string, data map[string]any) {
	lasted := humanDuration(r.Ended.Sub(r.Since).Round(time.Minute))
	msg = fmt.Sprintf("the setup failure of %s ended after %s: ", r.Pool, lasted)
	switch r.How {
	case setupEndNothing:
		msg += "nothing of it is left to try"
	case setupEndTry:
		msg += r.By + " passed in magnum's own try"
	case setupEndAgent:
		msg += r.By + " passed in a step by operator agent"
	case setupEndCommand:
		msg += r.By + " passed in a repair or release you asked for"
	default:
		msg += r.By + " passed in a " + r.How
	}
	if r.How != setupEndNothing {
		msg += "; its broken slots are repaired and its releases resumed, one after the other"
	}
	data = r.data()
	data["how"], data["lasted"], data["changed"] = r.How, lasted, r.Changed
	switch { // what an incident counts it as
	case r.How == setupEndNothing:
		data["ended_by"] = incidents.SharedByNothing
	case r.How == setupEndCommand || r.Commanded:
		data["ended_by"] = incidents.SharedByCommand
	case len(r.Changed) > 0:
		data["ended_by"] = incidents.SharedByBuild
	case r.How == setupEndAgent:
		data["ended_by"] = incidents.SharedByOperator
	default:
		data["ended_by"] = incidents.SharedByCode
	}
	return msg, data
}

// giveBack gives each PR whose latest setup failure is r's, and whose last
// error is, the attempts of its head back: the rounds that paid them failed
// on the machine, before the failure was known as shared or beside it. One
// parked on it goes back in line, or to reviewed when its head is. Each look
// does it again, so a late settle, a push and a restart need nothing of their
// own; a PR a round has is the round's. busy says that a round has one: it
// may still end on the failure.
func (w *setupWatch) giveBack(ctx context.Context, r *SharedSetup) (busy bool) {
	for _, label := range slices.Sorted(maps.Keys(r.PRs)) {
		pr, repo, err := w.prOf(ctx, label)
		switch {
		case err != nil:
		case w.e.roundActive(pr.ID):
			busy = true
		case w.heldError(r, deref(pr.LastError)):
			w.refund(ctx, r, pr, repo)
		}
	}
	return busy
}

// heldError reports whether a PR's stored error text shows a cause of r, in
// whichever slot of the pool it came from.
func (w *setupWatch) heldError(r *SharedSetup, text string) bool {
	pool := w.e.cfg.PoolFor(r.Pool)
	if text == "" || pool == nil {
		return false
	}
	var names []string
	for _, name := range r.SlotNames() {
		sl := store.Slot{Name: name}
		if n, ok := slotNumber(*pool, name); ok {
			names = append(names, pool.Path(n))
		}
		names = append(names, name, slots.SlotDBSlug(sl))
	}
	slices.SortFunc(names, func(a, b string) int { return len(b) - len(a) })
	text = setupSignature(execx.Redact(attention.PlainOutput(text)), names...)
	return slices.ContainsFunc(r.Faults, func(f SetupFault) bool { return strings.Contains(text, f.Signature) })
}

func (w *setupWatch) prOf(ctx context.Context, label string) (store.PR, store.Repo, error) {
	name, num, _ := strings.Cut(label, "#")
	n, err := strconv.Atoi(num)
	if err != nil {
		return store.PR{}, store.Repo{}, err
	}
	repo, err := w.e.st.RepoByFullName(ctx, name)
	if err != nil {
		return store.PR{}, repo, err
	}
	pr, err := w.e.st.PRByRepoNumber(ctx, repo.ID, n)
	return pr, repo, err
}

func (w *setupWatch) refund(ctx context.Context, r *SharedSetup, pr store.PR, repo store.Repo) {
	e, to := w.e, pr.State
	why, _ := e.getKV(ctx, KVPRAttention(pr.ID))
	parked := pr.State == store.PRNeedsAttention && why == attention.KindFailed
	switch {
	case parked && deref(pr.ReviewedSHA) == pr.HeadSHA:
		to = store.PRReviewed // its review stands: no new one because of this
	case parked:
		to = claimableState(pr)
	case pr.Attempts == 0, !slices.Contains(store.ClaimableStates, pr.State) && pr.State != store.PRPaused:
		return
	}
	err := e.st.TransitionPR(ctx, pr.ID, []string{pr.State}, to, func(u *store.PRUpdate) {
		u.Where("head_sha", pr.HeadSHA)
		u.Where("attempts", pr.Attempts)
		u.Where("pinned", pr.Pinned)
		u.Set("attempts", 0)
		switch {
		case !parked:
		case to == store.PRReviewed:
			u.Set("next_attempt_at", nil)
			u.Set("last_error", nil)
		default:
			u.Set("next_attempt_at", e.now())
			u.Set("last_error", "back in line with its attempts: the setup it failed on fails the same way in "+textx.Count(len(r.Slots), "slot", "slots"))
		}
	})
	if err != nil {
		e.log.Info("give back the attempts of a shared setup failure: the PR moved on", "pr", pr.ID, "err", err)
		return
	}
	msg := fmt.Sprintf("%s back: its setup failed the same way as in %s of %s",
		textx.Count(pr.Attempts, "attempt", "attempts"), textx.Count(len(r.Slots), "slot", "slots"), r.Pool)
	if parked {
		e.delKV(ctx, KVPRAttention(pr.ID), kvPRAttentionRun(pr.ID))
		msg += "; " + to + " again, no longer waiting for you"
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), eventAttemptsRefunded, msg, map[string]any{"attempts": pr.Attempts, "to": to})
}

// sharedSetupWait is the settle of a round that failed on its pool's open
// shared failure.
type sharedSetupWait struct {
	slots, fails int
	wait         time.Duration
}

// sharedSetupRound reports whether job's round, whose checkout failed, failed
// on its pool's open shared failure, and counts it: it charges no attempt and
// waits longer each time (backoff).
func (e *Engine) sharedSetupRound(ctx context.Context, job *roundJob, failed func(SetupSlot) bool) (sharedSetupWait, bool) {
	w := e.setups
	if e.d.DryRun || job.pool == nil || job.slot.Kind != store.SlotKindPool {
		return sharedSetupWait{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	all, err := w.load(ctx)
	if err != nil {
		return sharedSetupWait{}, false
	}
	r, label := all[job.pool.Repo], prLabel(job.repo, job.pr.Number)
	if m, ok := r.member(job.slot.Name); !ok || m.PR != label || !failed(m) {
		return sharedSetupWait{}, false
	}
	p := r.PRs[label]
	p.Fails++
	r.PRs[label] = p
	w.save(ctx, all)
	out := sharedSetupWait{slots: len(r.Slots), fails: p.Fails, wait: backoff(p.Fails)}
	e.event(ctx, "info", prSubject(job.repo, job.pr.Number), eventRoundSetupShared,
		fmt.Sprintf("the round's setup fails the same way in %s of %s: no attempt charged; retry %d in %s (doubling up to %s)",
			textx.Count(out.slots, "slot", "slots"), r.Pool, out.fails, humanDuration(out.wait), humanDuration(retryMax)),
		map[string]any{"slots": out.slots, "retry": out.fails})
	return out, true
}

// say puts the shared part before text, since a screen's one line clips the
// end.
func (s sharedSetupWait) say(text string) string {
	return fmt.Sprintf("the setup fails the same way in %s (no attempt charged; retry %d in %s): %s",
		textx.Count(s.slots, "slot", "slots"), s.fails, humanDuration(s.wait), text)
}

// sharedSetupChecked is se, the failed setup of job's round, as its pool's
// open shared failure settles it. It is asked at the settle: another slot may
// have failed the same way since the checkout did.
func (e *Engine) sharedSetupChecked(ctx context.Context, job *roundJob, se *setupError) *setupError {
	if !se.checkout || notSetups(se.err) {
		return se
	}
	s, ok := e.sharedSetupRound(ctx, job, func(m SetupSlot) bool { return !m.At.Before(job.dispatchedAt) })
	if !ok {
		return se
	}
	return &setupError{err: errors.New(s.say(se.err.Error())), noCharge: true, retryAt: e.now().Add(s.wait)}
}

// sharedSetupFailed settles a round whose restart failed its checkout on the
// pool's open shared failure, as sharedLaunchFailed does for a launch; false
// when it failed on anything else.
func (e *Engine) sharedSetupFailed(ctx context.Context, job *roundJob, pr store.PR, from []string, round int, outcome, msg string) bool {
	if !strings.Contains(msg, "checkout in "+job.slot.Name+":") {
		return false
	}
	s, ok := e.sharedSetupRound(ctx, job, func(m SetupSlot) bool {
		return m.Step != stepResetDB && m.Step != stepSchema && !m.At.Before(job.startedAt)
	})
	if !ok {
		return false
	}
	e.refund(ctx, job, round, RefundInfra, outcome)
	e.retryOrAttention(ctx, job, pr, from, claimableState(pr), outcome+": "+s.say(msg), false, e.now().Add(s.wait))
	return true
}

// trySharedSetups looks, at a tick, at the pools' shared setup failures: an
// open one gives its PRs their attempts back and tries one of its slots when
// a try is due, or ends when none of it is left to try; an ended one resumes
// the releases it stalled, one after the other.
func (e *Engine) trySharedSetups(ctx context.Context) {
	if e.d.Slots == nil || e.d.DryRun {
		return
	}
	w := e.setups
	w.mu.Lock()
	defer w.mu.Unlock()
	raw, ok := e.getKV(ctx, KVSharedSetup)
	if !ok || raw == "{}" {
		return
	}
	all, err := w.load(ctx)
	if err != nil {
		return
	}
	for _, repo := range slices.Sorted(maps.Keys(all)) {
		r, pool := all[repo], e.cfg.PoolFor(repo)
		if r == nil || pool == nil {
			delete(all, repo) // the config dropped the pool
			continue
		}
		if !r.Open() && r.Settling {
			r.Settling = w.giveBack(ctx, r)
		}
		maps.DeleteFunc(r.Quiet, func(_ string, ended time.Time) bool { return e.now().Sub(ended) > sharedSetupQuiet })
		switch {
		case r.Open():
			w.giveBack(ctx, r)
			w.tryOne(ctx, r, *pool)
		case len(r.Heal) > 0:
			w.heal(ctx, r, *pool)
		case len(r.Quiet) == 0:
			delete(all, repo)
		}
	}
	if b, err := json.Marshal(all); err != nil || (string(b) != raw && !w.save(ctx, all)) {
		return // nothing is said that is not on record
	}
	for _, r := range all { // an end of this look, or what a stop left untold
		if w.tell(ctx, r) {
			w.save(ctx, all)
		}
	}
}

// slotWorkWaits reports that no work on pool's slots may start now, as the
// automatic repair waits (autoRepairSlots).
func (e *Engine) slotWorkWaits(ctx context.Context, pool config.Pool) bool {
	_, held := e.memoryWait()
	return held || !e.heavyIdle() || e.holdReason(ctx) != "" || e.poolWaits(ctx, pool) != ""
}

// tryOne queues a try of one slot of the open failure r when it is due. The
// caller holds mu and saves r.
func (w *setupWatch) tryOne(ctx context.Context, r *SharedSetup, pool config.Pool) {
	e, now := w.e, w.e.now()
	e.noteRun(r)
	pick, tryable, err := w.tryable(ctx, r)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "the slots of a shared setup failure")
		return
	}
	if !tryable && !r.fresh(now) {
		w.end(ctx, r, setupEndNothing, "")
		return
	}
	r.NextTry = time.Time{}
	if !tryable {
		return
	}
	r.NextTry = r.due(now, e.cfg.Daemon.SlotAutoRepairEvery.Duration)
	if now.Before(r.NextTry) || pick.ID == 0 || e.slotWorkWaits(ctx, pool) {
		return
	}
	since := r.Since
	e.enqueueHeavy(sharedSetupKey, func(ctx context.Context) error { return w.trySlot(ctx, pool, pick.ID, since) })
}

// due is when its next try may start: half an hour after the last one began,
// doubling with each failed one up to every, and at once after a new build or
// config.
func (r *SharedSetup) due(now time.Time, every time.Duration) time.Time {
	if r.LastTry.IsZero() {
		return now
	}
	wait := sharedSetupFirstTry
	for range r.Tries {
		if wait >= every {
			break
		}
		wait *= 2
	}
	return r.LastTry.Add(min(wait, every))
}

// triable reports a slot that a try can take: broken, half provisioned or
// half released, and not one you pinned or hold.
func triable(sl store.Slot) bool {
	return !sl.Pinned && sl.HoldReason == nil && (sl.State == store.SlotBroken || sl.State == store.SlotProvisioning || stalled(sl))
}

// tryable is the slot of r to try next, the one tried longest ago; ok says
// that one can be tried at all (pick is zero while its release runs).
func (w *setupWatch) tryable(ctx context.Context, r *SharedSetup) (pick store.Slot, ok bool, err error) {
	e := w.e
	if e.cfg.Daemon.SlotAutoRepairEvery.Duration <= 0 {
		return store.Slot{}, false, nil
	}
	sls, err := e.st.ListSlots(ctx, store.SlotFilter{RepoFullName: r.Pool, Kind: store.SlotKindPool})
	if err != nil {
		return store.Slot{}, false, err
	}
	for _, sl := range sls {
		m, member := r.member(sl.Name)
		if !member || !triable(sl) {
			continue
		}
		ok = true
		if stalled(sl) && (e.releasingNow(sl.ID) || e.releaseStepRunning(ctx, sl)) {
			continue
		}
		if best := r.Slots[pick.Name]; pick.ID == 0 || m.Tried.Before(best.Tried) || (m.Tried.Equal(best.Tried) && sl.UpdatedAt.Before(pick.UpdatedAt)) {
			pick = sl
		}
	}
	return pick, ok, nil
}

// trySlot is one try, on the heavy worker, of the failure that opened at
// since: the automatic repair of a broken slot, with the schema load when
// that is what failed there (ProveSchema), or the resumed release, both on the
// base as it is now (slots.Repair, slots.Release). The watch
// notes its end (step). A failed one counts, and the next waits longer. A
// slot whose failure the watch recorded as another one, or whose release
// failed before the slot's own steps began (a park, say), leaves the failure
// to its own repairs, resumptions and alerts.
func (w *setupWatch) trySlot(ctx context.Context, pool config.Pool, id int64, since time.Time) error {
	_, err := w.try(ctx, pool, id, since, operatorStep{})
	return err
}

// try is trySlot, and also what a step st of the operator agent's runs (its
// zero value for a try of the code's own): such a step is not
// spaced as the tries are, counts as none of them, and reads "by operator
// agent". why says what kept it from starting.
func (w *setupWatch) try(ctx context.Context, pool config.Pool, id int64, since time.Time, st operatorStep) (why string, err error) {
	e, verb := w.e, st.verb
	sl, err := e.st.SlotByID(ctx, id)
	if err != nil {
		return "", err
	}
	m, why := w.beginTry(ctx, sl, since, st)
	if why != "" {
		return why, nil
	}
	defer w.endTry()
	by, data := "", map[string]any{"slot": sl.Name, "state": sl.State}
	if verb != "" {
		by, data["by"] = byOperatorAgent, incidents.ByOperatorAgent
	}
	e.event(ctx, "info", "pool:"+pool.Repo, eventSharedSetupTry, "trying "+sl.Name+" ("+sl.State+") for the setup failure of "+pool.Repo+by, data)
	release := stalled(sl)
	if release {
		evict := e.evictJob(pool, id)
		if verb != "" {
			evict = e.evictIf(pool, id, func(now store.Slot) bool { why = st.kept(sl, now); return why == "" })
		}
		if err = evict(ctx); why != "" {
			return why, nil
		}
	} else {
		err = e.runAutoRepair(ctx, sl, true, by, func() error {
			if m.Step == stepResetDB {
				if err := e.d.Slots.ProveSchema(ctx, sl); err != nil {
					return err
				}
			}
			_, err := e.repairSlot(ctx, sl.Name, true)
			return err
		})
	}
	if err == nil || ctx.Err() != nil {
		return "", err
	}
	w.mu.Lock()
	held := !w.recorded && !release && infraCause(err) != "" // the network says nothing of the slot
	if all, lerr := w.load(ctx); lerr == nil && all[pool.Repo].Open() {
		r := all[pool.Repo]
		held = held || (w.recorded && r.Has(sl.Name))
		if verb == "" {
			r.Tries++
		}
		if !held {
			r.drop(sl.Name, "")
		}
		w.save(ctx, all)
	}
	w.mu.Unlock()
	if release && !held {
		e.noteResumedRelease(ctx, id, err)
	}
	return "", err
}

// beginTry notes that a try of sl begins. It looks again, since the try was
// queued at a tick: why says that the failure ended, let the slot go or was
// tried meanwhile, that the slot is no longer one to try, or that verb, the
// operator agent's step, does not fit its state.
func (w *setupWatch) beginTry(ctx context.Context, sl store.Slot, since time.Time, st operatorStep) (m SetupSlot, why string) {
	verb := st.verb
	w.mu.Lock()
	defer w.mu.Unlock()
	all, err := w.load(ctx)
	if err != nil {
		return SetupSlot{}, "the failure's record cannot be read"
	}
	r, now := all[sl.RepoFullName], w.e.now()
	m, member := r.member(sl.Name)
	switch {
	case !member || !r.Since.Equal(since):
		return m, "it is no slot of this failure now"
	case sl.Pinned || sl.HoldReason != nil:
		return m, "a person pinned or holds it"
	case !triable(sl) || !stepFits(verb, sl):
		return m, "it is " + sl.State
	case verb == "" && now.Before(r.due(now, w.e.cfg.Daemon.SlotAutoRepairEvery.Duration)):
		return m, "its next try is not due"
	case st.gone(): // it may have waited for the lock
		return m, runIsOver
	}
	w.trying, w.agent, w.recorded, r.LastTry, m.Tried = sl.Name, verb != "", false, now, now
	r.Slots[sl.Name] = m
	w.save(ctx, all)
	return m, ""
}

func (w *setupWatch) endTry() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.trying, w.agent = "", false
}

// heal queues the next stalled release of the ended failure r. One that
// fails again is left to resumeStalledReleases.
func (w *setupWatch) heal(ctx context.Context, r *SharedSetup, pool config.Pool) {
	e := w.e
	if e.slotWorkWaits(ctx, pool) {
		return
	}
	name := r.Heal[0]
	r.Heal = r.Heal[1:]
	if sl, err := e.st.SlotByName(ctx, name); err == nil && stalled(sl) && !kept(sl) {
		e.resumeRelease(ctx, pool, sl, "the pool, whose setup works again")
	}
}

// keepStalled drops, from an automatic cleanup's plan, the releases that
// stalled on an open shared failure: its tries take them, one at a time.
func (w *setupWatch) keepStalled(ctx context.Context, plan *cleanup.Plan) {
	plan.Actions = slices.DeleteFunc(plan.Actions, func(a cleanup.Action) bool {
		if a.Kind != cleanup.KindRelease || a.SlotID == 0 {
			return false
		}
		sl, err := w.e.st.SlotByID(ctx, a.SlotID)
		return err == nil && stalled(sl) && w.has(ctx, sl)
	})
}
