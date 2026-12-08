package runtime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/agents/agentstest"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The gate of the runtime's agents manager (gate.go) reads the whole work
// of a task or a PR's work: the factory's agents store and, for each of
// its PRs, magnum's registry, read only.

// magnumSID is the conversation of magnum's Codex judge of the task's PR
// that refused, in magnum's registry, with no flag set.
const magnumSID = "6a1d5e0c-0000-4000-8000-0000000000d1"

// magnumRefusal links the rig's task to talkable/talkable#41 and records,
// in magnum's registry of the rig's layout, the PR with a closed Codex
// judge session whose rollout (in a Codex home of its own) holds a refusal,
// and no flag.
func (g *rig) magnumRefusal() {
	g.t.Helper()
	if err := g.reg.LinkPR(g.ctx, registry.PRLink{TaskID: g.task.ID, Repo: "talkable/talkable", Number: 41, Branch: "fix/pr-12345"}); err != nil {
		g.t.Fatal(err)
	}
	live := storetest.OpenFile(g.t, g.layout.DB())
	defer live.Close()
	repo, err := live.UpsertRepo(g.ctx, store.Repo{NodeID: "R_talkable", Owner: "talkable", Name: "talkable", Mode: store.RepoModePerPR})
	if err != nil {
		g.t.Fatal(err)
	}
	up, err := live.UpsertPRFromGitHub(g.ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_41", Number: 41,
		URL: "https://github.com/talkable/talkable/pull/41", HeadSHA: "abc41", GHState: store.GHOpen, InitialState: store.PRQueued,
		Identity: "zhuravel"})
	if err != nil {
		g.t.Fatal(err)
	}
	home := g.t.TempDir()
	at := g.clock.Now().Add(-time.Hour)
	if _, err := live.CreateSession(g.ctx, store.Session{PRID: up.PR.ID, Role: "codex-judge", AgentKind: new(agents.KindCodex),
		SessionID: new(magnumSID), State: store.SessionClosed, StartedAt: at, Env: map[string]string{"CODEX_HOME": home}}); err != nil {
		g.t.Fatal(err)
	}
	agentstest.RefusedRollout(g.t, home, magnumSID, at)
}

// The T6 fix-2 review's P2-1 and P2-2 through the gate, at a runtime
// launch: a Codex judge of the task's published PR that refused in
// magnum's registry, unread there and unflagged, refuses the task before
// any Codex role of it starts. The launch of fx-cause starts its Claude
// fallback alone, the next Observe has fx-cause's refusal on the session's
// surface (the engine marks the task), and the task's Codex roles run as
// their fallback from now on.
func TestALaunchReadsTheTasksPRSessionsInMagnumsRegistryFirst(t *testing.T) {
	g := newRig(t)
	g.magnumRefusal()
	starts := len(g.h.startCalls())
	g.launch("fx-cause")
	got := g.h.startCalls()[starts:]
	if len(got) != 1 || !strings.Contains(got[0].Name, "-fx-cause-claude-") {
		t.Fatalf("started %+v, want fx-cause-claude alone", got)
	}
	r := only(g.observe(), EventRefused)
	if len(r) != 1 || r[0].Role != "fx-cause" || r[0].TaskID != g.task.ID || r[0].Surface != SurfaceSession ||
		!strings.Contains(r[0].Reason, agentstest.RefusalWords) {
		t.Fatalf("refusals %+v, want fx-cause's of the task on the session's surface", r)
	}
	if runs, err := g.r.RunsAs(g.task, g.role("fx-cause")); err != nil || runs.Name != "fx-cause-claude" {
		t.Fatalf("fx-cause runs as %q (%v), want fx-cause-claude", runs.Name, err)
	}
}

