package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// The call card's two drawings: a call whose fixer wrote its parts
// (CardQuestion.Detail) and a call drawn from the fixer's words alone. The
// calls are invented: a merchant and a staff member as the fixer's skill
// names them (Alice, Bob), never a real PR's words.

// partsOptionWords are the fixer's words of the parts call's two options.
var partsOptionWords = []string{"(a) round each line, then sum the lines", "(b) sum the lines, then round once"}

// fixturePartsCall is an author's call whose fixer wrote its parts: two
// options, the second its pick.
func fixturePartsCall() CardQuestion {
	d := &CallDetail{Question: "Should a split discount round each line or the total?",
		Contrast: []CallLine{{"today", "each line rounds on its own, so three lines can lose a cent"},
			{"the clash", "receipts show the line amounts, the ledger keeps the total"}},
		People: []CallLine{{"Alice", "a merchant"}, {"Bob", "on staff"}},
		Options: []CallDetailOption{
			{Title: "Round each line, then sum", Size: "S", Specs: 1,
				Means:  []string{"Alice's receipt lines add up to the total she sees", "Bob's ledger can differ from the charge by a cent"},
				Effect: "receipts stay exact line by line; the ledger total moves by up to a cent",
				Files:  []string{"app/models/discount.rb:142 :158", "spec/models/discount_spec.rb:40"}},
			{Title: "Sum the lines, then round once", Size: "M", Specs: 2,
				Means:  []string{"Alice's line amounts can differ from her total by a cent", "Bob's ledger matches the charge exactly"},
				Effect: "the charge and the ledger agree; a receipt line can show a cent off",
				Files:  []string{"app/models/discount.rb:142", "app/views/receipts/_lines.html.erb:12", "spec/models/discount_spec.rb:40 :77"}},
		},
		Pick: 2, PickWhy: "the charge is what the bank sees, and option 2 keeps it equal to the ledger",
		WhyYou: []string{"it changes what merchants see on their receipts", "option 1 and option 2 both pass the specs"}}
	q := CardQuestion{Text: "Rounding drops a cent on split discounts", Thread: 5100, Place: "P2 app/models/discount.rb:142",
		URL: "https://github.com/example/talkable/pull/4602#discussion_r5100", Recommended: -1, Detail: d,
		Context: "claude-fix: not fixed. The author's call: " + partsOptionWords[0] + ", or " + partsOptionWords[1] +
			"? No default taken: the choice changes what merchants see on receipts."}
	for i, o := range d.Options {
		q.Options = append(q.Options, CardOption{Label: o.Title, Send: o.Title + ": " + partsOptionWords[i]})
	}
	q.Options = append(q.Options, callOwnOptions...)
	return q
}

// wordsLong is the words call's first option: past the 200 runes the
// fixer's options were once cut at.
const wordsLong = "(a) keep one code per campaign: store the code on the campaign row, drop the per-offer copy " +
	"(`offers.code`), backfill it from the newest offer, and point the export at the campaign " +
	"(`app/exports/coupons.rb:61`) so a merchant's file keeps one column"

// fixtureWordsCall is an author's call drawn from its words: a long option
// with steps, a short one, and the fixer's reasons after them.
func fixtureWordsCall() CardQuestion {
	opts := []string{wordsLong, "(b) keep a code per offer and show the campaign's in the export header"}
	return CardQuestion{Text: "Coupon codes repeat across offers", Thread: 5200, Place: "P1 app/models/offer.rb:88",
		URL: "https://github.com/example/talkable/pull/4602#discussion_r5200", Recommended: -1,
		Context: "claude-fix: not fixed. The author's call: " + opts[0] + ", or " + opts[1] + ". No default taken: " +
			"option (a) needs a backfill on every store. The export's column order is the merchants' contract, " +
			"and option (b) keeps it.",
		Options: append([]CardOption{{Label: opts[0]}, {Label: opts[1]}}, callOwnOptions...)}
}

// callCardWith is #4602's call card with the calls qs.
func callCardWith(qs ...CardQuestion) QuestionCard {
	c := fixtureCallCard()
	c.Questions = qs
	return c
}

// joinedWords are frame's words with its lines' breaks and margins gone: a
// text wrapped over lines reads whole in them.
func joinedWords(frame string) string { return strings.Join(strings.Fields(frame), " ") }

