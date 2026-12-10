package nudge

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/needyou"
)

// A number is said as a person says a PR's number: two digits in one word,
// three as a digit and a pair, four as two pairs, five as a pair and three,
// a zero inside as "oh", round ones in hundreds or thousands.
func TestSpellNumberSaysANumberAsAPersonDoes(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "zero"},
		{7, "seven"},
		{11, "eleven"},
		{20, "twenty"},
		{42, "forty-two"},
		{100, "one hundred"},
		{105, "one oh five"},
		{300, "three hundred"},
		{346, "three forty-six"},
		{363, "three sixty-three"},
		{1000, "one thousand"},
		{1005, "ten oh five"},
		{1200, "twelve hundred"},
		{1234, "twelve thirty-four"},
		{2000, "two thousand"},
		{4512, "forty-five twelve"},
		{10000, "ten thousand"},
		{12000, "twelve thousand"},
		{12005, "twelve oh oh five"},
		{12045, "twelve oh forty-five"},
		{12100, "twelve one hundred"},
		{12104, "twelve one oh four"},
		{12363, "twelve three sixty-three"},
		{123456, "one twenty-three four fifty-six"},
		{-3, "minus three"},
	} {
		if got := SpellNumber(tc.n); got != tc.want {
			t.Errorf("SpellNumber(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// What names an item as said aloud: a PR by its repository's short name and
// its number, a task by its id, the factory's blocker as the factory; the
// names map renames a repository by its full or short name, in any case.
func TestWhatSaysTheRepositoryAndTheNumber(t *testing.T) {
	names := map[string]string{"example/helm-charts": "helm", "Widget": "the widget"}
	for _, tc := range []struct {
		it   needyou.Item
		want string
	}{
		{needyou.Item{Kind: needyou.KindPR, Repo: "example/talkable", PR: 12363}, "talkable twelve three sixty-three"},
		{needyou.Item{Kind: needyou.KindPR, Repo: "Example/Helm-Charts", PR: 346}, "helm three forty-six"},
		{needyou.Item{Kind: needyou.KindPR, Repo: "example/widget", PR: 9}, "the widget nine"},
		{needyou.Item{Kind: needyou.KindPR, Repo: "example/web_site", PR: 61}, "web site sixty-one"},
		{needyou.Item{Kind: needyou.KindTask, Task: 11, Repo: "example/talkable", PR: 12104}, "task eleven"},
		{needyou.Item{Kind: needyou.KindFactory, Key: "factory:disk"}, "the factory"},
	} {
		if got := What(tc.it, names); got != tc.want {
			t.Errorf("What(%+v) = %q, want %q", tc.it, got, tc.want)
		}
	}
}

// An age is said in words a person uses: minutes under an hour, hours under
// a day, days after.
func TestAgeSaysHowLongInWords(t *testing.T) {
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{20 * time.Second, ""},
		{time.Minute, "for 1 minute"},
		{40 * time.Minute, "for 40 minutes"},
		{time.Hour, "for 1 hour"},
		{100 * time.Minute, "for 2 hours"},
		{5*time.Hour + 10*time.Minute, "for 5 hours"},
		{26 * time.Hour, "for 1 day"},
		{75 * time.Hour, "for 3 days"},
	} {
		if got := Age(tc.d); got != tc.want {
			t.Errorf("Age(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}
