package factory

// `magnum factory fix --compare` (DECISIONS "The switch day's tools"; plan
// section 8, step 3: an unexplained difference from magnum's verdict stops
// the day). For each of your own open PRs on an "open" watch that magnum
// fixes, the factory's look decides its verdict on magnum's rows as the
// import would write them (FixImport: your opt-out, the ledger, the CI
// records, the optional calls; phase idle, no loop of the factory's, the
// ledger's cursor of the factory's cycles at the last one a cycles.json of
// an earlier flip holds, so none of them hands anything), at
// the time of magnum's verdict (its At), and compares it with magnum's
// verdict (pr.<id>.open). It decides on the ledger as the factory's look
// reads it (factoryLedger: no change request waits for you by pushback,
// DECISIONS "The factory resolves people's reviews"), so its verdict is
// the factory's real one; a difference that magnum's pushback rule alone
// makes (the same decision on magnum's ledger agrees with magnum's
// verdict there) is named, never counted (pushbackExplains).
//
// The decision is the look's again mode (lookStep.again, as lookStands
// decides a queued fix at its start): lookFacts, the 24-hour prune of
// Starts and lookDecide on a copy of the ledger, with no read of GitHub, no
// fetch of a base, no act on magnum's answer, none of the hooks and no
// write; the approval is the look's choice of it, its commits counted from
// the ledger alone (no git: -1 where the ledger holds no count at that
// approval and head); and a start that the ledger says still stands (a
// refusal at the PR's fingerprint, a wait of openReadRetry) is said as the
// start says it (startStands), for both looks read it there first.
//
// A PR is listed apart, not compared, when magnum's verdict of it cannot be
// set beside the factory's: the factory fixes it (its verdict is the
// factory's), it is returning to magnum, magnum has no verdict of it, or a
// stale one, or magnum's loop is at work on it or a fix is held in line for
// it (compared after it ends: the factory's look reads its own loops, and
// the import takes none). A PR whose records do not import is listed apart
// as a failure: the switch day's import would refuse it too.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// FixCompare is `magnum factory fix --compare`'s answer: each PR it
// compared, with magnum's verdict, the factory's and how they differ; each
// PR it listed apart and why; and how many differences no normalization
// explains (the command exits 1 on any, and on a PR listed apart as a
// failure).
type FixCompare struct {
	PRs         []ComparedPR `json:"prs"`
	Apart       []ApartPR    `json:"apart"`
	Unexplained int          `json:"unexplained"`
}

// ComparedPR is one PR the compare set beside magnum's verdict
// (owner/name#N): both verdicts, and their differences, field by field.
type ComparedPR struct {
	PR      string              `json:"pr"`
	Magnum  fixwork.OpenVerdict `json:"magnum"`
	Factory fixwork.OpenVerdict `json:"factory"`
	Diffs   []VerdictDiff       `json:"diffs,omitempty"`
}

// VerdictDiff is one field in which the two verdicts differ, with both
// values; Explained says why the difference is no fault of the factory's
// look ("": it is unexplained, and stops the day).
type VerdictDiff struct {
	Field     string `json:"field"`
	Magnum    string `json:"magnum"`
	Factory   string `json:"factory"`
	Explained string `json:"explained,omitempty"`
}

// ApartPR is a PR the compare did not set beside magnum's verdict, and why;
// Fails marks one that stops the day (its records do not import).
type ApartPR struct {
	PR    string `json:"pr"`
	Why   string `json:"why"`
	Fails bool   `json:"fails,omitempty"`
}

// CompareFixes is `magnum factory fix --compare` over magnum's registry of
// layout l, configured by cfg (the file's doc). It opens magnum's registry
// read only and never migrates it, opens no registry of the factory's,
// reads no GitHub, runs no git and writes nothing, so it runs beside both
// daemons.
func CompareFixes(ctx context.Context, l paths.Layout, cfg *config.Config) (FixCompare, error) {
	m := &magnumRegistry{l: l, cfg: cfg, now: time.Now, dueSince: map[int64]time.Time{}}
	return compareFixes(ctx, Deps{Config: cfg, Layout: l, Fixes: m, Threads: compareThreads{}}, m)
}

// compareThreads is the compare's PRThreads: no reader and no rate of its
// own, so the poll identity's budget is magnum's record of it alone
// (threadsLow) and nothing reads GitHub.
type compareThreads struct{}

