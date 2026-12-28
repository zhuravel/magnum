package factory

// The other reviewers' items on a review that found nothing (DECISIONS
// "The look's starts"; the port of the engine's othersWaiting, spec 93's
// fix of talkable#12054). A fix asked on a review of magnum's that found
// nothing (fixAskable's "found nothing", foundNothing), and one the look
// starts there, starts when another reviewer's thread or comment waits for
// an answer: the fixer then answers those alone (fixAsk.Others, the loop's
// Others, the prompt's no findings). Only when nothing else starts the job
// is the merge with the base asked for (the engine's order, prepareFix; S5
// of T4c.1's brief): the ask's look at the base (askConflict), the look's
// recorded conflict for its start. A read the rate limit refused, below the
// floor, holds the fix as the floor holds a fix: it is queued, its start
// waits for the budget, and its turn reads the others and its step looks at
// the base then. A read that failed, one GitHub cut short and nothing that
// waits refuse, in the engine's words; a turn of such a fix whose read
// fails, or whose file cannot be written beside its report, gets no
// prompt, and its loop fails saying so. A head magnum has not reviewed in a
// manual repository takes the same path (fix_manual.go), in words that name
// no review (alone).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

// nothingToFix is the refusal of a fix on a review that found nothing while
// no other reviewer's item waits for an answer and no conflict was found;
// unchecked says the merge with the base could not be checked, so the
// conflict is unknown, not gone (the engine's mergeUncheckedError): the
// look asks again later, where a plain refusal needs you.
type nothingToFix struct {
	why       string
	unchecked bool
}

func (n nothingToFix) Error() string { return n.why }

// cleanAsk is what a fix asked on a review of magnum's that found nothing,
// or on a head magnum has not reviewed in a manual repository
// (fix_manual.go), starts for (askNothing): the other reviewers' items that
// wait for an answer (others, their count), or the merge of the base alone
// (conflict), or, held below the GitHub floor, both looked at when it
// starts (low: conflict names the base alone); alone says why they are the
// fix's whole work, and unlooked why an ask above the floor looked at no
// base (no clone yet, askConflict: conflict names the base alone).
type cleanAsk struct {
	others   int
	conflict *fixwork.Conflict
	low      bool
	alone    alone
	unlooked string
}

// alone is why a fix's whole work is the other reviewers' items, or the
// merge of a base the PR conflicts with: magnum's review on on (its short
// SHA) found nothing, or (unreviewed) magnum has not reviewed the head on,
// in a manual repository, where it reviews only when you ask
// (fix_manual.go). Its words never name a review that is not there.
type alone struct {
	on         string
	unreviewed bool
}

// found is the clause of a refusal: "the review on a1b2c3d found nothing",
// or "magnum has not reviewed a1b2c3d in this manual repository".
func (a alone) found() string {
	if a.unreviewed {
		return "magnum has not reviewed " + a.on + " in this manual repository"
	}
	return "the review on " + a.on + " found nothing"
}

// why is the clause of an answer: "magnum's review of a1b2c3d found
// nothing", or "magnum has not reviewed a1b2c3d: a manual repository, which
// magnum reviews only when you ask".
func (a alone) why() string {
	if a.unreviewed {
		return "magnum has not reviewed " + a.on + ": a manual repository, which magnum reviews only when you ask"
	}
	return "magnum's review of " + a.on + " found nothing"
}

// nothing is the refusal of such a fix while no other reviewer's item
// waits for an answer and no conflict was found (more: why the merge could
// not be checked, "" when it was): it says that no other reviewer waits.
func (a alone) nothing(more string) string {
	if a.unreviewed {
		return fmt.Sprintf("nothing to fix: no other reviewer's thread or comment waits for an answer at %s (a manual repository, which magnum "+
			"reviews only when you ask)%s", a.on, more)
	}
	return fmt.Sprintf("nothing to fix: the review on %s found nothing and no other reviewer's thread or comment waits for an answer%s", a.on,
		more)
}

