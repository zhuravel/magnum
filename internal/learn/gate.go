package learn

// The gate of a skill proposal (DECISIONS "The gate replays the learned
// cases"): the eval cases a proposal is scored on (SelectCases: the learned
// cases of the inputs it noted, its targets, then up to [learn] gate_guards
// guards, cases whose newest replay found a defect, a local round of the
// factory's review among them when the gate takes them (Guards.Local), then
// the newest other cases that can be replayed, the targets and the others
// up to [learn] gate_cases), whether the judge alone replays them (Mode: only the judge
// skill and the judge prompts changed) and what the replays say against the
// baseline's (Judge: passed, held or failed). The engine runs the replays
// (internal/engine/learn_gate.go).

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/store"
)

// The gate's verdicts (Verdict.State), the proposal's next state.
const (
	GatePassed = store.LearnPassed // it lands
	GateHeld   = store.LearnHeld   // the operator decides
	GateFailed = store.LearnFailed // it goes
)

// The gate's modes (Mode).
const (
	GateJudgeOnly = "judge_only" // the judge alone, on a full replay's reviewer reports
	GateFull      = "full"       // every role
)

// The kinds of eval run a gate makes, the end of their label (GateRunLabel):
// the candidate's first and second replays, the base's full and judge-only
// ones, a local guard's two candidate replays (every role, in runs of their
// own) and the base's second replay of a local guard the candidate lost
// twice.
const (
	GateRunCandidate   = "candidate"
	GateRunSecond      = "second"
	GateRunBase        = "baseline"
	GateRunBaseJudge   = "baseline judge"
	GateRunLocal       = "local candidate"
	GateRunLocalSecond = "local second"
	GateRunBaseSecond  = "baseline second"
)

// gateRunPrefix opens the label of every eval run a gate makes.
const gateRunPrefix = "learn gate of proposal "

// GateRunLabel is the label (eval.Run.Label) of the eval run of kind
// (GateRunCandidate, GateRunSecond, GateRunBase, GateRunBaseJudge) that the
// gate of proposal id makes. A stored run says what it replayed only by its
// label, which GuardsFrom reads back (candidateRun).
func GateRunLabel(id int64, kind string) string {
	return fmt.Sprintf("%s%d: %s", gateRunPrefix, id, kind)
}

// candidateRun reports whether r is a gate's replay of its candidate, of any
// proposal (a GateRunCandidate, GateRunSecond, GateRunLocal or
// GateRunLocalSecond run, by its label): it read a proposal's prompts and
// skill, which may never land.
func candidateRun(r eval.Run) bool {
	rest, ok := strings.CutPrefix(r.Label, gateRunPrefix)
	id, kind, cut := strings.Cut(rest, ": ")
	return ok && cut && id != "" && strings.Trim(id, "0123456789") == "" &&
		slices.Contains([]string{GateRunCandidate, GateRunSecond, GateRunLocal, GateRunLocalSecond}, kind)
}

