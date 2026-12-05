package evalrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/dblock"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// The scratch destinations of a trial: herdr-core's space eval and Rex's
// session eval, on sockets no test binds (the fakes answer).
var (
	hcEval  = terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "eval", Socket: "/tmp/magnum-test-hc.sock"}
	rexEval = terminal.Endpoint{Backend: terminal.BackendRex, Name: "eval", Socket: "/tmp/magnum-test-rex.sock"}
)

// opened records the endpoints a trial's app opens, each as a terminaltest
// fake.
type opened struct {
	mu  sync.Mutex
	eps []terminal.Endpoint
}

func (o *opened) open(_ *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.eps = append(o.eps, b)
	return terminaltest.NewFake(b, terminal.Traits{}), nil
}

func (o *opened) all() []terminal.Endpoint {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.eps)
}

// shortState gives d's layout a state directory at a short path, so its
// hook sockets fit (a test's own temporary directory can be too deep).
func shortState(t *testing.T, d *Deps) {
	t.Helper()
	dir, err := os.MkdirTemp("", "mgev") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's (104 bytes on macOS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	d.Layout.StateDir = dir
}

// tallyRows writes the shadow tally of an agents manager into st: the
// trial backend's rows, another backend's and herdr's own, this hour.
func tallyRows(t *testing.T, st *store.Store, backend string) {
	t.Helper()
	hour := time.Now().UTC().Truncate(time.Hour)
	rows := []map[string]any{
		{"hour": hour, "kind": "claude", "agreed": 7, "differed": 1}, // herdr's
		{"hour": hour, "kind": "claude", "panes": backend, "pair": "hooks/pane", "agreed": 9, "differed": 1},
		{"hour": hour, "kind": "codex", "panes": backend, "pair": "pane/transcript", "agreed": 2},
		{"hour": hour, "kind": "claude", "panes": "elsewhere", "pair": "hooks/pane", "agreed": 1},
	}
	b, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(context.Background(), store.KVHookAgreement, string(b)); err != nil {
		t.Fatal(err)
	}
}

// wantShadow is tallyRows' trial rows as a case records them.
var wantShadow = []eval.Shadow{{Kind: "claude", Pair: "hooks/pane", Agreed: 9, Differed: 1}, {Kind: "codex", Pair: "pane/transcript", Agreed: 2}}

// A trial's case runs its panes in the scratch destination it is given,
// herdr-core's space eval or Rex's session eval, and opens nothing else (no
// review or factory panes, no herdr); while its round runs, its agents'
// panes are made with a hook socket of the case's own, which a hook can
// reach and which is gone after; the case records its backend's shadow
// tally alone, and its progress names where its panes are.
func TestATrialCaseRunsInItsScratchDestinationAndHearsItsHooks(t *testing.T) {
	for _, dest := range []terminal.Endpoint{hcEval, rexEval} {
		t.Run(dest.Backend, func(t *testing.T) {
			f := newPostedFixture(t)
			shortState(t, &f.d)
			var o opened
			var progress []string
			f.d.Panes, f.d.backends = dest, o.open
			f.d.Progress = func(format string, args ...any) { progress = append(progress, fmt.Sprintf(format, args...)) }
			socket := f.d.Layout.EvalHookSocket(f.o.AgentTag)
			round := f.d.evalRound
			f.d.evalRound = func(ctx context.Context, a *app.App, name string, c engine.EvalCase) (pipeline.RoundResult, error) {
				if a.Panes.Binding != dest || a.Herdr != nil {
					t.Errorf("the round's panes at %+v (herdr %v), want %+v", a.Panes.Binding, a.Herdr, dest)
				}
				env, err := a.Agents.PaneEnv(nil, config.Role{Name: "claude-review"})
				if err != nil || env[agenthooks.EnvSocket] != socket {
					t.Errorf("a pane made now gets the hook socket %q (%v), want %s", env[agenthooks.EnvSocket], err, socket)
				}
				if err := agenthooks.Send(socket, agenthooks.Event{V: agenthooks.Version, Agent: agenthooks.AgentClaude,
					Name: agenthooks.NameStop, Pane: "p9"}); err != nil {
					t.Errorf("a hook cannot reach the case's socket: %v", err)
				}
				tallyRows(t, a.Store, dest.Backend)
				return round(ctx, a, name, c)
			}
			cr := RunCase(context.Background(), f.d, f.ec, f.o)
			if cr.Outcome != pipeline.OutcomeDryRun || cr.Score == nil {
				t.Fatalf("case run %+v", cr)
			}
			if got := o.all(); len(got) != 1 || got[0] != dest {
				t.Fatalf("opened %+v, want %+v alone", got, dest)
			}
			if !slices.Equal(cr.Shadow, wantShadow) {
				t.Fatalf("shadow %+v, want %+v", cr.Shadow, wantShadow)
			}
			if fsx.Exists(socket) {
				t.Fatalf("the case's hook socket %s outlived it", socket)
			}
			want := map[string]string{
				terminal.BackendHerdrCore: `reviewing in herdr-core space "eval", tab "eval widgets#3", agents tagged eval-test`,
				terminal.BackendRex:       `reviewing in Rex session "eval", window "eval widgets#3", agents tagged eval-test`,
			}[dest.Backend]
			if !slices.ContainsFunc(progress, func(p string) bool { return strings.HasPrefix(p, want) }) {
				t.Fatalf("progress %q, want %q", progress, want)
			}
		})
	}
}

