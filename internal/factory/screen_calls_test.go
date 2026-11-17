package factory

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/prstatus"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// The calls of the screen's tests: an author's call that names two
// options (talkable#12230's, the design's sketch), and a finding the fixer
// declined, whose reason names markers that are no choices.
const (
	authorsThread  = "4322458360"
	declinedThread = "4322458400"
	authorsWords   = "not fixed. The author's call: (a) decide a renamed record as a whole, or (b) keep field choices, show every conflicting setting?"
	declinedWords  = "not fixed. it needs (a) a migration and (b) a new API, which this PR does not have"
)

var (
	authorsEntry  = authorsThread + " P2 app/models/merger.rb:287: " + authorsWords
	declinedEntry = declinedThread + " P2 app/models/merger.rb:301: " + declinedWords
	// sketchOptions are the author's call's options as the card offers them.
	sketchOptions = []tui.CardOption{{Label: "(a) decide a renamed record as a whole"},
		{Label: "(b) keep field choices, show every conflicting setting"}, {Label: "Type your own answer", Own: true},
		{Label: "Won't fix (say why)", Own: true, Lead: "Won't fix: "}}
	// ownOptions are a call's options without the fixer's: your words, won't fix.
	ownOptions = sketchOptions[2:]
)

// writeCallReport writes the fixer's report at path with entries under
// "## Needs you", and beside it the round's threads file, which places
// magnum's threads (magnums, comment id → path:line) and makes every other
// thread another reviewer's.
func writeCallReport(t *testing.T, path string, magnums map[int64]string, entries ...string) {
	t.Helper()
	writeReport(t, path, reportText("r-calls", entries...))
	var threads []agents.ReviewThread
	for id, place := range magnums {
		threads = append(threads, agents.ReviewThread{CommentID: id, Location: place})
	}
	b, err := json.Marshal(threads)
	if err != nil {
		t.Fatal(err)
	}
	writeReport(t, filepath.Join(filepath.Dir(path), pipeline.ThreadsFile), string(b))
}

// bothMagnums places the two calls' threads as magnum's.
var bothMagnums = map[int64]string{4322458360: "app/models/merger.rb:287", 4322458400: "app/models/merger.rb:301"}

// callsMsg is the fix attention of PR example/shop#n whose fixer left
// entries, its report at report: the calls in the words both daemons write
// them (fixwork.LoopNeedsText, the report last).
func callsMsg(report string, n int, carried []fixwork.FixCarry, entries ...string) string {
	prURL := "https://github.com/example/shop/pull/" + strconv.Itoa(n)
	return "fix: " + fixwork.LoopNeedsText(carried, entries, nil, report, prURL, "example/shop#"+strconv.Itoa(n), true)
}

// callsData is the factory screen's data over magnum's registry of layout
// l, read as the screen reads it (NewMagnum), with your PRs in it.
func callsData(t *testing.T, l paths.Layout) tui.FactoryData {
	t.Helper()
	r := newScreenRig(t)
	d, err := ScreenData(r.ctx, r.reg, r.agents, screenNow, time.Time{},
		ScreenOptions{Config: r.cfg, Layout: r.layout, Magnum: NewMagnum(l, selfConfig())})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// callQuestion is the question of a call: its title, thread, link, place,
// the fixer's words and the options.
func callQuestion(title, thread string, n int, place, context string, opts []tui.CardOption) tui.CardQuestion {
	id, _ := strconv.ParseInt(thread, 10, 64)
	return tui.CardQuestion{Text: title, Thread: id, URL: "https://github.com/example/shop/pull/" + strconv.Itoa(n) + "#discussion_r" + thread,
		Place: place, Context: context, Recommended: -1, Options: opts}
}

// sameQuestions reports whether got are want, field by field.
func sameQuestions(got, want []tui.CardQuestion) bool {
	return slices.EqualFunc(got, want, func(a, b tui.CardQuestion) bool {
		return a.Text == b.Text && a.Thread == b.Thread && a.URL == b.URL && a.Place == b.Place && a.Context == b.Context &&
			a.Recommended == b.Recommended && slices.Equal(a.Options, b.Options)
	})
}

// The fixer of talkable#12230 left a design choice, (a) or (b), in its
// report only, and the screen said "attention". A PR whose fix attention
// names decision calls now has a call card in NEEDS YOU: a question per
// call in the attention's order, its thread and link, the fixer's words of
// its entry (matched by thread, not by place in the list) after its name,
// the options an author's call names, then your words and won't fix; a
// declined finding offers no options. The row's move is enter, the card's
// revision binds it to the PR's head and calls, and the chip counts each
// call as a decision.
func TestAPRWhoseFixerLeftDecisionCallsHasACallCardInNeedsYou(t *testing.T) {
	l, st := magnumLayout(t)
	head := strings.Repeat("ab", 20)
	report := reportOf(l, 9)
	writeCallReport(t, report, bothMagnums, declinedEntry, authorsEntry) // the report lists them in another order than the calls
	msg := callsMsg(report, 9, nil, authorsEntry, declinedEntry)
	fixAttention(t, st, 9, "fix", msg)
	pr := magnumPR(t, st, 9, head, nil)

	d := callsData(t, l)
	row := rowOf(t, d, "shop#9")
	if row.Group != tui.GroupNeedsYou || row.Move != "enter answers its 2 calls" || row.MoveShort != "enter calls" {
		t.Errorf("the row: %v, move %q (%q), want NEEDS YOU with enter answers its 2 calls", row.Group, row.Move, row.MoveShort)
	}
	c := d.Cards[-pr.ID].Question
	if c == nil {
		t.Fatalf("no call card: %+v", d.Cards[-pr.ID])
	}
	want := []tui.CardQuestion{
		callQuestion("magnum's P2 at app/models/merger.rb:287", authorsThread, 9, "P2 app/models/merger.rb:287", "claude-fix: "+authorsWords,
			sketchOptions),
		callQuestion("magnum's P2 at app/models/merger.rb:301", declinedThread, 9, "P2 app/models/merger.rb:301", "claude-fix: "+declinedWords,
			ownOptions),
	}
	if !sameQuestions(c.Questions, want) {
		t.Errorf("the card's questions\n%+v\nwant\n%+v", c.Questions, want)
	}
	if c.Calls == nil || *c.Calls != (tui.CardCalls{Ref: "example/shop#9", Fixer: "claude-fix"}) || c.TaskKey != "shop#9" {
		t.Errorf("the card is of %+v (%s), want example/shop#9's, by claude-fix", c.Calls, c.TaskKey)
	}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), []PRRef{{"example/shop", 9}})
	if err != nil {
		t.Fatal(err)
	}
	if v := views[PRRef{"example/shop", 9}]; c.Revision == 0 || c.Revision != callRevision(head, v.Calls) {
		t.Errorf("the card's revision %d, want the PR's head and calls' %d", c.Revision, callRevision(head, v.Calls))
	}
	if d.Cards[-pr.ID].Task.FixReport != report {
		t.Errorf("e opens %q, want the fixer's report", d.Cards[-pr.ID].Task.FixReport)
	}
	if d.Decisions != 2 {
		t.Errorf("the chip counts %d decisions, want a call each", d.Decisions)
	}
}

