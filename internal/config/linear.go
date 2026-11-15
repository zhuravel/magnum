package config

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/zhuravel/magnum/internal/fsx"
)

// Linear is the [linear] table: the personal API key the factory and the
// review rounds read a Linear issue with (internal/linear), for a key of a
// tracker whose template is on linear.app. Off by default (no token_file):
// a Linear key is then the task's key and never read, as before.
type Linear struct {
	// TokenFile holds a personal API key (made in Linear's settings, Security
	// & access) alone on one line: a regular file of mode 0600 (~ and a path
	// relative to the user config's directory resolved). The key goes to curl
	// on stdin, never in argv, a log or an error. "" = off.
	TokenFile string `toml:"token_file"`
}

// On reports whether the factory and the rounds read Linear issues.
func (l Linear) On() bool { return l.TokenFile != "" }

// linearWarnings are the [linear] problems that do not make the config
// invalid, when it is on: a key file that does not exist, is not a regular
// file or is open to its group or others (nothing reads a Linear issue with
// it: the factory refuses a Linear key's start with the cause, and a round's
// round.ticket says why).
func (c *Config) linearWarnings() []string {
	l := c.Linear
	if !l.On() {
		return nil
	}
	switch err := fsx.CheckPrivate(l.TokenFile); {
	case errors.Is(err, fs.ErrNotExist):
		return []string{fmt.Sprintf("linear.token_file %s does not exist: the factory and the rounds read no Linear issue until it does", l.TokenFile)}
	case err != nil:
		return []string{fmt.Sprintf("linear.token_file %v; the factory and the rounds read no Linear issue with it", err)}
	}
	return nil
}
