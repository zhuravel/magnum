package config

import "testing"

// Claude Code shows a dim next-prompt suggestion in the empty composer
// after a turn, which a screen read cannot tell from a draft, so a park's
// look at such a pane found a composer that was not bare and left the
// agent running (DECISIONS "Claude panes show no next-prompt suggestion").
// Every pane of the claude kind starts with the suggestion off. A role's
// own env wins over the kind's and can turn it back on; a [kinds.claude.env]
// of the user's replaces the kind's whole map, as it does for every kind.
func TestClaudePanesStartWithoutPromptSuggestions(t *testing.T) {
	const name = "CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION"
	cfg := mustLoad(t, map[string]string{"config.toml": minimalConfig})
	role := Role{Name: "r", Kind: KindClaude}
	if got := cfg.RoleEnv(role)[name]; got != "false" {
		t.Fatalf("a claude role's %s = %q, want false", name, got)
	}
	role.Env = map[string]string{name: "true"}
	if got := cfg.RoleEnv(role)[name]; got != "true" {
		t.Fatalf("a role's own %s = %q, want its own true", name, got)
	}
	if got := cfg.RoleEnv(Role{Name: "x", Kind: KindCodex})[name]; got != "" {
		t.Fatalf("a codex role's %s = %q, want none", name, got)
	}
	own := mustLoad(t, map[string]string{"config.toml": minimalConfig + "\n[kinds.claude.env]\nEXAMPLE_NAME = \"1\"\n"})
	if env := own.RoleEnv(Role{Name: "r", Kind: KindClaude}); env["EXAMPLE_NAME"] != "1" || env[name] != "" {
		t.Fatalf("a user's kind env = %v, want it alone, as it replaces the kind's", env)
	}
}
