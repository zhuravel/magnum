package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// fullPassHarness is the harness with [pipeline] full_pass_every = every,
// whose rounds leave their judge's run with its review as the pipeline
// does (the count reads them).
func fullPassHarness(t *testing.T, every int, mods ...func(*harness)) *harness {
	t.Helper()
	set := func(h *harness) { h.cfg.Pipeline.FullPassEvery = every }
	h := newHarness(t, append([]func(*harness){set}, mods...)...)
	h.rd.mu.Lock()
	h.rd.judgeLogin = "talkable[bot]"
	h.rd.mu.Unlock()
	return h
}

// pushAndRereview pushes head to PR #2 and runs its re-review once the
// push's quiet period is over; it returns the round's input.
func pushAndRereview(t *testing.T, h *harness, head string) pipeline.RoundInput {
	t.Helper()
	before := len(h.rd.all())
	h.advance(30 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: head})
	h.tick()
	h.advance(5 * time.Minute)
	h.tick()
	ins := h.rd.all()
	if len(ins) != before+1 {
		t.Fatalf("rounds = %d after the push of %s, want %d", len(ins), head, before+1)
	}
	if pr := h.wantState(2, store.PRReviewed); deref(pr.ReviewedSHA) != head {
		t.Fatalf("reviewed_sha %q after the re-review of %s", deref(pr.ReviewedSHA), head)
	}
	return ins[before]
}

// wantOrdinary fails unless in is an ordinary re-review in the judge's
// conversation.
func wantOrdinary(t *testing.T, label string, in pipeline.RoundInput) {
	t.Helper()
	if in.Kind != pipeline.KindRereview || in.FullPass {
		t.Fatalf("%s: kind %s, full pass %v: want an ordinary re-review", label, in.Kind, in.FullPass)
	}
}

// wantFullPass fails unless in is a full pass: a recovery (the judge's
// recovery prompt carries the clause) of every role, no cold judge.
func wantFullPass(t *testing.T, label string, in pipeline.RoundInput) {
	t.Helper()
	if in.Kind != pipeline.KindRecovery || !in.FullPass || in.ColdJudge || in.DeltaCheck != nil || len(in.Roles) < 3 {
		t.Fatalf("%s: kind %s, full pass %v, cold %v, delta check %v, roles %v: want a full pass of every role",
			label, in.Kind, in.FullPass, in.ColdJudge, in.DeltaCheck, roleNames(in.Roles))
	}
}

// lastFullPassOf is PR n's kvPRFullPass record.
func lastFullPassOf(t *testing.T, h *harness, n int) fullPassRecord {
	t.Helper()
	v, ok := kvValue(h, kvPRFullPass(h.pr(n).ID))
	if !ok {
		t.Fatal("no full pass recorded")
	}
	var rec fullPassRecord
	if err := json.Unmarshal([]byte(v), &rec); err != nil {
		t.Fatalf("full pass record %q: %v", v, err)
	}
	return rec
}

// judgeRunOf is PR n's judge run of round.
func judgeRunOf(t *testing.T, h *harness, n, round int) store.Run {
	t.Helper()
	runs, err := h.st.RunsByPR(h.ctx, h.pr(n).ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.Round == round && r.Role == store.RoleJudge {
			return r
		}
	}
	t.Fatalf("no judge run of round %d", round)
	return store.Run{}
}

// After its first review nothing read a long-lived PR whole again: every
// re-review reads the commits since the last one. The Nth automatic
// re-review (full_pass_every) parks the sessions and starts every role
// fresh at its full effort, the reviewers on their first-review prompts
// and the judge on the recovery prompt with the full-pass clause; the start
// event says so, and the full pass is recorded with its judge's run.
func TestTheNthReReviewIsAFullPass(t *testing.T) {
	h := fullPassHarness(t, 2)
	h.reviewedPR(2, "b1")
	wantOrdinary(t, "the first re-review", pushAndRereview(t, h, "b2"))
	if _, ok := kvValue(h, kvPRFullPass(h.pr(2).ID)); ok {
		t.Fatal("a full pass is recorded after an ordinary re-review")
	}

	pr := h.pr(2)
	parks, starts := h.ag.count(fmt.Sprintf("park:%d", pr.ID)), len(agentStarts(h))
	in := pushAndRereview(t, h, "b3")
	wantFullPass(t, "the second re-review", in)
	if h.ag.count(fmt.Sprintf("park:%d", pr.ID)) == parks {
		t.Fatalf("calls %v: want the sessions parked before the full pass", h.ag.all())
	}
	fresh := agentStarts(h)[starts:]
	for _, want := range []string{"codex-judge:xhigh:", "claude-review:high:"} {
		if !slices.Contains(fresh, want) {
			t.Errorf("starts %v: want %s, a fresh session at the full effort", fresh, want)
		}
	}
	for _, s := range fresh {
		if !strings.HasSuffix(s, ":") {
			t.Errorf("start %s resumed a conversation: a full pass starts every role fresh", s)
		}
	}

	evs := approvalEvents(t, h, 2, "engine.round_start")
	last := evs[len(evs)-1]
	if !strings.HasPrefix(last.Message, "re-review (full pass) in ") || eventData(t, last)["full_pass"] != true {
		t.Fatalf("round start %q %s: want the full pass named", last.Message, last.Data)
	}
	why := approvalEvents(t, h, 2, "round.full_pass")
	if len(why) != 1 || why[0].Message != "full pass: re-review 2 since the first review (full_pass_every 2): every role starts in a fresh session and reviews the whole PR" {
		t.Fatalf("round.full_pass events: %+v", why)
	}
	rec := lastFullPassOf(t, h, 2)
	if run := judgeRunOf(t, h, 2, 3); rec.Round != 3 || rec.Run != run.ID || rec.Target != "b3" {
		t.Fatalf("full pass record %+v, want round 3, run %s, target b3", rec, run.ID)
	}
	if _, ok := kvValue(h, kvPRFullPassRound(pr.ID)); ok {
		t.Error("the in-flight full pass mark outlived its round")
	}
}

// The count starts again after a full pass: the next re-review is an
// ordinary one in the fresh judge's conversation, and the Nth after it is
// the next full pass.
func TestAFullPassResetsTheCount(t *testing.T) {
	h := fullPassHarness(t, 2)
	h.reviewedPR(2, "b1")
	wantOrdinary(t, "re-review 1", pushAndRereview(t, h, "b2"))
	wantFullPass(t, "re-review 2", pushAndRereview(t, h, "b3"))
	wantOrdinary(t, "re-review 3", pushAndRereview(t, h, "b4"))
	in := pushAndRereview(t, h, "b5")
	wantFullPass(t, "re-review 4", in)
	if rec := lastFullPassOf(t, h, 2); rec.Round != 5 || rec.Target != "b5" {
		t.Fatalf("full pass record %+v, want the one of round 5", rec)
	}
	why := approvalEvents(t, h, 2, "round.full_pass")
	if len(why) != 2 || !strings.Contains(why[1].Message, "re-review 2 since the full pass of round 3") {
		t.Fatalf("round.full_pass events: %+v", why)
	}
}

// seedRereviews records rounds 2 to n+1 of PR #2 as re-reviews that
// posted on new commits, as an earlier daemon left them.
func seedRereviews(t *testing.T, h *harness, n int) {
	t.Helper()
	pr := h.pr(2)
	for i := range n {
		round := i + 2
		prev, review := fmt.Sprintf("s%d", round-1), int64(900+round)
		if _, err := h.st.CreateRun(h.ctx, store.Run{PRID: pr.ID, Round: round, Role: store.RoleJudge, Kind: store.RunRereview,
			TargetSHA: fmt.Sprintf("s%d", round), PrevReviewedSHA: &prev, Identity: pr.Identity, ReviewerLogin: "talkable[bot]",
			State: store.RunVerified, ReviewID: &review}); err != nil {
			t.Fatal(err)
		}
	}
}

