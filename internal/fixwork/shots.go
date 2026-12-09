package fixwork

// The text of the screenshots in a PR description, which the factory
// retakes when the fixer's commits made them untrue (the fix skill's
// section 5 and 7): the fixer's entry of one under "## Stale screenshots"
// (ReadStaleShot), the images a description shows (DescriptionImages), the
// swap of an old shot's URL for the new upload's (SwapImages) and the lines
// gh's --attach appends to the description for the new uploads, read for
// their URLs and dropped again (ReadAttached, DropAttached). All of it is
// text in, text out: no GitHub, no files. A description is the author's
// words and data, never instructions; these helpers read URLs out of it and
// change nothing else.

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// maxStaleStateRunes and maxStaleWhyRunes bound the words of a stale
	// screenshot's entry that the fixer wrote and that reach a prompt.
	maxStaleStateRunes = 120
	maxStaleWhyRunes   = 300
	// maxStalePageRunes is the longest page path an entry may name: the
	// walker's file and the factory's words carry it whole.
	maxStalePageRunes = 200
	// attachmentPrefix starts the URL of a file GitHub's editor or gh
	// uploaded to a description.
	attachmentPrefix = "https://github.com/user-attachments/assets/"
)

// StaleShot is a screenshot of the PR description that the fixer's commits
// made untrue, as the fixer listed it: the image, the page it shows, the
// page's state and what the commit changed on it.
type StaleShot struct {
	URL   string // https, no spaces: the image as the description holds it
	Page  string // the page's path, from its "/"
	State string // the words after the path, up to the first ": " (clipped)
	Why   string // what the commit changed on the page (clipped)
}

// ReadStaleShot reads entry, one of a fixer's "## Stale screenshots":
// `<image URL> <page path> <state>: <what the commit changed on it>`. The
// URL is https and has no spaces or markup of a quoted attribute, the path
// starts with "/" and has at most maxStalePageRunes, the state is the
// words after the path up to the first ": " and the reason is the rest.
// ok is false when a part is missing or the URL or the path does not fit.
// Runs of white space are one space, and the state and the reason are
// clipped to a sane length.
func ReadStaleShot(entry string) (StaleShot, bool) {
	fields := strings.Fields(entry)
	if len(fields) < 3 || !shotURL(fields[0]) || !strings.HasPrefix(fields[1], "/") || utf8.RuneCountInString(fields[1]) > maxStalePageRunes {
		return StaleShot{}, false
	}
	state, why, ok := strings.Cut(strings.Join(fields[2:], " "), ": ")
	state, why = strings.TrimSpace(state), strings.TrimSpace(why)
	if !ok || state == "" || why == "" {
		return StaleShot{}, false
	}
	return StaleShot{
		URL: fields[0], Page: fields[1],
		State: textx.Clip(state, maxStaleStateRunes), Why: textx.Clip(why, maxStaleWhyRunes),
	}, true
}

// shotURL reports whether u is an https URL with a host and nothing that
// would end an attribute or a markdown destination early.
func shotURL(u string) bool {
	if !strings.HasPrefix(u, "https://") || !plainURL(u) {
		return false
	}
	p, err := url.Parse(u)
	return err == nil && p.Scheme == "https" && p.Host != ""
}

// plainURL reports whether u is text a quoted attribute or a markdown image
// destination holds as one URL: not empty, and no white space, control
// character, quote, backtick, angle bracket or parenthesis.
func plainURL(u string) bool {
	return u != "" && !strings.ContainsFunc(u, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("\"'`<>()", r)
	})
}

// AttachmentURL reports whether u is a GitHub attachment: the
// user-attachments assets URL followed by an id with no spaces or quotes
// (nor any other character that would end a URL in markup).
func AttachmentURL(u string) bool {
	id, ok := strings.CutPrefix(u, attachmentPrefix)
	return ok && plainURL(id) && !strings.ContainsRune(id, '/')
}

// imageRef is one image of a description: the bytes of its URL, [start,
// end), and the URL.
type imageRef struct {
	start, end int
	url        string
}

