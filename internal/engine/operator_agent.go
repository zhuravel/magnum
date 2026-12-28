package engine

// The operator agent (DECISIONS "A small operator agent looks at a shared
// setup cause"): once the daemon's own try of a setup failure that several
// slots share has failed, one agent that can only read looks at the
// evidence and answers with the cause, a change to propose to a person and
// a few local repairs. The daemon checks each and runs it
// (operator_steps.go); the agent has no shell and no tool that writes, and a
// guard confines its reads (operator_pane.go). [operator] enabled is off by
// default, and `magnum operator off` ends it at once.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The limits of the operator agent, which no config raises.
const (
	OperatorMaxTurns = 3              // answers in a run
	OperatorMaxSteps = 6              // steps in a run, the refused ones too
	OperatorPerCause = 24 * time.Hour // one run for one cause in this long
	operatorDay      = 24 * time.Hour // [operator] per_day counts the starts in this long
	operatorEvidence = 5              // evidence lines of an answer
)

const (
	operatorWatchEvery = 2 * time.Second // how often a run looks at its off switch and its time
	operatorCloseIn    = 2 * time.Minute
	operatorRunsKept   = 10
	operatorAnswerMax  = 64 << 10
	operatorCauseRunes = 300
	operatorPlanRunes  = 500
	operatorStepRunes  = 120
	operatorRunFormat  = "20060102T150405.000"
	// operatorCLIMin is the first Claude Code whose hooks can block a call
	// when they fail (onFailure "block"): an older one would run a read the
	// guard could not check.
	operatorCLIMin = "2.1.295"
	// operatorJobName names a run among the learn jobs (learnRunning).
	operatorJobName = "the operator agent"
)

const (
	// KVOperatorOff is set while `magnum operator off` holds: when it was.
	KVOperatorOff = "operator.off"
	// KVOperatorLastOff is when `magnum operator off` last ran; `on` leaves
	// it, so a run that began before it ends all the same.
	KVOperatorLastOff = "operator.last_off"
	// KVOperatorRuns holds the last runs (JSON: []OperatorRun, oldest
	// first): the caps count their starts.
	KVOperatorRuns = "operator.runs"
)

// The events of a run, subject "pool:<repo>".
const (
	eventOperatorStarted = "operator.started"
	eventOperatorStep    = "operator.step"
	eventOperatorEnded   = "operator.ended"
)

// Why a run ended before its answer.
var (
	errOperatorOff  = errors.New("it was switched off (magnum operator off)")
	errOperatorTime = errors.New("its time ran out")
	errOperatorStop = errors.New("the daemon stops")
	errOperatorEnv  = errors.New("magnum cannot read every value of the pool's environment, so a secret could reach the agent")
	errOperatorOver = errors.New("the failure is over")
	errOperatorTry  = errors.New("the daemon tries the failure again itself first")
)

// OperatorNote is what the agent found of an open failure: for the needs
// list and `magnum status`.
type OperatorNote struct {
	Cause    string    `json:"cause"`
	Proposal string    `json:"proposal,omitempty"`
	At       time.Time `json:"at"`
}

// Lines are the note's lines beside the failure's own: the cause and, when
// it has one, the proposal; none for no note.
func (n *OperatorNote) Lines() []string {
	if n == nil || n.Cause == "" {
		return nil
	}
	out := []string{"the operator agent's cause: " + n.Cause}
	if n.Proposal != "" {
		out = append(out, "it proposes: "+n.Proposal)
	}
	return out
}

// OperatorRun is one run of the agent (KVOperatorRuns).
type OperatorRun struct {
	ID    string    `json:"id"`
	Pool  string    `json:"pool"`
	Fault string    `json:"fault"` // SharedSetup.ID, what the cap for one cause counts
	At    time.Time `json:"at"`
	Ended time.Time `json:"ended,omitzero"` // zero while it runs, or when a stop cut it
	// Outcome says how it ended, then what it answered and what became of
	// each step it asked for.
	Outcome  string               `json:"outcome,omitempty"`
	Cause    string               `json:"cause,omitempty"`
	Evidence []string             `json:"evidence,omitempty"`
	Proposal string               `json:"proposal,omitempty"`
	Steps    []OperatorStepResult `json:"steps,omitempty"`
}

