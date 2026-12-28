package factory

// Staging QA, slice 1 (the operator's design of 2026-11-26 and its
// decisions; DECISIONS "Staging QA, slice 1" and its fix rounds): a
// published task's PR is walked on each staging environment of its
// repository whose QA is on (config.FactoryStaging.QAOn), in the config's
// order, an env with `after` once QA on that env passed, was accepted or
// skipped at the head (an env with QA off counts as skipped: afterOffNote).
// The factory deploys nothing here: it walks a head already live on the env
// (your E and y deploy it, or anyone's deploy), and it writes no staging
// deploy request.
//
// A walk starts only on a settled head (stagingQAWait, each condition's
// words the env's wait): the PR open in magnum's registry, no fix loop at
// work on it, its CI green at the head, magnum's review of the head
// leaving nothing open, the head itself in the env's newest successful
// deployment (staging status latest, InTip the head; one not on the env has
// the move "E deploys it"), and the env's settle (15 minutes by default)
// past that deployment; one walk per env at a time across the tasks, and one
// walk per task. An env whose head is not live says why in plain words,
// with how old the env's newest deployment is ("void has recorded no
// deployment since Nov 20"), and 90 minutes after the push it raises a flag,
// once per head, while the wait goes on. A walk ends when its task leaves
// published (endLeftWalks).
//
// The walk: the factory's own headless Chrome (Copies.StartBrowser, its
// profile in the run's folder), signed in outside any pane by the env's
// sign_in command (staging_qa_signin.go; its output goes as it exits 0,
// before any walker is asked), then the staging walker
// (config.FactoryStagingWalkerRole, factory-qa-staging.md) asked beside the
// task's liaison (Runtime.AskIn; a live walker session parked first), with
// the browser's DevTools address (in its prompt and its pane's env,
// stagingWalkerEnv), the env's URL, the acceptance checks, the PR's files
// and the task's last local QA run, its denied tools widened by the env's
// sign_in command, its file and the sign-in's output, and its own shims of
// security and secret-tool first on its PATH. Its verdict (qa_verdict.go:
// rows, at least one page, a page for each PASS or FAIL row, the env's
// host, the factory's probe) gets one nudge when the factory refuses it
// (Runtime.AskAgain); the walk is capped at 50 minutes (a valid verdict
// the cap cannot judge, the env's deployments unread, is kept and judged
// once they read: judgeKept). The factory decides
// (judgeWalk), from the rows and its own checks of the saved pages, never
// the walker's summary: a FAIL row, a defect of a blocking class or of P1 or
// P2, or a 5xx (server_error, P1, one bug a page) is a bug. A deployment of
// the env during the walk (its newest successful deployment moved) disturbs
// the run: none of its bugs is handed, and the env is walked once more after
// its next settle; a pass stands while the head is still in the env's tip.
// A walk blocked by its own harness alone walks once more with its verdict
// as notes; a row blocked by a role the walk is not signed in as, or by a
// step the walk's own rules forbid (QACauseRole, QACauseRule), is neither a
// bug nor a walk again: the walk passes on the rest and names them, and one
// that could check nothing for them needs you. At one head, one walk again
// of each cause, over all its runs; then you. Bugs go to the PR's fixer as
// a QA-only fix (fix_qa.go), at most stagingQAFixMax per env per task (one
// the fix lane dropped at its start counts toward none); the fixer's push is
// a new head, which needs a new deploy and a new walk. What needs you (bugs past the cap, a QA fix
// dropped, a second harness or disturbed run, a check the app blocked, a
// sign-in that failed, a verdict refused after its nudge, two cut walks,
// stagingHeldMax held ones, a bugs file the fix lane cannot read)
// raises one alert, and `magnum factory retry <task> --staging <env>` walks
// again, with --accept-qa accepts the bugs at the head (a new head blocks
// them again), with --skip ends the env skipped.
//
// Everything is in staging-qa.json in the task's folder, so a restart keeps
// it: a walk the daemon's stop cut (stopStagingWalks) or a crash left is
// interrupted, counts toward nothing, and starts afresh, stagingCutMax of
// them at a head at most. A walk does not begin while its walker's start
// is held for hours (walkerHold: its kind paused, Codex's budget); an ask
// held all the same ends its run held, uncounted, stagingHeldMax of them at
// a head at most. The screen draws each env's state on the PR's row
// (its staging cell) and one line per env on the task's card.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

// StagingQAPrompt is the staging walker's prompt.
const StagingQAPrompt = "factory-qa-staging.md"

// stagingQAFile is staging QA's record in the task's folder.
const stagingQAFile = "staging-qa.json"

// The bounds of staging QA: a walk's cap, the flag of a head not live after
// its push, the QA fixes per env and task, the version of the record.
const (
	stagingWalkCap   = 50 * time.Minute
	stagingLiveFlag  = 90 * time.Minute
	stagingQAFixMax  = 2
	stagingQAVersion = 1
	// stagingCutMax is how many walks at one head a crash or the daemon's
	// stop may cut, each uncounted, before the env needs you;
	// stagingCutWait how long a cut waits for the walk's goroutine (its
	// sign-in, its ask) to end before it ends the walker's turn.
	stagingCutMax  = 2
	stagingCutWait = 10 * time.Second
	// stagingHeldWait is how long a walk whose walker's ask met its row in
	// use (stagingCutHeld: a turn at work, the last walk's walker's too, you
	// in a pane, a hold of starts) waits before the next walk at its head
	// starts; stagingHeldMax is how many such walks at one head may end
	// held, each uncounted, before the env needs you.
	stagingHeldWait = 5 * time.Minute
	stagingHeldMax  = 4
)

// The cuts of staging QA's own (stagingQARun.Cut), beside qaCutCrash and
// qaCutDrain: stagingCutHeld, a run whose walker's ask met its row in use
// or a hold of starts (walkAskWaits), or whose last walk's walker was still
// at work (askWalker): uncounted, a wait of the next tick's, at most
// stagingHeldMax at a head; stagingCutUnjudged, a run whose valid
// verdict the walk's cap could not judge (the env's deployments unread):
// its browser and its walker gone, its verdict kept in its folder and
// judged once the deployments read (judgeKept), never walked again for it;
// stagingCutDeployed, a kept verdict judgeKept set aside for a deployment
// since the walk ended whose time the env's status does not give:
// uncounted, and the next walk is a fresh one.
const (
	stagingCutHeld     = "held"
	stagingCutUnjudged = "unjudged"
	stagingCutDeployed = "deployed"
)

// The states of an env's staging QA (stagingQAEnv.State).
const (
	StagingQAWaiting  = "waiting"
	StagingQAWalking  = "walking"
	StagingQAPassed   = "passed"
	StagingQABugs     = "bugs"
	StagingQAAccepted = "accepted"
	StagingQASkipped  = "skipped"
	StagingQAYou      = "you"
)

// The outcomes of a walk (stagingQARun.Outcome).
const (
	walkPassed      = "passed"
	walkBugs        = "bugs"
	walkHarness     = "harness"
	walkDisturbed   = "disturbed"
	walkUnavailable = "unavailable"
	walkInterrupted = "interrupted"
)

// The phases of a walk in flight (stagingWalk.phase): the sign-in off the
// loop, the walker's ask off the loop, the walk itself.
const (
	phaseSignIn = "sign-in"
	phaseAsk    = "ask"
	phaseWalk   = "walk"
)

// stagingQARecord is staging-qa.json: each env's staging QA, by its name.
type stagingQARecord struct {
	Version int            `json:"version"`
	Envs    []stagingQAEnv `json:"envs"`
}

// stagingQAEnv is one env's staging QA of the task's PR: the head its state
// is at, the state and why (the wait's words), since when it stood, its
// runs, the QA fixes handed (each at its head), the head you accepted its
// bugs at, whether you skipped it, when you asked a walk again, the head
// whose 90-minute flag went up, the words of its last alert (one per
// cause), and a note the card adds to its line (an env after one with QA
// off says it goes on without it). Refused is the class of the fix lane's
// refusal of the QA fix of its bugs at its state (stagingQABugs: a
// fixRefused* of a refusal only you clear, fixRefusedWait of one that
// clears by itself; fixRefusedBugs on an env that needs you, whose bugs
// file cannot be read and is never handed again), "" when the fix lane
// refused none; each new state clears it.
type stagingQAEnv struct {
	Env       string           `json:"env"`
	Head      string           `json:"head,omitempty"`
	State     string           `json:"state"`
	Why       string           `json:"why,omitempty"`
	Move      string           `json:"move,omitempty"`
	Refused   string           `json:"refused,omitempty"`
	Since     time.Time        `json:"since,omitzero"`
	Runs      []stagingQARun   `json:"runs,omitempty"`
	Fixes     []stagingQAFixed `json:"fixes,omitempty"`
	Accepted  string           `json:"accepted,omitempty"`
	Skipped   bool             `json:"skipped,omitempty"`
	WalkAsked time.Time        `json:"walk_asked,omitzero"`
	Flagged   string           `json:"flagged,omitempty"`
	Alerted   string           `json:"alerted,omitempty"`
	Note      string           `json:"note,omitempty"`
}

// stagingQAFixed is a QA fix staging QA handed the PR's fixer: the head and
// the run whose bugs it fixes, and when; Dropped is why the fix lane
// dropped it before its loop began ("" for none): a dropped fix counts
// toward nothing, and the bugs are handed again.
type stagingQAFixed struct {
	Head    string    `json:"head"`
	Run     int       `json:"run"`
	At      time.Time `json:"at"`
	Dropped string    `json:"dropped,omitempty"`
}

// stagingQARun is one walk: its number, the head, its folder in the task's
// (staging-qa/<env>/<n>-<sha7>), the env's newest deployment at its start
// (its tip and time: the disturbed rule), the browser's DevTools address,
// the probe's nonce, why it walks again (harness, disturbed: "" for a first
// walk), when it started, when its walker was asked, whether its verdict was
// nudged (and the hash of the one refused), when it ended, how and why, what
// cut an interrupted one, its rows' counts and its bugs (its report.pdf is
// printed into its folder off the loop, staging_qa_report.go, and recorded
// nowhere here). Role counts the BLOCKED rows that need a
// role the walk is not signed in as (QACauseRole) and Rule those that need a
// step the walk's rules forbid (QACauseRule), both apart from Blocked: they
// neither fail the walk nor walk it again, and its words name them.
type stagingQARun struct {
	N        int       `json:"n"`
	Head     string    `json:"head"`
	Dir      string    `json:"dir"`
	Tip      string    `json:"tip,omitempty"`
	TipAt    time.Time `json:"tip_at,omitzero"`
	CDP      string    `json:"cdp,omitempty"`
	Nonce    string    `json:"nonce"`
	Again    string    `json:"again,omitempty"`
	Started  time.Time `json:"started"`
	Asked    time.Time `json:"asked,omitzero"`
	Nudged   string    `json:"nudged,omitempty"`
	Ended    time.Time `json:"ended,omitzero"`
	Outcome  string    `json:"outcome,omitempty"`
	Why      string    `json:"why,omitempty"`
	Cut      string    `json:"cut,omitempty"`
	Checks   int       `json:"checks,omitempty"`
	Pass     int       `json:"pass,omitempty"`
	Fail     int       `json:"fail,omitempty"`
	Blocked  int       `json:"blocked,omitempty"`
	Role     int       `json:"role,omitempty"`
	Rule     int       `json:"rule,omitempty"`
	Bugs     int       `json:"bugs,omitempty"`
	BugsFile string    `json:"bugs_file,omitempty"`
}

// stagingBugs is qa-bugs.json in a run's folder: the env, the head, the run
// and its bugs, which the QA fix hands the fixer.
type stagingBugs struct {
	Env  string       `json:"env"`
	Head string       `json:"head"`
	Run  int          `json:"run"`
	Bugs []stagingBug `json:"bugs"`
}

