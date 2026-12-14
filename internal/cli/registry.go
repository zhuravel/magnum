package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// `magnum registry`: the three registries as files, for a move of magnum to
// another machine (the Linux port's L3). `rehome` changes the rows a daemon
// acts on that name the old machine (its pane server's ids, its slots and
// copies, its data dir), with both daemons stopped; `snapshot` copies the
// three registries consistently while the daemons run. DECISIONS "magnum
// registry rehome moves the registries to another machine".

const (
	registryUsage = "registry rehome|snapshot"
	rehomeUsage   = "registry rehome --from-data <dir> [--to-data <dir>] --endpoint <backend>:<socket> [--map <from>=<to>]... " +
		"[--reverse] [--verify] [--frozen <dir>] [--root <dir>]..."
	snapshotUsage = "registry snapshot <dir>"
)

// rehomeFlags are `registry rehome`'s flags.
type rehomeFlags struct {
	fromData, toData, endpoint, frozen string
	maps, roots                        []string
	reverse, verify                    bool
}

func newRegistryCmd(c *Context) *cobra.Command {
	cmd := newCommand(groupDaemon, registryUsage, "the registries as files: move them to another machine, or copy them",
		"The three registries (magnum.db, factory/agents.db and factory/factory.db in the data dir) as files, for a move of "+
			"magnum to another machine and back. With no subcommand it prints its usage.",
		func([]string) int {
			return inspUsage(c, "registry", "name a subcommand: rehome or snapshot", registryUsage)
		})
	var f rehomeFlags
	rehome := newCommand("", strings.TrimPrefix(rehomeUsage, "registry "), "rewrite the registries copied from another machine for this one",
		"Rewrite the registries copied from another machine for this one, with both daemons stopped (it holds their locks while "+
			"it runs and refuses while either runs, or while a registry is at another build's schema). In magnum.db and "+
			"factory/agents.db it forgets every pane id (live sessions become lost and resume by their conversation), drops the "+
			"routed bindings of the panes and the moves that wait, and records where the config puts the panes, which must be "+
			"--endpoint (herdr, rex or herdr-core, and the server's socket): the first tick then moves nothing. It marks every "+
			"pool slot and factory copy removed and closes their open assignments (no folder or database is touched: they are "+
			"the other machine's), rewrites the --from-data prefix to --to-data (default: this install's data dir), and each "+
			"--map's, in the run, proposal and critique folders, the sessions' working directories and path variables, the "+
			"assignments' paths and the clones' paths, and fails the requests that wait for a daemon. The drain record stays. "+
			"It prints the rows it changed per table and writes one event per table. Run again it changes nothing; it refuses a "+
			"registry last rehomed to another place than --from-data, unless it is this rehome again with no daemon run since.\n\n"+
			"--reverse brings the registries back to the machine they left: --frozen names the copy of its own registries "+
			"taken after both daemons stopped, right before they left (a `magnum registry snapshot` folder). It and --verify refuse a "+
			"layout whose data dir holds its state dir (MAGNUM_HOME's): the check trusts the state dir's QA walker shims, which "+
			"a copy of the data dir would bring from the other machine. It first checks "+
			"the copies, and --verify runs the checks alone, writing nothing, with --reverse too: a record of the rehome to "+
			"--from-data (a registry that never left is refused), SQLite's integrity_check with trusted_schema off, a schema "+
			"equal to a freshly migrated one of this build (no extra trigger or view, whatever its name), every path under "+
			"this machine's roots (the data, state and config dirs, the checkout, the pools' and copies' folders and main "+
			"clones, the clone roots, the scratch roots, the staging mirrors, each --root) once the maps are applied and ~ "+
			"expanded, or the frozen registry's own value, and every variable of a session's env one magnum writes, with "+
			"the value magnum writes where the variable can run code (a refusal never shows an env value). Then it "+
			"restores the frozen registry's slots and copies and their open assignments, removes the slots the other machine "+
			"added, holds the learn proposals that would land by themselves for you, expires the notes proposals that wait, "+
			"and holds for you every factory push decision made after the frozen registry: its card asks again.",
		func(pos []string) int { return runRegistryRehome(c, f, pos) })
	rehome.Flags().StringVar(&f.fromData, "from-data", "", "the data dir the registries were copied from")
	rehome.Flags().StringVar(&f.toData, "to-data", "", "this machine's data dir (default: this install's)")
	rehome.Flags().StringVar(&f.endpoint, "endpoint", "", "where this machine's panes are: <backend>:<socket>")
	rehome.Flags().StringArrayVar(&f.maps, "map", nil, "another path prefix to rewrite: <from>=<to> (repeatable)")
	rehome.Flags().BoolVar(&f.reverse, "reverse", false, "bring the registries back to the machine they left (needs --frozen)")
	rehome.Flags().BoolVar(&f.verify, "verify", false, "check the copies against --frozen and write nothing, also with --reverse")
	rehome.Flags().StringVar(&f.frozen, "frozen", "", "this machine's registries as they left it, daemons stopped: a `magnum registry snapshot` folder")
	rehome.Flags().StringArrayVar(&f.roots, "root", nil, "another folder a path of this machine may be under, for the check (repeatable)")
	snapshot := newCommand("", strings.TrimPrefix(snapshotUsage, "registry "), "copy the three registries into a new folder, while the daemons run",
		"Copy the three registries into dir (absent or empty), each with SQLite's VACUUM INTO over a read-only connection: a "+
			"consistent copy of each, safe while the daemons run, laid out as a data dir (magnum.db, factory/agents.db, "+
			"factory/factory.db; a registry the install lacks is skipped), the folders 0700 and the files 0600. Each copy is "+
			"consistent in itself; the three are taken one after the other, so stop the daemons first for a copy of all three "+
			"at one moment. The folder serves as `registry rehome --frozen`.",
		func(pos []string) int { return runRegistrySnapshot(c, pos) })
	cmd.AddCommand(rehome, snapshot)
	return cmd
}

