package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/callguard"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// callPrompt is the prompt the rig's TalkCall hands a fresh call liaison:
// links and keys alone, as the engine's is.
const callPrompt = "You are the call liaison of https://github.com/example/app/pull/12: read your folder."

// callTalk is the rig's talk about the calls of example/app#number.
func (g *rig) callTalk(number int) CallTalk {
	return CallTalk{Repo: "example/app", Number: number, Dir: g.layout.FactoryCallDir("example/app", number), Prompt: callPrompt}
}

// talkCall calls TalkCall about example/app#number and returns the call
// liaison's pane.
func (g *rig) talkCall(number int) string {
	g.t.Helper()
	pane, err := g.r.TalkCall(g.ctx, g.callTalk(number))
	if err != nil {
		g.t.Fatalf("TalkCall: %v", err)
	}
	if pane == "" {
		g.t.Fatal("TalkCall named no pane")
	}
	return pane
}

// callAgent is the herdr name of the call liaison of example/app#number.
func (g *rig) callAgent(number int) string {
	return agents.TaggedAgentName(Tag, CallRowOwner+"/example.app", number, agents.Role(CallLiaisonRole))
}

// callLive reports whether the call liaison of example/app#number has a
// live session.
func (g *rig) callLive(number int) bool {
	g.t.Helper()
	_, err := CallLiaisonSession(g.ctx, g.st, "example/app", number)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	return err == nil
}

// endCallTurn ends the turn of the call liaison of example/app#number: its
// agent goes idle for two passes.
func (g *rig) endCallTurn(number int) {
	g.t.Helper()
	g.observe()
	g.h.setStatus(g.callAgent(number), herdr.StatusIdle)
	g.observeN(2)
}

// A talk about a PR's calls starts one call liaison for the PR, on a row of
// its own (repository factory-call/example.app, the PR's number), in a
// workspace "factory call example/app#12" whose working directory is its
// folder, never a checkout; the role's tools and its guard (--settings,
// a PreToolUse hook on every tool that runs `magnum factory call-guard` for
// the PR and fails closed, a timeout included, and a PostToolUse hook on
// its questions that keeps your answer) go on its start, and the prompt
// goes once, as the conversation's first. A second talk finds the same
// liaison: no new workspace, start or prompt. Another PR gets a liaison of
// its own.
func TestTalkCallStartsOneLiaisonPerPRInItsFolder(t *testing.T) {
	g := newRig(t)
	dir := g.layout.FactoryCallDir("example/app", 12)

	pane := g.talkCall(12)

	if len(g.h.creates) != 1 || g.h.creates[0].Cwd != dir || g.h.creates[0].Label != "factory call example/app#12" {
		t.Fatalf("workspaces created %+v, want one labeled \"factory call example/app#12\" in %s", g.h.creates, dir)
	}
	starts := g.h.startCalls()
	if len(starts) != 1 || starts[0].Name != g.callAgent(12) || starts[0].PaneID != pane {
		t.Fatalf("agents started %+v, want the call liaison alone, in pane %s", starts, pane)
	}
	g.assertCallFences(starts[0].Args, dir)
	s, err := CallLiaisonSession(g.ctx, g.st, "example/app", 12)
	if err != nil || s.Role != CallLiaisonRole || store.Deref(s.Cwd) != dir || store.Deref(s.HerdrPaneID) != pane {
		t.Fatalf("the call liaison's session %+v (%v), want fx-call-liaison live in pane %s of %s", s, err, pane, dir)
	}
	if got := g.h.promptTexts(); !slices.Equal(got, []string{callPrompt}) {
		t.Fatalf("prompts %q, want the call liaison's once", got)
	}

	if again := g.talkCall(12); again != pane {
		t.Fatalf("a second talk named pane %s, want the live call liaison's %s", again, pane)
	}
	if len(g.h.creates) != 1 || len(g.h.startCalls()) != 1 || len(g.h.promptTexts()) != 1 {
		t.Fatalf("a second talk made %d workspaces, %d starts, %d prompts in all; want 1 each", len(g.h.creates),
			len(g.h.startCalls()), len(g.h.promptTexts()))
	}

	if other := g.talkCall(13); other == pane || len(g.h.startCalls()) != 2 {
		t.Fatalf("a talk about another PR named pane %s after %d starts, want a liaison of its own", other, len(g.h.startCalls()))
	}
}

