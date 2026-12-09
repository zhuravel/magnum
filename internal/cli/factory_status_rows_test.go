package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// `magnum factory status --json` lists the rows of the factory screen's
// home (rows), for a panel that polls it: each row's group and mark, its
// task, key, title, repository and PR, what it waits on, its PR's CI,
// findings and approvals, its staging cells and since when it waits, all
// from the data the screen reads. Before, the JSON gave each task only its
// state, stage and PR number.

// statusRow is one of the status JSON's rows, as a reader decodes it.
type statusRow struct {
	Group    string `json:"group"`
	Mark     string `json:"mark"`
	AtWork   bool   `json:"at_work"`
	TaskID   int64  `json:"task_id"`
	Key      string `json:"key"`
	Title    string `json:"title"`
	Repo     string `json:"repo"`
	PRNumber int    `json:"pr_number"`
	PRURL    string `json:"pr_url"`
	WaitsOn  []struct {
		Who   string `json:"who"`
		What  string `json:"what"`
		OnYou bool   `json:"on_you"`
	} `json:"waits_on"`
	CI *struct {
		State   string `json:"state"`
		Stale   bool   `json:"stale"`
		Passed  int    `json:"passed"`
		Total   int    `json:"total"`
		Failed  int    `json:"failed"`
		Pending int    `json:"pending"`
	} `json:"ci"`
	Findings *struct {
		P0      int    `json:"p0"`
		P1      int    `json:"p1"`
		P2      int    `json:"p2"`
		P3      int    `json:"p3"`
		Open    int    `json:"open"`
		Verdict string `json:"verdict"`
	} `json:"findings"`
	Approvals *struct {
		Got      int    `json:"got"`
		Wanted   *int   `json:"wanted"`
		Changes  int    `json:"changes"`
		Stale    int    `json:"stale"`
		Decision string `json:"decision"`
	} `json:"approvals"`
	Stagings []struct {
		Name  string `json:"name"`
		Kind  string `json:"kind"`
		Word  string `json:"word"`
		State string `json:"state"`
	} `json:"stagings"`
	Since time.Time `json:"since"`
}

// withStatusMagnum has status --json read magnum's registry through m.
func withStatusMagnum(t *testing.T, m factory.Magnum) {
	t.Helper()
	old := factoryStatusMagnum
	factoryStatusMagnum = func(paths.Layout, *config.Config) factory.Magnum { return m }
	t.Cleanup(func() { factoryStatusMagnum = old })
}