// full_pass_every = 0 turns full passes off: the twentieth re-review is an
// ordinary one. The count reads the runs, so a PR reviewed before the rule
// counts its past re-reviews: with 20, that same re-review is a full pass.
func TestFullPassOffByZero(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		every int
		full  bool
	}{{0, false}, {20, true}} {
		t.Run(fmt.Sprintf("full_pass_every %d", tc.every), func(t *testing.T) {
			h := fullPassHarness(t, tc.every)
			h.reviewedPR(2, "b1")
			seedRereviews(t, h, 19)
			in := pushAndRereview(t, h, "b2")
			if tc.full {
				wantFullPass(t, "the twentieth re-review", in)
				return
			}
			wantOrdinary(t, "the twentieth re-review", in)
		})
	}
}

// An overdue full pass overrides a delta check: a small push gets the
// judge's check alone, but when the next one is the Nth re-review, its push
// of 2 lines runs the full pass of every role instead, with no delta check
// in flight, so small pushes no longer defer the full pass without end.
func TestAnOverdueFullPassOverridesADeltaCheck(t *testing.T) {
	h, _, _ := deltaCheckHarness(t, func(h *harness) { h.cfg.Pipeline.FullPassEvery = 2 })
	h.rd.mu.Lock()
	h.rd.judgeLogin = "talkable[bot]"
	h.rd.mu.Unlock()
	inFlight := verdictRounds(h, "APPROVED")
	keptForCheck(t, h, liveDelta)
	quietEnd := h.pr(2).HeadChangedAt.Add(5 * time.Minute)
	pollPR(h, quietEnd.Sub(h.clock.Now()), 2, "b2")
	ins := h.rd.all()
	if len(ins) != 2 || ins[1].DeltaCheck == nil || ins[1].FullPass || !slices.Equal(roleNames(ins[1].Roles), []string{"codex-judge"}) {
		t.Fatalf("rounds = %d: want the delta check of b2, re-review 1", len(ins))
	}

	reqSetFiles(h, "b2...b3", liveDelta[2:])
	pollPR(h, 30*time.Minute, 2, "b3")
	pollPR(h, 30*time.Minute, 2, "b3")
	ins = h.rd.all()
	if len(ins) != 3 {
		t.Fatalf("rounds = %d, want the full pass of b3", len(ins))
	}
	wantFullPass(t, "the small push at the Nth re-review", ins[2])
	if got := (*inFlight)[2]; got != "" {
		t.Fatalf("delta check in flight %q: want none", got)
	}
	for _, kind := range []string{"round.delta_check_dropped", "round.delta_check_fresh"} {
		if evs := approvalEvents(t, h, 2, kind); len(evs) != 0 {
			t.Fatalf("%s events %+v: the full pass was dispatched as a delta check", kind, evs)
		}
	}
	why := approvalEvents(t, h, 2, "round.full_pass")
	if len(why) != 1 || eventData(t, why[0])["rule"] != "full_pass_every" {
		t.Fatalf("round.full_pass events: %+v", why)
	}
}

// A round someone asked for (`magnum review`, the board's r) never becomes
// a full pass, however many re-reviews came before; the next one left to
// the daemon is one.
func TestARoundSomeoneAskedForIsNeverAFullPass(t *testing.T) {
	h := fullPassHarness(t, 1)
	h.reviewedPR(2, "b1")
	if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("forced", true) }); err != nil {
		t.Fatal(err)
	}
	wantOrdinary(t, "a forced re-review", pushAndRereview(t, h, "b2"))
	wantFullPass(t, "the automatic re-review after it", pushAndRereview(t, h, "b3"))
}

// `magnum review --full` asks for a full pass by hand: the forced round
// runs as one, whether or not one is due, even on the reviewed head.
func TestAFullPassCanBeAskedFor(t *testing.T) {
	h := fullPassHarness(t, 0)
	h.reviewedPR(2, "b1")
	h.advance(time.Minute)
	id := h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, Full: true})
	h.tick()
	if req := h.request(id); req.State != store.RequestDone {
		t.Fatalf("request %s: %s", req.State, deref(req.Result))
	}
	h.tick()
	ins := h.rd.all()
	if len(ins) != 2 {
		t.Fatalf("rounds = %d, want the full pass", len(ins))
	}
	wantFullPass(t, "the requested full pass", ins[1])
	why := approvalEvents(t, h, 2, "round.full_pass")
	if len(why) != 1 || !strings.Contains(why[0].Message, "full pass: requested by magnum review --full: every role starts in a fresh session") {
		t.Fatalf("round.full_pass events: %+v", why)
	}
}

// preChurnPR is PR #2 as talkable#11483 was before its round 46: reviewed
// at b1 with n re-reviews on new commits since its first review, no full
// pass, and no review baseline (its first review came before the churn
// rules).
func preChurnPR(t *testing.T, h *harness, n int) {
	t.Helper()
	h.reviewedPR(2, "b1")
	seedRereviews(t, h, n)
	h.e.delKV(h.ctx, kvPRReviewBaseline(h.pr(2).ID))
}

// reviewAgain asks for a review of PR #2 (`magnum review`, --fresh when
// fresh) and runs it; it returns the round's input.
func reviewAgain(t *testing.T, h *harness, fresh bool) pipeline.RoundInput {
	t.Helper()
	before := len(h.rd.all())
	h.advance(time.Minute)
	id := h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, Fresh: fresh})
	h.tick()
	if req := h.request(id); req.State != store.RequestDone {
		t.Fatalf("request %s: %s", req.State, deref(req.Result))
	}
	if len(h.rd.all()) == before {
		h.tick()
	}
	ins := h.rd.all()
	if len(ins) != before+1 {
		t.Fatalf("rounds = %d after the request, want %d", len(ins), before+1)
	}
	h.wantState(2, store.PRReviewed)
	return ins[before]
}

