package execx

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestRealRunsAndTimesOut(t *testing.T) {
	r := &Real{}
	res, err := r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "echo hi; echo err >&2"}})
	if err != nil || res.Out() != "hi" || strings.TrimSpace(string(res.Stderr)) != "err" {
		t.Fatalf("unexpected: %v %q %q", err, res.Out(), res.Stderr)
	}
	_, err = r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "exit 3"}})
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 3 {
		t.Fatalf("want ExitError code 3, got %v", err)
	}
	_, err = r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "sleep 5"}, Timeout: 100 * time.Millisecond})
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want deadline, got %v", err)
	}
}

func TestRealMissingDir(t *testing.T) {
	r := &Real{}
	dir := filepath.Join(t.TempDir(), "gone")
	res, err := r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "true"}, Dir: dir})
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "working directory") || res.Code != -1 {
		t.Fatalf("want a working-directory error and code -1, got %v (code %d)", err, res.Code)
	}
	if _, ok := errors.AsType[*ExitError](err); ok {
		t.Fatalf("a missing dir is not an exit error: %v", err)
	}
}

func TestEnvOverlayBlanks(t *testing.T) {
	r := &Real{BaseEnv: []string{"PATH=/usr/bin:/bin", "KEEP=1", "DROP=secret"}}
	res, err := r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", `printf '%s|%s|%s' "$KEEP" "${DROP-unset}" "$NEW"`}, Env: map[string]string{"DROP": "", "NEW": "n"}})
	if err != nil || res.Out() != "1||n" {
		t.Fatalf("got %q %v", res.Out(), err)
	}
}

func TestEnvUnset(t *testing.T) {
	r := &Real{BaseEnv: []string{"PATH=/usr/bin:/bin", "GIT_DIR=/elsewhere", "GIT_WORK_TREE=/w", "KEEP=1"}}
	res, err := r.Run(context.Background(), Cmd{Name: "sh",
		Args:  []string{"-c", `printf '%s|%s|%s' "${GIT_DIR-unset}" "${GIT_WORK_TREE-unset}" "$KEEP"`},
		Env:   map[string]string{"GIT_WORK_TREE": "kept"},
		Unset: []string{"GIT_DIR", "GIT_WORK_TREE"}})
	if err != nil || res.Out() != "unset|kept|1" {
		t.Fatalf("got %q %v", res.Out(), err)
	}
}

func TestRedact(t *testing.T) {
	cases := []struct{ in, leak, keep string }{
		{"token ghs_abcDEF123_x here", "ghs_abc", "token"},
		{"and gho_zzz", "gho_zzz", "and"},
		{"refresh ghr_abcdef123456", "ghr_abc", "refresh"},
		{"Authorization: Bearer eyJhbGciOi.eyJpYXQiOjE.c2lnbmF0dXJl", "eyJhbGciOi", "Authorization: <redacted>"},
		{"-H Authorization: Bearer opaqueTOKEN123", "opaqueTOKEN123", "Authorization: <redacted>"},
		{"authorization: token opaqueTOKEN123", "opaqueTOKEN123", "authorization: <redacted>"},
		{"Authorization: Basic dXNlcjpodW50ZXIy", "dXNlcjpodW50ZXIy", "Authorization: <redacted>"},
		{"key -----BEGIN RSA PRIVATE KEY-----\nMIIEsecretbody\n-----END RSA PRIVATE KEY----- tail", "MIIEsecretbody", "tail"},
		{"key=-----BEGIN PRIVATE KEY-----\\nMIIEescaped\\n-----END PRIVATE KEY-----", "MIIEescaped", "key="},
		{"cut -----BEGIN EC PRIVATE KEY-----\nMIIEtruncat", "MIIEtruncat", "cut"},
	}
	for _, tc := range cases {
		out := Redact(tc.in)
		if strings.Contains(out, tc.leak) || !strings.Contains(out, tc.keep) || !strings.Contains(out, "<redacted>") {
			t.Errorf("Redact(%q) = %q", tc.in, out)
		}
	}
}

