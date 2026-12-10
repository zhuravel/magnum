package factory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// The factory's look (fix_open.go): the ports of the engine's
// fix_open_test.go, under their names, and the look's own rows (DECISIONS
// "The factory's open verdict").

// FixLook is magnum's facts of ref as the fake holds them (looks), with its
// owner row read now (owners; ownerErr fails it), lookErr failing a PR's
// read.
func (f *fakeMagnumFixes) FixLook(_ context.Context, ref PRRef) (FixLook, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookReads++
	if err := f.lookErr[ref]; err != nil {
		return FixLook{}, err
	}
	if f.ownerErr != nil {
		return FixLook{}, f.ownerErr
	}
	l, ok := f.looks[ref]
	if !ok {
		return FixLook{}, nil
	}
	l.Owner, l.HasOwner = f.owners[ref]
	return l, nil
}

// LookPass is the watches' poll records (polls; nil: each owner asked
// polled well at now) and magnum's pauses that ended.
func (f *fakeMagnumFixes) LookPass(_ context.Context, owners []string, _ time.Time) (LookPass, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.passErr != nil {
		return LookPass{}, f.passErr
	}
	polls := f.polls
	if polls == nil {
		polls = map[string]engine.WatchPoll{}
		for _, o := range owners {
			polls[strings.ToLower(o)] = engine.WatchPoll{LastOK: f.now()}
		}
	}
	return LookPass{Polls: polls, Pauses: slices.Clone(f.pauses)}, nil
}

// lookRig is the fix lane's harness for the look: [factory] fix "on", the
// watch example under autofix "open", PR example/shop#7 handed to the
// factory and its records imported for that flip, magnum's registry
// holding it open at headA, its head moved two hours ago, reviewed clean at
// headA by run r-review, GitHub's threads, reviews and comments as the
// poll identity (threads), empty, and magnum's requests table (reqs), whose
// attention requests magnum has not answered (magnumTakesAttention answers
// them).
type lookRig struct {
	*harness
	fixes   *fakeMagnumFixes
	threads *fakeThreads
	reqs    *fakeMagnumRequests
	w       registry.PRWork
}

// newLookRig is a lookRig; edit runs on the deps before the engine is built.
func newLookRig(t *testing.T, edit ...func(d *Deps)) *lookRig {
	t.Helper()
	threads := newFakeThreads()
	h, fixes := fixHarness(t, append([]func(d *Deps){func(d *Deps) { d.Threads = threads }}, edit...)...)
	h.cfg.Pipeline.Autofix = config.AutofixOpen
	r := &lookRig{harness: h, fixes: fixes, threads: threads, reqs: &fakeMagnumRequests{fixes: fixes}}
	r.deps.MagnumRequests, r.e.d.MagnumRequests = r.reqs, r.reqs
	r.w = r.handedOver(shopPR, headA)
	return r
}

// handedOver hands ref over (flipped at flipAt), imports its records and
// makes magnum's registry hold it open at head (lookPR), reviewed clean
// there; it returns its work.
func (r *lookRig) handedOver(ref PRRef, head string) registry.PRWork {
	r.t.Helper()
	r.fixes.handOver(ref)
	w, err := r.reg.EnsurePRWork(r.ctx, ref.Repo, ref.Number)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) {
		u.Set("flipped_at", flipAt)
		u.Set("imported_at", flipAt)
	}); err != nil {
		r.t.Fatal(err)
	}
	r.fixes.mu.Lock()
	r.fixes.looks[ref] = r.lookPR(ref, head)
	r.fixes.prs[ref] = r.fixes.looks[ref].fixPR() // the start reads the PR the look read
	r.fixes.mu.Unlock()
	return r.work(w.ID)
}

// lookPR is magnum's facts of ref at head: open, its head moved two hours
// ago and quiet since, reviewed clean at head by run r-review (review 1),
// which stands there.
func (r *lookRig) lookPR(ref PRRef, head string) FixLook {
	owner, name, _ := strings.Cut(ref.Repo, "/")
	moved, updated := r.clock.Now().Add(-2*time.Hour), r.clock.Now().Add(-time.Hour)
	page := fmt.Sprintf("https://github.com/%s/pull/%d", ref.Repo, ref.Number)
	pr := store.PR{ID: int64(ref.Number) * 10, RepoID: 1, Number: ref.Number, URL: page, HeadSHA: head, ReviewedSHA: new(head), State: store.PRReviewed,
		GHState: store.GHOpen, HeadChangedAt: moved, ActivityAt: new(moved), GHUpdatedAt: new(updated), UpdatedAt: updated,
		AuthorLogin: new("zhuravel"), AuthorType: new("User"), Identity: "talkable-app", BaseRef: new("master"), HeadRef: new("fix-totals")}
	sum := store.ReviewSummary{RunID: "r-review", ReviewID: 1, SHA: head, URL: page + "#pullrequestreview-1", At: moved.Add(30 * time.Minute),
		Verdict: store.VerdictClean}
	return FixLook{FixCIPR: FixCIPR{Found: true, Repo: store.Repo{ID: 1, Owner: owner, Name: name, DefaultBranch: "master"}, PR: pr, HasReview: true,
		Review: sum}, Stands: &sum}
}