// words say what a fix asked on a review that found nothing, or on a head
// magnum has not reviewed in a manual repository, does, in its answer and
// its plan ("" for a fix of magnum's review): "the fixer answers the other
// reviewers' 1 unanswered thread or comment: magnum's review of a1b2c3d
// found nothing"; the merge alone (conflictWords); held below the floor,
// that it reads them when it starts.
func (a cleanAsk) words() string {
	switch {
	case a.others > 0:
		return fmt.Sprintf("the fixer answers the other reviewers' %s: %s",
			textx.Count(a.others, "unanswered thread or comment", "unanswered threads or comments"), a.alone.why())
	case a.low && a.conflict != nil:
		return "the fixer answers the other reviewers' items that wait for an answer when the fix starts, else " +
			strings.TrimPrefix(conflictWords(*a.conflict, a.alone, a.unlooked), "the fixer ")
	case a.low:
		return "the fixer answers the other reviewers' items that wait for an answer when the fix starts (the GitHub budget is " +
			"low, so nothing was read now): " + a.alone.why()
	case a.conflict != nil:
		return conflictWords(*a.conflict, a.alone, a.unlooked)
	}
	return ""
}

// othersOrMerge decides a fix whose whole work is the other reviewers'
// items or the merge (a: a review of magnum's that found nothing, or a head
// it has not reviewed in a manual repository), in the engine's order
// (othersWaiting): ok with others, the other reviewers' items read shows
// unanswered; else the merge of the base alone when merge finds a conflict
// (conflict), merge's error being why the merge could not be checked; else
// why not: a read that failed or that GitHub cut short, in the engine's
// words, or nothingToFix.
func othersOrMerge(label string, a alone, read externalRead, merge func() (*fixwork.Conflict, error)) (others int, conflict *fixwork.Conflict,
	err error) {
	if read.err == nil {
		// fix_defaults.go: your decision in one of magnum's threads (a default you overturn) is work too
		if threads, conversation := read.items.Unanswered(); threads+conversation+len(read.items.Decisions) > 0 {
			return threads + conversation + len(read.items.Decisions), nil, nil
		}
	}
	c, unchecked := merge()
	if c != nil {
		return 0, c, nil
	}
	why := ""
	if unchecked != nil {
		why = "; " + textx.Clip(oneLine(unchecked.Error()), 300)
	}
	switch {
	case read.err != nil:
		return 0, nil, fmt.Errorf("%s: %s, and the other reviewers' threads and comments could not be read: %s%s", label, a.found(),
			textx.Clip(oneLine(read.err.Error()), 300), why)
	case len(read.cut) > 0:
		return 0, nil, fmt.Errorf("%s: %s, and the other reviewers' threads and comments could not all be read (%s); answer them by hand%s", label,
			a.found(), strings.Join(read.cut, ", "), why)
	}
	return 0, nil, nothingToFix{why: a.nothing(why), unchecked: unchecked != nil}
}

// askNothing is the ask of a fix on PR work w's review of magnum's that
// found nothing, or on its head magnum has not reviewed in a manual
// repository (nothing: fixAskable's refusal; the file's doc): below the
// floor, or a read the rate limit refused, the fix is held (low: queued,
// the others read and the base looked at when it starts); else the other
// reviewers' items read now as the poll identity, then the conflict
// (askConflict: with no clone yet, the base alone, looked at when it
// starts), then the refusal.
func (e *Engine) askNothing(ctx context.Context, nothing foundNothing) (cleanAsk, error) {
	fp, w, a := nothing.fp, nothing.w, nothing.alone()
	held := cleanAsk{low: true, alone: a}
	if fp.BaseRef != "" && e.mergeGit() != nil && e.d.Copies != nil {
		held.conflict = &fixwork.Conflict{Base: fp.BaseRef} // the step looks when the fix starts
	}
	if e.d.Threads != nil {
		if _, low := e.threadsLow(ctx, w); low {
			return held, nil
		}
	}
	read := e.readExternal(ctx, w, fp, e.loopOf(w))
	if errors.Is(read.err, github.ErrRateLimited) {
		if _, low := e.threadsLow(ctx, w); low { // the refusal told the meter: held as the floor holds it
			return held, nil
		}
	}
	unlooked := ""
	others, c, err := othersOrMerge(prLabel(PRRef{Repo: w.Repo, Number: w.Number}), a, read,
		func() (*fixwork.Conflict, error) {
			c, why, err := e.askConflict(ctx, fp, w)
			unlooked = why
			return c, err
		})
	if err != nil {
		return cleanAsk{}, err
	}
	return cleanAsk{others: others, conflict: c, alone: a, unlooked: unlooked}, nil
}

