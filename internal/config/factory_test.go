package config

import (
	"bufio"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/paths"
)

// factoryRepoToml is a user config's [[factory.repo]]: the copies of
// talkable/talkable, which testLocalConfig's [[watch]] covers and whose
// [[pool]] names its review slots review{n}.
const factoryRepoToml = `
[[factory.repo]]
repo = "talkable/talkable"
main_clone = "~/Projects/talkable"
copies = "~/Projects/talkable.factory{n}"
max_copies = 4
`

// validFactoryConfig is a configuration with one factory repository that
// Validate accepts: the built-in defaults, an identity, a watch for acme/*
// and the repository acme/app.
func validFactoryConfig() *Config {
	cfg := validPipelineConfig()
	cfg.Factory.Repos = []FactoryRepo{{Repo: "acme/app", Base: "master", MainClone: "/p/app", Copies: "/p/app.factory{n}",
		CopyName: "factory{n}", MaxCopies: 2, Precheck: FactoryPrecheck{Cap: Duration{10 * time.Minute},
			CapPerFile: Duration{15 * time.Second}, CapMax: Duration{30 * time.Minute}}}}
	return cfg
}

// editKind changes the factory kind name in place; the stages are cloned
// first, so the edit never reaches another configuration.
func editKind(cfg *Config, name string, edit func(stages []FactoryStage) []FactoryStage) {
	k := cfg.Factory.Kinds[name]
	k.Stages = edit(slices.Clone(k.Stages))
	cfg.Factory.Kinds[name] = k
}

func equalAny(a, b any) bool { return reflect.DeepEqual(a, b) }

// uncommentedLines is the lines of the embedded defaults that are not
// comments, each without its trailing comment.
func uncommentedLines(t *testing.T) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(strings.NewReader(string(magnum.DefaultConfig)))
	for sc.Scan() {
		line, _, _ := strings.Cut(sc.Text(), " #")
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return out
}

// The defaults are distributable: they name no repository, so they name no
// copy, no precheck and no staging environment (those live in the
// repository's block). The [staging] table names none either, and its
// mirror_dir is no disk of the operator's: never a /Volumes path.
func TestFactoryDefaultsShipNoRepositoryAndNoStaging(t *testing.T) {
	cfg, err := LoadWithOptions(paths.Layout{Home: repoRoot(t)}, "", LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(cfg.Factory.Repos); n != 0 {
		t.Fatalf("the built-in defaults declare %d factory repositories", n)
	}
	if n := len(Defaults().Factory.Repos); n != 0 {
		t.Fatalf("Defaults() declares %d factory repositories", n)
	}
	if d := Defaults().Staging.MirrorDir; d != "" {
		t.Errorf("Defaults() sets [staging] mirror_dir %q: its default is the layout's state dir", d)
	}
	table := ""
	for _, line := range uncommentedLines(t) {
		if strings.HasPrefix(line, "[") {
			table = line
		}
		if line == "[staging]" || table == "[[factory.role]]" {
			continue // the mirrors' table, no environment; a role (the staging walker's) names none either
		}
		if strings.Contains(line, "/Volumes") {
			t.Errorf("config.defaults.toml sets %q: a path on the operator's disks belongs in the user's config", line)
		}
		if strings.Contains(line, "factory.repo") || strings.Contains(line, "staging") {
			t.Errorf("config.defaults.toml sets %q: a repository and its staging environments belong in the user's config", line)
		}
	}
}

// Each kind of task runs its investigation, the one batch of questions, the
// writer, the local review, the PR body and the operator's decision, and
// only then publishes; every role a stage names is declared.
func TestFactoryDefaultsDefineBugFeatureAndChore(t *testing.T) {
	cfg, err := LoadWithOptions(paths.Layout{Home: repoRoot(t)}, "", LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Config{cfg, Defaults()} {
		for _, name := range []string{"bug", "feature", "chore"} {
			k, ok := c.Factory.Kinds[name]
			if !ok {
				t.Fatalf("no factory kind %s among %v", name, c.Factory.Kinds)
			}
			var names []string
			index := map[string]int{}
			for i, st := range k.Stages {
				names = append(names, st.Name)
				index[st.Type+":"+st.Name] = i
				if st.Type == FactoryStageAgents {
					for _, r := range st.Roles {
						if _, ok := c.FactoryRole(r); !ok {
							t.Errorf("kind %s stage %s names role %s, which no [[factory.role]] declares", name, st.Name, r)
						}
					}
				}
			}
			last := k.Stages[len(k.Stages)-1]
			if last.Type != FactoryStageEffect || last.Effect != FactoryEffectPublish {
				t.Errorf("kind %s ends with %+v, want the publish effect", name, last)
			}
			decision, review := -1, -1
			for i, st := range k.Stages {
				switch {
				case st.Type == FactoryStageDecision && st.Decision == FactoryDecisionReadyPush:
					decision = i
				case st.Type == FactoryStageReview:
					review = i
				}
			}
			if decision < 0 || decision >= len(k.Stages)-1 {
				t.Errorf("kind %s: the %s decision must come before the last stage: %v", name, FactoryDecisionReadyPush, names)
			}
			if review < 0 || review >= decision {
				t.Errorf("kind %s: a review stage must come before the decision: %v", name, names)
			}
			for _, want := range []string{"investigate", "judge", "critic", "narrow_critic", "questions", "coding", "local_review", "pr_body"} {
				if !slices.Contains(names, want) {
					t.Errorf("kind %s has no stage %s: %v", name, want, names)
				}
			}
		}
	}
	if got := cfg.Factory.KindByJiraType; got["Bug"] != "bug" || got["Story"] != "feature" || got["Task"] != "chore" {
		t.Errorf("kind_by_jira_type = %v", got)
	}
	// A bug needs a reproduction before any code.
	if !slices.ContainsFunc(cfg.Factory.Kinds["bug"].Stages, func(s FactoryStage) bool { return s.Gate == FactoryGateReproduced }) {
		t.Errorf("the bug kind has no %s gate", FactoryGateReproduced)
	}
}

// Every kind's plan gets a critic, a wide one and a narrow one alike
// (talkable#12213, narrow, skipped it and took a public P2): right after
// the judge, the critic stage runs fx-critic at xhigh on a wide plan and the
// narrow_critic stage fx-critic-narrow at high on a narrow one, both on
// Codex, both ending on critic.md, and both handing a Codex refusal to the
// Claude critic, fx-critic-claude at high.
func TestEveryKindsCriticReadsAWidePlanAtXhighAndANarrowOneAtHigh(t *testing.T) {
	for label, c := range map[string]*Config{"the embedded file": mustLoadDefaults(t), "the Go defaults": Defaults()} {
		for _, name := range []string{"bug", "feature", "chore"} {
			stages := c.Factory.Kinds[name].Stages
			judge := slices.IndexFunc(stages, func(st FactoryStage) bool { return st.Name == "judge" })
			if judge < 0 || judge+2 >= len(stages) {
				t.Fatalf("%s: kind %s has no judge with two stages after it: %+v", label, name, stages)
			}
			for i, want := range []struct{ stage, when, role, effort string }{
				{"critic", FactoryWhenWide, "fx-critic", "xhigh"},
				{"narrow_critic", FactoryWhenNarrow, "fx-critic-narrow", "high"},
			} {
				st := stages[judge+1+i]
				if st.Name != want.stage || st.Type != FactoryStageAgents || st.End != FactoryEndCritic || st.When != want.when ||
					!slices.Equal(st.Roles, []string{want.role}) {
					t.Errorf("%s: kind %s stage %d after the judge is %+v, want %s running %s when %s, ending on %s",
						label, name, i+1, st, want.stage, want.role, want.when, FactoryEndCritic)
				}
				r, _ := c.FactoryRole(want.role)
				if r.Kind != KindCodex || r.Effort != want.effort || r.Prompt != "factory-critic.md" {
					t.Errorf("%s: %s is %s at %q with %s, want codex at %q with factory-critic.md", label, want.role, r.Kind, r.Effort, r.Prompt, want.effort)
				}
				if fb := c.Factory.CodexFallback[want.role]; fb != "fx-critic-claude" {
					t.Errorf("%s: codex_fallback %s = %q, want fx-critic-claude", label, want.role, fb)
				}
			}
		}
		if r, _ := c.FactoryRole("fx-critic-claude"); r.Kind != KindClaude || r.Effort != "high" {
			t.Errorf("%s: fx-critic-claude is %s at %q, want claude at high", label, r.Kind, r.Effort)
		}
	}
}

// A feature's points get a second reading, on Codex, as a bug's cause gets
// fx-cause beside fx-repro (a trial on 5 feature tasks): fx-points-codex
// runs with fx-points in the investigate stage, on the same prompt at high,
// and its codex_fallback is fx-points, which the stage runs already, so a
// Codex refusal leaves fx-points to end the stage alone.
func TestTheFeatureKindInvestigatesWithACodexTwinOfThePointsReader(t *testing.T) {
	for label, c := range map[string]*Config{"the embedded file": mustLoadDefaults(t), "the Go defaults": Defaults()} {
		st := c.Factory.Kinds["feature"].Stages[0]
		if st.Name != "investigate" || !slices.Equal(st.Roles, []string{"fx-points", "fx-points-codex"}) {
			t.Errorf("%s: the feature's first stage %+v, want investigate with fx-points and fx-points-codex", label, st)
		}
		r, _ := c.FactoryRole("fx-points-codex")
		points, _ := c.FactoryRole("fx-points")
		if r.Kind != KindCodex || r.Effort != "high" || r.Prompt != points.Prompt || r.Timeout != points.Timeout {
			t.Errorf("%s: fx-points-codex is %s at %q with %s for %s, want codex at high with fx-points' prompt and timeout",
				label, r.Kind, r.Effort, r.Prompt, r.Timeout)
		}
		if fb := c.Factory.CodexFallback["fx-points-codex"]; fb != "fx-points" {
			t.Errorf("%s: codex_fallback fx-points-codex = %q, want fx-points", label, fb)
		}
		for _, other := range []string{"bug", "chore"} {
			if roles := c.Factory.Kinds[other].Stages[0].Roles; slices.Contains(roles, "fx-points-codex") {
				t.Errorf("%s: the %s kind investigates with %v, want no points twin", label, other, roles)
			}
		}
	}
	if w := mustLoadDefaults(t).Warnings(); slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "fx-points-codex") }) {
		t.Errorf("warnings %q name the twin, want none: its fallback is set", w)
	}
}

// A stage's when is empty, "wide" or "narrow", and only an agents stage
// takes one: a gate, a review, a decision or an effect runs for every plan,
// so a when on one is refused, saying why (a gate skipped for a width would
// never check what it guards) and what to do: remove the key. Anything but
// the three is refused.
func TestAStageRunsForAWideOrANarrowPlan(t *testing.T) {
	for _, stage := range []string{"questions", "reproduction", "local_review", "ready", "publish"} {
		cfg := validFactoryConfig()
		editKind(cfg, "bug", func(s []FactoryStage) []FactoryStage { s[findStage(s, stage)].When = FactoryWhenWide; return s })
		err := cfg.Validate()
		wantError(t, err, `stage "`+stage+`"`, `when "wide" is for agents stages only`, "runs for every plan", "remove its when")
		gate := stage == "questions" || stage == "reproduction"
		if got := strings.Contains(err.Error(), "never check what it guards"); got != gate {
			t.Errorf("stage %s: the refusal %q gives a gate's reason: %v, want %v", stage, err, got, gate)
		}
	}
	for _, when := range []string{"", FactoryWhenWide, FactoryWhenNarrow} {
		cfg := validFactoryConfig()
		editKind(cfg, "bug", func(s []FactoryStage) []FactoryStage { s[findStage(s, "critic")].When = when; return s })
		if err := cfg.Validate(); err != nil {
			t.Errorf("when %q: %v", when, err)
		}
	}
	cfg := validFactoryConfig()
	editKind(cfg, "bug", func(s []FactoryStage) []FactoryStage { s[findStage(s, "critic")].When = "tiny"; return s })
	wantError(t, cfg.Validate(), `stage "critic"`, `when "tiny"`, `"wide"`, `"narrow"`)
}

// What belongs to one repository or one team stays out of the tracked
// defaults: the error tracker's skill, the gh-ost marker, the table-size
// probe and the remote consoles are keys of a [[factory.repo]] with no
// default.
func TestFactoryDefaultsNameNoRepositorySpecifics(t *testing.T) {
	for _, line := range uncommentedLines(t) {
		for _, key := range []string{"ghost_marker", "table_stats", "consoles", "error_skill", "pr_body_skill", "large_table_rows", "reviewer"} {
			if strings.HasPrefix(line, key) {
				t.Errorf("config.defaults.toml sets %q", line)
			}
		}
	}
	r := FactoryRepo{}
	if r.ErrorSkill != "" || r.PRBodySkill != "" || r.GhostMarker != "" || r.TableStats != "" || len(r.Consoles) != 0 || r.LargeTableRows != 0 {
		t.Fatalf("the zero repository names specifics: %+v", r)
	}
}

