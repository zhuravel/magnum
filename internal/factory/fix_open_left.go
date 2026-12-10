package factory

// What a fix loop held for you left, beside a person's new review work
// (fixwork's left.go; DECISIONS "A person's new change request starts a
// fix loop beside what an earlier loop left you"). The look reads what the
// held loop left from its record (loopLeft) while the PR's attention is
// that loop's end, and fixwork.DecideOpen decides whether a loop starts on
// a person's review work beside it; the start carries it (lookStart: the
// ask's Carried, which the new loop's record takes at its start), so the
// new loop's end asks it again, and the PR's row says it waits while the
// loop runs (carriedWaits).

import "github.com/zhuravel/magnum/internal/fixwork"

// loopLeft is what the fix loop held for you on in's PR left (the calls it
// carried and its last cycle's entries, as fixwork.CarryOn carries them on),
// when msg, the PR's attention as the look takes it, is that loop's end:
// its record's attention of the fixer's calls alone (heldOnCalls: not an
// end whose words name another cause beside them), in the words magnum
// stores. nil otherwise.
func loopLeft(in lookInput, msg string) []fixwork.FixCarry {
	l, a := in.loop, in.loop.Attention
	if !in.hasLoop || !l.heldOnCalls() || fixwork.AttentionMessage(a.Why) != msg {
		return nil
	}
	return fixwork.CarryOn(l.Carried, l.Report, l.NeedsYou, l.answeredSet(), l.Details)
}