// factoryCallsPR makes example/shop#n a PR the factory fixes whose loop's
// end raised the fix attention why on magnum's row, as the factory's
// request does (magnum stores fixwork.AttentionMessage of it), with its
// fixer's report of entries under magnum's reviews directory where the
// factory's runtime writes it; carried are the calls the loop carries.
func factoryCallsPR(t *testing.T, l paths.Layout, st *store.Store, reg *registry.Registry, n int, carried []fixwork.FixCarry,
	entries ...string) (store.PR, string) {
	t.Helper()
	head := strings.Repeat("ab", 20)
	pr := magnumPR(t, st, n, head, nil)
	setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
	w := factoryWork(t, reg, n, registry.PRWorkHeld, 1, nil)
	report := filepath.Join(l.ReviewDir("factory-fix", "fix", int(w.ID), head), "fx-fixer.md")
	writeCallReport(t, report, bothMagnums, entries...)
	why := callsMsg(report, n, carried, entries...)
	writeWorkFile(t, l, n, fixLoopFile, fixLoop{StartedAt: time.Now().Add(-time.Hour), By: "magnum fix", Carried: carried,
		Attention: &loopAttention{Why: why, Cause: causeNeedsYou, At: time.Now().Add(-time.Minute)}})
	fixAttention(t, st, n, "fix", fixwork.AttentionMessage(why))
	return pr, report
}

// The twin for a PR the factory fixes, its owner row naming the factory:
// its calls are cards as magnum's are, by the factory's fixer. Magnum
// keeps the factory's raise as one line of 500 runes, which loses the
// second call and the report of two calls, so the card reads the raise
// from the factory's loop while it is the attention on magnum's row, and
// e opens the report (which master hid on such a PR).
func TestAFactoryFixedPRsCallsAreCardsAsMagnumsAre(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	pr, report := factoryCallsPR(t, l, st, reg, 10, nil, authorsEntry, declinedEntry)
	if got := store.Deref(mustPR(t, st, pr.ID).LastError); attention.FixReport(got) != "" || len([]rune(got)) > 500 {
		t.Fatalf("magnum's row keeps %d runes naming the report %q, want the clipped raise", len([]rune(got)), attention.FixReport(got))
	}
	d := callsData(t, l)
	row := rowOf(t, d, "shop#10")
	if row.Group != tui.GroupNeedsYou || row.Move != "enter answers its 2 calls" {
		t.Errorf("the row: %v, move %q, want NEEDS YOU with enter answers its 2 calls", row.Group, row.Move)
	}
	c := d.Cards[-pr.ID].Question
	if c == nil {
		t.Fatalf("no call card: %+v", d.Cards[-pr.ID])
	}
	want := []tui.CardQuestion{
		callQuestion("magnum's P2 at app/models/merger.rb:287", authorsThread, 10, "P2 app/models/merger.rb:287", "fx-fixer: "+authorsWords,
			sketchOptions),
		callQuestion("magnum's P2 at app/models/merger.rb:301", declinedThread, 10, "P2 app/models/merger.rb:301", "fx-fixer: "+declinedWords,
			ownOptions),
	}
	if !sameQuestions(c.Questions, want) || c.Calls == nil || *c.Calls != (tui.CardCalls{Ref: "example/shop#10", Fixer: "fx-fixer"}) {
		t.Errorf("the card's questions\n%+v\nwant\n%+v (of %+v)", c.Questions, want, c.Calls)
	}
	if got := d.Cards[-pr.ID].Task.FixReport; got != report {
		t.Errorf("e opens %q, want the factory's fixer's report %q", got, report)
	}
}