func (compareThreads) Reader(string) (ThreadReader, bool)   { return nil, false }
func (compareThreads) Rate(string) (github.RateLimit, bool) { return github.RateLimit{}, false }

// compareFixes is CompareFixes with the engine's deps d (a test's fakes
// fail on any call the compare must never make) and magnum's registry m.
func compareFixes(ctx context.Context, d Deps, m *magnumRegistry) (FixCompare, error) {
	ins, apart, err := m.compareInputs(ctx)
	if err != nil {
		return FixCompare{}, err
	}
	out := FixCompare{PRs: []ComparedPR{}, Apart: apart}
	if out.Apart == nil {
		out.Apart = []ApartPR{}
	}
	for _, a := range out.Apart {
		if a.Fails {
			out.Unexplained++
		}
	}
	var at time.Time
	d.Clock = func() time.Time { return at }
	e := New(d)
	defer e.bgCancel()
	pause, _ := factoryPause(d.Layout)
	for _, in := range ins {
		if ctx.Err() != nil {
			return FixCompare{}, ctx.Err()
		}
		at = in.verdict.At
		e.ctl.pause.Store(nil)
		if pause != nil && !pause.Since.After(at) && (pause.Until.IsZero() || at.Before(pause.Until)) { // the factory's pause at the time
			e.ctl.pause.Store(pause)
		}
		p := e.compareOne(ctx, in)
		for _, d := range p.Diffs {
			if d.Explained == "" {
				out.Unexplained++
			}
		}
		out.PRs = append(out.PRs, p)
	}
	return out, nil
}

// factoryPause is the factory's pause of layout l (pause.json), nil for
// none or one that does not read.
func factoryPause(l paths.Layout) (*Pause, error) {
	raw, err := ReadPause(l)
	if err != nil || raw == "" {
		return nil, err
	}
	p, ok := ParsePause(raw)
	if !ok {
		return nil, nil
	}
	return &p, nil
}

// compareInput is one PR the compare decides, as magnum's registry has it:
// its watch, its facts for the look (FixLook, every one of them), the
// records the import would take, magnum's verdict, the look's pass (the
// watch's poll record and the pauses that ended, up to the verdict's At),
// and magnum's own words of `magnum pause` (userPause's, "" for none).
type compareInput struct {
	ref     PRRef
	watch   *config.Watch
	look    FixLook
	imp     FixImport
	verdict fixwork.OpenVerdict
	pass    lookPass
	pause   string
}

// compareInputs reads, in one opening of magnum's registry (read only,
// never migrated), the PRs the compare decides and the ones it lists apart
// (the file's doc): your own open PRs on an "open" watch, oldest first. No
// registry and no config read none.
func (m *magnumRegistry) compareInputs(ctx context.Context) ([]compareInput, []ApartPR, error) {
	if m.cfg == nil {
		return nil, nil, nil
	}
	pid, err := engine.DaemonPID(m.l)
	if err != nil {
		return nil, nil, fmt.Errorf("magnum's daemon: %w", err)
	}
	st, err := m.open()
	if st == nil || err != nil {
		return nil, nil, err
	}
	defer st.Close()
	pass, err := m.passOf(ctx, st, pid)
	if err != nil {
		return nil, nil, err
	}
	prs, err := st.ListPRs(ctx, store.PRFilter{GHOpen: true})
	if err != nil {
		return nil, nil, fmt.Errorf("magnum's registry: %w", err)
	}
	pause, err := magnumPauseWords(ctx, st)
	if err != nil {
		return nil, nil, err
	}
	self := m.cfg.SelfMatch()
	repos := map[int64]store.Repo{}
	var ins []compareInput
	var apart []ApartPR
	for _, pr := range prs {
		if pr.GHState != store.GHOpen || !self(store.Deref(pr.AuthorLogin)) {
			continue
		}
		repo, ok := repos[pr.RepoID]
		if !ok {
			if repo, err = st.RepoByID(ctx, pr.RepoID); err != nil {
				return nil, nil, fmt.Errorf("magnum's registry: %w", err)
			}
			repos[pr.RepoID] = repo
		}
		watch := m.cfg.WatchFor(repo.FullName())
		if watch == nil || m.cfg.AutofixFor(watch) != config.AutofixOpen {
			continue
		}
		ref := PRRef{Repo: repo.FullName(), Number: pr.Number}
		in, why, fails, err := m.compareInputOf(ctx, st, repo, pr, pass, watch)
		switch {
		case err != nil:
			return nil, nil, err
		case why != "":
			apart = append(apart, ApartPR{PR: prLabel(ref), Why: why, Fails: fails})
			continue
		}
		in.pause = pause
		ins = append(ins, in)
	}
	return ins, apart, nil
}