// Why SelectCases leaves a target out, and why the gate does once it has
// the target's baseline (AtBaseline) or its replay's outcome. PermanentSkip
// is the one place that says which of them no later gate can change.
const (
	SkipNotInCorpus = "not in the corpus"
	// SkipFlaggedPR and SkipUnwatchedRepo are SkipNotInCorpus with the
	// corpus's own reason (ExplainNoCase): the learned corpus makes no case
	// of a row whose PR is flagged for Codex or whose repository no watch
	// covers, so the target has none.
	SkipFlaggedPR     = SkipNotInCorpus + ": its PR is flagged for Codex"
	SkipUnwatchedRepo = SkipNotInCorpus + ": no watch covers its repository"
	SkipFlagged       = "flagged: never replayed"
	SkipNotWatched    = "not watched"
	// SkipRefused is a case whose replay in the gate was refused: the
	// replay flagged it (evalrun.RunCase), so no replay of it runs again.
	SkipRefused = "refused in the gate: flagged, never replayed again"
	// SkipNoFullReplay is a case a judge-only gate leaves out: no stored
	// full replay has reviewers that read the candidate's prompts, whose
	// reports its judge would read. A full replay made later lifts it.
	SkipNoFullReplay = "no full replay whose reviewers read the candidate's prompts, for the judge alone"
	// SkipLocal is a local case (a round of the factory's local review,
	// eval.KindLocal) in a place no gate gives one: a target (no learned
	// input names one), an other, or a guard of a gate that takes no local
	// guard (Guards.Local: `magnum eval guards`, a gate without the local
	// cases' corpus or whose candidate changes nothing a local round reads).
	SkipLocal = "a local case: eval run replays it, no gate does"
	// SkipFoundAtBaseline and SkipNotReportedAtBaseline are a target the
	// baseline covers already: its input retires (store.LearnTargetBaseline).
	SkipFoundAtBaseline       = store.LearnDismissedFound
	SkipNotReportedAtBaseline = store.LearnDismissedNotReported
	// SkipLostAtBase is a guard the candidate lost a defect of on both
	// replays that the base lost too (GateRow.AtBase): the loss is not the
	// candidate's.
	SkipLostAtBase = "lost at the base too"
)

// overCapPrefix opens skipOverCap's reason.
const overCapPrefix = "past the gate's "

func skipOverCap(limit int) string { return fmt.Sprintf(overCapPrefix+"%d cases", limit) }

// permanentSkips are the reasons a target is skipped that no later gate of
// the proposal can change, each with its cause as Judge names it: the target
// has no case to replay and gets none while its row is as it is.
var permanentSkips = map[string]string{
	SkipNotInCorpus:   "it has no case in the corpus",
	SkipFlaggedPR:     "its PR is flagged for Codex",
	SkipUnwatchedRepo: "no watch covers its repository",
	SkipFlagged:       "its PR is flagged for Codex",
	SkipNotWatched:    "no watch covers its repository",
	SkipRefused:       "Codex refused its replay in the gate",
	SkipLocal:         "it is a local case, which no gate replays as a target",
}

// PermanentSkip reports whether skip, why a target was not compared, is one
// no later gate can change, and names its cause in plain words: the corpus
// has no case of it (SkipNotInCorpus, SkipFlaggedPR, SkipUnwatchedRepo), its
// PR is flagged or in no watch (SkipFlagged, SkipNotWatched), its replay was
// refused in the gate (SkipRefused), or it is a local case (SkipLocal).
// Every other reason is the machine's or the gate's own and may pass: a
// judge-only gate without a full replay (SkipNoFullReplay), a target past
// the gate's cap, a replay that ended without a score, a reason this package
// does not know. A target the baseline covers (AtBaseline) is no skipped
// target at all.
func PermanentSkip(skip string) (cause string, ok bool) {
	cause, ok = permanentSkips[skip]
	return cause, ok
}

// ExplainNoCase gives each target of cases the corpus lacks
// (SkipNotInCorpus) the corpus's own reason, which why names for the target
// (SkipFlaggedPR, SkipUnwatchedRepo; "" = it knows none, and the skip stays).
// The corpus leaves such a row out without saying why, and this package
// reads no registry, so the caller passes the fact in.
func ExplainNoCase(cases []GateCase, why func(target string) string) {
	if why == nil {
		return
	}
	for i := range cases {
		if cases[i].Target && cases[i].Skip == SkipNotInCorpus {
			cases[i].Skip = cmp.Or(why(cases[i].Case.Name), SkipNotInCorpus)
		}
	}
}

// NothingToCompare reports whether none of rows is a target with both
// scores: once a gate's targets are done, no later replay can change that,
// so the gate replays no guard and no other case (they could only add a
// loss to a proposal nothing proves).
func NothingToCompare(rows []GateRow) bool {
	return !slices.ContainsFunc(rows, func(r GateRow) bool { return r.Target && r.compared() })
}

