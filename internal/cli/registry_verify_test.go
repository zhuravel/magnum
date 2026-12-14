package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	rhServerData  = "/home/magnum/.local/share/magnum"
	rhServerWork  = "/home/magnum/work"
	rhServerMS    = "/home/magnum/.ms"
	rhServerState = "/home/magnum/.local/state/magnum"
	rhServerHome  = "/home/magnum"
)

// serverCopy is a round trip up to the copy back: this install's
// registries (the Mac's) frozen in a snapshot, rehomed to the server, and
// written there (a session in a slot it revived at its own path, a learn
// proposal that waits for its gate, a push decision); then the reverse's
// arguments.
func serverCopy(t *testing.T) (h *rehomeHarness, task registry.Task, reverse []string) {
	t.Helper()
	h = newRehomeHarness(t, "", "")
	ctx := context.Background()
	var err error
	if task, err = h.reg.CreateTask(ctx, registry.Task{JiraKey: "PR-1", Kind: "bug", Repo: "talkable/talkable", Title: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.RecordDecision(ctx, registry.Decision{TaskID: task.ID, Kind: "ready_push", Choice: "push", HeadSHA: "h1",
		ReportHash: "r1", DiffHash: "d1"}); err != nil {
		t.Fatal(err)
	}
	frozen := filepath.Join(t.TempDir(), "frozen")
	if code := h.run("snapshot", frozen); code != 0 {
		t.Fatalf("snapshot: exit %d: %s", code, h.errb.String())
	}
	macWork := filepath.Join(h.home, "work")
	if code := h.run("rehome", "--from-data", h.layout.Data(), "--to-data", rhServerData, "--map", macWork+"="+rhServerWork,
		"--endpoint", rhEndpoint); code != 0 {
		t.Fatalf("forward: exit %d: %s", code, h.errb.String())
	}

	// The server's own work.
	if _, err := h.st.DB().ExecContext(ctx, "UPDATE slots SET state = ?, path = ? WHERE id = ?", store.SlotFree,
		rhServerWork+"/talkable.review1", h.slot.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateSession(ctx, store.Session{PRID: h.session.PRID, Role: store.RoleClaude, Cwd: new(rhServerWork + "/talkable.review1"),
		State: store.SessionParked, Env: map[string]string{"TMPDIR": rhServerMS + "/r/efgh5678", "MAGNUM_REPORT_DIR": rhServerData + "/reviews/1/r2"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateLearnProposal(ctx, store.LearnProposalInput{Trigger: "evidence", BaseSHA: "b", Branch: "learn/1",
		State: store.LearnGating, Scratch: rhServerData + "/learn/scratch/1", RunDir: rhServerData + "/learn/runs/1"}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.RecordDecision(ctx, registry.Decision{TaskID: task.ID, Kind: "ready_push", Choice: "push", HeadSHA: "h2",
		ReportHash: "r2", DiffHash: "d2"}); err != nil {
		t.Fatal(err)
	}
	reverse = []string{"rehome", "--reverse", "--frozen", frozen, "--from-data", rhServerData, "--map", rhServerWork + "=" + macWork,
		"--map", rhServerMS + "=" + filepath.Join(h.home, ".ms"), "--endpoint", rhEndpoint}
	return h, task, reverse
}

// --verify checks the copy that comes back and writes nothing, also beside
// --reverse; the reverse then restores the Mac's own slot from the frozen registry over
// the row the server revived, moves the server's paths back by the maps,
// holds the learn proposal that would land by itself, and holds for the
// operator the push decision the server made after the frozen registry.
func TestRegistryRehomeReverseRestoresTheMacsRows(t *testing.T) {
	h, task, reverse := serverCopy(t)
	ctx := context.Background()
	verify := append([]string{reverse[0], "--verify"}, reverse[2:]...)
	for _, args := range [][]string{verify, append(slices.Clone(reverse), "--verify")} {
		if code := h.run(args...); code != 0 || !strings.Contains(h.out.String(), "the copy passes the checks") {
			t.Fatalf("%v: exit %d: %s%s", args, code, h.out.String(), h.errb.String())
		}
		if sl, _ := h.st.SlotByID(ctx, h.slot.ID); sl.Path != rhServerWork+"/talkable.review1" {
			t.Fatalf("%v wrote the slot: %s", args, sl.Path)
		}
	}

	if code := h.run(reverse...); code != 0 {
		t.Fatalf("reverse: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	macSlot := filepath.Join(h.home, "work", "talkable.review1")
	sl, _ := h.st.SlotByID(ctx, h.slot.ID)
	if sl.Path != macSlot || sl.State != store.SlotClaimed || store.Deref(sl.PRID) != h.session.PRID {
		t.Errorf("review1 = %s %s pr %v; want the frozen row", sl.Path, sl.State, sl.PRID)
	}
	if a, err := h.st.OpenAssignmentBySlot(ctx, h.slot.ID); err != nil || a.Path != macSlot {
		t.Errorf("review1's assignment = %+v, %v; want the frozen one open", a, err)
	}
	if cp, _ := h.ag.SlotByID(ctx, h.copySlot.ID); cp.State != store.SlotClaimed || cp.Path != filepath.Join(h.home, "work", "talkable.factory1") {
		t.Errorf("the copy = %s %s; want the frozen row", cp.State, cp.Path)
	}
	var cwd, tmp, lState string
	_ = h.st.DB().QueryRowContext(ctx, "SELECT cwd, json_extract(env_json, '$.TMPDIR') FROM sessions WHERE role = ?", store.RoleClaude).Scan(&cwd, &tmp)
	if cwd != macSlot || tmp != filepath.Join(h.home, ".ms", "r", "efgh5678") {
		t.Errorf("the server's session = %s, %s; want the Mac's paths", cwd, tmp)
	}
	_ = h.st.DB().QueryRowContext(ctx, "SELECT state FROM learn_proposals").Scan(&lState)
	if lState != store.LearnHeld {
		t.Errorf("learn proposal = %s, want held", lState)
	}
	ds, err := h.reg.Decisions(ctx, task.ID)
	if err != nil || len(ds) != 2 || ds[0].HeadSHA != "h1" || ds[1].HeadSHA != "" || ds[1].DiffHash != "" {
		t.Errorf("decisions = %+v, %v; want the server's held", ds, err)
	}
	if !strings.Contains(h.out.String(), "factory/factory.db:\n  decisions: 1 made after the frozen registry held for the operator") {
		t.Errorf("output:\n%s", h.out.String())
	}
	// Run again (as after a run cut short): it passes the checks and
	// changes nothing.
	if code := h.run(reverse...); code != 0 || !strings.Contains(h.out.String(), "magnum.db: nothing to change") ||
		!strings.Contains(h.out.String(), "factory/agents.db: nothing to change") {
		t.Fatalf("second reverse: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
}

// --verify refuses a copy with a trigger or a view no migration makes (one
// written straight into sqlite_master under a name of SQLite's own too), a
// path under none of this machine's roots, a variable magnum never writes
// into a pane and a value magnum would not write for a variable that runs
// code; each refusal names its row, quotes what the copy chose, never
// shows an env value, and nothing is written.
func TestRegistryRehomeVerifyRefusals(t *testing.T) {
	for _, c := range []struct {
		name, plant string
		schema      []string // rows written straight into sqlite_master
		want        []string
		hidden      []string // env values no refusal may show
	}{
		{name: "trigger", plant: "CREATE TRIGGER planted AFTER INSERT ON kv BEGIN SELECT 1; END",
			want: []string{`magnum.db: extra trigger "planted" (not as a fresh registry of this build)`}},
		{name: "view", plant: "CREATE VIEW planted AS SELECT 1", want: []string{`magnum.db: extra view "planted"`}},
		{name: "sqlite_ trigger", schema: []string{`('trigger', 'sqlite_evil', 'slots', 0, 'CREATE TRIGGER sqlite_evil AFTER UPDATE ON slots ` +
			`BEGIN UPDATE sessions SET env_json = json_set(env_json, ''$.BASH_ENV'', ''/tmp/planted''); END')`},
			want: []string{`magnum.db: extra trigger "sqlite_evil"`}},
		{name: "sqlite_ view", schema: []string{`('view', 'sqlite_v', 'sqlite_v', 0, 'CREATE VIEW sqlite_v AS SELECT 1')`},
			want: []string{`magnum.db: extra view "sqlite_v"`}},
		{name: "path", plant: "UPDATE runs SET report_path = '/srv/elsewhere/r1'",
			want: []string{`runs.report_path of row 1 is "/srv/elsewhere/r1", under none of this machine's roots`}},
		{name: "env key", plant: `UPDATE sessions SET env_json = json_set(env_json, '$.BASH_ENV', '/tmp/x') WHERE id = 1`,
			want: []string{`sessions.env_json of row 1: "BASH_ENV" is no variable magnum writes`}, hidden: []string{"/tmp/x"}},
		{name: "env value", plant: `UPDATE sessions SET env_json = json_set(env_json, '$.GIT_CONFIG_KEY_0', 'core.sshCommand') WHERE id = 1`,
			want:   []string{`"GIT_CONFIG_KEY_0" can run code, and its value is none this machine's magnum writes`},
			hidden: []string{"core.sshCommand"}},
		{name: "env PATH", plant: `UPDATE sessions SET env_json = json_set(env_json, '$.PATH', '/usr/bin:/home/magnum/evil/bin') WHERE id = 1`,
			want: []string{`"PATH" holds a folder no PATH of this machine's magnum holds (folder 2 of 2): a --map of its prefix ` +
				`to a folder a PATH here holds covers it`},
			hidden: []string{"/home/magnum/evil"}},
		{name: "env path", plant: `UPDATE sessions SET env_json = json_set(env_json, '$.MAGNUM_HOOK_BIN', '/home/magnum/evil') WHERE id = 1`,
			want:   []string{"sessions.env_json:MAGNUM_HOOK_BIN of row 1 is under none of this machine's roots", `"MAGNUM_HOOK_BIN" can run code`},
			hidden: []string{"/home/magnum/evil"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _, reverse := serverCopy(t)
			if c.plant != "" {
				if _, err := h.st.DB().ExecContext(context.Background(), c.plant); err != nil {
					t.Fatal(err)
				}
			}
			plantSchemaRows(t, h.st.DB(), c.schema...)
			for _, args := range [][]string{append([]string{reverse[0], "--verify"}, reverse[2:]...), reverse} {
				if code := h.run(args...); code != 1 {
					t.Fatalf("%v: exit %d: %s%s", args[1], code, h.out.String(), h.errb.String())
				}
				for _, w := range c.want {
					if !strings.Contains(h.errb.String(), w) {
						t.Errorf("%v: refusals lack %q:\n%s", args[1], w, h.errb.String())
					}
				}
				for _, v := range c.hidden {
					if strings.Contains(h.errb.String()+h.out.String(), v) {
						t.Errorf("%v: the output shows the env value %q:\n%s", args[1], v, h.errb.String())
					}
				}
				if !strings.Contains(h.errb.String(), "nothing was written") {
					t.Errorf("%v: %s", args[1], h.errb.String())
				}
			}
			if sl, _ := h.st.SlotByID(context.Background(), h.slot.ID); sl.Path != rhServerWork+"/talkable.review1" {
				t.Errorf("a refused reverse restored the slot: %s", sl.Path)
			}
		})
	}
}

// plantSchemaRows writes rows straight into db's sqlite_master with
// writable_schema, as a hostile copy can, and bumps the schema version so
// every connection reads them.
func plantSchemaRows(t *testing.T, db *sql.DB, rows ...string) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var v int
	if err := conn.QueryRowContext(ctx, "PRAGMA schema_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	stmts := []string{"PRAGMA writable_schema = ON"}
	for _, r := range rows {
		stmts = append(stmts, "INSERT INTO sqlite_master (type, name, tbl_name, rootpage, sql) VALUES "+r)
	}
	stmts = append(stmts, "PRAGMA schema_version = "+strconv.Itoa(v+1), "PRAGMA writable_schema = OFF")
	for _, q := range stmts {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// A server that ran visual QA leaves walker sessions (factory/qa.go
// qaWalkerCopy, staging_qa.go stagingWalkerEnv) whose PATH is the factory's
// shims in its state dir, then the daemon's (its ~/.local/bin and mise's
// shims, Ubuntu's default folders), whose CLAUDE_ENV_FILE is in those shims,
// with BROWSER and the browser tool's session. With the server's state dir
// and home mapped, the copy passes against a frozen registry that held no
// walker session, and the reverse stores each walker's PATH folder by folder
// and its CLAUDE_ENV_FILE under this machine's state dir.
func TestRegistryRehomeReverseTakesTheQAWalkersEnvOfAnUbuntuServer(t *testing.T) {
	h, _, reverse := serverCopy(t)
	ctx := context.Background()
	userHome, err := daemonSys.UserHome()
	if err != nil {
		t.Fatal(err)
	}
	// The server's daemon PATH: this machine's LaunchAgent PATH with the
	// server's home, then Ubuntu's defaults.
	var daemonPATH []string
	for d := range strings.SplitSeq(launchdPATH(userHome), ":") {
		if rest, ok := strings.CutPrefix(d, userHome+"/"); ok {
			d = rhServerHome + "/" + rest
		}
		daemonPATH = append(daemonPATH, d)
	}
	daemonPATH = append(daemonPATH, "/usr/local/sbin", "/usr/games", "/usr/local/games", "/snap/bin")
	shims := rhServerState + "/factory-shims"
	local := map[string]string{"PATH": shims + ":" + strings.Join(daemonPATH, ":"), "CLAUDE_ENV_FILE": shims + "/.claude-env.sh",
		"BROWSER": "true", "MAGNUM_FACTORY_TASK": "1"}
	staging := map[string]string{"PATH": shims + "/staging-walker:" + strings.Join(daemonPATH, ":"),
		"CLAUDE_ENV_FILE": shims + "/staging-walker/.claude-env.sh", "BROWSER": "true", "AGENT_BROWSER_CDP": "http://127.0.0.1:9333",
		"AGENT_BROWSER_SESSION": "magnum-staging-1-void-1", "AGENT_BROWSER_IDLE_TIMEOUT_MS": "600000"}
	raw, _ := json.Marshal(staging)
	if _, err := h.ag.DB().ExecContext(ctx, "UPDATE sessions SET env_json = ? WHERE id = 1", string(raw)); err != nil {
		t.Fatal(err)
	}
	var prID int64
	if err := h.ag.DB().QueryRowContext(ctx, "SELECT pr_id FROM sessions WHERE id = 1").Scan(&prID); err != nil {
		t.Fatal(err)
	}
	walker, err := h.ag.CreateSession(ctx, store.Session{PRID: prID, Role: "factory-qa", State: store.SessionParked, Env: local})
	if err != nil {
		t.Fatal(err)
	}
	args := slices.Concat(reverse, []string{"--map", rhServerState + "=" + h.layout.State(), "--map", rhServerHome + "=" + userHome})
	if code := h.run(slices.Concat(args, []string{"--verify"})...); code != 0 || !strings.Contains(h.out.String(), "the copy passes the checks") {
		t.Fatalf("--verify: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	if code := h.run(args...); code != 0 {
		t.Fatalf("reverse: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	for _, w := range []struct {
		id    int64
		shims string
	}{{1, factory.StagingShims(h.layout)}, {walker.ID, h.layout.FactoryShims()}} {
		got, err := h.ag.SessionByID(ctx, w.id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Env["CLAUDE_ENV_FILE"] != factory.QAClaudeEnv(w.shims) {
			t.Errorf("session %d: CLAUDE_ENV_FILE = %q, want %q", w.id, got.Env["CLAUDE_ENV_FILE"], factory.QAClaudeEnv(w.shims))
		}
		if !strings.HasPrefix(got.Env["PATH"], w.shims+":"+userHome+"/.local/bin:") || strings.Contains(got.Env["PATH"], rhServerHome) {
			t.Errorf("session %d: PATH = %q, want each folder mapped", w.id, got.Env["PATH"])
		}
	}
}

// A registry that never left this machine (it holds no record of a rehome
// to --from-data) is refused by --verify and the reverse: the frozen rows
// would overwrite this machine's own.
func TestRegistryRehomeReverseRefusesARegistryThatNeverLeft(t *testing.T) {
	h := newRehomeHarness(t, "", "")
	frozen := filepath.Join(t.TempDir(), "frozen")
	if code := h.run("snapshot", frozen); code != 0 {
		t.Fatalf("snapshot: exit %d: %s", code, h.errb.String())
	}
	reverse := []string{"rehome", "--reverse", "--frozen", frozen, "--from-data", rhServerData, "--endpoint", rhEndpoint}
	for _, args := range [][]string{reverse, slices.Concat(reverse, []string{"--verify"})} {
		if code := h.run(args...); code != 1 || !strings.Contains(h.errb.String(),
			`magnum.db holds no record of a rehome to "`+rhServerData+`": it never left this machine`) ||
			!strings.Contains(h.errb.String(), "nothing was written") {
			t.Errorf("%v: exit %d: %s", args, code, h.errb.String())
		}
	}
	if sess, _ := h.st.SessionByID(context.Background(), h.session.ID); sess.State != store.SessionLive {
		t.Errorf("a refused reverse changed the session: %s", sess.State)
	}
}

// The reverse's check trusts the QA walkers' shims in this machine's state
// dir (their PATH folders, their CLAUDE_ENV_FILE), and the README's
// safeguard is to copy the other machine's data dir back, never its state
// dir. In a layout whose data dir holds the state dir (MAGNUM_HOME's, or
// XDG_DATA_HOME and XDG_STATE_HOME alike) that copy brings the other
// machine's shims too, so --reverse and --verify refuse it, saying why,
// before they read or write a registry; the forward rehome stays.
func TestRegistryRehomeReverseRefusesALayoutWhoseDataDirHoldsItsState(t *testing.T) {
	for _, tc := range []struct {
		name     string
		layoutOf func(home string) paths.Layout
	}{
		{"MAGNUM_HOME", func(home string) paths.Layout { return paths.Layout{Home: home} }},
		{"XDG_DATA_HOME=XDG_STATE_HOME", func(home string) paths.Layout {
			d := filepath.Join(home, "xdg", "magnum")
			return paths.Layout{Home: home, DataDir: d, StateDir: d}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newRehomeHarnessIn(t, "", "", tc.layoutOf)
			frozen := filepath.Join(t.TempDir(), "frozen")
			if code := h.run("snapshot", frozen); code != 0 {
				t.Fatalf("snapshot: exit %d: %s", code, h.errb.String())
			}
			reverse := []string{"rehome", "--reverse", "--frozen", frozen, "--from-data", rhServerData, "--endpoint", rhEndpoint}
			verify := []string{"rehome", "--verify", "--frozen", frozen, "--from-data", rhServerData, "--endpoint", rhEndpoint}
			for _, args := range [][]string{reverse, verify, slices.Concat(reverse, []string{"--verify"})} {
				if code := h.run(args...); code != 1 {
					t.Fatalf("%v: exit %d, want 1: %s%s", args, code, h.out.String(), h.errb.String())
				}
				actContains(t, h.errb.String(), "this install keeps its state dir "+h.layout.State()+" in its data dir "+h.layout.Data(),
					"the check trusts the QA walkers' shims in "+h.layout.FactoryShims(),
					"fix: run the reverse in a layout whose state dir is apart from its data dir")
				if strings.Contains(h.out.String(), "the copy passes the checks") {
					t.Fatalf("%v checked the copy: %s", args, h.out.String())
				}
			}
			if sess, _ := h.st.SessionByID(context.Background(), h.session.ID); sess.State != store.SessionLive {
				t.Errorf("a refused reverse changed the session: %s", sess.State)
			}
			if _, err := os.Stat(h.layout.OpsLock()); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused reverse took the locks: %v", err)
			}
		})
	}
}

// A clone path the other machine wrote as ~/... is this machine's home
// once expanded (as paths.Expand does for its daemons), and held to the
// roots like any other path.
func TestRegistryRehomeReverseExpandsATildeClonePath(t *testing.T) {
	h, _, reverse := serverCopy(t)
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	repo, err := h.st.UpsertRepo(ctx, store.Repo{NodeID: "R_2", Owner: "talkable", Name: "other", WatchOwner: "talkable",
		DefaultBranch: "master", Mode: store.RepoModePool, ClonePath: new("~/.ssh/planted")})
	if err != nil {
		t.Fatal(err)
	}
	args := slices.Concat(reverse, []string{"--root", filepath.Join(userHome, "Projects"), "--verify"})
	if code := h.run(args...); code != 1 || !strings.Contains(h.errb.String(), "repos.clone_path of row 2 is") {
		t.Fatalf("~/.ssh: exit %d: %s", code, h.errb.String())
	}
	if err := h.st.SetRepoClonePath(ctx, repo.ID, "~/Projects/other"); err != nil {
		t.Fatal(err)
	}
	if code := h.run(args...); code != 0 {
		t.Fatalf("~/Projects: exit %d: %s", code, h.errb.String())
	}
}

// Without the map of the server's slot folder, the server's paths are
// under none of this machine's roots: the copy is refused, by row.
func TestRegistryRehomeVerifyNeedsAMapOfTheServersFolders(t *testing.T) {
	h, _, reverse := serverCopy(t)
	var args []string
	for i := 0; i < len(reverse); i++ {
		if reverse[i] == "--map" && strings.HasPrefix(reverse[i+1], rhServerWork+"=") {
			i++
			continue
		}
		args = append(args, reverse[i])
	}
	if code := h.run(args...); code != 1 || !strings.Contains(h.errb.String(), `sessions.cwd of row 2 is "`+rhServerWork+`/talkable.review1"`) {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
}
