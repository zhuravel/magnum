package factory

// The factory screen's data (spec 9): ScreenData reads the factory's
// registry, its agents store and the tasks' directories into the screen's
// tui.FactoryData. Home gets one row per task, grouped by who it waits on
// (needs_you is NEEDS YOU, done today is DONE TODAY, a published task goes
// by its PR in magnum's registry, screen_prs.go, and the rest waits on
// others), and one per open PR of yours no task has (by what it waits on,
// as a task's, or LEFT ALONE: screen_own.go), each blocker naming who first
// (WaitsWho and WaitsWhat, the agents at work from the sessions), the count
// of the decisions owed apart from the tasks, the holds of the machine, what
// frees a queued task, the digest after an absence of more than an hour and
// the alerts; each task gets its cards: the task card (its stages, its
// agents by what they do, its report), and the decision card it waits on,
// its questions or its ready card (the FLAGS line, the local review's
// leftovers, every changed file unread with the flagged ones first, and
// what the push frees). It reads and never writes, and draws nothing: the
// painters are the screen's (internal/tui); the screen sets the cursors,
// the hints and the questions it asks itself.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// waitsYou is the WaitsWho of a task that waits on the operator: the word
// the screen's painter draws in yellow, one constant for both.
const waitsYou = tui.WaitsOnYou

// ScreenOptions are what ScreenData reads besides the registries: the
// config (the roles' words, the kinds' stages, the repositories) and the
// layout (the tasks' directories, the holds the daemon saved).
type ScreenOptions struct {
	Config *config.Config
	Layout paths.Layout
	// ReadyCards, when set, gets each ready card the data draws, as read
	// once for it (the pager pages the card drawn).
	ReadyCards func(id int64, c ReadyCardFile)
	// DaemonDown says no factory daemon runs (its pidfile names no live
	// process): nothing moves, so home's one blocker says so and how to
	// start it, the last daemon's holds.json is not read, and no working
	// mark turns.
	DaemonDown bool
	// DaemonPID is the running factory daemon's pid (0: none): the key of
	// your standing rule its ready cards say is the one that daemon runs
	// with (RuleOn), not config.toml's.
	DaemonPID int
	// Magnum reads the published tasks' PRs in magnum's registry
	// (Magnum.PRStates), once per call: a published task's row then says
	// its PR's verdict; and your own open PRs (Magnum.OwnPRs), once per
	// call, for their rows. nil keeps the words of a screen without it
	// ("magnum: review of #N"), and lists no PR of yours.
	Magnum Magnum
}

// The blocker lines of a factory daemon that is down, short and long.
const (
	daemonDownShort = "factory daemon down: nothing moves"
	daemonDownLong  = "factory daemon down: nothing moves (`magnum factory install` starts it)"
)

const (
	// awayAfter is the absence after which home digests what finished
	// meanwhile.
	awayAfter = time.Hour
	// alertsShown bounds the alerts `!` lists, newest first.
	alertsShown = 200
	// flashFor is how long the answer to a request of yours is the news of
	// the status rule.
	flashFor = 10 * time.Minute
	// ownAnswer is the question card's last option: your own words.
	ownAnswer = "Type your own answer"
)

// holdWords are the blocker lines of home for the holds of the machine, as
// spec 9.C says the memory's ("memory full: new tasks wait").
var holdWords = map[string]string{
	HoldHerdr:  "herdr down: every stage waits",
	HoldInfra:  "infra down: every stage waits",
	HoldDisk:   "disk full: new tasks wait",
	HoldMemory: "memory full: new tasks wait",
	HoldPanes:  "panes moving: new work waits",
}

// flashKinds are the requests whose answer is news for the status rule:
// yours, the fix kinds among them (FixKinds), not the screen's own focus
// reports and previews.
var flashKinds = append([]string{ReqStart, ReqAnswer, ReqOverride, ReqDecide, ReqStop, ReqRetry, ReqLetGo, ReqRate, ReqFinishReview, ReqStack,
	ReqCodexNever},
	FixKinds...)

// ScreenData is the factory screen's data at now for an operator last seen
// on home at lastSeen (zero: never): see the file's comment. agents may be
// nil (no agent ran yet): the tasks then have no agents. reg may be nil
// (the factory has no registry yet: no task was ever started): home then
// has no task, news or alert, and lists your PRs alone.
func ScreenData(ctx context.Context, reg *registry.Registry, agents *store.Store, now, lastSeen time.Time, o ScreenOptions) (tui.FactoryData, error) {
	ctx = withDeployRecords(ctx) // magnum's staging deploy records, read once for this frame's two reads of its registry
	ctx = withFactoryLoops(ctx)  // the factory's fix loops of the PRs it fixes, read once for them too (magnum.go)
	d := tui.FactoryData{Cards: map[int64]tui.FactoryCards{}}
	var tasks []registry.Task
	var err error
	if reg != nil {
		if tasks, err = reg.Tasks(ctx); err != nil {
			return d, err
		}
	}
	s := &screen{ctx: ctx, reg: reg, agents: agents, cfg: cmp.Or(o.Config, &config.Config{}), l: o.Layout, now: now, tasks: tasks,
		down: o.DaemonDown}
	pid := o.DaemonPID
	if o.DaemonDown {
		pid = 0
	}
	// ready_rule.go: the key of your standing rule the deciding daemon runs with
	s.rule.On, s.rulePending = RuleOn(o.Layout, o.Config, pid)
	if !o.DaemonDown { // a daemon that is down holds nothing: holds.json is its last one's
		if s.holds, err = ReadHolds(o.Layout); err != nil {
			return d, err
		}
	}
	s.rule.Running, s.rule.Holds = pid > 0, s.holds
	if reg != nil {
		if s.tracking, err = reg.Trackings(ctx); err != nil {
			return d, err
		}
		if s.plans, err = reg.JiraPlans(ctx); err != nil {
			return d, err
		}
	}
	for _, t := range tasks {
		v, err := s.read(t)
		switch {
		case ctx.Err() != nil:
			return d, ctx.Err()
		case err != nil: // that task's row says so; the rest of home is drawn
			row, cards := unreadable(t, err)
			whyOf(&row, waits.ClassUnreadable, "", now)
			cards.Task.PRURL, cards.Task.Issue, cards.Task.IssueURL = prURL(t, registry.PRLink{}), t.JiraKey, s.issueURL(t)
			d.Rows = append(d.Rows, row)
			d.Cards[t.ID] = cards
			d.Decisions++
		case v != nil:
			s.views = append(s.views, v)
		}
	}
	if err := s.readPRs(o.Magnum, lastSeen); err != nil {
		return d, err
	}
	for _, v := range s.views {
		row, cards, decisions := s.task(v)
		d.Rows = append(d.Rows, row)
		d.Cards[v.t.ID] = cards
		d.Decisions += decisions
		if v.card != nil && o.ReadyCards != nil {
			o.ReadyCards(v.t.ID, *v.card)
		}
	}
	own, ownCards, ownDecisions, ownErr := s.ownRows(o.Magnum)
	if ctx.Err() != nil {
		return d, ctx.Err()
	}
	d.Rows = append(d.Rows, own...)
	d.Decisions += ownDecisions
	maps.Copy(d.Cards, ownCards)
	slices.SortStableFunc(d.Rows, func(a, b tui.FactoryRow) int {
		if c := cmp.Compare(a.Group, b.Group); c != 0 || a.Group == tui.GroupDone {
			return c
		}
		return a.Waited().Compare(b.Waited()) // NEEDS YOU (as `a` walks it), WAITS ON OTHERS and LEFT ALONE: the oldest wait first, by its onset
	})
	d.Repos = s.repos()
	switch {
	case o.DaemonDown: // nothing moves: no hold of the last daemon's is in force, and no agent works for it
		d.Blocking, d.BlockingLong = []string{daemonDownShort}, []string{daemonDownLong}
		for i := range d.Rows {
			if d.Rows[i].Mark == tui.MarkWorking && d.Rows[i].PR == nil { // magnum's fixer on a PR is magnum's daemon's
				d.Rows[i].Mark = tui.MarkWaits
			}
		}
	default:
		d.Blocking, d.BlockingLong = blockingLines(s.holds, s.now)
	}
	if short, long := s.oldBuildLines(); short != "" {
		d.Blocking = append(slices.Clone(d.Blocking), short)
		d.BlockingLong = append(slices.Clone(d.BlockingLong), long)
	}
	if short, long := s.pastFellLines(); short != "" {
		d.Blocking = append(slices.Clone(d.Blocking), short)
		d.BlockingLong = append(slices.Clone(d.BlockingLong), long)
	}
	if ownErr != nil {
		d.Blocking = append(slices.Clone(d.Blocking), ownUnread)
		d.BlockingLong = append(slices.Clone(d.BlockingLong), ownUnreadLong(ownErr))
	}
	if d.Digest, err = s.digest(lastSeen, d.Rows); err != nil {
		return d, err
	}
	d.Next = s.next(d.Rows)
	if d.Flash, d.FlashFailed, d.FlashExpired, err = s.flash(); err != nil {
		return d, err
	}
	if d.Alerts, err = s.alerts(); err != nil {
		return d, err
	}
	return d, nil
}

// screen is one read of ScreenData.
type screen struct {
	ctx    context.Context
	reg    *registry.Registry
	agents *store.Store
	cfg    *config.Config
	l      paths.Layout
	now    time.Time
	tasks  []registry.Task
	views  []*taskView
	// merged is when the PRs of the done tasks it read merged (readPRs).
	merged map[int64]time.Time
	// oldBuild is the build magnum's daemon runs when its binary on disk is
	// newer, as a PR's read said it (noteBuild); nil for none.
	oldBuild *engine.Build
	// down says no factory daemon runs (ScreenOptions.DaemonDown).
	down bool
	// rule is what the screen knows of the daemon that decides your
	// standing rule's pushes (RuleView: its key, whether it runs, its
	// holds), and rulePending the words of a config.toml that differs from
	// the running daemon's key ("" for none).
	rule        RuleView
	rulePending string
	// holds are the holds of the machine the factory daemon last saved
	// (ReadHolds), none while it is down: a hold that stops every stage is the
	// wait of each task with none of its own (holdBlocker).
	holds []Hold
	// tracking is where the tasks' Jira issues stand as the factory daemon
	// last read them, by task id (tracking.go).
	tracking map[int64]registry.Tracking
	// plans are the tasks' Jira plans, by task and milestone (jira_plans.go).
	plans []registry.JiraPlan
	// stacks are the tasks' stacks (stack.json, not ended) and carded the
	// tasks with a ready card, read once a frame when a card's s needs them
	// (screen_stack.go).
	stacks map[int64]stackRecord
	carded map[int64]bool
}