// mustPR is magnum's row of PR id in st.
func mustPR(t *testing.T, st *store.Store, id int64) store.PR {
	t.Helper()
	pr, err := st.PRByID(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

// The factory's raise gives the cards only while it is the attention on
// magnum's row: one lifted, or one magnum refused (it kept its own), gives
// way to the row's last_error, as for magnum's PRs (there the clipped
// raise, which names no report: no card); and so does one whose message is
// not the row's any more (the row's own call is the card, with no time:
// the raise's is not its).
func TestAFactoryRaiseThatNoLongerStandsIsNotTheCards(t *testing.T) {
	for _, tc := range []struct {
		name      string
		edit      func(*loopAttention)
		own, card bool // the row's attention is its own one call; a card of it
	}{
		{"lifted", func(a *loopAttention) { a.Lifted = time.Now() }, false, false},
		{"refused", func(a *loopAttention) { a.Refused = "magnum keeps its own attention" }, false, false},
		{"another on the row", func(*loopAttention) {}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, st := magnumLayout(t)
			reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
			pr, report := factoryCallsPR(t, l, st, reg, 14, nil, authorsEntry, declinedEntry)
			a := &loopAttention{Why: callsMsg(report, 14, nil, authorsEntry, declinedEntry), Cause: causeNeedsYou, At: time.Now().Add(-time.Minute)}
			tc.edit(a)
			writeWorkFile(t, l, 14, fixLoopFile, fixLoop{StartedAt: time.Now().Add(-time.Hour), Attention: a})
			if tc.own {
				if err := st.UpdatePR(t.Context(), pr.ID, func(u *store.PRUpdate) { u.Set("last_error", callsMsg(report, 14, nil, declinedEntry)) }); err != nil {
					t.Fatal(err)
				}
			}
			c := callsData(t, l).Cards[-pr.ID].Question
			switch {
			case !tc.card && c != nil:
				t.Fatalf("a call card %+v from a raise that no longer stands", c)
			case tc.card && (c == nil || len(c.Questions) != 1 || c.Questions[0].Thread != 4322458400):
				t.Fatalf("the card %+v, want the row's one call", c)
			case tc.card && !c.Asked.IsZero():
				t.Errorf("the card says its call was left at %v, the time of a raise that is not its", c.Asked)
			}
		})
	}
}

// A call card's "left <ago>" is when the fixer left the newest of its
// calls, never when magnum's row of the PR last changed, which any poll
// moves (a call an hour old said "left 2m ago"). On magnum's PR it is
// magnum's record of when the fixer made each call (pr.<id>.fix_calls), a
// thread the card does not ask left out; on a PR the factory fixes, the
// factory's raise of them (its loop's attention), not magnum's record from
// before the flip. With neither, the card says no time.
func TestACallCardSaysWhenItsCallsWereLeftNotWhenThePRRowChanged(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	older, newer, notACall, beforeFlip, raised := now.Add(-3*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour),
		now.Add(-90*time.Minute), now.Add(-150*time.Minute)
	callTimes := func(t *testing.T, st *store.Store, pr store.PR, times map[string]time.Time) {
		t.Helper()
		setKV(t, st, "pr."+strconv.FormatInt(pr.ID, 10)+".fix_calls", times) // as magnum's engine writes it
	}
	polled := func(t *testing.T, st *store.Store, pr store.PR) { // a poll moves the row after the calls
		t.Helper()
		if err := st.UpdatePR(t.Context(), pr.ID, func(u *store.PRUpdate) { u.Set("activity_at", time.Now()) }); err != nil {
			t.Fatal(err)
		}
		if at := mustPR(t, st, pr.ID).UpdatedAt; !at.After(notACall) {
			t.Fatalf("the row changed at %v, want after the calls", at)
		}
	}
	asked := func(t *testing.T, l paths.Layout, pr store.PR) time.Time {
		t.Helper()
		c := callsData(t, l).Cards[-pr.ID].Question
		if c == nil || len(c.Questions) != 2 {
			t.Fatalf("the call card %+v, want two calls", c)
		}
		return c.Asked
	}

	t.Run("magnum's", func(t *testing.T) {
		l, st := magnumLayout(t)
		report := reportOf(l, 9)
		writeCallReport(t, report, bothMagnums, authorsEntry, declinedEntry)
		fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, authorsEntry, declinedEntry))
		pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)
		callTimes(t, st, pr, map[string]time.Time{authorsThread: older, declinedThread: newer, "4322458999": notACall})
		polled(t, st, pr)
		if got := asked(t, l, pr); !got.Equal(newer) {
			t.Errorf("the card says its calls were left at %v, want the newest call's %v", got, newer)
		}
	})
	t.Run("magnum's with no record of its calls", func(t *testing.T) {
		l, st := magnumLayout(t)
		report := reportOf(l, 9)
		writeCallReport(t, report, bothMagnums, authorsEntry, declinedEntry)
		fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, authorsEntry, declinedEntry))
		pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)
		polled(t, st, pr)
		if got := asked(t, l, pr); !got.IsZero() {
			t.Errorf("the card says its calls were left at %v, want no time", got)
		}
	})
	t.Run("the factory's", func(t *testing.T) {
		l, st := magnumLayout(t)
		reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
		pr, report := factoryCallsPR(t, l, st, reg, 10, nil, authorsEntry, declinedEntry)
		writeWorkFile(t, l, 10, fixLoopFile, fixLoop{StartedAt: raised.Add(-time.Hour), By: "magnum fix",
			Attention: &loopAttention{Why: callsMsg(report, 10, nil, authorsEntry, declinedEntry), Cause: causeNeedsYou, At: raised}})
		callTimes(t, st, pr, map[string]time.Time{authorsThread: beforeFlip})
		polled(t, st, pr)
		if got := asked(t, l, pr); !got.Equal(raised) {
			t.Errorf("the card says its calls were left at %v, want the factory's raise %v", got, raised)
		}
	})
}

