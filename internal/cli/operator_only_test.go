package cli

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// operatorOnlyRefusal is what a command that acts for the operator says in
// a review agent's pane.
const operatorOnlyRefusal = "run this from your own terminal: a review agent's shell cannot act for the operator"

// A review agent runs in a pane whose environment carries MAGNUM_REPORT_DIR
// and MAGNUM_PR_URL, the staging resolver's agent in one that carries
// MAGNUM_STAGING_RESOLVE, and each reads text a PR or a coworker wrote,
// which may steer it. The
// commands that act for the operator (approve --as, unapprove, mute,
// ignore, pause, a staging deploy and its cancel) refuse to run there and
// queue nothing; the ones the roles
// run (post-review, db-lock) and the fixer's fix-reply and fix-sync are not
// refused.
func TestAReviewAgentsShellCannotActForTheOperator(t *testing.T) {
	for _, env := range []string{"MAGNUM_REPORT_DIR", "MAGNUM_PR_URL", "MAGNUM_STAGING_RESOLVE"} {
		t.Run(env, func(t *testing.T) {
			storetest.Serial(t)
			t.Setenv(env, "/x/reviews/talkable/talkable/5")
			h := newActHarness(t)
			h.pid = 4242
			pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
			h.standingAutoApproval(pr)
			for _, args := range [][]string{
				{"approve", "5", "--as", "zhuravel"},
				{"unapprove", "5", "--yes"},
				{"mute", "5", "reviewed", "by", "hand"},
				{"ignore", "5"},
				{"pause", "--for", "2h"},
				{"staging", "5", "--deploy", "void", "--yes"},
				{"staging", "--cancel", "void-5-20261005t100000-abcd"},
			} {
				h.errb.Reset()
				if code := h.cmd(args[0], args[1:]...); code != 1 {
					t.Errorf("%v: exit %d, want 1: %s", args, code, h.errb.String())
				}
				actContains(t, h.errb.String(), "magnum "+args[0]+": "+operatorOnlyRefusal)
			}
			if reqs := h.requests(); len(reqs) != 0 {
				t.Fatalf("queued %+v", reqs)
			}
			if v, _, _ := h.st.GetKV(h.ctx, store.KVDaemonPaused); v != "" {
				t.Fatalf("paused: %q", v)
			}
			for _, args := range [][]string{{"post-review"}, {"db-lock"}, {"fix-reply"}, {"fix-sync"}} {
				h.errb.Reset()
				h.cmd(args[0], args[1:]...)
				if strings.Contains(h.errb.String(), operatorOnlyRefusal) {
					t.Errorf("%v refused in an agent's pane: %s", args, h.errb.String())
				}
			}
		})
	}
}

// A PR's call liaison runs in a pane whose environment carries
// MAGNUM_FACTORY_CALL (its PR): it reads the PR's text, which may steer it,
// and it may post your decision with `magnum fix <its PR> --decide` alone.
// Every other command that acts for the operator refuses there, as do a
// fix of another kind, of another PR and with any flag beside --decide and
// --dry-run; its --decide on its own PR goes on. Its PreToolUse hook
// refuses all of these first: this is the fence behind it.
func TestACallLiaisonsShellRunsItsDecideAlone(t *testing.T) {
	storetest.Serial(t)
	t.Setenv("MAGNUM_FACTORY_CALL", "talkable/talkable#5")
	h := newActHarness(t)
	h.pid = 4242
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.seedPR("talkable/talkable", 6, store.PRReviewed)
	h.standingAutoApproval(pr)
	refusal := "a PR's call liaison runs `magnum fix <its PR> --decide` alone (MAGNUM_FACTORY_CALL is set)"
	for _, args := range [][]string{
		{"approve", "5", "--as", "zhuravel"},
		{"unapprove", "5", "--yes"},
		{"mute", "5", "reviewed", "by", "hand"},
		{"pause", "--for", "2h"},
		{"staging", "5", "--deploy", "void", "--yes"},
		{"merge-parent", "talkable/talkable#5", "--yes"},
		{"fix", "talkable/talkable#5", "--yes"},
		{"fix", "talkable/talkable#5", "--off", "--yes"},
		{"fix", "talkable/talkable#5", "--done", "--yes"},
		{"fix", "talkable/talkable#5", "--ci", "--yes"},
		{"fix", "talkable/talkable#5", "--decide", "11=Yes.", "--wait"},
		{"fix", "talkable/talkable#6", "--decide", "11=Yes."},
		{"fix", "6", "--decide", "11=Yes."},
		{"fix", "--handover", "all", "--yes"},
		{"fix", "--drained"},
	} {
		h.errb.Reset()
		if code := h.cmd(args[0], args[1:]...); code != 1 {
			t.Errorf("%v: exit %d, want 1: %s", args, code, h.errb.String())
		}
		actContains(t, h.errb.String(), refusal)
	}
	if reqs := h.requests(); len(reqs) != 0 {
		t.Fatalf("queued %+v", reqs)
	}
	for _, args := range [][]string{
		{"fix", "talkable/talkable#5", "--decide", "11=Yes.", "--dry-run"},
		{"fix", "https://github.com/talkable/talkable/pull/5", "--decide", "11=Yes."},
	} {
		h.errb.Reset()
		h.cmd(args[0], args[1:]...)
		if strings.Contains(h.errb.String(), "call liaison") {
			t.Errorf("%v refused in its call liaison's pane: %s", args, h.errb.String())
		}
	}
}