// pr_body_skill is the skill that writes the PRs' descriptions: a key of a
// [[factory.repo]] with no default, trimmed when it loads, and a name of one
// word (a value with whitespace inside it is refused, naming the key).
func TestFactoryRepoPRBodySkill(t *testing.T) {
	load := func(skill string) (*Config, error) {
		return loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"pr_body_skill = "+skill+"\n")
	}
	cfg, err := load(`"  example:create-pr  "`)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := cfg.FactoryRepo("talkable/talkable"); !ok || r.PRBodySkill != "example:create-pr" {
		t.Errorf("pr_body_skill = %q, %v, want example:create-pr (trimmed)", r.PRBodySkill, ok)
	}
	cfg, err = loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := cfg.FactoryRepo("talkable/talkable"); r.PRBodySkill != "" {
		t.Errorf("pr_body_skill = %q without the key, want none", r.PRBodySkill)
	}
	_, err = load(`"example create-pr"`)
	wantError(t, err, "pr_body_skill", "example create-pr")
}

// An overlay that defines one kind of task or one role changes that one:
// the rest of the built-in set stays, and a role's other keys stay.
func TestFactoryKindsAndRolesMergeKeyByKey(t *testing.T) {
	base, err := loadCommittedWithLocal(t, testLocalConfig)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+`
[[factory.kinds.bug.stages]]
name = "investigate"
type = "agents"
roles = ["fx-repro"]
end = "findings"

[[factory.role]]
name = "fx-writer"
model = "sonnet"

[[factory.role]]
name = "fx-extra"
kind = "claude"
prompt = "factory-judge.md"
why = "look at the extra things"
doing = "looking at extras"
`)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Factory.Kinds["bug"].Stages; len(got) != 1 || got[0].Name != "investigate" || !slices.Equal(got[0].Roles, []string{"fx-repro"}) {
		t.Errorf("the overlay's bug kind = %+v, want its one stage", got)
	}
	for _, name := range []string{"feature", "chore"} {
		if !equalAny(cfg.Factory.Kinds[name], base.Factory.Kinds[name]) || len(cfg.Factory.Kinds[name].Stages) == 0 {
			t.Errorf("kind %s changed: %+v, was %+v", name, cfg.Factory.Kinds[name], base.Factory.Kinds[name])
		}
	}
	w, ok := cfg.FactoryRole("fx-writer")
	was, _ := base.FactoryRole("fx-writer")
	if !ok || w.Model != "sonnet" || was.Model == "sonnet" {
		t.Fatalf("fx-writer model = %q (was %q), want sonnet", w.Model, was.Model)
	}
	w.Model = was.Model
	if !equalAny(w, was) {
		t.Errorf("fx-writer changed more than its model:\n%+v\nwas\n%+v", w, was)
	}
	for _, r := range base.Factory.Roles {
		if r.Name == "fx-writer" {
			continue
		}
		if got, ok := cfg.FactoryRole(r.Name); !ok || !equalAny(got, r) {
			t.Errorf("role %s changed: %+v, was %+v", r.Name, got, r)
		}
	}
	if x, ok := cfg.FactoryRole("fx-extra"); !ok || x.Doing != "looking at extras" || x.Mode != ModeSession {
		t.Errorf("fx-extra = %+v, %v: a new role is appended and normalized", x, ok)
	}
	if len(cfg.Factory.Roles) != len(base.Factory.Roles)+1 {
		t.Errorf("%d factory roles, want %d", len(cfg.Factory.Roles), len(base.Factory.Roles)+1)
	}
}

// Both the overlay's [factory.local_review] and a lone key of it merge into
// the built-in values, and [[factory.repo]] blocks are appended.
func TestFactoryOverlayKeepsWhatItDoesNotSet(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+`
[factory]
max_active = 2

[factory.local_review]
cycles = 2
`)
	if err != nil {
		t.Fatal(err)
	}
	f := cfg.Factory
	if f.MaxActive != 2 || f.Poll.Duration != 45*time.Second || f.HeavyStages != 1 || f.HerdrSession != "factory" {
		t.Errorf("factory = %+v", f)
	}
	if f.LocalReview.Cycles != 2 || !slices.Equal(f.LocalReview.LaterWithout, []string{"claude-simplify"}) {
		t.Errorf("local_review = %+v, want 2 cycles and the built-in later_without", f.LocalReview)
	}
	r, ok := cfg.FactoryRepo("Talkable/Talkable")
	if !ok || r.Base != "master" || r.CopyName != "factory{n}" || r.Precheck.Cap.Duration != 10*time.Minute || r.MaxCopies != 4 {
		t.Fatalf("repo = %+v, %v: base, copy_name and the precheck cap take their defaults", r, ok)
	}
	if !strings.HasSuffix(r.MainClone, "/Projects/talkable") || strings.Contains(r.MainClone, "~") {
		t.Errorf("main_clone = %q, want ~ expanded", r.MainClone)
	}
	if _, ok := cfg.FactoryRepo("talkable/other"); ok {
		t.Error("FactoryRepo found a repository that is not configured")
	}
}

// A complete base file (--config) layers over the built-in values the same
// way, and a role whose prompt a layer changes takes the new prompt for its
// other turns too (they derive from it after the layers merged).
func TestFactoryBaseFileLayersOverTheBuiltInValues(t *testing.T) {
	cfg, err := loadFiles(t, t.TempDir(), map[string]string{"config.toml": minimalConfig + `
[factory]
max_active = 5

[[factory.role]]
name = "fx-writer"
effort = "medium"
prompt = "factory-judge.md"
`})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Factory.MaxActive != 5 || cfg.Factory.HeavyStages != 1 || len(cfg.Factory.Kinds) != 3 {
		t.Errorf("factory = %+v", cfg.Factory)
	}
	w, _ := cfg.FactoryRole("fx-writer")
	if w.Effort != "medium" || w.Model != "opus" || w.Prompt != "factory-judge.md" || w.Rereview != "factory-judge.md" || w.Doing != "writing the change" {
		t.Errorf("fx-writer = %+v", w)
	}
	if len(cfg.Factory.Roles) != len(Defaults().Factory.Roles) {
		t.Errorf("%d factory roles, want %d", len(cfg.Factory.Roles), len(Defaults().Factory.Roles))
	}
}

// Two configurations never share a map or a slice of the built-in factory.
func TestFactoryDefaultsAreFreshEveryTime(t *testing.T) {
	a, b := Defaults().Factory, Defaults().Factory
	a.Kinds["bug"] = FactoryKind{}
	a.CodexFallback["fx-cause"] = "changed"
	a.KindWords["bug"][0] = "changed"
	a.Roles[0].Why = "changed"
	a.LocalReview.LaterWithout[0] = "changed"
	if len(b.Kinds["bug"].Stages) == 0 || b.CodexFallback["fx-cause"] != "fx-cause-claude" || b.KindWords["bug"][0] != "bug" ||
		b.Roles[0].Why == "changed" || b.LocalReview.LaterWithout[0] != "claude-simplify" {
		t.Errorf("a change to one Defaults() reached another: %+v", b)
	}
}

func TestFactoryRejectsAStageOfUnknownType(t *testing.T) {
	cfg := validFactoryConfig()
	editKind(cfg, "bug", func(s []FactoryStage) []FactoryStage { s[0].Type = "command"; return s })
	wantError(t, cfg.Validate(), "factory kind bug", `stage "investigate"`, `type "command"`)
}

func TestFactoryRejectsAnUnknownEndFact(t *testing.T) {
	cfg := validFactoryConfig()
	editKind(cfg, "bug", func(s []FactoryStage) []FactoryStage { s[0].End = "vibes"; return s })
	wantError(t, cfg.Validate(), "factory kind bug", `stage "investigate"`, `end "vibes"`)
}

// The other fields a stage needs follow its type: an agents stage names
// roles that exist and an end fact, a gate its gate, and a field of another
// type is a mistake, not a no-op.
func TestFactoryChecksEachStageAgainstItsType(t *testing.T) {
	cases := map[string]struct {
		edit func(s []FactoryStage) []FactoryStage
		want []string
	}{
		"no roles":     {func(s []FactoryStage) []FactoryStage { s[0].Roles = nil; return s }, []string{`stage "investigate"`, "needs roles"}},
		"unknown role": {func(s []FactoryStage) []FactoryStage { s[0].Roles = []string{"fx-nope"}; return s }, []string{`stage "investigate"`, `unknown role "fx-nope"`}},
		"no end fact":  {func(s []FactoryStage) []FactoryStage { s[0].End = ""; return s }, []string{`stage "investigate"`, "needs an end fact"}},
		"unknown gate": {func(s []FactoryStage) []FactoryStage { s[findStage(s, "questions")].Gate = "vibes"; return s }, []string{`stage "questions"`, `gate "vibes"`}},
		"gate on agents": {func(s []FactoryStage) []FactoryStage { s[0].Gate = FactoryGateReproduced; return s },
			[]string{`stage "investigate"`, "gate is for gate stages"}},
		"unknown decision": {func(s []FactoryStage) []FactoryStage { s[findStage(s, "ready")].Decision = "vibes"; return s }, []string{`stage "ready"`, `decision "vibes"`}},
		"unknown effect":   {func(s []FactoryStage) []FactoryStage { s[findStage(s, "publish")].Effect = "vibes"; return s }, []string{`stage "publish"`, `effect "vibes"`}},
		"unknown when":     {func(s []FactoryStage) []FactoryStage { s[0].When = "sometimes"; return s }, []string{`stage "investigate"`, `when "sometimes"`}},
		"prompt on a gate": {stagePrompt("questions", "factory-judge.md"), []string{`stage "questions"`, "prompt is for agents stages only"}},
		"unknown prompt":   {stagePrompt("pr_body", "factory-nope.md"), []string{`stage "pr_body"`, "prompt", "factory-nope.md"}},
		"twice":            {func(s []FactoryStage) []FactoryStage { s[1].Name = s[0].Name; return s }, []string{`stage "investigate"`, "twice"}},
		"no stages":        {func(s []FactoryStage) []FactoryStage { return nil }, []string{"factory kind bug", "at least one stage"}},
		"publish without a decision": {func(s []FactoryStage) []FactoryStage {
			return slices.DeleteFunc(s, func(x FactoryStage) bool { return x.Type == FactoryStageDecision })
		}, []string{`stage "publish"`, "after a " + FactoryDecisionReadyPush + " decision"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validFactoryConfig()
			editKind(cfg, "bug", tc.edit)
			wantError(t, cfg.Validate(), append([]string{"factory kind bug"}, tc.want...)...)
		})
	}
}

// An agents stage may give its roles a prompt of its own, in place of each
// role's: a file that resolves and parses.
func TestAnAgentsStageMayNameAPromptForItsRoles(t *testing.T) {
	cfg := validFactoryConfig()
	editKind(cfg, "bug", stagePrompt("pr_body", "factory-amend.md"))
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a stage prompt that resolves: %v", err)
	}
}

// stagePrompt is an edit of a kind's stages: stage gets prompt.
func stagePrompt(stage, prompt string) func(s []FactoryStage) []FactoryStage {
	return func(s []FactoryStage) []FactoryStage {
		s[findStage(s, stage)].Prompt = prompt
		return s
	}
}

func findStage(stages []FactoryStage, name string) int {
	return slices.IndexFunc(stages, func(s FactoryStage) bool { return s.Name == name })
}

// A copy takes the name and the directory of a slot of its own: the review
// pool's slot names are unique across pools, and a copy that rendered one
// would be taken for that slot.
func TestFactoryRejectsACopyNameThatIsAReviewSlotName(t *testing.T) {
	cfg := validFactoryConfig()
	cfg.Pools = []Pool{{Repo: "acme/app", MainClone: "/p/app", SlotName: "review{n}", SlotPath: "/p/app.review{n}", Max: 2}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("different names are valid: %v", err)
	}
	cfg.Factory.Repos[0].CopyName = "review{n}"
	wantError(t, cfg.Validate(), "factory repo acme/app", `copy_name "review{n}"`, "pool acme/app", `slot_name "review{n}"`)

	cfg = validFactoryConfig()
	cfg.Pools = []Pool{{Repo: "acme/other", MainClone: "/p/other", SlotName: "factory{n}", SlotPath: "/p/other.review{n}", Max: 2}}
	wantError(t, cfg.Validate(), "factory repo acme/app", `copy_name "factory{n}"`, "pool acme/other")

	cfg = validFactoryConfig()
	cfg.Pools = []Pool{{Repo: "acme/app", MainClone: "/p/app", SlotName: "review{n}", SlotPath: "/p/app.factory{n}", Max: 2}}
	wantError(t, cfg.Validate(), "factory repo acme/app", `copies "/p/app.factory{n}"`, "pool acme/app", `slot_path`)
}