// A carried call (one an earlier cycle of the loop left, which its last
// report does not list) takes the fixer's words from the entry the
// factory's loop carries; on magnum's PR, and wherever no entry names its
// thread, the card has no words of the fixer's and no options: your words
// and won't fix, its title, and e opens the last report.
func TestACarriedCallTakesItsWordsFromTheLoopsRecord(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	// An earlier cycle's report, whose threads file places its call; the
	// card reads none of it, only the loop's record of its entry.
	earlier := filepath.Join(t.TempDir(), "cycle-1", "fx-fixer.md")
	writeCallReport(t, earlier, bothMagnums, "4322458999 P3 app/b.rb:1: not fixed. no entry of the call")
	carried := []fixwork.FixCarry{{Report: earlier, NeedsYou: []string{authorsEntry}}}
	pr, report := factoryCallsPR(t, l, st, reg, 12, carried, declinedEntry)
	d := callsData(t, l)
	c := d.Cards[-pr.ID].Question
	if c == nil || len(c.Questions) != 2 {
		t.Fatalf("the factory's card: %+v, want the carried call and the last cycle's", c)
	}
	if q := c.Questions[0]; q.Context != "fx-fixer: "+authorsWords || !slices.Equal(q.Options, sketchOptions) {
		t.Errorf("the carried call: context %q, options %+v, want its carried words and options", q.Context, q.Options)
	}
	if d.Cards[-pr.ID].Task.FixReport != report {
		t.Errorf("e opens %q, want the last report", d.Cards[-pr.ID].Task.FixReport)
	}

	l2, st2 := magnumLayout(t)
	report2 := reportOf(l2, 13)
	writeCallReport(t, report2, bothMagnums, declinedEntry)
	fixAttention(t, st2, 13, "fix", callsMsg(report2, 13, carried, declinedEntry))
	pr2 := magnumPR(t, st2, 13, strings.Repeat("ab", 20), nil)
	d2 := callsData(t, l2)
	c2 := d2.Cards[-pr2.ID].Question
	if c2 == nil || len(c2.Questions) != 2 {
		t.Fatalf("magnum's card: %+v, want both calls", c2)
	}
	if q := c2.Questions[0]; q.Text != "magnum's P2 at app/models/merger.rb:287" || q.Context != "" || !slices.Equal(q.Options, ownOptions) {
		t.Errorf("magnum's call with no entry: %+v, want its title, no words, your words and won't fix", q)
	}
	if d2.Cards[-pr2.ID].Task.FixReport != report2 {
		t.Errorf("e opens %q, want the last report", d2.Cards[-pr2.ID].Task.FixReport)
	}
}

// The design's sketch: the card offers the fixer's two lettered options as
// their labels, then your own answer, then won't fix, which takes your
// reason after "Won't fix: ".
func TestACallCardOffersTheFixersLetteredOptionsThenYourWordsAndWontFix(t *testing.T) {
	words, opts := callWords(authorsEntry)
	if words != authorsWords {
		t.Errorf("the fixer's words %q, want its entry after its place", words)
	}
	st := PRState{Ref: PRRef{"example/shop", 9}, Head: prHead, Calls: []FixerCall{{Thread: 4322458360, Place: "app/models/merger.rb:287",
		Priority: "P2", Magnums: true, Title: "Colliding records publish another record's settings", Words: words, Options: opts}}}
	c := callCard(st, "claude-fix")
	if c == nil || len(c.Questions) != 1 || !slices.Equal(c.Questions[0].Options, sketchOptions) {
		t.Fatalf("the card %+v, want the sketch's options %+v", c, sketchOptions)
	}
	if q := c.Questions[0]; q.Text != "Colliding records publish another record's settings" || q.Context != "claude-fix: "+authorsWords {
		t.Errorf("the question %q, context %q", q.Text, q.Context)
	}
}

// The options are the fixer's words read as data: markers in order with
// no gap, each at the start or after a space, two to seven of them; an
// option runs to the next marker without the words that join it, the last
// to its first ". " or "?", each cut at 200 runes. Anything else offers
// none, never a wrong one.
func TestACallsOptionsAreReadOnlyFromTwoOrMoreMarkersInOrder(t *testing.T) {
	long := strings.Repeat("x", 300)
	letters := func(n int) string {
		var parts []string
		for i := range n {
			parts = append(parts, "("+string(rune('a'+i))+") option "+strconv.Itoa(i+1))
		}
		return strings.Join(parts, ", ") + "?"
	}
	for _, tc := range []struct {
		name, words string
		want        []string
	}{
		{"one marker", "(a) keep it as it is?", nil},
		{"a gap", "(a) keep it, or (c) drop it?", nil},
		{"out of order", "(b) drop it, or (a) keep it?", nil},
		{"not after a space", "f(a) keep it, or f(b) drop it?", nil},
		{"right after the last marker", "(a)(b) keep it?", nil},
		{"no first marker", "(b) keep it, or (c) drop it?", nil},
		{"lettered", "(a) keep it, or (b) drop it. The fixer leans to (a).", []string{"(a) keep it", "(b) drop it"}},
		{"numbered", "(1) keep the old rate; (2) round half up, and (3) round down. The ticket says nothing",
			[]string{"(1) keep the old rate", "(2) round half up", "(3) round down"}},
		{"seven markers", letters(7), []string{"(a) option 1", "(b) option 2", "(c) option 3", "(d) option 4", "(e) option 5", "(f) option 6",
			"(g) option 7"}},
		{"eight markers", letters(8), nil},
		{"a trailing question", "(a) decide it as a whole, or (b) keep the fields? Either way the import changes", []string{
			"(a) decide it as a whole", "(b) keep the fields"}},
		{"a stop that ends the words", "(a) keep it; (b) drop it.", []string{"(a) keep it", "(b) drop it"}},
		{"a 300-rune option", "(a) " + long + ", or (b) drop it?", []string{"(a) " + strings.Repeat("x", 195) + "…", "(b) drop it"}},
	} {
		if got := callOptions(tc.words); !slices.Equal(got, tc.want) {
			t.Errorf("%s: options %q, want %q", tc.name, got, tc.want)
		}
	}
	// Only an author's call names choices: a declined finding's reason with
	// markers is the fixer's case for its decline.
	if _, opts := callWords(declinedEntry); opts != nil {
		t.Errorf("a declined finding offers %q, want none", opts)
	}
	if _, opts := callWords(authorsThread + " P2 app/a.rb:1: not fixed. it needs (a) a migration and (b) a new API"); opts != nil {
		t.Errorf("an entry without the author's call offers %q, want none", opts)
	}
}

