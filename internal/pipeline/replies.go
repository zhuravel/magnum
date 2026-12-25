package pipeline

// The reply contract (skills/magnum-review/SKILL.md section 6): a re-review
// reads the inline threads its reviewer login started on the PR, classifies
// every reply by its first clause (ClassifyReply) and hands them to the judge
// as a file next to the candidate reports. Replies are PR content, so the
// prompt names the file and the counts, never the text.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/textx"
)

// Reply classes (agents.ThreadReply.Class).
const (
	ReplyFixed   = "fixed"
	ReplyNotABug = "not a bug"
	ReplyWontFix = "won't fix"
	ReplyOther   = "other"
)

const (
	// replyExcerptMax bounds a reply's body in the threads file, in characters.
	replyExcerptMax = 600
	// findingLineMax bounds a thread's finding line, in characters.
	findingLineMax = 200
	// ThreadsFile is the threads file in the round's report directory.
	ThreadsFile = "review-threads.json"
)

// ThreadLister is implemented by a GitHub client that lists a pull request's
// review threads with their comments (github.Client.ReviewThreads).
// Optional: without it a re-review names no threads file and the judge reads
// the replies itself.
type ThreadLister interface {
	ReviewThreads(ctx context.Context, owner, repo string, number int) ([]github.Thread, error)
}

