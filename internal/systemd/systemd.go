// Package systemd reads the state of magnum's daemons' units off macOS,
// where systemd runs both daemons as system units (`magnum-review.service`
// and `magnum-factory.service`, `User=` the runtime account,
// `Restart=always`): `systemctl show` of a unit, which the runtime account
// runs without privileges. magnum never writes, enables, starts, stops or
// disables a unit. The server's infrastructure writes them, a daemon's own
// exit (or a SIGTERM to its main pid) makes Restart=always start it again,
// and what only the admin may do magnum names as one verb of the admin's
// helper (AdminLine), never as a command line to paste.
//
// All systemctl calls go through execx.Runner; tests script them.
package systemd

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

const (
	// DefaultReviewUnit is the review daemon's unit ([daemon] systemd_unit).
	DefaultReviewUnit = "magnum-review.service"
	// DefaultFactoryUnit is the factory daemon's unit ([factory]
	// systemd_unit).
	DefaultFactoryUnit = "magnum-factory.service"

	// SupervisorEnv is the variable the units set to "systemd"
	// (Environment=MAGNUM_SUPERVISOR=systemd).
	SupervisorEnv = "MAGNUM_SUPERVISOR"
	// InvocationEnv is the variable systemd sets for each run of every unit
	// it starts.
	InvocationEnv = "INVOCATION_ID"
	// Name is SupervisorEnv's value under systemd.
	Name = "systemd"

	// AdminHelper is the server's root-owned helper with fixed verbs
	// (stop, start, restart, status for review, factory or all, and
	// incident), the one way the admin stops or starts the units.
	AdminHelper = "magnum-units"

	showTimeout = 15 * time.Second
)

// StateProps are the properties a unit's state needs; OptionProps those of
// its definition doctor checks.
var (
	StateProps  = []string{"LoadState", "ActiveState", "SubState", "MainPID", "NRestarts", "Result"}
	OptionProps = []string{"User", "KillMode", "OOMPolicy", "Restart", "Environment"}
)

// Unit is the part of `systemctl show` magnum reads: the unit's name, its
// load, active and sub state (LoadState "loaded" or "not-found", ActiveState
// "active", "activating", "deactivating", "inactive" or "failed", SubState
// such as "running", "auto-restart" or "dead"), its main process (0: none),
// how many times systemd restarted it, the result of its last run, and the
// options doctor checks. A property Show did not ask is empty.
//
// Of the unit's Environment= only two values are kept: MAGNUM_SUPERVISOR's
// (Supervisor), the one a daemon needs to count as supervised, and PATH's
// (Path: folders, which doctor looks a program up in when the daemon
// recorded no PATH of its own; "" when the unit sets none and systemd's
// default applies). No other variable's value is read into a Unit.
type Unit struct {
	Name                                     string
	LoadState, ActiveState, SubState, Result string
	MainPID, NRestarts                       int
	User, KillMode, OOMPolicy, Restart       string
	Supervisor, Path                         string
}

// Loaded reports whether systemd knows the unit.
func (u Unit) Loaded() bool { return u.LoadState == "loaded" }

// Running reports whether the unit is active with a main process.
func (u Unit) Running() bool { return u.ActiveState == "active" && u.MainPID > 0 }

// Stopped reports whether the unit is loaded with no process and no start
// to come: inactive (the admin stopped it) or failed. A unit between its
// main process's exit and Restart=always's start is activating, not
// stopped.
func (u Unit) Stopped() bool {
	return u.Loaded() && u.MainPID == 0 && (u.ActiveState == "inactive" || u.ActiveState == "failed")
}

// State is the unit's state for people: "active (running), pid 4242",
// "activating (auto-restart)", "failed (failed), result exit-code", "not
// loaded (not-found)".
func (u Unit) State() string {
	if !u.Loaded() {
		if u.LoadState == "" {
			return "not loaded"
		}
		return "not loaded (" + u.LoadState + ")"
	}
	s := u.ActiveState
	if u.SubState != "" {
		s += " (" + u.SubState + ")"
	}
	if u.MainPID > 0 {
		s += fmt.Sprintf(", pid %d", u.MainPID)
	}
	if u.Result != "" && u.Result != "success" {
		s += ", result " + u.Result
	}
	return s
}

