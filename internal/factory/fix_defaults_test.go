package factory

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/evalrun"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
)

// The defaults a fixer takes on the author's calls (fix_defaults.go;
// DECISIONS "The fixer takes the safer option of an author's call and goes
// on, and a colleague's change request gets one answer and a new review
// request"): a default holds nothing, the loop lists it as information, a
// re-review that keeps it open gives the loop no work, and `magnum fix
// --decide` takes its thread once the loop ended.

// defaultThread is magnum's thread of a P2 author's call at
// app/models/offer.rb:42 whose safer option the fixer takes by default.
const defaultThread = 4302867001

// defaultP2 is magnum's comment there: its Fix ends with the author's call.
const defaultP2 = "**[P2] A blank coupon name is refused**\n\nThe form refuses a blank name.\n\n" +
	"**Fix**: option A keeps the base's refusal, option B stores blank names. This is the author's call."

// defaultEntry is the fixer's "## Defaults taken" entry of it, and
// defaultP1Entry the same call at P1.
const (
	defaultEntry   = "4302867001 P2 app/models/offer.rb:42: took option A, the base's refusal; the other option: option B stores blank names"
	defaultP1Entry = "4302867001 P1 app/models/offer.rb:42: took option A, refusing blank names with an error; the other option: option B"
)

// defaultOnGitHub is magnum's thread of the call at priority as GitHub
// shows it, started at at, with the fixer App's default reply a minute
// later (open: the fixer leaves a default's thread open).
func defaultOnGitHub(priority string, at time.Time) github.Thread {
	th := magnumsThread(defaultThread, "app/models/offer.rb", 42, at, false)
	th.Comments[0].Body = strings.Replace(defaultP2, "[P2]", "["+priority+"]", 1)
	return fixerSays(th, defaultThread+1, "Won't fix: default taken: kept the base's refusal. The other option stores blank names; to pick it, "+
		"run `magnum fix "+shopPage+" --decide 4302867001=\"option B\"`.\n\n"+postreview.FixReplyMarker, at.Add(time.Minute))
}

