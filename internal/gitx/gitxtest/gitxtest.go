// Package gitxtest is what the real git of a test's fixture runs with: the
// global configuration that keeps its repositories free of background work,
// and the read of git's trace that proves it. It imports only the standard
// library. Only tests import it.
package gitxtest

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// GlobalConfig is the global configuration every git command of a fixture
// reads: no automatic maintenance and no automatic gc. Without it a commit,
// a merge, a fetch and the receiving side of a push start `git maintenance
// run --auto --detach`, whose daemon holds the repository's
// objects/maintenance.lock for a moment after the command returned. A local
// clone of that repository copies its objects folder, and fails with "failed
// to copy file to '.../objects/maintenance.lock'" when the lock goes away
// between its listing and its copy; the daemon also keeps the command's
// stdout and stderr open (execx's "WaitDelay expired before I/O complete").
//
// It is a file, never `git -c` flags or GIT_CONFIG_COUNT: git clears both
// for the receive-pack a push starts in a local remote, which reads the
// remote's own configuration, the system's and the global one alone, so the
// fixture's origin would still start its maintenance.
const GlobalConfig = "[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n"

// Global writes GlobalConfig to a file of tb's own and returns its path: the
// GIT_CONFIG_GLOBAL of every git command a fixture of tb's runs. A fixture
// that needs a global setting of its own writes its file with GlobalConfig
// before its lines.
func Global(tb testing.TB) string {
	tb.Helper()
	path, err := WriteGlobal(tb.TempDir())
	if err != nil {
		tb.Fatal(err)
	}
	return path
}

// WriteGlobal is Global for a TestMain, which has no t: it writes the file
// in dir and returns its path.
func WriteGlobal(dir string) (string, error) {
	path := filepath.Join(dir, "gitconfig")
	return path, os.WriteFile(path, []byte(GlobalConfig), 0o600)
}

// Children are the command lines of the processes git started, in order, as
// the file it wrote as GIT_TRACE2_EVENT names them (its child_start events,
// the arguments joined by a space). A test adds the variable to its
// fixture's git, runs commands and reads here what they started, down to the
// receive-pack of a push and what that started in the remote.
func Children(tb testing.TB, trace string) []string {
	tb.Helper()
	f, err := os.Open(trace)
	if err != nil {
		tb.Fatalf("git's trace: %v", err)
	}
	defer f.Close()
	var out []string
	for dec := json.NewDecoder(f); ; {
		var ev struct {
			Event string   `json:"event"`
			Argv  []string `json:"argv"`
		}
		if err := dec.Decode(&ev); errors.Is(err, io.EOF) {
			return out
		} else if err != nil {
			tb.Fatalf("git's trace %s: %v", trace, err)
		}
		if ev.Event == "child_start" {
			out = append(out, strings.Join(ev.Argv, " "))
		}
	}
}

// Maintenance are the commands among children (Children) that run git's
// maintenance or gc: none for a fixture whose git reads GlobalConfig.
func Maintenance(children []string) []string {
	return slices.DeleteFunc(slices.Clone(children), func(c string) bool {
		return !strings.Contains(c, " maintenance ") && !strings.Contains(c, " gc ")
	})
}
