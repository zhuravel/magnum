package engine

// The learned corpus (DECISIONS "The daemon keeps a learned eval corpus"):
// after every retro the daemon rewrites paths.Layout.LearnCorpus from the
// registry, one eval case per general miss magnum should have found and per
// general finding an author declined as wrong or ranked too high
// (learn.CaseFromMiss, learn.CaseFromDecline), so `magnum eval` and the
// gate of a skill change replay what magnum learned from.
//
// Which rows a gate can replay is one test (replayTest: a watch covers the
// repository and the PR has no Codex flag, neither the registry's nor one a
// refused replay left in eval's list: refusedReplays), which the corpus, the
// editor's window (editWindow, learn_schedule.go), the gate's reason for a
// target without a case (gateNoCase, learn_gate.go), the gate's own skip of
// a flagged PR (gateFlagged) and the counts of `magnum learn` and `magnum
// status` (CountLearnOutside, CountLearnInputs) all read, so the editor is
// never given a row whose lesson no gate can prove.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/learn"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Why no gate can replay a learned row (replayTest).
const (
	// OutsideFlagged: the row's PR is flagged for Codex, in the registry (a
	// flag that cannot be read counts as one) or in eval's list of refused
	// replays (refusedReplays): it is never replayed.
	OutsideFlagged = "flagged"
	// OutsideUnwatched: no watch covers the row's repository, so a replay
	// would have no roles and no identity.
	OutsideUnwatched = "unwatched"
)

// replayTest is the corpus's test of a learned row: why no gate can replay
// a row of PR prID, number number of repository repo (OutsideUnwatched,
// OutsideFlagged; "" = one can). watched says whether a watch covers a
// repository, flagged whether a PR has a Codex flag (eitherFlag), asked once
// per PR and only for a watched repository, as the corpus always did: a
// flagged PR of a repository no watch covers counts as unwatched.
func replayTest(watched func(repo string) bool, flagged func(prID int64, repo string, number int) bool) func(prID int64, repo string, number int) string {
	flags := map[int64]bool{}
	return func(prID int64, repo string, number int) string {
		if !watched(repo) {
			return OutsideUnwatched
		}
		f, seen := flags[prID]
		if !seen {
			f = flagged(prID, repo, number)
			flags[prID] = f
		}
		if f {
			return OutsideFlagged
		}
		return ""
	}
}

// refusedReplays reads eval's list of the cases whose replay Codex refused
// (eval.FlaggedFile under root, the eval runs' root) and reports whether PR
// number of repo is in it, letter case aside. A replay that ends refused, a
// gate's included, is recorded there alone (evalrun.RunCase): no flag
// reaches the registry, so a test that read only the registry gave a target
// refused in a gate back to the editor. An error when the list cannot be
// read: the caller takes no PR for unflagged then.
func refusedReplays(root string) (func(repo string, number int) bool, error) {
	flagged, err := eval.LoadFlagged(root)
	if err != nil {
		return nil, err
	}
	prs := map[string]bool{}
	for _, f := range flagged {
		prs[strings.ToLower(strings.TrimSpace(f.PR))] = true
	}
	return func(repo string, number int) bool { return prs[strings.ToLower(repo)+"#"+strconv.Itoa(number)] }, nil
}

// eitherFlag is the flag half of the corpus's test: Codex flagged a PR when
// a replay of it was refused (refused: refusedReplays) or the registry holds
// its flag (inRegistry: the daemon's codexFlag, the CLI's read of the PR's
// record).
func eitherFlag(refused func(repo string, number int) bool, inRegistry func(prID int64) bool) func(prID int64, repo string, number int) bool {
	return func(prID int64, repo string, number int) bool { return refused(repo, number) || inRegistry(prID) }
}

// noReplay is replayTest over the daemon's config, eval's list of refused
// replays and the PRs' flags as the engine reads them (codexFlag: the PR's
// own, one a refused round could not write yet, one the factory's stack
// links give it). An error when the list cannot be read.
func (e *Engine) noReplay(ctx context.Context) (func(prID int64, repo string, number int) string, error) {
	refused, err := refusedReplays(e.d.Layout.Eval())
	if err != nil {
		return nil, err
	}
	return replayTest(func(repo string) bool { return e.cfg.WatchFor(repo) != nil },
		eitherFlag(refused, func(prID int64) bool { _, f := e.codexFlag(ctx, prID); return f })), nil
}

// storedReplayTest is replayTest outside the daemon (`magnum learn`,
// `magnum status`): cfg's watches, eval's list of refused replays under
// layout and the Codex flags the registry records (a flag a refused round
// has not written yet is the daemon's alone; a record that cannot be read
// counts as a flag, as in the daemon). An error when the list cannot be
// read.
func storedReplayTest(ctx context.Context, st *store.Store, cfg *config.Config, layout paths.Layout) (func(prID int64, repo string, number int) string, error) {
	refused, err := refusedReplays(layout.Eval())
	if err != nil {
		return nil, err
	}
	return replayTest(func(repo string) bool { return cfg.WatchFor(repo) != nil },
		eitherFlag(refused, func(prID int64) bool {
			_, ok, err := st.GetKV(ctx, store.KVPRCodexFlag(prID))
			return ok || err != nil
		})), nil
}