// edit changes magnum's facts of ref.
func (r *lookRig) edit(ref PRRef, fn func(l *FixLook)) {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	l := r.fixes.looks[ref]
	fn(&l)
	r.fixes.looks[ref] = l
	r.fixes.prs[ref] = l.fixPR()
}

// touch makes magnum's row of ref show GitHub's updatedAt now (a comment
// moved it).
func (r *lookRig) touch(ref PRRef) {
	r.edit(ref, func(l *FixLook) {
		now := r.clock.Now()
		l.PR.GHUpdatedAt, l.PR.UpdatedAt = new(now), now
	})
}

// look runs the look's pass alone.
func (r *lookRig) look() {
	r.t.Helper()
	r.e.lookOpen(r.ctx)
}

// verdictOf is ref's verdict (open.json; ok false: none).
func (r *lookRig) verdictOf(ref PRRef) (fixwork.OpenVerdict, bool) {
	r.t.Helper()
	return readOpenFile(filepath.Join(r.layout.FactoryPRWork(ref.Repo, ref.Number), fixOpenFile))
}

// wantOpen fails unless the shop PR's verdict is verdict with why in its
// words.
func (r *lookRig) wantOpen(verdict, why string) fixwork.OpenVerdict {
	r.t.Helper()
	v, ok := r.verdictOf(shopPR)
	if !ok || v.Verdict != verdict || !strings.Contains(v.Why, why) {
		r.t.Fatalf("verdict = %+v, %v; want %s %q", v, ok, verdict, why)
	}
	return v
}

// ledger is the shop PR's ledger as the registry has it.
func (r *lookRig) ledger() fixwork.Ledger {
	r.t.Helper()
	return r.work(r.w.ID).Ledger
}

// threadReads counts the reads of the PR's review threads made so far.
func (r *lookRig) threadReads() int {
	n := 0
	for _, rd := range r.threads.readsOf() {
		if rd.what == "threads" {
			n++
		}
	}
	return n
}

// colleagueThread is rev-ann's unanswered thread on the shop PR.
func (r *lookRig) colleagueThread(id int64) github.Thread {
	return thread(id, "lib/sandbox.rb", 185, r.clock.Now().Add(-time.Hour), []string{"rev-ann"}, "MINOR: `run` drops stderr")
}

// pushedNow makes the shop PR's head move now (a push of yours).
func (r *lookRig) pushedNow() {
	r.edit(shopPR, func(l *FixLook) {
		now := r.clock.Now()
		l.PR.HeadChangedAt, l.PR.ActivityAt = now, new(now)
	})
}

// wantNothingQueued fails if the look queued, claimed or started anything.
func (r *lookRig) wantNothingQueued() {
	r.t.Helper()
	if w := r.work(r.w.ID); w.Phase != registry.PRWorkIdle {
		r.t.Errorf("the PR's work is %s, want idle: the look starts nothing", w.Phase)
	}
	if evs := append(r.events(0, "fix.queued"), r.events(0, "autofix.open")...); len(evs) > 0 {
		r.t.Errorf("%+v: the look queues nothing", evs)
	}
	if n := len(r.rt.fixerStarts()); n > 0 || r.copies.fixClaims() > 0 {
		r.t.Errorf("%d fixers started, %d claims: the look starts nothing", n, r.copies.fixClaims())
	}
}

// The look reads GitHub only when the PR changed, or after the safety
// interval: two looks over an unchanged PR read once, a new updatedAt reads
// again, and 30 minutes later it reads again.
func TestAutofixOpenReadsGitHubOnlyWhenThePRChanged(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.tick()
	if n := r.threadReads(); n != 1 {
		t.Fatalf("threads read %d times over two ticks of an unchanged PR, want once", n)
	}
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.tick()
	if n := r.threadReads(); n != 2 {
		t.Errorf("threads read %d times after the PR changed, want twice", n)
	}
	r.clock.Add(31 * time.Minute)
	r.tick()
	if n := r.threadReads(); n != 3 {
		t.Errorf("threads read %d times after 30 minutes, want three times", n)
	}
}

// Below the GitHub floor the look reads nothing and starts nothing: the
// verdict waits for the budget.
func TestAutofixOpenHoldsBelowTheGitHubFloor(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.cfg.GitHub.BudgetFloor = 500
	r.fixes.mu.Lock()
	r.fixes.lows["talkable-app"] = engine.GitHubLow{Remaining: 10, Until: r.clock.Now().Add(time.Hour)}
	r.fixes.mu.Unlock()
	r.tick()
	if n := r.threadReads(); n != 0 {
		t.Errorf("threads read %d times below the floor", n)
	}
	r.wantOpen(fixwork.OpenWaits, "GitHub budget")
	r.wantNothingQueued()
}

