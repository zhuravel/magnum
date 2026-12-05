// Package textx holds the small text helpers several packages share:
// clipping to a number of runes, the first line, a short commit SHA, plurals,
// thousands separators, durations in words, a time as a reader at now reads
// it (Clock), login folding and a CLI's dotted version. It imports only the
// standard library.
package textx

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// dotted is a dotted numeric version: digits, then a dot and digits at least
// once.
var dotted = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)+`)

// Version is the first dotted numeric version in s, as a CLI's version line
// says it ("2.1.336" of "2.1.336 (Claude Code)", "0.173.0" of "codex-cli
// 0.173.0"); "" when s holds none. A number with no dot is no version.
func Version(s string) string {
	return dotted.FindString(s)
}

// CompareVersions compares the dotted numeric versions a and b part by part,
// each part a number, a missing part counting as 0 ("1.0" is "1.0.0"): -1
// when a is older, 0 when they are equal, 1 when a is newer. ok is false,
// with 0, when either is not a dotted numeric version (digits between the
// dots, none empty).
func CompareVersions(a, b string) (int, bool) {
	pa, oka := versionParts(a)
	pb, okb := versionParts(b)
	if !oka || !okb {
		return 0, false
	}
	for i := range max(len(pa), len(pb)) {
		x, y := 0, 0
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1, true
			}
			return 1, true
		}
	}
	return 0, true
}

// versionParts are the numbers of the dotted version v, ok false when a part
// is empty or not a decimal number.
func versionParts(v string) ([]int, bool) {
	fields := strings.Split(v, ".")
	out := make([]int, 0, len(fields))
	for _, f := range fields {
		n, err := strconv.Atoi(f)
		if err != nil || strings.Trim(f, "0123456789") != "" { // Atoi takes a sign
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// Clip cuts s to at most n runes: a longer s becomes its first n-1 runes,
// spaces at their end dropped, and an ellipsis. n <= 0 means no limit.
// Normalizing s (trimming, collapsing spaces) is the caller's.
func Clip(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimRightFunc(string(r[:n-1]), unicode.IsSpace) + "…"
}

// FirstLine is the first line of s that is not blank, trimmed.
func FirstLine(s string) string {
	for line := range strings.Lines(s) {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

// ShortSHA is a commit SHA cut to 7 characters; a shorter string is kept.
func ShortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Plural is one when n is 1, otherwise many.
func Plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// Count is n and its noun: "1 file", "3 files".
func Count(n int, one, many string) string {
	return strconv.Itoa(n) + " " + Plural(n, one, many)
}

// Thousands writes n with a comma between each three digits: "4,412".
func Thousands(n int) string {
	s := strconv.Itoa(n)
	digits, sign := strings.CutPrefix(s, "-")
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	if sign {
		return "-" + digits
	}
	return digits
}

// DurationWords is d in words, as a question says it, in its two largest
// units at most and whole: "45 seconds", "30 minutes", "1 hour", "1 hour 30
// minutes", "2 days 3 hours". A negative d is its absolute value.
func DurationWords(d time.Duration) string {
	const day = 24 * time.Hour
	d = max(d, -d)
	switch {
	case d < time.Minute:
		return Count(int(d/time.Second), "second", "seconds")
	case d < time.Hour:
		return Count(int(d/time.Minute), "minute", "minutes")
	case d < day:
		return countPair(int(d/time.Hour), "hour", "hours", int(d%time.Hour/time.Minute), "minute", "minutes")
	}
	return countPair(int(d/day), "day", "days", int(d%day/time.Hour), "hour", "hours")
}

// Clock is when t was for a reader at now, both in local time: the time of
// day on now's date ("15:35"), else the date before it ("Nov 16 15:35"),
// never a weekday alone, which reads as this week's. It is the one form of
// a down period's since (internal/services' lines, both daemons' status
// and screens), and of the CLI's times.
func Clock(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if y, m, d := now.Date(); t.Year() == y && t.Month() == m && t.Day() == d {
		return t.Format("15:04")
	}
	return t.Format("Jan 2 15:04")
}

// countPair is n of a unit and, when m is not 0, m of the next one.
func countPair(n int, one, many string, m int, nextOne, nextMany string) string {
	s := Count(n, one, many)
	if m > 0 {
		s += " " + Count(m, nextOne, nextMany)
	}
	return s
}

// FoldLogin folds a GitHub login for comparison: case, surrounding spaces, a
// leading "@" and a "[bot]" suffix do not matter, so "@Talkable[bot]" and
// "talkable" fold the same.
func FoldLogin(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.TrimSuffix(strings.TrimPrefix(s, "@"), "[bot]")
}

// MatchLogins returns a test of whether a login is one of logins, as
// FoldLogin folds them; an empty login matches none.
func MatchLogins(logins []string) func(login string) bool {
	set := make(map[string]bool, len(logins))
	for _, l := range logins {
		if k := FoldLogin(l); k != "" {
			set[k] = true
		}
	}
	return func(login string) bool { k := FoldLogin(login); return k != "" && set[k] }
}

// StripTerminal is s without what a terminal acts on: CSI sequences (ESC
// [, parameters, a final byte: colours, the cursor), OSC sequences (ESC ],
// up to BEL or ESC \: titles, links), the two-byte escapes (ESC and one
// byte, a charset's ESC ( B with its byte), and every C0 control but the
// tab and the newline, a carriage return and DEL included. A sequence cut
// at the end of s is dropped. The text, Unicode included, stays.
func StripTerminal(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == 0x1b && i+1 < len(s) && s[i+1] == '[': // CSI: parameters and intermediates, then a final byte in @..~
			i += 2
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
		case c == 0x1b && i+1 < len(s) && s[i+1] == ']': // OSC: up to BEL or ST (ESC \)
			i += 2
			for i < len(s) && s[i] != 0x07 && !(s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\') {
				i++
			}
			if i < len(s) && s[i] == 0x1b {
				i++
			}
		case c == 0x1b && i+1 < len(s) && strings.IndexByte("()*+", s[i+1]) >= 0: // a charset: ESC ( B
			i += 2
		case c == 0x1b: // ESC and one byte (ESC = , ESC 7), or alone at the end
			i++
		case c == '\t' || c == '\n':
			b.WriteByte(c)
		case c < 0x20 || c == 0x7f:
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
