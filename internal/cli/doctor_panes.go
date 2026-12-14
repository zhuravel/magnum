package cli

// Doctor's rows of magnum's own pane servers (bridge S6): the Rex server
// its LaunchAgent runs and the herdr-core core of [herdr_core] session, for
// each backend [panes] selects and the one `magnum doctor --panes` names.
// A look never starts a server: rex runs with REX_AUTOSTART=0 and no REX_*
// of this environment, and herdr-core is the core's hello over its socket,
// never the hc CLI (whose every command but --version starts a core).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
	"github.com/zhuravel/magnum/internal/textx"
)

// doctorPaneServerList is the backends doctor checks a pane server of
// magnum's for: those [panes] backend and factory select
// (selectedPaneServers), then flag (--panes) when it names another.
func doctorPaneServerList(cfg *config.Config, flag string) []string {
	out := selectedPaneServers(cfg)
	if flag != "" && !slices.Contains(out, flag) {
		out = append(out, flag)
	}
	return out
}

// doctorPaneServers checks each pane server of d.PaneServers (doctorRex,
// doctorHerdrCore) and whether it reads the folders of magnum's panes on
// volumes other than the boot volume (doctorPaneVolumes), then where the
// factory's agents store records its panes (doctorFactoryPanes). Nothing
// while herdr runs every pane.
func doctorPaneServers(ctx context.Context, d doctorDeps) []doctorCheck {
	if len(d.PaneServers) == 0 {
		return nil
	}
	var out []doctorCheck
	for _, b := range d.PaneServers {
		if b == terminal.BackendRex {
			out = append(out, doctorRex(ctx, d)...)
		} else {
			out = append(out, doctorHerdrCore(ctx, d)...)
		}
		out = append(out, doctorPaneVolumes(ctx, d, b)...)
	}
	return append(out, doctorFactoryPanes(ctx, d)...)
}

// doctorRexCmd runs magnum's rex CLI with no server named (`rex version`,
// `rex config check`): REX_AUTOSTART=0 and env, no REX_* of this
// environment.
func doctorRexCmd(cli string, env map[string]string, args ...string) execx.Cmd {
	e := map[string]string{"REX_AUTOSTART": "0"}
	maps.Copy(e, env)
	return execx.Cmd{Name: cli, Args: args, Env: e, Unset: rexterm.EnvUnset(os.Environ()), Timeout: 10 * time.Second,
		Probe: true, NoTTY: true, Label: "doctor"}
}

// doctorRexVersion reads `<cli> version`.
func doctorRexVersion(ctx context.Context, d doctorDeps, cli string) (rexterm.Version, error) {
	out, err := doctorCmd(ctx, d, doctorRexCmd(cli, nil, "version"))
	if err != nil {
		return rexterm.Version{}, err
	}
	return rexterm.ParseVersion([]byte(out))
}

// doctorSocketRow is the "<backend> socket" row: a path a unix socket can
// hold passes, a longer one fails (socketTooLong).
func doctorSocketRow(name, key, socket string) doctorCheck {
	if err := socketTooLong(key, socket); err != nil {
		return doctorFailed(name, textx.FirstLine(err.Error()), "set "+key+" to a shorter path")
	}
	return doctorOK(name, fmt.Sprintf("%s %s is %d bytes (a unix socket's path holds at most %d)", key, inspTilde(socket), len(socket), paneSocketMax))
}

