package evalrun

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

func widgetsCase() eval.Case {
	return eval.Case{Name: "x", PR: "example/widgets#3", Owner: "example", Repo: "widgets", Number: 3, Head: strings.Repeat("ab", 20)}
}

// A case needs its run's directory as an absolute path and its run's agent tag: without the first
// its scratch registry and reports would land under the process's working directory and a refusal
// would be flagged under run ".", without the second its agents would carry the PR's own agents'
// names. Either missing fails the case before anything is read, flagged or created.
func TestRunCaseNeedsAnAbsoluteRunDirAndAnAgentTag(t *testing.T) {
	storetest.Serial(t) // t.Chdir: a case that runs anyway writes under the working directory
	cwd := t.TempDir()
	t.Chdir(cwd)
	d, run := judgeOnlyFixture(t)
	for name, o := range map[string]Options{
		"no run directory":        {AgentTag: "eval-test"},
		"a relative run dir":      {RunDir: filepath.Join("eval", "20261009-100000"), AgentTag: "eval-test"},
		"no agent tag":            {RunDir: t.TempDir()},
		"neither, judge-only too": {JudgeOnly: true},
	} {
		cr := RunCase(context.Background(), d, widgetsCase(), o)
		if cr.Outcome != OutcomeError || !strings.Contains(cr.Error, "Options.") || cr.Case != "x" {
			t.Errorf("%s: case run %+v, want an error naming the missing option", name, cr)
		}
		if o.RunDir != "" {
			if _, err := os.Stat(filepath.Join(o.RunDir, "cases")); !os.IsNotExist(err) {
				t.Errorf("%s: a scratch tree was made: %v", name, err)
			}
		}
	}
	if entries, err := os.ReadDir(cwd); err != nil || len(entries) > 0 {
		t.Errorf("the working directory holds %v (%v), want nothing", entries, err)
	}
	if _, err := os.Stat(RunsRoot(d.Layout)); !os.IsNotExist(err) {
		t.Errorf("the runs root was written: %v", err)
	}
	if len(run.Calls) > 0 {
		t.Errorf("commands ran: %v", run.Calls)
	}
}

// A case of an unwatched repository fails before anything is checked out or started: magnum would
// not know its roles or identity. So does a candidate that is no candidate.
func TestEvalCaseOfAnUnwatchedRepoFailsFirst(t *testing.T) {
	d := Deps{Layout: paths.Layout{Home: t.TempDir()}, Config: testConfig(t)}
	o := Options{RunDir: t.TempDir(), AgentTag: "eval-test"}
	cr := RunCase(context.Background(), d, widgetsCase(), o)
	if cr.Outcome != OutcomeError || !strings.Contains(cr.Error, "[[watch]]") || cr.Case != "x" || cr.Started.IsZero() {
		t.Fatalf("case run %+v", cr)
	}
	o.Candidate = t.TempDir()
	if cr := RunCase(context.Background(), d, widgetsCase(), o); cr.Outcome != OutcomeError || !strings.Contains(cr.Error, "prompts") {
		t.Fatalf("no candidate: %+v", cr)
	}
	if _, err := os.Stat(filepath.Join(o.RunDir, "cases")); !os.IsNotExist(err) {
		t.Fatalf("scratch tree created for an unwatched case: %v", err)
	}
}

