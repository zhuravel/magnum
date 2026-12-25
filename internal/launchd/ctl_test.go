package launchd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

const (
	testLabel = "zhuravel.magnum"
	eioStderr = "Bootstrap failed: 5: Input/output error\nTry re-running the command as root for richer errors."
)

func testPlist() []byte {
	return Plist(Options{Label: testLabel, ProgramArguments: []string{"/bin/true"}})
}

// argvs renders each recorded call as a single space-joined string.
func argvs(f *execx.Fake) []string {
	var out []string
	for _, c := range f.Calls {
		out = append(out, strings.Join(append([]string{c.Name}, c.Args...), " "))
	}
	return out
}

// eioThenOK scripts bootstrap to fail with EIO n times and then succeed.
func eioThenOK(n int, calls *int) execx.Rule {
	return execx.Rule{
		Prefix: []string{"launchctl", "bootstrap"},
		Fn: func(c execx.Cmd) (execx.Result, error) {
			*calls++
			if *calls <= n {
				res := execx.Result{Code: 5, Stderr: []byte(eioStderr)}
				return res, &execx.ExitError{Cmd: c, Code: 5, Stderr: eioStderr}
			}
			return execx.Result{}, nil
		},
	}
}

// notFound is launchd's answer to `launchctl print` for an unknown service.
var notFound = execx.Result{Code: 113, Stderr: []byte(`Bad request.
Could not find service "zhuravel.magnum" in domain for user gui: 501`)}

// okRules scripts a clean install: the job is gone after bootout and the
// domain exists. extra rules come first and win.
func okRules(extra ...execx.Rule) []execx.Rule {
	rules := append([]execx.Rule{}, extra...)
	return append(rules,
		execx.Rule{Prefix: []string{"launchctl", "bootout"}},
		execx.Rule{Prefix: []string{"launchctl", "print", "gui/501"}, Result: execx.Result{Stdout: []byte("system domain listing")}},
		execx.Rule{Prefix: []string{"launchctl", "print"}, Result: notFound},
		execx.Rule{Prefix: []string{"launchctl", "enable"}},
		execx.Rule{Prefix: []string{"launchctl", "bootstrap"}},
	)
}

// fakeClock is install's injectable clock: sleeping advances it instantly and
// is recorded, so no test waits.
type fakeClock struct {
	t      time.Time
	slept  []time.Duration
	onWait func() // called on every sleep, if set
}

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) timing() timing {
	return timing{now: func() time.Time { return c.t }, sleep: c.sleep}
}

func (c *fakeClock) sleep(ctx context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	c.t = c.t.Add(d)
	if c.onWait != nil {
		c.onWait()
	}
	return ctx.Err()
}

func (c *fakeClock) total() time.Duration {
	var sum time.Duration
	for _, d := range c.slept {
		sum += d
	}
	return sum
}

// loadedFor scripts `launchctl print gui/501/<label>` to report the job as
// loaded for the first n calls and as unknown afterwards.
func loadedFor(n int, calls *int) execx.Rule {
	return execx.Rule{
		Prefix: []string{"launchctl", "print", "gui/501/" + testLabel},
		Fn: func(c execx.Cmd) (execx.Result, error) {
			*calls++
			if *calls <= n {
				return execx.Result{Stdout: []byte(statusRunning)}, nil
			}
			return notFound, &execx.ExitError{Cmd: c, Code: notFound.Code, Stderr: string(notFound.Stderr)}
		},
	}
}

func TestInstallWritesFileAndRunsLaunchctlInOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "LaunchAgents", testLabel+".plist")
	f := &execx.Fake{Rules: okRules()}
	plist := testPlist()
	if err := Install(context.Background(), f, 501, path, plist); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(plist) {
		t.Fatalf("file content: %v %q", err, got)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %v, want 0644", st.Mode().Perm())
	}
	want := []string{
		"launchctl bootout gui/501/zhuravel.magnum",
		"launchctl print gui/501/zhuravel.magnum", // not loaded: nothing to wait for
		"launchctl enable gui/501/zhuravel.magnum",
		"launchctl bootstrap gui/501 " + path,
	}
	if !reflect.DeepEqual(argvs(f), want) {
		t.Fatalf("calls = %q\nwant   %q", argvs(f), want)
	}
	for _, c := range f.Calls {
		if want := c.Args[0] != "print"; c.Mutates != want {
			t.Errorf("%s: Mutates = %v, want %v (print is read-only)", c.String(), c.Mutates, want)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestInstallFixesPermissionsOfExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &execx.Fake{Rules: okRules()}
	if err := Install(context.Background(), f, 501, path, testPlist()); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %v, want 0644", st.Mode().Perm())
	}
}