// doctorRex checks magnum's Rex server: its socket's length, the rex CLI and
// its version, init.lua's resume rules, the server's answer, its API
// revision (rexterm.MinAPI or later), its version against the CLI's, the
// API methods rexterm calls, and on macOS its version against Rex for
// Mac's bundle.
func doctorRex(ctx context.Context, d doctorDeps) []doctorCheck {
	const restart = "`magnum panes restart rex --drain` restarts magnum's Rex server on it (every program in its panes ends)"
	cfg := d.Config
	socket := cfg.Rex.Socket
	out := []doctorCheck{doctorSocketRow("rex socket", "[rex] socket", socket)}
	cli, err := rexterm.FindCLI(cfg.Rex.Binary, d.UserHome)
	if err != nil {
		return append(out, doctorFailed("rex cli", "no rex CLI: "+err.Error(), "install Rex for Mac, put rex on PATH, or set [rex] binary in config.toml"))
	}
	cliV, cerr := doctorRexVersion(ctx, d, cli)
	if cerr != nil {
		out = append(out, doctorFailed("rex cli", fmt.Sprintf("cannot read `%s version`: %v", inspTilde(cli), cerr),
			"set [rex] binary to Rex's CLI (rex 1.0.1 or later)"))
	} else {
		out = append(out, doctorOK("rex cli", fmt.Sprintf("rex %s at %s (API revision %d)", cliV.Version, inspTilde(cli), cliV.API)))
	}
	out = append(out, doctorRexResume(ctx, d, cli))
	srv, err := rexServerVersion(ctx, d.Run, cli, socket)
	if err != nil {
		fix := fmt.Sprintf("`magnum panes up rex` brings it up (its job: `launchctl print gui/%d/%s`, its output: %s)", os.Getuid(), rexLabel,
			inspTilde(rexLaunchdLog(d.Layout)))
		if d.Systemd != nil { // off macOS no launchd job runs it (doctor_systemd.go)
			fix = "point [rex] socket at a Rex server that runs on this server, or set [panes] backend to herdr-core"
		}
		return append(out, doctorFailed("rex server", fmt.Sprintf("magnum's Rex server does not answer on %s: %v", inspTilde(socket), err), fix))
	}
	out = append(out, doctorOK("rex server", fmt.Sprintf("magnum's Rex server answers on %s: rex %s", inspTilde(socket), srv.Version)))
	if srv.API < rexterm.MinAPI {
		out = append(out, doctorFailed("rex api", fmt.Sprintf("magnum's Rex server speaks API revision %d; magnum needs revision %d or later",
			srv.API, rexterm.MinAPI), "update Rex for Mac (or [rex] binary), then "+restart))
	} else {
		out = append(out, doctorOK("rex api", fmt.Sprintf("magnum's Rex server speaks API revision %d (%d or later)", srv.API, rexterm.MinAPI)))
	}
	switch {
	case cerr != nil:
	case cliV.Version != srv.Version:
		out = append(out, doctorWarned("rex version", fmt.Sprintf("the rex CLI is %s and magnum's server runs %s", cliV.Version, srv.Version), restart))
	default:
		out = append(out, doctorOK("rex version", "the rex CLI and magnum's server are both "+srv.Version))
	}
	out = append(out, doctorRexMethods(ctx, d, cli, socket))
	if c, ok := doctorRexForMac(ctx, d, srv, restart); ok {
		out = append(out, c)
	}
	return out
}

// doctorRexResume checks that init.lua, the config magnum's Rex server
// starts with, has no resume rules (`REX_CONFIG=<file> rex config check`):
// with one, the server would start a program again by itself, beside
// magnum.
func doctorRexResume(ctx context.Context, d doctorDeps, cli string) doctorCheck {
	const name = "rex resume"
	init := rexInitPath(d.Config)
	fix := "`magnum panes up rex` writes it; a server that runs reads it at `magnum panes restart rex --drain`"
	if _, err := d.stat(init); err != nil {
		return doctorFailed(name, fmt.Sprintf("%s is missing: magnum's Rex server would start with Rex's own resume rules, which start "+
			"programs again by themselves", inspTilde(init)), fix)
	}
	out, err := doctorCmd(ctx, d, doctorRexCmd(cli, map[string]string{"REX_CONFIG": init}, "config", "check"))
	n, perr := rexterm.ParseResumeRules([]byte(out))
	switch {
	case err != nil:
		return doctorFailed(name, fmt.Sprintf("`rex config check` refuses %s: %v", inspTilde(init), err), fix)
	case perr != nil:
		return doctorFailed(name, fmt.Sprintf("cannot read what `rex config check` says of %s: %v", inspTilde(init), perr), fix)
	case n != 0:
		return doctorFailed(name, fmt.Sprintf("%s leaves %s: magnum's Rex server would start programs again by itself", inspTilde(init),
			textx.Count(n, "resume rule", "resume rules")), fix)
	}
	return doctorOK(name, fmt.Sprintf("%s has no resume rules: only magnum brings an agent back", inspTilde(init)))
}

// doctorRexMethods checks that the server's `rex api list` has every method
// rexterm calls (rexterm.Methods).
func doctorRexMethods(ctx context.Context, d doctorDeps, cli, socket string) doctorCheck {
	const name = "rex methods"
	list, err := doctorCmd(ctx, d, rexCmd(cli, socket, "api", "list"))
	if err != nil {
		return doctorFailed(name, "cannot read `rex api list` of magnum's server: "+err.Error(), "update Rex for Mac (or [rex] binary)")
	}
	has := rexterm.ParseAPIList([]byte(list))
	var missing []string
	for _, m := range rexterm.Methods() {
		if !slices.Contains(has, m) {
			missing = append(missing, m)
		}
	}
	if len(missing) > 0 {
		return doctorFailed(name, "magnum's Rex server lacks API methods magnum calls: "+strings.Join(missing, ", "),
			"update Rex for Mac (or [rex] binary), then `magnum panes restart rex --drain`")
	}
	return doctorOK(name, fmt.Sprintf("all %d API methods magnum calls exist", len(rexterm.Methods())))
}

