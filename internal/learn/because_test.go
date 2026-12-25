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
		`,"because":"app/models/coupon.rb"`, `,"because":"app/models/coupon.rb:0"`, `,"because":":12"`, `,"because":"line 12"`} {
		_, err := parse(because)
		if err == nil || !strings.Contains(err.Error(), "item r2: a not_issue needs because") {
			t.Errorf("not_issue%s: err = %v, want one that asks for because", because, err)
		} else if strings.Contains(err.Error(), "already handles it") {
			t.Errorf("the error repeats the classifier's text: %v", err)
		}
	}
	for _, because := range []string{"wrong", "question", "app/models/coupon.rb:12", "app/models/coupon.rb:12-14", " wrong "} {
		items, err := parse(`,"because":"` + because + `"`)
		if err != nil || items["r2"].Class != store.MissNotIssue || items["r2"].Because != strings.TrimSpace(because) {
			t.Errorf("because %q: %+v, %v", because, items["r2"], err)
		}
	}
}
