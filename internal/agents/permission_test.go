package agents

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// Permission prompts as Claude Code and Codex 0.160 render them in a pane's
// visible screen. claudeRmPrompt is the live one that blocked a round: Claude
// Code asks even under --dangerously-skip-permissions (rule over the dialog,
// title, the command card, the question, the options, the key hints).
const (
	claudeRmPrompt = `⏺ Writing the review now.

────────────────────────────────────────────────────────────────────────────
 Bash command · from the code-review agent
 │ Create the review output directory, remove the scratch export, confirm the worktree is clean
 │ mkdir -p out ; S="/private/tmp/x/scratchpad"; rm -rf "$S/run"; git -C /Users/x/Projects/talkable.review1 status --short | head -5
 │ Dangerous rm operation on possibly-empty variable path: ${S}/run (use a literal path: when the expansion is empty this removes /run)

 Do you want to proceed?
 ❯ 1. Yes
   2. No

 Esc to cancel · Tab to amend
`
	// claudeEditPrompt has three options, the second wrapped in a narrow pane.
	claudeEditPrompt = `────────────────────────────────────────────
 Edit file
 │ app/models/user.rb

 Do you want to make this edit to user.rb?
 ❯ 1. Yes
   2. Yes, allow all edits during this session
      (shift+tab)
   3. No, and tell Claude what to do differently
      (esc)

 Esc to cancel · Tab to amend
`
	codexCommandPrompt = `• Running the specs.

  Would you like to run the following command?

  Reason: Need network access to fetch gems

  $ bundle install

› 1. Yes, proceed (y)
  2. Yes, and don't ask again for this command (a)
  3. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to cancel
`
	codexEditsPrompt = `  Would you like to make the following edits?

  app/models/user.rb (+1 -1)

› 1. Yes, proceed (y)
  2. No, and tell Codex what to do differently (esc)

  Press enter to confirm or esc to cancel
`
	claudeRejected = "⏺ Bash(rm -rf \"$S/run\")\n  ⎿  User rejected the command\n\n  ⎿  Interrupted · What should Claude do instead?\n\n" + "╭──────╮\n│ >    │\n╰──────╯\n"
	// claudeScrolledPrompt is the dialog that blocked claude-review in an
	// 80x24 Rex block (2026-12-07, the S13 trial): the dialog scrolls, so
	// its body's top is gone and a scroll marker sits under the options,
	// and the composer's top rule, labelled with the session's name, closes
	// the screen.
	claudeScrolledPrompt = ` │ EOF
 │ cp "$S/fixtest/clamp/span_test.go" "$S/fixtest-m1/clamp/span_test.go"; cd
 │ "$S/fixtest" && gofmt -l . && go vet -tags ci ./... && echo ok
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 │ Dangerous rm operation on possibly-empty variable path: "$S/$v" in ` + "`rm -rf" + `
 │ "$S/$v"` + "`" + ` (rewrite it as "${S:?}/${v:?}" or use a literal path)
 ⚠ Claude Code will automatically block this request in 0:19, to avoid holding
 up an unattended session
 Do you want to proceed?
 ❯ 1. Yes
   2. No
 ↑ 51 more lines
 Esc to cancel · Tab to amend
───────────────────────────────────────── PR #8 claude-review - example ─
`
	// claudeCountdownWide is the T1 trial's dialog whole, as a 200x50 pane
	// shows it: its title under the rule, then Claude Code's countdown to
	// its auto-block over the question, whose time (%s) ticks each second.
	claudeCountdownWide = `⏺ Running the mutant's test.

────────────────────────────────────────────────────────────────────────────────────────────────────
 Bash command

   cp "$S/fixtest/clamp/span_test.go" "$S/fixtest-m1/clamp/span_test.go"; rm -rf "$S/$v"
   Copy the fixture and clear the mutant's folder

 Dangerous rm operation on possibly-empty variable path: "$S/$v" in ` + "`rm -rf \"$S/$v\"`" + ` (rewrite it as "${S:?}/${v:?}" or use a literal path)
 ⚠ Claude Code will automatically block this request in %s, to avoid holding up an unattended session
 Do you want to proceed?
 ❯ 1. Yes
   2. No

 Esc to cancel · Tab to amend
──────────────────────────────────────────────────────────────────────── PR #8 claude-review - example ─
`
	// claudeCountdownNarrow is the same dialog in an 80-column pane: the
	// countdown wraps, its tail on a line of its own.
	claudeCountdownNarrow = `────────────────────────────────────────────────────────────────────────────────
 Bash command

   cp "$S/fixtest/clamp/span_test.go" "$S/fixtest-m1/clamp/span_test.go"; rm -rf
   "$S/$v"

 ⚠ Claude Code will automatically block this request in %s, to avoid holding
 up an unattended session
 Do you want to proceed?
 ❯ 1. Yes
   2. No

 Esc to cancel · Tab to amend
`
	// claudeComposer is Claude Code's composer under a transcript: its top
	// rule labelled with the session's name, the prompt line, its bottom
	// rule and a status line.
	claudeComposer = "──────────────────────────────────────── PR #8 claude-review - example ─\n❯ \n" +
		"────────────────────────────────────────────────────────────────────────\n  ? for shortcuts\n"
	// codexWorkedFor is the full-width separator Codex draws over a turn's
	// final message: one rule character, the time the turn took, and a run
	// to the pane's edge, which composerRuleLine reads as a labelled rule.
	codexWorkedFor = "─ Worked for 2m 05s ──────────────────────────────────────────────────"
)