// OperatorStepResult is a step the agent asked for and what became of it.
type OperatorStepResult struct {
	Step   string `json:"step"`
	Result string `json:"result"`
}

// ParseOperatorRuns reads KVOperatorRuns's value, oldest first.
func ParseOperatorRuns(v string) ([]OperatorRun, error) {
	if v == "" {
		return nil, nil
	}
	var out []OperatorRun
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, fmt.Errorf("the operator agent's runs %s: %w", KVOperatorRuns, err)
	}
	return out, nil
}

// OperatorStarts are the runs that began within a day before now.
func OperatorStarts(runs []OperatorRun, now time.Time) int {
	n := 0
	for _, r := range runs {
		if now.Sub(r.At) < operatorDay {
			n++
		}
	}
	return n
}

// operatorCapped says which cap keeps a run on fault of pool from starting
// ("" = none).
func operatorCapped(runs []OperatorRun, pool, fault string, perDay int, now time.Time) string {
	if OperatorStarts(runs, now) >= min(perDay, config.OperatorMaxPerDay) {
		return "its runs of the day are used"
	}
	if slices.ContainsFunc(runs, func(r OperatorRun) bool {
		return r.Pool == pool && r.Fault == fault && now.Sub(r.At) < OperatorPerCause
	}) {
		return "it looked at this cause within a day"
	}
	return ""
}

// operatorJob is what the agent of a run is started with.
type operatorJob struct {
	ID       string
	Dir      string // the run's folder
	Desk     string // the empty folder it works in
	Evidence string // the folder it reads, in Dir, and all it reads
}

// operatorAnswerer is the agent: Ask sends one text and returns the whole
// message it answered with (empty when it gave none).
type operatorAnswerer interface {
	Ask(ctx context.Context, text string, within time.Duration) ([]byte, *pipeline.Pause, error)
	Close(ctx context.Context) error
}

// operatorAnswer is the agent's answer.
type operatorAnswer struct {
	Cause    string   `json:"cause"`
	Evidence []string `json:"evidence"`
	Steps    []string `json:"steps"`
	Proposal string   `json:"proposal"`
	Done     bool     `json:"done"`
}

// parseOperatorAnswer reads the one JSON object of an answer: its five
// fields, each once and named exactly, and nothing beside it, or it is
// refused whole. The errors are fixed words: they go into the next prompt.
func parseOperatorAnswer(b []byte) (operatorAnswer, error) {
	var a operatorAnswer
	if len(bytes.TrimSpace(b)) == 0 {
		return a, errors.New("there is no answer")
	}
	if len(b) > operatorAnswerMax {
		return a, errors.New("it is too long")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := a.read(dec); err != nil {
		return operatorAnswer{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return operatorAnswer{}, errors.New("there is text after the JSON object")
	}
	switch {
	case strings.TrimSpace(a.Cause) == "":
		return operatorAnswer{}, errors.New("cause is empty")
	case slices.Contains(a.Steps, "") || slices.Contains(a.Evidence, ""): // a null reads as one
		return operatorAnswer{}, errors.New("a step or an evidence line is empty")
	case len(a.Evidence) > operatorEvidence:
		return operatorAnswer{}, fmt.Errorf("evidence has more than %d lines", operatorEvidence)
	}
	return a, nil
}

// read reads the object from dec by its keys: encoding/json alone would
// take a field in any case, twice, or not at all.
func (a *operatorAnswer) read(dec *json.Decoder) error {
	form := errors.New("it is not the JSON object asked for")
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return form
	}
	left := map[string]any{"cause": &a.Cause, "evidence": &a.Evidence, "steps": &a.Steps, "proposal": &a.Proposal, "done": &a.Done}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return form
		}
		key, _ := t.(string)
		field, ok := left[key]
		if !ok {
			return errors.New("it has a field that is not asked for, or one field twice")
		}
		delete(left, key)
		var v json.RawMessage
		if dec.Decode(&v) != nil || string(v) == "null" || json.Unmarshal(v, field) != nil {
			return errors.New("a field does not have the type asked for")
		}
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return form
	}
	if len(left) > 0 {
		return errors.New("it does not have all five fields")
	}
	return nil
}

