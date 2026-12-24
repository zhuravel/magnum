package nudge

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/needyou"
)

var (
	ones = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven",
		"twelve", "thirteen", "fourteen", "fifteen", "sixteen", "seventeen", "eighteen", "nineteen"}
	tens = []string{"", "", "twenty", "thirty", "forty", "fifty", "sixty", "seventy", "eighty", "ninety"}
)

// pair says 0 to 99 as one word: "seven", "eleven", "forty-two".
func pair(n int) string {
	switch {
	case n < 20:
		return ones[n]
	case n%10 == 0:
		return tens[n/10]
	}
	return tens[n/10] + "-" + ones[n%10]
}

// group says three digits of a longer number as a person reads them: "one
// oh four" (104), "three sixty-three", "one hundred", "oh forty-five" (045),
// "oh oh five" (005).
func group(d string) string {
	head, tail := int(d[0]-'0'), int(d[1]-'0')*10+int(d[2]-'0')
	switch {
	case head == 0 && tail < 10:
		return "oh oh " + ones[tail]
	case head == 0:
		return "oh " + pair(tail)
	case tail == 0:
		return ones[head] + " hundred"
	case tail < 10:
		return ones[head] + " oh " + ones[tail]
	}
	return ones[head] + " " + pair(tail)
}

// SpellNumber says n as a person says a PR's or a task's number: two digits
// in one word ("forty-two"), three as a digit and a pair ("three
// sixty-three", "one oh five", "three hundred"), four as two pairs ("twelve
// thirty-four", "ten oh five", "twelve hundred", "two thousand"), five as a
// pair and three ("twelve one oh four", "twelve thousand"), and a longer one
// as its leading digits and the last three.
func SpellNumber(n int) string {
	if n < 0 {
		return "minus " + SpellNumber(-n)
	}
	d := fmt.Sprint(n)
	switch len(d) {
	case 1, 2:
		return pair(n)
	case 3:
		return group(d)
	case 4:
		hi, lo := n/100, n%100
		switch {
		case lo == 0 && hi%10 == 0:
			return ones[hi/10] + " thousand"
		case lo == 0:
			return pair(hi) + " hundred"
		case lo < 10:
			return pair(hi) + " oh " + ones[lo]
		}
		return pair(hi) + " " + pair(lo)
	}
	head, tail := d[:len(d)-3], d[len(d)-3:]
	var h int
	_, _ = fmt.Sscan(head, &h)
	if tail == "000" {
		return SpellNumber(h) + " thousand"
	}
	return SpellNumber(h) + " " + group(tail)
}

// repoName is how a repository is named aloud or in a notification: its
// entry in names (by "owner/name", else by name, in any case), else its
// short name, the part after the slash.
func repoName(repo string, names map[string]string) string {
	short := repo
	if _, after, ok := strings.Cut(repo, "/"); ok {
		short = after
	}
	for k, v := range names {
		if strings.EqualFold(k, repo) {
			return v
		}
	}
	for k, v := range names {
		if strings.EqualFold(k, short) {
			return v
		}
	}
	return short
}

// spokenName is a repository's name with its dashes, underscores and dots
// as spaces, which a voice reads as words.
func spokenName(name string) string {
	return strings.Join(strings.FieldsFunc(name, func(r rune) bool {
		return r == '-' || r == '_' || r == '.' || unicode.IsSpace(r)
	}), " ")
}

// What names item it aloud: a task by its id ("task eleven"), a PR by its
// repository's name (repoName, names renaming it) and its number
// ("talkable twelve three sixty-three"), the factory's own blocker as "the
// factory", a pause of the review daemon as "magnum"; "something" for an
// item none of those fit.
func What(it needyou.Item, names map[string]string) string {
	switch {
	case it.Kind == needyou.KindTask && it.Task > 0:
		return "task " + SpellNumber(int(it.Task))
	case it.Repo != "" && it.PR > 0:
		return spokenName(repoName(it.Repo, names)) + " " + SpellNumber(it.PR)
	case it.Kind == needyou.KindFactory:
		return "the factory"
	case it.Kind == needyou.KindPause:
		return "magnum"
	case it.Task > 0:
		return "task " + SpellNumber(int(it.Task))
	}
	return "something"
}

// Written names item it as a notification shows it: "talkable #12363",
// "task 11", "the factory", "magnum" (a pause).
func Written(it needyou.Item, names map[string]string) string {
	switch {
	case it.Kind == needyou.KindTask && it.Task > 0:
		return fmt.Sprintf("task %d", it.Task)
	case it.Repo != "" && it.PR > 0:
		return fmt.Sprintf("%s #%d", repoName(it.Repo, names), it.PR)
	case it.Kind == needyou.KindFactory:
		return "the factory"
	case it.Kind == needyou.KindPause:
		return "magnum"
	case it.Task > 0:
		return fmt.Sprintf("task %d", it.Task)
	}
	return it.Key
}

// Age says how long something has waited in words: "for 40 minutes",
// "for 2 hours", "for 3 days" (rounded to the nearest); "" under a minute.
func Age(d time.Duration) string {
	unit := func(n int, one string) string {
		if n == 1 {
			return "for 1 " + one
		}
		return fmt.Sprintf("for %d %ss", n, one)
	}
	switch {
	case d < time.Minute:
		return ""
	case d < time.Hour:
		return unit(int(d/time.Minute), "minute")
	case d < 24*time.Hour:
		return unit(int(d.Round(time.Hour)/time.Hour), "hour")
	}
	return unit(max(1, int(d.Round(24*time.Hour)/(24*time.Hour))), "day")
}

// clean is text for a line: on one line, without control characters and
// without Unicode's format characters (a right-to-left override, a
// zero-width joiner), which a title may hold to show or say other words
// than it seems to.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r):
			return ' '
		case unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// speakable is a line as a voice may read it: clean, and without square
// brackets.
// A PR's title and wait are not the operator's, and say reads "[[slnc
// 59000]]" as a minute of silence and "[[volm 0]]" as silence for the rest
// of the line; without the brackets they are words.
func speakable(s string) string {
	return clean(strings.NewReplacer("[", " ", "]", " ").Replace(s))
}

// spokenTopic is a topic as a voice reads it: without Topic's ellipsis and
// the punctuation it was cut at.
func spokenTopic(topic string) string {
	t := strings.ReplaceAll(clean(topic), "…", "")
	return strings.TrimRight(strings.TrimSpace(t), " ,;:.-")
}

// countWord says how many things, capitalized to open a sentence: "Three".
func countWord(n int) string {
	w := SpellNumber(n)
	return strings.ToUpper(w[:1]) + w[1:]
}
