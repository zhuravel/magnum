package factory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// signInCheckScript writes an executable /bin/sh script body into a
// temporary folder and returns its absolute path.
func signInCheckScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "qa-sign-in")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// The check mode of the sign-in command (magnum doctor): the same command as
// the walk's, with --check as its last argument, and the env's URL and name
// in its environment, but no browser: MAGNUM_STAGING_CDP is not set, and the
// daemon's own values of the three names never reach it. It gets no
// standard input, and the variables the factory strips from every command
// (an identity's key) are stripped here too.
func TestTheSignInCheckAppendsCheckAndGetsNoBrowser(t *testing.T) {
	t.Setenv("MAGNUM_STAGING_CDP", "ws://stale-browser")
	t.Setenv("MAGNUM_STAGING_URL", "https://stale.example.com")
	t.Setenv("MAGNUM_STAGING_ENV", "stale")
	t.Setenv("MAGNUM_TEST_IDENTITY_KEY", "not-for-the-check")
	t.Setenv("MAGNUM_TEST_KEPT", "kept")
	dump := filepath.Join(t.TempDir(), "dump")
	script := signInCheckScript(t, `out=$1
{
  for a in "$@"; do echo "arg=$a"; done
  echo "url=${MAGNUM_STAGING_URL-unset}"
  echo "env=${MAGNUM_STAGING_ENV-unset}"
  echo "cdp=${MAGNUM_STAGING_CDP-unset}"
  echo "key=${MAGNUM_TEST_IDENTITY_KEY-unset}"
  echo "kept=${MAGNUM_TEST_KEPT-unset}"
  if read -r line; then echo "stdin=data"; else echo "stdin=eof"; fi
} > "$out"
echo "keychain entry is there"
`)
	cfg := &config.Config{Identities: []config.Identity{{Name: "bot", PrivateKeyEnv: "MAGNUM_TEST_IDENTITY_KEY"}}}
	sign := append(make([]string, 0, 8), script, dump, "--staff") // room to spare: an append in place would show in sign[:4]
	env := config.FactoryStaging{Name: "void", URL: "https://void.example.com", QA: "qa-skill", SignIn: sign}

	exit, line, err := CheckSignIn(t.Context(), cfg, env)
	if err != nil || exit != 0 || line != "keychain entry is there" {
		t.Fatalf("CheckSignIn = %d, %q, %v; want 0, the program's first line, nil", exit, line, err)
	}
	got, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	want := "arg=" + dump + "\narg=--staff\narg=--check\n" +
		"url=https://void.example.com\nenv=void\ncdp=unset\nkey=unset\nkept=kept\nstdin=eof\n"
	if string(got) != want {
		t.Fatalf("the program saw:\n%s\nwant:\n%s", got, want)
	}
	if len(env.SignIn) != 3 || sign[:4][3] != "" {
		t.Fatalf("the env's sign_in was changed: %v, its spare room holds %q", env.SignIn, sign[:4][3])
	}
}

// A program that does not sign in answers with its exit status and its first
// line; a program that is missing, not absolute or not executable is an error
// whose words name no path.
func TestTheSignInCheckReportsTheExitStatusAndNamesNoPath(t *testing.T) {
	cfg := &config.Config{}
	env := config.FactoryStaging{Name: "bastion", URL: "https://bastion.example.com", QA: "qa"}

	env.SignIn = []string{signInCheckScript(t, "echo 'no keychain entry talkable-qa-bastion-staff' >&2\necho '' \necho 'no keychain entry talkable-qa-bastion-staff'\necho 'second line'\nexit 1\n")}
	exit, line, err := CheckSignIn(t.Context(), cfg, env)
	if err != nil || exit != 1 || line != "no keychain entry talkable-qa-bastion-staff" {
		t.Fatalf("a failing check = %d, %q, %v; want 1, its first non-empty stdout line (not its stderr), nil", exit, line, err)
	}

	for name, argv := range map[string][]string{
		"a program that is not there":    {filepath.Join(t.TempDir(), "missing-program")},
		"a program that is not a file":   {t.TempDir()},
		"a program that is not absolute": {"sign-in"},
		"no program":                     nil,
	} {
		env.SignIn = argv
		exit, line, err := CheckSignIn(t.Context(), cfg, env)
		if err == nil || !strings.Contains(err.Error(), "did not start") || exit != 0 || line != "" {
			t.Fatalf("%s: CheckSignIn = %d, %q, %v; want an error that says it did not start", name, exit, line, err)
		}
		for _, p := range argv {
			if strings.Contains(err.Error(), p) {
				t.Fatalf("%s: the error %q names the program's path", name, err)
			}
		}
	}
}

