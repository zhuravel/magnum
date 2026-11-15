package engine_test

import (
	"testing"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A factory and a magnum on the same build agree, so the local check runs
// (B1 of T5a's brief): the factory hashes its review candidate's judge
// prompt (factory.LocalJudgePromptHash, over the candidate this build
// writes) and its judge skill (factory.ReviewSkillHash) as this daemon
// hashes its own judge's prompt and skill, loaded from the same build.
func TestAFactoryAndAMagnumOnTheSameBuildAgreeOnTheLocalCheck(t *testing.T) {
	storetest.Parallel(t)
	check, why := engine.RunALocalCheckWithTheFactorysHashes(t, magnum.Skill, func(cfg *config.Config) (string, string) {
		l := paths.Layout{Home: t.TempDir()}
		dir, err := factory.WriteReviewCandidate(l)
		if err != nil {
			t.Fatal(err)
		}
		prompt, err := factory.LocalJudgePromptHash(cfg, dir, cfg.WatchFor("talkable/talkable"))
		if err != nil {
			t.Fatal(err)
		}
		return prompt, factory.ReviewSkillHash(dir)
	})
	if !check {
		t.Fatalf("the local check did not run on the factory's hashes of the same build: %s", why)
	}
}

// The default for a head the factory's local round found clean at that
// exact SHA (the head the factory pushed, the head magnum checks out), with
// this daemon's judge prompt and skill: the local check, the judge alone
// in a re-review given the local round's verdict and reviewers' reports
// (engine.RunALocalCheck asserts the round), inside quiet hours too, as a
// delta check runs there (L5). It stays the factory's re-review (L1): the
// factory's own reader of magnum's registry (MagnumFixes.FixReReview, over a
// copy of the registry after the round) finds the request done and the
// round's end, posted with the review's counts when the judge posts
// findings or a clean approval, and the end the judge gave when it posts
// nothing.
func TestALocallyCleanHeadGetsTheJudgeAlone(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		end, quiet string
		outcome    string
		findings   int
		event      string
	}{
		{engine.LocalCheckFindings, "", pipeline.OutcomePosted, 1, "COMMENTED"},
		{engine.LocalCheckClean, "", pipeline.OutcomePosted, 0, "APPROVED"},
		{engine.LocalCheckNothing, "", pipeline.OutcomeNeedsAttention, 0, ""},
		{engine.LocalCheckClean, "09:00-12:00", pipeline.OutcomePosted, 0, "APPROVED"},
	} {
		t.Run(tc.end+" "+tc.quiet, func(t *testing.T) {
			run := engine.RunALocalCheck(t, tc.end, tc.quiet)
			m, ok := factory.NewMagnum(run.Layout, config.Defaults()).(factory.MagnumFixes)
			if !ok {
				t.Fatal("the factory's magnum reads no fixes")
			}
			ref := factory.PRRef{Repo: "talkable/talkable", Number: 2}
			got, err := m.FixReReview(t.Context(), ref, run.Fix, run.Request, run.Since)
			if err != nil {
				t.Fatal(err)
			}
			if got.Request != run.Request || got.State != store.RequestDone || got.End == nil {
				t.Fatalf("the factory reads %+v: want request %d done, with the round's end", got, run.Request)
			}
			if got.End.Outcome != tc.outcome || got.End.TargetSHA != "b2" {
				t.Fatalf("the round's end %+v: want %s on b2", got.End, tc.outcome)
			}
			if tc.outcome != pipeline.OutcomePosted {
				return
			}
			pr, err := m.FixPR(t.Context(), ref)
			if err != nil {
				t.Fatal(err)
			}
			if !pr.HasReview || pr.Review.SHA != "b2" || pr.Review.Findings() != tc.findings || pr.Review.Event != tc.event {
				t.Fatalf("the factory reads the review %+v (has %v): want %d findings, %s, on b2", pr.Review, pr.HasReview, tc.findings, tc.event)
			}
		})
	}
}
