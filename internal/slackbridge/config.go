// Package slackbridge is magnum-slack: it shows what waits on you as messages with buttons in one Slack
// channel and passes your click on to `magnum buttons serve` (internal/buttonwire), which carries it out. It
// holds the Slack tokens and nothing of magnum: no registry, no repository, no login.
//
// It is in its own package and binary because the agents run as the account that owns magnum: that account
// can read and replace what it owns, so the tokens live with another system user.
package slackbridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/fsx"
)

// Why a start is refused. Each error of LoadConfig, ReadToken and New wraps one of them.
var (
	// ErrOff: there is no config or no credential, so magnum-slack is not set up.
	ErrOff = errors.New("magnum-slack is off")
	// ErrConfig: the config or a credential is there and cannot be used.
	ErrConfig = errors.New("the setup is not valid")
	// ErrHealthFolder: the health file's folder is missing or cannot be written.
	ErrHealthFolder = errors.New("the health file cannot be written")
	// ErrState: the state directory cannot be used, or its file cannot be read.
	ErrState = errors.New("the state cannot be used")
)

// Config is magnum-slack's config file: one JSON object, owned by root, that nobody else can write.
type Config struct {
	// Socket is the path of serve's Unix socket. ServeUID and ServeCgroup say who must listen on it: the user
	// id, and the complete cgroup v2 path of serve's systemd unit, as /proc/<pid>/cgroup shows it after "0::".
	Socket      string `json:"socket"`
	ServeUID    int    `json:"serve_uid"`
	ServeCgroup string `json:"serve_cgroup"`
	// Team and User are the ids of the one person who may click, Channel the id of the channel.
	Team    string `json:"team"`
	User    string `json:"user"`
	Channel string `json:"channel"`
	// StateDir keeps which message shows which wait. HealthFile is the file the alerts page reads.
	StateDir   string `json:"state_dir"`
	HealthFile string `json:"health_file"`
}

const maxConfig = 64 << 10

var cgroupPath = regexp.MustCompile(`^(/[A-Za-z0-9][A-Za-z0-9_.:@\\-]*)+\.service$`)

// cgroupOK says whether p can be the cgroup of serve's unit: the clean absolute path of a service, outside every
// account's own systemd manager (user@<uid>.service), below which the account makes any unit it likes.
func cgroupOK(p string) bool {
	return cgroupPath.MatchString(p) && path.Clean(p) == p && !strings.Contains(p, "/user@")
}

// LoadConfig reads the config file, which must belong to the user id owner (root's) and be writable by
// nobody else. A key it does not know is an error.
func LoadConfig(file string, owner int) (Config, error) {
	var c Config
	b, err := readOwned(file, owner, func() {})
	if errors.Is(err, fs.ErrNotExist) {
		return c, fmt.Errorf("%w: there is no config file %s", ErrOff, file)
	}
	if err != nil {
		return c, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		// The decoder's error can quote what the file holds, a token in the wrong place too.
		return c, fmt.Errorf("%w: %s is not the JSON of this config near byte %d (an unknown key is an error too)", ErrConfig, file, d.InputOffset())
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return c, fmt.Errorf("%w: %s holds more than one JSON object", ErrConfig, file)
	}
	if key := c.bad(); key != "" {
		return c, fmt.Errorf("%w: %s: %q is missing or not valid", ErrConfig, file, key)
	}
	return c, nil
}

// readOwned reads file, whose owner, mode, kind and size it checks on the descriptor it reads from: nobody can put
// another file between the check and the read. opened runs between the two, for a test.
func readOwned(file string, owner int, opened func()) ([]byte, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // no symlink, and no wait on a FIFO
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || !fi.Mode().IsRegular() || int(st.Uid) != owner || fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("%s must be a file of user id %d that nobody else can write", file, owner)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxConfig+1))
	if err == nil && len(b) > maxConfig {
		err = fmt.Errorf("%s is longer than %d bytes", file, maxConfig)
	}
	return b, err
}

// bad names the first key whose value cannot be used, or "".
func (c Config) bad() string {
	isPath := func(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p && p != "/" }
	for _, k := range []struct {
		key string
		ok  bool
	}{
		{"socket", isPath(c.Socket)},
		{"serve_uid", c.ServeUID > 0},
		{"serve_cgroup", cgroupOK(c.ServeCgroup)},
		{"team", buttonwire.IsSlackID(c.Team)},
		{"user", buttonwire.IsSlackID(c.User)},
		{"channel", buttonwire.IsSlackID(c.Channel)},
		{"state_dir", isPath(c.StateDir)},
		{"health_file", isPath(c.HealthFile) && !strings.HasPrefix(c.HealthFile, c.StateDir+"/")}, // its reader has no business with the state
	} {
		if !k.ok {
			return k.key
		}
	}
	return ""
}

// The credentials' names in systemd's $CREDENTIALS_DIRECTORY.
const (
	AppCredential = "slack-app-token" //nolint:gosec // a file's name
	BotCredential = "slack-bot-token" //nolint:gosec // a file's name
)

// Token is a Slack token. It never prints itself.
type Token struct{ s string }

const redacted = "[token]"

// String gives a placeholder, as every way to print a token does.
func (Token) String() string { return redacted }

// GoString is String for %#v.
func (Token) GoString() string { return redacted }

// Format is String for every verb.
func (Token) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redacted) }

// LogValue is String for slog.
func (Token) LogValue() slog.Value { return slog.StringValue(redacted) }

var tokenShape = regexp.MustCompile(`^[A-Za-z0-9.-]{10,500}$`)

// ReadToken reads the credential name from dir. Its errors never quote what the file holds.
func ReadToken(dir, name string) (Token, error) {
	if dir == "" {
		return Token{}, fmt.Errorf("%w: $CREDENTIALS_DIRECTORY is not set (systemd sets it for a unit with credentials)", ErrOff)
	}
	b, err := fsx.ReadRegular(filepath.Join(dir, name), 4096)
	if errors.Is(err, fs.ErrNotExist) {
		return Token{}, fmt.Errorf("%w: there is no credential %s", ErrOff, name)
	}
	if err != nil {
		return Token{}, fmt.Errorf("%w: credential %s: %w", ErrConfig, name, err)
	}
	prefix := "xoxb-"
	if name == AppCredential {
		prefix = "xapp-"
	}
	s := strings.TrimSpace(string(b))
	if strings.HasPrefix(s, "xoxe") {
		return Token{}, fmt.Errorf("%w: credential %s holds a token of an app with token rotation: it ends after 12 hours, and magnum-slack refreshes none. "+
			"Slack cannot switch rotation off again: make a new app with it off, and set that app's tokens", ErrConfig, name)
	}
	if !strings.HasPrefix(s, prefix) || !tokenShape.MatchString(s) {
		return Token{}, fmt.Errorf("%w: credential %s holds no token that begins with %s", ErrConfig, name, prefix)
	}
	return Token{s}, nil
}
