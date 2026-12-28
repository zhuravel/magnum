package factory

// The look's read of GitHub and its items (DECISIONS "The factory's open
// verdict"; the port of the engine's openLookRead, readWanted, openReadDue
// and openRead): the read is the fix lane's own (readExternal, as the PR's
// watch's poll identity, under the read's bound), with the look's part of
// the same lists (fixwork.LookReadOf: magnum's threads, the quiet markers,
// the threads a fixer resolved), and the items come from it
// (fixwork.OthersItemsOf, MagnumItemsOf) with magnum's review that stands
// at the head, the conflict of the head with its base, your optional calls
// (the PR work's records, never written by the look) and your decisions on
// the fixer's calls (facts only: the start beside them is T4d.2's).

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// lookRead is the look's read of GitHub and its check of the merge with the
// base while the verdict wants them (readWanted; a read only when due,
// above the budget floor and within the tick's openReadsPerTick, counted in
// reads), then the items of a whole read into the facts: the others',
// magnum's (its review handed to no loop while none runs), the optional
// calls and your decisions on the fixer's calls.
func (e *Engine) lookRead(ctx context.Context, s *lookStep, reads *int) {
	f, l := &s.f, &s.l
	pr, now := f.PR, f.Now
	if readWanted(*f) && !s.again { // a queued fix's decision at its start reads nothing (lookStands)
		if openReadDue(l.Read, s.fp, pr.HeadSHA, now) && !f.Low && *reads < openReadsPerTick {
			*reads++
			e.openRead(ctx, s)
		}
		e.openConflictCheck(ctx, s) // fix_open_base.go
	}
	f.Whole, f.Failed = openWhole(l.Read, s.fp, pr.HeadSHA)
	if f.Fix != nil && f.Raised && f.Attention == attention.KindFix { // a loop at work beside the look's raise needs no new read to say so
		f.RaiseAside = !endsElse(s)
	}
	if !f.Whole {
		return
	}
	f.Cut = l.Read.Cut
	hasRow := f.Fix != nil || f.FixBad
	handed := !hasRow && f.Sum != nil && l.HandedReview(f.Sum.RunID)
	var optional map[int64]bool
	if !f.Failed && len(f.Cut) == 0 { // your optional calls, as the read shows them
		f.Optional, optional = lookOptional(s.c.in.optional, l.Read.Mine, f.Sum)
		f.OptionalP3 = fixwork.OptionalSplit(l.Read.Mine, f.Sum, optional)
	}
	w := s.c.in.w
	f.Described = f.Sum != nil && e.reviewDescribes(w.Repo, w.Number, f.Sum.SHA) // the review's Description line is work
	mine := l.Read.Mine
	if f.Manual && f.Sum == nil { // fix_manual.go: an older head's review of magnum's is no work and no wait in a manual repository
		mine = nil
	}
	f.Items = append(slices.Clone(l.Read.Others), fixwork.MagnumItemsOf(mine, f.Sum, handed, openFixConflict(l.Conflict, pr.HeadSHA),
		pr.HeadSHA, optional, f.Described)...)
	f.Items = append(f.Items, e.polishItems(w, f.Sum, pr.HeadSHA, mine)...) // verdicts.go: optional findings judged worth a fix
	if f.Attention == attention.KindFix && !f.Failed && len(f.Cut) == 0 {   // your decisions answer the fixer's calls
		msg, decided := s.attn, func(root int64) bool { return fixwork.DecisionOf(f.Items, root) } // magnum's row's, or one a loop's end kept
		if f.Raised {                                                                              // the look's own raise: its items wait aside, and so do the calls of the loop held for you that it names
			msg = heldWhy(s)
			f.RaiseAside = msg == "" && !endsElse(s)
		} else {
			f.Decided = fixwork.CallsDecided(msg, decided)
		}
		// the calls you did not decide wait beside a loop on other work, which carries them to its end
		if calls, ok := fixwork.CallsBeside(msg, decided); ok && !f.Decided {
			carry, carried := heldCarry(s.c.in.loop, s.c.look.Repo, pr, calls)
			if !carried {
				carry, carried = besideCarry(s.c.look.Repo, pr, msg, calls)
			}
			if carried {
				f.Calls, s.beside = calls, carry
			}
			f.RaiseAside = f.Raised && (carried || len(calls) == 0)
		}
		if !f.Raised && !f.Decided && len(f.Calls) == 0 { // fix_open_left.go: what a held loop left waits beside a person's review work
			f.Left = loopLeft(s.c.in, msg)
		}
	}
}