// Every error path renders the command redacted: a missing dir, a failed
// start, a timeout and a non-zero exit, plus the transcript line.
func TestRunErrorsRedactArgv(t *testing.T) {
	const secret = "ghs_0123456789abcdefghij"
	var log logBuf
	r := &Real{Log: &log}
	header := "Authorization: Bearer " + secret
	cases := []struct {
		name string
		cmd  Cmd
		is   error
	}{
		{"missing dir", Cmd{Name: "sh", Args: []string{"-c", "true", header}, Dir: filepath.Join(t.TempDir(), "gone")}, fs.ErrNotExist},
		{"start failure", Cmd{Name: filepath.Join(t.TempDir(), "no-such-binary"), Args: []string{header}}, fs.ErrNotExist},
		{"timeout", Cmd{Name: "sh", Args: []string{"-c", "sleep 5", "x", secret}, Timeout: 100 * time.Millisecond}, context.DeadlineExceeded},
		{"exit", Cmd{Name: "sh", Args: []string{"-c", "exit 4", "x", secret}}, nil},
	}
	for _, tc := range cases {
		_, err := r.Run(context.Background(), tc.cmd)
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Errorf("%s: error leaks or is nil: %v", tc.name, err)
		}
		if tc.is != nil && !errors.Is(err, tc.is) {
			t.Errorf("%s: want errors.Is %v, got %v", tc.name, tc.is, err)
		}
		var re *RunError
		var ee *ExitError
		if tc.is != nil && !errors.As(err, &re) || tc.is == nil && !errors.As(err, &ee) {
			t.Errorf("%s: wrong error type %T", tc.name, err)
		}
	}
	if strings.Contains(log.String(), secret) || strings.Count(log.String(), "<redacted>") < len(cases) {
		t.Fatalf("transcript leaks or is incomplete:\n%s", log.String())
	}
}

func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"":              "''",
		"plain-arg_1":   "plain-arg_1",
		"a b":           "'a b'",
		"it's":          `'it'\''s'`,
		"a;rm -rf x":    "'a;rm -rf x'",
		"refs/magnum/*": "'refs/magnum/*'",
		"$HOME":         "'$HOME'",
		"x=y,z:1@2%3+":  "x=y,z:1@2%3+",
	}
	for in, want := range cases {
		if got := ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %s, want %s", in, got, want)
		}
	}
	if got := (Cmd{Name: "git", Args: []string{"log", "a b", ""}}).String(); got != "git log 'a b' ''" {
		t.Fatalf("Cmd.String() = %s", got)
	}
}

