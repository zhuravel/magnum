package factory

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's lift (fix_open_needs.go): the ports of the engine's
// fix_open_lift_test.go, under their names. Its pure tests (on fixwork's
// code) moved into fixwork's needs_test.go;
// TestALaterCIFixLeavesAnAcceptedItemAloneAndWorksTheChangeRequest, T4d.4's (the
// look's CI fix), is the last of them. A test whose meaning is a loop the
// look starts ports its verdict half here; the start's half is T4d.2's
// (DECISIONS).

// lookChangeRequest is rev-ann's change request review id on the shop PR,
// at at.
func lookChangeRequest(id int64, at time.Time) github.Review {
	return github.Review{DatabaseID: id, State: "CHANGES_REQUESTED", Body: "Drop the flag for every model", URL: shopPage + "#pullrequestreview-" + itoa(id),
		SubmittedAt: at, AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"}
}

// reviewsAre makes the shop PR's reviews on GitHub rs.
func (r *lookRig) reviewsAre(rs ...github.Review) {
	r.threads.mu.Lock()
	defer r.threads.mu.Unlock()
	r.threads.reviews[7] = rs
}

// remarkFile is the fixer's file of a cycle that got the review bodies rs,
// unanswered.
func remarkFile(rs ...github.Review) *fixwork.ExternalItems {
	x := fileWith()
	for _, rv := range rs {
		x.Conversation = append(x.Conversation, fixwork.ExternalRemark{Kind: "review", ID: rv.DatabaseID, URL: rv.URL, Author: rv.AuthorLogin,
			State: rv.State, Body: rv.Body})
	}
	return x
}

// raisedChangeRequest runs, on the shop PR (a clean review of magnum's),
// one cycle of the factory's whose fixer got rev-ann's change request and
// left it to you, the look that raises it, and the look that reads
// magnum's answer.
func raisedChangeRequest(t *testing.T) *lookRig {
	t.Helper()
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.tick()
	r.clock.Add(time.Minute)
	cr := lookChangeRequest(9001, t0.Add(-time.Hour))
	r.reviewsAre(cr)
	r.cycleWith("run-f1", "r-review", r.clock.Now(), remarkFile(cr))
	r.readAgain() // the raise
	r.clock.Add(time.Minute)
	r.tick() // magnum's answer
	pr := r.wantRow(store.PRNeedsAttention)
	if l := r.ledger(); l.RaisedMsg == "" || store.Deref(pr.LastError) != l.RaisedMsg {
		t.Fatalf("magnum's words %q, the look's %q: want the look's own raise", store.Deref(pr.LastError), l.RaisedMsg)
	}
	return r
}

// yourComment posts your conversation comment on the shop PR now: GitHub
// lists it, and magnum's row holds it as a reply its judge has not
// re-decided.
func (r *lookRig) yourComment(id int64, body string) {
	r.t.Helper()
	now := r.clock.Now()
	r.threads.mu.Lock()
	r.threads.comments[7] = append(r.threads.comments[7], github.PRComment{ID: id, URL: shopPage + "#issuecomment-" + itoa(id), Body: body,
		CreatedAt: now, AuthorLogin: "zhuravel", AuthorType: "User"})
	r.threads.mu.Unlock()
	r.edit(shopPR, func(l *FixLook) {
		l.PR.Replies = append(l.PR.Replies, store.Reply{At: now, By: "zhuravel"})
		l.PR.GHUpdatedAt, l.PR.UpdatedAt = new(now), now
	})
}

// The live case (2026-11-09): the look raised a colleague's change request
// that a loop left to the author, and the author answered it with a
// conversation comment, which is a reply to magnum's review too: the PR
// held a reply the judge had not re-decided, the look's read waited for it,
// and a PR in needs attention gets no reply round, so the look never read
// the answer and never lifted, for 20 hours. The look reads a PR its own
// raise holds despite the reply, and asks magnum to lift on your answer;
// magnum's lift gives the reply its round (the engine's
// TestTheRepliesThatWaitedBehindTheFactorysRaiseGetTheirRoundAfterItsLift).
func TestYourConversationReplyLiftsTheLooksOwnNeedsYou(t *testing.T) {
	r := raisedChangeRequest(t)
	r.clock.Add(10 * time.Minute)
	r.yourComment(801, "@rev-ann The other models keep it, see the follow-up PR")
	if n := len(r.row().PendingReplies()); n != 1 {
		t.Fatalf("pending replies = %d, want your comment", n)
	}
	reads := r.threadReads()
	r.tick() // the look reads despite the reply, and asks the lift
	if n := r.threadReads() - reads; n == 0 {
		t.Fatal("the look read nothing while a reply of yours was pending")
	}
	r.clock.Add(time.Minute)
	r.tick() // magnum lifted
	ev, ok := r.eventOf("fix.open_answered")
	if !ok || !strings.HasSuffix(ev, "you answered what the fixer left; autofix goes on") {
		t.Fatalf("fix.open_answered = %q, %v: magnum's row %s %q", ev, ok, r.row().State, store.Deref(r.row().LastError))
	}
	r.wantRow(store.PRReviewed)
	r.wantNothingQueued()
}

// A loop's own Needs you (here a push that failed) keeps its rules when a
// reply of yours is pending: the look's read waits for the reply's round,
// and the attention is yours to act on (f, a push, r), never the look's to
// lift, whatever you answered.
func TestALoopsNeedsYouWithAReplyKeepsItsRules(t *testing.T) {
	const loops = "fix: claude-fix's push failed: remote rejected"
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.tick()
	r.clock.Add(time.Minute)
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	r.threads.set(7, th)
	r.loopsOwn(loops)
	r.readAgain()
	read := r.ledger().Read.At
	r.threads.set(7, answerIn(th, 4322458400))
	r.clock.Add(time.Minute)
	r.yourComment(801, "@rev-ann It keeps stderr on purpose")
	for range 2 {
		r.clock.Add(31 * time.Minute)
		r.tick()
	}
	if got := store.Deref(r.wantRow(store.PRNeedsAttention).LastError); got != loops {
		t.Errorf("magnum's words = %q, want the loop's %q", got, loops)
	}
	if at := r.ledger().Read.At; !at.Equal(read) {
		t.Errorf("the look read GitHub at %v under a loop's Needs you with a reply pending (last read %v)", at, read)
	}
	if a := r.reqs.attentions(t); len(a) != 0 {
		t.Errorf("attention requests = %+v: the look lifted a loop's Needs you", a)
	}
}

// The look's read waits for a reply's round, as before, on a PR a loop's or
// a round's Needs you holds: only the look's own raise, which no reply
// round can take, is read despite the reply (readWanted, the factory's
// port). Its own raise is the attention of kind fix whose words are the
// message magnum stored for it, with the keys it raised (RaisedHere).
func TestOnlyTheLooksOwnRaiseIsReadDespiteAReply(t *testing.T) {
	f := fixwork.Facts{PR: store.PR{State: store.PRNeedsAttention, HeadSHA: headA, ReviewedSHA: new(headA)}, Attention: attention.KindFix, Pending: 1}
	if readWanted(f) {
		t.Error("a loop's needs you with a reply is read")
	}
	f.Raised = true
	if !readWanted(f) {
		t.Error("the look's own needs you with a reply is not read")
	}
	f.Fix = &fixwork.FixState{}
	if readWanted(f) {
		t.Error("read while a loop runs")
	}

	const raisedMsg = "fix: 1 item the fixer left needs you: " + shopPage + "#pullrequestreview-9001"
	l := fixwork.Ledger{Raised: []string{"remark:9001"}, RaisedMsg: raisedMsg}
	pr := store.PR{State: store.PRNeedsAttention, LastError: new(raisedMsg)}
	if !l.RaisedHere(pr, attention.KindFix) {
		t.Error("the look's own raise is not its own")
	}
	for name, c := range map[string]struct {
		pr   store.PR
		kind string
		l    fixwork.Ledger
	}{
		"a loop's words":    {store.PR{State: store.PRNeedsAttention, LastError: new("fix: claude-fix's push failed: remote rejected")}, attention.KindFix, l},
		"a round's kind":    {pr, "attention", l},
		"reviewed":          {store.PR{State: store.PRReviewed, LastError: new(raisedMsg)}, attention.KindFix, l},
		"nothing raised":    {pr, attention.KindFix, fixwork.Ledger{RaisedMsg: raisedMsg}},
		"no message of its": {pr, attention.KindFix, fixwork.Ledger{Raised: l.Raised}},
	} {
		if c.l.RaisedHere(c.pr, c.kind) {
			t.Errorf("%s: the look takes the attention for its own", name)
		}
	}
}

// rev-ann's approval of the shop PR, at at.
func lookApproval(id int64, at time.Time) github.Review {
	return github.Review{DatabaseID: id, State: "APPROVED", URL: shopPage + "#pullrequestreview-" + itoa(id), SubmittedAt: at, AuthorLogin: "rev-ann",
		AuthorType: "User", AuthorAssociation: "MEMBER"}
}

// The reviewer whose change request waited for you approves the PR later,
// and you never answered it: the approval accepts it, and the look lifts
// the attention it raised, with no step of yours, and its event says that
// the reviewer approved, not that you answered. A change request of
// theirs after the approval takes it back: the item a final cycle left you
// waits for you again, and their new change request is the fixer's (the
// factory resolves people's reviews: no pushback), whose loop starts
// beside it.
func TestTheReviewersLaterApprovalLiftsWhatTheyAsked(t *testing.T) {
	r := raisedChangeRequest(t)
	cr := lookChangeRequest(9001, t0.Add(-time.Hour))
	r.clock.Add(10 * time.Minute)
	r.reviewsAre(cr, lookApproval(9002, r.clock.Now()))
	r.readAgain() // the lift
	r.clock.Add(time.Minute)
	r.tick() // magnum lifted
	ev, ok := r.eventOf("fix.open_answered")
	if !ok || !strings.HasSuffix(ev, "the reviewer approved what the fixer left; autofix goes on") {
		t.Fatalf("fix.open_answered = %q, %v; want the reviewer's approval", ev, ok)
	}
	r.wantRow(store.PRReviewed)
	r.wantOpen(fixwork.OpenIdle, "nothing open")
	r.clock.Add(10 * time.Minute)
	r.reviewsAre(cr, lookApproval(9002, r.clock.Now().Add(-10*time.Minute)), lookChangeRequest(9003, r.clock.Now()))
	r.readAgain()
	v := r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 review body of a person; 1 item waits for you: 1 review body of a person")
	if len(v.Needs) != 1 || v.Needs[0].URL != shopPage+"#pullrequestreview-9001" {
		t.Errorf("needs %+v; want the old change request waiting for you beside the new one, the fixer's", v.Needs)
	}
	if n := len(r.raises()); n != 1 {
		t.Errorf("raises = %d, want the first alone: the new change request is the fixer's", n)
	}
}

// An item its reviewer accepted waits for no one, but a loop that starts
// on other work later still leaves it alone: an earlier fixer left it to
// you. Once the reviewer approved, the look lifts its raise, and a bot's
// new thread is the work of the loop it starts, the accepted thread
// neither work nor a need; that loop, the look's own start (T4d.2's half,
// added at its merge), marks the accepted thread waiting in its file, and
// the bot's not.
func TestALaterLoopLeavesAnAcceptedItemAlone(t *testing.T) {
	person := colleague(4322458360, "rev-ann", "Why does it run twice?")
	r := lookLeaves(t, person)
	r.wantRow(store.PRNeedsAttention)
	r.clock.Add(time.Minute)
	r.reviewsAre(lookApproval(9002, r.clock.Now()))
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick()
	r.wantRow(store.PRReviewed)
	lint := thread(4322458500, "spec/a_spec.rb", 12, r.clock.Now(), []string{"lint-bot"}, "Repeated describe block")
	r.threads.set(7, person, lint)
	r.clock.Add(5 * time.Minute)
	r.readAgain()
	if v := r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a bot"); v.Open != 1 || len(v.Needs) != 0 {
		t.Errorf("verdict open %d, needs %+v; want the bot's thread alone, the accepted one left alone", v.Open, v.Needs)
	}
	r.e.waitBackground()
	r.tick()
	r.wantAutofixLoop()
	waits := map[int64]bool{}
	for _, th := range r.turnFile().Threads {
		waits[th.CommentID] = th.Waits
	}
	if !waits[4322458360] || waits[4322458500] {
		t.Errorf("waits in the later loop's file = %v, want the accepted thread alone", waits)
	}
}

