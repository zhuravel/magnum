package tui

import (
	"slices"
	"testing"
)

// manualBoard is a board of your own PR (zhuravel's) of a manual repository
// (PRBoardRow.Manual), skipped by magnum for that, edited by edit.
func manualBoard(t *testing.T, edit func(r *PRBoardRow)) (prBoardModel, *fakeActions) {
	t.Helper()
	m, _, act := newBoard(t, 170, 40, PRBoardOptions{SelfLogins: []string{"zhuravel"}})
	m, _ = send(t, m, prbDataMsg{rows: []PRBoardRow{actPR(func(r *PRBoardRow) {
		r.Author, r.Manual, r.State, r.SkipReason = "zhuravel", true, "ineligible", "manual repository (manual_repos)"
		if edit != nil {
			edit(r)
		}
	})}})
	return m, act
}

// On your own PR of a manual repository that magnum has not reviewed (the
// live case of 2026-11-20: f refused "magnum has not reviewed this PR:
// nothing to fix" on a colleague's change request), f leaves the daemon to
// decide whether another reviewer waits: it asks to answer them, naming no
// review, and sends the request. So it does with a review of an older head
// that the head kept no verdict of (HF3). Mutant: today's pre-check.
func TestFOnYourOwnPRInAManualRepositoryWithNoReviewAsksTheDaemon(t *testing.T) {
	const want = "Answer the other reviewers' open threads and comments on talkable#5, and merge its base if it conflicts, as magnum's fixer " +
		"(a manual repository: magnum has not reviewed its head)?"
	for _, c := range []struct {
		name string
		edit func(r *PRBoardRow)
	}{
		{"no review", func(r *PRBoardRow) { r.Findings, r.LastReview = nil, nil }},
		{"an older head's review", func(r *PRBoardRow) { r.HeadSHA = "9999999aaa" }},
	} {
		m, act := manualBoard(t, c.edit)
		m, _ = send(t, m, keyMsg("f"))
		if m.confirm == nil || m.confirm.question != want || len(act.calls) != 0 {
			t.Fatalf("%s: f asked %+v, ran %v; want the question", c.name, m.confirm, act.calls)
		}
		boardAct(t, m, "y")
		if !slices.Equal(act.calls, []string{"fix talkable/talkable#5"}) {
			t.Errorf("%s: y called %v, want the fix of the row's ref", c.name, act.calls)
		}
	}
}

// Someone else's PR in a manual repository, and your own PR in a repository
// that is not manual, are still refused before asking when magnum has not
// reviewed the head; a review of the head in a manual repository is fixed
// as today. Mutant: the manual rule applied to every row.
func TestFKeepsItsPreChecksOutsideYourOwnManualPRs(t *testing.T) {
	for _, c := range []struct {
		name, want string
		edit       func(r *PRBoardRow)
	}{
		{"someone else's", "magnum has not reviewed this PR: nothing to fix", func(r *PRBoardRow) { r.Author, r.Findings = "rev-ann", nil }},
		{"not manual", "magnum has not reviewed this PR: nothing to fix", func(r *PRBoardRow) { r.Manual, r.Findings = false, nil }},
		{"not manual, an older head's review", "talkable#5: the head moved since magnum reviewed abcdef1: review again first (r)",
			func(r *PRBoardRow) { r.Manual, r.HeadSHA = false, "9999999aaa" }},
	} {
		m, act := manualBoard(t, c.edit)
		m, _ = send(t, m, keyMsg("f"))
		if m.confirm != nil || len(act.calls) != 0 {
			t.Errorf("%s: f asked %+v, ran %v", c.name, m.confirm, act.calls)
		}
		mustContain(t, viewOf(m), c.want)
	}
	m, _ := manualBoard(t, nil) // reviewed at its head (you asked with r): today's question
	m, _ = send(t, m, keyMsg("f"))
	if m.confirm == nil || m.confirm.question != "Fix the findings of talkable#5 as magnum's fixer?" {
		t.Errorf("f asked %+v, want today's question", m.confirm)
	}
}