// taskView is what the screen read of a task on home.
type taskView struct {
	t     registry.Task
	group tui.FactoryGroup
	// since is when the task began to wait as it does: its last span, or
	// for a published task the later of it and its PR's wait (readPRs).
	since  time.Time
	link   registry.PRLink // its PR, Number 0 before it has one
	spans  []registry.Span
	tried  map[string]bool // the stages it had an attempt of
	done   map[string]bool // the roles verified in its current stage's newest attempt
	agents []store.Session // the newest session of each role, newest first
	letGo  map[string]string
	all    []registry.Question // the questions of its newest revision
	open   []registry.Question // the open ones
	asks   map[string]ask
	onYou  int            // open questions that wait on you
	card   *ReadyCardFile // its ready card, while it waits on you there
	// past are the answers the answerer gave from your past answers that
	// stand, in any revision (past.go), and cites the questions they cite,
	// by id: the cards list them, and o overrides one.
	past  []registry.Question
	cites map[int64]registry.Question
	// prov are the open questions on you that coding went on the
	// recommended answer of and that hold nothing yet (provisional.json, by
	// key in provs): they put the task in NEEDS YOU while it works.
	prov  int
	provs map[string]provisional
	// reporter is its ticket's reporter, whom its questions offer to ask
	// ("" for none, and for a task of your words).
	reporter string
	retry    bool
	// yields are its roles' yields to Codex's budget in the newest attempt of
	// each stage, as its stage events record them (attemptYields' records),
	// oldest first, for a task at work or waiting on you; inPlace the roles of
	// its current stage's attempt among them, whose fallback runs in their
	// place, or that sit out.
	yields  []yieldRecord
	inPlace map[string]bool
	// pr is what a published task waits on by its PR in magnum's registry
	// (readPRs); nil without a read of it.
	pr *prWait
	// own is its wait on the factory's own work off the loop (ownWork),
	// nil for another wait; follow the file o follows, set only while no
	// agent of the task works.
	own    *tui.WaitsOn
	follow string
	// pane says one of its sessions is live, so o steps into a pane
	// (paneToOpen's rule in the CLI's Open).
	pane bool
}

// read is what the screen shows of task t, nil for a task home leaves out
// (stopped, or done before today; a published task stays, its group set by
// its PR once readPRs read it, which also drops a task done today whose PR
// merged before).
func (s *screen) read(t registry.Task) (*taskView, error) {
	if t.State == registry.TaskStopped || (t.State == registry.TaskDone && !sameDay(t.Updated, s.now)) {
		return nil, nil
	}
	v := &taskView{t: t, tried: map[string]bool{}, done: map[string]bool{}, inPlace: map[string]bool{}, letGo: map[string]string{}}
	if t.PRNumber > 0 || t.State == registry.TaskPublished {
		l, err := s.reg.LinkedPR(s.ctx, t.ID)
		if err != nil && !errors.Is(err, registry.ErrNotFound) {
			return nil, err
		}
		v.link = l
	}
	switch {
	case t.State == registry.TaskDone:
		v.group = tui.GroupDone
	case waitsOnYou(t):
		v.group = tui.GroupNeedsYou
	default:
		v.group = tui.GroupWaits
	}
	var err error
	if v.spans, err = s.reg.Spans(s.ctx, t.ID); err != nil {
		return nil, err
	}
	v.since = t.Updated
	if n := len(v.spans); n > 0 {
		v.since = v.spans[n-1].At
	}
	if err := s.readAgents(v); err != nil {
		return nil, err
	}
	if w, follow, ok := s.ownWork(v); ok {
		v.own = &w
		if working(v.agents) == 0 { // an agent at work: o steps into its pane
			v.follow = follow
		}
	}
	if err := s.readQuestions(v); err != nil {
		return nil, err
	}
	if v.group == tui.GroupWaits && v.prov > 0 { // a question coding went on waits for your answer while the task works
		v.group = tui.GroupNeedsYou
	}
	if t.State == registry.TaskNeedsYou && strings.HasPrefix(t.WaitsWhat, readyWait) {
		if c, err := ReadReadyCard(s.l, t.ID); err == nil {
			v.card = &c
		}
	}
	retryOpen := v.open
	if !waitsOnQuestions(t) {
		retryOpen = withoutProvisional(v.open, v.provs)
	}
	if stops, err := readStops(s.l.FactoryTaskDir(t.ID)); err == nil { // a stop's question refuses no retry
		retryOpen = withoutStops(retryOpen, stops)
	}
	v.retry = retryRefusalOf(t, retryOpen, v.asks) == nil // the retry's own guard, on what this view read
	if t.JiraKey != "" {
		v.reporter = readReporter(s.l.FactoryTaskDir(t.ID))
	}
	return v, nil
}

// stageEventsRead is how many of a task's newest stage events the card
// reads for its skips (widthSkipped), on every refresh: a task writes a
// few of them per stage, so its skips are among them.
const stageEventsRead = 200

// widthSkipped are the stages of task t whose skip a "<stage> skipped: "
// stage event records (engine's nextStage and skipByWidth write them), among
// its newest stageEventsRead stage events (a read bounded by the task's
// index, its kind and the limit); an unreadable log is none, so the card
// claims no width it cannot show.
func (s *screen) widthSkipped(t registry.Task) map[string]bool {
	out := map[string]bool{}
	evs, err := s.reg.TaskEvents(s.ctx, t.ID, "stage", stageEventsRead)
	if err != nil {
		return out
	}
	for _, ev := range evs {
		if stage, _, ok := strings.Cut(ev.Text, " skipped: "); ok {
			out[stage] = true
		}
	}
	return out
}

// readYields reads task v's yields to Codex's budget (v.yields, v.inPlace)
// from its newest stageEventsRead stage events, for a task at work or
// waiting on you: those of each stage's newest attempt (newest; a yield of
// an attempt a retry replaced is history, and a stage with no attempt the
// screen read keeps its own). A log it cannot read is none.
func (s *screen) readYields(v *taskView, newest map[string]int) {
	switch v.t.State {
	case registry.TaskActive, registry.TaskWaiting, registry.TaskNeedsYou:
	default:
		return
	}
	evs, err := s.reg.TaskEvents(s.ctx, v.t.ID, "stage", stageEventsRead)
	if err != nil {
		return
	}
	for _, ev := range evs {
		y, ok := parseYield(ev.Text)
		if !ok || y.n < newest[y.stage] {
			continue
		}
		v.yields = append(v.yields, y)
		if y.stage == v.t.Stage {
			v.inPlace[y.role] = true
		}
	}
}

// unreadable is the row and the card of task t the screen could not read:
// its wait is on you, and says why.
func unreadable(t registry.Task, err error) (tui.FactoryRow, tui.FactoryCards) {
	what := "the screen cannot read it: " + textx.Clip(textx.FirstLine(execx.Redact(err.Error())), 200)
	w := tui.WaitsOn{Who: waitsYou, What: what, Short: "the screen cannot read it", OnYou: true}
	row := tui.FactoryRow{ID: t.ID, Key: TaskKey(t), Title: t.Title, Repo: t.Repo, Group: tui.GroupNeedsYou, Mark: tui.MarkNeedsYou,
		WaitsOn: []tui.WaitsOn{w}, Since: t.Updated, Move: "see the task card", MoveShort: "task card", Help: waitsYou + ": " + what}
	card := tui.TaskCard{Key: row.Key, Kind: t.Kind, Title: t.Title, Repo: t.Repo, Branch: cmp.Or(t.RemoteBranch, t.Branch), Copy: t.Copy,
		Started: t.Created, WaitingFor: waitsYou + ": " + what}
	return row, tui.FactoryCards{Task: card}
}

// readAgents reads task v's attempts, its current stage's verified roles,
// its sessions (the newest of each role) and the prompts you let go of.
func (s *screen) readAgents(v *taskView) error {
	as, err := s.reg.Attempts(s.ctx, v.t.ID)
	if err != nil {
		return err
	}
	var cur string
	newest := map[string]int{} // each stage's newest attempt
	for _, a := range as {
		v.tried[a.Stage] = true
		newest[a.Stage] = max(newest[a.Stage], a.N)
		if a.Stage == v.t.Stage {
			cur = a.ID
		}
	}
	if cur != "" {
		runs, err := s.reg.RoleRuns(s.ctx, cur)
		if err != nil {
			return err
		}
		for _, rr := range runs {
			if rr.Outcome == "verified" || !rr.Verified.IsZero() {
				v.done[rr.Role] = true
			}
		}
	}
	s.readYields(v, newest)
	if s.agents != nil {
		ss, err := runtime.TaskSessions(s.ctx, s.agents, v.t.ID)
		if err != nil {
			return err
		}
		newest := map[string]store.Session{}
		for _, x := range ss { // oldest first: the later generation wins
			newest[x.Role] = x
			v.pane = v.pane || x.State == store.SessionLive || x.State == store.SessionStarting
		}
		for _, x := range newest {
			v.agents = append(v.agents, x)
		}
		slices.SortFunc(v.agents, func(a, b store.Session) int {
			return cmp.Or(b.StartedAt.Compare(a.StartedAt), cmp.Compare(b.ID, a.ID))
		})
	}
	return s.readLetGo(v)
}

// readLetGo finds the roles of task v whose newest prompt you let go of
// (its ledger entry abandoned, and your let-go recorded since it was sent):
// the prompt's first line, which the agent may not have received.
func (s *screen) readLetGo(v *taskView) error {
	gone, err := s.reg.LetGone(s.ctx, v.t.ID)
	if err != nil || len(gone) == 0 {
		return err
	}
	ins, err := s.reg.Inputs(s.ctx, v.t.ID)
	if err != nil {
		return err
	}
	for _, e := range gone {
		if slices.ContainsFunc(ins, func(in registry.Input) bool {
			return in.Kind == registry.InputRetry && in.Role == e.Role && !in.At.Before(e.Sent)
		}) {
			v.letGo[e.Role] = textx.FirstLine(strings.TrimSpace(e.Text))
		}
	}
	return nil
}

