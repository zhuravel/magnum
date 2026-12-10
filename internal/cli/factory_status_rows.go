package cli

// `magnum factory status --json`'s rows: the rows of the factory screen's
// home, in its order, for a reader that shows the factory without the
// screen (a Herdr panel polls it). They come from the very read the screen
// makes (factory.ScreenData over the factory's registry, its agents store,
// the tasks' directories and magnum's registry, read only), with no call of
// GitHub or Jira, and in the screen's words, cleaned as its painter draws
// them (tui.HomeRows).

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// factoryStatusMagnum is magnum's registry as the rows read it
// (factory.NewMagnum); tests replace it.
var factoryStatusMagnum = factory.NewMagnum

// factoryRowJSON is one row of the screen's home. A field without a value
// is left out: a row of your own PR has no task_id, a row without a PR no
// PR, CI, findings or approvals, and at_work is written only when true.
type factoryRowJSON struct {
	// Group is the row's group (tui.FactoryGroup.Word): needs_you,
	// waits_on_others, left_alone or done_today; Mark its mark
	// (tui.FactoryMark.Word): needs_you, working, waits or done. AtWork says
	// an agent works on it (the mark working).
	Group  string `json:"group"`
	Mark   string `json:"mark"`
	AtWork bool   `json:"at_work,omitempty"`
	// TaskID is the task's id, none for a row of your own PR.
	TaskID   int64  `json:"task_id,omitempty"`
	Key      string `json:"key,omitempty"`
	Title    string `json:"title,omitempty"`
	Repo     string `json:"repo,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`
	PRURL    string `json:"pr_url,omitempty"`
	// WaitsOn are what the row waits on, in the screen's words.
	WaitsOn   []factoryRowWaitJSON     `json:"waits_on,omitempty"`
	CI        *factoryRowCIJSON        `json:"ci,omitempty"`
	Findings  *factoryRowFindingsJSON  `json:"findings,omitempty"`
	Approvals *factoryRowApprovalsJSON `json:"approvals,omitempty"`
	Stagings  []factoryRowStagingJSON  `json:"stagings,omitempty"`
	// Since is since when the row waits as it does, as the WAITED cell
	// counts it (tui.FactoryRow.ShownWaited: the wait's onset, else when it
	// began to wait so); none on a row in LEFT ALONE, on which nothing waits.
	Since time.Time `json:"since,omitzero"`
}

// factoryRowWaitJSON is one thing a row waits on: who ("you", "agent",
// "CI", a login, "magnum") and what, and whether it is on you.
type factoryRowWaitJSON struct {
	Who   string `json:"who,omitempty"`
	What  string `json:"what,omitempty"`
	OnYou bool   `json:"on_you,omitempty"`
}

// factoryRowCIJSON is the head's CI: State is the state the CI column draws
// (tui.CIInfo.ShownState: the worst required check's, else the head's:
// passed, failed, pending, skipped, missing for a required check that never
// ran on the head, or none), Stale says it is the CI of an older commit than
// the head (the column's ⟳), and the counts are those of every check.
type factoryRowCIJSON struct {
	State   string `json:"state"`
	Stale   bool   `json:"stale,omitempty"`
	Passed  int    `json:"passed"`
	Total   int    `json:"total"`
	Failed  int    `json:"failed"`
	Pending int    `json:"pending"`
}

// factoryRowFindingsJSON is magnum's last posted review as the FINDINGS
// column counts it: the findings by priority, those it posted and the
// earlier ones it keeps open together (tui.FindingsInfo.ShownCounts), the
// earlier ones open without a priority (Open, the column's "3 open"; left
// out at zero), and its verdict in the column's word (blocking,
// non_blocking, clean, or held for a review that held its approval).
type factoryRowFindingsJSON struct {
	P0      int    `json:"p0"`
	P1      int    `json:"p1"`
	P2      int    `json:"p2"`
	P3      int    `json:"p3"`
	Open    int    `json:"open,omitempty"`
	Verdict string `json:"verdict"`
}

// factoryRowApprovalsJSON is what the people's reviews say: the approvals
// GitHub counts (got), those the base branch's rules want (left out before
// magnum read the rules), the changes requested and the approvals of an
// older commit than the head (each left out at zero), and GitHub's review
// decision.
type factoryRowApprovalsJSON struct {
	Got      int    `json:"got"`
	Wanted   *int   `json:"wanted,omitempty"`
	Changes  int    `json:"changes,omitempty"`
	Stale    int    `json:"stale,omitempty"`
	Decision string `json:"decision,omitempty"`
}

// factoryRowStagingJSON is one staging env's cell: for a cell of the review
// daemon's facts, internal/waits' kind (live, deploying, pr_ci_failed,
// env_ci_failed, unconfirmed, behind, never, unknown) and word (waits.EnvWord,
// wide: "live", "2 behind"); for a cell drawn from its state alone (a
// staging QA overlay among them), its state ("qa-pass", "conflict") and its
// count ("4/9").
type factoryRowStagingJSON struct {
	Name  string `json:"name"`
	Kind  string `json:"kind,omitempty"`
	Word  string `json:"word,omitempty"`
	State string `json:"state,omitempty"`
	Count string `json:"count,omitempty"`
}