// A case whose PR the live registry holds a Codex flag for is refused, with the flag's sentence,
// whether the registry is the daemon's open store or the file read-only; so is one an earlier
// replay was refused on.
func TestACaseWhosePRIsFlaggedIsRefused(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	if err := l.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	st := storetest.OpenFile(t, l.DB())
	ctx := context.Background()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_widgets", Owner: "example", Name: "widgets", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_3", Number: 3, URL: "https://github.com/example/widgets/pull/3",
		HeadSHA: strings.Repeat("ab", 20), GHState: store.GHOpen, InitialState: store.PRIneligible, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	d := Deps{Layout: l, Config: testConfig(t)}
	if why := Refused(ctx, d, widgetsCase()); why != "" {
		t.Fatalf("no flag yet: %q", why)
	}
	b, _ := json.Marshal(engine.CodexFlag{Kind: "codex", Role: "codex-judge", Run: "r-1", At: time.Date(2026, 10, 7, 9, 30, 0, 0, time.UTC)})
	if err := st.SetKV(ctx, store.KVPRCodexFlag(up.PR.ID), string(b)); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]Deps{"the file": d, "the store": {Layout: l, Config: d.Config, Store: st}} {
		if why := Refused(ctx, d, widgetsCase()); !strings.Contains(why, "Codex flagged this PR") {
			t.Errorf("%s: %q, want the flag's sentence", name, why)
		}
		if cr := RunCase(ctx, d, widgetsCase(), Options{RunDir: t.TempDir(), AgentTag: "eval-test"}); cr.Outcome != OutcomeFlagged {
			t.Errorf("%s: RunCase %+v", name, cr)
		}
	}
	other := eval.Case{Name: "y", PR: "example/gadgets#5", Owner: "example", Repo: "gadgets", Number: 5, Head: strings.Repeat("cd", 20)}
	if err := eval.MarkFlagged(RunsRoot(l), eval.Flagged{Case: "renamed", PR: other.PR, Run: "20261007-134000", Reason: "Codex refused"}); err != nil {
		t.Fatal(err)
	}
	if why := Refused(ctx, d, other); !strings.Contains(why, "flagged in run 20261007-134000") {
		t.Errorf("a PR an earlier replay was refused on: %q", why)
	}
}

// judgeOnlyFixture is a watched widgets case whose Codex gauge reads nothing, and the deps of a
// layout whose eval runs are runs; the runner fails every command and records it.
func judgeOnlyFixture(t *testing.T, runs ...eval.Run) (Deps, *execx.Fake) {
	t.Helper()
	cfg := testConfig(t)
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}, Identity: "zhuravel", PollIdentity: "zhuravel"}}
	cfg.Usage.CodexHome = t.TempDir()
	l := paths.Layout{Home: t.TempDir()}
	for _, r := range runs {
		if err := eval.SaveRun(filepath.Join(RunsRoot(l), r.ID), r); err != nil {
			t.Fatal(err)
		}
	}
	run := &execx.Fake{}
	return Deps{Layout: l, Config: cfg, Runner: run}, run
}