// stagingBug is one bug of a walk: its class (a defect's, or check_failed
// for a FAIL row), severity, acceptance check, the page's path and state,
// its shot's path and a title (the walker's words, clipped and masked).
type stagingBug struct {
	Class    string `json:"class"`
	Severity string `json:"severity"`
	Check    string `json:"check,omitempty"`
	Path     string `json:"path,omitempty"`
	State    string `json:"state,omitempty"`
	Shot     string `json:"shot,omitempty"`
	Title    string `json:"title,omitempty"`
}

// stagingWalk is a walk in flight in the daemon's memory: its subject's
// key in the walks (qaSubject.mem), its task (0 for your own PR without
// one, whose PR, Jira key, title, base branch and work it keeps, so a tick
// that cannot list your PRs still tends it: tendOwnWalks), env, repository
// and run, its phase, the result of the phase's goroutine (written before
// done closes), and the cancel of the context its goroutines run on (a cut
// ends the goroutine before it parks the walker: cutWalk).
type stagingWalk struct {
	key    string
	task   int64
	pr     PRRef
	jira   string
	title  string
	base   string
	work   registry.PRWork
	env    string
	repo   string
	n      int
	phase  string
	done   chan struct{}
	exit   int
	err    error
	cancel context.CancelFunc
}

func (w *stagingWalk) finished() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// walkKey is task id's walk of env in the daemon's memory.
func walkKey(id int64, env string) string { return strconv.FormatInt(id, 10) + "/" + env }

// stagingRunDir is run n's folder at head on env, relative to the task's.
func stagingRunDir(env string, n int, head string) string {
	return fmt.Sprintf("staging-qa/%s/%d-%s", env, n, textx.ShortSHA(head))
}

// stagingBrowser is the factory's browser of a walk of env (its copy name
// in Copies.StartBrowser: one per subject and env), name the subject's
// (qaSubject.name: a task's id).
func stagingBrowser(name, env string) Copy {
	return Copy{Name: "staging-" + name + "-" + env}
}

// readStagingQA reads staging-qa.json in task directory dir: none, or one
// that does not read, is an empty record (written whole again).
func readStagingQA(dir string) stagingQARecord {
	b, err := os.ReadFile(filepath.Join(dir, stagingQAFile))
	if err != nil {
		return stagingQARecord{Version: stagingQAVersion}
	}
	var r stagingQARecord
	if json.Unmarshal(b, &r) != nil {
		return stagingQARecord{Version: stagingQAVersion}
	}
	r.Version = stagingQAVersion
	return r
}

// env is r's entry of env name, made when it has none.
func (r *stagingQARecord) env(name string) *stagingQAEnv {
	for i := range r.Envs {
		if r.Envs[i].Env == name {
			return &r.Envs[i]
		}
	}
	r.Envs = append(r.Envs, stagingQAEnv{Env: name, State: StagingQAWaiting})
	return &r.Envs[len(r.Envs)-1]
}

// find is r's entry of env name, nil for none.
func (r stagingQARecord) find(name string) *stagingQAEnv {
	for i := range r.Envs {
		if r.Envs[i].Env == name {
			return &r.Envs[i]
		}
	}
	return nil
}

// set makes the env's state state at head, for why (and the move it names),
// with no refusal of the fix lane's (the caller sets one after); Since moves
// only with the state or the head.
func (v *stagingQAEnv) set(state, head, why, move string, now time.Time) {
	if v.State != state || v.Head != head {
		v.Since = now
	}
	v.State, v.Head, v.Why, v.Move, v.Refused = state, head, why, move, ""
}

// inFlight is the env's run that has not ended, nil for none.
func (v *stagingQAEnv) inFlight() *stagingQARun {
	if n := len(v.Runs); n > 0 && v.Runs[n-1].Ended.IsZero() {
		return &v.Runs[n-1]
	}
	return nil
}

// lastAt is the env's newest run at head that ended and was not
// interrupted, nil for none; cut is the newest interrupted one after it.
func (v *stagingQAEnv) lastAt(head string) (last, cut *stagingQARun) {
	for i := len(v.Runs) - 1; i >= 0; i-- {
		r := &v.Runs[i]
		switch {
		case r.Head != head || r.Ended.IsZero():
		case r.Outcome == walkInterrupted:
			if cut == nil { // the newest cut after the last that ended
				cut = r
			}
		default:
			return r, cut
		}
	}
	return nil, cut
}

// fixAt reports whether a QA fix the fix lane did not drop was handed for
// run n at head.
func (v *stagingQAEnv) fixAt(head string, n int) bool {
	return slices.ContainsFunc(v.Fixes, func(f stagingQAFixed) bool { return f.Head == head && f.Run == n && f.Dropped == "" })
}

// fixes are the QA fixes handed that the fix lane did not drop: the ones
// that count toward stagingQAFixMax.
func (v *stagingQAEnv) fixes() []stagingQAFixed {
	return slices.DeleteFunc(slices.Clone(v.Fixes), func(f stagingQAFixed) bool { return f.Dropped != "" })
}

// rewalks counts the env's walks at head, started after since (your last
// ask of a walk again), that walked again for again (harness, disturbed)
// and ended uncut: one of each per head at most, over all its runs.
func (v *stagingQAEnv) rewalks(head, again string, since time.Time) int {
	n := 0
	for _, r := range v.Runs {
		if r.Head == head && r.Again == again && r.Started.After(since) && !r.Ended.IsZero() && r.Outcome != walkInterrupted {
			n++
		}
	}
	return n
}

// cutsSince counts the env's walks at head that one of cuts cut (a crash
// or the daemon's stop; a held ask), started after since (the last walk
// that ended uncut, or your ask of a walk again).
func (v *stagingQAEnv) cutsSince(head string, since time.Time, cuts ...string) int {
	n := 0
	for _, r := range v.Runs {
		if r.Head == head && r.Outcome == walkInterrupted && slices.Contains(cuts, r.Cut) && r.Started.After(since) {
			n++
		}
	}
	return n
}

// clears reports whether the env lets an env after it go on at head:
// passed or accepted there, or skipped.
func (v *stagingQAEnv) clears(head string) bool {
	return v.Skipped || v.Head == head && (v.State == StagingQAPassed || v.State == StagingQAAccepted)
}

// stagingQAOn are repo's staging envs whose QA is on, in the config's order.
func stagingQAOn(repo config.FactoryRepo) []config.FactoryStaging {
	var out []config.FactoryStaging
	for _, s := range repo.Staging {
		if s.QAOn() {
			out = append(out, s)
		}
	}
	return out
}

// stagingQAPass is the tick's staging QA of the published tasks (see the
// file's comment): refs are their PRs, states magnum's view of them, and
// stagings their staging statuses this tick; mayStart says a walk may start
// (herdr answers). A task's record is written only when it changed.
func (e *Engine) stagingQAPass(ctx context.Context, tasks []registry.Task, refs map[int64]PRRef, states map[PRRef]PRState,
	stagings map[int64]taskStaging, mayStart bool) {
	if mayStart {
		e.parkLeftWalkers(ctx) // staging_qa_park.go: the live walkers no walk needs, a restart's too
	}
	left := e.endLeftWalks(ctx, tasks)
	if states == nil {
		return
	}
	for _, t := range tasks {
		ref, ok := refs[t.ID]
		if !ok || t.State != registry.TaskPublished || left[t.ID] { // tasks was read before this tick's moves: a task that left is out
			continue
		}
		repo, ok := e.cfg.FactoryRepo(t.Repo)
		if !ok || len(stagingQAOn(repo)) == 0 {
			continue
		}
		e.stagingQASubject(ctx, taskSubject(t, ref), states[ref], stagings[t.ID], repo, mayStart)
	}
}

// stagingQASubject is stagingQAPass of subject s (a task's PR, or your own
// PR without one: stagingQAOwnPass), its PR as magnum tells it (st) and its
// staging statuses ts. Its record is written only when it changed.
func (e *Engine) stagingQASubject(ctx context.Context, q *qaSubject, st PRState, ts taskStaging, repo config.FactoryRepo, mayStart bool) {
	dir := e.qaDir(q)
	f := readStagingQA(dir)
	before, _ := json.Marshal(f)
	for _, env := range stagingQAOn(repo) {
		es, sok := envStatusOf(ts, env.Name)
		e.stagingQAEnvStep(ctx, q, st, es, sok, env, &f, mayStart)
	}
	if after, _ := json.Marshal(f); !bytes.Equal(after, before) {
		if err := writeStagingQA(dir, f); err != nil {
			e.log.Warn("staging QA: write its record", "task", q.t.ID, "pr", prLabel(q.pr), "err", err)
		}
	}
	e.dropEndedSignIns() // the outputs of the walks this pass ended, once their records are written
}

// writeStagingQA writes record f as staging-qa.json in dir, the folder
// made first (a PR's work folder may not be there yet).
func writeStagingQA(dir string, f stagingQARecord) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, stagingQAFile), f)
}

// endLeftWalks ends each walk in flight whose task is no longer published
// (its PR merged or closed, the task stopped, let go or failed), as the
// task's state reads now, or whose env's QA is off now: interrupted, its
// record written, uncounted (cutWalk). Its browser stops, its walker's turn
// is ended, its sign-in's output goes, and the env's walk is free at once for
// another task. It returns the tasks whose walks it ended because they
// left published. The walks of your own PRs without a task are
// endLeftOwnWalks'.
func (e *Engine) endLeftWalks(ctx context.Context, tasks []registry.Task) map[int64]bool {
	e.walkMu.Lock()
	walks := slices.Collect(maps.Values(e.walks))
	e.walkMu.Unlock()
	left := map[int64]bool{}
	for _, w := range walks {
		if w.task == 0 {
			continue
		}
		t, err := e.reg.TaskByID(ctx, w.task)
		if err != nil {
			i := slices.IndexFunc(tasks, func(t registry.Task) bool { return t.ID == w.task })
			if i < 0 {
				continue // not read now: the next pass tries again
			}
			t = tasks[i]
		}
		q := taskSubject(t, w.pr)
		_, on := e.stagingEnvOf(t.Repo, w.env)
		switch {
		case t.State != registry.TaskPublished:
			left[t.ID] = true
			e.cutWalk(ctx, q, w, "the task is "+t.State+": its walk ends", qaCutTask)
		case !on:
			e.cutWalk(ctx, q, w, "QA on "+w.env+" is off now: its walk ends", qaCutTask)
		}
	}
	return left
}

// cutWalk ends walk w of subject s, in flight, interrupted by cut (the
// daemon's stop, the task leaving published, your PR no longer walked) for
// why: its goroutine (the sign-in, the ask) ends first, within
// stagingCutWait, so no ask starts a walker after its stop; then the run
// ends (endRun: the walker's turn ended, the browser stopped), its record is
// written and its sign-in's output goes.
func (e *Engine) cutWalk(ctx context.Context, q *qaSubject, w *stagingWalk, why, cut string) {
	if w.cancel != nil {
		w.cancel()
	}
	select {
	case <-w.done:
	case <-time.After(stagingCutWait):
		e.log.Warn("staging QA: a walk's sign-in or ask did not end within its cut's wait", "task", q.t.ID, "pr", prLabel(q.pr), "env", w.env)
	}
	dir := e.qaDir(q)
	f := readStagingQA(dir)
	rec, env := f.env(w.env), e.cutEnv(q, w.env)
	if run := rec.inFlight(); run != nil && run.N == w.n {
		e.endRun(ctx, q, env, rec, run, walkInterrupted, why, cut)
		rec.set(StagingQAWaiting, run.Head, why+": the next walk starts afresh", "", e.now())
		if err := writeStagingQA(dir, f); err != nil {
			e.log.Warn("staging QA: record a walk its cut ended", "task", q.t.ID, "pr", prLabel(q.pr), "err", err)
		}
	} else { // no run of its in the record: the walk leaves the daemon's memory alone
		e.walkMu.Lock()
		delete(e.walks, q.walkKey(w.env))
		e.signInDrops = append(e.signInDrops, e.signInOutOf(q, w.env))
		e.walkMu.Unlock()
	}
	e.dropEndedSignIns()
}

