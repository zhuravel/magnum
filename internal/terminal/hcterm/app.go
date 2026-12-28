package hcterm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
)

// App is the Herdr app window that shows the core session of magnum's
// panes, which Focus shows a pane in through the app's own CLI, herdr-app
// (`herdr-app do <command> <json>`, the app's documented control: its
// docs/commands.md and defaults/AGENTS.md): Bin is the CLI and Home the
// window's home, its HERDR_APP_HOME, which picks the window the CLI asks.
// The CLI asks a window that runs and opens none: with no window on Home it
// exits 2. A window opened on the core session of magnum's panes is the
// operator's to open (`open -n -a Herdr --env HC_SESSION=<session> --env
// HERDR_APP_HOME=<home>`); magnum never opens one, nor changes its settings.
//
// Show, when set, is asked instead of the CLI: the window is on another
// machine, which shows the terminal of the tab of the space there
// (internal/opener).
type App struct {
	Bin  string
	Home string
	Show func(ctx context.Context, space, tab, terminal string) error
}

// appTimeout bounds each herdr-app call (the CLI waits up to 35 s for a
// window that does not answer).
const appTimeout = 10 * time.Second

// WithApp has b's Focus show its panes in the Herdr app window a, and
// returns b. An App with no CLI or no home focuses nothing (Focus is
// ErrUnsupported).
func (b *Backend) WithApp(a App) *Backend {
	b.app = a
	return b
}

// App is the Herdr app window b's Focus shows panes in (WithApp).
func (b *Backend) App() App { return b.app }

var _ terminal.Focuser = (*Backend)(nil)

// Focus shows pane in the Herdr app window b's App names: the space (the
// endpoint's Name, its terminals' herdr.space), the tab (herdr.tab, the
// group's id) and the pane that shows its terminal, by three `herdr-app do`
// calls (space.select, tab.select, pane.focus), each with HERDR_APP_HOME set
// to the App's home and never the caller's. It types nothing and does not
// bring the window to the front of the screen. A pane that is no live
// terminal of the space is ErrGone and a backend with no App
// ErrUnsupported, both before any call; a CLI that is not there is
// ErrUnsupported, no window on the home ErrUnavailable (the CLI's exit 2),
// a call that ran out of time ErrTimeout (the CLI killed at appTimeout or
// the caller's deadline, whatever it exited with), and the window's refusal
// of a step (exit 1, its {"error": ...}) stops Focus there with the
// window's own words. An App with a Show is asked by that alone, its error
// returned as it is.
func (b *Backend) Focus(ctx context.Context, id string) error {
	if b.app.Show == nil && (b.app.Bin == "" || b.app.Home == "") {
		return classed(fmt.Errorf("hcterm: no Herdr app window to focus %s in (herdr-app %q, home %q)", id, b.app.Bin, b.app.Home),
			[]error{terminal.ErrUnsupported})
	}
	r, err := b.live(ctx, id)
	if err != nil {
		return err
	}
	if b.app.Show != nil {
		return b.app.Show(ctx, b.ep.Name, r.Labels[labelTab], r.Address)
	}
	for _, step := range []struct {
		cmd  string
		args map[string]string
	}{
		{"space.select", map[string]string{"id": b.ep.Name}},
		{"tab.select", map[string]string{"id": r.Labels[labelTab]}},
		{"pane.focus", map[string]string{"terminal": r.Address}},
	} {
		if err := b.appDo(ctx, step.cmd, step.args); err != nil {
			return err
		}
	}
	return nil
}

// SpaceOf is the space the live terminal address is in on the core at
// socket, whatever space that is: its herdr.space label, read by one
// terminal.get, which types nothing and binds nothing. `magnum goto` finds
// a screen of yours there by the address its environment gave it, and
// Focus of a backend on that space then shows it. An address the core does
// not have (or that names a terminal by its name), a finished terminal and
// one of no space are ErrGone.
func SpaceOf(ctx context.Context, socket, address string) (string, error) {
	if address == "" {
		return "", gone("terminal.get", `""`, "names no terminal")
	}
	b := &Backend{ep: terminal.Endpoint{Backend: BackendName, Socket: socket}}
	var r record
	if err := b.call(ctx, "terminal.get", map[string]any{"terminal": address}, &r); err != nil {
		return "", err
	}
	switch space := r.Labels[labelSpace]; {
	case r.Address != address:
		return "", gone("terminal.get", address, "is not a terminal's address")
	case r.State != "live":
		return "", gone("terminal.get", address, "has finished")
	case space == "":
		return "", gone("terminal.get", address, "is in no space")
	default:
		return space, nil
	}
}

// appDo runs `herdr-app do cmd <args as JSON>` against the App's window.
func (b *Backend) appDo(ctx context.Context, cmd string, args map[string]string) error {
	raw, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("herdr-app do %s: %w", cmd, err)
	}
	ctx, cancel := context.WithTimeout(ctx, appTimeout)
	defer cancel()
	c := exec.CommandContext(ctx, b.app.Bin, "do", cmd, string(raw)) //nolint:gosec // G204: the app's CLI (FindApp) with argv, never a shell; the args are ids as JSON
	c.Env = appEnv(os.Environ(), b.app.Home)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	err = c.Run()
	ee, exited := errors.AsType[*exec.ExitError](err)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		// The call's time ran out (appTimeout, or the caller's) or the
		// caller canceled it: the CLI was killed, so its exit (-1, a
		// signal) says nothing of the window. A deadline is ErrTimeout.
		return classed(fmt.Errorf("herdr-app do %s: the Herdr window at %s did not answer: %w", cmd, b.app.Home, ctx.Err()),
			ctxClasses(ctx.Err()))
	case !exited:
		// The CLI never ran: the app is not installed where it was found.
		return classed(fmt.Errorf("herdr-app do %s: %w", cmd, err), []error{terminal.ErrUnsupported})
	case ee.ExitCode() == 1:
		return fmt.Errorf("herdr-app do %s: the Herdr window at %s refused: %s", cmd, b.app.Home, appError(stdout.Bytes()))
	}
	words := strings.TrimSpace(stderr.String())
	if strings.Contains(words, "no Herdr window") || strings.Contains(words, "hung up") {
		return classed(fmt.Errorf("herdr-app do %s: %s", cmd, words), []error{terminal.ErrUnavailable})
	}
	return fmt.Errorf("herdr-app do %s: exit %d: %s", cmd, ee.ExitCode(), words)
}

// appError is the window's error words in the CLI's answer
// ({"error": "..."}), else the answer itself.
func appError(out []byte) string {
	var reply struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(out, &reply) == nil && reply.Error != "" {
		return reply.Error
	}
	return strings.TrimSpace(string(out))
}

// appEnv is env with HERDR_APP_HOME set to home alone.
func appEnv(env []string, home string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "HERDR_APP_HOME=") {
			out = append(out, kv)
		}
	}
	return append(out, "HERDR_APP_HOME="+home)
}

// FindApp is the Herdr app's CLI: herdr-app on PATH, else the link the app
// puts in ~/.local/bin (home's); "" with neither.
func FindApp(home string) string {
	if p, err := exec.LookPath("herdr-app"); err == nil {
		return p
	}
	if home == "" {
		return ""
	}
	link := filepath.Join(home, ".local", "bin", "herdr-app")
	if fi, err := os.Stat(link); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
		return link
	}
	return ""
}