// The card reads an author's call in the fixer's words whatever its
// apostrophe, typed or typographic ("The author’s call", U+2019, as a fixer
// may write it): it lays out the options either way.
func TestACallReadsTheAuthorsCallInEitherApostrophe(t *testing.T) {
	for _, words := range []string{"The author's call", "The author’s call"} {
		q := CardQuestion{Context: "claude-fix: not fixed. " + words + ": " + partsOptionWords[0] + ", or " + partsOptionWords[1] + ".",
			Options: []CardOption{{Label: partsOptionWords[0]}, {Label: partsOptionWords[1]}}}
		if r := readCall("claude-fix", q); !r.authors || r.status != "not fixed" {
			t.Errorf("%s: read %+v, want an author's call, not fixed", words, r)
		}
	}
}

// A call whose fixer wrote its parts draws them: the question after the
// priority chip, the contrast, who the examples are about, a box per option
// (side by side at 140, one under the other at 100), the fixer's pick with
// its star and its reason, why the call is yours, then the pick list of the
// titles. The files stay behind f, and nothing is cut.
func TestACallWithItsPartsDrawsThem(t *testing.T) {
	d := drawQuestion(callCardWith(fixturePartsCall()))
	checkCardGolden(t, "calls-parts", d)
	for _, w := range []int{100, 140} {
		frame := plainCard(d, w)
		mustContain(t, frame, "P2   Should a split discount round each line or the total?",
			"discount.rb:142 · claude-fix: not fixed, no default taken", "today", "the clash",
			"WHAT EACH OPTION MEANS · In the examples Alice is a merchant and Bob is on staff.",
			"╭─ 1  Round each line, then sum", "2  Sum the lines, then round once", "★ recommended",
			"S · 2 files · 1 spec", "M · 3 files · 2 specs", "★ why 2", "! why you", "f files")
		mustNotContain(t, frame, "…", "spec/models/discount_spec.rb", "THE AUTHOR'S CALL")
		words := joinedWords(frame)
		mustContain(t, words, "Bob's ledger can differ from the charge by a cent",
			"the charge is what the bank sees, and option 2 keeps it equal to the ledger")
		side := slices.ContainsFunc(strings.Split(frame, "\n"), func(l string) bool {
			return strings.Contains(l, "╭─ 1") && strings.Contains(l, "╭─ 2")
		})
		if side != (w >= callSideBySide) {
			t.Errorf("at %d the boxes stand side by side: %v\n%s", w, side, frame)
		}
	}
}

// A call without its parts draws from the fixer's words and invents
// nothing: the title once, the reasons a line each ("!" before one naming
// an option), each option whole with its steps a line each, and no star,
// example or box.
func TestACallWithoutItsPartsDrawsItsWordsWhole(t *testing.T) {
	d := drawQuestion(callCardWith(fixtureWordsCall()))
	checkCardGolden(t, "calls-words", d)
	for _, w := range []int{100, 140} {
		frame := plainCard(d, w)
		if n := strings.Count(frame, "Coupon codes repeat across offers"); n != 1 {
			t.Errorf("at %d the title shows %d times, want once\n%s", w, n, frame)
		}
		mustContain(t, frame, "P1   Coupon codes repeat across offers", "offer.rb:88 · claude-fix: not fixed",
			"WHY IT IS YOURS · the fixer took no default", "! Option (a) needs a backfill on every store",
			"THE AUTHOR'S CALL · pick one", "1  (a) keep one code per campaign:", "· store the code on the campaign row",
			"· drop the per-offer copy (offers.code)", "2  (b) keep a code per offer")
		mustNotContain(t, frame, "…", "★", "s pick", "In the examples", "╭", "f files")
		mustContain(t, joinedWords(frame), "point the export at the campaign (app/exports/coupons.rb:61) so a merchant's file keeps one column")
	}
}

// Quiet text on the call card is bright black (ANSI 8), which reads as
// quiet on a dark theme: the place, a path in an option's words.
func TestTheCallCardsQuietTextIsBrightBlack(t *testing.T) {
	frame := drawQuestion(callCardWith(fixtureWordsCall()))(140, 0, true, IconsUnicode)
	for _, quiet := range []string{"app/models/offer.rb:88", "app/exports/coupons.rb:61"} {
		if !strings.Contains(frame, "\x1b[90m"+quiet) {
			t.Errorf("%q is not drawn bright black:\n%q", quiet, frame)
		}
	}
}

