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
	"github.com/zhuravel/magnum/internal/github"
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

// LocalDefault is a default a fixer took on a finding of the factory's
// local review (an entry under "## Defaults taken" that ReadLocalEntry
// reads: F1, F2, ... of the round a held turn handed it): its local id,
// priority ("" for none) and place, the fixer's report (Report), and when
// the settle took it (At). No thread on GitHub carries it, so only that
// report says what the fixer took and the other option, and `magnum fix
// --decide` has no thread to take. It holds nothing all the same (the
// operator's decision of 2026-12-09): the loop goes on, and its words name
// it as information (LocalDefaultsWords), so that you can reverse it.
type LocalDefault struct {
	ID       string    `json:"id"`
	Priority string    `json:"priority,omitempty"`
	Place    string    `json:"place"`
	Report   string    `json:"report,omitempty"`
	At       time.Time `json:"at,omitzero"`
}

// name is the default's finding: "F1 P2 app/a.rb:19".
func (d LocalDefault) name() string {
	if d.Priority == "" {
		return d.ID + " " + d.Place
	}
	return d.ID + " " + d.Priority + " " + d.Place
}

// MergeLocalDefaults is defaults with found added: a later default of the
// same local id in the same report (a settle run again) takes the place of
// the earlier one; the same id in another cycle's report is another
// finding.
func MergeLocalDefaults(defaults, found []LocalDefault) []LocalDefault {
	same := func(a, b LocalDefault) bool { return a.ID == b.ID && a.Report == b.Report }
	out := make([]LocalDefault, 0, len(defaults)+len(found))
	for _, d := range defaults {
		if !slices.ContainsFunc(found, func(f LocalDefault) bool { return same(f, d) }) {
			out = append(out, d)
		}
	}
	return append(out, found...)
}

// LocalDefaultsWords names defaults, the defaults fixers took on local
// findings, as information, with the reports that say the other options:
// "1 default on a local finding: F1 P2 app/a.rb:19 (it holds nothing; the
// fixer's report names the other option: <report>)"; "" for none. The words
// count the reports, never the fixers: one role writes every cycle's report,
// so two reports are "the reports".
func LocalDefaultsWords(defaults []LocalDefault) string {
	if len(defaults) == 0 {
		return ""
	}
	names := make([]string, len(defaults))
	var reports []string
	for i, d := range defaults {
		names[i] = d.name()
		if d.Report != "" && !slices.Contains(reports, d.Report) {
			reports = append(reports, d.Report)
		}
	}
	s := fmt.Sprintf("%s: %s (%s nothing", textx.Count(len(defaults), "default on a local finding", "defaults on local findings"),
		strings.Join(names, ", "), textx.Plural(len(defaults), "it holds", "they hold"))
	if len(reports) > 0 {
		s += fmt.Sprintf("; %s %s: %s", textx.Plural(len(reports), "the fixer's report names", "the reports name"),
			textx.Plural(len(defaults), "the other option", "the other options"), strings.Join(reports, ", "))
	}
	return s + ")"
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

// remarkJudgedRe reads a fixer's "## Other reviewers" line of a review body
// or a conversation comment: its id (group 1), its author (group 2), its
// place, "review" or "comment" (group 3), and what it did (group 4)
// (skills/magnum-fix/SKILL.md, section 7).
var remarkJudgedRe = regexp.MustCompile(`^(\d{1,20}) +(\S+) +(review|comment): +(.+)$`)

// JudgedRemark is a fixer's "## Other reviewers" line of a review body or
// a conversation comment: the id, the author and the place (ItemReview or
// ItemComment) that the line names.
type JudgedRemark struct {
	ID     int64
	Author string
	Kind   string
}

// Names reports whether j is the line of r: the same id, the same place
// and the same author (github.SameLogin, an "@" before it dropped). A line
// whose author or place is not r's names nothing.
func (j JudgedRemark) Names(r ExternalRemark) bool {
	return j.ID == r.ID && j.Kind == r.Kind && github.SameLogin(strings.TrimPrefix(j.Author, "@"), r.Author)
}

// RemarksNothing reads lines, a fixer's "## Other reviewers" (its
// FixReport.Others), for the review bodies and conversation comments it
// judged to ask for nothing (`no reply: asks for nothing`: a bot's status or
// summary, a thanks, a body whose asks are all in its review's threads),
// each with the author and place its line names (JudgedRemark.Names). A
// thread, and an item it replied to, left waiting or found answered, is
// none.
func RemarksNothing(lines []string) []JudgedRemark {
	var out []JudgedRemark
	for _, line := range lines {
		m := remarkJudgedRe.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(m[4])), asksForNothing) {
			continue
		}
		if id, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			out = append(out, JudgedRemark{ID: id, Author: m[2], Kind: m[3]})
		}
	}
	return out
}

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
