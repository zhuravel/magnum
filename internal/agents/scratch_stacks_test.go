package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/dockerx"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
)

// fakeStacks is the machine's Docker as the scratch removals see it: the
// stacks it lists (or the error it fails with), the downs asked of it, and
// whether each down found its stack's compose file still there.
type fakeStacks struct {
	mu       sync.Mutex
	list     []dockerx.Stack
	listErr  error
	downErr  error
	lists    int
	downs    []string
	fileThen map[string]bool // project: its working directory's compose.yml existed at its down
}

func (f *fakeStacks) Stacks(context.Context) ([]dockerx.Stack, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return slices.Clone(f.list), f.listErr
}

func (f *fakeStacks) Down(_ context.Context, s dockerx.Stack) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.downs = append(f.downs, s.Project)
	if f.fileThen == nil {
		f.fileThen = map[string]bool{}
	}
	_, err := os.Stat(filepath.Join(s.Dir, "compose.yml"))
	f.fileThen[s.Project] = err == nil
	return f.downErr
}

func (f *fakeStacks) downed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.downs)
}

// stack is a compose project of three containers started in dir.
func stack(project, dir string) dockerx.Stack {
	s := dockerx.Stack{Project: project, Dir: dir}
	for _, svc := range []string{"app", "db", "redis"} {
		s.Containers = append(s.Containers, dockerx.Container{Name: project + "-" + svc + "-1", State: "running", Dir: dir,
			Files: []string{filepath.Join(dir, "compose.yml")}})
	}
	return s
}

// composeDir makes dir with a compose.yml in it.
func composeDir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// prSubject is the subject of the env's PR, as its events carry it.
func (e *env) prSubject() string {
	return fmt.Sprintf("pr:%s/%s#%d", e.repo.Owner, e.repo.Name, e.pr.Number)
}

// stackEvents are the events of kind, whatever their subject.
func (e *env) stackEvents(kind string) []store.Event {
	e.t.Helper()
	evs, err := e.st.EventsOfKindsSince(e.ctx, time.Time{}, kind)
	if err != nil {
		e.t.Fatal(err)
	}
	return evs
}

// The 2026-12-15 case: a review agent started a compose stack (an app,
// postgres, redis) in its scratch folder, the round ended and magnum emptied
// and later removed the folder, and the containers ran on for six days,
// holding 7.5 GB in the Docker VM. Now a round's end ends a stack whose
// containers all started in an idle pane's folder before it empties the
// folder (its compose file still there), with one event on the PR's subject
// naming the project, the containers and the folder; a stack in a working
// pane's folder, one with a container outside the folder and the
// operator's own stack stay up.
func TestARoundsEndEndsTheDockerStackAnAgentLeftInItsScratchFolderBeforeEmptyingIt(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	idle, working := e.session(RoleClaude), e.session(RoleCodexReview)
	if err := e.st.UpdateSession(e.ctx, working.ID, func(u *store.SessionUpdate) { u.Set("agent_status", "working") }); err != nil {
		t.Fatal(err)
	}
	idleDir, workingDir := idle.Env[scratch.EnvDir], working.Env[scratch.EnvDir]
	shop := composeDir(t, filepath.Join(idleDir, "shop"))
	half := stack("half", composeDir(t, filepath.Join(idleDir, "half")))
	half.Containers[2].Dir, half.Containers[2].Files = "/Users/alice/half", nil
	f := &fakeStacks{list: []dockerx.Stack{
		stack("shop-e2e", shop),
		stack("busy7", composeDir(t, filepath.Join(workingDir, "app"))),
		half,
		stack("mine", "/Users/alice/mine"),
	}}
	e.m.d.Stacks = f

	if err := e.m.TidyScratch(e.ctx, e.pr); err != nil {
		t.Fatal(err)
	}
	if got := f.downed(); !slices.Equal(got, []string{"shop-e2e"}) {
		t.Fatalf("ended %v, want only the idle pane's stack", got)
	}
	if !f.fileThen["shop-e2e"] {
		t.Fatal("the stack was ended after its folder was emptied, want before")
	}
	if _, err := os.Stat(shop); !os.IsNotExist(err) {
		t.Fatalf("the idle pane's folder still holds %s: %v", shop, err)
	}
	evs := e.stackEvents(EventScratchStackEnded)
	if len(evs) != 1 || evs[0].Level != "warn" || store.Deref(evs[0].Subject) != e.prSubject() {
		t.Fatalf("stack events = %+v, want one warning on the PR", evs)
	}
	for _, want := range []string{"shop-e2e", "shop-e2e-app-1, shop-e2e-db-1, shop-e2e-redis-1", shop} {
		if !strings.Contains(evs[0].Message, want) {
			t.Fatalf("event message %q does not name %q", evs[0].Message, want)
		}
	}
	var data struct {
		Project    string   `json:"project"`
		Containers []string `json:"containers"`
		Dir        string   `json:"dir"`
		Folder     string   `json:"folder"`
		Role       string   `json:"role"`
	}
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || data.Project != "shop-e2e" || len(data.Containers) != 3 ||
		data.Dir != shop || data.Folder != idleDir || data.Role != string(RoleClaude) {
		t.Fatalf("event data = %+v (%v)", data, err)
	}
	if f.lists != 1 {
		t.Fatalf("listed the stacks %d times for one round's end, want once", f.lists)
	}
}