var (
	// replyAgentPrefix is the tag an agent puts before every reply it writes:
	// "(Claude)" from the team's resolve-review skill, "[Codex]" and the like.
	replyAgentPrefix = regexp.MustCompile(`(?i)^[(\[](?:claude|codex|copilot|cursor|gemini|devin|agent|bot|ai)(?:[ -][a-z]+)?[)\]]:?`)
	// replyClauseEnd splits a reply's first paragraph into clauses: at a
	// sentence end, a comma, colon or semicolon (with any closing markup), a
	// dash and a line break. Dots inside "v1.2" or a URL's colon do not split.
	replyClauseEnd = regexp.MustCompile("[.!?;:,]+[*_`)\\]]*(?:\\s+|$)|\\s+-{1,2}\\s+|\\s*[–—]+\\s*|\\n+")
	// replyClauseLead is what may precede a verdict in its clause: a
	// conjunction ("but out of scope") and a subject ("this is intentional",
	// "it was already addressed", "that's incorrect").
	replyClauseLead = regexp.MustCompile(`(?i)^(?:(?:but|and|so)\s+)?(?:(?:this|that|it)(?:'s|\s+(?:is|was|has\s+been))\s+)?(?:now\s+)?`)
	// replyRe is the comment an agent answers, before the reply's first
	// word: "Re 4100000001:".
	replyRe = regexp.MustCompile(`(?i)^re\s+#?\d+\s*:`)
	// replyAck is a clause that acknowledges without a verdict ("Good catch",
	// "Valid", "Analyzed", "Noted", "Low priority", "Low priority (Net 0)",
	// "Correction", "You're right"): the verdict follows.
	replyAck = regexp.MustCompile(`(?i)^(?:(?:good|nice|great)\s+(?:catch|find|point|call)|valid(?:\s+(?:point|concern|finding|catch))?|` +
		`analy[sz]ed|noted|low\s+priority(?:\s*\([^)]*\)?)?|thanks?(?:\s+you)?|agreed|true|right|correct|confirmed|acknowledged|fair(?:\s+(?:point|enough))?|` +
		`yes|yep|ok(?:ay)?|sure|investigated|checked|verified|reviewed|correction|you(?:'re|\s+are)\s+(?:right|correct))$`)
	// replyConfirms is a first clause that acknowledges with more words than
	// replyAck's "Confirmed": "Confirmed with your spec (2 frames)",
	// "Confirmed both cases with failing specs". What follows it may
	// describe the defect ("the page now shows two totals"), so only a
	// verdict counts after it, never a change it describes (replyChanged),
	// and "fixed" only with its commit (replyFixedIn): "Fixed costs are
	// counted twice" is the defect too.
	replyConfirms = regexp.MustCompile(`(?i)^confirmed\s`)
	// replyNotHere is a clause (replyClauseLead dropped) that says only where
	// the change is not: "Not in this PR".
	replyNotHere = regexp.MustCompile(`(?i)^not\s+in\s+this\s+(?:pr|push|round)$`)
	// replyCommit is a commit's sha.
	replyCommit = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	// replyUndoes anywhere in a reply may take an earlier fix back:
	// "reverted in 1a2b3c4", "I took the fix out again", "it is not fixed
	// there" (threadAnswer). evidence.sh has the same words (UNDOES).
	replyUndoes = regexp.MustCompile(`(?i)\b(?:revert(?:ed|ing)?|taken\s+back|t(?:ook|aken)\b.*\b(?:back|out)|undid|undone|rolled\s+back|not\s+(?:yet\s+)?fixed)\b`)
	// replyTakenBack is a reply's first clause that takes a change the
	// finding asked for back in a commit: "Taken back in 1a2b3c4", "Reverted
	// in 1a2b3c4". After an acknowledgement ("Good catch, reverted in
	// 1a2b3c4") it may be the fix, so it claims nothing there.
	replyTakenBack = regexp.MustCompile("(?i)^(?:taken\\s+back|reverted)\\s+in\\s+`?[0-9a-f]{7,40}\\b")
	// replyLowPriority is the acknowledgement that declines the fix unless a
	// clause says it was made.
	replyLowPriority = regexp.MustCompile(`(?i)^low\s+priority\b`)
	// replyClasses match a verdict clause (replyClauseLead dropped), in order:
	// a clause that starts with "fixed" is ReplyFixed though it ends in "for
	// now".
	replyClasses = []struct {
		class string
		re    *regexp.Regexp
	}{
		{ReplyFixed, regexp.MustCompile("(?i)^(?:(?:already\\s+)?(?:fixed|done|addressed|applied)\\b|confirmed\\s+and\\s+fixed\\s+in\\s+`?[0-9a-f]{7,40}\\b|" +
			"(?:|.*\\b(?:is|are|was|were|been)\\s+)(?:already\\s+|now\\s+)?(?:covered\\s+in|resolved\\s+(?:by|in)|(?:added|removed)\\s+in|(?:closed|resolved)\\s+by\\s+.+?\\s+in)\\s+`?[0-9a-f]{7,40}\\b|" +
			"(?:|.*\\b(?:is|are|was|were|been|now|also|landed)\\s+)on\\s+this\\s+branch\\s+as\\s+`?[0-9a-f]{7,40}\\b|" +
			"follow(?:ed)?[- ]?up\\s+(?:in\\s+)?`?[0-9a-f]{7,40}\\b)")},
		{ReplyNotABug, regexp.MustCompile(`(?i)^(?:(?:not\s+a\s+bug|by\s+design|(?:as\s+)?intended|intentional(?:ly)?)\b|` +
			`(?:incorrect|moot(?:\s+point)?|not\s+applicable)$|(?:(?:this|the)\s+(?:concern|finding|comment|issue)\s+)?does(?:\s+not|n't)\s+apply\b)`)},
		{ReplyWontFix, regexp.MustCompile(`(?i)^(?:(?:won't\s+fix|wont\s+fix|will\s+not\s+fix|wontfix|out\s+of\s+scope|follow[- ]?up|declined|deprioriti[sz]ed|` +
			`left\s+open|deferred|not\s+(?:fixed|changed)\s+in\s+this\s+(?:pr|push|round))\b|` +
			`(?:not\s+(?:added|changed|in\s+this\s+(?:pr|push|round))|no\s+change)$|` +
			`(?:(?:i|we)(?:'m)?\s+)?(?:not\s+adding|(?:won't|wont|will\s+not)\s+add)(?:$|\s+(?:it|this|that|them|a|an|the|any|more)\b)|` +
			`(?:kept|keeping|left|leaving)(?:\s+(?:it|this|that))?\s+as[- ]is\b|kept$|` +
			`.*\bstay(?:s|ing)?\s+as(?:\s+it\s+|[- ])is\b|(?:no|not|nothing|none|kept|keeping|left|leaving)\b.*\bfor\s+now$)`)},
	}
	// replyCommitVerb is a clause that starts with a commit and a verb: "84c0b1e
	// adds …", "9be04f2 also fixes …". replyCommitFixes tells the commit from a
	// number and the verb from "is" and the like.
	replyCommitVerb = regexp.MustCompile(`^([0-9a-f]{7,40})\s+(?:also\s+|now\s+)?([a-z]+s)\b`)
	// replyByDesign anywhere in the first paragraph argues the finding when
	// no clause names a verdict ("…, so such a behaviour is by design").
	replyByDesign = regexp.MustCompile(`(?i)\bby\s+(?:design|decision)\b`)
	// replyNegativeScore is a negative score for the proposed fix, with a
	// hyphen-minus or a U+2212 minus: "I score that fix at −8", "scored the
	// fix at -3", "Net: −3", "net -2.5".
	replyNegativeScore = regexp.MustCompile(`(?i)(?:\bscore[sd]?\s+(?:that|the|this)\s+fix\s+at|\bnet:?)\s*[-−]\s*\d`)
	// replyDeclines is a clause (replyClauseLead dropped) that declines the
	// fix: "we accept the risk", "not worth it", "but not worth the cost", "I
	// did not make this change" (or "we didn't apply the suggested change",
	// alone or before "here", "because", "since" or "in this PR"), "<…> we
	// are not patching them here" (or "I'm not patching", "not patching"),
	// "Not changed here" (or "but not changing it here", "I'm not changing it
	// here") and "<…> with no fix in this PR" (or push, round).
	replyDeclines = regexp.MustCompile(`(?i)^(?:(?:we\s+accept\s+(?:the|this)\s+risk|not\s+worth\s+(?:it|the))\b|` +
		`(?:i|we)\s+(?:did\s+not|didn't)\s+(?:make|apply|take)\s+(?:this|that|the)\s+(?:(?:suggested|proposed)\s+)?changes?` +
		`(?:$|\s+(?:here|because|since|in\s+this\s+(?:pr|push|round))\b)|` +
		`(?:.*\b(?:i|we)(?:'m|'re|\s+am|\s+are)\s+)?not\s+patching\b|` +
		`(?:(?:i|we)(?:'m|'re|\s+am|\s+are)\s+)?not\s+(?:changed|changing\s+it)\s+here\b|` +
		`.*\bno\s+fix\s+in\s+this\s+(?:pr|push|round)\b)`)
	// replyAsFollowUp is a clause (replyClauseLead dropped) that ends in the
	// follow-up its fix goes to: "Backend fix as a separate follow-up", "We'll
	// raise them as one templates follow-up", "tracking it as a follow-up PR".
	// Ending there, it names no commit after the follow-up.
	replyAsFollowUp = regexp.MustCompile(`(?i)\bas\s+(?:a|an|one)\s+(?:[a-z-]+\s+){0,2}?follow[- ]?up(?:\s+(?:pr|issue|ticket|task|change))?$`)
	// replyMadeVerb in such a clause says the follow-up was made ("pushed as a
	// follow-up"): no deferral.
	replyMadeVerb = regexp.MustCompile(`(?i)\b(?:pushed|landed|committed|merged|shipped|added|made|done|fixed|applied)\b`)
	// replyChangeVerb is a clause (replyClauseLead dropped) that starts with
	// the change made and the word after it: "Added the cases you listed",
	// "Renamed the flag". A verb before "in" names a place or a time ("Added
	// in 12 places", "Removed in a later PR"); before "in <sha>" it is
	// replyClasses'.
	replyChangeVerb = regexp.MustCompile(`(?i)^(?:added|removed|replaced|narrowed|refreshed|renamed|moved|dropped|switched|changed|verified)\s+([\pL\pN]+)`)
	// replyNowVerb is a clause "<subject> now <verb>s": "Section 4 now
	// lists the steps", "the loader now checks the row".
	replyNowVerb = regexp.MustCompile(`(?i)^(?:\S+\s+){1,6}?now\s+([a-z]+s)\b`)
	// replyNotChanged in a change clause takes its claim back: a negation,
	// a later time, a follow-up or a list it went to ("Added to the backlog"),
	// a check that still fails, a changed mind, an opinion ("now makes
	// sense").
	replyNotChanged = regexp.MustCompile(`(?i)\b(?:not|no|never|nothing|none|later|still|fails|backlog|todo|ticket|follow[- ]?ups?|(?:my|our)\s+mind|makes\s+sense)\b|n't\b`)
	// replyNotYet in the rest of a change clause's sentence says the change
	// is not made yet: "Changed it locally, not pushed yet", "Added to my
	// list, will add the cases later".
	replyNotYet = regexp.MustCompile(`(?i)\b(?:yet|later|still|follow[- ]?ups?)\b`)
	// replyDeferring is a clause (replyClauseLead dropped) that sends the
	// fix elsewhere: "Deferring this to the default-theme follow-up PR",
	// "we're deferring the rename", "moving this to a follow-up PR", "it
	// lands in the follow-up PR", "I'll switch it in the follow-up round".
	replyDeferring = regexp.MustCompile(`(?i)^(?:(?:i|we)(?:'m|'re|\s+am|\s+are)\s+)?deferring\b|` +
		`\bmoving\s+(?:this|it|that|them)\s+to\s+(?:a|an|the)\s+(?:[a-z-]+\s+){0,2}?follow[- ]?up\b|\bin\s+the\s+follow[- ]?up\s+(?:round|pr)\b`)
	// replyKeeping is a clause (replyClauseLead dropped) that keeps what the
	// finding asks to change: "Keeping the current count", "We're keeping
	// the shared key", "Kept as a warning". Past a reply's first clause it
	// describes the code ("…, kept as its own commit") and claims nothing.
	replyKeeping = regexp.MustCompile(`(?i)^(?:(?:i|we)(?:'m|'re|\s+am|\s+are)\s+)?(?:keeping\s+(?:the|this)|kept\s+as)\b`)
	// replyNotDeferred in such a clause takes the deferral back: a
	// negation, a deferral still asked about, a count that fails.
	replyNotDeferred = regexp.MustCompile(`(?i)\b(?:not|no|never|still|fails)\b|n't\b`)
	// replySentenceEnd ends a sentence: ".", "!" or "?" (with any closing
	// markup) before a space or the end, or a line break.
	replySentenceEnd = regexp.MustCompile("[.!?]+[*_`)\\]]*(?:\\s|$)|\\n")
)

