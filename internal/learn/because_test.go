package learn

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// TestANotIssueThatSaysTheCodeHandlesItNamesTheLine: a not_issue says why:
// the comment is wrong, it is a question, or the line that handles its
// point. An answer that only claims the code handles it is refused, without
// its text, so the nudge asks for the line and a real miss is not lost.
func TestANotIssueThatSaysTheCodeHandlesItNamesTheLine(t *testing.T) {
	parse := func(because string) (map[string]Item, error) {
		items, _, err := ParseOutput([]byte(`{"items":[`+goodMiss+`,{"id":"r2","class":"not_issue"`+because+`}]}`), outCands, nil, nil)
		return items, err
	}
	for _, because := range []string{"", `,"because":""`, `,"because":"handled"`, `,"because":"the code already handles it"`,
		`,"because":"app/models/coupon.rb"`, `,"because":"app/models/coupon.rb:0"`, `,"because":":12"`, `,"because":"line 12"`, `,"because":"wrongly read"`} {
		_, err := parse(because)
		if err == nil || !strings.Contains(err.Error(), "item r2: a not_issue needs because") {
			t.Errorf("not_issue%s: err = %v, want one that asks for because", because, err)
		} else if strings.Contains(err.Error(), "already handles it") {
			t.Errorf("the error repeats the classifier's text: %v", err)
		}
	}
	for because, want := range map[string]string{"wrong": "wrong", "question": "question", " Wrong ": "wrong", "wrong: the guard exists": "wrong",
		"`question`": "question", "app/models/coupon.rb:12": "app/models/coupon.rb:12", "app/models/coupon.rb:12-14": "app/models/coupon.rb:12-14",
		"`a.rb:12` (nil guard)": "a.rb:12", "a.rb:12 (nil guard)": "a.rb:12", "a.rb:L12": "a.rb:12", "a.rb:L12-L14": "a.rb:12-14"} {
		items, err := parse(`,"because":"` + because + `"`)
		if err != nil || items["r2"].Class != store.MissNotIssue || items["r2"].Because != want {
			t.Errorf("because %q: %+v, %v", because, items["r2"], err)
		}
	}
}

// TestASummaryNeedsAnInlineCommentThatSpeaksForItself: a short inline
// comment gets no row and a reply never had one, so a body beside those
// alone sums nothing up that is kept elsewhere.
func TestASummaryNeedsAnInlineCommentThatSpeaksForItself(t *testing.T) {
	parse := func(found ...string) error {
		c := Candidate{ID: "r2", Kind: KindReview}
		for _, f := range found {
			c.Inline = append(c.Inline, InlineComment{ID: "t1", Found: f})
		}
		_, _, err := ParseOutput([]byte(`{"items":[{"id":"r2","class":"summary"}]}`), []Candidate{c}, nil, nil)
		return err
	}
	if err := parse(FoundShort, FoundReply); err == nil || !strings.Contains(err.Error(), "item r2: class summary is only for") {
		t.Errorf("a short comment and a reply: err = %v, want it refused", err)
	}
	for _, found := range []string{FoundPosted, FoundDuplicate, FoundCandidate, FoundOutside} {
		if err := parse(FoundShort, found); err != nil {
			t.Errorf("%s: %v", found, err)
		}
	}
}