// AtBaseline is why target name is no target once before, its baseline's
// score, is known ("" = it is one): a miss- case whose every defect the
// baseline found (SkipFoundAtBaseline) or a decline- case whose declined
// finding the baseline no longer reports (SkipNotReportedAtBaseline):
// nothing is left to improve.
func AtBaseline(name string, before *eval.Score) string {
	switch {
	case before == nil:
		return ""
	case strings.HasPrefix(name, store.LearnInputMiss+"-") && before.Total > 0 && before.Found == before.Total:
		return SkipFoundAtBaseline
	case strings.HasPrefix(name, store.LearnInputDecline+"-") && len(before.AbsentHits) == 0:
		return SkipNotReportedAtBaseline
	}
	return ""
}

// atBaseline reports whether skip says the baseline covers the target.
func atBaseline(skip string) bool {
	return skip == SkipFoundAtBaseline || skip == SkipNotReportedAtBaseline
}

// LeavesPlace reports whether target row r, which the gate set out to
// replay, is no target after all, so that the next target past the cap
// takes its place (PromoteTarget): its baseline covers it, or the gate
// skipped it for a reason no later gate changes (PermanentSkip: Codex
// refused its replay). A target left in its place would keep one that can
// be replayed past the cap, and the proposal would be judged on fewer
// targets than the cap allows. A skip that may pass (a replay without a
// score, no full replay) keeps the place: a later gate compares the target.
func (r GateRow) LeavesPlace() bool {
	_, gone := PermanentSkip(r.Skip)
	return r.Target && (gone || atBaseline(r.Skip))
}

// PromoteTarget gives the place of the target at cases[after], which is no
// target after all (GateRow.LeavesPlace: the baseline covers it, or its
// replay was refused), to the first target after it that SelectCases left
// out over its cap, which becomes runnable; false when there is none. One
// target takes the place of one, so the gate replays no more cases than its
// cap.
func PromoteTarget(cases []GateCase, after int) bool {
	for i := after + 1; i < len(cases); i++ {
		if cases[i].Target && strings.HasPrefix(cases[i].Skip, overCapPrefix) {
			cases[i].Skip = ""
			return true
		}
	}
	return false
}

// TargetName is the learned case of a proposal's input of kind
// (store.LearnInputMiss, store.LearnInputDecline) and id: miss-<id>
// (CaseFromMiss) or decline-<id> (CaseFromDecline).
func TargetName(kind string, id int64) string { return fmt.Sprintf("%s-%d", kind, id) }

// GateCase is a case the gate replays, or a target it cannot (Skip says
// why; Case has the target's name alone when the corpus lacks it). Guard
// marks a guard place (Guards).
type GateCase struct {
	Case   eval.Case
	Target bool
	Guard  bool
	Skip   string
}

// Guards are a gate's guard places (SelectCases): up to N cases besides the
// targets whose newest stored replay found a defect (Found), the least
// recently replayed first (Last; zero = never, a nil Last orders none), so
// successive gates take turns through them: a gate always has cases whose
// baseline found something the candidate can lose, which its targets
// (their baseline finds nothing yet) and the newest others (mostly declined
// findings, with nothing to find) seldom are. N = 0 or a nil Found gives
// none. Replay, which GuardsFrom sets, is the stored replay Found reads,
// which the gate takes as a guard's baseline. Local lets a local case
// (eval.KindLocal) take a guard place, which the gate replays with every
// role; false leaves every local case out (SkipLocal).
type Guards struct {
	N      int
	Found  func(c eval.Case) bool
	Last   func(c eval.Case) time.Time
	Replay func(c eval.Case) (eval.Replay, bool)
	Local  bool
}