// rehomeEnvPathKeys are the variables of a session's env whose values are
// paths of the machine magnum wrote there: rewritten by the maps, held to
// the roots by the reverse's check.
var rehomeEnvPathKeys = []string{scratch.EnvTMPDIR, scratch.EnvClaude, scratch.EnvDir, "GH_CONFIG_DIR", "MAGNUM_REPORT_DIR",
	"MAGNUM_HOME", "MAGNUM_CONFIG", agenthooks.EnvSocket, agenthooks.EnvBin, "CLAUDE_ENV_FILE"}

// rehomeDropKV are the kv keys that name the old machine's pane servers:
// the routed bindings and the moves that wait (the review daemon's and its
// watches').
var rehomeDropKV = []string{store.KVRoutedPanes("*"), engine.KVHerdrPanesMove, engine.KVWatchPanesMove("*")}

// rehomeInput is a checked `registry rehome`.
type rehomeInput struct {
	from, to string
	maps     []store.PrefixMap
	// review and factory are the kv herdr.panes records of magnum.db and
	// of factory/agents.db: where the config puts the panes, unbound.
	review, factory string
	frozen          string
	roots           []string
	reverse, verify bool
}

// rehomeInputs checks f against the config: absolute prefixes that do not
// hold one another, an endpoint the config puts both daemons' panes at.
func rehomeInputs(c *Context, f rehomeFlags) (rehomeInput, error) {
	in := rehomeInput{reverse: f.reverse, verify: f.verify}
	if f.fromData == "" || f.endpoint == "" {
		return in, errors.New("--from-data and --endpoint are required")
	}
	if (f.reverse || f.verify) && f.frozen == "" {
		return in, errors.New("--reverse and --verify need --frozen: this machine's registries as they left it")
	}
	if f.frozen != "" && !f.reverse && !f.verify {
		return in, errors.New("--frozen is for --reverse or --verify")
	}
	to := f.toData
	if to == "" {
		to = c.Layout.Data()
	}
	maps := []store.PrefixMap{{From: f.fromData, To: to}}
	for _, m := range f.maps {
		from, to, ok := strings.Cut(m, "=")
		if !ok {
			return in, fmt.Errorf("--map %q is not <from>=<to>", m)
		}
		maps = append(maps, store.PrefixMap{From: from, To: to})
	}
	var err error
	if in.maps, err = checkPrefixMaps(maps); err != nil {
		return in, err
	}
	in.from, in.to = in.maps[0].From, in.maps[0].To
	if in.review, in.factory, err = rehomeEndpoints(c, f.endpoint); err != nil {
		return in, err
	}
	if f.frozen != "" {
		if in.frozen, err = filepath.Abs(f.frozen); err != nil {
			return in, err
		}
	}
	for _, r := range f.roots {
		if !filepath.IsAbs(r) {
			return in, fmt.Errorf("--root %q is not an absolute path", r)
		}
		in.roots = append(in.roots, filepath.Clean(r))
	}
	return in, nil
}

