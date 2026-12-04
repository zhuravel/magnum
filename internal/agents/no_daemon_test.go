package agents

import (
	"context"
	_ "embed"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// codexHelp173 and codexResumeHelp173 are `codex --help` and `codex resume
// --help` of codex-cli 0.173.0 as it prints them (not a terminal: no
// colours).
var (
	//go:embed testdata/codex_help_0.173.0.txt
	codexHelp173 string
	//go:embed testdata/codex_resume_help_0.173.0.txt
	codexResumeHelp173 string
)

// noDaemonOption is the flag's entry in both helps.
const noDaemonOption = "      --no-daemon\n          Run without the shared background server, even if it is already running\n\n"

// codexHelpOlder and codexResumeHelpOlder are the helps of a Codex from
// before the flag (it came with openai/codex#46088, merged 2026-09-17):
// 0.173.0's without it.
var (
	codexHelpOlder       = strings.Replace(codexHelp173, noDaemonOption, "", 1)
	codexResumeHelpOlder = strings.Replace(codexResumeHelp173, noDaemonOption, "", 1)
)

// scriptCodexHelp makes the fake runner answer `codex --help` and `codex
// resume --help` with top and resume (an empty answer: the command fails),
// in place of any answer scripted before.
func scriptCodexHelp(e *env, top, resume string) {
	rule := func(out string, prefix ...string) execx.Rule {
		if out == "" {
			return execx.Rule{Prefix: prefix, Err: errors.New("exec: \"codex\": executable file not found in $PATH")}
		}
		return execx.Rule{Prefix: prefix, Result: execx.Result{Stdout: []byte(out)}}
	}
	e.run.Rules = slices.DeleteFunc(e.run.Rules, func(r execx.Rule) bool { return r.Prefix[0] == "codex" })
	e.run.Rules = append([]execx.Rule{rule(top, "codex", "--help"), rule(resume, "codex", "resume", "--help")}, e.run.Rules...)
}

// helpReads counts the probes of `codex --help`.
func helpReads(e *env) int { return len(e.run.CallsWithPrefix("codex", "--help")) }

// daemonAttachable reports whether Codex 0.173.0 would attach an
// interactive launch with these args to its shared app-server daemon, or
// start one (codex-rs tui/src/daemon_startup.rs, exclusion and
// config_exclusion, at rust-v0.173.0): none of --no-daemon, --oss,
// --profile, --strict-config and --dangerously-bypass-hook-trust, and every
// command-line override one of features.<name>=<bool> (no dot in the name;
// --enable <name> and --disable <name> are such overrides), a features
// table of bools, tui.fullscreen_transcript=<bool> and
// suppress_unstable_features_warning=<bool>; --search is web_search="live",
// an override Codex does not allow.
func daemonAttachable(args []string) bool {
	isBool := func(v string) bool { return v == "true" || v == "false" }
	feature := func(name string) bool { return name != "" && !strings.Contains(name, ".") }
	allowed := func(kv string) bool {
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			return false
		}
		switch key {
		case "suppress_unstable_features_warning", "tui.fullscreen_transcript":
			return isBool(value)
		case "features":
			if !strings.HasPrefix(value, "{") || !strings.HasSuffix(value, "}") || strings.TrimSpace(value[1:len(value)-1]) == "" {
				return false
			}
			for entry := range strings.SplitSeq(value[1:len(value)-1], ",") {
				name, v, _ := strings.Cut(entry, "=")
				if !feature(strings.TrimSpace(name)) || !isBool(strings.TrimSpace(v)) {
					return false
				}
			}
			return true
		case "tui":
			return strings.ReplaceAll(value, " ", "") == "{fullscreen_transcript=true}" ||
				strings.ReplaceAll(value, " ", "") == "{fullscreen_transcript=false}"
		}
		name, ok := strings.CutPrefix(key, "features.")
		return ok && feature(name) && isBool(value)
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		switch {
		case a == "--no-daemon", a == "--oss", a == "--profile", a == "-p", strings.HasPrefix(a, "--profile="),
			a == "--strict-config", a == "--dangerously-bypass-hook-trust", a == "--search":
			return false
		case a == "--enable", a == "--disable":
			if !feature(next) {
				return false
			}
			i++
		case a == "-c", a == "--config":
			if !allowed(next) {
				return false
			}
			i++
		case strings.HasPrefix(a, "--config="):
			if !allowed(strings.TrimPrefix(a, "--config=")) {
				return false
			}
		}
	}
	return true
}

