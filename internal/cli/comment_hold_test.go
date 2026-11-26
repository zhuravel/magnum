package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// prRow records talkable/talkable#5 in the harness's registry, reviewed
// as identity, and returns its id.
func (h *commentHarness) prRow(t *testing.T, identity string) int64 {
	t.Helper()
	repo, err := h.st.UpsertRepo(t.Context(), store.Repo{NodeID: "R_tt", Owner: "talkable", Name: "talkable", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.st.UpsertPRFromGitHub(t.Context(), store.GitHubPR{RepoID: repo.ID, NodeID: "PR_5", Number: 5, URL: "https://github.com/talkable/talkable/pull/5",
		HeadSHA: "abc1234def5678", AuthorLogin: new("alice"), GHState: store.GHOpen, InitialState: store.PRReviewed, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	return res.PR.ID
}

// fixLoopRow writes magnum's fix loop of PR id in phase, cycle 1 of 3.
func (h *commentHarness) fixLoopRow(t *testing.T, id int64, phase string) {
	t.Helper()
	b, err := json.Marshal(fixwork.FixState{Cycle: 1, Cap: 3, Phase: phase, Since: "abc1234def5678", Head: "abc1234def5678", By: "magnum fix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SetKV(t.Context(), engine.KVPRFix(id), string(b)); err != nil {
		t.Fatal(err)
	}
}

// factoryWork writes the factory's registry with its PR work row of
// talkable/talkable#5 in phase (cycle 1 of 3), with the lease held until
// until when it is not zero.
func (h *commentHarness) factoryWork(t *testing.T, phase string, until time.Time) {
	t.Helper()
	reg := registrytest.OpenFile(t, h.layout.FactoryDB(), registry.Options{})
	w, err := reg.EnsurePRWork(t.Context(), "talkable/talkable", 5)
	if err != nil {
		t.Fatal(err)
	}
	if phase != registry.PRWorkIdle {
		if err := reg.UpdatePRWork(t.Context(), w.ID, nil, phase, func(u *registry.PRWorkUpdate) { u.Set("cycle", 1); u.Set("cap", 3) }); err != nil {
			t.Fatal(err)
		}
	}
	if !until.IsZero() {
		if err := reg.TakePRWorkLease(t.Context(), w.ID, "factory:250", until); err != nil {
			t.Fatal(err)
		}
	}
}

// wantHeld runs a reply in magnum's thread 31, posted and as a dry run,
// and wants each refused (exit 2) with a problem that holds want, and
// nothing posted or recorded.
func (h *commentHarness) wantHeld(t *testing.T, want string) {
	t.Helper()
	for _, dry := range []bool{false, true} {
		args := []string{"talkable/talkable#5", "--reply-to", "31"}
		if dry {
			args = append(args, "--dry-run")
		}
		code, got := h.exec("It is right.", args...)
		problems, _ := got["problems"].([]any)
		if code != 2 || got["status"] != "invalid" || len(problems) != 1 || !strings.Contains(problems[0].(string), want) ||
			!strings.Contains(problems[0].(string), "nothing posted") {
			t.Errorf("dry run %v: exit %d, stdout %s; want refused with %q", dry, code, h.out, want)
		}
	}
	if h.replies != 0 {
		t.Errorf("replied %d times", h.replies)
	}
	evs, err := h.st.EventsBySubject(t.Context(), "pr:talkable/talkable#5", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Kind == "comment.posted" {
			t.Errorf("recorded %q", e.Message)
		}
	}
}

// wantPosted runs a reply in magnum's thread 31 and wants it posted as a
// fix reply.
func (h *commentHarness) wantPosted(t *testing.T) {
	t.Helper()
	code, got := h.exec("It is right.", "talkable/talkable#5", "--reply-to", "31")
	if comment, _ := got["comment"].(map[string]any); code != 0 || got["status"] != "posted" || comment["fix"] != true || len(h.sent[31]) != 1 {
		t.Errorf("exit %d, stdout %s; want the fix reply posted", code, h.out)
	}
}

// A fix run in flight on the PR holds the fix reply back (exit 2, nothing
// posted, on a dry run too): the fixer's pane answers magnum's threads
// itself, and the chat's answer would race it. Magnum's fixer at work (its
// loop in phase fixing), the factory's loop in a phase with an agent or a
// push (fixing, local_review, pushing) and the factory's lease on the PR's
// fixes that runs each refuse it, in words that say what to do. A loop
// that waits for magnum's re-review, a factory loop held for you and a
// lease that ran out hold nothing. Before, every reply there was refused
// alike; with the check cut, the reply went out under the fixer.
func TestCommentRefusesAFixReplyWhileAFixRuns(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	for name, tc := range map[string]struct {
		magnum  string // magnum's loop phase ("": none)
		factory string // the factory's PR work phase ("": no row)
		until   time.Time
		want    string // "": the reply goes out
	}{
		"magnum's fixer at work": {magnum: fixwork.FixPhaseFixing,
			want: "magnum's fixer works on talkable/talkable#5 now (fix loop cycle 1 of 3): its pane answers magnum's threads itself, so a reply here " +
				"now would race it; nothing posted: run the same line again once the loop waits for its re-review or ends (`magnum status " +
				"talkable/talkable#5` shows it), or stop the loop with `magnum abort talkable/talkable#5`"},
		"the factory's loop fixing": {factory: registry.PRWorkFixing,
			want: "the factory's fixer works on talkable/talkable#5 now (its fix loop is in phase fixing, cycle 1 of 3): its pane answers " +
				"magnum's threads itself, so a reply here now would race it; nothing posted: run the same line again once the loop waits for " +
				"magnum's re-review or ends (`magnum status talkable/talkable#5` shows it)"},
		"the factory's local review": {factory: registry.PRWorkLocalReview, want: "(its fix loop is in phase local_review, cycle 1 of 3)"},
		"the factory pushing":        {factory: registry.PRWorkPushing, want: "(its fix loop is in phase pushing, cycle 1 of 3)"},
		"the factory's lease": {factory: registry.PRWorkQueued, until: soon,
			want: "the factory holds the lease on the fixes of talkable/talkable#5 (its fix loop is in phase queued): its fixer may start on " +
				"magnum's threads at any moment, so a reply here now would race it; nothing posted: run the same line again once the lease " +
				"ends (`magnum status talkable/talkable#5` shows the loop)"},
		"magnum's loop waits for its re-review": {magnum: fixwork.FixPhaseReviewing},
		"the factory's loop waits for magnum":   {factory: registry.PRWorkReviewing},
		"the factory's loop held for you":       {factory: registry.PRWorkHeld},
		"a lease that ran out":                  {factory: registry.PRWorkQueued, until: time.Now().Add(-time.Minute)},
	} {
		t.Run(name, func(t *testing.T) {
			h := newCommentHarness(t, nil)
			id := h.prRow(t, "review-app")
			if tc.magnum != "" {
				h.fixLoopRow(t, id, tc.magnum)
			}
			if tc.factory != "" {
				h.factoryWork(t, tc.factory, tc.until)
			}
			if tc.want == "" {
				h.wantPosted(t)
				return
			}
			h.wantHeld(t, tc.want)
		})
	}
}

// A registry that cannot be read holds the fix reply back with the reason
// (exit 2, nothing posted): whether a fixer works on the PR, or left a
// call in the thread, is unknown, and a read that failed is never taken
// for no fixer. Magnum's fix loop row that does not parse and a factory
// registry that is no database are refusals; outside magnum's threads
// nothing is read, and the comment goes out as before.
func TestCommentRefusesAFixReplyWhenARegistryCannotBeRead(t *testing.T) {
	h := newCommentHarness(t, nil)
	id := h.prRow(t, "review-app")
	if err := h.st.SetKV(t.Context(), engine.KVPRFix(id), "{"); err != nil {
		t.Fatal(err)
	}
	h.wantHeld(t, "magnum's fix records of talkable/talkable#5 cannot be read (its fix loop row "+engine.KVPRFix(id)+" does not parse), so "+
		"whether its fixer works on the PR or left you a call in this thread is unknown; nothing posted: run the same line again once they read")

	h = newCommentHarness(t, nil)
	h.prRow(t, "review-app")
	if err := os.MkdirAll(filepath.Dir(h.layout.FactoryDB()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.layout.FactoryDB(), []byte("not a database, and long enough to be read as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.wantHeld(t, "the factory's fix records of talkable/talkable#5 cannot be read (")
	if code, got := h.exec("Renamed.", "talkable/talkable#5", "--reply-to", "11"); code != 0 || got["status"] != "posted" {
		t.Errorf("another reviewer's thread: exit %d, stdout %s", code, h.out)
	}
}

// A thread in which the fixer left you a call to decide holds the fix
// reply back: a fix-marked reply after the call closes it with no decision
// of yours (fixwork.CallOpen), so no fixer would build it. The refusal
// names what decides it (`magnum fix --decide`, the factory screen's call
// card), whose fixer then builds the decision and answers the thread: one
// answer there. The call comes from the PR's attention on magnum's row
// (magnum's loop or the factory's raised it) or from the attention the
// factory's loop keeps itself. A call in another thread, and a call that
// asks for this very reply (a fix the fixer could not answer), hold
// nothing. With the rule cut, the reply closed the call.
func TestCommentRefusesAFixReplyInAThreadWithTheFixersOpenCall(t *testing.T) {
	const ref = "talkable/talkable#5"
	url := func(id string) string { return "https://github.com/talkable/talkable/pull/5#discussion_r" + id }
	report := "/state/reviews/talkable/talkable/5/fix-report.md"
	decide := func(thread string) attention.FixCall {
		return attention.AuthorsCall(thread, url(thread), "P2", "app/x.rb:12", ref, true)
	}
	msg := func(calls ...attention.FixCall) string { return attention.FixCallsText(calls, "", report) }
	needs := func(h *commentHarness, id int64, m string) {
		t.Helper()
		if err := h.st.TransitionPR(t.Context(), id, nil, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", attention.KindFix+": "+m) }); err != nil {
			t.Fatal(err)
		}
		if err := h.st.SetKV(t.Context(), engine.KVPRAttention(id), attention.KindFix); err != nil {
			t.Fatal(err)
		}
	}
	wantCall := func(names string) string {
		return "the fixer left you a call to decide in this thread (" + names + " names it): a fix reply here would close it with no decision " +
			"of yours, so no fixer would build it; nothing posted: decide it with `magnum fix talkable/talkable#5 --decide 31=\"<your choice>\"` " +
			"(or the factory screen's call card), and the fixer builds your decision and answers the thread"
	}

	h := newCommentHarness(t, nil)
	needs(h, h.prRow(t, "review-app"), msg(decide("31")))
	h.wantHeld(t, wantCall("the attention of talkable/talkable#5"))

	for name, m := range map[string]string{
		"a call in another thread":        msg(decide("41")),
		"a fix that asks for this answer": msg(attention.FixedCall("31", url("31"), "abc1234def5678", true)),
	} {
		t.Run(name, func(t *testing.T) {
			h := newCommentHarness(t, nil)
			needs(h, h.prRow(t, "review-app"), m)
			h.wantPosted(t)
		})
	}

	// The attention the factory's loop keeps itself (an ineligible PR of a
	// manual repository), with magnum's row reviewed.
	h = newCommentHarness(t, nil)
	h.prRow(t, "review-app")
	h.factoryWork(t, registry.PRWorkHeld, time.Time{})
	dir := h.layout.FactoryPRWork("talkable/talkable", 5)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]any{"work": 1, "by": "magnum fix", "ended": "needs_you",
		"attention": map[string]any{"why": msg(decide("31")), "cause": "needs_you", "at": time.Now().UTC(), "kept": "abc1234def5678"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "loop.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	h.wantHeld(t, wantCall("the attention the factory keeps for talkable/talkable#5"))
}
