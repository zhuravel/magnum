package cli

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// evalPanesTest is the panes harness for `eval run --panes`: magnum's own
// git runs through its fake too, and nothing answers on either server
// unless a test says so (rules first).
func evalPanesTest(t *testing.T, rules ...execx.Rule) *daemonGroupTest {
	t.Helper()
	dt := panesTest(t, rules...)
	old := evalSys
	t.Cleanup(func() { evalSys = old })
	evalSys.Runner = dt.fake
	return dt
}

// hcUpAt makes a core answer on the harness's herdr-core socket alone.
func hcUpAt(t *testing.T) *[]string {
	t.Helper()
	var asked []string
	daemonSys.HCHello = func(_ context.Context, socket string) (hcterm.Hello, error) {
		asked = append(asked, socket)
		if socket != testHCSocket {
			return hcterm.Hello{}, errors.New("no core")
		}
		return hcterm.Hello{Generation: 1, Version: hcterm.MinVersion, CoreID: "c1"}, nil
	}
	return &asked
}

// `eval run --panes herdr-core` while magnum's core session is down
// refuses before anything: it says to bring the session up with `magnum
// panes up herdr-core`, makes no run and runs nothing.
func TestEvalRunOnHerdrCoreRefusesWhileItsSessionIsDown(t *testing.T) {
	dt := evalPanesTest(t)
	corpus := evalCorpusOf(t, "geo", "example/widgets#3")
	if code := dt.run("eval", "run", "--panes", "herdr-core", "--corpus", corpus); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %s", code, dt.stderr)
	}
	if err := dt.stderr.String(); !strings.Contains(err, "`magnum panes up herdr-core`") || !strings.Contains(err, "session magnum") {
		t.Fatalf("stderr %q, want the bring-up hint", err)
	}
	if runs, err := eval.ListRuns(evalRunsRoot(dt.ctx.Layout)); err != nil || len(runs) != 0 {
		t.Fatalf("runs %+v, %v; want none", runs, err)
	}
	if strings.Contains(dt.stdout.String(), "geo") {
		t.Fatalf("a case started: %s", dt.stdout)
	}
}

// `eval run --panes rex` while magnum's Rex server does not answer refuses
// the same way, with `magnum panes up rex`.
func TestEvalRunOnRexRefusesWhileItsServerIsDown(t *testing.T) {
	down := daemonRuleExit([]string{"rex-cli", "-S", testRexSocket, "api", "call", "server.version"}, 1, "no server")
	dt := evalPanesTest(t, down)
	dt.fake.Rules[0].Prefix[0] = dt.rexBin() // the harness's rex CLI, known once it made it; this rule comes before its answer
	corpus := evalCorpusOf(t, "geo", "example/widgets#3")
	if code := dt.run("eval", "run", "--panes", "rex", "--corpus", corpus); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %s", code, dt.stderr)
	}
	if err := dt.stderr.String(); !strings.Contains(err, "`magnum panes up rex`") {
		t.Fatalf("stderr %q, want the bring-up hint", err)
	}
	if runs, err := eval.ListRuns(evalRunsRoot(dt.ctx.Layout)); err != nil || len(runs) != 0 {
		t.Fatalf("runs %+v, %v; want none", runs, err)
	}
}