// A read GitHub cut short reaches the look's facts: the colleague's thread
// it got is not the PR's whole work, so no loop starts on it, and the PR
// needs you to answer its items by hand, naming what GitHub cut.
func TestAutofixOpenStartsNothingOnAReadGitHubCutShort(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.threads.mu.Lock()
	r.threads.cut = true
	r.threads.mu.Unlock()
	r.tick()
	v := r.wantOpen(fixwork.OpenNeedsYou, fmt.Sprintf("GitHub cut the read short (over %d review threads): answer the open items by hand",
		github.MaxReviewThreads))
	if v.Open != 0 || len(v.Needs) != 0 {
		t.Errorf("open %d, needs %+v: the items of a read cut short count for nothing", v.Open, v.Needs)
	}
	r.wantNothingQueued()
}

// atWork puts the shop PR's work in phase, cycle 1 of 3 at head, its loop
// started at started (loop.json).
func (r *lookRig) atWork(phase string, started time.Time) {
	r.t.Helper()
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, phase, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("cap", 3)
		u.Set("head", headA)
	}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.e.writeLoop(r.work(r.w.ID), fixLoop{Work: r.w.ID, StartedAt: started, By: "magnum fix"}); err != nil {
		r.t.Fatal(err)
	}
}

// seedLedger writes l as the shop PR's ledger.
func (r *lookRig) seedLedger(l fixwork.Ledger) {
	r.t.Helper()
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		r.t.Fatal(err)
	}
}

// While a loop runs on magnum's review, the review's threads the whole read
// shows unanswered are the loop's work in flight: the look keeps them out
// of the verdict's open items and needs. Once no loop runs, the same read's
// unanswered thread is a finding the fixer skipped, and it needs you.
func TestAReviewsUnansweredThreadIsNoNeedWhileItsLoopRuns(t *testing.T) {
	r := newLookRig(t)
	now := r.clock.Now()
	r.atWork(registry.PRWorkFixing, now)
	pr := r.fixes.looks[shopPR].PR
	finding := fixwork.MagnumThread{RootID: 5000, URL: shopPage + "#discussion_r5000", ReviewID: 1, LatestID: 5000, LatestAt: now.Add(-time.Minute)}
	r.seedLedger(fixwork.Ledger{Since: now.Add(-time.Hour), Reviews: []string{fixwork.ReviewKey("r-review")},
		Read: fixwork.LedgerRead{Print: openPrint(pr), At: now, Head: headA, Mine: []fixwork.MagnumThread{finding}}})
	r.look()
	if v, ok := r.verdictOf(shopPR); !ok || v.Verdict != fixwork.OpenFixing || v.Open != 0 || len(v.Needs) != 0 {
		t.Errorf("verdict while the loop runs = %+v, %v; want fixing with nothing open or needed", v, ok)
	}
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, registry.PRWorkIdle, nil); err != nil {
		t.Fatal(err)
	}
	r.look()
	if v, ok := r.verdictOf(shopPR); !ok || v.Verdict != fixwork.OpenNeedsYou || v.Open != 1 || len(v.Needs) != 1 || v.Needs[0].URL != finding.URL {
		t.Errorf("verdict after the loop = %+v, %v; want the skipped finding to need you", v, ok)
	}
}

// A PR GitHub merged or closed waits on nobody, whatever magnum's row of it
// still holds (the attention, the old last_error of a fix): the look, which
// covers open PRs alone and so writes no verdict of it again, removes the
// one it wrote while the PR was open, which `magnum factory status` lists
// (open.json of every PR work) as "needs_you: needs your attention (fix)"
// for good. An open PR keeps its verdict. Mutant: the look leaves a closed
// PR's verdict as it was.
func TestTheLookRemovesTheVerdictOfAPRGitHubMergedOrClosed(t *testing.T) {
	for _, gh := range []string{store.GHMerged, store.GHClosed} {
		t.Run(gh, func(t *testing.T) {
			r := newLookRig(t)
			call := "fix: fix run failed: the fixer wrote no report at /state/fx-fixer.md"
			r.edit(shopPR, func(l *FixLook) {
				l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, new(call), attention.KindFix
			})
			r.look()
			r.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
			r.edit(shopPR, func(l *FixLook) { l.PR.GHState, l.PR.State = gh, store.PRReleased }) // the attention and last_error stay
			r.look()
			if v, ok := r.verdictOf(shopPR); ok {
				t.Fatalf("a %s PR keeps its verdict %+v: it waits on nobody", gh, v)
			}
			r.look() // and stays without one
			if v, ok := r.verdictOf(shopPR); ok {
				t.Fatalf("a %s PR got a verdict again: %+v", gh, v)
			}
		})
	}
}