func TestDetectPermissionPrompt(t *testing.T) {
	boxed := "╭──────────────────────────────────────────────╮\n│ Bash command                                 │\n│   rm -rf tmp/cache                           │\n" +
		"│ Do you want to proceed?                      │\n│ ❯ 1. Yes                                     │\n" +
		"│   2. No, and tell Claude what to do differently (esc) │\n╰──────────────────────────────────────────────╯\n"
	cases := []struct {
		name     string
		text     string
		ok       bool
		header   string
		denyNum  string // "" = a (y/n) prompt
		denyText string
	}{
		{"claude rm check", claudeRmPrompt, true, "Bash command · from the code-review agent", "2", "No"},
		{"claude without the rule", strings.SplitN(claudeRmPrompt, "────────────────────────────────────────────────────────────────────────────\n", 2)[1],
			true, "Do you want to proceed?", "2", "No"},
		{"claude boxed", boxed, true, "Bash command", "2", "No, and tell Claude what to do differently (esc)"},
		{"claude three options wrapped", claudeEditPrompt, true, "Edit file", "3", "No, and tell Claude what to do differently (esc)"},
		{"codex command", codexCommandPrompt, true, "Would you like to run the following command?", "3", "No, and tell Codex what to do differently (esc)"},
		{"codex edits", codexEditsPrompt, true, "Would you like to make the following edits?", "2", "No, and tell Codex what to do differently (esc)"},
		{"allow y/n", "Allow? (y/n)\n", true, "Allow? (y/n)", "", ""},
		{"allow command [y/N]", "  Allow command `make deploy`? [y/N]\n\n  esc to cancel\n", true, "Allow command `make deploy`? [y/N]", "", ""},
		{"claude scrolled in a 24-row pane, a scroll marker and the labelled composer rule under it", claudeScrolledPrompt, true,
			"Do you want to proceed?", "2", "No"},
		{"claude scrolled down", strings.Replace(claudeScrolledPrompt, "↑ 51 more lines", "↓ 3 more lines", 1), true,
			"Do you want to proceed?", "2", "No"},
		{"claude with the labelled composer rule under it", claudeRmPrompt + "────────────────────────────── PR #8 claude-review - example ─\n",
			true, "Bash command · from the code-review agent", "2", "No"},
		{"claude with a narrow pane's labelled composer rule under it", claudeRmPrompt + " PR #8 claude-review - exampl… ─\n",
			true, "Bash command · from the code-review agent", "2", "No"},

		{"transcript quoting the question", "⏺ The installer asks \"Do you want to proceed?\" before it deletes anything.\n\n> \n", false, "", "", ""},
		{"question alone in output", "Do you want to proceed?\nThe script continues without asking.\n", false, "", "", ""},
		{"quoted prompt the output continues under", strings.TrimSuffix(claudeRmPrompt, "\n") + "\n⏺ That was the prompt the docs describe; moving on.\n", false, "", "", ""},
		{"quoted prompt, a scroll marker and output under it", claudeRmPrompt + " ↑ 4 more lines\n⏺ That was the prompt the docs describe; moving on.\n",
			false, "", "", ""},
		{"quoted prompt under the composer", claudeRmPrompt + claudeComposer, false, "", "", ""},
		{"quoted prompt and a line that talks of more lines", claudeRmPrompt + " ↑ 51 more lines were added\n", false, "", "", ""},
		{"quoted prompt and more lines with no arrow", claudeRmPrompt + " 51 more lines\n", false, "", "", ""},
		{"quoted prompt and an indented labelled rule", claudeRmPrompt +
			"  ────────────────────────────── PR #8 claude-review - example ─\n", false, "", "", ""},
		{"quoted prompt and a short labelled rule of output", claudeRmPrompt + "─── note ─\n", false, "", "", ""},
		{"quoted prompt, Codex's worked-for separator and its composer", codexCommandPrompt + "\n" + codexWorkedFor +
			"\n\n• Installed the gems.\n\n› Ask Codex to do anything\n\n  100% context left · ? for shortcuts\n", false, "", "", ""},
		{"quoted prompt and a labelled rule with text after it", claudeRmPrompt +
			"────────────────────────────── PR #8 claude-review - example ─ and more\n", false, "", "", ""},
		{"no cursor on any option", strings.Replace(claudeRmPrompt, "❯ 1. Yes", "  1. Yes", 1), false, "", "", ""},
		{"no No option", strings.Replace(claudeRmPrompt, "2. No", "2. Yes, always", 1), false, "", "", ""},
		{"no Yes option", strings.Replace(claudeRmPrompt, "1. Yes", "1. Maybe", 1), false, "", "", ""},
		{"numbers out of order", strings.Replace(claudeRmPrompt, "2. No", "3. No", 1), false, "", "", ""},
		{"one option", strings.Replace(claudeRmPrompt, "   2. No\n", "", 1), false, "", "", ""},
		{"y/n with output under it", "Allow? (y/n)\nok, continuing\n", false, "", "", ""},
		{"codex trust", codexTrustScreen, false, "", "", ""},
		{"claude trust", claudeTrustScreen, false, "", "", ""},
		{"claude old trust", "Do you trust the files in this folder?\n\n❯ 1. Yes, proceed\n  2. No, exit\n\nEnter to confirm · Esc to exit\n", false, "", "", ""},
		{"codex approval-mode trust", "Allow Codex to work in this folder without asking for approval?\n\n› 1. Yes, allow Codex to work in this folder\n  2. No, ask me to approve edits and commands\n", false, "", "", ""},
		{"idle", claudeIdleScreen, false, "", "", ""},
		{"empty", "", false, "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := detectPermissionPrompt(tc.text)
			if ok != tc.ok {
				t.Fatalf("detect = %+v, %v; want ok %v", p, ok, tc.ok)
			}
			if !ok {
				return
			}
			if p.header != tc.header || p.key == "" {
				t.Fatalf("header = %q (key %q), want %q", p.header, p.key, tc.header)
			}
			if tc.denyNum == "" {
				if p.options != nil {
					t.Fatalf("options = %+v, want a (y/n) prompt", p.options)
				}
				return
			}
			if d := p.options[p.deny]; d.num != tc.denyNum || d.label != tc.denyText || d.selected {
				t.Fatalf("deny option = %+v, want %s. %q", d, tc.denyNum, tc.denyText)
			}
			if p.cursor() != 0 {
				t.Fatalf("cursor = %d, want the first option", p.cursor())
			}
		})
	}
}

