package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// fixRow makes PR work id's owner row in the rig's agents store, as the
// copies' claim makes it (repository factory-fix/fix, number id, node id
// factory:fix:<id>, URL the PR's page, head the PR's head).
func (g *rig) fixRow(id int64, repo string, number int, head string) store.PR {
	g.t.Helper()
	r, err := g.st.UpsertRepo(g.ctx, store.Repo{NodeID: FixRowOwner, Owner: FixRowOwner, Name: FixRowName, WatchOwner: FixRowOwner,
		Mode: store.RepoModePerPR})
	if err != nil {
		g.t.Fatal(err)
	}
	title := repo + "#" + strconv.Itoa(number)
	up, err := g.st.UpsertPRFromGitHub(g.ctx, store.GitHubPR{RepoID: r.ID, NodeID: FixNode(id), Number: int(id),
		URL: "https://github.com/" + repo + "/pull/" + strconv.Itoa(number), HeadSHA: head, Title: &title, GHState: store.GHOpen,
		InitialState: store.PRClaiming, Identity: "factory"})
	if err != nil {
		g.t.Fatal(err)
	}
	return up.PR
}

// fixerAppDir is the gh config dir of the rig's fixer App.
const fixerAppDir = "/state/gh/fixer-app"

// fixerIdentity gives the rig's runtime the fixer App's env
// (Deps.IdentityEnv: its gh config dir) and git env (Deps.FixerEnv), as
// the daemon resolves its watch's fix identity, and restarts it.
func (g *rig) fixerIdentity() {
	g.identityEnv = func(name string) (map[string]string, error) {
		if name != "fixer-app" {
			return nil, agents.ErrNoIdentity
		}
		return map[string]string{"GH_CONFIG_DIR": fixerAppDir, "GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_HOST": "github.com"}, nil
	}
	g.fixerEnv = func(identity string) map[string]string {
		if identity != "fixer-app" {
			return nil
		}
		return map[string]string{"GIT_AUTHOR_NAME": "fixer-app[bot]", "MAGNUM_PUSH_NO_WORKFLOWS": "1"}
	}
	g.restart()
}

// fixerAgent is the herdr name of the fixer of PR work id.
func fixerAgent(id int64) string {
	return agents.TaggedAgentName(Tag, FixRowOwner+"/"+FixRowName, int(id), agents.Role(config.FactoryFixerRole))
}

