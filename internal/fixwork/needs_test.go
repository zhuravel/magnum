package fixwork

import (
	"slices"
	"strings"
	"testing"
)

// The settle's filters decide here; the engine's settle tests run them
// with GitHub's threads and the files beside a report. These pin the rules
// alone.

// A conflict of the base merge is the only entry the push of the merged
// tip drops.
func TestOnlyAConflictOfTheBaseMergeIsAConflictEntry(t *testing.T) {
	for entry, want := range map[string]bool{
		"conflict: app/a.rb, db/schema.rb: keep both indexes?": true,
		"2101 P1 app/a.rb:3: not fixed. wants a schema change": false,
		"not an entry": false,
	} {
		if got := IsConflictEntry(entry); got != want {
			t.Errorf("IsConflictEntry(%q) = %v, want %v", entry, got, want)
		}
	}
}

// A decision the fixer built is built; one it listed itself goes back as
// it wrote it; one it neither built nor listed goes back as magnum's own
// entry, which asks the author to decide again.
func TestADecisionTheFixerNeitherBuiltNorListedGoesBackAsMagnumsEntry(t *testing.T) {
	entries := []string{"300 app/b.rb:9: not fixed. contested"}
	decided := []Decision{{CommentID: 100, Path: "app/a.rb", Line: 3}, {CommentID: 200, Path: "app/c.rb", Line: 5}, {CommentID: 300, Path: "app/b.rb", Line: 9}}
	out, built, back := DecisionsLeft(entries, decided, map[int64]bool{100: true})
	want := []string{entries[0], "200 app/c.rb:5: not fixed. magnum: GitHub shows no reply of the fixer's that builds your decision"}
	if !slices.Equal(out, want) || len(built) != 1 || !built[100] || back != 2 {
		t.Errorf("out %q, built %v, back %d; want %q, 100 built, 2 back", out, built, back, want)
	}
}

// In magnum's own threads, a resolved one drops its entry and one answered
// as its call asks keeps it for the resolution alone; an entry in no
// thread of magnum's, or one the threads do not list, stays as it is.
func TestAResolvedThreadDropsItsEntryAndAnAnsweredOneAsksOnlyToResolve(t *testing.T) {
	entries := []string{"1 P1 a.rb:1: fixed in abc1234.", "2 P2 b.rb:2: fixed in abc1234.", "3 P2 c.rb:3: not fixed. no", "4 P2 d.rb:4: not fixed. no"}
	mine := func(entry string) (NeedsYouEntry, int64, bool) {
		n, _ := ReadNeedsYouEntry(entry)
		id := map[string]int64{"1": 1, "2": 2, "3": 3, "4": 4}[n.ID]
		return n, id, id != 4
	}
	threads := map[int64]ThreadNow{1: {Resolved: true}, 2: {Answer: "fixed"}, 4: {Resolved: true}}
	answers := func(n NeedsYouEntry, answer string) bool { return answer == "fixed" && n.FixedIn != "" }
	kept, answered, resolved := FreshEntries(entries, mine, threads, answers)
	if !slices.Equal(kept, entries[1:]) || len(answered) != 1 || !answered["2"] || resolved != 1 {
		t.Errorf("kept %q, answered %v, resolved %d; want the last three, 2 answered, 1 resolved", kept, answered, resolved)
	}
}

// magnum's own P3 may end its Fix with a typographic apostrophe ("This is
// the author’s call.", U+2019): a live one did on 2026-12-09, and its
// optional call held the PR as your call. Either apostrophe makes the P3
// optional; a P3 without the sentence, or a P2 with it, is not.
func TestAP3WhoseFixEndsTheAuthorsCallWithEitherApostropheIsOptional(t *testing.T) {
	const p3 = "**[P3] The banner covers the close button on small screens (optional, no reply needed)**\n\n" +
		"Below 400 px the close button sits under the banner.\n\n" +
		"**Fix**: (a) move the banner down (`top: 3rem`). (b) Hide it on small screens."
	for body, want := range map[string]bool{
		p3 + " This is the author's call.": true,
		p3 + " This is the author’s call.": true,
		p3:                                 false,
		strings.Replace(p3, "[P3]", "[P2]", 1) + " This is the author’s call.": false,
	} {
		if got := OptionalBody(body); got != want {
			t.Errorf("OptionalBody(%q) = %v, want %v", body, got, want)
		}
	}
}

