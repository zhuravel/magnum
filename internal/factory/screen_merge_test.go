package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/prstatus"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// mergeReadAt is when the screen tests' merge facts were read: half an hour
// before screenNow, within every bound.
var mergeReadAt = screenNow.Add(-30 * time.Minute)

// probeMerge are the merge facts of the probe of 2026-12-03: GitHub reads
// BLOCKED, the branch rules (read at mergeReadAt) require Completion, which
// passed at prHead, rev-ann approved prHead, and magnum read at prHead
// that you can merge past the block.
func probeMerge() waits.MergeFacts {
	return waits.MergeFacts{MergeState: "BLOCKED", RulesReadAt: mergeReadAt,
		Rules:     &waits.RulesFacts{Approvals: 1},
		CI:        waits.RequiredCI{PassedAt: mergeReadAt},
		Approvals: []waits.Approval{{Login: "rev-ann", Commit: prHead, At: mergeReadAt}},
		MergePast: &waits.MergePastFacts{Head: prHead, Can: true, At: mergeReadAt}}
}

// approvedWith makes v an open PR rev-ann approved, idle under autofix =
// "open" with the look's words why, whose merge facts are f.
func approvedWith(v *PRState, f waits.MergeFacts, why string) {
	v.HasOpen, v.Approved, v.Open, v.Merge = true, true, verdict(engine.OpenIdle, why), f
	v.Gate = &store.ReviewGate{Decision: "APPROVED"}
}

// mergeClock is the screen tests' clock of a wait.
var mergeClock = prClock{now: screenNow, poll: 30 * time.Second, settle: 20 * time.Minute}

// A merge GitHub blocks while a fact magnum rests the merge past the block
// on is unread, failed or older than its bound (Review Focus 1) is never
// "merge is yours": the row is on you, says GitHub blocks the merge, keeps
// the facts and when magnum last read them for its long form, and b opens
// the PR. An older look's "merge is yours" in the verdict changes nothing.
func TestABlockedMergeMagnumCannotReadIsNeverYours(t *testing.T) {
	old := screenNow.Add(-3 * time.Hour)
	for name, c := range map[string]struct {
		edit  func(*waits.MergeFacts)
		facts []string
	}{
		"the rules unread": {func(f *waits.MergeFacts) { f.Rules, f.RulesReadAt = nil, time.Time{} },
			[]string{"magnum has not read the branch rules yet", "magnum read that you can merge past it at 08:35", "magnum last read it at 08:35"}},
		"the rules too old": {func(f *waits.MergeFacts) { f.RulesReadAt = old },
			[]string{"magnum read the branch rules at 06:05, over 2 hours ago", "magnum read that you can merge past it at 08:35",
				"magnum last read it at 08:35"}},
		"the merge-past read failed": {func(f *waits.MergeFacts) {
			*f.MergePast = waits.MergePastFacts{Head: prHead, TriedAt: mergeReadAt, Err: "HTTP 502"}
		},
			[]string{"magnum read the branch rules at 08:35", "magnum's read of whether you can merge past it failed at 08:35",
				"magnum last read it at 08:35"}},
		"no gh identity": {func(f *waits.MergeFacts) { f.MergePast, f.NoOperator = nil, true },
			[]string{"magnum read the branch rules at 08:35", "magnum has no gh identity to read whether you can merge past it",
				"magnum last read it at 08:35"}},
		"the merge-past read too old": {func(f *waits.MergeFacts) { f.MergePast.At = old },
			[]string{"magnum read the branch rules at 08:35", "magnum read that you can merge past it at 06:05, over 2 hours ago",
				"magnum last read it at 08:35"}},
		"the merge-past read of another head": {func(f *waits.MergeFacts) { f.MergePast.Head = strings.Repeat("e4", 20) },
			[]string{"magnum read the branch rules at 08:35", "magnum read whether you can merge past it at e4e4e4e, not at a1b2c3d",
				"magnum last read it at 08:35"}},
	} {
		for _, why := range []string{"nothing open at a1b2c3d · " + waits.BlockedWhy, "nothing open at a1b2c3d · approved, merge is yours"} {
			f := probeMerge()
			c.edit(&f)
			r := newScreenRig(t)
			r.withMagnum()
			r.publishedTask("PR-12324", 4534)
			r.pr(4534, func(v *PRState) { approvedWith(v, f, why) })
			row := rowOf(t, r.data(time.Time{}), "PR-12324")
			on := row.WaitsOn[0]
			wantLong := waits.BlockedWhy + " · " + strings.Join(c.facts, " · ")
			if row.Group != tui.GroupNeedsYou || !on.OnYou || on.What != "nothing open at a1b2c3d · "+waits.BlockedWhy ||
				on.Short != "GitHub blocks the merge" || on.Long != wantLong {
				t.Errorf("%s (verdict %q): %+v, want on you: %q, long %q", name, why, on, waits.BlockedWhy, wantLong)
			}
			if row.Move != "b opens it" || strings.Contains(row.Move+on.What+on.Short+on.Long, "merge is yours") {
				t.Errorf("%s (verdict %q): move %q, words %+v: never the merge", name, why, row.Move, on)
			}
			var st PRState
			approvedWith(&st, f, why)
			st.Found, st.Head, st.GHState = true, prHead, store.GHOpen
			if w := verdictWait(st, 4534, mergeClock); w.merge {
				t.Errorf("%s (verdict %q): the wait is a merge, so a staging deploy would be asked first", name, why)
			}
		}
	}
}

