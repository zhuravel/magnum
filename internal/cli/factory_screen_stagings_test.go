package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// A staging cell reads the PR's deploy records over the staging read:
// while a deploy of the head runs on an env the read has not seen the push
// on yet, the cell says deploying; once the deploy's confirm step gave up
// (pushed, not confirmed: no deployment holds its merge), the cell says
// unconfirmed where the read says deploying, which it would say with no end.
// A deploy of another head changes nothing, and latest and CI stay as the
// read says them, an unconfirmed record beside them included (a deployment
// that came after the confirm step gave up holds the head). Before, a cell said outdated while the deploy ran, and
// deploying for good once it gave up.
func TestAStagingCellReadsTheDeployRecordOfTheHead(t *testing.T) {
	const head, old = "a1a1a1a1", "b2b2b2b2"
	at := time.Date(2026, 11, 26, 21, 17, 0, 0, time.UTC)
	seen := at.Add(-time.Hour)
	cells := []tui.StagingCell{{Name: "void", State: "outdated", Seen: seen}, {Name: "bart", State: "deploying", Seen: seen},
		{Name: "bastion", State: "deploying", Seen: seen}, {Name: "nine", State: "latest", Seen: seen}, {Name: "ten", State: "ci", Seen: seen},
		{Name: "eleven", State: "latest", Seen: seen}, {Name: "twelve", State: "ci", Seen: seen}}
	ds := []tui.StagingDeploy{
		{Env: "void", Head: head, State: "running", Live: true, At: at},
		{Env: "bart", Head: head, State: "done", Unconfirmed: true, At: at},
		{Env: "bart", Head: head, State: "failed", At: at.Add(-time.Hour)}, // an older try
		{Env: "bastion", Head: old, State: "done", Unconfirmed: true, At: at},
		{Env: "nine", Head: head, State: "running", Live: true, At: at},
		{Env: "ten", Head: head, State: "running", Live: true, At: at},
		{Env: "eleven", Head: head, State: "done", Unconfirmed: true, At: at}, // a deployment came after all: the read says latest
		{Env: "twelve", Head: head, State: "done", Unconfirmed: true, At: at},
	}
	got := deployCells(cells, ds, head)
	want := []tui.StagingCell{{Name: "void", State: "deploying"}, {Name: "bart", State: "unconfirmed", Seen: at},
		{Name: "bastion", State: "deploying", Seen: seen}, {Name: "nine", State: "latest", Seen: seen}, {Name: "ten", State: "ci", Seen: seen},
		{Name: "eleven", State: "latest", Seen: seen}, {Name: "twelve", State: "ci", Seen: seen}}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%s: %+v, want %+v", want[i].Name, got[i], want[i])
		}
	}
	if cells[0].State != "outdated" {
		t.Errorf("the read's cells changed in place: %+v", cells[0])
	}
}

// The frame's row of your PR, and its card, take the cell from the deploy
// record of its head: the staging read says deploying on void (pushed, no
// deployment), magnum's deploy there ended pushed, not confirmed, so the
// cell says unconfirmed; and the frame carries void as stalled, from the
// review daemon's record of the envs.
func TestTheFrameReadsAGaveUpDeployIntoItsRowsCell(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	cfg := *dt.ctx.preset
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"widget"}, Identity: "zhuravel"}}
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/widget", Staging: []config.FactoryStaging{{Name: "void", Branch: "staging-void"}}}}
	dt.ctx.preset = &cfg
	ctx := context.Background()
	st := storetest.OpenFile(t, dt.ctx.Layout.DB())
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_widget", Owner: "example", Name: "widget", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("a1", 20)
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_12", Number: 12, URL: "https://github.com/example/widget/pull/12",
		HeadSHA: head, GHState: store.GHOpen, InitialState: store.PRReviewed, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	rec := fmt.Sprintf(`{"effect":"e1","repo":"example/widget","number":12,"head":%q,"env":"void","step":"confirm","phase":"ok","state":"done",`+
		`"why":"pushed, not confirmed: no deployment of void holds the merge 50 minutes after ci.yml","seq":7,"at":"2026-11-26T21:17:00Z"}`, head)
	if err := st.SetKV(ctx, engine.KVStagingDeploy("e1"), rec); err != nil {
		t.Fatal(err)
	}
	envs := fmt.Sprintf(`[{"repo":"example/widget","env":"void","tip_at":%q,"deployed_at":%q,"first_push_at":%q}]`,
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(-6*24*time.Hour).UTC().Format(time.RFC3339),
		time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339))
	if err := st.SetKV(ctx, engine.KVStagingEnvs, envs); err != nil {
		t.Fatal(err)
	}
	own := factory.PRState{Ref: factory.PRRef{Repo: "example/widget", Number: 12}, ID: up.PR.ID, Title: "a PR", Found: true, DaemonUp: true,
		Watched: true, GHState: store.GHOpen, State: store.PRReviewed, AuthorLogin: "zhuravel", Head: head,
		Stagings: []engine.StagingEnv{{Env: "void", State: "pushed", Detail: "not_confirmed"}}}
	src := &factoryScreenSource{c: loaded(t, dt.ctx), now: time.Now, magnum: ownOnlyMagnum{own: []factory.PRState{own}}}
	defer src.close()
	d, err := src.Frame(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.StalledEnvs) != 1 || d.StalledEnvs[0].Env != "void" {
		t.Errorf("stalled envs %+v, want void", d.StalledEnvs)
	}
	for _, r := range d.Rows {
		if r.PR == nil || r.PR.Ref != "example/widget#12" {
			continue
		}
		if len(r.Stagings) != 1 || r.Stagings[0].State != "unconfirmed" {
			t.Errorf("the row's cells %+v, want void unconfirmed", r.Stagings)
		}
		if c := d.Cards[r.ID].Task.Stagings; len(c) != 1 || c[0].State != "unconfirmed" {
			t.Errorf("its card's cells %+v, want void unconfirmed", c)
		}
		return
	}
	t.Fatalf("no row of example/widget#12: %+v", d.Rows)
}