func TestPermissionPromptKey(t *testing.T) {
	a, _ := detectPermissionPrompt(claudeRmPrompt)
	moved, _ := detectPermissionPrompt(strings.Replace(strings.Replace(claudeRmPrompt, "❯ 1. Yes", "  1. Yes", 1), "  2. No", "❯ 2. No", 1))
	other, _ := detectPermissionPrompt(strings.Replace(claudeRmPrompt, `rm -rf "$S/run"`, `rm -rf "$S/tmp"`, 1))
	codexA, _ := detectPermissionPrompt(codexCommandPrompt)
	codexB, _ := detectPermissionPrompt(strings.Replace(codexCommandPrompt, "$ bundle install", "$ bundle exec rake", 1))
	if a.key != moved.key {
		t.Fatal("moving the cursor must keep the prompt's identity")
	}
	if a.key == other.key || codexA.key == codexB.key {
		t.Fatal("another command is another prompt")
	}
}

// Claude Code's countdown to its auto-block ("… will automatically block
// this request in 0:19, …") sits over the question and ticks each second;
// a 200x50 pane shows the dialog's title too, so the countdown is in the
// lines the key reads (the T1 review's P3-2). The countdown line, and its
// wrapped tail in a narrow pane, are left out of the key: one dialog keeps
// one key while it ticks, and two dialogs still have two.
func TestAPromptsKeyLeavesItsCountdownOut(t *testing.T) {
	detect := func(screen string) permPrompt {
		t.Helper()
		p, ok := detectPermissionPrompt(screen)
		if !ok {
			t.Fatalf("no prompt in\n%s", screen)
		}
		return p
	}
	wide19, wide18 := detect(fmt.Sprintf(claudeCountdownWide, "0:19")), detect(fmt.Sprintf(claudeCountdownWide, "0:18"))
	if wide19.header != "Bash command" {
		t.Fatalf("header = %q, want the dialog's title (the key reads from it)", wide19.header)
	}
	if wide19.key != wide18.key {
		t.Errorf("the whole dialog at 0:19 and at 0:18: keys %s and %s, want one", wide19.key, wide18.key)
	}
	if narrow19, narrow9 := detect(fmt.Sprintf(claudeCountdownNarrow, "0:19")), detect(fmt.Sprintf(claudeCountdownNarrow, "0:09")); narrow19.key != narrow9.key {
		t.Errorf("the wrapped dialog at 0:19 and at 0:09: keys %s and %s, want one", narrow19.key, narrow9.key)
	}
	other := detect(strings.Replace(fmt.Sprintf(claudeCountdownWide, "0:18"), `rm -rf "$S/$v"`+"\n", `rm -rf "$S/$w"`+"\n", 1))
	if other.key == wide19.key {
		t.Error("another command under a countdown is another prompt")
	}
	if detect(fmt.Sprintf(claudeCountdownNarrow, "0:19")).key == wide19.key {
		t.Error("another dialog under a countdown is another prompt")
	}
	three := detect(strings.Replace(fmt.Sprintf(claudeCountdownNarrow, "0:19"), "   2. No\n", "   2. Yes, and don't ask again\n   3. No\n", 1))
	if three.key == detect(fmt.Sprintf(claudeCountdownNarrow, "0:19")).key {
		t.Error("other options under the same countdown are another prompt: the countdown's tail ends at the question")
	}
	// A pane narrower still (a herdr pane) wraps the countdown before its
	// time: the tail that ticks is left out too.
	before := func(at string) string {
		return strings.Replace(fmt.Sprintf(claudeCountdownNarrow, at), "block this request in "+at+", to avoid holding\n up an",
			"block this request in\n "+at+", to avoid holding up an", 1)
	}
	if a, b := detect(before("0:19")), detect(before("0:18")); a.key != b.key {
		t.Errorf("the countdown wrapped before its time, at 0:19 and at 0:18: keys %s and %s, want one", a.key, b.key)
	}
	// What the dialog's body says over a blank line is no countdown's tail:
	// a card that happens to say "will automatically block" keeps the rest
	// of the dialog in its key.
	card := func(v string) string {
		return strings.Replace(strings.Replace(fmt.Sprintf(claudeCountdownWide, "0:19"), "Copy the fixture and clear the mutant's folder",
			"The hook will automatically block the push", 1), `variable path: "$S/$v"`, `variable path: "$S/`+v+`"`, 1)
	}
	if detect(card("$v")).key == detect(card("$w")).key {
		t.Error("two dialogs whose card says it will automatically block, and that differ under it, are two prompts")
	}
}

// blockedOn prompts claude-review (a run in flight), then shows screen in its
// pane with the agent blocked. It returns the run id.
func (e *env) blockedOn(role Role, screen string) string {
	e.t.Helper()
	e.clock.Add(3 * time.Minute)
	id, err := e.m.Prompt(e.ctx, e.pr, role, store.RunInitial, "review")
	if err != nil {
		e.t.Fatalf("Prompt %s: %v", role, err)
	}
	name := store.Deref(e.session(role).AgentName)
	e.h.setAgentStatus(name, herdr.StatusBlocked)
	e.h.mu.Lock()
	e.h.reads[name] = screen
	e.h.keys = nil
	e.h.mu.Unlock()
	return id
}