// doctorRexForMac compares magnum's server with the CLI in Rex for Mac's
// bundle (rexterm.MacCLI), which the app keeps up to date: a server older
// than it warns. false: not macOS, or no bundle.
func doctorRexForMac(ctx context.Context, d doctorDeps, srv rexterm.Version, restart string) (doctorCheck, bool) {
	const name = "rex for mac"
	bundle := filepath.Join(d.UserHome, rexterm.MacCLI)
	isExec := d.Executable
	if isExec == nil {
		isExec = isExecutableFile
	}
	if doctorGOOS != "darwin" || !isExec(bundle) {
		return doctorCheck{}, false
	}
	v, err := doctorRexVersion(ctx, d, bundle)
	if err != nil {
		return doctorWarned(name, "cannot read the version of Rex for Mac's CLI: "+err.Error(), "check Rex for Mac"), true
	}
	if c, ok := textx.CompareVersions(srv.Version, v.Version); ok && c < 0 {
		return doctorWarned(name, fmt.Sprintf("magnum's Rex server runs %s, older than Rex for Mac's %s", srv.Version, v.Version), restart), true
	}
	return doctorOK(name, fmt.Sprintf("magnum's Rex server runs %s; Rex for Mac's CLI is %s", srv.Version, v.Version)), true
}

// doctorHerdrCore checks the core of [herdr_core] session from its hello
// alone: its socket's length, a core that answers in protocol generation 1,
// hc hcterm.MinVersion or later, and the methods and features hcterm needs.
func doctorHerdrCore(ctx context.Context, d doctorDeps) []doctorCheck {
	const update = "update herdr-core (`hc update`), then `magnum panes restart herdr-core --drain`"
	h := d.Config.HerdrCore
	socket := inspTilde(h.Socket)
	out := []doctorCheck{doctorSocketRow("herdr-core socket", "[herdr_core] socket", h.Socket)}
	hello, err := hcHello(ctx, h.Socket)
	switch {
	case errors.Is(err, terminal.ErrUnsupported):
		return append(out, doctorFailed("herdr-core core", fmt.Sprintf("the core of session %s on %s speaks another protocol generation "+
			"than magnum's (1): %v", h.Session, socket, err), update))
	case err != nil:
		return append(out, doctorFailed("herdr-core core", fmt.Sprintf("no core of session %s answers on %s: %v", h.Session, socket, err),
			"`magnum panes up herdr-core` starts it"))
	}
	out = append(out, doctorOK("herdr-core core", fmt.Sprintf("the core of session %s answers on %s (core %s)", h.Session, socket, hello.CoreID)))
	if c, ok := textx.CompareVersions(hello.Version, hcterm.MinVersion); hello.Generation != 1 || !ok || c < 0 {
		out = append(out, doctorFailed("herdr-core version", fmt.Sprintf("the core runs hc %s (protocol generation %d); magnum needs hc %s or "+
			"later, generation 1", doctorOrUnknown(hello.Version), hello.Generation, hcterm.MinVersion), update))
	} else {
		out = append(out, doctorOK("herdr-core version", fmt.Sprintf("the core runs hc %s (protocol generation 1)", hello.Version)))
	}
	missing := doctorLacks(hello.Methods, hcterm.Methods())
	if len(missing) > 0 {
		out = append(out, doctorFailed("herdr-core methods", "the core lacks methods magnum calls: "+strings.Join(missing, ", "), update))
	} else {
		out = append(out, doctorOK("herdr-core methods", fmt.Sprintf("all %d methods magnum calls exist", len(hcterm.Methods()))))
	}
	if lacks := doctorLacks(hello.Features, hcterm.Features()); len(lacks) > 0 {
		out = append(out, doctorFailed("herdr-core features", "the core lacks features magnum needs: "+strings.Join(lacks, ", "), update))
	} else {
		out = append(out, doctorOK("herdr-core features", "the core has the features magnum needs: "+strings.Join(hcterm.Features(), ", ")))
	}
	return out
}

// doctorHerdrRunsPanes says whether herdr runs either daemon's panes
// ([panes] backend or factory): herdr's own checks (its Codex session hook)
// are magnum's concern only then.
func doctorHerdrRunsPanes(cfg *config.Config) bool {
	return cfg.PanesBackend() == terminal.BackendHerdr || cfg.PanesFactory() == terminal.BackendHerdr
}