// reverseLayout refuses the reverse and its check in a layout whose data
// dir holds the QA walkers' shims (in the state dir): MAGNUM_HOME's
// checkout layout, or XDG_DATA_HOME and XDG_STATE_HOME alike. The check
// trusts those shims (macEnvRules: their folders on PATH, their
// CLAUDE_ENV_FILE), and the copy of the other machine's data dir would
// bring that machine's own in their place.
func reverseLayout(l paths.Layout) error {
	data := filepath.Clean(l.Data())
	if !underAny(filepath.Clean(l.FactoryShims()), []string{data}) {
		return nil
	}
	return fmt.Errorf("this install keeps its state dir %s in its data dir %s: the check trusts the QA walkers' shims in %s, "+
		"and a copy of the other machine's data dir would bring that machine's own there\n"+
		"fix: run the reverse in a layout whose state dir is apart from its data dir (no MAGNUM_HOME, and XDG_STATE_HOME "+
		"apart from XDG_DATA_HOME), with the three registries copied into its data dir", l.State(), l.Data(), l.FactoryShims())
}

// checkPrefixMaps cleans maps and refuses one that is not two absolute
// paths, maps the file system's root, maps a prefix to itself, names a
// prefix twice, whose target is under a prefix, or whose prefix is under a
// target (either way a second run would move its paths again).
func checkPrefixMaps(maps []store.PrefixMap) ([]store.PrefixMap, error) {
	out := make([]store.PrefixMap, 0, len(maps))
	for _, m := range maps {
		if !filepath.IsAbs(m.From) || !filepath.IsAbs(m.To) {
			return nil, fmt.Errorf("%s=%s: both prefixes must be absolute paths", m.From, m.To)
		}
		m = store.PrefixMap{From: filepath.Clean(m.From), To: filepath.Clean(m.To)}
		if m.From == "/" || m.To == "/" || m.From == m.To {
			return nil, fmt.Errorf("%s=%s maps the file system's root or a prefix to itself", m.From, m.To)
		}
		if slices.ContainsFunc(out, func(o store.PrefixMap) bool { return o.From == m.From }) {
			return nil, fmt.Errorf("%s is mapped twice", m.From)
		}
		out = append(out, m)
	}
	for _, m := range out {
		for _, o := range out {
			if underAny(m.To, []string{o.From}) {
				return nil, fmt.Errorf("%s is under %s, which is rewritten too: a second run would move its paths again", m.To, o.From)
			}
			if underAny(m.From, []string{o.To}) {
				return nil, fmt.Errorf("%s is under %s, a target: a second run would move its paths again", m.From, o.To)
			}
		}
	}
	return out, nil
}

