package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// askFixPrompt is the prompt the rig's asks of a PR work's fix row hand the
// role.
const askFixPrompt = "Walk the pages the fix changed in the fix copy and save one screenshot of each."

// askFixRole is the role the rig's fix-row asks start: a Claude walker.
const askFixRole = "fx-qa-staging"

// askFixWork makes PR work id's fix row (as the copies' claim does) and
// returns the work as the fix lane holds it.
func (g *rig) askFixWork(id int64, number int) (registry.PRWork, store.PR) {
	g.t.Helper()
	pr := g.fixRow(id, "example/shop", number, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	return registry.PRWork{ID: id, Repo: "example/shop", Number: number}, pr
}

// askFixAgent is the herdr name of role's agent on PR work id's fix row.
func askFixAgent(id int64, role string) string {
	return agents.TaggedAgentName(Tag, FixRowOwner+"/"+FixRowName, int(id), agents.Role(role))
}

// AskFix starts the role on the PR work's fix row, in a pane whose working
// directory is the folder the caller gives (the fix copy) and whose env has
// the env the caller adds (the retake walker's browser and shims) laid over
// the pane's own, and sends it the prompt once. No liaison row is made: a
// PR work has no task to talk with.
func TestAskFixStartsTheRoleInTheGivenFolderOnTheFixRow(t *testing.T) {
	g := newRig(t)
	w, pr := g.askFixWork(7, 41)
	dir := t.TempDir()
	env := map[string]string{"AGENT_BROWSER_CDP": "http://127.0.0.1:9333", "PATH": "/state/factory-shims/retake:/usr/bin"}
	pane, err := g.r.AskFix(g.ctx, w, g.role(askFixRole), askFixPrompt, dir, env)
	if err != nil || pane == "" {
		t.Fatalf("AskFix = %q, %v", pane, err)
	}
	if s := g.h.startCalls(); len(s) != 1 || s[0].Name != askFixAgent(7, askFixRole) || s[0].PaneID != pane {
		t.Fatalf("agents started %+v, want %s's on the fix row in pane %s", s, askFixRole, pane)
	}
	if p := g.h.promptTexts(); len(p) != 1 || p[0] != askFixPrompt {
		t.Fatalf("prompts %q, want the ask's once", p)
	}
	s, err := g.st.LiveSessionByPRRole(g.ctx, pr.ID, askFixRole)
	if err != nil || store.Deref(s.HerdrPaneID) != pane || store.Deref(s.Cwd) != dir {
		t.Fatalf("the fix row's session %+v (%v), want it live in pane %s in %s", s, err, pane, dir)
	}
	for k, v := range env {
		if s.Env[k] != v {
			t.Errorf("the pane's env has %s = %q, want %q", k, s.Env[k], v)
		}
	}
	snap, err := g.h.Snapshot(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var cwd, label string
	for _, p := range snap.Panes {
		if p.ID == pane {
			cwd = p.Cwd
			for _, ws := range snap.Workspaces {
				if ws.ID == p.WorkspaceID {
					label = ws.Label
				}
			}
		}
	}
	if cwd != dir || label != FixerLabel("example/shop#41") {
		t.Fatalf("the pane works in %q in workspace %q, want %s in %q", cwd, label, dir, FixerLabel("example/shop#41"))
	}
	if _, err := liaisonRowIn(g.ctx, g.st, 7); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the liaison's row of task 7 = %v, want none: a fix row's ask makes no liaison", err)
	}
}

// A second AskFix of a role whose live session already got its prompt
// sends nothing (firstPromptDue): the session is the earlier turn's, which
// its caller parks (EndAskFix) before a next turn starts a fresh one.
func TestASecondAskFixOfALiveSessionWhoseFirstPromptWentOutSendsNothing(t *testing.T) {
	g := newRig(t)
	w, _ := g.askFixWork(7, 41)
	role := g.role(askFixRole)
	first, err := g.r.AskFix(g.ctx, w, role, askFixPrompt, g.copy, nil)
	if err != nil {
		t.Fatalf("AskFix: %v", err)
	}
	g.h.setSession(askFixAgent(7, askFixRole), "sid-askfix")
	second, err := g.r.AskFix(g.ctx, w, role, askFixPrompt+" Again.", g.copy, nil)
	if err != nil || second != first {
		t.Fatalf("the second AskFix = %q, %v, want the first one's pane %q", second, err, first)
	}
	if p := g.h.promptTexts(); len(p) != 1 || p[0] != askFixPrompt {
		t.Fatalf("prompts %q, want the first alone", p)
	}
	if s := g.h.startCalls(); len(s) != 1 {
		t.Fatalf("agents started %+v, want the one the first ask started", s)
	}
}

// EndAskFix parks the session AskFix started, so the next AskFix of the role
// starts afresh and gets its prompt; a work with no fix row, and a role with
// no live session on it, are nothing to park.
func TestEndAskFixParksTheSessionAndTheNextAskFixGetsItsPrompt(t *testing.T) {
	g := newRig(t)
	w, pr := g.askFixWork(7, 41)
	role := g.role(askFixRole)
	if err := g.r.EndAskFix(g.ctx, registry.PRWork{ID: 8, Repo: "example/shop", Number: 42}, askFixRole); err != nil {
		t.Fatalf("EndAskFix of a work with no fix row = %v, want nothing to park", err)
	}
	if err := g.r.EndAskFix(g.ctx, w, askFixRole); err != nil {
		t.Fatalf("EndAskFix with no live session = %v, want nothing to park", err)
	}
	if _, err := g.r.AskFix(g.ctx, w, role, askFixPrompt, g.copy, nil); err != nil {
		t.Fatalf("AskFix: %v", err)
	}
	name := askFixAgent(7, askFixRole)
	g.h.setSession(name, "sid-askfix")
	g.observe() // at work on it
	g.h.setStatus(name, herdr.StatusIdle)
	g.observeN(3) // its turn ended
	if err := g.r.EndAskFix(g.ctx, w, askFixRole); err != nil {
		t.Fatalf("EndAskFix: %v", err)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, pr.ID, askFixRole); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the session %+v (%v) after EndAskFix, want it parked", s, err)
	}
	next := askFixPrompt + " The second shot of the page."
	if _, err := g.r.AskFix(g.ctx, w, role, next, g.copy, nil); err != nil {
		t.Fatalf("the later AskFix: %v", err)
	}
	if p := g.h.promptTexts(); len(p) != 2 || p[1] != next {
		t.Fatalf("prompts %q, want the later turn's prompt after the first", p)
	}
}