// GuardsFrom are n guard places over the stored runs (oldest first:
// eval.ListRuns), which the gate and `magnum eval guards` both take: a case
// guards when its newest scored replay at its head (eval.NewestReplay, the
// one replayed last among those replays) not made by a gate's candidate
// found a defect, and is ordered by when it was replayed last in any run,
// scored or not (lastReplayed). Both read only the
// replays made before since (eval.RunsBefore; zero = every replay: `magnum
// eval guards`): the gate's proposal's creation, so every gate of one
// proposal takes the same guards with the same baselines whatever was
// replayed since (the gate's own replays of the base, an improve run's
// eval-at.sh). Which cases guard, and their baselines (Replay), come only
// from replays not made by a gate's candidate: every gate's replays of its
// candidate, of any proposal (candidateRun), are left out, since one that
// found a defect master's skill does not would make a guard that the next
// proposal's candidate "loses" and its base loses too. The order (Last)
// counts those replays too: a gate replays its guards only as its
// candidate's first and second replays (the base only for one the
// candidate lost twice), so without them a guard's last replay would never
// move and every gate would take the same guards; and it counts a replay
// that ended without a score (an error, a refusal, a cut replay), so a case
// that never scores goes to the back instead of taking a guard place, and a
// replay, in every later gate. Both leave out the runs
// with inputs skip (the gate's candidate's own; "" = none). reviewers, for
// a judge-only gate, are its candidate's reviewer inputs
// (eval.Run.ReviewerInputs): its judge reads the reports of a full replay
// whose reviewers read them, and none is made for a guard, so a case guards
// it only with such a full replay among the replays that decide which
// cases guard (eval.FullReplayFor); "" for a gate of every role. A local
// case needs no such replay (the gate replays it with every role), but its
// newest replay must have recorded its round's inputs (eval.CaseRun.Inputs):
// one from before replayed the posted reviewer prompt, no local round's.
func GuardsFrom(runs []eval.Run, n int, skip string, since time.Time, reviewers string) Guards {
	before := eval.RunsBefore(runs, since)
	nonCandidate := slices.DeleteFunc(slices.Clone(before), candidateRun)
	newest := func(c eval.Case) (eval.Replay, bool) { return eval.NewestReplay(nonCandidate, c, skip) }
	return Guards{N: n, Replay: newest,
		Found: func(c eval.Case) bool {
			if r, ok := newest(c); !ok || r.Case.Score.Found == 0 || c.Local() && r.Inputs == "" {
				return false
			}
			if reviewers == "" || c.Local() {
				return true
			}
			_, fc, ok := eval.FullReplayFor(nonCandidate, c.Name, c.Head, &eval.Run{ReviewerInputs: reviewers})
			return ok && fc.ReportDir != ""
		},
		Last: func(c eval.Case) time.Time { return lastReplayed(before, c, skip) },
	}
}

// lastReplayed is when c was replayed last at the head the corpus pins
// (eval.ReplayedAt), in any run but those with inputs skip ("" = none),
// whatever the replay ended (scored, an error, a refusal, a cut replay): a
// case whose replays never score is still replayed. A case a run recorded
// without replaying it (eval.OutcomeSkipped) does not count. Zero when it
// never was.
func lastReplayed(runs []eval.Run, c eval.Case, skip string) time.Time {
	var last time.Time
	for _, r := range runs {
		if skip != "" && r.Inputs == skip {
			continue
		}
		for _, cr := range r.Cases {
			if cr.Case != c.Name || cr.Head != c.Head || cr.Outcome == eval.OutcomeSkipped {
				continue
			}
			if at := eval.ReplayedAt(r, cr); at.After(last) {
				last = at
			}
		}
	}
	return last
}

// pick is g's guard places among cases, none of them seen (a target)
// or skipped (skip: a flagged or unwatched PR; a local case unless
// g.Local), which it marks seen.
func (g Guards) pick(cases []eval.Case, seen map[string]bool, skip func(eval.Case) string) []GateCase {
	if g.N <= 0 || g.Found == nil {
		return nil
	}
	posted := skip
	skip = func(c eval.Case) string {
		if c.Local() && !g.Local {
			return SkipLocal
		}
		return posted(c)
	}
	type candidate struct {
		c    eval.Case
		last time.Time
	}
	var cands []candidate
	for _, c := range cases {
		if seen[c.Name] || skip(c) != "" || !g.Found(c) {
			continue
		}
		cand := candidate{c: c}
		if g.Last != nil {
			cand.last = g.Last(c)
		}
		cands = append(cands, cand)
	}
	slices.SortStableFunc(cands, func(a, b candidate) int { return a.last.Compare(b.last) })
	var out []GateCase
	for _, cand := range cands[:min(g.N, len(cands))] {
		seen[cand.c.Name] = true
		out = append(out, GateCase{Case: cand.c, Guard: true})
	}
	return out
}

