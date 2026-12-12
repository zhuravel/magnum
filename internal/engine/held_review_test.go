package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// heldBody is the body of the review a round holds: its verdict line
// first, as every magnum review's.
const heldBody = `Blocking: 1 problem must be fixed before merging.\n\nThank you for the export, @bob-rev.`

// holdsReview is a round script whose judge held its review with scope,
// as a strict round's does: its run verified as held, the review file and
// post_review --hold's held file in the head's review directory, and the
// round's result held with the post line that posts it later.
func holdsReview(h *harness, scope string) func(pipeline.RoundInput) (pipeline.RoundResult, error) {
	return func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		round, now := max(in.Round, 1), h.clock.Now()
		run, err := h.st.CreateRun(h.ctx, store.Run{PRID: in.PR.ID, Round: round, Role: "codex-judge", Kind: store.RunInitial, TargetSHA: in.TargetSHA,
			Identity: "talkable-app", ReviewerLogin: magnumApp, State: store.RunSubmitted, PromptText: "go", CreatedAt: now, SubmittedAt: &now})
		if err != nil {
			return failRound(h.t, err)
		}
		if err := h.st.TransitionRun(h.ctx, run.ID, nil, store.RunVerified, func(u *store.RunUpdate) {
			u.Set("ended_at", now)
			u.Set("outcome", pipeline.OutcomeHeld)
		}); err != nil {
			return failRound(h.t, err)
		}
		dir := h.e.d.Layout.ReviewDir("talkable", "talkable", in.PR.Number, in.TargetSHA)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return failRound(h.t, err)
		}
		review := filepath.Join(dir, "review.json")
		if err := os.WriteFile(review, []byte(`{"event":"REQUEST_CHANGES","body":"`+heldBody+`"}`), 0o600); err != nil {
			return failRound(h.t, err)
		}
		req := github.ReviewRequest{CommitID: in.TargetSHA, Event: "REQUEST_CHANGES", Body: heldBody}
		if _, err := postreview.WriteHeld(dir, postreview.Options{RunID: run.ID, HeadSHA: in.TargetSHA}, req); err != nil {
			return failRound(h.t, err)
		}
		post := []string{h.e.d.Layout.Binary(), "post-review", "--repo", "talkable/talkable", "--pr", itoa(int64(in.PR.Number)), "--head", in.TargetSHA,
			"--run-id", run.ID, "--login", magnumApp, "--review", review}
		return pipeline.RoundResult{Outcome: pipeline.OutcomeHeld, Round: round, TargetSHA: in.TargetSHA, JudgeRunID: run.ID, Event: "REQUEST_CHANGES",
			Held: &pipeline.HeldReview{Scope: scope, RunID: run.ID, Judge: "codex-judge", ReviewFile: review, Post: post}}, nil
	}
}

// heldPR runs PR #n at head, by an author outside the team, to a round
// that holds its review with scope split, and returns it parked.
func heldPR(h *harness, n int, head string) store.PR {
	h.t.Helper()
	h.rd.script = holdsReview(h, pipeline.ScopeSplit)
	h.open(prSpec{n: 1, head: "base1"})
	h.startup()
	h.tick()
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: n, head: head, author: "bob-rev"})
	h.tick()
	h.advance(5 * time.Minute)
	h.tick()
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) { return posted(in.TargetSHA, 0), nil }
	return h.wantState(n, store.PRNeedsAttention)
}

// heldFileOf is the held file of PR #n's review at head.
func heldFileOf(h *harness, n int, head string) string {
	return filepath.Join(h.e.d.Layout.ReviewDir("talkable", "talkable", n, head), postreview.HeldReviewFile)
}

// wantHoldGone fails unless PR #n keeps no held review: no row, no held
// file at head, no review_held attention, and drops review.held_dropped
// events, the last naming why.
func wantHoldGone(h *harness, n int, head string, drops int, why string) {
	h.t.Helper()
	pr := h.pr(n)
	if raw, ok := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID)); ok {
		h.t.Errorf("the held review's row stays: %s", raw)
	}
	if _, err := os.Stat(heldFileOf(h, n, head)); !os.IsNotExist(err) {
		h.t.Errorf("the held file stays (%v)", err)
	}
	if kind, _ := h.e.getKV(h.ctx, KVPRAttention(pr.ID)); kind == attention.KindReviewHeld {
		h.t.Error("the PR keeps its review_held attention")
	}
	if pr.State == store.PRNeedsAttention {
		h.t.Errorf("the PR stays in needs_attention: %s", deref(pr.LastError))
	}
	evs := h.events(eventHeldDropped)
	if len(evs) != drops || (drops > 0 && !strings.Contains(evs[len(evs)-1].Message, why)) {
		h.t.Fatalf("review.held_dropped events %+v, want %d, the last naming %q", evs, drops, why)
	}
}

