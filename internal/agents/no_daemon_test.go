package agents

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// codexHelp173 is the end of `codex --help` of codex-cli 0.173.0, the
// options around --no-daemon as it prints them.
const codexHelp173 = `Codex CLI

Usage: codex [OPTIONS] [PROMPT]
       codex [OPTIONS] <COMMAND> [ARGS]

Options:
  -c, --config <key=value>
          Override a configuration value that would otherwise be loaded from ` + "`~/.codex/config.toml`" + `.

      --search
          Enable live web search. When enabled, the native Responses ` + "`web_search`" + ` tool is available
          to the model (no per-call approval)

      --no-alt-screen
          Disable alternate screen mode

      --no-daemon
          Run without the shared background server, even if it is already running

  -h, --help
          Print help (see a summary with '-h')

  -V, --version
          Print version
`

// codexResumeHelp173 is the end of `codex resume --help` of the same
// version.
const codexResumeHelp173 = `Resume a previous interactive session (picker by default; use --last to continue the most recent)

Usage: codex resume [OPTIONS] [SESSION_ID] [PROMPT]

Options:
  -c, --config <key=value>
          Override a configuration value that would otherwise be loaded from ` + "`~/.codex/config.toml`" + `.

      --no-alt-screen
          Disable alternate screen mode

      --no-daemon
          Run without the shared background server, even if it is already running

  -h, --help
          Print help (see a summary with '-h')
`

// codexHelpOlder is the help of a Codex from before the flag (it came with
// openai/codex#46088, 2026-09-17): the same options without it.
var codexHelpOlder = strings.Replace(codexHelp173,
	"      --no-daemon\n          Run without the shared background server, even if it is already running\n\n", "", 1)

// codexResumeHelpOlder is `codex resume --help` of that Codex.
var codexResumeHelpOlder = strings.Replace(codexResumeHelp173,
	"      --no-daemon\n          Run without the shared background server, even if it is already running\n\n", "", 1)

// scriptCodexHelp makes the fake runner answer `codex --help` and `codex
// resume --help` with top and resume (an empty answer: the command fails).
func scriptCodexHelp(e *env, top, resume string) {
	rule := func(out string, prefix ...string) execx.Rule {
		if out == "" {
			return execx.Rule{Prefix: prefix, Err: errors.New("exec: \"codex\": executable file not found in $PATH")}
		}
		return execx.Rule{Prefix: prefix, Result: execx.Result{Stdout: []byte(out)}}
	}
	e.run.Rules = append([]execx.Rule{rule(top, "codex", "--help"), rule(resume, "codex", "resume", "--help")}, e.run.Rules...)
}

