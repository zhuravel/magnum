package factory

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// onsetPR makes v the probe's approved PR, idle under autofix = "open"
// with the look's verdict of the merge since verdictSince, magnum's review
// of the head posted at review, Completion passed at ci and rev-ann's
// approval of the head at approved.
func onsetPR(v *PRState, review, ci, approved, verdictSince time.Time) {
	f := probeMerge()
	f.CI.PassedAt, f.Approvals[0].At = ci, approved
	approvedWith(v, f, "nothing open at a1b2c3d · approved, merge is yours: "+waits.MergePastWhy)
	v.Open.At, v.Open.Since = screenNow.Add(-time.Minute), verdictSince
	v.Review = &store.ReviewSummary{SHA: prHead, At: review, Verdict: store.VerdictClean}
}

// A merge row waited since the latest of the facts that made the merge
// yours: magnum's review at the head, the required checks passing there
// and the newest approval, each named; the row's own since (the look's
// verdict's) stays beside it.
func TestAMergeRowWaitedSinceTheLastOfReviewCIAndApproval(t *testing.T) {
	h := func(n int) time.Time { return screenNow.Add(-time.Duration(n) * time.Hour) }
	for name, c := range map[string]struct {
		review, ci, approved time.Time
		want                 time.Time
		what                 string
	}{
		"magnum's review last":  {h(2), h(5), h(4), h(2), "magnum's review at a1b2c3d"},
		"CI passed last":        {h(5), h(2), h(4), h(2), "CI passed at a1b2c3d"},
		"rev-ann approved last": {h(5), h(4), h(2), h(2), "rev-ann approved"},
	} {
		r := newScreenRig(t)
		r.withMagnum()
		r.publishedTask("PR-12324", 4534)
		r.pr(4534, func(v *PRState) { onsetPR(v, c.review, c.ci, c.approved, h(1)) })
		row := rowOf(t, r.data(time.Time{}), "PR-12324")
		if !row.Began.Equal(c.want) || row.BeganWhat != c.what || !row.Since.Equal(h(1)) {
			t.Errorf("%s: began %v %q, since %v; want %v %q beside the verdict's since", name, row.Began, row.BeganWhat, row.Since, c.want, c.what)
		}
	}
}

// Magnum's review of an older head is no fact of the merge at the head
// (the review of df217837, P3-9: the mutant that took it survived every
// test): the row waited since the later of the checks and the approval,
// even when that review is newer than both.
func TestAReviewOfAnOlderHeadIsNotTheOnset(t *testing.T) {
	h := func(n int) time.Time { return screenNow.Add(-time.Duration(n) * time.Hour) }
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12324", 4534)
	r.pr(4534, func(v *PRState) {
		onsetPR(v, h(1), h(3), h(2), h(1))
		v.Review.SHA = strings.Repeat("b9", 20) // magnum reviewed the commit before the head
	})
	row := rowOf(t, r.data(time.Time{}), "PR-12324")
	if !row.Began.Equal(h(2)) || row.BeganWhat != "rev-ann approved" {
		t.Errorf("began %v %q; want rev-ann's approval at %v, never the older head's review", row.Began, row.BeganWhat, h(2))
	}
}

// Outside autofix = "open" (no verdict of the look), the merge magnum's
// clean review leads to begins at the same facts as the look's.
func TestAMergeWithoutAVerdictBeganAtTheSameFacts(t *testing.T) {
	h := func(n int) time.Time { return screenNow.Add(-time.Duration(n) * time.Hour) }
	var st PRState
	st.Found, st.Head, st.GHState, st.State, st.Merge = true, prHead, store.GHOpen, store.PRReviewed, probeMerge()
	reviewedAt(&st, [4]int{}, store.VerdictClean) // magnum's review of the head 2h ago
	st.Gate = &store.ReviewGate{Decision: "APPROVED"}
	st.Merge.CI.PassedAt, st.Merge.Approvals[0].At = h(3), h(1)
	if w := rowWaitOf(st, 4534, mergeClock); !w.merge || !w.began.Equal(h(1)) || w.beganWhat != "rev-ann approved" {
		t.Errorf("the merge after magnum's clean review: merge %v, began %v %q; want rev-ann's approval", w.merge, w.began, w.beganWhat)
	}
}

// A merge that wants a new approval began to wait at the first push after
// the approved commit, which the row names with the approver.
func TestANewApprovalWaitBeganAtTheFirstPushAfterTheApproval(t *testing.T) {
	older, second := strings.Repeat("b9", 20), "c0ffee1"+strings.Repeat("0", 33)
	pushed := screenNow.Add(-3 * time.Hour)
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12324", 4534)
	r.pr(4534, func(v *PRState) {
		f := probeMerge()
		f.Rules.LastPushApproval = true
		f.Approvals = []waits.Approval{{Login: "rev-ann", Commit: older, At: screenNow.Add(-5 * time.Hour)}}
		approvedWith(v, f, "nothing open at a1b2c3d · rev-ann's approval is of b9b9b9b: the branch rules want an approval after the last push")
		v.Pushes = []waits.Push{{Head: older, At: screenNow.Add(-6 * time.Hour)}, {Head: second, At: pushed}, {Head: prHead, At: screenNow.Add(-time.Hour)}}
	})
	row := rowOf(t, r.data(time.Time{}), "PR-12324")
	if !row.Began.Equal(pushed) || row.BeganWhat != "pushed c0ffee1 after rev-ann's approval" || row.Move != "ask rev-ann again" {
		t.Errorf("began %v %q, move %q; want the first push after rev-ann's approval", row.Began, row.BeganWhat, row.Move)
	}
}