// rehomeEndpoints are the kv herdr.panes records of the review panes and
// of the factory's panes where the config puts them (unbound), once both
// are on the backend and socket of flag (<backend>:<socket>): a record of
// another place would be a move at the daemons' first tick, which waits
// forever for a server of the old machine.
func rehomeEndpoints(c *Context, flag string) (review, fac string, err error) {
	backend, socket, ok := strings.Cut(flag, ":")
	if !ok || !slices.Contains([]string{terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore}, backend) || !filepath.IsAbs(socket) {
		return "", "", fmt.Errorf("--endpoint %q is not <backend>:<socket> with herdr, rex or herdr-core and an absolute socket path", flag)
	}
	want := terminal.Endpoint{Backend: backend, Socket: filepath.Clean(socket)}
	var records []string
	for _, side := range []struct {
		name string
		b    terminal.Endpoint
	}{{"review", c.Config.ReviewPanes()}, {"factory", c.Config.FactoryPanes()}} {
		if !side.b.SameServer(want) {
			return "", "", fmt.Errorf("the config puts the %s panes on %s at %s, not on --endpoint %s: the daemon's first tick would move "+
				"them; set [panes] and the backend's socket in config.toml first", side.name, side.b.BackendName(), side.b.Socket, flag)
		}
		side.b.Scope, side.b.Instance = "", ""
		raw, err := json.Marshal(side.b.Recorded())
		if err != nil {
			return "", "", err
		}
		records = append(records, string(raw))
	}
	return records[0], records[1], nil
}

func runRegistryRehome(c *Context, f rehomeFlags, pos []string) int {
	const cmd = "registry rehome"
	if len(pos) > 0 {
		return inspUsage(c, cmd, "takes no arguments", rehomeUsage)
	}
	if c.layoutErr != nil {
		return cmdFail(c, cmd, c.layoutErr)
	}
	if err := c.LoadConfig(); err != nil {
		return cmdFail(c, cmd, err)
	}
	in, err := rehomeInputs(c, f)
	if err != nil {
		return inspUsage(c, cmd, err.Error(), rehomeUsage)
	}
	if in.reverse || in.verify {
		if err := reverseLayout(c.Layout); err != nil {
			return cmdFail(c, cmd, err)
		}
	}
	if !fsx.Exists(c.Layout.DB()) {
		return cmdFail(c, cmd, fmt.Errorf("no registry at %s: copy the other machine's data dir there first", c.Layout.DB()))
	}
	unlock, err := holdDaemonsOff(c.Layout)
	if err != nil {
		return cmdFail(c, cmd, err)
	}
	defer unlock()
	ctx := context.Background()
	if in.to != filepath.Clean(c.Layout.Data()) {
		fmt.Fprintf(c.Stdout, "note: --to-data %s is not this install's data dir %s\n", in.to, c.Layout.Data())
	}
	if in.reverse || in.verify {
		refusals, err := verifyCopy(ctx, c, in)
		if err != nil {
			return cmdFail(c, cmd, err)
		}
		if len(refusals) > 0 {
			for _, r := range refusals {
				fmt.Fprintln(c.Stderr, "refused: "+r)
			}
			fmt.Fprintf(c.Stderr, "magnum %s: the copy is refused (%d reasons); nothing was written\n", cmd, len(refusals))
			return 1
		}
		fmt.Fprintln(c.Stdout, "the copy passes the checks")
		if in.verify {
			return 0
		}
	}
	if err := applyRehome(ctx, c, in); err != nil {
		return cmdFail(c, cmd, err)
	}
	return 0
}

