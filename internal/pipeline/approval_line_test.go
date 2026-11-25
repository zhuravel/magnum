package pipeline

import (
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
)

// The line of these tests, in the words the engine gives a watch that
// approves as alice (its publicText).
const aliceWorkflowsLine = "Not approved as alice: the PR changes its own CI workflows or actions, so alice must review and approve it in person."

// reReviewVerdict is the verdict line of a clean re-review, its bold lead
// on the same line, as live re-reviews start.
var reReviewVerdict = "**Re-review 0011223 → " + target[:7] + ":** No new problems since 0011223. LGTM :shipit:"

// checksBlock is what follows the verdict in a clean review's body.
const checksBlock = "<details><summary>Checks</summary>\n\nspecs ran\n</details>"

// lineOf is a round's ApprovalLine that gives line for a review of the
// round's target, whatever the judge's result says, and records each
// result it was asked about.
func lineOf(line string, asked *[]store.ReviewSummary) func(string, store.ReviewSummary) string {
	return func(head string, sum store.ReviewSummary) string {
		if asked != nil {
			*asked = append(*asked, sum)
		}
		if head != target {
			return ""
		}
		return line
	}
}

// cleanPost is a judge that posts a clean review of body as a comment:
// no findings.
func (e *env) cleanPost(id int64, body string) judgePost {
	p := e.judgePosts(id, "COMMENTED", "COMMENT")
	p.body, p.findings = body, map[string]int{}
	return p
}

// postedWith runs a round whose judge posts p, with the round's
// ApprovalLine line, and fails unless the review was verified.
func (e *env) postedWith(p judgePost, line func(string, store.ReviewSummary) string) RoundResult {
	e.t.Helper()
	e.ag.behaviors[agents.RoleJudge] = []behavior{p.behavior(e.t)}
	in := e.input(KindInitial)
	in.ApprovalLine = line
	res, err := e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomePosted {
		e.t.Fatalf("RunRound = %+v, %v", res, err)
	}
	return res
}

// A clean re-review that an approval's gate holds back for good says why
// under its verdict line, past the re-review's bold lead, as its own
// paragraph behind its marker, in magnum's words: one edit writes the line
// and appends the footer, and each says so in its event. The round handed
// the judge's result to the engine's rule.
func TestACleanReviewSaysWhyItBringsNoApprovalUnderItsVerdict(t *testing.T) {
	e := newEnv(t)
	var asked []store.ReviewSummary
	res := e.postedWith(e.cleanPost(680, reReviewVerdict+"\n\n"+checksBlock), lineOf(aliceWorkflowsLine, &asked))
	if len(e.gh.updates) != 1 || e.gh.updates[0].ID != 680 {
		t.Fatalf("updates = %+v, want one edit of review 680", e.gh.updates)
	}
	got := e.lastUpdate()
	want := reReviewVerdict + "\n\n" + approvalMarker + "\n" + aliceWorkflowsLine + "\n\n" + checksBlock + "\n<!-- magnum:run=" + res.JudgeRunID
	if !strings.HasPrefix(got, want) {
		t.Fatalf("edited body = %q\nwant it to start %q", got, want)
	}
	if strings.Count(got, approvalMarker) != 1 || strings.Count(got, footerMarker) != 1 || !strings.Contains(got, " -->\n\n"+footerMarker+"\n") {
		t.Fatalf("edited body = %q, want the line once and the footer last", got)
	}
	if len(asked) != 1 || asked[0].Verdict != store.VerdictClean || asked[0].Findings() != 0 {
		t.Fatalf("results asked about = %+v, want the judge's clean one", asked)
	}
	for _, kind := range []string{"round.footer", "round.approval_line"} {
		if evs := eventsOfKind(e.events(), kind); len(evs) != 1 {
			t.Errorf("%s events = %+v, want one", kind, evs)
		}
	}
}