// cutEnv is the env name of subject q's repository for a walk that is cut:
// one whose QA went off, or that is configured no more, by its name alone.
func (e *Engine) cutEnv(q *qaSubject, name string) config.FactoryStaging {
	if env, ok := e.stagingEnvOf(q.repo(), name); ok {
		return env
	}
	return config.FactoryStaging{Name: name}
}

// dropEndedSignIns removes the sign-in outputs of the walks that ended
// since the last call (each its output's path, signInOutOf).
func (e *Engine) dropEndedSignIns() {
	e.walkMu.Lock()
	drops := e.signInDrops
	e.signInDrops = nil
	e.walkMu.Unlock()
	for _, out := range drops {
		if err := os.Remove(out); err != nil && !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("staging QA: remove the sign-in's output", "err", startWhy(err))
		}
	}
}

// envStatusOf is env's status of ts, false when the tick read none.
func envStatusOf(ts taskStaging, env string) (staging.EnvStatus, bool) {
	for _, s := range ts.envs {
		if s.Env.Name == env {
			return s, true
		}
	}
	return staging.EnvStatus{}, false
}

// stagingQAEnvStep is one tick of env's staging QA of subject q (record f).
func (e *Engine) stagingQAEnvStep(ctx context.Context, q *qaSubject, st PRState, s staging.EnvStatus, sok bool,
	env config.FactoryStaging, f *stagingQARecord, mayStart bool) {
	rec, now := f.env(env.Name), e.now()
	head := st.Head
	rec.Note = e.afterOffNote(q, env)
	if run := rec.inFlight(); run != nil {
		e.tendWalk(ctx, q, s, sok, env, rec, run)
		return
	}
	// A kept verdict is judged at the PR's open head alone: one of a head the
	// PR left, or of a PR no longer open, would need you for a head nobody
	// walks; your skip or retry leaves it unjudged too.
	if run := rec.keptRun(); run != nil && run.Head == head && st.Found && st.GHState == store.GHOpen && !rec.Skipped &&
		!rec.WalkAsked.After(run.Started) {
		e.judgeKept(ctx, q, s, sok, env, rec, run)
		return
	}
	switch {
	case !st.Found || st.GHState != store.GHOpen || head == "":
		rec.set(StagingQAWaiting, rec.Head, q.noOpenPR(), "", now)
		return
	case rec.Skipped:
		rec.set(StagingQASkipped, head, "skipped by you", "", now)
		return
	}
	last, cut := rec.lastAt(head)
	again := ""
	if cut != nil {
		again = cut.Again // a walk the daemon cut walks again as it was, uncounted
	}
	// Your retry walks again with a walk's allowances: the re-walks and the
	// cuts count from your word on, or from the last walk that ended uncut.
	since := rec.WalkAsked
	asked := last != nil && rec.WalkAsked.After(last.Started)
	if last != nil && !asked {
		since = last.Started
		switch {
		case last.Outcome == walkPassed:
			rec.set(StagingQAPassed, head, passedWords(*last), "", now)
			return
		case rec.Accepted == head: // your accept at this head: its bugs, or what it could not walk, pass
			rec.set(StagingQAAccepted, head, last.Outcome+" at "+textx.ShortSHA(head)+" accepted by you", "", now)
			return
		case last.Outcome == walkBugs:
			e.stagingQABugs(ctx, q, env, rec, last)
			return
		case (last.Outcome == walkHarness || last.Outcome == walkDisturbed) && rec.rewalks(head, last.Outcome, rec.WalkAsked) == 0:
			again = last.Outcome // one walk again per cause at a head, over all its runs
		case last.Outcome == walkHarness || last.Outcome == walkDisturbed:
			e.stagingQAYou(ctx, q, env, rec, head, last.Why+"; the one walk again after a "+last.Outcome+" run at "+textx.ShortSHA(head)+" is spent")
			return
		default:
			e.stagingQAYou(ctx, q, env, rec, head, last.Why)
			return
		}
	}
	if n := rec.cutsSince(head, since, qaCutCrash, qaCutDrain); n >= stagingCutMax {
		e.stagingQAYou(ctx, q, env, rec, head, fmt.Sprintf("%d walks at %s were cut before their verdict (a crash or the daemon's stop): no walk starts again by itself",
			n, textx.ShortSHA(head)))
		return
	}
	if n := rec.cutsSince(head, since, stagingCutHeld); n >= stagingHeldMax { // a hold no check before the walk sees: bounded
		e.stagingQAYou(ctx, q, env, rec, head, fmt.Sprintf("%d walks at %s ended held, their walker's start held or its row in use (the last: %s): "+
			"no walk starts again by itself", n, textx.ShortSHA(head), rec.heldWhy(head)))
		return
	}
	if why, move := e.stagingQAWait(ctx, q, st, s, sok, env, f); why != "" {
		e.stagingQAWaits(rec, head, why, move, stale(rec, head))
		return
	}
	if !mayStart {
		rec.set(StagingQAWaiting, head, "herdr does not answer: no walker starts", "", now)
		return
	}
	e.beginWalk(ctx, q, st, s, env, rec, again)
}

// afterOffNote is env's note when the env it is after has QA off ("void has
// QA off: bastion goes on without it"), "" otherwise: that env counts as
// skipped, as one without qa does (stagingQAWait).
func (e *Engine) afterOffNote(q *qaSubject, env config.FactoryStaging) string {
	if env.After == "" {
		return ""
	}
	if _, on := e.stagingEnvOf(q.repo(), env.After); on {
		return ""
	}
	return env.After + " has QA off: " + env.Name + " goes on without it"
}

// stale is the words of env rec's newest verdict at another head than
// head, "" for none: a new head makes the verdict stale, and what you
// accepted there blocks again.
func stale(rec *stagingQAEnv, head string) string {
	for _, r := range slices.Backward(rec.Runs) {
		if r.Head == head {
			return ""
		}
		if r.Ended.IsZero() || r.Outcome == walkInterrupted {
			continue
		}
		w := "stale: " + r.Outcome + " at " + textx.ShortSHA(r.Head)
		if rec.Accepted == r.Head {
			w += " (accepted by you there)"
		}
		return w
	}
	return ""
}

// stagingQAWaits sets env rec's wait at head for why (and the move it
// names), with an older head's verdict marked stale.
func (e *Engine) stagingQAWaits(rec *stagingQAEnv, head, why, move, old string) {
	if old != "" {
		why = old + "; " + why
	}
	rec.set(StagingQAWaiting, head, why, move, e.now())
}

// passedWords are a run's words once it passed: "passed at abc1234 · 9/9
// checks".
func passedWords(r stagingQARun) string {
	w := "passed at " + textx.ShortSHA(r.Head)
	if r.Checks > 0 {
		w += fmt.Sprintf(" · %d/%d checks", r.Pass, r.Checks)
	}
	switch {
	case r.Role == 1:
		w += " · 1 check needs a role QA does not sign in as"
	case r.Role > 1:
		w += fmt.Sprintf(" · %d checks need a role QA does not sign in as", r.Role)
	}
	switch {
	case r.Rule == 1:
		w += " · 1 check needs a step QA never takes"
	case r.Rule > 1:
		w += fmt.Sprintf(" · %d checks need a step QA never takes", r.Rule)
	}
	return w
}

// uncheckedWords are the words of run when the walk could make none of its
// checks: each needs a role QA does not sign in as (Role), a step the walk's
// rules forbid (Rule), or the one or the other; ruleWhy, the first such
// row's why ("" for none), names the step and who can see the proof.
func uncheckedWords(run stagingQARun, ruleWhy string) string {
	needs := "a role QA does not sign in as"
	switch {
	case run.Role == 0:
		needs = "a step QA never takes"
	case run.Rule > 0:
		needs += " or a step QA never takes"
	}
	w := fmt.Sprintf("%s at %s: every check needs %s", plural(run.Role+run.Rule, "check"), textx.ShortSHA(run.Head), needs)
	if ruleWhy != "" {
		w += ": " + ruleWhy
	}
	return w
}

// stagingQAYou makes env rec need you at head for why, with one alert per
// cause.
func (e *Engine) stagingQAYou(ctx context.Context, q *qaSubject, env config.FactoryStaging, rec *stagingQAEnv, head, why string) {
	words := why + "; `magnum factory retry " + q.key() + " --staging " + env.Name + "` walks again, with --accept-qa accepts, with --skip skips"
	rec.set(StagingQAYou, head, words, "", e.now())
	if key := head + "|" + why; rec.Alerted != key {
		rec.Alerted = key
		e.alert(ctx, q.t.ID, q.key()+": you: QA on "+env.Name+": "+why)
	}
}

// The words of an env's bugs whose QA fix the fix lane refused
// (stagingQABugs): not handed while only your move clears the refusal (its
// class in the record's Refused), waiting while it clears by itself.
const (
	qaFixNotHanded = "the QA fix is not handed"
	qaFixWaits     = "the QA fix waits for the fix lane"
)

// stagingQABugs is env rec's state after run last found bugs at its head
// (one you accepted there is the caller's): handed to the fixer (k of
// stagingQAFixMax); handed now (stagingQAFix, the QA-only fix), else its
// refusal said and its class recorded (Refused), tried again at the next
// tick; or, past the cap, yours.
func (e *Engine) stagingQABugs(ctx context.Context, q *qaSubject, env config.FactoryStaging, rec *stagingQAEnv, last *stagingQARun) {
	head, now := last.Head, e.now()
	bugs := plural(last.Bugs, "bug")
	fixes := rec.fixes() // a fix the fix lane dropped at its start counts toward nothing
	switch {
	case rec.fixAt(head, last.N):
		k := slices.IndexFunc(fixes, func(f stagingQAFixed) bool { return f.Head == head && f.Run == last.N }) + 1
		rec.set(StagingQABugs, head, fmt.Sprintf("%s → fixer (%d of %d)", bugs, k, stagingQAFixMax), "", now)
		return
	case len(fixes) >= stagingQAFixMax:
		e.stagingQAYou(ctx, q, env, rec, head, fmt.Sprintf("%s at %s after %d QA fixes on %s", bugs, textx.ShortSHA(head), stagingQAFixMax, env.Name))
		return
	case rec.State == StagingQAYou && rec.Head == head && rec.Refused == fixRefusedBugs: // their file cannot be read: your retry walks again
		return
	}
	// A hand the fix lane dropped at its start is not handed again by itself
	// (the drop's cause may stand: a hand each tick would be dropped each
	// tick): it counts toward none of the 2, and your retry walks again.
	if i := slices.IndexFunc(rec.Fixes, func(f stagingQAFixed) bool { return f.Head == head && f.Run == last.N && f.Dropped != "" }); i >= 0 {
		e.stagingQAYou(ctx, q, env, rec, head, fmt.Sprintf("%s at %s; their QA fix was dropped at its start (%s), counted toward none of the %d",
			bugs, textx.ShortSHA(head), rec.Fixes[i].Dropped, stagingQAFixMax))
		return
	}
	hand := e.stagingQAFix
	if hand == nil {
		hand = e.queueQAFix
	}
	path := filepath.Join(e.qaDir(q), filepath.FromSlash(last.BugsFile))
	if _, err := hand(ctx, q.t.ID, q.pr, env.Name, head, last.N, path); err != nil {
		// A refusal only your move clears is not handed; one that clears by
		// itself (a fix queued, the drain) waits, and the next tick hands again.
		// A bugs file that cannot be read is staging QA's own: no tick writes
		// it again, so the env needs you, and your retry walks again.
		class, words := fixRefusalClass(err), qaFixWaits
		msg := textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 300)
		if class == fixRefusedBugs {
			e.stagingQAYou(ctx, q, env, rec, head, fmt.Sprintf("%s at %s; %s", bugs, textx.ShortSHA(head), msg))
			rec.Refused = class // no next tick hands them again
			return
		}
		if class != "" {
			words = qaFixNotHanded
		}
		why := bugs + "; " + words + ": " + msg
		if rec.Why != why {
			e.qaEvent(ctx, q, registry.PhaseInfo, fmt.Sprintf("QA on %s, run %d at %s: %s: %s", env.Name, last.N, textx.ShortSHA(head), words, msg))
		}
		rec.set(StagingQABugs, head, why, "", now)
		rec.Refused = cmp.Or(class, fixRefusedWait)
		return
	}
	rec.Fixes = append(rec.Fixes, stagingQAFixed{Head: head, Run: last.N, At: now.UTC()})
	k := len(fixes) + 1
	e.qaEvent(ctx, q, registry.PhaseOK, fmt.Sprintf("QA on %s, run %d at %s: %s handed to the PR's fixer (QA fix %d of %d)",
		env.Name, last.N, textx.ShortSHA(head), bugs, k, stagingQAFixMax))
	rec.set(StagingQABugs, head, fmt.Sprintf("%s → fixer (%d of %d)", bugs, k, stagingQAFixMax), "", now)
}

