package config

import (
	"fmt"
	"path/filepath"

	"github.com/zhuravel/magnum/internal/paths"
)

// Eval is the [eval] table: where the replays of eval cases put the cases'
// worktrees, `magnum eval run`'s and the skill gate's (internal/evalrun).
type Eval struct {
	// Worktrees holds the cases' worktrees, a full checkout of the
	// repository each while its replay runs: `magnum eval run`'s in
	// <worktrees>/eval/<case>, the skill gate's in <worktrees>/learn/<case>,
	// apart so that neither replaces the other's; "" = the state
	// directory's (paths.Layout.Eval's wt/, LearnEvalWorktrees). Absolute
	// after ~ expands, and neither /Volumes nor a volume's root. A replay
	// creates it only when its parent exists (evalrun), so while its volume
	// is not mounted the replay fails and nothing is created in its place.
	Worktrees string `toml:"worktrees"`
}

// expandEval expands ~ in [eval] worktrees and cleans it.
func (c *Config) expandEval() {
	if d := paths.Expand(c.Eval.Worktrees); d != "" {
		c.Eval.Worktrees = filepath.Clean(d)
	}
}

// validateEval checks [eval]: worktrees is absolute after ~ expands (or
// empty), and neither /Volumes nor a volume's root, as [staging]
// mirror_dir (volumeMountDir).
func (c *Config) validateEval() []error {
	switch d := c.Eval.Worktrees; {
	case d == "":
	case !filepath.IsAbs(d):
		return []error{fmt.Errorf("eval.worktrees must be absolute after ~ expands, got %q", d)}
	case volumeMountDir(filepath.Clean(d)):
		return []error{fmt.Errorf("eval.worktrees %q must be a directory on a volume, not /Volumes or a volume's root (/Volumes/<name>/magnum-eval)", d)}
	}
	return nil
}