// withDefaults adds the "## Defaults taken" section to the report at path.
func withDefaults(t *testing.T, path string, entries ...string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := "none"
	if len(entries) > 0 {
		body = "- " + strings.Join(entries, "\n- ")
	}
	if err := os.WriteFile(path, append(b, []byte("## Defaults taken\n"+body+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
}

// defaultTurn starts the fixer's turn on the shop PR, whose report lists
// pushed (none: nothing) with needs under Needs you and defaults under
// Defaults taken, and ends its run; GitHub shows the push as the PR's head.
func (r *settleRig) defaultTurn(pushed []string, needs []string, defaults ...string) (registry.PRWork, string) {
	r.t.Helper()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, pushed, needs...)
	withDefaults(r.t, r.reportOf(run), defaults...)
	if len(pushed) > 0 {
		r.setPRHead(headB, nil)
	}
	r.rt.endFixer(run, store.RunEnded, "", false)
	return w, run
}

// A fixer that took the safer option of magnum's P2 call by default and
// left you rev-ann's product choice: the loop ends needing you on rev-ann's
// call alone, the default is no call of its (its record keeps it as a
// default, dated at the settle), and fix.defaults lists it with its link at
// the settle and at the end. Mutant: the default counted as a call (the
// entries read as Needs you): the attention asks to decide magnum's P2.
func TestADefaultTakenHoldsNothingBesideACall(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, decideRoot(), defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
	w, _ := r.defaultTurn(nil, []string{leftDecision}, defaultEntry)
	r.fixTick()
	l := r.loop(w.ID)
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || l.Attention == nil || !strings.Contains(l.Attention.Why, decideCall) {
		t.Fatalf("the loop is %s with attention %+v, want held on rev-ann's call", got.Phase, l.Attention)
	}
	if strings.Contains(l.Attention.Why, "app/models/offer.rb:42") || len(l.NeedsYou) != 1 {
		t.Fatalf("the end asks %q (needs %q): the default is no call", l.Attention.Why, l.NeedsYou)
	}
	if _, ok := l.Calls["4302867001"]; ok {
		t.Errorf("the loop's calls %v hold the default's thread", l.Calls)
	}
	if len(l.Defaults) != 1 || l.Defaults[0].Thread != defaultThread || l.Defaults[0].Priority != "P2" ||
		l.Defaults[0].URL != shopPage+"#discussion_r4302867001" || l.Defaults[0].At.IsZero() {
		t.Fatalf("the loop's defaults %+v, want magnum's P2 call", l.Defaults)
	}
	if evs := r.eventsWith("fix.defaults", "the fixer took the safer option of 1 call by default, which holds nothing: "); len(evs) != 1 ||
		!strings.Contains(evs[0].Text, "/example/shop/pull/7#discussion_r4302867001; ") {
		t.Errorf("fix.defaults at the settle %+v", r.events(0, "fix.defaults"))
	}
	if evs := r.eventsWith("fix.defaults", "the loop's end lists, as information, 1 default taken"); len(evs) != 1 || strings.Contains(evs[0].Text, "option") &&
		strings.Contains(evs[0].Text, "base's refusal") {
		t.Errorf("fix.defaults at the end %+v, want the default listed with its link, never the fixer's words", r.events(0, "fix.defaults"))
	}
}

// A fixer whose only call it took by default, with nothing pushed and
// nothing else left: the loop ends quietly, idle, with nothing raised.
// Mutant: today's end, the default read as a call (held, needing you).
func TestADefaultTakenAloneEndsTheLoopQuietly(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
	w, _ := r.defaultTurn(nil, nil, defaultEntry)
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want idle", got.Phase)
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Fatalf("fix.needs_you %+v: a default needs no word of yours", evs)
	}
	for _, a := range r.reqs.attentions(t) {
		if a.Raise {
			t.Fatalf("an attention was raised: %+v", a)
		}
	}
	if l := r.loop(w.ID); len(l.Defaults) != 1 || l.Attention != nil {
		t.Fatalf("the loop's record %+v, want the default and no attention", l)
	}
}

// An entry under Defaults taken that the settle cannot place as a call in
// a thread the fixer could take one in (a P2 of magnum's whose Fix is no
// author's call) holds as a Needs you entry does: nothing the fixer says
// takes a finding off your hands that was never a call.
func TestADefaultOnAFindingThatIsNoCallHoldsAsACall(t *testing.T) {
	r := newSettleRig(t)
	th := defaultOnGitHub("P2", t0.Add(-2*time.Hour))
	th.Comments[0].Body = "**[P2] A blank coupon name is refused**\n\n**Fix**: refuse it in the model."
	r.threads.set(7, th)
	w, _ := r.defaultTurn(nil, nil, defaultEntry)
	r.fixTick()
	l := r.loop(w.ID)
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld || len(l.Defaults) != 0 || len(l.NeedsYou) != 1 {
		t.Fatalf("the loop is %s with defaults %+v and needs %q, want the entry held as a call", got.Phase, l.Defaults, l.NeedsYou)
	}
}

// localDefault is a fixer's "## Defaults taken" entry of a finding of the
// factory's local review (F1, which a held turn handed it): no thread on
// GitHub carries the default, so the fixer's report alone says the other
// option. localDefaultWords name it as information.
const (
	localDefault = "F1 P2 app/models/offer.rb:19: took the cap before the discount in `Offer#apply` (1a2b3c4): the cap stays a " +
		"limit on its own; the other option: drop the cap. The local review has no GitHub thread, so no reply carries it."
	localDefaultWords = "1 default on a local finding: F1 P2 app/models/offer.rb:19 (it holds nothing; the fixer's report names the other option: "
)

// The bodies of a local round's finding: one whose Fix leaves the choice to
// the author (localCallBody, its apostrophe typographic, as a judge may
// write it), and one that names a change (localFixBody).
const (
	localCallBody = "The cap applies after the discount.\n\n**Fix**: (a) cap the total before the discount, or (b) drop the cap. " +
		"This is the author\u2019s call."
	localFixBody = "The cap applies after the discount.\n\n**Fix**: cap the total before the discount."
)

// findingRound is a blocking local round with one finding of severity sev at
// app/models/offer.rb:line whose body is body: the factory hands it to the
// fixer as F1 of review-1.json.
func findingRound(sev string, line int, body string) func(evalrun.LocalCase) evalrun.LocalResult {
	return func(c evalrun.LocalCase) evalrun.LocalResult {
		res := blockingRound(sev, line, store.VerdictNonBlocking)(c)
		res.Findings[0].Body = body
		return res
	}
}

// localDefaultCycle runs PR work's first cycle on shopPR through a local
// round with F1 (round, handed to the fixer's held turn), a clean round and
// the push turn of headC, whose report leaves needs under Needs you and
// lists defaults under Defaults taken; it returns the work and the push
// turn's run.
func localDefaultCycle(t *testing.T, round func(evalrun.LocalCase) evalrun.LocalResult, needs []string,
	defaults ...string) (*localFixRig, registry.PRWork, string) {
	t.Helper()
	r := newLocalFixRig(t, round, cleanRound)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.heldTurn(run, headB)
	_, run2 := r.turnOf(w.ID)
	r.heldTurn(run2, headC)
	_, run3 := r.turnOf(w.ID)
	r.report(run3, []string{headC[:7]}, needs...)
	withDefaults(t, r.reportOf(run3), defaults...)
	r.setPRHead(headC, nil)
	r.rt.endFixer(run3, store.RunEnded, "", false)
	r.fixTick()
	settled := r.work(w.ID)
	return r, settled, run3
}

// wantLocalDefault checks that loop l of PR work w recorded the default
// on F1 of the fixer's report of run, apart from the threads' defaults and
// out of the cycle's calls, and that fix.defaults named it with that report
// at the settle.
func (r *settleRig) wantLocalDefault(w registry.PRWork, l fixLoop, run string) {
	r.t.Helper()
	report := r.reportOf(run)
	if len(l.Defaults) != 0 || len(l.LocalDefaults) != 1 || slices.Contains(l.NeedsYou, localDefault) {
		r.t.Fatalf("the loop's defaults %+v, local defaults %+v and needs %q, want F1 alone, apart, no call", l.Defaults, l.LocalDefaults,
			l.NeedsYou)
	}
	if d := l.LocalDefaults[0]; d.ID != "F1" || d.Priority != "P2" || d.Place != "app/models/offer.rb:19" || d.Report != report || d.At.IsZero() {
		r.t.Fatalf("the loop's local default %+v, want F1 P2 app/models/offer.rb:19 of %s, dated", d, report)
	}
	if evs := r.eventsWith("fix.defaults", workKey(w)+": "+localDefaultWords+report+")"); len(evs) != 1 {
		r.t.Errorf("fix.defaults at the settle %+v, want F1 named with the report", r.events(0, "fix.defaults"))
	}
}

// wantLocalDefaultHolds checks that the default on F1 of loop l of PR work w
// holds as your call, as an unplaced thread default does, and that
// fix.defaults says why (why).
func (r *settleRig) wantLocalDefaultHolds(w registry.PRWork, l fixLoop, why string) {
	r.t.Helper()
	if len(l.LocalDefaults) != 0 || !slices.Contains(l.NeedsYou, localDefault) {
		r.t.Fatalf("the loop's local defaults %+v and needs %q, want F1 held as a call", l.LocalDefaults, l.NeedsYou)
	}
	want := workKey(w) + ": the default on local finding F1 P2 app/models/offer.rb:19 holds as your call: " + why
	if evs := r.eventsWith("fix.defaults", want); len(evs) != 1 {
		r.t.Errorf("fix.defaults %+v, want %q", r.events(0, "fix.defaults"), want)
	}
}

// A fixer that took the safer option of a local review's finding by
// default (F1, which the cycle's first local round handed it: an author's
// call at its place and priority, no GitHub thread), then pushed: the
// default holds nothing (the operator's decision of 2026-12-09), and once
// magnum's re-review finds nothing the loop ends idle with nothing raised,
// no fix.needs_you and no alert; the settle's and the end's words name it
// with the fixer's report, so you can reverse it. Mutant: the settle
// before, which kept it as a Needs you entry the loop ended held on ("1
// finding needs your call (local finding F1 P2 app/models/offer.rb:19)").
func TestADefaultOnALocalFindingHoldsNothing(t *testing.T) {
	r, w, run := localDefaultCycle(t, findingRound("P2", 19, localCallBody), nil, localDefault)
	r.wantLocalDefault(w, r.loop(w.ID), run)
	r.reReviewed(w, headC)
	l := r.loop(w.ID)
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle || len(l.NeedsYou) != 0 || l.Attention != nil {
		t.Fatalf("the loop is %s with needs %q and attention %+v, want idle: a default on a local finding holds nothing", got.Phase,
			l.NeedsYou, l.Attention)
	}
	if evs := r.events(0, "fix.needs_you"); len(evs) != 0 {
		t.Fatalf("fix.needs_you %+v: a default on a local finding needs no word of yours", evs)
	}
	for _, a := range r.reqs.attentions(t) {
		if a.Raise {
			t.Fatalf("an attention was raised: %+v", a)
		}
	}
	if alerts := r.alertsOf(w); len(alerts) != 0 {
		t.Fatalf("alerts %+v, want none", alerts)
	}
	if evs := r.eventsWith("fix.defaults", "the loop's end lists, as information, "+localDefaultWords+r.reportOf(run)+")"); len(evs) != 1 {
		t.Errorf("fix.defaults at the end %+v, want F1 named with the report", r.events(0, "fix.defaults"))
	}
}

// The same default beside rev-ann's product choice: the cycle's calls are
// rev-ann's alone, and the loop's words still name F1 as information.
// Mutant: F1 kept as a call beside rev-ann's (2 findings need your call).
func TestADefaultOnALocalFindingIsNoCallBesideACall(t *testing.T) {
	r, w, run := localDefaultCycle(t, findingRound("P2", 19, localCallBody), []string{leftDecision}, localDefault)
	l := r.loop(w.ID)
	if !slices.Equal(l.NeedsYou, []string{leftDecision}) {
		t.Fatalf("the cycle's calls %q, want rev-ann's alone", l.NeedsYou)
	}
	r.wantLocalDefault(w, l, run)
}

// The local round's judge may say the author's call in lower case inside
// its Fix, before the options, as one did on 2026-12-10 ("Users see a
// different result with each option, so this is the author's call.", then
// both options): the finding still leaves the choice to the author, so the
// default the fixer took on it holds nothing. Mutant: the sentence read in
// its capitalized form alone, which held F1 as your call ("F1 of
// review-1.json is no author's call") and the PR in needs attention.
func TestADefaultOnALocalFindingWhoseFixSaysTheAuthorsCallInLowerCaseHoldsNothing(t *testing.T) {
	body := "The cap applies after the discount.\n\n**Fix**\n\nUsers see a different total with each option, so this is the " +
		"author's call.\n\n- Cap the total before the discount.\n- Drop the cap."
	r, w, run := localDefaultCycle(t, findingRound("P2", 19, body), nil, localDefault)
	r.wantLocalDefault(w, r.loop(w.ID), run)
}

// A default on a local finding holds nothing only where the factory proves
// it, as a thread's default holds nothing only where magnum's comment is an
// author's call (defaultPlaced; DECISIONS 2026-11-08: a person's decision
// never closes on the fixer's word alone): F1 must be a finding of a round
// the cycle handed the fixer, at the entry's place and priority, whose body
// leaves the choice to the author. Any other entry holds as your call, and
// fix.defaults says why. Mutants: the fixer's word alone (each case holds
// nothing), the id alone (the place and priority cases hold nothing), no
// check of the body (the fix case holds nothing).
func TestADefaultOnALocalFindingTheFactoryCannotProveHolds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		round func(evalrun.LocalCase) evalrun.LocalResult
		entry string
		why   string
	}{
		{"no author's call", findingRound("P2", 19, localFixBody), localDefault, "F1 of review-1.json is no author's call"},
		{"another place", findingRound("P2", 42, localCallBody), localDefault, "F1 of review-1.json is P2 app/models/offer.rb:42"},
		{"another priority", findingRound("P1", 19, localCallBody), localDefault, "F1 of review-1.json is P1 app/models/offer.rb:19"},
		{"an id no round handed", findingRound("P2", 19, localCallBody), strings.Replace(localDefault, "F1 ", "F2 ", 1),
			"no local round of this cycle handed F2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, w, _ := localDefaultCycle(t, tc.round, nil, tc.entry)
			l := r.loop(w.ID)
			if tc.entry != localDefault { // F2: its own words
				if len(l.LocalDefaults) != 0 || !slices.Contains(l.NeedsYou, tc.entry) {
					t.Fatalf("the loop's local defaults %+v and needs %q, want F2 held as a call", l.LocalDefaults, l.NeedsYou)
				}
				want := workKey(w) + ": the default on local finding F2 P2 app/models/offer.rb:19 holds as your call: " + tc.why
				if evs := r.eventsWith("fix.defaults", want); len(evs) != 1 {
					t.Errorf("fix.defaults %+v, want %q", r.events(0, "fix.defaults"), want)
				}
				return
			}
			r.wantLocalDefaultHolds(w, l, tc.why)
		})
	}
}

