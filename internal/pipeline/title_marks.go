package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The judge's marks at the end of a finding's title, and a P3's suffix
// (skills/magnum-review/SKILL.md, sections 4 and 6). The registry tells
// where a finding comes from by the first two (store.FindingOrigin; a test
// holds these to it).
const (
	falloutMark  = "(in the fix for" // then the earlier finding's title and ")"
	missedMark   = "(missed earlier)"
	optionalMark = "(optional, no reply needed)"
)

// minMarkRunes is how much of its mark a title over the bound keeps at
// least (boundTitle): "(in the fix for", the first 22 runes of the earlier
// title, an ellipsis and the closing parenthesis.
const minMarkRunes = 40

// addTitleMarks copies into res, the judge's result read from file, the
// marks its titles lack: the judge ends a posted title with "(in the fix
// for <earlier title>)" or "(missed earlier)" and often leaves that out of
// the `title` of the same finding in the result's provenance (391 of 676
// marks from 2026-12-21 to 2026-12-24), which is where the registry reads
// it. The posted titles come from the review file beside the result file
// (agents.PostReviewFile, what the judge handed magnum post-review before
// it wrote its result). res then reads as if the judge had written the
// marks: its provenance, its FalloutP3 and its Raw, which the registry
// keeps. Only the result of a posted or a held review takes them, and one
// without a posted entry reads no review file. A review file that is
// missing, no regular file, too large or no JSON review changes no title:
// res.marksErr says why, and noteTitleMarks warns when the round records
// the findings.
func addTitleMarks(res *judgeResult, file string) {
	if (res.Status != statusPosted && res.Status != statusHeld) ||
		!slices.ContainsFunc(res.Provenance, func(f findingRecord) bool { return f.Verdict == store.FindingPosted }) {
		return
	}
	src := filepath.Join(filepath.Dir(file), agents.PostReviewFile)
	var review postedText
	b, err := fsx.ReadRegular(src, reviewFileMax)
	if err == nil && json.Unmarshal(b, &review) != nil {
		err = fmt.Errorf("%s is no JSON review", src) // never the decoder's words: they quote the file
	}
	if err != nil {
		res.marksErr = err
		return
	}
	raw, n := markedResult([]byte(res.Raw), review)
	if n == 0 {
		return
	}
	if marked, ok := parseResult(raw); ok {
		marked.marks = n
		*res = marked
	}
}

// noteTitleMarks says what addTitleMarks did to a posted round's result: a
// warning when the review file could not be read, an event with the number
// of titles that took a mark.
func (rd *round) noteTitleMarks(ctx context.Context, res *judgeResult) {
	switch {
	case res.marksErr != nil:
		rd.warn(ctx, "title marks: the findings keep the titles of the judge's result, the posted review's were not read: %v", res.marksErr)
	case res.marks > 0:
		rd.event(ctx, "info", "round.title_marks", fmt.Sprintf("%s took the mark of its posted title (%q or %q), which the judge's result left out",
			textx.Count(res.marks, "finding title", "finding titles"), falloutMark+" …)", missedMark), map[string]any{"titles": res.marks})
	}
}

// postedText is what the marks are read from in a review file
// (postreview.Review): the body, and each inline comment's place and text.
type postedText struct {
	Body     string `json:"body"`
	Comments []struct {
		Path string `json:"path"`
		Line int    `json:"line"`
		Body string `json:"body"`
	} `json:"comments"`
}

// markedResult is raw, a judge's result, with the mark of the posted review
// p in the title of each posted provenance entry that lacks it (marked),
// and how many titles changed; raw itself when none did. The rewritten
// result holds the same values, its entries in the same order and the keys
// of its objects sorted.
func markedResult(raw []byte, p postedText) ([]byte, int) {
	var top map[string]json.RawMessage
	var entries []json.RawMessage
	if json.Unmarshal(raw, &top) != nil || json.Unmarshal(top["provenance"], &entries) != nil {
		return raw, 0
	}
	n := 0
	for i, it := range entries {
		f, ok := parseFinding(it)
		if !ok || f.Verdict != store.FindingPosted {
			continue
		}
		title, ok := p.marked(f)
		var o map[string]json.RawMessage
		if !ok || json.Unmarshal(it, &o) != nil {
			continue
		}
		var err error
		if o["title"], err = rawJSON(title); err == nil {
			entries[i], err = rawJSON(o)
		}
		if err != nil {
			return raw, 0
		}
		n++
	}
	if n == 0 {
		return raw, 0
	}
	var err error
	if top["provenance"], err = rawJSON(entries); err != nil {
		return raw, 0
	}
	out, err := rawJSON(top)
	if err != nil {
		return raw, 0
	}
	return out, n
}

// rawJSON encodes v on one line, with <, > and & as written.
func rawJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(b.Bytes()), nil
}

// marked is the title of the posted finding f with the mark that its
// posted title carries (titleOf); ok is false when the review shows no
// such title, when it has no mark, and when the mark changes nothing in
// where the registry says f comes from (store.FindingOrigin): f's title
// has it already, or names a fix while the posted one says missed earlier.
// Nothing but the mark is copied: no other word of the review.
func (p postedText) marked(f findingRecord) (title string, ok bool) {
	mark := markIn(p.titleOf(f))
	if mark == "" {
		return "", false
	}
	title = withMark(f.Title, mark)
	return title, store.FindingOrigin(title) != store.FindingOrigin(f.Title)
}

