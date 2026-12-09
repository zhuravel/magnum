package tui

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// A call shaped like the live one of 2026-12-09, in words of the test's
// own: its options as sentences of their own, the second joined by "Or",
// long titles, a role past the skill's ask, the fixer's pick the first. The
// call card draws it in parts on the factory pane of the first space (about
// 40 columns), the tab Needs you opens (about 70), and wider panes.

// joinedOptionWords are the fixer's words of the joined call's options.
var joinedOptionWords = []string{
	"(1) add both short forms to the main path rule (rule-12). Then the web host drops the slash on a second hop",
	"(2) give both forms their own rules on ports 443 and 80. Each rule sends one form to its URL, in one hop",
}

// fixtureJoinedCall is the joined call, drawn in parts, the first option
// its pick.
func fixtureJoinedCall() CardQuestion {
	d := &CallDetail{Question: "How should the two old short links reach their pages, which the main host serves only without the last slash?",
		Contrast: []CallLine{{"today", "the old host has no DNS record, so these links do not resolve"},
			{"this PR", "both slash links get one redirect to the same path on the main host, which answers 404"}},
		People: []CallLine{{"Alice", "a visitor who follows an old partner link"}, {"Bob", "on staff, keeps the load balancer rules"}},
		Options: []CallDetailOption{
			{Title: "Add both slash forms to the main path rule", Size: "S", Specs: 1,
				Means: []string{"two redirects (old host to main, then main drops the slash), then the page loads",
					"two more paths in one rule; the main host's slash links start to work too"},
				Effect: "rule-12 also sends both slash paths on the main host to the site pods",
				Files:  []string{"infra/alb/rules.tf:1021", "infra/verify/prod.sh:242"}},
			{Title: "Give both forms their own rules", Size: "M", Specs: 2,
				Means: []string{"one redirect straight to the page without the slash, the query kept",
					"four more rules (two paths on two listeners), and the catch-all rules move to a later priority"},
				Effect: "new rules on ports 443 and 80 send each slash form to its URL without the slash",
				Files:  []string{"infra/alb/rules.tf:528 :554", "infra/verify/prod.sh:242", "infra/verify/prod_test.sh:347"}},
		},
		Pick: 1, PickWhy: "smaller, and it also fixes the two slash links on the main host; the extra hop reaches only two rare links",
		WhyYou: []string{"the PR's goal is one redirect per link, and option 1 gives these two links a second hop",
			"option 2 moves the priority of a rule another PR deletes, so the two PRs clash on more lines"}}
	q := CardQuestion{Text: "Old short links answer 404 on the main host", Thread: 5300, Place: "P2 infra/alb/rules.tf:540",
		URL: "https://github.com/example/shop/pull/12#discussion_r5300", Recommended: -1, Detail: d,
		Context: "fx-fixer: not fixed. The author's call: " + joinedOptionWords[0] + ". Or " + joinedOptionWords[1] +
			". Option 1 adds a second redirect against the PR's goal, so I took no default."}
	for i, o := range d.Options {
		q.Options = append(q.Options, CardOption{Label: o.Title, Send: o.Title + ": " + joinedOptionWords[i]})
	}
	q.Options = append(q.Options, callOwnOptions...)
	return q
}

// joinedCard is the joined call's card, by fx-fixer.
func joinedCard() QuestionCard {
	c := callCardWith(fixtureJoinedCall())
	c.Calls.Fixer = "fx-fixer"
	return c
}

// The joined call draws in parts at every width: its boxes side by side
// from 120 columns, one under the other below, the fixer's pick marked
// "★ recommended" in its box and in the pick list, no line wider than the
// pane, and every word of its parts on screen, none cut: a text wraps at
// its spaces, and only the screen's own head cuts, with an ellipsis. At 40
// and 70 columns its frames are golden.
func TestAJoinedCallDrawsInPartsAtEveryWidth(t *testing.T) {
	d := drawQuestion(joinedCard())
	q := fixtureJoinedCall()
	var texts []string
	texts = append(texts, q.Detail.Question, q.Detail.PickWhy)
	texts = append(texts, q.Detail.WhyYou...)
	for _, o := range q.Detail.Options {
		texts = append(texts, o.Title, o.Effect)
		texts = append(texts, o.Means...)
	}
	for _, w := range []int{40, 70, 100, 140} {
		frame := plainCard(d, w)
		if w == 40 || w == 70 {
			checkFactoryFrame(t, "calls-joined-"+strconv.Itoa(w)+".txt", frame, w)
		}
		lines := strings.Split(frame, "\n")
		for i, l := range lines {
			if ansi.StringWidth(l) > w {
				t.Errorf("at %d line %d is %d cells wide: %q", w, i+1, ansi.StringWidth(l), l)
			}
			if i >= 2 && strings.Contains(l, "…") {
				t.Errorf("at %d line %d is cut: %q", w, i+1, l)
			}
		}
		if n := strings.Count(frame, "★ recommended"); n != 2 {
			t.Errorf("at %d the pick is marked recommended %d times, want in its box and in the pick list\n%s", w, n, frame)
		}
		mustNotContain(t, frame, "'s pick", "THE AUTHOR'S CALL")
		onScreen := strings.Fields(strings.NewReplacer("│", " ", "╭─", " ", "─╮", " ").Replace(frame))
		for _, s := range texts {
			for word := range strings.FieldsSeq(s) {
				if !slices.Contains(onScreen, word) {
					t.Errorf("at %d the card lacks the word %q of %q whole\n%s", w, word, s, frame)
				}
			}
		}
		side := slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "╭─ 1") && strings.Contains(l, "╭─ 2") })
		if side != (w >= callSideBySide) {
			t.Errorf("at %d the boxes stand side by side: %v\n%s", w, side, frame)
		}
	}
}