// ClassifyReply says what a reply claims from its first clause: "fixed",
// "done", "addressed", "applied", "already addressed", "<it> is covered in
// <sha>", "(already) resolved by <sha>" (or "in"), "<it> is now on this branch
// as <sha>", "added in <sha>", "removed in <sha>", "closed (or resolved) by
// <what> in <sha>", "follow-up in <sha>" (or "follow up <sha>", "followed up in
// <sha>") or a commit and a verb ("84c0b1e adds …") (ReplyFixed);
// "not a bug", "incorrect", "moot", "by design", "intended", "intentional"
// (ReplyNotABug); "won't fix", "declined", "out of scope", "follow-up", "kept
// as is", "<it> stays as is", "left open", "deferred", "not fixed in this
// PR" (or push, round; or "not changed"), "No guard for now", "not adding
// it", "won't add", "Not added", "Not changed", "No change" and "Not in this
// PR" (or push, round) (each alone in its clause; "Not added yet." claims
// nothing, nor does "Not in this PR" when it asks or a later clause names the
// commit that fixed it, replyClaims), and "Taken back in <sha>" or "Reverted
// in <sha>" at the reply's start (replyTakenBack) (ReplyWontFix); "Not changed
// here", "not changing it here" and "no fix in this PR" in any clause decline
// the fix too (replyDeclines). A "follow-up" with no commit after it
// ("follow-up PR", "follow-up later", "deferred to a follow-up") is a
// deferral; "followed up" with no commit is no verdict. A clause that ends
// in the follow-up its fix goes to ("Backend fix as a separate follow-up",
// replyDefers) is a deferral too, in the first paragraph and, when the
// reply's first clause acknowledges the finding ("Confirmed", "Thanks"), in a
// later one (replyDeferredLater: an accepted gap whose reply ends where the
// fix goes).
// An acknowledgement ("Good catch", "Valid", "Analyzed", "Noted", "Low
// priority", "Low priority (Net 0)", "Correction", "You're right") passes the
// verdict on to a later clause of the first paragraph ("Good catch, fixed in
// <sha>", "Noted — left as is", "Noted. <why>. Deferred.", "Correction:
// you're right. <where it landed>. The same fix is now on this branch as
// <sha>"), as does a first clause that says more than "Confirmed" ("Confirmed
// with your spec (2 frames). Fixed in <sha>", replyConfirms, where "fixed"
// counts only with its commit; "Confirmed and fixed in <sha>" is ReplyFixed); a low priority acknowledgement no verdict
// follows is ReplyWontFix ("Low priority (Net +1): not worth a change on its own"; "Low priority —
// fixed in <sha>" stays ReplyFixed). "Resolved", "added" or "closed" without a
// commit is no verdict, but a first clause (past any acknowledgement) that
// describes its change without one is ReplyFixed (replyChanged): it starts
// with the change and what it changed ("Added the cases you listed",
// "Renamed the flag"; not "Added in 12 places") or says "<subject> now
// <verb>s" ("Section 4 now lists the steps"), and holds no negation, later
// time, follow-up, "still" or "fails", its sentence going on to no "yet" or
// "later" ("Changed it locally, not pushed yet") and asking nothing; one that
// keeps what the finding would change ("Keeping the current count", "Kept as
// a warning", replyKeeps) is ReplyWontFix.
// Anything else is ReplyOther, as is another acknowledgement no verdict
// follows, unless the paragraph declines the fix before any clause says fixed
// or not a bug (replyDeclined: "Confirmed. Still open … so I score that fix at
// −8", "I did not make this change", "we are not patching them here",
// "Deferring this to the follow-up PR" and "moving this to a follow-up PR"
// are ReplyWontFix, replyDefersFix), or says "by design" or "by decision" anywhere and no clause
// names a verdict (ReplyNotABug: "…, so such a behaviour is by design"). The
// class is a hint for the judge, not a verdict. Case does not matter; leading
// quoted lines (">"), markup, emoji, an agent's "(Claude)" tag (however often
// it repeats) and the comment it answers ("Re 4100000001:") are skipped, and a
// verdict may follow
// "but" or "this is" ("Valid, but out of scope", "Analyzed — this is
// intentional").
func ClassifyReply(body string) string {
	s, rest, _ := strings.Cut(replyText(body), "\n\n")
	clauses := replyClauses(s)
	acked, low, said, long := false, false, false, false
	for i, c := range clauses {
		if class := replyVerdict(c.text); class != "" {
			if replyClaims(class, c, clauses[i+1:], long) {
				return class
			}
			continue
		}
		if !acked && !said { // the reply's first clause
			if replyTakenBack.MatchString(c.text) {
				return ReplyWontFix
			}
			if replyConfirms.MatchString(c.text) {
				acked, said, long = true, true, true
				continue
			}
		}
		if replyAck.MatchString(c.text) {
			acked = true
			low = low || replyLowPriority.MatchString(c.text)
			continue
		}
		if !said && replyChanged(c) {
			return ReplyFixed // the first clause past any acknowledgement describes its change
		}
		if !said && replyKeeps(c) {
			return ReplyWontFix // the first clause past any acknowledgement keeps what the finding would change
		}
		said = true
		if !acked {
			break // the first clause claims nothing known
		}
	}
	if low {
		return ReplyWontFix // every clause read, none says fixed
	}
	if class := replyDeclined(s, clauses); class != ReplyOther {
		return class
	}
	if replyByDesign.MatchString(s) && !slices.ContainsFunc(clauses, func(c replyClause) bool { return replyVerdict(c.text) != "" }) {
		return ReplyNotABug
	}
	if acked && replyDeferredLater(rest) {
		return ReplyWontFix // the first clause accepts the finding, a later paragraph defers its fix
	}
	return ReplyOther
}