// The test's rule is Codex 0.173.0's, in its details: --enable and --disable
// are features overrides, which Codex allows; a feature name with a dot, or
// a value that is no bool, keeps a launch off.
func TestDaemonAttachableFollowsCodexsRule(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{nil, true},
		{[]string{"--dangerously-bypass-approvals-and-sandbox", "--model", "gpt-6.1-sol"}, true},
		{[]string{"-c", "features.apps=false", "--enable", "apps", "--disable", "web_search"}, true},
		{[]string{"-c", "features={apps=false, hooks=true}"}, true},
		{[]string{"-c", "tui.fullscreen_transcript=true", "-c", "suppress_unstable_features_warning=false"}, true},
		{[]string{"-c", "tui={fullscreen_transcript=true}"}, true},
		{[]string{"-c", "features={}"}, false},
		{[]string{"-c", "features=apps=false}"}, false},
		{[]string{"-c", "features.apps.x=false"}, false},
		{[]string{"--enable", "apps.x"}, false},
		{[]string{"-c", "features.apps=\"false\""}, false},
		{[]string{"-c", "tui.fullscreen_transcript=1"}, false},
		{[]string{"-c", "tool_output_token_limit=65536"}, false},
		{[]string{"--search"}, false},
		{[]string{"--no-daemon"}, false},
		{[]string{"-p", "work"}, false},
		{[]string{"--strict-config"}, false},
		{[]string{"--dangerously-bypass-hook-trust"}, false},
		{[]string{"--oss"}, false},
	} {
		if got := daemonAttachable(tc.args); got != tc.want {
			t.Errorf("daemonAttachable(%q) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

// Codex 0.173 attaches an interactive launch to one shared background
// server per CODEX_HOME, whose commands run with the environment the
// server started with: a pane's identity, TMPDIR and hook socket would be
// another terminal's. Every launch and resume line magnum builds, with a
// wrapper or without, carries --no-daemon once when the installed Codex
// lists it; before, only the -c overrides of the default config kept the
// lines off the server, and a config without them (mcp_off false, no
// tool output limit, no effort) left a fresh launch attachable.
func TestNoCodexLaunchOrResumeCanAttachToASharedDaemon(t *testing.T) {
	bare := func(k *config.Kind) { k.Wrapper, k.MCPOff, k.ToolOutputLimit = config.WrapperFalse, false, 0 }
	cases := []struct {
		name   string
		kind   func(k *config.Kind)
		bare   bool // the judge without effort and subagents
		resume string
		whence string // the wrapper probe's answer (auto)
	}{
		{name: "plain", kind: func(k *config.Kind) { k.Wrapper = config.WrapperFalse }},
		{name: "wrapper", kind: func(*config.Kind) {}, whence: "codex: function"},
		{name: "bypass", kind: func(k *config.Kind) { k.Wrapper = config.WrapperBypass }},
		{name: "plain resume", kind: func(k *config.Kind) { k.Wrapper = config.WrapperFalse }, resume: "01a0-uuid"},
		{name: "wrapper resume", kind: func(*config.Kind) {}, resume: "01a0-uuid", whence: "codex: function"},
		{name: "bare config", kind: bare, bare: true},
		{name: "bare config resume", kind: bare, bare: true, resume: "01a0-uuid"},
		{name: "bare config with search", kind: func(k *config.Kind) { bare(k); k.Start = []string{"--search"} }, bare: true},
		{name: "bare config with features only", kind: func(k *config.Kind) {
			bare(k)
			k.Start = []string{"--enable", "apps", "-c", "features.hooks=true"}
		}, bare: true},
		{name: "start carries the flag", kind: func(k *config.Kind) { bare(k); k.Start = []string{"--no-daemon"} }, bare: true},
		{name: "args carry the flag", kind: func(k *config.Kind) {
			bare(k)
			k.Args = []string{"--dangerously-bypass-approvals-and-sandbox", "--no-daemon"}
		}, bare: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			scriptCodexHelp(e, codexHelp173, codexResumeHelp173)
			if tc.whence != "" {
				e.run.Rules = append([]execx.Rule{{Prefix: []string{"zsh", "-ic", "whence -w codex"},
					Result: execx.Result{Stdout: []byte(tc.whence + "\n")}}}, e.run.Rules...)
			}
			e.setKind(KindCodex, tc.kind)
			judge := e.spec(RoleJudge)
			if tc.bare {
				judge.Effort, judge.MaxSubagents = "", nil
			}
			ws := e.workspace()
			if err := e.m.StartAgent(e.ctx, e.pr, judge, ws.Panes[RoleJudge], tc.resume); err != nil {
				t.Fatal(err)
			}
			args := e.h.starts[0].Args
			if daemonAttachable(args) {
				t.Errorf("codex %s could attach to a shared daemon: no --no-daemon and no -c that keeps it off", strings.Join(args, " "))
			}
			if n := len(slices.DeleteFunc(slices.Clone(args), func(a string) bool { return a != "--no-daemon" })); n != 1 {
				t.Errorf("codex %s passes --no-daemon %d times, want once", strings.Join(args, " "), n)
			}
			if tc.resume != "" && (len(args) < 2 || args[0] != "resume" || slices.Index(args, "--no-daemon") < 2) {
				t.Errorf("codex %s: the flag must follow `resume <id>`, where `codex resume --help` lists it", strings.Join(args, " "))
			}
		})
	}
}

// The flag goes only to a Codex whose help lists it: an older Codex refuses
// an unknown flag and starts no session (an unknown flag stopped every Codex
// launch for a day on 2026-10-12), so a help without it, or a probe that
// cannot run, leaves the lines as they were.
func TestTheNoDaemonFlagFollowsTheInstalledCodex(t *testing.T) {
	cases := []struct {
		name, top, resume string
		want              bool
		why               string
	}{
		{"0.173.0", codexHelp173, codexResumeHelp173, true, "`codex --help` and `codex resume --help` list --no-daemon"},
		{"older", codexHelpOlder, codexResumeHelpOlder, false, "`codex --help` does not list --no-daemon"},
		{"resume without it", codexHelp173, codexResumeHelpOlder, false, "`codex resume --help` does not list --no-daemon"},
		{"unknown", "", "", false, "`codex --help` failed: exec: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperFalse })
			scriptCodexHelp(e, tc.top, tc.resume)
			ok, why := e.m.NoDaemon(e.ctx, KindCodex)
			if ok != tc.want || !strings.HasPrefix(why, tc.why) {
				t.Fatalf("NoDaemon = %v, %q; want %v, %q", ok, why, tc.want, tc.why)
			}
			ws := e.workspace()
			if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], ""); err != nil {
				t.Fatal(err)
			}
			if got := slices.Contains(e.h.starts[0].Args, "--no-daemon"); got != tc.want {
				t.Fatalf("launch args %q carry --no-daemon: %v, want %v", e.h.starts[0].Args, got, tc.want)
			}
			for _, c := range e.run.CallsWithPrefix("codex") {
				if c.Mutates || !c.NoTTY || c.Timeout <= 0 || c.Timeout > WrapperProbeTimeout {
					t.Fatalf("probe %s: mutates %v, no tty %v, timeout %s", c.String(), c.Mutates, c.NoTTY, c.Timeout)
				}
			}
			// The claude kind has no no_daemon args: nothing to probe, nothing passed.
			if ok, _ := e.m.NoDaemon(e.ctx, KindClaude); ok || len(e.run.CallsWithPrefix("claude")) != 0 {
				t.Fatalf("claude: NoDaemon = %v, probes %v", ok, e.run.CallsWithPrefix("claude"))
			}
		})
	}
}