// review_footer = "" turns the footer off, not the line: the review is
// edited for the line alone.
func TestTheLineGoesInWithoutAFooter(t *testing.T) {
	e := newEnv(t)
	off := ""
	e.cfg.Identities[0].ReviewFooter = &off
	e.postedWith(e.cleanPost(681, "No problems found. LGTM :shipit:\n\n"+checksBlock), lineOf(aliceWorkflowsLine, nil))
	if len(e.gh.updates) != 1 {
		t.Fatalf("updates = %+v, want the line's edit", e.gh.updates)
	}
	got := e.lastUpdate()
	if !strings.HasPrefix(got, "No problems found. LGTM :shipit:\n\n"+approvalMarker+"\n"+aliceWorkflowsLine+"\n\n"+checksBlock) ||
		strings.Contains(got, footerMarker) {
		t.Fatalf("edited body = %q, want the line under the verdict and no footer", got)
	}
	if evs := eventsOfKind(e.events(), "round.footer"); len(evs) != 0 {
		t.Errorf("round.footer events = %+v, want none", evs)
	}
}

// A continued round verifies the same review again: the line is there,
// nothing is edited. A later line (an edit of the review by a round that
// decided other words) replaces it, and never doubles it.
func TestASecondVerificationLeavesOneLine(t *testing.T) {
	e := newEnv(t)
	res := e.postedWith(e.cleanPost(682, "No problems found. LGTM :shipit:"), lineOf(aliceWorkflowsLine, nil))
	first := e.lastUpdate()

	again := e.cleanPost(682, "No problems found. LGTM :shipit:")
	again.gh = nil // the review is on GitHub already
	e.ag.behaviors[agents.RoleJudge] = []behavior{again.behavior(t)}
	in := e.input(KindContinue)
	in.ContinueRunID, in.ApprovalLine = res.JudgeRunID, lineOf(aliceWorkflowsLine, nil)
	if res, err := e.r.RunRound(e.ctx, in); err != nil || res.Outcome != OutcomePosted || res.ReviewID != 682 {
		t.Fatalf("continued round = %+v, %v", res, err)
	}
	if len(e.gh.updates) != 1 {
		t.Fatalf("the re-verified review was edited again: %+v", e.gh.updates[1:])
	}

	const other = "Not approved: the PR changes its own CI workflows or actions, so a person must review and approve it."
	got, changed := withApprovalLine(first, other)
	if !changed || strings.Count(got, approvalMarker) != 1 || strings.Count(got, other) != 1 || strings.Contains(got, aliceWorkflowsLine) {
		t.Fatalf("a later line: %q, %v; want it in place of the first", got, changed)
	}
}

// The adopted review, which the round before could not verify, is a
// verified one: it gets the line, in the edit that appends its footer.
func TestAnAdoptedReviewSaysWhyItBringsNoApproval(t *testing.T) {
	e := newEnv(t)
	e.unverifiedRound(e.cleanPost(683, "No problems found. LGTM :shipit:"))
	in := e.nextRound()
	in.ApprovalLine = lineOf(aliceWorkflowsLine, nil)
	res, err := e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomePosted || res.ReviewID != 683 {
		t.Fatalf("adopting round = %+v, %v", res, err)
	}
	if len(e.gh.updates) != 1 {
		t.Fatalf("updates = %+v, want the adopted review's edit", e.gh.updates)
	}
	got := e.lastUpdate()
	if !strings.HasPrefix(got, "No problems found. LGTM :shipit:\n\n"+approvalMarker+"\n"+aliceWorkflowsLine+"\n\n<!-- magnum:run=") ||
		strings.Count(got, footerMarker) != 1 {
		t.Fatalf("adopted review's body = %q, want the line under its verdict and the footer", got)
	}
}

// Only a review posted as a comment says it: an approval, a changes
// request, and a round of the reviewer's own PR (self-authored) do not,
// whatever the engine's rule says; a rule that finds something left to fix
// gives none either. The footer goes on as before.
func TestOnlyACommentSaysWhyItBringsNoApproval(t *testing.T) {
	for _, tc := range []struct {
		name  string
		post  func(e *env) judgePost
		line  func(string, store.ReviewSummary) string
		self  bool
		event string
	}{
		{name: "an approval", post: func(e *env) judgePost {
			p := e.cleanPost(684, "No problems found. LGTM :shipit:")
			p.state, p.event = "APPROVED", "APPROVE"
			return p
		}, line: lineOf(aliceWorkflowsLine, nil)},
		{name: "a changes request", post: func(e *env) judgePost {
			p := e.judgePosts(684, "CHANGES_REQUESTED", "REQUEST_CHANGES")
			p.body = "Blocking: 1 problem must be fixed before merging."
			return p
		}, line: lineOf(aliceWorkflowsLine, nil)},
		{name: "a self-authored round", post: func(e *env) judgePost { return e.cleanPost(684, "No problems found. LGTM :shipit:") },
			line: lineOf(aliceWorkflowsLine, nil), self: true},
		{name: "the rule finds something to fix", post: func(e *env) judgePost { return e.cleanPost(684, "No problems found. LGTM :shipit:") },
			line: func(string, store.ReviewSummary) string { return "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			if tc.self {
				e.pr.AuthorLogin = new("zhuravel")
			}
			e.postedWith(tc.post(e), tc.line)
			if got := e.lastUpdate(); strings.Contains(got, approvalMarker) || strings.Contains(got, "Not approved") || !strings.Contains(got, footerMarker) {
				t.Fatalf("edited body = %q, want the footer alone", got)
			}
			if evs := eventsOfKind(e.events(), "round.approval_line"); len(evs) != 0 {
				t.Errorf("round.approval_line events = %+v", evs)
			}
		})
	}
}