// Show runs `systemctl show --no-pager -p <props> -- <unit>` (read only)
// and parses its Key=Value lines. systemd answers for a unit it does not
// know with LoadState=not-found and exit 0; any failure of systemctl (none
// installed, no bus, a timeout) is an error, the state unknown.
func Show(ctx context.Context, run execx.Runner, unit string, props ...string) (Unit, error) {
	res, err := run.Run(ctx, execx.Cmd{
		Name:    "systemctl",
		Args:    []string{"show", "--no-pager", "-p", strings.Join(props, ","), "--", unit},
		Timeout: showTimeout,
		Label:   "systemctl show",
	})
	if err != nil {
		return Unit{Name: unit}, fmt.Errorf("systemctl show %s: %w", unit, err)
	}
	return parseShow(unit, string(res.Stdout)), nil
}

// parseShow reads systemctl show's Key=Value lines into a Unit.
func parseShow(unit, out string) Unit {
	u := Unit{Name: unit}
	for line := range strings.Lines(out) {
		key, val, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "=")
		if !ok {
			continue
		}
		switch key {
		case "LoadState":
			u.LoadState = val
		case "ActiveState":
			u.ActiveState = val
		case "SubState":
			u.SubState = val
		case "Result":
			u.Result = val
		case "MainPID":
			u.MainPID, _ = strconv.Atoi(val)
		case "NRestarts":
			u.NRestarts, _ = strconv.Atoi(val)
		case "User":
			u.User = val
		case "KillMode":
			u.KillMode = val
		case "OOMPolicy":
			u.OOMPolicy = val
		case "Restart":
			u.Restart = val
		case "Environment":
			u.Supervisor, u.Path = envValue(val, SupervisorEnv), envValue(val, "PATH")
		}
	}
	return u
}

// envValue is the value of name among the assignments of an Environment=
// line as systemctl show prints it ("A=1 \"B=two words\""): assignments
// apart by spaces, one that holds a space in double quotes, a backslash
// escaping the next character. "" when name is not assigned; the last
// assignment wins, as in systemd.
func envValue(line, name string) string {
	var (
		value           string
		cur             strings.Builder
		quoted, escaped bool
	)
	end := func() {
		if k, v, ok := strings.Cut(cur.String(), "="); ok && k == name {
			value = v
		}
		cur.Reset()
	}
	for _, r := range line {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
		case r == '\\':
			escaped = true
		case r == '"':
			quoted = !quoted
		case r == ' ' && !quoted:
			end()
		default:
			cur.WriteRune(r)
		}
	}
	end()
	return value
}

// Supervised reports whether this process is a unit's under systemd: the
// units set MAGNUM_SUPERVISOR=systemd, and systemd sets INVOCATION_ID for
// every unit it starts, which no login shell carries. Restart=always then
// starts the daemon again whenever it exits.
func Supervised(getenv func(string) string) bool {
	return getenv(SupervisorEnv) == Name && getenv(InvocationEnv) != ""
}

// AdminLine is the one line magnum prints for what only the server's admin
// may do: the helper's verb ("stop", "start", "restart", "status") for
// which daemon ("review", "factory", "all"), in backquotes, and nothing
// more: an agent can change what magnum prints, and the admin types the
// sudo password after it.
func AdminLine(verb, which string) string {
	return "`sudo " + AdminHelper + " " + verb + " " + which + "`"
}

// unitNameRe is a service unit's name as magnum accepts it: systemd's
// characters, no path, no space, and nothing a command line reads as a
// flag.
var unitNameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9:_.@-]*\.service$`)

// ValidUnitName reports whether name is a service unit's name magnum
// accepts ([daemon] and [factory] systemd_unit).
func ValidUnitName(name string) bool { return unitNameRe.MatchString(name) }