// The help is read once per kind and kept: a start herdr refuses for a
// cause the pane does not tie to the flag (a trust dialog, a timeout)
// keeps the answer, with no read and no log line again; a probe that could
// not run is tried again after noDaemonRetry; a read whose context ended is
// not kept.
func TestTheNoDaemonAnswerIsKept(t *testing.T) {
	e := newEnv(t)
	e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperFalse })
	scriptCodexHelp(e, codexHelp173, codexResumeHelp173)
	for range 3 {
		if ok, _ := e.m.NoDaemon(e.ctx, KindCodex); !ok {
			t.Fatal("NoDaemon = false, want true")
		}
	}
	if n := helpReads(e); n != 1 {
		t.Fatalf("codex --help ran %d times, want once", n)
	}
	e.h.errs["AgentStart"] = &herdr.Error{Method: "agent.start", Code: "agent_start_failed", Message: "timed out waiting for the agent"}
	ws := e.workspace()
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], ""); err == nil {
		t.Fatal("StartAgent: want the herdr error")
	}
	delete(e.h.errs, "AgentStart")
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], ""); err != nil {
		t.Fatal(err)
	}
	if n := helpReads(e); n != 1 {
		t.Fatalf("codex --help ran %d times after a refused start the pane does not tie to the flag, want once", n)
	}
	if args := e.h.starts[len(e.h.starts)-1].Args; !slices.Contains(args, "--no-daemon") {
		t.Fatalf("launch args %q, want --no-daemon kept", args)
	}
	said := slices.DeleteFunc(e.logs.all(), func(l string) bool { return !strings.Contains(l, "list --no-daemon") })
	if len(said) != 1 {
		t.Fatalf("the answer was logged %d times, want once: %q", len(said), said)
	}

	// A probe that cannot run is not kept for good.
	e2 := newEnv(t)
	scriptCodexHelp(e2, "", "")
	for range 2 {
		if ok, _ := e2.m.NoDaemon(e2.ctx, KindCodex); ok {
			t.Fatal("NoDaemon = true without a help")
		}
	}
	if n := helpReads(e2); n != 1 {
		t.Fatalf("codex --help ran %d times within the retry wait, want once", n)
	}
	e2.clock.Add(noDaemonRetry)
	scriptCodexHelp(e2, codexHelp173, codexResumeHelp173)
	if ok, _ := e2.m.NoDaemon(e2.ctx, KindCodex); !ok || helpReads(e2) != 2 {
		t.Fatalf("NoDaemon = %v after %d probes, want true after 2", ok, helpReads(e2))
	}

	// A read whose context ended is not kept: the next launch reads again.
	e3 := newEnv(t)
	scriptCodexHelp(e3, codexHelp173, codexResumeHelp173)
	ctx, cancel := context.WithCancel(e3.ctx)
	cancel()
	e3.m.NoDaemon(ctx, KindCodex)
	if ok, _ := e3.m.NoDaemon(e3.ctx, KindCodex); !ok || helpReads(e3) != 2 {
		t.Fatalf("NoDaemon = %v after %d probes, want true after 2 (the cancelled read not kept)", ok, helpReads(e3))
	}
}