// LearnOutside counts the editor's evidence (editorEvidence: the general
// misses of P0 to P2 and the general findings declined as wrong or
// over-ranked, still new) that waits outside the editor because no gate can
// replay it (replayTest), by why: its PR is flagged for Codex, or no watch
// covers its repository. Such a row stays new, is never written to
// inputs.json and wakes no edit; lifting the flag or watching the repository
// brings it back.
type LearnOutside struct {
	Flagged   int `json:"flagged"`
	Unwatched int `json:"unwatched"`
}

// Total is how many inputs wait outside the editor.
func (o LearnOutside) Total() int { return o.Flagged + o.Unwatched }

// add counts a row that waits outside for why.
func (o *LearnOutside) add(why string) {
	switch why {
	case OutsideFlagged:
		o.Flagged++
	case OutsideUnwatched:
		o.Unwatched++
	}
}

// Line says the count in one line, for `magnum learn` and the editor's
// refusals: "44 new inputs wait outside the editor: 43 on PRs flagged for
// Codex, 1 in a repository no watch covers"; "" when none waits.
func (o LearnOutside) Line() string {
	if o.Total() == 0 {
		return ""
	}
	var why []string
	if o.Flagged > 0 {
		why = append(why, fmt.Sprintf("%d on %s flagged for Codex", o.Flagged, textx.Plural(o.Flagged, "a PR", "PRs")))
	}
	if o.Unwatched > 0 {
		why = append(why, fmt.Sprintf("%d in %s no watch covers", o.Unwatched, textx.Plural(o.Unwatched, "a repository", "repositories")))
	}
	return fmt.Sprintf("%s outside the editor: %s", textx.Count(o.Total(), "new input waits", "new inputs wait"), strings.Join(why, ", "))
}

// insideEditor splits the editor's evidence by the corpus's test: the rows
// a gate can replay, in their order, and the count of the others.
func insideEditor(misses []store.Miss, declines []store.Decline, test func(prID int64, repo string, number int) string) ([]store.Miss, []store.Decline, LearnOutside) {
	var out LearnOutside
	misses = slices.DeleteFunc(slices.Clone(misses), func(m store.Miss) bool {
		why := test(m.PRID, m.Repo, m.Number)
		out.add(why)
		return why != ""
	})
	declines = slices.DeleteFunc(slices.Clone(declines), func(d store.Decline) bool {
		why := test(d.PRID, d.Repo, d.Number)
		out.add(why)
		return why != ""
	})
	return misses, declines, out
}

// CountLearnOutside counts LearnOutside in st for `magnum learn`, which runs
// outside the daemon (storedReplayTest: cfg's watches, the refused replays
// under layout and the flags the registry records). An error when the
// registry or the list of refused replays cannot be read.
func CountLearnOutside(ctx context.Context, st *store.Store, cfg *config.Config, layout paths.Layout) (LearnOutside, error) {
	misses, declines, err := editorEvidence(ctx, st)
	if err != nil {
		return LearnOutside{}, err
	}
	test, err := storedReplayTest(ctx, st, cfg, layout)
	if err != nil {
		return LearnOutside{}, err
	}
	_, _, out := insideEditor(misses, declines, test)
	return out, nil
}

// syncLearnedCorpus rewrites the learned corpus from the registry: a case
// per miss and per decline learn makes one of (new or used, general), oldest
// row first, the misses before the declines, leaving out a PR no watch
// covers (a replay would have no roles or identity) and one Codex flagged
// (in the registry, a flag that cannot be read included, or by a refused
// replay; never replayed): noReplay, the test the editor's window shares.
// When the refused replays cannot be read the corpus is left as it is (an
// error): no PR is taken for unflagged. A row dismissed since drops
// out, unless a gate dismissed it because its baseline covers it already
// (store.LearnDismissedFound, LearnDismissedNotReported): its case stays, a
// check that a later candidate does not lose what the skill does. A file
// that would not change is left as it is; no case removes it. One rewrite
// at a time (corpusMu): the retro's goroutine and a rejection in the tick
// both write it, and the older read must not win.
func (e *Engine) syncLearnedCorpus(ctx context.Context) error {
	e.corpusMu.Lock()
	defer e.corpusMu.Unlock()
	states := []string{store.MissNew, store.MissUsed, store.MissDismissed} // learn's Case* keep the dismissed ones the baseline covers
	misses, err := e.st.Misses(ctx, store.MissFilter{Classes: []string{store.MissMiss}, Scopes: []string{store.MissScopeGeneral}, States: states})
	if err != nil {
		return fmt.Errorf("learned corpus: %w", err)
	}
	declines, err := e.st.Declines(ctx, store.DeclineFilter{Verdicts: []string{store.VerdictWrong, store.VerdictOverRanked},
		Scopes: []string{store.MissScopeGeneral}, States: states})
	if err != nil {
		return fmt.Errorf("learned corpus: %w", err)
	}
	outside, err := e.noReplay(ctx)
	if err != nil {
		return fmt.Errorf("learned corpus: %w", err)
	}
	var cases []eval.Case
	for _, m := range slices.Backward(misses) { // Misses is newest first
		if c, ok := learn.CaseFromMiss(m); ok && outside(m.PRID, m.Repo, m.Number) == "" {
			cases = append(cases, c)
		}
	}
	for _, d := range slices.Backward(declines) {
		if c, ok := learn.CaseFromDecline(d); ok && outside(d.PRID, d.Repo, d.Number) == "" {
			cases = append(cases, c)
		}
	}
	path := e.d.Layout.LearnCorpus()
	if len(cases) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("learned corpus: %w", err)
		}
		return nil
	}
	return eval.WriteCorpus(path, eval.Corpus{Cases: cases})
}
