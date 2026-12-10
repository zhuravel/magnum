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
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// fakeMagnumRequests is magnum's requests table as the fix lane writes it
// (MagnumRequests): each request, its kind and payload, and the kicks. A
// review request with a FixRef registers its re-review in the fake
// registry (pending, unless answer says otherwise). cut makes that many
// next writes land and then fail, as a restart between the insert and the
// lane's record of the id; err fails every write, writing nothing;
// onEnqueue runs at each write, before it.
type fakeMagnumRequests struct {
	mu        sync.Mutex
	fixes     *fakeMagnumFixes
	reqs      []magnumRequest
	kicks     int
	cut       int
	err       error
	answer    func(kind string) (state, words string)
	onEnqueue func(kind string)
	// attention, when set, is magnum's answer to each attention request the
	// lane writes (fakeMagnumFixes.MagnumAnswer reads it by the request's
	// id); without it, magnum has not answered one yet.
	attention func(p fixwork.AttentionPayload) (state, words string)
	// codexFlag, when set, is magnum's answer to each codex-flag request
	// the factory writes, as attention's; without it, magnum has not
	// answered one yet.
	codexFlag func(p engine.CodexFlagPayload) (state, words string)
}

// magnumRequest is one request the fix lane wrote: its id, kind and
// payload as JSON.
type magnumRequest struct {
	id      int64
	kind    string
	payload string
}

func (m *fakeMagnumRequests) EnqueueRequest(_ context.Context, kind string, payload any) (int64, error) {
	m.mu.Lock()
	on := m.onEnqueue
	m.mu.Unlock()
	if on != nil {
		on(kind)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return 0, m.err
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	id := int64(100 + len(m.reqs))
	m.reqs = append(m.reqs, magnumRequest{id: id, kind: kind, payload: string(b)})
	if p, ok := payload.(engine.ReviewPayload); ok && kind == engine.ReqReview && p.FixRef != nil {
		state, words := store.RequestPending, ""
		if m.answer != nil {
			state, words = m.answer(kind)
		}
		m.fixes.mu.Lock()
		m.fixes.rereviews[*p.FixRef] = &fakeReReview{request: id, state: state, answer: words}
		m.fixes.mu.Unlock()
	}
	if p, ok := payload.(fixwork.AttentionPayload); ok && kind == fixwork.ReqFixAttention && m.attention != nil {
		state, words := m.attention(p)
		m.fixes.mu.Lock()
		m.fixes.answers[id] = MagnumAnswer{State: state, Answer: words}
		m.fixes.mu.Unlock()
	}
	if p, ok := payload.(engine.CodexFlagPayload); ok && kind == engine.ReqCodexFlag && m.codexFlag != nil {
		state, words := m.codexFlag(p)
		m.fixes.mu.Lock()
		m.fixes.answers[id] = MagnumAnswer{State: state, Answer: words}
		m.fixes.mu.Unlock()
	}
	if m.cut > 0 {
		m.cut--
		return 0, errors.New("signal: killed (the restart cut the write's answer)")
	}
	return id, nil
}

func (m *fakeMagnumRequests) KickDaemon() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kicks++
	return 4242, nil
}