// Without a destination a case replays as before: in herdr's review panes,
// with no backend off herdr opened, no hook socket and no shadow, its
// progress naming the herdr workspace. (The daemon's skill gate gives none.)
func TestACaseWithoutADestinationReplaysInHerdrAsBefore(t *testing.T) {
	f := newPostedFixture(t)
	shortState(t, &f.d)
	var progress []string
	f.d.Progress = func(format string, args ...any) { progress = append(progress, fmt.Sprintf(format, args...)) }
	f.d.backends = func(*config.Config, terminal.Endpoint) (terminal.Backend, error) {
		t.Error("a replay without a destination opened a backend off herdr")
		return nil, fmt.Errorf("no")
	}
	round := f.d.evalRound
	f.d.evalRound = func(ctx context.Context, a *app.App, name string, c engine.EvalCase) (pipeline.RoundResult, error) {
		if a.Panes.Binding.BackendName() != terminal.BackendHerdr || a.Herdr == nil {
			t.Errorf("the round's panes at %+v, want herdr's", a.Panes.Binding)
		}
		if env, _ := a.Agents.PaneEnv(nil, config.Role{Name: "claude-review"}); env[agenthooks.EnvSocket] != "" {
			t.Errorf("a pane made now gets the hook socket %q, want none", env[agenthooks.EnvSocket])
		}
		if fsx.Exists(f.d.Layout.EvalHookSocket(f.o.AgentTag)) {
			t.Error("a replay without a destination listens for hooks")
		}
		tallyRows(t, a.Store, terminal.BackendHerdrCore)
		return round(ctx, a, name, c)
	}
	cr := RunCase(context.Background(), f.d, f.ec, f.o)
	if cr.Outcome != pipeline.OutcomeDryRun || cr.Shadow != nil {
		t.Fatalf("case run %+v, want a dry run and no shadow", cr)
	}
	if want := `reviewing in herdr workspace "eval widgets#3", agents tagged eval-test (blind, nothing is posted)`; !slices.Contains(progress, want) {
		t.Fatalf("progress %q, want %q", progress, want)
	}
}

// A trial whose hook socket cannot be made (its path too long for a Unix
// socket) says so and replays without hooks: the posted case's round and a
// local round's alike, the local one in its destination too.
func TestATrialWithoutAHookSocketSaysSoAndRunsOn(t *testing.T) {
	long := filepath.Join(t.TempDir(), strings.Repeat("s", 120))
	t.Run("posted", func(t *testing.T) {
		f := newPostedFixture(t)
		var w warnings
		var o opened
		f.d.Panes, f.d.backends, f.d.Warn, f.d.Layout.StateDir = hcEval, o.open, w.warn, long
		if cr := RunCase(context.Background(), f.d, f.ec, f.o); cr.Outcome != pipeline.OutcomeDryRun {
			t.Fatalf("case run %+v", cr)
		}
		if said := w.said(); !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, "hooks of this replay's agents are not heard") }) {
			t.Fatalf("warnings %q", said)
		}
	})
	t.Run("local", func(t *testing.T) {
		var w warnings
		var o opened
		d := Deps{Layout: paths.Layout{Home: t.TempDir(), StateDir: long}, Config: testConfig(t), Panes: rexEval, backends: o.open, Warn: w.warn,
			Runner: &execx.Fake{}}
		layout := d.Layout
		layout.Scratch = t.TempDir()
		storetest.Seed(t, layout.DB())
		if _, err := d.runLocalRound(context.Background(), d.Config, layout, "local-abcdef", engine.LocalRound{}); err == nil {
			t.Fatal("an empty local round ran")
		}
		if got := o.all(); len(got) != 1 || got[0] != rexEval {
			t.Fatalf("the local round opened %+v, want %+v alone", got, rexEval)
		}
		if said := w.said(); !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, "hooks of this replay's agents are not heard") }) {
			t.Fatalf("warnings %q", said)
		}
	})
}