// A launch that dies on the flag while the help still lists it (a zsh
// codex function that passes --no-daemon itself, as herdr-core's manual
// asks: Codex stops with "cannot be used multiple times"; a --remote the
// line carries; a pane whose shell finds another Codex) costs one launch:
// the flag stays off while the help reads the same, read again every
// noDaemonRetry, with one warning that says how to clear it, and comes back
// when the help reads differently. The death shows in the pane after herdr
// took the launch (the prompt finds the agent gone) or when herdr refuses
// the start; an error that does not name the flag changes nothing.
func TestALaunchThatDiesOnTheFlagLeavesItOffWhileTheHelpReadsTheSame(t *testing.T) {
	gone := &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotFound, Message: "agent target mg-11920-codex-judge-5d01cf not found"}
	cases := map[string]struct {
		pane     string
		viaStart bool // herdr refuses the start, else the prompt finds the agent gone
		off      bool
	}{
		"a wrapper that passes the flag": {pane: "$ codex -c x=1 --no-daemon\n" +
			"error: the argument '--no-daemon' cannot be used multiple times\n\nUsage: codex [OPTIONS] [PROMPT]\n$ ", off: true},
		"a --remote on the line": {pane: "$ codex --remote ws://h:1 --no-daemon\nERROR: --no-daemon cannot be used with --remote.\n$ ", off: true},
		"an older Codex in the pane, at the start": {pane: "$ codex --no-daemon\nerror: unexpected argument '--no-daemon' found\n$ ",
			viaStart: true, off: true},
		"another error": {pane: "$ codex --search\nerror: the argument '--search' cannot be used multiple times\n$ "},
		"a longer flag": {pane: "$ codex\nerror: unexpected argument '--no-daemonize' found\n$ "},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			scriptCodexHelp(e, codexHelp173, codexResumeHelp173)
			e.run.Rules = append([]execx.Rule{{Prefix: []string{"zsh", "-ic", "whence -w codex"},
				Result: execx.Result{Stdout: []byte("codex: function\n")}}}, e.run.Rules...)
			ws := e.workspace()
			pane := ws.Panes[RoleJudge]
			e.h.reads[pane] = tc.pane
			if tc.viaStart {
				e.h.errs["AgentStart"] = &herdr.Error{Method: "agent.start", Code: "agent_start_failed", Message: "the agent did not start"}
				if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""); err == nil {
					t.Fatal("StartAgent: want the herdr error")
				}
				delete(e.h.errs, "AgentStart")
			} else {
				if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""); err != nil {
					t.Fatal(err)
				}
				e.h.errs["AgentPrompt"] = gone
				if _, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunInitial, "go"); err == nil {
					t.Fatal("Prompt: want agent_not_found")
				}
				delete(e.h.errs, "AgentPrompt")
				e.h.removeAgent(e.h.starts[0].Name) // Codex exited: herdr lists no agent there
			}
			if first := e.h.starts[0].Args; !slices.Contains(first, "--no-daemon") {
				t.Fatalf("first launch args %q, want --no-daemon", first)
			}
			ok, why := e.m.NoDaemon(e.ctx, KindCodex)
			if ok == tc.off {
				t.Fatalf("NoDaemon = %v (%s) after the death, want %v", ok, why, !tc.off)
			}
			if n := helpReads(e); n != 1 {
				t.Fatalf("codex --help ran %d times, want once", n)
			}
			warned := slices.ContainsFunc(e.logs.records("no_daemon = []"), func(r logRec) bool { return r.level.String() == "WARN" })
			if warned != tc.off {
				t.Fatalf("warning = %v, want %v: %q", warned, tc.off, e.logs.all())
			}
			if !tc.off {
				return
			}
			if !strings.Contains(why, "--no-daemon") || !strings.Contains(why, "died") {
				t.Fatalf("why = %q, want the death named", why)
			}
			// The next launch goes without the flag; the help is not read again yet.
			second := func() []string {
				t.Helper()
				if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""); err != nil {
					t.Fatal(err)
				}
				return e.h.starts[len(e.h.starts)-1].Args
			}
			if args := second(); slices.Contains(args, "--no-daemon") {
				t.Fatalf("the launch after the death passes %q, want no --no-daemon", args)
			}
			// noDaemonRetry later the same help keeps it off, with no second warning.
			e.clock.Add(noDaemonRetry)
			if ok, _ := e.m.NoDaemon(e.ctx, KindCodex); ok || helpReads(e) != 2 {
				t.Fatalf("NoDaemon = %v after %d reads of the same help, want false after 2", ok, helpReads(e))
			}
			if n := len(e.logs.records("no_daemon = []")); n != 1 {
				t.Fatalf("warnings = %d, want one: %q", n, e.logs.all())
			}
			// A help that reads differently (another Codex) is a new answer.
			scriptCodexHelp(e, codexHelp173+"\n", codexResumeHelp173)
			e.clock.Add(noDaemonRetry)
			if ok, _ := e.m.NoDaemon(e.ctx, KindCodex); !ok {
				t.Fatal("NoDaemon = false after the help changed, want true")
			}
		})
	}
}

