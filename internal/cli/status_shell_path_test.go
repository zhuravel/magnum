package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// With [daemon] shell_path on, the daemon line of `magnum status` says how
// many directories the running daemon took from the login shell's PATH, or
// that the shell gave none; without a daemon, or with the key off, nothing.
func TestStatusShowsTheShellPATHOnTheDaemonLine(t *testing.T) {
	_, st, d, _ := statusFixture(t)
	ctx := context.Background()
	d.DaemonPID = func() (int, error) { return 4242, nil }
	daemonLine := func() (statusReport, string) {
		t.Helper()
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		for line := range strings.SplitSeq(b.String(), "\n") {
			if strings.HasPrefix(line, "daemon:") {
				return r, line
			}
		}
		t.Fatalf("no daemon line in\n%s", b.String())
		return r, ""
	}

	if r, line := daemonLine(); r.Daemon.ShellPATH != nil || strings.Contains(line, "PATH") {
		t.Fatalf("the key off: %+v, %q", r.Daemon.ShellPATH, line)
	}
	if err := st.SetKV(ctx, engine.KVDaemonShellPATH, `{"shell":"zsh","added":4}`); err != nil {
		t.Fatal(err)
	}
	r, line := daemonLine()
	if r.Daemon.ShellPATH == nil || r.Daemon.ShellPATH.Count != 4 || !strings.HasSuffix(line, ", PATH +4 directories from zsh") {
		t.Fatalf("4 added: %+v, %q", r.Daemon.ShellPATH, line)
	}
	if err := st.SetKV(ctx, engine.KVDaemonShellPATH, `{"shell":"zsh","added":0,"failed":"answered nothing in 20s"}`); err != nil {
		t.Fatal(err)
	}
	if _, line := daemonLine(); !strings.HasSuffix(line, ", no PATH from zsh (answered nothing in 20s)") {
		t.Fatalf("failed: %q", line)
	}

	d.DaemonPID = func() (int, error) { return 0, nil }
	if _, line := daemonLine(); strings.Contains(line, "PATH") {
		t.Fatalf("no daemon: %q", line)
	}
}

