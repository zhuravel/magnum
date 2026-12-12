package evalrun

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// withClaudeJudge gives cfg the built-in reserve judge, claude-judge, which testConfig leaves out:
// the judge_fallback a flagged PR's rounds go on with.
func withClaudeJudge(t *testing.T, cfg *config.Config) {
	t.Helper()
	all := config.Defaults().AllRoles()
	i := slices.IndexFunc(all, func(r config.Role) bool { return r.Name == config.RoleClaudeJudge })
	if i < 0 {
		t.Fatal("no claude-judge among the built-in roles")
	}
	cfg.Roles = append(cfg.Roles, all[i])
}

// flagWidgets writes flag f for example/widgets#3 into the live registry of l, the file a replay
// reads read-only.
func flagWidgets(t *testing.T, l paths.Layout, f engine.CodexFlag) {
	t.Helper()
	ctx := context.Background()
	st := storetest.OpenFile(t, l.DB())
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_widgets", Owner: "example", Name: "widgets", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_3", Number: 3, URL: "https://github.com/example/widgets/pull/3",
		HeadSHA: frozenHead, GHState: store.GHOpen, InitialState: store.PRIneligible, Identity: "zhuravel"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, store.KVPRCodexFlag(up.PR.ID), string(b)); err != nil {
		t.Fatal(err)
	}
}

// noCodexRound checks the one round f's engine got: none of the roles its watch runs is on Codex,
// and they are want (claude-judge judging), the roles the daemon's rounds of the flagged PR run.
func noCodexRound(t *testing.T, f *postedFixture, want ...string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cases) != 1 {
		t.Fatalf("the engine got %d rounds, want 1", len(f.cases))
	}
	roles := f.d.Config.RolesFor(&f.cases[0].Watch)
	var names []string
	for _, r := range roles {
		if r.AgentKind() == config.KindCodex {
			t.Errorf("role %s runs on Codex in the replay of a flagged PR", r.Name)
		}
		names = append(names, r.Name)
	}
	if !slices.Equal(names, want) {
		t.Errorf("the round's roles = %v, want %v", names, want)
	}
	if j := judgeReport(f.d.Config, &f.cases[0].Watch); j != "claude-judge.json" {
		t.Errorf("the round's judge writes %s, want claude-judge.json", j)
	}
}

// progressLog records f's progress lines.
func progressLog(f *postedFixture) *[]string {
	var said []string
	f.d.Progress = func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }
	return &said
}

// A posted case whose PR the live registry holds a Codex flag for replays, in `magnum eval run`
// (Options.WithoutCodex), as magnum reviews the PR now: the roles the daemon's rounds of it run,
// none of Codex's (codex-judge and codex-review left out), claude-judge judging. The run's log says
// so once, the case's record names the judge, and its inputs are its own, never the run's, so no
// replay with Codex is ever its baseline. A replay without that option (the skill gate's) is
// refused as before, with the flag's sentence, before any round.
func TestAFlaggedPRsCaseReplaysWithoutCodexAsMagnumReviewsIt(t *testing.T) {
	f := newPostedFixture(t)
	withClaudeJudge(t, f.d.Config)
	flagWidgets(t, f.d.Layout, engine.CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Run: "r-1", Fallback: "claude-judge",
		At: time.Date(2026, 11, 9, 9, 30, 0, 0, time.UTC)})
	ctx := context.Background()
	if why := Refused(ctx, f.d, f.ec); !strings.Contains(why, "Codex flagged this PR") {
		t.Errorf("Refused = %q, want the flag's sentence", why)
	}
	if cr := RunCase(ctx, f.d, f.ec, f.o); cr.Outcome != OutcomeFlagged || !strings.Contains(cr.Error, "Codex flagged this PR") || len(f.cases) > 0 {
		t.Fatalf("a replay that may not go without Codex: %+v, %d rounds", cr, len(f.cases))
	}
	f.o.WithoutCodex = true
	if why := RefusedFor(ctx, f.d, f.ec, f.o); why != "" {
		t.Fatalf("RefusedFor without Codex = %q", why)
	}
	f.o.RunDir += "-2"
	f.seed(t, f.o, f.ec.Name)
	said := progressLog(f)
	cr := RunCase(ctx, f.d, f.ec, f.o)
	if cr.Outcome != pipeline.OutcomeDryRun || cr.Score == nil {
		t.Fatalf("case run %+v", cr)
	}
	noCodexRound(t, f, "claude-review", "claude-simplify", "claude-judge")
	if cr.NoCodexJudge != "claude-judge" {
		t.Errorf("the case's record names judge %q, want claude-judge", cr.NoCodexJudge)
	}
	if cr.Inputs == "" || cr.Inputs == Inputs(f.d.Config) {
		t.Errorf("the case's inputs = %q, want its own, not the run's %q", cr.Inputs, Inputs(f.d.Config))
	}
	if in := ReplayInputs(ctx, f.d, f.ec); in != cr.Inputs {
		t.Errorf("ReplayInputs = %q, want the replay's %q (eval baseline keys the case by them)", in, cr.Inputs)
	}
	var lines []string
	for _, l := range *said {
		if strings.Contains(l, "without Codex") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "claude-judge") || !strings.Contains(lines[0], f.ec.PR) {
		t.Errorf("the run's log says %q, want one line naming the PR and claude-judge", lines)
	}
}