// ofKind are the requests of kind the lane wrote.
func (m *fakeMagnumRequests) ofKind(kind string) []magnumRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []magnumRequest
	for _, r := range m.reqs {
		if r.kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// attentions are the fix_attention requests the lane wrote, decoded.
func (m *fakeMagnumRequests) attentions(t *testing.T) []fixwork.AttentionPayload {
	t.Helper()
	var out []fixwork.AttentionPayload
	for _, r := range m.ofKind(fixwork.ReqFixAttention) {
		var p fixwork.AttentionPayload
		if err := json.Unmarshal([]byte(r.payload), &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// settleRig is a fix harness with what the settle reads and writes: the
// checkout's HEAD as git answers it (head; the fixer's push headB unless a
// test moves it), the PR's head on GitHub (gh) and magnum's requests table
// (reqs), the checkout's folder on disk, and the PR's threads on GitHub as
// the poll identity reads them (threads).
type settleRig struct {
	*harness
	fixes   *fakeMagnumFixes
	gh      *fixGitHub
	reqs    *fakeMagnumRequests
	threads *fakeThreads
	replies *fakeReplies
	mu      sync.Mutex
	head    string
}

func newSettleRig(t *testing.T, edit ...func(d *Deps)) *settleRig {
	t.Helper()
	r := &settleRig{gh: &fixGitHub{head: headA}, head: headB, threads: newFakeThreads()}
	r.replies = &fakeReplies{threads: r.threads}
	git := gitx.New(&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"git"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if !slices.Contains(c.Args, "rev-parse") {
			return execx.Result{}, fmt.Errorf("the fix lane's settle runs no git %v", c.Args)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		return execx.Result{Stdout: []byte(r.head + "\n")}, nil
	}}}})
	r.harness, r.fixes = fixHarness(t, append([]func(d *Deps){func(d *Deps) {
		d.GitHub = r.gh
		d.Git = git
		d.Threads = r.threads
		d.Replies = r.replies
	}}, edit...)...)
	r.replies.cfg, r.replies.now = r.cfg, r.clock.Now
	r.reqs = &fakeMagnumRequests{fixes: r.fixes}
	r.deps.MagnumRequests = r.reqs
	r.e.d.MagnumRequests = r.reqs
	if err := os.MkdirAll(r.layout.FactoryCheckout("example/shop", 7), 0o700); err != nil {
		t.Fatal(err)
	}
	r.magnumThreads(headA, 2101)
	return r
}

// magnumThreads writes magnum's threads file of its review at head: one
// thread of its own per comment id, at app/models/offer.rb:42 and on.
func (r *settleRig) magnumThreads(head string, ids ...int64) {
	r.t.Helper()
	var threads []agents.ReviewThread
	for i, id := range ids {
		threads = append(threads, agents.ReviewThread{CommentID: id, Location: fmt.Sprintf("app/models/offer.rb:%d", 42+i)})
	}
	b, err := json.Marshal(threads)
	if err != nil {
		r.t.Fatal(err)
	}
	dir := r.layout.ReviewDir("example", "shop", 7, head)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pipeline.ThreadsFile), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// restart is the harness's restart, the writer kept.
func (r *settleRig) restart() {
	r.t.Helper()
	r.harness.restart()
	r.e.d.MagnumRequests = r.reqs
}

// setPRHead makes GitHub show head as the PR's head, err fail its reads.
func (r *settleRig) setPRHead(head string, err error) {
	r.gh.mu.Lock()
	defer r.gh.mu.Unlock()
	r.gh.head, r.gh.headErr = head, err
}

// report writes the report of the fixer's run: the commits it lists as
// pushed ("" for nothing), its replied line and its Needs you entries.
func (r *settleRig) report(run string, pushed []string, needs ...string) string {
	r.t.Helper()
	path := r.reportOf(run)
	p := "nothing"
	if len(pushed) > 0 {
		var lines []string
		for _, c := range pushed {
			lines = append(lines, c+" Fix the finding")
		}
		p = strings.Join(lines, "\n")
	}
	n := "none"
	if len(needs) > 0 {
		n = "- " + strings.Join(needs, "\n- ")
	}
	text := agents.ReportMarker(run) + "\n## Pushed\n" + p + "\n## Replied\n2 threads (2 fixed, 0 already fixed, 0 not a bug, 0 won't fix)\n" +
		"## Needs you\n" + n + "\n"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

// reportOf is the report path of the fixer's run (the fake runtime's).
func (r *settleRig) reportOf(run string) string {
	return r.rt.fixer.reportDir + "/reviews/factory-fix/fix/" + run + "/fix-report.md"
}

// pushedTurn starts the fixer's turn on shopPR, writes its report of a push
// of headB, ends its run and moves GitHub's head to headB; it returns the
// work and the run.
func (r *settleRig) pushedTurn(needs ...string) (registry.PRWork, string) {
	r.t.Helper()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, []string{headB[:7]}, needs...)
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	return w, run
}

// loop is PR work id's loop record.
func (r *settleRig) loop(id int64) fixLoop {
	r.t.Helper()
	l, ok, err := r.e.readLoop(r.work(id))
	if err != nil || !ok {
		r.t.Fatalf("PR work %d has no loop record: %v, %v", id, ok, err)
	}
	return l
}

// The settle of a turn T4a.1's build left held, waiting for its settle
// (turn.json in state settle_pending, the work held with no lease): the
// new build settles it from its record once, after a restart too, under
// the lease and a fresh read of the owner row: the push confirmed, one
// fix.pushed, one forced re-review asked of magnum with its FixRef, the
// loop in reviewing; a second restart and more ticks settle nothing again.
func TestAFixersTurnSettlesOnceAcrossARestart(t *testing.T) {
	r := newSettleRig(t)
	r.fixes.handOver(shopPR)
	w := r.queueFix(shopPR, headA)
	run := "r-fix-legacy"
	report := r.report(run, []string{headB[:7]})
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, []string{registry.PRWorkQueued}, registry.PRWorkHeld, func(u *registry.PRWorkUpdate) { u.Worked() }); err != nil {
		t.Fatal(err)
	}
	legacy := map[string]any{"work": w.ID, "cycle": 1, "run": run, "report": report, "checkout": "fix-example/shop#7",
		"checkout_path": r.layout.FactoryCheckout("example/shop", 7), "head_before": headA, "identity": "fixer-app", "timeout": int64(time.Hour),
		"started": t0.Add(-time.Hour), "ended": t0.Add(-time.Minute), "state": "settle_pending", "head_after": headB, "pr_head": headB, "pushed": headB}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(r.e.turnPath(w)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.e.turnPath(w), b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.setPRHead(headB, nil)
	r.restart()
	r.fixTick()
	r.restart()
	r.fixTick()
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.restart()
	r.fixTick()
	if evs := r.eventsWith("fix.pushed", "the head is bbbbbbb"); len(evs) != 1 {
		t.Fatalf("fix.pushed %+v, want the legacy turn's push settled once", r.events(0, "fix.pushed"))
	}
	reqs := r.reqs.ofKind(engine.ReqReview)
	want := fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}
	if len(reqs) != 1 || !strings.Contains(reqs[0].payload, `"fix_ref":{"work":`+fmt.Sprint(w.ID)+`,"cycle":1,"head":"`+headB+`"}`) {
		t.Fatalf("review requests %+v, want one naming %+v", reqs, want)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkReviewing || got.Head != headB || got.LeaseHolder != "" {
		t.Fatalf("the settled loop is %s at %s, lease %q; want reviewing at the push, no lease", got.Phase, got.Head, got.LeaseHolder)
	}
	if len(r.rt.fixerStarts()) != 0 {
		t.Fatalf("%d fixers started over a turn that only waited for its settle", len(r.rt.fixerStarts()))
	}
}

// A fixer's turn that pushed nothing and left you nothing ends its loop
// quietly, idle, with fix.ended in the words `magnum fix --wait` tells
// that end by (PushedNothingEnd, after the work's key), after the turn's
// fix.replied, whose words it says beside "pushed nothing".
func TestAQuietEndSaysItPushedNothingInTheFollowersWords(t *testing.T) {
	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
		t.Fatalf("the loop is %s, want it ended quietly", got)
	}
	ended, replied := r.events(0, "fix.ended"), r.events(0, "fix.replied")
	if len(ended) != 1 || !strings.HasPrefix(ended[0].Text, workKey(w)+": "+PushedNothingEnd) {
		t.Fatalf("fix.ended %+v, want one starting %q", ended, workKey(w)+": "+PushedNothingEnd)
	}
	if len(replied) != 1 || replied[0].ID > ended[0].ID || !strings.HasPrefix(replied[0].Text, workKey(w)+": the fixer replied in 2 threads") {
		t.Fatalf("fix.replied %+v, want the turn's replies before the end", replied)
	}
	if l := r.loop(w.ID); l.Ended != "ended" {
		t.Errorf("the loop's record says it ended %q, want ended", l.Ended)
	}
}