// factoryStatusRows are the rows of the factory screen's home at now:
// factory.ScreenData read as the screen reads a frame (reg is the factory's
// registry, nil when there is none: home then lists your PRs alone; pid the
// running factory daemon's, 0 for none), with no time you last saw home, so
// no digest stands for a done row. The config, the agents store and the read
// that fail are warnings on stderr: the status goes on without the rows
// (nil), or, for the agents store, without the agents, as the screen draws.
// home is what the rows put in NEEDS YOU (tui.HomeNeeds), for needs_you,
// and homeOK whether they were read in full: false when the rows were not
// read, or when the read of your own PRs in magnum's registry failed
// (ScreenData then leaves them out and returns no error, as a frame of the
// screen does: ownReadWatch).
func factoryStatusRows(c *Context, reg *registry.Registry, pid int, now time.Time) (rows []factoryRowJSON, home []needyou.Item, homeOK bool) {
	warn := func(format string, a ...any) {
		fmt.Fprintf(c.Stderr, "magnum factory status: warning: "+format+"\n", a...)
	}
	if err := c.LoadConfig(); err != nil {
		warn("the screen's rows not read: %v", err)
		return nil, nil, false
	}
	var agents *store.Store
	if fsx.Exists(c.Layout.FactoryAgentsDB()) {
		st, err := openFactoryAgentsStore(c.Layout)
		if err != nil {
			warn("the rows' agents not read: %v", err)
		} else {
			agents = st
			defer st.Close()
		}
	}
	var magnum factory.Magnum
	var own *ownReadWatch
	if m := factoryStatusMagnum(c.Layout, c.Config); m != nil {
		own = &ownReadWatch{Magnum: m}
		magnum = own
	}
	d, err := factory.ScreenData(context.Background(), reg, agents, now, time.Time{}, factory.ScreenOptions{Config: c.Config,
		Layout: c.Layout, DaemonDown: pid == 0, DaemonPID: pid, Magnum: magnum})
	if err != nil {
		warn("the screen's rows not read: %v", err)
		return nil, nil, false
	}
	rows = []factoryRowJSON{}
	for _, r := range tui.HomeRows(d) {
		rows = append(rows, factoryRowOf(r, d.Cards[r.ID].Task.PRURL))
	}
	return rows, tui.HomeNeeds(d.Rows), own == nil || !own.failed
}

// factoryRowOf is home's row r as the status JSON says it, url its PR's
// page (its task card's).
func factoryRowOf(r tui.FactoryRow, url string) factoryRowJSON {
	j := factoryRowJSON{Group: r.Group.Word(), Mark: r.Mark.Word(), AtWork: r.Mark == tui.MarkWorking, Key: r.Key, Title: r.Title,
		Repo: r.Repo, PRNumber: rowPRNumber(r), Since: r.ShownWaited()}
	if r.ID > 0 {
		j.TaskID = r.ID
	}
	if j.PRNumber > 0 {
		j.PRURL = url
	}
	for _, w := range r.WaitsOn {
		j.WaitsOn = append(j.WaitsOn, factoryRowWaitJSON{Who: w.Who, What: w.What, OnYou: w.OnYou})
	}
	if ci := r.CI; ci != nil {
		j.CI = &factoryRowCIJSON{State: ci.ShownState(), Stale: ci.Stale, Passed: ci.Passed, Total: ci.Total, Failed: ci.Failed,
			Pending: ci.Pending}
	}
	if f := r.Findings; f != nil {
		n := f.ShownCounts()
		j.Findings = &factoryRowFindingsJSON{P0: n[0], P1: n[1], P2: n[2], P3: n[3], Open: f.ShownOpen(), Verdict: f.ShownVerdict()}
	}
	if a := r.Approvals; a != nil {
		j.Approvals = &factoryRowApprovalsJSON{Got: a.Approved, Changes: a.Changes, Stale: a.Stale, Decision: a.Decision}
		if a.RulesRead {
			j.Approvals.Wanted = &a.Wanted
		}
	}
	for _, c := range r.Stagings {
		s := factoryRowStagingJSON{Name: c.Name}
		if f := c.ShownFacts(); f != nil {
			s.Kind, s.Word = string(waits.KindOf(*f)), waits.EnvWord(*f, true)
		} else {
			s.State, s.Count = c.State, c.Count
		}
		j.Stagings = append(j.Stagings, s)
	}
	return j
}

// rowPRNumber is the number of r's PR, as its GITHUB cell names it ("#4512");
// 0 for a row without one.
func rowPRNumber(r tui.FactoryRow) int {
	n, err := strconv.Atoi(strings.TrimPrefix(r.GitHub, "#"))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