// readQuestions reads task v's newest revision of questions and whom the
// open ones wait on.
func (s *screen) readQuestions(v *taskView) error {
	if v.t.QuestionRev == 0 {
		return nil
	}
	qs, err := s.reg.Questions(s.ctx, v.t.ID)
	if err != nil {
		return err
	}
	var citeIDs []int64
	for _, q := range qs {
		if q.FromPast() {
			v.past = append(v.past, q)
			citeIDs = append(citeIDs, q.CiteID)
		}
		if q.Revision != v.t.QuestionRev {
			continue
		}
		v.all = append(v.all, q)
		if q.State == registry.QuestionOpen {
			v.open = append(v.open, q)
		}
	}
	if v.cites, err = s.reg.QuestionsByID(s.ctx, citeIDs); err != nil {
		return err
	}
	if v.asks, err = readAsksIn(s.l.FactoryTaskDir(v.t.ID)); err != nil {
		return err
	}
	if v.provs, err = readProvisional(s.l.FactoryTaskDir(v.t.ID)); err != nil {
		return err
	}
	held := holdingQuestions(s.cfg, v.t, v.open, v.provs)
	v.onYou, _, _ = questionsAsked(held, v.asks)
	if len(held) < len(v.open) && !waitsOnYou(v.t) {
		all, _, _ := questionsAsked(v.open, v.asks)
		v.prov = all - v.onYou
	}
	return nil
}

// owed is how many of task v's questions wait for your answer on its card:
// those that hold it, else those coding went on.
func owed(v *taskView) int { return cmp.Or(v.onYou, v.prov) }

// task is task v's row on home, its cards and the decisions it owes you:
// its questions, else the calls of its PR's call card (a call each, as a
// question counts), else one.
func (s *screen) task(v *taskView) (tui.FactoryRow, tui.FactoryCards, int) {
	t := v.t
	row := tui.FactoryRow{ID: t.ID, Key: TaskKey(t), Title: t.Title, Repo: prRef(v).Repo, Group: v.group, Since: v.since}
	if n := cmp.Or(v.link.Number, t.PRNumber); n > 0 {
		row.GitHub = "#" + strconv.Itoa(n)
	}
	row.WaitsOn = s.blockers(v)
	decisions := 0
	switch v.group {
	case tui.GroupDone:
		row.Mark, row.Since = tui.MarkDone, time.Time{}
	case tui.GroupNeedsYou:
		row.Mark = tui.MarkNeedsYou
		row.Move, row.MoveShort = s.move(v)
		decisions = 1
		switch {
		case s.onQuestions(v):
			decisions = owed(v)
		case v.pr != nil && v.pr.calls != nil:
			decisions = len(v.pr.calls.Questions)
		}
	default:
		row.Mark = tui.MarkWaits
		if t.State == registry.TaskActive && len(row.WaitsOn) > 0 && isAgents(row.WaitsOn[0].Who) && working(v.agents) > 0 {
			row.Mark = tui.MarkWorking // only a working agent moves
		}
	}
	if v.pr != nil {
		row.Mark = v.pr.mark // magnum's fixer at work on the PR moves too
		// the onset of its PR's wait (spec 5.4): WAITED counts from it
		row.Began, row.BeganWhat = v.pr.began, v.pr.beganWhat
		v.pr.cells.fill(&row)
		row.PR, row.DeployFirst = v.pr.pr, v.pr.deploy
		row.Stagings = v.pr.stagings // staging_cells.go: the review daemon's record, as your own PR's row reads it
	}
	if t.State == registry.TaskQueued && t.WaitsWho == waitCopy {
		row.Frees = s.frees(v)
	}
	var qa stagingQARecord // staging_qa.go: each env's staging QA, in its cell and a line of the card
	if t.State == registry.TaskPublished && len(row.Stagings) > 0 {
		qa = readStagingQA(s.l.FactoryTaskDir(t.ID))
		row.Stagings = withStagingQA(row.Stagings, s.cfg, t.Repo, qa)
	}
	row.JiraStatus = jiraStatusOf(s.tracking, t, s.down)
	row.Help = s.help(v, row)
	s.taskWhy(v, &row)
	cards := tui.FactoryCards{Task: s.taskCard(v, row)}
	cards.Task.Stagings, cards.Task.JiraStatus, cards.Task.JiraPlan = row.Stagings, row.JiraStatus, jiraPlanOf(s.cfg, s.plans, t)
	cards.Task.StagingQA = stagingQALines(s.cfg, t.Repo, qa)
	if v.pr != nil && len(row.Stagings) > 0 { // why no deploy-first line asks yet (deployFirst)
		cards.Task.StagingUnread = v.pr.unread
	}
	switch {
	case s.onQuestions(v): // the task's own questions win the slot
		cards.Question = s.questionCard(v)
	case v.pr != nil && v.pr.calls != nil && v.group == tui.GroupNeedsYou: // its PR's call card
		q := *v.pr.calls
		q.TaskKey, q.Title = TaskKey(t), cmp.Or(q.Title, t.Title)
		cards.Question = &q
	}
	if v.card != nil {
		cards.Ready = s.readyCard(v)
		cards.Bind = tui.ReadyBinding{HeadSHA: v.card.Head, ReportHash: v.card.ReportHash, DiffHash: v.card.DiffHash}
	}
	cards.Past = s.pastCard(v)
	return row, cards, decisions
}

// jiraStatusOf is where task t's Jira issue stands for the screen, from
// its tracking row in rows: nil without a row of its key (before its first
// try); one whose reads all failed carries the last failure alone, with no
// name. An assignee whose last read of your account failed is not known to
// be you, and down (no factory daemon runs) says no read refreshes it.
func jiraStatusOf(rows map[int64]registry.Tracking, t registry.Task, down bool) *tui.FactoryJiraStatus {
	tr, ok := rows[t.ID]
	if !ok || t.JiraKey == "" || tr.JiraKey != t.JiraKey {
		return nil
	}
	return &tui.FactoryJiraStatus{Name: tr.Status, Category: tr.Category, Since: tr.Since, Assigned: tr.Assigned,
		AssignedToYou: tr.AssigneeYou, ReadAt: tr.ReadAt, TriedAt: tr.TriedAt, LastError: tr.LastError, DaemonDown: down,
		YouUnknown: tr.Assigned && !tr.AssigneeYou && strings.HasPrefix(tr.LastError, trackPartCause(jira.PartAccount))}
}

// jiraPlanOf is task t's latest Jira plan for its card (the publish's
// over the start's), nil for none; a plan that waits for its read takes
// its target from the repository's move.
func jiraPlanOf(cfg *config.Config, plans []registry.JiraPlan, t registry.Task) *tui.FactoryJiraPlan {
	var latest *registry.JiraPlan
	for i := range plans {
		if plans[i].TaskID == t.ID {
			latest = &plans[i] // JiraPlans orders a task's plans by milestone
		}
	}
	if latest == nil {
		return nil
	}
	p, r := latest, latest.Result
	out := &tui.FactoryJiraPlan{Milestone: p.Milestone, Mode: cmp.Or(r.Mode, config.JiraShadow), Outcome: r.Outcome, From: r.From, To: r.To,
		Transition: r.Transition, Transitions: slices.Clone(r.Transitions), Cause: r.Cause, Begun: p.Begun, At: r.At}
	if p.Seen != nil {
		out.Moved, out.MovedTo, out.MovedAt, out.MovedBy = p.Seen.Moved, p.Seen.To, p.Seen.At, p.Seen.By
	}
	if repo, ok := cfg.FactoryRepo(t.Repo); ok && out.To == "" {
		move, _ := repo.JiraMove(p.Milestone)
		out.To = move.To
	}
	return out
}

// onQuestions reports whether task v waits on your answers to its
// questions: they hold it, or coding went on the recommended answer of one
// while it works.
func (s *screen) onQuestions(v *taskView) bool {
	return v.group == tui.GroupNeedsYou && owed(v) > 0
}

// questionsWhat is the wait of task v's questions on its row: the task's
// own, or for questions coding went on while it works, provisionalWhat.
func questionsWhat(v *taskView) string {
	if v.onYou == 0 && v.prov > 0 {
		return provisionalWhat(v.prov)
	}
	return v.t.WaitsWhat
}

// blockers are what task v waits on, who first, one each: you, a person,
// an agent, a hold, a copy, magnum; a task that waits on you while one of
// its agents works has both, you first.
func (s *screen) blockers(v *taskView) []tui.WaitsOn {
	t := v.t
	switch {
	case v.pr != nil:
		return []tui.WaitsOn{v.pr.on}
	case t.State == registry.TaskDone:
		return []tui.WaitsOn{{Who: waitNothing, What: "merged " + clock(s.doneAt(t))}}
	case t.State == registry.TaskPublished && waitsOnYou(t): // the tick's own wait on you (a close past the grace)
		return []tui.WaitsOn{{Who: waitsYou, What: t.WaitsWhat, Short: clauseShort(t.WaitsWhat), OnYou: true}}
	case t.State == registry.TaskPublished:
		return []tui.WaitsOn{{Who: "magnum", What: fmt.Sprintf("review of #%d", cmp.Or(v.link.Number, t.PRNumber))}}
	}
	var first tui.WaitsOn
	var held *tui.WaitsOn // the daemon's hold, after an agent at work
	switch {
	case waitsOnYou(t):
		first = s.onYouBlocker(v)
	case v.own != nil:
		first = *v.own
	case t.WaitsWho != "":
		first = tui.WaitsOn{Who: t.WaitsWho, What: t.WaitsWhat, Short: shortWhat(t.WaitsWho, t.WaitsWhat)}
		if t.WaitsWho == waitCopy {
			if key, _ := s.freer(v); key != "" {
				first.Short = "after " + key
			}
		}
	default:
		first, held = s.ownlessBlocker(v)
	}
	out := []tui.WaitsOn{first}
	if !isAgents(first.Who) {
		if a, ok := s.agentBlocker(v, true); ok {
			out = append(out, a)
		}
	}
	if held != nil {
		out = append(out, *held)
	}
	if v.prov > 0 { // a question coding went on: yours first, the task at work after it
		what := provisionalWhat(v.prov)
		you := tui.WaitsOn{Who: waitsYou, What: what, Short: shortWhat(waitsYou, what), OnYou: true,
			Long: fmt.Sprintf("%s · first: %q", what, firstOnYou(v).Text)}
		out = append([]tui.WaitsOn{you}, out...)
	}
	return out
}

// onYouBlocker is the blocker of a task that waits on you: its wait in the
// engine's words, the ready card's files in place of the card's title.
func (s *screen) onYouBlocker(v *taskView) tui.WaitsOn {
	t := v.t
	w := tui.WaitsOn{Who: waitsYou, What: t.WaitsWhat, Short: shortWhat(waitsYou, t.WaitsWhat), OnYou: true}
	switch {
	case v.card != nil:
		added, removed, notIn := fileCounts(v.card.Files)
		w.What = fmt.Sprintf("%s · %s +%d −%d", readyWait, plural(len(v.card.Files), "file"), added, removed)
		w.Short = readyWait
		if notIn > 0 {
			w.Long = fmt.Sprintf("%s, %d not in the plan", w.What, notIn)
		}
	case s.onQuestions(v):
		w.Long = fmt.Sprintf("%s · first: %q", w.What, firstOnYou(v).Text)
	}
	return w
}

