package evalrun

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/prompts"
)

// The inputs a replay records name what its review read besides the PR and the notes: the judge
// skill, the roles' prompts and the role config. Any of them changed is another baseline. The
// reviewers' part moves with a reviewer's prompt or role config, never with a judge's prompt or
// skill, so a judge-only replay of a judge change still takes the reports of a full replay.
func TestInputsChangeWithTheSkillAPromptOrARoleAndReviewerInputsWithTheReviewersOnly(t *testing.T) {
	cfg := testConfig(t)
	all, rev := Inputs(cfg), ReviewerInputs(cfg)
	if len(all) != 12 || Inputs(cfg) != all || len(rev) != 12 || ReviewerInputs(cfg) != rev || all == rev {
		t.Fatalf("inputs %q and reviewer inputs %q: want two 12-hex hashes, each stable", all, rev)
	}
	seen := map[string]string{all: "the start"}
	changed := func(what string, reviewers bool) {
		t.Helper()
		got := Inputs(cfg)
		if prev, ok := seen[got]; ok {
			t.Errorf("after %s the inputs are %s, as after %s", what, got, prev)
		}
		seen[got] = what
		if r := ReviewerInputs(cfg); (r != rev) != reviewers {
			t.Errorf("after %s the reviewer inputs are %s (were %s), want them changed: %v", what, r, rev, reviewers)
		}
		rev = ReviewerInputs(cfg)
	}
	judge := cfg.JudgeFor(nil)
	writeFile(t, config.SkillPath(judge.Skill, cfg.Layout), "# Review skill\n")
	changed("writing the skill", false)
	writeFile(t, filepath.Join(cfg.Pipeline.PromptsDir, judge.PromptFile(config.PromptInitial)), "Review {{.URL}}.\n")
	changed("writing the judge's prompt", false)
	reviewer := -1
	for i, r := range cfg.Roles {
		if !r.Judge && r.PromptFile(config.PromptInitial) != "" {
			reviewer = i
			break
		}
	}
	if reviewer < 0 {
		t.Fatal("no reviewer role in the built-in config")
	}
	writeFile(t, filepath.Join(cfg.Pipeline.PromptsDir, cfg.Roles[reviewer].PromptFile(config.PromptInitial)), "Look at {{.URL}}.\n")
	changed("writing a reviewer's prompt", true)
	cfg.Roles[reviewer].Effort += "-changed"
	changed("changing a reviewer's effort", true)
	if Inputs(nil) != "" || ReviewerInputs(nil) != "" {
		t.Error("a nil config has inputs")
	}
}

// Every judge prompt includes blocks of judge-shared.md, so a replay's inputs cover that file: an
// edit of it alone, with every prompt file unchanged, is another baseline of the round, and the
// reviewers, whose prompts include none of it, keep theirs.
func TestAnEditOfThePartialsFileAloneChangesTheInputs(t *testing.T) {
	cfg := testConfig(t)
	embedded, rev := Inputs(cfg), ReviewerInputs(cfg)
	shared, ok := prompts.Read(config.SharedPrompt)
	if !ok {
		t.Fatal("no embedded partials file")
	}
	file := filepath.Join(cfg.Pipeline.PromptsDir, config.SharedPrompt)
	writeFile(t, file, shared)
	if got := Inputs(cfg); got != embedded {
		t.Errorf("a prompts_dir copy of the embedded partials file gave inputs %s, want %s: the texts count, not where they are", got, embedded)
	}
	writeFile(t, file, strings.Replace(shared, "load no other skill.", "load no other skill, ever.", 1))
	if got := Inputs(cfg); got == embedded {
		t.Errorf("an edited partials file left the inputs at %s", got)
	}
	if got := ReviewerInputs(cfg); got != rev {
		t.Errorf("an edited partials file changed the reviewer inputs from %s to %s", rev, got)
	}
}