// replyText is a reply without what precedes its first word: leading quoted
// lines, markup, an agent's tag and the comment it answers. A reply that is
// nothing but a quote is "".
func replyText(body string) string {
	s := strings.ReplaceAll(body, "’", "'")
	for {
		s = strings.TrimLeftFunc(s, unicode.IsSpace)
		if !strings.HasPrefix(s, ">") {
			break
		}
		_, rest, ok := strings.Cut(s, "\n")
		if !ok {
			return "" // nothing but a quote
		}
		s = rest
	}
	s = trimReplyLead(s)
	for { // however often the agent repeats its tag
		loc := replyAgentPrefix.FindStringIndex(s)
		if loc == nil {
			break
		}
		s = trimReplyLead(s[loc[1]:])
	}
	if loc := replyRe.FindStringIndex(s); loc != nil {
		s = trimReplyLead(s[loc[1]:])
	}
	return s
}

// replyClaims reports whether clause c's class is the reply's: "fixed" after
// a long confirmation (long, replyConfirms) must name its commit
// (replyFixedIn), and "Not in this PR" (replyNotHere) claims nothing in a
// question or before a clause that names the commit that fixed it ("Not in
// this PR, but fixed in 1a2b3c4").
func replyClaims(class string, c replyClause, later []replyClause, long bool) bool {
	if class == ReplyFixed {
		return !long || replyFixedIn(c)
	}
	if !replyNotHere.MatchString(c.text[len(replyClauseLead.FindString(c.text)):]) {
		return true
	}
	return !c.question && !slices.ContainsFunc(later, replyFixedIn)
}

