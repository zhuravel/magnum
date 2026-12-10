package fixwork

// What a fix loop held for you left, beside a person's new review work
// (DECISIONS "A person's new change request starts a fix loop beside what
// an earlier loop left you"). A PR whose attention is the end of a loop
// held for you (needs you) started no loop on new work (rule 2), so a
// colleague's change request waited behind the loop's own leftovers until
// you answered them. Now, where the factory's look reads what that loop
// left (Facts.Left, from the loop's record) and a person's review work that
// no loop was handed is open, the rules after rule 2 decide without the
// attention: a loop starts on the work, and what the held loop left waits
// beside it, carried to the new loop's end (the factory's start writes it
// in the loop's Carried), where it is the PR's attention again. Only what
// no fixer of the new loop is handed again waits so: a local review's
// finding (no thread on GitHub) and the PR's description while magnum's
// review of the head has no `Description: ✗` line. A call in magnum's own
// thread (magnum's review keeps that finding open, and the new fixer would
// take it again), a conflict with the base, or an entry magnum cannot read
// holds the start as before, and so does work that is no person's review
// (a bot's thread, magnum's own new review, a conversation comment alone).

import (
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/textx"
)

// decideLeft is rule 2's verdict on a PR whose attention is the end of a
// fix loop held for you, what that loop left being f.Left, when each entry
// of it waits aside (leftAside) and a person's review work no loop was
// handed is open (personsReview): the rules after rule 2 decide without
// the attention, and their verdict stands when it is on a loop's start on
// work or what holds it (the day's cap of loops among them), with what the
// loop left named in its words (LeftWords). ok is false for any other
// verdict, which leaves rule 2's. v is DecideOpen's verdict so far.
func decideLeft(f Facts, v OpenVerdict) (OpenVerdict, []Item, []Item, bool) {
	if len(f.Left) == 0 || !leftAside(f.Left, f.Described) {
		return v, nil, nil, false
	}
	g := f
	g.Attention = ""
	if work, _ := openWorkOf(g); !slices.ContainsFunc(work, personsReview) {
		return v, nil, nil, false
	}
	bv, work, needs, on := decideOn(g, v)
	if on != onWork {
		return v, nil, nil, false
	}
	bv.Why += "; " + LeftWords(f.Left)
	return bv, work, needs, true
}

// personsReview reports whether it is a person's review work: a thread, or
// a review body (a change request among them), of another reviewer who is
// not a bot.
func personsReview(it Item) bool {
	return it.Class == ClassPerson && (it.Kind == ItemThread || it.Kind == ItemReview)
}

// The holds that keep a person's review work from a loop's start, in the
// words of the factory heartbeat's ask (OpenVerdict.BehindHold).
const (
	BehindAttention = "the PR's attention"
	BehindStop      = "your stop of its fix loop"
	BehindCap       = "the day's cap of fix loops"
)

// holdBehind names in v the person's review work in work (personsReview)
// whose start the hold keeps: Behind and BehindHold, which the factory's
// heartbeat asks you about. Work with no person's review names nothing.
func holdBehind(v *OpenVerdict, work []Item, hold string) {
	for _, it := range work {
		if personsReview(it) {
			v.Behind = append(v.Behind, it.URL)
		}
	}
	if len(v.Behind) > 0 {
		v.BehindHold = hold
	}
}

// leftAside reports whether every entry left (at least one) waits aside of
// a new loop: a local review's finding, or the PR's description while
// magnum's review of the head does not ask for it (described false).
func leftAside(left []FixCarry, described bool) bool {
	entries := leftEntries(left)
	return len(entries) > 0 && !slices.ContainsFunc(entries, func(entry string) bool {
		if _, ok := ReadLocalEntry(entry); ok {
			return false
		}
		n, ok := ReadNeedsYouEntry(entry)
		return !ok || n.Place != DescriptionPlace || described
	})
}

// leftEntries are the entries of left, each once.
func leftEntries(left []FixCarry) []string {
	var out []string
	for _, c := range left {
		for _, entry := range c.NeedsYou {
			if !slices.Contains(out, entry) {
				out = append(out, entry)
			}
		}
	}
	return out
}

// LeftWords name what a fix loop held for you left, which waits beside a
// loop on a person's review work: "1 finding a loop left waits for you
// (local finding F1 P2 app/a.rb:19)".
func LeftWords(left []FixCarry) string {
	entries := leftEntries(left)
	n := len(entries)
	return textx.Count(n, "finding", "findings") + " a loop left " + textx.Plural(n, "waits", "wait") + " for you (" +
		strings.Join(NeedsYouNames(entries), ", ") + ")"
}