// On a pane too narrow for "★ recommended" inside a box (20 columns and
// less), the pick is marked by its star alone, and every line of a box ends
// at its border: a label whose text has no room beside it stands on a line
// of its own, its text under it. The pick list keeps the whole tag while it
// fits under the title (20 columns), and the star alone below (18) (the
// review of 977e8965, P3-6).
func TestABoxKeepsItsBorderOnAVeryNarrowPane(t *testing.T) {
	for _, w := range []int{18, 20} {
		frame := plainCard(drawQuestion(joinedCard()), w)
		in, edge, boxes := false, 0, 0
		for i, l := range strings.Split(frame, "\n") {
			row := strings.TrimSpace(l)
			if strings.HasPrefix(row, "╭") {
				in, edge, boxes = true, ansi.StringWidth(l), boxes+1
			}
			if !in {
				continue
			}
			if lw := ansi.StringWidth(l); lw != edge || !strings.HasSuffix(l, "│") && !strings.HasSuffix(l, "╮") && !strings.HasSuffix(l, "╯") {
				t.Errorf("at %d line %d of a box is %d cells, not %d, or does not end at its border: %q", w, i+1, lw, edge, l)
			}
			in = !strings.HasPrefix(row, "╰")
		}
		if boxes != 2 {
			t.Errorf("at %d %d boxes, want 2:\n%s", w, boxes, frame)
		}
		mustContain(t, frame, "│ ★ ")
		mustNotContain(t, frame, "│ ★ recommended", "recomme…")
		if pick := strings.Count(frame, "      ★ recommended") == 1; pick != (w == 20) {
			t.Errorf("at %d the pick list has the whole tag: %v\n%s", w, pick, frame)
		}
	}
}

// The card opens with its mark on the fixer's pick, and the pick's reply
// and the other's go out whole: in the files view at 40 columns, which
// names the pick as the fixer's, and in the recap.
func TestAJoinedCallOpensOnItsPickAndShowsEachReplyWhole(t *testing.T) {
	h, _ := testCalls(t, 70, 40)
	h.src.change(func(d *FactoryData) {
		own := joinedCard()
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &own}
	})
	h.press("ctrl+r")
	h.open("#4602")
	if h.m.q.cursor != 0 {
		t.Fatalf("the mark is on %d, want the fixer's pick (1)", h.m.q.cursor+1)
	}
	c := joinedCard()
	c.files = true
	frame := plainCard(drawQuestion(c), 40)
	mustContain(t, frame, "★ fx-fixer's pick")
	words := joinedWords(frame)
	for _, o := range fixtureJoinedCall().Options[:2] {
		if !strings.Contains(words, joinedWords(o.Send)) {
			t.Errorf("the files view at 40 lacks the reply %q whole\n%s", o.Send, frame)
		}
	}
	h.press("enter")
	if h.m.view != fvRecap {
		t.Fatalf("view %v, want the recap", h.m.view)
	}
	mustContain(t, joinedWords(h.view()), joinedWords(fixtureJoinedCall().Options[0].Send))
}

// A call whose fixer took no pick opens with no option marked, and j marks
// the first (setQuestion; the README and DECISIONS say so since the review
// of 977e8965, P3-5).
func TestACallWithoutAPickOpensWithNothingMarked(t *testing.T) {
	h, _ := testCalls(t, 70, 40)
	h.src.change(func(d *FactoryData) {
		own := joinedCard()
		own.Questions[0].Detail.Pick, own.Questions[0].Detail.PickWhy = 0, ""
		d.Cards[-72] = FactoryCards{Task: d.Cards[-72].Task, Question: &own}
	})
	h.press("ctrl+r")
	h.open("#4602")
	if h.m.q.cursor != -1 {
		t.Fatalf("the mark is on %d, want none", h.m.q.cursor+1)
	}
	h.press("j")
	if h.m.q.cursor != 0 {
		t.Errorf("after j the mark is on %d, want the first", h.m.q.cursor+1)
	}
}