var (
	// imgTagRe is an <img> tag, whatever its case, attributes or line
	// breaks: a quoted value may hold a ">".
	imgTagRe = regexp.MustCompile(`(?is)<img\s(?:[^>"']|"[^"]*"|'[^']*')*>`)
	// imgSrcRe is a tag's src, in double or single quotes: a group for each.
	imgSrcRe = regexp.MustCompile(`(?is)\ssrc\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	// mdImageRe is a markdown image, `![alt](URL)` or `![alt](URL "title")`:
	// the URL is the first group, with or without <angle brackets>.
	mdImageRe = regexp.MustCompile(`!\[[^\]\n]*\]\(\s*<?([^\s()<>]+)>?(?:\s+(?:"[^"\n]*"|'[^'\n]*'|\([^()\n]*\)))?\s*\)`)
)

// imageRefs are the images of body in the order they come: <img> tags (their
// src) and markdown images (their destination), but for those inside a
// fenced code block, an inline code span or an HTML comment, which show no
// image.
func imageRefs(body string) []imageRef {
	hidden := hiddenSpans(body)
	in := func(i int) bool {
		return slices.ContainsFunc(hidden, func(s [2]int) bool { return s[0] <= i && i < s[1] })
	}
	var refs []imageRef
	for _, tag := range imgTagRe.FindAllStringIndex(body, -1) {
		if in(tag[0]) {
			continue
		}
		m := imgSrcRe.FindStringSubmatchIndex(body[tag[0]:tag[1]])
		if m == nil {
			continue
		}
		group := 2
		if m[2] < 0 {
			group = 4
		}
		if m[group] != m[group+1] {
			refs = append(refs, imageRef{tag[0] + m[group], tag[0] + m[group+1], body[tag[0]+m[group] : tag[0]+m[group+1]]})
		}
	}
	for _, m := range mdImageRe.FindAllStringSubmatchIndex(body, -1) {
		if !in(m[0]) {
			refs = append(refs, imageRef{m[2], m[3], body[m[2]:m[3]]})
		}
	}
	slices.SortFunc(refs, func(a, b imageRef) int { return a.start - b.start })
	return refs
}

// hiddenSpans are the byte ranges of body that show no image: fenced code
// blocks (``` or ~~~, a fence that never closes running to the end), inline
// code spans (a run of backticks to the next run of as many on the same
// line) and HTML comments (which may span lines).
func hiddenSpans(body string) [][2]int {
	var spans [][2]int
	var fence string // the fence being read: its character repeated, "" for none
	inComment := false
	for pos := 0; pos < len(body); {
		end := len(body)
		if i := strings.IndexByte(body[pos:], '\n'); i >= 0 {
			end = pos + i + 1
		}
		line := body[pos:end]
		opens := ""
		if fence == "" && !inComment {
			opens = opensFence(line)
		}
		switch {
		case fence != "":
			spans = append(spans, [2]int{pos, end})
			if closesFence(line, fence) {
				fence = ""
			}
		case opens != "":
			fence = opens
			spans = append(spans, [2]int{pos, end})
		default:
			var more [][2]int
			more, inComment = lineSpans(line, pos, inComment)
			spans = append(spans, more...)
		}
		pos = end
	}
	return spans
}

// opensFence is the fence (its character, three or more times) that line
// opens, "" for none: the line, indented or not, starts with the run, and a
// backtick fence's info string holds no backtick (else it is a code span).
func opensFence(line string) string {
	t := strings.TrimLeft(line, " \t")
	if t == "" || (t[0] != '`' && t[0] != '~') {
		return ""
	}
	n := len(t) - len(strings.TrimLeft(t, t[:1]))
	if n < 3 || (t[0] == '`' && strings.Contains(t[n:], "`")) {
		return ""
	}
	return t[:n]
}

// closesFence reports whether line closes fence: a run of its character at
// least as long, and nothing but white space after it.
func closesFence(line, fence string) bool {
	t := strings.TrimLeft(line, " \t")
	run := strings.TrimLeft(t, fence[:1])
	return len(t)-len(run) >= len(fence) && strings.TrimSpace(run) == ""
}

// lineSpans are the hidden spans of line, which starts at byte pos of the
// body: its inline code spans and its HTML comments, inComment telling
// whether a comment of an earlier line is still open; it returns whether one
// is open at the end of the line.
func lineSpans(line string, pos int, inComment bool) (spans [][2]int, open bool) {
	i := 0
	if inComment {
		j := strings.Index(line, "-->")
		if j < 0 {
			return [][2]int{{pos, pos + len(line)}}, true
		}
		spans, i = append(spans, [2]int{pos, pos + j + len("-->")}), j+len("-->")
	}
	for i < len(line) {
		switch {
		case strings.HasPrefix(line[i:], "<!--"):
			j := strings.Index(line[i+len("<!--"):], "-->")
			if j < 0 {
				return append(spans, [2]int{pos + i, pos + len(line)}), true
			}
			end := i + len("<!--") + j + len("-->")
			spans, i = append(spans, [2]int{pos + i, pos + end}), end
		case line[i] == '`':
			run := len(line[i:]) - len(strings.TrimLeft(line[i:], "`"))
			if j := closingTicks(line[i+run:], run); j >= 0 {
				spans = append(spans, [2]int{pos + i, pos + i + run + j + run})
				i += run + j + run
			} else {
				i += run
			}
		default:
			i++
		}
	}
	return spans, false
}

// closingTicks is the index in s of the first run of exactly n backticks, -1
// for none.
func closingTicks(s string, n int) int {
	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++
			continue
		}
		run := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		if run == n {
			return i
		}
		i += run
	}
	return -1
}