// A cycle whose local review handed its fixer nothing (no local round ran:
// the review is off) proves no default on a local finding: the entry holds
// as your call, and fix.defaults says why. Mutant: the fixer's word alone.
func TestADefaultOnALocalFindingNoRoundHandedHolds(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.defaultTurn(nil, nil, localDefault)
	r.fixTick()
	r.wantLocalDefaultHolds(w, r.loop(w.ID), "this cycle's local review handed the fixer no finding")
}

// rebutsDefault has magnum's re-review say in the default's thread, now,
// that the finding stays open (its judge's rebuttal of the decline).
func (r *settleRig) rebutsDefault() {
	r.t.Helper()
	r.threads.mu.Lock()
	defer r.threads.mu.Unlock()
	for i, th := range r.threads.threads[7] {
		if th.Comments[0].ID == defaultThread {
			r.threads.threads[7][i].Comments = append(slices.Clone(th.Comments), github.ThreadComment{ID: defaultThread + 2, AuthorLogin: "talkable",
				AuthorType: "Bot", Body: "The refusal drops paying orders, so this stays open.\n\n<!-- magnum:reply run=r-rereview kind=rebuttal -->",
				URL: shopPage + "#discussion_r4302867003", CreatedAt: r.clock.Now().Add(time.Minute)})
		}
	}
}

// reReviewKeeps makes magnum's re-review of headB, review reviewID, post
// counts as new and keep open open as earlier findings (by priority), with
// event, as the posted round's (the round's end names reviewID).
func (r *settleRig) reReviewKeeps(ref fixwork.FixRef, reviewID int64, event string, counts, open [4]int) {
	r.t.Helper()
	r.fixes.mu.Lock()
	fp := r.fixes.prs[shopPR]
	fp.Head, fp.HasReview = headB, true
	o := open
	fp.Review = store.ReviewSummary{RunID: "r-rereview-bbbb", ReviewID: reviewID, SHA: headB, URL: shopPage + "#pullrequestreview-" + itoa(reviewID),
		Counts: counts, Open: open[0] + open[1] + open[2] + open[3], OpenCounts: &o, Event: event, At: r.clock.Now()}
	r.fixes.prs[shopPR] = fp
	r.fixes.mu.Unlock()
	r.fixes.endReReview(ref, "posted", "")
	r.fixes.mu.Lock()
	r.fixes.rereviews[ref].end.ReviewURL = shopPage + "#pullrequestreview-7002"
	r.fixes.mu.Unlock()
}

// reviewSays has GitHub list review id on the shop PR, posted by login
// (talkable: magnum's App, the PR's identity) with body, as the loop end's
// read of the PR's reviews finds it.
func (r *settleRig) reviewSays(id int64, login, body string) {
	r.t.Helper()
	typ := "User"
	if login == "talkable" {
		typ = "Bot"
	}
	r.threads.mu.Lock()
	defer r.threads.mu.Unlock()
	r.threads.reviews[7] = append(r.threads.reviews[7], github.Review{DatabaseID: id, State: "COMMENTED", Body: body,
		URL: shopPage + "#pullrequestreview-" + itoa(id), SubmittedAt: r.clock.Now(), CommitOid: headB, AuthorLogin: login, AuthorType: typ})
}