// The local review's judge ends a Fix that leaves the choice to the author
// with the same sentence, and reads it through the same apostrophes as
// OptionalBody: a Fix that ends with it in either, after trailing space, and
// none that only holds it before more words.
func TestEndsAuthorsCallReadsEitherApostrophe(t *testing.T) {
	for fix, want := range map[string]bool{
		"Show a note, or hide the page. This is the author's call.":   true,
		"Show a note, or hide the page. This is the author’s call.  ": true,
		"This is the author’s call. Show a note above the table.":     false,
		"Show a note, or hide the page. This is the authors call.":    false,
		"Show a note above the table while collection is off.":        false,
	} {
		if got := EndsAuthorsCall(fix); got != want {
			t.Errorf("EndsAuthorsCall(%q) = %v, want %v", fix, got, want)
		}
	}
}

// A judge may write the author's call in lower case inside its Fix, before
// the options: a local review's P2 of 2026-12-10 said "Users see a
// different result with each option, so this is the author's call." and
// then named both, and the default the fixer took on it held the PR as your
// call ("F1 of review-40.json is no author's call"). Every reader of the
// sentence takes it in any case; a negation or a misspelling is still none.
func TestTheAuthorsCallIsReadInAnyCase(t *testing.T) {
	const live = "**Fix**\n\nUsers see a different result with each option, so this is the author's call.\n\n" +
		"- Hide the link, as for loyalty.\n- Show the draft: route the keyed id."
	for text, want := range map[string]bool{
		live: true,
		"(a) hide it, or (b) show it, so this is the author’s call.": true,
		"THIS IS THE AUTHOR'S CALL.":                                 true,
		"This is not the author's call.":                             false,
		"so this is the authors call.":                               false,
	} {
		if got := HasAuthorsCall(text); got != want {
			t.Errorf("HasAuthorsCall(%q) = %v, want %v", text, got, want)
		}
	}
	if !EndsAuthorsCall("(a) hide it, or (b) show it, so this is the author's call.") {
		t.Error("EndsAuthorsCall reads the sentence in lower case at the Fix's end as none")
	}
}

// A default the fixer took in magnum's thread is placed only on a comment
// of magnum's whose Fix ends with the author's call, its apostrophe typed or
// typographic: one ending "author’s call." stayed your call.
func TestCallBodyReadsEitherApostrophe(t *testing.T) {
	const p2 = "**[P2] The cap is checked after the discount**\n\nA second coupon passes the cap.\n\n" +
		"**Fix**: (a) check the cap first. (b) Check it on the total."
	for body, want := range map[string]bool{
		p2 + " This is the author's call.": true,
		p2 + " This is the author’s call.": true,
		p2:                                 false,
		strings.Replace(p2, "[P2]", "[P1]", 1) + " This is the author’s call.": false,
	} {
		if got := CallBody(body, "P2"); got != want {
			t.Errorf("CallBody(%q, P2) = %v, want %v", body, got, want)
		}
	}
}

// Only a P3 at a path and line, with its thread's id, can be an optional
// call; any other entry under Optional calls holds as Needs you does.
func TestOnlyAP3AtAPlaceCanBeAnOptionalCall(t *testing.T) {
	for entry, want := range map[string]bool{
		"5200 P3 app/a.rb:4: rename or keep": true,
		"5200 P2 app/a.rb:4: rename or keep": false,
		"5200 P3 description: one or two":    false,
		"conflict: app/a.rb: keep both?":     false,
	} {
		if _, id, ok := OptionalEntry(entry); ok != want || ok && id != 5200 {
			t.Errorf("OptionalEntry(%q) = %d, %v; want %v", entry, id, ok, want)
		}
	}
}