// The fix copies are copies of the repository numbered past max_copies:
// their names, directories and ports are checked as the tasks' copies are.
func TestAFixCopysNameAndPortAreCheckedAsACopys(t *testing.T) {
	cfg := validFactoryConfig() // max_copies 2: copies f11 and f21; a fix copy would be f31
	cfg.Factory.Repos[0].CopyName = "f{n}1"
	cfg.Pools = []Pool{{Repo: "acme/other", MainClone: "/p/other", SlotName: "f3{n}", SlotPath: "/p/other.review{n}", Max: 2}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("no copy renders a pool's slot (f31 is no copy without fix copies): %v", err)
	}
	cfg.Factory.Repos[0].FixCopies = 1
	wantError(t, cfg.Validate(), "factory repo acme/app", `copy_name "f{n}1" renders "f31" for copy 3`, "pool acme/other")

	cfg = validQAConfig()
	cfg.Factory.Repos[0].Env = map[string]string{"PORT": "6553{n}"} // 65531 and 65532 for the tasks' copies
	if err := cfg.Validate(); err != nil {
		t.Fatalf("ports 65531 and 65532 are valid: %v", err)
	}
	cfg.Factory.Repos[0].FixCopies = 4 // fix copies 3 to 6: copy 6 renders 65536
	wantError(t, cfg.Validate(), "factory repo acme/app", `env PORT "6553{n}" renders "65536" for copy 6`)
}

func TestFactoryRejectsAStagingAfterAnUnknownName(t *testing.T) {
	cfg := validFactoryConfig()
	signIn := []string{"/usr/local/bin/qa-sign-in"}
	cfg.Factory.Repos[0].Staging = []FactoryStaging{
		{Name: "void", Branch: "staging-void", QA: "t:qa", URL: "https://void.example.com", SignIn: signIn},
		{Name: "bastion", Branch: "staging-bastion", QA: "t:qa", After: "void", URL: "https://bastion.example.com", SignIn: signIn},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("an environment after a declared one is valid: %v", err)
	}
	cfg.Factory.Repos[0].Staging[1].After = "mars"
	wantError(t, cfg.Validate(), "factory repo acme/app", `staging "bastion"`, `after names unknown staging "mars"`)

	cfg.Factory.Repos[0].Staging[1].After = "bastion"
	wantError(t, cfg.Validate(), `staging "bastion"`, "after names itself")

	cfg.Factory.Repos[0].Staging = []FactoryStaging{{Name: "a", Branch: "staging-a", After: "b"}, {Name: "b", Branch: "staging-b", After: "a"}}
	wantError(t, cfg.Validate(), "staging after forms a cycle")

	cfg.Factory.Repos[0].Staging = []FactoryStaging{{Name: "a", Branch: "x"}, {Name: "a", Branch: "y"}, {Name: "", Branch: "z"}, {Name: "c"}}
	err := cfg.Validate()
	wantError(t, err, `staging "a" is declared twice`, "staging needs a name", `staging "c" needs a branch`)
}

func TestFactoryHerdrSocketMustBeAbsolute(t *testing.T) {
	cfg := validFactoryConfig()
	cfg.Factory.HerdrSocket = "run/factory.sock"
	wantError(t, cfg.Validate(), "factory.herdr_socket", "absolute", "run/factory.sock")
	cfg.Factory.HerdrSocket = "/run/factory.sock"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Factory.HerdrSocket = "" // the named session's own socket
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Factory.HerdrSession = ""
	wantError(t, cfg.Validate(), "factory.herdr_session")
	cfg.Factory.HerdrSession = "two words"
	wantError(t, cfg.Validate(), "factory.herdr_session", "two words")
}

func TestFactoryLocalReviewDefaultsToThreeRoundsWithoutSimplifyLater(t *testing.T) {
	for _, lr := range []FactoryLocalReview{Defaults().Factory.LocalReview, mustLoadDefaults(t).Factory.LocalReview} {
		if lr.Cycles != 3 || !slices.Equal(lr.LaterWithout, []string{"claude-simplify"}) {
			t.Errorf("local_review = %+v, want 3 cycles and later rounds without claude-simplify", lr)
		}
	}
	cfg := validFactoryConfig()
	cfg.Factory.LocalReview.Cycles = 0
	wantError(t, cfg.Validate(), "factory.local_review.cycles")
	cfg.Factory.LocalReview = FactoryLocalReview{Cycles: 3, LaterWithout: []string{"claude-simplify", "claude-simplify"}}
	wantError(t, cfg.Validate(), "factory.local_review.later_without", "twice")
	cfg.Factory.LocalReview.LaterWithout = []string{"Not A Role"}
	wantError(t, cfg.Validate(), "factory.local_review.later_without", "Not A Role")
}

// A converging local review runs 2 rounds past its cycles by default
// (extra_cycles); 0 turns them off, and a value below 0 or past
// MaxFactoryCycles is refused, naming the key.
func TestFactoryLocalReviewExtraCyclesDefaultToTwo(t *testing.T) {
	for _, lr := range []FactoryLocalReview{Defaults().Factory.LocalReview, mustLoadDefaults(t).Factory.LocalReview} {
		if lr.ExtraCycles != 2 {
			t.Errorf("local_review = %+v, want 2 extra cycles", lr)
		}
	}
	cfg := validFactoryConfig()
	for _, ok := range []int{0, 2, MaxFactoryCycles} {
		cfg.Factory.LocalReview.ExtraCycles = ok
		if err := cfg.Validate(); err != nil {
			t.Errorf("extra_cycles = %d: %v", ok, err)
		}
	}
	for _, bad := range []int{-1, MaxFactoryCycles + 1} {
		cfg.Factory.LocalReview.ExtraCycles = bad
		wantError(t, cfg.Validate(), "factory.local_review.extra_cycles", fmt.Sprint(bad))
	}
}

// A safe stop at the local review's cap goes on by itself twice per task by
// default (cap_go_on); 0 turns it off, and only an integer from 0 to
// MaxFactoryCapGoOn is taken, naming the key otherwise. A user's lone key
// merges into the built-in table.
func TestFactoryLocalReviewCapGoOnDefaultsToTwoAndTakesZeroToFive(t *testing.T) {
	for _, lr := range []FactoryLocalReview{Defaults().Factory.LocalReview, mustLoadDefaults(t).Factory.LocalReview} {
		if lr.CapGoOn != 2 {
			t.Errorf("local_review = %+v, want cap_go_on 2", lr)
		}
	}
	if MaxFactoryCapGoOn != 5 {
		t.Errorf("MaxFactoryCapGoOn = %d, want 5", MaxFactoryCapGoOn)
	}
	cfg := validFactoryConfig()
	for _, ok := range []int{0, 2, MaxFactoryCapGoOn} {
		cfg.Factory.LocalReview.CapGoOn = ok
		if err := cfg.Validate(); err != nil {
			t.Errorf("cap_go_on = %d: %v", ok, err)
		}
	}
	for _, bad := range []int{-1, MaxFactoryCapGoOn + 1} {
		cfg.Factory.LocalReview.CapGoOn = bad
		wantError(t, cfg.Validate(), "factory.local_review.cap_go_on", fmt.Sprint(bad))
	}
	loaded, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.local_review]\ncap_go_on = 0\n")
	if err != nil {
		t.Fatal(err)
	}
	if lr := loaded.Factory.LocalReview; lr.CapGoOn != 0 || lr.Cycles != 3 || lr.ExtraCycles != 2 {
		t.Errorf("local_review = %+v, want cap_go_on 0 and the built-in cycles", lr)
	}
	for _, bad := range []string{`"two"`, `1.5`, `true`, `9`} {
		_, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.local_review]\ncap_go_on = "+bad+"\n")
		if err == nil || !strings.Contains(err.Error(), "cap_go_on") {
			t.Errorf("cap_go_on = %s: err = %v, want one naming the key", bad, err)
		}
	}
}

// The local review stops at 8 rounds over a task's life by default
// (max_rounds); 0 turns the limit off, and only an integer from 0 to
// MaxFactoryMaxRounds is taken, naming the key otherwise. A user's lone key
// merges into the built-in table.
func TestFactoryLocalReviewMaxRoundsDefaultsToEightAndTakesZeroToThirty(t *testing.T) {
	for _, lr := range []FactoryLocalReview{Defaults().Factory.LocalReview, mustLoadDefaults(t).Factory.LocalReview} {
		if lr.MaxRounds != 8 {
			t.Errorf("local_review = %+v, want max_rounds 8", lr)
		}
	}
	if MaxFactoryMaxRounds != 30 {
		t.Errorf("MaxFactoryMaxRounds = %d, want 30", MaxFactoryMaxRounds)
	}
	cfg := validFactoryConfig()
	for _, ok := range []int{0, 1, 8, MaxFactoryMaxRounds} {
		cfg.Factory.LocalReview.MaxRounds = ok
		if err := cfg.Validate(); err != nil {
			t.Errorf("max_rounds = %d: %v", ok, err)
		}
	}
	for _, bad := range []int{-1, MaxFactoryMaxRounds + 1} {
		cfg.Factory.LocalReview.MaxRounds = bad
		wantError(t, cfg.Validate(), "factory.local_review.max_rounds", fmt.Sprint(bad))
	}
	loaded, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.local_review]\nmax_rounds = 0\n")
	if err != nil {
		t.Fatal(err)
	}
	if lr := loaded.Factory.LocalReview; lr.MaxRounds != 0 || lr.Cycles != 3 || lr.CapGoOn != 2 {
		t.Errorf("local_review = %+v, want max_rounds 0 and the built-in cycles and cap_go_on", lr)
	}
	for _, bad := range []string{`"eight"`, `1.5`, `true`, `31`} {
		_, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.local_review]\nmax_rounds = "+bad+"\n")
		if err == nil || !strings.Contains(err.Error(), "max_rounds") {
			t.Errorf("max_rounds = %s: err = %v, want one naming the key", bad, err)
		}
	}
}

// The second-opinion round of the local review runs on wide changes by
// default; second_judge takes "wide", "always" or "never" and refuses any
// other word, naming the three; a user's lone key merges into the built-in
// table.
func TestFactorySecondJudgeDefaultsToWideAndTakesOnlyItsWords(t *testing.T) {
	for _, lr := range []FactoryLocalReview{Defaults().Factory.LocalReview, mustLoadDefaults(t).Factory.LocalReview} {
		if lr.SecondJudge != FactorySecondJudgeWide {
			t.Errorf("second_judge = %q, want %q", lr.SecondJudge, FactorySecondJudgeWide)
		}
	}
	for _, ok := range FactorySecondJudges {
		cfg := validFactoryConfig()
		cfg.Factory.LocalReview.SecondJudge = ok
		if err := cfg.Validate(); err != nil {
			t.Errorf("second_judge = %q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "sometimes", "Wide"} {
		cfg := validFactoryConfig()
		cfg.Factory.LocalReview.SecondJudge = bad
		wantError(t, cfg.Validate(), "factory.local_review.second_judge", `"wide", "always" or "never"`, fmt.Sprintf("%q", bad))
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+`
[factory.local_review]
second_judge = "always"
`)
	if err != nil {
		t.Fatal(err)
	}
	if lr := cfg.Factory.LocalReview; lr.SecondJudge != FactorySecondJudgeAlways || lr.Cycles != 3 {
		t.Errorf("local_review = %+v, want second_judge always and the built-in cycles", lr)
	}
}

// left_blocks is off by default, in the Go defaults and the embedded file,
// and takes only a boolean: any other value is refused by the load, naming
// the key; a user's lone key merges into the built-in table.
func TestFactoryLeftBlocksIsOffByDefaultAndTakesOnlyABoolean(t *testing.T) {
	for _, lr := range []FactoryLocalReview{Defaults().Factory.LocalReview, mustLoadDefaults(t).Factory.LocalReview} {
		if lr.LeftBlocks {
			t.Errorf("left_blocks = true by default, want off: %+v", lr)
		}
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+`
[factory.local_review]
left_blocks = true
`)
	if err != nil {
		t.Fatal(err)
	}
	if lr := cfg.Factory.LocalReview; !lr.LeftBlocks || lr.Cycles != 3 || lr.SecondJudge != FactorySecondJudgeWide {
		t.Errorf("local_review = %+v, want left_blocks on and the built-in cycles and second_judge", lr)
	}
	for _, bad := range []string{`"yes"`, `"true"`, `1`} {
		_, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.local_review]\nleft_blocks = "+bad+"\n")
		if err == nil || !strings.Contains(err.Error(), "left_blocks") {
			t.Errorf("left_blocks = %s: err = %v, want one naming left_blocks", bad, err)
		}
	}
}

// provisional_lone_answer is on by default, in the Go defaults and the
// embedded file; a user's false turns it off, and any value but a boolean
// is refused by the load, naming the key.
func TestFactoryProvisionalLoneAnswerIsOnByDefaultAndTakesOnlyABoolean(t *testing.T) {
	for _, f := range []Factory{Defaults().Factory, mustLoadDefaults(t).Factory} {
		if !f.ProvisionalLoneAnswer {
			t.Error("provisional_lone_answer = false by default, want on")
		}
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory]\nprovisional_lone_answer = false\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Factory.ProvisionalLoneAnswer || cfg.Factory.MaxActive != 3 {
		t.Errorf("factory = %+v, want provisional_lone_answer off and the built-in max_active", cfg.Factory)
	}
	for _, bad := range []string{`"no"`, `0`} {
		_, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory]\nprovisional_lone_answer = "+bad+"\n")
		if err == nil || !strings.Contains(err.Error(), "provisional_lone_answer") {
			t.Errorf("provisional_lone_answer = %s: err = %v, want one naming the key", bad, err)
		}
	}
}