// reReviewBody is magnum's re-review body of headB with lines under its
// verdict line (the review skill's section 6) and the run's marker.
func reReviewBody(lines ...string) string {
	return "**Re-review aaaaaaa → bbbbbbb:** Fix 1 problem before merging.\n\n" + strings.Join(lines, "\n") +
		"\n\n<!-- magnum:run=r-rereview-bbbb head=bbbbbbb -->"
}

// The lines of magnum's re-review body: the default's finding still open
// despite the fixer's new reply or commit, with a link to its thread
// (keptOpenLine), another earlier P2 still open despite a new commit, with
// a link to its own thread (otherOpenLine), and an unchanged earlier
// finding, only counted, with a link to the previous review
// (unchangedLine).
const (
	keptOpenLine  = "- [P2] A blank coupon name is refused (" + shopPage + "#discussion_r4302867001): still open, blank names still reach checkout."
	otherOpenLine = "- [P2] Totals skip tax (" + shopPage + "#discussion_r4302867101): still open, the fix misses refunds."
	unchangedLine = "1 earlier problem is still open: " + shopPage + "#pullrequestreview-7001"
)

// A cycle whose fixer pushed a fix and took magnum's P2 call by default:
// magnum's re-review keeps that P2 open (its rebuttal in the thread) and
// finds nothing else. The loop ends with no other cycle, saying it keeps
// open only the default, which it lists as information (FA3). Mutants: the
// open default counted as work (cycle 2 queued). A review that is not the
// posted round's cannot be matched to the default (FR1): the loop ends
// needing you, counting nothing out and starting no cycle (mutant: the
// default counted out by its priority, the review's id not checked). A
// default the review honoured (no word of magnum's after it), whose
// thread its body does not name while it keeps another earlier P2 open,
// is no default it keeps open: the loop runs its next cycle for that P2
// (mutant: every default counted out by its priority alone, which ends
// the loop on real work).
func TestARereviewThatKeepsOnlyADefaultOpenEndsTheLoop(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reviewID int64
		rebuts   bool
		body     string
		want     string // "done", "next" or "needs you"
	}{
		{name: "the posted round's review", reviewID: 7002, rebuts: true, want: "done"},
		{name: "another review than the posted round's", reviewID: 7003, rebuts: true, want: "needs you"},
		{name: "a default the review honoured", reviewID: 7002, body: reReviewBody("Now answered: the blank coupon name keeps the base's refusal.",
			otherOpenLine), want: "next"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
			w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
			ref := r.inReview(w)
			if tc.rebuts {
				r.rebutsDefault()
			}
			if tc.body != "" {
				r.reviewSays(tc.reviewID, "talkable", tc.body)
			}
			r.reReviewKeeps(ref, tc.reviewID, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
			r.fixTick()
			got := r.work(w.ID)
			switch tc.want {
			case "next":
				if got.Cycle != 2 {
					t.Fatalf("the loop is %s at cycle %d, want cycle 2: the P2 it keeps open is another finding", got.Phase, got.Cycle)
				}
				return
			case "needs you":
				evs := r.eventsWith("fix.needs_you", "could not be matched to the default taken")
				if got.Cycle != 1 || got.Phase != registry.PRWorkHeld || len(evs) != 1 {
					t.Fatalf("the loop is %s at cycle %d (needs you %+v), want it held at cycle 1 on the review it cannot match", got.Phase, got.Cycle,
						r.events(0, "fix.needs_you"))
				}
				return
			}
			if got.Cycle != 1 || got.Phase != registry.PRWorkIdle {
				t.Fatalf("the loop is %s at cycle %d, want it ended after cycle 1", got.Phase, got.Cycle)
			}
			if evs := r.eventsWith("fix.done", "keeps open only 1 finding whose safer option the fixer took by default"); len(evs) != 1 {
				t.Fatalf("fix.done %+v", r.events(0, "fix.done"))
			}
			if evs := r.eventsWith("fix.defaults", "the loop's end lists, as information, 1 default taken"); len(evs) != 1 {
				t.Errorf("fix.defaults %+v", r.events(0, "fix.defaults"))
			}
		})
	}
}

// A default the fixer built with a commit ("Fixed in <sha7>: … Default
// taken: …"), which magnum's re-review does not accept: its review skill
// lists the finding "still open despite a new reply or commit" in the
// review's body, with a link to its thread, and posts no reply in the
// thread (its rebuttal is for a decline it does not honour). The review's
// only open finding is that default. FA3: a defaulted finding the
// re-review keeps open is no work for next and no cycle of its own: the
// loop ends after cycle 1 and lists the default (the reviewer's probe on
// 12e2d137, with the body it names on GitHub). Mutant: today's
// rebuttal-only rule (cycle 2 queued).
func TestADefaultBuiltWithACommitThatTheReReviewKeepsOpenInItsBodyEndsTheLoop(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-2 * time.Hour)
	th := magnumsThread(defaultThread, "app/models/offer.rb", 42, at, false)
	th.Comments[0].Body = defaultP2
	th = fixerSays(th, defaultThread+1, "Fixed in "+headB[:7]+": refused blank names with a clear error. Default taken: option A, the base's "+
		"refusal; the other option stores blank names; to pick it, run `magnum fix "+shopPage+" --decide 4302867001=\"option B\"`.\n\n"+
		postreview.FixReplyMarker, at.Add(time.Minute))
	r.threads.set(7, []github.Thread{th}...)
	w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
	ref := r.inReview(w)
	// magnum's re-review keeps the P2 open in its body ("still open despite a new reply or commit"): no reply in its thread
	r.reviewSays(7002, "talkable", reReviewBody(keptOpenLine))
	r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
	r.fixTick()
	got := r.work(w.ID)
	if got.Cycle != 1 || got.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s at cycle %d: the re-review keeps open only the default the fixer built, which is no work (FA3); "+
			"want the loop ended after cycle 1, listing the default", got.Phase, got.Cycle)
	}
	if evs := r.eventsWith("fix.done", "keeps open only 1 finding whose safer option the fixer took by default"); len(evs) != 1 {
		t.Fatalf("fix.done %+v", r.events(0, "fix.done"))
	}
	if evs := r.eventsWith("fix.defaults", "the loop's end lists, as information, 1 default taken"); len(evs) != 1 ||
		!strings.Contains(evs[0].Text, "#discussion_r4302867001") {
		t.Errorf("fix.defaults %+v, want the default listed with its link", r.events(0, "fix.defaults"))
	}
}