// statusShellPATHLines are the daemon line of `magnum status` and the
// factory daemon's line of `magnum factory status` with each daemon's
// record of its read of the login shell's PATH set to s.
func statusShellPATHLines(t *testing.T, s engine.ShellPATH) (review, factory string, now time.Time) {
	t.Helper()
	_, st, d, _ := statusFixture(t)
	ctx := context.Background()
	d.DaemonPID = func() (int, error) { return 4242, nil }
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVDaemonShellPATH, string(raw)); err != nil {
		t.Fatal(err)
	}
	r, err := statusGather(ctx, d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	statusRender(&b, r)
	for line := range strings.SplitSeq(b.String(), "\n") {
		if strings.HasPrefix(line, "daemon:") {
			review = line
		}
	}

	dt, _ := factoryInstallTest(t)
	agents := storetest.OpenFile(t, dt.ctx.Layout.FactoryAgentsDB())
	if err := recordFactoryDaemonPATH(ctx, agents, 250, launchdTestPATH, &s); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "status"); code != 0 {
		t.Fatalf("factory status: exit %d, stderr %s", code, dt.stderr)
	}
	for line := range strings.SplitSeq(dt.stdout.String(), "\n") {
		if strings.HasPrefix(line, "factory daemon:") {
			factory = line
		}
	}
	dt.stdout.Reset()
	if code := dt.run("factory", "status", "--json"); code != 0 {
		t.Fatalf("factory status --json: exit %d, stderr %s", code, dt.stderr)
	}
	var got struct {
		Daemon struct {
			ShellPATH *engine.ShellPATH `json:"shell_path"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil || got.Daemon.ShellPATH == nil || got.Daemon.ShellPATH.Retries != s.Retries {
		t.Fatalf("factory status --json's shell_path = %+v (%v), want the record's", got.Daemon.ShellPATH, err)
	}
	return review, factory, r.GeneratedAt
}

// A read of the login shell's PATH that a retry gave says so, and when, on
// both daemons' status lines: the start's state alone would say nothing of
// the retry.
func TestStatusSaysTheShellPATHCameOnARetry(t *testing.T) {
	at := time.Date(2026, 10, 3, 11, 47, 0, 0, time.UTC)
	review, factory, now := statusShellPATHLines(t, engine.ShellPATH{Shell: "zsh", Count: 2, Retries: 3, RetriedAt: at})
	want := ", PATH +2 directories from zsh (on a retry at " + inspClock(now, at) + ")"
	if !strings.HasSuffix(review, want) {
		t.Fatalf("magnum status: %q, want it to end %q", review, want)
	}
	want = ", PATH +2 directories from zsh (on a retry at " + inspClock(time.Now(), at) + ")" // the factory status reads the clock
	if !strings.HasSuffix(factory, want) || !strings.HasPrefix(factory, "factory daemon: running (pid 250)") {
		t.Fatalf("magnum factory status: %q, want it to end %q", factory, want)
	}
}

// While a read of the login shell's PATH is due again, both daemons' status
// lines say so, with how many reads failed and when the next one comes,
// never the start's state alone.
func TestStatusSaysWhenTheNextShellPATHTryIs(t *testing.T) {
	next := time.Date(2026, 10, 3, 12, 14, 0, 0, time.UTC)
	review, factory, now := statusShellPATHLines(t, engine.ShellPATH{Shell: "zsh", Failed: "answered nothing in 20s, nor in 40s on a second try",
		Tries: 2, Retries: 2, Next: next})
	want := ", no PATH from zsh yet (3 tries, the next at " + inspClock(now, next) + ")"
	if !strings.HasSuffix(review, want) {
		t.Fatalf("magnum status: %q, want it to end %q", review, want)
	}
	want = ", no PATH from zsh yet (3 tries, the next at " + inspClock(time.Now(), next) + ")" // the factory status reads the clock
	if !strings.HasSuffix(factory, want) {
		t.Fatalf("magnum factory status: %q, want it to end %q", factory, want)
	}
}

// `magnum factory status` shows the shell's words only from the running
// factory daemon's own record: a record an older daemon (another pid) left in
// the agents store, which the running one has not replaced yet, says nothing
// of the running daemon's PATH, so its daemon line and its --json carry none.
// The running pid's record shows them (the control).
func TestFactoryStatusShowsNoShellPATHFromAnOlderDaemonsRecord(t *testing.T) {
	dt, _ := factoryInstallTest(t) // the factory daemon runs as pid 250
	ctx := context.Background()
	agents := storetest.OpenFile(t, dt.ctx.Layout.FactoryAgentsDB())
	retrying := engine.ShellPATH{Shell: "zsh", Failed: "answered nothing in 20s, nor in 40s on a second try", Tries: 2, Retries: 2,
		Next: time.Now().Add(7 * time.Minute)}
	status := func(pid int) (line string, shell *engine.ShellPATH) {
		t.Helper()
		if err := recordFactoryDaemonPATH(ctx, agents, pid, launchdTestPATH, &retrying); err != nil {
			t.Fatal(err)
		}
		dt.stdout.Reset()
		if code := dt.run("factory", "status"); code != 0 {
			t.Fatalf("factory status: exit %d, stderr %s", code, dt.stderr)
		}
		for l := range strings.SplitSeq(dt.stdout.String(), "\n") {
			if strings.HasPrefix(l, "factory daemon:") {
				line = l
			}
		}
		dt.stdout.Reset()
		if code := dt.run("factory", "status", "--json"); code != 0 {
			t.Fatalf("factory status --json: exit %d, stderr %s", code, dt.stderr)
		}
		var got struct {
			Daemon struct {
				ShellPATH *engine.ShellPATH `json:"shell_path"`
			} `json:"daemon"`
		}
		if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil {
			t.Fatalf("factory status --json: %v", err)
		}
		return line, got.Daemon.ShellPATH
	}

	if line, shell := status(249); line != "factory daemon: running (pid 250)" || shell != nil {
		t.Fatalf("with pid 249's record: %q, --json's shell_path %+v; want the daemon line alone and none", line, shell)
	}
	if line, shell := status(250); !strings.Contains(line, ", no PATH from zsh yet (3 tries, the next at ") || shell == nil {
		t.Fatalf("with pid 250's own record: %q, --json's shell_path %+v; want its words", line, shell)
	}
}