// openRead reads the step's PR's other reviewers and magnum's threads from
// GitHub, as the fix lane reads them for a cycle (readExternal, as the
// watch's poll identity, under the read's bound), answers on a whole read
// the review bodies whose every thread has its answer (answerSummaries),
// then keeps it in the ledger's read and for this tick (s.read: T4d.2's
// start hands it to the loop).
func (e *Engine) openRead(ctx context.Context, s *lookStep) {
	w, l, pr, now := s.c.in.w, &s.l, s.f.PR, s.f.Now
	read := e.readExternal(ctx, w, s.c.look.fixPR(), s.c.in.loop)
	if read.err != nil {
		l.Read.FailedAt, l.ReadFails = now, l.ReadFails+1
		e.log.Info("fix lane: the look: the PR's threads and comments could not be read", "work", w.ID, "err", read.err, "failures", l.ReadFails)
		return
	}
	l.ReadFails = 0
	if len(read.cut) == 0 { // fix_summary.go: a review body every thread of whose review has its answer is answered now
		e.answerSummaries(ctx, s, &read)
	}
	l.Read = fixwork.LedgerRead{Print: s.fp, At: now, Head: pr.HeadSHA, Cut: read.cut, Others: fixwork.OthersItemsOf(read.look, e.quietRules()),
		Mine: read.look.Mine, Outside: read.look.Outside}
	s.read = &read
}

// openReadDue reports whether the look reads GitHub for a PR whose last
// read is r, at the fingerprint fp and head: never read, the PR changed,
// or the safety read is due; a read that failed is tried again
// openReadRetry later.
func openReadDue(r fixwork.LedgerRead, fp, head string, now time.Time) bool {
	if !r.FailedAt.IsZero() && r.FailedAt.After(r.At) && now.Sub(r.FailedAt) < openReadRetry {
		return false
	}
	return r.At.IsZero() || r.Print != fp || r.Head != head || now.Sub(r.At) >= openReadEvery ||
		!r.FailedAt.IsZero() && r.FailedAt.After(r.At)
}

// openWhole reports whether r is a whole read of the PR at the fingerprint
// fp and head (whole), and whether the last read since failed (failed).
func openWhole(r fixwork.LedgerRead, fp, head string) (whole, failed bool) {
	failed = !r.FailedAt.IsZero() && r.FailedAt.After(r.At)
	return !r.At.IsZero() && r.Print == fp && r.Head == head, failed
}

// readWanted reports whether the look's read of GitHub can change f's
// verdict: the look covers the PR, no loop runs or is held, no stalemate
// waits, magnum is done at the head (one that needs attention after a
// review of the head is; in a manual repository, no round of the head you
// asked for runs: fixwork.MagnumDue) and has no replies to re-decide (none
// in a manual repository, where no reply round comes by itself), unless
// the look's own raise holds the PR. Otherwise the read waits, and spends
// no GitHub budget on a PR whose verdict it cannot move.
func readWanted(f fixwork.Facts) bool {
	if f.Off != "" || f.Fix != nil || f.FixBad || f.Held != "" || len(f.Stalemate) > 0 || f.Pending > 0 && !f.Raised && !f.Manual {
		return false
	}
	if f.PR.State == store.PRNeedsAttention { // its leftovers, and the lift, need the read
		return store.Deref(f.PR.ReviewedSHA) == f.PR.HeadSHA
	}
	why, _, _ := fixwork.MagnumDue(f)
	return why == ""
}

// openPrune drops from the ledger's handed, nothing and raised keys those
// that a whole read no longer shows open (items): resolved, answered,
// deleted, or a thread with a newer latest comment, whose new key is new
// work. A key handed after the read was made stays: the read may predate
// the item.
// The raised keys stay while the look's lift of them is asked
// (fix_open_needs.go): until magnum's answer, the raise is still up, and
// the lift is asked again on them after a refusal.
func openPrune(l *fixwork.Ledger, items []fixwork.Item) {
	open := map[string]bool{}
	for _, it := range items {
		open[it.Key] = true
	}
	gone := func(k string, at time.Time) bool { return !open[k] && l.Read.At.After(at) }
	maps.DeleteFunc(l.Handed, gone)
	maps.DeleteFunc(l.HandedLast, func(k string, _ time.Time) bool { return l.Handed[k].IsZero() })
	maps.DeleteFunc(l.Nothing, gone)
	if a := l.Asked; a == nil || !a.Lift {
		l.Raised = slices.DeleteFunc(l.Raised, func(k string) bool { return !open[k] })
	}
}