// assertCallFences fails the test unless args, a call liaison's start,
// carry its fences: the role's tools, no MCP tool, and --settings with its
// guard in dir, which holds a PreToolUse hook on every tool that runs the
// call guard of example/app#12 and fails closed, a timeout included
// (onFailure "block"), and a PostToolUse hook on AskUserQuestion that runs
// its record of your answer.
func (g *rig) assertCallFences(args []string, dir string) {
	g.t.Helper()
	guard := filepath.Join(dir, CallGuardFile)
	i := slices.Index(args, "--settings")
	if i < 0 || i+1 >= len(args) || args[i+1] != guard || !slices.Contains(args, "Read,Glob,Grep,Bash,AskUserQuestion") ||
		!slices.Contains(args, "mcp__*") {
		g.t.Fatalf("the call liaison started with %q, want its tools, no MCP tool and --settings %s", args, guard)
	}
	if j := slices.Index(args, "--tools"); j < 0 || j+1 >= len(args) || args[j+1] != "Read,Glob,Grep,Bash,AskUserQuestion" {
		g.t.Fatalf("the call liaison started with %q, want --tools Read,Glob,Grep,Bash,AskUserQuestion", args)
	}
	if j := slices.Index(args, "--disallowedTools"); j < 0 || j+1 >= len(args) || args[j+1] != "mcp__*" {
		g.t.Fatalf("the call liaison started with %q, want --disallowedTools mcp__*", args)
	}
	raw, err := os.ReadFile(guard)
	if err != nil {
		g.t.Fatalf("its guard: %v", err)
	}
	type hook struct {
		Type, Command, OnFailure string
		Timeout                  int
	}
	var settings struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []hook `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		g.t.Fatalf("its guard does not read as Claude settings: %v\n%s", err, raw)
	}
	pre, post := settings.Hooks["PreToolUse"], settings.Hooks["PostToolUse"]
	wantPre := hook{Type: "command", Command: CallGuardCommand(g.r.binary(), "example/app#12", dir), OnFailure: "block",
		Timeout: CallGuardTimeout}
	if len(settings.Hooks) != 2 || len(pre) != 1 || pre[0].Matcher != "*" || len(pre[0].Hooks) != 1 || pre[0].Hooks[0] != wantPre {
		g.t.Fatalf("its guard %s, want one PreToolUse hook on every tool running the call guard of example/app#12, "+
			"blocking when it fails", raw)
	}
	if cmd := pre[0].Hooks[0].Command; !strings.Contains(cmd, " factory call-guard --pr 'example/app#12' ") ||
		!strings.Contains(cmd, " --dir "+dir+" ") || !strings.HasSuffix(cmd, "|| exit 2") {
		g.t.Fatalf("its guard's command %q, want the call guard of the PR, failing closed", cmd)
	}
	wantPost := hook{Type: "command", Command: CallRecordCommand(g.r.binary(), "example/app#12", dir), OnFailure: "block",
		Timeout: CallGuardTimeout}
	if len(post) != 1 || post[0].Matcher != "AskUserQuestion" || len(post[0].Hooks) != 1 || post[0].Hooks[0] != wantPost {
		g.t.Fatalf("its guard %s, want one PostToolUse hook on AskUserQuestion running the record of example/app#12", raw)
	}
	if cmd := post[0].Hooks[0].Command; !strings.Contains(cmd, " factory call-guard --record --pr 'example/app#12' ") {
		g.t.Fatalf("its record's command %q, want the call guard's --record of the PR", cmd)
	}
}

// A call liaison's row is a liaison's to the runtime: no task's (ownerOf),
// its turn settles at its end with no task event, it is named for its PR,
// and a reboot's drain names its turn in flight by its PR.
func TestACallLiaisonsRowIsNoTasks(t *testing.T) {
	g := newRig(t)
	g.talkCall(12)
	pr, err := callRowIn(g.ctx, g.st, "example/app", 12)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.r.ownerOf(g.ctx, pr.ID); !errors.Is(err, errLiaisonRow) {
		t.Fatalf("ownerOf the call liaison's row: %v, want errLiaisonRow", err)
	}
	if repo, n, ok := CallPR(pr.NodeID); !ok || repo != "example/app" || n != 12 || pr.Number != 12 {
		t.Fatalf("the row %s #%d reads as %s#%d (%v), want example/app#12", pr.NodeID, pr.Number, repo, n, ok)
	}
	turns, err := g.r.TurnsInFlight(g.ctx)
	if err != nil || len(turns) != 1 || turns[0].Call != "example/app#12" || turns[0].TaskID != 0 || turns[0].Liaison {
		t.Fatalf("the turns in flight %+v (%v), want the call liaison's of example/app#12 alone", turns, err)
	}
	g.observe()
	g.h.setStatus(g.callAgent(12), herdr.StatusIdle)
	evs := g.observeN(2)
	for _, ev := range evs {
		if ev.TaskID == g.task.ID || ev.Role == CallLiaisonRole {
			t.Fatalf("the call liaison's turn gave the event %+v, want none", ev)
		}
	}
	if turns, err := g.r.TurnsInFlight(g.ctx); err != nil || len(turns) != 0 {
		t.Fatalf("the turns in flight after its end %+v (%v), want none: its run settles", turns, err)
	}
}

// A talk about a PR whose call liaison was parked resumes the same
// conversation in a new pane, with the same fences (its tools, its guard)
// and no answer of yours from before its park, and sends no prompt again.
func TestTalkCallResumesAParkedLiaison(t *testing.T) {
	g := newRig(t)
	dir := g.layout.FactoryCallDir("example/app", 12)
	g.talkCall(12)
	g.h.setSession(g.callAgent(12), "sid-call")
	g.endCallTurn(12)
	pr, err := callRowIn(g.ctx, g.st, "example/app", 12)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.mgr.Park(g.ctx, pr); err != nil {
		t.Fatalf("park: %v", err)
	}
	if g.callLive(12) {
		t.Fatal("the call liaison is live after its park")
	}
	asked := filepath.Join(dir, callguard.AskedFile)
	if err := os.WriteFile(asked, []byte(`{"questions":[],"answers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	g.talkCall(12)

	starts := g.h.startCalls()
	if len(starts) != 2 || starts[1].Name != g.callAgent(12) {
		t.Fatalf("agents started %+v, want the call liaison twice", starts)
	}
	g.assertCallFences(starts[1].Args, dir)
	if _, err := os.Stat(asked); !os.IsNotExist(err) {
		t.Fatalf("the answer from before the park after its resume: %v, want it gone", err)
	}

	s, err := CallLiaisonSession(g.ctx, g.st, "example/app", 12)
	if err != nil || store.Deref(s.SessionID) != "sid-call" {
		t.Fatalf("the call liaison after a talk: %+v (%v), want its conversation sid-call resumed", s, err)
	}
	if got := g.h.promptTexts(); len(got) != 1 {
		t.Fatalf("prompts %q, want the first talk's alone: the resumed conversation had its first prompt", got)
	}
}

// ParkCalls parks a call liaison only when it is owed a park (its PR's
// calls answered, the PR closed or merged, as the engine says) or it idled
// for its role's timeout, and only once it has been idle for the human
// cooldown, you are not in its pane and its agent is not at work: an idle
// liaison whose PR still asks you stays, one owed a park stays within the
// cooldown, one you are in stays, and one at work stays.
func TestParkCallsParksAnIdleLiaisonOnceItsCallsAreGone(t *testing.T) {
	g := newRig(t)
	g.talkCall(12)
	g.h.setSession(g.callAgent(12), "sid-call")
	g.endCallTurn(12)
	owed := false
	ask := func(c LiveCall) bool { return owed && c.Key() == "example/app#12" }

	if got := g.r.ParkCalls(g.ctx, ask); len(got) != 0 || !g.callLive(12) {
		t.Fatalf("ParkCalls parked %v with the PR's calls still open, want none", got)
	}
	owed = true
	if got := g.r.ParkCalls(g.ctx, ask); len(got) != 0 || !g.callLive(12) {
		t.Fatalf("ParkCalls parked %v within the human cooldown after its turn ended, want none", got)
	}

	g.clock.Add(g.cfg.Factory.HumanCooldown.Duration)
	g.h.focus(g.callAgent(12)) // you type into its pane: its agent at work on no prompt of the factory's
	g.h.setStatus(g.callAgent(12), herdr.StatusWorking)
	g.observe()
	if pr, err := callRowIn(g.ctx, g.st, "example/app", 12); err != nil || pr.HumanActiveAt == nil {
		t.Fatalf("herdr did not show you in the call liaison's pane: %+v (%v)", pr, err)
	}
	if got := g.r.ParkCalls(g.ctx, ask); len(got) != 0 || !g.callLive(12) {
		t.Fatalf("ParkCalls parked %v while its agent was at work, want none", got)
	}
	g.h.setStatus(g.callAgent(12), herdr.StatusIdle)
	g.observeN(2)
	if got := g.r.ParkCalls(g.ctx, ask); len(got) != 0 || !g.callLive(12) {
		t.Fatalf("ParkCalls parked %v while you were in its pane a moment ago, want none", got)
	}
	g.h.focus("")
	g.clock.Add(g.cfg.Factory.HumanCooldown.Duration)
	g.observe()

	got := g.r.ParkCalls(g.ctx, ask)

	if len(got) != 1 || got[0].Key() != "example/app#12" || g.callLive(12) {
		t.Fatalf("ParkCalls parked %v (live %v), want the call liaison of example/app#12 parked", got, g.callLive(12))
	}
}

// A call liaison that idled for its role's timeout is parked even while its
// PR still asks you: it frees its pane, and the next talk resumes it.
func TestParkCallsParksALiaisonThatIdledForItsTimeout(t *testing.T) {
	g := newRig(t)
	g.talkCall(12)
	g.h.setSession(g.callAgent(12), "sid-call")
	g.endCallTurn(12)
	never := func(LiveCall) bool { return false }
	role, _ := g.cfg.FactoryRole(CallLiaisonRole)

	g.clock.Add(role.Timeout.Duration - time.Minute)
	g.observe()
	if got := g.r.ParkCalls(g.ctx, never); len(got) != 0 || !g.callLive(12) {
		t.Fatalf("ParkCalls parked %v before its timeout, want none", got)
	}
	g.clock.Add(time.Minute)
	g.observe()

	if got := g.r.ParkCalls(g.ctx, never); len(got) != 1 || g.callLive(12) {
		t.Fatalf("ParkCalls parked %v after %s idle, want the call liaison", got, role.Timeout.Duration)
	}
	if lives, err := g.r.LiveCalls(g.ctx); err != nil || len(lives) != 0 {
		t.Fatalf("LiveCalls %v (%v) after the park, want none", lives, err)
	}
}

// LiveCalls lists each PR whose call liaison is live once, by its key.
func TestLiveCallsListsEachLivePROnce(t *testing.T) {
	g := newRig(t)
	g.talkCall(13)
	g.talkCall(12)
	got, err := g.r.LiveCalls(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, c := range got {
		keys = append(keys, c.Key())
	}
	if !slices.Equal(keys, []string{"example/app#12", "example/app#13"}) {
		t.Fatalf("LiveCalls %q, want example/app#12 and #13", keys)
	}
}
