package pipeline

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// heldJudge is a judge that holds its review as post_review --hold does:
// the held file beside its review file, then its result file with status
// held and scope (keep false: no held file, only the result).
func heldJudge(t *testing.T, scope string, keep bool) behavior {
	t.Helper()
	return func(f *fakeAgents, run store.Run, text string) error {
		id := markerRunID(t, text)
		dir := filepath.Dir(store.Deref(run.ReportPath))
		if keep {
			req := github.ReviewRequest{CommitID: target, Event: "REQUEST_CHANGES", Body: "**Verdict** split"}
			if _, err := postreview.WriteHeld(dir, postreview.Options{RunID: id, HeadSHA: target}, req); err != nil {
				return err
			}
		}
		if err := writeJudgeJSON(store.Deref(run.ReportPath), map[string]any{"status": "held", "run_id": id, "scope": scope,
			"event": "REQUEST_CHANGES", "findings": map[string]int{"P2": 1}}); err != nil {
			return err
		}
		return f.end(run.ID)
	}
}

// strictEnv is a round of a PR whose author, bob-rev, is outside the
// team_authors (alice) of its watch: a strict round, with the default
// [pipeline] strict_hold = false (every strict review posts at once).
func strictEnv(t *testing.T) (*env, RoundInput) {
	t.Helper()
	e := newEnv(t)
	e.cfg.Watches = []config.Watch{{Owner: "talkable", Include: []string{"*"}, Identity: "talkable-app", TeamAuthors: []string{"alice"}}}
	in := e.input(KindInitial)
	in.PR.AuthorLogin = new("bob-rev")
	return e, in
}

// holdingEnv is strictEnv with [pipeline] strict_hold = true: a strict review
// that asks for a split, a new start or a decision waits for the operator.
func holdingEnv(t *testing.T) (*env, RoundInput) {
	t.Helper()
	e, in := strictEnv(t)
	e.cfg.Pipeline.StrictHold = true
	return e, in
}