// The options come from the one sentence that names them, from its first
// (a) or (1) to the first "?" or ". " after it, whichever comes first: a
// marker in it that is not the next one (a gap, one out of order) gives
// none, never an option that folds another in, and a marker after it is
// not read, in a later question too; options in sentences of their own
// give none. An option you pick is posted as your reply word for word.
func TestACallsOptionsComeFromTheOneSentenceThatNamesThem(t *testing.T) {
	for _, tc := range []struct {
		name, words string
		want        []string
	}{
		{"a gap", "(a) keep the rename, or (b) drop it, or (d) ask the owner?", nil},
		{"a marker out of order", "(a) keep the rename, or (c) ask the owner, or (b) drop it?", nil},
		{"a marker in a later sentence", "(a) keep the rename, or (b) drop it. Then (c) the docs change too.",
			[]string{"(a) keep the rename", "(b) drop it"}},
		{"a marker after the question", "(a) keep the rename, or (b) drop it? (c) is no option", []string{"(a) keep the rename", "(b) drop it"}},
		{"a marker in a later question", "(a) keep the rename, or (b) drop it. Then (c) the docs change too?",
			[]string{"(a) keep the rename", "(b) drop it"}},
		{"options in sentences of their own", "(a) X. (b) Y. Which?", nil},
	} {
		if got := callOptions(tc.words); !slices.Equal(got, tc.want) {
			t.Errorf("%s: options %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Only the decision calls of an attention are cards: a fixed call, a
// resolution and a conflict beside one decision stay in WAITING FOR, since
// --decide answers no thread without an open call.
func TestOnlyTheDecisionCallsOfAnAttentionAreCards(t *testing.T) {
	url := "https://github.com/example/shop/pull/9"
	calls := []attention.FixCall{
		attention.FixedCall("4100", url+"#discussion_r4100", "c0c0c0c0", true),
		attention.ResolveCall("4200", url+"#discussion_r4200"),
		attention.ConflictCall([]string{"db/schema.rb"}, url),
		attention.AuthorsCall(authorsThread, url+"#discussion_r"+authorsThread, "P2", "app/models/merger.rb:287", "shop#9", true),
	}
	msg := "fix: " + attention.FixCallsText(calls, "", "/reviews/example/shop/9/abab/claude-fix.md")
	got := fixerCalls(msg, []string{authorsEntry}, nil)
	if len(got) != 1 || got[0].Thread != 4322458360 || got[0].Words != authorsWords || !got[0].Magnums || got[0].Priority != "P2" ||
		got[0].Place != "app/models/merger.rb:287" {
		t.Fatalf("the calls %+v, want the decision alone", got)
	}
}

// A call's question is the title of magnum's finding at its path, line and
// priority, the newest round's (a rejected finding is none); a call in
// another reviewer's thread, or one magnum has no finding of, says whose
// thread and where.
func TestACallCardTakesTheTitleOfMagnumsFinding(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	head := strings.Repeat("ab", 20)
	pr := magnumPR(t, st, 9, head, nil)
	at := time.Now().Add(-3 * time.Hour)
	for round, f := range []store.Finding{
		{FindingID: "F1", Title: "An older title", Severity: "P2", Path: "app/models/merger.rb", Line: 287, Verdict: store.FindingPosted},
		{FindingID: "F1", Title: "Colliding records publish another record's settings", Severity: "P2", Path: "app/models/merger.rb", Line: 287,
			Verdict: store.FindingPosted},
		{FindingID: "F1", Title: "A rejected one", Severity: "P2", Path: "app/models/merger.rb", Line: 287, Verdict: store.FindingRejected},
	} {
		run := roundRun(t, st, pr, round+1, store.RoleJudge, head, int64(500+round), at.Add(time.Duration(round)*time.Hour))
		if err := st.RecordFindings(ctx, run.ID, pr.ID, round+1, []store.Finding{f}); err != nil {
			t.Fatal(err)
		}
	}
	report := reportOf(l, 9)
	third := "4322458500 P1 app/a.rb:3: not fixed. no rate is safe here"
	writeCallReport(t, report, map[int64]string{4322458360: "app/models/merger.rb:287", 4322458500: "app/a.rb:3"}, authorsEntry, declinedEntry, third)
	writeReport(t, filepath.Join(filepath.Dir(report), fixwork.ExternalFile), `{"threads":[{"comment_id":4322458400}]}`)
	fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, authorsEntry, declinedEntry, third))
	views, err := NewMagnum(l, selfConfig()).PRStates(ctx, []PRRef{{"example/shop", 9}})
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, c := range views[PRRef{"example/shop", 9}].Calls {
		titles = append(titles, c.Title)
	}
	want := []string{"Colliding records publish another record's settings", "another reviewer's thread at app/models/merger.rb:301",
		"magnum's P1 at app/a.rb:3"}
	if !slices.Equal(titles, want) {
		t.Errorf("the titles %q, want %q", titles, want)
	}
}

// A call's question is the title of magnum's finding of the call's own
// priority: a newer finding of another priority at the same path and line
// is another finding, and its title is never the call's.
func TestACallTakesTheTitleOfMagnumsFindingOfItsOwnPriority(t *testing.T) {
	_, st := magnumLayout(t)
	head := strings.Repeat("ab", 20)
	pr := magnumPR(t, st, 9, head, nil)
	at := time.Now().Add(-3 * time.Hour)
	for round, f := range []store.Finding{
		{FindingID: "F1", Title: "Colliding records publish another record's settings", Severity: "P2", Path: "app/models/merger.rb", Line: 287,
			Verdict: store.FindingPosted},
		{FindingID: "F2", Title: "The merger's log line is long", Severity: "P3", Path: "app/models/merger.rb", Line: 287,
			Verdict: store.FindingPosted},
	} {
		run := roundRun(t, st, pr, round+1, store.RoleJudge, head, int64(600+round), at.Add(time.Duration(round)*time.Hour))
		if err := st.RecordFindings(t.Context(), run.ID, pr.ID, round+1, []store.Finding{f}); err != nil {
			t.Fatal(err)
		}
	}
	calls := []FixerCall{{Thread: 4322458360, Magnums: true, Priority: "P2", Place: "app/models/merger.rb:287"}}
	callTitles(t.Context(), st, pr.ID, calls)
	if want := "Colliding records publish another record's settings"; calls[0].Title != want {
		t.Errorf("the P2 call's title %q, want the P2 finding's %q", calls[0].Title, want)
	}
}

// A call that two earlier cycles of the factory's loop carry, neither
// last report naming it, takes the fixer's words of the newest cycle that
// names its thread, as the loop's end names a call by its newest entry
// (fixwork.LoopCalls): its options are the newest cycle's, never the
// older cycle's that the fixer since put otherwise.
func TestACallTwoCyclesCarryTakesTheNewestCyclesWords(t *testing.T) {
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	older := authorsThread + " P2 app/models/merger.rb:287: not fixed. The author's call: (a) keep the rename, or (b) drop it?"
	cycle := func(n int, entry string) fixwork.FixCarry {
		report := filepath.Join(t.TempDir(), "cycle-"+strconv.Itoa(n), "fx-fixer.md")
		writeCallReport(t, report, bothMagnums, entry)
		return fixwork.FixCarry{Report: report, NeedsYou: []string{entry}}
	}
	carried := []fixwork.FixCarry{cycle(1, older), cycle(2, authorsEntry)}
	pr, _ := factoryCallsPR(t, l, st, reg, 16, carried, declinedEntry)
	c := callsData(t, l).Cards[-pr.ID].Question
	if c == nil {
		t.Fatal("no call card")
	}
	i := slices.IndexFunc(c.Questions, func(q tui.CardQuestion) bool { return q.Thread == 4322458360 })
	if i < 0 {
		t.Fatalf("no question of the carried call: %+v", c.Questions)
	}
	if q := c.Questions[i]; q.Context != "fx-fixer: "+authorsWords || !slices.Equal(q.Options, sketchOptions) {
		t.Errorf("the carried call: context %q, options %+v; want the newest cycle's words and options", q.Context, q.Options)
	}
}

// A PR the factory fixes whose factory registry cannot be read keeps its
// fixer's report and its calls, read from magnum's row (its last_error,
// as for magnum's own PRs): e's report and the card, as master gave the
// report there; it only loses the factory's raise as their source (and
// with it their time).
func TestAFactoryFixedPRWithAnUnreadableFactoryKeepsItsReportAndCalls(t *testing.T) {
	l, st := magnumLayout(t)
	writeReport(t, l.FactoryDB(), "not a database")
	pr := magnumPR(t, st, 15, strings.Repeat("ab", 20), nil)
	setKV(t, st, fixwork.KVPRFixOwner(pr.ID), fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Hour)})
	report := reportOf(l, 15)
	writeCallReport(t, report, bothMagnums, declinedEntry)
	fixAttention(t, st, 15, "fix", fixwork.AttentionMessage(callsMsg(report, 15, nil, declinedEntry)))
	if got := attention.FixReport(store.Deref(mustPR(t, st, pr.ID).LastError)); got != report {
		t.Fatalf("magnum's row names the report %q, want %q", got, report)
	}
	views, err := NewMagnum(l, selfConfig()).PRStates(t.Context(), []PRRef{{"example/shop", 15}})
	if err != nil {
		t.Fatal(err)
	}
	v := views[PRRef{"example/shop", 15}]
	if !strings.HasPrefix(v.FixUnread, "the factory fixes this PR, and its fix loop cannot be read (") {
		t.Fatalf("the factory's loop reads (%q), want it unread", v.FixUnread)
	}
	if v.FixReport != report || len(v.Calls) != 1 || v.Calls[0].Thread != 4322458400 || v.Calls[0].Words != declinedWords ||
		!v.Calls[0].At.IsZero() {
		t.Errorf("the PR's report %q and calls %+v, want %q and its one call from magnum's row, with no time", v.FixReport, v.Calls, report)
	}
}