// A restart of either daemon moves nothing the onset rests on (Review
// Focus 5): the look's verdict written again after a restart, with a new
// since, and the screen built again later from the same records give the
// same onset.
func TestARestartKeepsTheOnset(t *testing.T) {
	review, ci, approved := screenNow.Add(-4*time.Hour), screenNow.Add(-3*time.Hour), screenNow.Add(-2*time.Hour)
	var began []time.Time
	for _, verdictSince := range []time.Time{screenNow.Add(-90 * time.Minute), screenNow.Add(-time.Minute)} {
		r := newScreenRig(t)
		r.withMagnum()
		r.publishedTask("PR-12324", 4534)
		r.pr(4534, func(v *PRState) { onsetPR(v, review, ci, approved, verdictSince) })
		began = append(began, rowOf(t, r.data(time.Time{}), "PR-12324").Began)
	}
	if !began[0].Equal(approved) || !began[1].Equal(approved) {
		t.Errorf("the onset %v before the restart and %v after, want rev-ann's approval at %v both times", began[0], began[1], approved)
	}
}

// A row with none of the onset's facts (an earlier build's records, a wait
// that is no merge) has no onset: its WAITED stays the since it had, and
// it names no reason it cannot know.
func TestARowWithNoOnsetFactsKeepsItsWaited(t *testing.T) {
	since := screenNow.Add(-2 * time.Hour)
	for name, edit := range map[string]func(*PRState){
		"an earlier build's merge": func(v *PRState) {
			approvedWith(v, waits.MergeFacts{}, "nothing open at a1b2c3d · approved, merge is yours")
			v.Open.Since = since
		},
		"a wait that is no merge": func(v *PRState) {
			v.HasOpen, v.Open = true, verdict(engine.OpenNeedsYou, "1 item needs you: 1 thread of a person")
			v.Open.Since = since
		},
	} {
		r := newScreenRig(t)
		r.withMagnum()
		r.publishedTask("PR-12324", 4534)
		r.pr(4534, edit)
		row := rowOf(t, r.data(time.Time{}), "PR-12324")
		if !row.Began.IsZero() || row.BeganWhat != "" || !row.Since.Equal(since) {
			t.Errorf("%s: began %v %q, since %v; want no onset and the since %v", name, row.Began, row.BeganWhat, row.Since, since)
		}
	}
}

// The digest's "new for you" still counts the rows that came to need you
// while you were away by their since, not their onset: a merge whose
// approval came before you left, and whose look said so after, is new.
func TestTheDigestStillCountsBySince(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12324", 4534)
	h := func(n int) time.Time { return screenNow.Add(-time.Duration(n) * time.Hour) }
	r.pr(4534, func(v *PRState) { onsetPR(v, h(6), h(5), h(4), h(1)) })
	r.at(time.Hour) // a task published while you were away: the digest's one done
	r.published(r.task("PR-12362", "bug", "Pushed while away", registry.TaskActive, "publish", "", ""), 4562)
	r.pr(4562, func(v *PRState) { v.HasOpen, v.Open = true, verdict(engine.OpenWaits, "magnum reviews a1b2c3d") })
	d := r.data(h(3))
	row := rowOf(t, d, "PR-12324")
	if !row.Began.Equal(h(4)) || row.Group != tui.GroupNeedsYou {
		t.Fatalf("the row: %+v, want the merge on you since rev-ann's approval", row)
	}
	if d.Digest == nil || !strings.Contains(d.Digest.Chip, "1 new for you") {
		t.Errorf("the digest %+v, want the merge counted new for you by its since", d.Digest)
	}
}

// Within a group, rows sort by their onset where they have one, else by
// their since: a merge whose approval came 4h ago comes before a thread
// that needs you since 2h ago, though its look said so only an hour ago.
func TestTheRowsOfAGroupSortByTheirOnset(t *testing.T) {
	h := func(n int) time.Time { return screenNow.Add(-time.Duration(n) * time.Hour) }
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12324", 4534)
	r.publishedTask("PR-12325", 4535)
	r.pr(4534, func(v *PRState) {
		v.HasOpen, v.Open = true, verdict(engine.OpenNeedsYou, "1 item needs you: 1 thread of a person")
		v.Open.Since = h(2)
	})
	r.pr(4535, func(v *PRState) { onsetPR(v, h(6), h(5), h(4), h(1)) })
	var keys []string
	for _, row := range r.data(time.Time{}).Rows {
		if row.Group == tui.GroupNeedsYou {
			keys = append(keys, row.Key)
		}
	}
	if strings.Join(keys, " ") != "PR-12325 PR-12324" {
		t.Errorf("NEEDS YOU in the order %q, want the merge waiting since 4h first", keys)
	}
}