// A strict round whose judge held its review (scope split) ends held:
// nothing posts, the registry keeps the held review (its row) beside the
// held file in the head's review directory, and the PR needs you with the
// kind review_held, whose words and urgent toast name the PR and the
// verdict ("review held: split"), with one round.held event. Its status
// comment shows the review in progress and never names the hold.
func TestAStrictRoundWithScopeSplitEndsHeldForTheOperator(t *testing.T) {
	h := newHarness(t, statusOn)
	pr := heldPR(h, 2, "b1")
	if !strings.HasPrefix(deref(pr.LastError), "review held: split: ") {
		t.Fatalf("last_error = %q", deref(pr.LastError))
	}
	if kind, _ := h.e.getKV(h.ctx, KVPRAttention(pr.ID)); kind != attention.KindReviewHeld {
		t.Fatalf("attention = %q", kind)
	}
	raw, _ := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID))
	held, ok := ParseScopeHold(raw)
	if !ok || held.Scope != pipeline.ScopeSplit || held.Head != "b1" || held.Identity != "talkable-app" || held.Judge != "codex-judge" ||
		!slices.Contains(held.Post, "post-review") || slices.Contains(held.Post, "--hold") {
		t.Fatalf("held review row = %s", raw)
	}
	if f, ok := postreview.ReadHeld(heldFileOf(h, 2, "b1")); !ok || f.RunID != held.Run {
		t.Fatalf("held file = %+v, %v", f, ok)
	}
	if got := toastsWith(h, "talkable#2 needs attention"); len(got) != 1 || !strings.Contains(got[0], "review held: split") {
		t.Fatalf("toasts = %q", got)
	}
	if evs := h.events(eventRoundHeld); len(evs) != 1 {
		t.Fatalf("round.held events %+v", evs)
	}
	if got := h.created(); len(got) != 0 {
		t.Fatalf("a held round posted: %q", got)
	}
	h.advance(2 * time.Minute)
	h.tick()
	body := h.statusComment(2).body
	if !strings.Contains(body, "- [x] In progress") || strings.Contains(strings.ToLower(body), "held") || strings.Contains(body, "split") {
		t.Fatalf("status comment:\n%s", body)
	}
}

// A push to the PR drops its held review: the row, the file and the
// needs-you item go with one review.held_dropped event, and the new head
// is reviewed.
func TestAPushDropsTheHeldReview(t *testing.T) {
	h := newHarness(t)
	heldPR(h, 2, "b1")
	authoredPush(h, time.Minute, prSpec{n: 2, head: "b2", author: "bob-rev"})
	wantHoldGone(h, 2, "b1", 1, "a push moved the head to b2")
}

// A close on GitHub drops the held review, as a push does.
func TestACloseDropsTheHeldReview(t *testing.T) {
	h := newHarness(t)
	heldPR(h, 2, "b1")
	h.closeOnGitHub(2, "CLOSED", prSpec{n: 1, head: "base1"})
	wantHoldGone(h, 2, "b1", 1, "the PR was closed")
}

// A newer review round (`magnum review`, the board's r) drops the held
// review once, before it reviews the head again: at its start, also when
// the poll that would have seen the PR leave the hold failed.
func TestANewerRoundDropsTheHeldReview(t *testing.T) {
	h := newHarness(t)
	heldPR(h, 2, "b1")
	rounds := len(h.rd.all())
	id := h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.handle()
	if r := h.request(id); r.State != store.RequestDone {
		t.Fatalf("review request %s: %s", r.State, deref(r.Result))
	}
	h.gh.radarErr = errors.New("GitHub is down")
	_ = h.e.Tick(h.ctx) // the poll fails; the dispatch starts the forced round
	h.settle()
	if len(h.rd.all()) != rounds+1 {
		t.Fatalf("rounds = %d, want %d", len(h.rd.all()), rounds+1)
	}
	wantHoldGone(h, 2, "b1", 1, "a newer review round started")
	h.wantState(2, store.PRReviewed)
}

