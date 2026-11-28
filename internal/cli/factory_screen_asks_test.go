package cli

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// askKey is an ask as the test compares it: who holds it, which request,
// what it asks and how it stands.
type askKey struct {
	daemon    string
	id        int64
	noun      string
	plan      string
	state     string
	withdrawn bool
}

// The rows carry the requests the daemons hold of them, read from both
// registries in one frame: magnum's by the PR its payload names (repo and
// number, or a ref), the factory's fix kinds by their PR and its task
// kinds by their task; a plan's dry run a later request of its kind
// followed (its y) is none, a request of a PR the screen has no row of is
// on no row (#1 is not #12, example/shop#12 is not example/widget#12), and
// one answered 10 minutes ago or more is gone while the pending stay. The
// pending ones of both daemons, the screen's own focus reports left out,
// are counted. Before, the screen read no request it had not sent itself,
// and forgot those when it closed.
func TestFactoryRowsCarryTheirPRsQueuedRequests(t *testing.T) {
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	cfg := *dt.ctx.preset
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"shop", "widget"}, Identity: "zhuravel"}}
	dt.ctx.preset = &cfg
	l := dt.ctx.Layout
	ctx := context.Background()

	registrytest.Seed(t, l.FactoryDB())
	reg, err := registry.Open(l.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	task, err := reg.CreateTask(ctx, registry.Task{JiraKey: "PR-12341", Kind: "bug", Repo: "example/shop", Title: "Coupon rounding",
		State: registry.TaskActive, Stage: "publish", Branch: "zhuravel-PR-12341"})
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.TransitionTask(ctx, task.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", 4530) }); err != nil {
		t.Fatal(err)
	}
	fenqueue := func(kind string, payload any, state, result string) int64 {
		t.Helper()
		id, err := reg.EnqueueRequest(ctx, kind, payload)
		if err == nil && state != registry.RequestPending {
			err = reg.CompleteRequest(ctx, id, state, result)
		}
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	retry := fenqueue(factory.ReqRetry, factory.RetryPayload{TaskID: task.ID, Surface: "screen"}, registry.RequestPending, "")
	fixRefused := fenqueue(factory.ReqFix, factory.FixPayload{PRRef: factory.PRRef{Repo: "example/widget", Number: 12}}, registry.RequestFailed,
		"example/widget#12: a fix loop runs on it")
	fenqueue(factory.ReqFocus, factory.FocusPayload{Focused: true, PID: 1, At: time.Now()}, registry.RequestPending, "")
	ciPlan := fenqueue(factory.ReqFixCI, factory.FixCIPayload{PRRef: factory.PRRef{Repo: "example/shop", Number: 4530}, DryRun: true},
		registry.RequestPending, "")
	reg.Close()

	st := storetest.OpenFile(t, l.DB())
	menqueue := func(kind string, payload any, state, result string) int64 {
		t.Helper()
		id, err := st.EnqueueRequest(ctx, kind, payload)
		if err == nil && state != store.RequestPending {
			err = st.CompleteRequest(ctx, id, state, result)
		}
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	widget12 := engine.PRTarget{Repo: "example/widget", Number: 12}
	menqueue(engine.ReqStagingDeploy, engine.StagingDeployPayload{PRTarget: widget12, Envs: []string{"void"}, DryRun: true}, store.RequestDone,
		"dry run: would merge a1a1a1a into staging-void")
	deploy := menqueue(engine.ReqStagingDeploy, engine.StagingDeployPayload{PRTarget: widget12, Envs: []string{"void"}, Head: "a1a1a1a"},
		store.RequestPending, "")
	mergePlan := menqueue(engine.ReqFix, engine.FixPayload{PRTarget: engine.PRTarget{Ref: "example/widget#1"}, Mode: engine.FixModeMerge,
		DryRun: true}, store.RequestDone, "dry run: would merge master into the branch")
	withdrawn := menqueue(engine.ReqFix, engine.FixPayload{PRTarget: engine.PRTarget{Repo: "example/widget", Number: 1}}, store.RequestFailed,
		withdrawnWords)
	menqueue(engine.ReqReview, engine.ReviewPayload{PRTarget: engine.PRTarget{Repo: "example/shop", Number: 12}}, store.RequestPending, "")

	state := func(owner, name string, n int) factory.PRState {
		t.Helper()
		repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_" + name, Owner: owner, Name: name, Mode: store.RepoModePerPR})
		if err != nil {
			t.Fatal(err)
		}
		up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: fmt.Sprintf("PR_%s_%d", name, n), Number: n,
			URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d", owner, name, n), HeadSHA: "a1a1a1a", GHState: store.GHOpen,
			InitialState: store.PRReviewed, Identity: "zhuravel"})
		if err != nil {
			t.Fatal(err)
		}
		return factory.PRState{Ref: factory.PRRef{Repo: owner + "/" + name, Number: n}, ID: up.PR.ID, Title: "a PR", Found: true, DaemonUp: true,
			Watched: true, GHState: store.GHOpen, State: store.PRReviewed, AuthorLogin: "zhuravel"}
	}
	now := time.Now()
	src := &factoryScreenSource{c: loaded(t, dt.ctx), now: func() time.Time { return now }, magnum: statesMagnum{
		ownOnlyMagnum: ownOnlyMagnum{own: []factory.PRState{state("example", "widget", 12), state("example", "widget", 1)}},
		states:        map[factory.PRRef]factory.PRState{{Repo: "example/shop", Number: 4530}: state("example", "shop", 4530)}}}
	defer src.close()
	frame := func() (map[string][]askKey, tui.FactoryData) {
		t.Helper()
		d, err := src.Frame(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]askKey{}
		for _, r := range d.Rows {
			for _, a := range r.Asks {
				out[r.Key] = append(out[r.Key], askKey{a.Daemon, a.ID, a.Noun, a.Plan, a.State, a.Withdrawn})
			}
		}
		return out, d
	}
	got, d := frame()
	want := map[string][]askKey{
		"widget#12": {{tui.AskMagnum, deploy, "deploy", "", store.RequestPending, false},
			{tui.AskFactory, fixRefused, "fix", "", registry.RequestFailed, false}},
		"widget#1": {{tui.AskMagnum, withdrawn, "fix", "", store.RequestFailed, true},
			{tui.AskMagnum, mergePlan, "parent merge", "P", store.RequestDone, false}},
		"PR-12341": {{tui.AskFactory, ciPlan, "CI fix", "c", registry.RequestPending, false},
			{tui.AskFactory, retry, "retry", "", registry.RequestPending, false}},
	}
	for key, w := range want {
		g := got[key]
		byID := func(a, b askKey) int { return cmp.Or(cmpDaemon(a.daemon, b.daemon), cmp.Compare(a.id, b.id)) }
		slices.SortFunc(g, byID)
		slices.SortFunc(w, byID)
		if !slices.Equal(g, w) {
			t.Errorf("%s's asks %+v, want %+v", key, g, w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("rows with asks %v, want %d", got, len(want))
	}
	if d.Queued != 4 {
		t.Errorf("queued %d, want 4: magnum's deploy and review, the factory's retry and CI fix plan", d.Queued)
	}
	for _, r := range d.Rows {
		for _, a := range r.Asks {
			if a.ID == fixRefused && a.Daemon == tui.AskFactory && a.Words != "example/widget#12: a fix loop runs on it" {
				t.Errorf("the refusal's words %q", a.Words)
			}
		}
	}

	now = now.Add(askShownFor)
	got, _ = frame()
	for key, asks := range got {
		for _, a := range asks {
			if a.state != store.RequestPending {
				t.Errorf("%s keeps %+v %s after it was answered", key, a, askShownFor)
			}
		}
	}
	if len(got["widget#12"]) != 1 || len(got["PR-12341"]) != 2 || len(got["widget#1"]) != 0 {
		t.Errorf("after %s: %v, want the pending ones alone", askShownFor, got)
	}
}

// cmpDaemon orders magnum's asks before the factory's.
func cmpDaemon(a, b string) int {
	if a == b {
		return 0
	}
	if a == tui.AskMagnum {
		return -1
	}
	return 1
}
