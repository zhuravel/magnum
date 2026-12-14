package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/systemd"
)

// TestStatusReadsTheSystemdUnitOffMacOS: off macOS the daemon line names
// the systemd unit and its state in place of launchd's job, and its JSON
// carries systemd, systemd_unit and systemd_pid without a launchd key; a
// systemctl that cannot tell is a warning and an "unknown" state.
func TestStatusReadsTheSystemdUnitOffMacOS(t *testing.T) {
	_, _, d, _ := statusFixture(t)
	ctx := context.Background()
	unit := activeUnit(systemd.DefaultReviewUnit, 4242)
	d.Launchd = nil
	d.Systemd = func(context.Context) (systemd.Unit, error) { return unit, nil }
	render := func() (statusReport, string, string) {
		t.Helper()
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		raw, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return r, b.String(), string(raw)
	}
	r, out, raw := render()
	if dm := r.Daemon; dm.Systemd != "active (running), pid 4242" || dm.SystemdUnit != systemd.DefaultReviewUnit || dm.SystemdPID != 4242 || dm.Launchd != "" {
		t.Fatalf("daemon = %+v", dm)
	}
	actContains(t, out, ", systemd magnum-review.service active (running), pid 4242\n")
	if got := statusDashData(r, "").Daemon; got.Systemd != "magnum-review.service active (running), pid 4242" || got.Launchd != "" {
		t.Fatalf("the screen's daemon = %+v", got)
	}
	if strings.Contains(out, "launchd") || strings.Contains(raw, `"launchd"`) ||
		!strings.Contains(raw, `"systemd":"active (running), pid 4242","systemd_unit":"magnum-review.service","systemd_pid":4242`) {
		t.Fatalf("status names launchd or misses the unit:\n%s\n%s", out, raw)
	}

	d.Systemd = func(context.Context) (systemd.Unit, error) {
		return systemd.Unit{Name: systemd.DefaultReviewUnit}, errors.New("systemctl show magnum-review.service: exit status 1")
	}
	r, out, _ = render()
	if r.Daemon.Systemd != "unknown" || !strings.Contains(strings.Join(r.Warnings, "\n"), "systemctl: systemctl show magnum-review.service") {
		t.Fatalf("daemon = %+v, warnings %q", r.Daemon, r.Warnings)
	}
	actContains(t, out, ", systemd magnum-review.service unknown\n")
}

// TestStatusConfigLineAsksTheSystemdUnitWhetherTheDaemonRestartsByItself:
// a changed user config with a saved idle restart restarts the daemon by
// itself only while it is the main process of its systemd unit; a daemon
// run by hand beside the unit needs a restart, and a systemctl that cannot
// tell names systemd, not launchd, in its "if".
func TestStatusConfigLineAsksTheSystemdUnitWhetherTheDaemonRestartsByItself(t *testing.T) {
	f, st, d, now := statusFixture(t)
	ctx := context.Background()
	user := filepath.Join(f.Home, "user-config.toml")
	d.Layout.UserConfig = user
	write := func(text string) string {
		t.Helper()
		if err := os.WriteFile(user, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		modified := now.Add(-25 * time.Minute)
		if err := os.Chtimes(user, modified, modified); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(text))
		return hex.EncodeToString(sum[:])
	}
	setKV := func(k, v string) {
		t.Helper()
		if err := st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	line := func() (*statusConfig, string) {
		t.Helper()
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		return r.Daemon.Config, b.String()
	}
	setKV(engine.KVDaemonConfigSum, write("[daemon]\nmax_concurrent_reviews = 3\n"))
	saved := write("[daemon]\nmax_concurrent_reviews = 2\n")
	mark, _ := json.Marshal(engine.ConfigRestartMark{SHA256: saved, SavedAt: now.Add(-25 * time.Minute)})
	setKV(engine.KVConfigRestart, string(mark))
	head := "config:   " + inspTilde(user) + " changed since the daemon started (modified " + inspClock(now, now.Add(-25*time.Minute)) + "); "

	d.Launchd = nil
	main := 4242 // the fixture's daemon
	d.Systemd = func(context.Context) (systemd.Unit, error) {
		return activeUnit(systemd.DefaultReviewUnit, main), nil
	}
	c, out := line()
	actContains(t, out, head+"the daemon restarts on it when nothing is in flight\n")
	if c == nil || c.Supervised == nil || !*c.Supervised || c.Supervisor != "systemd" {
		t.Fatalf("config = %+v", c)
	}

	main = 999 // the unit runs another daemon; this one was started by hand
	c, out = line()
	actContains(t, out, head+"applies after a restart: `magnum daemon-restart --when-idle`\n")
	if c == nil || c.Supervised == nil || *c.Supervised {
		t.Fatalf("config = %+v", c)
	}

	d.Systemd = func(context.Context) (systemd.Unit, error) { return systemd.Unit{}, errors.New("no systemctl") }
	c, out = line()
	actContains(t, out, head+"the daemon restarts on it when idle (if systemd runs it)\n")
	if c == nil || c.Supervised != nil {
		t.Fatalf("config = %+v", c)
	}
}

// activeUnit is a loaded systemd unit whose main process pid runs.
func activeUnit(name string, pid int) systemd.Unit {
	return systemd.Unit{Name: name, LoadState: "loaded", ActiveState: "active", SubState: "running", Result: "success", MainPID: pid}
}