// The verdict of an attention a loop's end kept says what to read whatever
// its length: with a message as long as the live one (776 runes, five P2s
// left at the cap), it keeps the file to read and the move whole at its end
// and cuts the list of findings by whole findings, saying how many it left
// out. It reads the loop's record whole, never magnum's form of it (clipped
// to 500 runes, which loses the file). Mutant: today's clip of the whole
// line (the file and some of the move lost).
func TestAKeptVerdictKeepsTheFileToReadAndCutsTheFindings(t *testing.T) {
	const file = "/state/factory/pr-work/example/shop/pr-7/local-review-4.json"
	var named []string
	for i, title := range []string{"An MCP type read accepts a pending confirmation of the form",
		"A selector fill writes a field the user cannot edit in the form",
		"A template delimiter truncates literal input before JSON encoding",
		"The coupon setter can write a code into a hidden text field",
		"A successful CSS fill prints the coupon code into the log"} {
		named = append(named, fmt.Sprintf(`P2 skills/widget/scripts/route_action.sh:%d "%s"`, 70+i*8, title))
	}
	why := "fix: the fixer pushed b1c8daa with 5 findings of the factory's local review left at its cap, which no re-review of magnum's " +
		"reads in a manual repository: " + strings.Join(named, ", ") + " (read " + file + ")"
	if n := utf8.RuneCountInString(why); n < 760 || n > 800 {
		t.Fatalf("the message is %d runes, want one as long as the live one (776)", n)
	}
	s := &lookStep{c: &openCand{in: lookInput{hasLoop: true, loop: fixLoop{Attention: &loopAttention{Why: why, Kept: "b1c8daa"}}}},
		attn: fixwork.AttentionMessage(why), f: fixwork.Facts{Attention: attention.KindFix, Ref: "example/shop#7",
			PR: store.PR{State: store.PRIneligible, HeadSHA: "b1c8daa"}}}
	s.decide()
	got := s.v.Why
	if !strings.HasPrefix(got, "needs your attention (fix): the fixer pushed b1c8daa with 5 findings") || !strings.Contains(got, named[0]) ||
		!strings.HasSuffix(got, " more (read "+file+"); deal with it, then `magnum fix --done example/shop#7` (d on the screens) lifts it") {
		t.Fatalf("the verdict %q, want the findings cut, how many left out, and the file and the move whole", got)
	}
	kept := strings.Count(got, `"P2 `) + strings.Count(got, ` P2 `)
	if !strings.Contains(got, fmt.Sprintf(" and %d more (read ", 5-kept)) || kept == 0 || kept == 5 {
		t.Errorf("the verdict %q keeps %d of the 5 findings, want it to say how many it left out", got, kept)
	}
}

// An end that names 5 of its 7 findings and counts the rest ("and 2 more",
// localLeft's last entry) keeps the count whole: a verdict that keeps one
// named finding leaves out the other 4 and the 2, "and 6 more". Mutant:
// the trailing count read as one more finding ("and 5 more").
func TestAKeptVerdictCountsWhatTheEndLeftUnnamed(t *testing.T) {
	var named []string
	for i := range 5 {
		title := fmt.Sprintf("the widget's checkout form drops the shopper's coupon code when the page reloads after a failed payment %d", i)
		named = append(named, fmt.Sprintf(`P2 app/widgets/checkout_form_%d.rb:%d "%s"`, i, 10+i, title))
	}
	msg := "fix: the fixer pushed b1c8daa with 7 findings of the factory's local review left at its cap, which no re-review of magnum's " +
		"reads in a manual repository: " + strings.Join(append(named, "and 2 more"), ", ") + " (read /state/local-review-4.json)"
	got := keptWhy(attention.KindFix, msg, "example/shop#7")
	if !strings.Contains(got, named[0]) || strings.Contains(got, named[1]) ||
		!strings.Contains(got, named[0]+" and 6 more (read /state/local-review-4.json); deal with it") {
		t.Errorf("the verdict %q, want the first finding kept and 6 left out", got)
	}
}

// The kept verdict goes through the redaction of the text it reads in place
// of (fixwork.AttentionMessage's: execx.Redact): a finding that names a
// token shows the redaction mark, never the token. Mutant: the redaction
// removed.
func TestAKeptVerdictRedactsAToken(t *testing.T) {
	token := "ghp_" + "faketoken12345"
	msg := `fix: the fixer pushed b1c8daa with 1 finding of the factory's local review left at its cap, which no re-review of magnum's ` +
		`reads in a manual repository: P2 config/widget.yml:3 "the widget's config holds ` + token + `" (read /state/local-review-4.json)`
	got := keptWhy(attention.KindFix, msg, "example/shop#7")
	if strings.Contains(got, token) || !strings.Contains(got, "holds <redacted>") {
		t.Errorf("the verdict %q, want the token redacted", got)
	}
}

// lookDecideThread is the colleague's thread of the fixer's call you are
// asked to decide on the shop PR.
const lookDecideThread = 4322458360

