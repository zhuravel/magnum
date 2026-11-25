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

// A service within its grace is held, never needing you: the titles say
// "held: MySQL on 127.0.0.1:3306 down 1m", short "MySQL held 1m", with no
// "start it" and no ✗; past the grace the same service is the fact that
// needs you.
func TestTitlesSayADownServiceWithinItsGraceIsHeld(t *testing.T) {
	f := DaemonFacts{ServicesDown: []ServiceDown{{Service: "MySQL on 127.0.0.1:3306", Kind: "MySQL", Since: boardNow.Add(-90 * time.Second), Held: true}}}
	facts := f.list(boardNow)
	if len(facts) != 1 || facts[0].full != "held: MySQL on 127.0.0.1:3306 down 1m" || facts[0].short != "MySQL held 1m" {
		t.Fatalf("facts %+v", facts)
	}
	said := f
	said.ServicesDown = []ServiceDown{{Service: "MySQL on 127.0.0.1:3306", Kind: "MySQL", Since: boardNow.Add(-90 * time.Second)}}
	if f.key(boardNow) == said.key(boardNow) {
		t.Error("the frame key does not tell a held service from one that needs you")
	}
}
