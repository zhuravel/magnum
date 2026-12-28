package agents

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// Claude Code's question at the resume of a long session, as its pane showed
// it on 2026-12-28.
const resumeScreen = `
 This session is 1h 48m old and 329.1k tokens.

 Resuming the full session uses a lot of your usage limits. Resuming from a summary uses less.

 ❯ 1. Resume from summary (instant, recommended)
   2. Resume full session as-is
   3. Don't ask again

 Enter to confirm · Esc to cancel
`

// resumeNarrow is the question in a review pane of 37 columns.
const resumeNarrow = `
 This session is 1h 48m old and
 329.1k tokens.

 Resuming the full session uses a
 lot of your usage limits. Resuming
 from a summary uses less.

 ❯ 1. Resume from summary (instant,
      recommended)
   2. Resume full session as-is
   3. Don't ask again

 Enter to confirm · Esc to cancel
`

// resumeOn is the question with the cursor on option n (1 to 3).
func resumeOn(n string) string {
	s := strings.Replace(resumeScreen, "❯ 1.", "  1.", 1)
	return strings.Replace(s, "  "+n+".", "❯ "+n+".", 1)
}

func TestDetectResumeDialog(t *testing.T) {
	for name, tc := range map[string]struct {
		text   string
		cursor int
		ok     bool
	}{
		"as captured":                  {resumeScreen, 0, true},
		"the cursor on the full one":   {resumeOn("2"), 1, true},
		"the cursor on the last":       {resumeOn("3"), 2, true},
		"without the instant hint":     {strings.Replace(resumeScreen, "(instant, recommended)", "(recommended)", 1), 0, true},
		"a pane 37 columns wide":       {resumeNarrow, 0, true},
		"broken after its first words": {strings.Replace(resumeNarrow, "is 1h 48m old and", "is\n 1h 48m old and", 1), 0, true},
		"its words as prose":           {strings.Join(strings.Fields(resumeOn("2")), " "), 0, false},
		"no key hints":                 {strings.Replace(resumeScreen, "Enter to confirm · Esc to cancel", "", 1), 0, false},
		"other text in between":        {strings.Replace(resumeScreen, " Resuming the full", " Run this.\n\n Resuming the full", 1), 0, false},
		"no cursor":                    {strings.Replace(resumeScreen, "❯", " ", 1), 0, false},
		"two cursors":                  {strings.Replace(resumeScreen, "  2.", "❯ 2.", 1), 0, false},
		"no title":                     {strings.Replace(resumeScreen, "This session is", "Session:", 1), 0, false},
		"title quoted in a line":       {strings.Replace(resumeScreen, "This session is", "notes: This session is", 1), 0, false},
		"an option more in between":    {strings.Replace(resumeScreen, "   2.", "   2. Start again\n   3.", 1), 0, false},
		"output below the options":     {resumeScreen + "\n$ ls\n", 0, false},
		"another dialog":               {claudeTrustScreen, 0, false},
		"title alone at the last row":  {"This session is 1h 48m old and 329.1k tokens.", 0, false},
		"options cut by the screen":    {"This session is 2h old and 9k tokens.\n❯ 1. Resume from summary\n  2. Resume full session as-is", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			if cursor, ok := detectResumeDialog(tc.text); ok != tc.ok || ok && cursor != tc.cursor {
				t.Fatalf("detect = %d, %v; want %d, %v", cursor, ok, tc.cursor, tc.ok)
			}
			if tc.ok && !dialogShown(tc.text) {
				t.Fatal("dialogShown misses the question: an Enter of magnum's would pick the summary")
			}
		})
	}
}

// resumeAgent scripts an agent that stands at the resume question: "down"
// and "up" move the cursor unless stuck, and Enter ends the question.
func resumeAgent(e *env, name, screen string, stuck bool, unblock func(*fakeHerdr)) {
	e.h.mu.Lock()
	e.h.reads[name] = screen
	e.h.mu.Unlock()
	e.h.onKeys = func(f *fakeHerdr, target string, keys []string) {
		if target != name {
			return
		}
		for _, k := range keys {
			cursor, ok := detectResumeDialog(f.reads[name])
			switch {
			case !ok:
				panic("a key pressed with no question on screen")
			case k == "enter":
				if cursor != resumeFull {
					panic("enter pressed while the full session is not selected")
				}
				f.reads[name] = claudeIdleScreen
				for i := range f.agents {
					if f.agents[i].Name == name {
						f.agents[i].AgentStatus = herdr.StatusIdle
					}
				}
				if unblock != nil {
					unblock(f)
				}
			case !stuck:
				f.reads[name] = resumeOn("2")
			}
		}
	}
}

func (e *env) resumeEvents() int {
	e.t.Helper()
	evs, err := e.st.EventsBySubject(e.ctx, "pr:talkable/talkable#11920", 0)
	if err != nil {
		e.t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Kind == EventResumeDialogAnswered {
			n++
		}
	}
	return n
}

