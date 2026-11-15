package evalrun

import (
	"testing"

	"github.com/zhuravel/magnum/internal/config"
)

// The judge reads the PR's Linear issue when [linear] is on, so turning it
// on is another baseline of the round's inputs, as [jira]'s site is; the
// reviewers read no ticket, so theirs stay. [linear] off adds nothing, so a
// config without it hashes as before, and the key file, which holds a secret
// and changes nothing the judge reads, is never an input.
func TestLinearChangesTheInputsButNotTheReviewers(t *testing.T) {
	cfg := testConfig(t)
	off, rev := Inputs(cfg), ReviewerInputs(cfg)
	cfg.Linear = config.Linear{TokenFile: "/keys/linear.key"}
	on := Inputs(cfg)
	if on == off {
		t.Errorf("turning [linear] on left the inputs at %s", off)
	}
	if r := ReviewerInputs(cfg); r != rev {
		t.Errorf("[linear] on changed the reviewer inputs to %s from %s: the reviewers read no ticket", r, rev)
	}
	cfg.Linear.TokenFile = "/keys/other.key"
	if got := Inputs(cfg); got != on {
		t.Errorf("another key file changed the inputs to %s from %s", got, on)
	}
	cfg.Linear = config.Linear{}
	if got := Inputs(cfg); got != off {
		t.Errorf("[linear] off again: the inputs are %s, want %s", got, off)
	}
}