// OperatorCLIHold says why the operator agent does not start on the Claude
// Code whose version raw records (KVKindVersion's value, "" for none):
// older than operatorCLIMin, or not known. "" = it may.
func OperatorCLIHold(raw string) string {
	var v KindVersion
	_ = json.Unmarshal([]byte(raw), &v)
	version, _, _ := strings.Cut(v.Version, " ") // "2.1.346 (Claude Code)"
	switch c, ok := textx.CompareVersions(version, operatorCLIMin); {
	case !ok:
		return "the version of Claude Code is not known"
	case c < 0:
		return "Claude Code " + version + " is older than " + operatorCLIMin + ", whose hooks can block a call"
	}
	return ""
}

// operatorOffSince reports an off that came once started had begun, whether
// or not an on lifted it since.
func (e *Engine) operatorOffSince(ctx context.Context, started time.Time) bool {
	raw, ok, err := e.st.GetKV(ctx, KVOperatorLastOff)
	if err != nil || !ok {
		return err != nil
	}
	at, err := store.ParseTime(raw)
	return err != nil || !at.Before(started.Truncate(time.Millisecond))
}

// operatorOff reports `magnum operator off`; a registry that cannot be read
// counts as off.
func (e *Engine) operatorOff(ctx context.Context) bool {
	_, off, err := e.st.GetKV(ctx, KVOperatorOff)
	return off || err != nil
}

// operatorWaits says why no run starts now ("" = one may), beside the job
// that runs (startOperator looks at that under its lock).
func (e *Engine) operatorWaits(ctx context.Context) string {
	switch {
	case !e.cfg.Operator.Enabled || e.d.operatorAgents == nil || e.d.DryRun || e.once || e.d.Slots == nil || !e.d.Layout.Valid():
		return "it is not on"
	case e.operatorOff(ctx):
		return "it is off"
	case !e.leftoversSwept: // pane_leftovers.go
		return "an earlier daemon's agent may still run"
	case e.holdReason(ctx) != "" || e.userPause(ctx) != "":
		return "the daemon holds its work"
	}
	if _, held := e.memoryWait(); held {
		return "the memory hold is on"
	}
	kind := e.cfg.OperatorRole().AgentKind()
	raw, _, err := e.st.GetKV(ctx, KVKindVersion(kind))
	if why := OperatorCLIHold(raw); err != nil || why != "" {
		return cmp.Or(why, "the version of Claude Code cannot be read")
	}
	if jobs, err := e.resolveJobs(ctx); err != nil || slices.ContainsFunc(jobs, resolveJob.live) {
		return "the staging resolver's agent runs"
	}
	return e.kindPauseReason(ctx, []string{kind})
}

// maybeOperator starts, at a tick, a run on an open shared setup failure
// whose try by code failed and that no cap holds, and ends one that may not
// go on.
func (e *Engine) maybeOperator(ctx context.Context) {
	e.endOperator(ctx)
	now := e.now() // before the look at the off flag: an off after it is no earlier than the run
	if e.operatorWaits(ctx) != "" {
		return
	}
	raw, _ := e.getKV(ctx, KVSharedSetup)
	for _, r := range ParseSharedSetups(raw) {
		pool := e.cfg.PoolFor(r.Pool)
		if pool == nil || !r.Open() || r.Tries == 0 {
			continue
		}
		if e.startOperator(ctx, r, *pool, now) {
			return
		}
	}
}

