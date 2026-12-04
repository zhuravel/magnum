package waits

import (
	"testing"
	"time"
)

// A merge left to you waits since the latest of magnum's review at the
// head, the required checks passing at the head and the newest approval,
// each named; a check still owed gives no time of its own, and no fact at
// all gives no onset.
func TestAMergeWaitsSinceTheLastOfReviewCIAndApproval(t *testing.T) {
	at := func(h int) time.Time { return mergeNow.Add(-time.Duration(h) * time.Hour) }
	for _, c := range []struct {
		name     string
		edit     func(*MergeFacts)
		required []string
		review   time.Time
		want     time.Time
		what     string
	}{
		{"the newest approval is the last", nil, []string{"Completion"}, at(5), at(2), "rev-ann approved"},
		{"magnum's review is the last", nil, []string{"Completion"}, at(1), at(1), "magnum's review at 9f5d472"},
		{"CI passed last", func(f *MergeFacts) { f.Checks[0].At = at(1) }, []string{"Completion"}, time.Time{}, at(1), "CI passed at 9f5d472"},
		{"a required check still owed", func(f *MergeFacts) { f.Checks[0].State, f.Checks[0].At = CheckPending, at(1) },
			[]string{"Completion"}, time.Time{}, at(2), "rev-ann approved"},
		{"no required checks named: every check, once none runs", func(f *MergeFacts) { f.Checks[1].At = at(1) },
			nil, time.Time{}, at(1), "CI passed at 9f5d472"},
		{"no fact at all", func(f *MergeFacts) { f.Checks, f.Approvals = nil, nil }, nil, time.Time{}, time.Time{}, ""},
	} {
		f := probeFacts()
		if c.edit != nil {
			c.edit(&f)
		}
		got, what := MergeOnset(f, c.required, c.review)
		if !got.Equal(c.want) || what != c.what {
			t.Errorf("%s: %v %q, want %v %q", c.name, got, what, c.want, c.what)
		}
	}
}

// A merge that wants a new approval waits since the first push after the
// approved commit, named with the approver; without the approved commit
// among the pushes, since the first push after the approval; with no such
// push, or no approval of the login, it has no onset.
func TestANewApprovalWaitsSinceTheFirstPushAfterTheApprovedCommit(t *testing.T) {
	f := probeFacts()
	f.Approvals = []Approval{{Login: "rev-ann", Commit: oldCommit, At: mergeNow.Add(-3 * time.Hour)}}
	second := "c0ffee1" + oldCommit[7:]
	pushes := []Push{{Head: oldCommit, At: mergeNow.Add(-4 * time.Hour)}, {Head: second, At: mergeNow.Add(-2 * time.Hour)},
		{Head: mergeHead, At: mergeNow.Add(-time.Hour)}}
	if at, what := NewApprovalOnset(f, "rev-ann", pushes); !at.Equal(pushes[1].At) || what != "pushed c0ffee1 after rev-ann's approval" {
		t.Errorf("the push after the approved commit: %v %q", at, what)
	}
	if at, what := NewApprovalOnset(f, "rev-ann", pushes[1:]); !at.Equal(pushes[1].At) || what != "pushed c0ffee1 after rev-ann's approval" {
		t.Errorf("the approved commit not among the pushes: %v %q", at, what)
	}
	if at, what := NewApprovalOnset(f, "rev-ann", pushes[:1]); !at.IsZero() || what != "" {
		t.Errorf("no push after the approved commit: %v %q", at, what)
	}
	if at, what := NewApprovalOnset(f, "alice", pushes); !at.IsZero() || what != "" {
		t.Errorf("no approval of alice: %v %q", at, what)
	}
}