// You in the pane of a role AskFix started when its turn ends: EndAskFix
// parks nothing and says so (agents.ErrHumanActive), as EndAsk does, so the
// session stays live and its caller parks it once you left, and the later
// turn of the role is not sent into a live session whose prompt went out.
func TestEndAskFixWithYouInThePaneParksNothingAndSaysSo(t *testing.T) {
	g := newRig(t)
	w, pr := g.askFixWork(7, 41)
	role := g.role(askFixRole)
	if _, err := g.r.AskFix(g.ctx, w, role, askFixPrompt, g.copy, nil); err != nil {
		t.Fatalf("AskFix: %v", err)
	}
	name := askFixAgent(7, askFixRole)
	g.h.setSession(name, "sid-askfix")
	g.observe() // at work on it
	g.h.setStatus(name, herdr.StatusIdle)
	g.observeN(3) // its turn ended
	if err := g.st.UpdatePR(g.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", g.clock.Now()) }); err != nil {
		t.Fatal(err)
	}
	err := g.r.EndAskFix(g.ctx, w, askFixRole)
	if !errors.Is(err, agents.ErrHumanActive) || !strings.Contains(err.Error(), "example/shop#41") {
		t.Fatalf("EndAskFix with you in the pane = %v, want agents.ErrHumanActive naming example/shop#41", err)
	}
	if _, err := g.st.LiveSessionByPRRole(g.ctx, pr.ID, askFixRole); err != nil {
		t.Fatalf("the session while you are in its pane: %v, want it live", err)
	}
	g.clock.Add(time.Hour) // you left
	if err := g.r.EndAskFix(g.ctx, w, askFixRole); err != nil {
		t.Fatalf("EndAskFix once you left: %v", err)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, pr.ID, askFixRole); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the session %+v (%v) once you left, want it parked", s, err)
	}
}