// A session's retire ends the stack its folder holds before the folder
// goes; a stack in another session's folder stays.
func TestARetiredSessionsFolderEndsItsDockerStackBeforeItGoes(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	for _, r := range []Role{RoleJudge, RoleClaude} {
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(r), store.Deref(e.session(r).HerdrPaneID), ""); err != nil {
			t.Fatal(err)
		}
	}
	s, other := e.session(RoleClaude), e.session(RoleJudge)
	dir := s.Env[scratch.EnvDir]
	f := &fakeStacks{list: []dockerx.Stack{
		stack("shop-e2e", composeDir(t, filepath.Join(dir, "shop"))),
		stack("judge3", composeDir(t, filepath.Join(other.Env[scratch.EnvDir], "x"))),
	}}
	e.m.d.Stacks = f
	if err := e.m.Quit(e.ctx, s); err != nil {
		t.Fatal(err)
	}
	if got := f.downed(); !slices.Equal(got, []string{"shop-e2e"}) || !f.fileThen["shop-e2e"] {
		t.Fatalf("ended %v (file then %v), want the retired session's stack, before its folder went", got, f.fileThen)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the retired session's folder: %v, want it removed", err)
	}
}

// The sweep catches the stacks left earlier: in its own scratch roots, a
// stack whose folder is gone, or that no starting, live or lost session owns
// and is as old as the sweep removes, is ended, on the subject of the PR
// whose session last named the folder (else the daemon's); a live session's
// folder, a folder younger than an hour, the factory's root and the
// operator's own stack keep theirs.
func TestTheSweepEndsTheStacksOfFoldersNoLiveRoundOwnsAndLeavesTheRest(t *testing.T) {
	e := newEnv(t)
	vol, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	live := e.session(RoleClaude).Env[scratch.EnvDir]
	root := filepath.Dir(live)
	gone := filepath.Join(root, "abcdefgh") // removed with its session's retire, its stack left up
	if _, err := e.st.CreateSession(e.ctx, store.Session{PRID: e.pr.ID, Role: "codex-judge", State: store.SessionClosed,
		Env: map[string]string{scratch.EnvDir: gone}}); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(root, "bcdefghi")
	young := filepath.Join(root, "cdefghij")
	factory := filepath.Join(vol, scratch.Top, scratch.Factory, "abcdefgh")
	f := &fakeStacks{list: []dockerx.Stack{
		stack("gone1", filepath.Join(gone, "shop")),
		stack("old1", composeDir(t, filepath.Join(old, "shop"))),
		stack("young1", composeDir(t, filepath.Join(young, "shop"))),
		stack("live1", composeDir(t, filepath.Join(live, "shop"))),
		stack("factory1", composeDir(t, filepath.Join(factory, "shop"))),
		stack("mine", "/Users/alice/mine"),
	}}
	now := e.clock.Now()
	for _, d := range []string{old, live, factory} {
		if err := os.Chtimes(d, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(young, now.Add(-10*time.Minute), now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	e.m.d.Scratch = e.newScratch() // a new daemon: nothing held
	e.m.d.Stacks = f
	if err := e.m.SweepScratch(e.ctx, []string{slot}); err != nil {
		t.Fatal(err)
	}
	if got := f.downed(); !slices.Equal(got, []string{"gone1", "old1"}) {
		t.Fatalf("ended %v, want the stacks of the gone folder and the old orphan", got)
	}
	if !f.fileThen["old1"] {
		t.Fatal("the old orphan's stack was ended after the sweep removed its folder, want before")
	}
	subjects := map[string]string{}
	for _, ev := range e.stackEvents(EventScratchStackEnded) {
		var d struct {
			Project string `json:"project"`
		}
		_ = json.Unmarshal(ev.Data, &d)
		subjects[d.Project] = store.Deref(ev.Subject)
	}
	if subjects["gone1"] != e.prSubject() || subjects["old1"] != "" || len(subjects) != 2 {
		t.Fatalf("stack events' subjects = %v, want gone1 on its PR and old1 on the daemon's", subjects)
	}
}

// Docker stopped, its list failing or a down failing never holds the
// scratch cleanup: the folder is emptied all the same, a failed down is one
// warning naming the stack, and a stopped Docker records nothing.
func TestDockerStoppedOrFailingNeverHoldsTheScratchCleanup(t *testing.T) {
	for _, tc := range []struct {
		name             string
		listErr, downErr error
		failed           int
	}{
		{name: "stopped", listErr: dockerx.ErrNotRunning},
		{name: "list fails", listErr: errors.New("docker ps exited 1: permission denied")},
		{name: "down fails", downErr: errors.New("docker compose down exited 1: no such service"), failed: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			_, slot := e.scratchVolume()
			e.scratchWorkspace(slot)
			dir := e.session(RoleClaude).Env[scratch.EnvDir]
			shop := composeDir(t, filepath.Join(dir, "shop"))
			e.m.d.Stacks = &fakeStacks{list: []dockerx.Stack{stack("shop-e2e", shop)}, listErr: tc.listErr, downErr: tc.downErr}
			if err := e.m.TidyScratch(e.ctx, e.pr); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(shop); !os.IsNotExist(err) {
				t.Fatalf("the folder still holds %s: %v", shop, err)
			}
			evs := e.stackEvents(EventScratchStackFailed)
			if len(evs) != tc.failed || len(e.stackEvents(EventScratchStackEnded)) != 0 {
				t.Fatalf("%d failure events, want %d; %d ended", len(evs), tc.failed, len(e.stackEvents(EventScratchStackEnded)))
			}
			if tc.failed > 0 && (evs[0].Level != "warn" || !strings.Contains(evs[0].Message, "shop-e2e") || !strings.Contains(evs[0].Message, "no such service")) {
				t.Fatalf("failure event = %+v", evs[0])
			}
		})
	}
}
