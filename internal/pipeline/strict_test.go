package pipeline

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
)

// The strict review's words in the prompts (judge-shared.md's strict-scope
// and strict-voice blocks, the claude reviewer's paragraph).
const (
	strictScopeWords = "Strict review, the scope:"
	strictVoiceWords = "Strict review, the body and the voice:"
	strictRoleWords  = "Report these as findings too, never as style-only"
)

// A clean review is no approval of an author outside the team_authors that
// applies: the judge's no-findings event is COMMENT for a gh identity and
// for an App set to APPROVE alike. A team author, a bot and anyone without a
// list keep the configured APPROVE, and a repository's list replaces the
// watch's. The blocking event is never touched.
func TestJudgeEventsGiveNoApproveToAStrictAuthor(t *testing.T) {
	cfg := config.Defaults()
	cfg.Watches = []config.Watch{{Owner: "talkable", Include: []string{"*"}, TeamAuthors: []string{"alice"}}}
	gh := &config.Identity{Name: "zhuravel", Kind: "gh", Login: "zhuravel"}
	app := &config.Identity{Name: "talkable-app", Kind: "app", Login: "talkable[bot]", NoFindingsEvent: "APPROVE"}
	check := func(what, author, want string) {
		t.Helper()
		for _, id := range []*config.Identity{gh, app} {
			if nf, be := JudgeEvents(cfg, "talkable/talkable", id, author, false); nf != want || be != "REQUEST_CHANGES" {
				t.Errorf("%s, %s identity, author %q: events %s/%s, want %s/REQUEST_CHANGES", what, id.Kind, author, nf, be, want)
			}
		}
	}
	check("outside the team", "bob-rev", "COMMENT")
	check("on the team", "Alice", "APPROVE")
	check("a bot", "helper[bot]", "APPROVE")

	cfg.Repos = []config.Repo{{Repo: "talkable/talkable", TeamAuthors: []string{"bob-rev"}}}
	check("on the repository's team", "bob-rev", "APPROVE")
	check("on the watch's team only", "alice", "COMMENT")

	cfg.Repos, cfg.Watches[0].TeamAuthors = nil, nil
	check("no team", "bob-rev", "APPROVE")
}

// The judge and the claude reviewer of a round of a PR whose author is
// outside the team_authors that applies get the strict review: JudgeData
// and RoleData carry Strict, the judge's prompts its scope and voice, the
// claude reviewer's its paragraph, and an eval replay of the PR does the
// same with the config as it is now. A team author, the operator
// (self_authored), a bot (GitHub's typename Bot, whose GraphQL login has no
// "[bot]") and a local round of the factory never do, and their prompts
// carry none of it.
func TestTheStrictReviewReachesTheRolesOfAnAuthorOutsideTheTeam(t *testing.T) {
	for name, tc := range map[string]struct {
		author, typename string
		replay, local    bool
		want             bool
	}{
		"outside the team":           {author: "bob-rev", want: true},
		"eval replay":                {author: "bob-rev", replay: true, want: true},
		"on the team":                {author: "alice"},
		"the operator":               {author: "zhuravel"},
		"a bot":                      {author: "helper", typename: "Bot"},
		"local round, outside alike": {author: "bob-rev", local: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.cfg.Watches = []config.Watch{{Owner: "talkable", Include: []string{"*"}, Identity: "talkable-app", TeamAuthors: []string{"alice"}}}
			fa := captureJudge(e)
			in := e.input(KindInitial)
			in.PR.AuthorLogin = new(tc.author)
			if tc.typename != "" {
				in.PR.AuthorType = new(tc.typename)
			}
			p := e.judgePosts(903, "COMMENTED", "COMMENT")
			outcome := OutcomePosted
			if tc.replay || tc.local {
				p.gh, p.status, outcome = nil, "dry_run", OutcomeDryRun
				in.Blind, in.DryRun = true, true
			}
			if tc.local {
				in.Local = &Local{DescriptionFile: filepath.Join(t.TempDir(), "description.md")}
			}
			e.ag.behaviors[agents.RoleJudge] = []behavior{p.behavior(t)}
			res, err := e.r.RunRound(e.ctx, in)
			if err != nil || res.Outcome != outcome {
				t.Fatalf("RunRound = %+v, %v", res, err)
			}
			if jd := fa.data(t); jd.Strict != tc.want {
				t.Errorf("JudgeData.Strict = %v, want %v", jd.Strict, tc.want)
			}
			judge := e.ag.submitsFor(agents.RoleJudge)
			if len(judge) == 0 {
				t.Fatal("no judge prompt")
			}
			for _, j := range judge {
				if got := strings.Contains(j.Text, strictScopeWords); got != tc.want {
					t.Errorf("a judge prompt carries the strict scope: %v, want %v\n%s", got, tc.want, j.Text)
				}
			}
			if got := strings.Contains(judge[len(judge)-1].Text, strictVoiceWords); got != tc.want {
				t.Errorf("the judge's posting prompt carries the strict voice: %v, want %v", got, tc.want)
			}
			claude := e.ag.submitsFor(agents.RoleClaude)
			if len(claude) == 0 {
				t.Fatal("no claude-review prompt")
			}
			if got := strings.Contains(claude[0].Text, strictRoleWords); got != tc.want {
				t.Errorf("the claude-review prompt carries the strict paragraph: %v, want %v\n%s", got, tc.want, claude[0].Text)
			}
		})
	}
}

// A round whose PR magnum will not pick up again by itself (RoundInput.
// NoRereview) tells its judge so: the strict review's body then asks for a
// review request in place of promising a re-review, and the footer under it
// says the same of the pushes.
func TestTheJudgeLearnsThatNoReReviewFollows(t *testing.T) {
	for _, none := range []bool{false, true} {
		e := newEnv(t)
		e.cfg.Watches = []config.Watch{{Owner: "talkable", Include: []string{"*"}, Identity: "talkable-app", TeamAuthors: []string{"alice"}}}
		e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(671, "COMMENTED", "COMMENT").behavior(t)}
		in := e.input(KindInitial)
		in.PR.AuthorLogin, in.NoRereview = new("bob-rev"), none
		if _, err := e.r.RunRound(e.ctx, in); err != nil {
			t.Fatalf("RunRound: %v", err)
		}
		text := e.ag.submitsFor(agents.RoleJudge)[0].Text
		if strings.Contains(text, "and that you will review again.") == none || strings.Contains(text, "that the next review must be requested") != none {
			t.Errorf("NoRereview %v did not reach the judge's prompt:\n%s", none, text)
		}
		footer := e.lastUpdate()
		if strings.Contains(footer, "New pushes are re-reviewed automatically") == none ||
			strings.Contains(footer, "New pushes to this PR are not re-reviewed automatically. A thread reply") != none {
			t.Errorf("NoRereview %v: footer = %q", none, footer)
		}
	}
}