// A PR's fix work hangs its fixer on a row of its own (factory-fix/fix,
// numbered by the pr_work id, which the copies' claim makes): its sessions
// are no task's roles, even when a task has the id the row's number is
// (ownerOf took the row's number for a task's id). Its turn's end is an
// event of the fix work's (Event.Work), never of that task's.
func TestAFixRowsSessionsAreNoTasksRoles(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	pr := g.fixRow(g.task.ID, "example/shop", 7, "b2b2b2b")
	role := g.role(config.FactoryFixerRole)
	role.Identity = "fixer-app"
	ws, err := g.r.mgr.EnsureWorkspace(g.ctx, pr, g.copy, nil, "factory fix example/shop#7", []config.Role{role})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.mgr.StartAgent(g.ctx, pr, role, ws.Panes[agents.Role(role.Name)], ""); err != nil {
		t.Fatal(err)
	}
	run, err := g.r.mgr.NewRun(g.ctx, pr, agents.Role(role.Name), store.RunFix, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.mgr.Submit(g.ctx, run, "Fix the findings."); err != nil {
		t.Fatal(err)
	}
	g.observe() // at work
	g.h.setStatus(fixerAgent(g.task.ID), herdr.StatusIdle)
	evs := g.observeN(3)
	if i := slices.IndexFunc(evs, func(ev Event) bool { return ev.TaskID == g.task.ID }); i >= 0 {
		t.Fatalf("the fixer's turn ended as an event of task %d: %+v", g.task.ID, evs[i])
	}
	i := slices.IndexFunc(evs, func(ev Event) bool { return ev.Work == g.task.ID && ev.Kind == EventEnded && ev.RunID == run.ID })
	if i < 0 {
		t.Fatalf("events %+v, want the end of run %s of the fix work %d", evs, run.ID, g.task.ID)
	}
	if evs[i].TaskID != 0 {
		t.Errorf("the fix work's event names task %d", evs[i].TaskID)
	}
	if id, ok := FixWorkOf(pr.NodeID); !ok || id != g.task.ID {
		t.Errorf("FixWorkOf(%s) = %d, %v", pr.NodeID, id, ok)
	}
	if _, ok := OwnerTask(pr.NodeID); ok {
		t.Errorf("OwnerTask(%s) names a task", pr.NodeID)
	}
}

// The fixer's turn (StartFixer, the port of the engine's fixStart): in the
// factory's herdr session, in a workspace of its own named for the PR with
// the fixer's pane alone (TestTheFixJobLaysOutOnlyTheFixersPane), in the
// checkout the claim gave the PR, as its watch's fix identity: the App's gh
// config dir, every other GitHub token blank, the App's git env, and the
// MAGNUM_* variables its push reads. Its run is of kind fix, the lane
// records it before the prompt goes out, and the prompt names the push line
// and the login the fixer acts as. A record that fails abandons the run and
// sends nothing; a fix role whose identity does not resolve starts no
// agent.
func TestAFixersTurnRunsInItsOwnWorkspaceAsItsFixIdentity(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	const head = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	pr := g.fixRow(7, "example/shop", 41, head)
	role := g.role(config.FactoryFixerRole)
	role.Identity = "fixer-app"
	env := map[string]string{"MAGNUM_PR_URL": "https://github.com/example/shop/pull/41", "MAGNUM_PUSH_BRANCH": "fix-totals",
		"GITHUB_TOKEN": "ghp_abcdefghijklmnopqrstuvwxyz0123456789"}
	var recorded []string
	start := FixerStart{Work: 7, Key: "example/shop#41", Checkout: g.copy, Env: env, Role: role, Cycle: 1,
		Input: agents.FixPromptInput{HeadRef: "fix-totals", PushCommand: "magnum push --checkout " + g.copy, FixerLogin: "fixer-app[bot]",
			ReviewURL: "https://github.com/example/shop/pull/41#pullrequestreview-9", ReviewFile: "/reviews/review.json", ReviewerLogin: "talkable[bot]",
			OwnPR: true},
		External: "external-threads.json",
		Record: func(_ context.Context, run store.Run) error {
			if len(g.h.promptTexts()) != 0 {
				t.Error("the prompt went out before the lane recorded the run")
			}
			recorded = append(recorded, run.ID)
			dir := filepath.Dir(store.Deref(run.ReportPath))
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, "external-threads.json"), []byte("{}\n"), 0o600)
		}}
	turn, err := g.r.StartFixer(g.ctx, start)
	if err != nil {
		t.Fatalf("StartFixer: %v", err)
	}
	if len(recorded) != 1 || recorded[0] != turn.Run || turn.Report == "" {
		t.Fatalf("the lane recorded %v; the turn is %+v", recorded, turn)
	}
	run := g.storeRun(turn.Run)
	if run.Kind != store.RunFix || run.TargetSHA != head || run.PRID != pr.ID {
		t.Fatalf("the fixer's run = %+v, want a fix run of the row at %s", run, head)
	}
	snap, err := g.h.Snapshot(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ws herdr.Workspace
	for _, w := range snap.Workspaces {
		if w.Label == "factory fix example/shop#41" {
			ws = w
		}
	}
	if ws.ID == "" {
		t.Fatalf("no workspace labeled for the PR: %+v", snap.Workspaces)
	}
	var panes []herdr.Pane
	for _, p := range snap.Panes {
		if p.WorkspaceID == ws.ID {
			panes = append(panes, p)
		}
	}
	if len(panes) != 1 || panes[0].ID != turn.Pane || panes[0].Cwd != g.copy {
		t.Fatalf("the fixer's workspace has panes %+v, want the fixer's alone in %s", panes, g.copy)
	}
	s, err := g.st.LiveSessionByPRRole(g.ctx, pr.ID, config.FactoryFixerRole)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"GH_CONFIG_DIR": fixerAppDir, "GITHUB_TOKEN": "", "GH_TOKEN": "", "GIT_AUTHOR_NAME": "fixer-app[bot]",
		"MAGNUM_PUSH_BRANCH": "fix-totals", "MAGNUM_PR_URL": "https://github.com/example/shop/pull/41"} {
		if got, ok := s.Env[k]; !ok || got != v {
			t.Errorf("the fixer's pane has %s = %q (set %v), want %q", k, got, ok, v)
		}
	}
	prompts := g.h.promptTexts()
	if len(prompts) != 1 || !strings.Contains(prompts[0], "magnum push --checkout "+g.copy) || !strings.Contains(prompts[0], "fixer-app[bot]") ||
		!strings.Contains(prompts[0], turn.Report) {
		t.Fatalf("the fixer's prompt %q, want its push line, its login and its report", prompts)
	}
	// T4a.3a: the external file the lane wrote beside the run's report is the
	// one the prompt names (FixerStart.External).
	if external := filepath.Join(filepath.Dir(turn.Report), "external-threads.json"); !strings.Contains(prompts[0], external) {
		t.Fatalf("the fixer's prompt %q, want it to name %s", prompts, external)
	}

	// One the lane could not write is named nowhere.
	g.fixRow(10, "example/shop", 44, head)
	none := start
	none.Work, none.Key, none.Record = 10, "example/shop#44", nil
	unwritten, err := g.r.StartFixer(g.ctx, none)
	if err != nil {
		t.Fatalf("StartFixer: %v", err)
	}
	if prompts := g.h.promptTexts(); len(prompts) != 2 || strings.Contains(prompts[1], filepath.Join(filepath.Dir(unwritten.Report), "external-threads.json")) {
		t.Fatalf("the prompt names an external file the lane did not write: %q", prompts)
	}

	g.fixRow(8, "example/shop", 42, head)
	start.Work, start.Key = 8, "example/shop#42"
	start.Record = func(context.Context, store.Run) error { return errors.New("disk full") }
	if _, err := g.r.StartFixer(g.ctx, start); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("StartFixer whose record fails = %v", err)
	}
	if n := len(g.h.promptTexts()); n != 2 {
		t.Fatalf("%d prompts went out, want none for the run the lane could not record", n-2)
	}

	g.fixRow(9, "example/shop", 43, head)
	start.Work, start.Key, start.Record = 9, "example/shop#43", nil
	start.Role.Identity = "no-such-app"
	starts := len(g.h.startCalls())
	if _, err := g.r.StartFixer(g.ctx, start); err == nil {
		t.Fatal("a fixer whose identity does not resolve started")
	}
	if n := len(g.h.startCalls()); n != starts {
		t.Fatalf("%d agents started for a fixer whose identity does not resolve", n-starts)
	}
}