// magnum's re-review body links the default's thread (still open despite
// the fixer's reply) and only counts an unchanged earlier P2, with a link
// to its previous review (FR2): the default is counted out of the two P2s
// it keeps open, and the unchanged one stays real work, never counted out.
// Below the cap the loop runs its next cycle for it; at the cap it ends
// capped on that one finding. Mutants: the default not counted out
// (today's rebuttal-only rule: "2 earlier findings" at the cap); the
// unchanged finding counted out too (the loop ends as done below the cap).
func TestABodyThatLinksADefaultAndCountsAnUnchangedFindingCountsOutTheDefaultAlone(t *testing.T) {
	for _, tc := range []struct {
		name string
		cap  int
	}{{"below the cap", 2}, {"at the cap", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
			w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", tc.cap) }); err != nil {
				t.Fatal(err)
			}
			ref := r.inReview(w)
			r.reviewSays(7002, "talkable", reReviewBody(keptOpenLine, unchangedLine))
			r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 2, 0})
			r.fixTick()
			got := r.work(w.ID)
			if tc.cap > 1 {
				if got.Cycle != 2 {
					t.Fatalf("the loop is %s at cycle %d, want cycle 2 for the unchanged P2", got.Phase, got.Cycle)
				}
				return
			}
			if evs := r.eventsWith("fix.capped", "1 earlier finding still open"); got.Phase != registry.PRWorkHeld || len(evs) != 1 {
				t.Fatalf("the loop is %s (capped %+v), want it capped on the 1 earlier finding beside the default", got.Phase,
					r.events(0, "fix.capped"))
			}
		})
	}
}

// A review whose ties to the defaults cannot be read (FR1): its reviews do
// not read on GitHub, it has no body, or GitHub lists it as no login's of
// magnum's. The loop guesses neither way: it counts out no default and
// starts no cycle on the P2 the review keeps open at the default's
// priority, and ends needing you, naming the open count and the default
// and saying that magnum's review could not be matched to it; at the cap it
// ends capped, the cap's words first, then the same words. Mutants: the
// default counted out by its priority (the loop ends as done); the cycle
// started (cycle 2 queued); the cap's end not taken at the cap (needs you
// in place of capped).
func TestAReviewWhoseTiesToTheDefaultsCannotBeReadEndsTheLoopNeedingYou(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		edit      func(r *settleRig)
		atCap     bool
	}{
		{name: "its reviews do not read", why: "the PR's reviews could not be read on GitHub (a failed read)", edit: func(r *settleRig) {
			r.reviewSays(7002, "talkable", reReviewBody(keptOpenLine))
			r.threads.mu.Lock()
			r.threads.err, r.threads.errOn = errors.New("connection reset"), "reviews"
			r.threads.mu.Unlock()
		}},
		{name: "no body", why: "review 7002 has no body", edit: func(r *settleRig) { r.reviewSays(7002, "talkable", "") }},
		{name: "another login's review", why: "review 7002 was not posted by one of magnum's logins", edit: func(r *settleRig) {
			r.reviewSays(7002, "rev-ann", reReviewBody(keptOpenLine))
		}},
		{name: "no body, at the cap", why: "review 7002 has no body", edit: func(r *settleRig) { r.reviewSays(7002, "talkable", "") }, atCap: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
			w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
			if tc.atCap {
				if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", 1) }); err != nil {
					t.Fatal(err)
				}
			}
			ref := r.inReview(w)
			tc.edit(r)
			r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
			r.fixTick()
			got := r.work(w.ID)
			if got.Cycle != 1 || got.Phase != registry.PRWorkHeld {
				t.Fatalf("the loop is %s at cycle %d, want it held at cycle 1: the ties cannot be read", got.Phase, got.Cycle)
			}
			kind, lead := "fix.needs_you", "fix: magnum's re-review of bbbbbbb "
			if tc.atCap {
				kind, lead = "fix.capped", "1 fix cycle, 1 earlier finding still open: "
			}
			evs := r.eventsWith(kind, "keeps 1 earlier finding open at the priority of 1 default taken ("+shopShown+
				"#discussion_r4302867001), and magnum's review could not be matched to the default taken ("+tc.why+")")
			if len(evs) != 1 || !strings.Contains(evs[0].Text, lead) {
				t.Fatalf("%s %+v, want %q, then the open count, the default and why", kind, r.events(0, kind), lead)
			}
			if evs := r.events(0, "fix.done"); len(evs) != 0 {
				t.Errorf("fix.done %+v: the default was counted out", evs)
			}
			if l := r.loop(w.ID); l.heldOnCalls() { // heartbeat.go and fix_open_left.go act on a hold on the calls alone
				t.Errorf("the unmatched defaults' end is recorded as a hold on the calls alone: %+v", l.Attention)
			}
		})
	}
}

// magnum's rebuttal in the default's thread that came before the default
// (an earlier round's rebuttal of the original finding, the fixer's
// default reply never landing) does not keep the default open: the
// rebuttal must come after it. The review's body counts the P2 as
// unchanged, naming no thread: the loop runs its next cycle for it.
// Mutant: the rebuttal's time not compared (the default counted out, the
// loop ended as done).
func TestARebuttalBeforeTheDefaultKeepsNoDefaultOpen(t *testing.T) {
	r := newSettleRig(t)
	at := t0.Add(-2 * time.Hour)
	th := magnumsThread(defaultThread, "app/models/offer.rb", 42, at, false, "Won't fix: blank names are rare.")
	th.Comments[0].Body = defaultP2
	th.Comments = append(th.Comments, github.ThreadComment{ID: defaultThread + 2, AuthorLogin: "talkable", AuthorType: "Bot",
		Body: "The refusal drops paying orders, so this stays open.\n\n<!-- magnum:reply run=r-review kind=rebuttal -->",
		URL:  shopPage + "#discussion_r4302867003", CreatedAt: at.Add(10 * time.Minute)})
	r.threads.set(7, th)
	w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
	ref := r.inReview(w)
	r.reviewSays(7002, "talkable", reReviewBody(unchangedLine))
	r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 2 {
		t.Fatalf("the loop is %s at cycle %d, want cycle 2: a rebuttal before the default keeps no default open", got.Phase, got.Cycle)
	}
}

// magnum's re-review requests changes only for a P1 whose safer option the
// fixer took by default (refusing the rare case with a clear message), which
// it keeps open: no next cycle, and the loop ends as above (FA11). Mutant:
// the event read alone (cycle 2 queued).
func TestAChangeRequestForADefaultAloneStartsNoCycle(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, defaultOnGitHub("P1", t0.Add(-2*time.Hour)))
	w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultP1Entry)
	ref := r.inReview(w)
	r.rebutsDefault()
	r.reReviewKeeps(ref, 7002, "REQUEST_CHANGES", [4]int{}, [4]int{0, 1, 0, 0})
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 1 || got.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s at cycle %d, want it ended with no next cycle", got.Phase, got.Cycle)
	}
}

