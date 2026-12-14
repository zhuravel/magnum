package config

import (
	"fmt"
	"path/filepath"

	"github.com/zhuravel/magnum/internal/paths"
)

// Alerts is [alerts]: the alert spool (internal/alertspool), fixed-shape
// records of the changes of state that need you, and each daemon's
// heartbeat, for a watcher of the machine to post from. magnum never posts
// them itself.
type Alerts struct {
	// SpoolDir is the spool's directory, created 0755 at the first write;
	// "" (the default) writes no record, no heartbeat and no directory.
	// Both daemons write into it, the review daemon's files and the
	// factory's by name.
	SpoolDir string `toml:"spool_dir"`
}

// expandAlerts expands ~ in the spool's directory.
func (c *Config) expandAlerts() {
	c.Alerts.SpoolDir = paths.Expand(c.Alerts.SpoolDir)
}

// validateAlerts checks [alerts]: a spool directory is an absolute path.
func (c *Config) validateAlerts() []error {
	if d := c.Alerts.SpoolDir; d != "" && !filepath.IsAbs(d) {
		return []error{fmt.Errorf("alerts.spool_dir must be an absolute path (~ expands), got %q", d)}
	}
	return nil
}