// The sentence that has a role read the repository notes in parts lives in the prompt files, never in
// magnum's code, so an edit of it is another baseline: in the judge's partials file it changes the round's
// inputs and leaves the reviewers', in a reviewer's prompt it changes both.
func TestAnEditOfTheNotesPartsSentenceChangesTheInputs(t *testing.T) {
	const sentence = "Read the repository notes in these parts, one part per tool call. Never print two parts in one call."
	cfg := testConfig(t)
	embedded, rev := Inputs(cfg), ReviewerInputs(cfg)
	for _, tc := range []struct {
		name         string
		reviewersToo bool
	}{{config.SharedPrompt, false}, {"claude-review.md", true}} {
		text, ok := prompts.Read(tc.name)
		if !ok || !strings.Contains(text, sentence) {
			t.Fatalf("%s lacks the parts sentence", tc.name)
		}
		file := filepath.Join(cfg.Pipeline.PromptsDir, tc.name)
		writeFile(t, file, strings.Replace(text, sentence, "Read the repository notes in these parts.", 1))
		if got := Inputs(cfg); got == embedded {
			t.Errorf("%s: an edited parts sentence left the inputs at %s", tc.name, got)
		}
		if got := ReviewerInputs(cfg); (got != rev) != tc.reviewersToo {
			t.Errorf("%s: an edited parts sentence moved the reviewer inputs from %s to %s: want a change %v", tc.name, rev, got, tc.reviewersToo)
		}
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
}

// The judge and the reviewers read the repository's stakes line (config.StakesFor), so a replay's inputs
// cover it: a stakes edit on a [[watch]] or a [[repo]] block is another baseline, in the round's inputs and
// in the reviewers', and the same config gives the same hashes. A config with no stakes line hashes as it
// did before the lines counted, so only the configs that set one replay their baseline once.
func TestAStakesChangeChangesTheInputs(t *testing.T) {
	cfg := testConfig(t)
	none, noneRev := Inputs(cfg), ReviewerInputs(cfg)
	cfg.Watches = []config.Watch{{Owner: "example", Stakes: "a billing service"}}
	cfg.Repos = []config.Repo{{Repo: "example/widgets", Stakes: "money moves here"}}
	all, rev := Inputs(cfg), ReviewerInputs(cfg)
	if Inputs(cfg) != all || ReviewerInputs(cfg) != rev {
		t.Fatalf("the same config gave inputs %q then %q: want them stable", all, Inputs(cfg))
	}
	if all == none || rev == noneRev {
		t.Errorf("a config with stakes lines has the inputs %s/%s of one without (%s/%s)", all, rev, none, noneRev)
	}
	seen := map[string]string{all: "the start"}
	changed := func(what string) {
		t.Helper()
		got, r := Inputs(cfg), ReviewerInputs(cfg)
		if prev, ok := seen[got]; ok {
			t.Errorf("after %s the inputs are %s, as after %s", what, got, prev)
		}
		seen[got] = what
		if r == rev {
			t.Errorf("after %s the reviewer inputs are still %s", what, r)
		}
		rev = r
	}
	cfg.Watches[0].Stakes = "a billing service, and the ledger"
	changed("editing the watch's stakes")
	cfg.Repos[0].Stakes = "money moves here, and PII"
	changed("editing the repository's stakes")
	cfg.Repos[0].Stakes = ""
	changed("removing the repository's stakes")
	cfg.Repos = append(cfg.Repos, config.Repo{Repo: "example/gadgets", Stakes: "a billing service, and the ledger"})
	changed("adding another repository's stakes")
	cfg.Repos, cfg.Watches = nil, nil
	if got, r := Inputs(cfg), ReviewerInputs(cfg); got != none || r != noneRev {
		t.Errorf("with no stakes line the inputs are %s/%s, want the %s/%s of a config without blocks", got, r, none, noneRev)
	}
}

// Only the judge reads how many simplifications it may post (config.MaxSimplificationsFor), so a cap edit
// on [pipeline] or a [[repo]] block is another baseline in the round's inputs and leaves the reviewers'
// alone: a judge-only replay of it still takes a full replay's reports. The cap in effect counts, not how
// it is written (a [pipeline] 0 is the default), and the blocks' order is not an input.
func TestASimplificationCapChangeChangesTheInputsButNotTheReviewers(t *testing.T) {
	cfg := testConfig(t)
	cfg.Repos = []config.Repo{{Repo: "example/widgets"}}
	all, rev := Inputs(cfg), ReviewerInputs(cfg)
	seen := map[string]string{all: "the start"}
	changed := func(what string, want bool) {
		t.Helper()
		got := Inputs(cfg)
		if prev, ok := seen[got]; ok == want {
			if want {
				t.Errorf("after %s the inputs are %s, as after %s", what, got, prev)
			} else {
				t.Errorf("after %s the inputs are %s, want them unchanged", what, got)
			}
		}
		seen[got] = what
		if r := ReviewerInputs(cfg); r != rev {
			t.Errorf("after %s the reviewer inputs are %s, want %s: the reviewers do not read the cap", what, r, rev)
		}
	}
	cfg.Repos[0].MaxSimplifications = 2
	changed("setting the repository's cap", true)
	cfg.Repos[0].MaxSimplifications = 3
	changed("editing the repository's cap", true)
	cfg.Repos = append(cfg.Repos, config.Repo{Repo: "example/gadgets", MaxSimplifications: 4})
	changed("adding another repository's cap", true)
	cfg.Pipeline.MaxSimplifications = 7
	changed("editing [pipeline]'s cap", true)
	ordered := Inputs(cfg)
	slices.Reverse(cfg.Repos)
	if got := Inputs(cfg); got != ordered {
		t.Errorf("listed the other way round the inputs are %s, want %s", got, ordered)
	}

	cfg = testConfig(t)
	cfg.Pipeline.MaxSimplifications = config.DefaultMaxSimplifications
	all = Inputs(cfg)
	cfg.Pipeline.MaxSimplifications = 0 // as a config built in code: the default is in effect
	if got := Inputs(cfg); got != all {
		t.Errorf("a [pipeline] cap of 0, which is the default in effect, changed the inputs to %s from %s", got, all)
	}
}

// The judge and the claude reviewer of a PR whose author is outside the team_authors that applies give
// it the strict review (config.StrictAuthor), and a replay asks the config as it is now. So the lists
// are an input of both hashes, keyed as the stakes lines: a strict replay of a case never reuses the
// baseline of its review without the lists, an edit of either block's list is another baseline, and
// a config without the lists hashes as before they counted.
func TestATeamAuthorsChangeChangesTheInputs(t *testing.T) {
	cfg := testConfig(t)
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}}}
	cfg.Repos = []config.Repo{{Repo: "example/widgets"}}
	none, noneRev := Inputs(cfg), ReviewerInputs(cfg)
	if cfg.StrictAuthor("example/widgets", "bob-rev") {
		t.Fatal("bob-rev is strict without team_authors")
	}
	cfg.Watches[0].TeamAuthors = []string{"alice"}
	if !cfg.StrictAuthor("example/widgets", "bob-rev") {
		t.Fatal("bob-rev is not strict outside the watch's team")
	}
	all, rev := Inputs(cfg), ReviewerInputs(cfg)
	if all == none || rev == noneRev {
		t.Errorf("a strict replay of bob-rev's case has the inputs %s/%s of the replay without the team (%s/%s)", all, rev, none, noneRev)
	}
	if Inputs(cfg) != all || ReviewerInputs(cfg) != rev {
		t.Fatalf("the same config gave inputs %q then %q: want them stable", all, Inputs(cfg))
	}
	cfg.Repos[0].TeamAuthors = []string{"alice", "rev-ann"}
	if got, r := Inputs(cfg), ReviewerInputs(cfg); got == all || r == rev {
		t.Errorf("a repository's team left the inputs at %s/%s", got, r)
	}
	cfg.Watches[0].TeamAuthors, cfg.Repos[0].TeamAuthors = nil, nil
	if got, r := Inputs(cfg), ReviewerInputs(cfg); got != none || r != noneRev {
		t.Errorf("without the lists the inputs are %s/%s, want the %s/%s of a config without them", got, r, none, noneRev)
	}
}