// A PR that leaves the hold another way (`magnum ignore`) loses its held
// review at the next poll after the stop.
func TestAnIgnoreDropsTheHeldReview(t *testing.T) {
	h := newHarness(t)
	heldPR(h, 2, "b1")
	id := h.enqueue(ReqIgnore, TargetPayload{PRTarget: PRTarget{Ref: "2"}})
	h.tick() // the stop holds the PR through this tick's poll
	if r := h.request(id); r.State != store.RequestDone {
		t.Fatalf("ignore request %s: %s", r.State, deref(r.Result))
	}
	h.advance(time.Minute)
	h.tick()
	wantHoldGone(h, 2, "b1", 1, "the PR left the hold")
}

// A push during the round that held the review leaves no hold: the file
// goes with one review.held_dropped event, and the new head waits for its
// review.
func TestAPushDuringTheHoldingRoundDropsTheHoldAtOnce(t *testing.T) {
	h := newHarness(t)
	hold := holdsReview(h, pipeline.ScopeRedo)
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		res, err := hold(in)
		if err == nil {
			err = h.pushed(in.PR.Number, "b2")
		}
		return res, err
	}
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.tick()
	wantHoldGone(h, 2, "b1", 1, "a push moved the head to b2 during the round")
}

// A held round whose result names no review it can post (no held review,
// a post line that runs another command, a review file that is no
// absolute path) keeps no hold: the PR needs attention as a judge that
// posted nothing does.
func TestAHeldRoundWithoutAPostableReviewNeedsAttention(t *testing.T) {
	storetest.Parallel(t)
	for name, edit := range map[string]func(*pipeline.RoundResult){
		"no held review":  func(r *pipeline.RoundResult) { r.Held = nil },
		"another command": func(r *pipeline.RoundResult) { r.Held.Post[1] = "fix" },
		"relative file":   func(r *pipeline.RoundResult) { r.Held.ReviewFile = "review.json" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			hold := holdsReview(h, pipeline.ScopeDecision)
			h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
				res, err := hold(in)
				edit(&res)
				return res, err
			}
			pr := h.queuedPR(2, "b1")
			h.advance(5 * time.Minute)
			h.tick()
			h.wantState(2, store.PRNeedsAttention)
			if kind, _ := h.e.getKV(h.ctx, KVPRAttention(pr.ID)); kind != pipeline.OutcomeNeedsAttention {
				t.Fatalf("attention = %q", kind)
			}
			if _, ok := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID)); ok {
				t.Fatal("a held review was kept")
			}
		})
	}
}

// A PR that moved on before the park (an ignore during the round made it
// ineligible) keeps
// no held review either.
func TestAPRThatMovedOnDuringTheHoldingRoundKeepsNoHold(t *testing.T) {
	h := newHarness(t)
	hold := holdsReview(h, pipeline.ScopeSplit)
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		res, err := hold(in)
		if err == nil {
			err = h.st.TransitionPR(h.ctx, in.PR.ID, nil, store.PRIneligible, nil)
		}
		return res, err
	}
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.tick()
	wantHoldGone(h, 2, "b1", 1, "the PR moved on before the hold")
}

// postsHeld is a post_review that posts review id, recording each call.
func postsHeld(id int64, calls *[]execx.Cmd) execx.Rule {
	return execx.Rule{Prefix: []string{}, Fn: func(c execx.Cmd) (execx.Result, error) {
		*calls = append(*calls, c)
		out, _ := json.Marshal(postreview.Outcome{Status: postreview.StatusPosted, ReviewID: id, ReviewURL: prURL2 + "#pullrequestreview-" + itoa(id)})
		return execx.Result{Stdout: out}, nil
	}}
}

