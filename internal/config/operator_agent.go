package config

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// The operator agent ([operator]; internal/engine/operator_agent.go,
// DECISIONS "A small operator agent looks at a shared setup cause"): an
// agent that reads the evidence of a setup failure several slots share,
// once code could not repair it, and names a cause, a change to propose
// and repairs the daemon checks and runs. Off by default: it costs usage.

// DefaultOperatorPrompt is the operator agent's prompt file.
const DefaultOperatorPrompt = "operator.md"

// OperatorRoleName is the name of the role the operator agent runs as
// (OperatorRole).
const OperatorRoleName = "operator"

// The operator agent's limits: per_day and timeout may lower them, never
// raise them.
const (
	OperatorMaxPerDay  = 4
	OperatorMaxTimeout = 45 * time.Minute
)

// Operator is [operator].
type Operator struct {
	// Enabled lets the daemon start the agent; `magnum operator off` stops
	// it at once whatever Enabled says.
	Enabled bool `toml:"enabled"`
	// Kind, Model, Effort, Prompt and FallbackModels are its role's
	// (OperatorRole). Kind must be claude, the one CLI magnum can hold to
	// read tools. It has no args key: its launch args are what holds it.
	Kind           string   `toml:"kind"`
	Model          string   `toml:"model"`
	Effort         string   `toml:"effort"`
	Prompt         string   `toml:"prompt"`
	FallbackModels []string `toml:"fallback_models"`
	// Timeout bounds a whole run, its turns and steps, at most
	// OperatorMaxTimeout; PerDay the runs started in 24 hours, at most
	// OperatorMaxPerDay.
	Timeout Duration `toml:"timeout"`
	PerDay  int      `toml:"per_day"`
}

// DefaultOperator returns the built-in [operator] values.
func DefaultOperator() Operator {
	return Operator{Kind: KindClaude, Model: "opus", Effort: "high", Prompt: DefaultOperatorPrompt, FallbackModels: []string{"sonnet"},
		Timeout: Duration{OperatorMaxTimeout}, PerDay: OperatorMaxPerDay}
}

// operatorArgs hold the operator agent to reads: Read, Glob and Grep alone,
// no MCP server, no settings file of the user's, the project's or the
// checkout's (so none of their hooks, plugins and instruction files), no
// skill and no browser. The engine adds --settings with the guard's hooks.
func operatorArgs() []string {
	return []string{"--tools", "Read,Glob,Grep", "--disallowedTools", "mcp__*", "--setting-sources=", "--strict-mcp-config",
		"--disable-slash-commands", "--no-chrome"}
}

// OperatorRole is the role the operator agent runs as: OperatorRoleName, the
// [operator] kind in session mode with its model, effort, prompt, timeout
// and fallback models, and the args that hold it to reads (operatorArgs),
// normalized like a configured role.
func (c *Config) OperatorRole() Role {
	o := c.Operator
	return c.sessionRole(Role{Name: OperatorRoleName, Kind: o.Kind, Model: o.Model, Effort: o.Effort, Args: operatorArgs(),
		Prompt: o.Prompt, Output: "answer.json", Timeout: o.Timeout, FallbackModels: o.FallbackModels})
}

// validateOperator checks [operator] while it is on; off, it keeps no config
// from loading, one from before the agent too. The kind is
// claude, the prompt resolves and parses, the limits are at most the
// operator's, and [kinds.claude] carries the built-in args alone
// (operatorFenceErrs).
func (c *Config) validateOperator() []error {
	o := c.Operator
	if !o.Enabled {
		return nil
	}
	var errs []error
	k, ok := c.KindSpec(o.Kind)
	switch {
	case !ok || o.Kind != KindClaude:
		errs = append(errs, fmt.Errorf("operator.kind %q cannot be held to read tools: want %q", o.Kind, KindClaude))
	default:
		errs = append(errs, c.validateSessionRole("operator", c.OperatorRole())...)
		errs = append(errs, operatorFenceErrs(k)...)
	}
	if o.Prompt == "" {
		errs = append(errs, errors.New("operator.prompt must name a prompt file"))
	} else if p, err := c.ResolvePrompt(o.Prompt); err != nil {
		errs = append(errs, fmt.Errorf("operator.prompt: %w", err))
	} else if err := parseTemplate(o.Prompt, p.Text); err != nil {
		errs = append(errs, fmt.Errorf("operator.prompt %s: %w", o.Prompt, err))
	}
	errs = append(errs, fallbackModelErrs("operator.fallback_models", o.FallbackModels)...)
	if d := o.Timeout.Duration; d <= 0 || d > OperatorMaxTimeout {
		errs = append(errs, fmt.Errorf("operator.timeout must be more than 0 and at most 45m, got %s", d))
	}
	if o.PerDay < 1 || o.PerDay > OperatorMaxPerDay {
		errs = append(errs, fmt.Errorf("operator.per_day must be 1 to %d, got %d", OperatorMaxPerDay, o.PerDay))
	}
	return errs
}

// operatorFenceErrs are the args of k, the claude kind, that are not the
// built-in ones: any other may widen what operatorArgs hold or switch the
// guard's hooks off, and a list of the flags that do would miss the next. An
// empty value passes nothing.
func operatorFenceErrs(k Kind) []error {
	builtIn := DefaultKinds()[KindClaude]
	var errs []error
	for _, f := range []struct {
		key       string
		has, want []string
	}{
		{"start", k.Start, builtIn.Start}, {"args", k.Args, builtIn.Args}, {"resume", k.Resume, builtIn.Resume}, {"name", k.Name, builtIn.Name},
		{"model", k.Model, builtIn.Model}, {"effort", k.Effort, builtIn.Effort}, {"no_daemon", k.NoDaemon, builtIn.NoDaemon},
		{"subagents", k.Subagents, builtIn.Subagents}, {"no_subagents", k.NoSubagents, builtIn.NoSubagents},
		{"mcp_strict", k.MCPStrict, builtIn.MCPStrict}, {"mcp_disable", k.MCPDisable, builtIn.MCPDisable},
		{"mcp_disable_url", k.MCPDisableURL, builtIn.MCPDisableURL}, {"mcp_disable_command", k.MCPDisableCommand, builtIn.MCPDisableCommand},
		{"plugin_disable", k.PluginDisable, builtIn.PluginDisable}, {"project_untrust", k.ProjectUntrust, builtIn.ProjectUntrust},
		{"project_docs_off", k.ProjectDocsOff, builtIn.ProjectDocsOff}, {"tool_output", k.ToolOutput, builtIn.ToolOutput},
		{"full_access", k.FullAccess, builtIn.FullAccess},
	} {
		if len(f.has) > 0 && !slices.Equal(f.has, f.want) {
			errs = append(errs, fmt.Errorf("operator: [kinds.claude] %s is not magnum's own, and another arg may widen what holds the operator agent to reads; "+
				"take it out or set operator.enabled = false", f.key))
		}
	}
	return errs
}