func (e *env) promptEvents(kind string) []store.Event {
	e.t.Helper()
	evs, err := e.st.EventsBySubject(e.ctx, "pr:talkable/talkable#11920", 0)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []store.Event
	for _, ev := range evs {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

const claudeAgent = "mg-11920-claude-review-5d01cf"

// resolveOn makes the fake agent leave its prompt when it receives key: the
// screen becomes claudeRejected and the agent works again.
func resolveOn(key string) func(f *fakeHerdr, target string, keys []string) {
	return func(f *fakeHerdr, target string, keys []string) {
		if !slices.Contains(keys, key) {
			return
		}
		f.reads[target] = claudeRejected
		for i := range f.agents {
			if f.agents[i].Name == target {
				f.agents[i].AgentStatus = herdr.StatusWorking
			}
		}
	}
}

func TestObserveDeniesClaudePermissionPrompt(t *testing.T) {
	cursorOnNo := strings.Replace(strings.Replace(claudeRmPrompt, "❯ 1. Yes", "  1. Yes", 1), "  2. No", "❯ 2. No", 1)
	cases := []struct {
		name  string
		onKey func(f *fakeHerdr, target string, keys []string)
		want  []string
	}{
		// Claude Code selects an option by its number: the prompt is gone.
		{"number selects", resolveOn("2"), []string{claudeAgent + ":2"}},
		// The number only moves the cursor: Enter confirms No.
		{"number moves the cursor", func(f *fakeHerdr, target string, keys []string) {
			if slices.Contains(keys, "2") {
				f.reads[target] = cursorOnNo
			}
			resolveOn("enter")(f, target, keys)
		}, []string{claudeAgent + ":2", claudeAgent + ":enter"}},
		// The number does nothing: the cursor stays on Yes, so no Enter; Escape cancels.
		{"number ignored", resolveOn("esc"), []string{claudeAgent + ":2", claudeAgent + ":esc"}},
		// Enter does not take: Escape once.
		{"enter ignored", func(f *fakeHerdr, target string, keys []string) {
			if slices.Contains(keys, "2") {
				f.reads[target] = cursorOnNo
			}
		}, []string{claudeAgent + ":2", claudeAgent + ":enter", claudeAgent + ":esc"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.started()
			run := e.blockedOn(RoleClaude, claudeRmPrompt)
			e.h.onKeys = tc.onKey

			o := e.observe()[RoleClaude]
			if o.Kind != ObsPromptDenied || o.Status != herdr.StatusBlocked || o.Run == nil || o.Run.ID != run {
				t.Fatalf("observation = %+v, want prompt_denied for run %s", o, run)
			}
			if got := e.keysSent(); !slices.Equal(got, tc.want) {
				t.Fatalf("keys = %q, want %q", got, tc.want)
			}
			for _, k := range e.keysSent() {
				if strings.Contains(k, ":1") || strings.Contains(k, ":y") {
					t.Fatalf("keys %q approve", k)
				}
			}
			evs := e.promptEvents(EventPromptDenied)
			if len(evs) != 1 || evs[0].Level != "info" || !strings.Contains(evs[0].Message, "Bash command · from the code-review agent") {
				t.Fatalf("events = %+v", evs)
			}
			var data map[string]any
			if err := json.Unmarshal(evs[0].Data, &data); err != nil {
				t.Fatal(err)
			}
			if data["role"] != string(RoleClaude) || data["kind"] != KindClaude || data["header"] != "Bash command · from the code-review agent" ||
				data["run"] != run || data["count"] != float64(1) {
				t.Fatalf("event data = %v", data)
			}
			if strings.Contains(string(evs[0].Data), "rm -rf") || strings.Contains(evs[0].Message, "rm -rf") {
				t.Fatal("the event must carry the header, not the command")
			}
		})
	}
}

func TestObserveAfterDenyIsWorkingNotHuman(t *testing.T) {
	e := newEnv(t)
	e.started()
	run := e.blockedOn(RoleClaude, claudeRmPrompt)
	e.h.onKeys = resolveOn("2")
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied {
		t.Fatalf("tick 1 = %+v", o)
	}
	e.clock.Add(10 * time.Minute) // well past the prompt grace
	o := e.observe()[RoleClaude]
	if o.Kind != "" || o.Status != herdr.StatusWorking || o.Run == nil || o.Run.ID != run {
		t.Fatalf("tick 2 = %+v, want working on the run", o)
	}
	if pr := e.reloadPR(); pr.HumanActiveAt != nil {
		t.Fatalf("human_active_at = %v after a deny", pr.HumanActiveAt)
	}
	if r := e.run1(run); r.State != store.RunWorking {
		t.Fatalf("run = %+v", r)
	}
}

func TestObserveDeniesCodexApproval(t *testing.T) {
	cases := []struct {
		name, screen string
		want         []string
	}{
		{"command", codexCommandPrompt, []string{"3"}},
		{"edits", codexEditsPrompt, []string{"2"}},
		{"y/n", "  Allow command? (y/n)\n", []string{"n,enter"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.started()
			e.blockedOn(RoleJudge, tc.screen)
			e.h.onKeys = func(f *fakeHerdr, target string, keys []string) { f.reads[target] = codexIdleScreen }
			if o := e.observe()[RoleJudge]; o.Kind != ObsPromptDenied {
				t.Fatalf("judge = %+v", o)
			}
			var want []string
			for _, k := range tc.want {
				want = append(want, "mg-11920-codex-judge-5d01cf:"+k)
			}
			if got := e.keysSent(); !slices.Equal(got, want) {
				t.Fatalf("keys = %q, want %q", got, want)
			}
			if evs := e.promptEvents(EventPromptDenied); len(evs) != 1 || !strings.Contains(evs[0].Message, "codex permission prompt of codex-judge") {
				t.Fatalf("events = %+v", evs)
			}
		})
	}
}

func TestObservePermissionPromptLeftAlone(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(e *env)
		screen string
	}{
		{"kind waits", func(e *env) {
			e.setKind(KindClaude, func(k *config.Kind) { k.OnPermissionPrompt = config.PermissionWait })
		}, claudeRmPrompt},
		{"transcript quoting the question", nil, "⏺ Claude Code asks \"Do you want to proceed?\" here.\n  ⎿  1. Yes\n\n> \n"},
		{"trust dialog", nil, claudeTrustScreen},
		{"unreadable", func(e *env) {
			e.h.errs["AgentRead"] = &herdr.Error{Code: "boom"}
			e.h.errs["PaneRead"] = &herdr.Error{Code: "boom"}
		}, claudeRmPrompt},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.started()
			e.blockedOn(RoleClaude, tc.screen)
			if tc.setup != nil {
				tc.setup(e)
			}
			if o := e.observe()[RoleClaude]; o.Kind != ObsBlocked {
				t.Fatalf("observation = %+v, want blocked", o)
			}
			if got := e.keysSent(); len(got) != 0 {
				t.Fatalf("keys = %q, want none", got)
			}
			if evs := e.promptEvents(EventPromptDenied); len(evs) != 0 {
				t.Fatalf("events = %+v", evs)
			}
		})
	}
}