// A CI fix the look starts once the reviewer approved what an earlier
// fixer left carries the waits a later loop does (the look's LoopWaits, in
// its ask): its next cycles, on the re-review's findings, get a file that
// lists her accepted thread, which they leave alone, and her change request
// made while the CI fix ran, unmarked: the factory resolves people's
// reviews, so it is the fixer's (no pushback). The earlier loop's hand-off
// of her thread is seeded (the engine's test ran that loop and the raise).
func TestALaterCIFixLeavesAnAcceptedItemAloneAndWorksTheChangeRequest(t *testing.T) {
	r := newCIRig(t)
	const id = 4322458360
	th := thread(id, "lib/sandbox.rb", 185, t0.Add(-3*time.Hour), []string{"rev-ann"}, "Why does it run twice?")
	r.threads.set(7, th)
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{lookApproval(9002, t0.Add(-30*time.Minute))} // she approved what the first fixer left her
	r.threads.mu.Unlock()
	w := r.shopWork()
	l := w.Ledger
	l.Since, l.Handed = t0.Add(-4*time.Hour), map[string]time.Time{fixwork.ThreadKey(id, id): t0.Add(-2 * time.Hour)}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		t.Fatal(err)
	}
	lk := r.lookOn()
	r.fixTick() // the look starts the CI fix: her thread is neither work nor a need
	lk.wantAutofixLoop()
	w, run := r.turnOf(w.ID)
	if starts := r.rt.fixerStarts(); len(starts) != 1 || !starts[0].Input.CIOnly {
		t.Fatalf("fixer starts %+v, want the look's CI fix", starts)
	}
	r.threads.mu.Lock()
	r.threads.reviews[7] = append(r.threads.reviews[7], lookChangeRequest(9003, r.clock.Now().Add(time.Second))) // while the CI fix runs
	r.threads.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	ref := r.inReview(w)
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	if cur, _ := r.turnOf(w.ID); cur.Cycle != 2 {
		t.Fatalf("the loop runs cycle %d, want 2", cur.Cycle)
	}
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 || x.Threads[0].CommentID != id || !x.Threads[0].Waits {
		t.Errorf("cycle 2's threads %+v, want her accepted thread waiting", x.Threads)
	}
	if i := slices.IndexFunc(x.Conversation, func(c fixwork.ExternalRemark) bool { return c.ID == 9003 }); i < 0 || x.Conversation[i].Waits {
		t.Errorf("cycle 2's conversation %+v, want her change request during the CI fix as the fixer's, unmarked", x.Conversation)
	}
}