// talkable#11483's round 46 was a `magnum review --fresh` of its reviewed
// head after a judge died at its bootstrap: 34 re-reviews since its first
// review and never a full pass, yet the forced round ran none, so its
// judge verified a fix on an empty delta. A forced round with --fresh runs
// the full pass any rule makes due (full_pass_every, the churn rules,
// full_pass_after), as an automatic re-review would, its reason naming the
// rule and --fresh, and becomes the PR's last full pass.
func TestAForcedFreshRoundRunsADueFullPass(t *testing.T) {
	storetest.Parallel(t)
	t.Run("full_pass_every", func(t *testing.T) {
		h := fullPassHarness(t, 10)
		preChurnPR(t, h, 34)
		in := reviewAgain(t, h, true)
		wantFullPass(t, "the fresh round of the reviewed head", in)
		if in.TargetSHA != "b1" {
			t.Fatalf("target %s, want the reviewed b1", in.TargetSHA)
		}
		reason, rule, start := fullPassWhyOf(t, h, 2)
		if want := "re-review 35 since the first review (full_pass_every 10), on magnum review --fresh"; reason != want || rule != "full_pass_every" || start != want {
			t.Fatalf("full pass reason %q, rule %q, start %q: want %q", reason, rule, start, want)
		}
		if rec := lastFullPassOf(t, h, 2); rec.Target != "b1" || rec.Round != 36 {
			t.Fatalf("full pass record %+v, want round 36 on b1", rec)
		}
		if _, ok := kvValue(h, kvPRReviewBaseline(h.pr(2).ID)); ok {
			t.Fatal("the full pass left a review baseline")
		}
	})
	t.Run("full_pass_after", func(t *testing.T) {
		h := fullPassHarness(t, 0)
		h.reviewedPR(2, "b1")
		h.advance(13 * time.Hour)
		wantFullPass(t, "the fresh round half a day after the baseline", reviewAgain(t, h, true))
		reason, rule, _ := fullPassWhyOf(t, h, 2)
		if want := "13h since the first review (full_pass_after 12h), on magnum review --fresh"; reason != want || rule != "full_pass_after" {
			t.Fatalf("full pass reason %q, rule %q: want %q", reason, rule, want)
		}
	})
	t.Run("full_pass_lines", func(t *testing.T) {
		h := fullPassHarness(t, 0, sizedGit(map[string][2]int{"b1": {20, 1000}}))
		h.reviewedPR(2, "b1")
		id := h.pr(2).ID
		churn := fullPassChurn{To: "b1"}
		churn.add(600, []string{"app/models/coupon.rb"})
		b, err := json.Marshal(churn)
		if err != nil {
			t.Fatal(err)
		}
		h.e.setKV(h.ctx, kvPRFullPassChurn(id), string(b))
		wantFullPass(t, "the fresh round after 600 lines of churn", reviewAgain(t, h, true))
		reason, rule, _ := fullPassWhyOf(t, h, 2)
		if want := "600 lines changed since the first review (full_pass_lines 500; a quarter of its 1000 lines then: 250), on magnum review --fresh"; reason != want || rule != "full_pass_lines" {
			t.Fatalf("full pass reason %q, rule %q: want %q", reason, rule, want)
		}
		if _, ok := kvValue(h, kvPRFullPassChurn(id)); ok {
			t.Fatal("the churn outlived the full pass")
		}
		if rec := lastFullPassOf(t, h, 2); rec.Target != "b1" || rec.Lines != 1000 {
			t.Fatalf("full pass record %+v: want b1 with 1000 lines", rec)
		}
	})
	t.Run("none due", func(t *testing.T) {
		h := fullPassHarness(t, 50)
		preChurnPR(t, h, 34)
		if in := reviewAgain(t, h, true); in.FullPass || in.Kind != pipeline.KindRecovery || len(in.Roles) < 3 {
			t.Fatalf("kind %s, full pass %v, roles %v: want a fresh round of every role, no full pass", in.Kind, in.FullPass, roleNames(in.Roles))
		}
		if evs := approvalEvents(t, h, 2, "round.full_pass"); len(evs) != 0 {
			t.Fatalf("round.full_pass events: %+v", evs)
		}
	})
}

// `magnum review` without --fresh stays out of the full pass however many
// re-reviews came before: on the reviewed head it is the judge's same-head
// round, on a new head an ordinary re-review; the next automatic re-review
// is the full pass.
func TestAForcedRoundWithoutFreshRunsNoFullPass(t *testing.T) {
	h := fullPassHarness(t, 10)
	preChurnPR(t, h, 34)
	if in := reviewAgain(t, h, false); in.FullPass || !in.SameHead {
		t.Fatalf("full pass %v, same head %v: want the judge's same-head round", in.FullPass, in.SameHead)
	}
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
	h.tick()
	wantOrdinary(t, "magnum review of a new head", reviewAgain(t, h, false))
	if evs := approvalEvents(t, h, 2, "round.full_pass"); len(evs) != 0 {
		t.Fatalf("round.full_pass events: %+v", evs)
	}
	wantFullPass(t, "the automatic re-review after them", pushAndRereview(t, h, "b3"))
}

// Round 46 of talkable#11483 also became the PR's review baseline though it
// read no new commit, so the age rule counted from a round that read no
// line of the PR whole. A same-head round that is no full pass never
// becomes the baseline: neither a fresh one nor the judge's same-head
// round, with a baseline (it stays) or without one (none is made); the
// next review of new commits becomes it, as for a PR reviewed before the
// churn rules.
func TestASameHeadRoundNeverBecomesTheBaseline(t *testing.T) {
	storetest.Parallel(t)
	t.Run("without a baseline", func(t *testing.T) {
		h := fullPassHarness(t, 0)
		preChurnPR(t, h, 34)
		id := h.pr(2).ID
		for _, fresh := range []bool{true, false} {
			if in := reviewAgain(t, h, fresh); in.FullPass || in.TargetSHA != "b1" {
				t.Fatalf("fresh %v: full pass %v on %s: want a round of the reviewed b1", fresh, in.FullPass, in.TargetSHA)
			}
			if v, ok := kvValue(h, kvPRReviewBaseline(id)); ok {
				t.Fatalf("fresh %v: the same-head round became the review baseline: %s", fresh, v)
			}
		}
		pushAndRereview(t, h, "b2")
		base, ok := h.e.readBaseline(h.ctx, kvPRReviewBaseline(id))
		if !ok || base.Target != "b2" || base.Initial || base.Round != 38 {
			t.Fatalf("review baseline %+v (%v): want the review of b2 in round 38", base, ok)
		}
	})
	t.Run("with a baseline", func(t *testing.T) {
		h := fullPassHarness(t, 0)
		h.reviewedPR(2, "b1")
		id := h.pr(2).ID
		before, _ := kvValue(h, kvPRReviewBaseline(id))
		h.advance(2 * time.Hour)
		reviewAgain(t, h, true)
		reviewAgain(t, h, false)
		if after, _ := kvValue(h, kvPRReviewBaseline(id)); after != before || before == "" {
			t.Fatalf("review baseline %s, want the first review's %s", after, before)
		}
	})
}

// The status comment's in-progress line says when the round under way is a
// full pass.
func TestTheStatusCommentNamesAFullPassUnderWay(t *testing.T) {
	h := fullPassHarness(t, 1, statusOn)
	h.statusReviewed()
	h.advance(30 * time.Minute)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 7, head: statusPush})
	h.tick()
	h.advance(5 * time.Minute) // the quiet period is over
	h.holdRounds()
	before := len(h.rd.all())
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.awaitRound(before)
	h.advance(2 * time.Minute)
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	pr := h.wantState(7, store.PRReviewing)
	if c := h.statusComment(7); !strings.Contains(c.body, "\n- [x] In progress (full pass) since "+utcClock(*pr.LastRoundStartedAt)+"\n") {
		t.Fatalf("the full pass under way:\n%s", c.body)
	}
	h.releaseRound()
	h.wantState(7, store.PRReviewed)
	if _, ok := kvValue(h, kvPRFullPassRound(pr.ID)); ok {
		t.Error("the in-flight full pass mark outlived its round")
	}
}

// sizedGit sizes PR #2 at each head of sizes ({files, lines}) for git diff
// --numstat from the round's merge base: that many source files of that
// many lines in all, and a lockfile of 5,000 lines the size leaves out.
func sizedGit(sizes map[string][2]int) func(*harness) {
	return func(h *harness) {
		stats := map[string][]gitx.FileStat{}
		for head, s := range sizes {
			files, lines := s[0], s[1]
			fs := []gitx.FileStat{{Path: "Gemfile.lock", Added: 4000, Removed: 1000}}
			for i := range files {
				n := lines / files
				if i == 0 {
					n += lines % files
				}
				fs = append(fs, gitx.FileStat{Path: fmt.Sprintf("app/models/m%d.rb", i), Added: n})
			}
			stats["base0000..."+head] = fs
		}
		h.d.Git = fakeGit{stats: stats}
	}
}

// touched is a push that adds lines code lines to each of paths, and
// changes a lockfile the churn leaves out.
func touched(lines int, paths ...string) []github.FileDelta {
	out := []github.FileDelta{{Path: "yarn.lock", Status: "modified", Lines: 900}}
	for _, p := range paths {
		d := codeDelta(lines)[0]
		d.Path = p
		out = append(out, d)
	}
	return out
}

