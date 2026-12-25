package runtime

import (
	"context"
	"errors"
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

// otherAppDir is the gh config dir of the rig's second fixer App.
const otherAppDir = "/state/gh/other-app"

// fixerIdentities gives the rig's runtime two fixer Apps (fixer-app, as
// fixerIdentity does, and other-app) and a gh identity (zhuravel), each with
// its gh config dir, and the Apps their bot's commit email (email gives it),
// and restarts it.
func (g *rig) fixerIdentities(email func(identity string) string) {
	dirs := map[string]string{"fixer-app": fixerAppDir, "other-app": otherAppDir, "zhuravel": "/state/gh/zhuravel"}
	g.identityEnv = func(name string) (map[string]string, error) {
		dir, ok := dirs[name]
		if !ok {
			return nil, agents.ErrNoIdentity
		}
		return map[string]string{"GH_CONFIG_DIR": dir, "GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_HOST": "github.com"}, nil
	}
	g.fixerEnv = func(identity string) map[string]string {
		if identity == "zhuravel" {
			return nil
		}
		return map[string]string{"GIT_AUTHOR_NAME": identity + "[bot]", "GIT_AUTHOR_EMAIL": email(identity)}
	}
	g.restart()
}

// noreply is the commit email of an App's bot whose user id is id.
func noreply(id string) func(string) string {
	return func(identity string) string { return id + "+" + identity + "[bot]@users.noreply.github.com" }
}

// fixerRole is the fixer role as the PR's watch resolves it, acting as
// identity.
func (g *rig) fixerRole(identity string) config.Role {
	role := g.role(config.FactoryFixerRole)
	role.Identity = identity
	return role
}

// endFixerTurn ends the run of the fixer of PR work id (its agent idle on
// the observe passes that end a turn) and gives its conversation id sid,
// as herdr shows it.
func (g *rig) endFixerTurn(id int64, sid string) {
	g.t.Helper()
	name := fixerAgent(id)
	g.h.setSession(name, sid)
	g.observe()
	g.h.setStatus(name, herdr.StatusIdle)
	g.observeN(3)
}

// resumeOf is the fixer resume of PR work id as the next cycle asks it, in
// the rig's copy with env, as role.
func (g *rig) resumeOf(id int64, number int, env map[string]string, role config.Role) FixerResume {
	return FixerResume{Work: id, Key: "example/shop#" + strconv.Itoa(number), Checkout: g.copy, Env: env, Role: role}
}

// fixerLive is the live fixer session of PR work id.
func (g *rig) fixerLive(id int64) store.Session {
	g.t.Helper()
	pr, err := fixRowIn(g.ctx, g.st, id)
	if err != nil {
		g.t.Fatal(err)
	}
	s, err := g.st.LiveSessionByPRRole(g.ctx, pr.ID, config.FactoryFixerRole)
	if err != nil {
		g.t.Fatalf("the live fixer of pr work %d: %v", id, err)
	}
	return s
}

// A next cycle of a fix loop resumes the loop's fixer (the reviewer's B4 on
// T4a.2b): toReviewing parked it with its conversation kept, and
// ResumeFixer starts it again in its workspace with that conversation's id
// (the agents store's resume id of the fix row and role), never fresh; the
// cycle's prompt then goes to it (PromptFixer), as a new run of kind fix
// recorded before it goes out, naming its report. A live fixer of the same
// identity is kept as it is. Before the resume, PromptFixer finds no live
// fixer (ErrFixerGone) and makes no run; a resume that fails starts the
// fixer fresh in its pane (Resumed false), as the engine's ensureAgent
// (R-P3-2 of T4a.2b's review).
func TestResumeFixerGoesOnInTheParkedConversation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fails bool // the resume's start fails
	}{
		{name: "the parked conversation goes on"},
		{name: "a resume that fails starts the fixer fresh", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			g.fixerIdentities(noreply("99"))
			g.fixRow(5, "example/shop", 7, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
			role := g.fixerRole("fixer-app")
			first, err := g.r.StartFixer(g.ctx, FixerStart{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: role, Cycle: 1,
				Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-1",
					ReviewFile: "/reviews/review.json", OwnPR: true}})
			if err != nil {
				t.Fatalf("StartFixer: %v", err)
			}
			g.endFixerTurn(5, "fix-conversation")
			if err := g.r.ParkFixer(g.ctx, 5); err != nil {
				t.Fatalf("ParkFixer: %v", err)
			}
			runsBefore, promptsBefore := len(g.runsOf(5)), len(g.h.promptTexts())
			if _, err := g.r.PromptFixer(g.ctx, FixerStart{Work: 5, Key: "example/shop#7", Role: role, Cycle: 2,
				Input: agents.FixPromptInput{HeadRef: "fix-totals", OwnPR: true}}); !errors.Is(err, ErrFixerGone) {
				t.Fatalf("PromptFixer with no live fixer = %v, want ErrFixerGone", err)
			}
			if n, m := len(g.runsOf(5)), len(g.h.promptTexts()); n != runsBefore || m != promptsBefore {
				t.Fatalf("PromptFixer with no live fixer made %d runs and %d prompts", n-runsBefore, m-promptsBefore)
			}
			if tc.fails {
				g.h.mu.Lock()
				g.h.startErr = func(o herdr.AgentStartOptions) error {
					if slices.Contains(o.Args, "fix-conversation") {
						return errors.New("claude: no conversation found with session ID fix-conversation")
					}
					return nil
				}
				g.h.mu.Unlock()
			}
			starts := len(g.h.startCalls())
			res, err := g.r.ResumeFixer(g.ctx, g.resumeOf(5, 7, nil, role))
			if err != nil {
				t.Fatalf("ResumeFixer: %v", err)
			}
			calls := g.h.startCalls()
			if tc.fails {
				if res.Resumed || res.Live || res.Pane == "" {
					t.Fatalf("the resume %+v, want the fixer started fresh in a pane", res)
				}
				if len(calls) != starts+1 || slices.Contains(calls[len(calls)-1].Args, "fix-conversation") || calls[len(calls)-1].PaneID != res.Pane {
					t.Fatalf("starts after the failed resume %+v, want one fresh agent in pane %s", calls[starts:], res.Pane)
				}
				if s := g.fixerLive(5); store.Deref(s.HerdrPaneID) != res.Pane {
					t.Fatalf("the live fixer is in pane %s, want %s", store.Deref(s.HerdrPaneID), res.Pane)
				}
				return
			}
			if len(calls) != starts+1 || !slices.Contains(calls[len(calls)-1].Args, "fix-conversation") {
				t.Fatalf("starts after the resume %+v, want one with the parked conversation's id", calls[starts:])
			}
			if !res.Resumed || res.Live || res.Renewed || res.Pane == "" {
				t.Fatalf("the resume %+v, want the parked conversation resumed in a pane", res)
			}
			var recorded string
			turn, err := g.r.PromptFixer(g.ctx, FixerStart{Work: 5, Key: "example/shop#7", Role: role, Cycle: 2,
				Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-2",
					ReviewFile: "/reviews/review.json", OwnPR: true},
				Record: func(_ context.Context, run store.Run) error { recorded = run.ID; return nil }})
			if err != nil {
				t.Fatalf("PromptFixer: %v", err)
			}
			if turn.Run == "" || turn.Run == first.Run || recorded != turn.Run || turn.Pane != res.Pane {
				t.Fatalf("the cycle's turn %+v (recorded %q), want a new run in the resumed pane %s", turn, recorded, res.Pane)
			}
			if run := g.storeRun(turn.Run); run.Kind != store.RunFix || run.Round != 2 {
				t.Fatalf("the cycle's run %+v, want a fix run of round 2", run)
			}
			prompts := g.h.promptTexts()
			if len(prompts) != 2 || !strings.Contains(prompts[1], turn.Report) || !strings.Contains(prompts[1], "#pullrequestreview-2") {
				t.Fatalf("the prompts %q, want the cycle's naming its report and review", prompts)
			}
			if len(g.h.startCalls()) != starts+1 {
				t.Fatalf("the prompt started another agent: %+v", g.h.startCalls()[starts:])
			}

			g.endFixerTurn(5, "fix-conversation")
			again, err := g.r.ResumeFixer(g.ctx, g.resumeOf(5, 7, nil, role))
			if err != nil || !again.Resumed || !again.Live || again.Renewed || again.Pane != res.Pane {
				t.Fatalf("a live fixer's resume %+v (%v), want it kept as it is", again, err)
			}
			if len(g.h.startCalls()) != starts+1 {
				t.Fatalf("a live fixer was started again: %+v", g.h.startCalls()[starts:])
			}
		})
	}
}

