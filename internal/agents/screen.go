package agents

// A pane's text as magnum's parsers read it (bridge T3). Claude Code draws
// its composer as "❯" and a no-break space (U+00A0, as it draws the gap
// after "⎿" too): herdr's read gives that as a plain space, a raw screen
// (Rex, herdr-core) keeps it. Go's \s, the parsers' [ \t] and boxChars take
// only ASCII, so on Rex and herdr-core composerLine never saw the composer:
// every Claude start waited the composer gate's 30 s and went into its
// trust fallback (the hc-1 trial, 2026-12-07), blockedLook read the screen
// as blocked, and a dialog whose cursor a no-break space followed was no
// dialog. So every parser of a pane's text reads it through screenText,
// which makes every Unicode space separator (category Zs) an ASCII space
// before any pattern runs: those that read lines through screenLines, and
// those that read the text whole (classify, detectTrustDialog's blocked
// rules) or split it their own way (bareComposer, which keeps a lone CR;
// paneError) through screenText itself. herdr's text, which carries plain
// spaces, reads as it did.

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// screenText is text, a pane's, with every Unicode space separator other
// than ASCII's (category Zs: U+00A0, U+1680, U+2000 to U+200A, U+202F,
// U+205F, U+3000) an ASCII space, every other byte as it is (an invalid
// one too); text with none comes back unchanged.
func screenText(text string) string {
	if !strings.ContainsFunc(text, otherSpace) {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if otherSpace(r) {
			b.WriteByte(' ')
		} else {
			b.WriteString(text[i : i+size])
		}
		i += size
	}
	return b.String()
}

// otherSpace reports whether r is a space separator other than ASCII's.
func otherSpace(r rune) bool { return r > unicode.MaxASCII && unicode.Is(unicode.Zs, r) }

// screenLines are the lines of a pane's text as the parsers read it
// (screenText), its carriage returns dropped.
func screenLines(text string) []string {
	return strings.Split(strings.ReplaceAll(screenText(text), "\r", ""), "\n")
}