// startFixerTurn starts a fixer's turn on PR work id (its owner row made
// first, as the claim makes it) as the fixer App, and returns it.
func (g *rig) startFixerTurn(id int64, number int) FixerTurn {
	g.t.Helper()
	g.fixRow(id, "example/shop", number, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	role := g.role(config.FactoryFixerRole)
	role.Identity = "fixer-app"
	turn, err := g.r.StartFixer(g.ctx, FixerStart{Work: id, Key: "example/shop#" + strconv.Itoa(number), Checkout: g.copy, Role: role,
		Cycle: 1, Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-1",
			ReviewFile: "/reviews/review.json", OwnPR: true}})
	if err != nil {
		g.t.Fatalf("StartFixer: %v", err)
	}
	return turn
}

// A fixer stuck on a dialog the factory does not answer is a blocked event
// of its fix work (Event.Work), once per blocked spell, as a task's role's
// is (the reviewer's condition 4 on T4a.2): ownerOf's errFixRow returned
// nothing for it, so a fixer stuck on a dialog said nothing for its whole
// timeout. No key is sent to the dialog, and no task's event names it.
func TestAFixerStuckOnADialogRaisesABlockedEvent(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	turn := g.startFixerTurn(5, 7)
	g.observe()
	before := len(g.h.keyCalls())
	name := fixerAgent(5)
	g.h.screen(name, "Select a theme\n❯ 1. Dark\n  2. Light\nPress enter to confirm\n")
	g.h.setStatus(name, herdr.StatusBlocked)
	evs := g.observeN(3)
	blocked := only(evs, EventBlocked)
	if len(blocked) != 1 || blocked[0].Work != 5 || blocked[0].TaskID != 0 || blocked[0].RunID != turn.Run ||
		blocked[0].Reason != "dialog: Press enter to confirm" {
		t.Fatalf("events %+v, want one blocked event of the fix work 5 naming the dialog", evs)
	}
	if keys := g.h.keyCalls()[before:]; len(keys) != 0 {
		t.Fatalf("keys %+v went to a dialog the factory does not answer", keys)
	}
	// FixerRun says the pane is blocked while herdr shows it so, which the
	// fix lane's alert of the dialog stands on (fix_alerts.go).
	if st, err := g.r.FixerRun(g.ctx, turn.Run); err != nil || !st.Blocked || st.Lost {
		t.Fatalf("FixerRun = %+v, %v; want the run blocked", st, err)
	}
	g.h.setStatus(name, herdr.StatusWorking)
	g.observe()
	if st, err := g.r.FixerRun(g.ctx, turn.Run); err != nil || st.Blocked {
		t.Fatalf("FixerRun = %+v, %v; want the run no longer blocked once the pane works", st, err)
	}
	g.h.setStatus(name, herdr.StatusBlocked)
	if again := only(g.observeN(2), EventBlocked); len(again) != 1 || again[0].Work != 5 {
		t.Fatalf("a second blocked spell gave %+v, want one more event", again)
	}

	// An overload on a fixer's blocked screen is its kind's pause, as for a
	// task's role: the fix work's paused event, and its run abandoned as
	// paused, which the fix lane waits out and goes on from.
	turn = g.startFixerTurn(6, 8)
	g.observe()
	other := fixerAgent(6)
	g.h.screen(other, `  ⎿  API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`+"\n")
	g.h.setStatus(other, herdr.StatusBlocked)
	paused := only(g.observeN(3), EventPaused)
	if len(paused) != 1 || paused[0].Work != 6 || !strings.Contains(paused[0].Reason, "overload") {
		t.Fatalf("paused events %+v, want the fix work 6's", paused)
	}
	if run := g.storeRun(turn.Run); run.State != store.RunAbandoned || !strings.HasPrefix(store.Deref(run.Error), PausedPrefix) {
		t.Fatalf("the paused fixer's run is %s (%s), want abandoned as paused", run.State, store.Deref(run.Error))
	}
}