// P, then y bound to the head, posts the held review once, as the PR's
// identity, with the stored post_review line without the hold flag and the
// run named in MAGNUM_POST_HELD (post_review refuses any other post of a
// held run): the row and the file go, the held run
// records the review, and the PR goes back in line at once, its attention
// gone, so the next round adopts the review; a second P finds no held
// review and posts nothing.
func TestTheBoardKeyPostsTheHeldReviewOnceOnTheStoredHead(t *testing.T) {
	var calls []execx.Cmd
	h := newHarness(t, func(h *harness) { h.d.Runner = &execx.Fake{Rules: []execx.Rule{postsHeld(907, &calls)}} })
	pr := heldPR(h, 2, "b1")
	raw, _ := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID))
	held, _ := ParseScopeHold(raw)

	id := h.enqueue(ReqPostHeld, PostHeldPayload{PRTarget: PRTarget{Ref: "2"}, Head: "b1"})
	h.handle()
	if r := h.request(id); r.State != store.RequestDone || !strings.Contains(deref(r.Result), "review 907") {
		t.Fatalf("post request %s: %s", r.State, deref(r.Result))
	}
	if len(calls) != 1 {
		t.Fatalf("post_review ran %d times", len(calls))
	}
	c := calls[0]
	args := append([]string{c.Name}, c.Args...)
	if c.Name != h.e.d.Layout.Binary() || slices.Contains(args, "--hold") || !slices.Equal(args, held.Post) || !c.Mutates ||
		c.Env["GH_CONFIG_DIR"] != "/state/gh/talkable-app" || c.Env[postreview.PostHeldEnv] != held.Run {
		t.Fatalf("post_review = %+v", c)
	}
	pr = h.pr(2)
	if pr.State != store.PRQueued || pr.NextEligibleAt == nil {
		t.Fatalf("after the post: %s (%s)", pr.State, deref(pr.LastError))
	}
	if _, ok := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID)); ok {
		t.Error("the held review's row stays")
	}
	if kind, _ := h.e.getKV(h.ctx, KVPRAttention(pr.ID)); kind != "" {
		t.Errorf("attention = %q", kind)
	}
	if at, ok := h.e.lateResultWait(h.ctx, pr); !ok || at.IsZero() {
		t.Error("no late result puts the PR past the re-review rules")
	}
	run, err := h.st.RunByID(h.ctx, held.Run)
	if err != nil || run.ReviewID == nil || *run.ReviewID != 907 {
		t.Fatalf("held run = %+v, %v", run, err)
	}
	if evs := h.events(eventHeldPosted); len(evs) != 1 {
		t.Fatalf("review.held_posted events %+v", evs)
	}

	again := h.enqueue(ReqPostHeld, PostHeldPayload{PRTarget: PRTarget{Ref: "2"}, Head: "b1"})
	h.handle()
	if r := h.request(again); r.State != store.RequestFailed || !strings.Contains(deref(r.Result), "holds no review") {
		t.Fatalf("second post request %s: %s", r.State, deref(r.Result))
	}
	if len(calls) != 1 {
		t.Fatalf("post_review ran %d times", len(calls))
	}
}

// A post bound to another head than the held review's is refused and
// keeps the hold; one on a head that moved on GitHub since (the registry
// not yet told) is refused with the reason and drops the hold; neither
// posts.
func TestTheBoardKeyRefusesAPostOnAMovedHead(t *testing.T) {
	var calls []execx.Cmd
	h := newHarness(t, func(h *harness) { h.d.Runner = &execx.Fake{Rules: []execx.Rule{postsHeld(908, &calls)}} })
	pr := heldPR(h, 2, "b1")

	id := h.enqueue(ReqPostHeld, PostHeldPayload{PRTarget: PRTarget{Ref: "2"}, Head: "b0"})
	h.handle()
	if r := h.request(id); r.State != store.RequestFailed || !strings.Contains(deref(r.Result), "named head b0") {
		t.Fatalf("post request %s: %s", r.State, deref(r.Result))
	}
	if _, ok := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID)); !ok {
		t.Fatal("a refused question dropped the hold")
	}

	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2", author: "bob-rev"}) // on GitHub, before any poll
	id = h.enqueue(ReqPostHeld, PostHeldPayload{PRTarget: PRTarget{Ref: "2"}, Head: "b1"})
	h.handle()
	if r := h.request(id); r.State != store.RequestFailed || !strings.Contains(deref(r.Result), "a push moved the head to b2") {
		t.Fatalf("post request %s: %s", r.State, deref(r.Result))
	}
	if len(calls) != 0 {
		t.Fatalf("post_review ran %d times", len(calls))
	}
	wantHoldGone(h, 2, "b1", 1, "a push moved the head to b2")
}