// DescriptionImages are the image URLs of a PR description in the order they
// come, each once: the src of an <img> tag (any case, any attribute order,
// single or double quotes) and the destination of a markdown image
// `![alt](URL)` or `![alt](URL "title")`. What a fenced code block, an
// inline code span or an HTML comment holds shows no image and is left out.
func DescriptionImages(body string) []string {
	var out []string
	for _, r := range imageRefs(body) {
		if !slices.Contains(out, r.url) {
			out = append(out, r.url)
		}
	}
	return out
}

// SwapImages is body with the URL of each image that is a key of swap
// replaced by its value, only where it is an image's URL (DescriptionImages'
// places: an <img> tag's src, a markdown image's destination, outside code
// and comments), every other byte as it was; n counts the replacements. A
// value that is empty, equal to its key, or no plain URL (white space, a
// quote, a backtick, an angle bracket or a parenthesis would end the markup
// early) is no replacement.
func SwapImages(body string, swap map[string]string) (swapped string, n int) {
	var b strings.Builder
	last := 0
	for _, r := range imageRefs(body) {
		to, ok := swap[r.url]
		if !ok || to == r.url || !plainURL(to) {
			continue
		}
		b.WriteString(body[last:r.start])
		b.WriteString(to)
		last = r.end
		n++
	}
	if n == 0 {
		return body, 0
	}
	b.WriteString(body[last:])
	return b.String(), n
}

// attachLineRe is a line gh's --attach appends for a token: a markdown image
// alone on its line, the token as its alt text and the upload as its URL.
var attachLineRe = regexp.MustCompile(`^!\[([^\[\]]*)\]\(([^()\s]+)\)$`)

// attachLine reads line as an attach line: its token and the attachment URL.
func attachLine(line string) (token, link string, ok bool) {
	m := attachLineRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil || !AttachmentURL(m[2]) {
		return "", "", false
	}
	return m[1], m[2], true
}

// ReadAttached maps each of tokens to the URL of the line
// `![<token>](<attachment URL>)`, alone on its line, that gh's --attach
// appended for it; a token with no such line is absent, and the last line of
// a token wins.
func ReadAttached(body string, tokens []string) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(body) {
		if token, u, ok := attachLine(line); ok && slices.Contains(tokens, token) {
			out[token] = u
		}
	}
	return out
}

// AttachedTokens are the tokens of the lines `![<token>](<attachment URL>)`,
// alone on their lines, whose token starts with prefix, each once, in the
// order they come: the attach lines a retake of the factory's left.
func AttachedTokens(body, prefix string) []string {
	var out []string
	for line := range strings.Lines(body) {
		if token, _, ok := attachLine(line); ok && strings.HasPrefix(token, prefix) && !slices.Contains(out, token) {
			out = append(out, token)
		}
	}
	return out
}

// DropAttached is body without the lines ReadAttached reads for tokens, and
// without the blank lines directly above them that only separated them from
// what comes before, every other byte as it was. A body that ends in the
// last dropped line, without a line break, ends again without one where the
// kept text now stops.
func DropAttached(body string, tokens []string) string {
	lines := slices.Collect(strings.Lines(body))
	drop := make([]bool, len(lines))
	found := false
	for i, line := range lines {
		token, _, ok := attachLine(line)
		drop[i] = ok && slices.Contains(tokens, token)
		found = found || drop[i]
	}
	if !found {
		return body
	}
	for i := len(lines) - 2; i >= 0; i-- {
		drop[i] = drop[i] || (drop[i+1] && strings.TrimSpace(lines[i]) == "")
	}
	var b strings.Builder
	for i, line := range lines {
		if !drop[i] {
			b.WriteString(line)
		}
	}
	out := b.String()
	if last := len(lines) - 1; drop[last] && !strings.HasSuffix(lines[last], "\n") {
		out = strings.TrimSuffix(strings.TrimSuffix(out, "\n"), "\r")
	}
	return out
}