// A push GitHub does not confirm settles late (the engine's late settle):
// GitHub not answering keeps the loop in fixing, said once
// (fix.push_confirming), for fixConfirmCap; then the fix fails as
// unconfirmed, the loop held for you with the attention raised. A tick
// that then finds exactly the pushed head as the PR's head settles it as
// pushed, once (fix.push_confirmed_late): the attention lifted, the forced
// re-review asked, the loop in reviewing.
func TestAPushTheFactoryCannotConfirmSettlesLate(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.pushedTurn()
	blip := &github.APIError{Status: 502, Message: "Bad Gateway"}
	r.setPRHead("", blip)
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkFixing || !got.Leased(r.clock.Now()) {
		t.Fatalf("while GitHub does not answer the loop is %s, lease %q; want fixing under the lease", got.Phase, got.LeaseHolder)
	}
	if evs := r.eventsWith("fix.push_confirming", "GitHub does not answer"); len(evs) != 1 {
		t.Fatalf("fix.push_confirming %+v, want it said once", r.events(0, "fix.push_confirming"))
	}
	for range 4 {
		r.clock.Add(8 * time.Minute)
		r.fixTick()
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkHeld {
		t.Fatalf("past the confirmation's cap the loop is %s, want held for you", got.Phase)
	}
	if evs := r.eventsWith("fix.failed", "push not confirmed on GitHub"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want the unconfirmed push named", r.events(0, "fix.failed"))
	}
	if a := r.reqs.attentions(t); len(a) != 1 || !a[0].Raise || a[0].Cause != causeFailed {
		t.Fatalf("attention requests %+v, want the failure raised", a)
	}
	if n := len(r.reqs.ofKind(engine.ReqReview)); n != 0 {
		t.Fatalf("%d re-reviews asked of an unconfirmed push", n)
	}
	r.setPRHead(headA, nil) // GitHub answers again, still at the head the turn began at: the push may come yet
	r.clock.Add(time.Hour)
	r.fixTick()
	r.setPRHead(headB, nil)
	r.restart()
	r.fixTick()
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	if evs := r.eventsWith("fix.push_confirmed_late", "after the fix failed for want of it"); len(evs) != 1 {
		t.Fatalf("fix.push_confirmed_late %+v, want one", r.events(0, "fix.push_confirmed_late"))
	}
	if a := r.reqs.attentions(t); len(a) != 2 || a[1].Raise || a[1].Why != a[0].Why {
		t.Fatalf("attention requests %+v, want the failure's lifted with its words", a)
	}
	if n := len(r.reqs.ofKind(engine.ReqReview)); n != 1 {
		t.Fatalf("%d re-reviews asked after the late settle, want one", n)
	}
	if got := r.work(w.ID); got.Phase != registry.PRWorkReviewing || got.Head != headB {
		t.Fatalf("after the late settle the loop is %s at %s, want reviewing at the push", got.Phase, got.Head)
	}
}

// The forced re-review the settle asks of magnum names the fixer's push by
// its FixRef (the work, the cycle and the pushed head): a review request
// for the PR with that FixRef, magnum's daemon woken, the loop's record
// keeping the request, and the loop in reviewing once magnum answered it.
func TestTheReReviewOfTheFixersPushNamesItsFixRef(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.pushedTurn()
	r.fixTick()
	reqs := r.reqs.ofKind(engine.ReqReview)
	if len(reqs) != 1 {
		t.Fatalf("review requests %+v, want one", r.reqs.reqs)
	}
	var p engine.ReviewPayload
	if err := json.Unmarshal([]byte(reqs[0].payload), &p); err != nil {
		t.Fatal(err)
	}
	want := fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}
	if p.Repo != "example/shop" || p.Number != 7 || p.FixRef == nil || *p.FixRef != want {
		t.Fatalf("the re-review request %+v, want example/shop#7 with FixRef %+v", p, want)
	}
	if r.reqs.kicks == 0 {
		t.Fatal("magnum's daemon was not woken for the request")
	}
	l := r.loop(w.ID)
	if l.ReReview == nil || l.ReReview.Ref != want || l.ReReview.Request != reqs[0].id {
		t.Fatalf("the loop's record of its re-review %+v, want request %d of %+v", l.ReReview, reqs[0].id, want)
	}
	r.fixes.mu.Lock()
	r.fixes.rereviews[want].state = store.RequestDone
	r.fixes.mu.Unlock()
	r.fixTick()
	if got := r.work(w.ID); got.Phase != registry.PRWorkReviewing || got.Head != headB || got.LeaseHolder != "" {
		t.Fatalf("after magnum took the request the loop is %s at %s, lease %q", got.Phase, got.Head, got.LeaseHolder)
	}
}