// [pipeline] strict_hold decides whether the judge holds a strict review for the operator's key, which no
// prompt text records (a template reads it), so turning it on is another baseline of the judge's inputs
// and leaves the reviewers' alone. Off, the default, hashes as before the switch counted.
func TestAStrictHoldChangeChangesTheJudgeInputsButNotTheReviewers(t *testing.T) {
	cfg := testConfig(t)
	off, rev := Inputs(cfg), ReviewerInputs(cfg)
	cfg.Pipeline.StrictHold = true
	if on := Inputs(cfg); on == off {
		t.Errorf("strict_hold on left the inputs at %s", on)
	} else if again := Inputs(cfg); again != on {
		t.Errorf("the same config gave inputs %s then %s: want them stable", on, again)
	}
	if r := ReviewerInputs(cfg); r != rev {
		t.Errorf("strict_hold on changed the reviewer inputs to %s from %s: the reviewers do not read it", r, rev)
	}
	cfg.Pipeline.StrictHold = false
	if got := Inputs(cfg); got != off {
		t.Errorf("strict_hold off gave the inputs %s, want the %s of a config without the switch", got, off)
	}
}

// The blocks' order in the file is not an input: two watches or repositories listed the other way round
// read the same stakes.
func TestTheStakesLinesCountInTheOrderOfTheirKeys(t *testing.T) {
	cfg := testConfig(t)
	cfg.Watches = []config.Watch{{Owner: "example", Stakes: "one"}, {Owner: "acme", Stakes: "two"}}
	cfg.Repos = []config.Repo{{Repo: "example/widgets", Stakes: "three"}, {Repo: "acme/app", Stakes: "four"}}
	all, rev := Inputs(cfg), ReviewerInputs(cfg)
	slices.Reverse(cfg.Watches)
	slices.Reverse(cfg.Repos)
	if got, r := Inputs(cfg), ReviewerInputs(cfg); got != all || r != rev {
		t.Errorf("listed the other way round the inputs are %s/%s, want %s/%s", got, r, all, rev)
	}
}