// P checks the held review again, since its judge may have edited it: a
// body that no longer starts with its verdict line is refused before
// post_review runs, and a file post_review refuses (an inline comment off
// the diff) is refused with its reasons; both keep the hold and its
// attention, so T can fix it, and post nothing.
func TestTheBoardKeyChecksTheHeldReviewAgainBeforeItPosts(t *testing.T) {
	var calls []execx.Cmd
	refuses := execx.Rule{Prefix: []string{}, Fn: func(c execx.Cmd) (execx.Result, error) {
		calls = append(calls, c)
		out, _ := json.Marshal(postreview.Outcome{Status: postreview.StatusInvalidAnchors,
			InvalidAnchors: []postreview.BadAnchor{{Path: "app/models/coupon.rb", Line: 90, Side: "RIGHT", Why: "not in the diff"}}})
		return execx.Result{Stdout: out, Code: 2}, nil
	}}
	h := newHarness(t, func(h *harness) { h.d.Runner = &execx.Fake{Rules: []execx.Rule{refuses}} })
	pr := heldPR(h, 2, "b1")
	raw, _ := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID))
	held, _ := ParseScopeHold(raw)
	post := func(want string) {
		t.Helper()
		id := h.enqueue(ReqPostHeld, PostHeldPayload{PRTarget: PRTarget{Ref: "2"}, Head: "b1"})
		h.handle()
		if r := h.request(id); r.State != store.RequestFailed || !strings.Contains(deref(r.Result), want) ||
			!strings.Contains(deref(r.Result), "nothing was posted; T on the board has its judge fix it") {
			t.Fatalf("post request %s: %s; want %q", r.State, deref(r.Result), want)
		}
		h.wantState(2, store.PRNeedsAttention)
		if _, ok := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID)); !ok {
			t.Fatal("a refused post dropped the hold")
		}
		if kind, _ := h.e.getKV(h.ctx, KVPRAttention(pr.ID)); kind != attention.KindReviewHeld {
			t.Fatalf("attention = %q", kind)
		}
	}

	if err := os.WriteFile(held.ReviewFile, []byte(`{"event":"REQUEST_CHANGES","body":"Hello @bob-rev, thank you.\n\nBlocking: 1 problem."}`), 0o600); err != nil {
		t.Fatal(err)
	}
	post("does not start with its verdict line")
	if len(calls) != 0 {
		t.Fatalf("post_review ran %d times on a body without its verdict line", len(calls))
	}

	if err := os.WriteFile(held.ReviewFile, []byte(`{"event":"REQUEST_CHANGES","body":"`+heldBody+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	post("app/models/coupon.rb:90 not in the diff")
	if len(calls) != 1 {
		t.Fatalf("post_review ran %d times", len(calls))
	}
	if evs := h.events(eventHeldPosted); len(evs) != 0 {
		t.Fatalf("review.held_posted events %+v", evs)
	}
}

// T gives the judge that held the review one prompt in the round of the
// hold: it names the review file and the post_review line with the hold
// flag that checks it, and posts nothing.
func TestTheEditKeyPromptsTheJudgeOfTheHeldReview(t *testing.T) {
	h := newHarness(t)
	pr := heldPR(h, 2, "b1")
	raw, _ := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID))
	held, _ := ParseScopeHold(raw)
	var prompt string
	h.ag.mu.Lock()
	h.ag.onSubmit = func(run store.Run, text string) {
		if run.Kind == store.RunNudge {
			prompt = text
		}
	}
	h.ag.mu.Unlock()

	id := h.enqueue(ReqTalkHeld, TalkHeldPayload{PRTarget: PRTarget{Ref: "2"}})
	h.handle()
	if r := h.request(id); r.State != store.RequestDone {
		t.Fatalf("talk request %s: %s", r.State, deref(r.Result))
	}
	if !slices.Contains(h.ag.all(), "new_run:"+itoa(pr.ID)+":codex-judge:nudge:"+itoa(int64(held.Round))) {
		t.Fatalf("agents calls %q", h.ag.all())
	}
	if !strings.Contains(prompt, held.ReviewFile) || !strings.Contains(prompt, "--hold") || !strings.Contains(prompt, "Post nothing") {
		t.Fatalf("edit prompt:\n%s", prompt)
	}
	h.wantState(2, store.PRNeedsAttention)
	if _, ok := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID)); !ok {
		t.Fatal("the edit dropped the hold")
	}
}

