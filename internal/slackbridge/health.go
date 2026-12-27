package slackbridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
)

// HealthState is magnum-slack's own word for how it goes.
type HealthState string

// The states, the one that needs a person first: when several hold, the file names the first.
const (
	HealthRefused    HealthState = "slack_refused"    // Slack refuses a token, a scope or the channel
	HealthVersion    HealthState = "version_mismatch" // serve speaks another version of the protocol
	HealthNoSocket   HealthState = "no_socket"        // serve does not answer, or another program is on its socket
	HealthConnecting HealthState = "connecting"       // no Socket Mode connection, or magnum-slack ended
	HealthOK         HealthState = "ok"
)

// Health is the health file. A reader looks at WrittenAt first: an old file says nothing.
type Health struct {
	V         int         `json:"v"`
	WrittenAt time.Time   `json:"written_at"`
	State     HealthState `json:"state"`
	// SlackOKAt is when Slack last answered well: a call, a hello or a ping.
	SlackOKAt time.Time `json:"slack_ok_at,omitzero"`
	// Posted lists the waits that a message in the channel shows now, at their newest revision.
	Posted []HealthPosted `json:"posted"`
}

// HealthPosted is one of them.
type HealthPosted struct {
	Key      string    `json:"key"`
	Revision int64     `json:"revision"`
	PostedAt time.Time `json:"posted_at"`
}

// writeHealth replaces the file with mode 0640, whatever the umask is. The temporary file is in the same
// folder, so it gets the folder's group (setgid) as the file does; the folder and the group stay as they are.
func writeHealth(path string, h Health) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, append(b, '\n'), 0o640)
}

// sweepHealth removes the temporary files of a process that was killed while it wrote.
func sweepHealth(path string) {
	dir, prefix := filepath.Dir(path), "."+filepath.Base(path)+".tmp-"
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) && e.Type().IsRegular() {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