// Parts that are not the call's own one for one (another count of
// options, a person without a line in an option, a pick past them) are
// not drawn: the card draws the call from its words, as with none.
func TestPartsThatDoNotFitTheirCallDrawItsWords(t *testing.T) {
	plain := fixturePartsCall()
	plain.Detail = nil
	want := plainCard(drawQuestion(callCardWith(plain)), 140)
	for name, edit := range map[string]func(d *CallDetail){
		"a third option":      func(d *CallDetail) { d.Options = append(d.Options, d.Options[0]) },
		"one option":          func(d *CallDetail) { d.Options = d.Options[:1] },
		"a person's line out": func(d *CallDetail) { d.Options[1].Means = d.Options[1].Means[:1] },
		"a pick past them":    func(d *CallDetail) { d.Pick = 3 },
		"a pick under them":   func(d *CallDetail) { d.Pick = -1 },
	} {
		q := fixturePartsCall()
		d := *q.Detail
		d.Options = slices.Clone(d.Options)
		for i := range d.Options {
			d.Options[i].Means = slices.Clone(d.Options[i].Means)
		}
		edit(&d)
		q.Detail = &d
		if got := plainCard(drawQuestion(callCardWith(q)), 140); got != want {
			t.Errorf("%s: the card drew the parts\n%s", name, got)
		}
	}
}

// f shows the files each option of a call drawn in parts touches, with
// their line refs, and f or esc goes back to the call; the call's keys
// wait meanwhile. A call drawn from its words has no files view.
func TestTheFilesViewShowsEachOptionsFiles(t *testing.T) {
	c := callCardWith(fixturePartsCall())
	c.files = true
	checkCardGolden(t, "calls-files", drawQuestion(c))
	frame := plainCard(drawQuestion(c), 100)
	mustContain(t, frame, "#4602 · the fixer left you a call · replies and files", "THE FINDING", "Rounding drops a cent on split discounts",
		"1  Round each line, then sum · S · 2 files · 1 spec", "app/models/discount.rb :142 :158",
		"app/views/receipts/_lines.html.erb :12", "reply  Sum the lines, then round once: (b) sum the lines, then round once", "f back to the call")
	mustNotContain(t, frame, "WHAT EACH OPTION MEANS")

	h, _ := testCalls(t, 140, 40)
	h.src.change(func(d *FactoryData) {
		own := callCardWith(fixturePartsCall(), fixtureWordsCall())
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &own}
	})
	h.press("ctrl+r")
	h.open("#4602")
	h.press("f")
	mustContain(t, h.view(), "THE FINDING", "app/views/receipts/_lines.html.erb")
	h.press("1", "j", "enter")
	if c, _ := h.m.questionCard(); c.Questions[0].Answer != "" || !h.m.q.files {
		t.Fatalf("a key of the call acted in the files view: %q", c.Questions[0].Answer)
	}
	h.press("esc")
	mustContain(t, h.view(), "WHAT EACH OPTION MEANS")
	h.press("f", "f")
	mustContain(t, h.view(), "WHAT EACH OPTION MEANS")
	h.press("1")
	h.press("f")
	mustContain(t, h.view(), "the fixer named no files", "WHY IT IS YOURS")
	mustNotContain(t, h.view(), "THE FINDING")
}

// The mark starts on the fixer's pick, and an option's reply is its title
// and its words whole: the recap shows it as it is posted.
func TestAPartsCallsReplyIsItsTitleAndItsWords(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.src.change(func(d *FactoryData) {
		own := callCardWith(fixturePartsCall(), fixtureWordsCall())
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &own}
	})
	h.press("ctrl+r")
	h.open("#4602")
	if h.m.q.cursor != 1 {
		t.Fatalf("the mark is on %d, want the fixer's pick (2)", h.m.q.cursor+1)
	}
	h.press("enter", "1")
	c, _ := h.m.questionCard()
	want := []string{"Sum the lines, then round once: (b) sum the lines, then round once", wordsLong}
	for i, w := range want {
		if got := c.Questions[i].Answer; got != w {
			t.Errorf("call %d's reply %q, want %q", i+1, got, w)
		}
	}
	if h.m.view != fvRecap {
		t.Fatalf("view %v, want the recap", h.m.view)
	}
	words := joinedWords(h.view())
	for _, w := range want {
		mustContain(t, words, joinedWords(cleanText(w)))
	}
	mustNotContain(t, h.view(), "…")
}