// push_when_recommended is off by default, in the Go defaults and the
// embedded file (every push waits for your y); a user's true turns your
// standing rule on, and any value but a boolean is refused by the load,
// naming the key.
func TestFactoryPushWhenRecommendedIsOffByDefaultAndTakesOnlyABoolean(t *testing.T) {
	for _, f := range []Factory{Defaults().Factory, mustLoadDefaults(t).Factory} {
		if f.PushWhenRecommended {
			t.Error("push_when_recommended = true by default, want off")
		}
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory]\npush_when_recommended = true\n")
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Factory.PushWhenRecommended || cfg.Factory.MaxActive != 3 {
		t.Errorf("factory = %+v, want push_when_recommended on and the built-in max_active", cfg.Factory)
	}
	for _, bad := range []string{`"yes"`, `1`} {
		_, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory]\npush_when_recommended = "+bad+"\n")
		if err == nil || !strings.Contains(err.Error(), "push_when_recommended") {
			t.Errorf("push_when_recommended = %s: err = %v, want one naming the key", bad, err)
		}
	}
}

// fix_go_on is 2 by default, in the Go defaults and the embedded file; a
// user's 0 turns the writer's extra fix turns off, and a value past 0 to
// MaxFixGoOn is refused, naming the key.
func TestFactoryFixGoOnIsTwoByDefaultAndBounded(t *testing.T) {
	for _, f := range []Factory{Defaults().Factory, mustLoadDefaults(t).Factory} {
		if f.FixGoOn != 2 {
			t.Errorf("fix_go_on = %d by default, want 2", f.FixGoOn)
		}
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory]\nfix_go_on = 0\n")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Factory.FixGoOn != 0 || cfg.Factory.MaxActive != 3 {
		t.Errorf("factory = %+v, want fix_go_on off and the built-in max_active", cfg.Factory)
	}
	for _, bad := range []string{`-1`, `11`, `"two"`} {
		_, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory]\nfix_go_on = "+bad+"\n")
		if err == nil || !strings.Contains(err.Error(), "fix_go_on") {
			t.Errorf("fix_go_on = %s: err = %v, want one naming the key", bad, err)
		}
	}
}

func mustLoadDefaults(t *testing.T) *Config {
	t.Helper()
	cfg, err := LoadWithOptions(paths.Layout{Home: repoRoot(t)}, "", LoadOptions{NoOverlay: true})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// The first local round runs the review roles of the repository's watch, so
// a factory repository no watch covers cannot review its change.
func TestFactoryRepoNeedsAWatchForItsLocalReview(t *testing.T) {
	cfg := validFactoryConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Factory.Repos[0].Repo = "elsewhere/app"
	wantError(t, cfg.Validate(), "factory repo elsewhere/app", "no [[watch]] covers it")
	// An unknown later_without role is only a warning, and only for a
	// factory that has a repository.
	cfg = validFactoryConfig()
	cfg.Factory.LocalReview.LaterWithout = []string{"claude-simplyfy"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if w := cfg.Warnings(); !slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "claude-simplyfy") }) {
		t.Errorf("warnings = %q, want one naming claude-simplyfy", w)
	}
	cfg.Factory.Repos = nil
	if w := cfg.Warnings(); slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "claude-simplyfy") }) {
		t.Errorf("warnings = %q for a factory with no repository", w)
	}
}

func TestFactoryPrecheckCapDefaultsToTenMinutes(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := cfg.FactoryRepo("talkable/talkable")
	if r.Precheck.Cap.Duration != 10*time.Minute {
		t.Errorf("precheck cap = %s, want 10m", r.Precheck.Cap.Duration)
	}
	cfg, err = loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.repo.precheck]\ncap = \"3m\"\nlint = [\"bin/lint {files}\"]\nspecs = \"bin/specs {files}\"\n")
	if err != nil {
		t.Fatal(err)
	}
	r, _ = cfg.FactoryRepo("talkable/talkable")
	if r.Precheck.Cap.Duration != 3*time.Minute || r.Precheck.Specs != "bin/specs {files}" || len(r.Precheck.Lint) != 1 {
		t.Errorf("precheck = %+v", r.Precheck)
	}
	cfg.Factory.Repos[0].Precheck.Cap = Duration{}
	wantError(t, cfg.Validate(), "factory repo talkable/talkable", "precheck.cap must be positive")
}

// Without cap_per_file and cap_max a repository's precheck cap grows 15s
// per file of the change, to 30m at most, or to its cap when that is
// longer; the keys it sets are read.
func TestFactoryPrecheckCapGrowthTakesItsDefaults(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := cfg.FactoryRepo("talkable/talkable")
	if r.Precheck.CapPerFile.Duration != 15*time.Second || r.Precheck.CapMax.Duration != 30*time.Minute {
		t.Errorf("cap_per_file = %s, cap_max = %s; want 15s and 30m", r.Precheck.CapPerFile.Duration, r.Precheck.CapMax.Duration)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the defaults are invalid: %v", err)
	}
	cfg, err = loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.repo.precheck]\ncap = \"45m\"\n")
	if err != nil {
		t.Fatal(err)
	}
	r, _ = cfg.FactoryRepo("talkable/talkable")
	if r.Precheck.CapMax.Duration != 45*time.Minute {
		t.Errorf("cap_max = %s under a cap of 45m, want the cap", r.Precheck.CapMax.Duration)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a cap above the default cap_max is refused: %v", err)
	}
	cfg, err = loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.repo.precheck]\ncap_per_file = \"20s\"\ncap_max = \"40m\"\n")
	if err != nil {
		t.Fatal(err)
	}
	r, _ = cfg.FactoryRepo("talkable/talkable")
	if r.Precheck.CapPerFile.Duration != 20*time.Second || r.Precheck.CapMax.Duration != 40*time.Minute {
		t.Errorf("cap_per_file = %s, cap_max = %s; want 20s and 40m", r.Precheck.CapPerFile.Duration, r.Precheck.CapMax.Duration)
	}
}

// cap_max below cap, a cap_per_file above cap_max, and a cap_per_file or a
// cap_max that is not positive are refused, naming the key.
func TestFactoryPrecheckCapMaxBelowCapIsRefused(t *testing.T) {
	cfg := validFactoryConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Factory.Repos[0].Precheck.CapMax = Duration{5 * time.Minute}
	wantError(t, cfg.Validate(), "factory repo acme/app", "precheck.cap_max (5m0s) must be at least precheck.cap (10m0s)")
	cfg.Factory.Repos[0].Precheck.CapMax = Duration{}
	wantError(t, cfg.Validate(), "precheck.cap_max must be positive")
	cfg.Factory.Repos[0].Precheck.CapMax = Duration{10 * time.Minute}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cap_max equal to cap: %v", err)
	}
	cfg.Factory.Repos[0].Precheck.CapPerFile = Duration{}
	wantError(t, cfg.Validate(), "precheck.cap_per_file must be positive")
	cfg.Factory.Repos[0].Precheck.CapPerFile = Duration{11 * time.Minute}
	wantError(t, cfg.Validate(), "precheck.cap_per_file (11m0s) must not be above precheck.cap_max (10m0s)")
	cfg.Factory.Repos[0].Precheck.CapPerFile = Duration{10 * time.Minute}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cap_per_file equal to cap_max: %v", err)
	}
}

func TestFactoryPrecheckSkipsSpecsOnlyForKnownKinds(t *testing.T) {
	cfg := validFactoryConfig()
	cfg.Factory.Repos[0].Precheck.SkipSpecsForKinds = []string{"chore"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Factory.Repos[0].Precheck.SkipSpecsForKinds = []string{"chore", "gem"}
	wantError(t, cfg.Validate(), "factory repo acme/app", "precheck.skip_specs_for_kinds", `"gem"`, "bug, chore, feature")
	cfg.Factory.Repos[0].Precheck = FactoryPrecheck{Cap: Duration{time.Minute}, Lint: []string{""}, Migrations: []string{" "}}
	wantError(t, cfg.Validate(), "precheck.lint", "precheck.migrations")
}

// databaseCommands are migrations commands that run one database's task
// each, as a multi-database application needs.
var databaseCommands = []string{"bin/rails db:migrate:up:{database} VERSION={version}",
	"bin/rails db:migrate:down:{database} VERSION={version}", "bin/rails db:migrate:up:{database} VERSION={version}"}

// [factory.repo.precheck] migration_databases maps each migration folder to
// its databases, as an inline table, and Validate accepts it with
// migrations commands that each hold {database}.
func TestMigrationDatabasesLoadFromAnInlineTable(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+`
[factory.repo.precheck]
migrations = ["bin/rails db:migrate:up:{database} VERSION={version}", "bin/rails db:migrate:down:{database} VERSION={version}"]
migration_databases = { "db/migrate" = ["primary"], "db/reporting_migrate" = ["reporting"], "db/sharded_migrate" = ["shard_1", "shard_1001"] }
`)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := cfg.FactoryRepo("talkable/talkable")
	want := map[string][]string{"db/migrate": {"primary"}, "db/reporting_migrate": {"reporting"}, "db/sharded_migrate": {"shard_1", "shard_1001"}}
	if !equalAny(r.Precheck.MigrationDatabases, want) {
		t.Fatalf("migration_databases = %v, want %v", r.Precheck.MigrationDatabases, want)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a valid migration_databases is refused: %v", err)
	}
}

// With migration_databases set, every migrations command must hold
// {database}: each runs once for each database of the migration's folder.
// A migration_databases with no migrations command to run is refused too.
func TestMigrationDatabasesRefuseCommandsWithoutDatabase(t *testing.T) {
	cfg := validFactoryConfig()
	pc := &cfg.Factory.Repos[0].Precheck
	pc.MigrationDatabases = map[string][]string{"db/migrate": {"primary"}, "db/sharded_migrate": {"shard_1", "shard_1001"}}
	pc.Migrations = databaseCommands
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	pc.Migrations = []string{"bin/rails db:migrate:up:{database} VERSION={version}", "bin/rails db:migrate:down VERSION={version}"}
	wantError(t, cfg.Validate(), "factory repo acme/app", `precheck.migrations "bin/rails db:migrate:down VERSION={version}" must hold {database}`)
	pc.Migrations = nil
	wantError(t, cfg.Validate(), "factory repo acme/app", "precheck.migration_databases needs precheck.migrations")
}

