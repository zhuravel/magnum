package rexterm

// What magnum needs of its own Rex server besides the adapter: where the rex
// CLI is, how the server runs (its args and its config file), and the
// readers of what the CLI says of itself and of the server, for doctor
// (Rex 1.0.1, probed).

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// MacCLI is where Rex for Mac keeps its server's CLI, under the user's home.
// It is not on PATH, and its path has spaces.
const MacCLI = "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"

// MacSocket is where Rex for Mac's own server listens, under the user's
// home: the endpoint of the app's launchd agent (Rex for Mac 1.0, seen on
// the operator's Mac), in the server's state folder. That server is the
// operator's, never magnum's.
const MacSocket = "Library/Application Support/rex/server.sock"

// InitLua is the config file of magnum's own server: no resume rules, so the
// server never starts a program again by itself.
const InitLua = "rex.set(\"resume.defaults\", false)\n"

// SocketMax is the longest unix socket path the server binds: sun_path's 104
// bytes less the NUL.
const SocketMax = 103

// MinAPI is the oldest API revision the adapter speaks: Rex 1.0.1's.
const MinAPI = 31

// EnvAutostart is the variable that lets a rex call start a server when none
// runs. Every rex call of magnum's sets it to 0.
const EnvAutostart = "REX_AUTOSTART"

// FindCLI is the rex CLI magnum runs: configured (a path, or a name on PATH)
// when it is set, and then no other; else rex on PATH, and on macOS Rex for
// Mac's server CLI (MacCLI under home) when PATH has none and it is an
// executable file. The error names what was looked for.
func FindCLI(configured, home string) (string, error) {
	return findCLI(configured, home, runtime.GOOS, exec.LookPath)
}

func findCLI(configured, home, goos string, look func(string) (string, error)) (string, error) {
	if configured != "" {
		path, err := look(configured)
		if err != nil {
			return "", fmt.Errorf("rexterm: the configured rex CLI %s: %w", configured, err)
		}
		return path, nil
	}
	path, err := look("rex")
	if err == nil {
		return path, nil
	}
	if goos != "darwin" || home == "" {
		return "", fmt.Errorf("rexterm: no rex CLI: rex is not on PATH: %w", err)
	}
	bundle := filepath.Join(home, MacCLI)
	if st, serr := os.Stat(bundle); serr == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0 {
		return bundle, nil
	}
	return "", fmt.Errorf("rexterm: no rex CLI: rex is not on PATH, and Rex for Mac's server CLI is not an executable file at %s", bundle)
}

// ServerArgs are the rex args of magnum's own server: `server run` listening
// on socket, its state in stateDir, config its config file (InitLua), and at
// most maxWindows windows per session.
func ServerArgs(socket, stateDir, config string, maxWindows int) []string {
	return []string{"server", "run", "--listen", "unix://" + socket, "--state-dir", stateDir,
		"--config", config, "--max-windows", strconv.Itoa(maxWindows)}
}

// Methods are the API methods the adapter calls, sorted: the server's that
// it calls by name, and the terminal block's (screen.go's script calls
// size, format and blob_read by their short names).
func Methods() []string {
	m := []string{
		"block.close", "block.event",
		"session.attach", "session.close_window", "session.create", "session.destroy", "session.focus_block", "session.list", "session.list_blocks", "session.new_split",
		"session.new_window", "session.set_block_label", "session.view",
		methodBlobRead, "com.superlogical.terminal.format", methodProcess, methodStatus,
		"com.superlogical.terminal.size", methodTitle, methodWrite,
	}
	slices.Sort(m)
	return m
}

// Version is a Rex's version and the API revision it speaks.
type Version struct {
	Version string
	API     int
}

// ParseVersion reads `rex version`, the CLI's own: its "rex <version>" line
// and its "api: revision <n> (supports 0 to <n>)" line. Either missing is an
// error.
func ParseVersion(out []byte) (Version, error) {
	var v Version
	api := false
	for line := range strings.Lines(string(out)) {
		line = strings.TrimSpace(line)
		if f := strings.Fields(line); len(f) == 2 && f[0] == "rex" && v.Version == "" {
			v.Version = f[1]
		}
		if rest, ok := strings.CutPrefix(line, "api: revision "); ok && !api {
			n, err := strconv.Atoi(strings.Fields(rest + " ")[0])
			if err != nil {
				return Version{}, fmt.Errorf("rexterm: rex version: the api line %q: %w", line, err)
			}
			v.API, api = n, true
		}
	}
	switch {
	case v.Version == "":
		return Version{}, errors.New("rexterm: rex version: no \"rex <version>\" line")
	case !api:
		return Version{}, errors.New("rexterm: rex version: no \"api: revision\" line")
	}
	return v, nil
}

// ParseServerVersion reads the server's answer to `rex api call
// server.version` (JSON: rex_version, api_revision, platform, commit…). No
// version in it is an error.
func ParseServerVersion(out []byte) (Version, error) {
	var res struct {
		Version string `json:"rex_version"`
		API     int    `json:"api_revision"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return Version{}, fmt.Errorf("rexterm: server.version: %w", err)
	}
	if res.Version == "" {
		return Version{}, errors.New("rexterm: server.version: no rex_version in the answer")
	}
	return Version{Version: res.Version, API: res.API}, nil
}

// ParseAPIList reads the method names of `rex api list`, sorted and unique:
// the first column of the server's table, and the second of the "Block
// methods:" table (CREATOR, METHOD, DESCRIPTION); headers, blank lines and
// indented lines are skipped. A list of one name per line (-q) reads too.
func ParseAPIList(out []byte) []string {
	var names []string
	block := false
	for line := range strings.Lines(string(out)) {
		if strings.TrimSpace(line) == "Block methods:" {
			block = true
			continue
		}
		f := strings.Fields(line)
		if len(f) == 0 || line[0] == ' ' || line[0] == '\t' {
			continue
		}
		name := f[0]
		if block && len(f) > 1 {
			name = f[1]
		}
		if methodName(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// methodName reports whether s reads as an API method: dotted, lowercase
// letters, digits and underscores.
func methodName(s string) bool {
	return strings.Contains(s, ".") && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_.") == ""
}

// ParseResumeRules reads the number of resume rules `rex config check` says
// the config file has ("resume rules: <n>"); no such line is an error.
func ParseResumeRules(out []byte) (int, error) {
	for line := range strings.Lines(string(out)) {
		rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "resume rules:")
		if !ok {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(rest))
		if err != nil {
			return 0, fmt.Errorf("rexterm: rex config check: the line %q: %w", strings.TrimSpace(line), err)
		}
		return n, nil
	}
	return 0, errors.New("rexterm: rex config check: no \"resume rules:\" line")
}

// EnvUnset are the names, never the values, of the REX_* variables in
// environ, in its order: what an execx.Cmd that runs rex unsets, as the
// adapter's own runs drop them (REX_SERVER, REX_SESSION or REX_BLOCK would
// retarget a call, REX_AUTOSTART start a server).
func EnvUnset(environ []string) []string {
	var names []string
	for _, kv := range environ {
		if rexVar(kv) {
			name, _, _ := strings.Cut(kv, "=")
			names = append(names, name)
		}
	}
	return names
}

// rexVar reports whether the environment entry kv is a REX_* variable.
func rexVar(kv string) bool { return strings.HasPrefix(kv, "REX_") }
