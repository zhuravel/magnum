package cli

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
)

// The Mac's places in the tests: a home that does not exist on the test's
// machine, so its slot folders are missing as on the server.
const (
	rhMacHome   = "/Users/alice"
	rhMacData   = rhMacHome + "/.local/share/magnum"
	rhMacSocket = rhMacHome + "/.local/state/herdr-core/magnum/magnum.sock"
	rhSocket    = "/run/user/1001/herdr-core/magnum.sock"
	rhEndpoint  = "herdr-core:" + rhSocket
)

// rehomeHarness is an install whose registries were copied from another
// machine: magnum.db, the factory's agents store and its registry, seeded
// with the other machine's pane ids, slots, copies and paths.
type rehomeHarness struct {
	t         *testing.T
	c         *Context
	cfg       *config.Config
	layout    paths.Layout
	home      string
	st, ag    *store.Store
	reg       *registry.Registry
	out, errb bytes.Buffer
	session   store.Session
	slot      store.Slot
	copySlot  store.Slot
	runID     string
}

// newRehomeHarness seeds the registries with the paths of macData and
// macHome ("": this install's data dir and home, for the reverse's tests,
// whose Mac is this install). The install has the XDG layout, its data dir
// and state dir apart, as the operator's: the reverse refuses a layout
// whose data dir holds its state dir (TestRegistryRehomeReverseRefusesALayoutWhoseDataDirHoldsItsState).
func newRehomeHarness(t *testing.T, macData, macHome string) *rehomeHarness {
	t.Helper()
	return newRehomeHarnessIn(t, macData, macHome, func(home string) paths.Layout {
		return paths.Layout{Home: home, DataDir: filepath.Join(home, ".local", "share", "magnum"),
			StateDir: filepath.Join(home, ".local", "state", "magnum")}
	})
}

// newRehomeHarnessIn is newRehomeHarness in the layout that layoutOf gives
// for the install's home.
func newRehomeHarnessIn(t *testing.T, macData, macHome string, layoutOf func(home string) paths.Layout) *rehomeHarness {
	t.Helper()
	home := t.TempDir()
	layout := layoutOf(home)
	cfg := config.Defaults()
	cfg.Layout = layout
	cfg.Panes.Backend = terminal.BackendHerdrCore
	cfg.HerdrCore.Socket = rhSocket
	cfg.Pools = []config.Pool{{Repo: "talkable/talkable", MainClone: filepath.Join(home, "Projects", "talkable"), SlotName: "review{n}",
		SlotPath: filepath.Join(home, "work", "talkable.review{n}"), Base: "master", Max: 2}}
	if macData == "" {
		macData = layout.Data()
	}
	if macHome == "" {
		macHome = home
	}
	h := &rehomeHarness{t: t, cfg: cfg, layout: layout, home: home}
	if err := os.MkdirAll(layout.State(), 0o700); err != nil { // as the daemons' EnsureDirs leaves it
		t.Fatal(err)
	}
	h.c = &Context{Version: "test", Layout: layout, preset: cfg, Stdout: &h.out, Stderr: &h.errb}
	h.st = storetest.OpenFile(t, layout.DB())
	h.ag = storetest.OpenFile(t, layout.FactoryAgentsDB())
	h.reg = registrytest.OpenFile(t, layout.FactoryDB(), registry.Options{})
	h.seed(macData, macHome)
	return h
}