func TestObserveDenyKeysFailing(t *testing.T) {
	e := newEnv(t)
	e.started()
	e.blockedOn(RoleClaude, claudeRmPrompt)
	e.h.errs["AgentSendKeys"] = &herdr.Error{Code: "boom"}
	e.h.errs["PaneSendKeys"] = &herdr.Error{Code: "boom"}
	for tick := 1; tick <= 2; tick++ {
		if o := e.observe()[RoleClaude]; o.Kind != ObsBlocked {
			t.Fatalf("tick %d = %+v, want blocked: no key reached the agent", tick, o)
		}
	}
	if evs := e.promptEvents(EventPromptDenied); len(evs) != 0 {
		t.Fatalf("events = %+v", evs)
	}
	delete(e.h.errs, "AgentSendKeys")
	e.h.onKeys = resolveOn("2")
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied {
		t.Fatalf("after recovery = %+v", o)
	}
	if evs := e.promptEvents(EventPromptDenied); len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"count":1`) {
		t.Fatalf("events = %+v, want the first deny of the run", evs)
	}
}

func TestObservePermissionPromptWithoutRunIsLeftToTheHuman(t *testing.T) {
	e := newEnv(t)
	e.started()
	e.h.setAgentStatus(claudeAgent, herdr.StatusBlocked)
	e.h.reads[claudeAgent] = claudeRmPrompt
	if o := e.observe()[RoleClaude]; o.Kind != ObsBlocked || o.Run != nil {
		t.Fatalf("observation = %+v, want blocked", o)
	}
	if got := e.keysSent(); len(got) != 0 {
		t.Fatalf("keys = %q, want none: no magnum run is in flight", got)
	}
}

func TestObserveSamePromptWaitsOneTick(t *testing.T) {
	e := newEnv(t)
	e.started()
	e.blockedOn(RoleClaude, claudeRmPrompt)
	e.h.onKeys = func(*fakeHerdr, string, []string) {} // the screen does not change
	want := []string{claudeAgent + ":2", claudeAgent + ":esc"}
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied || !slices.Equal(e.keysSent(), want) {
		t.Fatalf("tick 1 = %+v, keys %q", o, e.keysSent())
	}
	// Still on screen a tick (5 s) after the deny: wait for the screen.
	e.clock.Add(5 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied || len(e.keysSent()) != 2 {
		t.Fatalf("tick 2 = %+v, keys %q", o, e.keysSent())
	}
	// Still there a tick later, denyCatchUp after the deny: deny again.
	e.clock.Add(5 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied || len(e.keysSent()) != 4 {
		t.Fatalf("tick 3 = %+v, keys %q", o, e.keysSent())
	}
	if n := len(e.promptEvents(EventPromptDenied)); n != 2 {
		t.Fatalf("denied events = %d, want 2", n)
	}
}

// The S13 trial's dialog (2026-12-07): Claude Code's dangerous-rm prompt in
// an 80x24 Rex block, scrolled, with a scroll marker under its options and
// the composer's labelled rule at the bottom, which magnum logged as "agent
// waits on a dialog" three times and denied none of. It is denied once, by
// the number of its No, and the screen that shows it a tick later is the
// same prompt, not denied again.
func TestObserveDeniesClaudesScrolledDialogOnce(t *testing.T) {
	e := newEnv(t)
	e.started()
	run := e.blockedOn(RoleClaude, claudeScrolledPrompt)
	e.h.onKeys = func(*fakeHerdr, string, []string) {} // the screen has not caught up yet
	o := e.observe()[RoleClaude]
	if o.Kind != ObsPromptDenied || o.Run == nil || o.Run.ID != run {
		t.Fatalf("observation = %+v, want prompt_denied for run %s", o, run)
	}
	if got, want := e.keysSent(), []string{claudeAgent + ":2", claudeAgent + ":esc"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %q, want %q", got, want)
	}
	e.clock.Add(5 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied || len(e.keysSent()) != 2 {
		t.Fatalf("the next tick = %+v, keys %q; want the same prompt left to catch up", o, e.keysSent())
	}
	evs := e.promptEvents(EventPromptDenied)
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "Do you want to proceed?") {
		t.Fatalf("denied events = %+v, want one", evs)
	}
}

// The deny guard holds for a dialog whose countdown ticks (the T1 review's
// P3-2): the screen that still shows it after the deny, its countdown a few
// seconds on, is the same prompt within denyCatchUp, and gets no second No.
func TestObserveDeniesADialogWhoseCountdownTicksOnce(t *testing.T) {
	e := newEnv(t)
	e.started()
	e.blockedOn(RoleClaude, fmt.Sprintf(claudeCountdownWide, "0:19"))
	e.h.onKeys = func(f *fakeHerdr, target string, _ []string) { // the screen has not caught up; the countdown ticks
		f.reads[target] = fmt.Sprintf(claudeCountdownWide, "0:18")
	}
	want := []string{claudeAgent + ":2", claudeAgent + ":esc"}
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied || !slices.Equal(e.keysSent(), want) {
		t.Fatalf("tick 1 = %+v, keys %q; want one deny", o, e.keysSent())
	}
	e.clock.Add(5 * time.Second)
	e.h.mu.Lock()
	e.h.reads[claudeAgent] = fmt.Sprintf(claudeCountdownWide, "0:13")
	e.h.mu.Unlock()
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied || !slices.Equal(e.keysSent(), want) {
		t.Fatalf("5 s after the deny, the countdown at 0:13 = %+v, keys %q; want the same prompt left to catch up", o, e.keysSent())
	}
	if n := len(e.promptEvents(EventPromptDenied)); n != 1 {
		t.Fatalf("denied events = %d, want 1", n)
	}
}

func TestObserveDenyCapPerRun(t *testing.T) {
	e := newEnv(t)
	e.started()
	run := e.blockedOn(RoleClaude, claudeRmPrompt)
	// The agent asks again at once, about another command each time.
	n := 0
	e.h.onKeys = func(f *fakeHerdr, target string, keys []string) {
		n++
		f.reads[target] = strings.Replace(claudeRmPrompt, `"$S/run"`, `"$S/run`+strings.Repeat("x", n)+`"`, 1)
	}
	for tick := 1; tick <= MaxPromptDenies; tick++ {
		if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied {
			t.Fatalf("tick %d = %+v, want prompt_denied", tick, o)
		}
	}
	sent := len(e.keysSent())
	for tick := 1; tick <= 2; tick++ {
		if o := e.observe()[RoleClaude]; o.Kind != ObsBlocked {
			t.Fatalf("past the cap, tick %d = %+v, want blocked", tick, o)
		}
	}
	if got := len(e.keysSent()); got != sent {
		t.Fatalf("keys sent past the cap: %q", e.keysSent()[sent:])
	}
	if got := len(e.promptEvents(EventPromptDenied)); got != MaxPromptDenies {
		t.Fatalf("denied events = %d, want %d", got, MaxPromptDenies)
	}
	limit := e.promptEvents(EventPromptDeniedLimit)
	if len(limit) != 1 || limit[0].Level != "warn" || !strings.Contains(string(limit[0].Data), run) {
		t.Fatalf("limit events = %+v", limit)
	}
	// The human answers; the budget is spent, so no continuation either.
	e.h.onKeys = nil
	e.idleAfterDeny(claudeRejected)
	if o := e.observe()[RoleClaude]; o.Kind != "" || len(e.continuations()) != 0 {
		t.Fatalf("past the cap = %+v, continuations %d", o, len(e.continuations()))
	}

	// A new run gets a new budget.
	e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
	e.observe()
	e.observe() // two idle ticks end the run
	e.blockedOn(RoleClaude, claudeRmPrompt)
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied {
		t.Fatalf("new run = %+v, want prompt_denied", o)
	}
}

// idleAfterDeny leaves claude-review idle on screen, as Claude Code is after
// a No ends its turn.
func (e *env) idleAfterDeny(screen string) {
	e.t.Helper()
	e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
	e.h.mu.Lock()
	e.h.reads[claudeAgent] = screen
	e.h.mu.Unlock()
}

// continuations are the after-deny messages sent so far.
func (e *env) continuations() []promptCall {
	e.t.Helper()
	e.h.mu.Lock()
	defer e.h.mu.Unlock()
	var out []promptCall
	for _, p := range e.h.prompts {
		if p.Text == config.DefaultAfterDenyPrompt {
			out = append(out, p)
		}
	}
	return out
}

// denyThenIdle denies the rm prompt on claude-review's run; the agent ends
// its turn (idle, Claude's rejected screen). It returns the run id.
func (e *env) denyThenIdle() string {
	e.t.Helper()
	run := e.blockedOn(RoleClaude, claudeRmPrompt)
	e.h.onKeys = func(f *fakeHerdr, target string, keys []string) {
		f.reads[target] = claudeRejected
		for i := range f.agents {
			if f.agents[i].Name == target {
				f.agents[i].AgentStatus = herdr.StatusIdle
			}
		}
	}
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied {
		e.t.Fatalf("deny tick = %+v", o)
	}
	e.h.onKeys = nil
	return run
}

func TestObserveContinuesOnceAfterDeny(t *testing.T) {
	e := newEnv(t)
	e.started()
	run := e.denyThenIdle()

	e.clock.Add(30 * time.Second)
	o := e.observe()[RoleClaude]
	if o.Kind != ObsDenyContinued || o.Run == nil || o.Run.ID != run || o.Session.IdleTicks != 0 || o.Session.LastPromptAt == nil {
		t.Fatalf("idle tick = %+v, want deny_continued", o)
	}
	c := e.continuations()
	if len(c) != 1 || c[0].Target != claudeAgent || c[0].Wait != nil {
		t.Fatalf("continuations = %+v", c)
	}
	if r := e.run1(run); r.State == store.RunEnded || r.EndedAt != nil {
		t.Fatalf("run = %+v, want still in flight", r)
	}
	evs := e.promptEvents(EventDenyContinued)
	if len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"count":2`) || !strings.Contains(string(evs[0].Data), run) {
		t.Fatalf("events = %+v, want one continuation counted after the deny", evs)
	}

	// The agent works on, then finishes: the run ends normally, no second message.
	e.clock.Add(30 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != "" || o.Status != herdr.StatusWorking {
		t.Fatalf("working tick = %+v", o)
	}
	e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
	e.observe()
	e.clock.Add(CompletionGap)
	if o := e.observe()[RoleClaude]; o.Kind != ObsCompleted {
		t.Fatalf("finish = %+v, want completed", o)
	}
	if n := len(e.continuations()); n != 1 {
		t.Fatalf("continuations = %d, want 1", n)
	}
	if pr := e.reloadPR(); pr.HumanActiveAt != nil {
		t.Fatalf("human_active_at = %v", pr.HumanActiveAt)
	}
}