// churnOfPR is PR n's churn since its baseline.
func churnOfPR(t *testing.T, h *harness, n int) fullPassChurn {
	t.Helper()
	c, _ := h.e.churnSince(h.ctx, h.pr(n).ID)
	return c
}

// fullPassWhyOf is the reason and the rule of PR n's last round.full_pass
// event, and the reason its last round start gives.
func fullPassWhyOf(t *testing.T, h *harness, n int) (reason, rule, start string) {
	t.Helper()
	evs := approvalEvents(t, h, n, "round.full_pass")
	if len(evs) == 0 {
		t.Fatal("no round.full_pass event")
	}
	d := eventData(t, evs[len(evs)-1])
	starts := approvalEvents(t, h, n, "engine.round_start")
	reason, _ = d["reason"].(string)
	rule, _ = d["rule"].(string)
	start, _ = eventData(t, starts[len(starts)-1])["full_pass_reason"].(string)
	return reason, rule, start
}

// Rounds measure how often the whole-PR view was lost, not how much the
// code changed. A first review of a 1,000-line PR (its lockfile left out)
// is its baseline; three re-reviews of 200 lines each change 600 lines,
// over the larger of full_pass_lines (500) and a quarter of the PR (250),
// so the fourth runs as a full pass, its reason naming the lines. The full
// pass is the new baseline, with the PR's size then, and the churn starts
// again after it.
func TestChurnSinceTheBaselineTriggersAFullPass(t *testing.T) {
	h := fullPassHarness(t, 0, sizedGit(map[string][2]int{"b1": {20, 1000}, "b5": {22, 1800}}))
	h.reviewedPR(2, "b1")
	id := h.pr(2).ID
	base, ok := h.e.readBaseline(h.ctx, kvPRReviewBaseline(id))
	if !ok || base.Target != "b1" || base.Base != "base0000" || base.Files != 20 || base.Lines != 1000 || !base.Initial {
		t.Fatalf("review baseline %+v (%v): want the first review of b1, 20 files and 1000 lines", base, ok)
	}
	heads := []string{"b1", "b2", "b3", "b4"}
	for i, head := range heads[1:] {
		reqSetFiles(h, heads[i]+"..."+head, touched(200, "app/models/coupon.rb"))
		wantOrdinary(t, "the re-review of "+head, pushAndRereview(t, h, head))
	}
	if c := churnOfPR(t, h, 2); c.Lines != 600 || c.Files != 1 || !slices.Equal(c.Paths, []string{"app/models/coupon.rb"}) || c.To != "b4" {
		t.Fatalf("churn %+v: want 600 lines in coupon.rb, the lockfile left out", c)
	}

	reqSetFiles(h, "b4...b5", touched(200, "app/models/coupon.rb"))
	wantFullPass(t, "the fourth re-review", pushAndRereview(t, h, "b5"))
	reason, rule, start := fullPassWhyOf(t, h, 2)
	if want := "600 lines changed since the first review (full_pass_lines 500; a quarter of its 1000 lines then: 250)"; reason != want || rule != "full_pass_lines" || start != want {
		t.Fatalf("full pass reason %q, rule %q, start %q: want %q", reason, rule, start, want)
	}
	if _, ok := kvValue(h, kvPRFullPassChurn(id)); ok {
		t.Fatal("the churn outlived the full pass")
	}
	if _, ok := kvValue(h, kvPRReviewBaseline(id)); ok {
		t.Fatal("the review baseline outlived the full pass")
	}
	if rec := lastFullPassOf(t, h, 2); rec.Target != "b5" || rec.Files != 22 || rec.Lines != 1800 {
		t.Fatalf("full pass record %+v: want b5 with 22 files and 1800 lines", rec)
	}

	reqSetFiles(h, "b5...b6", touched(200, "app/models/coupon.rb"))
	wantOrdinary(t, "the re-review after the full pass", pushAndRereview(t, h, "b6"))
	if c := churnOfPR(t, h, 2); c.Lines != 200 || c.To != "b6" {
		t.Fatalf("churn after the full pass %+v: want the 200 lines of b6", c)
	}
}

// The files the re-reviews touched since the baseline count once each: 4,
// then 2 more (two of the push's four were touched before), then 4 more
// reach full_pass_files (10, over a quarter of the PR's 8), and the next
// re-review is a full pass, its reason naming the files.
func TestTouchedFilesSinceTheBaselineTriggerAFullPass(t *testing.T) {
	h := fullPassHarness(t, 0, sizedGit(map[string][2]int{"b1": {8, 300}}))
	h.reviewedPR(2, "b1")
	pushes := [][]string{
		{"app/a.rb", "app/b.rb", "app/c.rb", "app/d.rb"},
		{"app/a.rb", "app/b.rb", "app/e.rb", "app/f.rb"},
		{"app/g.rb", "app/h.rb", "app/i.rb", "app/j.rb"},
	}
	heads := []string{"b1", "b2", "b3", "b4"}
	for i, head := range heads[1:] {
		reqSetFiles(h, heads[i]+"..."+head, touched(10, pushes[i]...))
		wantOrdinary(t, "the re-review of "+head, pushAndRereview(t, h, head))
	}
	if c := churnOfPR(t, h, 2); c.Files != 10 || c.Lines != 120 || len(c.Paths) != 10 {
		t.Fatalf("churn %+v: want 10 files and 120 lines", c)
	}
	reqSetFiles(h, "b4...b5", touched(10, "app/a.rb"))
	wantFullPass(t, "the fourth re-review", pushAndRereview(t, h, "b5"))
	reason, rule, _ := fullPassWhyOf(t, h, 2)
	if want := "10 files touched since the first review (full_pass_files 10; a quarter of its 8 files then: 2)"; reason != want || rule != "full_pass_files" {
		t.Fatalf("full pass reason %q, rule %q: want %q", reason, rule, want)
	}
}

// A PR of any size gets a full pass at its first re-review half a day
// after the baseline, however small the push (2026-10-15: the operator
// wants the first push of a workday read whole; a week was too rare); a
// push 11 hours after the baseline runs an ordinary re-review.
func TestAnOldPRGetsAFullPass(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name  string
		files int
		age   time.Duration
		full  bool
	}{{"60 files, 12 hours", 60, 12 * time.Hour, true}, {"5 files, 12 hours", 5, 12 * time.Hour, true}, {"5 files, 11 hours", 5, 11 * time.Hour, false}} {
		t.Run(tc.name, func(t *testing.T) {
			h := fullPassHarness(t, 0, sizedGit(map[string][2]int{"b1": {tc.files, 600}}))
			h.reviewedPR(2, "b1")
			h.advance(tc.age)
			reqSetFiles(h, "b1...b2", touched(40, "app/models/coupon.rb"))
			in := pushAndRereview(t, h, "b2")
			if !tc.full {
				wantOrdinary(t, "a re-review 11 hours after the baseline", in)
				return
			}
			wantFullPass(t, "a re-review half a day after the baseline", in)
			reason, rule, _ := fullPassWhyOf(t, h, 2)
			if want := "12h since the first review (full_pass_after 12h)"; reason != want || rule != "full_pass_after" {
				t.Fatalf("full pass reason %q, rule %q: want %q", reason, rule, want)
			}
		})
	}
}