// titleOf is the posted title of finding f, on one line: the bold title of
// the one inline comment at f's path and line; of several comments there,
// the one whose title holds f's own words (titleWords), when exactly one
// does; and with no comment there (a finding in the review body), f's own
// words with the mark that follows them in the body (bodyTitle). "" when
// the review shows none.
func (p postedText) titleOf(f findingRecord) string {
	words := titleWords(f.Title)
	var at []string
	if f.Path != "" && f.Line > 0 {
		for _, c := range p.Comments {
			if c.Line == f.Line && path.Clean(c.Path) == path.Clean(f.Path) {
				at = append(at, boldTitle(c.Body))
			}
		}
	}
	switch len(at) {
	case 0:
		return p.bodyTitle(words)
	case 1:
		return at[0]
	}
	holds := func(title string) bool { return words != "" && strings.Contains(title, words) }
	if i := slices.IndexFunc(at, holds); i >= 0 && !slices.ContainsFunc(at[i+1:], holds) {
		return at[i]
	}
	return ""
}

// bodyTitle is words, a finding's own title, with the mark that follows
// them in the review's body: on the first line that holds the words with a
// mark right after them, where only a P3's "(optional, no reply needed)"
// may stand between. A line that only names the finding (the body's count
// of the findings) gives none; "" when no line gives one.
func (p postedText) bodyTitle(words string) string {
	if words == "" {
		return ""
	}
	for line := range strings.Lines(p.Body) {
		rest := titleLine(line)
		for {
			_, after, found := strings.Cut(rest, words)
			if !found {
				break
			}
			rest = after
			after, _, _ = strings.Cut(after, "**") // the end of a bold title
			after = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(after), optionalMark))
			switch {
			case strings.HasPrefix(after, missedMark):
				return words + " " + missedMark
			case strings.HasPrefix(after, falloutMark):
				return words + " " + after
			}
		}
	}
	return ""
}

// boldTitle is the bold title a posted comment starts with, on one line:
// the text between the "**" its first line starts with and the next "**",
// or to the end of that line when the bold never closes. A closed mark right
// after the bold belongs to the title: five of 1,466 comments had it there.
// "" for a comment that starts with no bold.
func boldTitle(body string) string {
	rest, ok := strings.CutPrefix(textx.FirstLine(body), "**")
	if !ok {
		return ""
	}
	title, after, _ := strings.Cut(rest, "**")
	after = titleLine(after)
	if mark := markIn(after); mark != "" && strings.HasPrefix(after, mark) {
		title += " " + mark
	}
	return titleLine(title)
}

// markIn is the judge's mark in title: "(in the fix for <earlier title>)"
// up to its closing parenthesis, the parentheses of the earlier title
// counted, or to the end of a title that never closes it, closed here;
// else "(missed earlier)"; "" for a title without a mark.
func markIn(title string) string {
	if i := strings.Index(title, falloutMark); i >= 0 {
		rest, depth := title[i:], 0
		for j, r := range rest {
			switch r {
			case '(':
				depth++
			case ')':
				if depth--; depth == 0 {
					return rest[:j+1]
				}
			}
		}
		return strings.TrimSpace(rest) + ")"
	}
	if strings.Contains(title, missedMark) {
		return missedMark
	}
	return ""
}

// titleWords are a title's own words: what stands before the judge's marks
// and a P3's "(optional, no reply needed)", without the ellipsis of a title
// cut at its bound.
func titleWords(title string) string {
	for _, m := range []string{falloutMark, missedMark, optionalMark} {
		title, _, _ = strings.Cut(title, m)
	}
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(title), "…"))
}

// withMark is title with mark where the judge writes it: after the title's
// words and before a P3's "(optional, no reply needed)", within the bound
// (boundTitle).
func withMark(title, mark string) string {
	words, rest, optional := strings.Cut(title, optionalMark)
	s := strings.TrimSpace(words) + " " + mark
	if optional {
		s += " " + optionalMark + rest
	}
	return boundTitle(strings.TrimSpace(s))
}

// boundTitle holds a title of one line to maxTitleRunes. A longer title
// without a mark is cut there, with an ellipsis. One with a mark keeps it,
// and loses what follows it: "(missed earlier)" stays whole and the title's
// own words are cut; "(in the fix for <earlier title>)" keeps its
// parentheses and gives up the end of the earlier title first, down to
// minMarkRunes ("(in the fix for An older request repl…)"), and only then
// are the title's own words cut. So where a finding comes from
// (store.FindingOrigin) never depends on a title's length.
func boundTitle(s string) string {
	if utf8.RuneCountInString(s) <= maxTitleRunes {
		return s
	}
	i := strings.Index(s, falloutMark)
	if i < 0 {
		i = strings.Index(s, missedMark)
	}
	if i < 0 {
		return textx.Clip(s, maxTitleRunes)
	}
	words, mark := strings.TrimSpace(s[:i]), markIn(s[i:])
	if words == "" {
		return clipMark(mark, maxTitleRunes)
	}
	mark = clipMark(mark, max(maxTitleRunes-1-utf8.RuneCountInString(words), min(utf8.RuneCountInString(mark), minMarkRunes)))
	return textx.Clip(words, maxTitleRunes-1-utf8.RuneCountInString(mark)) + " " + mark
}

// clipMark cuts a mark to at most n runes (n at least minMarkRunes): "(in
// the fix for <earlier title>)" loses the end of the earlier title, to an
// ellipsis before its closing parenthesis. "(missed earlier)" is shorter
// than any n.
func clipMark(mark string, n int) string {
	if utf8.RuneCountInString(mark) <= n {
		return mark
	}
	earlier := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(mark, falloutMark), ")"))
	return falloutMark + " " + textx.Clip(earlier, n-utf8.RuneCountInString(falloutMark)-2) + ")"
}