// replyFixedIn reports whether a clause says fixed, names a commit (with a
// digit: "defaced" is a word) and asks nothing.
func replyFixedIn(c replyClause) bool {
	return !c.question && replyVerdict(c.text) == ReplyFixed &&
		strings.ContainsAny(replyCommit.FindString(c.text), "0123456789")
}

// replyDeclined is ReplyWontFix when the paragraph s weighs the proposed fix
// and declines it before any clause says fixed or not a bug: a negative score
// for the fix anywhere ("I score that fix at −8", "Net: −3"), a clause "we
// accept the risk", "not worth it", "I did not make this change" or "we are
// not patching them here" (replyDeclines), or one that sends the fix to a
// follow-up (replyDefersFix). Otherwise it is ReplyOther.
func replyDeclined(s string, clauses []replyClause) string {
	scored := len(s)
	if loc := replyNegativeScore.FindStringIndex(s); loc != nil {
		scored = loc[0]
	}
	for _, c := range clauses {
		if class := replyVerdict(c.text); class == ReplyFixed || class == ReplyNotABug {
			return ReplyOther
		}
		v := c.text[len(replyClauseLead.FindString(c.text)):]
		if scored < c.end || replyDeclines.MatchString(v) || replyDefersFix(v) {
			return ReplyWontFix
		}
	}
	return ReplyOther
}

// replyDeferredLater reports whether the paragraphs after a reply's first
// (rest) send the fix to a follow-up (replyDefersFix) before any of their
// clauses says fixed or not a bug. Only a deferral counts there: a verdict, a
// score or a decline past the first paragraph claims nothing.
func replyDeferredLater(rest string) bool {
	for _, c := range replyClauses(rest) {
		if class := replyVerdict(c.text); class == ReplyFixed || class == ReplyNotABug {
			return false
		}
		if replyDefersFix(c.text[len(replyClauseLead.FindString(c.text)):]) {
			return true
		}
	}
	return false
}

// replyDefers reports whether a clause (replyClauseLead dropped) ends in the
// follow-up its fix goes to, with no commit after it and no verb that says
// the follow-up was made: "Backend fix as a separate follow-up" defers,
// "pushed as a follow-up" and "as a follow-up in 9aed21f" do not.
func replyDefers(v string) bool {
	return replyAsFollowUp.MatchString(v) && !replyMadeVerb.MatchString(v)
}

// replyDefersFix reports whether a clause (replyClauseLead dropped) sends
// the fix elsewhere: to the follow-up it ends in (replyDefers), or with
// "Deferring this to ...", "moving this to a follow-up PR" or "in the
// follow-up PR" (replyDeferring), unless the clause holds a negation,
// "still" or "fails" ("We're not moving this to a follow-up PR", "Still
// deferring this?").
func replyDefersFix(v string) bool {
	return replyDefers(v) || replyDeferring.MatchString(v) && !replyNotDeferred.MatchString(v)
}

// replyKeeps reports whether clause c, the first of a reply past any
// acknowledgement, keeps what the finding asks to change ("Keeping the
// current count", replyKeeping), with no negation, "still" or "fails"
// ("Keeping the current count fails the new spec").
func replyKeeps(c replyClause) bool {
	v := c.text[len(replyClauseLead.FindString(c.text)):]
	return replyKeeping.MatchString(v) && !replyNotDeferred.MatchString(v)
}

// replyClause is a clause of a reply's first paragraph (or of the paragraphs
// after it, for replyDeferredLater), trimmed of what is no letter or digit at
// either end, and the offset in that text where it ends. sentence is the
// text from the clause's start to the end of its sentence (replySentenceEnd,
// its "." "!" or "?" kept), and question is true when that end is a "?".
type replyClause struct {
	text     string
	end      int
	sentence string
	question bool
}

