package waits

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// The why lines of a wait (spec 6.1's panel): whom it waits on since when
// with the fact that began it and the cause, then why magnum did not do it
// (on you, or left alone) or what the one who acts does now, then what
// follows the move, or with no move what follows. A wait left alone says
// it waits on nobody, with no since; a done task its words alone.
func TestWhyLinesSayCauseSinceNotAutomaticAndAfter(t *testing.T) {
	since := mergeNow.Add(-2 * time.Hour)
	yesterday := mergeNow.Add(-26 * time.Hour)
	for _, c := range []struct {
		name  string
		class Class
		facts WhyFacts
		want  []string
	}{
		{"a merge left to you", ClassMergeYours,
			WhyFacts{Who: "you", Cause: "approved by rev-ann, merge is yours", Since: since, Began: "rev-ann approved", Move: "merge #12 on GitHub"},
			[]string{"waits on you since 13:00 (rev-ann approved): approved by rev-ann, merge is yours", "not automatic: magnum never merges",
				"after merge #12 on GitHub: GitHub merges the PR, and nothing more waits on it"}},
		{"a wait that began yesterday, with no onset", ClassReadyCard,
			WhyFacts{Who: "you", Cause: "the ready card", Since: yesterday, Move: "read the diff, then push"},
			[]string{"waits on you since Dec 2 13:00: the ready card",
				"not automatic: a push waits for your y, unless push_when_recommended is on and the card recommends it",
				"after read the diff, then push: the factory pushes the branch and opens the PR; magnum reviews it"}},
		{"CI at work", ClassCIRuns, WhyFacts{Who: "CI", Cause: "CI runs: 25/41", Since: since},
			[]string{"waits on CI since 13:00: CI runs: 25/41", "now: CI runs at the head",
				"then: magnum reads the result, and the row says what comes next"}},
		{"no since known", ClassLooking, WhyFacts{Who: "magnum", Cause: "looking at #12"},
			[]string{"waits on magnum: looking at #12", "now: magnum reads the PR and decides what it waits on",
				"then: the row says what the PR waits on"}},
		{"muted: left alone", ClassMuted, WhyFacts{Who: "you", Cause: "#12 is muted", Since: since, Move: "U"},
			[]string{"left alone: #12 is muted", "not automatic: magnum starts no review or fix on a muted PR",
				"then: magnum reviews the head once you unmute it, unless it reviewed that head already or a watch rule or a Codex flag holds it"}},
		{"the factory's own wait names the factory", ClassQueued, WhyFacts{Cause: "copy: starts after PR-12388", Since: since},
			[]string{"waits on the factory since 13:00: copy: starts after PR-12388", "now: the task waits for a free copy",
				"then: the task starts once a copy frees"}},
		{"done", ClassDone, WhyFacts{Who: "nothing", Cause: "merged 13:20", Since: since},
			[]string{"merged 13:20", "now: nothing waits on it"}},
		{"a class the table does not know", "no_such_class", WhyFacts{Who: "you", Cause: "something", Since: since},
			[]string{"waits on you since 13:00: something"}},
	} {
		if got := WhyLines(c.class, c.facts, mergeNow); !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// Every class on you gets three lines, whatever the facts hold; no class
// gets more.
func TestEveryClassOnYouHasThreeWhyLines(t *testing.T) {
	for _, c := range Classes() {
		got := WhyLines(c, WhyFacts{Who: "you", Cause: "the cause", Since: mergeNow}, mergeNow)
		if len(got) > 3 {
			t.Errorf("%s: %d lines", c, len(got))
		}
		if Info(c).Actor == ActorYou && len(got) != 3 {
			t.Errorf("%s: on you with %d why lines: %q", c, len(got), got)
		}
	}
}

// No why line of a class left alone says "you:" or "waits on you": nothing
// waits on anyone there (spec rule 3), and a line that names you reads as
// a call to act.
func TestNoLeftAloneWhyLineSaysYou(t *testing.T) {
	for _, c := range Classes() {
		if !Info(c).LeftAlone {
			continue
		}
		for _, line := range WhyLines(c, WhyFacts{Who: "you", Cause: "#12 is muted", Since: mergeNow, Move: "U"}, mergeNow) {
			if strings.Contains(line, "you:") || strings.Contains(line, "waits on you") {
				t.Errorf("%s: %q names you", c, line)
			}
		}
	}
}

// whyPanelWidth is the widest screen the why panel is drawn for whole (its
// lines one column in from the screen's edge): every line a class gives,
// its cause and move aside, fits it, so the panel cuts none of them there.
const whyPanelWidth = 140

// Every line of a class's why after the first (not automatic, now, then)
// fits the why panel at 140 columns, one column in: the panel cuts a longer
// one with "…", and a cut line loses its last cause.
func TestEveryClassWhyLineFitsThePanelAt140Columns(t *testing.T) {
	for _, c := range Classes() {
		lines := WhyLines(c, WhyFacts{Who: "you", Cause: "#12", Since: mergeNow}, mergeNow)
		for _, l := range lines[1:] {
			if n := 1 + utf8.RuneCountInString(l); n > whyPanelWidth {
				t.Errorf("%s: %q takes %d columns in the panel, more than %d", c, l, n, whyPanelWidth)
			}
		}
	}
	// a muted PR whose merge is yours says the mute on its not automatic
	// line (WhyMutedFmt), for a PR of six digits too: in each class a merge
	// left to you takes, a staging deploy first among them
	for _, c := range []Class{ClassMergeYours, ClassMergePast, ClassDeployFirst} {
		l := WhyLines(c, WhyFacts{Who: "you", Cause: "#999999", Since: mergeNow}, mergeNow)[1] + fmt.Sprintf(WhyMutedFmt, 999999)
		if n := 1 + utf8.RuneCountInString(l); n > whyPanelWidth {
			t.Errorf("%s, muted: %q takes %d columns in the panel, more than %d", c, l, n, whyPanelWidth)
		}
	}
}
