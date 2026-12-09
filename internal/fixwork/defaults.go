package fixwork

// The defaults a fixer takes on the author's calls (DECISIONS "The fixer
// takes the safer option of an author's call and goes on, and a
// colleague's change request gets one answer and a new review request";
// skills/magnum-fix/SKILL.md, section 4, step 7): a call whose options
// include one that is clearly smaller and safer, and that is in none of
// the stop classes (new storage, reversing the operator's own decision, two
// reviewers who disagree), is the fixer's to settle when its prompt says
// so. It takes that option, replies in the finding's thread how the author
// picks the other one, and lists the call under "## Defaults taken", never
// under "## Needs you": the loop records it, holds nothing on it, and lists
// it as information with its thread, which `magnum fix --decide` takes once
// the loop ended. Also the fixer's judgment of a person's review body in
// "## Other reviewers" (JudgedReviews), on which the look answers that body
// once every thread of its review has an answer.

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/textx"
)

// DefaultCall is an author's call whose clearly smaller and safer option
// a fixer took by default (the report's "## Defaults taken"): the id of its
// thread's first comment, the thread's link, magnum's priority of the
// finding ("" for another reviewer's item), its place (path:line), and when
// the settle took it (At). It holds nothing: the loop neither waits on it
// nor ends needing you for it, and a re-review that keeps it open counts
// it out of the loop's work. The author's own word in its thread after At
// is a decision on it (the fixer's calls), which `magnum fix --decide`
// posts once the loop ended, and the next fixer builds.
type DefaultCall struct {
	Thread   int64     `json:"thread"`
	URL      string    `json:"url"`
	Priority string    `json:"priority,omitempty"`
	Place    string    `json:"place,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// DefaultEntry reads entry, one of a fixer's "## Defaults taken", as a
// default may be one: a call in a thread (its first comment's id) at a
// path and line, with magnum's priority or none (another reviewer's item);
// ok is false for any other entry, which holds as a Needs you entry does.
// Whether the thread is one the fixer could take a default in is the
// settle's to read.
func DefaultEntry(entry string) (n NeedsYouEntry, id int64, ok bool) {
	n, ok = ReadNeedsYouEntry(entry)
	id, err := strconv.ParseInt(n.ID, 10, 64)
	if !ok || err != nil || id <= 0 || !strings.Contains(n.Place, ":") {
		return n, id, false
	}
	return n, id, true
}

// CallBody reports whether body, a comment of magnum's, is a finding at
// priority (P0 to P3) whose Fix ends with the author's call
// (HasAuthorsCall: its apostrophe typed or typographic), as a default in
// magnum's thread must be.
func CallBody(body, priority string) bool {
	return priority != "" && strings.HasPrefix(strings.TrimSpace(body), "**["+priority+"]") && HasAuthorsCall(body)
}

// MergeDefaults is calls with found added, by thread: a later default in a
// thread takes the place of an earlier one there.
func MergeDefaults(calls, found []DefaultCall) []DefaultCall {
	out := make([]DefaultCall, 0, len(calls)+len(found))
	for _, c := range calls {
		if !slices.ContainsFunc(found, func(f DefaultCall) bool { return f.Thread == c.Thread }) {
			out = append(out, c)
		}
	}
	return append(out, found...)
}

// DefaultLinks are the calls' links.
func DefaultLinks(calls []DefaultCall) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		out[i] = c.URL
	}
	return out
}

// DefaultsWords names calls, the defaults a fixer took on PR ref (as `magnum
// fix` names it), as information, with how you pick the other option: "1
// default taken (the fixer took the safer option of your call; `magnum fix
// example/shop#7 --decide <thread>="<your choice>"` picks the other one):
// <link>"; "" for none.
func DefaultsWords(calls []DefaultCall, ref string) string {
	if len(calls) == 0 {
		return ""
	}
	return fmt.Sprintf("%s (the fixer took the safer option of your %s; `magnum fix %s --decide <thread>=\"<your choice>\"` picks the other "+
		"one): %s", textx.Count(len(calls), "default taken", "defaults taken"), textx.Plural(len(calls), "call", "calls"), ref,
		strings.Join(DefaultLinks(calls), ", "))
}

// DefaultCalls are calls, the defaults a fixer took on PR ref (as `magnum
// fix` names it), as a card lists them, information and no call of yours:
// each with its thread and link, and how you pick the other option ("the
// fixer took the safer option of your call by default; `magnum fix
// example/shop#7 --decide 4100000001="<your choice>"` picks the other
// one").
func DefaultCalls(calls []DefaultCall, ref string) []attention.FixCall {
	out := make([]attention.FixCall, 0, len(calls))
	for _, c := range calls {
		out = append(out, attention.FixCall{Thread: strconv.FormatInt(c.Thread, 10), URL: c.URL, Action: fmt.Sprintf("the fixer took the "+
			"safer option of your call by default; `magnum fix %s --decide %d=\"<your choice>\"` picks the other one", ref, c.Thread)})
	}
	return out
}

// judgedRe reads a fixer's "## Other reviewers" line of a review body: its
// id (group 1) and what it did (group 2), after its author and the place
// "review" (skills/magnum-fix/SKILL.md, section 7).
var judgedRe = regexp.MustCompile(`^(\d{1,20}) +\S+ +review: +(.+)$`)

// The fixer's words for a review body it judged to ask for nothing, and
// for one it was given waiting for the author (no judgment of its own) or
// that someone answered (none needed).
const (
	asksForNothing  = "no reply: asks for nothing"
	waitsForAuthor  = "no reply: waits for the author"
	answeredAlready = "no reply: answered"
)

// JudgedReviews reads lines, a fixer's "## Other reviewers" (its
// FixReport.Others), for its judgment of review bodies: nothing are those
// it judged to ask for nothing (`no reply: asks for nothing`: all the body
// asks is in its review's inline threads), other those it judged otherwise
// (a reply of its own, a call under Needs you, a reply that failed). A
// body it left waiting for the author or found answered is in neither: it
// judged nothing of it.
func JudgedReviews(lines []string) (nothing, other []int64) {
	for _, line := range lines {
		m := judgedRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		id, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			continue
		}
		did := strings.ToLower(strings.TrimSpace(m[2]))
		switch {
		case strings.HasPrefix(did, asksForNothing):
			nothing = append(nothing, id)
		case strings.HasPrefix(did, waitsForAuthor), strings.HasPrefix(did, answeredAlready):
		default:
			other = append(other, id)
		}
	}
	return nothing, other
}