// magnum holds its rounds on a PR the factory fixes only while the factory's
// work is in phase fixing under a lease that runs (engine's holds(), which
// does not change), so the loop stays in fixing, its lease renewed, at
// every step from the fixer's push to the request of its re-review: each
// read of GitHub's head that confirms the push, each read of magnum's
// requests, and the write of the request itself see the phase magnum's
// holds() reads as fixing (the reviewer's P1 on T4a.2: a path that set
// pushing or local_review before the request would let the poll start a
// plain round on the push, with no FixRef and the own-PR interval). Once
// the request is written the loop stays in fixing until magnum's daemon
// answered it (the review of T4a.2, its P3-4: a magnum that answers at the
// second tick finds the loop still in fixing at the first, and the loop
// moves to reviewing only after the answer).
func TestMagnumStartsNoPlainRoundOnTheFixersPushBeforeItsReReview(t *testing.T) {
	for _, tc := range []struct {
		name  string
		drive func(r *settleRig, w registry.PRWork)
	}{
		{"a confirmation over several ticks", func(r *settleRig, _ registry.PRWork) {
			blip := &github.APIError{Status: 503, Message: "Service Unavailable"}
			r.setPRHead("", blip) // every one of them holds
			r.fixTick()
			r.clock.Add(time.Minute)
			r.setPRHead(headB, nil)
			r.fixTick()
		}},
		{"magnum answers at the second tick", func(r *settleRig, w registry.PRWork) {
			r.tick() // the settle, the confirmation and the request, in one tick
			if got := r.work(w.ID); got.Phase != registry.PRWorkFixing || !got.Leased(r.clock.Now()) {
				r.t.Fatalf("after its request and before magnum's answer the loop is %s, lease %q until %v; want fixing under a lease "+
					"that runs", got.Phase, got.LeaseHolder, got.LeaseUntil)
			}
			ref := fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}
			r.fixes.mu.Lock()
			if rr := r.fixes.rereviews[ref]; rr != nil {
				rr.state = store.RequestDone
			}
			r.fixes.mu.Unlock()
			r.clock.Add(time.Minute)
			r.tick()
			if got := r.work(w.ID); got.Phase != registry.PRWorkReviewing {
				r.t.Fatalf("after magnum's answer the loop is %s, want reviewing", got.Phase)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, _ := r.pushedTurn()
			type seen struct {
				step  string
				holds bool
			}
			var mu sync.Mutex
			var steps []seen
			enqueued := false
			look := func(step string) {
				cur, err := r.reg.PRWorkByID(context.Background(), w.ID)
				holds := err == nil && cur.Phase == registry.PRWorkFixing && cur.Leased(r.clock.Now())
				mu.Lock()
				defer mu.Unlock()
				if !enqueued {
					steps = append(steps, seen{step, holds})
				}
			}
			r.gh.mu.Lock()
			r.gh.onView = func() { look("GitHub's head") }
			r.gh.mu.Unlock()
			r.fixes.mu.Lock()
			r.fixes.onReReview = func() { look("magnum's requests") }
			r.fixes.mu.Unlock()
			r.reqs.mu.Lock()
			r.reqs.onEnqueue = func(kind string) {
				look("the request " + kind)
				if kind == engine.ReqReview {
					mu.Lock()
					enqueued = true
					mu.Unlock()
				}
			}
			r.reqs.mu.Unlock()
			tc.drive(r, w)
			mu.Lock()
			defer mu.Unlock()
			if !enqueued {
				t.Fatalf("no re-review requested; steps %+v", steps)
			}
			if !slices.ContainsFunc(steps, func(s seen) bool { return s.step == "the request "+engine.ReqReview }) ||
				!slices.ContainsFunc(steps, func(s seen) bool { return s.step == "GitHub's head" }) {
				t.Fatalf("steps %+v, want the confirmation's reads and the request among them", steps)
			}
			for _, s := range steps {
				if !s.holds {
					t.Fatalf("at %q magnum's holds() read no fixing under a lease (steps %+v): a plain round could start on the push", s.step, steps)
				}
			}
		})
	}
}

// A push GitHub shows late is looked at again (the review of T4a.2, its
// P3-4): GitHub moves a PR's head a moment after the push to its branch, so
// a confirmation that finds the head the turn began at looks again on the
// next ticks (fixPushLooks); here GitHub shows the old head twice and the
// push the third time, and the push settles with no fix.failed.
func TestAPushGitHubShowsLateIsLookedAtAgain(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.pushedTurn()
	r.setPRHead(headA, nil)
	r.tick() // the turn's end and the confirmation's first look: the old head
	r.clock.Add(time.Minute)
	r.tick() // its second look: the old head again
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("the push failed after GitHub showed the old head twice: %+v", evs)
	}
	r.setPRHead(headB, nil)
	r.clock.Add(time.Minute)
	r.tick() // its third look: the push
	if evs := r.eventsWith("fix.pushed", "the head is bbbbbbb"); len(evs) != 1 {
		t.Fatalf("fix.pushed %+v, want the push settled", r.events(0, "fix.pushed"))
	}
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("fix.failed %+v", evs)
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkFixing {
		t.Fatalf("the settled push's loop is %s, want fixing until magnum answers its re-review", got)
	}
	if n := len(r.reqs.ofKind(engine.ReqReview)); n != 1 {
		t.Fatalf("%d re-reviews asked, want the push's", n)
	}
}

