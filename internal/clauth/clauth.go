// Package clauth reads and switches the accounts of clauth, the account manager of the agent CLIs: `clauth status --json`
// and `clauth switch <name>` with one name, never anything else of it. The review daemon switches on a click in Slack
// and `magnum buttons serve` offers the accounts. Neither shows an account whose name is no plain word (Name): clauth
// takes an email address for a name too.
package clauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

const (
	// schema is the one shape of the status that this build reads.
	schema = 2
	// full is the use of a window, in percent, from which its account is used up.
	full = 95
	// recent is how old a reading that clauth calls Cached may be. It calls one so as soon as a poll is late or fails,
	// and it polls at least this often when polls fail.
	recent = 5 * time.Minute

	statusTimeout = 20 * time.Second
	switchTimeout = 2 * time.Minute // it may refresh the account's login over the network
)

// Client is what magnum does with clauth.
type Client interface {
	Status(ctx context.Context) (Status, error)
	// Switch asks clauth to make name the active account. Only a Status read after it says whether it is, whatever the
	// error says.
	Switch(ctx context.Context, name string) error
}

// CLI is the Client that runs the clauth command. No error of it holds what clauth printed.
type CLI struct {
	// Run must not log: a failed command's log line quotes its stderr, which can name an account by its email.
	Run execx.Runner
}

// New is the CLI on this machine.
func New() CLI { return CLI{Run: &execx.Real{}} }

// Status reads the snapshot that clauth has on disk; it needs no network. Disabled accounts are in it.
func (c CLI) Status(ctx context.Context) (Status, error) {
	res, err := c.Run.Run(ctx, execx.Cmd{Name: "clauth", Args: []string{"status", "--json", "--all"}, Timeout: statusTimeout, NoTTY: true, Label: "clauth status"})
	if err != nil {
		return Status{}, fmt.Errorf("clauth status: %w", plain(err))
	}
	return parse(res.Stdout)
}

func parse(b []byte) (Status, error) {
	var s Status
	if json.Unmarshal(b, &s) != nil { // the decoder's error may quote the text
		return Status{}, errors.New("clauth status: not the JSON this build reads")
	}
	if s.Schema != schema {
		return Status{}, fmt.Errorf("clauth status: schema %d, and this build reads %d", s.Schema, schema)
	}
	return s, nil
}

// Switch refuses a name that is no plain word (Name). Every question of clauth gets a no: it asks when the live login is
// not the one that it keeps, and takes an empty answer for a yes.
func (c CLI) Switch(ctx context.Context, name string) error {
	if !Name(name) {
		return errors.New("clauth switch: not a name that magnum passes on")
	}
	_, err := c.Run.Run(ctx, execx.Cmd{Name: "clauth", Args: []string{"switch", name}, Stdin: []byte(strings.Repeat("n\n", 20)),
		Timeout: switchTimeout, Mutates: true, NoTTY: true, Label: "clauth switch"})
	if err != nil {
		return fmt.Errorf("clauth switch: %w", plain(err))
	}
	return nil
}