// agentBlocker is the blocker of task v's agents: what the working ones do
// (the roles' doings), and how many of its stage's roles are done; for a
// task at an agents stage with none working yet (and not workingOnly), the
// roles still to run. false when no agent is at work.
func (s *screen) agentBlocker(v *taskView, workingOnly bool) (tui.WaitsOn, bool) {
	var doings []string
	add := func(role string) {
		if d := s.doing(role); !slices.Contains(doings, d) {
			doings = append(doings, d)
		}
	}
	for _, x := range v.agents {
		if agentState(x) == "working" {
			add(x.Role)
		}
	}
	st, stage := s.stage(v.t)
	var roles []string
	if stage && st.Type == config.FactoryStageAgents {
		roles = st.Roles
	}
	finished := 0
	for _, r := range roles {
		// A fallback's run stands for its role only on a task Codex never
		// works on, or in an attempt whose events record that the role
		// yielded to Codex's budget (its fallback runs in its place, or it
		// sits out): before a refusal the fallback may be another role of the
		// stage at work beside it (fx-points-codex's fx-points). A role that
		// yielded is no role still to run.
		fb := s.cfg.Factory.CodexFallback[r]
		yielded := v.inPlace[r]
		switch {
		case v.done[r] || ((v.t.CodexNever || yielded) && v.done[fb]):
			finished++
		case yielded:
		case len(doings) == 0 && !workingOnly && v.t.State == registry.TaskActive:
			add(r)
		}
	}
	if len(doings) == 0 {
		return tui.WaitsOn{}, false
	}
	w := tui.WaitsOn{Who: "agent", What: strings.Join(doings, ", ")}
	if len(doings) > 1 {
		w.Who = "agents"
	}
	if len(roles) > 1 && finished > 0 {
		w.Short = w.What
		w.What += fmt.Sprintf(", %d of %d done", finished, len(roles))
	}
	return w, true
}

// ownlessBlocker is the blocker of a live task that names no wait of its own,
// first, and the hold of the daemon that stops its next step to put after it,
// nil for none. A hold that stops every stage (holdBlocker) is the blocker;
// an agent at work stays first, the task works, with the hold after it. With
// no hold: the agents at work and the roles still to run, else the factory's
// own step at its stage (stageBlocker).
func (s *screen) ownlessBlocker(v *taskView) (first tui.WaitsOn, after *tui.WaitsOn) {
	if hold, held := s.holdBlocker(v.t); held {
		if a, ok := s.agentBlocker(v, true); ok {
			return a, &hold
		}
		return hold, nil
	}
	if a, ok := s.agentBlocker(v, false); ok {
		return a, nil
	}
	return s.stageBlocker(v.t), nil
}

// holdBlocker is the hold of the daemon that stops task t's next step as its
// blocker (HoldWait), the reason alone on a narrow screen; false when none
// stops it (StoppingHold).
func (s *screen) holdBlocker(t registry.Task) (tui.WaitsOn, bool) {
	h, ok := StoppingHold(s.holds, t)
	if !ok {
		return tui.WaitsOn{}, false
	}
	who, what := HoldWait(h, s.now)
	return tui.WaitsOn{Who: who, What: what, Short: h.Reason}, true
}

// opensNothing is why o opens nothing on task v, for the screen's message
// line; "" when it opens something: a live agent's pane, or the output the
// factory runs for it (v.follow). The factory's hold that stops the task is
// named first, then its wait (row's first blocker, in the words of its row),
// which is its stage's own step when it names none. It says "nothing runs"
// only where that is so: a hold stops the task, it waits on its stage's own
// step (stageBlocker), or it ended. Any other wait may run where o cannot
// step in (a local review round in magnum's review session, a copy's claim
// before its log exists), so o says only that there is no pane to open.
func (s *screen) opensNothing(v *taskView, row tui.FactoryRow) string {
	if v.pane || v.follow != "" {
		return ""
	}
	if h, ok := StoppingHold(s.holds, v.t); ok {
		if !h.StopsEveryStage() { // a drain: the stages run, but nothing new starts
			who, what := HoldWait(h, s.now)
			return "nothing runs: it waits on " + who + ": " + what
		}
		return fmt.Sprintf("nothing runs: the factory holds every stage (%s since %s)", h.Reason, textx.Clock(h.Since, s.now))
	}
	if len(row.WaitsOn) == 0 {
		return "no pane to open: it waits on nothing"
	}
	w := row.WaitsOn[0]
	switch step := s.stageBlocker(v.t); {
	case w.Who == waitNothing: // a task that ended
		return "nothing runs: " + w.What
	case w.Who == step.Who && w.What == step.What: // its stage's own step: the task names no wait, so none of its work runs
		return "nothing runs: it waits on " + w.Who + ": " + w.What
	case w.Who == "":
		return "no pane to open: it waits on " + w.What
	}
	return "no pane to open: it waits on " + w.Who + ": " + w.What
}

// stageBlocker is what an active task without a wait of its own waits on:
// the factory's own step at its stage (magnum's local review, visual QA's
// server and browser, the push).
func (s *screen) stageBlocker(t registry.Task) tui.WaitsOn {
	st, ok := s.stage(t)
	what := cmp.Or(stageWhat(t.Stage), "starting")
	if ok {
		switch st.Type {
		case config.FactoryStageReview:
			what = "local review"
		case config.FactoryStageQA:
			what = "visual QA"
		case config.FactoryStageEffect:
			what = "pushing the branch and opening the PR"
		case config.FactoryStageDecision:
			what = "drawing the ready card"
		}
	}
	if t.State == registry.TaskQueued {
		what = "queued"
	}
	return tui.WaitsOn{Who: "magnum", What: what}
}

// move is your move on a task that needs you, in your own words and a
// short form: answer its questions, read the diff and push, retry. Its
// PR's call card gives way to its own questions, as on its card.
func (s *screen) move(v *taskView) (long, short string) {
	switch {
	case v.pr != nil && v.pr.move != "" && (v.pr.calls == nil || !s.onQuestions(v)):
		return v.pr.move, v.pr.moveShort
	case s.onQuestions(v) && owed(v) == 1:
		return "answer 1 question", "answer it"
	case s.onQuestions(v):
		return fmt.Sprintf("answer %d questions", owed(v)), "answer them"
	case v.card != nil:
		return "read the diff, then push", "diff, then push"
	case v.retry:
		return "retry", "retry"
	}
	return "see the task card", "task card"
}

// help is the line under the rule while task v's row is selected.
func (s *screen) help(v *taskView, row tui.FactoryRow) string {
	switch {
	case v.pr != nil && v.pr.help != "": // what the fixer left you, every item
		return v.pr.help
	case s.onQuestions(v):
		return fmt.Sprintf("%s · first: %q", questionsWhat(v), firstOnYou(v).Text)
	case v.card != nil:
		_, _, notIn := fileCounts(v.card.Files)
		text := readyWait + ": " + plural(len(v.card.Files), "file")
		if notIn > 0 {
			text += fmt.Sprintf(", %d not in the plan", notIn)
		}
		if n := len(v.card.Flags); n > 0 {
			text += " · " + plural(n, "flag")
		}
		return text
	case v.t.State == registry.TaskQueued && v.t.WaitsWho == waitCopy:
		text := "queued: " + v.t.WaitsWhat
		if key, name := s.freer(v); key != "" && name != "" {
			text += fmt.Sprintf(" · the push of %s frees %s for it", key, name)
		}
		return text
	}
	parts := make([]string, len(row.WaitsOn), len(row.WaitsOn)+1)
	for i, w := range row.WaitsOn {
		parts[i] = blockerWords(w, cmp.Or(w.Long, w.What))
	}
	if v.follow != "" { // what the factory itself runs: o follows its output, and how to come back
		parts = append(parts, followWords(v.follow))
	}
	return strings.Join(parts, " · ")
}

// frees is what frees a queued task that waits for a copy: the push of the
// task at its ready card that holds one, for the oldest queued task (no
// queued task jumps another); a later one starts after the oldest.
func (s *screen) frees(v *taskView) string {
	if first := s.firstQueued(); first != nil && first.ID != v.t.ID {
		return "starts after " + TaskKey(*first)
	}
	if key, _ := s.freer(v); key != "" {
		return "frees when " + key + " is pushed"
	}
	return "frees when a task at work ends"
}

// freer is the task whose push frees a copy for queued task v, and the
// copy's name: the oldest task that waits on you at its ready card, for
// the oldest queued task only.
func (s *screen) freer(v *taskView) (key, copyName string) {
	if first := s.firstQueued(); first == nil || first.ID != v.t.ID {
		return "", ""
	}
	var best *taskView
	for _, x := range s.views {
		if x.card != nil && (best == nil || x.since.Before(best.since)) {
			best = x
		}
	}
	if best == nil {
		return "", ""
	}
	return TaskKey(best.t), cmp.Or(best.card.Copy, best.t.Copy)
}

// firstQueued is the oldest queued task, nil for none.
func (s *screen) firstQueued() *registry.Task {
	for i, t := range s.tasks { // the registry lists them oldest first
		if t.State == registry.TaskQueued {
			return &s.tasks[i]
		}
	}
	return nil
}