// SelectCases picks a proposal's cases from corpus (nil = none): every
// target, in its order, first (one the corpus lacks, whose PR is flagged
// or in no watch is skipped with why, and one past limit too), then the
// guard places (guards, on top of limit, so targets never crowd them out;
// a guard is never a target), then the newest other cases (the corpus's
// last first: the learned ones come after the operator's, oldest first)
// whose PR is watched and not flagged, until limit targets and others can
// run. A flagged PR is never replayed, watched or not, and a local case
// only in a guard place, when guards.Local (else SkipLocal): it is no
// learned input's target, and as an other it would take a place of every
// gate (the corpus's last) at 30 minutes or more a replay, whatever its
// baseline found.
func SelectCases(corpus *eval.Corpus, targets []string, watched func(pr string) bool, flagged func(pr string) bool, limit int, guards Guards) []GateCase {
	var cases []eval.Case
	if corpus != nil {
		cases = corpus.Cases
	}
	skip := func(c eval.Case) string {
		switch {
		case flagged != nil && flagged(c.PR):
			return SkipFlagged
		case watched != nil && !watched(c.PR):
			return SkipNotWatched
		}
		return ""
	}
	var out []GateCase
	runnable := 0
	seen := map[string]bool{}
	for _, name := range targets {
		if seen[name] {
			continue
		}
		seen[name] = true
		g := GateCase{Case: eval.Case{Name: name}, Target: true, Skip: SkipNotInCorpus}
		if i := slices.IndexFunc(cases, func(c eval.Case) bool { return c.Name == name }); i >= 0 {
			g.Case, g.Skip = cases[i], skip(cases[i])
			if cases[i].Local() {
				g.Skip = SkipLocal
			}
		}
		if g.Skip == "" && runnable >= limit {
			g.Skip = skipOverCap(limit)
		}
		if g.Skip == "" {
			runnable++
		}
		out = append(out, g)
	}
	out = append(out, guards.pick(cases, seen, skip)...)
	for _, c := range slices.Backward(cases) {
		if runnable >= limit {
			break
		}
		if seen[c.Name] || c.Local() || skip(c) != "" {
			continue
		}
		seen[c.Name] = true
		out = append(out, GateCase{Case: c})
		runnable++
	}
	return out
}

// Mode is how the gate replays a proposal that changes files: the judge
// alone (GateJudgeOnly) when the only files a review reads that it changes
// are the judge skill and the judge prompts (prompts/judge-*.md), every
// role (GateFull) when it changes anything else; the design log and the
// golden files the format gate regenerated change no review.
func Mode(files []string) string {
	for _, f := range files {
		judgePrompt, _ := path.Match("prompts/judge-*.md", f)
		golden := strings.HasPrefix(f, "internal/agents/testdata/") && strings.HasSuffix(f, ".golden")
		if f != SkillFile && !judgePrompt && f != DecisionsFile && !golden {
			return GateFull
		}
	}
	return GateJudgeOnly
}