// While the loop runs (here in magnum's re-review of its push), `magnum fix
// --decide` on the thread of a default it took is refused with nothing
// posted, as on a thread it holds: a fixer at work would take your reply for
// its own word. After the loop's end (a clean re-review: magnum found
// nothing), the decide takes the thread, posts your choice and queues a
// fix, whose fixer gets it as your decision (FA13). Mutants: no refusal
// (your reply posted while the loop runs); a decide on a review that found
// nothing refused as before (no choice of yours on a default ever built).
func TestDecideOnADefaultWaitsForTheLoopsEndAndThenTakesIt(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
	w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
	ref := r.inReview(w)
	q := r.decideAsk(false, nil, FixDecision{Thread: defaultThread, Reply: "Take option B."})
	if q.State != registry.RequestFailed || !strings.Contains(q.Result, "took the safer option of thread 4302867001 by default: wait for "+
		"the loop's end") || !strings.Contains(q.Result, "nothing was posted") {
		t.Fatalf("the decide while the loop runs: %s %q, want it refused", q.State, q.Result)
	}
	if posts := r.replies.postsOf(); len(posts) != 0 {
		t.Fatalf("posts %+v while the loop runs", posts)
	}
	r.reReviewKeeps(ref, 7002, "APPROVE", [4]int{}, [4]int{})
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want it ended", got.Phase)
	}
	r.clock.Add(10 * time.Minute)
	q = r.decideAsk(false, nil, FixDecision{Thread: defaultThread, Reply: "Take option B."})
	if q.State != registry.RequestDone || !strings.Contains(q.Result, "replied in 1 thread as zhuravel") {
		t.Fatalf("the decide after the loop's end: %s %q, want your reply posted and a fix queued", q.State, q.Result)
	}
	r.fixTick()
	if x := r.externalOf(w.ID); len(x.Decisions) != 1 || x.Decisions[0].CommentID != defaultThread {
		t.Fatalf("decisions %+v, want your choice on the default", x.Decisions)
	}
}

// magnum's re-review posts a reversal of the cycle's local fix and keeps a
// default the loop's fixer took open, and nothing else (FA11): the loop
// ends needing you on the reversal alone, in its words and with its call,
// and lists the default as information; the default is no call of the
// end's. Mutant: the default counted as work beside the reversal
// (continueBeside's found with it): the loop goes on to a cycle.
func TestAReversalAndADefaultAloneEndTheLoopOnTheReversal(t *testing.T) {
	r, w := aCycleOfTwoRounds(t)
	l := r.loop(w.ID)
	l.Defaults = []fixwork.DefaultCall{{Thread: defaultThread, URL: shopPage + "#discussion_r4302867001", Priority: "P1",
		Place: "app/models/offer.rb:42", At: r.clock.Now()}}
	if err := r.e.writeLoop(r.work(w.ID), l); err != nil {
		t.Fatal(err)
	}
	r.threads.mu.Lock()
	r.threads.threads[7] = append(r.threads.threads[7], defaultOnGitHub("P1", t0.Add(-2*time.Hour)))
	r.threads.mu.Unlock()
	r.rebutsDefault()
	r.postedOn(w, headC, 7001, reversed)
	r.fixes.mu.Lock()
	fp := r.fixes.prs[shopPR]
	open := [4]int{0, 1, 0, 0}
	fp.Review.OpenCounts, fp.Review.Open = &open, 1
	r.fixes.prs[shopPR] = fp
	r.fixes.rereviews[fixwork.FixRef{Work: w.ID, Cycle: w.Cycle, Head: headC}].end.ReviewURL = shopPage + "#pullrequestreview-7001"
	r.fixes.mu.Unlock()
	r.fixTick()
	got := r.work(w.ID)
	evs := r.eventsWith("fix.needs_you", "oscillation")
	if got.Phase != registry.PRWorkHeld || got.Cycle != 1 || len(evs) != 1 || !strings.Contains(evs[0].Text, "P2 app/models/offer.rb:43") {
		t.Fatalf("the loop is %s at cycle %d, needs you %+v; want held at cycle 1 in the reversal's words", got.Phase, got.Cycle,
			r.events(0, "fix.needs_you"))
	}
	if strings.Contains(evs[0].Text, "offer.rb:42") {
		t.Errorf("the end asks %q: the default is no call", evs[0].Text)
	}
	if evs := r.eventsWith("fix.defaults", "the loop's end lists, as information, 1 default taken"); len(evs) != 1 ||
		!strings.Contains(evs[0].Text, "#discussion_r4302867001") {
		t.Errorf("fix.defaults %+v, want the default listed with its link", r.events(0, "fix.defaults"))
	}
}

// magnum's re-review reads a default's reply by its first words, as it
// reads any of the fixer's (pipeline.ClassifyReply, the threads file's
// class): one that kept today's behavior is a won't fix, the author's
// side's reasoned decline, which the judge honours unless it proves the
// reason wrong; one that changed the code is a fix, which it checks. Neither
// the judge's prompt nor postreview needs a word of its own for it.
func TestTheReReviewReadsADefaultsReplyAsTheAuthorsSideAnswer(t *testing.T) {
	for body, want := range map[string]string{
		"Won't fix: default taken: kept the base's behavior, which rejects a blank coupon name with its error message. The other option " +
			"accepts blank names and stores them; to pick it, run `magnum fix " + shopPage + " --decide 4100000001=\"accept blank names\"`.": pipeline.ReplyWontFix,
		"Fixed in 1a2b3c4: a blank coupon name is refused with a clear error, `bundle exec rspec spec/models/coupon_spec.rb` passed " +
			"(3 examples, 0 failures). Default taken: refuse the rare case; the other option stores blank names.": pipeline.ReplyFixed,
	} {
		if got := pipeline.ClassifyReply(body + "\n\n" + postreview.FixReplyMarker); got != want {
			t.Errorf("ClassifyReply(%.40q…) = %q, want %q", body, got, want)
		}
	}
}

// magnum's re-review honours the default the fixer took (its body lists the
// default's thread under "Answered:", with a link, as real re-review bodies
// do), and keeps one other earlier P2 open (unchanged: only counted). The
// review's one open P2 is that other finding, real work: the loop runs its
// next cycle for it. A default linked anywhere in the body is not kept open
// by that alone: counting it out here hides the other P2 (the reviewer's
// probe on 00a59d72, R2-1). Mutant: every link counted as kept open (the
// loop ends idle at cycle 1).
func TestADefaultTheReReviewAnswersIsNotCountedOutOfAnotherOpenFinding(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
	w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
	ref := r.inReview(w)
	answered := "Answered:\n- [P2] A blank coupon name is refused (" + shopPage + "#discussion_r4302867001): the default the fixer took, " +
		"the base's refusal, is honoured."
	r.reviewSays(7002, "talkable", reReviewBody(answered, unchangedLine))
	r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 2 {
		t.Fatalf("the loop is %s at cycle %d: the review keeps one other P2 open, real work; want cycle 2, not the default "+
			"counted out of it", got.Phase, got.Cycle)
	}
}