// The check is bounded: past its cap the program's process group is killed
// (a child it started too), and the answer says so.
func TestTheSignInCheckKillsAProgramThatRunsPastItsCap(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	script := signInCheckScript(t, "sleep 300 &\necho $! > \"$1\"\nwait\n")
	env := config.FactoryStaging{Name: "void", URL: "https://void.example.com", QA: "qa", SignIn: []string{script, pidFile}}

	start := time.Now()
	// The cap leaves the shell time to start its child on a loaded machine
	// (under -race, beside another gate): the pid file is written first.
	exit, line, err := checkSignIn(t.Context(), &config.Config{}, env, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "ran past 2s and was stopped") || exit != 0 || line != "" {
		t.Fatalf("checkSignIn = %d, %q, %v; want an error that says it ran past its cap and was stopped", exit, line, err)
	}
	if strings.Contains(err.Error(), script) {
		t.Fatalf("the error %q names the program's path", err)
	}
	if took := time.Since(start); took > 6*time.Second {
		t.Fatalf("the check took %s past a 2s cap", took)
	}
	raw, rerr := os.ReadFile(pidFile)
	if rerr != nil {
		t.Fatal(rerr)
	}
	pid, perr := strconv.Atoi(strings.TrimSpace(string(raw)))
	if perr != nil {
		t.Fatalf("pid file %q: %v", raw, perr)
	}
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			break
		}
		if time.Now().After(end) {
			syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("the child of the program (pid %d) still runs after the cap", pid)
		}
	}
	if signInCheckCap != 10*time.Second {
		t.Fatalf("the check's cap is %s, want 10s", signInCheckCap)
	}
}

// The first line of the check's output is what doctor shows: trimmed,
// stripped of control characters, run through the redactor, clipped to 200
// characters, and read from a bounded part of the output, so a program that
// prints a great deal still ends.
func TestTheSignInCheckReturnsAClippedRedactedFirstLine(t *testing.T) {
	env := config.FactoryStaging{Name: "void", URL: "https://void.example.com", QA: "qa"}
	cfg := &config.Config{}

	env.SignIn = []string{signInCheckScript(t, "printf '  \\033[31mmissing\\033[0m entry\\t'; printf 'ghp_abcdefghijklmnop0123456789 more\\n'; echo 'second'\n")}
	_, line, err := CheckSignIn(t.Context(), cfg, env)
	if err != nil || line != "[31mmissing[0m entry <redacted> more" {
		t.Fatalf("a line with control characters and a token = %q, %v; want them cleaned", line, err)
	}
	if strings.ContainsFunc(line, func(r rune) bool { return r < ' ' || r == 0x7f }) || strings.Contains(line, "ghp_") {
		t.Fatalf("the line %q keeps a control character or a token", line)
	}

	env.SignIn = []string{signInCheckScript(t, "i=0\nwhile [ $i -lt 400 ]; do printf 'é'; i=$((i+1)); done\necho\nhead -c 300000 /dev/zero | tr '\\0' 'x'\n")}
	_, line, err = CheckSignIn(t.Context(), cfg, env)
	if err != nil || len([]rune(line)) != 200 || !strings.HasSuffix(line, "…") || !strings.HasPrefix(line, "éé") {
		t.Fatalf("a 400-character line = %d characters %q, %v; want 200, ending in an ellipsis", len([]rune(line)), line, err)
	}

	env.SignIn = []string{signInCheckScript(t, "head -c 300000 /dev/zero | tr '\\0' 'x'\nexit 2\n")}
	exit, line, err := CheckSignIn(t.Context(), cfg, env)
	if err != nil || exit != 2 || len([]rune(line)) != 200 {
		t.Fatalf("a program that prints 300 KB with no newline = %d, %d characters, %v; want its exit status and 200 characters", exit, len([]rune(line)), err)
	}

	env.SignIn = []string{signInCheckScript(t, "exit 0\n")}
	exit, line, err = CheckSignIn(t.Context(), cfg, env)
	if err != nil || exit != 0 || line != "" {
		t.Fatalf("a quiet program = %d, %q, %v; want 0 and no line", exit, line, err)
	}
}

// A check the factory's own context ends is stopped at once, whatever its
// cap, and says it was stopped, not that it ran past its cap.
func TestTheSignInCheckStopsWithItsContext(t *testing.T) {
	script := signInCheckScript(t, "sleep 300\n")
	env := config.FactoryStaging{Name: "void", URL: "https://void.example.com", QA: "qa", SignIn: []string{script}}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	_, _, err := CheckSignIn(ctx, &config.Config{}, env)
	if err == nil || !strings.Contains(err.Error(), "stopped") || strings.Contains(err.Error(), "ran past") {
		t.Fatalf("a canceled check: %v; want an error that says it was stopped", err)
	}
}