func TestObserveNoContinuationAfterRunEnded(t *testing.T) {
	e := newEnv(t)
	e.started()
	run := e.denyThenIdle()
	if err := e.st.TransitionRun(e.ctx, run, []string{store.RunSubmitted, store.RunWorking}, store.RunEnded, func(u *store.RunUpdate) {
		u.Set("ended_at", e.clock.Now())
	}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if o := e.observe()[RoleClaude]; o.Kind != "" {
			t.Fatalf("observation = %+v, want nothing", o)
		}
	}
	if c := e.continuations(); len(c) != 0 {
		t.Fatalf("continuations = %+v, want none for an ended run", c)
	}
	if evs := e.promptEvents(EventDenyContinued); len(evs) != 0 {
		t.Fatalf("events = %+v", evs)
	}
}

// askYesNoDialog is a Yes/No question an agent asks its operator (Claude
// Code's AskUserQuestion) worded like a permission prompt: to
// detectPermissionPrompt it is one, whatever asked it.
const askYesNoDialog = ` Would you like to allow pushing PR-12345?
 ❯ 1. Yes
   2. No

 Esc to cancel
`

// setRolePermission sets the on_permission_prompt of the env's role r.
func (e *env) setRolePermission(r Role, policy string) {
	e.t.Helper()
	for i := range e.cfg.Roles {
		if e.cfg.Roles[i].Name == string(r) {
			e.cfg.Roles[i].OnPermissionPrompt = policy
			return
		}
	}
	e.t.Fatalf("no role %s", r)
}

