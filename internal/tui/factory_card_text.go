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
// heading signs, one blank line between paragraphs, and the lines of a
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
		t = strings.NewReplacer("**", "", "__", "").Replace(strings.TrimSpace(t))
		t = strings.TrimSpace(strings.TrimLeft(t, "#"))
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