// The collie lesson: bootout returns before teardown finishes, so bootstrap
// can fail with EIO. Two EIO failures followed by success must succeed.
func TestInstallRetriesBootstrapOnEIO(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	var n int
	f := &execx.Fake{Rules: okRules(eioThenOK(2, &n))}
	clk := newClock()
	if err := install(context.Background(), f, 501, path, testPlist(), clk.timing()); err != nil {
		t.Fatalf("install: %v", err)
	}
	if got := len(f.CallsWithPrefix("launchctl", "bootstrap")); got != 3 {
		t.Fatalf("bootstrap attempts = %d, want 3", got)
	}
	if want := []time.Duration{time.Second, time.Second}; !reflect.DeepEqual(clk.slept, want) {
		t.Fatalf("sleeps = %v, want %v", clk.slept, want)
	}
	// bootout and enable run once, not per attempt.
	if len(f.CallsWithPrefix("launchctl", "bootout")) != 1 || len(f.CallsWithPrefix("launchctl", "enable")) != 1 {
		t.Fatalf("calls = %q", argvs(f))
	}
}

// The old job outlives bootout for a while: bootstrap waits for Status to say
// "not loaded" instead of burning its EIO retries on the teardown window.
func TestInstallWaitsForTheOldJobToUnload(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	var prints int
	f := &execx.Fake{Rules: okRules(loadedFor(20, &prints))}
	clk := newClock()
	if err := install(context.Background(), f, 501, path, testPlist(), clk.timing()); err != nil {
		t.Fatalf("install: %v", err)
	}
	if prints != 21 {
		t.Fatalf("print calls = %d, want 21 (20 loaded, 1 gone)", prints)
	}
	if want := 20 * bootoutPoll; clk.total() != want || len(clk.slept) != 20 {
		t.Fatalf("slept %v in %d sleeps, want %v in 20", clk.total(), len(clk.slept), want)
	}
	calls := argvs(f)
	lastPrint, bootstrap := -1, -1
	for i, c := range calls {
		switch {
		case strings.HasPrefix(c, "launchctl print "):
			lastPrint = i
		case strings.HasPrefix(c, "launchctl bootstrap "):
			bootstrap = i
		}
	}
	if bootstrap < 0 || bootstrap < lastPrint {
		t.Fatalf("bootstrap ran before the job unloaded: %q", calls)
	}
	if got := len(f.CallsWithPrefix("launchctl", "bootstrap")); got != 1 {
		t.Fatalf("bootstrap attempts = %d, want 1 (the wait made retries unnecessary)", got)
	}
}

// The daemon's own shutdown may take about 52 s (30 s for its rounds, then
// the toasts' drain), and launchd lets it run for ExitTimeOut (45 s) before
// SIGKILL: Install waits that long and more, so a slow shutdown is reloaded,
// not left unloaded with "still loaded" while bootstrap meets the old job.
func TestInstallOutwaitsTheJobsExitTimeOut(t *testing.T) {
	if bootoutWait <= ExitTimeOut*time.Second {
		t.Fatalf("bootoutWait = %v, want more than the plist's ExitTimeOut %ds", bootoutWait, ExitTimeOut)
	}
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	var prints, boots int
	gone := ExitTimeOut + 2 // seconds after bootout: launchd SIGKILLed the job, then tore it down
	f := &execx.Fake{Rules: okRules(
		loadedFor(gone, &prints),
		execx.Rule{Prefix: []string{"launchctl", "bootstrap"}, Fn: func(c execx.Cmd) (execx.Result, error) {
			boots++
			if prints <= gone {
				return execx.Result{Code: 5, Stderr: []byte(eioStderr)}, &execx.ExitError{Cmd: c, Code: 5, Stderr: eioStderr}
			}
			return execx.Result{}, nil
		}},
	)}
	clk := newClock()
	if err := install(context.Background(), f, 501, path, testPlist(), clk.timing()); err != nil {
		t.Fatalf("install after a %ds shutdown: %v", gone, err)
	}
	if boots != 1 {
		t.Fatalf("bootstrap attempts = %d, want 1 after the job unloaded", boots)
	}
}