// A push that merges the base branch is charged with the PR's own change
// only: master's 46 lines in three files are not the PR's churn, the 2
// lines of coupon.rb its own diff changed are.
func TestABaseMergeIsNotChurn(t *testing.T) {
	h := newHarness(t, noThreshold)
	mergedRereview(t, h)
	h.wantState(2, store.PRReviewed)
	if c := churnOfPR(t, h, 2); c.Lines != 2 || c.Files != 1 || !slices.Equal(c.Paths, []string{"app/models/coupon.rb"}) || c.To != mergedHead {
		t.Fatalf("churn %+v: want the 2 lines of the PR's own change in coupon.rb", c)
	}
}

// 0 turns each churn or age rule off alone: with all three due (a large
// PR, 600 lines in 16 files since a baseline 8 days old), the full pass
// names the first rule left on, and none runs with all three off.
func TestFullPassRulesOffByZero(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		off  func(*harness)
		rule string
	}{
		{"every rule on", func(*harness) {}, "full_pass_lines"},
		{"full_pass_lines 0", func(h *harness) { h.cfg.Pipeline.FullPassLines = 0 }, "full_pass_files"},
		{"full_pass_files 0 too", func(h *harness) { h.cfg.Pipeline.FullPassLines, h.cfg.Pipeline.FullPassFiles = 0, 0 }, "full_pass_after"},
		{"full_pass_after 0 too", func(h *harness) {
			h.cfg.Pipeline.FullPassLines, h.cfg.Pipeline.FullPassFiles, h.cfg.Pipeline.FullPassAfter.Duration = 0, 0, 0
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := fullPassHarness(t, 0, tc.off)
			h.reviewedPR(2, "b1")
			id := h.pr(2).ID
			h.e.setBaseline(h.ctx, kvPRReviewBaseline(id), fullPassRecord{Target: "b1", At: h.clock.Now().Add(-8 * 24 * time.Hour),
				Files: 60, Lines: 1200, Initial: true})
			churn := fullPassChurn{To: "b1"}
			churn.add(600, []string{"a1", "a2", "a3", "a4", "a5", "a6", "a7", "a8", "a9", "b1", "b2", "b3", "b4", "b5", "b6", "b7"})
			b, err := json.Marshal(churn)
			if err != nil {
				t.Fatal(err)
			}
			h.e.setKV(h.ctx, kvPRFullPassChurn(id), string(b))
			in := pushAndRereview(t, h, "b2")
			if tc.rule == "" {
				wantOrdinary(t, "every rule off", in)
				return
			}
			wantFullPass(t, tc.name, in)
			if _, rule, _ := fullPassWhyOf(t, h, 2); rule != tc.rule {
				t.Fatalf("rule %q, want %q", rule, tc.rule)
			}
		})
	}
}

// A churn keeps at most maxChurnPaths paths; past it only the count grows.
func TestTheChurnKeepsAtMost500Paths(t *testing.T) {
	var c fullPassChurn
	var paths []string
	for i := range maxChurnPaths + 20 {
		paths = append(paths, fmt.Sprintf("app/f%04d.rb", i))
	}
	c.add(10, paths[:maxChurnPaths])
	c.add(10, paths[:5]) // touched before: no new file
	c.add(10, paths[maxChurnPaths:])
	if c.Files != maxChurnPaths+20 || len(c.Paths) != maxChurnPaths || c.Lines != 30 || !slices.IsSorted(c.Paths) {
		t.Fatalf("churn: %d files, %d paths, %d lines", c.Files, len(c.Paths), c.Lines)
	}
}

// pushShape is how a push reaches its head from the reviewed commit, as
// GitHub's comparison of the two tells it.
type pushShape int

const (
	ownPush    pushShape = iota // the PR's own commits on the reviewed one
	mergePush                   // a merge of master in
	rebasePush                  // a rebase onto master: the range diverged
)

// pushSinceBaseline reviews PR #2 at h1, its first review the full-pass
// baseline age ago at 1,200 lines in 4 files with churn lines since it,
// pushes h2 (shape) and polls once; git's check of a base merge answers on
// the poll, unless mods set another.
func pushSinceBaseline(t *testing.T, w *gitWorld, h1, h2 string, shape pushShape, age time.Duration, churn int, mods ...func(*harness)) *harness {
	t.Helper()
	h := fullPassHarness(t, 0, append([]func(*harness){func(h *harness) { h.d.Merges = syncMerges{w.client(nil)} }}, mods...)...)
	h.reviewedPR(2, h1)
	id := h.pr(2).ID
	h.e.setBaseline(h.ctx, kvPRReviewBaseline(id), fullPassRecord{Target: h1, At: h.clock.Now().Add(-age), Files: 4, Lines: 1200, Initial: true})
	if churn > 0 {
		c := fullPassChurn{To: h1}
		c.add(churn, []string{"app/models/a.rb", "app/models/b.rb"})
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		h.e.setKV(h.ctx, kvPRFullPassChurn(id), string(b))
	}
	w.push(h, h1, h2, shape != rebasePush)
	if shape == ownPush {
		h.gh.mu.Lock()
		h.gh.merges[h1+"..."+h2] = false
		h.gh.mu.Unlock()
	}
	pollPR(h, time.Minute, 2, h2)
	return h
}

// rereviewSinceBaseline is pushSinceBaseline, then the poll past the
// push's quiet period and the re-review interval that starts the
// re-review; it returns the harness and the re-review's input.
func rereviewSinceBaseline(t *testing.T, w *gitWorld, h1, h2 string, shape pushShape, age time.Duration, churn int, mods ...func(*harness)) (*harness, pipeline.RoundInput) {
	t.Helper()
	h := pushSinceBaseline(t, w, h1, h2, shape, age, churn, mods...)
	pollPR(h, 45*time.Minute, 2, h2)
	ins := h.rd.all()
	if len(ins) != 2 {
		t.Fatalf("rounds = %d, want the re-review of %s", len(ins), h2[:7])
	}
	return h, ins[1]
}

// A push that only merges the base branch is never made a full pass by
// the time rule (the operator's decision of 2026-12-03): the delta check of
// a conflicted base merge (the PR's comment reworded in the resolution) 13
// hours after the baseline, with full_pass_after (12h) due and no other
// rule, stays a delta check, and no round.full_pass is told. The time rule
// waits for the next push of the PR's own code.
func TestABaseMergesDeltaCheckPastFullPassAfterStaysShort(t *testing.T) {
	w := newGitWorld(t)
	h1, _, h2 := conflictPush(t, w, "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.reworded)
	h, in := rereviewSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0)
	if in.Kind != pipeline.KindRereview || in.FullPass || in.DeltaCheck == nil {
		t.Fatalf("kind %s, full pass %v, delta check %v: want the base merge's delta check", in.Kind, in.FullPass, in.DeltaCheck)
	}
	if evs := approvalEvents(t, h, 2, "round.full_pass"); len(evs) != 0 {
		t.Fatalf("round.full_pass events %+v, want none", evs)
	}
}