// A fixer pane keeps the env it was made with, so a live pane made as
// another identity than the cycle's (the watch's fixer moved from one App
// to another, or to your gh login) would push and reply as the old one: the
// next cycle's resume parks it first and resumes its conversation in a new
// pane with the cycle's env (Renewed: the lane's fix.pane_renewed), the port
// of the engine's test of this name (fix_app_test).
func TestAFixerPaneOfAnotherIdentityIsParkedBeforeTheCycle(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	g.fixRow(5, "example/shop", 7, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	if _, err := g.r.StartFixer(g.ctx, FixerStart{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: g.fixerRole("fixer-app"), Cycle: 1,
		Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-1", OwnPR: true}}); err != nil {
		t.Fatalf("StartFixer: %v", err)
	}
	g.endFixerTurn(5, "fix-conversation")
	old := g.fixerLive(5)
	res, err := g.r.ResumeFixer(g.ctx, g.resumeOf(5, 7, nil, g.fixerRole("other-app")))
	if err != nil {
		t.Fatalf("ResumeFixer: %v", err)
	}
	if !res.Renewed || !res.Resumed || res.Live {
		t.Fatalf("the resume %+v, want the other identity's pane parked and its conversation resumed", res)
	}
	if s, err := g.st.SessionByID(g.ctx, old.ID); err != nil || s.State != store.SessionParked {
		t.Fatalf("the old fixer session is %+v (%v), want parked", s.State, err)
	}
	now := g.fixerLive(5)
	if now.ID == old.ID || now.Env["GH_CONFIG_DIR"] != otherAppDir || now.Env["GIT_AUTHOR_NAME"] != "other-app[bot]" {
		t.Fatalf("the resumed fixer's pane env %v (session %d after %d), want other-app's", now.Env, now.ID, old.ID)
	}
}

// The commits' author tells the identity too: a pane made as the same App
// before its user_id was corrected has the same gh config but another
// GIT_AUTHOR_EMAIL, and would keep committing with the wrong noreply email,
// so the next cycle parks it and resumes the fixer in a pane with the right
// one (the port of the engine's test of this name).
func TestAFixerPaneOfAnotherCommitEmailIsParkedBeforeTheCycle(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("1"))
	g.fixRow(5, "example/shop", 7, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	role := g.fixerRole("fixer-app")
	if _, err := g.r.StartFixer(g.ctx, FixerStart{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: role, Cycle: 1,
		Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-1", OwnPR: true}}); err != nil {
		t.Fatalf("StartFixer: %v", err)
	}
	g.endFixerTurn(5, "fix-conversation")
	if s := g.fixerLive(5); s.Env["GIT_AUTHOR_EMAIL"] != noreply("1")("fixer-app") {
		t.Fatalf("the first pane's GIT_AUTHOR_EMAIL = %q", s.Env["GIT_AUTHOR_EMAIL"])
	}
	g.fixerIdentities(noreply("99")) // the user_id corrected, and the daemon restarted on it
	res, err := g.r.ResumeFixer(g.ctx, g.resumeOf(5, 7, nil, role))
	if err != nil || !res.Renewed || !res.Resumed {
		t.Fatalf("the resume %+v (%v), want the pane of the old email parked and the fixer resumed", res, err)
	}
	if s := g.fixerLive(5); s.Env["GIT_AUTHOR_EMAIL"] != noreply("99")("fixer-app") {
		t.Fatalf("the new pane's GIT_AUTHOR_EMAIL = %q, want the corrected one", s.Env["GIT_AUTHOR_EMAIL"])
	}
}

// A loop's first start parks any live fixer an earlier loop left and says
// whether that fixer acted as another identity than the new loop's
// (FixerTurn.Renewed, the lane's fix.pane_renewed: R-P3-2 of T4a.2b's
// review): true for a fixer of another fixer App, false for the same one.
func TestAFirstStartSaysWhetherTheFixerItParkedActedAsAnotherIdentity(t *testing.T) {
	for _, tc := range []struct {
		identity string
		renewed  bool
	}{
		{identity: "other-app", renewed: true},
		{identity: "fixer-app", renewed: false},
	} {
		t.Run(tc.identity, func(t *testing.T) {
			g := newRig(t)
			g.fixerIdentities(noreply("99"))
			g.startFixerTurn(5, 7) // an earlier loop's, as fixer-app
			g.endFixerTurn(5, "fix-conversation")
			old := g.fixerLive(5)
			turn, err := g.r.StartFixer(g.ctx, FixerStart{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: g.fixerRole(tc.identity), Cycle: 1,
				Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-2", OwnPR: true}})
			if err != nil || turn.Run == "" {
				t.Fatalf("StartFixer = %+v, %v", turn, err)
			}
			if turn.Renewed != tc.renewed {
				t.Fatalf("the start's Renewed = %v, want %v for a fixer of fixer-app left live and a new loop as %s", turn.Renewed, tc.renewed, tc.identity)
			}
			if s, err := g.st.SessionByID(g.ctx, old.ID); err != nil || s.State == store.SessionLive {
				t.Fatalf("the earlier loop's fixer is %s (%v), want it parked", s.State, err)
			}
		})
	}
}

// A gh fixer's pane made before the pane env carried the MAGNUM_* branch
// variables is the same identity: a missing MAGNUM_* key renews nothing,
// and the next cycle keeps the live fixer in its pane (the port of the
// engine's test of this name). Only the gh selection and the commits'
// author tell the identity (fixRenewKeys).
func TestAGhFixPaneIsNotRenewedForTheNewMagnumVariables(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	g.fixRow(5, "example/shop", 7, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	role := g.fixerRole("zhuravel")
	if _, err := g.r.StartFixer(g.ctx, FixerStart{Work: 5, Key: "example/shop#7", Checkout: g.copy, Role: role, Cycle: 1,
		Env:   map[string]string{"MAGNUM_PR_URL": "https://github.com/example/shop/pull/7"},
		Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-1", OwnPR: true}}); err != nil {
		t.Fatalf("StartFixer: %v", err)
	}
	g.endFixerTurn(5, "fix-conversation")
	env := map[string]string{"MAGNUM_PR_URL": "https://github.com/example/shop/pull/7", "MAGNUM_PUSH_BRANCH": "fix-totals",
		"MAGNUM_DEFAULT_BRANCH": "master", "MAGNUM_BASE_BRANCH": "master"}
	res, err := g.r.ResumeFixer(g.ctx, g.resumeOf(5, 7, env, role))
	if err != nil || res.Renewed || !res.Live || !res.Resumed {
		t.Fatalf("the resume %+v (%v), want the gh fixer's live pane kept", res, err)
	}
}

// A paused turn whose fix identity changed during its pause (a config
// change, which a daemon restart brings: a pause can last hours) does not go
// on as the old identity (the reviewer's B5 on T4a.2b): ContinueFixer
// refuses a live pane made as another identity than the role now resolves
// (ErrFixerIdentity), sending nothing; the same identity goes on.
func TestAPausedTurnWhoseIdentityChangedDoesNotGoOnAsTheOld(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	turn := g.startFixerTurn(5, 7)
	g.r.abandon(g.ctx, turn.Run, PausedPrefix+"usage: claude limit until 16:00")
	prompts := len(g.h.promptTexts())
	cont := FixerContinue{Work: 5, Key: "example/shop#7", Role: g.fixerRole("other-app"), Cycle: 1,
		Text: func(run store.Run) string { return "Go on: " + store.Deref(run.ReportPath) }}
	if _, err := g.r.ContinueFixer(g.ctx, cont); !errors.Is(err, ErrFixerIdentity) {
		t.Fatalf("ContinueFixer as another identity = %v, want ErrFixerIdentity", err)
	}
	if n := len(g.h.promptTexts()); n != prompts {
		t.Fatalf("%d prompts went to a pane of another identity", n-prompts)
	}
	cont.Role = g.fixerRole("fixer-app")
	if next, err := g.r.ContinueFixer(g.ctx, cont); err != nil || next.Run == "" {
		t.Fatalf("ContinueFixer as the same identity = %+v, %v", next, err)
	}
}

// A paused fixer's turn that goes on (ContinueFixer) first marks the run
// its pause ended as continued (FixerContinued, its outcome: the run stays
// abandoned with its pause's words), then makes the turn's new run, so the
// readers that count the factory's fix cycles count the turn once however
// often it paused (F1 of T4a.3b's review). A continue that a hold refuses
// (its kind's pause still in force) marks nothing; a mark that cannot be
// written holds the continue as a wait does (a *WaitError, with no new run
// and no prompt), and a new run that cannot be made after the mark takes
// the mark back (the continue fails, so the paused run is its cycle's); the
// next try marks it and goes on; a turn paused twice leaves both of its
// paused runs marked, and its last run unmarked.
func TestAContinuedFixerTurnMarksTheRunItsPauseEnded(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	turn := g.startFixerTurn(5, 7)
	const why = PausedPrefix + "usage: claude limit until 16:00"
	g.r.abandon(g.ctx, turn.Run, why)
	run := func(id string) store.Run {
		t.Helper()
		r, err := g.st.RunByID(g.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	cont := FixerContinue{Work: 5, Key: "example/shop#7", Role: g.fixerRole("fixer-app"), Cycle: 1, Paused: turn.Run,
		Text: func(run store.Run) string { return "Go on: " + store.Deref(run.ReportPath) }}

	g.r.pause(g.ctx, "claude", pauseUsage, g.clock.Now().Add(time.Hour))
	if _, err := g.r.ContinueFixer(g.ctx, cont); !errors.As(err, new(*WaitError)) {
		t.Fatalf("ContinueFixer under its kind's pause = %v, want a wait", err)
	}
	if r := run(turn.Run); r.Outcome != nil {
		t.Fatalf("a continue the pause held marked the paused run %q", *r.Outcome)
	}
	g.clock.Add(time.Hour)

	if _, err := g.st.DB().ExecContext(g.ctx, `CREATE TRIGGER no_mark BEFORE UPDATE OF outcome ON runs WHEN NEW.outcome = 'continued'
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	runs, prompts := len(g.runsOf(5)), len(g.h.promptTexts())
	_, err := g.r.ContinueFixer(g.ctx, cont)
	if w, ok := errors.AsType[*WaitError](err); !ok || !strings.Contains(w.Error(), turn.Run) || !strings.Contains(w.Error(), "disk I/O error") {
		t.Fatalf("ContinueFixer whose mark cannot be written = %v, want a wait naming the run and why", err)
	}
	if n, p := len(g.runsOf(5)), len(g.h.promptTexts()); n != runs || p != prompts {
		t.Fatalf("a continue whose mark did not land made %d runs and sent %d prompts, want none", n-runs, p-prompts)
	}
	if _, err := g.st.DB().ExecContext(g.ctx, `DROP TRIGGER no_mark`); err != nil {
		t.Fatal(err)
	}

	// The new run cannot be made after the mark landed: the continue fails
	// (the lane fails the turn), so the mark is taken back and the paused
	// run stays its cycle's.
	if _, err := g.st.DB().ExecContext(g.ctx, `CREATE TRIGGER no_run BEFORE INSERT ON runs WHEN NEW.kind = 'fix'
		BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.ContinueFixer(g.ctx, cont); err == nil || errors.As(err, new(*WaitError)) {
		t.Fatalf("ContinueFixer whose new run cannot be made = %v, want its failure", err)
	}
	if r := run(turn.Run); r.Outcome != nil || r.State != store.RunAbandoned {
		t.Fatalf("after a continue that made no run the paused run is %s, marked %q; want abandoned with no mark", r.State, *r.Outcome)
	}
	if _, err := g.st.DB().ExecContext(g.ctx, `DROP TRIGGER no_run`); err != nil {
		t.Fatal(err)
	}

	next, err := g.r.ContinueFixer(g.ctx, cont)
	if err != nil || next.Run == "" {
		t.Fatalf("ContinueFixer = %+v, %v", next, err)
	}
	if r := run(turn.Run); store.Deref(r.Outcome) != FixerContinued || r.State != store.RunAbandoned || store.Deref(r.Error) != why {
		t.Fatalf("the run the pause ended is %s, %q, %q; want abandoned with its pause, marked %q", r.State, store.Deref(r.Outcome),
			store.Deref(r.Error), FixerContinued)
	}
	if r := run(next.Run); r.Outcome != nil || r.Kind != store.RunFix {
		t.Fatalf("the turn's new run is %s marked %q, want a fix run with no mark", r.Kind, store.Deref(r.Outcome))
	}

	g.r.abandon(g.ctx, next.Run, why) // paused again
	cont.Paused = next.Run
	last, err := g.r.ContinueFixer(g.ctx, cont)
	if err != nil || last.Run == "" {
		t.Fatalf("ContinueFixer after the second pause = %+v, %v", last, err)
	}
	for _, id := range []string{turn.Run, next.Run} {
		if r := run(id); store.Deref(r.Outcome) != FixerContinued {
			t.Errorf("paused run %s is marked %q, want %q", id, store.Deref(r.Outcome), FixerContinued)
		}
	}
	if r := run(last.Run); r.Outcome != nil {
		t.Errorf("the turn's last run is marked %q, want none", *r.Outcome)
	}
}

// A fix cycle's next turn around its local round (DECISIONS "A fix cycle's
// local rounds") goes on from a run that ended, not one a pause cut: the
// continue marks that run continued too, its state kept, so the readers
// that count the factory's fix cycles count the cycle once, in its last
// run, however many turns its local rounds took (the reviewer's Q2 on T5a).
func TestAFixCyclesNextTurnMarksTheRunItGoesOnFrom(t *testing.T) {
	g := newRig(t)
	g.fixerIdentity()
	turn := g.startFixerTurn(5, 7)
	if err := g.st.TransitionRun(g.ctx, turn.Run, nil, store.RunEnded, nil); err != nil {
		t.Fatal(err)
	}
	cont := FixerContinue{Work: 5, Key: "example/shop#7", Role: g.fixerRole("fixer-app"), Cycle: 1, Paused: turn.Run,
		Text: func(run store.Run) string { return "Push now: " + store.Deref(run.ReportPath) }}
	next, err := g.r.ContinueFixer(g.ctx, cont)
	if err != nil || next.Run == "" {
		t.Fatalf("ContinueFixer after an ended run = %+v, %v", next, err)
	}
	r, err := g.st.RunByID(g.ctx, turn.Run)
	if err != nil {
		t.Fatal(err)
	}
	if store.Deref(r.Outcome) != FixerContinued || r.State != store.RunEnded {
		t.Fatalf("the run the next turn goes on from is %s, marked %q; want ended, marked %q", r.State, store.Deref(r.Outcome), FixerContinued)
	}
	if nr, err := g.st.RunByID(g.ctx, next.Run); err != nil || nr.Outcome != nil {
		t.Fatalf("the cycle's last run = %+v, %v: want no mark", nr, err)
	}
}

// runsOf are the runs of PR work id's owner row.
func (g *rig) runsOf(id int64) []store.Run {
	g.t.Helper()
	pr, err := fixRowIn(g.ctx, g.st, id)
	if err != nil {
		g.t.Fatal(err)
	}
	runs, err := g.st.RunsByPR(g.ctx, pr.ID)
	if err != nil {
		g.t.Fatal(err)
	}
	return runs
}

// A next cycle's fixer whose fix identity changed before its prompt (the
// cycle waits before it in state resuming, a pause for hours, and a restart
// brought the config change) gets no prompt as the old identity (R-P3-1 of
// T4a.2b's review): PromptFixer, as ContinueFixer, refuses a live pane made
// as another identity than its role resolves now from the cycle's env
// (ErrFixerIdentity), sending nothing and making no run; the same identity
// gets its prompt in the resumed pane.
func TestPromptFixerRefusesAPaneOfAnotherIdentity(t *testing.T) {
	g := newRig(t)
	g.fixerIdentities(noreply("99"))
	role := g.fixerRole("fixer-app")
	g.startFixerTurn(5, 7)
	g.endFixerTurn(5, "fix-conversation")
	if err := g.r.ParkFixer(g.ctx, 5); err != nil {
		t.Fatalf("ParkFixer: %v", err)
	}
	env := map[string]string{"MAGNUM_PR_URL": "https://github.com/example/shop/pull/7", "MAGNUM_PUSH_BRANCH": "fix-totals"}
	res, err := g.r.ResumeFixer(g.ctx, g.resumeOf(5, 7, env, role))
	if err != nil || !res.Resumed {
		t.Fatalf("ResumeFixer = %+v, %v", res, err)
	}
	runs, prompts := len(g.runsOf(5)), len(g.h.promptTexts())
	next := FixerStart{Work: 5, Key: "example/shop#7", Env: env, Role: g.fixerRole("other-app"), Cycle: 2,
		Input: agents.FixPromptInput{HeadRef: "fix-totals", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-2", OwnPR: true},
		Record: func(context.Context, store.Run) error {
			t.Error("a run of a pane of another identity was recorded")
			return nil
		}}
	if _, err := g.r.PromptFixer(g.ctx, next); !errors.Is(err, ErrFixerIdentity) {
		t.Fatalf("PromptFixer as another identity = %v, want ErrFixerIdentity", err)
	}
	if n := len(g.h.promptTexts()); n != prompts {
		t.Fatalf("%d prompts went to a pane of another identity", n-prompts)
	}
	if n := len(g.runsOf(5)); n != runs {
		t.Fatalf("%d runs made for a pane of another identity", n-runs)
	}
	next.Role, next.Record = role, nil
	turn, err := g.r.PromptFixer(g.ctx, next)
	if err != nil || turn.Run == "" || turn.Pane != res.Pane {
		t.Fatalf("PromptFixer as the same identity = %+v, %v; want a run in the resumed pane %s", turn, err, res.Pane)
	}
}

// The compaction of a resumed fixer and its fresh start (the port of the
// engine's fixCompact's agents calls, which the fix lane runs across its
// ticks): FixerPane reads the live fixer's context figure from its pane's
// status line and whether its agent is idle, CompactFixer types /compact
// into it and waits for the compaction's turn to end, and FreshFixer quits
// it, its conversation kept, and starts a fresh agent in its own pane, with
// no resume. A pane herdr still lists the quit agent in, its CLI gone and
// so no conversation shown, gets no fresh start (agents.ErrBusy: R-P3-2 of
// T4a.2b's review): StartAgent refuses only an agent that shows the
// conversation magnum parked, and would adopt this one as the fresh fixer,
// as the engine's cold judges were lost.
func TestTheFixersCompactionAndFreshStartStayInItsPane(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lingers bool // herdr still lists the agent in the pane after its quit
	}{
		{name: "a fresh agent in its pane"},
		{name: "herdr still lists the agent after its quit", lingers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t)
			g.fixerIdentities(noreply("99"))
			g.startFixerTurn(5, 7)
			g.endFixerTurn(5, "fix-conversation")
			role := g.fixerRole("fixer-app")
			name := fixerAgent(5)
			rule := strings.Repeat("─", 60)
			g.h.screen(name, "⏺ Done.\n\n"+rule+"\n  ❯\n"+rule+"\n  opus · 820k/1m (82%)\n") // its idle composer, its status line under it
			p, err := g.r.FixerPane(g.ctx, 5, role.Name)
			if err != nil || !p.Shown || p.Used != 82 || !p.Idle {
				t.Fatalf("FixerPane = %+v, %v; want 82%% shown, idle", p, err)
			}
			if err := g.r.CompactFixer(g.ctx, 5, role.Name); err != nil {
				t.Fatalf("CompactFixer: %v", err)
			}
			if runs := g.h.runCalls(); len(runs) == 0 || runs[len(runs)-1].Command != agents.CompactCommand {
				t.Fatalf("pane runs %+v, want /compact typed", runs)
			}
			s := g.fixerLive(5)
			pane := store.Deref(s.HerdrPaneID)
			g.h.mu.Lock() // the agent's CLI in the pane's foreground, as while it runs: its quit takes its exit keys
			if g.h.procs == nil {
				g.h.procs = map[string]herdr.ProcessInfo{}
			}
			g.h.procs[pane] = herdr.ProcessInfo{PaneID: pane, ShellPID: 10, ForegroundPGID: 20,
				Foreground: []herdr.Process{{PID: 20, Name: "claude", Argv: []string{"claude"}, Cmdline: "claude"}}}
			g.h.lingers = tc.lingers
			g.h.mu.Unlock()
			starts := len(g.h.startCalls())
			fresh, err := g.r.FreshFixer(g.ctx, 5, role)
			if old, err := g.st.SessionByID(g.ctx, s.ID); err != nil || old.State == store.SessionLive {
				t.Fatalf("the compacted session is %s (%v), want it quit", old.State, err)
			}
			calls := g.h.startCalls()
			if tc.lingers {
				if !errors.Is(err, agents.ErrBusy) || fresh {
					t.Fatalf("FreshFixer into a pane herdr lists an agent in = %v, %v; want agents.ErrBusy", fresh, err)
				}
				if len(calls) != starts {
					t.Fatalf("starts %+v into a pane herdr lists an agent in", calls[starts:])
				}
				return
			}
			if err != nil || !fresh {
				t.Fatalf("FreshFixer = %v, %v", fresh, err)
			}
			if len(calls) != starts+1 || calls[len(calls)-1].PaneID != pane || slices.Contains(calls[len(calls)-1].Args, "fix-conversation") {
				t.Fatalf("starts after the fresh start %+v, want one fresh agent in the fixer's pane %s", calls[starts:], pane)
			}
			if now := g.fixerLive(5); now.ID == s.ID {
				t.Fatalf("the fresh fixer is the old session %d", s.ID)
			}
		})
	}
}