// Without migration_databases a migrations command must not hold
// {database}: nothing fills it in.
func TestMigrationsCommandsWithDatabaseNeedMigrationDatabases(t *testing.T) {
	cfg := validFactoryConfig()
	pc := &cfg.Factory.Repos[0].Precheck
	pc.Migrations = []string{"bin/rails db:migrate:up VERSION={version}", "bin/rails db:migrate:down VERSION={version}"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	pc.Migrations = databaseCommands
	wantError(t, cfg.Validate(), "factory repo acme/app", `precheck.migrations "bin/rails db:migrate:up:{database} VERSION={version}" holds {database}`,
		"precheck.migration_databases")
}

// Each folder of migration_databases lists one database at least, each a
// name, once; a key that is not a migration folder (a db directory's child
// whose name holds "migrate", as git names it, under no spec or test
// directory: spec/db/reporting_migrate holds the specs of migrations) is
// refused.
func TestMigrationDatabasesRefuseAnEmptyListOfDatabases(t *testing.T) {
	cfg := validFactoryConfig()
	pc := &cfg.Factory.Repos[0].Precheck
	pc.Migrations = databaseCommands
	pc.MigrationDatabases = map[string][]string{"db/migrate": {"primary"}, "db/reporting_migrate": {}}
	wantError(t, cfg.Validate(), "factory repo acme/app", `precheck.migration_databases "db/reporting_migrate" lists no database`)
	pc.MigrationDatabases = map[string][]string{"db/migrate": {"primary", "primary"}}
	wantError(t, cfg.Validate(), `precheck.migration_databases "db/migrate" names "primary" twice`)
	pc.MigrationDatabases = map[string][]string{"db/migrate": {"primary; rm -rf tmp"}}
	wantError(t, cfg.Validate(), `precheck.migration_databases "db/migrate" names "primary; rm -rf tmp", which is not a database name`)
	for _, folder := range []string{"db/migrate/", "./db/migrate", "/db/migrate", "db", "app/migrate", "db/migrate/old", "../db/migrate",
		"spec/db/reporting_migrate", "test/db/migrate", "engines/billing/spec/db/migrate"} {
		pc.MigrationDatabases = map[string][]string{folder: {"primary"}}
		wantError(t, cfg.Validate(), fmt.Sprintf("precheck.migration_databases names %q, which is not a migration folder", folder))
	}
	pc.MigrationDatabases = map[string][]string{"engines/billing/db/migrate": {"billing"}, "db/data_migrate": {"primary"}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("an engine's folder and another child of db holding migrate are migration folders: %v", err)
	}
}

// An empty migration_databases ({}) names no folder: it is refused with
// its own words, never read as no key.
func TestAnEmptyMigrationDatabasesIsRefused(t *testing.T) {
	_, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+`
[factory.repo.precheck]
migrations = ["bin/rails db:migrate:up:{database} VERSION={version}"]
migration_databases = {}
`)
	wantError(t, err, "factory repo talkable/talkable", "precheck.migration_databases lists no folder: name one, or leave the key out")
	if strings.Contains(err.Error(), "only precheck.migration_databases fills in") {
		t.Fatalf("an empty migration_databases is read as no key: %v", err)
	}
}

// A kind's proof says whether the factory's proof needs the spec red on the
// base (red, the default: a bug, a feature) or green at the head only
// (green: a chore, whose specs stay green); anything else is a mistake.
func TestAFactoryKindsProofIsRedOrGreen(t *testing.T) {
	for _, cfg := range []*Config{Defaults(), mustLoadDefaults(t)} {
		if p := cfg.Factory.Kinds["chore"].Proof; p != FactoryProofGreen {
			t.Errorf("the chore kind's proof is %q, want green", p)
		}
		for _, kind := range []string{"bug", "feature"} {
			if k := cfg.Factory.Kinds[kind]; !k.RedRun() {
				t.Errorf("the %s kind's proof %q needs no red run", kind, k.Proof)
			}
		}
	}
	if (FactoryKind{}).RedRun() != true || (FactoryKind{Proof: FactoryProofRed}).RedRun() != true {
		t.Error("an unset or red proof needs no red run")
	}
	cfg := validFactoryConfig()
	k := cfg.Factory.Kinds["bug"]
	k.Proof = "amber"
	cfg.Factory.Kinds["bug"] = k
	wantError(t, cfg.Validate(), "factory kind bug", `proof "amber"`, "red", "green")
}

func TestFactoryHeavyStagesMustBeAtLeastOne(t *testing.T) {
	cfg := validFactoryConfig()
	if cfg.Factory.HeavyStages != 1 {
		t.Fatalf("heavy_stages defaults to %d, want 1", cfg.Factory.HeavyStages)
	}
	cfg.Factory.HeavyStages = 0
	wantError(t, cfg.Validate(), "factory.heavy_stages must be at least 1")
	cfg = validFactoryConfig()
	cfg.Factory.MaxActive, cfg.Factory.MemoryGateSwap = 0, 101
	err := cfg.Validate()
	wantError(t, err, "factory.max_active must be at least 1", "factory.memory_gate_swap must be between 0")
}

func TestFactoryReviewerMustBeALogin(t *testing.T) {
	cfg := validFactoryConfig()
	cfg.Factory.Repos[0].Reviewer = "rev-ann"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"two words", "app/helper", "@rev-ann", "team/x"} {
		cfg.Factory.Repos[0].Reviewer = bad
		wantError(t, cfg.Validate(), "factory repo acme/app", "reviewer", bad)
	}
}

func TestFactoryCodexFallbackMustNameAClaudeRole(t *testing.T) {
	cfg := validFactoryConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for key, fallback := range cfg.Factory.CodexFallback {
		if r, _ := cfg.FactoryRole(key); r.Kind != KindCodex {
			t.Errorf("codex_fallback key %s is a %s role", key, r.Kind)
		}
		if r, _ := cfg.FactoryRole(fallback); r.Kind != KindClaude {
			t.Errorf("fallback %s of %s is a %s role", fallback, key, r.Kind)
		}
	}
	for name, edit := range map[string]func(*Config){
		"a codex fallback":    func(c *Config) { c.Factory.CodexFallback["fx-critic"] = "fx-cause" },
		"an unknown fallback": func(c *Config) { c.Factory.CodexFallback["fx-critic"] = "fx-nope" },
		"an empty fallback":   func(c *Config) { c.Factory.CodexFallback["fx-critic"] = "" },
		"a codex value under a claude key": func(c *Config) {
			c.Factory.CodexFallback["fx-judge"] = "fx-cause"
		},
		"an unknown role as key": func(c *Config) { c.Factory.CodexFallback["fx-nope"] = "fx-writer" },
	} {
		t.Run(name, func(t *testing.T) {
			c := validFactoryConfig()
			edit(c)
			wantError(t, c.Validate(), "factory.codex_fallback")
		})
	}
	// A Codex role with no fallback is a warning: after a Codex refusal the
	// task would wait for the operator.
	cfg = validFactoryConfig()
	delete(cfg.Factory.CodexFallback, "fx-critic")
	if w := cfg.Warnings(); !slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "fx-critic") && strings.Contains(s, "codex_fallback") }) {
		t.Errorf("warnings = %q, want one for fx-critic", w)
	}
}

// A role moved to Claude whose codex_fallback runs beside it in a stage (the
// points twin moved to Claude) keeps being that stage's second reader: the
// warning says so, and how to give it a questions file of its own, instead
// of calling the entry unused.
func TestAMovedSecondReadersWarningSaysItStillAsksNoOne(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+`
[[factory.role]]
name = "fx-points-codex"
kind = "claude"
`)
	if err != nil {
		t.Fatal(err)
	}
	want := `factory.codex_fallback key fx-points-codex is a claude role: no refusal hands its work to fx-points, but fx-points runs ` +
		`beside it in the feature kind's investigate stage, so it stays that stage's second reader and asks no one itself ` +
		`(fx-points-codex = "" in codex_fallback gives it a questions file of its own)`
	if w := cfg.Warnings(); !slices.Contains(w, want) {
		t.Errorf("warnings = %q, want %q", w, want)
	}
}

// A critic stage names exactly one role: its one critic.md has no role in
// its name, so a refused critic's file could only be set aside with another
// critic's, and a second critic's end would hold on the first one's file.
// The refusal says its fix: a stage of its own for each critic.
func TestACriticStageNamesExactlyOneRole(t *testing.T) {
	cfg := validFactoryConfig()
	editKind(cfg, "bug", func(s []FactoryStage) []FactoryStage {
		s[findStage(s, "critic")].Roles = []string{"fx-critic", "fx-critic-claude"}
		return s
	})
	wantError(t, cfg.Validate(), `stage "critic"`, "a critic stage names exactly one role (critic.md is one file for the stage), got 2: "+
		"give each critic a stage of its own")
}

// A Codex role with a codex_fallback outside its stage, in a stage that ends
// on the report, the PR body or the proof, is a warning: after a refusal its
// fallback runs on what the refused run left there (the report, the PR body,
// the proof and the commits on the task's branch), which the factory sets
// aside only for a findings or a critic stage.
func TestACodexRoleWhoseRefusedFilesStayIsAWarning(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+`
[factory]
codex_fallback = { fx-judge = "fx-critic-claude" }

[[factory.role]]
name = "fx-judge"
kind = "codex"
`)
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Warnings()
	for _, stage := range []string{"judge", "pr_body"} {
		if !slices.ContainsFunc(w, func(s string) bool {
			return strings.HasPrefix(s, "factory role fx-judge runs on Codex in the bug kind's "+stage+" stage") && strings.Contains(s, "not set aside")
		}) {
			t.Errorf("warnings %q, want one for fx-judge in the bug kind's %s stage", w, stage)
		}
	}
	if slices.ContainsFunc(mustLoadDefaults(t).Warnings(), func(s string) bool { return strings.Contains(s, "not set aside") }) {
		t.Error("the defaults warn of a refused run's files left, want none: no built-in Codex role runs in such a stage")
	}
}

// A user with no Codex, or who wants Claude on a role the defaults run on
// Codex, moves the role to Claude with a [[factory.role]] that sets its kind.
// Its codex_fallback entry then has no use: that is a warning, not an error
// (nothing else in the configuration could get rid of it), and the entry is
// not used. A key that names no role, and a value that names no Claude role,
// stay errors.
func TestAFactoryRoleCanMoveFromCodexToClaude(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+`
[[factory.role]]
name = "fx-cause"
kind = "claude"
`)
	if err != nil {
		t.Fatalf("a Codex role moved to Claude: %v", err)
	}
	if r, _ := cfg.FactoryRole("fx-cause"); r.Kind != KindClaude || r.Doing != "finding the cause" {
		t.Fatalf("fx-cause = %+v, want the claude kind and its other keys", r)
	}
	want := "factory.codex_fallback key fx-cause is a claude role: its fallback is not used"
	if w := cfg.Warnings(); !slices.Contains(w, want) {
		t.Errorf("warnings = %q, want %q", w, want)
	}
	// The other Codex role keeps its fallback and its silence.
	if w := cfg.Warnings(); slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "fx-critic") }) {
		t.Errorf("warnings = %q, fx-critic is still on Codex with its fallback", w)
	}

	// The same through Validate on a built configuration, and the entry
	// stays refused when its value is no Claude role.
	c := validFactoryConfig()
	c.Factory.Roles[slices.IndexFunc(c.Factory.Roles, func(r Role) bool { return r.Name == "fx-cause" })].Kind = KindClaude
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Factory.CodexFallback["fx-cause"] = "fx-critic"
	wantError(t, c.Validate(), "factory.codex_fallback fx-cause", "must be a claude role")
}

// An empty value in the user's codex_fallback removes the built-in entry
// (the tables merge entry by entry, so an empty table changes nothing).
func TestAnEmptyCodexFallbackRemovesTheDefault(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+`
[factory]
codex_fallback = { fx-cause = "" }
`)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := cfg.Factory.CodexFallback["fx-cause"]; ok {
		t.Errorf("codex_fallback still has fx-cause = %q", got)
	}
	if got := cfg.Factory.CodexFallback["fx-critic"]; got != "fx-critic-claude" {
		t.Errorf("codex_fallback fx-critic = %q, want the default kept", got)
	}
	if w := cfg.Warnings(); !slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "fx-cause") && strings.Contains(s, "codex_fallback") }) {
		t.Errorf("warnings = %q, want one for fx-cause, a Codex role with no fallback now", w)
	}

	cfg, err = loadCommittedWithLocal(t, testLocalConfig+"\n[factory]\ncodex_fallback = {}\n")
	if err != nil {
		t.Fatal(err)
	}
	if !equalAny(cfg.Factory.CodexFallback, DefaultFactory().CodexFallback) {
		t.Errorf("an empty table changed the entries: %v", cfg.Factory.CodexFallback)
	}

	// A later layer can set the entry again; the base file removes it too.
	cfg, err = loadFiles(t, t.TempDir(), map[string]string{"config.toml": minimalConfig + "\n[factory]\ncodex_fallback = { fx-critic = \"\" }\n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Factory.CodexFallback["fx-critic"]; ok || cfg.Factory.CodexFallback["fx-cause"] != "fx-cause-claude" {
		t.Errorf("codex_fallback = %v, want fx-critic removed by the base file", cfg.Factory.CodexFallback)
	}
}

