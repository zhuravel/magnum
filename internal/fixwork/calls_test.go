package fixwork

import (
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/attention"
)

// The factory screen draws the fixer's own Needs you entries in place of
// magnum's words, but the settle and the loop's end write the attention
// only after they left out the entries whose magnum thread is resolved, or
// that the fixer answered, and name the rest. FixNeedsAsked keeps of the
// report's entries those the message still asks for: each one it names (by
// its call's link, its comment id in the older words, a conflict by its
// paths, an entry magnum cannot read by their count, after a loop's own
// words too), never an id that only starts the same, and of a message that
// only counts them, all when it counts them all and none otherwise (it
// cannot say which went). A message that asks for no call keeps none.
func TestFixNeedsAskedKeepsWhatTheAttentionStillAsks(t *testing.T) {
	const report = "/state/reviews/talkable/talkable/2/a1a1a1a1a1a1/claude-fix.md"
	const page = "https://github.com/talkable/talkable/pull/2"
	e1 := "2101 P1 app/models/offer.rb:42: not fixed. which rounding does the cart want?"
	e2 := "2102 P2 app/b.rb:7: not fixed. keep or drop the old rate?"
	e3 := `5808905525 description: change "fixes the cart total" to "rounds the cart total"`
	e4 := "conflict: app/a.rb, db/schema.rb: which side of the rate wins?"
	e5 := "the deploy needs a feature flag nobody named"
	short := "210 P3 app/c.rb:1: not fixed. a nit the author decides"
	calls := attention.FixCallsText([]attention.FixCall{
		attention.DeclinedCall("2102", page+"#discussion_r2102", "P2", "app/b.rb:7", "talkable#2", true),
		attention.ConflictCall([]string{"app/a.rb", "db/schema.rb"}, page),
	}, "1 more finding needs your call (5808905525 description)", report)
	resolve := attention.FixCallsText([]attention.FixCall{attention.ResolveCall("2101", page+"#discussion_r2101")}, "", report)
	for name, c := range map[string]struct {
		msg           string
		entries, want []string
	}{
		"named, one resolved since": {"fix: 1 finding needs your call (2102 P2 app/b.rb:7): " + report, []string{e1, e2}, []string{e2}},
		"counted, all":              {"fix: 2 findings need your call: " + report, []string{e1, e2}, []string{e1, e2}},
		"counted, fewer":            {"fix: 1 finding needs your call: " + report, []string{e1, e2}, nil},
		"counted with a conflict":   {"fix: 1 finding and 1 conflict need your call: " + report, []string{e1, e4}, []string{e1, e4}},
		"calls and the older words": {"fix: " + calls, []string{e1, e2, e3, e4}, []string{e2, e3, e4}},
		"a call to resolve":         {"fix: " + resolve, []string{e1, e2}, []string{e1}},
		"an entry magnum cannot read": {"fix: 2 findings need your call (2101 P1 app/models/offer.rb:42, 1 entry magnum could not read): " + report,
			[]string{e1, e2, e5}, []string{e1, e5}},
		"after the loop's own words": {"fix loop ended: the re-review did not post (timeout); 1 finding needs your call (2102 P2 app/b.rb:7): " + report,
			[]string{e1, e2}, []string{e2}},
		"an id that starts the same": {"fix: 1 finding needs your call (2101 P1 app/models/offer.rb:42): " + report, []string{short, e1}, []string{e1}},
		"the unread line under it": {"fix: 1 finding needs your call (2102 P2 app/b.rb:7): " + report +
			"\nthe other reviewers' threads and comments were not read (HTTP 502): `magnum fix talkable/talkable#2` reads them again", []string{e1, e2}, []string{e2}},
		"the cap": {"3 fix cycles, 1 finding left: 1 new: " + report, []string{e1}, nil},
	} {
		if got := FixNeedsAsked(c.msg, c.entries); !slices.Equal(got, c.want) {
			t.Errorf("%s: FixNeedsAsked = %q, want %q", name, got, c.want)
		}
	}
}

