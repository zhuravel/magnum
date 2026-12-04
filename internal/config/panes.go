package config

import (
	"cmp"
	"fmt"

	"github.com/zhuravel/magnum/internal/terminal"
)

// Panes is [panes]: where magnum's own panes run, for both daemons (the
// review panes of [herdr] and the factory's of [factory] alike).
type Panes struct {
	// Backend is the program that runs them: "herdr" ("" too), the only one
	// built. Rex and herdr-core are planned; any other value is refused.
	Backend string `toml:"backend"`
}

// PanesBackend is the backend of magnum's panes: [panes] backend, herdr when
// it is empty.
func (c *Config) PanesBackend() string { return cmp.Or(c.Panes.Backend, terminal.BackendHerdr) }

// validatePanes refuses a backend this build does not have.
func (c *Config) validatePanes() []error {
	if b := c.PanesBackend(); b != terminal.BackendHerdr {
		return []error{fmt.Errorf(`panes.backend %q: only %q is built ("" means herdr; Rex and herdr-core are planned)`, b, terminal.BackendHerdr)}
	}
	return nil
}