// statusRows runs `magnum factory status --json` and decodes its rows,
// with the raw object of each.
func statusRows(t *testing.T, dt *daemonGroupTest) ([]statusRow, []map[string]json.RawMessage) {
	t.Helper()
	dt.stdout.Reset()
	dt.stderr.Reset()
	if code := dt.run("factory", "status", "--json"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	var got struct {
		Rows []statusRow `json:"rows"`
	}
	var raw struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v:\n%s", err, dt.stdout)
	}
	if err := json.Unmarshal(dt.stdout.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	return got.Rows, raw.Rows
}

// seedStatusTasks seeds the factory's registry with a task that waits on
// you, one queued (its title with an escape sequence the screen strips)
// and one done today, and returns them.
func seedStatusTasks(t *testing.T, l paths.Layout) (needs, queued, done registry.Task) {
	t.Helper()
	registrytest.Seed(t, l.FactoryDB())
	reg, err := registry.Open(l.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := context.Background()
	if done, err = reg.CreateTask(ctx, registry.Task{JiraKey: "PR-12339", Kind: "bug", Repo: "example/shop", Title: "Old coupon",
		State: registry.TaskActive, Stage: "publish"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.TransitionTask(ctx, done.ID, []string{registry.TaskActive}, registry.TaskDone, nil); err != nil {
		t.Fatal(err)
	}
	if queued, err = reg.CreateTask(ctx, registry.Task{Prompt: "rename the helper", Kind: "chore", Repo: "example/shop",
		Title: "Rename \x1b[31mthe helper"}); err != nil {
		t.Fatal(err)
	}
	if needs, err = reg.CreateTask(ctx, registry.Task{JiraKey: "PR-12340", Kind: "bug", Repo: "example/shop", Title: "Points vanish",
		State: registry.TaskNeedsYou, Stage: "questions", WaitsWho: "you", WaitsWhat: "2 questions before coding"}); err != nil {
		t.Fatal(err)
	}
	return needs, queued, done
}

// The rows are the screen's home rows in its order, each in its group's
// word, as the screen's own frame lists them (tui.HomeRows of
// factoryScreenSource.Frame), whatever order the registry keeps them in: a
// task that waits on you, then those that wait on others, the oldest wait
// first (your own PR, an hour old, before a task queued now), and a task
// done today last. Their text is cleaned as the screen draws it: a title's
// escape sequence is gone.
func TestFactoryStatusJSONRowsFollowTheScreensOrderAndGroups(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	l := dt.ctx.Layout
	needs, queued, done := seedStatusTasks(t, l)
	own := factory.PRState{Ref: factory.PRRef{Repo: "example/widget", Number: 12}, ID: 5, Title: "Coupon rounding",
		URL: "https://github.com/example/widget/pull/12", Found: true, DaemonUp: true, Watched: true, GHState: store.GHOpen,
		State: store.PRReviewed, AuthorLogin: "zhuravel", UpdatedAt: time.Now().Add(-time.Hour)}
	m := ownOnlyMagnum{own: []factory.PRState{own}}
	withStatusMagnum(t, m)

	rows, _ := statusRows(t, dt)

	src := &factoryScreenSource{c: loaded(t, dt.ctx), now: time.Now, magnum: m}
	defer src.close()
	frame, err := src.Frame(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	home := tui.HomeRows(frame)
	if len(rows) != len(home) || len(rows) != 4 {
		t.Fatalf("rows %+v, want the screen's 4 rows %+v", rows, home)
	}
	for i, r := range home {
		got := rows[i]
		wantTask := max(r.ID, 0) // your own PR's row has no task
		if got.TaskID != wantTask || got.Key != r.Key || got.Group != r.Group.Word() || got.Mark != r.Mark.Word() {
			t.Errorf("row %d: %+v, want the screen's %s in %s marked %s", i, got, r.Key, r.Group.Word(), r.Mark.Word())
		}
	}
	var groups, keys []string
	for _, r := range rows {
		groups, keys = append(groups, r.Group), append(keys, r.Key)
	}
	if want := []string{"needs_you", "waits_on_others", "waits_on_others", "done_today"}; !slices.Equal(groups, want) {
		t.Errorf("groups %q, want %q", groups, want)
	}
	if keys[0] != factory.TaskKey(needs) || keys[2] != factory.TaskKey(queued) || keys[3] != factory.TaskKey(done) {
		t.Errorf("keys %q, want %s, your PR, %s, %s", keys, factory.TaskKey(needs), factory.TaskKey(queued), factory.TaskKey(done))
	}
	if r := rows[1]; r.TaskID != 0 || r.Repo != "example/widget" || r.PRNumber != 12 || r.PRURL != own.URL || r.Title != own.Title {
		t.Errorf("your PR's row %+v, want example/widget#12 without a task", r)
	}
	if r := rows[3]; r.Mark != "done" || !r.Since.IsZero() {
		t.Errorf("the done row %+v, want marked done with no wait", r)
	}
	if got := rows[2].Title; got != "Rename the helper" {
		t.Errorf("the queued task's title %q, want it cleaned as the screen draws it", got)
	}
}

// A published task's row carries its PR (its number and page) and the
// PR's cells as magnum's registry tells them and the screen draws them: the
// CI column's state (the worst required check's, not the rollup, and stale
// for an older commit's: after a push, before magnum read the head's
// checks, it is pending, and an optional check that failed does not fail a
// PR whose required checks passed) with every check's counts, magnum's
// findings by priority with the earlier ones still open (a re-review that
// found nothing new while a P1 stays open is not clean) and the verdict,
// and the people's approvals with those the branch rules want.
func TestFactoryStatusJSONRowOfAPublishedTaskCarriesCIFindingsAndApprovals(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	l := dt.ctx.Layout
	registrytest.Seed(t, l.FactoryDB())
	reg, err := registry.Open(l.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	head := strings.Repeat("a1", 20)
	states := map[factory.PRRef]factory.PRState{}
	ids := map[string]int64{}
	publish := func(key string, n int, edit func(*factory.PRState)) {
		t.Helper()
		task, err := reg.CreateTask(ctx, registry.Task{JiraKey: key, Kind: "bug", Repo: "example/shop", Title: "Coupon rounding",
			State: registry.TaskActive, Stage: "publish", Branch: "zhuravel-" + key})
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.LinkPR(ctx, registry.PRLink{TaskID: task.ID, Repo: "example/shop", Number: n, Branch: task.Branch}); err != nil {
			t.Fatal(err)
		}
		if err := reg.TransitionTask(ctx, task.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", n) }); err != nil {
			t.Fatal(err)
		}
		ref := factory.PRRef{Repo: "example/shop", Number: n}
		st := factory.PRState{Ref: ref, ID: int64(n), Title: "Coupon rounding", URL: fmt.Sprintf("https://github.com/example/shop/pull/%d", n),
			Found: true, DaemonUp: true, Watched: true, GHState: store.GHOpen, State: store.PRReviewed, Head: head, ReviewedSHA: head,
			AuthorLogin: "zhuravel"}
		edit(&st)
		states[ref], ids[key] = st, task.ID
	}
	publish("PR-12341", 4530, func(st *factory.PRState) {
		st.CI = &tui.CIInfo{State: "pending", Total: 5, Passed: 3, Failed: 1, Pending: 1}
		st.Findings = &tui.FindingsInfo{Counts: [4]int{0, 1, 2, 0}, Verdict: "blocking", Posted: "CHANGES_REQUESTED", SHA: head}
		st.Gate = &store.ReviewGate{Decision: "REVIEW_REQUIRED", Complete: true, Opinions: []store.LatestReview{
			{Login: "alice", State: "APPROVED", CommitSHA: head}}}
		st.Merge = waits.MergeFacts{Decision: "REVIEW_REQUIRED", Head: head, Rules: &waits.RulesFacts{Approvals: 2}, RulesReadAt: time.Now()}
	})
	publish("PR-12342", 4531, func(st *factory.PRState) { // pushed: the checks read are an older commit's
		st.CI = &tui.CIInfo{State: "passed", Total: 5, Passed: 5, Stale: true, Required: []tui.CheckState{{Name: "Completion", State: "pending"}}}
	})
	publish("PR-12343", 4532, func(st *factory.PRState) { // an optional check failed
		st.CI = &tui.CIInfo{State: "failed", Total: 5, Passed: 4, Failed: 1, Required: []tui.CheckState{{Name: "Completion", State: "passed"}}}
	})
	stillOpen := [4]int{0, 1, 0, 0}
	publish("PR-12344", 4533, func(st *factory.PRState) { // a re-review found nothing new, a P1 stays open
		st.Findings = &tui.FindingsInfo{Verdict: "blocking", Posted: "CHANGES_REQUESTED", Open: 1, OpenCounts: &stillOpen, SHA: head}
	})
	publish("PR-12345", 4534, func(st *factory.PRState) { // earlier findings open, their priorities unknown
		st.Findings = &tui.FindingsInfo{Verdict: "blocking", Posted: "CHANGES_REQUESTED", Open: 3, SHA: head}
	})
	reg.Close()
	withStatusMagnum(t, statesMagnum{states: states})

	rows, raw := statusRows(t, dt)
	if len(rows) != 5 {
		t.Fatalf("rows %+v, want the 5 published tasks", rows)
	}
	byKey := map[string]statusRow{}
	rawOf := map[string]map[string]json.RawMessage{}
	for i, r := range rows {
		byKey[r.Key], rawOf[r.Key] = r, raw[i]
	}

	r := byKey["PR-12341"]
	if r.TaskID != ids["PR-12341"] || r.Repo != "example/shop" || r.PRNumber != 4530 || r.PRURL != "https://github.com/example/shop/pull/4530" {
		t.Errorf("row %+v, want PR-12341's with example/shop#4530", r)
	}
	if c := r.CI; c == nil || c.State != "pending" || c.Stale || c.Total != 5 || c.Passed != 3 || c.Failed != 1 || c.Pending != 1 {
		t.Errorf("ci %s, want pending, 3 of 5 passed, 1 failed, 1 pending", rawOf["PR-12341"]["ci"])
	}
	if f := r.Findings; f == nil || f.P0 != 0 || f.P1 != 1 || f.P2 != 2 || f.P3 != 0 || f.Verdict != "blocking" {
		t.Errorf("findings %s, want a P1 and two P2s, blocking", rawOf["PR-12341"]["findings"])
	}
	if a := r.Approvals; a == nil || a.Got != 1 || a.Wanted == nil || *a.Wanted != 2 || a.Changes != 0 || a.Decision != "REVIEW_REQUIRED" {
		t.Errorf("approvals %s, want 1 got of 2 wanted, review required", rawOf["PR-12341"]["approvals"])
	}
	for _, k := range []string{"group", "mark", "key", "since"} {
		if _, ok := rawOf["PR-12341"][k]; !ok {
			t.Errorf("the row has no %q: %s", k, dt.stdout)
		}
	}

	if c := byKey["PR-12342"].CI; c == nil || c.State != "pending" || !c.Stale || c.Passed != 5 || c.Total != 5 {
		t.Errorf("after a push: ci %s, want pending and stale, as the column draws it, with 5 of 5 passed", rawOf["PR-12342"]["ci"])
	}
	if c := byKey["PR-12343"].CI; c == nil || c.State != "passed" || c.Stale || c.Failed != 1 {
		t.Errorf("an optional check failed: ci %s, want passed, as the column draws it, with 1 failed", rawOf["PR-12343"]["ci"])
	}
	if f := byKey["PR-12344"].Findings; f == nil || f.P1 != 1 || f.Open != 0 || f.Verdict != "blocking" {
		t.Errorf("a P1 still open: findings %s, want it as a P1, blocking", rawOf["PR-12344"]["findings"])
	}
	if _, ok := rawOf["PR-12344"]["approvals"]; ok {
		t.Errorf("a PR whose gate magnum has not read writes approvals: %s", rawOf["PR-12344"]["approvals"])
	}
	if f := byKey["PR-12345"].Findings; f == nil || f.Open != 3 || f.P0+f.P1+f.P2+f.P3 != 0 || f.Verdict != "blocking" {
		t.Errorf("3 open without priorities: findings %s, want open 3, blocking", rawOf["PR-12345"]["findings"])
	}
}

// A task that waits on you carries the screen's words of its wait (who,
// what, and that it is on you) and since when it waits; the other fields
// of the row that have no value are left out, never empty or zero.
func TestFactoryStatusJSONRowOfATaskThatWaitsOnYouCarriesItsWaits(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	needs, _, _ := seedStatusTasks(t, dt.ctx.Layout)
	withStatusMagnum(t, ownOnlyMagnum{})

	rows, raw := statusRows(t, dt)
	if len(rows) == 0 || rows[0].TaskID != needs.ID {
		t.Fatalf("rows %+v, want %s first", rows, factory.TaskKey(needs))
	}
	r := rows[0]
	if r.Group != "needs_you" || r.Mark != "needs_you" || r.Title != "Points vanish" || r.Since.IsZero() {
		t.Errorf("row %+v, want NEEDS YOU, marked so, waiting since its update", r)
	}
	if len(r.WaitsOn) != 1 || r.WaitsOn[0].Who != tui.WaitsOnYou || !r.WaitsOn[0].OnYou || !strings.Contains(r.WaitsOn[0].What, "question") {
		t.Errorf("waits_on %+v, want you, for its questions", r.WaitsOn)
	}
	for _, k := range []string{"pr_number", "pr_url", "ci", "findings", "approvals", "stagings", "at_work"} {
		if v, ok := raw[0][k]; ok {
			t.Errorf("a task without a PR writes %s = %s, want it left out", k, v)
		}
	}
}

// The rows are added beside the JSON's fields, which keep their names and
// values: the daemon, the daemons and each task as before.
func TestFactoryStatusJSONKeepsItsOldFields(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	needs, _, _ := seedStatusTasks(t, dt.ctx.Layout)
	withStatusMagnum(t, ownOnlyMagnum{})
	if code := dt.run("factory", "status", "--json"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(dt.stdout.Bytes(), &top); err != nil {
		t.Fatalf("%v:\n%s", err, dt.stdout)
	}
	if got, want := slices.Sorted(maps.Keys(top)), []string{"daemon", "daemons", "rows", "tasks"}; !slices.Equal(got, want) {
		t.Errorf("top-level fields %q, want %q", got, want)
	}
	var daemon map[string]any
	if err := json.Unmarshal(top["daemon"], &daemon); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"running": false}; !maps.Equal(daemon, want) {
		t.Errorf("daemon %v, want %v", daemon, want)
	}
	var tasks []map[string]any
	if err := json.Unmarshal(top["tasks"], &tasks); err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 3 {
		t.Fatalf("tasks %v, want 3", tasks)
	}
	old := []string{"id", "jira_key", "key", "kind", "repo", "stage", "state", "title", "updated", "waits_what", "waits_who"}
	var got map[string]any
	for _, task := range tasks {
		if task["key"] == factory.TaskKey(needs) {
			got = task
		}
	}
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, old) {
		t.Errorf("the task's fields %q, want the old ones %q", keys, old)
	}
	if got["id"] != float64(needs.ID) || got["jira_key"] != "PR-12340" || got["kind"] != "bug" || got["repo"] != "example/shop" ||
		got["stage"] != "questions" || got["state"] != registry.TaskNeedsYou || got["title"] != "Points vanish" ||
		got["waits_who"] != "you" || got["waits_what"] != "2 questions before coding" {
		t.Errorf("the task %v, want its old values", got)
	}
}

// A row's staging cells say internal/waits' word and kind for a cell drawn
// from the review daemon's facts, and the cell's own state (with its count)
// for one drawn from its state alone, a staging QA overlay among them, as
// the screen draws them.
func TestFactoryStatusRowStagingsSayTheScreensWords(t *testing.T) {
	live := &waits.EnvFacts{State: waits.StateLatest}
	behind := &waits.EnvFacts{State: waits.StateOutdated, Behind: 2}
	row := factoryRowOf(tui.FactoryRow{ID: 3, Key: "PR-1", Group: tui.GroupWaits, Mark: tui.MarkWaits, Stagings: []tui.StagingCell{
		{Name: "void", State: "latest", Facts: live},
		{Name: "bart", State: "outdated", Facts: behind},
		{Name: "bastion", State: "qa-fail", Count: "2", Facts: live},
	}}, "")
	want := []factoryRowStagingJSON{{Name: "void", Kind: "live", Word: "live"}, {Name: "bart", Kind: "behind", Word: "2 behind"},
		{Name: "bastion", State: "qa-fail", Count: "2"}}
	if !slices.Equal(row.Stagings, want) {
		t.Errorf("stagings %+v, want %+v", row.Stagings, want)
	}
}

// A row's values are written whatever they are, and left out only when
// they have none: at_work for an agent at work, got and failed at zero,
// wanted only once magnum read the branch rules (zero then too), and no
// since on a row in LEFT ALONE, on which nothing waits.
func TestFactoryStatusRowWritesItsValuesAndLeavesOutWhatHasNone(t *testing.T) {
	since := time.Now().Add(-time.Hour)
	marshal := func(r tui.FactoryRow) map[string]json.RawMessage {
		t.Helper()
		b, err := json.Marshal(factoryRowOf(r, ""))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	working := marshal(tui.FactoryRow{ID: 3, Key: "PR-1", Group: tui.GroupWaits, Mark: tui.MarkWorking, Since: since, GitHub: "#7",
		CI:        &tui.CIInfo{State: "passed", Total: 2, Passed: 2},
		Approvals: &tui.FactoryApprovals{}})
	if string(working["at_work"]) != "true" || string(working["mark"]) != `"working"` {
		t.Errorf("an agent at work: at_work %s, mark %s", working["at_work"], working["mark"])
	}
	if _, ok := working["since"]; !ok {
		t.Error("a row that waits on others writes no since")
	}
	if got, want := string(working["ci"]), `{"state":"passed","passed":2,"total":2,"failed":0,"pending":0}`; got != want {
		t.Errorf("ci %s, want %s", got, want)
	}
	if got, want := string(working["approvals"]), `{"got":0}`; got != want {
		t.Errorf("approvals before the rules were read %s, want %s", got, want)
	}
	read := marshal(tui.FactoryRow{ID: 4, Key: "PR-2", Group: tui.GroupWaits, Mark: tui.MarkWaits, GitHub: "#8",
		Approvals: &tui.FactoryApprovals{RulesRead: true}})
	if got, want := string(read["approvals"]), `{"got":0,"wanted":0}`; got != want {
		t.Errorf("approvals of rules that want none %s, want %s", got, want)
	}
	if _, ok := read["at_work"]; ok {
		t.Errorf("a row nobody works on writes at_work %s", read["at_work"])
	}
	alone := marshal(tui.FactoryRow{ID: -5, Key: "#9", Group: tui.GroupYours, Mark: tui.MarkWaits, Since: since, GitHub: "#9"})
	if v, ok := alone["since"]; ok {
		t.Errorf("a row in LEFT ALONE writes since %s", v)
	}
	if string(alone["group"]) != `"left_alone"` || alone["task_id"] != nil {
		t.Errorf("your PR's row in LEFT ALONE: group %s, task_id %s", alone["group"], alone["task_id"])
	}
}