// GateRow is a case of the gate: its score at the baseline (the newest
// replay with master's prompts and skill) and with the candidate's, or why
// it was not compared (Skip). Retried is set once the caller replayed a
// case again that lost a defect or reported a new hit, After then being the
// second replay's and First the first's: only then does a loss or a hit
// count, and only of a defect both lost or a declined finding both
// reported. A
// local row (Local: a round of the factory's local review, replayed with
// every role) is a guard. A guard (Guard) keeps the newest stored replay not made by a
// gate's candidate as its baseline (Stored, GuardsFrom: an operator's run or
// a gate's base, of whatever inputs), while the candidate finds what that
// replay found; one it lost twice takes the base's score (AtBase). A miss
// target won on one replay counts once a second finds it too (Confirmed,
// Confirm, which sets Rechecked: a second replay was made). Note says, for
// the operator, what a guard's baseline or a second replay was.
type GateRow struct {
	Case      string      `json:"case"`
	Target    bool        `json:"target,omitempty"`
	Guard     bool        `json:"guard,omitempty"`
	Before    *eval.Score `json:"before,omitempty"`
	After     *eval.Score `json:"after,omitempty"`
	Stored    bool        `json:"stored,omitempty"`
	Retried   bool        `json:"retried,omitempty"`
	Rechecked bool        `json:"rechecked,omitempty"`
	Confirmed bool        `json:"confirmed,omitempty"`
	Skip      string      `json:"skip,omitempty"`
	Note      string      `json:"note,omitempty"`
	Local     bool        `json:"local,omitempty"`
	First     *eval.Score `json:"first,omitempty"`
}

// compared reports whether r has both scores and was not skipped.
func (r GateRow) compared() bool { return r.Skip == "" && r.Before != nil && r.After != nil }

// AtBase gives guard row r, whose candidate lost a defect of its stored
// baseline on both replays, the base's score as its baseline, and reports
// whether the base lost every such defect too: the row is then skipped
// (SkipLostAtBase), the loss not the candidate's; otherwise a defect the
// base finds and the candidate lost is a regression (Judge).
func (r *GateRow) AtBase(base *eval.Score) bool {
	r.Before, r.Stored = base, false
	if len(r.Lost()) > 0 {
		return false
	}
	r.Skip = SkipLostAtBase
	return true
}

// WonOnce reports whether target row r is a miss case its candidate's
// first replay found more of than the baseline: the gate replays it again
// (Confirm) before the win counts. A declined finding no longer reported is
// not replayed again.
func (r GateRow) WonOnce() bool {
	return r.Target && r.compared() && strings.HasPrefix(r.Case, store.LearnInputMiss+"-") && r.After.Found > r.Before.Found
}

// Confirm records the second candidate replay of row r (WonOnce,
// Rechecked): the win counts (Confirmed) only when second finds more than
// the baseline too.
func (r *GateRow) Confirm(second *eval.Score) {
	r.Rechecked = true
	r.Confirmed = second != nil && r.Before != nil && second.Found > r.Before.Found
}

// unchecked reports whether r's win (WonOnce) is one no second replay
// checked: the gate makes none for a proposal that regressed already, which
// fails whatever it improved.
func (r GateRow) unchecked() bool { return r.WonOnce() && !r.Rechecked && !r.Confirmed }

// Lost names the defects the baseline found that the candidate did not:
// on both replays, once a second replaced the first (First), so two replays
// that each lost another defect lost none twice.
func (r GateRow) Lost() []string {
	if !r.compared() {
		return nil
	}
	var out []string
	for _, d := range r.Before.Defects {
		if d.Found && !foundIn(r.After, d.ID) && (r.First == nil || !foundIn(r.First, d.ID)) {
			out = append(out, d.ID)
		}
	}
	return out
}

// foundIn reports whether s found defect id.
func foundIn(s *eval.Score, id string) bool {
	return s != nil && slices.ContainsFunc(s.Defects, func(d eval.DefectResult) bool { return d.ID == id && d.Found })
}

// BothFound is the score of two replays of a case taken as one (a local
// guard's base, which a candidate's loss of it on both replays is weighed
// against): a defect is found only when both found it; a and b's other
// fields are a's. nil when either is.
func BothFound(a, b *eval.Score) *eval.Score {
	if a == nil || b == nil {
		return nil
	}
	out := *a
	out.Defects, out.Found = slices.Clone(a.Defects), 0
	for i := range out.Defects {
		d := &out.Defects[i]
		d.Found = d.Found && foundIn(b, d.ID)
		if d.Found {
			out.Found++
		}
	}
	return &out
}