// The re-review's request is an effect keyed by its FixRef (the work, the
// cycle and the pushed head): a restart that cut the write's answer, after
// magnum's table took the request and before the loop's record had its
// id, finds the request in magnum's table and asks no second one.
func TestTheReReviewRequestIsSentOnceAcrossAFactoryRestart(t *testing.T) {
	r := newSettleRig(t)
	w, _ := r.pushedTurn()
	r.reqs.mu.Lock()
	r.reqs.cut = 1
	r.reqs.mu.Unlock()
	r.fixTick()
	r.restart()
	r.fixTick()
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	reqs := r.reqs.ofKind(engine.ReqReview)
	if len(reqs) != 1 {
		t.Fatalf("%d review requests across the restart, want one", len(reqs))
	}
	if l := r.loop(w.ID); l.ReReview == nil || l.ReReview.Request != reqs[0].id {
		t.Fatalf("the loop's record of its re-review %+v, want the request %d found in magnum's table", l.ReReview, reqs[0].id)
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkReviewing {
		t.Fatalf("the loop is %s, want reviewing", got)
	}
}

// Every end of a loop that needs you raises the PR's attention on magnum's
// row by request (fixwork.ReqFixAttention: Raise, the end's words as its
// why, and its cause), with the factory's own alert (the reviewer's P2-4 on
// T4a.2): the fixer's calls (needs_you), the cap (capped, its words before
// the calls), a failed run (failed) and a re-review that did not post
// (failed).
func TestEveryEndThatNeedsYouRaisesThePRsAttentionByRequest(t *testing.T) {
	call := "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change"
	for _, tc := range []struct {
		name, cause, words string
		end                func(r *settleRig) registry.PRWork
	}{
		{"calls", causeNeedsYou, "fix: ", func(r *settleRig) registry.PRWork {
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.report(run, nil, call)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			return w
		}},
		{"the cap", causeCapped, "1 fix cycle, 1 finding left: ", func(r *settleRig) registry.PRWork {
			w, _ := r.pushedTurn(call)
			if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("cap", 1) }); err != nil {
				r.t.Fatal(err)
			}
			r.reReviewPosts(w, headB, [4]int{0, 0, 1, 0})
			return w
		}},
		{"a failed run", causeFailed, "the fixer's turn failed: its run is failed", func(r *settleRig) registry.PRWork {
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.rt.endFixer(run, store.RunFailed, "the prompt was rejected", false)
			r.fixTick()
			return w
		}},
		{"a re-review that did not post", causeFailed, "the re-review did not post (error)", func(r *settleRig) registry.PRWork {
			w, _ := r.pushedTurn()
			r.fixTick()
			r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "error", "")
			r.clock.Add(r.e.fixAnswerWait())
			r.fixTick()
			r.fixTick()
			return w
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w := tc.end(r)
			if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
				t.Fatalf("the loop is %s, want held for you", got)
			}
			a := r.reqs.attentions(t)
			if len(a) != 1 || !a[0].Raise || a[0].Cause != tc.cause || a[0].Repo != "example/shop" || a[0].Number != 7 ||
				!strings.Contains(a[0].Why, tc.words) {
				t.Fatalf("attention requests %+v, want one raise of cause %s whose why holds %q", a, tc.cause, tc.words)
			}
			if tc.cause != causeFailed && !strings.Contains(a[0].Why, "#discussion_r2101") {
				t.Fatalf("the why %q, want the call named by its thread's link", a[0].Why)
			}
			if tc.cause == causeCapped && !strings.HasPrefix(a[0].Why, tc.words) {
				t.Fatalf("the why %q, want the cap's words first", a[0].Why)
			}
			if evs := r.eventsWith("alert", "example/shop#7 needs you"); len(evs) != 1 {
				t.Fatalf("alerts %+v, want one", r.events(0, "alert"))
			}
			if l := r.loop(w.ID); l.Attention == nil || l.Attention.Why != a[0].Why || l.Attention.Request == 0 {
				t.Fatalf("the loop's record of its attention %+v", l.Attention)
			}
		})
	}
}

// An attention raise that fails is sent again (the review of T4a.2, its
// P3-6): the loop's end records the attention before it asks magnum, so
// when magnum's requests table does not take the raise (or the daemon stops
// in between) a later tick raises it, once, across a restart too; the alert
// went out at the end and is not said again. The resend is bounded (the
// reviewer's B6 on T4a.2b): only while the loop is held with that attention
// not lifted and its request still 0, so a new loop's start or your `magnum
// fix --done` before the resend drops it, and no late raise lands over a
// newer state.
func TestAnAttentionRaiseThatFailsIsSentAgain(t *testing.T) {
	call := "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change"
	for _, tc := range []struct {
		name   string
		then   func(r *settleRig, w registry.PRWork) // after the failed raise, before the later ticks
		raises int                                   // the raises magnum's table took in all
	}{
		{"a later tick sends it", func(r *settleRig, _ registry.PRWork) { r.restart() }, 1},
		{"with [factory] fix off before the resend", func(r *settleRig, _ registry.PRWork) { // it only tells magnum (R-P3-3 of T4a.2b's review)
			r.cfg.Factory.Fix = config.FactoryFixOff
			r.restart()
		}, 1},
		{"a new loop starts before the resend", func(r *settleRig, _ registry.PRWork) {
			r.magnumReviews(strings.Repeat("c", 40), [4]int{0, 1, 0, 0})
			if q := r.ask(ReqFix, FixPayload{PRRef: shopPR}); q.State != registry.RequestDone {
				r.t.Fatalf("the new fix: %s %q", q.State, q.Result)
			}
		}, 0},
		{"your fix --done before the resend", func(r *settleRig, w registry.PRWork) {
			l := r.loop(w.ID)
			if q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: fixwork.AttentionMessage(l.Attention.Why)}); q.State != registry.RequestDone {
				r.t.Fatalf("fix --done: %s %q", q.State, q.Result)
			}
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.report(run, nil, call)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.reqs.mu.Lock()
			r.reqs.err = errors.New("database is locked")
			r.reqs.mu.Unlock()
			r.fixTick()
			r.reqs.mu.Lock()
			r.reqs.err = nil
			r.reqs.mu.Unlock()
			if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
				t.Fatalf("the loop is %s, want held for you", got)
			}
			if a := r.reqs.attentions(t); len(a) != 0 {
				t.Fatalf("attention requests %+v while magnum's table took none", a)
			}
			if l := r.loop(w.ID); l.Attention == nil || l.Attention.Request != 0 || !strings.Contains(l.Attention.Why, "#discussion_r2101") {
				t.Fatalf("the loop's record of its attention %+v, want it kept with no request", l.Attention)
			}
			tc.then(r, w)
			for range 3 {
				r.clock.Add(time.Minute)
				r.fixTick()
			}
			var raises []fixwork.AttentionPayload
			for _, a := range r.reqs.attentions(t) {
				if a.Raise {
					raises = append(raises, a)
				}
			}
			if len(raises) != tc.raises {
				t.Fatalf("attention raises %+v, want %d", raises, tc.raises)
			}
			if tc.raises > 0 {
				if raises[0].Cause != causeNeedsYou || !strings.Contains(raises[0].Why, "#discussion_r2101") {
					t.Fatalf("the raise sent again %+v, want the loop's end's", raises[0])
				}
				if l := r.loop(w.ID); l.Attention == nil || l.Attention.Request == 0 {
					t.Fatalf("the loop's record of its attention %+v, want the request sent again", l.Attention)
				}
			}
			if evs := r.eventsWith("alert", "example/shop#7 needs you"); len(evs) != 1 {
				t.Fatalf("alerts %+v, want the end's alone", r.events(0, "alert"))
			}
		})
	}
}

