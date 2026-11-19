package factory

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// The look's restore of a held loop's attention takes its calls from the
// look's own whole read alone (KF1 of the fix round's brief check: no read
// of its own). With no whole read at hand (the read failed, was cut, or is
// of another head) every call stays, whatever threads the last read listed
// open: a call of yours never closes on a guess. With one, a call in
// magnum's thread the read lists open stays, one it no longer lists goes,
// and a call it cannot settle (in another reviewer's thread) stays; the
// loop's own words before the calls and the report after them stay too.
func TestTheRestoreKeepsEveryCallWithoutAWholeRead(t *testing.T) {
	theirs := attention.DeclinedCall("4322458360", shopPage+"#discussion_r4322458360", "", "lib/sandbox.rb:185", "example/shop#7", false)
	mine := attention.AuthorsCall("4400000912", shopPage+"#discussion_r4400000912", "P2", "app/models/offer.rb:44", "example/shop#7", true)
	const lead = "fix: 1 fix cycle, 1 finding left; "
	why := lead + attention.FixCallsText([]attention.FixCall{heldLoopCall, mine, theirs}, "", heldLoopReport)
	open := []fixwork.MagnumThread{{RootID: 4400000911}}
	for _, failed := range [][]fixwork.MagnumThread{open, nil} {
		if got := freshWhy(why, failed, false); got != why {
			t.Errorf("with no whole read (its last threads %+v) the restore says %q, want every call, as the end asked them", failed, got)
		}
	}
	want := lead + attention.FixCallsText([]attention.FixCall{heldLoopCall, theirs}, "", heldLoopReport)
	if got := freshWhy(why, open, true); got != want {
		t.Errorf("with a whole read the restore says %q, want %q", got, want)
	}
	if got := freshWhy(why, nil, true); !strings.Contains(got, theirs.Action) || strings.Contains(got, "4400000911") ||
		!strings.HasPrefix(got, lead) {
		t.Errorf("a whole read with magnum's threads resolved leaves %q, want the loop's words and the other reviewer's call alone", got)
	}
}