// taskCard is task v's task card.
func (s *screen) taskCard(v *taskView, row tui.FactoryRow) tui.TaskCard {
	t := v.t
	c := tui.TaskCard{Key: TaskKey(t), Kind: t.Kind, Title: t.Title, Repo: row.Repo, Branch: cmp.Or(t.RemoteBranch, t.Branch), Copy: t.Copy,
		Started: t.Created, PR: row.GitHub, PRURL: prURL(t, v.link), Issue: t.JiraKey, IssueURL: s.issueURL(t), Retry: v.retry,
		Rate: t.State == registry.TaskPublished || t.State == registry.TaskDone} // + and − rate a task once it is out or merged
	parts := make([]string, 0, len(row.WaitsOn)+len(v.letGo))
	stopHead, stopItems, capped := s.capStop(v)
	for i, w := range row.WaitsOn {
		what := w.What
		if i == 0 && capped && w.OnYou && what == t.WaitsWhat { // a stop at the cap: its findings follow, one a line
			what, c.Findings = stopHead, stopItems
		}
		parts = append(parts, blockerWords(w, what))
		if !w.Since.IsZero() && c.WaitingSince.IsZero() { // the step of the factory's own work: the painter's clock after it
			c.WaitingStep, c.WaitingSince = parts[len(parts)-1], w.Since
		}
	}
	c.Follow = v.follow
	c.OpensNothing = s.opensNothing(v, row)
	// A prompt you let go of may not have reached its agent: its first line
	// is on the WAITING FOR line, which the card always draws.
	for _, role := range slices.Sorted(maps.Keys(v.letGo)) {
		parts = append(parts, "let go: "+v.letGo[role])
	}
	c.WaitingFor = strings.Join(parts, " · ")
	if v.pr != nil {
		c.Links, c.FixNeeds, c.FixReport, c.PRInfo = v.pr.links, v.pr.needs, v.pr.report, v.pr.info
		// fix_start_trouble.go: your moves on failed starts that wait on you
		c.Options = v.pr.options
		if v.pr.card != "" { // who left you how many items; the card lists them
			c.WaitingFor = strings.Join(append([]string{v.pr.card}, parts[1:]...), " · ")
		}
	}
	if v.retry { // at a stop on the writer's declines: A (the local review's, else QA's), and e for that run's report (its shots) first
		dir := s.l.FactoryTaskDir(t.ID)
		if what, head, ok := acceptDeclinedWhat(s.ctx, s.reg, dir, t); ok {
			c.AcceptDeclined, c.AcceptHead = what, head
		} else if run, a, err := qaAcceptable(dir, t); err == nil {
			c.AcceptQA, c.AcceptHead = qaAcceptWhat(dir, run, a), run.Head
			if p := filepath.Join(dir, filepath.FromSlash(run.Dir), qaReportFile); fsx.Exists(p) {
				c.QAReport = p
			}
		}
	}
	c.FinishReview = s.finishAsk(t)
	c.Stack, c.StackOn, c.StackLine, c.StackNo = s.stackCard(t) // screen_stack.go
	c.Stages = s.stages(v, row)
	for _, x := range v.agents {
		c.Agents = append(c.Agents, s.cardAgent(x))
	}
	c.AgentsNote = yieldNote(v.yields)
	c.Report = s.report(t)
	return c
}

// capStop is the stop at the local review's cap that task t waits on you
// for (review-stop.json): the head of its NEEDS YOU line (the count, the
// trend and the verdict) and its findings as the card lists them (capItem);
// ok is false for a task that does not wait on you for it (its wait is not
// the stop's line, nor its product questions whose answers are its go-on),
// and for a stop without findings (another cause, an older build's). The
// head says what decides the stop: your answers when they are its go-on,
// and what runs after them; else, beside its questions still open, that
// they come first and that your retry lifts it after them (stopDecision).
func (s *screen) capStop(v *taskView) (head string, items []string, ok bool) {
	t := v.t
	if t.State != registry.TaskNeedsYou {
		return "", nil, false
	}
	dir := s.l.FactoryTaskDir(t.ID)
	st, found := readReviewStop(dir)
	byAnswers := st.ByAnswers && stopQuestionsWaitRe.MatchString(t.WaitsWhat)
	if !found || st.Head == "" || len(st.Findings) == 0 || st.Fixed || (st.Why != t.WaitsWhat && !byAnswers) {
		return "", nil, false
	}
	for _, i := range st.Findings {
		items = append(items, capItem(i))
	}
	return stopDecision(st, t.WaitsWhat, v.onYou, goOnAfter(dir, st)), items, true
}

// stopDecision is the head of the task card's WAITING FOR line for stop st
// of the local review, what the task waits on (wait), onYou of its
// questions open on you and then what runs after the writer's fix
// (goOnAfter): your answers to its product questions as its go-on ("1
// product question from the local review's last round; your answer is the
// go-on: the writer fixes the findings, then one round that reviews the
// fix, which the round limit ends"); else the stop's own head, after its
// questions to answer first when they are open, and your retry that lifts
// it once they are answered.
func stopDecision(st reviewStop, wait string, onYou int, then string) string {
	switch {
	case st.ByAnswers && wait != st.Why:
		return wait + "; your answer is the go-on: the writer fixes the findings, then " + then
	case st.Asked && onYou > 0:
		return fmt.Sprintf("answer %s first (enter opens them), then the stop: %s; your answers alone do not lift it: after them, "+
			"r lets the writer fix the findings, then %s", plural(onYou, "product question"), st.Head, then)
	case st.Asked:
		return st.Head + "; its product questions are answered: r lets the writer fix the findings, then " + then
	}
	return st.Head
}

// finishAsk is the y/N of the task card's S for task t, which ends its
// local review now (FinishReviewQuestion, naming FinishReviewPlan): "" when
// finish-review refuses the task (FinishReviewRefusal) or its plan cannot
// be read, and no S then.
func (s *screen) finishAsk(t registry.Task) string {
	if FinishReviewRefusal(s.cfg, t) != nil {
		return ""
	}
	plan, err := FinishReviewPlan(s.ctx, s.reg, s.l, t)
	if err != nil {
		return ""
	}
	return FinishReviewQuestion(TaskKey(t), plan)
}

// prURL is the GitHub page of task t's PR, which the screen's b opens: its
// link's (the PR the factory published, or one it adopted), else the
// number the task keeps; "" before it has one.
func prURL(t registry.Task, link registry.PRLink) string {
	n, repo := t.PRNumber, t.Repo
	if link.Number > 0 {
		n, repo = link.Number, cmp.Or(link.Repo, t.Repo)
	}
	if n <= 0 || repo == "" {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, n)
}

// issueURL is the page of task t's Jira issue, which the screen's t opens:
// its key's link by the repository's trackers ([board] trackers, a
// [[repo]]'s or [[watch]]'s first: Config.TrackersFor), as the board links
// a PR's issue (config.Issue); "" for a task of your words, or a key no
// template names.
func (s *screen) issueURL(t registry.Task) string { return IssueURL(s.cfg, t) }

// IssueURL is the page of task t's issue as every screen, the needs file and
// the Slack buttons link it; "" when it has none (issueURL).
func IssueURL(cfg *config.Config, t registry.Task) string {
	if t.JiraKey == "" {
		return ""
	}
	if key, url := config.Issue(t.JiraKey, cfg.TrackersFor(t.Repo)); key == t.JiraKey {
		return url
	}
	return ""
}

// cardAgent is session x on its task's card: named by its role's doing,
// with the role's why, its state, how long it ran and when its pane last
// showed a sign of life. Nothing in 1a records what an agent does at the
// moment, so its Now stays empty.
func (s *screen) cardAgent(x store.Session) tui.CardAgent {
	role, _ := s.role(x.Role)
	a := tui.CardAgent{Name: s.doing(x.Role), Why: role.Why, State: agentState(x), Output: lastSign(x)}
	end := s.now
	if a.State != "working" {
		end = a.Output
		if x.ClosedAt != nil && x.ClosedAt.After(end) {
			end = *x.ClosedAt
		}
	}
	a.For = max(end.Sub(x.StartedAt), 0)
	return a
}

// stages are task v's stages on its card, in its kind's order: done (or
// skipped) before the one it is at, that one working, waiting or failed,
// and the rest to do; a published or done task has them all done. Each
// takes the time between its spans. A stage for one width of plan that was
// skipped names the width that skipped it only when the task's "<stage>
// skipped" event says it was (widthSkipped): a task from before the stage
// existed has none, and its card says only "skipped".
func (s *screen) stages(v *taskView, row tui.FactoryRow) []tui.CardStage {
	t := v.t
	kind := s.cfg.Factory.Kinds[t.Kind]
	var skips map[string]bool // read once, at the first skipped stage for a width
	at := stageIndex(kind, t.Stage)
	ended := t.State == registry.TaskPublished || t.State == registry.TaskDone
	entered, left := map[string]time.Time{}, map[string]time.Time{}
	prev := ""
	for _, sp := range v.spans {
		if sp.Stage != prev {
			if prev != "" {
				left[prev] = sp.At
			}
			entered[sp.Stage] = sp.At
			delete(left, sp.Stage)
		}
		prev = sp.Stage
	}
	out := make([]tui.CardStage, 0, len(kind.Stages))
	for i, st := range kind.Stages {
		cs := tui.CardStage{Name: stageWhat(st.Name)}
		in, out2 := entered[st.Name], left[st.Name]
		switch {
		case ended || (at >= 0 && i < at):
			cs.State, cs.Proof, cs.Finished = "done", stageProof(st), out2
			if st.Type == config.FactoryStageDecision && s.pushedByRule(t.ID) { // ready_rule.go: no y of yours pushed it
				cs.Proof = rulePushedWords
			}
			if st.Type == config.FactoryStageAgents && !v.tried[st.Name] {
				cs.State, cs.Proof, cs.Finished = "skipped", "skipped", time.Time{}
				if st.When != "" && skips == nil {
					skips = s.widthSkipped(t)
				}
				switch {
				case !skips[st.Name]:
				case st.When == config.FactoryWhenWide:
					cs.Proof = "skipped: the plan is narrow"
				case st.When == config.FactoryWhenNarrow:
					cs.Proof = "skipped: the plan is wide"
				}
			}
			if st.Type == config.FactoryStageQA {
				cs.State, cs.Proof = s.qaStageDone(t, cs.State, cs.Proof)
				if cs.State == "skipped" {
					cs.Finished = time.Time{}
				}
			}
			if !in.IsZero() && !out2.IsZero() {
				cs.Took = out2.Sub(in)
			}
		case i == at:
			cs.State = "working"
			switch {
			case t.State == registry.TaskNeedsYou && (st.Type == config.FactoryStageGate || st.Type == config.FactoryStageDecision):
				cs.State = "waiting"
			case t.State == registry.TaskNeedsYou:
				cs.State = "failed"
			case t.State != registry.TaskActive || (len(row.WaitsOn) > 0 && !isAgents(row.WaitsOn[0].Who) && row.WaitsOn[0].Who != "magnum"):
				cs.State = "waiting"
			}
			if len(row.WaitsOn) > 0 {
				cs.Proof = blockerWords(row.WaitsOn[0], row.WaitsOn[0].What)
			}
			if !in.IsZero() {
				cs.Took = s.now.Sub(in)
			}
		default:
			cs.State = "todo"
		}
		out = append(out, cs)
	}
	return out
}