// The factory reads magnum's answer to its raise of a held end's attention,
// as it reads the re-review's (X1 of the review of T4a.3a2: it recorded the
// request's id and never read the answer, so a raise magnum refused
// vanished): a raise magnum refuses (the PR's attention is magnum's own) is
// said once, in fix.attention, in magnum's words, naming that magnum's PR
// row keeps its own attention, across a restart too; one magnum takes, or
// one still pending, says nothing. A raise magnum's table no longer holds
// (P3-2 of T4a.3b's review) is answered once and said nowhere: it is read
// once, never again at every tick.
func TestARaiseMagnumRefusedIsSaidOnce(t *testing.T) {
	const refusal = "example/shop#7 needs you for an attention of magnum's own: the factory raises the attention of a reviewed PR, or " +
		"replaces its own, alone; nothing changed"
	call := "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change"
	for _, tc := range []struct {
		name, state, answer string
		said                int  // the fix.attention events that name the refusal
		gone                bool // magnum's table no longer holds the raise
	}{
		{"magnum refuses the raise", store.RequestFailed, refusal, 1, false},
		{"magnum takes the raise", store.RequestDone, "example/shop#7 needs you: fix: …", 0, false},
		{"magnum has not answered yet", store.RequestPending, "", 0, false},
		{"magnum's table no longer holds the raise", "", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.reqs.mu.Lock()
			r.reqs.attention = func(fixwork.AttentionPayload) (string, string) { return tc.state, tc.answer }
			if tc.gone {
				r.reqs.attention = nil
			}
			r.reqs.mu.Unlock()
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.report(run, nil, call)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
				t.Fatalf("the loop is %s, want held for you", got)
			}
			if tc.gone {
				a := r.loop(w.ID).Attention
				if a == nil || a.Request == 0 || !a.Answered.IsZero() {
					t.Fatalf("the loop's record of its attention %+v, want a raise sent and not answered yet", a)
				}
				r.fixes.mu.Lock()
				r.fixes.answers[a.Request] = MagnumAnswer{Gone: true}
				r.fixes.answerReads = 0
				r.fixes.mu.Unlock()
			}
			for i := range 4 {
				if i == 2 {
					r.restart()
				}
				r.clock.Add(time.Minute)
				r.fixTick()
			}
			evs := r.eventsWith("fix.attention", "magnum refused to raise the PR's attention")
			if len(evs) != tc.said {
				t.Fatalf("fix.attention %+v, want %d naming the refusal", r.events(0, "fix.attention"), tc.said)
			}
			if tc.said > 0 && (evs[0].Phase != registry.PhaseFail || !strings.Contains(evs[0].Text, refusal) ||
				!strings.Contains(evs[0].Text, "magnum's PR row keeps its own attention")) {
				t.Errorf("fix.attention %+v, want magnum's words and that its row keeps its own attention", evs[0])
			}
			if a := r.loop(w.ID).Attention; a == nil || (tc.said > 0) != (a.Refused != "") {
				t.Errorf("the loop's record of its attention %+v, want its refusal recorded only when magnum refused it", a)
			}
			if raises := len(r.reqs.attentions(t)); raises != 1 {
				t.Errorf("%d attention requests, want the end's raise alone", raises)
			}
			if !tc.gone {
				return
			}
			if a := r.loop(w.ID).Attention; a == nil || a.Answered.IsZero() || a.Refused != "" {
				t.Errorf("the loop's record of its attention %+v, want it answered, with no refusal", a)
			}
			r.fixes.mu.Lock()
			reads := r.fixes.answerReads
			r.fixes.mu.Unlock()
			if reads != 1 {
				t.Errorf("magnum's answer read %d times across the ticks, want once", reads)
			}
		})
	}
}

