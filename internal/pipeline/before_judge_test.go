package pipeline

import (
	"context"
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
)

// A round whose BeforeJudge refuses sends its judge nothing, at the prompt
// for the review, at the own pass and at a nudge alike, and ends with that
// error.
func TestNoJudgePromptIsSentOnceBeforeJudgeRefuses(t *testing.T) {
	moved := errors.New("the PR has a newer commit")
	refuseFrom := func(in *RoundInput, n int) *int {
		asked := new(int)
		in.BeforeJudge = func(context.Context) error {
			if *asked++; *asked >= n {
				return moved
			}
			return nil
		}
		return asked
	}
	judgePrompts := func(e *env) int {
		n := 0
		for _, r := range e.runsOfRole(string(agents.RoleJudge)) {
			if r.SubmittedAt != nil {
				n++
			}
		}
		return n
	}
	for _, tc := range []struct {
		name    string
		own     bool
		refuse  int // the first prompt refused
		prompts int // the judge's prompts sent
	}{
		{"the review's prompt", false, 1, 0},
		{"the prompt after the own pass", true, 2, 1},
		{"a nudge", false, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			in := e.input(KindInitial)
			e.ag.behaviors[agents.RoleJudge] = []behavior{endSilently(), e.judgePosts(811, "COMMENTED", "COMMENT").behavior(t)}
			if tc.own {
				in = e.ownInput(KindInitial)
				e.ag.behaviors[agents.RoleJudge][0] = writeOwn()
			}
			asked := refuseFrom(&in, tc.refuse)
			res, err := e.r.RunRound(e.ctx, in)
			if !errors.Is(err, moved) || res.Outcome == OutcomePosted || res.ReviewID != 0 {
				t.Fatalf("RunRound = %+v, %v; want it ended with %v", res, err, moved)
			}
			if got := judgePrompts(e); got != tc.prompts || *asked != tc.refuse {
				t.Fatalf("the judge got %d prompts after %d questions, want %d after %d", got, *asked, tc.prompts, tc.refuse)
			}
		})
	}
}
