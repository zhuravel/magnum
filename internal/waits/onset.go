package waits

import (
	"fmt"
	"time"
)

// The onset of a wait (spec 5.4) is the time of the fact that made it
// true, so a restart of a daemon cannot move it: a merge left to you
// waits since the latest of magnum's review at the head, the checks
// passing at the head and the newest approval; a merge that wants a new
// approval waits since the first push after the approved commit. A wait
// with none of these facts has no onset, and its row keeps the time it
// had.

// Push is a head a PR's branch moved to, and when magnum saw it.
type Push struct {
	Head string
	At   time.Time
}

// The fixed words of an onset: what the fact that began the wait was.
const (
	ApprovedOnsetFmt = "%s approved"
	CIPassedOnsetFmt = "CI passed at %s" //nolint:gosec // G101: an onset's words, no credential
	ReviewOnsetFmt   = "magnum's review at %s"
	PushedOnsetFmt   = "pushed %s after %s's approval"
)

// MergeOnset is since when a merge left to you (MergeYours, MergePast)
// waits: the latest of magnum's review at f's head (review: when it was
// posted; zero for none), the passing of the checks required at the head
// (f.CI.PassedAt, from the list magnum's CI wait reads) and f's newest
// approval, with what that fact was ("rev-ann approved", "CI passed at
// a1b2c3d", "magnum's review at a1b2c3d"). Zero and "" when f and review
// know none of them.
func MergeOnset(f MergeFacts, review time.Time) (time.Time, string) {
	var at time.Time
	var what string
	consider := func(t time.Time, words string) {
		if t.After(at) {
			at, what = t, words
		}
	}
	consider(review, fmt.Sprintf(ReviewOnsetFmt, short(f.Head)))
	if len(f.CI.Owed) == 0 {
		consider(f.CI.PassedAt, fmt.Sprintf(CIPassedOnsetFmt, short(f.Head)))
	}
	for _, a := range f.Approvals {
		consider(a.At, fmt.Sprintf(ApprovedOnsetFmt, a.Login))
	}
	return at, what
}

// NewApprovalOnset is since when a merge waits on a new approval of login,
// whose newest approval in f is of an older commit than f's head: the first
// push after the approved commit among pushes (oldest first), else, when
// pushes do not name that commit, the first push after the approval; with
// what it was ("pushed b9b9b9b after rev-ann's approval"). Zero and "" when
// f holds no approval of login or pushes name no such push.
func NewApprovalOnset(f MergeFacts, login string, pushes []Push) (time.Time, string) {
	var approval Approval
	for _, a := range f.Approvals {
		if a.Login == login && (approval.Login == "" || a.At.After(approval.At)) {
			approval = a
		}
	}
	if approval.Login == "" {
		return time.Time{}, ""
	}
	after := -1
	for i, p := range pushes {
		if p.Head == approval.Commit {
			after = i
		}
	}
	for i, p := range pushes {
		if p.Head != approval.Commit && (after >= 0 && i > after || after < 0 && p.At.After(approval.At)) {
			return p.At, fmt.Sprintf(PushedOnsetFmt, short(p.Head), login)
		}
	}
	return time.Time{}, ""
}