// paneHookMinimums are the first versions of the agent CLIs whose hook
// events magnum's own panes read an agent's turn from, by kind, with the
// product's name.
var paneHookMinimums = map[string]struct{ product, version string }{
	config.KindClaude: {"Claude Code", "2.1.295"},
	config.KindCodex:  {"Codex", "0.163.0"},
}

// doctorPaneHookVersion is the "<kind> version" row while doctor checks a
// pane server of magnum's (d.PaneServers): kind's CLI, as `<kind> --version`
// said it (out, err: the read doctorAgentChecks made), warns below the
// version whose hook events those panes need, and when it cannot be read.
// false: no pane server is checked, or kind is neither claude nor codex.
func doctorPaneHookVersion(d doctorDeps, kind, out string, err error) (doctorCheck, bool) {
	least, known := paneHookMinimums[kind]
	if len(d.PaneServers) == 0 || !known {
		return doctorCheck{}, false
	}
	name := kind + " version"
	why := fmt.Sprintf("magnum's own panes (%s) read an agent's turn from its hook events, which %s has from %s on",
		strings.Join(d.PaneServers, ", "), least.product, least.version)
	fix := fmt.Sprintf("update %s to %s or later", least.product, least.version)
	v := textx.Version(out)
	if err != nil || v == "" {
		what := "no version"
		if err != nil {
			what = err.Error()
		}
		return doctorWarned(name, fmt.Sprintf("cannot read `%s --version` (%s): %s", kind, what, why), fix), true
	}
	if c, ok := textx.CompareVersions(v, least.version); !ok || c < 0 {
		return doctorWarned(name, fmt.Sprintf("%s %s is older than %s: %s", least.product, v, least.version, why), fix), true
	}
	return doctorOK(name, fmt.Sprintf("%s %s has the hook events magnum's own panes read (%s or later)", least.product, v, least.version)), true
}

// doctorLacks are the names of want that has lacks, in want's order.
func doctorLacks(has, want []string) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(has, w) {
			out = append(out, w)
		}
	}
	return out
}

// doctorFactoryPanes compares where the factory's agents store records its
// panes (kv store.KVHerdrPanes, app.ParsePanes) with where the config puts
// them (config.Config.FactoryPanes): elsewhere warns with S14's rule, since
// the factory's next start moves them (parks every session where they
// are, forgets their ids, records the config's place and restarts there),
// and says why a move that the running daemon holds waits (holds.json's
// HoldPanes). No record, no row.
func doctorFactoryPanes(ctx context.Context, d doctorDeps) []doctorCheck {
	rec, ok := readFactoryPanes(ctx, d.Layout.FactoryAgentsDB())
	if !ok {
		return nil
	}
	want := d.Config.FactoryPanes()
	if rec.Same(want) {
		return []doctorCheck{doctorOK("factory panes", "the factory's panes are recorded in "+rec.Where()+", where the config puts them")}
	}
	detail := fmt.Sprintf("the factory's agents store records its panes in %s, and the config puts them in %s: its next start moves "+
		"them there (it parks every session in %s, forgets their ids, records %s and restarts there; each conversation resumes there)",
		rec.Where(), want.Where(), rec.Where(), want.Where())
	if why := factoryMoveWaits(d.Layout); why != "" {
		detail += "; the move waits: " + why
	}
	return []doctorCheck{doctorWarned("factory panes", detail,
		"`magnum factory install --drain` starts the move once the work in flight ends; to stay, set [panes] back to "+rec.Where())}
}

// factoryMoveWaits is why the running factory daemon's move of its panes
// waits (holds.json's HoldPanes, the part after "nothing new starts; "),
// "" when it holds none.
func factoryMoveWaits(l paths.Layout) string {
	hs, _ := factory.ReadHolds(l) // unread: no move known to wait
	for _, h := range hs {
		if h.Kind == factory.HoldPanes {
			if _, why, ok := strings.Cut(h.Reason, "nothing new starts; "); ok {
				return why
			}
			return h.Reason
		}
	}
	return ""
}

// readFactoryPanes reads the factory's record of its panes from its agents
// store at path, read-only; false when there is none or it names no
// destination.
func readFactoryPanes(ctx context.Context, path string) (terminal.Endpoint, bool) {
	if _, err := os.Stat(path); err != nil {
		return terminal.Endpoint{}, false
	}
	db, err := sql.Open("sqlite", registryReadOnlyDSN(path))
	if err != nil {
		return terminal.Endpoint{}, false
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, completeTimeout)
	defer cancel()
	var raw string
	if db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, store.KVHerdrPanes).Scan(&raw) != nil {
		return terminal.Endpoint{}, false
	}
	b, err := app.ParsePanes(raw)
	return b, err == nil
}