// A judge-only replay takes the reviewers' reports of the case's newest full replay at the same head;
// a case without one fails before anything is checked out or started, naming the case, the head and
// the run it needs. A full replay of another head, a judge-only one or one without a score is none,
// and so is one whose reviewers read other inputs than this replay's would: given no notes when this
// one gives them, or with other reviewer prompts (a candidate's that changed one). The refusal names
// the newest full replay it left out and why.
func TestAJudgeOnlyReplayWithoutAFullReplayIsRefusedBeforeAnyAgent(t *testing.T) {
	ec := widgetsCase()
	scored := &eval.Score{Found: 1, Total: 1}
	d, run := judgeOnlyFixture(t)
	reviewers := ReviewerInputs(d.Config)
	for _, r := range []eval.Run{
		{ID: "20261008-100000", ReviewerInputs: reviewers, Cases: []eval.CaseRun{{Case: ec.Name, Head: strings.Repeat("cd", 20), Outcome: "dry_run", Score: scored, ReportDir: "/x"}}},
		{ID: "20261008-110000", ReviewerInputs: reviewers, Cases: []eval.CaseRun{{Case: ec.Name, Head: ec.Head, Outcome: "dry_run", Score: scored, JudgeOnly: true, ReportDir: "/x"}}},
		{ID: "20261008-120000", ReviewerInputs: reviewers, Cases: []eval.CaseRun{{Case: ec.Name, Head: ec.Head, Outcome: "error", ReportDir: "/x"}}},
	} {
		if err := eval.SaveRun(filepath.Join(RunsRoot(d.Layout), r.ID), r); err != nil {
			t.Fatal(err)
		}
	}
	o := Options{JudgeOnly: true, RunDir: filepath.Join(RunsRoot(d.Layout), "20261009-100000"), AgentTag: "eval-test"}
	cr := RunCase(context.Background(), d, ec, o)
	if cr.Outcome != OutcomeError || !strings.Contains(cr.Error, ErrNoFullReplay.Error()) || !strings.Contains(cr.Error, `"x"`) ||
		!strings.Contains(cr.Error, ec.Head[:7]) || !strings.Contains(cr.Error, "--case x") {
		t.Fatalf("case run %+v, want the no-full-replay error naming the case, the head and the run to make", cr)
	}

	for name, c := range map[string]struct {
		stored eval.Run
		why    string
	}{
		"notes withheld": {eval.Run{ReviewerInputs: reviewers, NoNotes: true}, "given no notes"},
		"other prompts":  {eval.Run{ReviewerInputs: "0123456789ab"}, "other prompts"},
		"not recorded":   {eval.Run{}, "recorded no reviewer inputs"},
	} {
		c.stored.ID = "20261008-130000"
		c.stored.Cases = []eval.CaseRun{{Case: ec.Name, Head: ec.Head, Outcome: "dry_run", Score: scored, ReportDir: "/x"}}
		d, run := judgeOnlyFixture(t, c.stored)
		cr := RunCase(context.Background(), d, ec, o)
		if cr.Outcome != OutcomeError || !strings.Contains(cr.Error, ErrNoFullReplay.Error()) ||
			!strings.Contains(cr.Error, "run 20261008-130000") || !strings.Contains(cr.Error, c.why) || cr.ReportsRun != "" {
			t.Errorf("%s: case run %+v, want the no-full-replay error naming run 20261008-130000 and %q", name, cr, c.why)
		}
		if len(run.Calls) > 0 {
			t.Errorf("%s: commands ran: %v", name, run.Calls)
		}
	}
	if _, err := os.Stat(filepath.Join(o.RunDir, "cases")); !os.IsNotExist(err) {
		t.Fatalf("a scratch tree was made: %v", err)
	}
	if len(run.Calls) > 0 {
		t.Fatalf("commands ran: %v", run.Calls)
	}
}

// A judge-only replay whose full replay's reviewer reports are gone (its report directory pruned or
// its run removed) fails before it reads GitHub, fetches the head or adds a worktree, naming the run
// and the directory; a --no-notes replay takes the --no-notes full replay.
func TestAJudgeOnlyReplayWhoseFullReplayLostItsReportsIsRefusedBeforeGitHub(t *testing.T) {
	ec := widgetsCase()
	gone := filepath.Join(t.TempDir(), "gone")
	d, run := judgeOnlyFixture(t)
	stored := eval.Run{ID: "20261008-130000", ReviewerInputs: ReviewerInputs(d.Config), NoNotes: true,
		Cases: []eval.CaseRun{{Case: ec.Name, Head: ec.Head, Outcome: "dry_run", Score: &eval.Score{Found: 1, Total: 1}, ReportDir: gone}}}
	if err := eval.SaveRun(filepath.Join(RunsRoot(d.Layout), stored.ID), stored); err != nil {
		t.Fatal(err)
	}
	o := Options{JudgeOnly: true, NoNotes: true, RunDir: filepath.Join(RunsRoot(d.Layout), "20261009-100000"), AgentTag: "eval-test"}
	cr := RunCase(context.Background(), d, ec, o)
	if cr.Outcome != OutcomeError || !strings.Contains(cr.Error, ErrNoFullReplay.Error()) || !strings.Contains(cr.Error, "run 20261008-130000") ||
		!strings.Contains(cr.Error, gone) || cr.ReportsRun != stored.ID {
		t.Fatalf("case run %+v, want the no-full-replay error naming run %s and %s", cr, stored.ID, gone)
	}
	if len(run.Calls) > 0 {
		t.Fatalf("commands ran before the refusal: %v", run.Calls)
	}
}