// compareInputOf reads PR pr of repo, on watch, for the compare, or why it
// is listed apart (fails: it stops the day); an error for a read of the
// registry that failed.
func (m *magnumRegistry) compareInputOf(ctx context.Context, st *store.Store, repo store.Repo, pr store.PR, pass *magnumPass,
	watch *config.Watch) (compareInput, string, bool, error) {
	ref := PRRef{Repo: repo.FullName(), Number: pr.Number}
	look, lookErr := m.lookOf(ctx, st, repo, pr, true)
	if why := failedWhy("magnum's registry cannot read who fixes it or its facts", lookErr); why != "" { // its owner row does not parse, or a read failed
		return compareInput{}, why, true, nil
	}
	switch {
	case look.HasOwner && look.Owner.Factory():
		return compareInput{}, "factory-owned: its verdict is the factory's", false, nil
	case look.HasOwner:
		return compareInput{}, "returning to magnum: neither look covers it until magnum takes it back", false, nil
	}
	raw, ok, err := st.GetKV(ctx, engine.KVPROpen(pr.ID))
	if err != nil {
		return compareInput{}, "", false, fmt.Errorf("magnum's registry: %w", err)
	}
	v, read := fixwork.ParseOpenVerdict(raw)
	switch {
	case !ok || !read:
		return compareInput{}, "magnum has no verdict of it yet: compared after magnum's look decides one", false, nil
	case v.Stale(pr.HeadSHA, pr.UpdatedAt, pass.last, pass.now, pass.poll):
		return compareInput{}, "magnum's verdict is stale (of " + textx.ShortSHA(v.Head) + ", at " + v.At.Local().Format("Jan 2 15:04") +
			"): compared after magnum's next look", false, nil
	}
	for _, r := range []struct{ key, why string }{
		{engine.KVPRFix(pr.ID), "magnum's loop at work: compared after it ends"},
		{engine.KVPRFixHeld(pr.ID), "magnum's fix is held in line: compared after it starts or drops"},
	} {
		if _, has, err := st.GetKV(ctx, r.key); err != nil {
			return compareInput{}, "", false, fmt.Errorf("magnum's registry: %w", err)
		} else if has {
			return compareInput{}, r.why, false, nil
		}
	}
	imp, importErr := m.importAsWritten(ctx, st, pr, ref)
	if why := failedWhy("its records do not import", importErr); why != "" {
		return compareInput{}, why, true, nil
	}
	lp, err := lookPassAt(ctx, st, []string{watch.Owner}, v.At)
	if err != nil {
		return compareInput{}, "", false, err
	}
	return compareInput{ref: ref, watch: watch, look: look, imp: imp, verdict: v, pass: lp}, "", false, nil
}

// importAsWritten are the records of magnum's on pr (ref) in st as the
// import would write them: its ledger with the look's cursor of the
// factory's cycles at the last one the PR's cycles.json holds (atCycles),
// so no cycle the factory left from an earlier flip hands what magnum's
// verdict names (the reviewer's P3-1 on T4d.6); a record of either that
// does not read is an error, as the import refuses it.
func (m *magnumRegistry) importAsWritten(ctx context.Context, st *store.Store, pr store.PR, ref PRRef) (FixImport, error) {
	imp, err := importOf(ctx, st, pr, ref)
	if err != nil {
		return FixImport{}, err
	}
	seq, err := cyclesSeq(m.l, ref.Repo, ref.Number)
	if err != nil {
		return FixImport{}, err
	}
	imp.Ledger = atCycles(imp.Ledger, seq)
	return imp, nil
}

// failedWhy is why a read that failed with err lists a PR apart as a
// failure (what, then err's words); "" for a read that did not fail.
func failedWhy(what string, err error) string {
	if err == nil {
		return ""
	}
	return what + " (" + err.Error() + ")"
}