// markQAFixDropped marks staging QA's hand of QA fix a dropped by the fix
// lane before its loop began, for why (qaFixDropped): in the record of its
// task, or of the PR its ask names (a.Repo, a.Number: your own PR's walk,
// which has no task).
func (e *Engine) markQAFixDropped(a qaFixAsk, why string) {
	dir := e.d.Layout.FactoryTaskDir(a.Task)
	if a.Task <= 0 {
		if a.Number <= 0 || a.Repo == "" {
			return
		}
		dir = e.d.Layout.FactoryPRWork(a.Repo, a.Number)
	}
	f := readStagingQA(dir)
	rec := f.find(a.Env)
	if rec == nil {
		return
	}
	i := slices.IndexFunc(rec.Fixes, func(x stagingQAFixed) bool { return x.Head == a.Head && x.Run == a.Run && x.Dropped == "" })
	if i < 0 {
		return
	}
	rec.Fixes[i].Dropped = cmp.Or(textx.Clip(textx.FirstLine(execx.Redact(why)), 200), "dropped")
	if err := writeJSON(filepath.Join(dir, stagingQAFile), f); err != nil {
		e.log.Warn("staging QA: record a QA fix the fix lane dropped", "task", a.Task, "err", err)
	}
}

// stagingQAWait is why env's walk at st's head does not start now, ""
// when it may, and the move it names (E: the head is not on the env), in
// the order the file's comment gives.
func (e *Engine) stagingQAWait(ctx context.Context, q *qaSubject, st PRState, s staging.EnvStatus, sok bool, env config.FactoryStaging,
	f *stagingQARecord) (why, move string) {
	head := st.Head
	short := textx.ShortSHA(head)
	if _, on := e.stagingEnvOf(q.repo(), env.After); env.After != "" && on { // an env after one with QA off goes on: that one counts as skipped
		if a := f.find(env.After); a == nil || !a.clears(head) {
			w := "waits for QA on " + env.After
			if a != nil && a.Why != "" && a.Head == head {
				w += " (" + a.Why + ")"
			}
			return w + "; skipping " + env.After + " lets it go on", ""
		}
	}
	for _, o := range f.Envs {
		if o.Env != env.Name && o.inFlight() != nil {
			return "QA on " + o.Env + " walks first", ""
		}
	}
	if why := e.settledWhyOf(ctx, q, st); why != "" {
		return why, ""
	}
	if why, move := e.liveWhy(ctx, q, st, s, sok, env, f.env(env.Name)); why != "" {
		return why, move
	}
	if at := s.DeployedAt.Add(env.SettleFor()); e.now().Before(at) {
		return fmt.Sprintf("QA on %s starts at %s, once its deployment of %s settles (%s)", env.Name, clock(at), short, shortAge(env.SettleFor())), ""
	}
	if other := e.walkOn(ctx, q, env.Name); other != "" {
		return other + "'s QA walks " + env.Name + ": one walk per environment at a time", ""
	}
	if who, what, ok := e.mayLaunch(); !ok {
		return "the walk waits: " + cmp.Or(what, who), ""
	}
	if why := e.walkerHold(ctx, q); why != "" {
		return why, ""
	}
	return e.walkRowWhy(ctx, q, f.env(env.Name), head), ""
}

// walkerHold is why the staging walker of subject q cannot start now, ""
// when it may: its kind, as q runs it, paused (a usage limit until its
// reset, a logout preflight found, an overload: Runtime.Paused), or, for a
// walker on Codex, Codex's budget at or past [usage] codex_soft
// (codexYield), as a fixer's start waits for them (startFix). The
// runtime's start holds both too, but only once the walk's browser started
// and its sign-in ran: a hold of hours would begin a walk, and end it held,
// every stagingHeldWait. A logout no preflight found yet holds the first
// ask, which pauses the kind; the role's absence, or a kind off q, is
// askWalker's to say.
func (e *Engine) walkerHold(ctx context.Context, q *qaSubject) string {
	role, ok := e.cfg.FactoryRole(config.FactoryStagingWalkerRole)
	if !ok || e.d.Runtime == nil {
		return ""
	}
	if !q.taskless() {
		if r, err := e.d.Runtime.RunsAs(q.t, role); err == nil {
			role = r
		}
	}
	kind := role.AgentKind()
	if p := e.d.Runtime.Paused(kind); p != nil {
		return "the walk waits out " + kind + "'s pause: " + p.Error()
	}
	if kind == config.KindCodex {
		if why, _ := e.codexYield(ctx); why != "" {
			return "the walk waits: " + why
		}
	}
	return ""
}

// heldAskWords are the words of a walk whose walker's ask err held
// (walkAskWaits): the row in use, or a hold of starts.
func heldAskWords(q *qaSubject, err error) string {
	cause := textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200)
	if errors.Is(err, agents.ErrBusy) || errors.Is(err, agents.ErrHumanActive) {
		return "the walker's ask met " + q.rowWords() + " in use (" + cause + ")"
	}
	return "the walker's start was held (" + cause + ")"
}

// heldWhy is why the env's newest held walk at head ended (stagingCutHeld),
// "" for none.
func (v *stagingQAEnv) heldWhy(head string) string {
	for _, r := range slices.Backward(v.Runs) {
		if r.Head == head && r.Cut == stagingCutHeld {
			return r.Why
		}
	}
	return ""
}

// walkRowWhy is why the walk of env rec at head waits for its walker's row,
// "" when it may start: the last walk there met the row in use or a hold
// of starts (stagingCutHeld) less than stagingHeldWait ago, or, for your
// own PR, another role is at work on the PR's fix row or you are in a pane
// of it (Runtime.FixAtWork; the walker's ask would move the row's
// workspace and park them). A row that cannot be read waits too.
func (e *Engine) walkRowWhy(ctx context.Context, q *qaSubject, rec *stagingQAEnv, head string) string {
	for _, r := range slices.Backward(rec.Runs) {
		if r.Head != head || r.Ended.IsZero() {
			continue
		}
		if at := r.Ended.Add(stagingHeldWait); r.Cut == stagingCutHeld && e.now().Before(at) {
			return fmt.Sprintf("the walker's last ask was held at %s; QA walks again at %s", clock(r.Ended), clock(at))
		}
		break
	}
	if !q.taskless() || q.work.ID == 0 || e.d.Runtime == nil {
		return ""
	}
	role, you, err := e.d.Runtime.FixAtWork(ctx, q.work.ID)
	switch {
	case err != nil:
		return "the PR's fix row cannot be read (" + textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200) + "): the walk waits"
	case you:
		return "you are in the " + role + " pane of the PR's fix row: the walk starts once you leave it"
	case role != "" && role != config.FactoryStagingWalkerRole:
		return role + " is at work on the PR's fix row: the walk starts once its turn ends"
	}
	return ""
}

// settledWhy is why st's head is not settled for QA, "" when it is: no
// fix loop at work, CI green, magnum's review of the head clean, magnum's
// row not needing you.
func (e *Engine) settledWhy(ctx context.Context, t registry.Task, st PRState) string {
	head := st.Head
	short := textx.ShortSHA(head)
	if st.Fixing || st.FixHeld != "" {
		return "a fix loop works on the PR"
	}
	ref, err := e.prRefOf(ctx, t)
	if err != nil {
		return "the task's PR link cannot be read"
	}
	if w, err := e.reg.PRWorkOf(ctx, ref.Repo, ref.Number); err == nil &&
		(registry.PRWorkBusy(w.Phase) || w.Phase == registry.PRWorkQueued || w.Phase == registry.PRWorkReviewing) {
		return "a fix loop works on the PR (" + w.Phase + ")"
	}
	if st.CI == nil {
		return "CI at " + short + " is not read yet"
	}
	switch state, name, _ := ciOf(st.CI); state {
	case "failed":
		return strings.TrimSpace("CI failed at " + short + ": " + name)
	case "pending":
		return "CI runs at " + short
	case "stale":
		return "CI of " + short + " is not read yet"
	case "missing":
		return name + " has not run at " + short
	}
	if st.Review == nil || st.Review.SHA != head {
		return "magnum has not reviewed " + short + " yet"
	}
	if what, _, problems := outcomeOf(st); problems {
		return "magnum's review leaves " + what
	}
	if st.State == store.PRNeedsAttention {
		return "magnum's row of the PR needs you"
	}
	return ""
}

// liveWhy is why st's head is not live on env as status s tells it, ""
// when it is (latest, the head itself in the tip), and the move it names.
// A head the env has not taken in has the move E; a pushed one waits on the
// env's CI and deployment, saying how old the env's newest deployment is,
// with a flag raised once per head 90 minutes after the push (rec's
// Flagged).
func (e *Engine) liveWhy(ctx context.Context, q *qaSubject, st PRState, s staging.EnvStatus, sok bool, env config.FactoryStaging,
	rec *stagingQAEnv) (string, string) {
	head, name := st.Head, env.Name
	short := textx.ShortSHA(head)
	const moveE = "E deploys it"
	switch {
	case !sok:
		return name + "'s staging status is not read yet", ""
	case s.State == staging.StateUnknown:
		return name + "'s staging status is unknown: " + textx.Clip(textx.FirstLine(s.Why), 200), ""
	case s.State == staging.StateNone:
		return short + " is not on " + name + ": E deploys it to " + name + " for QA", moveE
	case s.State == staging.StateOutdated:
		return "an older head of the PR is on " + name + ", not " + short + ": E deploys it to " + name + " for QA", moveE
	case s.State == staging.StateLatest && s.InTip == head && !s.DeployedAt.IsZero():
		return "", ""
	case s.State == staging.StateLatest && s.InTip == head:
		return name + "'s deployment time is not read yet", ""
	case s.State == staging.StateLatest:
		return name + "'s status of " + short + " is not read yet", ""
	}
	why := ""
	switch s.Detail {
	case staging.DetailCIRunning:
		why = name + "'s CI runs on the deploy of " + short
	case staging.DetailCIFailedOurs:
		why = name + "'s CI failed on the PR's merge"
	case staging.DetailCIFailedNotOurs:
		why = name + "'s CI failed on another change"
	case staging.DetailCIRunnerLost:
		why = name + "'s CI runner was lost on the deploy of " + short + " (a spot interruption)"
	default:
		why = name + " has recorded no deployment of " + short + " yet"
	}
	if !s.DeployedAt.IsZero() {
		why += "; " + name + " has recorded no deployment since " + s.DeployedAt.Local().Format("Jan 2 15:04")
	}
	if !s.PushedAt.IsZero() && e.now().Sub(s.PushedAt) >= stagingLiveFlag {
		why += "; not live 90 minutes after its push"
		if rec.Flagged != head {
			rec.Flagged = head
			e.alert(ctx, q.t.ID, q.key()+": QA on "+name+": "+why)
		}
	}
	return "QA on " + name + " waits: " + why, ""
}