// A PR where magnum stopped arguing, with the fix you asked for waiting in
// line, waits on magnum's fixer as one that needs attention does (S6), in
// WAITS ON OTHERS: your own PR's row and a published task's.
func TestAStalematePRWhoseFixWaitsInLineWaitsOnTheFixer(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	stalemate := func(v *PRState) {
		v.OpenWatch, v.ReviewedSHA, v.Stalemate, v.FixHeld = false, prHead, true, "after the restart"
	}
	r.own(95, 4705, stalemate)
	r.publishedTask("PR-12370", 4570)
	r.pr(4570, stalemate)
	d := r.data(time.Time{})
	rows := prRows(d)
	i := slices.IndexFunc(rows, func(row tui.FactoryRow) bool { return row.ID == -95 })
	if i < 0 {
		t.Fatalf("no row of your PR #4705 in %+v", rows)
	}
	for _, tc := range []struct {
		row tui.FactoryRow
		n   int
	}{{rows[i], 4705}, {rowOf(t, d, "PR-12370"), 4570}} {
		want := "magnum's fixer takes #" + strconv.Itoa(tc.n) + " after the restart"
		if tc.row.Group != tui.GroupWaits || len(tc.row.WaitsOn) != 1 || tc.row.WaitsOn[0].Who != waitMagnum || tc.row.WaitsOn[0].What != want {
			t.Errorf("#%d: %v %+v, want WAITS ON OTHERS on magnum: %s", tc.n, tc.row.Group, tc.row.WaitsOn, want)
		}
	}
}

