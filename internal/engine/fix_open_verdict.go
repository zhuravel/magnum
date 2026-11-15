package engine

// The verdict autofix = "open" keeps per own PR (KVPROpen), and the seen
// ledger behind it (kvPRFixSeen): what the look (fix_open.go) decided at
// the PR's head, in plain words, and what it remembers of the items it saw,
// the loops it saw start and end and the keys their fixers had. The engine
// is their only writer; the factory's screen reads the verdict.
//
// decideOpen (fixwork.DecideOpen) is the decision, a pure function of the
// facts the look gathers (openFacts), by the rules fixwork/open.go lists.

import (
	"fmt"
	"time"
)

// KVPROpen holds autofix = "open"'s verdict on an own PR (OpenVerdict as
// JSON), written by the engine's look; no row for a PR the look does not
// cover.
func KVPROpen(prID int64) string { return fmt.Sprintf("pr.%d.open", prID) }

// kvPRFixSeen holds the look's ledger of the PR (openLedger as JSON).
func kvPRFixSeen(prID int64) string { return fmt.Sprintf("pr.%d.fix_seen", prID) }

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
