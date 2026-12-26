package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The operator agent is off by default, in the built-in values and the
// distributed file alike, and its role holds no tool that writes and no
// shell: exactly these args, whatever the config says.
func TestTheOperatorAgentIsOffAndHoldsOnlyReadTools(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig)
	if err != nil {
		t.Fatal(err)
	}
	if d := Defaults().Operator; d.Enabled || cfg.Operator.Enabled {
		t.Fatalf("enabled by default: built in %v, file %v", d.Enabled, cfg.Operator.Enabled)
	}
	if a, b := Defaults().OperatorRole(), cfg.OperatorRole(); a.Kind != b.Kind || a.Model != b.Model || a.Effort != b.Effort || a.Prompt != b.Prompt || a.Timeout != b.Timeout || !slices.Equal(a.FallbackModels, b.FallbackModels) {
		t.Fatalf("the built-in role %+v differs from the file's %+v", a, b)
	}
	r := cfg.OperatorRole()
	want := []string{"--tools", "Read,Glob,Grep", "--disallowedTools", "mcp__*", "--setting-sources=", "--strict-mcp-config",
		"--disable-slash-commands", "--no-chrome"}
	if r.AgentKind() != KindClaude || !slices.Equal(r.Args, want) {
		t.Fatalf("kind %s, args %q; want claude with %q", r.AgentKind(), r.Args, want)
	}
	k, _ := cfg.KindSpec(KindClaude)
	line := strings.Join(k.Argv(LaunchArgs{Extra: r.Args}), " ")
	for _, bad := range []string{"Bash", "Edit", "Write", "NotebookEdit", "WebFetch"} {
		if strings.Contains(line, bad) {
			t.Errorf("the launch %q names %s", line, bad)
		}
	}
	if cfg.Operator.PerDay != 4 || cfg.Operator.Timeout.Duration != 45*time.Minute {
		t.Fatalf("per_day %d, timeout %s; want 4 and 45m", cfg.Operator.PerDay, cfg.Operator.Timeout.Duration)
	}
}

// A kind that cannot be held to read tools, args that would widen the
// agent's, and limits past the operator's are refused.
func TestAnOperatorAgentThatCouldDoMoreIsRefused(t *testing.T) {
	on := "[operator]\nenabled = true\n"
	for name, tc := range map[string]struct{ local, want string }{
		"another kind":         {on + "kind = \"codex\"\n", `operator.kind "codex"`},
		"no such kind":         {on + "kind = \"nobody\"\n", `operator.kind "nobody"`},
		"more tools":           {on + "[kinds.claude]\nstart = [\"--tools\", \"Bash\"]\n", "[kinds.claude] start"},
		"allowed tools":        {on + "[kinds.claude]\nargs = [\"--allowedTools=Bash\"]\n", "[kinds.claude] args"},
		"settings":             {on + "[kinds.claude]\nstart = [\"--settings\", \"x.json\"]\n", "[kinds.claude] start"},
		"setting sources":      {on + "[kinds.claude]\nstart = [\"--setting-sources=user\"]\n", "[kinds.claude] start"},
		"an MCP server":        {on + "[kinds.claude]\nmcp_strict = [\"--mcp-config\", \"x.json\"]\n", "[kinds.claude] mcp_strict"},
		"no hooks":             {on + "[kinds.claude]\nstart = [\"--bare\"]\n", "[kinds.claude] start"},
		"plugins":              {on + "[kinds.claude]\nargs = [\"--plugin-dir\", \"x\"]\n", "[kinds.claude] args"},
		"a flag nobody knew":   {on + "[kinds.claude]\nstart = [\"--next-years-flag\"]\n", "[kinds.claude] start"},
		"the default and more": {on + "[kinds.claude]\nargs = [\"--dangerously-skip-permissions\", \"--verbose\"]\n", "[kinds.claude] args"},
		"a resume of its own":  {on + "[kinds.claude]\nresume = [\"--resume\", \"{session}\", \"--fork-session\"]\n", "[kinds.claude] resume"},
		"a model of its own":   {on + "[kinds.claude]\nmodel = [\"--model\", \"{model}\", \"--x\"]\n", "[kinds.claude] model"},
		"five a day":           {on + "per_day = 5\n", "operator.per_day must be 1 to 4"},
		"none a day":           {on + "per_day = 0\n", "operator.per_day must be 1 to 4"},
		"an hour":              {on + "timeout = \"60m\"\n", "operator.timeout must be more than 0 and at most 45m"},
		"no time":              {on + "timeout = \"0s\"\n", "operator.timeout must be more than 0 and at most 45m"},
		"no prompt":            {on + "prompt = \"\"\n", "operator.prompt"},
		"a two-word model":     {on + "fallback_models = [\"opus 4\"]\n", "operator.fallback_models"},
		"args of its own":      {"[operator]\nargs = [\"--tools\", \"Bash\"]\n", "unknown keys"},
	} {
		if _, err := loadCommittedWithLocal(t, testLocalConfig+tc.local); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: load = %v, want an error with %q", name, err, tc.want)
		}
	}
	// Off, a kind's own args are the reviewers' business.
	if _, err := loadCommittedWithLocal(t, testLocalConfig+"[kinds.claude]\nstart = [\"--settings\", \"x.json\"]\n"); err != nil {
		t.Errorf("the same args with the operator agent off: %v", err)
	}
	// Off, nothing of [operator] keeps a config from loading.
	for _, off := range []string{"kind = \"codex\"", "prompt = \"none.md\"", "per_day = 9", "timeout = \"2h\"", "model = \"\"", "fallback_models = [\"opus 4\"]"} {
		if _, err := loadCommittedWithLocal(t, testLocalConfig+"[operator]\n"+off+"\n"); err != nil {
			t.Errorf("%s with the operator agent off: %v", off, err)
		}
	}
	// The built-in args written out, or none, are what the agent is held with.
	if _, err := loadCommittedWithLocal(t, testLocalConfig+on+"[kinds.claude]\nstart = []\nargs = [\"--dangerously-skip-permissions\"]\neffort = []\n"); err != nil {
		t.Errorf("magnum's own args: %v", err)
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+on+"per_day = 2\ntimeout = \"20m\"\nmodel = \"sonnet\"\neffort = \"low\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if r := cfg.OperatorRole(); !cfg.Operator.Enabled || cfg.Operator.PerDay != 2 || r.Model != "sonnet" || r.Effort != "low" || r.Timeout.Duration != 20*time.Minute {
		t.Errorf("the user's keys did not reach the role: %+v, %+v", cfg.Operator, r)
	}
}