// lookPassAt is the look's pass as it stood at at (LookPass): the poll
// records of owners' watches, and the `magnum pause` spans that ended
// within fixwork.OpenHoldsBack before at, and not after it.
func lookPassAt(ctx context.Context, st *store.Store, owners []string, at time.Time) (lookPass, error) {
	p, err := lookPassIn(ctx, st, owners, at.Add(-fixwork.OpenHoldsBack))
	if err != nil {
		return lookPass{}, err
	}
	pauses := slices.DeleteFunc(p.Pauses, func(h fixwork.Hold) bool { return h.To.After(at) })
	return lookPass{polls: p.Polls, pauses: pauses}, nil
}

// magnumPauseWords are magnum's words of `magnum pause` (the engine's
// userPause: "daemon paused <reason>"), "" when it is not paused.
func magnumPauseWords(ctx context.Context, st *store.Store) (string, error) {
	v, ok, err := st.GetKV(ctx, store.KVDaemonPaused)
	if err != nil {
		return "", fmt.Errorf("magnum's registry: %w", err)
	}
	if !ok || v != "1" {
		return "", nil
	}
	r, _, err := st.GetKV(ctx, store.KVDaemonPausedReason)
	if err != nil {
		return "", fmt.Errorf("magnum's registry: %w", err)
	}
	return strings.TrimSpace("daemon paused " + r), nil
}

// compareOne decides the factory's verdict of in's PR, at magnum's
// verdict's At (the engine's clock, set by its caller), on the factory's
// own ledger (factoryLedger, as its look's step reads it: no change request
// waits for you by pushback), and sets it beside magnum's (the file's
// doc). A difference left unexplained is weighed against the same decision
// on magnum's ledger as imported (its pushback rule): one that decision
// does not make is the factory's resolving of people's reviews
// (pushbackExplains).
func (e *Engine) compareOne(ctx context.Context, in compareInput) ComparedPR {
	w := registry.PRWork{Repo: in.ref.Repo, Number: in.ref.Number, Phase: registry.PRWorkIdle, FixOff: in.imp.Off}
	if in.imp.Ledger != nil {
		w.Ledger = *in.imp.Ledger
	}
	if in.imp.CIFix != nil {
		w.CIFix = *in.imp.CIFix
	}
	if in.imp.CIDispatch != nil {
		w.CIDispatch = *in.imp.CIDispatch
	}
	if in.imp.CIRerun != nil {
		w.CIRerun = *in.imp.CIRerun
	}
	s, v := e.compareDecide(ctx, in, w, factoryLedger(w.Ledger))
	p := ComparedPR{PR: prLabel(in.ref), Magnum: in.verdict, Factory: v}
	p.Diffs = compareVerdicts(in, s, v)
	if slices.ContainsFunc(p.Diffs, func(d VerdictDiff) bool { return d.Explained == "" }) {
		ms, mv := e.compareDecide(ctx, in, w, w.Ledger.Clone())
		pushbackExplains(p.Diffs, compareVerdicts(in, ms, mv))
	}
	return p
}

// compareDecide decides in's PR, PR work w as the import would write it,
// on ledger l (the file's doc: the look's again mode, its prune and seed
// changing l alone, no write, no read of GitHub, no git), and its verdict:
// a start the ledger says still stands is said as the start says it.
func (e *Engine) compareDecide(ctx context.Context, in compareInput, w registry.PRWork, l fixwork.Ledger) (*lookStep, fixwork.OpenVerdict) {
	c := openCand{in: lookInput{w: w, optional: in.imp.Optional}, watch: in.watch, look: in.look}
	s := &lookStep{c: &c, l: l, again: true}
	reads := openReadsPerTick // no read of GitHub
	e.lookFacts(ctx, s, in.pass, &reads)
	s.f.Approved, s.f.AfterCount = e.openApproval(ctx, s) // no fixer's turn, so no checkout: the ledger's count, else -1, and no git
	s.pruneStarts()
	e.lookDecide(s)
	v := s.v
	if s.v.Verdict == fixwork.OpenFixing && len(s.work) > 0 {
		v, _ = s.startStands()
	}
	return s, v
}

// comparePushback names a difference that magnum's pushback rule alone
// makes (pushbackExplains).
const comparePushback = "magnum's pushback rule leaves a reviewer's change request to you (its ledger's Waited); the factory resolves " +
	"people's reviews, so its fixer works it"

