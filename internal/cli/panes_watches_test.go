package cli

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/tui"
)

// A watch's own destination of its review panes ([[watch]] panes, bridge
// S13) as `magnum status`, doctor and the board say it: which watches run
// where, and a watch's move that is due or waits. With no [[watch]] panes
// nothing new shows.

// recordRoutedPlace writes b as the record of the routed destination of
// its backend (store.KVRoutedPanes).
func recordRoutedPlace(t *testing.T, st *store.Store, b terminal.Endpoint) {
	t.Helper()
	raw, err := json.Marshal(b.Recorded())
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(context.Background(), store.KVRoutedPanes(b.BackendName()), string(raw)); err != nil {
		t.Fatal(err)
	}
}

// waitWatchMove writes the move that waits of the watch named name
// (engine.KVWatchPanesMove, config.WatchName).
func waitWatchMove(t *testing.T, st *store.Store, name string, mv engine.PanesMove) {
	t.Helper()
	raw, err := json.Marshal(mv)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(context.Background(), engine.KVWatchPanesMove(name), string(raw)); err != nil {
		t.Fatal(err)
	}
}

// moveAllToRex forgets every pane id the fixture's sessions hold and gives
// a new PR of talkable/talkable a session on Rex: the watch's move done.
func moveAllToRex(t *testing.T, st *store.Store) {
	t.Helper()
	ctx := context.Background()
	byPR, err := st.HerdrIDsByPR(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for id := range byPR {
		ids = append(ids, id)
	}
	if _, err := st.ForgetHerdrIDsOf(ctx, ids); err != nil {
		t.Fatal(err)
	}
	_, pr := inspSeedPR(t, st, "talkable/talkable", 11960, store.PRReviewed, nil)
	if _, err := st.CreateSession(ctx, store.Session{PRID: pr.ID, Role: store.RoleClaude, State: store.SessionLive,
		AgentName: new("mg-talkable-11960-claude"), HerdrWorkspaceID: new("rex:window:01a2"), HerdrPaneID: new("rex:block:01a3")}); err != nil {
		t.Fatal(err)
	}
}

// watchWarnings are status's warnings about a watch's panes.
func watchWarnings(r statusReport) []string {
	return slices.DeleteFunc(slices.Clone(r.Warnings), func(w string) bool { return !strings.Contains(w, "watch ") })
}

// watchPauses are status's pauses of a watch's move.
func watchPauses(r statusReport) []statusPause {
	return slices.DeleteFunc(slices.Clone(r.Pauses), func(p statusPause) bool { return !strings.HasPrefix(p.Reason, "moving watch ") })
}

// Status names the place of each routed watch's panes on the review
// daemon's line, by its server's ids once the registry records it; warns
// of a watch whose PRs' panes are still elsewhere (a move due), naming how
// many and where; and shows a move that waits as the watch's pause, saying
// the other watches go on.
func TestStatusSaysWhichWatchesRunWhereAndTheirMoves(t *testing.T) {
	st, _, d := panesStatusFixture(t)
	ctx := context.Background()
	gather := func() statusReport {
		t.Helper()
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := gather(); r.Daemons[0].Panes != "" || len(watchWarnings(r)) != 0 || len(watchPauses(r)) != 0 {
		t.Fatalf("herdr alone: panes %q, warnings %q, pauses %+v; want nothing new", r.Daemons[0].Panes, watchWarnings(r), watchPauses(r))
	}

	d.Config.Watches[0].Panes = terminal.BackendRex
	place := d.Config.ReviewPanesOn(terminal.BackendRex)
	r := gather()
	if want := "watch talkable [talkable]'s panes in " + place.Where(); r.Daemons[0].Panes != want {
		t.Fatalf("panes %q, want %q", r.Daemons[0].Panes, want)
	}
	if w := watchWarnings(r); len(w) != 1 || !strings.Contains(w[0], "watch talkable [talkable]'s review panes go to "+place.Where()) ||
		!strings.Contains(w[0], "1 of its PRs") || !strings.Contains(w[0], "the daemon's binding") {
		t.Fatalf("warnings %q, want the move due of 1 PR off the daemon's binding", w)
	}
	old := place
	old.Name, old.Scope = "old-reviews", "session:0000-old"
	recordRoutedPlace(t, st, old)
	if r := gather(); r.Daemons[0].Panes != "watch talkable [talkable]'s panes in "+place.Where() {
		t.Fatalf("a record of another place: panes %q, want the config's place", r.Daemons[0].Panes)
	}

	moveAllToRex(t, st)
	bound := place
	bound.Scope = testRexID
	recordRoutedPlace(t, st, bound)
	r = gather()
	if want := "watch talkable [talkable]'s panes in " + bound.WhereBound(); r.Daemons[0].Panes != want {
		t.Fatalf("moved: panes %q, want %q", r.Daemons[0].Panes, want)
	}
	if w := watchWarnings(r); len(w) != 0 {
		t.Fatalf("moved: warnings %q", w)
	}

	since := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	waitWatchMove(t, st, "talkable [talkable]", engine.PanesMove{To: place.Recorded(), Since: since, Subject: "pr:talkable/talkable#11930",
		Reason: "its round is reviewing"})
	p := watchPauses(gather())
	if len(p) != 1 || p[0].Scope != "watch:talkable [talkable]" || p[0].Reason != "moving watch talkable [talkable]'s review panes to "+place.Where() ||
		!strings.Contains(p[0].Detail, "its round is reviewing") || !strings.Contains(p[0].Detail, "the other watches go on") ||
		p[0].Since == nil || !p[0].Since.Equal(since) {
		t.Fatalf("pauses %+v, want the watch's move that waits", p)
	}
}

// Doctor has a row per watch whose panes are routed or move: a PASS naming
// the place by its server's ids, a WARN for a move due or one that waits;
// none with no [[watch]] panes. A watch's destination selects its server
// for doctor's server checks, as [panes] does (S10 per destination).
func TestDoctorSaysWhereEachWatchsPanesRunAndTheirMoves(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	ctx := context.Background()
	rows := func() map[string]doctorCheck {
		m := map[string]doctorCheck{}
		for _, c := range doctorWatchPanes(ctx, d) {
			m[c.Name] = c
		}
		return m
	}
	if m := rows(); len(m) != 0 {
		t.Fatalf("herdr alone: rows %+v", m)
	}
	if got := doctorPaneServerList(d.Config, ""); len(got) != 0 {
		t.Fatalf("herdr alone checks servers %v", got)
	}
	cfg := *d.Config
	cfg.Watches = slices.Clone(cfg.Watches)
	cfg.Watches[0].Panes = terminal.BackendRex
	d.Config = &cfg
	if got := doctorPaneServerList(d.Config, ""); !slices.Equal(got, []string{terminal.BackendRex}) {
		t.Fatalf("a watch on Rex checks servers %v, want rex", got)
	}
	place := cfg.ReviewPanesOn(terminal.BackendRex)
	_, pr := inspSeedPR(t, d.Store, "talkable/talkable", 11961, store.PRReviewed, nil)
	if _, err := d.Store.CreateSession(ctx, store.Session{PRID: pr.ID, Role: store.RoleJudge, State: store.SessionLive,
		AgentName: new("mg-talkable-11961-judge"), HerdrPaneID: new("w1:p3")}); err != nil {
		t.Fatal(err)
	}
	if c := rows()["watch talkable [talkable] panes"]; c.Status != doctorWarn || !strings.Contains(c.Detail, "1 of its PRs") ||
		!strings.Contains(c.Detail, place.Where()) {
		t.Fatalf("due: row %+v, want a WARN of the move due", c)
	}
	moveAllToRex(t, d.Store)
	bound := place
	bound.Scope = testRexID
	recordRoutedPlace(t, d.Store, bound)
	if c := rows()["watch talkable [talkable] panes"]; c.Status != doctorPass || !strings.Contains(c.Detail, bound.WhereBound()) {
		t.Fatalf("moved: row %+v, want a PASS naming %s", c, bound.WhereBound())
	}
	if c := doctorByName(doctorHerdrChecks(ctx, d))["watch talkable [talkable] panes"]; c.Status != doctorPass {
		t.Fatalf("doctor's herdr checks: row %+v, want the watch's row", c)
	}
	offHerdr := d
	offHerdr.Herdr = nil
	if c := doctorByName(doctorHerdrChecks(ctx, offHerdr))["watch talkable [talkable] panes"]; c.Status != doctorPass {
		t.Fatalf("doctor's checks off herdr: row %+v, want the watch's row", c)
	}
	waitWatchMove(t, d.Store, "talkable [talkable]", engine.PanesMove{To: place.Recorded(), Since: time.Now().Add(-time.Hour),
		Reason: "two Rex sessions are labelled reviews"})
	if c := rows()["watch talkable [talkable] panes"]; c.Status != doctorWarn || !strings.Contains(c.Detail, "labelled reviews") ||
		!strings.Contains(c.Detail, "the other watches go on") {
		t.Fatalf("waits: row %+v, want a WARN saying why", c)
	}
	if _, ok := rows()["watch zhuravel [*] panes"]; ok {
		t.Fatal("a watch on the daemon's binding with nothing to move has a row")
	}
}

// The titles of the board and the dashboard say a watch's move that waits,
// whole and short, as they say the daemon's own; and each board row of a
// PR whose watch is routed names its destination's backend (the row's one
// short mark), while the other rows name none.
func TestTheBoardSaysAWatchsMoveAndWhereItsPRsPanesRun(t *testing.T) {
	st, _, d := panesStatusFixture(t)
	ctx := context.Background()
	d.Config.Watches[0].Panes = terminal.BackendRex
	place := d.Config.ReviewPanesOn(terminal.BackendRex)
	if f := screenFacts(ctx, d); len(f.Controls) != 0 {
		t.Fatalf("controls %+v with no move that waits", f.Controls)
	}
	waitWatchMove(t, st, "talkable [talkable]", engine.PanesMove{To: place.Recorded(), Since: time.Now(), Reason: "two Rex sessions are labelled reviews"})
	want := tui.ControlFact{Full: "watch talkable [talkable]'s panes moving to " + place.Where() + " waits: two Rex sessions are labelled reviews",
		Short: "talkable [talkable] panes moving"}
	if f := screenFacts(ctx, d); len(f.Controls) != 1 || f.Controls[0] != want {
		t.Fatalf("controls %+v\nwant %+v", f.Controls, want)
	}

	inspSeedPR(t, st, "zhuravel/app", 7, store.PRReviewed, nil)
	rows, err := prsSource(st, d.Config, store.BoardFilter{}, nil, d.Layout)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	panes := map[string]string{}
	for _, r := range rows {
		panes[r.Ref] = r.Panes
	}
	if panes["talkable/talkable#11920"] != terminal.BackendRex || panes["zhuravel/app#7"] != "" {
		t.Fatalf("rows' panes %v, want rex on the routed watch's PRs alone", panes)
	}
}

// Two watches of one owner, a routed one that includes one repository
// beside the owner's main one, have a row each under their own names (the
// owner and its includes): doctor's row, status's pause and the titles'
// fact of the routed watch's move name it alone, never the main watch (the
// S13 review's P3-3).
func TestTwoWatchesOfOneOwnerAreSaidUnderTheirOwnNames(t *testing.T) {
	st, _, d := panesStatusFixture(t)
	ctx := context.Background()
	cfg := *d.Config
	cfg.Watches = slices.Insert(slices.Clone(cfg.Watches), 0, config.Watch{Owner: "talkable", Include: []string{"sandbox"},
		Identity: "talkable-app", PollIdentity: "zhuravel", Panes: terminal.BackendRex})
	d.Config = &cfg
	place := cfg.ReviewPanesOn(terminal.BackendRex)
	since := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Second)
	waitWatchMove(t, st, "talkable [sandbox]", engine.PanesMove{To: place.Recorded(), Since: since,
		Reason: "two Rex sessions are labelled reviews"})

	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if p := watchPauses(r); len(p) != 1 || p[0].Scope != "watch:talkable [sandbox]" ||
		p[0].Reason != "moving watch talkable [sandbox]'s review panes to "+place.Where() {
		t.Fatalf("pauses %+v, want the routed watch's alone, under its name", p)
	}
	if want := "watch talkable [sandbox]'s panes in " + place.Where(); r.Daemons[0].Panes != want {
		t.Fatalf("panes %q, want %q", r.Daemons[0].Panes, want)
	}
	dd := doctorDeps{Store: st, Config: &cfg}
	rows := map[string]doctorCheck{}
	for _, c := range doctorWatchPanes(ctx, dd) {
		rows[c.Name] = c
	}
	if c, ok := rows["watch talkable [sandbox] panes"]; !ok || c.Status != doctorWarn || len(rows) != 1 {
		t.Fatalf("doctor's rows %+v, want the routed watch's WARN alone, under its name", rows)
	}
	want := tui.ControlFact{Full: "watch talkable [sandbox]'s panes moving to " + place.Where() + " waits: two Rex sessions are labelled reviews",
		Short: "talkable [sandbox] panes moving"}
	if f := screenFacts(ctx, d); len(f.Controls) != 1 || f.Controls[0] != want {
		t.Fatalf("controls %+v\nwant %+v", f.Controls, want)
	}
}