// lookDecideCall is that call's words, as the attention names it.
const lookDecideCall = "decide another reviewer's finding on lib/sandbox.rb:185: the fixer declined it; reply won't fix at " +
	shopPage + "#discussion_r4322458360, or `magnum fix example/shop#7` sends it back"

// Your decision on the fixer's call counts only from a read that did not
// fail: the last whole read showed it, but the read since failed, so the
// attention still needs you. Once the read stands again, the decision lets
// the attention stop nothing (here the hands off after your push holds the
// loop).
func TestYourDecisionCountsOnlyFromAReadThatDidNotFail(t *testing.T) {
	r := newLookRig(t)
	now := r.clock.Now()
	r.pushedNow()
	call := "fix: " + attention.FixCallsText([]attention.FixCall{{Thread: fmt.Sprint(lookDecideThread),
		URL: shopPage + "#discussion_r" + fmt.Sprint(lookDecideThread), Action: lookDecideCall}}, "", "/state/claude-fix.md")
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, new(call), attention.KindFix
	})
	pr := r.fixes.looks[shopPR].PR
	decision := fixwork.Item{Key: fixwork.ThreadKey(lookDecideThread, lookDecideThread+2), Class: fixwork.ClassPerson, Kind: fixwork.ItemThread,
		URL: shopPage + "#discussion_r" + fmt.Sprint(lookDecideThread), Decision: true}
	seen := func(failedAt time.Time) {
		t.Helper()
		r.seedLedger(fixwork.Ledger{Since: now.Add(-time.Hour), Read: fixwork.LedgerRead{Print: openPrint(pr), At: now.Add(-2 * time.Minute),
			Head: headA, FailedAt: failedAt, Others: []fixwork.Item{decision}}})
		r.look()
	}
	seen(now.Add(-time.Minute))
	r.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
	seen(time.Time{})
	if v := r.wantOpen(fixwork.OpenWaits, "hands off"); v.Open != 1 {
		t.Errorf("open = %d, want your decision as the work", v.Open)
	}
}

// Drafts, forks and PRs taken out with F get an off verdict and no loop; a
// PR the factory does not fix gets no verdict at all.
func TestAutofixOpenLeavesDraftsForksFixOffAndOthersPRsAlone(t *testing.T) {
	for _, tc := range []struct {
		name, off string
		edit      func(r *lookRig)
	}{
		{name: "draft", off: fixwork.OpenOffDraft, edit: func(r *lookRig) { r.edit(shopPR, func(l *FixLook) { l.PR.IsDraft = true }) }},
		{name: "fork", off: fixwork.OpenOffFork, edit: func(r *lookRig) { r.edit(shopPR, func(l *FixLook) { l.PR.IsCrossRepo = true }) }},
		{name: "fix off", off: fixwork.OpenOffFixOff, edit: func(r *lookRig) {
			if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, "", func(u *registry.PRWorkUpdate) {
				u.FixOff(&fixwork.FixOff{Since: r.clock.Now(), By: "magnum fix --off"})
			}); err != nil {
				r.t.Fatal(err)
			}
		}},
		{name: "a PR the factory does not fix", edit: func(r *lookRig) {
			r.fixes.mu.Lock()
			delete(r.fixes.owners, shopPR)
			r.fixes.mu.Unlock()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLookRig(t)
			r.threads.set(7, r.colleagueThread(4322458360))
			tc.edit(r)
			r.tick()
			r.wantNothingQueued()
			v, ok := r.verdictOf(shopPR)
			switch {
			case tc.off == "" && ok:
				t.Errorf("a PR the factory does not fix has a verdict: %+v", v)
			case tc.off != "" && (!ok || v.Verdict != fixwork.OpenOff || v.Off != tc.off):
				t.Errorf("verdict = %+v, %v; want off (%s)", v, ok, tc.off)
			}
		})
	}
}

// Over idle looks the verdict is written once: an unchanged verdict on an
// unchanged PR costs no write.
func TestTheOpenRowIsRewrittenOnlyWhenSomethingChanged(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	first := r.wantOpen(fixwork.OpenIdle, "nothing open")
	for range 3 {
		r.clock.Add(time.Minute)
		r.tick()
	}
	if v := r.wantOpen(fixwork.OpenIdle, "nothing open"); !v.At.Equal(first.At) {
		t.Errorf("the verdict was rewritten at %s, want it kept from %s", v.At, first.At)
	}
}

