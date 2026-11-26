package factory

// A product question of the local review as the question card shows it (the
// operator's words of 2026-11-25: "I don't see a full question, it's
// truncated", "I don't see recommended answer"). The judge's finding is the
// question: its title is the question's text, its place (path:line) and its
// whole body the context, the body's own first line dropped when it is the
// title again (the judge's comment form starts with "**[P2] <title>**"), and
// its Fix, when it names one change and leaves nothing to the author, the
// recommendation "change it" with the Fix's first sentence as its why.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// questionContextMax bounds the context of a question raised from a
// finding: 16 KB, far past any finding's body (the judge's skill keeps a
// comment under 150 words, its reproduction about 25 lines), so it never
// cuts a real one; one it cuts says so and names the review file that
// keeps the whole finding.
const questionContextMax = 16 << 10

// keepIt is the answer to a product question of the local review that
// keeps the code as it is (its option's label).
const keepIt = "keep it"

// authorsCall is how the judge's Fix ends when it names options and leaves
// the choice to the PR's author: no recommendation follows from it.
const authorsCall = "This is the author's call."

// reviewQuestion is finding q of round `round` (cycle number n) as a
// question of the review stage: its title the text; its place on a line of
// its own, then its body without its title, as the context (findingBody,
// bounded by questionContextMax); the two ways on; and the recommendation its
// Fix gives (fixRecommendation), else none, with the reason.
func reviewQuestion(q ReviewItem, round, n int) QuestionFile {
	where := q.Path
	if q.Line > 0 {
		where += ":" + strconv.Itoa(q.Line)
	}
	context := strings.TrimSpace(strings.Join(nonBlank(where, findingBody(q)), "\n\n"))
	if len(context) > questionContextMax {
		cut := context[:questionContextMax]
		for !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		context = strings.TrimRight(cut, " \n") + fmt.Sprintf("\n\n(cut at 16 KB: the whole finding is in %s)", reviewFile(n))
	}
	qf := QuestionFile{Text: q.Title, Context: context,
		Options: []registry.Option{{Label: changeIt, Means: "the writer changes the code as the finding asks"},
			{Label: keepIt, Means: "the code stays as it is, and the finding is no defect"}},
		Evidence: fmt.Sprintf("round %d of the local review (%s)", round, reviewFile(n))}
	if why, ok := fixRecommendation(q.Body); ok {
		rec := 0
		qf.Recommended, qf.Why = &rec, why
	} else {
		qf.Why = why
	}
	return qf
}

// nonBlank are the strings of ss that are not blank.
func nonBlank(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// priorityTagRe is a finding's priority tag at the head of its title line
// ("[P2] ").
var priorityTagRe = regexp.MustCompile(`^\[P[0-3]\]\s*`)

// findingBody is finding q's body without its first line when that line
// is the finding's title again (markdown marks and the priority tag aside).
func findingBody(q ReviewItem) string {
	body := strings.TrimSpace(q.Body)
	first, rest, _ := strings.Cut(body, "\n")
	if QuestionKey(priorityTagRe.ReplaceAllString(strings.Trim(strings.TrimSpace(first), "*_# "), "")) == QuestionKey(q.Title) {
		return strings.TrimSpace(rest)
	}
	return body
}

// fixHeadRe is the head of a finding's Fix ("**Fix**", "**Fix:**",
// "**Fix**: <text>"), and boldHeadRe the head of any other part of it
// ("**Reproduce** (`app/chat.test.jsx:88`)").
var (
	fixHeadRe  = regexp.MustCompile(`^\*\*Fix:?\*\*:?\s*(.*)$`)
	boldHeadRe = regexp.MustCompile(`^\*\*[^*]+\*\*`)
)

// fixRecommendation is the recommendation a finding's body gives through
// its Fix: one that names a change and does not leave it to the author
// (authorsCall) recommends "change it", and why is the Fix's first sentence
// on one line. ok is false for none, and why then says why there is none.
func fixRecommendation(body string) (why string, ok bool) {
	fix := findingFix(body)
	switch {
	case fix == "":
		return "the review names no fix to recommend", false
	case strings.HasSuffix(fix, authorsCall):
		return "the review's fix leaves the choice to the author", false
	}
	if i := strings.Index(fix, ". "); i > 0 {
		fix = fix[:i+1]
	}
	return fix, true
}

// findingFix is the text of a finding's Fix on one line, markdown's marks
// aside: what follows its head up to the next part or the end, fenced code
// left out; "" for a body with none.
func findingFix(body string) string {
	var words []string
	in, fence := false, false
	for line := range strings.SplitSeq(body, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case !in:
			if m := fixHeadRe.FindStringSubmatch(t); m != nil {
				in = true
				words = append(words, strings.Fields(m[1])...)
			}
		case strings.HasPrefix(t, "```"):
			fence = !fence
		case fence:
		case boldHeadRe.MatchString(t):
			return plainWords(words)
		default:
			words = append(words, strings.Fields(t)...)
		}
	}
	return plainWords(words)
}

// plainWords are words on one line without markdown's emphasis marks.
func plainWords(words []string) string {
	return strings.NewReplacer("**", "", "__", "").Replace(strings.Join(words, " "))
}
