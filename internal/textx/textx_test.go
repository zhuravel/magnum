package textx

import (
	"testing"
	"time"
	"unicode/utf8"
)

func TestClipKeepsAtMostNRunesWithTheEllipsisLast(t *testing.T) {
	cases := []struct {
		s    string
		n    int
		want string
	}{
		{"short", 10, "short"},
		{"exactly", 7, "exactly"},
		{"hello world", 6, "hello…"},
		{"hello world", 7, "hello…"}, // the space before the ellipsis goes
		{"hello world", 8, "hello w…"},
		{"привіт світ", 5, "прив…"},
		{"日本語のテキスト", 4, "日本語…"},
		{"anything", 1, "…"},
		{"no limit", 0, "no limit"},
		{"no limit", -1, "no limit"},
		{"", 3, ""},
	}
	for _, c := range cases {
		got := Clip(c.s, c.n)
		if got != c.want {
			t.Errorf("Clip(%q, %d) = %q, want %q", c.s, c.n, got, c.want)
		}
		if c.n > 0 && utf8.RuneCountInString(got) > c.n {
			t.Errorf("Clip(%q, %d) = %q: more than %d runes", c.s, c.n, got, c.n)
		}
	}
}

func TestFirstLineIsTheFirstNonEmptyLineTrimmed(t *testing.T) {
	cases := map[string]string{
		"one\ntwo":           "one",
		"\n\n  two  \nthree": "two",
		"  only  ":           "only",
		"crlf\r\nnext":       "crlf",
		"":                   "",
		" \n\t\n":            "",
	}
	for s, want := range cases {
		if got := FirstLine(s); got != want {
			t.Errorf("FirstLine(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestShortSHAIsSevenCharacters(t *testing.T) {
	cases := map[string]string{
		"0123456789abcdef0123456789abcdef01234567": "0123456",
		"abcdef0":  "abcdef0",
		"abc":      "abc",
		"":         "",
		"abcdef01": "abcdef0",
	}
	for s, want := range cases {
		if got := ShortSHA(s); got != want {
			t.Errorf("ShortSHA(%q) = %q, want %q", s, got, want)
		}
	}
}

func TestPluralAndCount(t *testing.T) {
	for n, want := range map[int]string{0: "files", 1: "file", 2: "files", -1: "files"} {
		if got := Plural(n, "file", "files"); got != want {
			t.Errorf("Plural(%d) = %q, want %q", n, got, want)
		}
	}
	for n, want := range map[int]string{0: "0 commits", 1: "1 commit", 12: "12 commits"} {
		if got := Count(n, "commit", "commits"); got != want {
			t.Errorf("Count(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestThousandsPutsACommaBetweenEachThreeDigits(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 4412: "4,412", 1234567: "1,234,567", -1050: "-1,050"} {
		if got := Thousands(n); got != want {
			t.Errorf("Thousands(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestDurationWordsSaysTheTwoLargestWholeUnits(t *testing.T) {
	for d, want := range map[time.Duration]string{
		45 * time.Second: "45 seconds", time.Minute: "1 minute", 30 * time.Minute: "30 minutes",
		time.Hour: "1 hour", 90 * time.Minute: "1 hour 30 minutes", 2*time.Hour + 30*time.Second: "2 hours",
		24 * time.Hour: "1 day", 51 * time.Hour: "2 days 3 hours", -15 * time.Minute: "15 minutes",
	} {
		if got := DurationWords(d); got != want {
			t.Errorf("DurationWords(%s) = %q, want %q", d, got, want)
		}
	}
}

// A time is its time of day on the reader's date and its date on any other,
// never a weekday alone: in local time, whatever the zone.
func TestClockSaysTheTimeOfDayTodayAndTheDateOtherwise(t *testing.T) {
	now := time.Date(2026, time.November, 24, 15, 40, 0, 0, time.Local)
	for _, c := range []struct {
		t    time.Time
		want string
	}{
		{now.Add(-5 * time.Minute), "15:35"},
		{time.Date(2026, time.November, 24, 0, 0, 0, 0, time.Local), "00:00"},
		{now.AddDate(0, 0, -1), "Nov 23 15:40"},
		{now.AddDate(0, 0, -8), "Nov 16 15:40"},
		{now.AddDate(-1, 0, 0), "Nov 24 15:40"},
		{now.Add(time.Hour), "16:40"},
	} {
		if got := Clock(c.t, now); got != c.want {
			t.Errorf("Clock(%s, %s) = %q, want %q", c.t, now, got, c.want)
		}
	}
}

// Just after local midnight a since of 25 minutes before is yesterday's,
// and says its date: the factory status's needs-you line and its task
// rows' held line read it alike (one formatter), whatever the test's zone.
// The clock is the zone's own 00:06, never a zone literal.
func TestClockJustAfterMidnightSaysYesterdaysDate(t *testing.T) {
	now := time.Date(2026, time.November, 24, 0, 6, 0, 0, time.Local)
	since := now.Add(-25 * time.Minute)
	if got := Clock(since, now); got != "Nov 23 23:41" {
		t.Fatalf("Clock(%s, %s) = %q, want %q", since, now, got, "Nov 23 23:41")
	}
	if got := Clock(now.Add(-6*time.Minute), now); got != "00:00" {
		t.Fatalf("midnight itself %q, want today's 00:00", got)
	}
}

func TestFoldLoginDropsCaseAtAndBotSuffix(t *testing.T) {
	cases := map[string]string{
		"zhuravel":          "zhuravel",
		" @Zhuravel ":       "zhuravel",
		"Talkable[bot]":     "talkable",
		"@talkable[BOT]":    "talkable",
		"rev-ann":           "rev-ann",
		"":                  "",
		"[bot]":             "",
		"alice@example":     "alice@example",
		"@@alice":           "@alice",
		"bob-rev[bot][bot]": "bob-rev[bot]",
	}
	for s, want := range cases {
		if got := FoldLogin(s); got != want {
			t.Errorf("FoldLogin(%q) = %q, want %q", s, got, want)
		}
	}
}

// MatchLogins matches the logins as FoldLogin folds them; an empty login,
// or one that folds to nothing, matches none.
func TestMatchLoginsFoldsLikeFoldLogin(t *testing.T) {
	mine := MatchLogins([]string{"zhuravel", "talkable[bot]", ""})
	for login, want := range map[string]bool{"@Zhuravel": true, "zhuravel[bot]": true, "talkable": true, "TALKABLE[bot]": true,
		"rev-ann": false, "": false, "[bot]": false} {
		if got := mine(login); got != want {
			t.Errorf("mine(%q) = %v, want %v", login, got, want)
		}
	}
}

// A CI log is gh's raw output of a job whose tools colour it (FORCE_COLOR):
// StripTerminal drops the CSI and OSC sequences and every C0 control but
// the tab and the newline, a carriage return included, and keeps the text.
func TestStripTerminal(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[31mFAIL\x1b[0m spec/a_spec.rb":                  "FAIL spec/a_spec.rb",
		"\x1b[1;32m✓\x1b[39;49m ok\tdone\n":                   "✓ ok\tdone\n",
		"\x1b]8;;https://example.com\x07link\x1b]8;;\x07 end": "link end",
		"\x1b]0;title\x1b\\text":                              "text",
		"bell\x07 and cr\r\nnul\x00x":                         "bell and cr\nnulx",
		"\x1b[?25lcursor\x1b[?25h":                            "cursor",
		"plain text":                                          "plain text",
		"\x1b(Bcharset":                                       "charset",
		"cut \x1b[3":                                          "cut ",
	} {
		if got := StripTerminal(in); got != want {
			t.Errorf("StripTerminal(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVersionIsTheFirstDottedNumberInACLIsAnswer(t *testing.T) {
	for in, want := range map[string]string{
		"2.1.336 (Claude Code)":      "2.1.336",
		"codex-cli 0.173.0":          "0.173.0",
		"rex 1.0.1\ncommit: 0a1b2c3": "1.0.1",
		"hc 0.1.23":                  "0.1.23",
		"v2.5":                       "2.5",
		"build 42 of 3.4.5":          "3.4.5", // a lone number is no version
		"version 7":                  "",
		"":                           "",
		"1. done":                    "",
	} {
		if got := Version(in); got != want {
			t.Errorf("Version(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCompareVersionsComparesEachPartAsANumber(t *testing.T) {
	cases := []struct {
		a, b string
		want int
		ok   bool
	}{
		{"2.1.336", "2.1.295", 1, true},
		{"0.163.0", "0.173.0", -1, true},
		{"0.1.23", "0.1.23", 0, true},
		{"0.1.9", "0.1.23", -1, true}, // numbers, not text
		{"1.0", "1.0.0", 0, true},     // a missing part is 0
		{"1.0", "1.0.1", -1, true},
		{"1.0.1", "1", 1, true},
		{"", "1.0", 0, false},
		{"1.x", "1.0", 0, false},
		{"1.0", "1..0", 0, false},
		{"1.+2", "1.2", 0, false}, // a sign is no digit
	}
	for _, c := range cases {
		got, ok := CompareVersions(c.a, c.b)
		if got != c.want || ok != c.ok {
			t.Errorf("CompareVersions(%q, %q) = %d, %v, want %d, %v", c.a, c.b, got, ok, c.want, c.ok)
		}
	}
}
