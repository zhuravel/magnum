package attention

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// The factory screen said only "magnum: fix" of an own PR whose fixer left
// one item to the author (talkable#12215): the item was in the fixer's
// report, which the fix job's message names. FixReport is that report: the
// last path to a .md file of the message's first line, whatever words come
// before it; none for a message that names none, and never a path of a
// later line (the other reviewers' note withUnread adds).
func TestFixReportIsTheReportAFixMessageNames(t *testing.T) {
	const report = "/state/reviews/talkable/talkable/2/a1a1a1a1a1a1/claude-fix.md"
	thread := "https://github.com/talkable/talkable/pull/2#discussion_r4302616576"
	for name, c := range map[string]struct{ msg, want string }{
		"the settle's count":  {"fix: 1 finding needs your call: " + report, report},
		"the loop's names":    {"fix: 2 findings need your call (2101 P1 app/a.rb:42, 5485002407 description): " + report, report},
		"calls":               {"fix: " + FixCallsText([]FixCall{FixedCall("4302616576", thread, "b2b2b2b", false)}, "", report), report},
		"a cap":               {"5 fix cycles (14 on this PR), 3 findings left: 1 new, 0 missed earlier, 2 fallout: " + report, report},
		"the unread note":     {"fix: 1 finding needs your call: " + report + "\nthe other reviewers' threads and comments were cut", report},
		"no report":           {"fix guard failed: slot review1 holds c3c3c3c, not the reviewed head a1a1a1a", ""},
		"a path on line two":  {"fix guard failed: slot review1 holds c3c3c3c\n" + report, ""},
		"another file's path": {"fix run failed: claude-fix wrote no report at /state/reviews/x/claude-fix.txt", ""},
	} {
		if got := FixReport(c.msg); got != c.want {
			t.Errorf("%s: FixReport(%q) = %q, want %q", name, c.msg, got, c.want)
		}
	}
}

// What a fix job's message asks of the author decides what the screen
// draws of the fixer's report: the calls of what the fixer left (named,
// counted or as calls, after a loop's own words too) ask for its Needs you;
// a cap or a failed run asks for something else, and its report's Needs you
// is not what the attention is about.
func TestFixAsksOnlyForWhatTheFixerLeft(t *testing.T) {
	const report = "/state/reviews/talkable/talkable/2/a1a1a1a1a1a1/claude-fix.md"
	thread := "https://github.com/talkable/talkable/pull/2#discussion_r4302616576"
	calls := []FixCall{FixedCall("4302616576", thread, "b2b2b2b", false)}
	for msg, want := range map[string]bool{
		"fix: 1 finding needs your call: " + report:                                                                                          true,
		"fix: 2 findings need your call (2101 P1 app/a.rb:42, 5485002407 description): " + report:                                            true,
		"fix: 1 conflict needs your call (conflict in app/a.rb): " + report:                                                                  true,
		"fix: 1 finding and 1 conflict need your call (conflict in app/a.rb, 2101 P1 app/b.rb:3): " + report:                                 true,
		"fix: " + FixCallsText(calls, "", report):                                                                                            true,
		"fix: " + FixCallsText(calls, "1 more finding needs your call (2101 P1 app/a.rb:42)", report):                                        true,
		"fix loop ended: the re-review did not post (error); 2 findings need your call (2101 P1 app/a.rb:42, 2102 P2 app/b.rb:7): " + report: true,
		"fix loop ended: the re-review did not post (error); " + FixCallsText(calls, "", report):                                             true,
		"fix: 1 finding needs your call: " + report + "\nthe other reviewers' threads and comments were cut":                                 true,
		"5 fix cycles (14 on this PR), 3 findings left: 1 new, 0 missed earlier, 2 fallout: " + report:                                       false,
		"fix run failed: the fixer's push failed: " + report:                                                                                 false,
		"fix run failed: fix report: a section is missing: no ## Needs you":                                                                  false,
		"fix guard failed: slot review1 holds c3c3c3c, not the reviewed head a1a1a1a":                                                        false,
		"fix loop ended: the re-review did not post (error)":                                                                                 false,
	} {
		if got := FixAsks(msg); got != want {
			t.Errorf("FixAsks(%q) = %v, want %v", msg, got, want)
		}
	}
}

// A fix loop's end that asks for the fixer's calls and nothing else (named,
// counted or as calls) is told from one with words of its own before them
// (the factory's local review's leftovers at its cap in a manual
// repository, a re-review that did not post) and from one that asks for
// something else (a cap, a failed run): the factory's look holds the PR by
// the attention it kept of the others alone.
func TestFixCallsAloneAsksForTheFixersCallsAndNothingElse(t *testing.T) {
	const report = "/state/reviews/example/shop/7/a1a1a1a1a1a1/fx-fixer.md"
	thread := "https://github.com/example/shop/pull/7#discussion_r4322458360"
	calls := []FixCall{FixedCall("4322458360", thread, "b2b2b2b", false)}
	const leftovers = "fix: the fixer pushed b2b2b2b with 1 finding of the factory's local review left at its cap, which no re-review of " +
		"magnum's reads in a manual repository: P2 app/models/offer.rb:50 the total skips the last item (read /state/local-review-2.json)"
	for msg, want := range map[string]bool{
		"fix: 1 finding needs your call: " + report:                                               true,
		"fix: 2 findings need your call (2101 P1 app/a.rb:42, 5485002407 description): " + report: true,
		"fix: " + FixCallsText(calls, "", report):                                                 true,
		leftovers: false,
		leftovers + "; " + FixCallsText(calls, "", report):                                                   false,
		"fix loop ended: the re-review did not post (error); " + FixCallsText(calls, "", report):             false,
		"fix: 1 finding needs your call: " + report + "\nthe other reviewers' threads and comments were cut": false,
		"5 fix cycles (14 on this PR), 3 findings left: 1 new, 0 missed earlier, 2 fallout: " + report:       false,
		"fix run failed: the fixer's push failed: " + report:                                                 false,
	} {
		if got := FixCallsAlone(msg); got != want {
			t.Errorf("FixCallsAlone(%q) = %v, want %v", msg, got, want)
		}
	}
}