// A factory role is an agent session that carries the two phrases the
// screen names its agent by; a review role carries neither.
func TestFactoryRolesNeedWhyAndDoingAndReviewRolesTakeNeither(t *testing.T) {
	cfg := validFactoryConfig()
	for _, r := range cfg.Factory.Roles {
		if r.Why == "" || r.Doing == "" {
			t.Errorf("default factory role %s has why %q and doing %q", r.Name, r.Why, r.Doing)
		}
	}
	i := slices.IndexFunc(cfg.Factory.Roles, func(r Role) bool { return r.Name == "fx-cause" })
	cfg.Factory.Roles[i].Why, cfg.Factory.Roles[i].Doing = "", "two\nlines"
	wantError(t, cfg.Validate(), "factory.role fx-cause", "why", "doing")

	cfg = validFactoryConfig()
	cfg.Roles[0].Doing = "reviewing"
	wantError(t, cfg.Validate(), "role "+cfg.Roles[0].Name, "why and doing are for [[factory.role]]")
}

func TestFactoryRolesAreCheckedLikeReviewRoles(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(r *Role)
		want string
	}{
		"unknown kind":   {func(r *Role) { r.Kind = "gemini" }, `kind "gemini" is not declared`},
		"a shell role":   {func(r *Role) { r.Kind, r.Mode, r.Command = KindShell, ModeShell, "true" }, "must be an agent session"},
		"a judge":        {func(r *Role) { r.Judge = true }, "cannot be a judge"},
		"a fix role":     {func(r *Role) { r.Fix = true }, "cannot be a fix role"},
		"an identity":    {func(r *Role) { r.Identity = "me" }, "identity is not used"},
		"missing prompt": {func(r *Role) { r.Prompt = "factory-nope.md" }, "factory-nope.md"},
		"bad name":       {func(r *Role) { r.Name = "FX" }, "name must match"},
		"a review name":  {func(r *Role) { r.Name = "claude-review" }, "claude-review"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validFactoryConfig()
			i := slices.IndexFunc(cfg.Factory.Roles, func(r Role) bool { return r.Name == "fx-history" })
			tc.edit(&cfg.Factory.Roles[i])
			wantError(t, cfg.Validate(), tc.want)
		})
	}
	cfg := validFactoryConfig()
	cfg.Factory.Roles = append(cfg.Factory.Roles, cfg.Factory.Roles[0])
	wantError(t, cfg.Validate(), "factory.role fx-repro", "already")
}

// A role overrides its kind's on_permission_prompt, in a [[factory.role]] as in
// a [[role]]: "deny" or "wait", merged by name key by key like the other keys,
// and a role that sets none answers as its kind does.
func TestAFactoryRoleTakesOnPermissionPrompt(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+`
[[factory.role]]
name = "fx-cause"
on_permission_prompt = "wait"

[[role]]
name = "claude-simplify"
on_permission_prompt = " Wait "
`)
	if err != nil {
		t.Fatalf("a factory role that waits: %v", err)
	}
	r, ok := cfg.FactoryRole("fx-cause")
	if !ok || r.OnPermissionPrompt != PermissionWait || r.Doing != "finding the cause" {
		t.Fatalf("fx-cause = %+v, want on_permission_prompt wait and its other keys kept", r)
	}
	kind, _ := cfg.KindSpec(r.Kind)
	if got := r.PermissionPrompt(kind); got != PermissionWait {
		t.Errorf("fx-cause PermissionPrompt = %q, want wait", got)
	}
	if other, _ := cfg.FactoryRole("fx-critic"); other.OnPermissionPrompt != "" {
		t.Errorf("fx-critic on_permission_prompt = %q, want none: the override is the one role's", other.OnPermissionPrompt)
	}
	if rev, ok := cfg.RoleByNameOrAlias(nil, "claude-simplify"); !ok || rev.OnPermissionPrompt != PermissionWait {
		t.Errorf("claude-simplify = %+v, %v, want on_permission_prompt wait (case and space ignored)", rev, ok)
	}

	for _, section := range []string{"[[factory.role]]\nname = \"fx-cause\"", "[[role]]\nname = \"claude-simplify\""} {
		_, err = loadCommittedWithLocal(t, testLocalConfig+"\n"+section+"\non_permission_prompt = \"maybe\"\n")
		wantError(t, err, "on_permission_prompt", `deny or wait, got "maybe"`)
	}
	c := validFactoryConfig()
	c.Factory.Roles[0].OnPermissionPrompt = "approve"
	wantError(t, c.Validate(), "factory.role "+c.Factory.Roles[0].Name, "on_permission_prompt must be deny or wait")
	c = validFactoryConfig()
	c.Roles[0].OnPermissionPrompt = PermissionDeny
	if err := c.Validate(); err != nil {
		t.Errorf("a review role that denies: %v", err)
	}
}

// PermissionPrompt is the role's value, else its kind's.
func TestARolePermissionPromptFallsBackToItsKind(t *testing.T) {
	for _, tc := range []struct{ role, kind, want string }{
		{"", PermissionDeny, PermissionDeny},
		{"", PermissionWait, PermissionWait},
		{PermissionWait, PermissionDeny, PermissionWait},
		{PermissionDeny, PermissionWait, PermissionDeny},
	} {
		got := Role{OnPermissionPrompt: tc.role}.PermissionPrompt(Kind{OnPermissionPrompt: tc.kind})
		if got != tc.want {
			t.Errorf("role %q on kind %q = %q, want %q", tc.role, tc.kind, got, tc.want)
		}
	}
}

// A shell role runs a command, not an agent that stops at a prompt, so the
// key would be dropped without a word.
func TestAShellRoleTakesNoOnPermissionPrompt(t *testing.T) {
	c := validFactoryConfig()
	i := slices.IndexFunc(c.Roles, func(r Role) bool { return r.IsShell() })
	if i < 0 {
		t.Fatal("no shell role among the defaults")
	}
	c.Roles[i].OnPermissionPrompt = PermissionWait
	wantError(t, c.Validate(), "role "+c.Roles[i].Name, "on_permission_prompt is for session roles only")
}

// title_format is the template of a PR's title, with {key} and {title}: a
// key of a [[factory.repo]] with no default in the file (the zero value
// stands for DefaultFactoryTitleFormat, "{key} {title}"), and a value
// without {title} is refused, naming the key and the placeholder.
func TestFactoryRepoTitleFormat(t *testing.T) {
	load := func(format string) (*Config, error) {
		return loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"title_format = "+format+"\n")
	}
	cfg, err := load(`"[{key}] {title}"`)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := cfg.FactoryRepo("talkable/talkable"); !ok || r.TitleFormat != "[{key}] {title}" {
		t.Errorf("title_format = %q, %v, want [{key}] {title}", r.TitleFormat, ok)
	}
	cfg, err = loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := cfg.FactoryRepo("talkable/talkable"); r.TitleFormat != "" || DefaultFactoryTitleFormat != "{key} {title}" {
		t.Errorf("title_format = %q without the key (default %q), want none and {key} {title}", r.TitleFormat, DefaultFactoryTitleFormat)
	}
	_, err = load(`"[{key}]"`)
	wantError(t, err, "title_format", `"[{key}]"`, "{title}")
}

// The repository's checks: the owner/name form once, the copy paths and
// names with {n}, positive limits, databases the way a pool names them, and
// the commands that are lists of words.
func TestFactoryChecksTheRepositoryBlock(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(r *FactoryRepo)
		want []string
	}{
		"no owner":         {func(r *FactoryRepo) { r.Repo = "app" }, []string{`factory repo "app"`, "owner/name"}},
		"no main clone":    {func(r *FactoryRepo) { r.MainClone = "" }, []string{"main_clone"}},
		"copies lack {n}":  {func(r *FactoryRepo) { r.Copies = "/p/app.factory" }, []string{"copies", "{n}"}},
		"copy name lacks":  {func(r *FactoryRepo) { r.CopyName = "factory" }, []string{"copy_name", "{n}"}},
		"no copies":        {func(r *FactoryRepo) { r.MaxCopies = -1 }, []string{"max_copies must be at least 1"}},
		"negative disk":    {func(r *FactoryRepo) { r.MinFreeDiskGB = -1 }, []string{"min_free_disk_gb"}},
		"bad database":     {func(r *FactoryRepo) { r.Databases = []string{"app_development"} }, []string{"database template", DatabaseSuffix}},
		"bad env key":      {func(r *FactoryRepo) { r.Env = map[string]string{"1X": "y"} }, []string{"env key", "1X"}},
		"empty install":    {func(r *FactoryRepo) { r.Installs = []FactoryInstall{{Lock: "Gemfile.lock"}} }, []string{"installs", "run"}},
		"install, no lock": {func(r *FactoryRepo) { r.Installs = []FactoryInstall{{Run: "pnpm build"}} }, []string{"installs", "lock or paths"}},
		"lock and paths": {func(r *FactoryRepo) {
			r.Installs = []FactoryInstall{{Lock: "Gemfile.lock", Paths: []string{"app/packs/"}, Run: "pnpm build"}}
		}, []string{"installs", "lock or paths"}},
		"blank paths":      {func(r *FactoryRepo) { r.Installs = []FactoryInstall{{Paths: []string{" "}, Run: "pnpm build"}} }, []string{"installs", "paths", "blank"}},
		"blank setup":      {func(r *FactoryRepo) { r.Setup = []string{" "} }, []string{"setup"}},
		"negative rows":    {func(r *FactoryRepo) { r.LargeTableRows = -5 }, []string{"large_table_rows"}},
		"blank console":    {func(r *FactoryRepo) { r.Consoles = []string{""} }, []string{"consoles"}},
		"error skill":      {func(r *FactoryRepo) { r.ErrorSkill = "two words" }, []string{"error_skill"}},
		"pr body skill":    {func(r *FactoryRepo) { r.PRBodySkill = "two words" }, []string{"pr_body_skill", "two words"}},
		"title format":     {func(r *FactoryRepo) { r.TitleFormat = "[{key}]" }, []string{"title_format", "{title}"}},
		"title format x2":  {func(r *FactoryRepo) { r.TitleFormat = "{title} {title}" }, []string{"title_format", "{title}", "once"}},
		"title format nl":  {func(r *FactoryRepo) { r.TitleFormat = "{key}\n{title}" }, []string{"title_format", "one line"}},
		"title format KEY": {func(r *FactoryRepo) { r.TitleFormat = "[{KEY}] {title}" }, []string{"title_format", "{KEY}", "{key}"}},
		"title format x":   {func(r *FactoryRepo) { r.TitleFormat = "{ticket}: {title}" }, []string{"title_format", "{ticket}"}},
		"copy file escape": {func(r *FactoryRepo) { r.CopyFiles = []string{"../secret"} }, []string{"copy_files"}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validFactoryConfig()
			tc.edit(&cfg.Factory.Repos[0])
			wantError(t, cfg.Validate(), tc.want...)
		})
	}
	cfg := validFactoryConfig()
	cfg.Factory.Repos = append(cfg.Factory.Repos, cfg.Factory.Repos[0])
	wantError(t, cfg.Validate(), "factory repo acme/app", "configured twice")
}

// The Jira type and the words of a prompt pick a kind of task that exists.
func TestFactoryKindPickersNameKnownKinds(t *testing.T) {
	cfg := validFactoryConfig()
	cfg.Factory.KindByJiraType["Epic"] = "saga"
	cfg.Factory.KindWords["saga"] = []string{"epic"}
	cfg.Factory.KindWords["bug"] = []string{" "}
	err := cfg.Validate()
	wantError(t, err, "factory.kind_by_jira_type", `"saga"`, "factory.kind_words", "bug")
}