// A strict round with [pipeline] strict_hold on whose judge holds its review
// (scope split, post_review --hold) ends held: nothing on GitHub, the judge's run verified as held,
// and the result names the scope, the marker, the review file and the
// post_review line without --hold that posts it later.
func TestAStrictRoundWithScopeSplitEndsHeld(t *testing.T) {
	e, in := holdingEnv(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{heldJudge(t, ScopeSplit, true)}
	res, err := e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomeHeld {
		t.Fatalf("RunRound = %+v, %v", res, err)
	}
	h := res.Held
	if h == nil || h.Scope != ScopeSplit || h.RunID != res.JudgeRunID || filepath.Base(h.ReviewFile) != agents.PostReviewFile {
		t.Fatalf("Held = %+v", h)
	}
	if !slices.Contains(h.Post, "post-review") || slices.Contains(h.Post, "--hold") || agents.PostReviewFileOf(h.Post) != h.ReviewFile ||
		!slices.Contains(h.Post, h.RunID) {
		t.Errorf("Post = %q", h.Post)
	}
	if len(e.gh.reviews) != 0 {
		t.Errorf("a held round posted: %+v", e.gh.reviews)
	}
	run := e.runOf(agents.RoleJudge, KindInitial)
	if run.State != store.RunVerified || store.Deref(run.Outcome) != OutcomeHeld {
		t.Errorf("judge run = %s/%s", run.State, store.Deref(run.Outcome))
	}
}

// A judge holds a review only on a strict round's scope verdict, and only
// once post_review kept it: a held result in a round that is not strict,
// with the scope go, without the held file, in a dry run or of a merged PR
// needs attention instead.
func TestAHeldResultOutsideAStrictScopeNeedsAttention(t *testing.T) {
	for name, tc := range map[string]struct {
		strict, dry, merged bool
		scope               string
		keep                bool
		why                 string
	}{
		"not strict":   {scope: ScopeSplit, keep: true, why: "not strict"},
		"scope go":     {strict: true, scope: ScopeGo, keep: true, why: `scope "go"`},
		"no held file": {strict: true, scope: ScopeRedo, why: "kept none"},
		"dry run":      {strict: true, dry: true, scope: ScopeSplit, keep: true, why: "dry run"},
		"merged":       {strict: true, merged: true, scope: ScopeDecision, keep: true, why: "merged PR"},
	} {
		t.Run(name, func(t *testing.T) {
			e, in := holdingEnv(t)
			if !tc.strict {
				in.PR.AuthorLogin = new("alice")
			}
			in.DryRun, in.PostMerge = tc.dry, tc.merged
			e.ag.behaviors[agents.RoleJudge] = []behavior{heldJudge(t, tc.scope, tc.keep)}
			res, _ := e.r.RunRound(e.ctx, in)
			if res.Outcome != OutcomeNeedsAttention || res.Held != nil || !strings.Contains(res.Error, tc.why) {
				t.Fatalf("RunRound = %+v", res)
			}
		})
	}
}

// A round that is not strict never holds: a scope in its judge's result is
// ignored with one warning, and the review it posted stands.
func TestANonStrictRoundWithScopeSplitPostsAndWarns(t *testing.T) {
	e, in := strictEnv(t)
	in.PR.AuthorLogin = new("alice")
	p := e.judgePosts(903, "CHANGES_REQUESTED", "REQUEST_CHANGES")
	p.extra = map[string]any{"scope": ScopeSplit}
	e.ag.behaviors[agents.RoleJudge] = []behavior{p.behavior(t)}
	res, err := e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomePosted || res.Held != nil {
		t.Fatalf("RunRound = %+v, %v", res, err)
	}
	n := 0
	for _, w := range res.Warnings {
		if strings.Contains(w, "scope split in a round that is not strict") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("warnings = %q: want one about the ignored scope", res.Warnings)
	}
}

// The held review the daemon posted on the operator's key (its review_id
// recorded on the held run) is adopted by the next round on the head,
// prompting nothing: the round ends posted with that review and the held
// result's findings.
func TestTheNextRoundAdoptsAHeldReviewPostedOnTheOperatorsKey(t *testing.T) {
	e, in := holdingEnv(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{heldJudge(t, ScopeSplit, true)}
	res, err := e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomeHeld {
		t.Fatalf("held round = %+v, %v", res, err)
	}
	marker := res.Held.RunID
	run := e.runOf(agents.RoleJudge, KindInitial)
	if err := e.st.UpdateRun(e.ctx, run.ID, func(u *store.RunUpdate) { u.Set("review_id", int64(905)) }); err != nil {
		t.Fatal(err)
	}
	body := "**Verdict** split\n<!-- magnum:run=" + marker + " head=" + target[:7] + " -->"
	url := "https://github.com/talkable/talkable/pull/11920#pullrequestreview-905"
	e.gh.add(github.Review{DatabaseID: 905, State: "CHANGES_REQUESTED", Body: body, URL: url, SubmittedAt: e.st.Clock(), CommitOid: target,
		AuthorLogin: "talkable", AuthorType: "Bot"},
		github.RESTReview{ID: 905, UserLogin: "talkable[bot]", UserType: "Bot", State: "CHANGES_REQUESTED", Body: body, SubmittedAt: e.st.Clock(),
			CommitID: target, HTMLURL: url})
	prompts := len(e.ag.submitsFor(agents.RoleJudge))
	in.Round++
	res, err = e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomePosted || res.ReviewID != 905 || res.Findings["P2"] != 1 {
		t.Fatalf("next round = %+v, %v", res, err)
	}
	if n := len(e.ag.submitsFor(agents.RoleJudge)); n != prompts {
		t.Errorf("the adopting round prompted the judge %d times", n-prompts)
	}
}

// By default ([pipeline] strict_hold = false) nothing waits for the operator:
// a strict round whose judge gives the scope split, redo or decision posts its
// review at once like every other review. The round ends posted with no hold,
// the scope in the result is ignored without a warning, and the judge's
// prompt tells it to post at once and never offers --hold.
func TestAStrictRoundPostsItsScopeReviewAtOnceByDefault(t *testing.T) {
	for _, scope := range []string{ScopeSplit, ScopeRedo, ScopeDecision} {
		t.Run(scope, func(t *testing.T) {
			e, in := strictEnv(t)
			p := e.judgePosts(903, "CHANGES_REQUESTED", "REQUEST_CHANGES")
			p.extra = map[string]any{"scope": scope}
			e.ag.behaviors[agents.RoleJudge] = []behavior{p.behavior(t)}
			res, err := e.r.RunRound(e.ctx, in)
			if err != nil || res.Outcome != OutcomePosted || res.Held != nil || res.ReviewID != 903 {
				t.Fatalf("RunRound = %+v, %v", res, err)
			}
			if len(res.Warnings) != 0 {
				t.Errorf("warnings = %q: a scope in a strict round is ignored quietly", res.Warnings)
			}
			if run := e.runOf(agents.RoleJudge, KindInitial); store.Deref(run.Outcome) != OutcomePosted {
				t.Errorf("judge run outcome = %s, want posted", store.Deref(run.Outcome))
			}
			judge := e.ag.submitsFor(agents.RoleJudge)
			if len(judge) == 0 {
				t.Fatal("no judge prompt")
			}
			for _, j := range judge {
				if strings.Contains(j.Text, "Strict review, the scope verdict:") || strings.Contains(j.Text, "Scope: then choose the review's scope.") {
					t.Errorf("a judge prompt asks for a scope verdict without strict_hold:\n%s", j.Text)
				}
			}
			if last := judge[len(judge)-1].Text; !strings.Contains(last, "Strict review, posting: post the review at once") {
				t.Errorf("the judge's posting prompt does not say to post at once:\n%s", last)
			}
		})
	}
}

// With [pipeline] strict_hold = true the judge's prompt is the scope verdict
// and --hold, and the other way round with it off: the judge is told to hold
// only where the operator asked for it.
func TestStrictHoldDecidesWhetherTheJudgeIsToldToHold(t *testing.T) {
	for name, tc := range map[string]struct {
		hold       bool
		want, gone string
	}{
		"on":  {true, "Strict review, the scope verdict:", "Strict review, posting:"},
		"off": {false, "Strict review, posting:", "Strict review, the scope verdict:"},
	} {
		t.Run(name, func(t *testing.T) {
			e, in := strictEnv(t)
			e.cfg.Pipeline.StrictHold = tc.hold
			e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(903, "CHANGES_REQUESTED", "REQUEST_CHANGES").behavior(t)}
			if res, err := e.r.RunRound(e.ctx, in); err != nil || res.Outcome != OutcomePosted {
				t.Fatalf("RunRound = %+v, %v", res, err)
			}
			judge := e.ag.submitsFor(agents.RoleJudge)
			if len(judge) == 0 {
				t.Fatal("no judge prompt")
			}
			last := judge[len(judge)-1].Text
			if !strings.Contains(last, tc.want) || strings.Contains(last, tc.gone) {
				t.Errorf("strict_hold %v: the posting prompt carries %q: %v, %q: %v\n%s", tc.hold, tc.want, strings.Contains(last, tc.want),
					tc.gone, strings.Contains(last, tc.gone), last)
			}
		})
	}
}

// A judge that holds its review anyway with strict_hold off (it ran
// post_review --hold against its prompt, or resumed a conversation from
// before the switch) never leaves a held review for the operator: the round
// needs attention with the reason, and holds nothing.
func TestAHeldResultNeedsAttentionWhileStrictHoldIsOff(t *testing.T) {
	e, in := strictEnv(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{heldJudge(t, ScopeSplit, true)}
	res, _ := e.r.RunRound(e.ctx, in)
	if res.Outcome != OutcomeNeedsAttention || res.Held != nil || !strings.Contains(res.Error, "strict_hold is off") {
		t.Fatalf("RunRound = %+v", res)
	}
	if len(e.gh.reviews) != 0 {
		t.Errorf("a round posted: %+v", e.gh.reviews)
	}
}