// The time rule still makes a full pass of a push of the PR's own code 13
// hours after the baseline: a commit on the PR's branch; a base merge whose
// push also brings a commit of the PR's own (a file beyond git's merge,
// outside its conflict regions); a base merge followed by a commit of the
// PR's own that changes lines inside the conflict region alone (the GO
// review of 009e2e51, P3-3: the head is no longer the merge commit, so the
// push does not only merge the base branch, though it differs from git's
// merge inside the region alone); and a rebase onto master that met
// conflicts, resolved inside the region (no merge commit tells the
// resolution from a commit of the PR's own).
func TestAnOwnPushPastFullPassAfterIsStillAFullPass(t *testing.T) {
	storetest.Parallel(t)
	const widget = "app/javascript/__tests__/widget.test.js"
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, w *gitWorld) (h1, h2 string)
		shape pushShape
	}{
		{"a commit of the PR's own", func(_ *testing.T, w *gitWorld) (string, string) {
			_, h1, _ := w.pr("app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master)
			return h1, w.commit("guard", map[string]string{"app/models/coupon.rb": "class Coupon\n  def limit\n    5\n  end\nend\n"})
		}, ownPush},
		{"a base merge with a commit of the PR's own after it", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			h1, _, _ := conflictPush(t, w, "app/models/rate.rb", regionShape.base, regionShape.pr, regionShape.master, regionShape.right)
			return h1, w.commit("guard", map[string]string{"app/models/coupon.rb": "class Coupon\n  def limit\n    5\n  end\nend\n"})
		}, mergePush},
		{"a base merge with a commit of the PR's own inside the conflict region after it", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			h1, b3, _ := conflictPush(t, w, "app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master, liveComment.resolved)
			later := strings.Replace(liveComment.resolved, "    campaign.rate.to_f\n", "    log_rate!\n    campaign.rate.to_f.round(2)\n", 1)
			h2 := w.commit("own code in the region", map[string]string{"app/models/rate.rb": later})
			if beyond := w.beyondMerge(h1, b3, h2); len(beyond) != 1 || !inRegions(beyond[0].Patch) {
				t.Fatalf("the head against git's merge %+v, want a change inside the conflict region alone", beyond)
			}
			return h1, h2
		}, mergePush},
		{"a rebase onto master that met conflicts", func(t *testing.T, w *gitWorld) (string, string) {
			t.Helper()
			w.commit("b0", map[string]string{"lib/master.rb": "a = 1\n"})
			_, h1, _ := w.pr(widget, liveWidget.base, liveWidget.pr, liveWidget.master)
			w.git("checkout", "-q", "master")
			b3 := w.commit("b3", map[string]string{"lib/master.rb": "a = 2\n"})
			w.git("checkout", "-q", "-b", "rebased", "master")
			h2 := w.commit("h1 rebased", map[string]string{widget: liveWidget.reworded})
			if beyond := w.beyondMerge(h1, b3, h2); len(beyond) != 1 || !inRegions(beyond[0].Patch) {
				t.Fatalf("the head against git's merge %+v, want a change inside the conflict region alone", beyond)
			}
			return h1, h2
		}, rebasePush},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newGitWorld(t)
			h1, h2 := tc.build(t, w)
			h, in := rereviewSinceBaseline(t, w, h1, h2, tc.shape, 13*time.Hour, 0)
			wantFullPass(t, tc.name, in)
			if reason, rule, _ := fullPassWhyOf(t, h, 2); rule != "full_pass_after" || !strings.Contains(reason, "since the first review (full_pass_after 12h)") {
				t.Fatalf("full pass reason %q, rule %q: want full_pass_after", reason, rule)
			}
		})
	}
}

// The size rules still make a full pass of a push that only merges the base
// branch: the base merge's delta check with 600 lines of churn since a
// baseline an hour old (full_pass_lines 500, a quarter of the PR's 1,200
// lines then: 300) runs as a full pass, its rule full_pass_lines.
func TestABaseMergePastTheSizeRulesIsStillAFullPass(t *testing.T) {
	w := newGitWorld(t)
	h1, _, h2 := conflictPush(t, w, "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.reworded)
	h, in := rereviewSinceBaseline(t, w, h1, h2, mergePush, time.Hour, 600)
	wantFullPass(t, "a base merge past full_pass_lines", in)
	if _, rule, _ := fullPassWhyOf(t, h, 2); rule != "full_pass_lines" {
		t.Fatalf("rule %q, want full_pass_lines", rule)
	}
}

// `magnum review --fresh` still runs the full pass the time rule makes due
// on a push that only merges the base branch: the operator asked for a
// fresh read, and the decision spares automatic re-reviews alone.
func TestAFreshReviewOfABaseMergePastFullPassAfterIsAFullPass(t *testing.T) {
	w := newGitWorld(t)
	h1, _, h2 := conflictPush(t, w, "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.reworded)
	h := pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0)
	wantFullPass(t, "a fresh review of the base merge", reviewAgain(t, h, true))
	if reason, rule, _ := fullPassWhyOf(t, h, 2); rule != "full_pass_after" || !strings.HasSuffix(reason, ", on magnum review --fresh") {
		t.Fatalf("full pass reason %q, rule %q: want full_pass_after on magnum review --fresh", reason, rule)
	}
}

// While git's check of a conflicted base merge runs, the time rule makes no
// full pass of it: the re-review waits for git's answer as it would without
// the rule (a look at a small delta, its check still running from the
// push's poll; a delta check, its check running again after a restart), and
// once the answer says the push only merges the base branch, the round is
// the delta check of the resolution.
func TestABaseMergePastFullPassAfterWaitsForGitsAnswer(t *testing.T) {
	storetest.Parallel(t)
	for _, restart := range []bool{false, true} {
		name := "a look at a small delta, git's check running since the push's poll"
		if restart {
			name = "a delta check, git's check running again after a restart"
		}
		t.Run(name, func(t *testing.T) {
			w := newGitWorld(t)
			h1, b3, h2 := conflictPush(t, w, "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.reworded)
			c := w.client(nil)
			var h *harness
			if restart {
				h = pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0) // git answers on the poll: a delta check is recorded
				h.d.Merges = c                                                  // the answers lived in the old daemon's memory
				h.e = New(h.d)
				h.startup()
				w.gate.hold("merge-tree")
			} else {
				w.gate.hold("merge-tree")
				h = pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0, func(h *harness) { h.d.Merges = c })
			}
			pollPR(h, 3*time.Hour, 2, h2) // past rereview_max_wait: the push is due however small
			if ins := h.rd.all(); len(ins) != 1 {
				t.Fatalf("%d rounds while git's check runs (the last a full pass: %v), want the review alone", len(ins), ins[len(ins)-1].FullPass)
			}
			w.gate.let()
			awaitMerge(t, c, staging.MergeQuery{Reviewed: h1, Base: b3, Head: h2})
			pollPR(h, time.Minute, 2, h2)
			ins := h.rd.all()
			if len(ins) != 2 {
				t.Fatalf("rounds = %d, want the delta check of %s", len(ins), h2[:7])
			}
			if in := ins[1]; in.DeltaCheck == nil || in.FullPass {
				t.Fatalf("the round after git's answer: delta check %v, full pass %v; want the delta check alone", in.DeltaCheck != nil, in.FullPass)
			}
		})
	}
}

// The time rule spares a conflicted base merge only when the head is the
// merge commit itself of the reviewed commit and the base commit it is
// built on (the GO review of 009e2e51, P3-3): its two parents, in either
// order. A commit after the merge, a rebased commit, a second merge of the
// base, a merge of another branch, an octopus merge and a check git did not
// answer are none.
func TestTheHeadMergesTheBaseOnlyAsTheMergeCommitItself(t *testing.T) {
	const reviewed, base = "r1", "b3"
	for _, tc := range []struct {
		name     string
		parents  []string
		answered bool
		want     bool
	}{
		{"the merge commit", []string{reviewed, base}, true, true},
		{"the merge made from the base's side", []string{base, reviewed}, true, true},
		{"a commit after the merge", []string{"m1"}, true, false},
		{"a rebased commit", []string{base}, true, false},
		{"a second merge of the base", []string{"m1", base}, true, false},
		{"a merge of another branch", []string{reviewed, "x1"}, true, false},
		{"an octopus merge", []string{reviewed, base, "x1"}, true, false},
		{"a check git did not answer", []string{reviewed, base}, false, false},
	} {
		g := gitMerge{answered: tc.answered, base: base, ans: staging.MergeAnswer{HeadParents: tc.parents}}
		if got := g.headMerges(reviewed); got != tc.want {
			t.Errorf("%s: headMerges = %v, want %v", tc.name, got, tc.want)
		}
	}
	// The reviewed commit as the base commit: one parent alone is no merge of the two.
	if g := (gitMerge{answered: true, base: reviewed, ans: staging.MergeAnswer{HeadParents: []string{reviewed, "x1"}}}); g.headMerges(reviewed) {
		t.Error("the reviewed commit as the base commit: headMerges = true, want false")
	}
}