// daemonAttachable reports whether Codex 0.173.0 would attach an
// interactive launch with these args to its shared app-server daemon, or
// start one: none of the flags that exclude a launch (codex-rs
// tui/src/daemon_startup.rs, exclusion, at rust-v0.173.0) and no -c
// override other than features.<name>=<bool>, tui.fullscreen_transcript and
// suppress_unstable_features_warning.
func daemonAttachable(args []string) bool {
	for i, a := range args {
		switch a {
		case "--no-daemon", "--oss", "--profile", "-p", "--strict-config", "--dangerously-bypass-hook-trust",
			"--enable", "--disable", "--search":
			return false
		case "-c", "--config":
			if i+1 >= len(args) {
				continue
			}
			key, value, _ := strings.Cut(args[i+1], "=")
			features := strings.HasPrefix(key, "features.") && (value == "true" || value == "false")
			if !features && key != "tui.fullscreen_transcript" && key != "suppress_unstable_features_warning" {
				return false
			}
		}
	}
	return true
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

// The help is read once per kind and kept; a probe that could not run is
// tried again after noDaemonRetry, and a start that failed after passing
// the flag forgets the answer, so a Codex replaced by an older one under a
// running daemon costs one start, not every start until a restart.
func TestTheNoDaemonProbeIsKeptAndReadAgainAfterAFailedStart(t *testing.T) {
	probes := func(e *env) int { return len(e.run.CallsWithPrefix("codex", "--help")) }

	e := newEnv(t)
	e.setKind(KindCodex, func(k *config.Kind) { k.Wrapper = config.WrapperFalse })
	scriptCodexHelp(e, codexHelp173, codexResumeHelp173)
	for range 3 {
		if ok, _ := e.m.NoDaemon(e.ctx, KindCodex); !ok {
			t.Fatal("NoDaemon = false, want true")
		}
	}
	if n := probes(e); n != 1 {
		t.Fatalf("codex --help ran %d times, want once", n)
	}
	e.h.errs["AgentStart"] = &herdr.Error{Method: "agent.start", Code: "agent_start_failed", Message: "the agent exited"}
	ws := e.workspace()
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], ""); err == nil {
		t.Fatal("StartAgent: want the herdr error")
	}
	// Codex was replaced by one from before the flag.
	e.run.Rules = slices.DeleteFunc(e.run.Rules, func(r execx.Rule) bool { return r.Prefix[0] == "codex" })
	scriptCodexHelp(e, codexHelpOlder, codexResumeHelpOlder)
	delete(e.h.errs, "AgentStart")
	if err := e.m.StartAgent(e.ctx, e.pr, e.spec(RoleJudge), ws.Panes[RoleJudge], ""); err != nil {
		t.Fatal(err)
	}
	if n := probes(e); n != 2 {
		t.Fatalf("codex --help ran %d times, want 2 (read again after the failed start)", n)
	}
	if args := e.h.starts[len(e.h.starts)-1].Args; slices.Contains(args, "--no-daemon") {
		t.Fatalf("launch args %q after the older Codex's help, want no --no-daemon", args)
	}

	// A probe that cannot run is not kept for good.
	e2 := newEnv(t)
	scriptCodexHelp(e2, "", "")
	for range 2 {
		if ok, _ := e2.m.NoDaemon(e2.ctx, KindCodex); ok {
			t.Fatal("NoDaemon = true without a help")
		}
	}
	if n := probes(e2); n != 1 {
		t.Fatalf("codex --help ran %d times within the retry wait, want once", n)
	}
	e2.clock.Add(noDaemonRetry)
	e2.run.Rules = slices.DeleteFunc(e2.run.Rules, func(r execx.Rule) bool { return r.Prefix[0] == "codex" })
	scriptCodexHelp(e2, codexHelp173, codexResumeHelp173)
	if ok, _ := e2.m.NoDaemon(e2.ctx, KindCodex); !ok || probes(e2) != 2 {
		t.Fatalf("NoDaemon = %v after %d probes, want true after 2", ok, probes(e2))
	}
	if !slices.ContainsFunc(e2.logs.all(), func(l string) bool { return strings.Contains(l, "--no-daemon") }) {
		t.Fatalf("logs = %q, want the answer said", e2.logs.all())
	}
}

// The flag counts when the help lists it as an option, in clap's forms and
// a short flag's, never when a description names it or a longer flag
// begins with it.
func TestHelpListsAnOptionNotAMention(t *testing.T) {
	for help, want := range map[string]bool{
		"      --no-daemon\n          Run without the shared background server\n": true,
		"  -n, --no-daemon\n":                                   true,
		"  -n,--no-daemon\n":                                    true,
		"      --no-daemon <WHEN>\n":                            true,
		"      --no-daemon=<WHEN>\n":                            true,
		"Options:\n      --no-daemon":                           true,
		"      --remote <ADDR>\n          Unlike --no-daemon\n": false,
		"      --no-daemons\n":                                  false,
		"      --no-daemon-check\n":                             false,
		"  -n, --no-daemonize\n":                                false,
		"":                                                      false,
	} {
		if got := helpLists(help, "--no-daemon"); got != want {
			t.Errorf("helpLists(%q) = %v, want %v", help, got, want)
		}
	}
}

// herdr may take a launch whose CLI then dies at once: the prompt after it
// finds the agent gone, and the pane shows the CLI's error. One that names
// the flag (a Codex older than it) makes the next launch read the help
// again; another error keeps the answer.
func TestALaunchThatDiedOnTheFlagReadsTheHelpAgain(t *testing.T) {
	cases := map[string]struct {
		pane   string
		probes int
	}{
		"the flag": {"$ codex --no-daemon\nerror: unexpected argument '--no-daemon' found\n\nUsage: codex [OPTIONS] [PROMPT]\n$ ", 2},
		"another":  {"$ codex --search\nerror: the argument '--search' cannot be used multiple times\n$ ", 1},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			scriptCodexHelp(e, codexHelp173, codexResumeHelp173)
			ws := e.started()
			pane := ws.Panes[RoleJudge]
			e.h.errs["AgentPrompt"] = &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotFound, Message: "agent target mg-11920-codex-judge-5d01cf not found"}
			e.h.reads[pane] = tc.pane
			if _, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunInitial, "go"); err == nil {
				t.Fatal("Prompt: want agent_not_found")
			}
			if ok, _ := e.m.NoDaemon(e.ctx, KindCodex); !ok {
				t.Fatal("NoDaemon = false, want true (the help still lists it)")
			}
			if n := len(e.run.CallsWithPrefix("codex", "--help")); n != tc.probes {
				t.Fatalf("codex --help ran %d times, want %d", n, tc.probes)
			}
		})
	}
}