// startOperator starts a run on r, as of now, unless a cap holds it, another job runs,
// or its start cannot be recorded: the caps count the record.
func (e *Engine) startOperator(ctx context.Context, r *SharedSetup, pool config.Pool, now time.Time) bool {
	e.learnMu.Lock()
	defer e.learnMu.Unlock()
	if e.learnBusy() != "" { // one job at a time, a run of its own too
		return false
	}
	run := OperatorRun{ID: now.Local().Format(operatorRunFormat), Pool: r.Pool, Fault: r.ID(), At: now}
	runs, err := e.operatorRuns(ctx)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "the operator agent's runs")
		return false
	}
	if operatorCapped(runs, run.Pool, run.Fault, e.cfg.Operator.PerDay, now) != "" {
		return false
	}
	sls, err := e.st.ListSlots(ctx, store.SlotFilter{RepoFullName: pool.Repo, Kind: store.SlotKindPool})
	if err != nil || OperatorEnvHold(pool, sls) != "" { // before the record: it counts as no start
		return false
	}
	runs = append(runs, run)
	if err := e.saveOperatorRuns(ctx, runs[max(0, len(runs)-operatorRunsKept):]); err != nil {
		e.warnUnlessStopped(ctx, err, "record the operator agent's start")
		return false
	}
	rctx, cancel := context.WithCancelCause(ctx)
	deadline := now.Add(min(e.cfg.Operator.Timeout.Duration, config.OperatorMaxTimeout))
	e.operatorMu.Lock()
	e.operatorCancel, e.operatorStarted, e.operatorDeadline = cancel, now, deadline
	e.operatorMu.Unlock()
	end := e.beginWork(operatorJobName)
	e.operatorWG.Go(func() {
		defer func() {
			cancel(nil)
			e.operatorMu.Lock()
			e.operatorCancel = nil
			e.operatorMu.Unlock()
			end()
		}()
		go e.watchOperator(rctx)
		o := &operatorLook{e: e, run: run, pool: pool, since: r.Since, deadline: deadline}
		e.safely(rctx, operatorJobName, "pool:"+r.Pool, func() { o.look(rctx) }, func(ctx context.Context, _ string) { o.end(ctx, "it failed") })
	})
	return true
}

// operatorRuns are the runs on record.
func (e *Engine) operatorRuns(ctx context.Context) ([]OperatorRun, error) {
	raw, _, err := e.st.GetKV(ctx, KVOperatorRuns)
	if err != nil {
		return nil, err
	}
	return ParseOperatorRuns(raw)
}

func (e *Engine) saveOperatorRuns(ctx context.Context, runs []OperatorRun) error {
	return writeKVJSON(context.WithoutCancel(ctx), e, KVOperatorRuns, "the operator agent's runs", runs)
}

// watchOperator looks at a run's off switch and time until it ends (ctx).
func (e *Engine) watchOperator(ctx context.Context) {
	t := time.NewTicker(operatorWatchEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.endOperator(ctx)
		}
	}
}

// endOperator ends the running look when it was switched off, its time ran
// out or the daemon is to stop.
func (e *Engine) endOperator(ctx context.Context) {
	e.operatorMu.Lock()
	cancel, started, deadline := e.operatorCancel, e.operatorStarted, e.operatorDeadline
	e.operatorMu.Unlock()
	switch {
	case cancel == nil:
	case e.operatorOff(ctx) || e.operatorOffSince(ctx, started):
		cancel(errOperatorOff)
	case !e.now().Before(deadline):
		cancel(errOperatorTime)
	case e.stopping(ctx) != "":
		cancel(errOperatorStop)
	}
}

// stopOperator ends the running look (shutdown).
func (e *Engine) stopOperator() {
	e.operatorMu.Lock()
	defer e.operatorMu.Unlock()
	if e.operatorCancel != nil {
		e.operatorCancel(errOperatorStop)
	}
}