// The probe's PR: GitHub blocks the merge of every approved PR, and magnum
// read that you can merge past the block at the head. The merge is yours,
// as GitHub would let you do it, and the row says why GitHub's block does
// not hold it.
func TestTheProbesMergeIsYoursPastTheBlock(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12324", 4534)
	why := "nothing open at a1b2c3d · approved, merge is yours: " + waits.MergePastWhy
	r.pr(4534, func(v *PRState) { approvedWith(v, probeMerge(), why) })
	row := rowOf(t, r.data(time.Time{}), "PR-12324")
	if on := row.WaitsOn[0]; row.Group != tui.GroupNeedsYou || on.What != why || row.Move != "merge #4534 on GitHub" {
		t.Errorf("the probe's PR: %+v, move %q, want the merge past the block", on, row.Move)
	}
	// outside autofix = "open", magnum's clean review leads to the same merge
	var st PRState
	st.Found, st.Head, st.GHState, st.State, st.Merge = true, prHead, store.GHOpen, store.PRReviewed, probeMerge()
	reviewedAt(&st, [4]int{}, store.VerdictClean)
	st.Gate = &store.ReviewGate{Decision: "APPROVED"}
	w := rowWaitOf(st, 4534, mergeClock)
	if want := "no findings at a1b2c3d · approved, merge is yours: " + waits.MergePastWhy; !w.merge || w.on.What != want ||
		w.move != "merge #4534 on GitHub" {
		t.Errorf("magnum's clean review: %+v, move %q, want %q", w.on, w.move, want)
	}
	st.Merge.MergePast = nil
	if w := rowWaitOf(st, 4534, mergeClock); w.merge || w.on.Short != "GitHub blocks the merge" || w.move != "b opens it" {
		t.Errorf("magnum's clean review, the merge past the block unread: %+v, move %q", w.on, w.move)
	}
}

// An approval of an older commit, under a branch rule that wants the last
// push approved: the merge waits on a new approval. With nobody asked it is
// yours to ask the approver again; once a reviewer is asked, it waits on
// them, since the ask.
func TestANewApprovalRowAsksTheApproverAgain(t *testing.T) {
	older := strings.Repeat("b9", 20)
	f := probeMerge()
	f.Rules.LastPushApproval = true
	f.Approvals = []waits.Approval{{Login: "rev-ann", Commit: older, At: mergeReadAt}}
	why := "nothing open at a1b2c3d · rev-ann's approval is of b9b9b9b: the branch rules want an approval after the last push"
	var st PRState
	approvedWith(&st, f, why)
	st.Found, st.Head, st.GHState = true, prHead, store.GHOpen
	w := verdictWait(st, 4534, mergeClock)
	if w.on.Who != waitsYou || w.on.What != why || w.move != "ask rev-ann again" || w.merge {
		t.Errorf("nobody asked: %+v, move %q, merge %v; want you to ask rev-ann again", w.on, w.move, w.merge)
	}
	asked := screenNow.Add(-40 * time.Minute)
	st.Asked = []ReviewAsk{{Who: "rev-ann", At: asked}}
	w = verdictWait(st, 4534, mergeClock)
	if w.on.Who != waitReviewers || w.on.What != why+" · asked rev-ann 40m ago" || w.move != "" || w.merge || !w.since.Equal(asked) {
		t.Errorf("rev-ann asked: %+v, move %q, since %v; want the reviewers since the ask", w.on, w.move, w.since)
	}
}