// No line of a call card, drawn in parts, from its words or as its files,
// is wider than the screen, in either glyph set.
func TestCallCardsFitTheirWidth(t *testing.T) {
	files := callCardWith(fixturePartsCall())
	files.files = true
	draws := map[string]QuestionCard{"parts": callCardWith(fixturePartsCall()), "words": callCardWith(fixtureWordsCall()), "files": files,
		"joined": joinedCard(), "without options": callCardWith(fixtureBareCall())}
	for _, w := range factoryWidths(40) {
		for name, c := range draws {
			for _, mode := range []IconMode{IconsUnicode, IconsASCII} {
				for i, l := range strings.Split(ansi.Strip(drawQuestion(c)(w, 0, true, mode)), "\n") {
					if ansi.StringWidth(l) > w {
						t.Errorf("%s at %d (%s): line %d is %d cells wide: %q", name, w, fmt.Sprint(mode), i+1, ansi.StringWidth(l), l)
					}
				}
			}
		}
	}
}

// Parts the card does not draw offer nothing of theirs either: no mark on
// their pick, no files key, no files view.
func TestPartsThatDoNotFitTheirCallOfferNoPickAndNoFiles(t *testing.T) {
	h, _ := testCalls(t, 140, 40)
	h.src.change(func(d *FactoryData) {
		q := fixturePartsCall()
		detail := *q.Detail
		detail.Options = append(slices.Clone(detail.Options), detail.Options[0])
		q.Detail = &detail
		own := callCardWith(q)
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &own}
	})
	h.press("ctrl+r")
	h.open("#4602")
	if h.m.q.cursor != -1 {
		t.Errorf("the mark is on %d, want none: the card draws no pick", h.m.q.cursor+1)
	}
	mustNotContain(t, h.view(), "f files", "★")
	h.press("f")
	if h.m.q.files {
		t.Error("f opened a files view the card does not draw")
	}
	mustContain(t, h.view(), "the fixer named no files")
}

// longReplies are three calls drawn in parts whose picked replies run
// about 960 runes each, every one ending in its own word (ENDA, ENDB,
// ENDC): the review of 05fdddab's recap that hid the ends of the replies
// y posts (P2-1).
func longReplies() []CardQuestion {
	var qs []CardQuestion
	for i := range 3 {
		q := fixturePartsCall()
		q.Thread = int64(5100 + i)
		words := "(b) sum the lines, then round once, " + strings.Repeat("and keep the ledger equal to the charge ", 23) + "END" + string(rune('A'+i))
		q.Options[1].Send = q.Detail.Options[1].Title + ": " + words
		q.Answer = q.Options[1].Send
		qs = append(qs, q)
	}
	return qs
}

// The recap of calls draws every reply whole and scrolls (the review of
// 05fdddab, P2-1): three long replies at 100 columns on a 40-row pane
// come on screen, each to its end, as the recap scrolls a pane's lines at
// a time, and until its end is on screen the rule says how many lines are
// left to read before enter plans the post, and enter's hint reads on.
func TestEveryReplyOfACallRecapComesOnScreenAsItScrolls(t *testing.T) {
	c := cleanQuestionCard(callCardWith(longReplies()...))
	st, g := cardKit(true, IconsUnicode)
	p := newCardPainter(100, st, g, cardQuestionNow)
	frame, w := p.recap(c, 40)
	if w.below == 0 || w.room == 0 {
		t.Fatalf("the recap fits its pane (%+v): the test needs one that does not", w)
	}
	mustContain(t, ansi.Strip(frame), fmt.Sprintf("%s to read before enter plans the post", plural(w.below, "more line")), "enter read on")
	mustNotContain(t, ansi.Strip(frame), "enter plans the post ·")
	seen := ansi.Strip(frame)
	for range 20 {
		if w.below == 0 {
			break
		}
		c.scroll = w.start + w.room
		frame, w = p.recap(c, 40)
		seen += ansi.Strip(frame)
	}
	if w.below != 0 {
		t.Fatalf("the recap never reached its end: %+v", w)
	}
	for _, end := range []string{"ENDA", "ENDB", "ENDC"} {
		if !strings.Contains(seen, end) {
			t.Errorf("no window of the recap shows the end of a reply (%s) that y posts", end)
		}
	}
	mustContain(t, ansi.Strip(frame), "enter plans the post")
	mustNotContain(t, ansi.Strip(frame), "to read before enter plans the post")
}