// The values an `env K=V …` argument carries are nobody's to read: a pool's
// env can hold a key no pattern knows. Every text of the command names the
// variables alone; ShellLine, which a shell runs, keeps the values.
func TestACommandsTextNamesItsVariablesWithoutTheirValues(t *testing.T) {
	c := Cmd{Name: "mise", Args: []string{"-C", "/s", "exec", "--", "env", "API_KEY=hunter two", "EMPTY=", "PORT=3001", "/bin/sh", "-c", "A=1 bin/x"}}
	const want = "mise -C /s exec -- env API_KEY=<redacted> EMPTY=<redacted> PORT=<redacted> /bin/sh -c 'A=1 bin/x'"
	for name, got := range map[string]string{
		"String":    c.String(),
		"ExitError": (&ExitError{Cmd: c, Code: 1}).Error(),
		"RunError":  (&RunError{Cmd: c, Err: exec.ErrNotFound}).Error(),
	} {
		if !strings.HasPrefix(got, want) {
			t.Errorf("%s = %s, want %s", name, got, want)
		}
	}
	if got := c.ShellLine(); got != "mise -C /s exec -- env 'API_KEY=hunter two' EMPTY= PORT=3001 /bin/sh -c 'A=1 bin/x'" {
		t.Errorf("ShellLine = %s", got)
	}

	for args, want := range map[string]string{
		"A-B=x a.b=x true":                      "A-B=<redacted> a.b=<redacted> true",
		"--unset NAME K=x true":                 "--unset NAME K=<redacted> true",
		"--chdir /d K=x true":                   "--chdir /d K=<redacted> true",
		"--unset=NAME --chdir=/d K=x true":      "--unset=NAME --chdir=/d K=<redacted> true",
		"-a NAME K=x true":                      "-a NAME K=<redacted> true",
		"--argv0 NAME K=x true":                 "--argv0 NAME K=<redacted> true",
		"--split-string true K=x":               "--split-string true K=<redacted>",
		"--split-string K=x true":               "--split-string K=<redacted> true",
		"-S K=x true":                           "-S K=<redacted> true",
		"-SK=x true":                            "-SK=<redacted> true",
		"--split-string=K=x true":               "--split-string=<redacted> true",
		"-i -- K=x bin/rspec --format=progress": "-i -- K=<redacted> bin/rspec --format=progress",
	} {
		if got := (Cmd{Name: "env", Args: strings.Fields(args)}).String(); got != "env "+want {
			t.Errorf("env %s = %s, want env %s", args, got, want)
		}
	}
	if got := (Cmd{Name: "env", Args: []string{"-S", "A=1 KEY=x cmd"}}).String(); got != "env -S A=<redacted>" {
		t.Errorf("a split string = %s", got)
	}

	log := &logBuf{}
	r := &Real{Log: log}
	_, _ = r.Run(context.Background(), Cmd{Name: "/usr/bin/env", Args: []string{"-i", "-u", "X", "API_KEY=hunter2", "/usr/bin/false"}})
	_, _ = r.Run(context.Background(), Cmd{Name: "env", Args: []string{"API_KEY=hunter2", "true"}, Dir: "/nonexistent-dir"})
	if got := log.String(); strings.Contains(got, "hunter2") || strings.Count(got, "API_KEY=<redacted>") != 2 {
		t.Errorf("log = %s", got)
	}
	// A word that only looks like a variable is an argument elsewhere.
	if got := (Cmd{Name: "gh", Args: []string{"api", "-f", "state=open"}}).String(); got != "gh api -f state=open" {
		t.Errorf("no env: %s", got)
	}
}

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Printf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", args...)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestFakeAndDryRun(t *testing.T) {
	f := &Fake{Rules: []Rule{{Prefix: []string{"git", "fetch"}, Result: Result{Stdout: []byte("ok")}}}}
	res, err := f.Run(context.Background(), Cmd{Name: "git", Args: []string{"fetch", "origin"}})
	if err != nil || res.Out() != "ok" {
		t.Fatal(err)
	}
	if _, err := f.Run(context.Background(), Cmd{Name: "git", Args: []string{"push"}}); err == nil {
		t.Fatal("unmatched command must fail")
	}
	d := &DryRun{Inner: f}
	if _, err := d.Run(context.Background(), Cmd{Name: "git", Args: []string{"push"}, Mutates: true}); err != nil {
		t.Fatal(err)
	}
	if len(d.Planned) != 1 || len(f.CallsWithPrefix("git", "fetch")) != 1 {
		t.Fatalf("planned=%d calls=%d", len(d.Planned), len(f.Calls))
	}
}

// levelBuf records each transcript line with its level.
type levelBuf struct {
	mu    sync.Mutex
	lines []string
}

func (l *levelBuf) Printf(format string, args ...any) { l.Logf(slog.LevelInfo, format, args...) }

func (l *levelBuf) Logf(level slog.Level, format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, level.String()+" "+fmt.Sprintf(format, args...))
}

// Successful commands are routine (87% of the daemon log): debug. Failures
// stay visible at warn with the command line redacted.
func TestRunLogsSuccessAtDebugAndFailureAtWarn(t *testing.T) {
	const secret = "ghs_0123456789abcdefghij"
	var log levelBuf
	r := &Real{Log: &log}
	if _, err := r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "true", "x", secret}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "exit 3", "x", secret}}); err == nil {
		t.Fatal("exit 3 must fail")
	}
	if _, err := r.Run(context.Background(), Cmd{Name: "sh", Dir: filepath.Join(t.TempDir(), "gone")}); err == nil {
		t.Fatal("a missing dir must fail")
	}
	if len(log.lines) != 3 {
		t.Fatalf("lines = %q", log.lines)
	}
	for i, want := range []string{"DEBUG exec sh -c true", "WARN exec sh -c 'exit 3'", "WARN exec sh dir="} {
		if !strings.HasPrefix(log.lines[i], want) {
			t.Errorf("line %d = %q, want prefix %q", i, log.lines[i], want)
		}
		if strings.Contains(log.lines[i], secret) {
			t.Errorf("line %d leaks the token: %q", i, log.lines[i])
		}
	}
}