// holdDaemonsOff takes the operations' lock, the review daemon's lock and
// the factory daemon's for the rehome's whole run, so that no daemon (a
// unit's restart) and no slot operation starts on the registries while it
// writes, and refuses when one is held or a pidfile names a live daemon.
// ops.lock comes first, as acquireOps takes it: a review daemon that starts
// while the rehome holds its lock then sees ops.lock held and exits
// non-zero for launchd to start it again (engine's lockHeld), never 0 as
// "already running".
func holdDaemonsOff(l paths.Layout) (func(), error) {
	for _, d := range []struct {
		name string
		pid  func() (int, error)
		is   func(comm, args string) bool
	}{
		{"review daemon", func() (int, error) { return daemonSys.DaemonPID(l) }, engine.LooksLikeDaemon},
		{"factory daemon", func() (int, error) { return daemonSys.factoryPID(l) }, factory.LooksLikeFactoryDaemon},
	} {
		pid, _ := d.pid() // an unreadable pidfile names no daemon
		if pid == 0 {
			continue
		}
		comm, args, err := engine.ProcessCommand(context.Background(), daemonSys.runner(false, nil), pid)
		if err != nil || d.is(comm, args) {
			return nil, fmt.Errorf("the %s (pid %d) runs on this install: stop both daemons first", d.name, pid)
		}
	}
	if err := os.MkdirAll(l.State(), 0o700); err != nil {
		return nil, err
	}
	unlockOps, who, err := acquireOps(l)
	switch {
	case err != nil:
		return nil, err
	case who == opsBusy:
		return nil, opsBusyErr(l)
	case who == opsDaemon:
		return nil, fmt.Errorf("the review daemon holds %s: stop both daemons first", l.Lock())
	case who != opsMine:
		return nil, opsHolderErr(who)
	}
	unlockFactory, busy, err := engine.AcquireLock(l.FactoryLock())
	if err != nil || busy {
		unlockOps()
		if err != nil {
			return nil, fmt.Errorf("lock %s: %w", l.FactoryLock(), err)
		}
		return nil, fmt.Errorf("the factory daemon holds %s: stop both daemons first", l.FactoryLock())
	}
	return func() {
		unlockFactory()
		unlockOps()
	}, nil
}

// refuseMigration is the registries' BeforeMigrate under a rehome: a
// registry of another build's schema is refused, never migrated.
func refuseMigration(name string) func(from, to int) error {
	return func(from, to int) error {
		return fmt.Errorf("%s is at schema %d and this build's is %d: rehome it with the build that wrote it", name, from, to)
	}
}

// rehomeTarget is one registry of magnum's schema a rehome rewrites.
type rehomeTarget struct {
	name, path, frozen, panes string
}

// applyRehome opens every registry (each refused at another build's
// schema, and by recordRefusal) before it writes any, then rewrites each in
// a transaction of its own: a run cut short between two finishes when run
// again.
func applyRehome(ctx context.Context, c *Context, in rehomeInput) error {
	l := c.Layout
	targets := []rehomeTarget{{name: "magnum.db", path: l.DB(), panes: in.review}}
	if fsx.Exists(l.FactoryAgentsDB()) {
		targets = append(targets, rehomeTarget{name: "factory/agents.db", path: l.FactoryAgentsDB(), panes: in.factory})
	}
	var stores []*store.Store
	var plans []store.RehomePlan
	defer func() {
		for _, st := range stores {
			st.Close()
		}
	}()
	for _, t := range targets {
		st, err := store.OpenWith(t.path, store.Options{BeforeMigrate: refuseMigration(t.name)})
		if err != nil {
			return fmt.Errorf("%s: %w", t.name, err)
		}
		stores = append(stores, st)
		rec, ok, writes, err := st.RehomeWrites(ctx)
		if err != nil {
			return fmt.Errorf("%s: %w", t.name, err)
		}
		if why := in.recordRefusal(t.name, rec, ok, writes); why != "" {
			return errors.New(why)
		}
		if in.reverse {
			t.frozen = filepath.Join(in.frozen, strings.TrimPrefix(t.path, l.Data()+string(filepath.Separator)))
		}
		plan, err := in.storePlan(ctx, t)
		if err != nil {
			return err
		}
		plans = append(plans, plan)
	}
	var fac *registry.Registry
	facPlan := registry.RehomeFactory{From: in.from, To: in.to}
	if fsx.Exists(l.FactoryDB()) {
		r, err := registry.Open(l.FactoryDB(), registry.Options{BeforeMigrate: refuseMigration("factory/factory.db")})
		if err != nil {
			return fmt.Errorf("factory/factory.db: %w", err)
		}
		defer r.Close()
		fac = r
		if in.reverse {
			if facPlan.HoldAfter, err = frozenMaxDecision(ctx, filepath.Join(in.frozen, "factory", "factory.db")); err != nil {
				return err
			}
		}
	}
	for i, t := range targets {
		counts, err := stores[i].Rehome(ctx, plans[i])
		if err != nil {
			return fmt.Errorf("%s: %w", t.name, err)
		}
		printRehome(c, t.name, counts)
	}
	if fac == nil {
		return nil
	}
	counts, err := fac.Rehome(ctx, facPlan)
	if err != nil {
		return fmt.Errorf("factory/factory.db: %w", err)
	}
	printRehome(c, "factory/factory.db", counts)
	return nil
}