// withApprovalLine puts the line under the verdict line of a review that
// leaves nothing to fix, past a bold lead alone on its line, as its own
// paragraph; above the footer when no such verdict line comes first; in
// place of an earlier line behind its marker; and changes nothing once it
// is there.
func TestWithApprovalLinePutsItUnderTheVerdict(t *testing.T) {
	const line = "Not approved as alice: x."
	block := approvalMarker + "\n" + line
	for _, tc := range []struct {
		name, body, want string
	}{
		{"a clean verdict", "No problems found. LGTM :shipit:\n\n<details>c</details>\n<!-- m -->",
			"No problems found. LGTM :shipit:\n\n" + block + "\n\n<details>c</details>\n<!-- m -->"},
		{"glued to what follows", "No problems found. LGTM :shipit:\n<!-- m -->", "No problems found. LGTM :shipit:\n\n" + block + "\n\n<!-- m -->"},
		{"the verdict alone", "No problems found. LGTM :shipit:", "No problems found. LGTM :shipit:\n\n" + block},
		{"a lead on its own line", "**Re-review a → b:**\n\nNo new problems since a. LGTM :shipit:\n\nmore",
			"**Re-review a → b:**\n\nNo new problems since a. LGTM :shipit:\n\n" + block + "\n\nmore"},
		{"a lead on the verdict's line", "\n**Re-review a → b:** No new problems since a. LGTM :shipit:\n\nmore",
			"\n**Re-review a → b:** No new problems since a. LGTM :shipit:\n\n" + block + "\n\nmore"},
		{"optional findings alone", "No blocking problems. 1 optional: 1 P3.\n\n### P3 x", "No blocking problems. 1 optional: 1 P3.\n\n" + block + "\n\n### P3 x"},
		{"no verdict line, with a footer", "**Verdict** findings\n<!-- m -->\n\n" + footerMarker + "\nfoot",
			"**Verdict** findings\n<!-- m -->\n\n" + block + "\n\n" + footerMarker + "\nfoot"},
		{"no verdict line, no footer", "Looks fine.\n<!-- m -->", "Looks fine.\n<!-- m -->\n\n" + block},
		{"an earlier line", "No problems found.\n\n" + approvalMarker + "\nNot approved as alice: old.\n\nrest",
			"No problems found.\n\n" + block + "\n\nrest"},
		{"an earlier marker with no line", "No problems found.\n\n" + approvalMarker + "\n\nrest", "No problems found.\n\n" + block + "\n\nrest"},
		{"an earlier marker on the footer's", "No problems found.\n\n" + approvalMarker + "\n" + footerMarker + "\nfoot",
			"No problems found.\n\n" + block + "\n" + footerMarker + "\nfoot"},
	} {
		got, changed := withApprovalLine(tc.body, line)
		if got != tc.want || !changed {
			t.Errorf("%s: withApprovalLine(%q) = %q, %v; want %q, true", tc.name, tc.body, got, changed, tc.want)
		}
		if again, changed := withApprovalLine(got, line); changed || again != got || strings.Count(again, approvalMarker) != 1 {
			t.Errorf("%s: a second edit of %q gave %q, %v", tc.name, got, again, changed)
		}
	}
	if got, changed := withApprovalLine("No problems found.", ""); changed || got != "No problems found." {
		t.Errorf("no line: %q, %v", got, changed)
	}
}