// magnum's re-review lists the default the fixer built with a commit as
// fixed, on a line of its own with a link to its thread, and keeps one
// other earlier P2 open (unchanged: only counted): the default is not
// counted out of that P2, and the loop runs its next cycle for it. Mutant:
// every link counted as kept open (the loop ends idle at cycle 1).
func TestADefaultTheReReviewCallsFixedIsNotCountedOutOfAnotherOpenFinding(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
	w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
	ref := r.inReview(w)
	r.reviewSays(7002, "talkable", reReviewBody(defaultItem("fixed in bbbbbbb, a blank name gets a clear error."), unchangedLine))
	r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 2 {
		t.Fatalf("the loop is %s at cycle %d: the review calls the default fixed and keeps one other P2 open; want cycle 2", got.Phase,
			got.Cycle)
	}
}

// defaultItem is the list item of magnum's re-review body that links the
// default's thread, with why after the link.
func defaultItem(why string) string {
	return "- [P2] A blank coupon name is refused (" + shopPage + "#discussion_r4302867001): " + why
}

// magnum's re-review body keeps the default open in the forms its skill and
// real bodies use: a line of its own that says it is still open (or
// remains open), or a heading over a list that says so ("Earlier problems
// remain open:"; "No new problems. These earlier problems are still
// open:", whose first sentence says nothing of the earlier ones). Its one
// open P2 is the default, counted out: the loop ends after cycle 1, keeping
// open only the default. Mutant: the still-open words not read (each ends
// needing you, the default's words told as nothing).
func TestTheReReviewsStillOpenWordsKeepADefaultOpen(t *testing.T) {
	for name, body := range map[string]string{
		"a line that says still open":   reReviewBody(keptOpenLine),
		"a line that says remains open": reReviewBody(defaultItem("remains open: blank names still reach checkout.")),
		"a heading that says remain open over a list": reReviewBody("Earlier problems remain open:\n" +
			defaultItem("the base's refusal drops paying orders.")),
		"a heading whose second sentence says still open": "**Re-review aaaaaaa → bbbbbbb:** Fix 1 problem before merging.\n\n" +
			"No new problems. These earlier problems are still open:\n" + defaultItem("the base's refusal drops paying orders."),
	} {
		t.Run(name, func(t *testing.T) {
			r := newSettleRig(t)
			r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
			w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
			ref := r.inReview(w)
			r.reviewSays(7002, "talkable", body)
			r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
			r.fixTick()
			if got := r.work(w.ID); got.Cycle != 1 || got.Phase != registry.PRWorkIdle {
				t.Fatalf("the loop is %s at cycle %d (needs you %+v), want it ended after cycle 1: the body keeps only the default open",
					got.Phase, got.Cycle, r.events(0, "fix.needs_you"))
			}
			if evs := r.eventsWith("fix.done", "keeps open only 1 finding whose safer option the fixer took by default"); len(evs) != 1 {
				t.Fatalf("fix.done %+v", r.events(0, "fix.done"))
			}
		})
	}
}

// What magnum's re-review body says of each thread it links (threadsSaid):
// the fixed still-open words and those of another outcome, matched
// case-insensitively, each sentence apart; a heading reaches the list
// items right under it, up to a blank line or a line that is no list item
// (FB1); a negation or a mix cannot be told (FB2), nor a thread linked on
// two lines (FB3), nor a link no word tells, nor a thread a still-open line
// links beside another (the review of f9bb87f3, P3-1: it may say one of
// them open and only cite the other), unless a list gives each its own
// item.
func TestTheWordsAroundALinkInAReReviewBody(t *testing.T) {
	l1, l2 := " ("+shopPage+"#discussion_r1)", " ("+shopPage+"#discussion_r2)"
	for body, want := range map[string]map[int64]said{
		"Answered:\n- [P2] x" + l1 + ": the base's refusal.":                                              {1: saidOther},
		"Answered:\n\n- [P2] x" + l1 + ": the base's refusal.":                                            {1: saidMixed},
		"Answered:\n- [P2] y" + l2 + "\nEarlier problems remain open:\n- [P2] x" + l1 + ": drops orders.": {1: saidOpen, 2: saidOther},
		"Answered:\n- [P2] y" + l2 + "\n  the base refuses it\n- [P2] x" + l1:                             {1: saidMixed, 2: saidOther},
		"- [P2] x" + l1 + ": no longer open.":                                                             {1: saidMixed},
		"- [P2] x" + l1 + ": not still open.":                                                             {1: saidMixed},
		"- [P2] x" + l1 + ": isn't still open.":                                                           {1: saidMixed},
		"Earlier problems remain open:\n- [P2] x" + l1 + ": now fixed.":                                   {1: saidMixed},
		"- [P2] x" + l1 + ": Fixed in bbbbbbb.":                                                           {1: saidOther},
		"- [P2] x" + l1 + ": not fixed.":                                                                  {1: saidMixed},
		"- [P2] x" + l1 + ": **Still open**: the API path takes blank names.":                             {1: saidOpen},
		"- [P2] x" + l1 + ": still open. The fix does not cover the API.":                                 {1: saidOpen},
		"- [P2] x" + l1 + ": still open, the fix does not cover the API.":                                 {1: saidMixed},
		"- [P2] x" + l1 + ": still-open.":                                                                 {1: saidMixed},
		"1. [P2] x" + l1 + ": still open.":                                                                {1: saidOpen},
		"- [P2] x" + l1 + ": still open.\n- [P2] x again" + l1 + ": still open.":                          {1: saidMixed},
		"- [P2] x" + l1 + " and y" + l2 + ": still open.":                                                 {1: saidMixed, 2: saidMixed},
		"- [P2] x" + l1 + ": still open; see also" + l2:                                                   {1: saidMixed, 2: saidMixed},
		"Earlier problems remain open:\n- [P2] x" + l1 + ", as in" + l2:                                   {1: saidMixed, 2: saidMixed},
		"Earlier problems remain open:\n- [P2] x" + l1 + "\n- [P2] y" + l2:                                {1: saidOpen, 2: saidOpen},
		"Answered:\n- [P2] x" + l1 + " and y" + l2 + ": the base's refusal.":                              {1: saidOther, 2: saidOther},
		"[P2] x" + l1 + " is still open.":                                                                 {1: saidOpen},
	} {
		if got := threadsSaid(body); !maps.Equal(got, want) {
			t.Errorf("threadsSaid(%q) = %v, want %v", body, got, want)
		}
	}
}

