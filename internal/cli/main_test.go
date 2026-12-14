package cli

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"slices"
	"sync"
	"syscall"
	"testing"
)

// TestMain keeps every test of the package away from the user's real magnum
// home, config and sockets: the variables config.Load, app.New and the
// command helpers read are cleared, and HOME points at an empty directory.
// testRealHomes are the user's real home directories, as HOME and the
// account name it before TestMain points HOME elsewhere: the tests of
// `magnum hooks` assert they write nothing under them.
var testRealHomes []string

// testOwnStart is the start the tests' screenStart gives the test binary's
// own process, and testScreenStarts the starts of the other pids a test
// says run (pid → start); any other pid has no process.
var (
	testOwnStart     = "Thu Dec 10 09:00:00 2026"
	testScreenStarts sync.Map
)

func TestMain(m *testing.M) {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		testRealHomes = append(testRealHomes, h)
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" && !slices.Contains(testRealHomes, u.HomeDir) {
		testRealHomes = append(testRealHomes, u.HomeDir)
	}
	home, err := os.MkdirTemp("", "magnum-cli-test-home-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// MAGNUM_REPORT_DIR and MAGNUM_PR_URL mark a review agent's pane, and
	// MAGNUM_STAGING_RESOLVE the staging resolver's, where the commands that
	// act for the operator refuse to run (refuseInAgentPane).
	for _, k := range []string{"MAGNUM_CONFIG", "MAGNUM_HOME", "MAGNUM_MYSQL_DSN", "MAGNUM_PICK_QUERY", "MAGNUM_BIN",
		"MAGNUM_REPORT_DIR", "MAGNUM_PR_URL", "MAGNUM_STAGING_RESOLVE", "MAGNUM_FACTORY_CALL",
		"CODEX_HOME", "CLAUDE_CONFIG_DIR", // `magnum hooks` and doctor: never the user's own agent homes
		"HERDR_SOCKET_PATH", "HERDR_BIN_PATH", "HERDR_PLUGIN_ID", "HERDR_PLUGIN_CONTEXT_JSON", "HERDR_ENV",
		// a screen's record names its pane from them (screens.PaneFromEnv)
		"HERDR_PANE_ID", "HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "REX_BLOCK", "REX_SERVER", "REX_SESSION",
		"MAGNUM_SCREEN_OPENED_BY",
		// a systemd unit's (supervisor.go): the tests pick the system themselves
		"MAGNUM_SUPERVISOR", "INVOCATION_ID"} {
		os.Unsetenv(k)
	}
	// The tests take macOS's paths (launchd, sysctl) on every host; a test
	// of the Linux ones sets daemonSys.GOOS itself.
	daemonSys.GOOS = func() string { return "darwin" }
	// A screen's record and goto read a process's start from the process
	// table: the tests' processes start when testScreenStarts says.
	screenStart = func(_ context.Context, pid int) (string, error) {
		if start, ok := testScreenStarts.Load(pid); ok {
			return start.(string), nil
		}
		if pid == os.Getpid() {
			return testOwnStart, nil
		}
		return "", syscall.ESRCH
	}
	os.Setenv("HOME", home)
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