// A CI fix by hand (`magnum fix --ci`, the screens' c) carries the look's
// waits too: over the look's raise of her thread, its next cycles leave
// that thread to you. It marks no change request waiting: its waits hold no
// pushback key (LastReadWaits of the factory's ledger, which resolves
// people's reviews, though the ledger it read still remembers rev-ann as
// waited), so her change request made while the CI fix ran is its next
// cycle's fixer's. Mutant: LastReadWaits of the ledger as read, whose
// pushback key the loop's record keeps.
func TestACIFixByHandLeavesWhatWaitsForYouAlone(t *testing.T) {
	r := newCIRig(t)
	const id = 4322458360
	th := thread(id, "lib/sandbox.rb", 185, t0.Add(-3*time.Hour), []string{"rev-ann"}, "Why does it run twice?")
	r.threads.set(7, th)
	key, link := fixwork.ThreadKey(id, id), shopPage+"#discussion_r4322458360"
	raised := fixwork.AttentionMessage(attention.LookRaiseText(1, []string{link}))
	w := r.shopWork()
	l := w.Ledger
	l.Handed = map[string]time.Time{key: t0.Add(-2 * time.Hour)}
	l.Read.Others = []fixwork.Item{{Key: key, Class: fixwork.ClassPerson, Kind: fixwork.ItemThread, URL: link, By: "rev-ann"}}
	l.Raised, l.RaisedMsg = []string{key}, raised
	l.Waited = map[string]time.Time{"rev-ann": t0.Add(-2 * time.Hour)} // an earlier build's memory
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Ledger(l) }); err != nil {
		t.Fatal(err)
	}
	r.fixes.setCI(func(c *FixCIPR) { c.PR.State, c.PR.LastError = store.PRNeedsAttention, new(raised) })
	w, run := r.ciAtWork()
	if lp, _, err := r.e.readLoop(w); err != nil || slices.ContainsFunc(lp.Waits, func(k string) bool { return strings.HasPrefix(k, "changes:") }) ||
		!slices.Contains(lp.Waits, key) {
		t.Fatalf("the CI fix's waits %v (%v), want her thread's key and no pushback key", lp.Waits, err)
	}
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{lookChangeRequest(9003, r.clock.Now().Add(time.Second))} // while the CI fix runs
	r.threads.mu.Unlock()
	r.report(run, []string{headB[:7]})
	r.setPRHead(headB, nil)
	r.rt.endFixer(run, store.RunEnded, "", false)
	ref := r.inReview(w)
	r.magnumReviews(headB, [4]int{0, 1, 0, 0})
	r.fixes.endReReview(ref, "posted", "")
	r.clock.Add(r.e.fixAnswerWait())
	r.fixTick()
	r.fixTick()
	if cur, _ := r.turnOf(w.ID); cur.Cycle != 2 {
		t.Fatalf("the loop runs cycle %d, want 2", cur.Cycle)
	}
	x := r.externalOf(w.ID)
	if len(x.Threads) != 1 || x.Threads[0].CommentID != id || !x.Threads[0].Waits {
		t.Errorf("cycle 2's threads %+v, want her thread waiting for you", x.Threads)
	}
	if i := slices.IndexFunc(x.Conversation, func(c fixwork.ExternalRemark) bool { return c.ID == 9003 }); i < 0 || x.Conversation[i].Waits {
		t.Errorf("cycle 2's conversation %+v, want her change request during the CI fix as the fixer's, unmarked", x.Conversation)
	}
}

