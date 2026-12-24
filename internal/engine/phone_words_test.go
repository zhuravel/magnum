package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// phone gives h's toasts a push program (a fake runner answers for it) and
// returns the messages it was given, "title | body".
func (h *harness) phone() func() []string {
	h.t.Helper()
	prog := filepath.Join(h.t.TempDir(), "phone-push")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	r := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{prog}}}}
	h.e.d.Notifier.Runner, h.e.d.Notifier.UrgentPush = r, prog
	return func() (out []string) {
		h.settle()
		for _, c := range r.CallsWithPrefix(prog) {
			out = append(out, c.Args[4]+" | "+c.Args[6])
		}
		return out
	}
}

// An attention's banner says why, which can be an agent's own words or a
// line of its screen; the phone gets the PR and the kind's fixed words
// alone. A leaked review's says no login and no owner.
func TestThePhoneGetsAnAttentionsFixedWords(t *testing.T) {
	storetest.Parallel(t)
	const screen = "waits at: Rotate the signing keys? alice"
	for outcome, want := range map[string][]string{
		pipeline.OutcomeBlocked: {"magnum: talkable#2 needs attention | needs you: its judge is blocked"},
		pipeline.OutcomeIdentityLeak: {"magnum: IDENTITY LEAK on talkable#2 | a review went out under the wrong login; its watch is paused",
			"magnum: talkable#2 needs attention | needs you: a review went out under the wrong login"},
	} {
		t.Run(outcome, func(t *testing.T) {
			h := newHarness(t)
			pushed := h.phone()
			h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
				return pipeline.RoundResult{Outcome: outcome, Round: 1, Error: screen}, nil
			}
			h.reviewedPRExpect(2, "b1", store.PRNeedsAttention)
			got := pushed()
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("pushed %q\nwant   %q", got, want)
			}
			if !strings.Contains(strings.Join(h.nh.all(), "\n"), screen) {
				t.Errorf("no banner says why: %q", h.nh.all())
			}
		})
	}
}

// A login pause pushes what it always did, fixed words: the screen's line
// that proved it stays in the registry.
func TestThePhoneGetsNoScreenLineOfALoginPause(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	pushed := h.phone()
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired), Detail: "Please run /login"})
	got := pushed()
	if len(got) != 1 || !strings.Contains(got[0], "needs `claude auth login`") || strings.Contains(got[0], "/login") {
		t.Errorf("pushed %q", got)
	}
}