// magnum's re-review body links the default where it does not say only
// that it is still open, while it keeps a P2 open at the default's
// priority: under a heading that says neither still open nor another
// outcome, under the verdict line (FB1: a verdict line is no still-open
// heading), under a heading that says no earlier problem remains open (FB2:
// a negation), on a line that says still open and fixed together (FB2: a
// mix), and in two places, under "Answered:" and on a still-open line
// (FB3). The loop cannot tell whether the review keeps the default open, so
// it guesses neither way (FR1): it counts nothing out, starts no cycle and
// ends needing you, saying why. Mutants: such a default counted out (the
// loop ends as done); the negation not read, the mix not read, and only one
// of the two places read (each its own case ends as done).
func TestADefaultTheBodyDoesNotPlainlyKeepOpenEndsTheLoopNeedingYou(t *testing.T) {
	verdict := "**Re-review aaaaaaa → bbbbbbb:** Fix 1 problem before merging.\n"
	for name, body := range map[string]string{
		"a heading that is neither": reReviewBody("Notes:\n" + defaultItem("the fixer took the base's refusal.")),
		"the verdict line":          verdict + defaultItem("blank names reach checkout."),
		"no earlier problems remain open": reReviewBody("No earlier problems remain open:\n" +
			defaultItem("the fixer took the base's refusal.")),
		"still open and fixed": reReviewBody(defaultItem("fixed in bbbbbbb for the form, still open for the API.")),
		"two places":           reReviewBody("Answered:\n"+defaultItem("the base's refusal is honoured.")+"\n", keptOpenLine),
	} {
		t.Run(name, func(t *testing.T) {
			r := newSettleRig(t)
			r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
			w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
			ref := r.inReview(w)
			r.reviewSays(7002, "talkable", body)
			r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
			r.fixTick()
			if got := r.work(w.ID); got.Cycle != 1 || got.Phase != registry.PRWorkHeld {
				t.Fatalf("the loop is %s at cycle %d, want it held at cycle 1: the body does not say whether it keeps the default open",
					got.Phase, got.Cycle)
			}
			if evs := r.eventsWith("fix.needs_you", "keeps 1 earlier finding open at the priority of 1 default taken ("+shopShown+
				"#discussion_r4302867001), and magnum's review could not be matched to the default taken (review 7002's body links it "+
				"where it does not say only that it is still open)"); len(evs) != 1 {
				t.Fatalf("fix.needs_you %+v, want the open count, the default and why", r.events(0, "fix.needs_you"))
			}
			if evs := r.events(0, "fix.done"); len(evs) != 0 {
				t.Errorf("fix.done %+v: the default was counted out", evs)
			}
		})
	}
}

// A still-open line about another finding that also links the default's
// thread ("see also"): the line may say only the other finding is still
// open, so it cannot tell whether the review keeps the default open (the
// review of f9bb87f3, P3-1; its probe). The default, if honoured, is no
// open finding, and counting it out of the one P2 the review keeps open
// would hide that P2; a cycle on it could spend the loop on a default. So
// it takes FR1's end: the loop ends needing you at cycle 1, naming the open
// count, the default and why, and counts nothing out. Mutant: today's rule
// (a still-open line's every link kept open: the default counted out, the
// loop idle at cycle 1).
func TestAStillOpenLineThatAlsoLinksTheDefaultCountsOutNoDefault(t *testing.T) {
	r := newSettleRig(t)
	r.threads.set(7, defaultOnGitHub("P2", t0.Add(-2*time.Hour)))
	w, _ := r.defaultTurn([]string{headB[:7]}, nil, defaultEntry)
	ref := r.inReview(w)
	line := "- [P2] Totals skip tax (" + shopPage + "#discussion_r4302867101): still open, the fix misses refunds; see also " +
		shopPage + "#discussion_r4302867001"
	r.reviewSays(7002, "talkable", reReviewBody(line))
	r.reReviewKeeps(ref, 7002, "COMMENT", [4]int{}, [4]int{0, 0, 1, 0})
	r.fixTick()
	if got := r.work(w.ID); got.Cycle != 1 || got.Phase != registry.PRWorkHeld {
		t.Fatalf("the loop is %s at cycle %d, want it held at cycle 1: the line links the default beside another finding", got.Phase,
			got.Cycle)
	}
	if evs := r.eventsWith("fix.needs_you", "keeps 1 earlier finding open at the priority of 1 default taken ("+shopShown+
		"#discussion_r4302867001), and magnum's review could not be matched to the default taken (review 7002's body links it "+
		"where it does not say only that it is still open)"); len(evs) != 1 {
		t.Fatalf("fix.needs_you %+v, want the open count, the default and why", r.events(0, "fix.needs_you"))
	}
	if evs := r.events(0, "fix.done"); len(evs) != 0 {
		t.Errorf("fix.done %+v: the default was counted out", evs)
	}
}

// Only one local round per cycle is handed today (fixLocalRounds = 2), but
// the guard reads every handed round, the newest first, for a larger cap:
// the newest handed round whose finding of the entry's id is at the entry's
// place decides, so a non-call there is never passed over to an older
// round's call at the same line; a newest round whose finding of that id is
// elsewhere lets an older round prove it.
func TestADefaultOnALocalFindingIsDecidedByTheNewestRoundAtItsPlace(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.fixerAtWork(r.fixes, shopPR)
	rounds := func(newestLine int, newestBody string) {
		t.Helper()
		for n, it := range map[int]ReviewItem{1: {Line: 19, Body: localCallBody}, 2: {Line: newestLine, Body: newestBody}} {
			it.ID, it.Severity, it.Path = "F1", "P2", "app/models/offer.rb"
			if err := writeJSON(filepath.Join(r.e.workDir(w), reviewFile(n)), ReviewFile{Round: n, Head: headB, Findings: []ReviewItem{it}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	turn := fixerTurn{Local: &cycleLocal{Rounds: []localPass{{N: 1, Handed: true}, {N: 2, Handed: true}}}}
	f, ok := fixwork.ReadLocalEntry(localDefault)
	if !ok {
		t.Fatalf("%q does not read as a local entry", localDefault)
	}
	rounds(19, localFixBody)
	if why := r.e.localDefaultOf(w, turn, f); why != "F1 of review-2.json is no author's call" {
		t.Errorf("a non-call at the entry's place in the newest round: %q, want it to hold on review-2.json", why)
	}
	rounds(42, localFixBody)
	if why := r.e.localDefaultOf(w, turn, f); why != "" {
		t.Errorf("the newest round's F1 elsewhere, the older round's F1 a call at the place: %q, want it proved", why)
	}
}
