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
// prompt, and its loop fails saying so.

import (
	"context"
	"errors"
	"fmt"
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

// cleanAsk is what a fix asked on a review of magnum's that found nothing
// starts for (askNothing): the other reviewers' items that wait for an
// answer (others, their count), or the merge of the base alone (conflict),
// or, held below the GitHub floor, both looked at when it starts (low:
// conflict names the base alone).
type cleanAsk struct {
	others   int
	conflict *fixwork.Conflict
	low      bool
}

// words say what a fix asked on a review that found nothing does, in its
// answer and its plan ("" for a fix of magnum's review): "the fixer
// answers the other reviewers' 1 unanswered thread or comment: magnum's
// review of a1b2c3d found nothing"; the merge alone (conflictWords); held
// below the floor, that it reads them when it starts.
func (a cleanAsk) words(review string) string {
	short := textx.ShortSHA(review)
	switch {
	case a.others > 0:
		return fmt.Sprintf("the fixer answers the other reviewers' %s: magnum's review of %s found nothing",
			textx.Count(a.others, "unanswered thread or comment", "unanswered threads or comments"), short)
	case a.low && a.conflict != nil:
		return "the fixer answers the other reviewers' items that wait for an answer when the fix starts, else " +
			strings.TrimPrefix(conflictWords(*a.conflict, review), "the fixer ")
	case a.low:
		return fmt.Sprintf("the fixer answers the other reviewers' items that wait for an answer when the fix starts (the GitHub budget is "+
			"low, so nothing was read now): magnum's review of %s found nothing", short)
	case a.conflict != nil:
		return conflictWords(*a.conflict, review)
	}
	return ""
}

// othersOrMerge decides a fix on a review of magnum's at on (its short SHA)
// that found nothing, in the engine's order (othersWaiting): ok with
// others, the other reviewers' items read shows unanswered; else the merge
// of the base alone when merge finds a conflict (conflict), merge's error
// being why the merge could not be checked; else why not: a read that
// failed or that GitHub cut short, in the engine's words, or nothingToFix.
func othersOrMerge(label, on string, read externalRead, merge func() (*fixwork.Conflict, error)) (others int, conflict *fixwork.Conflict, err error) {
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
		return 0, nil, fmt.Errorf("%s: the review on %s found nothing, and the other reviewers' threads and comments could not be read: %s%s", label,
			on, textx.Clip(oneLine(read.err.Error()), 300), why)
	case len(read.cut) > 0:
		return 0, nil, fmt.Errorf("%s: the review on %s found nothing, and the other reviewers' threads and comments could not all be read (%s); "+
			"answer them by hand%s", label, on, strings.Join(read.cut, ", "), why)
	}
	return 0, nil, nothingToFix{why: fmt.Sprintf("nothing to fix: the review on %s found nothing and no other reviewer's thread or comment waits "+
		"for an answer%s", on, why), unchecked: unchecked != nil}
}

// askNothing is the ask of a fix on PR work w's review of magnum's that
// found nothing (nothing: fixAskable's refusal; the file's doc): below the
// floor, or a read the rate limit refused, the fix is held (low: queued,
// the others read and the base looked at when it starts); else the other
// reviewers' items read now as the poll identity, then the conflict
// (askConflict), then the refusal.
func (e *Engine) askNothing(ctx context.Context, nothing foundNothing) (cleanAsk, error) {
	fp, w := nothing.fp, nothing.w
	held := cleanAsk{low: true}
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
	others, c, err := othersOrMerge(prLabel(PRRef{Repo: w.Repo, Number: w.Number}), textx.ShortSHA(fp.Review.SHA), read,
		func() (*fixwork.Conflict, error) { return e.askConflict(ctx, fp, w) })
	if err != nil {
		return cleanAsk{}, err
	}
	return cleanAsk{others: others, conflict: c}, nil
}

// lookAlone is the look's start on the step's review of magnum's that found
// nothing (othersOrMerge): the other reviewers' items of this tick's read of
// the look, else of a read of its own as the poll identity (the engine's
// prepareFix read again when the look did not); else the conflict of the
// look's last check of the base (never a fetch: a look's start adds none to
// the tick), which a check that failed leaves unknown; else why not.
func (e *Engine) lookAlone(ctx context.Context, s *lookStep, w registry.PRWork) (others bool, conflict *fixwork.Conflict, err error) {
	read := s.read
	if read == nil {
		r := e.readExternal(ctx, w, s.c.look.fixPR(), s.c.in.loop)
		read = &r
	}
	pr := s.f.PR
	n, c, err := othersOrMerge(prLabel(PRRef{Repo: w.Repo, Number: w.Number}), textx.ShortSHA(s.f.Sum.SHA), *read,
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

// othersAlone checks a turn's read of the other reviewers' items for a loop
// whose first cycle answers them alone (l.Others: magnum's review found
// nothing): the read must have worked and show an item that waits for an
// answer, else the fixer, who would have nothing to do, gets no prompt.
func othersAlone(read externalRead, on string) error {
	if read.err != nil {
		return fmt.Errorf("the other reviewers' threads and comments, all the fixer would answer (the review on %s found nothing), could not be "+
			"read: %s", on, fixwork.UnreadCause(read.err))
	}
	if threads, conversation := read.items.Unanswered(); threads+conversation+len(read.items.Decisions) == 0 {
		return fmt.Errorf("nothing to fix: the review on %s found nothing and no other reviewer's thread or comment waits for an answer", on)
	}
	return nil
}