// A job that never leaves is waited for bootoutWait (no longer), then bootstrap is
// still tried and the error says the old job was still loaded, not that the
// Mac has no console session.
func TestInstallWaitIsBoundedAndReportsTheStuckJob(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	var prints, boots int
	f := &execx.Fake{Rules: okRules(
		loadedFor(1_000_000, &prints),
		execx.Rule{Prefix: []string{"launchctl", "bootstrap"}, Fn: func(c execx.Cmd) (execx.Result, error) {
			boots++
			return execx.Result{Code: 5, Stderr: []byte(eioStderr)}, &execx.ExitError{Cmd: c, Code: 5, Stderr: eioStderr}
		}},
	)}
	clk := newClock()
	err := install(context.Background(), f, 501, path, testPlist(), clk.timing())
	if err == nil {
		t.Fatal("want error")
	}
	// One-second sleeps for the wait, 2 for the EIO fallback.
	if clk.total() != bootoutWait+2*bootstrapDelay {
		t.Fatalf("slept %v, want %v", clk.total(), bootoutWait+2*bootstrapDelay)
	}
	if want := int(bootoutWait/bootoutPoll) + 1; prints != want || boots != bootstrapAttempts {
		t.Fatalf("prints=%d bootstraps=%d, want %d and %d", prints, boots, want, bootstrapAttempts)
	}
	if !strings.Contains(err.Error(), "still loaded") || strings.Contains(err.Error(), "console") {
		t.Fatalf("error should name the stuck job and not the console session: %v", err)
	}
	if len(f.CallsWithPrefix("launchctl", "print", "gui/501")) != 0 {
		t.Fatalf("domain probe is pointless when the job itself is loaded: %q", argvs(f))
	}
}

// A Status failure that is not "no such service" ends the wait immediately:
// the state is unknown, and bootstrap decides.
func TestInstallStopsWaitingWhenStatusFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	f := &execx.Fake{Rules: okRules(execx.Rule{
		Prefix: []string{"launchctl", "print", "gui/501/" + testLabel},
		Result: execx.Result{Code: 1, Stderr: []byte("Operation not permitted")},
	})}
	clk := newClock()
	if err := install(context.Background(), f, 501, path, testPlist(), clk.timing()); err != nil {
		t.Fatalf("install: %v", err)
	}
	if len(clk.slept) != 0 || len(f.CallsWithPrefix("launchctl", "bootstrap")) != 1 {
		t.Fatalf("sleeps=%v calls=%q", clk.slept, argvs(f))
	}
}

// A cancel between the bootout and the bootstrap (ctrl+c, the end of the
// shell that ran the install) must not leave the job unloaded.
func TestInstallLoadsTheJobThoughCancelledDuringTheWait(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	var prints int
	f := &execx.Fake{Rules: okRules(loadedFor(3, &prints))}
	ctx, cancel := context.WithCancel(context.Background())
	clk := newClock()
	clk.onWait = cancel
	err := install(ctx, f, 501, path, testPlist(), clk.timing())
	if err != nil || len(f.CallsWithPrefix("launchctl", "bootstrap")) != 1 {
		t.Fatalf("err = %v, calls %q; want the job loaded", err, argvs(f))
	}
	f = &execx.Fake{Rules: okRules()}
	if err := install(ctx, f, 501, path, testPlist(), newClock().timing()); !errors.Is(err, context.Canceled) || len(f.CallsWithPrefix("launchctl", "bootout")) != 0 {
		t.Fatalf("cancelled before the bootout: %v, calls %q; want the job left as it was", err, argvs(f))
	}
}