// The PR's status comment (the factory's status file, prstatus) and its
// row agree on the merge: whom the file says the PR waits on is whom the
// row's wait names, and the row's wait is a merge (deploy-first's, the
// board's mark) exactly where autofix = "open"'s verdict says the merge is
// yours (fixwork.OpenMergeIsYours over the same facts).
func TestTheStatusCommentAndTheRowAgreeOnTheMerge(t *testing.T) {
	gate := &store.ReviewGate{Decision: "APPROVED"}
	pr := store.PR{HeadSHA: prHead, ReviewGate: gate}
	blocked := probeMerge()
	blocked.MergePast = nil
	stale := probeMerge()
	stale.Rules.LastPushApproval = true
	stale.Approvals[0].Commit = strings.Repeat("b9", 20)
	owed := probeMerge()
	owed.CI = waits.RequiredCI{Owed: []string{"Completion"}}
	published := registry.Task{ID: 1, State: registry.TaskPublished, PRNumber: 4534}
	for name, c := range map[string]struct {
		f     waits.MergeFacts
		asked []ReviewAsk
		who   prstatus.Who
		yours bool
	}{
		"an earlier build's facts":            {waits.MergeFacts{}, nil, prstatus.WhoYou, true},
		"GitHub allows the merge":             {waits.MergeFacts{MergeState: "CLEAN"}, nil, prstatus.WhoYou, true},
		"the probe: you merge past the block": {probeMerge(), nil, prstatus.WhoYou, true},
		"a block magnum cannot read":          {blocked, nil, prstatus.WhoYou, false},
		"a new approval, nobody asked":        {stale, nil, prstatus.WhoYou, false},
		"a new approval, rev-ann asked":       {stale, []ReviewAsk{{Who: "rev-ann", At: mergeReadAt}}, prstatus.WhoReviewers, false},
		"a required check owed":               {owed, nil, prstatus.WhoCI, false},
	} {
		verdictWhy := "nothing open at a1b2c3d · approved, merge is yours"
		m := fixwork.OpenMerge(fixwork.Facts{PR: pr, Merge: c.f, Now: screenNow})
		yours := fixwork.OpenMergeIsYours(gate, m)
		switch {
		case !yours:
			verdictWhy = "nothing open at a1b2c3d · " + m.Why
		case m.Class == waits.MergePast:
			verdictWhy += ": " + m.Why
		}
		if yours != c.yours {
			t.Errorf("%s: the verdict's merge is yours = %v, want %v", name, yours, c.yours)
		}
		var st PRState
		approvedWith(&st, c.f, verdictWhy)
		st.Ref, st.Found, st.DaemonUp, st.Watched, st.OpenWatch = PRRef{Repo: "example/talkable", Number: 4534}, true, true, true, true
		st.Head, st.GHState, st.State, st.Asked = prHead, store.GHOpen, store.PRReviewed, c.asked
		w := verdictWait(st, 4534, mergeClock)
		if w.merge != yours || strings.Contains(w.on.What, "merge is yours") != yours {
			t.Errorf("%s: the row's merge %v (%q), the verdict's %v", name, w.merge, w.on.What, yours)
		}
		if got := nowOf(published, st, mergeClock); got.Who != c.who || whoOf(w.on.Who) != got.Who {
			t.Errorf("%s: the status file waits on %s, the row on %s; want %s", name, got.Who, w.on.Who, c.who)
		}
		if !slices.Contains([]string{waitsYou, waitReviewers, waitCI}, w.on.Who) {
			t.Errorf("%s: the row waits on %q", name, w.on.Who)
		}
	}
}