// A probe's non-zero exit is an expected answer and logs at Debug; a plain
// command's failure still warns.
func TestProbeFailureLogsAtDebug(t *testing.T) {
	for _, tc := range []struct {
		probe bool
		want  slog.Level
	}{{true, slog.LevelDebug}, {false, slog.LevelWarn}} {
		var got []slog.Level
		r := &Real{Log: levelRecorder(func(l slog.Level) { got = append(got, l) })}
		_, err := r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "exit 2"}, Probe: tc.probe})
		if err == nil {
			t.Fatal("exit 2 must be an error")
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Fatalf("probe=%v: levels %v, want [%v]", tc.probe, got, tc.want)
		}
	}
}

// An exit that Expected takes for an answer logs at Debug; any other exit
// of the same command still warns (gh api exits 1 for a 404 and a 500
// alike, git config --get exits 1 for a key not set and 3 for a broken file).
func TestExpectedExitLogsAtDebug(t *testing.T) {
	for _, tc := range []struct {
		code string
		want slog.Level
	}{{"1", slog.LevelDebug}, {"3", slog.LevelWarn}} {
		var got []slog.Level
		r := &Real{Log: levelRecorder(func(l slog.Level) { got = append(got, l) })}
		answer := func(res Result) bool { return res.Code == 1 }
		_, err := r.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "exit " + tc.code}, Expected: answer})
		if err == nil {
			t.Fatalf("exit %s must be an error", tc.code)
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Fatalf("exit %s: levels %v, want [%v]", tc.code, got, tc.want)
		}
	}
}

type levelRecorder func(slog.Level)

func (f levelRecorder) Printf(string, ...any)                 { f(slog.LevelInfo) }
func (f levelRecorder) Logf(l slog.Level, _ string, _ ...any) { f(l) }

// A Quiet command's caller reports its failures itself (the memory probe
// warns once per cause): Real logs every outcome of it at Debug, a timeout
// and a failed start included, which Probe alone still warns about.
func TestAQuietCommandLogsEveryFailureAtDebug(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		name string
		cmd  Cmd
	}{
		{"exit", Cmd{Name: "sh", Args: []string{"-c", "echo nope >&2; exit 1"}}},
		{"timeout", Cmd{Name: "sh", Args: []string{"-c", "sleep 5"}, Timeout: 50 * time.Millisecond}},
		{"start", Cmd{Name: missing}},
		{"dir", Cmd{Name: "sh", Args: []string{"-c", "true"}, Dir: missing}},
	} {
		for _, quiet := range []bool{true, false} {
			var got []slog.Level
			r := &Real{Log: levelRecorder(func(l slog.Level) { got = append(got, l) })}
			c := tc.cmd
			c.Probe, c.Quiet = true, quiet
			if _, err := r.Run(context.Background(), c); err == nil {
				t.Fatalf("%s must fail", tc.name)
			}
			want := slog.LevelDebug
			if !quiet && tc.name != "exit" {
				want = slog.LevelWarn // Probe demotes a non-zero exit only
			}
			if len(got) != 1 || got[0] != want {
				t.Errorf("%s quiet=%v: levels %v, want [%v]", tc.name, quiet, got, want)
			}
		}
	}
}

// A process a signal ended reports the signal (Result.Signal), as the wait
// status tells it: its exit code is -1 then, never 128 plus the signal.
func TestARunASignalEndedReportsTheSignal(t *testing.T) {
	res, err := (&Real{}).Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "kill -SEGV $$"}})
	if err == nil || res.Signal != syscall.SIGSEGV || res.Code != -1 {
		t.Fatalf("Run = %+v, %v; want the SIGSEGV that ended it, its code -1", res, err)
	}
	if res, _ := (&Real{}).Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "exit 3"}}); res.Signal != 0 || res.Code != 3 {
		t.Fatalf("Run = %+v; want exit 3 and no signal", res)
	}
}