// bigResolution is liveComment's merge resolved with the PR's comment,
// master's code and 40 new lines of the PR's own inside the conflict
// region: the head differs from git's merge inside the region alone, and
// the push is past the delta check's size (rereview_min_lines 30) by git's
// answer and by the PR's own diff, so no wait for git's answer holds its
// re-review and it runs as a full re-review.
var bigResolution = func() string {
	var steps strings.Builder
	for i := range 40 {
		fmt.Fprintf(&steps, "    step_%02d!\n", i+1)
	}
	return strings.Replace(liveComment.resolved, "    campaign.rate.to_f\n", "    campaign.rate.to_f\n"+steps.String(), 1)
}()

// waiverLogged counts the log's lines that say the time rule waited out a
// push that only merges the base branch.
func waiverLogged(logs *syncBuffer) int {
	return strings.Count(logs.String(), "full_pass_after waits for a push of the PR's own code")
}

// The time rule's look at whether a push only merges the base branch costs
// GitHub no call on a repeat, and its log says it once per push (the GO
// review of 009e2e51, P3-1): it ran on every dispatch attempt, before the
// quiet hours and the other gates, and measured the push each time, one
// comparison of a push of the PR's own code and three of a base merge, also
// while gitWait held the round for git's answer, whose ticks ask the check
// alone. A push of the PR's own code that quiet hours hold (its full pass
// due), a base merge that quiet hours hold once git answered (a full
// re-review past the delta check's size), and a base merge whose delta
// check gitWait holds: at most one comparison over their ticks, none while
// gitWait holds the round, and the waiver logged once.
func TestTheTimeRuleAsksGitHubOncePerPush(t *testing.T) {
	storetest.Parallel(t)
	held := func(t *testing.T, h *harness, h2, gate string, ticks int) {
		t.Helper()
		before := h.gh.count("compare")
		for range ticks {
			pollPR(h, 30*time.Second, 2, h2)
		}
		if n := h.gh.count("compare") - before; n > 1 {
			t.Fatalf("%d comparisons over %d ticks of the hold, want at most one", n, ticks)
		}
		if n := len(h.rd.all()); n != 1 {
			t.Fatalf("%d rounds during the hold, want the review alone", n)
		}
		if g, _ := h.e.getKV(h.ctx, store.KVPRGate(h.pr(2).ID)); !strings.Contains(g, gate) {
			t.Fatalf("the PR's gate %q, want %q", g, gate)
		}
	}
	t.Run("a push of the PR's own code held by quiet hours", func(t *testing.T) {
		w := newGitWorld(t)
		_, h1, _ := w.pr("app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master)
		h2 := w.commit("guard", map[string]string{"app/models/coupon.rb": "class Coupon\n  def limit\n    5\n  end\nend\n"})
		h := pushSinceBaseline(t, w, h1, h2, ownPush, 13*time.Hour, 0)
		quietForEightHours(h)
		pollPR(h, 45*time.Minute, 2, h2) // past the quiet period and the re-review interval: the full pass is due, and held
		held(t, h, h2, "quiet hours", 20)
	})
	t.Run("a base merge held by quiet hours once git answered", func(t *testing.T) {
		var logs syncBuffer
		w := newGitWorld(t)
		h1, b3, h2 := conflictPush(t, w, "app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master, bigResolution)
		if beyond := w.beyondMerge(h1, b3, h2); len(beyond) != 1 || !inRegions(beyond[0].Patch) {
			t.Fatalf("the head against git's merge %+v, want a change inside the conflict region alone", beyond)
		}
		h := pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0, func(h *harness) { h.d.Logger = newTeeLogger(t, &logs) })
		quietForEightHours(h)
		pollPR(h, 45*time.Minute, 2, h2)
		held(t, h, h2, "quiet hours", 20)
		if n := waiverLogged(&logs); n != 1 {
			t.Fatalf("the waiver logged %d times, want once", n)
		}
	})
	t.Run("a base merge whose delta check gitWait holds", func(t *testing.T) {
		var logs syncBuffer
		w := newGitWorld(t)
		h1, b3, h2 := conflictPush(t, w, "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.reworded)
		c := w.client(nil)
		w.gate.hold("merge-tree")
		h := pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0, func(h *harness) {
			h.d.Merges = c
			h.d.Logger = newTeeLogger(t, &logs)
		})
		pollPR(h, 3*time.Hour, 2, h2) // past rereview_max_wait: the push is due however small, and gitWait holds it
		before := h.gh.count("compare")
		held(t, h, h2, "waits for git's check of the base merge", 10)
		if n := h.gh.count("compare") - before; n != 0 {
			t.Fatalf("%d comparisons while gitWait holds the round, want none", n)
		}
		w.gate.let()
		awaitMerge(t, c, staging.MergeQuery{Reviewed: h1, Base: b3, Head: h2})
		pollPR(h, time.Minute, 2, h2)
		if ins := h.rd.all(); len(ins) != 2 || ins[1].DeltaCheck == nil || ins[1].FullPass {
			t.Fatalf("%d rounds, the last's delta check %v, full pass %v: want the delta check alone",
				len(ins), ins[len(ins)-1].DeltaCheck != nil, ins[len(ins)-1].FullPass)
		}
		if n := waiverLogged(&logs); n != 1 {
			t.Fatalf("the waiver logged %d times, want once", n)
		}
	})
}

// quietForEightHours makes the harness's quiet hours begin an hour ago and
// end in eight: full re-reviews wait, delta checks run.
func quietForEightHours(h *harness) {
	now := h.clock.Now()
	h.cfg.Daemon.QuietHours = now.Add(-time.Hour).Format("15:04") + "-" + now.Add(8*time.Hour).Format("15:04")
}

// A comparison of the PR's own diff that fails at the time rule's look
// leaves GitHub's base commit unread, so git cannot answer: that is no
// final answer, and the next dispatch measures the push again (the GO
// review of 4534a357, P3-1). A base merge's delta check 13 hours after the
// baseline, in quiet hours: on the first dispatch GitHub fails master...head
// once, the full pass the time rule makes due waits for the quiet hours to
// end; on the next tick the comparison works, the push only merges the base
// branch, and the delta check runs at once.
func TestAComparisonThatFailsAtTheTimeRulesLookIsMadeAgain(t *testing.T) {
	w := newGitWorld(t)
	h1, _, h2 := conflictPush(t, w, "app/javascript/__tests__/widget.test.js", liveWidget.base, liveWidget.pr, liveWidget.master, liveWidget.reworded)
	h := pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0)
	quietForEightHours(h)
	h.gh.mu.Lock()
	listing := h.gh.files["master..."+h2]
	delete(h.gh.files, "master..."+h2) // the fake answers 404
	h.gh.mu.Unlock()
	pollPR(h, 45*time.Minute, 2, h2) // past the quiet period and the re-review interval
	if g, _ := h.e.getKV(h.ctx, store.KVPRGate(h.pr(2).ID)); len(h.rd.all()) != 1 || !strings.Contains(g, "quiet hours") {
		t.Fatalf("%d rounds, gate %q after the failed comparison: want the full pass waiting for the quiet hours to end", len(h.rd.all()), g)
	}
	h.gh.mu.Lock()
	h.gh.files["master..."+h2] = listing
	h.gh.mu.Unlock()
	pollPR(h, 30*time.Second, 2, h2)
	ins := h.rd.all()
	if len(ins) != 2 || ins[1].DeltaCheck == nil || ins[1].FullPass {
		t.Fatalf("%d rounds, the last's delta check %v, full pass %v: want the delta check at the next tick",
			len(ins), ins[len(ins)-1].DeltaCheck != nil, ins[len(ins)-1].FullPass)
	}
}