// replyClauses splits a reply's first paragraph at replyClauseEnd, leaving
// out the clauses that trim to nothing.
func replyClauses(s string) []replyClause {
	var out []replyClause
	start := 0
	for _, loc := range append(replyClauseEnd.FindAllStringIndex(s, -1), []int{len(s), len(s)}) {
		raw := s[start:loc[0]]
		from := start + strings.IndexFunc(raw, isReplyWordRune)
		start = loc[1]
		c := strings.TrimFunc(raw, func(r rune) bool { return !isReplyWordRune(r) })
		if c == "" {
			continue
		}
		rc := replyClause{text: c, end: loc[0], sentence: s[from:]}
		if end := replySentenceEnd.FindStringIndex(rc.sentence); end != nil {
			rc.question = strings.Contains(rc.sentence[end[0]:end[1]], "?")
			rc.sentence = rc.sentence[:end[1]]
		}
		out = append(out, rc)
	}
	return out
}

// isReplyWordRune is a letter or a digit: what a clause keeps at its ends.
func isReplyWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// replyVerdict is the class a clause claims (replyClauseLead dropped), or ""
// when it claims none.
func replyVerdict(c string) string {
	v := c[len(replyClauseLead.FindString(c)):]
	for _, rc := range replyClasses {
		if rc.re.MatchString(v) {
			return rc.class
		}
	}
	if replyCommitFixes(v) {
		return ReplyFixed
	}
	return ""
}

// replyChanged reports whether clause c, the first of a reply past any
// acknowledgement, claims a fix by the change it describes, with no commit
// (replyClauseLead dropped): it starts with the change and what it changed
// ("Added the cases you listed", "Renamed the flag", replyChangeVerb, but no
// verb before "in") or says "<subject> now <verb>s" ("Section 4 now lists the
// steps", replyNowVerb; "is", "was", "seems", "looks", "sounds" and "feels"
// say no change). The clause holds no negation, later time, follow-up,
// "still" or "fails" (replyNotChanged), its sentence goes on to no "yet",
// "later", "still" or follow-up ("Changed it locally, not pushed yet",
// replyNotYet), and it asks no question.
func replyChanged(c replyClause) bool {
	v := c.text[len(replyClauseLead.FindString(c.text)):]
	if c.question || replyNotChanged.MatchString(v) || replyNotYet.MatchString(c.sentence) {
		return false
	}
	if m := replyChangeVerb.FindStringSubmatch(v); m != nil {
		return !strings.EqualFold(m[1], "in")
	}
	m := replyNowVerb.FindStringSubmatch(v)
	return m != nil && !slices.Contains([]string{"is", "was", "seems", "looks", "sounds", "feels"}, strings.ToLower(m[1]))
}

// replyCommitFixes reports whether a clause starts with a commit and the
// verb that says what it does ("84c0b1e adds …"): the commit has a letter and
// a digit (a count such as "2026100 requests" is no commit), and the verb is
// not "is", "was", "has", "does" or "keeps".
func replyCommitFixes(c string) bool {
	m := replyCommitVerb.FindStringSubmatch(c)
	if m == nil || !strings.ContainsAny(m[1], "abcdef") || !strings.ContainsAny(m[1], "0123456789") {
		return false
	}
	return !slices.Contains([]string{"is", "was", "has", "does", "keeps"}, m[2])
}