// A case an earlier replay of its PR was refused on (eval.FlaggedFile), with no flag in the live
// registry, replays without Codex too, with the watch's judge_fallback in the judge's place: the
// flag a refusal by Codex would set on the PR. Refused still names the earlier refusal.
func TestACaseWhoseEarlierReplayWasRefusedReplaysWithoutCodex(t *testing.T) {
	f := newPostedFixture(t)
	withClaudeJudge(t, f.d.Config)
	if err := eval.MarkFlagged(RunsRoot(f.d.Layout), eval.Flagged{Case: "renamed", PR: f.ec.PR, Run: "20261107-120000",
		Reason: "Codex refused the review"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if why := Refused(ctx, f.d, f.ec); !strings.Contains(why, "flagged in run 20261107-120000") {
		t.Errorf("Refused = %q, want the earlier refusal", why)
	}
	f.o.WithoutCodex = true
	cr := RunCase(ctx, f.d, f.ec, f.o)
	if cr.Outcome != pipeline.OutcomeDryRun || cr.NoCodexJudge != "claude-judge" {
		t.Fatalf("case run %+v", cr)
	}
	noCodexRound(t, f, "claude-review", "claude-simplify", "claude-judge")
}

// A flagged PR's case replays without Codex only when the roles the daemon's rounds of the PR run
// hold no Codex role; otherwise it is refused as before, with the flag's sentence (the earlier
// refusal for a PR a replay was refused on), and no round starts: a flag of another kind whose
// fallback judge is on Codex, a flag that names no fallback judge (the daemon holds the PR, even
// where no role is on Codex), a registry that cannot say whether the PR is flagged (also beside an
// earlier refused replay), a repository no watch covers and no config to tell the roles by.
func TestAFlaggedPRWhoseRoundsWouldRunCodexIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(t *testing.T, f *postedFixture)
		want  string
	}{
		"a fallback judge on Codex": {setup: func(t *testing.T, f *postedFixture) {
			t.Helper()
			f.d.Config.Watches[0].Roles = []string{"claude-judge", "claude-review", "codex-review"}
			flagWidgets(t, f.d.Layout, engine.CodexFlag{Kind: config.KindClaude, Role: "claude-judge", Fallback: "codex-judge"})
		}, want: "Claude flagged this PR"},
		"no fallback judge": {setup: func(t *testing.T, f *postedFixture) {
			t.Helper()
			flagWidgets(t, f.d.Layout, engine.CodexFlag{Kind: config.KindCodex, Role: "codex-judge"})
		}, want: "never reviews it again"},
		"no fallback judge, no role on Codex": {setup: func(t *testing.T, f *postedFixture) {
			t.Helper()
			f.d.Config.Roles = slices.DeleteFunc(f.d.Config.AllRoles(), func(r config.Role) bool { return r.AgentKind() == config.KindCodex })
			flagWidgets(t, f.d.Layout, engine.CodexFlag{Kind: config.KindCodex, Role: "codex-judge"})
		}, want: "never reviews it again"},
		"a registry that cannot say": {setup: func(t *testing.T, f *postedFixture) {
			t.Helper()
			writeFile(t, f.d.Layout.DB(), "no registry")
		}, want: "the registry cannot say whether Codex flagged example/widgets#3"},
		"an earlier refused replay, a registry that cannot say": {setup: func(t *testing.T, f *postedFixture) {
			t.Helper()
			writeFile(t, f.d.Layout.DB(), "no registry")
			if err := eval.MarkFlagged(RunsRoot(f.d.Layout), eval.Flagged{Case: f.ec.Name, PR: f.ec.PR, Run: "20261107-120000"}); err != nil {
				t.Fatal(err)
			}
		}, want: "flagged in run 20261107-120000"},
		"a repository no watch covers": {setup: func(t *testing.T, f *postedFixture) {
			t.Helper()
			f.d.Config.Watches = nil
			flagWidgets(t, f.d.Layout, engine.CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Fallback: "claude-judge"})
		}, want: "Codex flagged this PR"},
		"no config": {setup: func(t *testing.T, f *postedFixture) {
			t.Helper()
			f.d.Config = nil
			flagWidgets(t, f.d.Layout, engine.CodexFlag{Kind: config.KindCodex, Role: "codex-judge", Fallback: "claude-judge"})
		}, want: "Codex flagged this PR"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPostedFixture(t)
			withClaudeJudge(t, f.d.Config)
			tc.setup(t, f)
			f.o.WithoutCodex = true
			ctx := context.Background()
			if why := RefusedFor(ctx, f.d, f.ec, f.o); !strings.Contains(why, tc.want) {
				t.Errorf("RefusedFor = %q, want %q", why, tc.want)
			}
			cr := RunCase(ctx, f.d, f.ec, f.o)
			if cr.Outcome != OutcomeFlagged || !strings.Contains(cr.Error, tc.want) || cr.NoCodexJudge != "" {
				t.Errorf("case run %+v", cr)
			}
			if len(f.cases) > 0 {
				t.Errorf("a round started: %+v", f.cases)
			}
		})
	}
}