// The time rule's answer for a push is kept for that head alone (the GO
// review of 4534a357, P3-2): a base merge that only merges the base branch,
// its full re-review held by quiet hours, then a commit of the PR's own on
// top of it before the round starts. Its head is new, so the push is
// measured again, and once the quiet hours end the round is the full pass
// the time rule makes due.
func TestAnOwnCommitAfterAHeldBaseMergeGetsTheFullPass(t *testing.T) {
	w := newGitWorld(t)
	h1, _, h2 := conflictPush(t, w, "app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master, bigResolution)
	h := pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0)
	quietForEightHours(h)
	pollPR(h, 45*time.Minute, 2, h2)
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("%d rounds, want the base merge's re-review held by quiet hours", n)
	}
	if only, known := h.e.merges.onlyMerges(fmt.Sprintf("full_pass:%d:%s:%s", h.pr(2).ID, h1, h2), nil); !known || !only {
		t.Fatalf("the time rule's answer for the base merge: %v (kept %v), want that it only merges the base branch", only, known)
	}
	h3 := w.commit("guard", map[string]string{"app/models/coupon.rb": "class Coupon\n  def limit\n    5\n  end\nend\n"})
	w.push(h, h1, h3, true)
	pollPR(h, time.Minute, 2, h3)
	pollPR(h, 45*time.Minute, 2, h3)
	if n := len(h.rd.all()); n != 1 {
		t.Fatalf("%d rounds, want the re-review of the new head held by quiet hours", n)
	}
	pollPR(h, 8*time.Hour, 2, h3) // the quiet hours end
	ins := h.rd.all()
	if len(ins) != 2 || deref(h.pr(2).ReviewedSHA) != h3 {
		t.Fatalf("rounds = %d, reviewed %q: want the re-review of %s", len(ins), deref(h.pr(2).ReviewedSHA), h3[:7])
	}
	wantFullPass(t, "an own commit after a held base merge", ins[1])
	if _, rule, _ := fullPassWhyOf(t, h, 2); rule != "full_pass_after" {
		t.Fatalf("rule %q, want full_pass_after", rule)
	}
}

// While git's check runs, the time rule's answer is a guess (a round gitWait
// holds counts as one that only merges the base branch) and is never kept:
// once git answers that the head is a commit of the PR's own after the merge,
// inside the conflict region, the next dispatch plans the round by that
// answer, a full pass by the time rule, not the delta check gitWait held (the
// GO review of 4534a357, P3-2; the review's probe).
func TestAPendingGuessIsPlannedAgainByGitsAnswer(t *testing.T) {
	w := newGitWorld(t)
	h1, b3, _ := conflictPush(t, w, "app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master, liveComment.resolved)
	later := strings.Replace(liveComment.resolved, "    campaign.rate.to_f\n", "    log_rate!\n    campaign.rate.to_f.round(2)\n", 1)
	h2 := w.commit("own code in the region", map[string]string{"app/models/rate.rb": later})
	c := w.client(nil)
	w.gate.hold("merge-tree")
	h := pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0, func(h *harness) { h.d.Merges = c })
	pollPR(h, 3*time.Hour, 2, h2) // past rereview_max_wait: gitWait holds the look at the small delta
	if g, _ := h.e.getKV(h.ctx, store.KVPRGate(h.pr(2).ID)); len(h.rd.all()) != 1 || !strings.Contains(g, "waits for git's check of the base merge") {
		t.Fatalf("%d rounds, gate %q while git checks: want the round held for git's answer", len(h.rd.all()), g)
	}
	w.gate.let()
	awaitMerge(t, c, staging.MergeQuery{Reviewed: h1, Base: b3, Head: h2})
	pollPR(h, time.Minute, 2, h2)
	pollPR(h, time.Minute, 2, h2)
	ins := h.rd.all()
	if len(ins) != 2 {
		t.Fatalf("rounds = %d, want the re-review of %s", len(ins), h2[:7])
	}
	wantFullPass(t, "a commit of the PR's own in the region after the merge, once git answers", ins[1])
	if _, rule, _ := fullPassWhyOf(t, h, 2); rule != "full_pass_after" {
		t.Fatalf("rule %q, want full_pass_after", rule)
	}
}

// While git's check of a base merge runs, a re-review that no wait for
// git's answer holds (past the delta check's size by the PR's own diff, so
// no delta check and no look at a small delta) gets the full pass the time
// rule makes due: nothing tells yet that the push only merges the base
// branch, and the round starts at once (the GO review of 009e2e51, P3-4).
func TestALargeBaseMergePastFullPassAfterIsAFullPassWhileGitChecksIt(t *testing.T) {
	w := newGitWorld(t)
	h1, _, h2 := conflictPush(t, w, "app/models/rate.rb", liveComment.base, liveComment.pr, liveComment.master, bigResolution)
	c := w.client(nil)
	w.gate.hold("merge-tree")
	defer w.gate.let()
	h := pushSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0, func(h *harness) { h.d.Merges = c })
	if rec, ok := h.e.deltaRecord(h.ctx, h.pr(2).ID); !ok || !rec.GitPending || rec.Lines < 30 {
		t.Fatalf("delta record %+v, want one past the delta check's size while git's check runs", rec)
	}
	pollPR(h, 45*time.Minute, 2, h2)
	ins := h.rd.all()
	if len(ins) != 2 {
		t.Fatalf("rounds = %d, want the re-review of %s", len(ins), h2[:7])
	}
	wantFullPass(t, "a large base merge while git checks it", ins[1])
	if _, rule, _ := fullPassWhyOf(t, h, 2); rule != "full_pass_after" {
		t.Fatalf("rule %q, want full_pass_after", rule)
	}
}

// A base merge that git makes cleanly into the head's tree only merges the
// base branch, also on a watch whose skip_trivial_deltas leaves out base and
// so re-reviews it: the time rule makes no full pass of that re-review (the
// GO review of 009e2e51, P3-4).
func TestACleanBaseMergePastFullPassAfterOnAWatchWithoutBaseIsNoFullPass(t *testing.T) {
	w := newGitWorld(t)
	w.commit("b1", map[string]string{"lib/master.rb": "a = 1\n", "app/models/rate.rb": liveComment.base})
	w.git("checkout", "-qb", "pr")
	h1 := w.commit("h1", map[string]string{"app/models/rate.rb": liveComment.pr})
	w.git("checkout", "-q", "master")
	w.commit("b2", map[string]string{"lib/master.rb": "a = 2\n"})
	w.git("checkout", "-q", "pr")
	if !w.mergeMaster() {
		t.Fatal("the merge conflicts")
	}
	h2 := w.git("rev-parse", "HEAD")
	h, in := rereviewSinceBaseline(t, w, h1, h2, mergePush, 13*time.Hour, 0, func(h *harness) {
		h.cfg.Daemon.SkipTrivialDeltas = []string{DeltaComments, DeltaWhitespace, DeltaDocs, DeltaEmpty}
	})
	wantRule(t, h, "git", "adds nothing")
	if in.FullPass {
		t.Fatal("the re-review of the clean base merge is a full pass, want none")
	}
	if evs := approvalEvents(t, h, 2, "round.full_pass"); len(evs) != 0 {
		t.Fatalf("round.full_pass events %+v, want none", evs)
	}
}