// trimReplyLead drops what precedes a reply's first word: spaces, markup,
// punctuation and emoji (an opening parenthesis or bracket stays for the
// agent's tag).
func trimReplyLead(s string) string {
	return strings.TrimLeftFunc(s, func(r rune) bool {
		return r != '(' && r != '[' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// excerpt is s trimmed and cut to at most n characters, the last one an
// ellipsis when it was cut.
func excerpt(s string, n int) (string, bool) {
	s = strings.TrimSpace(s)
	c := textx.Clip(s, n)
	return c, c != s
}

// ownThreads turns the PR's threads into the judge's: only those whose
// first comment the reviewer login (or a former login of the PR, see
// RoundInput.FormerLogins) wrote, every other comment a reply, classified
// unless one of those logins wrote it.
func (rd *round) ownThreads(ts []github.Thread) []agents.ReviewThread {
	out := []agents.ReviewThread{}
	for _, t := range ts {
		if len(t.Comments) == 0 || !rd.isOwnHistory(t.Comments[0].AuthorLogin, t.Comments[0].AuthorType) {
			continue
		}
		root := t.Comments[0]
		finding, _ := excerpt(textx.FirstLine(root.Body), findingLineMax)
		loc := t.Path
		if line := cmp.Or(t.Line, t.OriginalLine); line > 0 {
			loc = fmt.Sprintf("%s:%d", t.Path, line)
		}
		rt := agents.ReviewThread{ID: t.ID, CommentID: root.ID, URL: root.URL, Finding: finding, Location: loc,
			ReviewID: root.ReviewID, Commit: root.OriginalCommitOid,
			Resolved: t.Resolved, Outdated: t.Outdated, Replies: []agents.ThreadReply{}}
		if !root.CreatedAt.IsZero() {
			rt.CreatedAt = root.CreatedAt.UTC().Format(time.RFC3339)
		}
		for _, c := range t.Comments[1:] {
			author := c.AuthorLogin
			if author == "" {
				author = "ghost"
			}
			rep := agents.ThreadReply{ID: c.ID, Author: author, Own: rd.isOwnHistory(c.AuthorLogin, c.AuthorType)}
			if !c.CreatedAt.IsZero() {
				rep.CreatedAt = c.CreatedAt.UTC().Format(time.RFC3339)
			}
			if !rep.Own {
				rep.Class = ClassifyReply(c.Body)
			} else if _, kind, ok := postreview.ParseReplyMarker(c.Body); ok {
				rep.Kind = kind
			}
			rep.Body, rep.Truncated = excerpt(c.Body, replyExcerptMax)
			rt.Replies = append(rt.Replies, rep)
		}
		rt.Rebuttals, rt.Stop = rebuttals(rt.Replies)
		out = append(out, rt)
	}
	return out
}

// judgedStops is the stopped threads whose finding the judge keeps open
// (res.StopsOpen), checked against the threads file the judge was given on
// this head (ThreadsFile in the round's dir: this round's, or the one a
// continued turn's paused round or an adopted review's round wrote).
// decided is false when the result names none as a list, when there is no
// such file, or when an entry is no thread's id there (a URL or a comment
// id in its place): filtering on that list would drop the threads the
// judge meant to keep, so the round keeps every stop, with a warning.
func (rd *round) judgedStops(ctx context.Context, res judgeResult) (open []string, decided bool) {
	if !res.StopsOpenGiven {
		return nil, false
	}
	known, ok := threadIDs(filepath.Join(rd.dir, ThreadsFile))
	if !ok {
		return nil, false
	}
	if n := len(slices.DeleteFunc(slices.Clone(res.StopsOpen), func(id string) bool { return slices.Contains(known, id) })); n > 0 {
		rd.warn(ctx, "the judge's stops_open names %s that %s does not list; every stopped thread stays flagged",
			textx.Count(n, "entry", "entries"), ThreadsFile)
		return nil, false
	}
	return res.StopsOpen, true
}

// FixedThreads are the threads of the threads file at path (ThreadsFile)
// whose answer is a fix (threadAnswer), each with its last reply's id; ok
// is false when the file cannot be read.
func FixedThreads(path string) (fixed map[string]int64, ok bool) {
	ts, ok := readThreads(path)
	fixed = map[string]int64{}
	for _, t := range ts {
		if threadAnswer(t.Replies) == ReplyFixed {
			fixed[t.ID] = t.Replies[len(t.Replies)-1].ID
		}
	}
	return fixed, ok
}

// readThreads reads the threads file at path; ok is false when it cannot
// be read.
func readThreads(path string) (ts []agents.ReviewThread, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &ts) != nil {
		return nil, false
	}
	return ts, true
}

// threadIDs are the ids of the threads in the threads file at path; ok is
// false when it cannot be read.
func threadIDs(path string) (ids []string, ok bool) {
	ts, ok := readThreads(path)
	for _, t := range ts {
		ids = append(ids, t.ID)
	}
	return ids, ok
}

// threadAnswer is what a thread's replies answer its finding: the class of
// the last one that is not the reviewer's, "" for none. A last reply of
// class other gives way to its author's earlier fixed when it answers
// another person (someone else wrote between the two: "No change is needed
// there"), as long as the fix stands: the reviewer did not rebut it, and
// its author claimed nothing else since and did not take the fix back
// (replyUndoes). evidence.sh reads the class of a thread the same way (its answer).
func threadAnswer(replies []agents.ThreadReply) string {
	n := len(replies) - 1
	for n >= 0 && replies[n].Own {
		n--
	}
	if n < 0 {
		return ""
	}
	last, asked := replies[n], false
	if last.Class != ReplyOther || replyUndoes.MatchString(last.Body) {
		return last.Class
	}
	for _, r := range slices.Backward(replies[:n]) {
		switch {
		case isRebuttal(r):
			return ReplyOther
		case r.Own:
		case r.Author != last.Author:
			asked = true
		case r.Class == ReplyFixed && asked:
			return ReplyFixed
		case r.Class != ReplyOther || replyUndoes.MatchString(r.Body):
			return ReplyOther
		}
	}
	return ReplyOther
}

// isRebuttal reports whether a reply is a rebuttal of the reviewer's: its
// own reply of kind rebuttal, or without a kind (magnum's rebuttals carried
// no reply marker before reply rounds existed).
func isRebuttal(r agents.ThreadReply) bool {
	return r.Own && (r.Kind == "" || r.Kind == postreview.ReplyRebuttal)
}

// rebuttals counts the reviewer's rebuttals among a thread's replies
// (isRebuttal) and reports whether it stops arguing there: after two of
// them, the last reply is someone else's. post-review refuses another reply
// in such a thread, and the engine asks the operator, unless the thread's
// answer is a fix (StopThread.Fixed).
func rebuttals(replies []agents.ThreadReply) (n int, stop bool) {
	for _, r := range replies {
		if isRebuttal(r) {
			n++
		}
	}
	return n, n >= 2 && len(replies) > 0 && !replies[len(replies)-1].Own
}

// threadSummary counts threads and their replies by class for the prompt,
// e.g. "3 threads (1 resolved, 1 outdated); replies: 1 fixed, 1 not a bug;
// 1 thread without a reply". The reviewer's own replies are not counted.
func threadSummary(ts []agents.ReviewThread) string {
	if len(ts) == 0 {
		return "no threads"
	}
	resolved, outdated, silent := 0, 0, 0
	counts := map[string]int{}
	for _, t := range ts {
		if t.Resolved {
			resolved++
		}
		if t.Outdated {
			outdated++
		}
		answered := false
		for _, r := range t.Replies {
			if !r.Own {
				counts[r.Class]++
				answered = true
			}
		}
		if !answered {
			silent++
		}
	}
	s := textx.Count(len(ts), "thread", "threads")
	var state []string
	if resolved > 0 {
		state = append(state, fmt.Sprintf("%d resolved", resolved))
	}
	if outdated > 0 {
		state = append(state, fmt.Sprintf("%d outdated", outdated))
	}
	if len(state) > 0 {
		s += " (" + strings.Join(state, ", ") + ")"
	}
	var replies []string
	for _, c := range []string{ReplyFixed, ReplyNotABug, ReplyWontFix, ReplyOther} {
		if counts[c] > 0 {
			replies = append(replies, fmt.Sprintf("%d %s", counts[c], c))
		}
	}
	switch {
	case len(replies) == 0:
		return s + "; no replies"
	case silent > 0:
		return s + "; replies: " + strings.Join(replies, ", ") + "; " + textx.Count(silent, "thread", "threads") + " without a reply"
	}
	return s + "; replies: " + strings.Join(replies, ", ")
}

// isOwnHistory reports whether a comment or review author is the round's
// reviewer login or one of the PR's former logins (OwnHistory). Only history
// reads use it; verification accepts the reviewer login alone (isReviewer).
func (rd *round) isOwnHistory(login, typ string) bool {
	return OwnHistory(login, typ, rd.login, rd.expectBot, rd.in.FormerLogins)
}

// OwnHistory reports whether an author (login, GraphQL __typename typ) is
// reviewer, an App's when reviewerBot, or one of former, a bot's when it
// ends in "[bot]": the same login ignoring "[bot]" and the same kind of
// account (github.IsAccount). It is what a re-review's threads file marks
// own (agents.ThreadReply.Own), and the engine reads magnum's threads from
// GitHub by it too.
func OwnHistory(login, typ, reviewer string, reviewerBot bool, former []string) bool {
	return github.IsAccount(login, typ, reviewer, reviewerBot) || slices.ContainsFunc(former, func(f string) bool {
		return github.IsAccount(login, typ, f, strings.HasSuffix(strings.ToLower(f), "[bot]"))
	})
}

// addThreads reads the reviewer's threads on the PR (its former logins'
// included) for a re-review, or a recovery of a PR with an earlier review,
// and fills jd's Threads, ThreadsFile and ThreadSummary. A dry run, a client
// that cannot list threads, a failed read or a file that cannot be written
// leaves them empty: the judge then reads the replies itself.
func (rd *round) addThreads(ctx context.Context, jd *agents.JudgeData) {
	recovery := rd.in.Kind == KindRecovery && rd.in.Previous != nil && rd.in.Previous.ID != 0
	if (rd.in.Kind != KindRereview && !recovery) || rd.in.DryRun {
		return
	}
	lister, ok := rd.r.GitHub.(ThreadLister)
	if !ok {
		return
	}
	ts, err := lister.ReviewThreads(ctx, rd.owner, rd.name, rd.in.PR.Number)
	if err != nil {
		if ctx.Err() == nil {
			rd.event(ctx, "warn", "round.threads", fmt.Sprintf("could not read the review threads; the judge reads the replies itself: %v", err), nil)
		}
		return
	}
	threads := rd.ownThreads(ts)
	b, err := json.MarshalIndent(threads, "", "  ")
	if err != nil {
		rd.logAt(slog.LevelWarn, "pipeline: encode review threads: %v", err)
		return
	}
	path := filepath.Join(rd.dir, ThreadsFile)
	if err := fsx.WriteFileAtomic(path, append(b, '\n'), 0o600); err != nil {
		rd.event(ctx, "warn", "round.threads", fmt.Sprintf("could not write the review threads; the judge reads the replies itself: %v", err), nil)
		return
	}
	jd.Threads, jd.ThreadsFile, jd.ThreadSummary = threads, path, threadSummary(threads)
	var stops []StopThread
	for _, t := range threads {
		if t.Stop {
			stops = append(stops, StopThread{ID: t.ID, URL: t.URL, LastReply: t.Replies[len(t.Replies)-1].ID,
				Fixed: threadAnswer(t.Replies) == ReplyFixed})
		}
	}
	jd.StopThreads = len(stops)
	rd.mu.Lock()
	rd.res.ThreadsRead, rd.res.Stops = true, stops
	rd.mu.Unlock()
	rd.event(ctx, "info", "round.threads", fmt.Sprintf("%s by %s: %s", ThreadsFile, rd.login, jd.ThreadSummary),
		map[string]any{"threads": len(threads), "file": path})
}