// A fix cycle whose push waited for the factory's local review hands the
// fixer that round's findings by their local ids (F1, F2, ...), and a fixer
// may take the safer option of one by default. Such a finding has no thread
// on GitHub, so no reply carries the default: it holds nothing all the same
// (the operator's decision of 2026-12-09, fix_defaults.go), and the loop's
// words name it as information by its local id, priority and place, with
// the fixer's report, which says the other option. A live loop on
// 2026-12-09 had named it "1 entry magnum could not read", as a call,
// beside the description and an optional-looking P3 that magnum's comment
// does not make optional. A local finding the fixer leaves under "## Needs
// you" still holds: its message names it by the same words, and
// FixNeedsAsked keeps it by them (an older message's count still keeps
// it). The factory screen asks FixNeedsAsked of the report's "## Needs you"
// alone (magnum.go's fixNeeds). The fixer's words after the place stay
// unread, backticks and parentheses included.
func TestADefaultOnALocalFindingIsInformationNamedByItsPlace(t *testing.T) {
	const report = "/state/reviews/factory-fix/fix/39/a1a1a1a1a1a1/fx-fixer.md"
	text := fixReportText("1a2b3c4 Keep the coupon's cap in the cart's total (review comment 4100000001)",
		"1 threads (1 fixed, 0 already fixed, 0 not a bug, 0 won't fix)",
		`- 4100000002 description: the "Cart" screenshots show the old total "$10.00" and no "Remove coupon" link. `+
			`New screenshots are yours to take.`) +
		"## Optional calls\n" +
		"- 4100000003 P3 app/javascript/components/banner.tsx:49: (a) the banner waits for the cart, as the other banner " +
		"does (`cartLoaded`, `showBanner`). (b) The banner keeps its own overlay (`bannerOverlay`) and skips the close.\n" +
		"- 4100000004 P3 config/initializers/coupons.rb:26: (a) keep the limit of 20 codes per cart and say so in the error. " +
		"(b) Raise the limit for staff (`Coupon::STAFF_LIMIT`).\n" +
		"## Defaults taken\n" +
		"- F1 P2 app/models/offer.rb:19: took the cap before the discount in " +
		"`Offer#apply` (1a2b3c4): the cap stays a limit on its own; the other option: drop the cap, " +
		`and update "Caps" in ` + "`docs/coupons.md`" + `. The local review has no GitHub thread, so no reply carries it.` + "\n" +
		"## Other reviewers\nnone\n"
	rep, err := ParseFixReport(text, fixRun)
	if err != nil {
		t.Fatalf("ParseFixReport: %v", err)
	}
	for _, entry := range rep.Optional {
		if _, _, ok := OptionalEntry(entry); !ok {
			t.Errorf("OptionalEntry(%q) cannot read an optional call with backticks and parentheses", entry)
		}
	}
	if _, _, ok := DefaultEntry(rep.Defaults[0]); ok {
		t.Fatalf("DefaultEntry(%q) placed a default with no thread", rep.Defaults[0])
	}
	l, ok := ReadLocalEntry(rep.Defaults[0])
	if !ok {
		t.Fatalf("ReadLocalEntry(%q) cannot read the default on a local finding", rep.Defaults[0])
	}
	taken := LocalDefault{ID: l.ID, Priority: l.Priority, Place: l.Place, Report: report}
	if got, want := LocalDefaultsWords([]LocalDefault{taken}), "1 default on a local finding: F1 P2 app/models/offer.rb:19 (it holds "+
		"nothing; the fixer's report names the other option: "+report+")"; got != want {
		t.Errorf("LocalDefaultsWords = %q, want %q", got, want)
	}
	// The settle's needs: the Needs you entry, the P3 magnum's comment does
	// not show to be optional, and a local finding the fixer left there.
	left := "F2 P1 app/models/cart.rb:7: not fixed. (a) cap the total in `Cart#total`, or (b) in `Offer#apply` (1a2b3c4)"
	needs := append(slices.Clone(rep.NeedsYou), rep.Optional[1], left)
	got := NeedsYourCall(needs, report)
	want := "3 findings need your call (4100000002 description, 4100000004 P3 config/initializers/coupons.rb:26, " +
		"local finding F2 P1 app/models/cart.rb:7): " + report
	if got != want {
		t.Errorf("NeedsYourCall = %q, want %q", got, want)
	}
	if kept := FixNeedsAsked("fix: "+got, needs); !slices.Equal(kept, needs) {
		t.Errorf("FixNeedsAsked over the named message keeps %q, want all three", kept)
	}
	older := "fix: 3 findings need your call (4100000002 description, 4100000004 P3 config/initializers/coupons.rb:26, " +
		"1 entry magnum could not read): " + report
	if kept := FixNeedsAsked(older, needs); !slices.Equal(kept, needs) {
		t.Errorf("FixNeedsAsked over an older message keeps %q, want all three", kept)
	}
	for _, bad := range []string{"F1 P2 my file.rb:3: spaces", "F12345 P2 app/a.rb:3: too long an id", "F1 P2 app/\x1b]8;;x\x1b\\a.rb:3: escapes"} {
		if names := NeedsYouNames([]string{bad}); !slices.Equal(names, []string{"1 entry magnum could not read"}) {
			t.Errorf("NeedsYouNames(%q) = %q, want it counted unread", bad, names)
		}
	}
}