// operatorRunning reports the running look and when it began.
func (e *Engine) operatorRunning() (bool, time.Time) {
	e.operatorMu.Lock()
	defer e.operatorMu.Unlock()
	return e.operatorCancel != nil, e.operatorStarted
}

// operatorLook is one run.
type operatorLook struct {
	e        *Engine
	run      OperatorRun
	pool     config.Pool
	since    time.Time // when its failure opened
	deadline time.Time
	clean    atomic.Pointer[operatorCleaner] // of all it reads and says (refresh)
	queued   int                             // steps handed to the heavy worker
	ran      map[string]bool                 // the steps that ran, by their text
}

// refresh reads again what the cleaner takes out, before anything is written:
// a repair renders the mise files anew. It reports whether every value is
// known; when not, the cleaner leaves out every text and the run ends.
func (o *operatorLook) refresh(ctx context.Context) bool {
	c := operatorCleaner{blind: true}
	sls, err := o.e.st.ListSlots(context.WithoutCancel(ctx), store.SlotFilter{RepoFullName: o.pool.Repo, Kind: store.SlotKindPool})
	if err == nil {
		c = operatorCleanerOf(o.pool, sls)
	}
	o.clean.Store(&c)
	return !c.blind
}

func (o *operatorLook) cleaner() operatorCleaner { return deref(o.clean.Load()) }

// look is the whole run: the evidence, the agent's answers and the steps
// they ask for, and its end.
func (o *operatorLook) look(ctx context.Context) {
	e, octx := o.e, context.WithoutCancel(ctx)
	e.event(octx, "info", "pool:"+o.run.Pool, eventOperatorStarted, "the operator agent looks at the setup failure of "+o.run.Pool,
		map[string]any{"run": o.run.ID, "fault": o.run.Fault})
	job, prompt, err := o.prepare(ctx)
	switch {
	case errors.Is(err, errOperatorOver) || errors.Is(err, errOperatorTry) || errors.Is(err, errOperatorEnv):
		o.end(octx, err.Error())
		return
	case err != nil:
		o.end(octx, "its evidence was not written: "+o.cleaner().words(err.Error(), retroWhyRunes))
		return
	}
	ag, err := e.d.operatorAgents(job)
	if err != nil {
		o.end(octx, "its agent cannot start: "+o.cleaner().words(err.Error(), retroWhyRunes))
		return
	}
	outcome := func() string {
		defer func() { // before the end is said, and after a panic too
			cctx, cancel := context.WithTimeout(octx, operatorCloseIn)
			defer cancel()
			if err := ag.Close(cctx); err != nil {
				e.log.Warn("operator agent: closing it", "run", o.run.ID, "err", err)
			}
		}()
		return o.turns(ctx, ag, job.Evidence, prompt)
	}()
	o.end(octx, outcome)
}

// turns asks until the agent is done, its answers or its time are used, or
// the failure is over, and says which. The texts after the first hold no
// word of the agent's and none a command printed: Claude Code reads a file
// that a prompt names with @ before any hook sees it.
func (o *operatorLook) turns(ctx context.Context, ag operatorAnswerer, evidence, text string) string {
	e := o.e
	for n := range OperatorMaxTurns {
		if e.endOperator(ctx); ctx.Err() != nil {
			return context.Cause(ctx).Error()
		}
		raw, pause, err := ag.Ask(ctx, text, o.deadline.Sub(e.now()))
		if pause != nil {
			if pause.Kind == string(agents.HealthUsageLimit) || pause.Kind == string(agents.HealthLoginRequired) {
				e.pauseTool(context.WithoutCancel(ctx), *pause)
			}
			return "its agent stopped: " + pause.Kind
		}
		if e.endOperator(ctx); ctx.Err() != nil {
			return context.Cause(ctx).Error()
		}
		if !o.refresh(ctx) {
			return errOperatorEnv.Error()
		}
		if err != nil {
			return o.cleaner().words(err.Error(), retroWhyRunes)
		}
		a, err := parseOperatorAnswer(raw)
		if err != nil {
			e.log.Warn("operator agent: its answer was refused", "run", o.run.ID, "why", err)
			text = "Your answer was refused and nothing of it ran: " + err.Error() + ". " + operatorAgain
			continue
		}
		o.take(a)
		results := o.steps(ctx, a.Steps)
		switch {
		case ctx.Err() != nil:
			return context.Cause(ctx).Error()
		case o.cleaner().blind:
			return errOperatorEnv.Error()
		case !o.open(ctx):
			return errOperatorOver.Error()
		case a.Done || len(a.Steps) == 0:
			return "it answered"
		}
		file := filepath.Join(evidence, fmt.Sprintf("results-%d.json", n+1))
		if err := putEvidence(file, results); err != nil {
			return "the results of its steps were not written: " + o.cleaner().words(err.Error(), retroWhyRunes)
		}
		text = "The results of your steps are in `" + file + "`. The failure is still open. " + operatorAgain
	}
	if o.run.Cause == "" {
		return "it gave no valid answer"
	}
	return "its answers are used"
}