// walkOn is the key of another task, or your own PR, whose walk of env
// (repository q's) is in flight, "" for none: one walk per env at a time,
// a task's and a PR's alike.
func (e *Engine) walkOn(ctx context.Context, q *qaSubject, env string) string {
	e.walkMu.Lock()
	var other *stagingWalk
	for _, w := range e.walks {
		if w.key != q.mem() && w.env == env && strings.EqualFold(w.repo, q.repo()) {
			other = w
			break
		}
	}
	e.walkMu.Unlock()
	switch {
	case other == nil:
		return ""
	case other.task == 0:
		return prLabel(other.pr)
	}
	if o, err := e.reg.TaskByID(ctx, other.task); err == nil {
		return TaskKey(o)
	}
	return "task " + strconv.FormatInt(other.task, 10)
}

// walkOf is task id's walk of env in flight, nil for none.
func (e *Engine) walkOf(id int64, env string) *stagingWalk {
	return e.walkAt(walkKey(id, env))
}

// walkAt is the walk in flight under key (qaSubject.walkKey), nil for none.
func (e *Engine) walkAt(key string) *stagingWalk {
	e.walkMu.Lock()
	defer e.walkMu.Unlock()
	return e.walks[key]
}

// beginWalk begins a walk of env at st's head (again: why it walks again,
// "" for a first walk): its folder, the probe and the PR's files, the
// factory's browser, then the sign-in off the loop, and for your own PR
// without a task the read of its issue into the run's folder after a
// sign-in that worked (readOwnTicket). A browser that does not start ends
// the run needing you.
func (e *Engine) beginWalk(ctx context.Context, q *qaSubject, st PRState, s staging.EnvStatus, env config.FactoryStaging, rec *stagingQAEnv,
	again string) {
	now, head := e.now(), st.Head
	if !e.mayWalk(ctx, q) {
		return
	}
	n := 1
	if k := len(rec.Runs); k > 0 {
		n = rec.Runs[k-1].N + 1
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		e.log.Warn("staging QA: a nonce", "task", q.t.ID, "pr", prLabel(q.pr), "err", err)
		return
	}
	run := stagingQARun{N: n, Head: head, Dir: stagingRunDir(env.Name, n, head), Tip: s.DeployedTip, TipAt: s.DeployedAt,
		Nonce: hex.EncodeToString(nonce), Again: again, Started: now}
	runPath := filepath.Join(e.qaDir(q), filepath.FromSlash(run.Dir))
	err := os.MkdirAll(runPath, 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(runPath, qaProbeFile), qaProbeScript(run.Nonce), 0o600)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(runPath, qaChangedFile), []byte(strings.Join(st.Files, "\n")+"\n"), 0o600)
	}
	if err != nil {
		e.log.Warn("staging QA: the run's folder", "task", q.t.ID, "pr", prLabel(q.pr), "env", env.Name, "err", err)
		return
	}
	rec.Runs = append(rec.Runs, run)
	r := &rec.Runs[len(rec.Runs)-1]
	words := fmt.Sprintf("QA on %s at %s, run %d, begins: the factory's browser starts and signs in", env.Name, textx.ShortSHA(head), n)
	if again != "" {
		words += " (a walk again after a " + again + " run)"
	}
	e.qaEvent(ctx, q, registry.PhaseBegin, words)
	if e.d.Copies == nil || e.d.Runtime == nil {
		e.endRun(ctx, q, env, rec, r, walkUnavailable, "this factory daemon has no browser or no agents to walk with", "")
		return
	}
	cdp, err := e.d.Copies.StartBrowser(ctx, stagingBrowser(q.name(), env.Name), runPath)
	if err != nil {
		e.endRun(ctx, q, env, rec, r, walkUnavailable, "the factory's browser did not start: "+textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200), "")
		return
	}
	r.CDP = cdp
	wctx, cancel := context.WithCancel(e.bgCtx) // a cut ends the sign-in (cutWalk)
	done := make(chan struct{})
	w := &stagingWalk{key: q.mem(), task: q.t.ID, pr: q.pr, jira: q.jira, title: q.tt, base: st.BaseRef, work: q.work, env: env.Name, repo: q.repo(), n: n,
		phase: phaseSignIn, done: done, cancel: cancel}
	e.walkMu.Lock()
	e.walks[q.walkKey(env.Name)] = w
	e.walkMu.Unlock()
	out := e.signInOutOf(q, env.Name)
	ticket := e.ownTicketRead(q, runPath) // nil for a task's walk, whose ticket is the task's
	e.bg.Go(func() {
		defer close(done)
		w.exit, w.err = e.signIn(wctx, env, cdp, out)
		if ticket != nil && w.err == nil && w.exit == 0 {
			ticket(wctx)
		}
	})
	rec.set(StagingQAWalking, head, fmt.Sprintf("signing in on %s since %s (run %d)", env.Name, clock(now), n), "", now)
}

// mayWalk reports whether subject q may begin a walk now: a task still
// published as it reads now (the tick's tasks predate its moves), or your
// own PR whose work row the walk's walker hangs on (q.work, made when the
// factory has none: EnsurePRWork).
func (e *Engine) mayWalk(ctx context.Context, q *qaSubject) bool {
	if !q.taskless() {
		cur, err := e.reg.TaskByID(ctx, q.t.ID)
		return err == nil && cur.State == registry.TaskPublished
	}
	w, err := e.reg.EnsurePRWork(ctx, q.pr.Repo, q.pr.Number)
	if err != nil {
		e.log.Warn("staging QA: the work row of your own PR's walk", "pr", prLabel(q.pr), "err", err)
		return false
	}
	q.work = w
	return true
}

// tendWalk is a tick of env's walk run in flight (see the file's comment).
func (e *Engine) tendWalk(ctx context.Context, q *qaSubject, s staging.EnvStatus, sok bool, env config.FactoryStaging, rec *stagingQAEnv,
	run *stagingQARun) {
	w := e.walkAt(q.walkKey(env.Name))
	if w == nil || w.n != run.N { // the daemon that began it is gone without its stop: a crash
		e.endRun(ctx, q, env, rec, run, walkInterrupted, "the daemon that walked it is gone", qaCutCrash)
		return
	}
	if q.taskless() && q.work.ID == 0 {
		q.work = w.work
	}
	now := e.now()
	switch {
	case !w.finished() && w.phase == phaseSignIn:
		return
	case !w.finished():
		rec.set(StagingQAWalking, run.Head, fmt.Sprintf("the walker starts on %s (run %d)", env.Name, run.N), "", now)
		return
	case w.phase == phaseSignIn && w.err != nil:
		e.endRun(ctx, q, env, rec, run, walkUnavailable, "the sign-in command for "+env.Name+" "+w.err.Error(), "")
		return
	case w.phase == phaseSignIn && w.exit != 0:
		e.endRun(ctx, q, env, rec, run, walkUnavailable, fmt.Sprintf("the sign-in command for %s exited with status %d", env.Name, w.exit), "")
		return
	case w.phase == phaseSignIn:
		// The sign-in's output goes the moment it exits 0, before any walker is
		// asked: it never lives while a walker runs. A failed one's stays,
		// outside the walker's reach, until its walk's record is written.
		e.dropSignInAt(e.signInOutOf(q, env.Name))
		e.askWalker(ctx, q, env, rec, run, w)
		return
	case w.phase == phaseAsk && w.err != nil && walkAskWaits(w.err):
		// The row in use (a turn at work, you in a pane: the ask parked
		// nothing) or a hold of starts the check before the walk did not
		// see (walkerHold): a wait, uncounted, at most stagingHeldMax at a
		// head.
		e.endRun(ctx, q, env, rec, run, walkInterrupted, heldAskWords(q, w.err), stagingCutHeld)
		return
	case w.phase == phaseAsk && w.err != nil:
		e.endRun(ctx, q, env, rec, run, walkUnavailable, "the walker did not start: "+textx.Clip(textx.FirstLine(execx.Redact(w.err.Error())), 200), "")
		return
	case w.phase == phaseAsk:
		w.phase, run.Asked = phaseWalk, now
		e.qaEvent(ctx, q, registry.PhaseInfo, fmt.Sprintf("QA on %s, run %d: the walker walks, up to %s", env.Name, run.N, shortAge(stagingWalkCap)))
	}
	rec.set(StagingQAWalking, run.Head, fmt.Sprintf("walking %s since %s (run %d)", env.Name, clock(run.Started), run.N), "", now)
	e.checkWalk(ctx, q, s, sok, env, rec, run)
}

// askWalker renders the staging walker's prompt for run and asks the
// walker off the loop, its denied tools widened (stagingWalkerRole): a
// task's beside the task's liaison (Runtime.AskIn), your own PR's on its
// work's fix row (Runtime.AskWalk), in the PR's folder.
func (e *Engine) askWalker(ctx context.Context, q *qaSubject, env config.FactoryStaging, rec *stagingQAEnv, run *stagingQARun, w *stagingWalk) {
	role, ok := e.cfg.FactoryRole(config.FactoryStagingWalkerRole)
	if !ok {
		e.endRun(ctx, q, env, rec, run, walkUnavailable, "no staging walker role ("+config.FactoryStagingWalkerRole+") is configured", "")
		return
	}
	role = stagingWalkerRole(role, env, e.signInDir())
	runAs, why := e.walkerRunsAs(ctx, q, role)
	if why != "" { // codex_off.go: a walker of a kind off the task or the PR never starts
		e.endRun(ctx, q, env, rec, run, walkUnavailable, why, "")
		return
	}
	prompt, err := e.renderWalker(ctx, q, role, runAs)
	if err != nil {
		e.endRun(ctx, q, env, rec, run, walkUnavailable, "the walker's prompt does not render: "+textx.Clip(textx.FirstLine(err.Error()), 200), "")
		return
	}
	paneEnv, err := e.stagingWalkerEnv(q, env, *run)
	if err != nil {
		e.endRun(ctx, q, env, rec, run, walkUnavailable, "the walker's shims cannot be written: "+textx.Clip(textx.FirstLine(err.Error()), 200), "")
		return
	}
	// A live walker session (one a park refused, a cut walk's the pass has
	// not parked yet, or an ask a drain outlived) would take this ask with
	// its old pane env, the address of a stopped browser, and its old denied
	// tools, and get no prompt: it is parked first. One still at work (the
	// walk a daemon that is gone left is cut with no key, so its walker ends
	// its turn by itself), or beside another role's turn, is a wait
	// (parkOwed): the walk ends held, as one whose ask met its row in use,
	// and the pass parks the walker meanwhile. One that cannot be parked for
	// another cause ends the walk with why.
	if err := e.endWalkerAsk(ctx, q, runAs.Name); err != nil {
		switch owed := parkOwed(err); {
		case errors.Is(err, agents.ErrHumanActive):
			e.endRun(ctx, q, env, rec, run, walkUnavailable, "you are in the walker's pane: a walk never reuses a live walker; leave the pane", "")
		case owed != "":
			e.endRun(ctx, q, env, rec, run, walkInterrupted, "the last walk's walker is not parked yet ("+owed+"), and a walk never reuses it", stagingCutHeld)
		default:
			e.endRun(ctx, q, env, rec, run, walkUnavailable, "the walker's last session cannot be parked, and a walk never reuses it: "+
				textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200), "")
		}
		return
	}
	if w.cancel != nil {
		w.cancel() // the sign-in's, ended
	}
	actx, cancel := context.WithCancel(e.bgCtx) // a cut ends the ask before it parks the walker (cutWalk)
	done := make(chan struct{})
	w.phase, w.done, w.err, w.cancel = phaseAsk, done, nil, cancel
	t, work, head, dir := q.t, q.work, run.Head, e.qaDir(q)
	e.bg.Go(func() {
		defer close(done)
		var err error
		if t.ID == 0 {
			_, err = e.d.Runtime.AskWalk(actx, work, head, role, prompt, dir, paneEnv)
		} else {
			_, err = e.d.Runtime.AskIn(actx, t, role, prompt, paneEnv)
		}
		w.err = err
	})
}

