package rexterm

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// noRex is a PATH with no rex on it.
func noRex(name string) (string, error) {
	return "", errors.New("exec: \"" + name + "\": executable file not found in $PATH")
}

// macBundle makes Rex for Mac's server CLI under a home of the test's, with
// mode, and returns the home and the CLI's path.
func macBundle(t *testing.T, mode os.FileMode) (home, cli string) {
	t.Helper()
	home = t.TempDir()
	cli = filepath.Join(home, MacCLI)
	if err := os.MkdirAll(filepath.Dir(cli), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, []byte("#!/bin/sh\n"), mode); err != nil {
		t.Fatal(err)
	}
	return home, cli
}

// A configured binary is the one magnum runs, by its path or its name on
// PATH, and a missing one is an error, never Rex for Mac's CLI instead.
func TestFindCLITakesTheConfiguredBinaryAlone(t *testing.T) {
	home, _ := macBundle(t, 0o755)
	var asked []string
	look := func(name string) (string, error) {
		asked = append(asked, name)
		if name == "rex-beta" {
			return "/opt/rex/bin/rex-beta", nil
		}
		return noRex(name)
	}
	got, err := findCLI("rex-beta", home, "darwin", look)
	if err != nil || got != "/opt/rex/bin/rex-beta" {
		t.Errorf("findCLI(rex-beta) = %q, %v; want the configured binary on PATH", got, err)
	}
	got, err = findCLI("/opt/rex/bin/rex-nightly", home, "darwin", look)
	if err == nil || !strings.Contains(err.Error(), "/opt/rex/bin/rex-nightly") {
		t.Errorf("findCLI of a configured binary that is missing = %q, %v; want an error naming it, not Rex for Mac's CLI", got, err)
	}
	if want := []string{"rex-beta", "/opt/rex/bin/rex-nightly"}; !slices.Equal(asked, want) {
		t.Errorf("looked up %q, want %q", asked, want)
	}
}

// With no binary configured, rex on PATH comes first; on macOS the CLI in
// Rex for Mac's server bundle (not on PATH) is the one when PATH has none.
func TestFindCLITakesRexOnPathFirstThenRexForMacsBundle(t *testing.T) {
	home, bundle := macBundle(t, 0o755)
	onPath := func(name string) (string, error) {
		if name == "rex" {
			return "/usr/local/bin/rex", nil
		}
		return noRex(name)
	}
	if got, err := findCLI("", home, "darwin", onPath); err != nil || got != "/usr/local/bin/rex" {
		t.Errorf("findCLI with rex on PATH = %q, %v; want PATH's rex before the bundle's", got, err)
	}
	if got, err := findCLI("", home, "darwin", noRex); err != nil || got != bundle {
		t.Errorf("findCLI on macOS with no rex on PATH = %q, %v; want the bundle's CLI %q", got, err, bundle)
	}
	got, err := findCLI("", home, "linux", noRex)
	if err == nil {
		t.Errorf("findCLI on Linux with no rex on PATH = %q; want an error (no bundle there)", got)
	} else if !strings.Contains(err.Error(), "rex") {
		t.Errorf("findCLI's error %q does not name what it looked for", err)
	}
	got, err = findCLI("", t.TempDir(), "darwin", noRex)
	if err == nil || !strings.Contains(err.Error(), "PATH") || !strings.Contains(err.Error(), MacCLI) {
		t.Errorf("findCLI on macOS with neither = %q, %v; want an error naming PATH and the bundle's path", got, err)
	}
}

// Only an executable regular file in the bundle counts.
func TestFindCLIRefusesABundleCLIThatCannotRun(t *testing.T) {
	home, _ := macBundle(t, 0o644)
	if got, err := findCLI("", home, "darwin", noRex); err == nil {
		t.Errorf("findCLI of a bundle CLI that is not executable = %q; want an error", got)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, MacCLI), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := findCLI("", dir, "darwin", noRex); err == nil {
		t.Errorf("findCLI of a bundle CLI that is a directory = %q; want an error", got)
	}
}