// A Claude agent that comes up at the resume question keeps its full
// session: a reviewer stood there for two hours, its prompt refused.
func TestStartAgentResumesTheFullSessionAtClaudesQuestion(t *testing.T) {
	for name, tc := range map[string]struct {
		screen, keys string
		stuck        bool
		answered     int
	}{
		"from the summary": {screen: resumeScreen, keys: "down enter", answered: 1},
		"already on it":    {screen: resumeOn("2"), keys: "enter", answered: 1},
		"from the last":    {screen: resumeOn("3"), keys: "up enter", answered: 1},
		"the cursor stuck": {screen: resumeScreen, keys: "down", stuck: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			ws := e.workspace()
			agent := "mg-11920-claude-review-5d01cf"
			resumeAgent(e, agent, tc.screen, tc.stuck, nil)
			e.h.startStatus = herdr.StatusBlocked
			if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), ws.Panes[RoleClaude], ""); err != nil {
				t.Fatalf("StartAgent: %v", err)
			}
			var keys []string
			for _, k := range e.keysSent() {
				keys = append(keys, strings.TrimPrefix(k, agent+":"))
			}
			if got := strings.Join(keys, " "); got != tc.keys {
				t.Fatalf("keys = %q, want %q", got, tc.keys)
			}
			if n := e.resumeEvents(); n != tc.answered {
				t.Fatalf("events = %d, want %d", n, tc.answered)
			}
		})
	}
}

// A prompt refused at the question is sent again once it is answered, also
// long after the agent's start: the question waited there since a round that
// ended.
func TestSubmitAnswersTheResumeQuestionAndRetriesOnce(t *testing.T) {
	e := newEnv(t)
	e.started()
	name := "mg-11920-claude-review-5d01cf"
	e.h.setAgentStatus(name, herdr.StatusBlocked)
	resumeAgent(e, name, resumeScreen, false, blockPrompts(e))
	e.clock.Add(2 * time.Hour)
	id, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunRereview, "/code-review x")
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if n := len(e.h.prompts); n != 2 {
		t.Fatalf("prompts = %d, want 2 (rejected, then re-sent)", n)
	}
	if r := e.run1(id); r.State != store.RunWorking || r.Error != nil {
		t.Fatalf("run = %+v", r)
	}
	if n := e.resumeEvents(); n != 1 {
		t.Fatalf("events = %d, want 1", n)
	}
}

// The question is Claude Code's: a Codex pane that shows its text is left
// alone.
func TestTheResumeQuestionIsAnsweredForClaudeAlone(t *testing.T) {
	e := newEnv(t)
	e.started()
	name := "mg-11920-codex-judge-5d01cf"
	blockPrompts(e)
	resumeAgent(e, name, resumeScreen, false, nil)
	if _, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunInitial, "go"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("err = %v, want ErrBlocked", err)
	}
	if keys := e.keysSent(); len(keys) != 0 {
		t.Fatalf("keys = %v, want none", keys)
	}
}

// A pane can report its agent idle while the answered question is still
// painted: no second Enter is pressed, it would go to what comes next.
func TestTheResumeQuestionStillPaintedGetsNoSecondEnter(t *testing.T) {
	e := newEnv(t)
	ws := e.workspace()
	agent := "mg-11920-claude-review-5d01cf"
	resumeAgent(e, agent, resumeOn("2"), false, func(f *fakeHerdr) {
		f.reads[agent] = resumeOn("2")
		reads := 0
		f.onRead = func(f *fakeHerdr, target string) {
			if reads++; target == agent && reads == 6 {
				f.reads[agent] = claudeIdleScreen
			}
		}
	})
	e.h.startStatus = herdr.StatusBlocked
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), ws.Panes[RoleClaude], ""); err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	if keys := e.keysSent(); len(keys) != 1 {
		t.Fatalf("keys = %v, want one enter", keys)
	}
	if text := e.h.reads[agent]; text != claudeIdleScreen {
		t.Fatalf("the start went on over the question still on screen:\n%s", text)
	}
}

// The question can come right after the folder-trust dialog, in the same
// start.
func TestTheResumeQuestionAfterTheTrustDialogIsAnswered(t *testing.T) {
	e := newEnv(t)
	ws := e.workspace()
	agent := "mg-11920-claude-review-5d01cf"
	ta := &trustAgent{name: agent, screen: claudeTrustScreen, idle: claudeIdleScreen, moves: map[string]string{
		"down": strings.NewReplacer("❯ No, exit", "  No, exit", "  Yes, I trust", "❯ Yes, I trust").Replace(claudeTrustScreen),
	}, unblock: func(f *fakeHerdr) {
		f.reads[agent] = resumeOn("2")
		for i := range f.agents {
			if f.agents[i].Name == agent {
				f.agents[i].AgentStatus = herdr.StatusBlocked
			}
		}
		f.onKeys = func(f *fakeHerdr, _ string, _ []string) {
			f.reads[agent] = claudeIdleScreen
			for i := range f.agents {
				if f.agents[i].Name == agent {
					f.agents[i].AgentStatus = herdr.StatusIdle
				}
			}
		}
	}}
	ta.install(e.h)
	e.h.startStatus = herdr.StatusBlocked
	e.h.startErr = &herdr.Error{Method: "agent.start", Code: codeAgentNotReady, Message: "blocked"}
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleClaude), ws.Panes[RoleClaude], ""); err != nil {
		t.Fatalf("StartAgent: %v", err)
	}
	if n := e.resumeEvents(); n != 1 {
		t.Fatalf("resume answers = %d, want 1", n)
	}
}