// With its server up, a trial's run records its backend and says where its
// panes are; its cases start as any run's do (here the repository is not
// watched, so each fails before an agent).
func TestEvalRunOnAServerThatAnswersRecordsTheTrial(t *testing.T) {
	for _, backend := range []string{"herdr-core", "rex"} {
		t.Run(backend, func(t *testing.T) {
			dt := evalPanesTest(t)
			asked := hcUpAt(t)
			corpus := evalCorpusOf(t, "geo", "example/widgets#3")
			if code := dt.run("eval", "run", "--panes", backend, "--corpus", corpus); code != 0 {
				t.Fatalf("exit %d; stderr %s", code, dt.stderr)
			}
			runs, err := eval.ListRuns(evalRunsRoot(dt.ctx.Layout))
			if err != nil || len(runs) != 1 || runs[0].Panes != backend || len(runs[0].Cases) != 1 || !strings.Contains(runs[0].Cases[0].Error, "not watched") {
				t.Fatalf("runs %+v, %v; want one trial of %s", runs, err, backend)
			}
			where := map[string]string{"herdr-core": `panes in herdr-core space "eval"`, "rex": `panes in Rex session "eval"`}[backend]
			if out := dt.stdout.String(); !strings.Contains(out, where) || !strings.Contains(out, "panes "+backend) {
				t.Fatalf("stdout lacks %q and the report's panes:\n%s", where, out)
			}
			if backend == "herdr-core" && !slices.Equal(*asked, []string{testHCSocket}) {
				t.Fatalf("asked for a core on %q, want [herdr_core] socket alone", *asked)
			}
			if backend == "rex" && len(dt.fake.CallsWithPrefix(dt.rexBin(), "-S", testRexSocket, "api", "call", "server.version")) != 1 {
				t.Fatalf("calls %+v, want one look at magnum's Rex server", dt.fake.Calls)
			}
		})
	}
}

// A trial's cases replay with its destination (evalrun.Deps.Panes), and
// what each brings back of its shadow tally goes into the run's file and
// its report's shadow line.
func TestATrialsCasesReplayInItsDestinationAndRecordTheirShadow(t *testing.T) {
	dt := evalPanesTest(t)
	hcUpAt(t)
	var got []terminal.Endpoint
	evalSys.RunCase = func(_ context.Context, d evalrun.Deps, ec eval.Case, _ evalrun.Options) eval.CaseRun {
		got = append(got, d.Panes)
		return eval.CaseRun{Case: ec.Name, Outcome: pipeline.OutcomeDryRun,
			Shadow: []eval.Shadow{{Kind: "claude", Pair: "hooks/pane", Agreed: 9, Differed: 1}}}
	}
	corpus := evalCorpusOf(t, "geo", "example/widgets#3")
	if code := dt.run("eval", "run", "--panes", "herdr-core", "--corpus", corpus); code != 0 {
		t.Fatalf("exit %d; stderr %s", code, dt.stderr)
	}
	want := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "eval", Socket: testHCSocket}
	if !slices.Equal(got, []terminal.Endpoint{want}) {
		t.Fatalf("the cases replayed in %+v, want %+v", got, want)
	}
	runs, err := eval.ListRuns(evalRunsRoot(dt.ctx.Layout))
	if err != nil || len(runs) != 1 || len(runs[0].Cases) != 1 || len(runs[0].Cases[0].Shadow) != 1 {
		t.Fatalf("runs %+v, %v; want the case's shadow recorded", runs, err)
	}
	if out := dt.stdout.String(); !strings.Contains(out, "shadow (herdr-core): claude hooks/pane 90% of 10") {
		t.Fatalf("stdout lacks the shadow line:\n%s", out)
	}
}