// A role's own on_permission_prompt wins over its kind's, both ways: a role
// that waits never gets the automatic No for a question its agent asks you
// (the factory liaison's), a role that denies does where its kind waits, and
// a role that sets none answers as its kind does.
func TestARoleThatWaitsLeavesAPermissionShapedDialogToYou(t *testing.T) {
	cases := []struct {
		name   string
		role   string // the role's on_permission_prompt
		kind   string // the kind's, "" = the default (deny)
		denied bool
	}{
		{"the role waits", config.PermissionWait, "", false},
		{"the role says nothing and its kind denies", "", "", true},
		{"the role says nothing and its kind waits", "", config.PermissionWait, false},
		{"the role denies where its kind waits", config.PermissionDeny, config.PermissionWait, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.started()
			e.setRolePermission(RoleClaude, tc.role)
			if tc.kind != "" {
				e.setKind(KindClaude, func(k *config.Kind) { k.OnPermissionPrompt = tc.kind })
			}
			run := e.blockedOn(RoleClaude, askYesNoDialog)
			e.h.onKeys = resolveOn("2")

			o := e.observe()[RoleClaude]
			if !tc.denied {
				if o.Kind != ObsBlocked || o.Run == nil || o.Run.ID != run {
					t.Fatalf("observation = %+v, want blocked, the run still in flight", o)
				}
				if got := e.keysSent(); len(got) != 0 {
					t.Fatalf("keys = %q, want none", got)
				}
				if evs := e.promptEvents(EventPromptDenied); len(evs) != 0 {
					t.Fatalf("events = %+v, want none", evs)
				}
				return
			}
			if o.Kind != ObsPromptDenied {
				t.Fatalf("observation = %+v, want prompt_denied", o)
			}
			if got := e.keysSent(); !slices.Equal(got, []string{claudeAgent + ":2"}) {
				t.Fatalf("keys = %q, want the No key", got)
			}
		})
	}
}