// The fixer's words are the PR's data: its control characters are spaces,
// token-shaped text is masked, and the card keeps 1200 runes of them.
func TestTheFixersWordsOnACallCardAreCleanedAndCut(t *testing.T) {
	token := "ghp_" + strings.Repeat("A", 36)
	words, _ := callWords(authorsThread + " P2 app/a.rb:1: not fixed. keep\x1b]52;c;cm0gLXJmIH4=\x07 it with " + token)
	if want := "not fixed. keep ]52;c;cm0gLXJmIH4=  it with <redacted>"; words != want {
		t.Errorf("the words %q, want %q", words, want)
	}
	words, _ = callWords(authorsThread + " P2 app/a.rb:1: not fixed. " + strings.Repeat("y", 1300))
	if n := len([]rune(words)); n != 1200 || !strings.HasSuffix(words, "…") {
		t.Errorf("the words keep %d runes, want 1200 with the cut marked", n)
	}
}

// A PR whose fix waits in line, the one you asked for (your replies'
// too), waits on the fixer, not on you: magnum's fix held for its restart,
// and the factory's first cycle in line at its next tick (it queues the
// fix as it posts your replies). Both are in WAITS ON OTHERS, with no call
// card and no decision on the chip, though their attention still names
// the calls.
func TestAPRWhoseFixWaitsInLineWaitsOnTheFixerNotOnYou(t *testing.T) {
	l, st := magnumLayout(t)
	report := reportOf(l, 9)
	writeCallReport(t, report, bothMagnums, authorsEntry)
	fixAttention(t, st, 9, "fix", callsMsg(report, 9, nil, authorsEntry))
	pr := magnumPR(t, st, 9, strings.Repeat("ab", 20), nil)
	setKV(t, st, engine.KVPRFixHeld(pr.ID), `{"at":"2026-11-17T08:00:00Z","head":"abababa","by":"magnum fix","why":"drain"}`)

	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	owned, _ := factoryCallsPR(t, l, st, reg, 11, nil, authorsEntry)
	factoryWork(t, reg, 11, registry.PRWorkQueued, 1, nil)

	d := callsData(t, l)
	for key, want := range map[string]string{"shop#9": "magnum's fixer takes #9 after the restart",
		"shop#11": "magnum's fixer takes #11 at the factory's next tick"} {
		row := rowOf(t, d, key)
		if row.Group != tui.GroupWaits || len(row.WaitsOn) != 1 || row.WaitsOn[0].Who != waitMagnum || row.WaitsOn[0].What != want {
			t.Errorf("%s: %v %+v, want WAITS ON OTHERS on magnum: %s", key, row.Group, row.WaitsOn, want)
		}
	}
	for _, id := range []int64{pr.ID, owned.ID} {
		if c := d.Cards[-id].Question; c != nil {
			t.Errorf("PR %d has a call card while its fix waits in line: %+v", id, c)
		}
	}
	if d.Decisions != 0 {
		t.Errorf("the chip counts %d decisions, want none", d.Decisions)
	}
	// The card's own guards: a fix at work or in line builds none.
	st0 := PRState{Ref: PRRef{"example/shop", 9}, State: store.PRNeedsAttention, FixReport: report,
		Calls: []FixerCall{{Thread: 4322458360, Place: "app/a.rb:1"}}}
	if w := fixerWait(st0, prWait{}); w.calls == nil {
		t.Fatal("no card for a PR the fixer left a call on")
	}
	for name, edit := range map[string]func(*PRState){"fixing": func(v *PRState) { v.Fixing = true },
		"held": func(v *PRState) { v.FixHeld = "after the restart" }} {
		v := st0
		edit(&v)
		if w := fixerWait(v, prWait{}); w.calls != nil || w.move != "" {
			t.Errorf("%s: a call card %+v (move %q), want none", name, w.calls, w.move)
		}
	}
}