// walkerRunsAs is the staging walker role as subject q runs it: a task's
// as the task runs it (Runtime.RunsAs: a Codex role's fallback), your own
// PR's as it is; why is why it does not work there (a kind off the task or
// the PR: taskOff, fixerOff), "" when it may.
func (e *Engine) walkerRunsAs(ctx context.Context, q *qaSubject, role config.Role) (config.Role, string) {
	if q.taskless() {
		if why, _ := e.fixerOff(ctx, q.pr, role); why != "" {
			return role, role.Name + " is off for this PR: " + why
		}
		return role, ""
	}
	runAs := role
	if e.d.Runtime != nil {
		if r, err := e.d.Runtime.RunsAs(q.t, role); err == nil {
			runAs = r
		}
	}
	if why, _ := e.taskOff(ctx, q.t, runAs); why != "" {
		return runAs, runAs.Name + " is off for this task: " + why
	}
	return runAs, ""
}

// renderWalker renders the staging walker's prompt for subject q: a task's
// as the task's roles get theirs (renderRole), your own PR's from its
// walk's own data (ownWalkerData).
func (e *Engine) renderWalker(ctx context.Context, q *qaSubject, role, runAs config.Role) (string, error) {
	if !q.taskless() {
		return e.renderRole(ctx, q.t, config.FactoryStage{Prompt: StagingQAPrompt}, role, runAs, Copy{})
	}
	p, err := e.cfg.ResolvePrompt(StagingQAPrompt)
	if err != nil {
		return "", fmt.Errorf("the %s prompt: %w", runAs.Name, err)
	}
	return agents.RenderPrompt(p, e.ownWalkerData(q))
}

// endWalkerAsk parks the live session of the staging walker role (as it
// runs) that subject q's last walk asked: a task's beside its liaison
// (EndAsk), your own PR's on its work's fix row (EndAskFix). One it parked
// is no longer at work (walkerRests), so the next one starts its own time.
func (e *Engine) endWalkerAsk(ctx context.Context, q *qaSubject, role string) error {
	if q.taskless() && q.work.ID == 0 {
		return nil // no work row: no walker was ever asked
	}
	var err error
	if q.taskless() {
		err = e.d.Runtime.EndAskFix(ctx, q.work, role)
	} else {
		err = e.d.Runtime.EndAsk(ctx, q.t, role)
	}
	if err == nil {
		e.walkerRests(walkerKey(q.t.ID, q.work.ID))
	}
	return err
}

// stagingShims is the staging walker's own shims folder in the factory's
// (its open and osascript, as the local walker's, and its security and
// secret-tool), kept apart so the copies' servers, which put the factory's
// shims first on their PATH, never meet the two refusals.
func (e *Engine) stagingShims() string { return StagingShims(e.d.Layout) }

// StagingShims is the staging walker's folder of shims in l's state dir,
// first on the walker's PATH.
func StagingShims(l paths.Layout) string { return filepath.Join(l.FactoryShims(), "staging-walker") }

// The staging walker's shims of Keychain's security and Linux's
// secret-tool: each says on stderr, in one line, what it refused and exits
// 1, and prints nothing of the real tool's.
const (
	securityShim   = "#!/bin/sh\nprintf 'magnum factory: refused `security`: the staging walker reaches no keychain\\n' >&2; exit 1\n"
	secretToolShim = "#!/bin/sh\nprintf 'magnum factory: refused `secret-tool`: the staging walker reaches no secret store\\n' >&2; exit 1\n" //nolint:gosec // G101: a refusal's words, no credential
)

// ensureStagingShims writes the staging walker's shims into dir, executable:
// open and osascript (openShim, osascriptShim), security and secret-tool.
func ensureStagingShims(dir string) error {
	if err := ensureShims(dir); err != nil {
		return err
	}
	for name, body := range map[string]string{"security": securityShim, "secret-tool": secretToolShim} {
		if err := fsx.WriteFileAtomic(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// stagingWalkerEnv is the env the staging walker's pane starts with, beside
// the liaison's, as the local walker's (qaWalkerCopy, qaBrowser): its
// browser tool attached to run's Chrome (AGENT_BROWSER_CDP and its session,
// the prompt's flags), so a command that leaves the flags out still reaches
// the signed-in browser and no other; BROWSER=true; and the staging
// walker's shims first on its PATH, the daemon's after, with
// CLAUDE_ENV_FILE putting them first again before each Bash command.
func (e *Engine) stagingWalkerEnv(q *qaSubject, env config.FactoryStaging, run stagingQARun) (map[string]string, error) {
	shims := e.stagingShims()
	if err := ensureStagingShims(shims); err != nil {
		return nil, err
	}
	envFile, err := ensureQAClaudeEnv(shims)
	if err != nil {
		return nil, err
	}
	out := map[string]string{"BROWSER": "true", qaEnvClaudeEnv: envFile, "PATH": shims, qaEnvCDP: run.CDP,
		qaEnvSession: stagingBrowserSession(q.name(), env.Name, run.N), qaEnvIdle: strconv.FormatInt(qaBrowserIdle.Milliseconds(), 10)}
	if p := e.getenv("PATH"); p != "" {
		out["PATH"] += ":" + p
	}
	return out, nil
}

// stagingBrowserSession is the walker's own session of its browser tool in
// run n on env of the subject named name (qaSubject.name: a task's id).
func stagingBrowserSession(name, env string, n int) string {
	return "magnum-staging-" + name + "-" + env + "-" + strconv.Itoa(n)
}

// stagingWalkerRole is role with its denied tools widened for env: the
// sign-in command, by its path and its name, its file (no read, no edit),
// and the sign-in's output folder (no read).
func stagingWalkerRole(role config.Role, env config.FactoryStaging, out string) config.Role {
	var deny []string
	if len(env.SignIn) > 0 && filepath.IsAbs(env.SignIn[0]) {
		p := env.SignIn[0]
		deny = append(deny, "Bash("+p+":*)", "Bash("+filepath.Base(p)+":*)", "Read(/"+p+")", "Edit(/"+p+")")
	}
	deny = append(deny, "Read(/"+out+"/**)")
	role.Args = slices.Clone(role.Args)
	for i, a := range role.Args {
		if v, ok := strings.CutPrefix(a, "--disallowedTools="); ok {
			role.Args[i] = "--disallowedTools=" + strings.Join(append([]string{v}, deny...), ",")
			return role
		}
	}
	role.Args = append(role.Args, "--disallowedTools="+strings.Join(deny, ","))
	return role
}

// checkWalk reads run's verdict once the walker wrote it: one the factory
// refuses gets one nudge (AskAgain, AskFixAgain: the problem named), then
// ends the run needing you; a valid one ends it as the factory judges it
// (judgeWalk), and its report is written off the loop (reportWalk). A walk
// past stagingWalkCap with no verdict needs you.
func (e *Engine) checkWalk(ctx context.Context, q *qaSubject, s staging.EnvStatus, sok bool, env config.FactoryStaging, rec *stagingQAEnv,
	run *stagingQARun) {
	dir := e.qaDir(q)
	path := filepath.Join(dir, filepath.FromSlash(run.Dir), qaVerdictFile)
	b, err := os.ReadFile(path)
	if err != nil {
		if e.now().Sub(run.Started) >= stagingWalkCap {
			e.endRun(ctx, q, env, rec, run, walkUnavailable, "the walker wrote no verdict within "+shortAge(stagingWalkCap), "")
		}
		return
	}
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:8])
	if hash == run.Nudged { // the verdict the nudge asked again for is not written yet
		if e.now().Sub(run.Started) >= stagingWalkCap {
			e.endRun(ctx, q, env, rec, run, walkUnavailable, "the walker wrote no valid verdict within "+shortAge(stagingWalkCap), "")
		}
		return
	}
	v, p := e.readStagingVerdict(dir, e.checksDir(q, *run), env, *run)
	if p != nil {
		if run.Nudged != "" {
			e.endRun(ctx, q, env, rec, run, walkUnavailable, "the walker's verdict is refused after its nudge: "+p.String(), "")
			return
		}
		role, _ := e.cfg.FactoryRole(config.FactoryStagingWalkerRole)
		text := "The factory refused your verdict: " + p.String() + ". Fix it and write " + path + " again, then end your turn."
		if err := e.nudgeWalker(ctx, q, stagingWalkerRole(role, env, e.signInDir()), text); err != nil {
			e.endRun(ctx, q, env, rec, run, walkUnavailable, "the walker's verdict is refused ("+p.String()+") and its nudge did not go out: "+
				textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200), "")
			return
		}
		run.Nudged = hash
		e.qaEvent(ctx, q, registry.PhaseInfo, fmt.Sprintf("QA on %s, run %d: the walker's verdict is refused, nudged once: %s",
			env.Name, run.N, p.String()))
		return
	}
	if !sok || s.State == staging.StateUnknown { // the disturbed rule reads the env's newest deployment at the end
		if e.now().Sub(run.Started) >= stagingWalkCap { // the browser and the walker go at the cap; the verdict stays (judgeKept)
			e.endRun(ctx, q, env, rec, run, walkInterrupted, "the env's deployments could not be read to judge the walker's verdict within "+
				shortAge(stagingWalkCap)+": it is judged once they read", stagingCutUnjudged)
		}
		return
	}
	outcome, why := e.judgeWalk(dir, env, run, v, s, deployedDuring(s, *run))
	e.endRun(ctx, q, env, rec, run, outcome, why, "")
	e.reportWalk(q, env, *run, v)
}

// checksDir is the folder of the acceptance checks of subject q's run: the
// task's folder (its acceptance.json, the task's), or for your own PR
// without a task the run's folder, where its walker writes the checks it
// takes from the PR's issue.
func (e *Engine) checksDir(q *qaSubject, run stagingQARun) string {
	if q.taskless() {
		return filepath.Join(e.qaDir(q), filepath.FromSlash(run.Dir))
	}
	return e.qaDir(q)
}

// nudgeWalker sends text to the live walker session subject q's walk
// asked: a task's (AskAgain), your own PR's (AskFixAgain).
func (e *Engine) nudgeWalker(ctx context.Context, q *qaSubject, role config.Role, text string) error {
	if q.taskless() {
		return e.d.Runtime.AskFixAgain(ctx, q.work, role, text)
	}
	return e.d.Runtime.AskAgain(ctx, q.t, role, text)
}

// readStagingVerdict reads run's verdict in dir as a staging walk's
// (readQAVerdict with the env's host and the rows of the acceptance checks
// in checks, the folder of their acceptance.json).
func (e *Engine) readStagingVerdict(dir, checks string, env config.FactoryStaging, run stagingQARun) (QAVerdict, *endProblem) {
	ids, p := qaAcceptanceChecks(checks)
	if p != nil {
		ids = nil // a task without acceptance checks: the pages and the factory's checks decide
	}
	return readQAVerdict(dir, run.Dir, time.Time{}, qaWant{Head: run.Head, Nonce: run.Nonce, MaxPages: config.DefaultQAMaxPages, Checks: ids,
		Env: env.Name, Host: env.Host()})
}

