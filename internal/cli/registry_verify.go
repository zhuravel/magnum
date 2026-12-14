package cli

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// The reverse rehome's check of the registries that come back from
// another machine, before this machine's daemons open them: a hijacked
// agent there could write to them, and a dead launch's replacement here
// replays a session's working directory and env (agents/dead_launch.go), so
// a planted BASH_ENV or NODE_OPTIONS would run on this machine. Every
// check reads the files with mode=ro and trusted_schema off and writes
// nothing; each refusal names its row.

// copyFile is one registry of the copy and its frozen counterpart.
type copyFile struct {
	name   string
	fresh  func(context.Context) ([]store.SchemaObject, error)
	latest int
	rows   bool // magnum's schema: its paths and envs are checked
}

var copyFiles = []copyFile{
	{"magnum.db", store.FreshSchema, store.LatestSchemaVersion(), true},
	{filepath.Join("factory", "agents.db"), store.FreshSchema, store.LatestSchemaVersion(), true},
	{filepath.Join("factory", "factory.db"), registry.FreshSchema, registry.LatestSchemaVersion(), false},
}

// verifyCopy is every refusal of the copy in this install's data dir
// against in.frozen: none when the reverse may write it.
func verifyCopy(ctx context.Context, c *Context, in rehomeInput) ([]string, error) {
	roots := macRoots(c.Config, c.Layout, in.roots)
	var refusals []string
	for _, f := range copyFiles {
		local, frozen := filepath.Join(c.Layout.Data(), f.name), filepath.Join(in.frozen, f.name)
		if !fsx.Exists(local) {
			if f.name == "magnum.db" {
				refusals = append(refusals, "no "+local)
			}
			continue
		}
		if !fsx.Exists(frozen) {
			refusals = append(refusals, fmt.Sprintf("the frozen registries have no %s: its slots and copies could not be restored", f.name))
			continue
		}
		got, err := checkCopyFile(ctx, f, local, frozen, in, roots, c)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.name, err)
		}
		refusals = append(refusals, got...)
	}
	return refusals, nil
}