// On a call recap longer than its pane, enter reads on (a pane's lines,
// never more than it shows) and plans the post only once the recap's end
// has been on screen; once it was, enter plans from anywhere in it. pgdn,
// pgup, j, k and the wheel scroll it.
func TestEnterOnALongCallRecapReadsOnBeforeItPlansThePost(t *testing.T) {
	h, _ := testCalls(t, 100, 10)
	h.act.callBind = &factoryDecideAsked
	h.act.callAsk = "Reply in 2 threads as zhuravel, then queue a fix of magnum's review on example/talkable#4602 at a1b2c3d (cycle 1 of 3)?"
	h.toCallsRecap()
	if w := h.m.recapWindow(); w.below == 0 {
		t.Fatalf("the recap fits a 10-row pane (%+v): the test needs one that does not", w)
	}
	mustContain(t, h.view(), "to read before enter plans the post", "enter read on")
	for i := 0; strings.Contains(h.view(), "to read before enter plans the post"); i++ {
		if i == 10 {
			t.Fatalf("enter never brought the recap's end on screen:\n%s", h.view())
		}
		h.press("enter")
		h.wantCalls(nil, nil)
	}
	if h.m.q.scroll == 0 {
		t.Fatal("enter planned nothing and scrolled nothing")
	}
	mustContain(t, h.view(), "When you send", "enter plans the post")
	h.press("pgup", "pgup", "pgup")
	if h.m.q.scroll != 0 {
		t.Fatalf("pgup left the recap at line %d, want its top", h.m.q.scroll)
	}
	mustContain(t, h.view(), "enter plans the post")
	mustNotContain(t, h.view(), "to read before enter plans the post", "enter read on")
	h.press("enter")
	h.wantCalls([]string{callReplies4602}, nil)
	mustContain(t, h.view(), "Reply in 2 threads as zhuravel", "y/N")

	h2, _ := testCalls(t, 100, 10)
	h2.toCallsRecap()
	for _, step := range []struct {
		keys []string
		want int
	}{{[]string{"j"}, 1}, {[]string{"k", "k"}, 0}, {[]string{"pgdown"}, h2.m.recapWindow().below}, {[]string{"ctrl+u"}, 0}} {
		h2.press(step.keys...)
		if h2.m.q.scroll != step.want {
			t.Errorf("after %q the recap starts at line %d, want %d", step.keys, h2.m.q.scroll, step.want)
		}
	}
	h2.feed(wheelDown())
	if h2.m.q.scroll == 0 {
		t.Error("the wheel did not scroll the recap")
	}
	h2.feed(wheelUp())
	if h2.m.q.scroll != 0 {
		t.Errorf("the wheel up left the recap at line %d", h2.m.q.scroll)
	}
}

// A call's files view shows each option's reply whole, as y posts it,
// beside its files (the review of 05fdddab, P3-6): a reply of about 960
// runes reads whole in it at 100 columns.
func TestTheFilesViewShowsEachOptionsReplyWhole(t *testing.T) {
	q := longReplies()[0]
	c := callCardWith(q)
	c.files = true
	frame := plainCard(drawQuestion(c), 100)
	mustContain(t, frame, "#4602 · the fixer left you a call · replies and files", "reply  Round each line, then sum:")
	words := joinedWords(frame)
	for _, o := range q.Options[:2] {
		if !strings.Contains(words, joinedWords(o.Send)) {
			t.Errorf("the files view lacks the reply %q whole", o.Send)
		}
	}
}

// A files view longer than its pane scrolls: pgdn, pgup, j, k and the
// wheel move it, its keys say so, and esc goes back to the call.
func TestALongFilesViewScrolls(t *testing.T) {
	h, _ := testCalls(t, 100, 14)
	h.src.change(func(d *FactoryData) {
		q := longReplies()[0]
		q.Answer = ""
		own := callCardWith(q)
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &own}
	})
	h.press("ctrl+r")
	h.open("#4602")
	h.press("f")
	top := h.view()
	mustContain(t, top, "THE FINDING", "pgdn pgup read on")
	mustNotContain(t, top, "spec/models/discount_spec.rb :40 :77")
	for range 20 {
		h.press("pgdown")
	}
	mustContain(t, h.view(), "spec/models/discount_spec.rb :40 :77")
	mustNotContain(t, h.view(), "THE FINDING")
	for range 20 {
		h.press("k")
	}
	if h.view() != top {
		t.Fatalf("k did not bring the files view back to its top:\n%s", h.view())
	}
	h.feed(wheelDown())
	if h.m.q.scroll == 0 {
		t.Error("the wheel did not scroll the files view")
	}
	h.press("esc")
	if h.m.q.files || h.m.q.scroll != 0 {
		t.Errorf("esc left the files view open (%v) or scrolled (%d)", h.m.q.files, h.m.q.scroll)
	}
}