// How a deployment of the env bears on a walk's verdict (judgeWalk):
// deployNone, the env's newest deployment is the one the walk began on, or
// for a kept verdict one the env's status dates after the run ended;
// deployDuring, one during the walk; deploySince, for a kept verdict, one
// since the walk ended that the status does not date (judgeKept): judged
// with the same care as one during it, but said apart.
const (
	deployNone   = ""
	deployDuring = "during"
	deploySince  = "since"
)

// deployedDuring is deployDuring when the env's newest deployment (s) is
// not the one run began on (its tip or its time moved), deployNone
// otherwise: a walk's end reads it.
func deployedDuring(s staging.EnvStatus, run stagingQARun) string {
	if s.DeployedTip != run.Tip || !s.DeployedAt.Equal(run.TipAt) {
		return deployDuring
	}
	return deployNone
}

// keptDeploy is how the env's newest deployment (s) bears on run's kept
// verdict, judged after the run ended at the cap: none when it is the one
// the walk began on, or when the status dates it after the run ended (no
// page the walker saw came from it); during when the status dates it
// before; since when the status gives no time. The env's status names its
// newest deployment alone, so one during the walk that a later one
// replaced is not seen.
func keptDeploy(s staging.EnvStatus, run stagingQARun) string {
	switch {
	case deployedDuring(s, run) == deployNone:
		return deployNone
	case s.DeployedAt.IsZero():
		return deploySince
	case s.DeployedAt.After(run.Ended):
		return deployNone
	}
	return deployDuring
}

// judgeWalk decides run from its valid verdict v and the factory's own
// checks of the pages, s the env's status at its end and dist how a
// deployment of the env bears on it (deployedDuring, keptDeploy): see the
// file's comment. Bugs are written to qa-bugs.json in the run's folder.
func (e *Engine) judgeWalk(dir string, env config.FactoryStaging, run *stagingQARun, v QAVerdict, s staging.EnvStatus,
	dist string) (string, string) {
	runPath := filepath.Join(dir, filepath.FromSlash(run.Dir))
	pages, serverErr := map[string]QAPage{}, map[string]bool{}
	var found []QADefect
	for _, pg := range v.Pages {
		pages[pg.ID] = pg
		probe, err := readQAProbe(runPath, pg.Probe)
		if err != nil {
			return walkUnavailable, "the walker's probe " + qaFileWhy(pg.Probe, err)
		}
		console, err := readQAConsole(runPath, pg.Console)
		if err != nil {
			return walkUnavailable, "the walker's console " + qaFileWhy(pg.Console, err)
		}
		pg.Path = cmp.Or(qaProbePath(probe.URL), pg.Path)
		ds := detectQA(pg, probe, console)
		if se := detectServerError(pg, probe, console); len(se) > 0 {
			serverErr[pg.ID] = true // a 5xx is one bug: its server_error (P1) stays, the page's error_page goes
			ds = append(slices.DeleteFunc(ds, func(d QADefect) bool { return d.Class == QAErrorPage }), se...)
		}
		if expected404(pages[pg.ID], probe, v.Rows) { // the page as the walker names it, its own path
			ds = slices.DeleteFunc(ds, func(d QADefect) bool { return d.Class == QAErrorPage })
		}
		found = append(found, ds...)
	}
	walker := slices.DeleteFunc(slices.Clone(v.Defects), func(d QADefect) bool { // the walker's own word for that 5xx counts in it
		return serverErr[d.Page] && (d.Class == QAErrorPage || d.Class == QAServerError)
	})
	_, blocking, _ := qaOutcome(QAVerdict{Pages: v.Pages, Defects: walker}, found)
	var bugs []stagingBug
	harness, app := 0, 0
	ruleWhy := "" // the first rule row's why: the step the walk never takes, and who can see the proof
	run.Checks, run.Pass, run.Fail, run.Blocked, run.Role, run.Rule = len(v.Rows), 0, 0, 0, 0, 0
	for _, r := range v.Rows {
		switch {
		case r.Result == QARowPass:
			run.Pass++
		case r.Result == QARowFail:
			run.Fail++
			pg := pages[r.Page]
			bugs = append(bugs, stagingBug{Class: QACheckFailed, Severity: "P1", Check: r.Check, Path: qaClip(pg.Path), State: qaClip(pg.State),
				Shot: shotPath(runPath, pg.Shot), Title: qaClip(r.Why)})
		case r.Cause == QACauseRole: // a role the walk does not sign in as: no walk again shows it
			run.Role++
		case r.Cause == QACauseRule: // a step the walk's own rules forbid: no walk again takes it
			run.Rule++
			ruleWhy = cmp.Or(ruleWhy, qaClip(r.Why))
		case r.Cause == QACauseHarn:
			run.Blocked++
			harness++
		default:
			run.Blocked++
			app++
		}
	}
	for _, d := range blocking {
		pg := pages[d.Page]
		bugs = append(bugs, stagingBug{Class: d.Class, Severity: d.Severity, Path: qaClip(pg.Path), State: qaClip(pg.State),
			Shot: shotPath(runPath, pg.Shot), Title: qaClip(d.Title)})
	}
	run.Bugs = len(bugs)
	// A deployment during the walk (the env's newest successful one moved,
	// its tip or its time) disturbs it. A pass stands while the head is still
	// in the env's tip: what the walker saw is the head. One whose head left
	// the tip walks again after the next settle, once the head is live there.
	disturbed := dist != deployNone
	when := "during the walk"
	if dist == deploySince {
		when = "since the walk ended (undated)"
	}
	live := s.State == staging.StateLatest && s.InTip == run.Head
	clean := len(bugs) == 0 && run.Blocked == 0 && run.Fail == 0
	switch {
	case clean && run.Role+run.Rule > 0 && run.Pass == 0: // nothing it could check: no pass of it says anything
		return walkUnavailable, uncheckedWords(*run, ruleWhy)
	case clean && (!disturbed || live):
		return walkPassed, passedWords(*run)
	case clean:
		return walkDisturbed, fmt.Sprintf("%s had a deployment %s that no longer holds %s: its pass counts none", env.Name, when,
			textx.ShortSHA(run.Head))
	case disturbed:
		return walkDisturbed, fmt.Sprintf("%s had a deployment %s: its %s and %s count none", env.Name, when, plural(len(bugs), "bug"),
			plural(run.Blocked, "blocked check"))
	case len(bugs) > 0:
		run.BugsFile = path.Join(run.Dir, QABugsFile)
		if err := writeJSON(filepath.Join(runPath, QABugsFile), stagingBugs{Env: env.Name, Head: run.Head, Run: run.N, Bugs: bugs}); err != nil {
			return walkUnavailable, "the bugs file cannot be written: " + err.Error()
		}
		return walkBugs, fmt.Sprintf("%s at %s (%s)", plural(len(bugs), "bug"), textx.ShortSHA(run.Head), bugClasses(bugs))
	case app > 0:
		return walkUnavailable, fmt.Sprintf("%s blocked by the app at %s", plural(app, "check"), textx.ShortSHA(run.Head))
	}
	return walkHarness, fmt.Sprintf("%s blocked by the walk's own harness at %s", plural(harness, "check"), textx.ShortSHA(run.Head))
}

// shotPath is the absolute path of shot rel in the run's folder, "" for
// none or one that leaves it.
func shotPath(runPath, rel string) string {
	if rel == "" || !filepath.IsLocal(rel) {
		return ""
	}
	return filepath.Join(runPath, rel)
}

// bugClasses names bugs' classes with their counts, in order: "check_failed,
// server_error×2".
func bugClasses(bugs []stagingBug) string {
	var order []string
	n := map[string]int{}
	for _, b := range bugs {
		if n[b.Class] == 0 {
			order = append(order, b.Class)
		}
		n[b.Class]++
	}
	for i, c := range order {
		if n[c] > 1 {
			order[i] = fmt.Sprintf("%s×%d", c, n[c])
		}
	}
	return strings.Join(order, ", ")
}

// endRun ends env's run with outcome, for why (cut: what cut an interrupted
// one): its walk gone from the daemon's memory (the context of its
// goroutine cancelled), its walker parked or, for a walk that was cut, its
// turn ended and its park left to the next pass (endWalker), its browser
// stopped, its sign-in's output marked to go once the caller wrote the record
// (dropEndedSignIns), an event, and the env's state as the next tick decides it
// (an end that needs you says so at once).
func (e *Engine) endRun(ctx context.Context, q *qaSubject, env config.FactoryStaging, rec *stagingQAEnv, run *stagingQARun, outcome, why, cut string) {
	key := q.walkKey(env.Name)
	e.walkMu.Lock()
	if w := e.walks[key]; w != nil {
		if w.cancel != nil {
			w.cancel()
		}
		if q.taskless() && q.work.ID == 0 {
			q.work = w.work
		}
	}
	delete(e.walks, key)
	e.signInDrops = append(e.signInDrops, e.signInOutOf(q, env.Name))
	e.walkMu.Unlock()
	if e.d.Runtime != nil && run.CDP != "" { // a walker may have been asked: no session parks nothing
		e.endWalker(ctx, q, env.Name, cut) // staging_qa_park.go: a cut walk's has its turn ended, the next pass parks it
	}
	if e.d.Copies != nil {
		if err := e.d.Copies.StopBrowser(ctx, stagingBrowser(q.name(), env.Name)); err != nil {
			e.log.Warn("staging QA: stop the factory's browser", "task", q.t.ID, "pr", prLabel(q.pr), "env", env.Name, "err", err)
		}
	}
	e.runEnds(ctx, q, env, rec, run, outcome, why, cut)
}

// runEnds records env's run ended with outcome, for why (cut: what cut an
// interrupted one), its event, and the env's state as the next tick
// decides it (an end that needs you says so at once): endRun's record,
// once the walk's goroutine, walker and browser are gone, and judgeKept's.
func (e *Engine) runEnds(ctx context.Context, q *qaSubject, env config.FactoryStaging, rec *stagingQAEnv, run *stagingQARun, outcome, why, cut string) {
	run.Ended, run.Outcome, run.Why, run.Cut = e.now(), outcome, why, cut
	phase := registry.PhaseOK
	switch outcome {
	case walkUnavailable, walkBugs:
		phase = registry.PhaseFail
	case walkInterrupted, walkHarness, walkDisturbed:
		phase = registry.PhaseInfo
	}
	e.qaEvent(ctx, q, phase, fmt.Sprintf("QA on %s, run %d at %s: %s: %s", env.Name, run.N, textx.ShortSHA(run.Head), outcome, why))
	now := e.now()
	switch { // the next tick decides the rest: the hand of the bugs, a walk again
	case outcome == walkUnavailable:
		e.stagingQAYou(ctx, q, env, rec, run.Head, why)
	case outcome == walkPassed:
		rec.set(StagingQAPassed, run.Head, passedWords(*run), "", now)
	case outcome == walkBugs:
		rec.set(StagingQABugs, run.Head, why, "", now)
	case cut == stagingCutUnjudged:
		rec.set(StagingQAWaiting, run.Head, why, "", now)
	default:
		rec.set(StagingQAWaiting, run.Head, why+": QA walks again", "", now)
	}
}

// keptRun is the env's newest run when the cap ended it with a valid
// verdict it could not judge (stagingCutUnjudged), nil for none: once a
// later run began, it is left as it was.
func (v *stagingQAEnv) keptRun() *stagingQARun {
	if n := len(v.Runs); n > 0 && v.Runs[n-1].Cut == stagingCutUnjudged {
		return &v.Runs[n-1]
	}
	return nil
}