// herdr may keep a launch that died on the flag listed as one that never
// came up: the next start, which clears it (clearDeadLaunch), reads the
// CLI's error line there and goes without the flag itself.
func TestAStartThatClearsALaunchDeadOnTheFlagGoesWithoutIt(t *testing.T) {
	e := newEnv(t)
	scriptCodexHelp(e, codexHelp173, codexResumeHelp173)
	ws := e.workspace()
	pane := ws.Panes[RoleJudge]
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""); err != nil {
		t.Fatal(err)
	}
	name := e.h.starts[0].Name
	if !slices.Contains(e.h.starts[0].Args, "--no-daemon") {
		t.Fatalf("first launch args %q, want --no-daemon", e.h.starts[0].Args)
	}
	e.h.removeAgent(name)
	e.h.addAgent(herdr.AgentInfo{Name: name, PaneID: pane, WorkspaceID: ws.WorkspaceID, Agent: KindCodex,
		AgentStatus: herdr.StatusUnknown, LaunchPending: true})
	e.h.reads[pane] = "$ codex --no-daemon\nerror: the argument '--no-daemon' cannot be used multiple times\n$ "
	if err := e.m.markLost(e.ctx, e.session(RoleJudge)); err != nil {
		t.Fatal(err)
	}
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), pane, ""); err != nil {
		t.Fatal(err)
	}
	if args := e.h.starts[len(e.h.starts)-1].Args; len(e.h.starts) != 2 || slices.Contains(args, "--no-daemon") {
		t.Fatalf("starts %d, the second with %q: want two, the second without --no-daemon", len(e.h.starts), args)
	}
}