func TestInstallGivesUpAfterThreeEIOAttempts(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	var n int
	// The gui domain is gone: `launchctl print gui/501` fails too.
	f := &execx.Fake{Rules: okRules(
		eioThenOK(100, &n),
		execx.Rule{Prefix: []string{"launchctl", "print", "gui/501"}, Result: execx.Result{Code: 113, Stderr: []byte("Could not find domain for user gui: 501")}},
	)}
	clk := newClock()
	err := install(context.Background(), f, 501, path, testPlist(), clk.timing())
	if err == nil {
		t.Fatal("want error")
	}
	if got := len(f.CallsWithPrefix("launchctl", "bootstrap")); got != 3 {
		t.Fatalf("bootstrap attempts = %d, want 3", got)
	}
	if len(clk.slept) != 2 {
		t.Fatalf("sleeps = %v, want 2 (none after the last attempt)", clk.slept)
	}
	if _, ok := errors.AsType[*execx.ExitError](err); !ok {
		t.Fatalf("error should wrap the ExitError: %v", err)
	}
	// The domain probe failed, which is the evidence for the console hint.
	if !strings.Contains(err.Error(), "gui/501") || !strings.Contains(err.Error(), "console login session") {
		t.Fatalf("error lacks the gui-domain hint: %v", err)
	}
	// The plist stays on disk so a later login + `install` can pick it up.
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("plist should remain written: %v", statErr)
	}
}

// With the domain alive, EIO has some other cause: report the real bootstrap
// error and do not send the user to the console.
func TestInstallDoesNotBlameTheConsoleWithoutEvidence(t *testing.T) {
	for name, probe := range map[string]execx.Rule{
		"domain exists":         {Prefix: []string{"launchctl", "print", "gui/501"}, Result: execx.Result{Stdout: []byte("ok")}},
		"probe cannot be run":   {Prefix: []string{"launchctl", "print", "gui/501"}, Err: errors.New("exec: launchctl: not found")},
		"probe times out (ctx)": {Prefix: []string{"launchctl", "print", "gui/501"}, Err: context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), testLabel+".plist")
			var n int
			f := &execx.Fake{Rules: okRules(eioThenOK(100, &n), probe)}
			err := install(context.Background(), f, 501, path, testPlist(), newClock().timing())
			if err == nil {
				t.Fatal("want error")
			}
			if strings.Contains(err.Error(), "console") || !strings.Contains(err.Error(), "Input/output error") {
				t.Fatalf("error = %v; want the real bootstrap error and no console hint", err)
			}
		})
	}
}

func TestInstallDoesNotRetryOtherBootstrapFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	f := &execx.Fake{Rules: okRules(execx.Rule{Prefix: []string{"launchctl", "bootstrap"}, Result: execx.Result{Code: 78, Stderr: []byte("Bootstrap failed: 78: Invalid property list")}})}
	clk := newClock()
	err := install(context.Background(), f, 501, path, testPlist(), clk.timing())
	if err == nil || !strings.Contains(err.Error(), "Invalid property list") {
		t.Fatalf("err = %v", err)
	}
	if got := len(f.CallsWithPrefix("launchctl", "bootstrap")); got != 1 || len(clk.slept) != 0 {
		t.Fatalf("attempts=%d sleeps=%v, want 1 and none", got, clk.slept)
	}
}

// bootout fails when the job is not loaded (first install); enable failures
// are best-effort too because bootstrap is the arbiter.
func TestInstallIgnoresBootoutAndEnableErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	f := &execx.Fake{Rules: okRules(
		execx.Rule{Prefix: []string{"launchctl", "bootout"}, Result: execx.Result{Code: 3, Stderr: []byte("Boot-out failed: 3: No such process")}},
		execx.Rule{Prefix: []string{"launchctl", "enable"}, Err: errors.New("boom")},
	)}
	if err := Install(context.Background(), f, 501, path, testPlist()); err != nil {
		t.Fatalf("Install: %v", err)
	}
	if len(f.CallsWithPrefix("launchctl", "bootstrap")) != 1 {
		t.Fatalf("calls = %q", argvs(f))
	}
}