// judgeKept judges run's kept verdict (keptRun) against its own head and
// tip once the env's deployments read (s), as checkWalk would have at its
// end: its outcome replaces the cut, with its event and its report, and the
// run keeps the cap as its end; while they cannot be read, the env waits
// and no walk starts. Only a deployment the status dates before the cap
// disturbs it (keptDeploy). One it does not date is said as one since the
// walk ended and spends nothing: nothing of the verdict counts (a pass
// stands while the head is in the env's tip), and the run ends uncounted
// (stagingCutDeployed), so the next walk is a fresh one, not the one walk
// again after a disturbed run. A verdict that no longer reads (its files
// moved since) needs you, as one refused after its nudge does. The caller
// judges it only at the PR's open head: a kept verdict of a head the PR
// left stays unjudged.
func (e *Engine) judgeKept(ctx context.Context, q *qaSubject, s staging.EnvStatus, sok bool, env config.FactoryStaging, rec *stagingQAEnv,
	run *stagingQARun) {
	if !sok || s.State == staging.StateUnknown {
		rec.set(StagingQAWaiting, run.Head, fmt.Sprintf("the walker's verdict of run %d at %s is judged once the env's deployments read",
			run.N, textx.ShortSHA(run.Head)), "", e.now())
		return
	}
	dir, ended := e.qaDir(q), run.Ended
	v, p := e.readStagingVerdict(dir, e.checksDir(q, *run), env, *run)
	if p != nil {
		e.runEnds(ctx, q, env, rec, run, walkUnavailable, "the walker's kept verdict no longer reads: "+p.String(), "")
		run.Ended = ended
		return
	}
	dist := keptDeploy(s, *run)
	outcome, why := e.judgeWalk(dir, env, run, v, s, dist)
	cut := ""
	if outcome == walkDisturbed && dist == deploySince {
		outcome, cut = walkInterrupted, stagingCutDeployed
	}
	e.runEnds(ctx, q, env, rec, run, outcome, why, cut)
	run.Ended = ended // the walk ended at the cap
	e.reportWalk(q, env, *run, v)
}

// stopStagingWalks ends every walk in flight as the daemon stops
// (RunLocked, before stopBackground): each run interrupted by the drain,
// uncounted (cutWalk: its sign-in or its ask ended first, then its walker's
// turn ended and its browser stopped); the next daemon walks it afresh. It
// parks no walker: the park's waits do not fit the daemon's stop (cutWalker).
// The next daemon's first pass parks each one (parkLeftWalkers), one an ask
// that outlived its cut's wait left too, and the next walk's ask parks any
// live walker session first (askWalker).
func (e *Engine) stopStagingWalks(ctx context.Context) {
	e.walkMu.Lock()
	walks := slices.Collect(maps.Values(e.walks))
	e.walkMu.Unlock()
	for _, w := range walks {
		if w.task == 0 {
			e.cutWalk(ctx, ownSubjectOf(w), w, "the daemon stopped", qaCutDrain)
			continue
		}
		t, err := e.reg.TaskByID(ctx, w.task)
		if err != nil {
			continue
		}
		e.cutWalk(ctx, taskSubject(t, w.pr), w, "the daemon stopped", qaCutDrain)
	}
}

// stagingEnv is task t's repository's staging env name with QA on.
func (e *Engine) stagingEnv(t registry.Task, name string) (config.FactoryStaging, bool) {
	return e.stagingEnvOf(t.Repo, name)
}

// stagingEnvOf is repository repo's staging env name with QA on.
func (e *Engine) stagingEnvOf(repo, name string) (config.FactoryStaging, bool) {
	r, ok := e.cfg.FactoryRepo(repo)
	if !ok {
		return config.FactoryStaging{}, false
	}
	i := slices.IndexFunc(r.Staging, func(s config.FactoryStaging) bool { return s.Name == name && s.QAOn() })
	if i < 0 {
		return config.FactoryStaging{}, false
	}
	return r.Staging[i], true
}

// stagingPromptData fills the staging walker's fields of d for task t (its
// directory dir) from the walk in flight.
func (e *Engine) stagingPromptData(d *PromptData, t registry.Task, dir string) {
	e.stagingPromptDataOf(d, taskSubject(t, PRRef{Repo: t.Repo, Number: t.PRNumber}), dir)
}

// stagingPromptDataOf fills the staging walker's fields of d for subject q
// (its QA folder dir) from the walk in flight.
func (e *Engine) stagingPromptDataOf(d *PromptData, q *qaSubject, dir string) {
	f := readStagingQA(dir)
	for _, rec := range f.Envs {
		run := rec.inFlight()
		if run == nil {
			continue
		}
		env, ok := e.stagingEnvOf(q.repo(), rec.Env)
		if !ok {
			continue
		}
		runDir := filepath.Join(dir, filepath.FromSlash(run.Dir))
		d.StagingEnv, d.StagingURL, d.StagingHead, d.StagingSite = env.Name, strings.TrimRight(env.URL, "/"), run.Head, q.site()
		d.StagingData, d.StagingSkill = env.Data, env.QA
		d.QARun, d.QACDP, d.QASession = runDir, run.CDP, stagingBrowserSession(q.name(), env.Name, run.N)
		d.QAProbe, d.QAVerdict, d.QAChanged = filepath.Join(runDir, qaProbeFile), filepath.Join(runDir, qaVerdictFile), filepath.Join(runDir, qaChangedFile)
		d.QAMaxPages, d.QAMaxShots = config.DefaultQAMaxPages, QAMaxShots
		if run.Again == walkHarness {
			if i := slices.IndexFunc(rec.Runs, func(r stagingQARun) bool { return r.Head == run.Head && r.Outcome == walkHarness }); i >= 0 {
				d.StagingNotes = filepath.Join(dir, filepath.FromSlash(rec.Runs[i].Dir), qaVerdictFile)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, qaSummaryFile)); err == nil {
			d.StagingLocal = filepath.Join(dir, qaSummaryFile)
		}
		return
	}
}

// stagingQAAction is your word on env's staging QA of task t (`magnum
// factory retry <task> --staging <env>`): walk it again, accept its bugs at
// its head, or skip it.
func (e *Engine) stagingQAAction(ctx context.Context, p RetryPayload) (string, error) {
	t, err := e.reg.TaskByID(ctx, p.TaskID)
	if err != nil {
		return "", err
	}
	if t.State != registry.TaskPublished {
		return "", fmt.Errorf("%s is not published: staging QA walks a published task's PR", TaskKey(t))
	}
	if _, ok := e.stagingEnv(t, p.Staging); !ok {
		return "", fmt.Errorf("%s's repository has no staging env %q with QA on (qa, url and sign_in)", TaskKey(t), p.Staging)
	}
	dir := e.d.Layout.FactoryTaskDir(t.ID)
	f := readStagingQA(dir)
	rec := f.env(p.Staging)
	now := e.now()
	var words string
	switch {
	case p.AcceptQA && p.Skip:
		return "", errors.New("accept or skip, not both")
	case p.AcceptQA:
		last, _ := rec.lastAt(rec.Head)
		if rec.Head == "" || last == nil || last.Outcome == walkPassed {
			return "", fmt.Errorf("QA on %s left nothing to accept at %s", p.Staging, cmp.Or(textx.ShortSHA(rec.Head), "the PR's head"))
		}
		rec.Accepted = rec.Head
		rec.set(StagingQAAccepted, rec.Head, "accepted by you at "+textx.ShortSHA(rec.Head), "", now)
		words = fmt.Sprintf("%s: QA on %s is accepted at %s; a new head is walked again", TaskKey(t), p.Staging, textx.ShortSHA(rec.Head))
	case p.Skip:
		rec.Skipped = true
		rec.set(StagingQASkipped, rec.Head, "skipped by you", "", now)
		words = fmt.Sprintf("%s: QA on %s is skipped", TaskKey(t), p.Staging)
	default:
		if rec.inFlight() != nil {
			return "", fmt.Errorf("QA on %s walks now", p.Staging)
		}
		rec.Skipped, rec.WalkAsked = false, now
		words = fmt.Sprintf("%s: QA walks %s again once its head is settled and live there", TaskKey(t), p.Staging)
	}
	if err := writeJSON(filepath.Join(dir, stagingQAFile), f); err != nil {
		return "", err
	}
	e.event(ctx, t.ID, "staging_qa", registry.PhaseInfo, words+" (your word)")
	if _, err := e.recordInput(ctx, registry.Input{TaskID: t.ID, Kind: registry.InputRetry, Surface: p.Surface, Stage: "staging-qa"}); err != nil {
		e.log.Warn("record a staging QA word", "task", t.ID, "err", err)
	}
	e.Kick()
	return words, nil
}

// withStagingQA is a row's staging cells (a published task's, or your own PR's of repository repoName) with each env's
// staging QA (record f) in them: an env whose QA is on (cfg) shows its QA's
// state, walking (qa), passed (qa-pass), accepted by you (qa-accepted),
// bugs with their count (qa-fail), skipped (qa-skip) or yours (qa-you); a
// waiting env keeps its deploy's cell unless the head is live there
// (qa-wait). An env with no QA, or with no record yet, keeps its cell.
func withStagingQA(cells []tui.StagingCell, cfg *config.Config, repoName string, f stagingQARecord) []tui.StagingCell {
	if len(cells) == 0 || len(f.Envs) == 0 {
		return cells
	}
	repo, ok := cfg.FactoryRepo(repoName)
	if !ok {
		return cells
	}
	out := slices.Clone(cells)
	for i, c := range out {
		rec := f.find(c.Name)
		if rec == nil || !slices.ContainsFunc(repo.Staging, func(s config.FactoryStaging) bool { return s.Name == c.Name && s.QAOn() }) {
			continue
		}
		switch rec.State {
		case StagingQAWalking:
			out[i].State = "qa"
		case StagingQAPassed:
			out[i].State = "qa-pass"
		case StagingQAAccepted:
			out[i].State = "qa-accepted"
		case StagingQABugs:
			out[i].State, out[i].Count = "qa-fail", "0"
			if last, _ := rec.lastAt(rec.Head); last != nil {
				out[i].Count = strconv.Itoa(last.Bugs)
			}
		case StagingQASkipped:
			out[i].State = "qa-skip"
		case StagingQAYou:
			out[i].State, out[i].OnYou = "qa-you", true
		case StagingQAWaiting:
			if c.State == "latest" {
				out[i].State = "qa-wait"
			}
		}
	}
	return out
}

// stagingQALines are a card's STAGING QA lines of repository repoName's PR (record
// f): one per env whose QA is on (cfg), in the config's order, its name and
// its state's words on one line ("void · passed at abc1234 · 9/9 checks",
// "void · 2 bugs → fixer (1 of 2)", "bastion · waits for QA on void"), with
// its note after ("· void has QA off: bastion goes on without it"); none
// before the factory's first pass of the task's QA.
func stagingQALines(cfg *config.Config, repoName string, f stagingQARecord) []string {
	repo, ok := cfg.FactoryRepo(repoName)
	if !ok || len(f.Envs) == 0 {
		return nil
	}
	var out []string
	for _, env := range stagingQAOn(repo) {
		rec := f.find(env.Name)
		if rec == nil {
			continue
		}
		why := rec.Why
		switch {
		case rec.State == StagingQAYou:
			why = "needs you: " + why
		case rec.Move != "" && !strings.Contains(why, rec.Move):
			why += " · " + rec.Move
		}
		why = cmp.Or(why, rec.State)
		if rec.Note != "" {
			why += " · " + rec.Note
		}
		out = append(out, env.Name+" · "+oneLine(why))
	}
	return out
}