// pushbackExplains names, among diffs (the factory's verdict's differences
// from magnum's), each one left unexplained that magnum's pushback rule
// alone makes: the decision on magnum's ledger as imported, whose
// differences are onMagnums, agrees with magnum's verdict in that field.
// The two decisions differ in the ledger's Resolves and Waited alone, so
// such a difference is the factory's resolving of people's reviews
// (DECISIONS "The factory resolves people's reviews"), no fault of its
// look's.
func pushbackExplains(diffs, onMagnums []VerdictDiff) {
	for i, d := range diffs {
		if d.Explained == "" && !slices.ContainsFunc(onMagnums, func(m VerdictDiff) bool { return m.Field == d.Field }) {
			diffs[i].Explained = comparePushback
		}
	}
}

// startStands is the step's verdict of fixing as the ledger's last start
// still says it (the engine's openStart and the look's lookQueue read it
// first, in this order): a start refused as nothing to fix at the PR's
// fingerprint needs you as it did, and a start refused openReadRetry ago
// or less waits with its words until then. ok is false when neither
// stands, and v is the step's verdict.
func (s *lookStep) startStands() (fixwork.OpenVerdict, bool) {
	v, l, pr, now := s.v, &s.l, s.f.PR, s.f.Now
	if l.Refused != "" && l.Refused == s.fp { // the refusal stands at the same fingerprint: it needs you as it did
		v.Verdict, v.Why = fixwork.OpenNeedsYou, l.RefusedWhy
		v.Needs = append(slices.Clone(v.Needs), fixwork.OpenNeed{Kind: "loop", Reason: fixwork.ReasonRefused, URL: pr.URL})
		return v, true
	}
	if !l.WaitAt.IsZero() && now.Sub(l.WaitAt) < openReadRetry {
		v.Verdict, v.Why, v.Until, v.NoFixer = fixwork.OpenWaits, l.WaitWhy, l.WaitAt.Add(openReadRetry), l.WaitNoFixer
		return v, true
	}
	return v, false
}

// The words of magnum's start, which the compare does not run: its wait
// for a slot (slotWait: "<work> waits for a free <repo> slot"), its re-read
// of the PR before the start, and its refusal of a PR it hands over.
const (
	magnumSlotWait      = " waits for a free "
	magnumStartMoved    = "the PR changed during the look; the next look decides on it"
	magnumStartUnread   = "the PR's row could not be read again before the start; the next look tries again"
	magnumStartHandover = "the PR hands over to the factory"
)

// compareVerdicts are the differences of the factory's verdict f, decided
// in step s, from magnum's, in's verdict, field by field: the verdict, its
// words, the head, Until, the open count, the needs (kind, link and typed
// reason), the approval and the commits after it, the reason to be off and
// the optional calls. Since, ReadAt and At are left out: each daemon keeps
// its own Since (GoesOn) and reads at its own time, and the compare decides
// at magnum's At. The flags no verdict stores (Leftovers, Late, Dispatch,
// ReadRuns, Rerun, ReadCIBase, RecheckCIRead) are compared through the
// words alone. The words are compared after the normalizations
// (normalWhy), and a difference the start or the ledger explains is named
// (startExplains, approvalExplains), never counted.
func compareVerdicts(in compareInput, s *lookStep, f fixwork.OpenVerdict) []VerdictDiff {
	m := in.verdict
	start := startExplains(m, f, s)
	approval := approvalExplains(m, f, in.imp.Ledger, s.f.PR.HeadSHA)
	mWhy, fWhy := normalWhy(m.Why, in.pause), normalWhy(f.Why, factoryPauseWords(s))
	var out []VerdictDiff
	add := func(field, a, b, explained string) {
		if a != b {
			out = append(out, VerdictDiff{Field: field, Magnum: a, Factory: b, Explained: explained})
		}
	}
	add("verdict", m.Verdict, f.Verdict, start)
	add("why", mWhy, fWhy, cmpOr(start, untilExplains(m, f, s), approval))
	add("head", m.Head, f.Head, "")
	add("until", timeWords(m.Until), timeWords(f.Until), cmpOr(start, untilExplains(m, f, s)))
	add("open", strconv.Itoa(m.Open), strconv.Itoa(f.Open), "")
	add("needs", needsWords(m.Needs), needsWords(f.Needs), "")
	add("approved", m.Approved, f.Approved, "")
	add("after_approval", strconv.Itoa(m.AfterApproval), strconv.Itoa(f.AfterApproval), approval)
	add("off", m.Off, f.Off, "")
	add("optional", strings.Join(m.Optional, " "), strings.Join(f.Optional, " "), "")
	return out
}

