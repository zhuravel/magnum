package fixwork

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// An opt-out says who made it: you, on the screen or at a terminal, an
// agent session by its name, or somebody when its record names nobody, as
// every record from before magnum told a session from a person does. It
// never says "you" for a caller it cannot name.
func TestAnOptOutSaysWhoMadeIt(t *testing.T) {
	at := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ surface, session, want string }{
		{OffOnScreen, "", "you (on the screen)"},
		{OffAtTerminal, "", "you (at a terminal)"},
		{"cli", "PR shepherd", `the agent session "PR shepherd"`},
		{OffAtTerminal, "PR shepherd", `the agent session "PR shepherd"`},
		{"cli", "", "somebody (the record does not say who)"},
		{"", "", "somebody (the record does not say who)"},
	} {
		o := NewFixOff(at, tc.surface, tc.session)
		if got := o.Who(); got != tc.want {
			t.Errorf("surface %q, session %q: %q, want %q", tc.surface, tc.session, got, tc.want)
		}
		b, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if back, ok := ParseFixOff(string(b)); !ok || back != o {
			t.Errorf("%s reads back as %+v, %v", b, back, ok)
		}
	}
	if got := (*FixOff)(nil).Who(); got != "somebody (the record does not say who)" {
		t.Errorf("no record: %q", got)
	}
}

// A session's name is kept on one line, without what could break the words
// it stands in or a secret, and cut.
func TestASessionsNameIsKeptOnOneLine(t *testing.T) {
	if got := SessionName("  Burn \"PR\"\n shepherd\x1b[31m \u202e XL "); got != "Burn PR shepherd [31m XL" {
		t.Errorf("name %q", got)
	}
	if got := SessionName("deploy with DB_PASSWORD=hunter2hunter2"); strings.Contains(got, "hunter2") || !strings.HasPrefix(got, "deploy with") {
		t.Errorf("a name with a password is kept as %q", got)
	}
	if got := SessionName(strings.Repeat("a", 200)); len([]rune(got)) != sessionNameMax || !strings.HasSuffix(got, "…") {
		t.Errorf("a long name is kept as %q", got)
	}
}

// A session's opt-out is over once somebody else submitted a review after
// it, or once its time is up; your own reviews and magnum's, a review from
// before it and one still being written end nothing, and an opt-out of yours
// is never over.
func TestASessionsOptOutIsOver(t *testing.T) {
	at := time.Date(2026, 11, 4, 10, 0, 0, 0, time.UTC)
	review := func(login string, after time.Duration) store.LatestReview {
		when := at.Add(after)
		return store.LatestReview{Login: login, State: "COMMENTED", SubmittedAt: &when}
	}
	own := func(l string) bool { return l == "zhuravel" || l == "talkable[bot]" }
	for _, tc := range []struct {
		name    string
		session string
		after   time.Duration
		reviews []store.LatestReview
		why     string
	}{
		{"somebody else's review", "PR shepherd", time.Minute, []store.LatestReview{review("rev-ann", time.Second)}, "rev-ann reviewed the PR after it"},
		{"a deleted account's review", "PR shepherd", time.Minute, []store.LatestReview{review("", time.Second)}, "a reviewer reviewed the PR after it"},
		{"a review from before it", "PR shepherd", time.Minute, []store.LatestReview{review("rev-ann", -time.Second)}, ""},
		{"your review and magnum's", "PR shepherd", time.Minute, []store.LatestReview{review("zhuravel", time.Second), review("talkable[bot]", time.Second)}, ""},
		{"a review still being written", "PR shepherd", time.Minute, []store.LatestReview{{Login: "rev-ann", State: "PENDING"}}, ""},
		{"a second before its hour", "PR shepherd", FixOffSessionSpan - time.Second, nil, ""},
		{"its hour", "PR shepherd", FixOffSessionSpan, nil, "it was older than 1 hour"},
		{"the first of two reviews", "PR shepherd", 3 * time.Minute, []store.LatestReview{review("rev-bob", 2*time.Minute), review("rev-ann", time.Minute)},
			"rev-ann reviewed the PR after it"},
		{"a review after its hour, read late", "PR shepherd", 2 * time.Hour, []store.LatestReview{review("rev-ann", 90*time.Minute)}, "it was older than 1 hour"},
		{"yours, after a review and days", "", 96 * time.Hour, []store.LatestReview{review("rev-ann", time.Second)}, ""},
	} {
		o := NewFixOff(at, OffAtTerminal, tc.session)
		if why, over := o.Over(at.Add(tc.after), tc.reviews, own); why != tc.why || over != (tc.why != "") {
			t.Errorf("%s: %q, %v; want %q", tc.name, why, over, tc.why)
		}
	}
	if why, over := (*FixOff)(nil).Over(at, nil, own); over {
		t.Errorf("no opt-out is over: %q", why)
	}
}