// A raise magnum refused because its row of the PR was not reviewed (a
// live loop on 2026-12-09 ended while magnum claimed a slot for the full
// pass its approval waits on: "is claiming: the factory raises the
// attention of a reviewed PR alone") is asked again once magnum's row reads
// reviewed, once, so the board shows what the loop held for you; while the
// row is not reviewed it asks nothing more. An attention of magnum's own
// refuses in the same words: asked again once that one is gone and the row
// reads reviewed. A refusal for another reason (the factory's mark could
// not be written) is never asked again by itself.
func TestARaiseMagnumRefusedOnARowNotReviewedIsAskedAgainOnceItIs(t *testing.T) {
	const claiming = "example/shop#7 is claiming: the factory raises the attention of a reviewed PR alone"
	const own = "example/shop#7 needs you for an attention of magnum's own: the factory raises the attention of a reviewed PR, or " +
		"replaces its own, alone; nothing changed"
	const mark = "example/shop#7: the factory's mark of its attention cannot be written (disk I/O error): nothing changed"
	call := "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change"
	for _, tc := range []struct {
		name, refusal, refused string // refused: the row's state while magnum refuses
		again                  bool
	}{
		{"a row that was claiming", claiming, store.PRClaiming, true},
		{"an attention of magnum's own", own, store.PRNeedsAttention, true},
		{"a mark that could not be written", mark, store.PRReviewed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			r.fixes.setCI(func(c *FixCIPR) {
				c.Found, c.PR = true, store.PR{Number: 7, State: tc.refused, GHState: store.GHOpen}
			})
			refuse := true
			r.reqs.mu.Lock()
			r.reqs.attention = func(fixwork.AttentionPayload) (string, string) {
				if refuse {
					return store.RequestFailed, tc.refusal
				}
				return store.RequestDone, "example/shop#7 needs you: fix: …"
			}
			r.reqs.mu.Unlock()
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.report(run, nil, call)
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			for range 3 {
				r.clock.Add(time.Minute)
				r.fixTick()
			}
			if n := len(r.reqs.attentions(t)); n != 1 {
				t.Fatalf("%d attention requests while magnum's row is %s, want the end's raise alone", n, tc.refused)
			}
			if a := r.loop(w.ID).Attention; a == nil || a.Refused != tc.refusal {
				t.Fatalf("the loop's record of its attention %+v, want magnum's refusal", a)
			}
			refuse = false
			r.fixes.setCI(func(c *FixCIPR) { c.PR.State = store.PRReviewed })
			for i := range 4 {
				if i == 2 {
					r.restart()
				}
				r.clock.Add(time.Minute)
				r.fixTick()
			}
			raises := r.reqs.attentions(t)
			if !tc.again {
				if len(raises) != 1 {
					t.Fatalf("%d attention requests after a refusal of another reason, want none asked again", len(raises))
				}
				return
			}
			if len(raises) != 2 || raises[1].Why != raises[0].Why || raises[1].Cause != causeNeedsYou || !raises[1].Raise {
				t.Fatalf("attention requests %+v, want the end's raise asked again once, in its words", raises)
			}
			a := r.loop(w.ID).Attention
			if a == nil || a.Refused != "" || a.Answered.IsZero() || a.Request == 0 || !a.Lifted.IsZero() {
				t.Errorf("the loop's record of its attention %+v, want the second raise taken", a)
			}
			if evs := r.eventsWith("fix.attention", "asked again to raise the PR's attention"); len(evs) != 1 ||
				!strings.Contains(evs[0].Text, "now that magnum's row of the PR is reviewed") {
				t.Errorf("fix.attention %+v, want the second ask said once", r.events(0, "fix.attention"))
			}
			if evs := r.eventsWith("alert", "example/shop#7 needs you"); len(evs) != 1 {
				t.Errorf("alerts %+v, want the end's alone", r.events(0, "alert"))
			}
		})
	}
}

// A row of magnum's that reads reviewed but whose PR is no longer open on
// GitHub (closed or merged since) is no row to raise an attention on: the
// factory asks nothing again for it. Mutant: the open check dropped, which
// asked again on any reviewed row.
func TestARaiseMagnumRefusedIsNotAskedAgainOnAReviewedRowOfAPRNoLongerOpen(t *testing.T) {
	const claiming = "example/shop#7 is claiming: the factory raises the attention of a reviewed PR alone"
	for _, gh := range []string{store.GHClosed, store.GHMerged} {
		t.Run(gh, func(t *testing.T) {
			r := newSettleRig(t)
			r.fixes.setCI(func(c *FixCIPR) {
				c.Found, c.PR = true, store.PR{Number: 7, State: store.PRClaiming, GHState: store.GHOpen}
			})
			r.reqs.mu.Lock()
			r.reqs.attention = func(fixwork.AttentionPayload) (string, string) { return store.RequestFailed, claiming }
			r.reqs.mu.Unlock()
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.report(run, nil, "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change")
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			if a := r.loop(w.ID).Attention; a == nil || a.Refused != claiming {
				t.Fatalf("the loop's record of its attention %+v, want magnum's refusal", a)
			}
			r.fixes.setCI(func(c *FixCIPR) { c.PR.State, c.PR.GHState = store.PRReviewed, gh })
			for range 4 {
				r.clock.Add(time.Minute)
				r.fixTick()
			}
			if n := len(r.reqs.attentions(t)); n != 1 {
				t.Fatalf("%d attention requests on a reviewed row of a %s PR, want the end's raise alone", n, gh)
			}
		})
	}
}