// A factory repository's copies come out as the Pool the slot code provisions.
func TestFactoryRepoPoolIsTheCopiesAsAPool(t *testing.T) {
	r := FactoryRepo{Repo: "acme/app", Base: "main", MainClone: "/p/app", Copies: "/p/app.factory{n}", CopyName: "factory{n}", MaxCopies: 4,
		MinFreeDiskGB: 20, Setup: []string{"bin/setup"}, Teardown: []string{"bin/down"}, PostCheckout: []string{"bin/post"}, ResetDB: []string{"bin/reset"},
		Databases: []string{"app__{slug}"}, Env: map[string]string{"A": "{slot}"}, CopyFiles: []string{".env"}, StripEnv: []string{"X"}}
	p := r.Pool()
	if p.Repo != "acme/app" || p.MainClone != "/p/app" || p.SlotName != "factory{n}" || p.SlotPath != "/p/app.factory{n}" || p.Base != "main" ||
		p.Min != 0 || p.Max != 4 || p.MinFreeDiskGB != 20 || p.IdleRemoveAfter.Duration != DefaultIdleRemoveAfter {
		t.Errorf("pool = %+v", p)
	}
	if !slices.Equal(p.Setup, r.Setup) || !slices.Equal(p.Teardown, r.Teardown) || !slices.Equal(p.PostCheckout, r.PostCheckout) ||
		!slices.Equal(p.ResetDB, r.ResetDB) || !slices.Equal(p.Databases, r.Databases) || !slices.Equal(p.CopyFiles, r.CopyFiles) ||
		!slices.Equal(p.StripEnv, r.StripEnv) || p.Env["A"] != "{slot}" {
		t.Errorf("pool = %+v does not carry the repository's commands", p)
	}
	if p.Slot(2) != "factory2" || !strings.HasSuffix(p.Path(2), "/p/app.factory2") {
		t.Errorf("slot 2 = %q at %q", p.Slot(2), p.Path(2))
	}
	p.Setup[0] = "changed"
	if r.Setup[0] != "bin/setup" {
		t.Error("Pool shares the repository's slices")
	}
}

// The Go defaults and config.defaults.toml are two writings of the same
// factory: the roles (normalized, as every role is) and the kinds equal.
func TestFactoryGoDefaultsEqualTheEmbeddedFile(t *testing.T) {
	file := mustLoadDefaults(t).Factory
	goDefaults := Defaults().Factory
	if !equalAny(file.Roles, goDefaults.Roles) {
		t.Errorf("roles differ:\nfile %+v\nGo   %+v", file.Roles, goDefaults.Roles)
	}
	if !equalAny(file.Kinds, goDefaults.Kinds) || !equalAny(file.CodexFallback, goDefaults.CodexFallback) ||
		!equalAny(file.KindByJiraType, goDefaults.KindByJiraType) || !equalAny(file.KindWords, goDefaults.KindWords) {
		t.Errorf("tables differ:\nfile %+v\nGo   %+v", file, goDefaults)
	}
	// A base file that writes no [factory] starts from the Go defaults.
	cfg, err := loadFiles(t, t.TempDir(), map[string]string{"config.toml": minimalConfig})
	if err != nil {
		t.Fatal(err)
	}
	if !equalAny(cfg.Factory, goDefaults) {
		t.Errorf("a config without [factory] has %+v, want the defaults %+v", cfg.Factory, goDefaults)
	}
}

// The factory reads its prompts from files that exist, are templates and
// stay out of the review pipeline's data shapes; the fixer alone takes the
// fix role's prompt (fix.md), whose data is the fix job's.
func TestFactoryRolesNameEmbeddedPrompts(t *testing.T) {
	cfg := mustLoadDefaults(t)
	for _, r := range cfg.Factory.Roles {
		p, err := cfg.RolePrompt(r, PromptInitial)
		if err != nil {
			t.Errorf("role %s: %v", r.Name, err)
			continue
		}
		if r.Name == FactoryFixerRole {
			if p.Name != DefaultFixPrompt {
				t.Errorf("the fixer's prompt is %s, want %s", p.Name, DefaultFixPrompt)
			}
			continue
		}
		if !strings.HasPrefix(p.Name, "factory-") {
			t.Errorf("role %s prompt %s is not a factory prompt", r.Name, p.Name)
		}
		if err := parseTemplate(p.Name, p.Text); err != nil {
			t.Errorf("prompt %s: %v", p.Name, err)
		}
	}
}

// The files the ready card's FLAGS line names as sensitive are a [factory]
// key, sensitive: path globs (MatchPath's), by default Gemfile.lock, the
// workflows and the config files; a user's list replaces it, and a
// malformed glob is refused.
func TestFactorySensitiveFilesAreConfigured(t *testing.T) {
	want := []string{"Gemfile.lock", ".github/workflows/**", "config/**"}
	for _, cfg := range []*Config{mustLoadDefaults(t), Defaults()} {
		if !slices.Equal(cfg.Factory.Sensitive, want) {
			t.Fatalf("factory.sensitive = %q, want %q", cfg.Factory.Sensitive, want)
		}
	}
	cfg, err := loadFiles(t, t.TempDir(), map[string]string{"config.toml": minimalConfig + "\n[factory]\nsensitive = [\"db/structure.sql\"]\n"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Factory.Sensitive, []string{"db/structure.sql"}) {
		t.Fatalf("a config's sensitive = %q, want it to replace the defaults", cfg.Factory.Sensitive)
	}
	for _, bad := range []string{"", "config/**x", "a//b"} {
		cfg := validFactoryConfig()
		cfg.Factory.Sensitive = []string{bad}
		wantError(t, cfg.Validate(), "factory.sensitive")
	}
}

// The liaison, fx-liaison, talks with you about a task: a Claude agent that
// asks you questions itself, so magnum never answers its dialogs, and one
// that waits a day for you. No stage names it, so no stage launches it: the
// factory starts it for a task by a request.
func TestTheLiaisonRoleWaitsForYouAndNoStageLaunchesIt(t *testing.T) {
	for _, cfg := range []*Config{mustLoadDefaults(t), Defaults()} {
		r, ok := cfg.FactoryRole("fx-liaison")
		if !ok {
			t.Fatal("the factory has no fx-liaison role")
		}
		if r.Kind != KindClaude || r.Effort != "high" || r.Prompt != "factory-liaison.md" || r.Timeout.Duration != 24*time.Hour ||
			r.OnPermissionPrompt != PermissionWait ||
			r.Why != "talk with you about the task: ask its questions, explain, act on your word" || r.Doing != "talking with you" {
			t.Errorf("fx-liaison = %+v", r)
		}
		if got := r.PermissionPrompt(cfg.Kinds[KindClaude]); got != PermissionWait {
			t.Errorf("fx-liaison answers a permission-shaped dialog by %q, want %q", got, PermissionWait)
		}
		for name, kind := range cfg.Factory.Kinds {
			for _, st := range kind.Stages {
				if slices.Contains(st.Roles, "fx-liaison") {
					t.Errorf("kind %s, stage %s names fx-liaison: a stage would launch it", name, st.Name)
				}
			}
		}
		if errs := cfg.validateFactoryRoles(); len(errs) > 0 {
			t.Errorf("the factory's roles = %v", errs)
		}
	}
}

// The pr_body stage of every built-in kind gives its judge the PR body's
// own prompt.
func TestThePRBodyStageHasItsOwnPrompt(t *testing.T) {
	for _, cfg := range []*Config{mustLoadDefaults(t), Defaults()} {
		for _, name := range []string{"bug", "feature", "chore"} {
			i := slices.IndexFunc(cfg.Factory.Kinds[name].Stages, func(s FactoryStage) bool { return s.End == FactoryEndPRBody })
			if i < 0 || cfg.Factory.Kinds[name].Stages[i].Prompt != "factory-pr-body.md" {
				t.Errorf("kind %s: the pr_body stage %+v, want prompt factory-pr-body.md", name, cfg.Factory.Kinds[name].Stages)
			}
		}
	}
}

// qaRepoToml is factoryRepoToml with what QA needs of the repository: the
// server and the copy's PORT.
const qaRepoToml = factoryRepoToml + `server = "bin/dev"
env = { PORT = "31{n}0" }
`

// validQAConfig is validFactoryConfig whose repository declares QA, every
// key at its default: a server, the copy's PORT, a when and a url.
func validQAConfig() *Config {
	cfg := validFactoryConfig()
	r := &cfg.Factory.Repos[0]
	r.Server = "bin/dev"
	r.Env = map[string]string{"PORT": "31{n}0"}
	r.QA = &FactoryQA{When: "bin/user-facing", URL: "http://app.example.localhost:{port}", Ready: DefaultQAReady,
		Boot: Duration{DefaultQABoot}, Cap: Duration{DefaultQACap}, MaxPages: DefaultQAMaxPages, Fixes: DefaultQAFixes}
	return cfg
}

// A repository runs no visual QA unless its block says how: no
// [factory.repo.qa], no QA.
func TestARepoWithoutAQABlockHasNoQA(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+qaRepoToml)
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := cfg.FactoryRepo("talkable/talkable"); !ok || r.QA != nil {
		t.Fatalf("repo = %+v, %v: no [factory.repo.qa] must mean no QA", r.QA, ok)
	}
	if cfg.Factory.Browser != "" {
		t.Errorf("factory.browser = %q, want none: the first browser of DefaultFactoryBrowsers that exists", cfg.Factory.Browser)
	}
}

// [factory.repo.qa] needs only when and url: the ready path, the boot, the
// cap, the pages and the fix turns take the design's values, and the skill
// is trimmed.
func TestTheQABlockTakesItsDefaults(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+qaRepoToml+`
  [factory.repo.qa]
  when = "bin/user-facing"
  url = "http://app.example.localhost:{port}"
  skill = "  example:qa  "
`)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := cfg.FactoryRepo("talkable/talkable")
	q := r.QA
	if q == nil {
		t.Fatal("the repository has no QA")
	}
	if q.When != "bin/user-facing" || q.URL != "http://app.example.localhost:{port}" || q.Skill != "example:qa" || q.SignIn != "" ||
		q.Data != "" || q.ServerStop != "" {
		t.Errorf("qa = %+v", *q)
	}
	if q.Ready != "/" || q.Boot.Duration != 5*time.Minute || q.Cap.Duration != 50*time.Minute || q.MaxPages != 12 || q.Fixes != 2 {
		t.Errorf("qa = %+v, want ready /, boot 5m, cap 50m, 12 pages and 2 fixes", *q)
	}
	if got := q.PageURL(3110, q.Ready); got != "http://app.example.localhost:3110/" {
		t.Errorf("PageURL = %q", got)
	}
}

// [factory.repo.qa] data is the walker's line on the local records it uses
// (a seeded site and its campaigns), read as written beside the sign-in.
func TestTheQABlockReadsTheWalkersLocalData(t *testing.T) {
	cfg, err := loadCommittedWithLocal(t, testLocalConfig+qaRepoToml+`
  [factory.repo.qa]
  when = "bin/user-facing"
  url = "http://app.example.localhost:{port}"
  sign_in = "open /login as the seeded admin"
  data = "the first seeded shop has demo orders; read their ids with bin/rails runner"
`)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := cfg.FactoryRepo("talkable/talkable")
	if r.QA == nil || r.QA.Data != "the first seeded shop has demo orders; read their ids with bin/rails runner" ||
		r.QA.SignIn != "open /login as the seeded admin" {
		t.Fatalf("qa = %+v, want its data and sign_in as written", r.QA)
	}
}

// PageURL is the url with the copy's port in place of {port}, then the
// path, with one slash between them: a path without its leading slash stays
// a path on the copy's host, never a login or a host of its own.
func TestQAPageURLRendersThePortThenThePath(t *testing.T) {
	for _, tc := range []struct{ url, path, want string }{
		{"http://app.example.localhost:{port}", "/settings/security", "http://app.example.localhost:3120/settings/security"},
		{"http://127.0.0.1:{port}/", "/", "http://127.0.0.1:3120/"},
		{"https://app.example.localhost:{port}/shop", "/cart", "https://app.example.localhost:3120/shop/cart"},
		{"http://localhost:{port}", "settings", "http://localhost:3120/settings"},
		{"http://localhost:{port}", "@evil.example.com", "http://localhost:3120/@evil.example.com"},
	} {
		got := (FactoryQA{URL: tc.url}).PageURL(3120, tc.path)
		if got != tc.want {
			t.Errorf("PageURL(%q, %q) = %q, want %q", tc.url, tc.path, got, tc.want)
		}
		if u, err := url.Parse(got); err != nil || !LocalHost(u.Hostname()) || u.Port() != "3120" {
			t.Errorf("PageURL(%q, %q) = %q is not on the copy's host and port", tc.url, tc.path, got)
		}
	}
}