// fixtureBareCall is an author's call whose words name no options the card
// can read and that has no parts: the fixer's words alone.
func fixtureBareCall() CardQuestion {
	return CardQuestion{Text: "magnum's P2 at infra/alb/rules.tf:540", Thread: 5400, Place: "P2 infra/alb/rules.tf:540", Recommended: -1,
		URL: "https://github.com/example/shop/pull/12#discussion_r5400",
		Context: "claude-fix: not fixed. The author's call: option one keeps the rule. Option two adds a rule per form. " +
			"Option 1 adds a second redirect, so I took no default.",
		Options: slices.Clone(callOwnOptions)}
}

// A call without options draws the fixer's words under a colored heading,
// a sentence a line: a reason that names an option after "!", the others
// after a quiet bullet, and the option it names in that option's color.
func TestACallWithoutOptionsDrawsItsWordsASentenceALine(t *testing.T) {
	frame := plainCard(drawQuestion(callCardWith(fixtureBareCall())), 100)
	mustContain(t, frame, "THE AUTHOR'S CALL · the fixer's words, no default taken", "· Option one keeps the rule",
		"· Option two adds a rule per form", "! Option 1 adds a second redirect, so I took no default", "YOUR REPLY · pick one")
	declined := callCardWith(fixtureCallCard().Questions[1])
	mustContain(t, plainCard(drawQuestion(declined), 100), "THE FIXER'S WORDS", "· It needs a migration this PR does not have")
}

// A declined finding whose reason names the author's call inside a
// sentence is no author's call: the card reads the words "The author's
// call" only where the fix skill writes them, right after what the fixer
// did, so the reason keeps all its words under the fixer's heading (the
// review of 977e8965, P2-1).
func TestADeclinedReasonThatNamesTheAuthorsCallKeepsItsWords(t *testing.T) {
	q := CardQuestion{Text: "magnum's P2 at app/money.rb:12", Thread: 5500, Place: "P2 app/money.rb:12", Recommended: -1,
		Context: "claude-fix: not fixed. Not a bug: the rounding mode is the author's call per the ADR, and the spec covers " +
			"half-up rounding.",
		Options: slices.Clone(callOwnOptions)}
	frame := plainCard(drawQuestion(callCardWith(q)), 140)
	mustContain(t, frame, "THE FIXER'S WORDS", "· Not a bug: the rounding mode is the author's call per the ADR, and the spec covers")
	mustNotContain(t, frame, "THE AUTHOR'S CALL", "· Per the ADR")
	r := readCall("claude-fix", q)
	if r.authorsWords || r.authors {
		t.Errorf("the declined reason reads as an author's call: %+v", r)
	}
}

// Every form of a call card has the colors of the card in parts: the
// priority chip, its headings, the "!" before a reason that names an
// option, quiet text bright black, each option's number in its color (your
// own words' and won't fix's in the keys' color), and your own words and
// won't fix bold, so no text of the card's own is plain.
func TestEveryFormOfACallCardHasItsColors(t *testing.T) {
	st, _ := cardKit(true, IconsUnicode)
	cs := newCallStyles(st)
	for name, tc := range map[string]struct {
		q    CardQuestion
		want []string
	}{
		"in parts": {fixtureJoinedCall(), []string{cs.chip["P2"].Render(" P2 "), cs.heading.Render("WHAT"), cs.warn.Render("! why you"),
			cs.option(0).Render("1"), cs.option(1).Render("2"), cs.pick.Render("★ recommended"), "\x1b[90mrules.tf:540"}},
		"from its words": {fixtureWordsCall(), []string{cs.chip["P1"].Render(" P1 "), cs.heading.Render("WHY"), cs.warn.Render("!"),
			cs.option(0).Render("1"), cs.option(1).Render("2"), "\x1b[90mapp/models/offer.rb:88"}},
		"without options": {fixtureBareCall(), []string{cs.chip["P2"].Render(" P2 "), cs.heading.Render("THE"), cs.warn.Render("!"),
			cs.option(0).Render("Option"), "\x1b[90minfra/alb/rules.tf:540"}},
	} {
		c := callCardWith(tc.q)
		c.Calls.Fixer = strings.TrimSuffix(strings.SplitN(tc.q.Context, ": ", 2)[0], ":")
		frame := drawQuestion(c)(100, 0, true, IconsUnicode)
		for _, w := range tc.want {
			if !strings.Contains(frame, w) {
				t.Errorf("%s: the card lacks %q:\n%q", name, w, frame)
			}
		}
		n := len(fixerOptions(tc.q))
		for i, own := range []string{"Type", "Won't"} {
			if num := st.Key.Render(strconv.Itoa(n + i + 1)); !strings.Contains(frame, num) {
				t.Errorf("%s: your option %d's number is not in the keys' color", name, n+i+1)
			}
			if !strings.Contains(frame, "\x1b[1m"+own) {
				t.Errorf("%s: %q is not bold:\n%q", name, own, frame)
			}
		}
	}
}
