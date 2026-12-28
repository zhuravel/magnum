package factory

// The repair of the factory's earlier hand-offs (DECISIONS "The factory
// resolves people's reviews"): before this build, a loop that ended for a
// cause (its local round unavailable, its fixer failed, your stop) handed
// the look every unanswered item of its last cycle's file, so another
// reviewer's items waited for you though no fixer had answered them. The
// look's first step on a PR's work in this build re-opens such items,
// once: it deletes their keys from the ledger's Handed, and the fixer
// works them. Only the other reviewers' keys (thread: and remark:) handed
// within repairWindow before the look, never a review: key (re-opening an
// old review of magnum's would start an autofix loop on it) and never
// magnum's own threads; and only those handed at or after the PR work's
// import (pr_work.imported_at): a ledger an import brought is magnum's,
// its hand-offs magnum's own, made before it, which the factory's records
// say nothing of (the review of resolvereviews, P3-2: a PR handed back to
// magnum and over again brings magnum's ledger, its repair mark unset, and
// the factory's records of the earlier flip could match its hand-offs by
// chance). The evidence of the keys handed at one time T is
// structured and the factory's own: the cycle is the newest entry of the
// PR's cycles record with At at or before T; the factory pushed nothing
// between its At and T (pr_work.Pushed); and a review cycle of the PR work
// that started at or after At ended unavailable at or before T, or a
// fix.failed or fix.stopped event of the PR work's key came after At, at or
// before T. Nothing else: turn.json and loop.json hold the newest loop
// alone, the files beside a cycle's report may be a later loop's (the
// report's path is keyed by the head), and the events are read by kind and
// key prefix, never their words.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// repairWindow bounds the hand-offs the repair re-opens: those of the 14
	// days before the PR's first look on this build.
	repairWindow = 14 * 24 * time.Hour
	// repairEventsMax bounds the read of the fix.failed and fix.stopped
	// events the repair weighs, the newest of every PR's work: far more than
	// the factory's loops write in repairWindow.
	repairEventsMax = 2000
)

// lookRepair re-opens, once per PR work's ledger (its Repaired: a ledger
// an import brings has none, and its hand-offs, before the import, are
// never weighed), the other reviewers' items the step's ledger's Handed
// holds that a loop of the factory's handed at an end for a cause, since
// the PR work's import (this file's doc), and says how
// many and why (fix.reopened). A read that fails re-opens nothing and
// leaves the mark unset: the next look tries again.
func (e *Engine) lookRepair(ctx context.Context, s *lookStep) {
	l, w, now := &s.l, s.c.in.w, s.f.Now
	if l.Repaired {
		return
	}
	groups := map[time.Time][]string{}
	for k, at := range l.Handed {
		if (strings.HasPrefix(k, "thread:") || strings.HasPrefix(k, "remark:")) && !at.Before(now.Add(-repairWindow)) && !at.Before(w.ImportedAt) {
			groups[at] = append(groups[at], k)
		}
	}
	if len(groups) == 0 {
		l.Repaired = true
		return
	}
	rec, err := readCycles(e.cyclesPath(w))
	var cycles []registry.Cycle
	var evs []registry.Event
	if err == nil {
		cycles, err = e.reg.WorkCycles(ctx, w.ID)
	}
	if err == nil {
		evs, err = e.reg.RecentEvents(ctx, repairEventsMax, "fix.failed", "fix.stopped")
	}
	if err != nil {
		e.log.Warn("fix lane: the look: read what the factory's hand-offs ended on; the next look repairs them", "work", w.ID, "err", err)
		return
	}
	n, causes := 0, map[string]int{}
	for at, keys := range groups {
		cause := handedForCause(rec, cycles, evs, w.Pushed, workKey(w)+": ", at)
		if cause == "" {
			continue
		}
		for _, k := range keys {
			delete(l.Handed, k)
			delete(l.HandedLast, k)
		}
		n += len(keys)
		causes[cause] += len(keys)
	}
	l.Repaired = true
	if n == 0 {
		return
	}
	var why []string
	for _, c := range slices.Sorted(maps.Keys(causes)) {
		why = append(why, fmt.Sprintf("%d after %s", causes[c], c))
	}
	e.event(ctx, w.TaskID, "fix.reopened", registry.PhaseInfo, fmt.Sprintf("%s: the factory re-opens %s of other reviewers that its loops "+
		"left you at an end that pushed nothing (%s): the fixer works them", workKey(w), textx.Count(n, "item", "items"), strings.Join(why, "; ")))
}

// handedForCause is why the keys handed at at were handed at an end for a
// cause (lookRepair's evidence), "" when the record does not show one: the
// newest entry of rec with At at or before at, no push of the factory's
// (pushed) after its At and at or before at, and one of a review cycle of
// the PR work (cycles) started at or after that At and ended unavailable at
// or before at, or a fix.failed or fix.stopped event of the PR work (evs,
// whose text starts with prefix: its key) after that At and at or before
// at.
func handedForCause(rec lookCycles, cycles []registry.Cycle, evs []registry.Event, pushed []fixwork.CIPush, prefix string, at time.Time) string {
	from, found := time.Time{}, false
	for _, c := range rec.Cycles {
		if !c.At.After(at) && (!found || !c.At.Before(from)) {
			from, found = c.At, true
		}
	}
	if !found || slices.ContainsFunc(pushed, func(p fixwork.CIPush) bool { return p.At.After(from) && !p.At.After(at) }) {
		return ""
	}
	if slices.ContainsFunc(cycles, func(c registry.Cycle) bool {
		return c.Exit == registry.ExitUnavailable && !c.Started.Before(from) && !c.Ended.IsZero() && !c.Ended.After(at)
	}) {
		return "a local round that did not finish"
	}
	for _, ev := range evs {
		if !strings.HasPrefix(ev.Text, prefix) || !ev.At.After(from) || ev.At.After(at) {
			continue
		}
		switch ev.Kind {
		case "fix.failed":
			return "a loop that failed"
		case "fix.stopped":
			return "your stop"
		}
	}
	return ""
}