// operatorAgain asks for the next answer.
const operatorAgain = "Answer again with one JSON object as your whole message, in the form of the first prompt."

// take keeps what people read of the answer a.
func (o *operatorLook) take(a operatorAnswer) {
	o.run.Cause, o.run.Proposal, o.run.Evidence = o.cleaner().words(a.Cause, operatorCauseRunes), o.cleaner().words(a.Proposal, operatorPlanRunes), nil
	for _, l := range a.Evidence {
		o.run.Evidence = append(o.run.Evidence, o.cleaner().words(l, operatorCauseRunes))
	}
}

// steps runs the steps of one answer one after the other, as many as the
// run has left, and returns the result of each.
func (o *operatorLook) steps(ctx context.Context, steps []string) []OperatorStepResult {
	var out []OperatorStepResult
	for _, raw := range steps {
		if o.e.endOperator(ctx); ctx.Err() != nil || o.cleaner().blind {
			return out
		}
		if len(o.run.Steps) >= OperatorMaxSteps {
			res := stepRefused + fmt.Sprintf("the %d steps of a run are used", OperatorMaxSteps)
			return append(out, o.tell(ctx, raw, res))
		}
		res := o.step(ctx, raw)
		o.run.Steps = append(o.run.Steps, res)
		out = append(out, res)
	}
	return out
}

// open reports whether the run's failure still stands.
func (o *operatorLook) open(ctx context.Context) bool {
	r := o.e.setups.openIn(ctx, o.run.Pool)
	return r != nil && r.Since.Equal(o.since)
}

// end records the run's end: its record, one event with all of it, the note
// on a failure that still stands, and one notification of what it found. A
// run that found nothing says nothing: the failure's own alert stays.
func (o *operatorLook) end(ctx context.Context, outcome string) {
	e, run := o.e, &o.run
	run.Ended, run.Outcome = e.now(), outcome
	if runs, err := e.operatorRuns(ctx); err == nil {
		if i := slices.IndexFunc(runs, func(r OperatorRun) bool { return r.ID == run.ID }); i >= 0 {
			runs[i] = *run
			err = e.saveOperatorRuns(ctx, runs)
		}
		if err != nil {
			e.log.Warn("operator agent: record its end", "run", run.ID, "err", err)
		}
	}
	level, msg := "info", fmt.Sprintf("the operator agent's look at the setup failure of %s ended: %s", run.Pool, outcome)
	if run.Cause == "" {
		level = "warn"
	} else {
		msg += "; cause: " + run.Cause
		if run.Proposal != "" {
			msg += "; it proposes: " + run.Proposal
		}
	}
	e.event(ctx, level, "pool:"+run.Pool, eventOperatorEnded, msg, map[string]any{"run": run.ID, "fault": run.Fault, "outcome": outcome,
		"cause": run.Cause, "evidence": run.Evidence, "proposal": run.Proposal, "steps": run.Steps})
	if run.Cause == "" || outcome == errOperatorOff.Error() {
		return
	}
	note := OperatorNote{Cause: run.Cause, Proposal: run.Proposal, At: run.Ended}
	title := "Magnum: the operator agent found a cause in " + repoShort(run.Pool)
	body := "Cause: " + run.Cause
	if run.Proposal != "" {
		body += "\nIt proposes: " + run.Proposal
	}
	switch err := e.setups.note(ctx, run.Pool, o.since, note); {
	case errors.Is(err, errOperatorOver):
		title = "Magnum: the setup failure of " + repoShort(run.Pool) + " is over"
	case err != nil:
		body += "\nIt could not be saved with the failure: `magnum operator` shows it."
	}
	e.urgent("operator:"+run.ID, title, body, operatorDay)
}