// AskFix asks the engine's fixer check first (GuardFixers; the one every
// step of a PR work's fixer asks, DECISIONS "The factory never runs Codex on
// a PR magnum flagged") with the work's id and the role: a refusal starts
// and prompts nothing and says why, naming the work by its key, and a wait
// (the flag cannot be read) is a *WaitError, as a pause's. A check that
// lets it start starts the role.
func TestAskFixAsksTheEnginesFixerCheckFirst(t *testing.T) {
	g := newRig(t)
	w, _ := g.askFixWork(7, 41)
	role := g.role(askFixRole)
	refused := errors.New("fx-qa-staging runs on Codex, and example/shop#41 is flagged (Codex flagged · judge claude-judge)")
	var asked []string
	g.r.GuardFixers(func(_ context.Context, work int64, r config.Role) error {
		if work != 7 {
			t.Errorf("the check was asked of PR work %d, want 7", work)
		}
		asked = append(asked, r.Name)
		return refused
	})
	err := func() error { _, err := g.r.AskFix(g.ctx, w, role, askFixPrompt, g.copy, nil); return err }()
	if !errors.Is(err, refused) || !strings.Contains(err.Error(), "example/shop#41") {
		t.Fatalf("AskFix with the check refusing = %v, want the refusal naming example/shop#41", err)
	}
	if !slices.Equal(asked, []string{askFixRole}) {
		t.Fatalf("the check was asked of %v, want %s once", asked, askFixRole)
	}
	if s := g.h.startCalls(); len(s) != 0 {
		t.Fatalf("agents %v started past a refusal", s)
	}
	if p := g.h.promptTexts(); len(p) != 0 {
		t.Fatalf("prompts %q went out past a refusal", p)
	}
	if snap, _ := g.h.Snapshot(g.ctx); len(snap.Workspaces) != 0 {
		t.Fatalf("workspaces %+v made past a refusal", snap.Workspaces)
	}

	g.r.GuardFixers(func(context.Context, int64, config.Role) error {
		return &WaitError{Who: "codex flag", What: "whether Codex flagged example/shop#41 cannot be read"}
	})
	var wait *WaitError
	if _, err := g.r.AskFix(g.ctx, w, role, askFixPrompt, g.copy, nil); !errors.As(err, &wait) || wait.Who != "codex flag" {
		t.Fatalf("AskFix while the check waits = %v, want its wait", err)
	}
	if s := g.h.startCalls(); len(s) != 0 {
		t.Fatalf("agents %v started while the check waits", s)
	}

	g.r.GuardFixers(func(context.Context, int64, config.Role) error { return nil })
	if pane, err := g.r.AskFix(g.ctx, w, role, askFixPrompt, g.copy, nil); err != nil || pane == "" {
		t.Fatalf("AskFix with the check letting it start = %q, %v", pane, err)
	}
	if s := g.h.startCalls(); len(s) != 1 || s[0].Name != askFixAgent(7, askFixRole) {
		t.Fatalf("agents started %+v, want %s's on the fix row", s, askFixRole)
	}
}

// A PR work whose fix row the claim never made has no row to ask on: AskFix
// starts nothing, makes no row of its own and says which work it is.
func TestAskFixOfAWorkWithNoFixRowStartsNothing(t *testing.T) {
	g := newRig(t)
	w := registry.PRWork{ID: 9, Repo: "example/shop", Number: 43}
	_, err := g.r.AskFix(g.ctx, w, g.role(askFixRole), askFixPrompt, g.copy, nil)
	if !errors.Is(err, store.ErrNotFound) || !strings.Contains(err.Error(), "example/shop#43") {
		t.Fatalf("AskFix with no fix row = %v, want store.ErrNotFound naming example/shop#43", err)
	}
	if s := g.h.startCalls(); len(s) != 0 {
		t.Fatalf("agents %v started with no fix row", s)
	}
	if _, err := fixRowIn(g.ctx, g.st, 9); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the fix row of work 9 = %v, want none made", err)
	}
}

