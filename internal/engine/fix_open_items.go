package engine

// The items autofix = "open" looks at on an own PR (fix_open.go) live in
// internal/fixwork (open_items.go: the keys, the quiet rules, the threads a
// fixer resolved, the look's part of the read), moved with the factory's
// look, their first reader there (DECISIONS "The factory's open verdict").
// The engine reads them under the names it had, through these aliases and
// wrappers over its own read (externalRead), until its fix code goes.

import (
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// quietRules are [pipeline] quiet_logins and quiet_markers
// (fixwork.QuietRules).
type quietRules = fixwork.QuietRules

// resolvedThread is another reviewer's thread a fixer login resolved
// (fixwork.ResolvedThread).
type resolvedThread = fixwork.ResolvedThread

// itemsInput is what openItemsOf makes the items of (fixwork.ItemsInput,
// over the engine's read): the look's whole read of GitHub, magnum's last
// review that stands at the head (nil: none), whether a finished loop was
// handed that review (handed), the conflict of the head with its base
// (zero: none), the quiet rules, the threads of the operator's open
// optional calls (optional) and whether the review's body has a
// `Description: ✗` line (described).
type itemsInput struct {
	read      externalRead
	sum       *store.ReviewSummary
	handed    bool
	conflict  fixConflict
	head      string
	quiet     quietRules
	optional  map[int64]bool
	described bool
}

// openItemsOf lists what is open on the PR (fixwork.OpenItemsOf).
func openItemsOf(in itemsInput) []openItem {
	return fixwork.OpenItemsOf(fixwork.ItemsInput{Read: in.read.look(), Sum: in.sum, Handed: in.handed, Conflict: in.conflict, Head: in.head,
		Quiet: in.quiet, Optional: in.optional, Described: in.described})
}

// othersItemsOf are the other reviewers' items of read
// (fixwork.OthersItemsOf).
func othersItemsOf(read externalRead, quiet quietRules) []openItem {
	return fixwork.OthersItemsOf(read.look(), quiet)
}

// look is r as fixwork's look keeps a read (fixwork.LookRead).
func (r externalRead) look() fixwork.LookRead {
	return fixwork.LookRead{Items: r.items, Outside: r.outside, Mine: r.mine, Quiet: r.quiet, Resolved: r.resolved}
}
