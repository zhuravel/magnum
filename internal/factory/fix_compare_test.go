package factory

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// `magnum factory fix --compare` (fix_compare.go): the factory's look
// decides each PR magnum fixes on magnum's rows as the import reads them, at
// magnum's verdict's time, and sets it beside magnum's verdict.

// compareRig is magnum's registry of your own PRs on the "open" watch
// example (selfConfig), its daemon running (its pidfile names this
// process), with the PRs' heads moved and their last activity three hours
// ago (moved).
type compareRig struct {
	t     *testing.T
	l     paths.Layout
	st    *store.Store
	cfg   *config.Config
	moved time.Time
}

func newCompareRig(t *testing.T) *compareRig {
	t.Helper()
	l, st := magnumLayout(t)
	return &compareRig{t: t, l: l, st: st, cfg: selfConfig(), moved: time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)}
}

// Results of magnum's judge as a posted run keeps them: a review that
// found nothing, and one with a P1 to fix.
const (
	cleanResult    = `{"event":"COMMENTED","verdict":"clean","findings":{}}`
	blockingResult = `{"event":"COMMENTED","verdict":"blocking","findings":{"P1":1}}`
)

// pr is your PR #n at headA (edit changes what the poll wrote), magnum's
// review of it posted at its head with result and standing there, in state
// (reviewed when ""), its head moved and its last activity at moved; set
// changes the row after.
func (r *compareRig) pr(n int, result, state string, edit func(*store.GitHubPR), set func(*store.PRUpdate)) store.PR {
	r.t.Helper()
	ctx := r.t.Context()
	pr := magnumPR(r.t, r.st, n, headA, edit)
	if _, err := r.st.CreateRun(ctx, store.Run{PRID: pr.ID, Round: 1, Role: store.RoleJudge, Kind: store.RunInitial, TargetSHA: pr.HeadSHA,
		CreatedAt: r.moved.Add(30 * time.Minute), State: store.RunVerified, Identity: "zhuravel", ReviewerLogin: "zhuravel", PromptText: "p",
		Outcome: new(pipeline.OutcomePosted), ReviewID: new(int64(n * 100)), ResultJSON: new(result)}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.TransitionPR(ctx, pr.ID, nil, cmpOr(state, store.PRReviewed), func(u *store.PRUpdate) {
		u.Set("reviewed_sha", pr.HeadSHA)
		u.Set("head_changed_at", r.moved)
		u.Set("activity_at", r.moved)
	}); err != nil {
		r.t.Fatal(err)
	}
	if set != nil {
		if err := r.st.UpdatePR(ctx, pr.ID, set); err != nil {
			r.t.Fatal(err)
		}
	}
	return r.row(n)
}

// row is PR #n as magnum's registry has it now.
func (r *compareRig) row(n int) store.PR {
	r.t.Helper()
	repo, err := r.st.RepoByFullName(r.t.Context(), "example/shop")
	if err != nil {
		r.t.Fatal(err)
	}
	pr, err := r.st.PRByRepoNumber(r.t.Context(), repo.ID, n)
	if err != nil {
		r.t.Fatal(err)
	}
	return pr
}

// looked writes what magnum's look wrote of pr: its verdict v, decided now
// (At; its head and ReadAt pr's and the read's), and its ledger l, whose
// read is a whole one at pr's fingerprint made five minutes before when l
// has none. It returns the verdict as written.
func (r *compareRig) looked(pr store.PR, v fixwork.OpenVerdict, l fixwork.Ledger) fixwork.OpenVerdict {
	r.t.Helper()
	at := time.Now().UTC()
	if l.Read.At.IsZero() {
		l.Read = fixwork.LedgerRead{Print: openPrint(pr), At: at.Add(-5 * time.Minute), Head: pr.HeadSHA}
	}
	if l.Since.IsZero() {
		l.Since = r.moved.Add(-24 * time.Hour)
	}
	if v.Head == "" {
		v.Head = pr.HeadSHA
	}
	v.At, v.Since, v.ReadAt = at, at, l.Read.At
	setKV(r.t, r.st, engine.KVPROpen(pr.ID), v)
	setKV(r.t, r.st, fixRecordKey(pr.ID, "fix_seen"), l)
	return v
}

// ticked makes magnum's daemon's last tick and the watch's last good poll
// now.
func (r *compareRig) ticked() {
	r.t.Helper()
	now := time.Now().UTC()
	setKV(r.t, r.st, store.KVDaemonLastTick, store.FormatTime(now))
	setKV(r.t, r.st, store.KVWatchPoll("example"), engine.WatchPoll{LastOK: now}.Value())
}

// compare runs the compare just after magnum's last tick.
func (r *compareRig) compare() FixCompare {
	r.t.Helper()
	r.ticked()
	got, err := CompareFixes(r.t.Context(), r.l, r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// compared is PR #n as got compared it.
func compared(t *testing.T, got FixCompare, n int) ComparedPR {
	t.Helper()
	i := slices.IndexFunc(got.PRs, func(p ComparedPR) bool { return p.PR == "example/shop#"+itoa(int64(n)) })
	if i < 0 {
		t.Fatalf("example/shop#%d was not compared: %+v", n, got)
	}
	return got.PRs[i]
}

// apartWhy is why got listed PR #n apart ("" when it did not).
func apartWhy(got FixCompare, n int) string {
	i := slices.IndexFunc(got.Apart, func(a ApartPR) bool { return a.PR == "example/shop#"+itoa(int64(n)) })
	if i < 0 {
		return ""
	}
	return got.Apart[i].Why
}

// Where both looks decide alike, the compare finds no difference: a PR with
// nothing open (idle), one whose start magnum's ledger says still waits for
// the GitHub budget (waits, with its end), one that needs your attention,
// one whose review magnum's start waits to fix for a slot of its pool
// (fixing: the start's wait is named, never counted), your opt-out (off),
// red CI that still runs (a CI wait), and an approval at an older commit
// whose commits after it magnum's ledger counted (the approval and the
// count, from the ledger alone: no git).
func TestTheCompareFindsNoDifferenceWhereBothLooksDecideAlike(t *testing.T) {
	r := newCompareRig(t)
	r.looked(r.pr(1, cleanResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at aaaaaaa · no approval yet"},
		fixwork.Ledger{})
	waitAt := time.Now().Add(-time.Minute).UTC()
	r.looked(r.pr(2, blockingResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "GitHub budget: the loop waits for it",
		Until: waitAt.Add(openReadRetry), Open: 1}, fixwork.Ledger{WaitAt: waitAt, WaitWhy: "GitHub budget: the loop waits for it"})
	three := r.pr(3, cleanResult, store.PRNeedsAttention, nil, nil)
	setKV(t, r.st, engine.KVPRAttention(three.ID), "blocked")
	r.looked(three, fixwork.OpenVerdict{Verdict: fixwork.OpenNeedsYou, Why: "needs your attention (blocked)"}, fixwork.Ledger{})
	r.looked(r.pr(4, blockingResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenWaits,
		Why: "1 review of magnum's waits for a free example/shop slot", Open: 1}, fixwork.Ledger{})
	five := r.pr(5, cleanResult, "", nil, nil)
	setKV(t, r.st, engine.KVPRFixOff(five.ID), fixwork.FixOff{Since: r.moved, By: "you"})
	r.looked(five, fixwork.OpenVerdict{Verdict: fixwork.OpenOff, Why: "fix is off (F)", Off: fixwork.OpenOffFixOff}, fixwork.Ledger{})
	r.looked(r.pr(6, cleanResult, "", func(g *store.GitHubPR) {
		g.CIState = new("PENDING")
		g.CI = &store.CIStatus{SHA: headA, State: "PENDING", Total: 1, Pending: 1, Complete: true, ByWorkflowFile: true,
			Checks: []store.CheckResult{{Name: "test", State: store.CheckPending, Workflow: "CI", WorkflowFile: "ci.yml"}}}
	}, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "CI at aaaaaaa"}, fixwork.Ledger{})
	older := strings.Repeat("c3", 20)
	r.looked(r.pr(7, cleanResult, "", nil, func(u *store.PRUpdate) {
		u.Set("latest_reviews_json", `[{"login":"rev-ann","state":"APPROVED","submitted_at":"`+store.FormatTime(r.moved)+`","commit_sha":"`+older+`"}]`)
	}), fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at aaaaaaa · no approval yet · 2 commits after the approval",
		Approved: "c3c3c3c", AfterApproval: 2}, fixwork.Ledger{Approval: fixwork.ApprovalCount{SHA: older, Head: headA, After: 2}})

	got := r.compare()
	if got.Unexplained != 0 || len(got.Apart) != 0 || len(got.PRs) != 7 {
		t.Fatalf("compare: %d unexplained, apart %+v, %d PRs compared; want the 7 PRs alike:\n%+v", got.Unexplained, got.Apart, len(got.PRs), got)
	}
	for _, n := range []int{1, 2, 3, 5, 6, 7} {
		if p := compared(t, got, n); len(p.Diffs) != 0 {
			t.Errorf("#%d: differences %+v, want none:\nmagnum  %+v\nfactory %+v", n, p.Diffs, p.Magnum, p.Factory)
		}
	}
	four := compared(t, got, 4)
	if four.Factory.Verdict != fixwork.OpenFixing || four.Factory.Why != "starts a fix loop on 1 review of magnum's" {
		t.Fatalf("#4: the factory's verdict %+v, want it to start a loop on magnum's review", four.Factory)
	}
	for _, d := range four.Diffs {
		if d.Explained == "" || !strings.Contains(d.Explained, "slot of its pool") {
			t.Errorf("#4: %+v is not named as magnum's wait for a slot", d)
		}
	}
	if seven := compared(t, got, 7); seven.Factory.Approved != "c3c3c3c" || seven.Factory.AfterApproval != 2 {
		t.Errorf("#7: the factory's approval %q with %d commits after it, want c3c3c3c with 2", seven.Factory.Approved, seven.Factory.AfterApproval)
	}
}

// A verdict of magnum's that the factory's look decides otherwise is a
// difference, field by field, with both values, and counts: here magnum's
// row says nothing is open where your attention is asked for.
func TestTheCompareNamesEachDifferenceOfTheVerdicts(t *testing.T) {
	r := newCompareRig(t)
	one := r.pr(1, cleanResult, store.PRNeedsAttention, nil, nil)
	setKV(t, r.st, engine.KVPRAttention(one.ID), "blocked")
	r.looked(one, fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at aaaaaaa · no approval yet", Open: 2}, fixwork.Ledger{})
	got := r.compare()
	p := compared(t, got, 1)
	want := []VerdictDiff{{Field: "verdict", Magnum: "idle", Factory: "needs_you"},
		{Field: "why", Magnum: "nothing open at aaaaaaa · no approval yet", Factory: "needs your attention (blocked)"},
		{Field: "open", Magnum: "2", Factory: "0"}}
	if !slices.Equal(p.Diffs, want) || got.Unexplained != 3 {
		t.Fatalf("differences %+v, %d unexplained; want %+v, 3", p.Diffs, got.Unexplained, want)
	}
}

// A PR whose records the import would refuse (a ledger that does not
// decode), or whose owner row does not parse, is listed apart as a
// failure, which stops the day as a difference does.
func TestAPRTheImportWouldRefuseStopsTheCompare(t *testing.T) {
	r := newCompareRig(t)
	one := r.pr(1, cleanResult, "", nil, nil)
	r.looked(one, fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at aaaaaaa · no approval yet"}, fixwork.Ledger{})
	setKV(t, r.st, fixRecordKey(one.ID, "fix_seen"), "{not json")
	two := r.pr(2, cleanResult, "", nil, nil)
	r.looked(two, fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at aaaaaaa · no approval yet"}, fixwork.Ledger{})
	setKV(t, r.st, fixwork.KVPRFixOwner(two.ID), `{"owner":"someone"}`)
	got := r.compare()
	for n, want := range map[int]string{1: "its records do not import (magnum's fix_seen record", 2: "cannot read who fixes it or its facts (magnum's registry: fix owner"} {
		i := slices.IndexFunc(got.Apart, func(a ApartPR) bool { return a.PR == "example/shop#"+itoa(int64(n)) })
		if i < 0 || !got.Apart[i].Fails || !strings.Contains(got.Apart[i].Why, want) {
			t.Errorf("#%d: apart %+v, want a failure naming %q", n, got.Apart, want)
		}
	}
	if got.Unexplained != 2 || len(got.PRs) != 0 {
		t.Fatalf("%d unexplained, compared %+v; want the 2 failures counted, nothing compared", got.Unexplained, got.PRs)
	}
}

// trapCopies, trapGitHub, trapThreads and trapRequests fail the test on any
// call the compare must never make: a clone to fetch a base into, a read of
// GitHub (the PR, its threads), a request to magnum.
type trapCopies struct {
	Copies
	t *testing.T
}

func (c trapCopies) FixClone(context.Context, registry.PRWork) (string, error) {
	c.t.Error("the compare asked for a clone to fetch a base into")
	return "", errors.New("trap")
}

func (c trapCopies) FixReserved(context.Context) ([]FixReservation, error) {
	c.t.Error("the compare asked for the checkouts the fixes hold (to count commits with git)")
	return nil, errors.New("trap")
}

type trapGitHub struct {
	GitHub
	t *testing.T
}

func (g trapGitHub) ViewPR(context.Context, string, int) (PRView, error) {
	g.t.Error("the compare read the PR on GitHub")
	return PRView{}, errors.New("trap")
}

type trapThreads struct{ t *testing.T }

func (r trapThreads) Reader(name string) (ThreadReader, bool) {
	r.t.Errorf("the compare read the PR's threads on GitHub as %s", name)
	return nil, false
}

func (trapThreads) Rate(string) (github.RateLimit, bool) { return github.RateLimit{}, false }

type trapRequests struct {
	MagnumRequests
	t *testing.T
}

func (q trapRequests) EnqueueRequest(_ context.Context, kind string, _ any) (int64, error) {
	q.t.Errorf("the compare asked magnum's daemon for %s", kind)
	return 0, errors.New("trap")
}

// The compare is the look that writes nothing and starts nothing (the
// factory's counterpart of the engine's dry run,
// TestAutofixOpenInADryRunWritesNoRowAndStartsNothing): on PRs whose look
// would read GitHub (a ledger read at another fingerprint), check the base
// (never checked), act on the CI (red required CI to fix) and start a loop
// (with [factory] fix on), it makes no call to GitHub, runs no git, asks
// for no clone and no fetch, writes no request to magnum, and both
// registries and the factory's folders are byte for byte as they were.
func TestTheCompareWritesNothingReadsNoGitHubAndStartsNothing(t *testing.T) {
	r := newCompareRig(t)
	r.cfg.Factory.Fix = config.FactoryFixOn
	freg := registrytest.OpenFile(t, r.l.FactoryDB(), registry.Options{})
	if _, err := freg.EnsurePRWork(t.Context(), "example/shop", 99); err != nil {
		t.Fatal(err)
	}
	one := r.pr(1, blockingResult, "", nil, func(u *store.PRUpdate) { // an approval at an older commit: no git counts the commits after it
		u.Set("latest_reviews_json", `[{"login":"rev-ann","state":"APPROVED","submitted_at":"`+store.FormatTime(r.moved)+`","commit_sha":"`+
			strings.Repeat("c3", 20)+`"}]`)
	})
	r.looked(one, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "1 review of magnum's waits for a free example/shop slot", Open: 1},
		fixwork.Ledger{})
	two := r.pr(2, cleanResult, "", nil, nil)
	r.looked(two, fixwork.OpenVerdict{Verdict: fixwork.OpenUnknown, Why: "x"}, fixwork.Ledger{Read: fixwork.LedgerRead{Print: "another", At: r.moved,
		Head: headA}})
	r.cfg.Repos = append(r.cfg.Repos, config.Repo{Repo: "example/shop", RequiredChecks: []string{"test"}})
	three := r.pr(3, cleanResult, "", func(g *store.GitHubPR) {
		g.CIState = new("FAILURE")
		g.CI = &store.CIStatus{SHA: headA, State: "FAILURE", Total: 1, Failed: 1, Complete: true, ByWorkflowFile: true,
			Checks: []store.CheckResult{{Name: "test", State: store.CheckFailed, Workflow: "CI", WorkflowFile: "ci.yml", At: r.moved}}}
	}, nil)
	r.looked(three, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "x"}, fixwork.Ledger{})
	r.ticked()
	if _, err := r.st.DB().Exec("PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	magnumBefore := registryBytes(t, r.l)
	factoryBefore := factoryBytes(t, r.l)
	git := gitx.New(&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		t.Errorf("the compare ran git %v", c.Args)
		return execx.Result{}, errors.New("trap")
	}}}})
	m := &magnumRegistry{l: r.l, cfg: r.cfg, now: time.Now, dueSince: map[int64]time.Time{}}
	got, err := compareFixes(t.Context(), Deps{Config: r.cfg, Layout: r.l, Fixes: m, Threads: trapThreads{t}, GitHub: trapGitHub{t: t}, Git: git,
		Copies: trapCopies{t: t}, MagnumRequests: trapRequests{t: t}, Registry: freg}, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.PRs) != 3 {
		t.Fatalf("compared %+v, want the 3 PRs", got.PRs)
	}
	if !bytes.Equal(magnumBefore, registryBytes(t, r.l)) {
		t.Error("the compare changed magnum's registry")
	}
	if !bytes.Equal(factoryBefore, factoryBytes(t, r.l)) {
		t.Error("the compare changed the factory's registry")
	}
	if ws, err := freg.PRWorkIn(t.Context(), allPRWorkPhases...); err != nil || len(ws) != 1 || ws[0].Phase != registry.PRWorkIdle {
		t.Errorf("the factory's PR work %+v, %v; want #99's alone, idle: nothing queued", ws, err)
	}
	for n := 1; n <= 3; n++ {
		if _, err := os.Stat(r.l.FactoryPRWork("example/shop", n)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("#%d has a folder of the factory's (%v): the compare wrote its verdict, an ask or a record", n, err)
		}
	}
	if _, err := os.Stat(r.l.FactoryLook()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("look.json: %v; the compare recorded a look", err)
	}
}

// factoryBytes are the factory's registry and its write-ahead log, byte
// for byte.
func factoryBytes(t *testing.T, l paths.Layout) []byte {
	t.Helper()
	db, err := os.ReadFile(l.FactoryDB())
	if err != nil {
		t.Fatal(err)
	}
	wal, err := os.ReadFile(l.FactoryDB() + "-wal")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return append(db, wal...)
}

// A verdict of magnum's that is stale (of another head, older than the
// PR's row, or magnum's daemon not ticking) is listed apart and not
// compared, and so is a PR the factory fixes: its verdict is the
// factory's.
func TestTheCompareListsAStaleVerdictApart(t *testing.T) {
	r := newCompareRig(t)
	r.looked(r.pr(1, cleanResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at bbbbbbb", Head: headB},
		fixwork.Ledger{})
	two := r.pr(2, cleanResult, "", nil, nil)
	r.looked(two, fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open"}, fixwork.Ledger{})
	if err := r.st.UpdatePR(t.Context(), two.ID, func(u *store.PRUpdate) { u.Set("activity_at", time.Now()) }); err != nil {
		t.Fatal(err)
	}
	three := r.pr(3, cleanResult, "", nil, nil)
	r.looked(three, fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open"}, fixwork.Ledger{})
	handOverAt(t, r.st, 3, fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: r.moved, By: "magnum fix --handover"})
	r.looked(r.pr(4, cleanResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at aaaaaaa · no approval yet"},
		fixwork.Ledger{})
	r.looked(r.pr(5, cleanResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open"}, fixwork.Ledger{})
	handOverAt(t, r.st, 5, fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: time.Now(), Flipped: r.moved})
	r.pr(6, cleanResult, "", nil, nil) // magnum's look has not decided it yet

	got := r.compare()
	for n, want := range map[int]string{1: "magnum's verdict is stale", 2: "magnum's verdict is stale", 3: "factory-owned: its verdict is the factory's",
		5: "returning to magnum", 6: "magnum has no verdict of it yet"} {
		if why := apartWhy(got, n); !strings.Contains(why, want) {
			t.Errorf("#%d listed apart for %q, want %q", n, why, want)
		}
	}
	if len(got.PRs) != 1 || got.PRs[0].PR != "example/shop#4" || got.Unexplained != 0 {
		t.Fatalf("compared %+v (%d unexplained), want #4 alone, alike", got.PRs, got.Unexplained)
	}

	setKV(t, r.st, store.KVDaemonLastTick, store.FormatTime(time.Now().Add(-time.Hour)))
	got, err := CompareFixes(t.Context(), r.l, r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if why := apartWhy(got, 4); len(got.PRs) != 0 || !strings.Contains(why, "magnum's verdict is stale") {
		t.Fatalf("magnum's daemon an hour behind: compared %+v, #4 apart for %q; want every verdict stale", got.PRs, why)
	}
}

// The factory's look reads its own loops, and the import takes none of
// magnum's: a PR whose loop magnum's look just started (its verdict says
// it starts one, its loop's row is at work), one whose loop runs (magnum
// says "fixing, cycle 1 of 3") and one whose fix is held in line are
// listed apart, compared after the loop ends, and are no unexplained
// difference.
func TestAPRWhoseLoopMagnumsLookStartedIsComparedAfterItEnds(t *testing.T) {
	r := newCompareRig(t)
	loop := fixwork.FixState{Cycle: 1, Cap: 3, Phase: fixwork.FixPhaseFixing, Head: headA, By: engine.AutofixBy, StartedAt: time.Now()}
	one := r.pr(1, blockingResult, "", nil, nil)
	r.looked(one, fixwork.OpenVerdict{Verdict: fixwork.OpenFixing, Why: "starts a fix loop on 1 review of magnum's", Open: 1}, fixwork.Ledger{})
	setKV(t, r.st, engine.KVPRFix(one.ID), loop)
	two := r.pr(2, blockingResult, "", nil, nil)
	r.looked(two, fixwork.OpenVerdict{Verdict: fixwork.OpenFixing, Why: "fixing, cycle 1 of 3", Open: 1}, fixwork.Ledger{})
	setKV(t, r.st, engine.KVPRFix(two.ID), loop)
	three := r.pr(3, blockingResult, "", nil, nil)
	r.looked(three, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "a fix waits for the restart", Open: 1}, fixwork.Ledger{})
	setKV(t, r.st, engine.KVPRFixHeld(three.ID), fixwork.HeldFix{Head: headA, At: time.Now(), By: engine.AutofixBy})

	got := r.compare()
	for n, want := range map[int]string{1: "magnum's loop at work: compared after it ends", 2: "magnum's loop at work: compared after it ends",
		3: "magnum's fix is held in line"} {
		if why := apartWhy(got, n); !strings.Contains(why, want) {
			t.Errorf("#%d listed apart for %q, want %q", n, why, want)
		}
	}
	if len(got.PRs) != 0 || got.Unexplained != 0 {
		t.Fatalf("compared %+v, %d unexplained; want none", got.PRs, got.Unexplained)
	}
}

// A start magnum refused at its look's very time waits with the ledger's
// words and names no end; the factory reads that refusal from the ledger
// with its retry: the end is named, never counted. A count of commits
// after the approval that magnum's ledger does not hold is -1 in the
// compare, which runs no git: named too.
func TestTheCompareNamesWhatTheStartAndTheLedgerExplain(t *testing.T) {
	r := newCompareRig(t)
	one := r.pr(1, blockingResult, "", nil, nil)
	v := r.looked(one, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "GitHub budget: the loop waits for it", Open: 1}, fixwork.Ledger{})
	l := fixwork.Ledger{Read: fixwork.LedgerRead{Print: openPrint(one), At: v.ReadAt, Head: headA}, Since: r.moved, WaitAt: v.At,
		WaitWhy: "GitHub budget: the loop waits for it"}
	setKV(t, r.st, fixRecordKey(one.ID, "fix_seen"), l)
	older := strings.Repeat("c3", 20)
	r.looked(r.pr(2, cleanResult, "", nil, func(u *store.PRUpdate) {
		u.Set("latest_reviews_json", `[{"login":"rev-ann","state":"APPROVED","submitted_at":"`+store.FormatTime(r.moved)+`","commit_sha":"`+older+`"}]`)
	}), fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at aaaaaaa · no approval yet · 2 commits after the approval",
		Approved: "c3c3c3c", AfterApproval: 2}, fixwork.Ledger{})
	r.looked(r.pr(3, blockingResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: magnumStartMoved, Open: 1}, fixwork.Ledger{})
	r.looked(r.pr(4, blockingResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: magnumStartHandover, Open: 1}, fixwork.Ledger{})

	got := r.compare()
	if got.Unexplained != 0 {
		t.Fatalf("%d unexplained: %+v", got.Unexplained, got.PRs)
	}
	for n, want := range map[int]string{3: "read the PR again during its look", 4: "the PR hands over to the factory"} {
		p := compared(t, got, n)
		if len(p.Diffs) != 2 || !strings.Contains(p.Diffs[0].Explained, want) || p.Diffs[0].Explained != p.Diffs[1].Explained {
			t.Errorf("#%d: differences %+v, want the verdict and its words named as magnum's start (%q)", n, p.Diffs, want)
		}
	}
	if p := compared(t, got, 1); len(p.Diffs) != 1 || p.Diffs[0].Field != "until" || !strings.Contains(p.Diffs[0].Explained, "refused at the very look") {
		t.Errorf("#1's differences %+v, want its end named as the ledger's", p.Diffs)
	}
	p := compared(t, got, 2)
	if p.Factory.AfterApproval != -1 || len(p.Diffs) != 2 {
		t.Fatalf("#2: the factory counts %d after the approval, differences %+v; want -1, in its words and its count", p.Factory.AfterApproval, p.Diffs)
	}
	for _, d := range p.Diffs {
		if !strings.Contains(d.Explained, "runs no git") {
			t.Errorf("#2: %+v is not named as the count the ledger lacks", d)
		}
	}
}

// `magnum pause` sets both daemons, and each says it in its own words:
// magnum's "daemon paused <reason>" (its registry) and the factory's
// "paused by you (<reason>)" (pause.json). The compare reads the factory's
// pause as it stood at magnum's verdict and says both as "`magnum pause`":
// no difference.
func TestTheCompareSaysBothDaemonsPausesAsOne(t *testing.T) {
	r := newCompareRig(t)
	since := time.Now().Add(-time.Hour).UTC()
	if err := WritePause(r.l, Pause{Generation: 1, Since: since, Reason: "lunch"}.Value()); err != nil {
		t.Fatal(err)
	}
	setKV(t, r.st, store.KVDaemonPaused, "1")
	setKV(t, r.st, store.KVDaemonPausedReason, "lunch")
	r.looked(r.pr(1, blockingResult, "", nil, nil), fixwork.OpenVerdict{Verdict: fixwork.OpenWaits,
		Why: "daemon paused lunch: 1 review of magnum's waits for `magnum resume`", Open: 1}, fixwork.Ledger{})
	got := r.compare()
	if p := compared(t, got, 1); len(p.Diffs) != 0 || got.Unexplained != 0 || !strings.HasPrefix(p.Factory.Why, "paused by you (lunch): ") {
		t.Fatalf("differences %+v (%d unexplained), the factory's words %q; want none, from its own pause", p.Diffs, got.Unexplained, p.Factory.Why)
	}
}

// The look's pass is read as it stood at magnum's verdict: a `magnum
// pause` span that ended after the verdict's time is none of it.
func TestTheComparesPassEndsAtMagnumsVerdict(t *testing.T) {
	r := newCompareRig(t)
	at := time.Now().Add(-time.Hour).UTC()
	for _, ev := range []struct {
		kind string
		at   time.Time
	}{{"daemon.paused", at.Add(-time.Hour)}, {"daemon.resumed", at.Add(-30 * time.Minute)}, {"daemon.paused", at.Add(-10 * time.Minute)},
		{"daemon.resumed", at.Add(10 * time.Minute)}} {
		if _, err := r.st.AppendEvent(t.Context(), store.Event{Kind: ev.kind, Message: ev.kind, At: ev.at}); err != nil {
			t.Fatal(err)
		}
	}
	p, err := lookPassAt(t.Context(), r.st, []string{"example"}, at)
	if err != nil {
		t.Fatal(err)
	}
	want := []fixwork.Hold{{From: at.Add(-time.Hour), To: at.Add(-30 * time.Minute)}}
	if !slices.EqualFunc(p.pauses, want, func(a, b fixwork.Hold) bool { return a.From.Equal(b.From) && a.To.Equal(b.To) }) {
		t.Fatalf("pauses %+v, want %+v: the span that ended after the verdict left out", p.pauses, want)
	}
}

// A PR the factory fixed before, whose cycles.json from that flip is still
// in the factory's folder and that magnum fixes again, compares as
// magnum's rows say: the compare decides on the ledger as the import
// writes it, its cursor of the factory's cycles at the record's last one,
// so no cycle of the earlier flip hands magnum's review (the factory's
// verdict would be idle where magnum's starts a loop on it). A record that
// does not read is a failure: the import refuses it too.
func TestTheCompareReadsNoCyclesTheFactoryLeftFromAnEarlierFlip(t *testing.T) {
	r := newCompareRig(t)
	pr := r.pr(4, blockingResult, "", nil, nil)
	r.looked(pr, fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "1 review of magnum's waits for a free example/shop slot", Open: 1},
		fixwork.Ledger{})
	runs, err := r.st.RunsByPR(t.Context(), pr.ID)
	if err != nil || len(runs) == 0 {
		t.Fatal(runs, err)
	}
	clean := r.compare()
	ref := PRRef{Repo: "example/shop", Number: 4}
	writeCycles(t, r.l, ref, lookCycle{Seq: 1, Run: "run-old", Cycle: 1, Review: runs[0].ID, At: time.Now().Add(-time.Hour).UTC()})
	got := r.compare()
	if p, was := compared(t, got, 4), compared(t, clean, 4); got.Unexplained != 0 || clean.Unexplained != 0 ||
		p.Factory.Verdict != was.Factory.Verdict || p.Factory.Why != was.Factory.Why {
		t.Fatalf("the factory's old cycles.json changed the compare: %d unexplained (was %d), the factory's %s: %s (was %s: %s), diffs %+v",
			got.Unexplained, clean.Unexplained, p.Factory.Verdict, p.Factory.Why, was.Factory.Verdict, was.Factory.Why, p.Diffs)
	}
	writeCyclesRaw(t, r.l, ref, "{not json")
	got = r.compare()
	if why := apartWhy(got, 4); !strings.Contains(why, "its records do not import (the factory's record of its cycles on the PR does not read") ||
		got.Unexplained != 1 || len(got.PRs) != 0 {
		t.Fatalf("apart %+v, compared %+v, %d unexplained; want the PR apart as a failure, the record named", got.Apart, got.PRs, got.Unexplained)
	}
}

// The compare decides the factory's verdict on the factory's own ledger
// (factoryLedger, which Resolves: the review of resolvereviews, P3-1), as
// the factory's look does: a change request rev-ann made after one of her
// items waited for you (magnum's ledger's Waited) is the factory's
// fixer's work, where magnum's pushback rule leaves it to you. Each
// difference that rule alone makes (the decision on magnum's ledger as
// imported agrees with magnum's verdict there) is named, never counted;
// one it does not make still counts (#2: magnum's verdict counts 2 open
// where both rules count 1). Mutant: magnum's ledger in the compare.
func TestTheCompareDecidesOnTheFactorysLedger(t *testing.T) {
	r := newCompareRig(t)
	pushedBack := func(n int, open int) {
		pr := r.pr(n, cleanResult, "", nil, nil)
		page := "https://github.com/example/shop/pull/" + itoa(int64(n)) + "#pullrequestreview-9001"
		cr := fixwork.Item{Key: "remark:9001", Class: fixwork.ClassPerson, Kind: fixwork.ItemReview, URL: page, By: "rev-ann",
			ChangesAt: r.moved.Add(-time.Hour)}
		l := fixwork.Ledger{Waited: map[string]time.Time{"rev-ann": r.moved.Add(-2 * time.Hour)},
			Read: fixwork.LedgerRead{Print: openPrint(pr), At: time.Now().Add(-5 * time.Minute).UTC(), Head: pr.HeadSHA, Others: []fixwork.Item{cr}}}
		r.looked(pr, fixwork.OpenVerdict{Verdict: fixwork.OpenNeedsYou, Why: "1 item needs you: 1 review body of a person", Open: open,
			Needs: []fixwork.OpenNeed{{Kind: fixwork.ItemReview, Reason: fixwork.ReasonRemark, URL: page}}}, l)
	}
	pushedBack(1, 1)
	pushedBack(2, 2)
	got := r.compare()
	for _, n := range []int{1, 2} {
		if p := compared(t, got, n); p.Factory.Verdict != fixwork.OpenFixing || p.Factory.Why != "starts a fix loop on 1 review body of a person" ||
			len(p.Factory.Needs) != 0 {
			t.Fatalf("#%d: the factory's verdict %+v, want its look's: a loop on rev-ann's change request", n, p.Factory)
		}
	}
	p := compared(t, got, 1)
	if len(p.Diffs) == 0 {
		t.Fatalf("#1: no difference from magnum's verdict %+v", p.Magnum)
	}
	for _, d := range p.Diffs {
		if !strings.Contains(d.Explained, "pushback") || !strings.Contains(d.Explained, "resolves people's reviews") {
			t.Errorf("#1: %+v is not named as magnum's pushback rule", d)
		}
	}
	two := compared(t, got, 2)
	if i := slices.IndexFunc(two.Diffs, func(d VerdictDiff) bool { return d.Field == "open" }); i < 0 || two.Diffs[i].Explained != "" {
		t.Errorf("#2: differences %+v, want its open count unexplained: magnum's pushback rule counts 1 too", two.Diffs)
	}
	if got.Unexplained != 1 {
		t.Fatalf("%d unexplained, want #2's open count alone: %+v", got.Unexplained, got.PRs)
	}
}