// A judge-only replay copies the full replay's reviewer reports into its own report directory, each
// under its role's file, and lists a reviewer the full replay ran without a report as missing; a role
// a replay never runs (runs = "manual") is not listed.
func TestAJudgeOnlyReplayCopiesTheFullReplaysReports(t *testing.T) {
	cfg := testConfig(t)
	for i := range cfg.Roles {
		if cfg.Roles[i].Name == "claude-simplify" {
			cfg.Roles[i].Runs = config.RunsManual
		}
	}
	from, to := t.TempDir(), filepath.Join(t.TempDir(), "reviews", "abababababab")
	writeFile(t, filepath.Join(from, "claude-review.md"), "## stored claude\n")
	writeFile(t, filepath.Join(from, "codex-judge.json"), `{"status":"dry_run"}`)
	reports, err := copyReports(cfg, nil, from, to)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range reports {
		got[r.Role] = r.Status
		if r.Status == "ok" && (r.Path != filepath.Join(to, r.Role+".md") || r.Missing) {
			t.Errorf("%s: %+v, want its copy in %s", r.Role, r, to)
		}
	}
	if len(got) != 2 || got["claude-review"] != "ok" || got["codex-review"] != "missing" {
		t.Fatalf("reports %+v, want claude-review copied and codex-review missing", reports)
	}
	if b, err := os.ReadFile(filepath.Join(to, "claude-review.md")); err != nil || string(b) != "## stored claude\n" {
		t.Errorf("the copy: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(to, "codex-judge.json")); !os.IsNotExist(err) {
		t.Errorf("the full replay's judge result was copied: %v", err)
	}
}

// The judge gets a copy of the repository notes and their harness scripts in the scratch tree, so
// its rewrite never reaches the live notes; a repository without notes is not an error.
func TestEvalCopiesTheNotesIntoTheScratchTree(t *testing.T) {
	home := t.TempDir()
	live, scratch := paths.Layout{Home: home}, paths.Layout{Home: home, Scratch: t.TempDir()}
	if err := copyNotes(live, scratch, "talkable", "talkable"); err != nil {
		t.Fatalf("no notes: %v", err)
	}
	src, dir := engine.NotesPath(live, "talkable", "talkable"), engine.NotesDir(live, "talkable", "talkable")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{src: "# Notes", filepath.Join(dir, "sub", "qa.sh"): "echo qa"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyNotes(live, scratch, "talkable", "talkable"); err != nil {
		t.Fatal(err)
	}
	dst := engine.NotesPath(scratch, "talkable", "talkable")
	if !strings.HasPrefix(dst, scratch.Scratch) {
		t.Fatalf("scratch notes at %s", dst)
	}
	for p, want := range map[string]string{dst: "# Notes", filepath.Join(engine.NotesDir(scratch, "talkable", "talkable"), "sub", "qa.sh"): "echo qa"} {
		if b, err := os.ReadFile(p); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v", p, b, err)
		}
	}
}

// A case records the hashes of the notes its judge reads, from the scratch copy, and the Codex
// gauge as the account's newest session reports it.
func TestEvalRecordsTheNotesAndTheCodexGauge(t *testing.T) {
	scratch := paths.Layout{Home: t.TempDir(), Scratch: t.TempDir()}
	writeFile(t, engine.NotesPath(scratch, "example", "web"), "# Notes")
	writeFile(t, filepath.Join(engine.NotesDir(scratch, "example", "web"), "qa.sh"), "echo qa")
	got := notesHashes(scratch, "example", "web")
	if len(got) != 2 || got["web.md"] == "" || got["web/qa.sh"] == "" {
		t.Fatalf("notes hashes %v", got)
	}

	cfg := &config.Config{}
	cfg.Usage.CodexHome = t.TempDir()
	if p := codexUsed(context.Background(), cfg); p != nil {
		t.Fatalf("no sessions: gauge %v", *p)
	}
	writeFile(t, filepath.Join(cfg.Usage.CodexHome, "sessions", "2026", "10", "08", "rollout-2026-10-08T10-00-00-x.jsonl"),
		`{"timestamp":"2026-10-08T07:00:00.000Z","type":"event_msg","payload":{"type":"token_count","rate_limits":`+
			`{"primary":{"used_percent":31.0,"window_minutes":10080,"resets_at":4102444800},"secondary":null}}}`+"\n")
	if p := codexUsed(context.Background(), cfg); p == nil || *p != 31 {
		t.Fatalf("gauge %v, want 31", p)
	}
}

// A case's worktree is <Worktrees>/<case> when its options name a directory
// (the daemon's gate: paths.Layout.LearnEvalWorktrees), else
// RunsRoot/wt/<case> (`magnum eval run`'s): a gate's replay and the
// operator's of the same case never share a worktree, which each removes
// and adds again.
func TestTheGatesCaseWorktreesAreNotEvalRunsOwn(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	d := Deps{Layout: l}
	cli := caseWorktree(d, Options{}, "miss-12")
	gate := caseWorktree(d, Options{Worktrees: l.LearnEvalWorktrees()}, "miss-12")
	if cli != filepath.Join(RunsRoot(l), "wt", "miss-12") || gate != filepath.Join(l.LearnEvalWorktrees(), "miss-12") || cli == gate {
		t.Fatalf("worktrees: eval run %s, the gate %s", cli, gate)
	}
	if strings.HasPrefix(gate, RunsRoot(l)+string(filepath.Separator)) || strings.HasPrefix(gate, l.LearnWorktrees()+string(filepath.Separator)) {
		t.Fatalf("the gate's worktree %s is under the runs root or the editor's worktrees", gate)
	}
	// No [eval] worktrees: the daemon's gate gets the state directory's, as before.
	for _, cfg := range []*config.Config{nil, {}} {
		if got := GateWorktrees(l, cfg); got != l.LearnEvalWorktrees() {
			t.Fatalf("the gate's worktrees with config %v: %s, want %s", cfg, got, l.LearnEvalWorktrees())
		}
	}
	if got := caseWorktree(Deps{Layout: l, Config: &config.Config{}}, Options{}, "miss-12"); got != cli {
		t.Fatalf("eval run's worktree with no [eval] worktrees: %s, want %s", got, cli)
	}
}

// [eval] worktrees moves both replays' case worktrees under it, apart:
// `magnum eval run`'s to <worktrees>/eval/<case>, the daemon's gate's to
// <worktrees>/learn/<case>; options that name a directory still win.
func TestEvalWorktreesHoldsBothReplaysCaseWorktreesApart(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	root := filepath.Join(t.TempDir(), "magnum-eval")
	d := Deps{Layout: l, Config: &config.Config{Eval: config.Eval{Worktrees: root}}}
	cli := caseWorktree(d, Options{}, "miss-12")
	gate := caseWorktree(d, Options{Worktrees: GateWorktrees(l, d.Config)}, "miss-12")
	if cli != filepath.Join(root, "eval", "miss-12") || gate != filepath.Join(root, "learn", "miss-12") {
		t.Fatalf("worktrees: eval run %s, the gate %s; want both under %s, apart", cli, gate, root)
	}
	if got := caseWorktree(d, Options{Worktrees: "/elsewhere"}, "miss-12"); got != "/elsewhere/miss-12" {
		t.Fatalf("the options' directory: %s, want /elsewhere/miss-12", got)
	}
}
