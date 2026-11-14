package engine

// A loop beside the fixer's calls (fixwork's beside.go). Under autofix =
// "open", an own PR whose attention is the fixer's decision calls alone,
// each in another reviewer's thread and not decided, holds no start on
// other work the look's whole read shows open: the look passes the calls
// on (openFacts.Calls) with their carry (besideCarry), starts the loop on
// that work with the calls' threads marked waiting in its row
// (fixwork.CallKeys in FixState.Waits, which every cycle's external file
// marks by the thread's first comment: externalItems.waiting) and the
// calls carried (FixState.Carried, one group under the report the
// attention names), and startFix lets autofix start over that attention
// (callsLetStart). The PR stays in needs_attention with the calls until
// the fixer's first push, whose forced re-review takes it to its round's
// states (forceReview clears the attention's words); from then on the
// calls ride the loop's row, and wherever the loop ends they are asked
// again with its own, each once (fix_carry.go): the PR is back in
// needs_attention with them. A call you decided meanwhile is a decision
// then, which the next loop builds (fix_decide.go).

import (
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
)

// besideCarry is what a loop beside calls carries of them (FixState.Carried),
// calls being the fixer's decision calls of pr's attention (repo's) that
// wait beside it: one group of the entries that make them again
// (fixwork.CallEntry) under the report the attention names, beside which
// the files place their threads. ok is false when the group would not ask
// exactly these calls again at the loop's end (a call in the older words,
// a thread the files cannot place): the attention then holds the start, as
// before.
func besideCarry(repo store.Repo, pr store.PR, calls []attention.FixCall) ([]FixCarry, bool) {
	report := attention.FixReport(deref(pr.LastError))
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
	again, left := needsYouCallsOf(entries, nil, report, pr.URL, fmt.Sprintf("%s#%d", repo.FullName(), pr.Number))
	if len(left) > 0 || !slices.Equal(again, calls) {
		return nil, false
	}
	return []FixCarry{{Report: report, NeedsYou: entries}}, true
}

// callsLetStart reports whether msg, an attention of the fixer's calls
// that a new loop autofix starts over (startFix), asks nothing of you that
// the loop may not run beside: you decided each of its calls (others, the
// other reviewers' items prepareFix read: callsDecided, and the loop builds
// them), or each one you did not decide waits beside the loop, carried in
// its row (carried, the look's start: fixwork.CallsBeside, besideCarry). A
// read that is missing lets nothing start.
func callsLetStart(msg string, others *externalRead, carried []FixCarry) bool {
	if others == nil {
		return false
	}
	if callsDecided(msg, others.decided) {
		return true
	}
	calls, ok := fixwork.CallsBeside(msg, others.decided)
	if !ok || len(calls) == 0 {
		return false
	}
	ids := map[string]bool{}
	for _, c := range carried {
		for _, entry := range c.NeedsYou {
			if n, ok := readNeedsYouEntry(entry); ok && n.ID != "" {
				ids[n.ID] = true
			}
		}
	}
	return !slices.ContainsFunc(calls, func(c attention.FixCall) bool { return !ids[c.Thread] })
}