// The walker joins the fixer's workspace when the folder is the one the
// fixer works in (the fix copy), as the fixer's own pane does, and leaves
// the fixer's session live: one workspace for the PR, the fixer's pane and
// the walker's beside it, both in the copy.
func TestAskFixJoinsTheFixersWorkspaceAndLeavesTheFixerLive(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	fixer := g.startFixerTurn(5, 7)
	g.endFixerTurn(5, "sid-fixer") // the retake runs between the fixer's turns: a park waits for every run of the row
	w := registry.PRWork{ID: 5, Repo: "example/shop", Number: 7}
	pane, err := g.r.AskFix(g.ctx, w, g.role(askFixRole), askFixPrompt, g.copy, map[string]string{"AGENT_BROWSER_CDP": "http://127.0.0.1:9333"})
	if err != nil || pane == "" || pane == fixer.Pane {
		t.Fatalf("AskFix = %q, %v, want a pane of its own beside the fixer's %s", pane, err, fixer.Pane)
	}
	snap, err := g.h.Snapshot(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Workspaces) != 1 {
		t.Fatalf("workspaces %+v, want the fixer's alone", snap.Workspaces)
	}
	var cwds []string
	for _, p := range snap.Panes {
		cwds = append(cwds, p.Cwd)
	}
	if len(snap.Panes) != 2 || cwds[0] != g.copy || cwds[1] != g.copy {
		t.Fatalf("panes %v, want the fixer's and the walker's, both in %s", cwds, g.copy)
	}
	fr, err := fixRowIn(g.ctx, g.st, 5)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, fr.ID, config.FactoryFixerRole); err != nil || s.State != store.SessionLive {
		t.Fatalf("the fixer's session %+v (%v) after the walker's ask, want it live as it was", s, err)
	}
	name := askFixAgent(5, askFixRole)
	g.h.setSession(name, "sid-askfix")
	g.observe() // at work on it
	g.h.setStatus(name, herdr.StatusIdle)
	g.observeN(3) // its turn ended
	if err := g.r.EndAskFix(g.ctx, w, askFixRole); err != nil {
		t.Fatalf("EndAskFix: %v", err)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, fr.ID, askFixRole); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the walker's session %+v (%v) after EndAskFix, want it parked", s, err)
	}
	if s, err := g.st.LiveSessionByPRRole(g.ctx, fr.ID, config.FactoryFixerRole); err != nil || s.State != store.SessionLive {
		t.Fatalf("the fixer's session %+v (%v) after the walker's end, want it live as it was", s, err)
	}
}

// AskFix starts a pane under the holds of a start, as the fixer's own start
// does (mayStart: the engine's hold, the drain, a pause, critical memory, a
// logged-out CLI): a hold is a *WaitError with no workspace made and no agent
// started, and the ask goes through once it lifts.
func TestAskFixStartsNothingUnderTheHoldsOfAStart(t *testing.T) {
	g := newRig(t)
	w, _ := g.askFixWork(7, 41)
	role := g.role(askFixRole)
	g.hold("disk", "the factory's volume is nearly full")
	var wait *WaitError
	if _, err := g.r.AskFix(g.ctx, w, role, askFixPrompt, g.copy, nil); !errors.As(err, &wait) || wait.Who != "disk" {
		t.Fatalf("AskFix under the engine's hold = %v, want its wait", err)
	}
	if snap, _ := g.h.Snapshot(g.ctx); len(snap.Workspaces) != 0 || len(g.h.startCalls()) != 0 {
		t.Fatalf("workspaces %+v and agents %v started under a hold", snap.Workspaces, g.h.startCalls())
	}
	g.hold("", "")
	if pane, err := g.r.AskFix(g.ctx, w, role, askFixPrompt, g.copy, nil); err != nil || pane == "" {
		t.Fatalf("AskFix once the hold lifted = %q, %v", pane, err)
	}
}