// You answered the change request that waited for you, which lifted the
// attention; then the reviewer wrote again. A plain comment of theirs is an
// item of its own, which a loop works on: the look starts one (T4d.2's
// start, added at its merge), whose fixer gets the comment as its work. A
// change request of theirs made after their item waited for you is the
// fixer's too (the factory resolves people's reviews: no pushback): the look
// starts a loop on it, raises nothing, and its fixer gets it unmarked. A
// pushback that asks to reverse your decision is the fixer's to list under
// Needs you (the skill's stop classes). Mutant: today's pushback rule (the
// look's step on the ledger as read, which seeds rev-ann as waited).
func TestTheReviewersPlainReplyAndChangeRequestAreTheFixersWork(t *testing.T) {
	answered := func(t *testing.T) *lookRig {
		t.Helper()
		r := raisedChangeRequest(t)
		r.clock.Add(10 * time.Minute)
		r.yourComment(801, "@rev-ann It is kept on purpose")
		r.tick() // the lift
		r.clock.Add(time.Minute)
		r.tick()
		r.wantRow(store.PRReviewed)
		r.edit(shopPR, func(l *FixLook) { l.PR.RepliesReadAt = new(r.clock.Now()) }) // magnum's reply round re-decided it
		r.clock.Add(10 * time.Minute)
		return r
	}
	t.Run("a plain comment", func(t *testing.T) {
		r := answered(t)
		r.threads.mu.Lock()
		r.threads.comments[7] = append(r.threads.comments[7], github.PRComment{ID: 802, URL: shopPage + "#issuecomment-802", Body: "OK, then document it",
			CreatedAt: r.clock.Now(), AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"})
		r.threads.mu.Unlock()
		r.readAgain()
		r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 comment of a person")
		if n := len(r.raises()); n != 1 {
			t.Errorf("raises = %d: the reviewer's comment was raised, want it as work", n)
		}
		r.e.waitBackground()
		r.tick()
		r.wantAutofixLoop()
		x := r.turnFile()
		if i := slices.IndexFunc(x.Conversation, func(c fixwork.ExternalRemark) bool { return c.ID == 802 }); i < 0 || x.Conversation[i].Waits {
			t.Errorf("the loop's conversation %+v, want the reviewer's comment as its fixer's work", x.Conversation)
		}
	})
	t.Run("a change request", func(t *testing.T) {
		r := answered(t)
		r.reviewsAre(lookChangeRequest(9001, t0.Add(-time.Hour)), lookChangeRequest(9002, r.clock.Now()))
		r.readAgain()
		r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 review body of a person")
		if n := len(r.raises()); n != 1 {
			t.Errorf("raises = %d: the reviewer's change request was raised, want it as work", n)
		}
		r.e.waitBackground()
		r.tick()
		r.wantAutofixLoop()
		x := r.turnFile()
		if i := slices.IndexFunc(x.Conversation, func(c fixwork.ExternalRemark) bool { return c.ID == 9002 }); i < 0 || x.Conversation[i].Waits {
			t.Errorf("the loop's conversation %+v, want the reviewer's change request as its fixer's work", x.Conversation)
		}
	})
}

// A change request the reviewer made while a loop worked on her thread,
// before the look ever saw that thread wait for you, is a request of its
// own, not pushback: the look that sees the thread wait calls it work, and
// so does every later look while the start waits (here the factory's
// pause), with nothing new on GitHub, and it is never raised as an item the
// fixer left. Once the pause ends, the look's loop starts (T4d.2's start,
// added at its merge): its file leaves the change request unmarked, its
// fixer's work, and marks her thread waiting.
func TestAChangeRequestMadeBeforeTheReviewersItemWaitedIsWork(t *testing.T) {
	r := newLookRig(t)
	r.magnumTakesAttention()
	th := colleague(4322458360, "rev-ann", "Why does it run twice?")
	r.tick()
	r.clock.Add(time.Minute)
	cr := lookChangeRequest(9005, r.clock.Now().Add(-30*time.Second)) // while the loop ran
	cr.Body = "Also rename the flag to keep_stderr"
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	r.threads.set(7, th)
	r.reviewsAre(cr)
	r.pause(time.Time{}, "")
	r.readAgain() // the look sees the thread wait, and the change request as work; the start waits
	if l := r.ledger(); len(l.Waited) != 0 {
		t.Fatalf("waited = %v, want none: the factory resolves people's reviews", l.Waited)
	}
	r.clock.Add(time.Minute)
	r.tick() // nothing new on GitHub
	r.wantOpen(fixwork.OpenWaits, "paused by you")
	if n := len(r.raises()); n != 0 {
		t.Errorf("raises = %d: the change request made before was raised", n)
	}
	if err := RemovePause(r.layout); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 review body of a person; 1 item waits for you: 1 thread of a person")
	r.e.waitBackground()
	r.tick()
	r.wantAutofixLoop()
	x := r.turnFile()
	if i := slices.IndexFunc(x.Conversation, func(c fixwork.ExternalRemark) bool { return c.ID == 9005 }); i < 0 || x.Conversation[i].Waits {
		t.Errorf("the loop's conversation %+v, want the earlier change request as its fixer's work, unmarked", x.Conversation)
	}
	if len(x.Threads) != 1 || x.Threads[0].CommentID != 4322458360 || !x.Threads[0].Waits {
		t.Errorf("the loop's threads %+v, want her thread waiting for you", x.Threads)
	}
}

// A change request a reviewer makes after a loop handed her item is the
// fixer's (the factory resolves people's reviews: no pushback), however the
// look read it: here your conversation comment, a reply magnum has not
// re-decided, holds the look's read from the loop's end (no raise holds the
// PR yet), and the reviewer asks for changes meanwhile. The first read
// after the reply's round sorts her thread as waiting for you and her change
// request as work, and the look starts a loop on it beside her thread,
// raising nothing.
func TestAChangeRequestAfterTheLoopHandedHerItemIsTheFixersWork(t *testing.T) {
	r := newLookRig(t)
	r.magnumTakesAttention()
	th := colleague(4322458360, "rev-ann", "Why does it run twice?")
	r.tick()
	r.clock.Add(time.Minute)
	r.yourComment(801, "@rev-ann It runs twice on purpose")
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	r.threads.set(7, th)
	r.tick() // the look hands her thread; its read waits for the reply
	if l := r.ledger(); len(l.Handed) == 0 || len(l.Waited) > 0 || len(l.Raised) > 0 {
		t.Fatalf("ledger handed %v, waited %v, raised %v; want her thread handed, unread", l.Handed, l.Waited, l.Raised)
	}
	r.clock.Add(time.Minute)
	r.reviewsAre(lookChangeRequest(9002, r.clock.Now()))
	r.edit(shopPR, func(l *FixLook) { l.PR.RepliesReadAt = new(r.clock.Now()) }) // the reply's round
	r.readAgain()
	v := r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 review body of a person; 1 item waits for you: 1 thread of a person")
	if len(v.Needs) != 1 || v.Needs[0].URL != shopPage+"#discussion_r4322458360" {
		t.Errorf("needs = %+v, want her thread alone: her change request is the fixer's", v.Needs)
	}
	if n := len(r.raises()); n != 0 {
		t.Errorf("raises = %d: her change request is work, her thread waits beside it", n)
	}
}

// A change request a reviewer makes while a loop runs beside her item that
// waits for you is the fixer's, as another reviewer's is (the factory
// resolves people's reviews: no pushback). The verdict: once a loop handed
// her thread, which still waits for you, her change request is work beside
// it, as alice's is (with [factory] fix off here, so that the look decides
// on both before any loop starts). The look's loop (T4d.2's start, added
// at its merge): the loop the look starts on the lint thread beside her
// thread carries no pushback key (LoopWaits of the factory's ledger), so
// while its first cycle runs both reviewers ask for changes, and its next
// cycle's file, read again from GitHub, leaves both to the fixer.
func TestAChangeRequestDuringALoopIsItsNextCyclesWork(t *testing.T) {
	person := colleague(4322458360, "rev-ann", "Why does it run twice?")
	lint := thread(4322458500, "spec/a_spec.rb", 12, t0.Add(-time.Hour), []string{"lint-bot"}, "Repeated describe block")
	alices := func(at time.Time) github.Review {
		r := lookChangeRequest(9003, at)
		r.AuthorLogin, r.Body = "alice", "Rename the spec"
		return r
	}
	t.Run("the verdict", func(t *testing.T) {
		r := newLookRig(t)
		r.magnumTakesAttention()
		r.cfg.Factory.Fix = config.FactoryFixOff // the look decides, and starts no loop on the lint thread before the change requests
		r.tick()
		r.clock.Add(time.Minute)
		r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(person))
		r.threads.set(7, person, lint)
		r.readAgain() // loop 1 left her thread to you; the lint thread is work beside it
		r.clock.Add(time.Minute)
		r.reviewsAre(lookChangeRequest(9002, r.clock.Now()), alices(r.clock.Now()))
		r.readAgain()
		r.clock.Add(5 * time.Minute)
		r.tick()
		v := r.wantOpen(fixwork.OpenFixing, "1 item waits for you: 1 thread of a person")
		if len(v.Needs) != 1 || v.Needs[0].URL != shopPage+"#discussion_r4322458360" {
			t.Errorf("needs = %+v, want her thread alone waiting for you, both change requests as work", v.Needs)
		}
		if n := len(r.raises()); n != 0 {
			t.Errorf("raises = %d: a person's items wait beside work, never raised", n)
		}
	})
	t.Run("the look's loop", func(t *testing.T) {
		r, look := newLookSettle(t)
		look.threads.set(7, person, lint)
		look.seedLedger(fixwork.Ledger{Since: r.clock.Now().Add(-3 * time.Hour), Starts: []time.Time{r.clock.Now().Add(-2 * time.Hour)},
			Handed: map[string]time.Time{fixwork.ThreadKey(4322458360, 4322458360): r.clock.Now().Add(-2 * time.Hour)}}) // loop 1 left her thread to you
		r.fixTick()
		look.wantAutofixLoop() // loop 2, on the lint thread, beside her thread
		r.threads.mu.Lock()
		r.threads.reviews[7] = []github.Review{lookChangeRequest(9002, r.clock.Now()), alices(r.clock.Now())} // while its first cycle runs
		r.threads.mu.Unlock()
		r.endTurnWith(headB)
		w := r.shopWork()
		r.magnumReviews(headB, [4]int{0, 0, 1, 0}) // the re-review of its push finds a P2
		r.fixes.endReReview(fixwork.FixRef{Work: w.ID, Cycle: 1, Head: headB}, "posted", "")
		r.clock.Add(r.e.fixAnswerWait())
		r.fixTick()
		if cur, _ := r.turnOf(w.ID); cur.Cycle != 2 {
			t.Fatalf("the look's loop runs cycle %d, want 2", cur.Cycle)
		}
		waits := map[int64]bool{}
		for _, c := range r.externalOf(w.ID).Conversation {
			waits[c.ID] = c.Waits
		}
		if _, ok := waits[9002]; !ok || waits[9002] || waits[9003] {
			t.Errorf("waits in cycle 2's conversation = %v, want both change requests listed for the fixer, unmarked", waits)
		}
	})
}

// The lift's event says who closed what the fixer left: you, the
// reviewer's later approval, or both, one reviewer or more.
func TestTheLiftSaysWhoClosedWhatTheFixerLeft(t *testing.T) {
	for _, c := range []struct {
		n         int
		approvers []string
		want      string
	}{
		{2, nil, "you answered what the fixer left; autofix goes on"},
		{1, []string{"rev-ann"}, "the reviewer approved what the fixer left; autofix goes on"},
		{2, []string{"rev-ann", "rev-ann"}, "the reviewer approved what the fixer left; autofix goes on"},
		{2, []string{"rev-ann", "alice"}, "the reviewers approved what the fixer left; autofix goes on"},
		{3, []string{"rev-ann"}, "you answered what the fixer left, and the reviewer approved the rest; autofix goes on"},
	} {
		if got := liftWords(c.n, c.approvers, "autofix goes on"); got != c.want {
			t.Errorf("liftWords(%d, %v) = %q, want %q", c.n, c.approvers, got, c.want)
		}
	}
}