// A local round of a trial records its backend's shadow tally from the
// round's registry, which its engine left; outside a trial it records none.
func TestALocalRoundOfATrialRecordsItsShadow(t *testing.T) {
	for _, trial := range []bool{true, false} {
		d, _ := localFixture(t, cleanResult)
		if trial {
			d.Panes = hcEval
		}
		round := d.localRound
		d.localRound = func(ctx context.Context, cfg *config.Config, l paths.Layout, tag string, lr engine.LocalRound) (pipeline.RoundResult, error) {
			tallyRows(t, storetest.OpenFile(t, l.DB()), terminal.BackendHerdrCore)
			return round(ctx, cfg, l, tag, lr)
		}
		res, err := RunLocal(context.Background(), d, localCase(t, 1))
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool][]eval.Shadow{true: wantShadow}[trial]; !slices.Equal(res.Shadow, want) {
			t.Fatalf("trial %v: shadow %+v, want %+v", trial, res.Shadow, want)
		}
	}
}

// A trial's local round that ended before it opened a registry has no
// shadow: nothing is read, said or left at the registry's path.
func TestALocalRoundOfATrialThatOpenedNoRegistryHasNoShadow(t *testing.T) {
	d, _ := localFixture(t, cleanResult)
	d.Panes = rexEval
	var warned []string
	d.Warn = func(format string, args ...any) { warned = append(warned, fmt.Sprintf(format, args...)) }
	var db string
	d.localRound = func(_ context.Context, _ *config.Config, l paths.Layout, _ string, _ engine.LocalRound) (pipeline.RoundResult, error) {
		db = l.DB()
		return pipeline.RoundResult{}, errors.New("no identity")
	}
	res, err := RunLocal(context.Background(), d, localCase(t, 1))
	if err != nil {
		t.Fatal(err)
	}
	if res.Shadow != nil || len(warned) != 0 || fsx.Exists(db) {
		t.Fatalf("shadow %+v, warnings %q, registry left %v; want none", res.Shadow, warned, fsx.Exists(db))
	}
}

// A local case replayed in a trial records its round's shadow tally with
// the case, as a posted case does.
func TestALocalCaseOfATrialRecordsItsRoundsShadow(t *testing.T) {
	f := newReplayFixture(t, questionResult)
	f.d.Panes = rexEval
	round := f.d.localRound
	f.d.localRound = func(ctx context.Context, cfg *config.Config, l paths.Layout, tag string, lr engine.LocalRound) (pipeline.RoundResult, error) {
		tallyRows(t, storetest.OpenFile(t, l.DB()), terminal.BackendRex)
		return round(ctx, cfg, l, tag, lr)
	}
	o := Options{RunDir: filepath.Join(RunsRoot(f.d.Layout), "20261205-120000"), AgentTag: "eval-test"}
	cr := RunCase(context.Background(), f.d, localEvalCase(t), o)
	if cr.Outcome != pipeline.OutcomeDryRun || !slices.Equal(cr.Shadow, wantShadow) {
		t.Fatalf("case run %+v, want a dry run with its shadow %+v", cr, wantShadow)
	}
}

// A trial keeps the case's lock: its replay waits for another replay of the
// case, whatever backend that one runs on, and starts nothing meanwhile.
func TestATrialWaitsForAnotherReplayOfItsCase(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	held, err := dblock.Acquire(context.Background(), caseLock(l, "x"), dblock.Holder{Command: "run 20261205-100000", PID: os.Getpid()}, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	var o opened
	d := Deps{Layout: l, Config: testConfig(t), Panes: hcEval, backends: o.open}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	cr := RunCase(ctx, d, widgetsCase(), lockOptions(l, "20261205-100001"))
	if cr.Outcome != OutcomeError || !strings.Contains(cr.Error, "waiting for another replay of case x") || len(o.all()) != 0 {
		t.Fatalf("case run %+v (opened %+v), want it waiting for the case's lock and nothing opened", cr, o.all())
	}
}