// The judge reads the PR's Jira ticket when [jira] is on (spec 116), so turning it on, or reading
// another site or as another account (which sees other fields), is another baseline of the round's
// inputs; the reviewers read no ticket, so theirs stay. [jira] off adds nothing, whatever else the
// table sets, so a config without it hashes as before the ticket counted, and the token file, which
// holds a secret and changes nothing the judge reads, is never an input.
func TestTheJiraSiteChangesTheInputsButNotTheReviewers(t *testing.T) {
	cfg := testConfig(t)
	off, rev := Inputs(cfg), ReviewerInputs(cfg)
	cfg.Jira = config.Jira{User: "alice@example.com", TokenFile: "/keys/jira.token"} // no url: off
	if got := Inputs(cfg); got != off {
		t.Errorf("[jira] off changed the inputs to %s from %s", got, off)
	}
	seen := map[string]string{off: "[jira] off"}
	for _, step := range []struct {
		what string
		set  func()
	}{
		{"turning [jira] on", func() { cfg.Jira.URL = "https://example.atlassian.net" }},
		{"another site", func() { cfg.Jira.URL = "https://other.atlassian.net" }},
		{"another account", func() { cfg.Jira.User = "bob@example.com" }},
	} {
		step.set()
		got := Inputs(cfg)
		if prev, ok := seen[got]; ok {
			t.Errorf("after %s the inputs are %s, as after %s", step.what, got, prev)
		}
		seen[got] = step.what
		if r := ReviewerInputs(cfg); r != rev {
			t.Errorf("after %s the reviewer inputs are %s, want %s: the reviewers read no ticket", step.what, r, rev)
		}
	}
	on := Inputs(cfg)
	cfg.Jira.TokenFile = "/keys/other.token"
	if got := Inputs(cfg); got != on {
		t.Errorf("another token file changed the inputs to %s from %s", got, on)
	}
}

// A replay of a flagged PR's case, which runs without Codex, records inputs of its own: a stable
// hash of the roles it runs, marked so that no replay with Codex shares them, not even where both
// run the same roles, and moving with the roles it runs.
func TestANoCodexReplaysInputsAreNeverAReplayWithCodexs(t *testing.T) {
	cfg := testConfig(t)
	w := &config.Watch{Owner: "example"} // no roles list: the roles Inputs hashes
	same := noCodexInputs(cfg, w)
	if len(same) != 12 || same == Inputs(cfg) || same != noCodexInputs(cfg, w) {
		t.Errorf("no-Codex inputs over the roles Inputs hashes = %q, Inputs %q: want a stable hash of their own", same, Inputs(cfg))
	}
	if fewer := noCodexInputs(cfg, &config.Watch{Owner: "example", Roles: []string{"claude-review", "codex-judge"}}); fewer == same {
		t.Errorf("no-Codex inputs do not move with the roles: %q", fewer)
	}
}