func TestInstallRetriesThoughCancelledDuringBackoff(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	var n int
	f := &execx.Fake{Rules: okRules(eioThenOK(1, &n))}
	ctx, cancel := context.WithCancel(context.Background())
	clk := newClock()
	clk.onWait = cancel
	err := install(ctx, f, 501, path, testPlist(), clk.timing())
	if got := len(f.CallsWithPrefix("launchctl", "bootstrap")); err != nil || got != 2 {
		t.Fatalf("err = %v, bootstrap attempts = %d, want the second to load the job", err, got)
	}
}

func TestInstallRejectsPlistWithoutLabel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.plist")
	f := &execx.Fake{}
	for _, bad := range [][]byte{nil, []byte("not xml"), []byte("<plist><dict><key>RunAtLoad</key><true/></dict></plist>")} {
		if err := Install(context.Background(), f, 501, path, bad); err == nil {
			t.Fatalf("Install(%q) should fail", bad)
		}
	}
	if len(f.Calls) != 0 {
		t.Fatalf("no launchctl call expected, got %q", argvs(f))
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("no file should be written for an invalid plist")
	}
}

func TestLabelFromPlist(t *testing.T) {
	got, err := labelFromPlist(Plist(Options{Label: "a&b.c", ProgramArguments: []string{"/bin/true"}}))
	if err != nil || got != "a&b.c" {
		t.Fatalf("label = %q, %v", got, err)
	}
	// A "Label" string nested in EnvironmentVariables must not win.
	got, err = labelFromPlist(Plist(Options{Label: "real", ProgramArguments: []string{"x"}, Env: map[string]string{"Label": "fake"}}))
	if err != nil || got != "real" {
		t.Fatalf("label = %q, %v", got, err)
	}
}

func TestUninstallBootsOutAndRemovesFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	if err := os.WriteFile(path, testPlist(), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &execx.Fake{Rules: okRules()}
	if err := Uninstall(context.Background(), f, 501, testLabel, path); err != nil {
		t.Fatal(err)
	}
	if want := []string{"launchctl bootout gui/501/zhuravel.magnum"}; !reflect.DeepEqual(argvs(f), want) {
		t.Fatalf("calls = %q", argvs(f))
	}
	if !f.Calls[0].Mutates {
		t.Error("bootout must be marked Mutates")
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("plist should be removed: %v", err)
	}
}

// Uninstalling something that was never loaded (and has no file) is not an error.
func TestUninstallIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	f := &execx.Fake{Rules: []execx.Rule{
		{Prefix: []string{"launchctl", "bootout"}, Result: execx.Result{Code: 3, Stderr: []byte("Boot-out failed: 3: No such process")}},
		{Prefix: []string{"launchctl", "print"}, Result: execx.Result{Code: 113, Stderr: []byte(`Could not find service "zhuravel.magnum" in domain for user gui: 501`)}},
	}}
	if err := Uninstall(context.Background(), f, 501, testLabel, path); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
}

// If bootout fails and the job is still loaded, deleting the plist would leave
// an orphaned daemon behind; surface the error and keep the file.
func TestUninstallKeepsFileWhenJobStillLoaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	if err := os.WriteFile(path, testPlist(), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &execx.Fake{Rules: []execx.Rule{
		{Prefix: []string{"launchctl", "bootout"}, Result: execx.Result{Code: 1, Stderr: []byte("Boot-out failed: 1: Operation not permitted")}},
		{Prefix: []string{"launchctl", "print"}, Result: execx.Result{Stdout: []byte(statusRunning)}},
	}}
	err := Uninstall(context.Background(), f, 501, testLabel, path)
	if err == nil || !strings.Contains(err.Error(), "Operation not permitted") {
		t.Fatalf("err = %v", err)
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("plist must stay: %v", statErr)
	}
}

