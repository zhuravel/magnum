package tui

import (
	"testing"
)

// With [board] own_prs = "factory" the status rule counts your open PRs
// the board leaves to the factory screen, while it has nothing else to say.
func TestTheBoardsFooterCountsYourPRsOnTheFactoryScreen(t *testing.T) {
	m, _, _ := newBoard(t, 170, 40, PRBoardOptions{OwnElsewhere: func() int { return 3 }})
	m, _ = send(t, m, prbDataMsg{rows: []PRBoardRow{actPR(nil)}, ownElsewhere: 3})
	mustContain(t, viewOf(m), "3 of your PRs are on the factory screen (own_prs)")
	m, _ = send(t, m, prbDataMsg{rows: []PRBoardRow{actPR(nil)}})
	mustNotContain(t, viewOf(m), "on the factory screen")
}