// The status comment of a published PR whose fix waits in line says the
// same: it waits on Magnum, and its fix loop is running, never left to the
// operator beside it, for magnum's held fix and the factory's queued one.
func TestTheStatusOfAPublishedPRWhoseFixWaitsInLineIsMagnums(t *testing.T) {
	c := clockOf(nil, screenNow)
	task := registry.Task{State: registry.TaskPublished}
	for name, fix := range map[string]FixRecord{"magnum's": {Loops: 1, LeftToYou: true, Cycle: 1},
		"the factory's": {Owned: true, Loops: 1, LeftToYou: true, Cycle: 1}} {
		st := PRState{Ref: PRRef{"example/shop", 9}, Found: true, DaemonUp: true, Watched: true, GHState: store.GHOpen, Head: prHead,
			State: store.PRNeedsAttention, Attention: "fix", AttentionMsg: "fix: decide 1 finding", FixHeld: "after the restart"}
		if now := nowOf(task, st, c); now.Who != prstatus.WhoMagnum {
			t.Errorf("%s: the PR waits on %s, want magnum", name, now.Who)
		}
		if fl := fixLoopOf(st, fix); fl.State != prstatus.FixRunning {
			t.Errorf("%s: the fix loop is %s, want running", name, fl.State)
		}
	}
}

// A published task's PR whose fixer left calls has its call card in the
// task's slot of questions, named by the task's key; the task's own
// questions win the slot, its move and the chip.
func TestAPublishedTasksPRCallsAreItsCardAndItsOwnQuestionsComeFirst(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	task := r.publishedTask("PR-12360", 4560)
	r.pr(4560, func(v *PRState) {
		v.OpenWatch, v.State, v.Attention, v.AttentionMsg = false, store.PRNeedsAttention, "fix", "fix: decide 1 finding"
		v.Title, v.FixReport = "Merge records", fixerReportPath
		v.Calls = []FixerCall{{Thread: 4322458360, Place: "app/models/merger.rb:287", Priority: "P2", Magnums: true, Title: "Colliding records"}}
	})
	d := r.data(time.Time{})
	c := d.Cards[task.ID].Question
	if c == nil || c.Calls == nil || c.TaskKey != "PR-12360" || c.Title != "Merge records" || c.Calls.Ref != "example/talkable#4560" ||
		len(c.Questions) != 1 || c.Questions[0].Text != "Colliding records" {
		t.Fatalf("the task's card of questions %+v, want its PR's call card", c)
	}
	if row := rowOf(t, d, "PR-12360"); row.Move != "enter answers its call" || row.MoveShort != "enter call" || d.Decisions != 1 {
		t.Errorf("the row's move %q (%q), %d decisions; want enter answers its call, 1", row.Move, row.MoveShort, d.Decisions)
	}

	r.questions(task, registry.Question{Text: "Which rounding?", Options: []registry.Option{{Label: "Up"}, {Label: "Down"}},
		Recommended: 0, State: registry.QuestionOpen})
	d = r.data(time.Time{})
	if c := d.Cards[task.ID].Question; c == nil || c.Calls != nil || len(c.Questions) != 1 || c.Questions[0].Text != "Which rounding?" {
		t.Fatalf("the card of questions %+v, want the task's own", c)
	}
	if row := rowOf(t, d, "PR-12360"); row.Move != "answer 1 question" || d.Decisions != 1 {
		t.Errorf("the row's move %q, %d decisions; want its question's", row.Move, d.Decisions)
	}
}

// The chip counts a call card's calls as decisions, as it counts a task's
// questions: your PR's two and a published task's three.
func TestTheChipCountsEachCallAsADecision(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	calls := func(n int) func(*PRState) {
		return func(v *PRState) {
			v.OpenWatch, v.State, v.Attention, v.AttentionMsg = false, store.PRNeedsAttention, "fix", "fix: decide"
			v.FixReport = fixerReportPath
			for i := range n {
				v.Calls = append(v.Calls, FixerCall{Thread: int64(4100 + i), Place: "app/a.rb:" + strconv.Itoa(i+1)})
			}
		}
	}
	r.own(81, 4611, calls(2))
	r.publishedTask("PR-12360", 4560)
	r.pr(4560, calls(3))
	if d := r.data(time.Time{}); d.Decisions != 5 {
		t.Errorf("the chip counts %d decisions, want 5", d.Decisions)
	}
}

// The card's revision binds a reply to what the card asked: the PR's head,
// the calls' threads, and their options (a new parse on the same head and
// threads drops a picked option).
func TestACallCardsRevisionFollowsTheHeadTheThreadsAndTheOptions(t *testing.T) {
	calls := []FixerCall{{Thread: 4322458360, Options: []string{"(a) keep", "(b) drop"}}, {Thread: 4322458400}}
	base := callRevision(prHead, calls)
	if callRevision(prHead, []FixerCall{calls[1], calls[0]}) != base {
		t.Error("the revision follows the calls' order")
	}
	moved := callRevision(strings.Repeat("cd", 20), calls)
	other := callRevision(prHead, calls[:1])
	relabelled := slices.Clone(calls)
	relabelled[0].Options = []string{"(a) keep it", "(b) drop"}
	for name, rev := range map[string]int{"another head": moved, "another call": other, "new labels": callRevision(prHead, relabelled)} {
		if rev == base {
			t.Errorf("%s: the same revision %d", name, rev)
		}
	}
}