// FixAtWork names who of PR work's fixer is at work in its fix checkout, as
// AtWork does for a task's copy, so the carry's move of the checkout waits
// (P3-2 of the carry's review): the fixer whose run is in flight, then you
// in its pane (you typed into it within the human cooldown); a fixer at
// rest between the turns of a held cycle, and a work whose row was never
// made, have nobody at work. Mutant: FixAtWork reading the runs alone.
func TestFixAtWorkNamesTheFixersRunAndYouInItsPane(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	if role, you, err := g.r.FixAtWork(g.ctx, 5); err != nil || role != "" || you {
		t.Fatalf("FixAtWork before the row = %q, %v, %v; want nobody", role, you, err)
	}
	turn := g.startFixerTurn(5, 7)
	if role, you, err := g.r.FixAtWork(g.ctx, 5); err != nil || role != config.FactoryFixerRole || you {
		t.Fatalf("FixAtWork with the fixer's prompt in flight = %q, %v, %v; want the fixer", role, you, err)
	}
	if err := g.st.TransitionRun(g.ctx, turn.Run, nil, store.RunEnded, nil); err != nil {
		t.Fatal(err)
	}
	if role, you, err := g.r.FixAtWork(g.ctx, 5); err != nil || role != "" || you {
		t.Fatalf("FixAtWork with the fixer at rest = %q, %v, %v; want nobody", role, you, err)
	}
	pr, err := fixRowIn(g.ctx, g.st, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.st.UpdatePR(g.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", g.clock.Now()) }); err != nil {
		t.Fatal(err)
	}
	if role, you, err := g.r.FixAtWork(g.ctx, 5); err != nil || role != config.FactoryFixerRole || !you {
		t.Fatalf("FixAtWork as you type into the fixer's pane = %q, %v, %v; want you, in the fixer's pane", role, you, err)
	}
	g.clock.Add(g.cfg.Daemon.HumanCooldown.Duration + time.Second)
	if role, you, err := g.r.FixAtWork(g.ctx, 5); err != nil || role != "" || you {
		t.Fatalf("FixAtWork a cooldown after you typed = %q, %v, %v; want nobody", role, you, err)
	}
}