// QA walks the copy's own server and nothing else: its url is on this Mac,
// on the copy's port, and the repository has the server and the PORT that
// make that port; the limits stay within the design's.
func TestTheQABlockIsValidated(t *testing.T) {
	if err := validQAConfig().Validate(); err != nil {
		t.Fatalf("a valid QA block: %v", err)
	}
	for name, tc := range map[string]struct {
		edit func(r *FactoryRepo)
		want string
	}{
		"no when":            {func(r *FactoryRepo) { r.QA.When = " " }, "qa.when"},
		"url off the Mac":    {func(r *FactoryRepo) { r.QA.URL = "http://staging.example.com:{port}" }, "qa.url"},
		"url not http":       {func(r *FactoryRepo) { r.QA.URL = "ftp://localhost:{port}" }, "qa.url"},
		"url with a login":   {func(r *FactoryRepo) { r.QA.URL = "http://qa:secret@localhost:{port}" }, "qa.url"},
		"url without {port}": {func(r *FactoryRepo) { r.QA.URL = "http://app.example.localhost:3000" }, "{port}"},
		"{port} not as port": {func(r *FactoryRepo) { r.QA.URL = "http://localhost:3000/{port}" }, "{port}"},
		"a written port 1":   {func(r *FactoryRepo) { r.QA.URL = "http://localhost:1" }, "{port}"},
		"ready":              {func(r *FactoryRepo) { r.QA.Ready = "up" }, "qa.ready"},
		"skill":              {func(r *FactoryRepo) { r.QA.Skill = "a b" }, "qa.skill"},
		"sign_in two lines":  {func(r *FactoryRepo) { r.QA.SignIn = "/dev/sign-in\nthen the form" }, "qa.sign_in"},
		"data two lines":     {func(r *FactoryRepo) { r.QA.Data = "the first shop\r\nits orders" }, "qa.data"},
		"boot over cap":      {func(r *FactoryRepo) { r.QA.Boot = Duration{time.Hour} }, "qa.boot"},
		"no boot":            {func(r *FactoryRepo) { r.QA.Boot = Duration{-time.Minute} }, "qa.boot"},
		"cap over 3h":        {func(r *FactoryRepo) { r.QA.Boot, r.QA.Cap = Duration{time.Hour}, Duration{4 * time.Hour} }, "qa.cap"},
		"31 pages":           {func(r *FactoryRepo) { r.QA.MaxPages = 31 }, "qa.max_pages"},
		"no pages":           {func(r *FactoryRepo) { r.QA.MaxPages = 0 }, "qa.max_pages"},
		"no fixes":           {func(r *FactoryRepo) { r.QA.Fixes = 0 }, "qa.fixes"},
		"6 fixes":            {func(r *FactoryRepo) { r.QA.Fixes = 6 }, "qa.fixes"},
		"env without PORT":   {func(r *FactoryRepo) { r.Env = map[string]string{"WT_BRANCH": "{copy}"} }, "PORT"},
		"PORT not a number":  {func(r *FactoryRepo) { r.Env["PORT"] = "31{n}O" }, `PORT "31{n}O"`},
		"PORT below 1024":    {func(r *FactoryRepo) { r.Env["PORT"] = "8{n}" }, `PORT "8{n}"`},
		"PORT over 65535":    {func(r *FactoryRepo) { r.Env["PORT"] = "70{n}00" }, `PORT "70{n}00"`},
		"one PORT for all":   {func(r *FactoryRepo) { r.Env["PORT"] = "3000" }, `PORT "3000"`},
		"no server":          {func(r *FactoryRepo) { r.Server = "" }, "server"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validQAConfig()
			tc.edit(&cfg.Factory.Repos[0])
			err := cfg.Validate()
			wantError(t, err, "factory repo acme/app", tc.want)
			if errs := validateErrs(err); len(errs) != 1 {
				t.Errorf("%d errors, want the one of %s alone: %v", len(errs), name, errs)
			}
		})
	}
}

// A qa stage runs the fx-qa walker (or the roles it names) and ends on the
// qa end fact; it looks at a change the review passed, so it comes after a
// review stage, once per kind, and a field of another type is a mistake.
func TestAQAStageNeedsRolesTheQAEndAndAReviewBeforeIt(t *testing.T) {
	qa := func(before string, edits ...func(st *FactoryStage)) func(s []FactoryStage) []FactoryStage {
		return func(s []FactoryStage) []FactoryStage {
			st := FactoryStage{Name: "qa", Type: FactoryStageQA, Roles: []string{"fx-qa"}, End: FactoryEndQA}
			for _, edit := range edits {
				edit(&st)
			}
			return slices.Insert(s, findStage(s, before), st)
		}
	}
	// noQA is the built-in bug kind without its own qa stage, so each case
	// places the one it tests.
	noQA := func(s []FactoryStage) []FactoryStage {
		return slices.DeleteFunc(s, func(st FactoryStage) bool { return st.Type == FactoryStageQA })
	}
	cfg := validFactoryConfig()
	editKind(cfg, "bug", func(s []FactoryStage) []FactoryStage { return qa("pr_body")(noQA(s)) })
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a qa stage after the local review: %v", err)
	}
	cases := map[string]struct {
		edit func(s []FactoryStage) []FactoryStage
		want []string
	}{
		"before the review": {qa("local_review"), []string{`stage "qa"`, "must come after a review stage"}},
		"no roles":          {qa("pr_body", func(st *FactoryStage) { st.Roles = nil }), []string{`stage "qa"`, "needs roles"}},
		"unknown role":      {qa("pr_body", func(st *FactoryStage) { st.Roles = []string{"fx-nope"} }), []string{`stage "qa"`, `unknown role "fx-nope"`}},
		"end clean":         {qa("pr_body", func(st *FactoryStage) { st.End = FactoryEndClean }), []string{`stage "qa"`, `end "clean" must be qa`}},
		"no end":            {qa("pr_body", func(st *FactoryStage) { st.End = "" }), []string{`stage "qa"`, `end "" must be qa`}},
		"a prompt":          {qa("pr_body", func(st *FactoryStage) { st.Prompt = "factory-qa.md" }), []string{`stage "qa"`, "prompt is for agents stages only"}},
		"when wide":         {qa("pr_body", func(st *FactoryStage) { st.When = FactoryWhenWide }), []string{`stage "qa"`, "when", "remove its when"}},
		"two roles": {qa("pr_body", func(st *FactoryStage) { st.Roles = []string{"fx-qa", "fx-writer"} }),
			[]string{`stage "qa"`, "names exactly one role"}},
		"after the ready card": {qa("publish"), []string{`stage "qa"`, "must come before the " + FactoryDecisionReadyPush + " decision"}},
		"two qa stages": {func(s []FactoryStage) []FactoryStage {
			s = qa("pr_body")(s)
			return qa("pr_body", func(st *FactoryStage) { st.Name = "qa_again" })(s)
		}, []string{`stage "qa_again"`, "at most one qa stage"}},
		"the qa end on an agents stage": {func(s []FactoryStage) []FactoryStage { s[0].End = FactoryEndQA; return s },
			[]string{`stage "investigate"`, `end "qa" is for qa stages only`}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validFactoryConfig()
			editKind(cfg, "bug", func(s []FactoryStage) []FactoryStage { return tc.edit(noQA(s)) })
			err := cfg.Validate()
			wantError(t, err, append([]string{"factory kind bug"}, tc.want...)...)
			if errs := validateErrs(err); len(errs) != 1 {
				t.Errorf("%d errors, want the one of %s alone: %v", len(errs), name, errs)
			}
		})
	}
}

// The factory's headless browser is a path it starts as it is: absolute
// after ~ expands, or none (the first of DefaultFactoryBrowsers that exists).
func TestFactoryBrowserMustBeAbsolute(t *testing.T) {
	cfg := validFactoryConfig()
	cfg.Factory.Browser = "chrome"
	wantError(t, cfg.Validate(), "factory.browser", "chrome")
	cfg.Factory.Browser = DefaultFactoryBrowsers[1]
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadCommittedWithLocal(t, testLocalConfig+"\n[factory]\nbrowser = \"~/Applications/Chromium.app/Contents/MacOS/Chromium\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if b := loaded.Factory.Browser; strings.Contains(b, "~") || !strings.HasSuffix(b, "/Applications/Chromium.app/Contents/MacOS/Chromium") {
		t.Errorf("factory.browser = %q, want ~ expanded", b)
	}
}

// LocalHost is true for this Mac's own names only: localhost, a name under
// .localhost, and the loopback addresses QA's pages may sit on.
func TestLocalHostTakesOnlyTheMacsOwnNames(t *testing.T) {
	for _, h := range []string{"localhost", "LOCALHOST", "app.example.localhost", "127.0.0.1", "::1"} {
		if !LocalHost(h) {
			t.Errorf("LocalHost(%q) = false", h)
		}
	}
	for _, h := range []string{"example.com", "localhost.example.com", "10.0.0.1", "127.0.0.2", "", ".localhost", "[::1]"} {
		if LocalHost(h) {
			t.Errorf("LocalHost(%q) = true", h)
		}
	}
}

// fx-qa, the QA walker, looks at the changed pages in a browser: a Claude
// session at high effort with 35 minutes, which the built-in kinds' qa
// stage names.
func TestTheQAWalkerRoleIsAClaudeSessionOf35Minutes(t *testing.T) {
	for _, cfg := range []*Config{mustLoadDefaults(t), Defaults()} {
		r, ok := cfg.FactoryRole("fx-qa")
		if !ok {
			t.Fatal("the factory has no fx-qa role")
		}
		if r.Kind != KindClaude || r.Effort != "high" || r.Prompt != "factory-qa.md" || r.Timeout.Duration != 35*time.Minute ||
			r.Why != "look at the changed pages in a browser, in the states the ticket names" || r.Doing != "walking the pages" {
			t.Errorf("fx-qa = %+v", r)
		}
	}
}

// qaDeniedTools is the walker's one --disallowedTools: every MCP tool, and
// open and osascript as bare commands and by their /usr/bin paths (a deny
// rule does not reach inside `sh -c` or an interpreter, which the factory's
// shims cover).
const qaDeniedTools = "--disallowedTools=mcp__*,Bash(open:*),Bash(/usr/bin/open:*),Bash(osascript:*),Bash(/usr/bin/osascript:*)"

// The QA walker's launch takes no browser but the factory's Chrome: no
// Claude in Chrome, whatever your setting, no MCP tool at all (the claude
// kind keeps your MCP servers out already, with --strict-mcp-config, which
// the role does not repeat), and no bare open or osascript, nor either by its
// /usr/bin path.
func TestTheQAWalkerLaunchesWithoutChromeOrMCPTools(t *testing.T) {
	for _, cfg := range []*Config{mustLoadDefaults(t), Defaults()} {
		r, ok := cfg.FactoryRole("fx-qa")
		if !ok {
			t.Fatal("the factory has no fx-qa role")
		}
		if want := []string{"--no-chrome", qaDeniedTools}; !slices.Equal(r.Args, want) {
			t.Fatalf("fx-qa args %q, want %q", r.Args, want)
		}
		for _, wrapper := range []bool{false, true} {
			line := cfg.Kinds[r.AgentKind()].Argv(LaunchArgs{Effort: r.Effort, Wrapper: wrapper, Extra: r.Args})
			for _, want := range []string{"--no-chrome", qaDeniedTools, "--strict-mcp-config"} {
				if n := slices.Index(line, want); n < 0 || slices.Index(line[n+1:], want) >= 0 {
					t.Errorf("fx-qa's launch line %q (wrapper %v) has %q other than once", line, wrapper, want)
				}
			}
		}
	}
}

// Every built-in kind looks at its change's pages once the local review
// passed it: the stage after local_review is the qa stage of the fx-qa
// walker (a repository without [factory.repo.qa] skips it).
func TestTheDefaultKindsRunQAAfterTheLocalReview(t *testing.T) {
	want := FactoryStage{Name: "qa", Type: FactoryStageQA, Roles: []string{"fx-qa"}, End: FactoryEndQA}
	for _, cfg := range []*Config{Defaults(), mustLoadDefaults(t)} {
		for _, name := range []string{"bug", "feature", "chore"} {
			stages := cfg.Factory.Kinds[name].Stages
			i := findStage(stages, "local_review")
			if i < 0 || i+1 >= len(stages) || !equalAny(stages[i+1], want) {
				t.Errorf("kind %s: the stage after local_review is not %+v: %+v", name, want, stages)
			}
		}
	}
}

// Databases that no setup makes break every copy and slot: the config says so before the first one is made.
func TestDatabasesWithoutASetupAreAWarning(t *testing.T) {
	c := &Config{Pools: []Pool{{Repo: "example/pool", Databases: []string{"a__{slug}"}}, {Repo: "example/bare"}}}
	c.Factory.Repos = []FactoryRepo{{Repo: "example/app", Databases: []string{"a__{slug}"}}, {Repo: "example/site"},
		{Repo: "example/made", Databases: []string{"a__{slug}"}, Setup: []string{"bin/worktree-setup"}}}
	got := c.databasesWithoutSetup()
	if len(got) != 2 || !strings.HasPrefix(got[0], "[[pool]] example/pool: ") || !strings.HasPrefix(got[1], "[[factory.repo]] example/app: ") {
		t.Errorf("warnings %q, want one for example/pool and one for example/app", got)
	}
}