// note puts n on the pool's failure that opened at since: errOperatorOver
// when that one is over, and the note with it, another error when it could
// not be saved.
func (w *setupWatch) note(ctx context.Context, repo string, since time.Time, n OperatorNote) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	all, err := w.load(ctx)
	if err != nil {
		return err
	}
	r := all[repo]
	if !r.Open() || !r.Since.Equal(since) {
		return errOperatorOver
	}
	if r.Operator = &n; !w.save(ctx, all) {
		return errors.New("the failure's record was not written")
	}
	return nil
}

// operatorData feeds the prompt (prompts/operator.md): the pool, a path and
// limits, never a PR's text or a command's output.
type operatorData struct {
	Pool     string
	Evidence string

	MaxEvidence, MaxSteps, MaxTurns int
}

// prepare writes the evidence into the run's folder and renders the prompt,
// while the failure the run is for stands, a try by code failed.
func (o *operatorLook) prepare(ctx context.Context) (operatorJob, string, error) {
	e := o.e
	root := e.d.Layout.Operator()
	job := operatorJob{ID: o.run.ID, Dir: filepath.Join(root, o.run.ID), Desk: filepath.Join(root, "desk")}
	job.Evidence = filepath.Join(job.Dir, "evidence")
	for _, d := range []string{job.Desk, job.Evidence} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return job, "", err
		}
	}
	sls, err := e.st.ListSlots(ctx, store.SlotFilter{RepoFullName: o.pool.Repo, Kind: store.SlotKindPool})
	if err != nil {
		return job, "", err
	}
	if !o.refresh(ctx) {
		return job, "", errOperatorEnv
	}
	r := e.setups.openIn(ctx, o.run.Pool)
	switch {
	case r == nil || !r.Since.Equal(o.since):
		return job, "", errOperatorOver
	case r.Tries == 0: // another config or build began them again
		return job, "", errOperatorTry
	}
	if err := e.writeOperatorEvidence(ctx, job.Evidence, r, o.pool, sls, o.cleaner()); err != nil {
		return job, "", err
	}
	data := operatorData{Pool: o.run.Pool, Evidence: job.Evidence, MaxEvidence: operatorEvidence, MaxSteps: OperatorMaxSteps, MaxTurns: OperatorMaxTurns}
	p, err := e.cfg.ResolvePrompt(e.cfg.Operator.Prompt)
	if err != nil {
		return job, "", err
	}
	text, err := agents.RenderPrompt(p, data)
	return job, text, err
}

// pruneOperator removes the run folders older than retroKeep.
func (e *Engine) pruneOperator() {
	if !e.d.Layout.Valid() {
		return
	}
	root := e.d.Layout.Operator()
	ents, err := os.ReadDir(root)
	if err != nil {
		return
	}
	cutoff := e.now().Add(-retroKeep)
	for _, ent := range ents {
		at, err := time.ParseInLocation(operatorRunFormat, ent.Name(), time.Local)
		if !ent.IsDir() || err != nil || !at.Before(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, ent.Name())); err != nil {
			e.log.Warn("operator agent: prune a run's folder", "run", ent.Name(), "err", err)
		}
	}
}