// bootout fails and `print` fails for some reason other than "no such
// service": the daemon may still be running, so the error comes back and the
// plist stays.
func TestUninstallKeepsFileWhenStatusFails(t *testing.T) {
	for name, printRule := range map[string]execx.Rule{
		"print exits with a permission error": {Prefix: []string{"launchctl", "print"}, Result: execx.Result{Code: 1, Stderr: []byte("Operation not permitted")}},
		"print cannot run":                    {Prefix: []string{"launchctl", "print"}, Err: errors.New("exec: launchctl: not found")},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), testLabel+".plist")
			if err := os.WriteFile(path, testPlist(), 0o644); err != nil {
				t.Fatal(err)
			}
			f := &execx.Fake{Rules: []execx.Rule{
				{Prefix: []string{"launchctl", "bootout"}, Result: execx.Result{Code: 1, Stderr: []byte("Boot-out failed: 1: Operation not permitted")}},
				printRule,
			}}
			err := Uninstall(context.Background(), f, 501, testLabel, path)
			if err == nil || !strings.Contains(err.Error(), "launchctl bootout") || !strings.Contains(err.Error(), "state is unknown") {
				t.Fatalf("err = %v", err)
			}
			if _, statErr := os.Stat(path); statErr != nil {
				t.Fatalf("plist must stay when the job's state is unknown: %v", statErr)
			}
		})
	}
}

// Bootout alone treats a bootout error as success only when print says 113.
func TestBootoutSwallowsErrorOnlyForANotLoadedJob(t *testing.T) {
	failing := execx.Rule{Prefix: []string{"launchctl", "bootout"}, Result: execx.Result{Code: 3, Stderr: []byte("Boot-out failed: 3: No such process")}}
	f := &execx.Fake{Rules: []execx.Rule{failing, {Prefix: []string{"launchctl", "print"}, Result: notFound}}}
	if err := Bootout(context.Background(), f, 501, testLabel); err != nil {
		t.Fatalf("not loaded: %v", err)
	}
	f = &execx.Fake{Rules: []execx.Rule{failing, {Prefix: []string{"launchctl", "print"}, Result: execx.Result{Code: 1, Stderr: []byte("denied")}}}}
	if err := Bootout(context.Background(), f, 501, testLabel); err == nil {
		t.Fatal("a print failure must not make a failed bootout look successful")
	}
}

func TestKickstart(t *testing.T) {
	f := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"launchctl", "kickstart"}}}}
	if err := Kickstart(context.Background(), f, 501, testLabel); err != nil {
		t.Fatal(err)
	}
	if want := []string{"launchctl kickstart -k gui/501/zhuravel.magnum"}; !reflect.DeepEqual(argvs(f), want) {
		t.Fatalf("calls = %q", argvs(f))
	}
	if !f.Calls[0].Mutates {
		t.Error("kickstart must be marked Mutates")
	}

	f = &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"launchctl", "kickstart"}, Result: execx.Result{Code: 113, Stderr: []byte("Could not find service")}}}}
	err := Kickstart(context.Background(), f, 501, testLabel)
	if _, ok := errors.AsType[*execx.ExitError](err); !ok {
		t.Fatalf("err = %v, want wrapped ExitError", err)
	}
}