// A message that names the finding at app/a.rb:190 before the one at
// app/a.rb:19 still names both: the scan goes on past a longer place, and a name
// that ends the line is whole. Mutants: only the first mention is read; an
// empty rest reads past the line's end.
func TestALocalFindingNamedAfterALongerPlaceOrAtTheLineEndIsStillNamed(t *testing.T) {
	short, long := "F1 P2 app/a.rb:19: took the cap", "F1 P2 app/a.rb:190: took the floor"
	both := "fix: 2 findings need your call (local finding F1 P2 app/a.rb:190, local finding F1 P2 app/a.rb:19): /r.md"
	if kept := FixNeedsAsked(both, []string{short, long}); !slices.Equal(kept, []string{short, long}) {
		t.Errorf("FixNeedsAsked(%q) keeps %q, want both", both, kept)
	}
	if kept := FixNeedsAsked("fix: 1 finding needs your call (local finding F1 P2 app/a.rb:19", []string{short}); len(kept) != 1 {
		t.Errorf("FixNeedsAsked over a name that ends the line keeps %q, want it kept", kept)
	}
}

// A local review's finding the fixer names with no priority ("F2 app/a.rb:4")
// is still read as one: named by its id and place alone ("local finding F2
// app/a.rb:4", no gap where the priority would be), and kept by that name.
// Mutants: a priority the entry must have, a name that always holds one.
func TestALocalFindingWithoutAPriorityIsNamedByItsIdAndPlace(t *testing.T) {
	entry := "F2 app/a.rb:4: took the cap before the discount"
	l, ok := ReadLocalEntry(entry)
	if !ok || l.ID != "F2" || l.Priority != "" || l.Place != "app/a.rb:4" {
		t.Fatalf("ReadLocalEntry(%q) = %+v, %v; want F2 at app/a.rb:4 with no priority", entry, l, ok)
	}
	if want := []string{"local finding F2 app/a.rb:4"}; !slices.Equal(NeedsYouNames([]string{entry}), want) {
		t.Errorf("NeedsYouNames = %q, want %q", NeedsYouNames([]string{entry}), want)
	}
	if kept := FixNeedsAsked("fix: 1 finding needs your call (local finding F2 app/a.rb:4): /r.md", []string{entry}); len(kept) != 1 {
		t.Errorf("FixNeedsAsked over the message that names it keeps %q, want it kept", kept)
	}
}

