package agents

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// A run on optional findings judged worth a fix names them as the only ones
// to work on and leaves the others alone, which their own judgment answers; any
// other run's prompt says nothing of it.
func TestTheFixPromptOfARunOnOptionalFindingsNamesTheOnesToFix(t *testing.T) {
	render := func(polish ...string) string {
		t.Helper()
		e := newEnv(t)
		role := Role(config.RoleClaudeFix)
		run, err := e.m.NewRun(e.ctx, e.pr, role, store.RunFix, 2)
		if err != nil {
			t.Fatal(err)
		}
		got, err := e.m.FixPrompt(e.pr, role, run, FixPromptInput{
			HeadRef: "feature/coupon-expiry", ReviewURL: "https://github.com/example/shop/pull/7#pullrequestreview-4100000001",
			ReviewFile: "/state/review.json", ReviewerLogin: "zhuravel", OwnPR: true, Polish: polish,
			DBLockCommand: "/opt/magnum/bin/magnum db-lock --", FixReplyCommand: "/opt/magnum/bin/magnum fix-reply",
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	a, b := "https://github.com/example/shop/pull/7#discussion_r401", "https://github.com/example/shop/pull/7#discussion_r402"
	got := render(a, b)
	for _, want := range []string{"This run is on these findings of it alone", a + ", " + b + ".", "reply in its thread as a won't fix with the concrete reason", "Leave the review's other findings alone: no change, no reply"} {
		if !strings.Contains(got, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, got)
		}
	}
	if got := render(); strings.Contains(got, "This run is on these findings") {
		t.Errorf("a run on the whole review limits its findings:\n%s", got)
	}
}