// The flag counts when the help lists it as an option, at clap's option
// columns, never when a description names it, wraps onto a line that
// begins with it, or a longer flag begins with it.
func TestHelpListsAnOptionNotAMention(t *testing.T) {
	for help, want := range map[string]bool{
		"      --no-daemon\n          Run without the shared background server\n": true,
		"  -n, --no-daemon\n":                                   true,
		"  -n,--no-daemon\n":                                    true,
		"      --no-daemon <WHEN>\n":                            true,
		"      --no-daemon=<WHEN>\n":                            true,
		"Options:\n      --no-daemon":                           true,
		"      --remote <ADDR>\n          Unlike --no-daemon\n": false,
		"      --remote <ADDR>\n          --no-daemon is deprecated, see --remote\n": false,
		"      --no-daemons\n":      false,
		"      --no-daemon-check\n": false,
		"  -n, --no-daemonize\n":    false,
		"":                          false,
	} {
		if got := helpLists(help, "--no-daemon"); got != want {
			t.Errorf("helpLists(%q) = %v, want %v", help, got, want)
		}
	}
	// codex resume --help of 0.173.0 wraps "--last to pick the most recent
	// recorded session" onto a description line: without its own --last
	// option the help lists no --last.
	if !helpLists(codexResumeHelp173, "--no-daemon") || !helpLists(codexResumeHelp173, "--last") {
		t.Fatal("the real resume help lists --no-daemon and --last")
	}
	noLast := strings.Replace(codexResumeHelp173, "      --last\n", "", 1)
	if noLast == codexResumeHelp173 || helpLists(noLast, "--last") {
		t.Fatalf("a help whose only --last starts a wrapped description line lists it")
	}
	if helpLists(codexHelp173, "--no-daemonize") || helpLists(codexHelpOlder, "--no-daemon") || helpLists(codexResumeHelpOlder, "--no-daemon") {
		t.Fatal("an older help lists the flag")
	}
}
