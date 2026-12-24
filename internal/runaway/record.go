package runaway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
)

// What a Record says happened to a group over a limit.
const (
	KindStopped = "stopped" // it was killed
	KindKept    = "kept"    // it was not: Why says what kept it
)

// The rule a group broke.
const (
	RuleCount  = "count"  // runaway_procs
	RuleMemory = "memory" // runaway_memory_percent
)

const (
	// keepRecords is how many records the file keeps, the newest.
	keepRecords = 200
	// maxFile bounds a read of the file.
	maxFile = 4 << 20
)

// Record is one stop or one warning, a JSON line of the record file. It
// holds no command line and nothing of an environment but the scratch
// folder's path and the pull request's name.
type Record struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Rule string    `json:"rule"`
	PGID int       `json:"pgid"`
	// Procs is how many live members the group had when it matched, Names
	// their command names with counts, MemoryBytes their resident memory (0:
	// not read).
	Procs       int    `json:"procs"`
	Names       string `json:"names"`
	MemoryBytes int64  `json:"memory_bytes,omitempty"`
	// Accepted is how many members the proof accepted by parentage: their
	// environment is hidden, and they are tied to one that has the marker.
	Accepted int `json:"accepted,omitempty"`
	// Folder is the scratch folder that marks the group, PR its pull request
	// as owner/repo#N; "" when unknown.
	Folder string `json:"folder,omitempty"`
	PR     string `json:"pr,omitempty"`
	// Signals are the signals sent, in order; Killed and Left count the
	// members that are gone and that remain after the KILLs.
	Signals []string `json:"signals,omitempty"`
	Killed  int      `json:"killed"`
	Left    int      `json:"left"`
	// Tries counts the freezes of the group so far (0: none, or a kill at
	// the first).
	Tries int    `json:"tries,omitempty"`
	Why   string `json:"why,omitempty"`
}

// attrs are r's fields as slog's arguments.
func (r Record) attrs() []any {
	out := []any{"pgid", r.PGID, "rule", r.Rule, "processes", r.Procs, "names", r.Names, "signals", r.Signals, "killed", r.Killed, "left", r.Left}
	if r.MemoryBytes > 0 {
		out = append(out, "memory_bytes", r.MemoryBytes)
	}
	if r.Accepted > 0 {
		out = append(out, "accepted_by_parentage", r.Accepted)
	}
	if r.Tries > 0 {
		out = append(out, "tries", r.Tries)
	}
	if r.Folder != "" {
		out = append(out, "folder", r.Folder)
	}
	if r.PR != "" {
		out = append(out, "pr", r.PR)
	}
	if r.Why != "" {
		out = append(out, "why", r.Why)
	}
	return out
}

// putRecord adds r to the file at path as one line and cuts the file to its
// newest keepRecords. A record of a later try to stop the same group takes
// the place of the one before.
func putRecord(path string, r Record) error {
	if path == "" {
		return errors.New("no record file")
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	old, err := fsx.ReadRegular(path, maxFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fsx.ErrTooLarge) {
		return err
	}
	lines := bytes.Split(bytes.TrimSpace(old), []byte("\n"))
	if len(lines) == 1 && len(lines[0]) == 0 {
		lines = nil
	}
	if r.Kind == KindKept && r.Tries > 1 {
		lines = slices.DeleteFunc(lines, func(l []byte) bool {
			var o Record
			return json.Unmarshal(l, &o) == nil && o.Kind == KindKept && o.PGID == r.PGID && o.Tries == r.Tries-1
		})
	}
	lines = append(lines, line)
	lines = lines[max(0, len(lines)-keepRecords):]
	return fsx.ReplaceFile(path, append(bytes.Join(lines, []byte("\n")), '\n'), 0o600)
}

// ReadSince are the records of the file at path from since on, the oldest
// first; none for a missing file. A line that does not parse is passed over.
func ReadSince(path string, since time.Time) ([]Record, error) {
	b, err := fsx.ReadRegular(path, maxFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Record
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		var r Record
		if json.Unmarshal(line, &r) == nil && r.Kind != "" && !r.At.Before(since) {
			out = append(out, r)
		}
	}
	return out, nil
}
