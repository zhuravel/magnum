package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// The alert spool is off by default; a spool directory must be absolute
// once ~ expands, and a relative one is refused naming the key.
func TestTheAlertSpoolIsOffByDefaultAndItsDirectoryAbsolute(t *testing.T) {
	if d := Defaults().Alerts.SpoolDir; d != "" {
		t.Fatalf("spool_dir defaults to %q, want off", d)
	}
	c := Defaults()
	c.Alerts.SpoolDir = "~/state/alerts"
	c.expandAlerts()
	if !filepath.IsAbs(c.Alerts.SpoolDir) || strings.Contains(c.Alerts.SpoolDir, "~") {
		t.Errorf("~ not expanded: %q", c.Alerts.SpoolDir)
	}
	if errs := c.validateAlerts(); len(errs) > 0 {
		t.Errorf("an absolute spool_dir refused: %v", errs)
	}
	c.Alerts.SpoolDir = "state/alerts"
	if errs := c.validateAlerts(); len(errs) != 1 || !strings.Contains(errs[0].Error(), "alerts.spool_dir") {
		t.Errorf("a relative spool_dir: %v", errs)
	}
}