// The factory's look raises other items while a fix loop held for you
// still asks its calls: the raise names the calls after its links, and the
// PR's attention reads both, for the board, `magnum status` and the factory
// screen alike: the look's item in its cause, each call (NeedsYou), and the
// look's lift before the calls' steps in its remedy. --done takes none of
// it: the look lifts its own raise.
func TestALookRaiseWithAHeldLoopsCallsNamesBoth(t *testing.T) {
	const report = "/state/reviews/example/shop/7/a1a1a1a1a1a1/fx-fixer.md"
	item := "https://github.com/example/shop/pull/7#discussion_r4322458360"
	calls := []FixCall{AuthorsCall("4400000911", "https://github.com/example/shop/pull/7#discussion_r4400000911", "P2",
		"app/models/offer.rb:43", "example/shop#7", true)}
	msg := LookRaiseText(1, []string{item}) + "; " + FixCallsText(calls, "", report)
	r := Explain(KindFix, msg, "example/shop#7")
	switch {
	case !LookRaise(msg):
		t.Errorf("LookRaise(%q) = false", msg)
	case len(r.NeedsYou) != 1 || r.NeedsYou[0] != calls[0]:
		t.Errorf("NeedsYou = %+v, want the held loop's call", r.NeedsYou)
	case r.Fix != LookLift+"; "+calls[0].Action+"; details: "+report:
		t.Errorf("Fix = %q, want the look's lift, then the call and the report", r.Fix)
	case r.Cause != "1 item the fixer left needs you: "+item+"; decide 1 finding":
		t.Errorf("Cause = %q, want the look's item and the call", r.Cause)
	case fixDoneFits(msg, ""):
		t.Errorf("--done fits the look's raise %q", msg)
	}
}

// The factory's look raises beside a fix loop held for you with more calls
// than magnum keeps in its line of 500 runes (kept): the raise names the
// calls that fit whole, counts the rest in the older words Explain reads
// (with any the loop's words counted already), and keeps the report last;
// a raise that fits names every call; beside a loop with no call, none.
func TestALookRaiseBesideManyCallsCountsThoseItCannotName(t *testing.T) {
	const report = "/state/reviews/example/shop/7/a1a1a1a1a1a1/fx-fixer.md"
	item := "https://github.com/example/shop/pull/7#discussion_r4322458360"
	kept := func(s string) bool { return utf8.RuneCountInString(s) <= 500 }
	var calls []FixCall
	for i := range 5 {
		id := strconv.Itoa(4400000911 + i)
		calls = append(calls, AuthorsCall(id, "https://github.com/example/shop/pull/7#discussion_r"+id, "P2", "app/models/offer.rb:"+strconv.Itoa(43+i),
			"example/shop#7", true))
	}
	for _, tc := range []struct {
		name, held, cause string
		named             int
	}{
		{"five calls", "fix: " + FixCallsText(calls, "", report), "decide 1 finding, 4 more need your call", 1},
		{"older words counted too", "fix: " + FixCallsText(calls, "2 more findings need your call (2101 P1 app/a.rb:42, 2102 P1 app/b.rb:7)", report),
			"decide 1 finding, 6 more need your call", 1},
		{"one call", "fix: " + FixCallsText(calls[:1], "", report), "decide 1 finding", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := LookRaiseBeside(1, []string{item}, tc.held, kept)
			r := Explain(KindFix, msg, "example/shop#7")
			switch {
			case !kept(msg) || !LookRaise(msg):
				t.Errorf("the raise %q is not one magnum keeps whole as the look's", msg)
			case len(r.NeedsYou) != tc.named || r.NeedsYou[0] != calls[0]:
				t.Errorf("the raise names %+v, want the first %d calls", r.NeedsYou, tc.named)
			case r.Cause != "1 item the fixer left needs you: "+item+"; "+tc.cause:
				t.Errorf("Cause = %q, want the item and %q", r.Cause, tc.cause)
			case !strings.HasSuffix(r.Fix, "details: "+report):
				t.Errorf("Fix = %q, want the report last", r.Fix)
			}
		})
	}
	if msg := LookRaiseBeside(1, []string{item}, "fix: 1 fix cycle, 1 finding left: "+report, kept); msg != LookRaiseText(1, []string{item}) {
		t.Errorf("beside a loop with no call the raise is %q, want the items alone", msg)
	}
}