func TestServerArgsRunMagnumsOwnServer(t *testing.T) {
	got := ServerArgs("/tmp/magnum/rex/server.sock", "/tmp/magnum/rex", "/tmp/magnum/rex/init.lua", 256)
	want := []string{"server", "run", "--listen", "unix:///tmp/magnum/rex/server.sock", "--state-dir", "/tmp/magnum/rex",
		"--config", "/tmp/magnum/rex/init.lua", "--max-windows", "256"}
	if !slices.Equal(got, want) {
		t.Errorf("ServerArgs = %q, want %q", got, want)
	}
}

// Methods is every API method the adapter calls, read from the package's
// own source: a quoted dotted name, or a terminal method the screen script
// calls by its short name. The block flavor is no method.
func TestMethodsAreEveryAPIMethodTheAdapterCalls(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	quoted := regexp.MustCompile(`"((?:session|block|com\.superlogical\.terminal)\.[a-z_]+)"`)
	short := regexp.MustCompile(`\bcall\("([a-z_]+)"`)
	used := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range quoted.FindAllStringSubmatch(string(src), -1) {
			if m[1] != shellFlavor {
				used[m[1]] = true
			}
		}
		for _, m := range short.FindAllStringSubmatch(string(src), -1) {
			used["com.superlogical.terminal."+m[1]] = true
		}
	}
	got := Methods()
	if !slices.IsSorted(got) {
		t.Errorf("Methods() = %q, not sorted", got)
	}
	for m := range used {
		if !slices.Contains(got, m) {
			t.Errorf("the adapter calls %s, which Methods() does not list", m)
		}
	}
	for _, m := range got {
		if !used[m] {
			t.Errorf("Methods() lists %s, which the adapter never calls", m)
		}
	}
	if len(got) != 17 {
		t.Errorf("Methods() has %d methods, want the 17 the adapter calls: %q", len(got), got)
	}
}

// rexVersion is `rex version` of Rex 1.0.1 (probed).
const rexVersion = "rex 1.0.1\ncommit: fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0\nbuilt: 2026-12-03T16:21:45Z\napi: revision 31 (supports 0 to 31)\n"

func TestParseVersionReadsRexVersion(t *testing.T) {
	got, err := ParseVersion([]byte(rexVersion))
	if err != nil || got != (Version{Version: "1.0.1", API: 31}) {
		t.Errorf("ParseVersion = %+v, %v; want 1.0.1 at API revision 31", got, err)
	}
	for name, out := range map[string]string{
		"no api line":     "rex 1.0.1\ncommit: fd6318a\n",
		"no version line": "commit: fd6318a\napi: revision 31 (supports 0 to 31)\n",
		"another program": "Error: unknown flag: --version\n",
		"an api of words": "rex 1.0.1\napi: revision thirty-one\n",
	} {
		if got, err := ParseVersion([]byte(out)); err == nil {
			t.Errorf("ParseVersion of %s = %+v; want an error", name, got)
		}
	}
}

func TestParseServerVersionReadsTheServersAnswer(t *testing.T) {
	out := `{"rex_version":"1.0.1","platform":"linux_arm64","commit":"fd6318a2a8b1aeb29f554dc25d55aaaa8febbdb0","built_at":"2026-12-03T16:21:45Z","dirty":false,"api_revision":31}`
	got, err := ParseServerVersion([]byte(out))
	if err != nil || got != (Version{Version: "1.0.1", API: 31}) {
		t.Errorf("ParseServerVersion = %+v, %v; want 1.0.1 at API revision 31", got, err)
	}
	for name, out := range map[string]string{
		"no version": `{"api_revision":31}`,
		"not JSON":   "Error: no server",
		"nothing":    "",
	} {
		if got, err := ParseServerVersion([]byte(out)); err == nil {
			t.Errorf("ParseServerVersion of %s = %+v; want an error", name, got)
		}
	}
}

