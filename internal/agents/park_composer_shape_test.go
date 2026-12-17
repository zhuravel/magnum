package agents

import (
	"errors"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// A park that finds a composer that is not bare says what it found, never
// the text: whether the screen shows a composer at all (and which of its
// parts is missing) or how many lines and characters the composer holds.
// The look cannot tell a person's draft from a next-prompt suggestion, which
// Claude Code shows in the empty composer as dim text, so before this the
// event ("composer is not bare") could not tell a screen magnum misreads
// from one that holds text. The refusal's cause, its digest and the keys
// (none) stay as they were.
func TestAnEarlyParkSaysWhatShapeOfComposerItRefused(t *testing.T) {
	top, rule := composerTop, composerRule
	status := "\n  ⏵⏵ bypass permissions on (shift+tab to cycle) · ← 1 agent\n"
	for _, c := range []struct{ name, screen, want string }{
		{"a suggestion on the prompt line", "⏺ Done.\n\n" + top + "\n❯ run the example tests\n" + rule + status,
			"its composer holds 1 line of 23 characters"},
		{"a draft of two lines", "⏺ Done.\n\n" + top + "\n❯ first\n  second\n" + rule + status,
			"its composer holds 2 lines, the first 7 characters long"},
		{"no line between the rules", "⏺ Done.\n\n" + top + "\n" + rule + status, "its composer holds no line"},
		{"no top rule", "⏺ Done.\n\n❯ \n" + rule + status, "no composer on screen: no top rule"},
		{"no closing rule", "⏺ Done.\n  some output\n", "no composer on screen: no closing rule"},
		{"a prompt line and no closing rule under it", "⏺ Done.\n\n" + top + "\n❯ \n\n",
			"no composer on screen: a prompt line under no closing rule"},
		{"a prompt mark under the closing rule", "⏺ Done.\n\n" + top + "\n❯ \n" + rule + "\n  ❯ draft\n",
			"no composer on screen: a prompt line under no closing rule"},
		{"more status lines than the composer's", "⏺ Done.\n\n" + top + "\n❯ \n" + rule + strings.Repeat("\n  more output", composerStatusMax+1) + "\n",
			"no composer on screen: no closing rule within the last 6 lines"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, ws := parkSessionsEnv(t)
			pane := ws.Panes[RoleClaude]
			e.h.busy[pane] = true
			e.h.reads[pane] = c.screen
			claude := e.session(RoleClaude)
			_, err := e.m.ParkSessions(e.ctx, e.pr, []int64{claude.ID})
			look, ok := errors.AsType[*QuitLookError](err)
			if !ok || look.Cause != LookComposer {
				t.Fatalf("err = %v, want a composer refusal", err)
			}
			if !strings.Contains(look.What, "composer is not bare ("+c.want+")") {
				t.Fatalf("What = %q, want the shape %q", look.What, c.want)
			}
			if got, _ := e.st.SessionByID(e.ctx, claude.ID); got.State != store.SessionLive || len(e.keysTo(pane)) != 0 {
				t.Fatalf("state %s, keys %q: want live, no key", got.State, e.keysTo(pane))
			}
		})
	}
}