// The edit prompt is one any agent kind takes, a Claude judge's as a
// Codex one's: on a flagged PR, whose rounds the judge in reserve
// (claude-judge) judges, T on its held review starts that judge and
// prompts it, with no question tool and no hook in the prompt.
func TestTheEditKeyPromptsAClaudeJudgeToo(t *testing.T) {
	h := newHarness(t)
	pr := heldPR(h, 2, "b1")
	h.flagOwn(2)
	raw, _ := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID))
	held, _ := ParseScopeHold(raw)
	held.Judge = "claude-judge"
	b, _ := json.Marshal(held)
	if err := h.st.SetKV(h.ctx, KVPRScopeHold(pr.ID), string(b)); err != nil {
		t.Fatal(err)
	}
	var prompt string
	h.ag.mu.Lock()
	h.ag.onSubmit = func(run store.Run, text string) {
		if run.Kind == store.RunNudge {
			prompt = text
		}
	}
	h.ag.mu.Unlock()

	id := h.enqueue(ReqTalkHeld, TalkHeldPayload{PRTarget: PRTarget{Ref: "2"}})
	h.handle()
	if r := h.request(id); r.State != store.RequestDone {
		t.Fatalf("talk request %s: %s\n%q", r.State, deref(r.Result), h.ag.all())
	}
	calls := h.ag.all()
	if !slices.Contains(calls, "new_run:"+itoa(pr.ID)+":claude-judge:nudge:"+itoa(int64(held.Round))) {
		t.Fatalf("agents calls %q: want claude-judge prompted", calls)
	}
	if !strings.Contains(prompt, "--hold") || strings.Contains(prompt, "AskUserQuestion") {
		t.Fatalf("edit prompt:\n%s", prompt)
	}
}

// T on a held review whose judge was parked meanwhile restores the judge
// first, resuming its conversation, as `magnum open` does, then prompts it;
// the hold stands through the next poll.
func TestTheEditKeyResumesAParkedJudge(t *testing.T) {
	h := newHarness(t)
	pr := heldPR(h, 2, "b1")
	if err := h.ag.Park(h.ctx, pr); err != nil { // the idle park
		t.Fatal(err)
	}
	id := h.enqueue(ReqTalkHeld, TalkHeldPayload{PRTarget: PRTarget{Ref: "2"}})
	h.handle()
	if r := h.request(id); r.State != store.RequestDone {
		t.Fatalf("talk request %s: %s", r.State, deref(r.Result))
	}
	calls := h.ag.all()
	start := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "start:"+itoa(pr.ID)+":codex-judge:") })
	nudge := slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, "submit:codex-judge:nudge:") })
	if start < 0 || nudge < start {
		t.Fatalf("agents calls %q: want the judge resumed, then prompted", calls)
	}
	h.advance(time.Minute) // the restore pins the PR; the next poll keeps the hold
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	if _, ok := h.e.getKV(h.ctx, KVPRScopeHold(pr.ID)); !ok {
		t.Fatal("the restore dropped the hold")
	}
}

// A completion of a review (complete.go) whose judge holds its review is
// held as any round's, and no failed completion.
func TestAHeldCompletionIsNoFailedOne(t *testing.T) {
	h, plan := newAutoHarness(t, approvesAsAlice)
	plan.set(2, missedBusy, cleanRound)
	h.firstRound("b1")
	h.wantState(2, store.PRRereviewPending)
	h.rd.script = holdsReview(h, pipeline.ScopeSplit)
	h.tick()
	if n := len(h.rd.all()); n != 2 || h.rd.all()[1].Complete == nil {
		t.Fatalf("rounds = %d, want the completion", n)
	}
	h.wantState(2, store.PRNeedsAttention)
	if evs := approvalEvents(t, h, 2, "pr.complete_failed"); len(evs) != 0 {
		t.Fatalf("pr.complete_failed events %+v", evs)
	}
}