// The continuation after a deny follows the policy that denied: a role that
// denies where its kind waits gets its after_deny_prompt too.
func TestARoleThatDeniesIsContinuedAfterItsDenyWhereItsKindWaits(t *testing.T) {
	e := newEnv(t)
	e.started()
	e.setRolePermission(RoleClaude, config.PermissionDeny)
	e.setKind(KindClaude, func(k *config.Kind) { k.OnPermissionPrompt = config.PermissionWait })
	e.denyThenIdle()

	e.clock.Add(30 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != ObsDenyContinued {
		t.Fatalf("idle tick = %+v, want deny_continued", o)
	}
	if c := e.continuations(); len(c) != 1 {
		t.Fatalf("continuations = %+v, want one", c)
	}
}

func TestObserveNoContinuationInWaitMode(t *testing.T) {
	e := newEnv(t)
	e.started()
	e.setKind(KindClaude, func(k *config.Kind) { k.OnPermissionPrompt = config.PermissionWait })
	e.blockedOn(RoleClaude, claudeRmPrompt)
	if o := e.observe()[RoleClaude]; o.Kind != ObsBlocked {
		t.Fatalf("blocked tick = %+v", o)
	}
	e.idleAfterDeny(claudeRejected) // the human answered No
	for range 2 {
		e.observe()
	}
	if c := e.continuations(); len(c) != 0 || len(e.keysSent()) != 0 {
		t.Fatalf("continuations = %+v, keys %q; want none in wait mode", c, e.keysSent())
	}
}

func TestObserveNoContinuationWhenNotNeeded(t *testing.T) {
	cases := []struct {
		name  string
		setup func(e *env)
	}{
		{"agent carried on by itself", func(e *env) {
			e.h.setAgentStatus(claudeAgent, herdr.StatusWorking)
			e.observe()
			e.h.setAgentStatus(claudeAgent, herdr.StatusIdle)
		}},
		{"text in the composer", func(e *env) { e.idleAfterDeny(strings.Replace(claudeRejected, "│ >    │", "│ > fix t│", 1)) }},
		{"after_deny_prompt off", func(e *env) { e.setKind(KindClaude, func(k *config.Kind) { k.AfterDenyPrompt = "" }) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.started()
			run := e.denyThenIdle()
			tc.setup(e)
			e.observe()
			e.clock.Add(denyContinueGap) // text in the composer leaves the deny awaiting its continuation
			if o := e.observe()[RoleClaude]; o.Kind != ObsCompleted || o.Run == nil || o.Run.ID != run {
				t.Fatalf("second idle tick = %+v, want the run completed", o)
			}
			if c := e.continuations(); len(c) != 0 {
				t.Fatalf("continuations = %+v, want none", c)
			}
		})
	}
}

func TestComposerEmpty(t *testing.T) {
	cases := map[string]bool{
		claudeRejected:   true,
		claudeIdleScreen: true,
		codexIdleScreen:  true,
		"──────\n❯ \n──────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n": true,
		"> Try \"refactor app/models/user.rb\"\n":                               true,
		"╭──────╮\n│ > fix the│\n╰──────╯\n":                                    false,
		"› run the migrations\n\n  100% context left\n":                         false,
		"──────\n❯\u00a0Send a message to try again\n──────\n":                  true,
		"──────\n❯ Send a message to try again, please\n──────\n":               false,
		"⏺ Done.\n":    false,
		claudeRmPrompt: false,
		"":             false,
	}
	for text, want := range cases {
		if got := composerEmpty(text); got != want {
			t.Errorf("composerEmpty(%q) = %v, want %v", text, got, want)
		}
	}
}

// rejected is what Claude Code writes when a tool use is denied: the error
// result, the interruption line and the end of the turn, all stamped at
// once.
func rejected(at time.Time, toolUseID string) []tline {
	r := toolResult(at, toolUseID, "The user doesn't want to proceed with this tool use. The tool use was rejected "+
		"(eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed.", nil, true)
	r["toolUseResult"], r["toolDenialKind"] = "User rejected tool use", "user-rejected"
	return []tline{r, interruption(at, "p1"), turnEnded(at)}
}

// forkedThenDenied starts the claude agent on a run whose turn forked
// /code-review into the background, then asks for an rm that magnum denies;
// herdr keeps showing the agent working (its fork runs). It returns the run
// id and when the deny was sent.
func (e *env) forkedThenDenied(tr *transcript) (run string, denied time.Time) {
	e.t.Helper()
	run = e.promptClaude()
	now := e.clock.Now()
	tr.add(humanPrompt(now, "/code-review https://github.com/talkable/talkable/pull/11920 high"))
	tr.addAll(skillForked(now.Add(5*time.Second), "toolu_skill1", "a2f00d"))
	tr.add(toolUse(now.Add(time.Minute), "toolu_rm", "Bash", map[string]any{"command": `rm -rf "$S/run"`}))
	e.clock.Add(time.Minute)
	e.h.setAgentStatus(claudeAgent, herdr.StatusBlocked)
	e.h.mu.Lock()
	e.h.reads[claudeAgent] = claudeRmPrompt
	e.h.keys = nil
	e.h.mu.Unlock()
	e.h.onKeys = resolveOn("2")
	if o := e.observe()[RoleClaude]; o.Kind != ObsPromptDenied {
		e.t.Fatalf("deny tick = %+v", o)
	}
	e.h.onKeys = nil
	return run, e.clock.Now()
}

// The live case (two rounds on 2026-10-08): the deny ends Claude
// Code's turn, but the /code-review fork it started keeps herdr showing the
// agent working, so the observer took the agent for one that carried on by
// itself and dropped the continuation; when the fork reported, the agent
// answered that it had stopped, and the run ended without a report. The
// transcript shows the turn cut by the rejection: the continuation is typed
// then, into the free composer, and the run goes on.
func TestObserveContinuesAfterADenyWhileTheAgentWaitsForItsBackgroundWork(t *testing.T) {
	e := newEnv(t)
	tr := e.claudeTranscript()
	run, denied := e.forkedThenDenied(tr)
	tr.addAll(rejected(denied, "toolu_rm"))

	e.clock.Add(30 * time.Second)
	o := e.observe()[RoleClaude]
	if o.Kind != ObsDenyContinued || o.Status != herdr.StatusWorking || o.Run == nil || o.Run.ID != run ||
		o.Session.IdleTicks != 0 || o.Session.LastPromptAt == nil {
		t.Fatalf("working tick after the deny = %+v, want deny_continued", o)
	}
	if c := e.continuations(); len(c) != 1 || c[0].Target != claudeAgent {
		t.Fatalf("continuations = %+v, want one to the agent", c)
	}
	if evs := e.promptEvents(EventDenyContinued); len(evs) != 1 || !strings.Contains(string(evs[0].Data), run) {
		t.Fatalf("events = %+v, want one continuation", evs)
	}
	if r := e.run1(run); r.State != store.RunWorking {
		t.Fatalf("run = %+v, want still working", r)
	}
	if pr := e.reloadPR(); pr.HumanActiveAt != nil {
		t.Fatalf("human_active_at = %v after a deny", pr.HumanActiveAt)
	}

	// The agent takes the message and works on; its fork reports; the run
	// ends as before, with no second message.
	tr.add(humanPrompt(e.clock.Now(), config.DefaultAfterDenyPrompt))
	e.clock.Add(30 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != "" || o.Status != herdr.StatusWorking {
		t.Fatalf("working tick = %+v", o)
	}
	done := e.clock.Now()
	tr.addAll(notification(done, "toolu_skill1", "a2f00d", "completed"))
	tr.add(assistantSays(done.Add(2*time.Second), "Report written."), turnEnded(done.Add(3*time.Second)))
	if o := e.idleTicks(2); o.Kind != ObsCompleted || o.Run == nil || o.Run.ID != run {
		t.Fatalf("finish = %+v, want completed", o)
	}
	if n := len(e.continuations()); n != 1 {
		t.Fatalf("continuations = %d, want 1", n)
	}
}

// A deny stays pending while a claude agent works after it: before its
// transcript shows the turn cut (the file lags the screen), while text sits
// in its composer, and while it answers its fork's notification. The
// continuation goes when the composer is free, here once the agent is idle.
func TestADenyStaysPendingWhileAClaudeAgentWorksAfterIt(t *testing.T) {
	e := newEnv(t)
	tr := e.claudeTranscript()
	run, denied := e.forkedThenDenied(tr)

	e.clock.Add(30 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != "" || o.Status != herdr.StatusWorking || len(e.continuations()) != 0 {
		t.Fatalf("working tick before the transcript caught up = %+v, continuations %d", o, len(e.continuations()))
	}

	tr.addAll(rejected(denied, "toolu_rm"))
	e.h.mu.Lock()
	e.h.reads[claudeAgent] = strings.Replace(claudeRejected, "│ >    │", "│ > finish the review without it │", 1)
	e.h.mu.Unlock()
	e.clock.Add(30 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != "" || len(e.continuations()) != 0 {
		t.Fatalf("working tick with text in the composer = %+v, continuations %d", o, len(e.continuations()))
	}

	done := e.clock.Now()
	tr.addAll(notification(done, "toolu_skill1", "a2f00d", "completed"))
	tr.add(assistantSays(done.Add(2*time.Second), "I stopped when you rejected the command, and I have run nothing since."), turnEnded(done.Add(3*time.Second)))
	e.clock.Add(30 * time.Second)
	if o := e.observe()[RoleClaude]; o.Kind != "" || len(e.continuations()) != 0 {
		t.Fatalf("working tick while the agent answers its notification = %+v, continuations %d", o, len(e.continuations()))
	}
	e.idleAfterDeny(claudeRejected)
	e.clock.Add(30 * time.Second)
	o := e.observe()[RoleClaude]
	if o.Kind != ObsDenyContinued || o.Run == nil || o.Run.ID != run || len(e.continuations()) != 1 {
		t.Fatalf("idle tick = %+v, continuations %d, want deny_continued", o, len(e.continuations()))
	}
	if r := e.run1(run); r.State == store.RunEnded || r.EndedAt != nil {
		t.Fatalf("run = %+v, want still in flight", r)
	}
}
