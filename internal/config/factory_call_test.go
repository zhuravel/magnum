package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The call liaison (fx-call-liaison), the agent you talk with about the
// calls a PR's fixer left you, is built in: Claude, its prompt, a day's
// timeout, your dialogs left to you, the reads, its shell and the question
// dialog as its only built-in tools, and no MCP tool. A role of another kind, or a
// codex_fallback entry for it, is refused: its fences are Claude's.
func TestTheCallLiaisonRunsOnClaudeWithReadsAndItsShellAlone(t *testing.T) {
	builtin := mustLoadDefaults(t)
	r, ok := builtin.FactoryRole(FactoryCallLiaisonRole)
	if !ok || r.Kind != KindClaude || r.Prompt != "factory-call-liaison.md" || r.Timeout.Duration != 24*time.Hour ||
		r.OnPermissionPrompt != PermissionWait || !slices.Equal(r.Args, []string{"--tools", "Read,Glob,Grep,Bash,AskUserQuestion", "--disallowedTools", "mcp__*"}) ||
		builtin.Factory.CodexFallback[FactoryCallLiaisonRole] != "" {
		t.Errorf("the call liaison %+v (found %v), want a Claude role with its prompt, 24h, dialogs left to you, reads and its shell alone",
			r, ok)
	}
	for _, tool := range []string{"Write", "Edit", "Web", "Task", "Agent", "Notebook"} {
		if strings.Contains(CallLiaisonTools, tool) {
			t.Errorf("the call liaison's tools %q hold %s", CallLiaisonTools, tool)
		}
	}
	for name, c := range map[string]struct{ body, want string }{
		"a Codex call liaison": {"[[factory.role]]\nname = \"fx-call-liaison\"\nkind = \"codex\"\n",
			"factory role fx-call-liaison must be of the claude kind"},
		"a fallback for it": {"[factory]\ncodex_fallback = { fx-call-liaison = \"fx-judge\" }\n",
			"factory.codex_fallback names fx-call-liaison"},
	} {
		if _, _, err := loadUser(t, minimalConfig+c.body); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