// recordRefusal is why a rehome of registry name, whose last rehome is
// rec (ok: one is recorded) with writes rows written since, is refused, ""
// when it may run. A registry with no record moves on its first trip, but
// never comes back: one that never left would have its own rows overwritten
// by the frozen ones. One last put at --from-data moves on (the rows a
// daemon wrote there since are that machine's). This rehome again (the
// same prefixes) changes nothing and finishes a run cut short, until a
// daemon writes to the registry: then it would remove the slots that daemon
// made and forget its panes. Any other record means --from-data is not
// where the registry was put last.
func (in rehomeInput) recordRefusal(name string, rec store.Rehomed, ok bool, writes int64) string {
	at := rec.At.Local().Format("2006-01-02 15:04")
	switch {
	case !ok && (in.reverse || in.verify):
		return fmt.Sprintf("%s holds no record of a rehome to %q: it never left this machine, and the frozen rows would "+
			"overwrite its own", name, in.from)
	case !ok, rec.To == in.from:
		return ""
	case rec.From == in.from && rec.To == in.to && writes == 0:
		return ""
	case rec.From == in.from && rec.To == in.to:
		return fmt.Sprintf("%s was rehomed from %q to %q at %s, and a daemon wrote %d rows to it since: a second rehome would "+
			"remove the slots it made and forget its panes", name, rec.From, rec.To, at, writes)
	}
	return fmt.Sprintf("%s was rehomed from %q to %q at %s: --from-data must be %q, where it was put last", name, rec.From, rec.To, at, rec.To)
}

// storePlan is the store's plan of target t: the reverse's restores the
// frozen registry's slots.
func (in rehomeInput) storePlan(ctx context.Context, t rehomeTarget) (store.RehomePlan, error) {
	p := store.RehomePlan{Maps: in.maps, EnvPathKeys: rehomeEnvPathKeys, EnvListKeys: []string{"PATH"}, Panes: t.panes, DropKV: rehomeDropKV,
		From: in.from, To: in.to}
	if !in.reverse {
		return p, nil
	}
	db, err := store.OpenReadOnly(t.frozen)
	if err != nil {
		return p, fmt.Errorf("the frozen %s: %w", t.name, err)
	}
	defer db.Close()
	r, err := store.ReadSlotRestore(ctx, db)
	if err != nil {
		return p, fmt.Errorf("the frozen %s: %w", t.name, err)
	}
	p.Restore, p.HoldProposals = &r, true
	return p, nil
}

// frozenMaxDecision is the highest decision id of the frozen factory
// registry at path.
func frozenMaxDecision(ctx context.Context, path string) (int64, error) {
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return 0, fmt.Errorf("the frozen factory/factory.db: %w", err)
	}
	defer db.Close()
	return registry.MaxDecisionID(ctx, db)
}

// printRehome prints what a rehome changed in the registry name.
func printRehome(c *Context, name string, counts []store.RehomeCount) {
	if len(counts) == 0 {
		fmt.Fprintf(c.Stdout, "%s: nothing to change\n", name)
		return
	}
	fmt.Fprintf(c.Stdout, "%s:\n", name)
	for _, n := range counts {
		fmt.Fprintf(c.Stdout, "  %s: %d %s\n", n.Table, n.Rows, n.What)
	}
}