// A trial records inputs that no build matches with a replay in the
// configured panes, one from before trials included: such a build reads no
// panes in run.json, and would take the trial for a baseline, a judge's
// baseline or the full replay a judge-only run takes its reports from (the
// S7 review's P3-2). A run in the configured panes records them as before,
// and such a build still matches it.
func TestATrialRecordsInputsNoOlderBuildMatches(t *testing.T) {
	for _, backend := range []string{"", "herdr-core", "rex"} {
		t.Run("panes "+backend, func(t *testing.T) {
			dt := evalPanesTest(t)
			hcUpAt(t)
			evalSys.RunCase = func(_ context.Context, _ evalrun.Deps, ec eval.Case, _ evalrun.Options) eval.CaseRun {
				return eval.CaseRun{Case: ec.Name, Kind: ec.Kind, PR: ec.PR, Head: ec.Head, Outcome: pipeline.OutcomeDryRun,
					ReportDir: t.TempDir(), Score: &eval.Score{Found: 1, Total: 1}}
			}
			args := []string{"run", "--corpus", evalCorpusOf(t, "geo", "example/widgets#3")}
			if backend != "" {
				args = append(args, "--panes", backend)
			}
			if code := dt.run("eval", args...); code != 0 {
				t.Fatalf("exit %d; stderr %s", code, dt.stderr)
			}
			runs, err := eval.ListRuns(evalRunsRoot(dt.ctx.Layout))
			if err != nil || len(runs) != 1 || len(runs[0].Cases) != 1 {
				t.Fatalf("runs %+v, %v; want one run of one case", runs, err)
			}
			r := runs[0]
			r.Panes = "" // as a build before trials reads it
			inputs, reviewers := evalrun.Inputs(dt.ctx.Config), evalrun.ReviewerInputs(dt.ctx.Config)
			c := eval.Case{Name: "geo", Head: r.Cases[0].Head}
			old := []eval.Run{r}
			_, _, full := eval.FullReplayFor(old, c.Name, c.Head, &eval.Run{ReviewerInputs: reviewers})
			matched := map[string]bool{
				"a baseline":       len(eval.Baselines(old, inputs, c)) > 0,
				"a judge baseline": len(eval.JudgeBaselines(old, inputs, c, r.ID)) > 0,
				"a full replay":    full,
			}
			for what, m := range matched {
				if m != (backend == "") {
					t.Errorf("an older build takes the run (inputs %q, reviewer inputs %q) for %s: %v, want %v",
						r.Inputs, r.ReviewerInputs, what, m, backend == "")
				}
			}
			if r.Inputs == "" || r.ReviewerInputs == "" {
				t.Errorf("inputs %q, reviewer inputs %q; want both recorded", r.Inputs, r.ReviewerInputs)
			}
		})
	}
}

// --panes takes rex or herdr-core alone, and never a destination the
// config gives the review or factory panes: a space or session named eval
// would be theirs.
func TestEvalRunRefusesPanesThatAreNoTrial(t *testing.T) {
	corpus := evalCorpusOf(t, "geo", "example/widgets#3")
	for _, c := range []struct {
		name, backend, want string
		edit                func(*daemonGroupTest)
	}{
		{"herdr", "herdr", "rex or herdr-core", nil},
		{"unknown", "tmux", "rex or herdr-core", nil},
		{"herdr-core's review space", "herdr-core", "review_space", func(dt *daemonGroupTest) {
			cfg := *dt.ctx.preset
			cfg.HerdrCore.ReviewSpace = "eval"
			dt.ctx.preset = &cfg
		}},
		{"Rex's factory session", "rex", "factory_session", func(dt *daemonGroupTest) {
			cfg := *dt.ctx.preset
			cfg.Rex.FactorySession = "eval"
			dt.ctx.preset = &cfg
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dt := evalPanesTest(t)
			hcUpAt(t)
			if c.edit != nil {
				c.edit(dt)
			}
			if code := dt.run("eval", "run", "--panes", c.backend, "--corpus", corpus); code == 0 {
				t.Fatalf("exit 0; stdout %s", dt.stdout)
			}
			if !strings.Contains(dt.stderr.String(), c.want) {
				t.Fatalf("stderr %q, want %q", dt.stderr, c.want)
			}
			if runs, _ := eval.ListRuns(evalRunsRoot(dt.ctx.Layout)); len(runs) != 0 {
				t.Fatalf("runs %+v, want none", runs)
			}
		})
	}
}

// The daemon's skill gate reads the runs replayed in the configured panes
// alone: a trial of another backend is no baseline, guard or full replay of
// its own.
func TestTheDaemonsGateReadsNoTrial(t *testing.T) {
	dt := evalPanesTest(t)
	if err := dt.ctx.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	root := evalRunsRoot(dt.ctx.Layout)
	for _, r := range []eval.Run{
		{ID: "20261205-100000", Started: time.Now()},
		{ID: "20261205-110000", Panes: "herdr-core", Started: time.Now()},
	} {
		if err := eval.SaveRun(filepath.Join(root, r.ID), r); err != nil {
			t.Fatal(err)
		}
	}
	var d engine.Deps
	daemonGate(dt.ctx, &app.App{Config: dt.ctx.Config, Layout: dt.ctx.Layout})(&d)
	runs, err := d.EvalRuns()
	if err != nil || len(runs) != 1 || runs[0].ID != "20261205-100000" {
		t.Fatalf("the gate's runs %+v, %v; want the run in the configured panes alone", runs, err)
	}
}