// lookAlone is the look's start on the step's review of magnum's that found
// nothing, or on a head magnum has not reviewed in a manual repository (the
// step's Sum nil there: fix_manual.go), by othersOrMerge: the other
// reviewers' items of this tick's read of
// the look, else of a read of its own as the poll identity (the engine's
// prepareFix read again when the look did not); else the conflict of the
// look's last check of the base (never a fetch: a look's start adds none to
// the tick), which a check that failed leaves unknown; else why not. waits
// are the loop's (fixAsk.Waits): beside items that all wait for you, the
// conflict is the loop's work, not them (allWait).
func (e *Engine) lookAlone(ctx context.Context, s *lookStep, w registry.PRWork, waits []string) (others bool, conflict *fixwork.Conflict, err error) {
	read := s.read
	if read == nil {
		r := e.readExternal(ctx, w, s.c.look.fixPR(), s.c.in.loop)
		read = &r
	}
	pr := s.f.PR
	a := alone{on: textx.ShortSHA(pr.HeadSHA), unreviewed: true}
	if s.f.Sum != nil {
		a = alone{on: textx.ShortSHA(s.f.Sum.SHA)}
	}
	if cf := openFixConflict(s.l.Conflict, pr.HeadSHA); cf.SHA != "" && allWait(*read, s.l, waits, e.quietRules()) {
		return false, &cf, nil
	}
	n, c, err := othersOrMerge(prLabel(PRRef{Repo: w.Repo, Number: w.Number}), a, *read,
		func() (*fixwork.Conflict, error) {
			if cf := openFixConflict(s.l.Conflict, pr.HeadSHA); cf.SHA != "" {
				return &cf, nil
			}
			if s.f.MergeUnchecked != "" {
				return nil, fmt.Errorf("its merge with %s could not be checked", s.f.MergeUnchecked)
			}
			return nil, nil
		})
	return n > 0, c, err
}

// allWait reports whether read, one that worked, shows no unanswered item
// and no decision of yours but those that wait for you (waits, as a loop's
// file marks them: writeExternal), the quiet bots' comments (quiet) and the
// bots' that an earlier loop was handed (l), which are no one's work.
func allWait(read externalRead, l fixwork.Ledger, waits []string, quiet fixwork.QuietRules) bool {
	if read.err != nil || len(read.items.Decisions) > 0 {
		return false
	}
	x := read.items.Waiting(l.WaitKeys(waits)).Twinned()
	return !slices.ContainsFunc(x.Threads, func(t fixwork.ExternalThread) bool { return !t.Answered && !t.Waits }) &&
		!slices.ContainsFunc(x.Conversation, func(r fixwork.ExternalRemark) bool {
			_, handed := l.Handed[fixwork.RemarkKey(r)]
			return !r.Answered && !r.Waits && !quiet.Login(r.Author) && !read.look.Quiet[r.ID] && (!handed || !strings.HasSuffix(r.Author, "[bot]"))
		})
}

// othersAlone checks a turn's read of the other reviewers' items for a loop
// whose first cycle answers them alone (l.Others: a, magnum's review found
// nothing, or it has not reviewed the head in a manual repository): the
// read must have worked and show an item that waits for an answer, else
// the fixer, who would have nothing to do, gets no prompt.
func othersAlone(read externalRead, a alone) error {
	if read.err != nil {
		return fmt.Errorf("the other reviewers' threads and comments, all the fixer would answer (%s), could not be read: %s", a.found(),
			fixwork.UnreadCause(read.err))
	}
	if threads, conversation := read.items.Unanswered(); threads+conversation+len(read.items.Decisions) == 0 {
		return errors.New(a.nothing(""))
	}
	return nil
}