// checkCopyFile is the refusals of one registry of the copy.
func checkCopyFile(ctx context.Context, f copyFile, local, frozen string, in rehomeInput, roots []string, c *Context) ([]string, error) {
	db, err := store.OpenReadOnly(local)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	fdb, err := store.OpenReadOnly(frozen)
	if err != nil {
		return nil, err
	}
	defer fdb.Close()
	fresh, err := f.fresh(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, side := range []struct {
		what string
		db   *sql.DB
	}{{f.name, db}, {"the frozen " + f.name, fdb}} {
		out = append(out, schemaRefusals(ctx, side.what, side.db, fresh, f.latest)...)
	}
	if len(out) > 0 || !f.rows {
		return out, nil // the rows of a file of another schema are not read
	}
	rec, ok, writes, err := store.ReadRehome(ctx, db)
	if err != nil {
		return nil, err
	}
	if why := in.recordRefusal(f.name, rec, ok, writes); why != "" {
		out = append(out, why)
	}
	paths, err := pathRefusals(ctx, f.name, db, fdb, in, roots)
	if err != nil {
		return nil, err
	}
	envs, err := envRefusals(ctx, f.name, db, fdb, in, c)
	if err != nil {
		return nil, err
	}
	return slices.Concat(out, paths, envs), nil
}

// schemaRefusals are what makes db no registry of this build: SQLite's
// integrity check, another schema version, an object a fresh migration
// does not make (an extra trigger or view above all) or makes otherwise.
func schemaRefusals(ctx context.Context, what string, db *sql.DB, fresh []store.SchemaObject, latest int) []string {
	if err := store.IntegrityCheck(ctx, db); err != nil {
		return []string{fmt.Sprintf("%s: %v", what, err)}
	}
	var out []string
	if v, err := store.UserVersion(ctx, db); err != nil || v != latest {
		out = append(out, fmt.Sprintf("%s is at schema %d, this build's is %d (%v)", what, v, latest, err))
	}
	got, err := store.SchemaObjects(ctx, db)
	if err != nil {
		return append(out, fmt.Sprintf("%s: %v", what, err))
	}
	for _, d := range store.SchemaDiff(got, fresh) {
		out = append(out, fmt.Sprintf("%s: %s (not as a fresh registry of this build)", what, d))
	}
	return out
}

// pathRefusals are the paths of db that, once the maps are applied, are
// not the frozen registry's value at the same place and, with a leading ~
// expanded to this machine's home as its daemons expand it, are under none
// of roots. A refusal quotes a column's value but never shows an env
// variable's.
func pathRefusals(ctx context.Context, name string, db, fdb *sql.DB, in rehomeInput, roots []string) ([]string, error) {
	got, err := store.ReadPaths(ctx, db, rehomeEnvPathKeys)
	if err != nil {
		return nil, err
	}
	was, err := store.ReadPaths(ctx, fdb, rehomeEnvPathKeys)
	if err != nil {
		return nil, err
	}
	frozen := make(map[string]string, len(was))
	for _, p := range was {
		frozen[p.Where()] = p.Value
	}
	var out []string
	for _, p := range got {
		v, _ := store.MapPath(p.Value, in.maps)
		if frozen[p.Where()] == v {
			continue
		}
		if v = paths.Expand(v); filepath.IsAbs(v) && underAny(filepath.Clean(v), roots) {
			continue
		}
		if strings.HasPrefix(p.Column, "env_json:") {
			out = append(out, fmt.Sprintf("%s: %s is under none of this machine's roots once mapped (its value is not shown: "+
				"add a --map or a --root)", name, p.Where()))
			continue
		}
		out = append(out, fmt.Sprintf("%s: %s is %q, under none of this machine's roots (add a --map or a --root)", name, p.Where(), v))
	}
	return out, nil
}

// underAny reports whether path p is one of roots or under one.
func underAny(p string, roots []string) bool {
	return slices.ContainsFunc(roots, func(r string) bool { return p == r || strings.HasPrefix(p, r+"/") })
}

// macRoots are the folders a path of this machine's registry may be
// under: the install's data, state and config dirs, its checkout and its
// binary's folder, the pools' and the factory copies' folders and main
// clones, the watches' clone roots, the scratch roots of all of them, the
// staging mirrors and extra.
func macRoots(cfg *config.Config, l paths.Layout, extra []string) []string {
	roots := []string{l.Data(), l.State(), l.ConfigDir(), l.Home, cfg.Staging.MirrorDir}
	if b := l.Binary(); b != "" {
		roots = append(roots, filepath.Dir(b))
	}
	var checkouts []string
	for _, p := range cfg.Pools {
		checkouts = append(checkouts, filepath.Dir(p.Path(1)), paths.Expand(p.MainClone))
	}
	for _, r := range cfg.Factory.Repos {
		p := r.Pool()
		checkouts = append(checkouts, filepath.Dir(p.Path(1)), paths.Expand(p.MainClone))
	}
	for _, w := range cfg.Watches {
		checkouts = append(checkouts, w.CloneRoot)
	}
	roots = append(roots, checkouts...)
	if home, err := daemonSys.UserHome(); err == nil {
		sp := scratch.New(scratch.Review, home)
		for _, d := range checkouts {
			if !filepath.IsAbs(d) {
				continue
			}
			if top, _, err := sp.VolumeTop(d); err == nil {
				roots = append(roots, filepath.Join(top, scratch.Top))
			}
		}
	}
	roots = append(roots, extra...)
	var out []string
	for _, r := range roots {
		if r != "" && filepath.IsAbs(r) && filepath.Clean(r) != "/" && !slices.Contains(out, filepath.Clean(r)) {
			out = append(out, filepath.Clean(r))
		}
	}
	return out
}

// envRefusals are the variables of db's session envs that magnum does not
// write, and the values of those that can run code that this machine's
// magnum would not write.
func envRefusals(ctx context.Context, name string, db, fdb *sql.DB, in rehomeInput, c *Context) ([]string, error) {
	envs, err := store.ReadSessionEnvs(ctx, db)
	if err != nil {
		return nil, err
	}
	frozen, err := store.ReadSessionEnvs(ctx, fdb)
	if err != nil {
		return nil, err
	}
	rules := macEnvRules(c.Config, c.Layout, frozen)
	var out []string
	for _, e := range envs {
		if e.Bad != "" {
			out = append(out, fmt.Sprintf("%s: sessions.env_json of row %d is %s", name, e.RowID, e.Bad))
			continue
		}
		for _, k := range slices.Sorted(maps.Keys(e.Env)) {
			if why := rules.refuse(k, e.Env[k], in.maps); why != "" {
				out = append(out, fmt.Sprintf("%s: sessions.env_json of row %d: %s", name, e.RowID, why))
			}
		}
	}
	return out, nil
}

// envRules are the variables magnum writes into a session's env and, for
// each of them that can run code (executedEnv), the values it writes.
type envRules struct {
	keys  map[string]bool
	known map[string]map[string]bool
	paths map[string]bool
	// dirs are the folders a PATH this machine writes holds: those of the
	// frozen sessions' and the config's PATHs, the LaunchAgent's, the QA
	// walkers' shims and the system's.
	dirs map[string]bool
}

// systemBinDirs are the system's folders of programs (macOS's, Homebrew's
// and Ubuntu's default PATH, which a Linux daemon's PATH and so a QA
// walker's carry), which a PATH may hold whatever this machine's sessions
// held: only root writes them.
var systemBinDirs = []string{"/usr/bin", "/bin", "/usr/sbin", "/sbin", "/usr/local/bin", "/usr/local/sbin", "/opt/homebrew/bin",
	"/opt/homebrew/sbin", "/usr/games", "/usr/local/games", "/snap/bin"}

// refuse is why variable k with value v is refused, "" when it passes. It
// quotes the variable's name (the copy chose it) and never shows its value.
func (r envRules) refuse(k, v string, m []store.PrefixMap) string {
	if !r.keys[k] {
		return fmt.Sprintf("%q is no variable magnum writes", k)
	}
	if !executedEnv(k) {
		return ""
	}
	if k == "PATH" {
		dirs := strings.Split(v, ":")
		for i, d := range dirs {
			if d, _ = store.MapPath(d, m); !r.dirs[d] {
				return fmt.Sprintf("%q holds a folder no PATH of this machine's magnum holds (folder %d of %d): a --map of its "+
					"prefix to a folder a PATH here holds covers it", k, i+1, len(dirs))
			}
		}
		return ""
	}
	if r.paths[k] {
		v, _ = store.MapPath(v, m)
	}
	if r.known[k][v] {
		return ""
	}
	return fmt.Sprintf("%q can run code, and its value is none this machine's magnum writes", k)
}

// magnumEnvKeys are the variables magnum itself writes into a pane's env
// beside those of the config and of the functions macEnvRules calls: the
// round's (engine/round.go paneEnv), the fixer's (engine/fix.go,
// factory/fix_session.go), the factory's (runtime's paneEnv, its calls,
// its QA walkers: factory/qa.go, staging_qa.go), the identities' gh
// selection (identity/app.go) and the hooks' and scratch's.
var magnumEnvKeys = []string{
	"MAGNUM_PR_URL", "MAGNUM_IDENTITY", "MAGNUM_REVIEWER_LOGIN", "MAGNUM_SELF_LOGIN", "MAGNUM_NO_FINDINGS_EVENT",
	"MAGNUM_BLOCKING_EVENT", "MAGNUM_REPORT_DIR", "MAGNUM_PUSH_BRANCH", "MAGNUM_DEFAULT_BRANCH", "MAGNUM_BASE_BRANCH",
	"MAGNUM_HOME", "MAGNUM_CONFIG", "MAGNUM_FACTORY_TASK", "MAGNUM_FACTORY_CALL", "MAGNUM_STAGING_CDP", "MAGNUM_STAGING_URL",
	"MAGNUM_STAGING_ENV", "GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN", "GH_HOST", "WT_BRANCH", "BROWSER", "PATH",
	"CLAUDE_ENV_FILE", "AGENT_BROWSER_CDP", "AGENT_BROWSER_SESSION", "AGENT_BROWSER_IDLE_TIMEOUT_MS", config.RedisOffsetEnv,
	scratch.EnvDir, scratch.EnvTMPDIR, scratch.EnvClaude, agenthooks.EnvSocket, agenthooks.EnvBin, agenthooks.EnvAgent,
}

// executedEnv reports whether a variable's value can make a program run
// code or reach another host: git's and ssh's commands and config, a
// shell's, an interpreter's or a loader's start-up, a PATH, Claude Code's
// env file, the hooks' binary, gh's host. Its value must be one this
// machine's magnum writes.
func executedEnv(k string) bool {
	switch k {
	case "PATH", "BASH_ENV", "ENV", "ZDOTDIR", "NODE_OPTIONS", "NODE_PATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "PYTHONPATH",
		"PYTHONSTARTUP", "RUBYOPT", "RUBYLIB", "PERL5OPT", "PERL5LIB", "EDITOR", "VISUAL", "PAGER", "BROWSER", "SHELL",
		"PROMPT_COMMAND", "CLAUDE_ENV_FILE", "GH_HOST", agenthooks.EnvBin:
		return true
	}
	for _, p := range []string{"GIT_", "SSH_", "DYLD_"} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return strings.HasSuffix(k, "_COMMAND") || strings.HasSuffix(k, "_ASKPASS")
}

// macEnvRules are the rules of this machine's magnum: magnumEnvKeys, the
// identities' git env (a fixer App's), the staging resolver's, the test
// runners' cap, the workspace names a per-PR worktree blanks, the config's
// role, kind, pool, repository and copy env, and every variable and value
// of the frozen registry's sessions (what this machine wrote before the
// registry left).
func macEnvRules(cfg *config.Config, l paths.Layout, frozen []store.SessionEnv) envRules {
	r := envRules{keys: map[string]bool{}, known: map[string]map[string]bool{}, paths: map[string]bool{}, dirs: map[string]bool{}}
	// The QA walkers' shims, in this machine's state dir, come first on
	// their PATH (factory/qa.go qaWalkerCopy, staging_qa.go stagingWalkerEnv),
	// then the daemon's PATH: the LaunchAgent's (launchdPATH) and the
	// system's.
	walkerShims := []string{l.FactoryShims(), factory.StagingShims(l)}
	for _, d := range slices.Concat(systemBinDirs, walkerShims) {
		r.dirs[d] = true
	}
	if home, err := daemonSys.UserHome(); err == nil && home != "" {
		for d := range strings.SplitSeq(launchdPATH(home), ":") {
			r.dirs[d] = true
		}
	}
	add := func(k, v string) {
		r.keys[k] = true
		if r.known[k] == nil {
			r.known[k] = map[string]bool{}
		}
		r.known[k][v] = true
		if k == "PATH" {
			for d := range strings.SplitSeq(v, ":") {
				r.dirs[d] = true
			}
		}
	}
	addAll := func(env map[string]string) {
		for k, v := range env {
			add(k, v)
		}
	}
	for _, k := range magnumEnvKeys {
		r.keys[k] = true
	}
	for _, k := range rehomeEnvPathKeys {
		r.paths[k] = true
	}
	for _, k := range slots.WorkspaceNameVars {
		add(k, "")
	}
	add("BROWSER", "true")
	add("GH_HOST", "github.com")
	for _, d := range walkerShims {
		add("CLAUDE_ENV_FILE", factory.QAClaudeEnv(d)) // the walkers' own, in the shims
	}
	add(agenthooks.EnvBin, l.Binary())
	addAll(config.Daemon{TestWorkers: max(cfg.Daemon.TestWorkers, 1)}.TestWorkerEnv())
	addAll(identity.FixerGitEnv(config.Identity{Kind: "app", UserID: 1, Login: "example[bot]"}))
	for _, id := range cfg.Identities {
		addAll(identity.FixerGitEnv(id))
	}
	resolver := engine.ResolvePaneEnv(l.Data(), nil)
	delete(resolver, "GH_CONFIG_DIR") // a path: held to the roots
	addAll(resolver)
	for _, role := range slices.Concat(cfg.AllRoles(), cfg.Factory.Roles) {
		addAll(cfg.RoleEnv(role))
	}
	for _, p := range cfg.Pools {
		for n := 1; n <= max(p.Max, p.Min, 1); n++ {
			addAll(p.SlotEnv(p.Slot(n)))
		}
	}
	for _, repo := range cfg.Repos {
		for k := range repo.Env {
			r.keys[k] = true
		}
	}
	for _, repo := range cfg.Factory.Repos {
		for n := 1; n <= max(repo.MaxCopies+repo.FixCopies, 1); n++ {
			addAll(repo.CopyEnv(n))
		}
	}
	for _, e := range frozen {
		addAll(e.Env)
	}
	return r
}