// openFixConflict is the conflict c as the fix reads it (zero: none, or
// one checked at another head).
func openFixConflict(c fixwork.LedgerConflict, head string) fixwork.Conflict {
	if c.Head != head || len(c.Paths) == 0 {
		return fixwork.Conflict{}
	}
	return fixwork.Conflict{Base: c.Base, SHA: c.Tip, Paths: c.Paths}
}

// lookOptional are the optional calls of calls (the PR work's records)
// whose thread mine (magnum's unresolved threads, as the look's whole read
// lists them) shows open and waiting (fixwork.OptionalWaits), in the
// record's order, and their threads (the engine's openOptional): your
// calls still waiting. A call whose thread is resolved or gone waits no
// more, and so does one of an earlier review's P3 that still waits when
// sum, magnum's review that stands at the head, keeps no earlier P3 open:
// that review counts it fixed or answered. The look writes no record: the
// loop's record is the fix lane's (the engine's look dropped such calls
// from its row).
func lookOptional(calls []fixwork.OptionalCall, mine []fixwork.MagnumThread, sum *store.ReviewSummary) ([]fixwork.OptionalCall, map[int64]bool) {
	if len(calls) == 0 {
		return nil, nil
	}
	byRoot := make(map[int64]fixwork.MagnumThread, len(mine))
	for _, mt := range mine {
		byRoot[mt.RootID] = mt
	}
	taken := sum != nil && sum.OpenCounts != nil && sum.OpenCounts[3] == 0 // no earlier P3 open at the head
	var open []fixwork.OptionalCall
	threads := map[int64]bool{}
	for _, c := range calls {
		mt, ok := byRoot[c.Thread]
		if !ok || taken && fixwork.OptionalWaits(c, mt) && (mt.ReviewID == 0 || mt.ReviewID != sum.ReviewID) || !fixwork.OptionalWaits(c, mt) {
			continue
		}
		open, threads[c.Thread] = append(open, c), true
	}
	return open, threads
}

// heldCarry is what a loop beside calls carries of them when they are the
// calls of l, the fix loop held for you: that loop's own entries of them,
// with the fixer's words and the details of its options (fixwork.CarryOn),
// so the loop's end asks them as they were asked. ok is false when they do
// not make exactly these calls again.
func heldCarry(l fixLoop, repo store.Repo, pr store.PR, calls []attention.FixCall) ([]fixwork.FixCarry, bool) {
	if l.Attention == nil || len(calls) == 0 {
		return nil, false
	}
	asked := map[string]bool{}
	for _, c := range calls {
		asked[c.Thread] = true
	}
	var carry []fixwork.FixCarry
	for _, g := range fixwork.CarryOn(l.Carried, l.Report, l.NeedsYou, l.answeredSet(), l.Details) {
		needs := slices.DeleteFunc(slices.Clone(g.NeedsYou), func(entry string) bool {
			n, ok := fixwork.ReadNeedsYouEntry(entry)
			return !ok || !asked[n.ID]
		})
		if len(needs) > 0 {
			carry = append(carry, g.Kept(needs, g.AnsweredSet()))
		}
	}
	again, left := fixwork.LoopCalls(carry, nil, nil, "", pr.URL, fmt.Sprintf("%s#%d", repo.FullName(), pr.Number))
	return carry, len(left) == 0 && slices.Equal(again, calls)
}

// besideCarry is what a loop beside calls carries of them (the engine's
// besideCarry, for T4d.2's start), calls being the fixer's decision calls
// of pr's attention (repo's; its message msg: lookStep.attn) that wait
// beside it: one group of the entries that make them again
// (fixwork.CallEntry) under the report the attention names. ok is false
// when the group would not ask exactly these calls again at the loop's end
// (a call in the older words, a thread the files cannot place): the
// attention then holds the start, as before.
func besideCarry(repo store.Repo, pr store.PR, msg string, calls []attention.FixCall) ([]fixwork.FixCarry, bool) {
	report := attention.FixReport(msg)
	if report == "" || len(calls) == 0 {
		return nil, false
	}
	entries := make([]string, 0, len(calls))
	for _, c := range calls {
		entry, ok := fixwork.CallEntry(c)
		if !ok {
			return nil, false
		}
		entries = append(entries, entry)
	}
	again, left := fixwork.NeedsYouCallsOf(entries, nil, report, pr.URL, fmt.Sprintf("%s#%d", repo.FullName(), pr.Number))
	if len(left) > 0 || !slices.Equal(again, calls) {
		return nil, false
	}
	return []fixwork.FixCarry{{Report: report, NeedsYou: entries}}, true
}
