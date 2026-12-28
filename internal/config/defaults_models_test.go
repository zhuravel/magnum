package config

import (
	"slices"
	"testing"
)

// Every built-in role of the claude CLI has a model of magnum's, its own or
// its kind's, and the short model call of the finding verdict its effort:
// without them they run on the default of the account they find on the
// machine, which another machine does not share.
func TestEveryDefaultClaudeRoleHasAModel(t *testing.T) {
	c := mustLoadDefaults(t)
	for _, r := range slices.Concat(c.Roles, c.Factory.Roles) {
		if r.Kind == KindClaude && c.RoleModel(r) == "" {
			t.Errorf("role %s has no model", r.Name)
		}
	}
	cmd := c.Factory.FindingVerdict.Command
	if i := slices.Index(cmd, "--effort"); i < 0 || i+1 >= len(cmd) || cmd[i+1] != "medium" {
		t.Errorf("finding_verdict runs %q, want --effort medium", cmd)
	}
}

// A claude role that your config moves to another CLI does not take
// claude's model with it.
func TestARoleMovedToAnotherKindLeavesClaudesModel(t *testing.T) {
	cfg, _, err := loadUser(t, spendUser("", "")+"\n[[role]]\nname = \"claude-simplify\"\nkind = \"droid\"\n")
	if err != nil {
		t.Fatal(err)
	}
	r, ok := cfg.RoleByNameOrAlias(nil, RoleClaudeSimplify)
	if !ok || r.Kind != "droid" || cfg.RoleModel(r) != "" {
		t.Fatalf("role = %+v (model %q), want droid without a model", r, cfg.RoleModel(r))
	}
}