// qaStageDone is the state and proof of task t's qa stage once done (state
// and proof as stageProof has them): the card's own line of the run that
// passed when it was no plain clean (not needed, a defect you accepted, a
// state not reached), and skipped with no summary: for a repository without
// [factory.repo.qa], or one whose task ran no QA (it passed the stage
// before the repository had it).
func (s *screen) qaStageDone(t registry.Task, state, proof string) (string, string) {
	res, ok := readQASummary(s.l.FactoryTaskDir(t.ID))
	line := qaCardLine(res)
	switch {
	case ok && line != "" && !strings.HasPrefix(line, "clean: "):
		return state, line
	case ok && line != "":
		return state, proof
	}
	if repo, has := s.cfg.FactoryRepo(t.Repo); has && repo.QA != nil {
		return "skipped", "skipped: no QA ran"
	}
	return "skipped", "skipped: " + qaNoBlockWhy
}

// rulePushedWords say on the screen that your standing rule pushed a
// task's card, not your y: its ready stage's proof and the away digest's
// line.
const rulePushedWords = "pushed by your standing rule"

// pushedByRule reports whether task id's newest push decision is one your
// standing rule took (registry.Decision.ByRule); false when the registry
// cannot say.
func (s *screen) pushedByRule(id int64) bool {
	if s.reg == nil {
		return false
	}
	ds, err := s.reg.Decisions(s.ctx, id)
	if err != nil {
		return false
	}
	for _, d := range slices.Backward(ds) {
		if d.Kind == config.FactoryDecisionReadyPush && d.Choice == ChoicePush {
			return d.ByRule()
		}
	}
	return false
}

// stageProof says what made a stage done, in words.
func stageProof(st config.FactoryStage) string {
	switch st.Type {
	case config.FactoryStageGate:
		if st.Gate == config.FactoryGateReproduced {
			return "the bug reproduced"
		}
		return "no question open"
	case config.FactoryStageDecision:
		return "you pushed"
	}
	switch st.End {
	case config.FactoryEndFindings:
		return "the findings are written"
	case config.FactoryEndReport:
		return "the report and its questions are written"
	case config.FactoryEndCritic:
		return "the critic read the plan"
	case config.FactoryEndProof:
		return "the change and the factory's proof hold"
	case config.FactoryEndClean:
		return "the local review ended clean"
	case config.FactoryEndQA:
		return "QA found nothing that blocks"
	case config.FactoryEndPRBody:
		return "the PR body is drafted"
	case config.FactoryEndPR:
		return "the PR is open"
	}
	return ""
}

// report are the REPORT lines of task t's card: report.md's cause, proof
// and plan, each its first line behind its label.
func (s *screen) report(t registry.Task) []string {
	r, _, err := readReport(s.l.FactoryTaskDir(t.ID))
	if err != nil {
		return nil
	}
	var out []string
	for _, sec := range []string{"cause", sectionProof, "plan"} {
		if line := firstItem(r.sections[sec]); line != "" {
			out = append(out, sec+" "+line)
		}
	}
	return out
}

// questionCard is the question card of task v: its newest revision's
// questions, each with its options, the factory's recommendation and why,
// and your own words last; the answers the factory has, and a question
// asked of someone with whom and the comment drafted for them.
func (s *screen) questionCard(v *taskView) *tui.QuestionCard {
	t := v.t
	c := &tui.QuestionCard{TaskKey: TaskKey(t), Title: t.Title, Kind: t.Kind, Revision: t.QuestionRev, Needless: true, After: s.questionsAfter(t)}
	turns, _ := readRecommends(s.l.FactoryTaskDir(t.ID)) // the recommendations a role forms (recommend.go); unread, none
	for _, q := range v.all {
		if c.Asked.IsZero() || q.Asked.Before(c.Asked) {
			c.Asked = q.Asked
		}
		cq := tui.CardQuestion{Text: q.Text, Context: q.Context, Example: q.Example, Recommended: q.Recommended, Why: q.Why}
		if turn, ok := recommendTurnOf(turns, QuestionKey(q.Text)); ok && q.State == registry.QuestionOpen && q.Recommended < 0 {
			switch {
			case turn.Ended.IsZero():
				cq.Forming = turn.Role + ", up to " + recommendBoundWords
			case turn.Outcome != recommendFormed && !turn.gave(QuestionKey(q.Text)): // the bound, a failure, off; the role's reason stays
				cq.Why = turn.Why
			}
		}
		if _, went := v.provs[QuestionKey(q.Text)]; went && q.State == registry.QuestionOpen { // the mark of spec 08
			cq.Why = strings.TrimSpace(q.Why + " (" + provisionalMark + "; another answer of yours goes to the writer)")
		}
		for _, o := range q.Options {
			cq.Options = append(cq.Options, tui.CardOption{Label: o.Label, Means: o.Means})
		}
		// The ask: of whom it was asked already, else of the ticket's
		// reporter (a task of your words, or a ticket with none, has none).
		a, asked := v.asks[QuestionKey(q.Text)]
		switch who := cleanReporter(a.Login); {
		case asked && q.State == registry.QuestionOpen && who != "":
			cq.Options = append(cq.Options, askOption(who))
			cq.Answer, cq.Asks, cq.Comment = "ask "+who+" in Jira", who, s.comment(t, q, a)
		case v.reporter != "":
			cq.Options = append(cq.Options, askOption(v.reporter))
		}
		cq.Options = append(cq.Options, tui.CardOption{Label: ownAnswer, Own: true})
		if q.State == registry.QuestionAnswered {
			cq.Answer, cq.AnsweredAt, cq.TookRecommendation = q.Answer, q.Answered, q.TookRecommendation
		}
		if q.FromPast() { // the answerer's, from your past answers: its source, and o overrides it
			cq.Past, cq.Revision, cq.Index = pastSource(q, v.cites[q.CiteID]), q.Revision, q.Index
		}
		c.Questions = append(c.Questions, cq)
	}
	c.AsOf = c.Asked
	return c
}

// pastCard is the card of task v's answers the answerer gave from your
// past answers that stand, in any revision, for your override (the ready
// card's o opens it): each with its options, its answer and its source;
// nil for none.
func (s *screen) pastCard(v *taskView) *tui.QuestionCard {
	if len(v.past) == 0 {
		return nil
	}
	t := v.t
	c := &tui.QuestionCard{TaskKey: TaskKey(t), Title: t.Title, Kind: t.Kind, Override: true}
	for _, q := range v.past {
		cq := tui.CardQuestion{Text: q.Text, Context: q.Context, Example: q.Example, Recommended: q.Recommended, Why: q.Why, Answer: q.Answer,
			AnsweredAt: q.Answered, TookRecommendation: q.TookRecommendation, Past: pastSource(q, v.cites[q.CiteID]), Revision: q.Revision,
			Index: q.Index}
		for _, o := range q.Options {
			cq.Options = append(cq.Options, tui.CardOption{Label: o.Label, Means: o.Means})
		}
		cq.Options = append(cq.Options, tui.CardOption{Label: ownAnswer, Own: true})
		c.Questions = append(c.Questions, cq)
	}
	return c
}

// pastLines are the ready card's ANSWERED FOR YOU lines of task v: each
// answer the answerer gave from your past answers that stands, its question
// by place, the answer and its source.
func pastLines(v *taskView) []string {
	var out []string
	for _, q := range v.past {
		out = append(out, fmt.Sprintf("question %d of revision %d, %s: %s, %s", q.Index+1, q.Revision, q.RaisedBy,
			strings.TrimSpace(q.Answer), pastSource(q, v.cites[q.CiteID])))
	}
	return out
}

// questionsAfter is what goes on once task t's questions are answered, as
// the question card's header names it, from the stage the task is at: at a
// gate the next stage that is no gate starts ("coding starts"), the local
// review goes on ("the local review goes on"), and any other stage goes on
// ("coding goes on"); "" for a stage the config does not name.
func (s *screen) questionsAfter(t registry.Task) string {
	kind := s.cfg.Factory.Kinds[t.Kind]
	i := stageIndex(kind, t.Stage)
	if i < 0 {
		return ""
	}
	switch st := kind.Stages[i]; st.Type {
	case config.FactoryStageGate:
		for _, next := range kind.Stages[i+1:] {
			if next.Type != config.FactoryStageGate {
				return stageWhat(next.Name) + " starts"
			}
		}
		return "the task goes on"
	case config.FactoryStageReview:
		return "the local review goes on"
	default:
		return stageWhat(st.Name) + " goes on"
	}
}

// askOption is the question card's option that asks who in Jira instead
// of answering (the daemon drafts the comment).
func askOption(who string) tui.CardOption {
	return tui.CardOption{Label: "Ask " + who + " in Jira (the task waits)", Send: askPrefix + who}
}

// comment is the comment drafted for whom question q of task t was asked
// of: its file in the task's directory, else the template's draft.
func (s *screen) comment(t registry.Task, q registry.Question, a ask) string {
	if a.Comment != "" && filepath.Base(a.Comment) == a.Comment {
		if b, err := os.ReadFile(filepath.Join(s.l.FactoryTaskDir(t.ID), a.Comment)); err == nil {
			return strings.TrimRight(string(b), "\n")
		}
	}
	return strings.TrimRight(draftComment(t, q, a.Login), "\n")
}