// plain is err without clauth's stderr.
func plain(err error) error {
	if exit, ok := errors.AsType[*execx.ExitError](err); ok {
		return fmt.Errorf("exit status %d", exit.Code)
	}
	return err
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]{0,39}$`)

// Name says that an account's name is a plain word, which magnum shows and passes to clauth.
func Name(s string) bool { return nameRE.MatchString(s) }

// Status is what this build reads of `clauth status --json`.
type Status struct {
	Schema   int       `json:"schema"`
	Profiles []Profile `json:"profiles"`
}

// Profile is an account.
type Profile struct {
	Name         string     `json:"name"`
	Harness      string     `json:"harness"` // "claude" or "codex", as magnum names the agent kinds
	Active       bool       `json:"active"`
	Disabled     bool       `json:"disabled"`
	AuthStatus   string     `json:"auth_status"`
	Stale        bool       `json:"stale"`
	FetchStatus  string     `json:"fetch_status"`
	FetchedAt    *time.Time `json:"fetched_at"`
	CreditCapped bool       `json:"credit_capped"`
	Windows      []Window   `json:"windows"`
}

// Window is one limit of an account.
type Window struct {
	Label    string     `json:"label"` // "5h", "7d"
	Used     float64    `json:"utilization_pct"`
	ResetsAt *time.Time `json:"resets_at"`
}

// Account is an account that a switch may go to, with what is used of its longest window.
type Account struct {
	Name   string
	Window string
	Used   float64
}

// Choice is what a harness could switch to at a moment.
type Choice struct {
	// Active is the active account: its name, a mark that shows nothing of it when Name refuses that, "" for none.
	Active string
	// Usable are the accounts with a fresh reading, a good login and room in every window, the least used first.
	Usable []Account
	// UsedUp and Unknown count the other accounts that are used up, and those whose room is not known; Unnamed the usable
	// ones whose name is no plain word or is another account's too. Disabled ones are in none.
	UsedUp, Unknown, Unnamed int
	// FreeAt is when the first of the used up ones has room again; zero: clauth does not say.
	FreeAt time.Time
}

// Choice is what harness could switch to at now.
func (s Status) Choice(harness string, now time.Time) Choice {
	var c Choice
	for _, p := range s.Profiles {
		switch {
		case p.Harness != harness:
		case p.Active:
			c.Active = s.id(p)
		case p.Disabled:
		default:
			c.count(p, s.shown(p), now)
		}
	}
	slices.SortStableFunc(c.Usable, func(a, b Account) int {
		if a.Used != b.Used {
			return int(max(-1, min(1, (a.Used-b.Used)*1000)))
		}
		return strings.Compare(a.Name, b.Name)
	})
	return c
}

// Has says that a switch may go to the account name.
func (c Choice) Has(name string) bool {
	return slices.ContainsFunc(c.Usable, func(a Account) bool { return a.Name == name })
}

func (c *Choice) count(p Profile, shown bool, now time.Time) {
	usedUp, free := p.usedUp(now)
	switch {
	case usedUp:
		c.UsedUp++
		if !free.IsZero() && (c.FreeAt.IsZero() || free.Before(c.FreeAt)) {
			c.FreeAt = free
		}
	case p.AuthStatus != "ok" || !p.fresh(now) || len(p.Windows) == 0:
		c.Unknown++
	case !shown:
		c.Unnamed++
	default:
		w := p.longest()
		c.Usable = append(c.Usable, Account{Name: p.Name, Window: w.Label, Used: w.Used})
	}
}

// fresh says that p's reading is of now. Stale is never set for a Codex account, whatever its age.
func (p Profile) fresh(now time.Time) bool {
	if p.Stale || p.FetchedAt == nil {
		return false
	}
	return p.FetchStatus == "Fresh" || p.FetchStatus == "Cached" && now.Sub(*p.FetchedAt) <= recent
}

// usedUp says that a window of p has no room before it resets, or its credit none, and when all have room again (zero:
// not known). An old reading says it as well as a fresh one: use only grows until the reset.
func (p Profile) usedUp(now time.Time) (bool, time.Time) {
	used, known, free := p.CreditCapped, !p.CreditCapped, time.Time{}
	for _, w := range p.Windows {
		if w.Used < full || w.ResetsAt != nil && !w.ResetsAt.After(now) {
			continue
		}
		used = true
		if w.ResetsAt == nil {
			known = false
		} else if w.ResetsAt.After(free) {
			free = *w.ResetsAt
		}
	}
	if !known {
		return used, time.Time{}
	}
	return used, free
}

// longest is p's window that its label says is the longest: the week's, else the last one clauth lists.
func (p Profile) longest() Window {
	if i := slices.IndexFunc(p.Windows, func(w Window) bool { return w.Label == "7d" }); i >= 0 {
		return p.Windows[i]
	}
	return p.Windows[len(p.Windows)-1]
}

// shown says that p's name may be shown and names p alone: clauth finds a name without its case, and looks among the
// Claude accounts first.
func (s Status) shown(p Profile) bool {
	n := 0
	for _, o := range s.Profiles {
		if strings.EqualFold(o.Name, p.Name) {
			n++
		}
	}
	return Name(p.Name) && n == 1
}

// id is p's name, or a mark of it that Name refuses too.
func (s Status) id(p Profile) string {
	if s.shown(p) {
		return p.Name
	}
	sum := sha256.Sum256([]byte(p.Name))
	return "~" + hex.EncodeToString(sum[:6])
}

// Words is how a message names the account id, which Choice.Active gave.
func Words(id string) string {
	if Name(id) {
		return "“" + id + "”"
	}
	return "another account"
}