// The verdict says since when it has said what it says (Since): a change
// of the PR's row rewrites it at a new time and keeps when that began, and
// another verdict begins anew.
func TestTheVerdictSaysSinceWhenItHasSaidTheSame(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	idle := r.wantOpen(fixwork.OpenIdle, "nothing open")
	if !idle.Since.Equal(idle.At) {
		t.Fatalf("a new idle verdict says since %s, want its own time %s", idle.Since, idle.At)
	}
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.tick()
	if v := r.wantOpen(fixwork.OpenIdle, "nothing open"); !v.At.After(idle.At) || !v.Since.Equal(idle.At) {
		t.Errorf("idle again after a change of the PR: at %s since %s, want a new time since %s", v.At, v.Since, idle.At)
	}
	r.clock.Add(time.Minute)
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention, l.PR.UpdatedAt = store.PRNeedsAttention, new("the round failed"), "failed", r.clock.Now()
	})
	r.tick()
	needs := r.wantOpen(fixwork.OpenNeedsYou, "needs your attention")
	if !needs.Since.Equal(needs.At) || !needs.Since.After(idle.At) {
		t.Errorf("a verdict that needs you after idle says since %s (at %s), want its own time", needs.Since, needs.At)
	}
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.tick()
	if v := r.wantOpen(fixwork.OpenNeedsYou, "needs your attention"); !v.At.After(needs.At) || !v.Since.Equal(needs.At) {
		t.Errorf("still needs you after a change of the PR: at %s since %s, want since %s", v.At, v.Since, needs.At)
	}
}

// A PR that needs attention, of any kind, starts no loop: the verdict
// needs you.
func TestAutofixOpenStartsNothingWhileThePRNeedsYou(t *testing.T) {
	r := newLookRig(t)
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, new("the round failed"), "failed"
		l.Stands.Counts[2] = 1 // a P2 to fix
	})
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "needs your attention (failed)")
	r.wantNothingQueued()
}

// The look reads each PR's loop first (lookLoop): a loop record that cannot
// be read needs you, and the first look at a PR whose loop already runs
// (its import brought no ledger) counts that loop whole, from its start.
func TestTheLookCountsARunningLoopFromItsStartAndABadFixRowNeedsYou(t *testing.T) {
	r := newLookRig(t)
	bad := PRRef{Repo: "example/shop", Number: 8}
	badWork := r.handedOver(bad, headB)
	started := r.clock.Now().Add(-time.Hour)
	r.atWork(registry.PRWorkFixing, started)
	if err := os.MkdirAll(r.layout.FactoryPRWork(bad.Repo, bad.Number), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.e.loopPath(badWork), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.look()
	if l := r.ledger(); !l.Since.Equal(started) {
		t.Errorf("the ledger counts loops since %s, want the running loop's start %s", l.Since, started)
	}
	if v, ok := r.verdictOf(shopPR); !ok || v.Verdict != fixwork.OpenFixing || v.Why != "fixing, cycle 1 of 3" {
		t.Errorf("the running loop's verdict = %+v, %v", v, ok)
	}
	if v, ok := r.verdictOf(bad); !ok || v.Verdict != fixwork.OpenNeedsYou || v.Why != "the fix row of #8 cannot be read: `magnum abort` clears it" {
		t.Errorf("the bad record's verdict = %+v, %v", v, ok)
	}
}

// At most four PRs read GitHub in one tick; the fifth says unknown and
// reads on the next tick.
func TestAtMostFourPRsReadGitHubInATick(t *testing.T) {
	r := newLookRig(t)
	refs := []PRRef{shopPR}
	for n := 8; n <= 11; n++ {
		ref := PRRef{Repo: "example/shop", Number: n}
		r.handedOver(ref, strings.Repeat(fmt.Sprintf("%x", n), 40))
		refs = append(refs, ref)
	}
	r.look()
	var unknown []int
	for _, ref := range refs {
		if v, ok := r.verdictOf(ref); ok && v.Verdict == fixwork.OpenUnknown {
			unknown = append(unknown, ref.Number)
		}
	}
	if len(unknown) != 1 {
		t.Errorf("unknown after the first look: %v, want one PR", unknown)
	}
	if n := r.threadReads(); n != openReadsPerTick {
		t.Errorf("threads read %d times in a look, want %d", n, openReadsPerTick)
	}
	r.look()
	for _, ref := range refs {
		if v, ok := r.verdictOf(ref); !ok || v.Verdict == fixwork.OpenUnknown {
			t.Errorf("PR #%d: %+v, %v after the next look", ref.Number, v, ok)
		}
	}
}

// A watch switched back from "open" leaves no stale verdict: the look
// removes the verdict of a PR whose watch is no longer "open".
func TestAnOpenRowOfAWatchThatLeftOpenIsDeleted(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
	r.cfg.Pipeline.Autofix = config.AutofixOwn
	r.tick()
	if v, ok := r.verdictOf(shopPR); ok {
		t.Errorf("the verdict outlived autofix open: %+v", v)
	}
}

// A poll of GitHub that failed twice leaves magnum's row as it was: the
// look starts nothing on it, and the verdict is unknown until a poll
// answers again; then the loop starts.
func TestAutofixOpenStartsNothingWhileThePollIsBehind(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.fixes.mu.Lock()
	r.fixes.polls = map[string]engine.WatchPoll{"example": {LastOK: r.clock.Now().Add(-2 * time.Minute), Failures: 2}}
	r.fixes.mu.Unlock()
	r.tick()
	r.wantOpen(fixwork.OpenUnknown, "the poll of GitHub is behind")
	r.wantNothingQueued()
	r.fixes.mu.Lock()
	r.fixes.polls = nil
	r.fixes.mu.Unlock()
	r.fixTick()
	r.wantAutofixLoop() // the look's start, once the poll answered
}

// One failed poll of GitHub is not a poll behind: the verdict stays as it
// was; a second failed poll in a row makes it unknown, and so does a
// failed read of the polls.
func TestOneFailedPollIsNotAPollBehind(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
	r.fixes.mu.Lock()
	r.fixes.polls = map[string]engine.WatchPoll{"example": {LastOK: r.clock.Now().Add(-time.Minute), Failures: 1}}
	r.fixes.mu.Unlock()
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
	r.fixes.mu.Lock()
	r.fixes.polls["example"] = engine.WatchPoll{LastOK: r.clock.Now().Add(-2 * time.Minute), Failures: 2}
	r.fixes.mu.Unlock()
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenUnknown, "the poll of GitHub is behind")
	r.fixes.mu.Lock()
	r.fixes.polls, r.fixes.passErr = nil, errors.New("database is locked")
	r.fixes.mu.Unlock()
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenUnknown, "the poll of GitHub is behind")
}