// Reload loads the job again from the plist already on disk, as Install does
// after writing it: bootout, the wait for the job to go, enable, bootstrap.
// The file is not written: the same plist, the same inode.
func TestReloadLoadsTheSamePlistAgainWithoutWritingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	plist := testPlist()
	if err := os.WriteFile(path, plist, 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var prints int
	f := &execx.Fake{Rules: okRules(loadedFor(3, &prints))}
	clk := newClock()
	if err := reload(context.Background(), f, 501, testLabel, path, nil, clk.timing()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	want := []string{
		"launchctl bootout gui/501/zhuravel.magnum",
		"launchctl print gui/501/zhuravel.magnum",
		"launchctl print gui/501/zhuravel.magnum",
		"launchctl print gui/501/zhuravel.magnum",
		"launchctl print gui/501/zhuravel.magnum", // gone: bootstrap may run
		"launchctl enable gui/501/zhuravel.magnum",
		"launchctl bootstrap gui/501 " + path,
	}
	if !reflect.DeepEqual(argvs(f), want) {
		t.Fatalf("calls = %q\nwant   %q", argvs(f), want)
	}
	if clk.total() != 3*bootoutPoll {
		t.Fatalf("slept %v, want %v while the job unloaded", clk.total(), 3*bootoutPoll)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !os.SameFile(before, after) || string(got) != string(plist) {
		t.Fatalf("the plist was written again (same file %v): %q", os.SameFile(before, after), got)
	}
}

// Without its plist the job could be unloaded and never loaded again, and a
// plist of another job would unload a job nobody checked: a missing plist,
// one without a label and one whose label is not the job's are refused
// before the bootout, as not reloaded, and the guard is not asked.
func TestReloadRefusesAPlistItCannotLoadTheJobFromBeforeTheBootout(t *testing.T) {
	dir := t.TempDir()
	noLabel := filepath.Join(dir, "nolabel.plist")
	if err := os.WriteFile(noLabel, []byte("<plist><dict></dict></plist>"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other.plist")
	if err := os.WriteFile(other, Plist(Options{Label: "example.other", ProgramArguments: []string{"/bin/true"}}), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ path, want string }{
		"missing":       {filepath.Join(dir, testLabel+".plist"), filepath.Join(dir, testLabel+".plist")},
		"no label":      {noLabel, noLabel},
		"another job's": {other, `names the job "example.other", not "zhuravel.magnum"`},
	} {
		t.Run(name, func(t *testing.T) {
			f := &execx.Fake{Rules: okRules()}
			asked := false
			err := Reload(context.Background(), f, 501, testLabel, tc.path, func(context.Context) error { asked = true; return nil })
			if !errors.Is(err, ErrNotReloaded) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want ErrNotReloaded naming %s", err, tc.want)
			}
			// The caller says the job was not reloaded; the error says why, once.
			if strings.Contains(err.Error(), ErrNotReloaded.Error()) {
				t.Fatalf("err = %q repeats %q", err, ErrNotReloaded)
			}
			if len(f.Calls) != 0 || asked {
				t.Fatalf("launchctl ran (%q) or the guard was asked (%v) for a plist it cannot load", argvs(f), asked)
			}
		})
	}
}

// The guard runs after the plist was read and checked and right before the
// bootout, with no launchctl call between: its "no" stops the reload with
// nothing changed and the guard's reason in the error.
func TestReloadAsksItsGuardRightBeforeTheBootout(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	if err := os.WriteFile(path, testPlist(), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &execx.Fake{Rules: okRules()}
	callsAtGuard := -1
	if err := reload(context.Background(), f, 501, testLabel, path, func(context.Context) error {
		callsAtGuard = len(f.Calls)
		return nil
	}, newClock().timing()); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if calls := argvs(f); callsAtGuard != 0 || calls[0] != "launchctl bootout gui/501/zhuravel.magnum" {
		t.Fatalf("guard asked after %d calls; calls %q, want the bootout first after it", callsAtGuard, calls)
	}
	no := errors.New("a daemon runs now")
	f = &execx.Fake{Rules: okRules()}
	err := reload(context.Background(), f, 501, testLabel, path, func(context.Context) error { return no }, newClock().timing())
	if !errors.Is(err, ErrNotReloaded) || !errors.Is(err, no) || len(f.Calls) != 0 {
		t.Fatalf("err = %v after %q, want ErrNotReloaded and the guard's reason, no launchctl call", err, argvs(f))
	}
}

// A reload shares Install's bootstrap: the transient EIO is retried, any
// other failure is returned at once.
func TestReloadRetriesBootstrapOnEIOAndReportsOtherFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	if err := os.WriteFile(path, testPlist(), 0o644); err != nil {
		t.Fatal(err)
	}
	var n int
	f := &execx.Fake{Rules: okRules(eioThenOK(1, &n))}
	if err := reload(context.Background(), f, 501, testLabel, path, nil, newClock().timing()); err != nil {
		t.Fatalf("reload after one EIO: %v", err)
	}
	if got := len(f.CallsWithPrefix("launchctl", "bootstrap")); got != 2 {
		t.Fatalf("bootstrap attempts = %d, want 2", got)
	}
	f = &execx.Fake{Rules: okRules(execx.Rule{Prefix: []string{"launchctl", "bootstrap"},
		Result: execx.Result{Code: 37, Stderr: []byte("Bootstrap failed: 37: Operation already in progress")}})}
	err := reload(context.Background(), f, 501, testLabel, path, nil, newClock().timing())
	boots := len(f.CallsWithPrefix("launchctl", "bootstrap"))
	if _, ok := errors.AsType[*execx.ExitError](err); !ok || boots != 1 || errors.Is(err, ErrNotReloaded) {
		t.Fatalf("err = %v after %d bootstraps, want the ExitError after one", err, boots)
	}
}

// Ensure loads a job launchd does not know: the plist written, then enable
// and bootstrap (with Install's retry of the transient EIO), never a
// bootout.
func TestEnsureLoadsAJobLaunchdDoesNotKnow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "LaunchAgents", testLabel+".plist")
	var n int
	f := &execx.Fake{Rules: okRules(eioThenOK(1, &n))}
	did, err := ensure(context.Background(), f, 501, path, testPlist(), newClock().timing())
	if err != nil {
		t.Fatal(err)
	}
	if did != (Ensured{Wrote: true, Loaded: true}) {
		t.Fatalf("Ensure did %+v, want the plist written and the job loaded", did)
	}
	want := []string{"launchctl print gui/501/zhuravel.magnum", "launchctl enable gui/501/zhuravel.magnum",
		"launchctl bootstrap gui/501 " + path, "launchctl bootstrap gui/501 " + path}
	if got := argvs(f); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(testPlist()) {
		t.Fatalf("plist on disk = %q, %v", got, err)
	}
}

// Ensure never unloads a job that runs: with the same plist it does nothing
// but look; with another it writes the file and leaves the job as it runs,
// saying so (Stale), so what the job runs is never restarted.
func TestEnsureNeverUnloadsAJobThatRuns(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	running := execx.Rule{Prefix: []string{"launchctl", "print", "gui/501/" + testLabel}, Result: execx.Result{Stdout: []byte(statusRunning)}}
	if err := os.WriteFile(path, testPlist(), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &execx.Fake{Rules: okRules(running)}
	did, err := ensure(context.Background(), f, 501, path, testPlist(), newClock().timing())
	if err != nil || did != (Ensured{}) || !reflect.DeepEqual(argvs(f), []string{"launchctl print gui/501/zhuravel.magnum"}) {
		t.Fatalf("Ensure of a running job with its own plist = %+v, %v after %q; want nothing done but the look", did, err, argvs(f))
	}
	other := Plist(Options{Label: testLabel, ProgramArguments: []string{"/bin/echo", "new"}})
	f = &execx.Fake{Rules: okRules(running)}
	did, err = ensure(context.Background(), f, 501, path, other, newClock().timing())
	if err != nil || did != (Ensured{Wrote: true, Stale: true}) || !reflect.DeepEqual(argvs(f), []string{"launchctl print gui/501/zhuravel.magnum"}) {
		t.Fatalf("Ensure of a running job with a new plist = %+v, %v after %q; want the file written, the job left running", did, err, argvs(f))
	}
	if got, _ := os.ReadFile(path); string(got) != string(other) {
		t.Fatalf("plist on disk = %q, want the new one", got)
	}
}

// A job whose state launchd cannot report is not loaded: Ensure returns the
// error with the plist written and no bootstrap.
func TestEnsureLoadsNothingWhenLaunchdCannotSay(t *testing.T) {
	path := filepath.Join(t.TempDir(), testLabel+".plist")
	f := &execx.Fake{Rules: okRules(execx.Rule{Prefix: []string{"launchctl", "print", "gui/501/" + testLabel},
		Result: execx.Result{Code: 1, Stderr: []byte("launchctl: something else")}})}
	did, err := ensure(context.Background(), f, 501, path, testPlist(), newClock().timing())
	if err == nil || did.Loaded || len(f.CallsWithPrefix("launchctl", "bootstrap")) != 0 {
		t.Fatalf("Ensure = %+v, %v after %q; want an error and no bootstrap", did, err, argvs(f))
	}
}