// The factory asks again once per row of magnum's: a raise magnum refuses
// again on the row the factory read reviewed (it moved on meanwhile) waits
// for the row to change, and is asked again then.
func TestARaiseRefusedAgainOnTheSameReviewedRowWaitsForTheRowToChange(t *testing.T) {
	const claiming = "example/shop#7 is claiming: the factory raises the attention of a reviewed PR alone"
	r := newSettleRig(t)
	r.fixes.setCI(func(c *FixCIPR) {
		c.Found, c.PR = true, store.PR{Number: 7, HeadSHA: headB, State: store.PRReviewed, GHState: store.GHOpen, UpdatedAt: r.clock.Now()}
	})
	r.reqs.mu.Lock()
	r.reqs.attention = func(fixwork.AttentionPayload) (string, string) { return store.RequestFailed, claiming }
	r.reqs.mu.Unlock()
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.report(run, nil, "2101 P1 app/models/offer.rb:42: not fixed. The author's call: a schema change")
	r.rt.endFixer(run, store.RunEnded, "", false)
	for range 6 {
		r.clock.Add(time.Minute)
		r.fixTick()
	}
	if n := len(r.reqs.attentions(t)); n != 2 {
		t.Fatalf("%d attention requests over one reviewed row magnum refuses on, want the end's and one asked again", n)
	}
	r.fixes.setCI(func(c *FixCIPR) { c.PR.UpdatedAt = r.clock.Now() }) // the row changed: a round came and went
	for range 3 {
		r.clock.Add(time.Minute)
		r.fixTick()
	}
	if n := len(r.reqs.attentions(t)); n != 3 {
		t.Errorf("%d attention requests after the row changed, want one more", n)
	}
	if a := r.loop(w.ID).Attention; a == nil || a.Refused != claiming || a.Row == "" {
		t.Errorf("the loop's record of its attention %+v, want the refusal and the row it was asked on", a)
	}
}

// reReviewPosts makes magnum's re-review of head on PR work w post, with
// counts its findings by priority, and runs the ticks that read it.
func (r *settleRig) reReviewPosts(w registry.PRWork, head string, counts [4]int) {
	r.t.Helper()
	r.fixTick() // the settle asks the re-review
	r.fixes.mu.Lock()
	fp := r.fixes.prs[shopPR]
	fp.Head, fp.HasReview = head, true
	event := "REQUEST_CHANGES"
	if counts == [4]int{} {
		event = "APPROVE"
	}
	fp.Review = store.ReviewSummary{RunID: "r-rereview", SHA: head, URL: fp.URL + "#pullrequestreview-2", Counts: counts, Event: event, At: r.clock.Now()}
	r.fixes.prs[shopPR] = fp
	r.fixes.mu.Unlock()
	cur := r.work(w.ID)
	r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: cur.Cycle, Head: head}, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
}

// `magnum fix --done` lifts the attention the loop's end raised for its
// calls, by request with the same why (Raise false), and the loop held for
// you goes idle; it takes only the attention you saw, in the words magnum
// shows it in (the PR's last_error, which magnum's own --done sends as
// Seen: the why on one line, redacted, clipped to 500 runes, after "fix: ";
// the review of T4a.2, its P2-1), and never a cap's or a failure's, as
// magnum's own --done. A why of 600 runes is seen clipped, and the words
// magnum never showed (the whole why) are something else.
func TestFixDoneLiftsTheAttentionTheLoopRaised(t *testing.T) {
	long := strings.Repeat("abcd\n", 120) // 600 runes on 120 lines
	for _, tc := range []struct {
		name   string
		why    string // the loop's end's words; "" keeps the calls'
		seen   func(why string) string
		unseen string // words you did not see, refused
	}{
		{"the calls' words", "", fixwork.AttentionMessage, "fix: something else"},
		{"a why of 600 runes", long, func(string) string { return "fix: " + strings.Repeat("abcd ", 99) + "abcd…" }, "fix: " + long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newSettleRig(t)
			w, run := r.fixerAtWork(r.fixes, shopPR)
			r.report(run, nil, "2101 P1 app/models/offer.rb:42: not fixed. contested")
			r.rt.endFixer(run, store.RunEnded, "", false)
			r.fixTick()
			raised := r.reqs.attentions(t)
			if len(raised) != 1 {
				t.Fatalf("attention requests %+v, want the calls raised", raised)
			}
			why := raised[0].Why
			if tc.why != "" { // the end's words were longer: as a loop with more calls would say them
				why = tc.why
				l := r.loop(w.ID)
				l.Attention.Why = why
				if err := r.e.writeLoop(r.work(w.ID), l); err != nil {
					t.Fatal(err)
				}
			}
			if q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: tc.unseen}); q.State != registry.RequestFailed ||
				!strings.Contains(q.Result, "something else since you looked") {
				t.Fatalf("a done over an attention you did not see: %s %q", q.State, q.Result)
			}
			q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: tc.seen(why)})
			if q.State != registry.RequestDone {
				t.Fatalf("fix --done: %s %q", q.State, q.Result)
			}
			a := r.reqs.attentions(t)
			if len(a) != 2 || a[1].Raise || a[1].Why != why || a[1].Cause != causeNeedsYou {
				t.Fatalf("attention requests %+v, want the raise lifted with its words", a)
			}
			if got := r.work(w.ID).Phase; got != registry.PRWorkIdle {
				t.Fatalf("after fix --done the loop is %s, want idle", got)
			}
			if evs := r.eventsWith("fix.acknowledged", "you did what the fixer left"); len(evs) != 1 {
				t.Fatalf("fix.acknowledged %+v", r.events(0, "fix.acknowledged"))
			}
		})
	}

	r := newSettleRig(t)
	w, run := r.fixerAtWork(r.fixes, shopPR)
	r.rt.endFixer(run, store.RunFailed, "the prompt was rejected", false)
	r.fixTick()
	failed := r.reqs.attentions(t)
	if q := r.ask(ReqFixDone, FixDonePayload{PRRef: shopPR, Seen: fixwork.AttentionMessage(failed[0].Why)}); q.State != registry.RequestFailed ||
		!strings.Contains(q.Result, "something else than calls you can mark done") {
		t.Fatalf("a done over a failure: %s %q", q.State, q.Result)
	}
	if got := r.work(w.ID).Phase; got != registry.PRWorkHeld {
		t.Fatalf("after a refused done the loop is %s, want held", got)
	}
}