// seed writes what the other machine left: a live judge with its pane ids,
// its working directory and its scratch, a claimed pool slot, a run's
// report folder, the binding of its pane server and a move of a watch that
// waits, the drain record, a request; a factory copy with a parked agent
// and the factory's binding; a factory request.
func (h *rehomeHarness) seed(macData, macHome string) {
	t, ctx := h.t, context.Background()
	repo, err := h.st.UpsertRepo(ctx, store.Repo{NodeID: "R_1", Owner: "talkable", Name: "talkable", WatchOwner: "talkable",
		DefaultBranch: "master", Mode: store.RepoModePool})
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_1", Number: 1,
		URL: "https://github.com/talkable/talkable/pull/1", HeadSHA: "sha-1", GHState: store.GHOpen,
		InitialState: store.PRReviewing, Identity: "talkable-app"})
	if err != nil {
		t.Fatal(err)
	}
	pr := res.PR
	slotPath := macHome + "/work/talkable.review1"
	if h.slot, err = h.st.CreateSlot(ctx, store.Slot{Name: "review1", RepoFullName: "talkable/talkable", Kind: store.SlotKindPool,
		Path: slotPath, MainClone: macHome + "/Projects/talkable", State: store.SlotFree}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.AssignSlot(ctx, pr.ID, h.slot.ID); err != nil {
		t.Fatal(err)
	}
	if h.session, err = h.st.CreateSession(ctx, store.Session{PRID: pr.ID, Role: store.RoleJudge, HerdrPaneID: new("t1:p1"),
		HerdrWorkspaceID: new("t1"), Cwd: new(slotPath), State: store.SessionLive,
		Env: map[string]string{"TMPDIR": macHome + "/.ms/r/abcd1234", "MAGNUM_REPORT_DIR": macData + "/reviews/1/r1",
			"MAGNUM_PR_URL": pr.URL}}); err != nil {
		t.Fatal(err)
	}
	run, err := h.st.CreateRun(ctx, store.Run{PRID: pr.ID, Round: 1, Role: store.RoleJudge, SessionID: &h.session.ID, Kind: store.RunInitial,
		TargetSHA: "sha-1", Identity: "talkable-app", ReviewerLogin: "rev-ann", State: store.RunEnded,
		ReportPath: new(macData + "/reviews/1/r1"), PromptText: "p"})
	if err != nil {
		t.Fatal(err)
	}
	h.runID = run.ID
	for k, v := range map[string]string{
		store.KVHerdrPanes:                  `{"backend":"herdr-core","name":"reviews","socket":"` + rhMacSocket + `","instance":"core-1"}`,
		store.KVRoutedPanes("rex"):          `{"backend":"rex","name":"reviews","socket":"` + macHome + `/rex.sock"}`,
		engine.KVWatchPanesMove("talkable"): `{"from":"x"}`,
		engine.KVDaemonRebootDrain:          `{"boot":"b-1","keep":true}`,
	} {
		if err := h.st.SetKV(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.st.EnqueueRequest(ctx, "review", map[string]int{"pr": 1}); err != nil {
		t.Fatal(err)
	}

	agRepo, err := h.ag.UpsertRepo(ctx, store.Repo{NodeID: "R_1", Owner: "talkable", Name: "talkable", WatchOwner: "talkable",
		DefaultBranch: "master", Mode: store.RepoModePool})
	if err != nil {
		t.Fatal(err)
	}
	agRes, err := h.ag.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: agRepo.ID, NodeID: "T_1", Number: 1,
		URL: "https://github.com/talkable/talkable/pull/1", HeadSHA: "sha-1", GHState: store.GHOpen,
		InitialState: store.PRReviewing, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	copyPath := macHome + "/work/talkable.factory1"
	if h.copySlot, err = h.ag.CreateSlot(ctx, store.Slot{Name: "factory1", RepoFullName: "talkable/talkable", Kind: store.SlotKindPool,
		Path: copyPath, MainClone: macHome + "/Projects/talkable", State: store.SlotFree}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ag.AssignSlot(ctx, agRes.PR.ID, h.copySlot.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ag.CreateSession(ctx, store.Session{PRID: agRes.PR.ID, Role: "factory-coder", HerdrPaneID: new("t2:p1"),
		Cwd: new(copyPath), State: store.SessionParked, Env: map[string]string{"MAGNUM_FACTORY_TASK": "1"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.ag.SetKV(ctx, store.KVHerdrPanes, `{"backend":"herdr-core","name":"factory","socket":"`+rhMacSocket+`","instance":"core-1"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reg.EnqueueRequest(ctx, "start", map[string]string{"text": "x"}); err != nil {
		t.Fatal(err)
	}
}

func (h *rehomeHarness) run(args ...string) int {
	h.t.Helper()
	h.out.Reset()
	h.errb.Reset()
	h.c.Config = nil
	return execute(h.c, append([]string{"registry"}, args...))
}

// emptyGit is an inventory.Git with no worktree and no clone: the scan
// then reads the slot folders alone.
type emptyGit struct{}

func (emptyGit) WorktreeList(context.Context, string) ([]gitx.Worktree, error) { return nil, nil }
func (emptyGit) Status(context.Context, string) (gitx.Status, error)           { return gitx.Status{}, nil }
func (emptyGit) BranchPR(context.Context, string, string) (int, bool, error)   { return 0, false, nil }
func (emptyGit) FindClone(context.Context, string, string, string) (string, error) {
	return "", gitx.ErrNoClone
}

// lostSlots are the lost_slot findings of an inventory of st, as the
// daemon's reconcile reads them.
func lostSlots(t *testing.T, st *store.Store, cfg *config.Config) []string {
	t.Helper()
	inv, err := (&inventory.Scanner{Store: st, Git: emptyGit{}, Config: cfg}).Scan(context.Background(), inventory.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range inv.Drift {
		if f.Kind == inventory.KindLostSlot {
			out = append(out, f.Subject)
		}
	}
	return out
}

// The forward rehome on registries a Mac left, with the server's config:
// every pane id forgotten, the server's endpoint recorded in both
// registries, the slots and copies removed with their assignments closed,
// the data dir's paths moved, the requests failed, the drain record kept,
// one event per table; and then what the daemons' first tick reads gives
// no pane move (the binding is the config's, no row holds an id) and no
// lost slot (the reconcile's inventory finds none, where it found the
// Mac's slot and copy lost before).
func TestRegistryRehomeMovesTheRegistriesToTheServer(t *testing.T) {
	h := newRehomeHarness(t, rhMacData, rhMacHome)
	ctx := context.Background()
	if lost := lostSlots(t, h.st, h.cfg); len(lost) != 1 {
		t.Fatalf("before the rehome the Mac's slot is lost: %v", lost)
	}
	if lost := lostSlots(t, h.ag, h.cfg); len(lost) != 1 {
		t.Fatalf("before the rehome the Mac's copy is lost: %v", lost)
	}
	if rec, _, _ := app.RecordedPanes(ctx, h.st); panesMoveDue(rec, h.cfg.ReviewPanes()) == "" {
		t.Fatalf("before the rehome `magnum status` sees no pane move due: %+v", rec)
	}

	if code := h.run("rehome", "--from-data", rhMacData, "--endpoint", rhEndpoint); code != 0 {
		t.Fatalf("exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	out := h.out.String()
	for _, want := range []string{
		"magnum.db:\n", "  sessions: 1 pane ids forgotten (live ones lost)", "  slots: 1 marked removed", "  runs: 1 report_path rewritten",
		"  sessions: 1 env_json paths rewritten", "  requests: 1 pending ones failed", "  kv: 2 bindings and moves of panes dropped",
		"factory/agents.db:\n", "factory/factory.db:\n  requests: 1 pending ones failed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}

	data := h.layout.Data()
	sess, _ := h.st.SessionByID(ctx, h.session.ID)
	if sess.State != store.SessionLost || sess.HerdrPaneID != nil || sess.Env["MAGNUM_REPORT_DIR"] != data+"/reviews/1/r1" {
		t.Errorf("session = %s %v %v", sess.State, sess.HerdrPaneID, sess.Env)
	}
	run, _ := h.st.RunByID(ctx, h.runID)
	if store.Deref(run.ReportPath) != data+"/reviews/1/r1" {
		t.Errorf("report path = %s", store.Deref(run.ReportPath))
	}
	if v, _, _ := h.st.GetKV(ctx, engine.KVDaemonRebootDrain); v != `{"boot":"b-1","keep":true}` {
		t.Errorf("the drain record = %q, want it kept", v)
	}

	// No pane move at the first tick: each registry records the config's
	// place, and no row holds an id of another server.
	for _, side := range []struct {
		st   *store.Store
		want terminal.Endpoint
	}{{h.st, h.cfg.ReviewPanes()}, {h.ag, h.cfg.FactoryPanes()}} {
		rec, ok, err := app.RecordedPanes(ctx, side.st)
		if err != nil || !ok || !rec.Same(side.want) || rec.Socket != rhSocket || rec.Instance != "" {
			t.Errorf("recorded panes = %+v, %v, %v; want %+v unbound", rec, ok, err, side.want)
		}
		if due := panesMoveDue(rec, side.want); due != "" { // what `magnum status` warns of before the start
			t.Errorf("status sees a pane move due: %s", due)
		}
		if ids, err := side.st.PRsWithHerdrIDs(ctx); err != nil || len(ids) != 0 {
			t.Errorf("rows holding pane ids = %v, %v", ids, err)
		}
	}
	if b, to, record, err := factoryPanesAt(ctx, h.cfg, h.ag, slog.New(slog.DiscardHandler)); err != nil || to != nil || record ||
		b.Socket != rhSocket {
		t.Errorf("factoryPanesAt = %+v, move %v, record %v, %v; want no move", b, to, record, err)
	}
	// No lost slot: the reconcile reads removed rows as gone by design.
	if lost := lostSlots(t, h.st, h.cfg); len(lost) != 0 {
		t.Errorf("lost slots after the rehome: %v", lost)
	}
	if lost := lostSlots(t, h.ag, h.cfg); len(lost) != 0 {
		t.Errorf("lost copies after the rehome: %v", lost)
	}

	// Run again: nothing changes.
	if code := h.run("rehome", "--from-data", rhMacData, "--endpoint", rhEndpoint); code != 0 {
		t.Fatalf("second run: exit %d: %s", code, h.errb.String())
	}
	for _, want := range []string{"magnum.db: nothing to change", "factory/agents.db: nothing to change", "factory/factory.db: nothing to change"} {
		if !strings.Contains(h.out.String(), want) {
			t.Errorf("second run lacks %q:\n%s", want, h.out.String())
		}
	}

	// A daemon ran since: the same rehome is refused.
	time.Sleep(time.Millisecond)
	if _, err := h.st.CreateSession(ctx, store.Session{PRID: sess.PRID, Role: store.RoleJudge, State: store.SessionStarting}); err != nil {
		t.Fatal(err)
	}
	if code := h.run("rehome", "--from-data", rhMacData, "--endpoint", rhEndpoint); code != 1 ||
		!strings.Contains(h.errb.String(), "a daemon wrote 1 rows to it since") {
		t.Fatalf("after a daemon's write: exit %d: %s", code, h.errb.String())
	}
	// Another --from-data does not get past it: the registry was rehomed
	// here, from rhMacData.
	if code := h.run("rehome", "--from-data", "/Users/example/.local/share/magnum", "--endpoint", rhEndpoint); code != 1 ||
		!strings.Contains(h.errb.String(), `magnum.db was rehomed from "`+rhMacData+`" to "`+data+`"`) {
		t.Fatalf("another --from-data: exit %d: %s", code, h.errb.String())
	}
}

// The rehome refuses while a daemon holds its lock, an endpoint the config
// does not put the panes at, prefixes that would move again, and a
// registry at another build's schema; each writes nothing.
func TestRegistryRehomeRefusals(t *testing.T) {
	h := newRehomeHarness(t, rhMacData, rhMacHome)
	ctx := context.Background()
	// ops.lock comes first, as acquireOps takes it: under a slot command's
	// ops.lock the rehome touches no daemon's lock (a daemon that starts
	// while the rehome holds its lock then sees ops.lock held, and exits for
	// launchd to start it again).
	ops, held, err := engine.AcquireLock(h.layout.OpsLock())
	if err != nil || held {
		t.Fatal(err, held)
	}
	if code := h.run("rehome", "--from-data", rhMacData, "--endpoint", rhEndpoint); code != 1 ||
		!strings.Contains(h.errb.String(), "another magnum command") {
		t.Errorf("under a slot command's ops.lock: exit %d: %s", code, h.errb.String())
	}
	ops()
	for _, p := range []string{h.layout.Lock(), h.layout.FactoryLock()} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the rehome under ops.lock took %s first: %v", p, err)
		}
	}
	unlock, held, err := engine.AcquireLock(h.layout.Lock())
	if err != nil || held {
		t.Fatal(err, held)
	}
	if code := h.run("rehome", "--from-data", rhMacData, "--endpoint", rhEndpoint); code != 1 ||
		!strings.Contains(h.errb.String(), "the review daemon holds") {
		t.Errorf("under the daemon's lock: exit %d: %s", code, h.errb.String())
	}
	unlock()
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--from-data", rhMacData, "--endpoint", "herdr-core:/run/other.sock"}, "the config puts the review panes on herdr-core at " + rhSocket},
		{[]string{"--from-data", rhMacData, "--endpoint", "tmux:/x"}, "is not <backend>:<socket>"},
		{[]string{"--from-data", rhMacData, "--to-data", rhMacData + "/sub", "--endpoint", rhEndpoint}, "a second run would move its paths again"},
		{[]string{"--from-data", rhMacData, "--endpoint", rhEndpoint, "--map", h.layout.Data() + "/sub=/opt/elsewhere"},
			"a second run would move its paths again"},
		{[]string{"--from-data", "relative", "--endpoint", rhEndpoint}, "must be absolute paths"},
		{[]string{"--from-data", rhMacData, "--endpoint", rhEndpoint, "--reverse"}, "need --frozen"},
	} {
		if code := h.run(append([]string{"rehome"}, c.args...)...); code != 2 || !strings.Contains(h.errb.String(), c.want) {
			t.Errorf("%v: exit %d: %s; want %q", c.args, code, h.errb.String(), c.want)
		}
	}
	latest := store.LatestSchemaVersion()
	if _, err := h.st.DB().ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(latest-1)); err != nil {
		t.Fatal(err)
	}
	if code := h.run("rehome", "--from-data", rhMacData, "--endpoint", rhEndpoint); code != 1 ||
		!strings.Contains(h.errb.String(), "rehome it with the build that wrote it") {
		t.Errorf("an older schema: exit %d: %s", code, h.errb.String())
	}
	if _, err := h.st.DB().ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(latest)); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := h.st.GetKV(ctx, store.KVHerdrPanes); !strings.Contains(v, rhMacSocket) {
		t.Errorf("a refused rehome changed the binding: %s", v)
	}
	if sess, _ := h.st.SessionByID(ctx, h.session.ID); sess.State != store.SessionLive {
		t.Errorf("a refused rehome changed the session: %s", sess.State)
	}
}

// The snapshot copies the three registries into a new folder laid out as a
// data dir, 0700 and 0600, each whole, and refuses a folder that holds
// anything.
func TestRegistrySnapshotCopiesTheThreeRegistries(t *testing.T) {
	h := newRehomeHarness(t, rhMacData, rhMacHome)
	dir := filepath.Join(t.TempDir(), "snap")
	if code := h.run("snapshot", dir); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	for _, name := range []string{"magnum.db", "factory/agents.db", "factory/factory.db"} {
		if !strings.Contains(h.out.String(), name+": ") {
			t.Errorf("output lacks %s:\n%s", name, h.out.String())
		}
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", name, st, err)
		}
	}
	for _, d := range []string{dir, filepath.Join(dir, "factory")} {
		if st, err := os.Stat(d); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v", d, st, err)
		}
	}
	db, err := store.OpenReadOnly(filepath.Join(dir, "magnum.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var panes string
	if err := db.QueryRow("SELECT value FROM kv WHERE key = ?", store.KVHerdrPanes).Scan(&panes); err != nil || !strings.Contains(panes, rhMacSocket) {
		t.Errorf("the copy's binding = %q, %v", panes, err)
	}
	if code := h.run("snapshot", dir); code != 1 || !strings.Contains(h.errb.String(), "is not empty") {
		t.Errorf("into a folder that holds the copy: exit %d: %s", code, h.errb.String())
	}
}