// The screen flags a staging env that has recorded no deployment for over
// a day while its branch took pushes since, from the review daemon's
// record of its once-a-minute staging read (engine.KVStagingEnvs), with no
// read of GitHub of its own: an env deployed within the day, one pushed
// before its last deployment, and one whose first push since is younger
// than a deploy's own bound (a deploy on its way), are not stalled.
func TestTheScreenFlagsAStagingEnvThatTakesPushesButNoDeployment(t *testing.T) {
	now := time.Date(2026, 11, 26, 21, 0, 0, 0, time.UTC)
	cfg := &config.Config{Watches: []config.Watch{{Owner: "example", Include: []string{"shop"}, Identity: "zhuravel"}},
		Factory: config.Factory{Repos: []config.FactoryRepo{{Repo: "example/shop", Staging: []config.FactoryStaging{
			{Name: "void", Branch: "staging-void"}, {Name: "bart", Branch: "staging-bart"}, {Name: "bastion", Branch: "staging-bastion"}}}}}}
	st := storetest.Open(t, filepath.Join(t.TempDir(), "magnum.db"))
	ctx := context.Background()
	if got := stalledEnvs(ctx, st, cfg, now); got != nil {
		t.Fatalf("stalled envs %+v with no record, want none", got)
	}
	v := `[{"repo":"example/shop","env":"void","tip_at":"2026-11-26T20:00:00Z","deployed_at":"2026-11-20T09:00:00Z",` +
		`"first_push_at":"2026-11-26T18:00:00Z"},` +
		`{"repo":"example/shop","env":"bart","tip_at":"2026-11-26T20:00:00Z","deployed_at":"2026-11-26T19:00:00Z",` +
		`"first_push_at":"2026-11-26T20:00:00Z"},` +
		`{"repo":"example/shop","env":"bastion","tip_at":"2026-11-19T20:00:00Z","deployed_at":"2026-11-20T09:00:00Z"},` +
		`{"repo":"example/shop","env":"nine","tip_at":"2026-11-26T20:55:00Z","deployed_at":"2026-11-20T09:00:00Z",` +
		`"first_push_at":"2026-11-26T20:55:00Z"}]`
	if err := st.SetKV(ctx, engine.KVStagingEnvs, v); err != nil {
		t.Fatal(err)
	}
	got := stalledEnvs(ctx, st, cfg, now)
	want := tui.StalledEnv{Repo: "example/shop", Env: "void", Since: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC),
		FirstPushAt: time.Date(2026, 11, 26, 18, 0, 0, 0, time.UTC), PushedAt: time.Date(2026, 11, 26, 20, 0, 0, 0, time.UTC)}
	if len(got) != 1 || got[0].Repo != want.Repo || got[0].Env != want.Env || !got[0].Since.Equal(want.Since) ||
		!got[0].FirstPushAt.Equal(want.FirstPushAt) || !got[0].PushedAt.Equal(want.PushedAt) {
		t.Fatalf("stalled envs %+v, want void alone: %+v", got, want)
	}
}