// cmpOr is the first of ss that is not "".
func cmpOr(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// normalWhy is a verdict's words why with pause, its daemon's words of
// `magnum pause`, said as "`magnum pause`": magnum says "daemon paused
// <reason>" (its userPause, from its registry) and the factory "paused by
// you …" (pause.json's Words), of the same pause, which `magnum pause` sets
// on both daemons.
func normalWhy(why, pause string) string {
	if pause == "" {
		return why
	}
	return strings.ReplaceAll(why, pause, "`magnum pause`")
}

// factoryPauseWords are the words of the pause step s decided under ("" for
// none).
func factoryPauseWords(s *lookStep) string { return s.f.Pause }

// startExplains says why magnum's verdict m, from its look's start of a
// loop, differs from the factory's decision f to start one on the step's
// work, which the compare does not run: magnum's wait for a slot of its
// pool (the factory's queue waits for a free loop under fix_max_active or
// a copy, in words of its own), its re-read of the PR before the start
// (the PR moved during that look), and its refusal of a PR it hands over.
// "" when it is none of them.
func startExplains(m, f fixwork.OpenVerdict, s *lookStep) string {
	if f.Verdict != fixwork.OpenFixing || m.Verdict != fixwork.OpenWaits {
		return ""
	}
	words := fixwork.WorkWords(s.work)
	switch {
	case strings.HasPrefix(m.Why, words+magnumSlotWait) && strings.HasSuffix(m.Why, " slot"):
		return "magnum's start waits for a slot of its pool; the factory's queues the loop and waits for a free loop or a copy " +
			"in words of its own (--compare runs no start)"
	case m.Why == magnumStartMoved, m.Why == magnumStartUnread:
		return "magnum's start read the PR again during its look and waits for the next look; the factory's start reads it so too " +
			"(--compare runs no start)"
	case m.Why == magnumStartHandover:
		return "magnum's start was refused: the PR hands over to the factory"
	}
	return ""
}

// untilExplains says why the factory's verdict f names an end where
// magnum's, m, names none: magnum's start was refused at that very look
// (the ledger's WaitAt is m's At, and both wait with its words), and a
// verdict of the refusing look names no end; the factory reads the
// refusal from the ledger, as magnum's next look does, with its retry.
func untilExplains(m, f fixwork.OpenVerdict, s *lookStep) string {
	if !m.Until.IsZero() || m.Verdict != fixwork.OpenWaits || f.Verdict != fixwork.OpenWaits || m.Why != f.Why ||
		!s.l.WaitAt.Equal(m.At) || !f.Until.Equal(s.l.WaitAt.Add(openReadRetry)) {
		return ""
	}
	return "magnum's start was refused at the very look of its verdict, which names no end; the factory reads the refusal from " +
		"the ledger, as magnum's next look does, until " + f.Until.Local().Format("15:04")
}

// approvalExplains says why the factory's verdict f counts no commits after
// the approval (-1) where magnum's m does: magnum's ledger (as the import
// takes it, l) holds no count at that approval and head, and the compare
// runs no git. Its words lack magnum's count of them (" · N commits after
// the approval") alone.
func approvalExplains(m, f fixwork.OpenVerdict, l *fixwork.Ledger, head string) string {
	if f.AfterApproval != -1 || m.AfterApproval == -1 || m.Approved != f.Approved || f.Approved == "" {
		return ""
	}
	if l != nil && l.Approval.Head == head && strings.HasPrefix(l.Approval.SHA, f.Approved) {
		return ""
	}
	if m.Why != f.Why && m.Why != f.Why+" · "+textx.Count(m.AfterApproval, "commit", "commits")+" after the approval" {
		return ""
	}
	return "magnum's ledger holds no count of the commits after the approval at this head, and --compare runs no git to count them"
}

// timeWords is t as the compare prints it ("" for none).
func timeWords(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// needsWords are needs as the compare prints them: kind, typed reason and
// link of each, in order.
func needsWords(needs []fixwork.OpenNeed) string {
	b, err := json.Marshal(needs)
	if err != nil || len(needs) == 0 {
		return ""
	}
	return string(b)
}
