package tui

import (
	"strings"
	"testing"
	"time"
)

// A service of the machine that is down is a fact of the titles beside the
// watches whose polls fail: "MySQL on 127.0.0.1:3306 down 12m: start it"
// whole, "MySQL ✗ 12m" short, cleaned; the frame key changes with it, so
// the cached titles redraw, and the board's title draws it.
func TestTitlesNameADownServiceOfTheMachine(t *testing.T) {
	f := DaemonFacts{ServicesDown: []ServiceDown{{Service: "MySQL on 127.0.0.1:3306\x1b[31m", Kind: "MySQL", Since: boardNow.Add(-12 * time.Minute)}},
		PollsFailing: []WatchFailing{{Watch: "talkable", Since: boardNow.Add(-47 * time.Minute)}}}
	facts := f.list(boardNow)
	if len(facts) != 2 || facts[0].full != "MySQL on 127.0.0.1:3306 down 12m: start it" || facts[0].short != "MySQL ✗ 12m" {
		t.Fatalf("facts %+v", facts)
	}
	without := f
	without.ServicesDown = nil
	if f.key(boardNow) == without.key(boardNow) {
		t.Error("the frame key ignores the down service")
	}
	m := boardWithFacts(t, 400, 24, without)
	mustNotContain(t, viewOf(m), "down 12m")
	m, _ = send(t, m, prbDataMsg{rows: boardRows(), facts: f})
	mustContain(t, strings.Split(viewOf(m), "\n")[0], "MySQL on 127.0.0.1:3306 down 12m: start it")
}