// readyCard is the ready card of task v as the factory drew it, titled as the
// PR will be (the card's title: the task's laid out by title_format), with the
// QA run that passed at its head, its QA line, the after side's shots and
// the run's report (summary.md, which e opens) of a walk, and QA's notes
// and what you accepted under KNOWN.
func (s *screen) readyCard(v *taskView) *tui.ReadyCard {
	t, card := v.t, v.card
	c := &tui.ReadyCard{TaskKey: TaskKey(t), Title: cmp.Or(card.Title, t.Title), Kind: t.Kind, Branch: cmp.Or(card.Remote, card.Branch, t.Branch),
		Waited: max(s.now.Sub(v.since), 0), Flags: card.Flags, Leftovers: knownLines(card.Review, false), Copy: card.Copy,
		FixedAfter: fixedAfterLines(card.Review, false)}
	if known, err := knownDefectsOf(s.ctx, s.reg, t.ID, card.Review); err == nil { // unread: the key is not offered
		c.Known = len(known)
	}
	for _, f := range card.Files {
		c.Files = append(c.Files, tui.CardFile{Path: f.Path, Added: f.Added, Removed: f.Removed, InPlan: f.InPlan, Flagged: f.Flagged})
		c.Unread = append(c.Unread, f.Path) // in the card's order: the flagged ones first
	}
	dir := s.l.FactoryTaskDir(t.ID)
	if r, _, err := readReport(dir); err == nil {
		c.Cause, c.Fix, c.Proof = firstItem(r.sections["cause"]), firstItem(r.sections["plan"]), firstItem(r.sections[sectionProof])
		for _, l := range items(r.sections["doubts"]) {
			if !strings.EqualFold(l, "none") {
				c.Doubts = append(c.Doubts, l)
			}
		}
	}
	if p, ok := readProof(dir); ok && p.Holds(card.Head) {
		c.Proof = proofWords(p)
	}
	if c.Frees = card.Copy; c.Frees != "" {
		if next := NextQueued(s.tasks); next != "" {
			c.Frees += "; " + next + " starts in it"
		}
	}
	if q := card.QA; q != nil {
		c.QA = qaCardLine(*q)
		if q.Walked && q.Pages > 0 {
			c.Screenshots, c.ScreenshotsNote = q.Shots, qaShotsSide
			if p := filepath.Join(dir, filepath.FromSlash(q.Dir), qaReportFile); q.Dir == qaRunDir(q.Run, q.Head) && fsx.Exists(p) {
				c.QAReport, c.ScreenshotsNote = p, qaShotsNote
			}
		}
		c.Leftovers = append(c.Leftovers, qaKnownLines(*q)...)
	}
	c.Failed = failedChecksOf(s.ctx, s.reg, t.ID, card.Head)
	c.PastAnswers = pastLines(v)
	c.Flags, c.NoPush = ReadyFlags(s.l, s.cfg, s.tasks, t, *card) // screen_stack.go: the stack's line first, and why no push
	choice, why := readyRecommendation(*card, c.Failed)
	c.Recommended, c.Why = slices.Index(readyChoices, choice), why
	// ready_rule.go: the rule's words on the push's y/N, and a config.toml that differs from the running daemon's key
	c.RulePush = strings.Join(slices.DeleteFunc([]string{RuleWords(s.ctx, s.reg, s.l, s.rule, t, *card, c.NoPush), s.rulePending},
		func(w string) bool { return w == "" }), "; ")
	return c
}

// noPushOf is why the ready card does not offer push ("" when it does):
// the change conflicts with the base.
func noPushOf(card ReadyCardFile) string {
	for _, f := range card.Flags {
		if strings.HasPrefix(f, conflictsFlag) {
			return "the base conflicts: the writer merges it first"
		}
	}
	return ""
}

// readyRecommendation is the choice the ready card recommends (one of
// readyChoices) and why, from what it shows: card, and the checks the
// factory ran itself that failed at its head (failed). A push's why starts
// with the check of a base merge the review summary carries, when there is
// one ("base merged cleanly: no review round", or the narrow round and its
// files: BaseMerge.cardWords), and the range of QA's fix its loop reviewed
// alone (FixRange.cardWords).
func readyRecommendation(card ReadyCardFile, failed []string) (choice, why string) {
	choice, why = readyWhy(card, failed)
	if choice != ChoicePush {
		return choice, why
	}
	for _, w := range []string{card.Review.FixRange.cardWords(), card.Review.BaseMerge.cardWords()} {
		if w != "" {
			why = w + "; " + why
		}
	}
	return choice, why
}

// readyWhy is readyRecommendation without the base merge's words.
func readyWhy(card ReadyCardFile, failed []string) (choice, why string) {
	rev := card.Review
	switch {
	case noPushOf(card) != "":
		return ChoiceSendBack, "the change conflicts with the base: send it back, and the writer merges the base first"
	case len(failed) > 0:
		return ChoiceSendBack, "a check failed at this head: send it back to fix it"
	case rev.Exit == registry.ExitOscillation:
		return ChoicePush, fmt.Sprintf("the local review went back and forth after %s: read KNOWN, then push", reviewRounds(rev))
	case rev.Exit == exitCapFixed:
		return ChoicePush, fmt.Sprintf("the local review reached its cap after %s; the writer fixed %s of its last round, which no round "+
			"reviewed (FIXED AFTER), and the factory's proof holds at %s%s", reviewRounds(rev), plural(len(rev.FixedAfter), "finding"),
			short(card.Head), qaWhy(card.QA))
	case rev.Exit == exitRoundLimit:
		return ChoicePush, fmt.Sprintf("the local review ended %s with %s still open, unfixed (KNOWN): read them, then push; "+
			"the factory's proof holds at %s%s", limitWords(rev.Limit, rev.TaskRounds), plural(len(rev.Leftovers), "finding"),
			short(card.Head), qaWhy(card.QA))
	case rev.Exit == exitByYou:
		fixed := ""
		if len(rev.FixedAfter) > 0 {
			fixed = fmt.Sprintf("; the writer fixed %s of its last round, which no round reviewed (FIXED AFTER)", plural(len(rev.FixedAfter), "finding"))
		}
		return ChoicePush, fmt.Sprintf("the local review was ended by you after %s with %s still open, unfixed (KNOWN)%s: read them, then push; "+
			"the factory's proof holds at %s%s", plural(max(rev.TaskRounds, rev.Rounds, 1), "round"), plural(len(rev.Leftovers), "finding"), fixed,
			short(card.Head), qaWhy(card.QA))
	}
	return ChoicePush, fmt.Sprintf("the local review ended clean after %s and the factory's proof holds at %s%s",
		reviewRounds(rev), short(card.Head), qaWhy(card.QA))
}

// ReadyRecommendation is the choice task t's ready card recommends (push,
// send_back) and why, as the screen's card says it once you read the diff
// and `magnum factory decide` prints it: from card and the checks the
// factory ran itself at its head, read from reg (a registry that cannot be
// read counts none failed).
func ReadyRecommendation(ctx context.Context, reg *registry.Registry, t registry.Task, card ReadyCardFile) (choice, why string) {
	return readyRecommendation(card, failedChecksOf(ctx, reg, t.ID, card.Head))
}

// reviewRounds is the local review's rounds for the ready card ("2
// rounds"), with its second opinion's round and judge when it ran one.
func reviewRounds(rev ReviewSummary) string {
	s := plural(max(rev.Rounds, 1), "round")
	if rev.SecondJudge != "" {
		s += fmt.Sprintf(" (round %d a second opinion by %s)", rev.SecondRound, rev.SecondJudge)
	}
	return s
}

// failedChecksOf are the checks the factory ran itself on task id at head
// that failed in their newest run, one each ("lint: failed, exit 1"); a
// registry that cannot be read counts none failed, as the screen reads it
// (your standing rule reads failedChecksRead, which fails closed).
func failedChecksOf(ctx context.Context, reg *registry.Registry, id int64, head string) []string {
	out, _ := failedChecksRead(ctx, reg, id, head)
	return out
}

// taskChecks reads task id's checks from reg (Registry.Checks; a test's
// seam for a read that fails).
var taskChecks = func(ctx context.Context, reg *registry.Registry, id int64) ([]registry.Check, error) {
	return reg.Checks(ctx, id)
}

// failedChecksRead is failedChecksOf with the error of a read of the
// registry's checks that failed, which leaves nothing known.
func failedChecksRead(ctx context.Context, reg *registry.Registry, id int64, head string) ([]string, error) {
	if reg == nil || head == "" {
		return nil, nil
	}
	cs, err := taskChecks(ctx, reg, id)
	if err != nil {
		return nil, err
	}
	newest := map[string]registry.Check{}
	var kinds []string
	for _, c := range cs {
		if c.HeadSHA != head || c.Source != "factory" {
			continue
		}
		if _, ok := newest[c.Kind]; !ok {
			kinds = append(kinds, c.Kind)
		}
		newest[c.Kind] = c
	}
	var out []string
	for _, k := range kinds {
		if c := newest[k]; c.Result == registry.CheckFail {
			out = append(out, fmt.Sprintf("%s: failed, exit %d", k, c.Exit))
		}
	}
	return out, nil
}

// digest is what finished while you were away (more than awayAfter since
// lastSeen; none with no time seen): the tasks done or published since,
// newest first, and the chip with how long you were away and what came to
// need you meanwhile (rows). nil when nothing finished.
func (s *screen) digest(lastSeen time.Time, rows []tui.FactoryRow) (*tui.Digest, error) {
	if !s.away(lastSeen) {
		return nil, nil
	}
	type finished struct {
		at   time.Time
		line string
	}
	var fs []finished
	for _, t := range s.tasks {
		name := strings.TrimSpace(TaskKey(t) + " " + t.Title)
		switch t.State {
		case registry.TaskDone:
			if at := s.doneAt(t); at.After(lastSeen) {
				fs = append(fs, finished{at, name + " · merged " + clock(at)})
			}
		case registry.TaskPublished:
			l, err := s.reg.LinkedPR(s.ctx, t.ID)
			if err != nil && !errors.Is(err, registry.ErrNotFound) {
				return nil, err
			}
			if at := cmp.Or(l.Opened, t.Updated); at.After(lastSeen) {
				who := "you pushed"
				if s.pushedByRule(t.ID) { // ready_rule.go: no y of yours pushed it
					who = rulePushedWords
				}
				fs = append(fs, finished{at, fmt.Sprintf("%s · %s %s, PR #%d", name, who, clock(at), cmp.Or(l.Number, t.PRNumber))})
			}
		}
	}
	if len(fs) == 0 {
		return nil, nil
	}
	slices.SortStableFunc(fs, func(a, b finished) int { return b.at.Compare(a.at) })
	d := &tui.Digest{Since: lastSeen}
	for _, f := range fs {
		d.Done = append(d.Done, f.line)
	}
	fresh := 0
	for _, r := range rows {
		if r.Group == tui.GroupNeedsYou && r.Since.After(lastSeen) {
			fresh++
		}
	}
	d.Chip = fmt.Sprintf("away %s: %d done", awayWords(s.now.Sub(lastSeen)), len(fs))
	if fresh > 0 {
		d.Chip += fmt.Sprintf(", %d new for you", fresh)
	}
	return d, nil
}

// away reports whether you were away long enough for a digest: more than
// awayAfter since lastSeen (zero: never seen, no digest).
func (s *screen) away(lastSeen time.Time) bool {
	return !lastSeen.IsZero() && s.now.Sub(lastSeen) > awayAfter
}

