// Package screens keeps a record of each screen of yours that runs (the
// factory screen, `magnum factory`; the PR board, `magnum tui`), one file
// per screen's pid under paths.Layout.Screens, and the requests `magnum
// goto` leaves a screen to show what waits on you.
//
// A screen writes its record when it starts and removes it when it ends:
// its kind, its pid, its process's start (which tells it from a later
// process that got its pid), when it started, the last time its terminal
// reported the focus, and its own pane as its environment names it
// (PaneFromEnv): herdr-core's HC_TERMINAL_ID on the core at
// HC_TERMINAL_SOCKET, Rex's REX_BLOCK of REX_SESSION on REX_SERVER, herdr's HERDR_PANE_ID
// on HERDR_SOCKET_PATH. `magnum goto` reads the records of a kind, drops a
// record whose process is gone, takes the most recently focused screen
// (else the newest), shows its pane and leaves it a request (SaveGoto),
// which the screen takes on its next second (TakeGoto: read and removed).
// Every file is written atomically.
//
// It imports the standard library and fsx alone.
package screens

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
)

// The kinds of screen (Record.Kind).
const (
	KindFactory = "factory" // `magnum factory`, the factory screen
	KindBoard   = "board"   // `magnum tui`, the PR board
)

// The backends a screen's pane may be in (Pane.Backend): the terminal
// package's names.
const (
	BackendHerdr     = "herdr"
	BackendRex       = "rex"
	BackendHerdrCore = "herdr-core"
)

// The environment a screen reads its pane from (PaneFromEnv), as each
// backend sets it in the terminals it starts.
const (
	EnvHCTerminal  = "HC_TERMINAL_ID"     // herdr-core: the terminal's address (t12)
	EnvHCSocket    = "HC_TERMINAL_SOCKET" // herdr-core: its core's socket
	EnvRexBlock    = "REX_BLOCK"          // Rex: the block's full id
	EnvRexServer   = "REX_SERVER"         // Rex: the server, when it is not the default one
	EnvRexSession  = "REX_SESSION"        // Rex: the session's full id
	EnvHerdrPane   = "HERDR_PANE_ID"      // herdr: the pane's id
	EnvHerdrSocket = "HERDR_SOCKET_PATH"  // herdr: its session's socket
)

// Pane is the terminal a screen runs in, as its environment names it: the
// backend, the pane's id there, the server's socket ("" when the
// environment names none: Rex's default server) and, on Rex, the session's
// id.
type Pane struct {
	Backend string `json:"backend"`
	ID      string `json:"id"`
	Socket  string `json:"socket,omitempty"`
	Session string `json:"session,omitempty"`
}

// PaneFromEnv is the pane getenv names, herdr-core's first, then Rex's,
// then herdr's; ok is false outside every one of them (a terminal app's
// own tab).
func PaneFromEnv(getenv func(string) string) (Pane, bool) {
	env := func(k string) string { return strings.TrimSpace(getenv(k)) }
	switch {
	case env(EnvHCTerminal) != "" && env(EnvHCSocket) != "":
		return Pane{Backend: BackendHerdrCore, ID: env(EnvHCTerminal), Socket: env(EnvHCSocket)}, true
	case env(EnvRexBlock) != "":
		return Pane{Backend: BackendRex, ID: env(EnvRexBlock), Socket: env(EnvRexServer), Session: env(EnvRexSession)}, true
	case env(EnvHerdrPane) != "":
		return Pane{Backend: BackendHerdr, ID: env(EnvHerdrPane), Socket: env(EnvHerdrSocket)}, true
	}
	return Pane{}, false
}

// Record is one running screen: its kind, its pid, its process's start as
// the process table says it (Start: the pid's lifetime identity, compared
// as text), when it started, when its terminal last reported the focus
// (zero when it never did), and its pane (nil outside a known backend).
type Record struct {
	Kind    string    `json:"kind"`
	PID     int       `json:"pid"`
	Start   string    `json:"start"`
	Started time.Time `json:"started"`
	Focused time.Time `json:"focused,omitzero"`
	Pane    *Pane     `json:"pane,omitempty"`
}

// Goto is a request to a screen to show one wait: its key as `magnum
// needs` prints it, and its task, repository and PR when it has them, so
// the screen finds its row though the wait is gone; At is when it was
// asked.
type Goto struct {
	Key  string    `json:"key"`
	Task int64     `json:"task,omitempty"`
	Repo string    `json:"repo,omitempty"`
	PR   int       `json:"pr,omitempty"`
	At   time.Time `json:"at"`
}

// recordFile and gotoFile are a screen's record and its request in dir.
func recordFile(dir string, pid int) string {
	return filepath.Join(dir, "screen-"+strconv.Itoa(pid)+".json")
}

func gotoFile(dir string, pid int) string {
	return filepath.Join(dir, "goto-"+strconv.Itoa(pid)+".json")
}

// Save writes r in dir (made private when missing), atomically, over the
// record of its pid.
func Save(dir string, r Record) error {
	if r.PID <= 0 || r.Kind == "" {
		return fmt.Errorf("screens: a record names its kind and its pid (%q, %d)", r.Kind, r.PID)
	}
	return write(dir, recordFile(dir, r.PID), r)
}

// Remove removes the record of pid and its request from dir; none is no
// error.
func Remove(dir string, pid int) error {
	return errors.Join(removeFile(recordFile(dir, pid)), removeFile(gotoFile(dir, pid)))
}

// List is every record in dir, oldest first; a file that does not read is
// skipped, and no dir is none.
func List(dir string) ([]Record, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Record
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "screen-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		var r Record
		if json.Unmarshal(b, &r) != nil || r.PID <= 0 || recordFile(dir, r.PID) != filepath.Join(dir, name) {
			continue
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Record) int { return cmp.Or(a.Started.Compare(b.Started), cmp.Compare(a.PID, b.PID)) })
	return out, nil
}

// Pick is the screen of kind among recs that goto shows: the one whose
// terminal reported the focus last, else the newest; ok is false for none.
func Pick(recs []Record, kind string) (Record, bool) {
	var best Record
	ok := false
	for _, r := range recs {
		if r.Kind != kind {
			continue
		}
		if !ok || r.Focused.After(best.Focused) || r.Focused.Equal(best.Focused) && r.Started.After(best.Started) {
			best, ok = r, true
		}
	}
	return best, ok
}

// SaveGoto leaves the screen of pid the request g in dir, atomically, over
// any it has not taken yet.
func SaveGoto(dir string, pid int, g Goto) error {
	if pid <= 0 || g.Key == "" {
		return fmt.Errorf("screens: a request names its screen and its key (%d, %q)", pid, g.Key)
	}
	return write(dir, gotoFile(dir, pid), g)
}

// TakeGoto is the request dir holds for the screen of pid, removed as it
// is read; ok is false for none. A request that does not read is removed
// too, and is an error.
func TakeGoto(dir string, pid int) (Goto, bool, error) {
	path := gotoFile(dir, pid)
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Goto{}, false, nil
	}
	if err != nil {
		return Goto{}, false, err
	}
	if err := removeFile(path); err != nil {
		return Goto{}, false, err
	}
	var g Goto
	if err := json.Unmarshal(b, &g); err != nil || g.Key == "" {
		return Goto{}, false, fmt.Errorf("screens: %s names no wait", filepath.Base(path))
	}
	return g, true, nil
}

// write writes v as JSON to path in dir, made private when missing.
func write(dir, path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, append(b, '\n'), 0o600)
}

// removeFile removes path; one that is not there is no error.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