// apiList is the shape of `rex api list` (probed, shortened): the server's
// methods, then the block methods, whose method is the second column. The
// indented line is a description that goes on, which names no method of its
// own (its first word is dotted).
const apiList = `METHOD                          DESCRIPTION
block.close                     Close a block and end the program running in it.
block.event                     Send an input event, such as a key press or a paste, to a block.
                                client.inspect lists the keys a client offers.
session.view                    Get the session's windows, their layouts, and the blocks in them.
target.resolve                  Look up sessions, windows, blocks, or clients by ID, label, or position.

Block methods:
CREATOR                      METHOD                                            DESCRIPTION
com.superlogical.fs          com.superlogical.fs.download_begin                Find files and directories to send.
com.superlogical.terminal    com.superlogical.terminal.blob_read               Read a result that was too large.
com.superlogical.terminal    com.superlogical.terminal.write                   Type text into the terminal.
`

func TestParseAPIListReadsBothTables(t *testing.T) {
	got := ParseAPIList([]byte(apiList))
	want := []string{"block.close", "block.event", "com.superlogical.fs.download_begin", "com.superlogical.terminal.blob_read",
		"com.superlogical.terminal.write", "session.view", "target.resolve"}
	if !slices.Equal(got, want) {
		t.Errorf("ParseAPIList = %q, want %q", got, want)
	}
	q := "session.view\nblock.close\nsession.view\ncom.superlogical.terminal.write\n"
	if got, want := ParseAPIList([]byte(q)), []string{"block.close", "com.superlogical.terminal.write", "session.view"}; !slices.Equal(got, want) {
		t.Errorf("ParseAPIList of one name per line = %q, want %q", got, want)
	}
	if got := ParseAPIList([]byte("Error: no server\n")); len(got) != 0 {
		t.Errorf("ParseAPIList of an error = %q, want none", got)
	}
}

func TestParseResumeRulesReadsConfigCheck(t *testing.T) {
	check := "generation: 2\npath: /tmp/magnum/rex/init.lua\nexists: yes\nbindings: 0\nremovals: 0\nmodes: 0\nactions: 0\nsettings: 1\nresume rules: %s\n"
	if n, err := ParseResumeRules([]byte(strings.Replace(check, "%s", "0", 1))); err != nil || n != 0 {
		t.Errorf("ParseResumeRules of none = %d, %v; want 0", n, err)
	}
	nine := strings.Replace(check, "%s", "9", 1) + "  claude (built in)\n    command: claude --resume <uuid>\n"
	if n, err := ParseResumeRules([]byte(nine)); err != nil || n != 9 {
		t.Errorf("ParseResumeRules of the built-in rules = %d, %v; want 9", n, err)
	}
	if n, err := ParseResumeRules([]byte("generation: 2\nbindings: 0\n")); err == nil {
		t.Errorf("ParseResumeRules with no resume rules line = %d; want an error", n)
	}
}

// EnvUnset names every REX_* variable and never says a value.
func TestEnvUnsetNamesEveryRexVariable(t *testing.T) {
	environ := []string{"HOME=/Users/alice", "REX_SERVER=unix:///tmp/other.sock", "PATH=/usr/bin", "REX_SESSION=work", "XREX_A=1", "REX_AUTOSTART=1"}
	got := EnvUnset(environ)
	if want := []string{"REX_SERVER", "REX_SESSION", "REX_AUTOSTART"}; !slices.Equal(got, want) {
		t.Errorf("EnvUnset = %q, want %q", got, want)
	}
	if e := env(environ); !slices.Equal(e, []string{"HOME=/Users/alice", "PATH=/usr/bin", "XREX_A=1", EnvAutostart + "=0"}) {
		t.Errorf("env = %q, want no REX_* of magnum's and autostart off", e)
	}
}