// A mute stops every automatic round, autofix = "open"'s loops included:
// the look leaves a muted PR alone (off, muted) and starts nothing on a
// colleague's thread there.
func TestAutofixOpenLeavesAMutedPRAlone(t *testing.T) {
	r := newLookRig(t)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.edit(shopPR, func(l *FixLook) { l.PR.Muted = true })
	r.tick()
	if v := r.wantOpen(fixwork.OpenOff, "muted"); v.Off != fixwork.OpenOffMuted {
		t.Errorf("off = %q, want %q", v.Off, fixwork.OpenOffMuted)
	}
	r.wantNothingQueued()
}

// On a head older than settle_max the look still waits for the reviewers
// to go quiet: a colleague's thread on a head two hours old says it
// settles while the colleague may still be at work, and starts a loop once
// settle_quiet passed.
func TestAColleaguesThreadOnAnOldHeadWaitsForQuiet(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open")
	r.threads.set(7, r.colleagueThread(4322458360))
	r.edit(shopPR, func(l *FixLook) {
		now := r.clock.Now()
		l.PR.GHUpdatedAt, l.PR.UpdatedAt, l.PR.ActivityAt = new(now), now, new(now)
	})
	r.tick()
	r.wantOpen(fixwork.OpenWaits, "settling")
	r.wantNothingQueued()
	r.clock.Add(4 * time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a person")
	r.e.waitBackground()
	r.tick()
	r.wantAutofixLoop()
}

// A colleague's approval of a PR whose magnum review is clean starts no
// loop: its body ("No blocking items") is no person's remark. The PR is
// idle, its approval said.
func TestAnApprovalOnACleanReviewStartsNoLoop(t *testing.T) {
	r := newLookRig(t)
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{{DatabaseID: 9100, State: "APPROVED", Body: "Reviewed aaaaaaa. No blocking items.",
		URL: shopPage + "#pullrequestreview-9100", SubmittedAt: r.clock.Now(), AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"}}
	r.threads.mu.Unlock()
	r.tick()
	r.tick()
	r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	r.wantNothingQueued()
}

// The look's verdict carries counts, kinds, links, short SHAs and clock
// times, never PR text.
func TestTheLooksVerdictCarriesNoPRText(t *testing.T) {
	const secret = "SENTINEL-PR-TEXT"
	r := newLookRig(t)
	th := r.colleagueThread(4322458360)
	th.Comments[0].Body = secret + " rename this"
	r.threads.set(7, th)
	r.tick()
	b, err := os.ReadFile(filepath.Join(r.layout.FactoryPRWork("example/shop", 7), fixOpenFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) {
		t.Errorf("the verdict holds PR text: %s", b)
	}
	var v fixwork.OpenVerdict
	if err := json.Unmarshal(b, &v); err != nil || v.Verdict == "" {
		t.Errorf("the verdict does not read: %s (%v)", b, err)
	}
}

// The factory's look judges the merge over the facts magnum read (FixLook's
// Merge), as the engine's look does: your approved PR, idle, whose merge
// GitHub marks BLOCKED is "merge is yours" only once magnum read at its head
// that you can merge past the block; without that read the verdict says
// GitHub blocks the merge.
func TestTheFactorysLookFollowsTheMergeJudge(t *testing.T) {
	for name, c := range map[string]struct {
		past *waits.MergePastFacts
		why  string
	}{
		"no merge-past read":    {nil, "nothing open at aaaaaaa · " + waits.BlockedWhy},
		"you can merge past it": {&waits.MergePastFacts{Head: headA, Can: true}, "nothing open at aaaaaaa · approved, merge is yours: " + waits.MergePastWhy},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLookRig(t)
			read := r.clock.Now().Add(-30 * time.Minute)
			r.edit(shopPR, func(l *FixLook) {
				l.PR.ReviewGate = &store.ReviewGate{Decision: "APPROVED"}
				l.Merge = waits.MergeFacts{MergeState: "BLOCKED", RulesReadAt: read,
					Rules:     &waits.RulesFacts{Approvals: 1},
					CI:        waits.RequiredCI{PassedAt: read},
					Approvals: []waits.Approval{{Login: "rev-ann", Commit: headA, At: read}}}
				if c.past != nil {
					p := *c.past
					p.At = read
					l.Merge.MergePast = &p
				}
			})
			r.tick()
			r.tick()
			r.wantOpen(fixwork.OpenIdle, c.why)
		})
	}
}

// Each verdict of the look that says something new is a span of the PR's
// work (registry.PRWorkSpans), with its words and head, from when the look
// decided it: a look that says the same again adds none, so what held the
// PR, and for how long, is one read.
func TestTheLooksVerdictsAreSpansOfThePRsWork(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	first := r.wantOpen(fixwork.OpenIdle, "nothing open at aaaaaaa")
	r.tick()
	r.clock.Add(time.Minute)
	r.threads.set(7, r.colleagueThread(4322458360))
	r.touch(shopPR)
	r.tick()
	second, _ := r.verdictOf(shopPR)
	if second.Verdict == first.Verdict && second.Why == first.Why {
		t.Fatalf("the colleague's thread left the verdict %+v: the test needs a new one", second)
	}
	spans, err := r.reg.PRWorkSpans(r.ctx, r.w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var looks []registry.PRWorkSpan
	for _, s := range spans {
		if s.Kind == registry.SpanLook {
			looks = append(looks, s)
		}
	}
	if len(looks) != 2 {
		t.Fatalf("the look's spans %+v, want one per verdict that said something new", looks)
	}
	for i, v := range []fixwork.OpenVerdict{first, second} {
		if s := looks[i]; s.State != v.Verdict || s.Why != v.Why || s.Head != v.Head || !s.At.Equal(v.At) {
			t.Errorf("span %d = %+v, want verdict %s %q at %s on %s", i, s, v.Verdict, v.Why, v.At, v.Head)
		}
	}
	if !looks[0].Until.Equal(second.At) || !looks[1].Until.IsZero() {
		t.Errorf("the spans end at %s and %s, want the second verdict's time and none", looks[0].Until, looks[1].Until)
	}
}

// A PR GitHub merged or closed ends the look's last span with an off span
// that says why, once: `magnum factory spans` never shows a merged PR's
// needs_you as lasting, and a look that begins again after a reopen with
// the same words starts a span of its own.
func TestALookThatStopsEndsItsLastSpan(t *testing.T) {
	r := newLookRig(t)
	call := "fix: fix run failed: the fixer wrote no report at /state/fx-fixer.md"
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention = store.PRNeedsAttention, new(call), attention.KindFix
	})
	r.look()
	r.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
	r.clock.Add(time.Minute)
	r.edit(shopPR, func(l *FixLook) { l.PR.GHState = store.GHMerged })
	r.look()
	r.look()
	r.clock.Add(time.Minute)
	r.edit(shopPR, func(l *FixLook) { l.PR.GHState = store.GHOpen })
	r.look()
	looks := r.lookSpans()
	if len(looks) != 3 || looks[1].State != fixwork.OpenOff || !strings.Contains(looks[1].Why, "GitHub merged or closed it") ||
		looks[0].Until.IsZero() || looks[2].State != fixwork.OpenNeedsYou {
		t.Fatalf("the look's spans %+v, want needs_you ended by one off span, then needs_you again", looks)
	}
}

// lookSpans are the shop PR's look spans, oldest first.
func (r *lookRig) lookSpans() []registry.PRWorkSpan {
	r.t.Helper()
	spans, err := r.reg.PRWorkSpans(r.ctx, r.w.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []registry.PRWorkSpan
	for _, s := range spans {
		if s.Kind == registry.SpanLook {
			out = append(out, s)
		}
	}
	return out
}

// A verdict a build before the spans wrote, which the look then says again
// unchanged (a hold that goes on across the upgrade), gets its span at the
// daemon's first look, once.
func TestAVerdictFromBeforeTheSpansGetsItsSpanAtTheFirstLook(t *testing.T) {
	old := newLookRig(t)
	old.look()
	b, err := os.ReadFile(old.e.openPath(old.w))
	if err != nil {
		t.Fatal(err)
	}
	r := newLookRig(t)
	if err := os.MkdirAll(filepath.Dir(r.e.openPath(r.w)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.e.openPath(r.w), b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.look()
	r.look()
	if looks := r.lookSpans(); len(looks) != 1 || looks[0].State != fixwork.OpenIdle {
		t.Fatalf("the look's spans %+v, want the unchanged verdict's one", looks)
	}
}