// NewHits names the absent defects (findings authors declined) the
// candidate reported that the baseline did not: on both replays, once a
// second replaced the first (First), so two replays that each reported
// another one reported none twice.
func (r GateRow) NewHits() []string {
	if !r.compared() {
		return nil
	}
	var out []string
	for _, d := range r.After.AbsentHits {
		if !hitIn(r.Before, d.ID) && (r.First == nil || hitIn(r.First, d.ID)) {
			out = append(out, d.ID)
		}
	}
	return out
}

// hitIn reports whether s reported the absent defect id.
func hitIn(s *eval.Score, id string) bool {
	return s != nil && slices.ContainsFunc(s.AbsentHits, func(d eval.DefectResult) bool { return d.ID == id })
}

// HitOnce reports whether row r reported a declined finding the baseline did
// not on a first replay no second checked yet: the gate replays it again
// before the hit counts, as it does a lost defect. A guard still compared
// with a stored replay of other inputs (Stored) is not replayed for it: a
// hit against that replay never counts (Regressions).
func (r GateRow) HitOnce() bool { return !r.Retried && !r.Stored && len(r.NewHits()) > 0 }

// improved says how target row r improved ("" = it did not): a missed
// finding found more often on both replays (a miss- case, Confirmed), a
// declined finding reported less (a decline- case).
func (r GateRow) improved() string {
	if !r.Target || !r.compared() {
		return ""
	}
	switch {
	case r.WonOnce() && r.Confirmed:
		return fmt.Sprintf("%s found (%d → %d of %d) on two replays", r.Case, r.Before.Found, r.After.Found, r.After.Total)
	case strings.HasPrefix(r.Case, store.LearnInputDecline+"-") && len(r.After.AbsentHits) < len(r.Before.AbsentHits):
		return fmt.Sprintf("%s no longer reported (%d → %d)", r.Case, len(r.Before.AbsentHits), len(r.After.AbsentHits))
	}
	return ""
}

// TargetGate is what target row r says of its input's learned case
// (store.LearnTarget*): covered at the baseline, improved or not once
// compared; "" for a row that is no target, was not compared, or won on a
// first replay that no second checked (unchecked: neither a win nor a
// loss, so it never counts toward the dismissal after two failed gates).
func (r GateRow) TargetGate() string {
	switch {
	case !r.Target:
		return ""
	case atBaseline(r.Skip):
		return store.LearnTargetBaseline
	case !r.compared(), r.unchecked():
		return ""
	case r.improved() != "":
		return store.LearnTargetImproved
	}
	return store.LearnTargetNotImproved
}

// Verdict is the gate's decision on a proposal: State (GatePassed,
// GateHeld, GateFailed), the Rule that decided it, as a sentence, and the
// rows it read.
type Verdict struct {
	State string    `json:"state"`
	Rule  string    `json:"rule"`
	Rows  []GateRow `json:"rows"`
}

// RuleOnlyDeclines opens the rule of a proposal the gate holds because the
// only targets it improved are declined findings (Judge).
const RuleOnlyDeclines = "only declined findings improved: review the rule it adds"

// Regressions names how rows regressed (none = they did not): a defect the
// baseline found and the candidate lost, or a declined finding the candidate
// reports and the baseline did not, each once replayed again (Retried) and
// on both replays: one replay can lose a defect or report a declined finding
// by chance. A guard compared with a stored replay of other inputs (Stored)
// counts for neither: only the base's score may (AtBase).
func Regressions(rows []GateRow) []string {
	var out []string
	for _, r := range rows {
		if r.Stored {
			continue
		}
		if lost := r.Lost(); r.Retried && len(lost) > 0 {
			out = append(out, fmt.Sprintf("%s lost %s after a second replay", r.Case, strings.Join(lost, ", ")))
		}
		if hits := r.NewHits(); r.Retried && len(hits) > 0 {
			out = append(out, fmt.Sprintf("%s reports the declined %s the baseline did not on both replays (a new hit)", r.Case, strings.Join(hits, ", ")))
		}
	}
	return out
}