// The runtime's manager reads, before a Codex start or text on a task's
// row, magnum's sessions of the task's PR (its reader: refusals), and so
// does the engine's read of the task's work (WorkRefusal), each naming
// magnum's registry; the work's sessions a local round's manager reads
// (WorkSessions) are the agents store's, named the factory's, and
// magnum's.
func TestTheRuntimesGateReadsMagnumsSessionsOfTheTasksPR(t *testing.T) {
	g := newRig(t)
	g.launch("fx-cause")
	if err := g.r.WorkRefusal(g.ctx, g.task.ID, 0); err != nil {
		t.Fatalf("WorkRefusal of a clean task = %v, want nil", err)
	}
	g.magnumRefusal()
	for name, err := range map[string]error{"the manager's gate": g.r.mgr.WorkRefusal(g.ctx, g.owner().ID),
		"WorkRefusal": g.r.WorkRefusal(g.ctx, g.task.ID, 0)} {
		rerr, ok := errors.AsType[*agents.RefusedError](err)
		if !ok || rerr.Own() || rerr.Registry != app.RegistryReview || rerr.Role != "codex-judge" {
			t.Fatalf("%s = %v, want magnum's codex-judge refusal", name, err)
		}
	}
	ws, err := g.r.WorkSessions(g.ctx, g.task.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var where []string
	for _, w := range ws {
		where = append(where, w.Registry+"/"+w.Session.Role)
	}
	if want := []string{app.RegistryFactory + "/fx-cause", app.RegistryReview + "/codex-judge"}; strings.Join(where, ",") != strings.Join(want, ",") {
		t.Fatalf("the work's sessions %v, want %v", where, want)
	}
}

// A text the gate refused for a session of magnum's registry ends the
// text's run refused by the run's role, and reads no row of the agents
// store by the refused session's id, which names a row of magnum's: the
// store's session of that id (another role's, live) is left alone.
func TestATextRefusedForASessionOfMagnumsRegistryReadsNoRowOfItsID(t *testing.T) {
	g := newRig(t)
	g.launch("fx-cause", "fx-repro")
	g.h.setSession(g.agent("fx-cause"), lateSID)
	g.observe()
	other := g.session("fx-repro")
	id := g.send("fx-cause", turnPrompt)
	te := agents.TurnError{Message: agentstest.RefusalWords, Info: agents.CodexCyberPolicy}
	err := fmt.Errorf("agents: submit %s: %w", id, &agents.RefusedError{Session: other.ID, Role: "codex-judge", End: te,
		Registry: app.RegistryReview})
	if !g.r.refusedSend(g.ctx, id, err) {
		t.Fatal("refusedSend = false, want the refusal taken")
	}
	r := only(g.r.drain(), EventRefused)
	if len(r) != 1 || r[0].Role != "fx-cause" || r[0].RunID != id || r[0].TaskID != g.task.ID {
		t.Fatalf("refusals %+v, want fx-cause's run %s", r, id)
	}
	run, err := g.st.RunByID(g.ctx, id)
	if err != nil || run.State != store.RunAbandoned || !strings.HasPrefix(store.Deref(run.Error), "refused: ") {
		t.Fatalf("the refused run %+v (%v), want abandoned as refused", run, err)
	}
	if s, err := g.st.SessionByID(g.ctx, other.ID); err != nil || s.State != store.SessionLive {
		t.Fatalf("fx-repro's session %+v (%v), want it live: the refusal names a row of magnum's registry", s, err)
	}
}

// A read of the task's work that cannot tell (magnum's registry, here a
// file that is no database) holds the launch of a Codex role: nothing
// starts, and the wait names its way out, `magnum factory codex-never`
// (the T6 fix-2 review's P3-2).
func TestALaunchWhoseWorkCannotBeReadWaitsNamingTheWayOut(t *testing.T) {
	g := newRig(t)
	if err := g.reg.LinkPR(g.ctx, registry.PRLink{TaskID: g.task.ID, Repo: "talkable/talkable", Number: 41, Branch: "fix/pr-12345"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(g.layout.DB()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(g.layout.DB(), []byte("no database"), 0o600); err != nil {
		t.Fatal(err)
	}
	starts := len(g.h.startCalls())
	err := g.r.Launch(g.ctx, g.task, g.attempt, g.claimed(), g.roles("fx-cause"))
	w, ok := errors.AsType[*WaitError](err)
	if !ok || w.Who != "codex refusal" || !strings.Contains(w.What, "magnum factory codex-never") {
		t.Fatalf("Launch = %v, want the read's wait naming its way out", err)
	}
	if got := g.h.startCalls()[starts:]; len(got) != 0 {
		t.Fatalf("started %+v while the task's work cannot be read, want nothing", got)
	}
	if err := g.r.WorkRefusal(g.ctx, g.task.ID, 0); !errors.Is(err, agents.ErrRefusalUnknown) {
		t.Fatalf("WorkRefusal = %v, want ErrRefusalUnknown: a work that cannot be read is never clear", err)
	}
}
