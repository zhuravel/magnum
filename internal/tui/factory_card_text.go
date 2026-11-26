package tui

// A question's context as the question card reads it: the factory's
// questions from the local review carry the judge's whole finding in
// markdown (its place, its body, its reproduction in a fenced block, its
// Fix), and the card draws it as text: no emphasis marks or heading signs,
// a code block indented two cells and cut into the width rather than
// wrapped at its words, the question's title and its place once each.

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// placeLeadRe is the head of a context an older build wrote, the place
// and the body on one line ("app/credit.rb:12: **[P2] <title>** …").
var placeLeadRe = regexp.MustCompile(`^([^\s:]+:\d+): (.*)$`)

// priorityLeadRe is a finding's priority tag at the head of its title
// ("[P2] ").
var priorityLeadRe = regexp.MustCompile(`^\[P[0-3]\]\s*`)

// questionContext is context, the context of question text, with the title
// that context repeats left out: its first line when it is the title (its
// marks and priority tag aside), and the title after the place of a
// context an older build wrote on one line, the place kept on its own.
func questionContext(text, context string) string {
	first, rest, _ := strings.Cut(context, "\n")
	place := ""
	if m := placeLeadRe.FindStringSubmatch(strings.TrimSpace(first)); m != nil {
		place, first = m[1], m[2]
	}
	if sameTitle(first, text) {
		first = ""
	}
	return strings.TrimSpace(strings.Join(nonBlankLines(place, first, rest), "\n"))
}

// sameTitle reports whether line is title, its markdown marks and its
// priority tag aside.
func sameTitle(line, title string) bool {
	norm := func(s string) string {
		s = priorityLeadRe.ReplaceAllString(strings.Trim(strings.TrimSpace(s), "*_#` "), "")
		return strings.ToLower(strings.TrimRight(strings.Join(strings.Fields(s), " "), ".?!:; "))
	}
	return title != "" && norm(line) == norm(title)
}

// nonBlankLines are the strings of ss that are not blank.
func nonBlankLines(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// readableLines are the lines of markdown s at width: each paragraph line
// wrapped at its words, without its emphasis marks (** and __) or its
// heading signs (plainLine: a code span keeps its marks, and a line's
// "#123" is no heading), one blank line between paragraphs, and the lines of a
// fenced code block indented two cells, cut into the width (a cut line goes
// on four cells in). Nothing is left out.
func readableLines(s string, width int) []string {
	width = max(width, 8)
	var out []string
	fence, blank := false, false
	for line := range strings.SplitSeq(s, "\n") {
		t := strings.TrimRight(line, " \t")
		switch {
		case strings.HasPrefix(strings.TrimSpace(t), "```"):
			fence = !fence
			continue
		case fence:
			out = append(out, cutLine("  "+t, width)...)
			blank = false
			continue
		}
		t = plainLine(strings.TrimSpace(t))
		if t == "" {
			if !blank && len(out) > 0 {
				out = append(out, "")
			}
			blank = true
			continue
		}
		blank = false
		out = append(out, wrapText(t, width, 0)...)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

// headingRe is the head of a markdown heading: one to six "#" and a space,
// or alone on the line; a "#" a word follows ("#123 is open") is text.
var headingRe = regexp.MustCompile(`^#{1,6}(?:\s+|$)`)

// plainLine is markdown line t, trimmed, as text: its heading signs and its
// emphasis marks (** and __) dropped, but never what a code span holds (its
// backticks and its text stay: `__init__`, `a ** b`), nor a __ between two
// letters or digits (snake__case).
func plainLine(t string) string {
	t = headingRe.ReplaceAllString(t, "")
	var b strings.Builder
	for i := 0; i < len(t); {
		switch {
		case t[i] == '`':
			n := tickRun(t, i)
			end := i + n
			if j := closingTicks(t, end, n); j >= 0 {
				end = j + n
			}
			b.WriteString(t[i:end])
			i = end
		case strings.HasPrefix(t[i:], "**"), strings.HasPrefix(t[i:], "__") && !inWord(t, i):
			i += 2
		default:
			b.WriteByte(t[i])
			i++
		}
	}
	return strings.TrimSpace(b.String())
}

// tickRun is the length of the run of backticks in s at i.
func tickRun(s string, i int) int {
	n := 0
	for i+n < len(s) && s[i+n] == '`' {
		n++
	}
	return n
}

// closingTicks is where the next run of exactly n backticks starts in s at
// or after from, the end of a code span its opening run of n began; -1 for
// none (the opening run is text).
func closingTicks(s string, from, n int) int {
	for i := from; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		m := tickRun(s, i)
		if m == n {
			return i
		}
		i += m
	}
	return -1
}

// inWord reports whether the two bytes at i of s stand between two letters
// or digits (a byte of a multibyte rune counts as a letter's).
func inWord(s string, i int) bool {
	word := func(c byte) bool {
		return c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	return i > 0 && i+2 < len(s) && word(s[i-1]) && word(s[i+2])
}

// cutLine is line cut into lines of width cells at most, each line after
// the first four cells in.
func cutLine(line string, width int) []string {
	if ansi.StringWidth(line) <= width {
		return []string{line}
	}
	out := []string{ansi.Truncate(line, width, "")}
	rest := ansi.TruncateLeft(line, width, "")
	for rest != "" {
		part := ansi.Truncate("    "+rest, width, "")
		out = append(out, part)
		rest = ansi.TruncateLeft(rest, width-4, "")
	}
	return out
}

// plural is n and noun, with an s unless n is 1.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}