// d in a call's files view draws its y/N there: the question is never
// answered unseen.
func TestDInTheFilesViewAsksItsQuestionOnScreen(t *testing.T) {
	h := testCalledFacts(t)
	h.src.change(func(d *FactoryData) {
		own := callCardWith(fixturePartsCall())
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &own}
	})
	h.press("ctrl+r")
	h.open("#4602")
	h.press("f", "d")
	mustContain(t, h.view(), "Mark what the fixer left on #4602 done: back to reviewed at a1b2c3d, no review runs?", "y/N", "THE FINDING")
}

// A call drawn in parts keeps "d done on GitHub" in its keys at 100
// columns: "j k move" gives way first, then the report's and the thread's
// keys (the review of 05fdddab, P3-5); a call drawn from its words keeps
// all of its keys.
func TestACallCardKeepsDoneOnGitHubAt100Columns(t *testing.T) {
	parts := strings.Split(plainCard(drawQuestion(callCardWith(fixturePartsCall())), 100), "\n")
	if last := parts[len(parts)-1]; !strings.Contains(last, "d done on GitHub") || !strings.Contains(last, "f files") ||
		!strings.Contains(last, "esc back") {
		t.Errorf("the parts call's keys at 100: %q, want d, f and esc kept", last)
	}
	words := strings.Split(plainCard(drawQuestion(callCardWith(fixtureWordsCall())), 100), "\n")
	if last := words[len(words)-1]; !strings.Contains(last, "j k move") || !strings.Contains(last, "d done on GitHub") {
		t.Errorf("the words call's keys at 100: %q, want them all", last)
	}
}

// A reply changed after its recap was read is read again (the review of
// 05fdddab, P2-1): a new pick, also from a question card scrolled down,
// opens the recap at its top, and enter reads on to its end before it
// plans the post of the new replies.
func TestANewReplyIsReadAgainBeforeEnterPlansItsPost(t *testing.T) {
	h, _ := testCalls(t, 100, 10)
	h.toCallsRecap()
	for i := 0; strings.Contains(h.view(), "to read before enter plans the post"); i++ {
		if i == 10 {
			t.Fatalf("enter never brought the recap's end on screen:\n%s", h.view())
		}
		h.press("enter")
	}
	h.press("1", "pgdown")
	if h.m.view != fvQuestion || h.m.q.scroll == 0 {
		t.Fatalf("1 and pgdn left view %v at line %d: the test needs the first call's card scrolled down", h.m.view, h.m.q.scroll)
	}
	h.press("1")
	if h.m.view != fvRecap || h.m.q.scroll != 0 {
		t.Fatalf("a new pick left view %v at line %d, want the recap at its top:\n%s", h.m.view, h.m.q.scroll, h.view())
	}
	mustContain(t, h.view(), "to read before enter plans the post", "enter read on")
	h.press("enter")
	h.wantCalls(nil, nil)
	if h.m.q.scroll == 0 {
		t.Error("enter on the new replies neither read on nor planned")
	}
}

// pgdn, ctrl+d and enter scroll a recap no more lines than it shows, also
// on a pane whose room is under the half pane a page is, so no line of a
// reply y posts goes unseen on the way to its end.
func TestNoRecapLineGoesUnseenAsItsKeysScroll(t *testing.T) {
	for _, key := range []string{"pgdown", "ctrl+d", "enter"} {
		h, _ := testCalls(t, 100, 8)
		h.toCallsRecap()
		if w := h.m.recapWindow(); w.room >= h.m.questionPage() || w.below == 0 {
			t.Fatalf("the recap stands at %+v with a page of %d: the test needs a room under a page and lines below", w, h.m.questionPage())
		}
		for i := 0; ; i++ {
			w := h.m.recapWindow()
			if w.below == 0 {
				break
			}
			if i == 20 {
				t.Fatalf("%s never brought the recap's end on screen", key)
			}
			h.press(key)
			if got := h.m.q.scroll; got <= w.start || got > w.start+w.room {
				t.Fatalf("%s from line %d with %d lines on screen moved to line %d: a line went unseen, or none came", key, w.start, w.room, got)
			}
		}
	}
}