// RuleNoCase opens the rule of a proposal the gate fails because none of its
// targets has a case a gate can replay (Judge).
const RuleNoCase = "no target has a case to replay"

// Judge decides a proposal on its rows. It fails one that regressed
// (Regressions); else it passes one whose targets include a miss that
// improved on both replays (improved), and holds one whose improved
// targets are all declines (RuleOnlyDeclines: one author's reply and one
// classifier's answer would otherwise remove a class of findings from every
// review unseen); a target the baseline covers (AtBaseline) is no target,
// so it fails one whose every target is so (nothing to improve). One none
// of whose targets was compared it fails too when no gate can ever compare
// one (RuleNoCase: every target's skip is permanent, PermanentSkip, each
// named with its cause, or the proposal noted no input), since nothing can
// prove it and a hold would only keep the editor waiting; it holds it, as
// before, when a target had a case and was not compared for a cause that
// may pass (a judge-only gate with no full replay, a target past the cap, a
// reason it does not know). It fails the rest (no target improved, a miss
// its second replay did not find again included).
func Judge(rows []GateRow) Verdict {
	v := Verdict{Rows: rows}
	regressed := Regressions(rows)
	var better, unchanged, once, covered, causes []string
	compared, targets, missBetter, mayPass := 0, 0, false, false
	for _, r := range rows {
		switch {
		case r.Target && atBaseline(r.Skip):
			covered = append(covered, r.Case+": "+r.Skip)
		case r.Target:
			targets++
		}
		if !r.Target || atBaseline(r.Skip) {
			continue
		}
		if !r.compared() {
			if cause, ok := PermanentSkip(r.Skip); ok {
				causes = append(causes, r.Case+": "+cause)
			} else {
				mayPass = true
			}
			continue
		}
		compared++
		switch s := r.improved(); {
		case s != "":
			better = append(better, s)
			missBetter = missBetter || strings.HasPrefix(r.Case, store.LearnInputMiss+"-")
		case r.WonOnce():
			once = append(once, r.Case)
		default:
			unchanged = append(unchanged, r.Case)
		}
	}
	var notImproved []string
	if len(unchanged) > 0 {
		notImproved = append(notImproved, strings.Join(unchanged, ", ")+" as at the baseline")
	}
	if len(once) > 0 {
		notImproved = append(notImproved, strings.Join(once, ", ")+" found by the first replay only")
	}
	switch {
	case len(regressed) > 0:
		v.State, v.Rule = GateFailed, "regressed: "+strings.Join(regressed, "; ")
	case len(better) > 0 && !missBetter:
		v.State, v.Rule = GateHeld, RuleOnlyDeclines+" ("+strings.Join(better, "; ")+"; nothing lost, no new hit)"
	case len(better) > 0:
		v.State, v.Rule = GatePassed, strings.Join(better, "; ")+"; nothing lost, no new hit"
	case targets == 0 && len(covered) > 0:
		v.State, v.Rule = GateFailed, "nothing to improve: every target is covered at the baseline already ("+strings.Join(covered, "; ")+")"
	case targets == 0:
		v.State, v.Rule = GateFailed, RuleNoCase+": the proposal noted no input"
	case compared == 0 && !mayPass:
		v.State, v.Rule = GateFailed, RuleNoCase+" ("+strings.Join(causes, ", ")+")"
		if len(covered) > 0 {
			v.Rule += "; the baseline covers the others (" + strings.Join(covered, ", ") + ")"
		}
	case compared == 0:
		v.State, v.Rule = GateHeld, "no target could be replayed"+skipped(rows)+", and nothing regressed"
	default:
		v.State, v.Rule = GateFailed, "no target improved ("+strings.Join(notImproved, "; ")+")"
	}
	return v
}

// skipped is " (miss-3: not in the corpus; ...)" for the targets rows
// skips, "" for none.
func skipped(rows []GateRow) string {
	var out []string
	for _, r := range rows {
		if r.Target && r.Skip != "" {
			out = append(out, r.Case+": "+r.Skip)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return " (" + strings.Join(out, "; ") + ")"
}
