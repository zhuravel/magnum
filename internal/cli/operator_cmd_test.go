package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum operator` says whether the agent may start, today's starts
// against the cap and what the last runs found; off and on set the flag the
// daemon reads, whatever [operator] enabled says.
func TestTheOperatorCommandShowsAndSwitchesTheAgent(t *testing.T) {
	h := newActHarness(t)
	run := func(args ...string) string {
		t.Helper()
		h.out.Reset()
		if code := operatorMain(h.ctx, h.c, h.d, args); code != 0 {
			t.Fatalf("magnum operator %v = %d: %s", args, code, h.errb.String())
		}
		return h.out.String()
	}
	off := func() string {
		t.Helper()
		h.out.Reset()
		if err := operatorSwitchOff(h.ctx, &h.out, h.st, func() time.Time { return h.now }); err != nil {
			t.Fatal(err)
		}
		return h.out.String()
	}
	actContains(t, run(), "off", "[operator] enabled = false", "0 of 4")
	h.d.Cfg.Operator.Enabled = true
	actContains(t, run(), "operator agent: on", "it does not start: the version of Claude Code is not known")
	if err := h.st.SetKV(h.ctx, engine.KVKindVersion("claude"), `{"version":"2.1.346 (Claude Code)"}`); err != nil {
		t.Fatal(err)
	}
	if got := run(); strings.Contains(got, "does not start") {
		t.Errorf("with a new enough Claude Code: %s", got)
	}
	pool := &h.d.Cfg.Pools[0]
	pool.MainClone = t.TempDir()
	file := filepath.Join(pool.MainClone, "mise.local.toml")
	if err := os.WriteFile(file, []byte("[env]\n_.file = \".env\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	actContains(t, run(), "it does not start for "+pool.Repo, "cannot read every value of the pool's environment")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	h.d.Cfg.Operator.PerDay = 3
	raw, err := json.Marshal([]engine.OperatorRun{
		{ID: "1", Pool: "talkable/talkable", At: h.now.Add(-30 * time.Hour), Outcome: "it answered", Cause: "an old cause"},
		{ID: "2", Pool: "talkable/talkable", At: h.now.Add(-time.Hour), Ended: h.now.Add(-50 * time.Minute), Outcome: "it answered", Cause: "the header is gone",
			Proposal: "install jemalloc", Steps: []engine.OperatorStepResult{{Step: "repair review1", Result: "done: review1 is free"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetKV(h.ctx, engine.KVOperatorRuns, string(raw)); err != nil {
		t.Fatal(err)
	}
	got := run()
	actContains(t, got, "operator agent: on", "1 of 3", "talkable/talkable", "the header is gone", "install jemalloc", "repair review1: done: review1 is free", "an old cause")
	if strings.Index(got, "the header is gone") > strings.Index(got, "an old cause") {
		t.Errorf("the last run is not first:\n%s", got)
	}

	actContains(t, off(), "off since")
	if _, ok, _ := h.st.GetKV(h.ctx, engine.KVOperatorOff); !ok {
		t.Fatal("off set no flag")
	}
	actContains(t, run(), "operator agent: off", "magnum operator off")
	off() // twice is no error
	actContains(t, run("on"), "on")
	if _, ok, _ := h.st.GetKV(h.ctx, engine.KVOperatorOff); ok {
		t.Fatal("on left the flag")
	}
	if at, ok, _ := h.st.GetKV(h.ctx, engine.KVOperatorLastOff); !ok || at != store.FormatTime(h.now) {
		t.Errorf("the last off is %q, want it kept for the run it ends", at)
	}
	h.d.Cfg.Operator.Enabled = false
	actContains(t, run("on"), "[operator] enabled = false")
	if code := operatorMain(h.ctx, h.c, h.d, []string{"maybe"}); code != 2 {
		t.Errorf("an unknown word = %d, want 2", code)
	}
}

// The time of the last off is read once the flag is there: a run that could
// start before the flag began before that time, however long the write took.
func TestTheLastOffIsReadAfterTheFlagIsWritten(t *testing.T) {
	h := newActHarness(t)
	clock := func() time.Time {
		if _, off, _ := h.st.GetKV(h.ctx, engine.KVOperatorOff); off {
			return h.now.Add(time.Minute)
		}
		return h.now
	}
	if err := operatorSwitchOff(h.ctx, &h.out, h.st, clock); err != nil {
		t.Fatal(err)
	}
	if at, _, _ := h.st.GetKV(h.ctx, engine.KVOperatorLastOff); at != store.FormatTime(h.now.Add(time.Minute)) {
		t.Errorf("the last off is %q, want a time after the flag's write", at)
	}
}

// off works from the registry alone, when the config does not load, and in an
// agent's pane, which may never switch it on.
func TestTheOffSwitchNeedsNoConfig(t *testing.T) {
	h := newActHarnessOn(t, storetest.OpenFile)
	t.Setenv(agentPaneEnv[0], "x")
	broken := filepath.Join(h.home, "broken.toml")
	if err := os.WriteFile(broken, []byte("[operator\nenabled = maybe"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.c.preset, h.c.cfgPath = nil, broken
	if h.c.LoadConfig() == nil {
		t.Fatal("the config loads, so this test shows nothing")
	}
	actNewDeps = func(*Context, actMode) (*actDeps, error) { return nil, errors.New("it needs the config") } // the harness puts it back
	if code := execute(h.c, []string{"operator", "off", "--config", broken}); code != 0 {
		t.Errorf("off = %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), "operator agent: off since")
	if code := operatorMain(h.ctx, h.c, h.d, []string{"on"}); code == 0 {
		t.Error("an agent's pane switched it on")
	}
	if _, ok, _ := h.st.GetKV(h.ctx, engine.KVOperatorOff); !ok {
		t.Error("the flag is gone")
	}
}

// What the operator agent found stands with the failure, in `magnum status`
// and the needs list, and is never said aloud.
func TestTheOperatorAgentsNoteShowsWithItsFailure(t *testing.T) {
	_, st, d, now := statusFixture(t)
	r := engine.SharedSetup{Pool: d.Config.Pools[0].Repo, Faults: []engine.SetupFault{{Cause: absentHeader}}, Since: now.Add(-time.Hour),
		Slots:    map[string]engine.SetupSlot{"review1": {}, "review2": {}},
		Operator: &engine.OperatorNote{Cause: "brew removed the header", Proposal: "install jemalloc", At: now}}
	sharedSetupKV(t, st, r)
	rep, err := statusGather(t.Context(), d, statusOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	statusRender(&b, rep)
	actContains(t, b.String(), "brew removed the header", "install jemalloc")
	items, err := yourPauses(t.Context(), st, d.Config, now)
	if err != nil {
		t.Fatal(err)
	}
	items = slices.DeleteFunc(items, func(it needyou.Item) bool { return it.Cause != needyou.CauseSetup })
	if len(items) != 1 {
		t.Fatalf("items %+v", items)
	}
	actContains(t, items[0].Line, absentHeader, "brew removed the header", "install jemalloc")
	if strings.Contains(items[0].Words, "brew") || strings.Contains(items[0].Words, "jemalloc") {
		t.Errorf("said aloud: %q", items[0].Words)
	}
}

// doctor checks the operator agent's CLI once it is on.
func TestDoctorChecksTheOperatorAgentsKind(t *testing.T) {
	cfg := config.Defaults()
	cfg.Roles, cfg.Notes.Critic = nil, false
	if got := doctorKindUsers(cfg, "claude"); slices.Contains(got, config.OperatorRoleName) {
		t.Errorf("users %q with it off", got)
	}
	cfg.Operator.Enabled = true
	if got := doctorKinds(cfg); !slices.Contains(got, "claude") {
		t.Errorf("kinds %q, want claude", got)
	}
	if got := doctorKindUsers(cfg, "claude"); !slices.Contains(got, config.OperatorRoleName) {
		t.Errorf("users %q", got)
	}
}

// off as another user (sudo on a server) finds no registry: it must not make
// one there and say off while the daemon's agent goes on.
func TestTheOffSwitchClaimsNothingWithoutTheDaemonsRegistry(t *testing.T) {
	storetest.Serial(t)
	var out, errb bytes.Buffer
	c := &Context{Version: "test", Layout: paths.Layout{Home: t.TempDir()}, Stdout: &out, Stderr: &errb}
	if code := execute(c, []string{"operator", "off"}); code == 0 || out.Len() != 0 {
		t.Errorf("off = %d, %q; want it refused", code, out.String())
	}
	actContains(t, errb.String(), "no registry at", "the user the daemon runs as")
	if _, err := os.Stat(c.Layout.DB()); !os.IsNotExist(err) {
		t.Errorf("it made a registry: %v", err)
	}
}