// A message names a local review's finding by its whole place: one that
// names app/a.rb:190 does not name the finding at app/a.rb:19, as a
// comment id is not named by a longer one (namesNeedsYouID).
func TestALocalFindingIsNamedOnlyByItsWholePlace(t *testing.T) {
	entry := []string{"F1 P2 app/a.rb:19: took the cap"}
	for msg, want := range map[string]bool{
		"fix: 1 finding needs your call (local finding F1 P2 app/a.rb:19): /r.md":                     true,
		"fix: 2 findings need your call (local finding F1 P2 app/a.rb:19, 2101 description): /r.md":   true,
		"fix: 1 finding needs your call (local finding F1 P2 app/a.rb:190): /r.md":                    false,
		"fix: 2 findings need your call (local finding F1 P2 app/a.rb:1907, 2101 description): /r.md": false,
	} {
		if kept := FixNeedsAsked(msg, entry); (len(kept) == 1) != want {
			t.Errorf("FixNeedsAsked(%q) keeps %q, want it kept: %v", msg, kept, want)
		}
	}
}

// The defaults on local findings of a loop's cycles: a settle run again
// over the same report records its defaults once (the same id in the same
// report is the same finding), while F1 of a later cycle's report is
// another finding; their words name each, and each report once.
func TestTheDefaultsOnLocalFindingsAreNamedOnceEachWithTheirReports(t *testing.T) {
	first := []LocalDefault{{ID: "F1", Priority: "P2", Place: "app/a.rb:19", Report: "/r/1.md"}, {ID: "F2", Place: "app/b.rb:4", Report: "/r/1.md"}}
	again := MergeLocalDefaults(first, []LocalDefault{{ID: "F1", Priority: "P2", Place: "app/a.rb:19", Report: "/r/1.md"}})
	if len(again) != 2 {
		t.Fatalf("a settle run again records %+v, want the two defaults once", again)
	}
	all := MergeLocalDefaults(again, []LocalDefault{{ID: "F1", Priority: "P3", Place: "app/c.rb:8", Report: "/r/2.md"}})
	// Two reports are two cycles' reports, which one fixer can write: the
	// words count the reports, never the fixers.
	want := "3 defaults on local findings: F2 app/b.rb:4, F1 P2 app/a.rb:19, F1 P3 app/c.rb:8 (they hold nothing; the reports name " +
		"the other options: /r/1.md, /r/2.md)"
	if got := LocalDefaultsWords(all); got != want {
		t.Errorf("LocalDefaultsWords = %q, want %q", got, want)
	}
	if got := LocalDefaultsWords(nil); got != "" {
		t.Errorf("LocalDefaultsWords(nil) = %q, want none", got)
	}
}

// The fixer's ci entries under Needs you name the job and one class word:
// the settle reads only that word, never the reason.
func TestNeedsYouEntryReadsACIEntryAndItsClass(t *testing.T) {
	class, ci, rest := CICannotOf([]string{"129341926468 ci: not fixed. infra: the runner lost its disk",
		"2101 P2 app/a.rb:4: not fixed. contested", "77 ci: not fixed. the log is cut"})
	if class != "infra" || !ci || len(rest) != 1 || !strings.HasPrefix(rest[0], "2101 P2") {
		t.Errorf("class %q, ci %v, rest %q", class, ci, rest)
	}
	for entry, want := range map[string]string{
		"5 ci: not fixed. flaky: passes again": "flaky", "5 ci: not fixed. secret: STRIPE_KEY": "secret", "5 ci: not fixed. config: a step": "config",
		"5 ci: not fixed. base: master fails too": "base", "5 ci: not fixed. whatever": "unfixed",
	} {
		if got, ok, _ := CICannotOf([]string{entry}); got != want || !ok {
			t.Errorf("%q: class %q, %v; want %q", entry, got, ok, want)
		}
	}
	if m := needsYouEntryRe.FindStringSubmatch("2101 P1 app/models/offer.rb:42: not fixed. The author's call: a or b"); m == nil || m[7] == "" || m[8] != "" {
		t.Errorf("the author's call: %q", m)
	}
}