// next is what you do next when nothing waits on you: the next decision of
// the oldest task at work, once its stage ends.
func (s *screen) next(rows []tui.FactoryRow) string {
	if slices.ContainsFunc(rows, func(r tui.FactoryRow) bool { return r.Group == tui.GroupNeedsYou }) {
		return ""
	}
	for _, v := range s.views {
		t := v.t
		kind := s.cfg.Factory.Kinds[t.Kind]
		at := stageIndex(kind, t.Stage)
		if t.State != registry.TaskActive || at < 0 {
			continue
		}
		for _, st := range kind.Stages[at+1:] {
			switch {
			case st.Type == config.FactoryStageGate && st.Gate == config.FactoryGateNoOpenQuestions:
				return fmt.Sprintf("%s's questions or its diff, once its %s ends.", TaskKey(t), stageWhat(t.Stage))
			case st.Type == config.FactoryStageDecision:
				return fmt.Sprintf("%s's diff, once its %s ends.", TaskKey(t), stageWhat(t.Stage))
			}
		}
	}
	return ""
}

// flash is the news of the status rule: the daemon's answer to the newest
// request of yours (flashKinds) it answered within flashFor, read typed
// from the requests: one it carried out in its own words ("14:02 started
// PR-12345 as task 3: ..."), one it refused, late or not, as such, failed
// true ("14:05 retry refused: PR-12345 is active"); a request the CLI
// withdrew itself, no daemon answering its wake-up, failed and was refused
// by nobody; one the daemon let expire (Expired) expired, refused by nobody
// either, expired true ("14:05 retry expired after 31m: nothing ran it"). A
// plan's answer is no news (LastEnded leaves it out): it did nothing, and
// its row says what became of the plan.
func (s *screen) flash() (text string, failed, expired bool, err error) {
	if s.reg == nil {
		return "", false, false, nil
	}
	q, ok, err := s.reg.LastEnded(s.ctx, s.now.Add(-flashFor), flashKinds...)
	if err != nil || !ok {
		return "", false, false, err
	}
	noun := cmp.Or(flashNouns[q.Kind], strings.ReplaceAll(q.Kind, "_", " "))
	switch {
	case q.State != registry.RequestFailed:
		return clock(q.Handled) + " " + textx.FirstLine(q.Result), false, false, nil
	case Expired(q.Result):
		return clock(q.Handled) + " " + noun + " " + textx.FirstLine(strings.TrimSpace(q.Result)) + ": nothing ran it", false, true, nil
	}
	word := "refused"
	if strings.TrimSpace(q.Result) == WithdrawnResult {
		word = "failed"
	}
	return clock(q.Handled) + " " + noun + " " + word + ": " + textx.FirstLine(q.Result), true, false, nil
}

// WithdrawnResult is the answer the CLI fails a request of the factory's
// with itself when no factory daemon answered its wake-up: nothing ran it,
// and no daemon refused it.
const WithdrawnResult = "no factory daemon answered, so nothing runs it"

// flashNouns are the status rule's names of the requests it says were
// refused, where the kind's own name reads poorly.
var flashNouns = map[string]string{ReqStop: "drop", ReqLetGo: "let go", ReqRate: "rating", ReqFinishReview: "review end", ReqCodexNever: "Codex mark",
	ReqAnswer: "answers", ReqDecide: "decision", ReqFixOff: "fix off", ReqFixOn: "fix on", ReqFixDone: "done mark",
	ReqFixDecide: "replies", ReqFixCI: "CI fix", ReqMergeParent: "parent merge", ReqFixStop: "fix stop", ReqHandoff: "hand-off"}

// alerts are the alert events and their delivery's (each toast, hold and
// drop, alertKinds), newest first.
func (s *screen) alerts() ([]tui.FactoryAlert, error) {
	if s.reg == nil {
		return nil, nil
	}
	evs, err := s.reg.RecentEvents(s.ctx, alertsShown, alertKinds...)
	if err != nil {
		return nil, err
	}
	out := make([]tui.FactoryAlert, 0, len(evs))
	for _, ev := range evs {
		out = append(out, tui.FactoryAlert{At: ev.At, Text: ev.Text})
	}
	return out, nil
}

// repos are the repositories home is of, which its title names: the
// configured ones, in the config's order; without any, the tasks'.
func (s *screen) repos() []string {
	var out []string
	add := func(full string) {
		if full != "" && !slices.ContainsFunc(out, func(r string) bool { return strings.EqualFold(r, full) }) {
			out = append(out, full)
		}
	}
	for _, r := range s.cfg.Factory.Repos {
		add(r.Repo)
	}
	if len(out) == 0 {
		for _, t := range s.tasks {
			add(t.Repo)
		}
	}
	return out
}

// blockingLines are the blocker lines of the holds of the machine in force,
// as the daemon last saved them (ReadHolds): short, and with the reason
// for a wide screen. A repository's infrastructure hold names the
// repository; a service's that is down past its grace names the service and
// the fix, and its line at now names since when and what waits (services.go);
// within the grace it is held, and says so with its reason and since when.
func blockingLines(hs []Hold, now time.Time) (short, long []string) {
	for _, h := range hs {
		if h.Kind == HoldPause || h.Kind == HoldReboot {
			continue // the daemons' own lines say them (magnum's screen data: cli's controlLines)
		}
		if h.Service.Valid() {
			if line := h.ServiceLine(now); line != "" {
				short = append(short, h.Service.Kind+" down: start it in your database app")
				long = append(long, line)
				continue
			}
			_, what := HoldWait(h, now)
			short, long = append(short, "held: "+h.Reason), append(long, "held: "+what)
			continue
		}
		line := cmp.Or(holdWords[h.Kind], h.Kind+": stages wait")
		if h.Label() != h.Kind { // the factory's panes off herdr: no herdr word
			line = h.Label() + " down: every stage waits"
		}
		if h.Repo != "" { // a repository's copies: its tasks wait for one, the others go on
			line = h.Kind + " down: " + h.Repo + "'s tasks wait for a copy"
		}
		short = append(short, line)
		long = append(long, line+" ("+h.Reason+")")
	}
	return short, long
}

// stage is task t's current stage of its kind.
func (s *screen) stage(t registry.Task) (config.FactoryStage, bool) {
	kind := s.cfg.Factory.Kinds[t.Kind]
	if i := stageIndex(kind, t.Stage); i >= 0 {
		return kind.Stages[i], true
	}
	return config.FactoryStage{}, false
}

// role is the [[factory.role]] named name.
func (s *screen) role(name string) (config.Role, bool) {
	i := slices.IndexFunc(s.cfg.Factory.Roles, func(r config.Role) bool { return r.Name == name })
	if i < 0 {
		return config.Role{}, false
	}
	return s.cfg.Factory.Roles[i], true
}

// doing is what role name's agent does, as the screen names it ("finding
// the cause"); a role the config no longer has is its name.
func (s *screen) doing(name string) string {
	r, _ := s.role(name)
	return cmp.Or(r.Doing, name)
}

// agentState is how session x is doing, as the agents view says it:
// working, waits on you (its pane asks something), done (idle or closed),
// parked or lost.
func agentState(x store.Session) string {
	switch x.State {
	case store.SessionParked:
		return "parked"
	case store.SessionLost:
		return "lost"
	case store.SessionStarting, store.SessionLive:
		switch store.Deref(x.AgentStatus) {
		case "working":
			return "working"
		case "blocked":
			return tui.AgentWaitsOnYou
		}
	}
	return "done"
}

// working counts the sessions at work.
func working(ss []store.Session) int {
	n := 0
	for _, x := range ss {
		if agentState(x) == "working" {
			n++
		}
	}
	return n
}

// lastSign is the newest sign of life of session x: its start, its agent's
// last change of state, its last prompt.
func lastSign(x store.Session) time.Time {
	at := x.StartedAt
	for _, t := range []*time.Time{x.AgentStatusAt, x.LastPromptAt} {
		if t != nil && t.After(at) {
			at = *t
		}
	}
	return at
}

// isAgents reports whether a blocker is the task's agents.
func isAgents(who string) bool { return who == "agent" || who == "agents" }

// shortWhat is a wait's short form for a narrow screen ("" when it is
// short already): a count of questions ("1 product question" for a stop's),
// "full" for the disk or the memory, else the wait up to its reason.
func shortWhat(who, what string) string {
	switch {
	case who == waitMemory || who == HoldDisk:
		return "full"
	case stopQuestionsWaitRe.MatchString(what):
		return strings.TrimSuffix(what, stopQuestionsFrom)
	case questionsWaitRe.MatchString(what) && !strings.HasSuffix(what, " in Jira"):
		f := strings.Fields(what)
		return f[0] + " " + f[1]
	}
	if i := strings.IndexAny(what, "(:"); i > 0 {
		return strings.TrimRight(what[:i], " ")
	}
	return ""
}

// firstOnYou is the first open question of task v that waits on you.
func firstOnYou(v *taskView) registry.Question {
	for _, q := range v.open {
		if _, asked := v.asks[QuestionKey(q.Text)]; !asked {
			return q
		}
	}
	return registry.Question{}
}

// fileCounts are the lines a card's files add and remove, and how many the
// plan did not name.
func fileCounts(fs []CardFile) (added, removed, notInPlan int) {
	for _, f := range fs {
		added, removed = added+f.Added, removed+f.Removed
		if !f.InPlan {
			notInPlan++
		}
	}
	return added, removed, notInPlan
}

// readProof reads the factory's proof in the task directory dir.
func readProof(dir string) (Proof, bool) {
	var p Proof
	b, err := os.ReadFile(filepath.Join(dir, factoryProofFile))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return p, false
	}
	return p, true
}

// proofWords is the PROOF row of a proof that holds: its spec files, red
// on the base and green at the head (a kind whose proof is green: green at
// the head).
func proofWords(p Proof) string {
	specs := plural(len(p.Specs), "spec file")
	if len(p.Specs) > 0 {
		specs += " (" + strings.Join(p.Specs, ", ") + ")"
	}
	if p.Base.Command != "" {
		return specs + ": red before, green after"
	}
	return specs + ": green at the head"
}

// items are a report section's lines, each without its list mark.
func items(section string) []string {
	var out []string
	for l := range strings.SplitSeq(section, "\n") {
		l = strings.TrimSpace(l)
		for _, mark := range []string{"- ", "* ", "+ "} {
			l = strings.TrimPrefix(l, mark)
		}
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// firstItem is a report section's first line ("" for none).
func firstItem(section string) string {
	if l := items(section); len(l) > 0 {
		return l[0]
	}
	return ""
}

// sameDay reports whether a and b are on the same local day.
func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Local().Date()
	by, bm, bd := b.Local().Date()
	return ay == by && am == bm && ad == bd
}

// clock is a time as the screen says it ("09:40").
func clock(t time.Time) string { return t.Local().Format("15:04") }

// awayWords is an absence in the digest's chip: whole hours from two hours
// ("14h"), else hours and minutes ("1h20m").
func awayWords(d time.Duration) string {
	if d >= 2*time.Hour {
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return shortAge(d)
}
