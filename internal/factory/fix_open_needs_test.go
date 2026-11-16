package factory

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// The look's needs you (fix_open_needs.go): the ports of the engine's
// fix_open_needs_test.go, under their names, and the look's own rows
// (DECISIONS "The factory's look raises and lifts its needs you by
// request"). magnum's side of the requests, its handler, is the engine's
// (fix_factory.go) and tested there: here magnum's fake registry answers
// them as that handler does (magnumTakesAttention).

// magnumTakesAttention has magnum answer the attention requests the factory
// writes as its handler does (the engine's requestFixAttention): a raise
// moves a reviewed PR, or one whose attention the factory raised (its mark),
// to needs attention, kind fix, in fixwork.AttentionMessage's words of the
// why, and refuses any other; a lift puts it back to reviewed while its
// message is still those words, and says there is nothing to lift
// otherwise. Each answer is there when the factory next reads it.
func (r *lookRig) magnumTakesAttention() {
	marks := map[PRRef]string{}
	r.reqs.mu.Lock()
	defer r.reqs.mu.Unlock()
	r.reqs.attention = func(p fixwork.AttentionPayload) (string, string) {
		ref := PRRef{Repo: p.Repo, Number: p.Number}
		msg, label := fixwork.AttentionMessage(p.Why), prLabel(ref)
		r.fixes.mu.Lock()
		defer r.fixes.mu.Unlock()
		l, now := r.fixes.looks[ref], r.clock.Now()
		cur := store.Deref(l.PR.LastError)
		switch {
		case p.Raise && l.PR.State == store.PRNeedsAttention && cur == msg:
			return store.RequestDone, label + " needs you for that already"
		case p.Raise && (l.PR.State == store.PRReviewed || l.PR.State == store.PRNeedsAttention && marks[ref] == cur):
			l.PR.State, l.PR.LastError, l.Attention, l.PR.UpdatedAt = store.PRNeedsAttention, new(msg), attention.KindFix, now
			marks[ref] = msg
			r.fixes.looks[ref] = l
			return store.RequestDone, label + " needs you: " + msg
		case p.Raise:
			return store.RequestFailed, label + " is " + l.PR.State + ": the factory raises the attention of a reviewed PR alone"
		case l.PR.State != store.PRNeedsAttention || cur != msg:
			return store.RequestDone, label + ": nothing to lift: its attention is not that one"
		}
		l.PR.State, l.PR.LastError, l.Attention, l.PR.UpdatedAt = store.PRReviewed, nil, "", now
		delete(marks, ref)
		r.fixes.looks[ref] = l
		return store.RequestDone, label + ": " + fixwork.AttentionLifted + ": PR reviewed"
	}
}

// row is magnum's row of the shop PR as its fake registry holds it.
func (r *lookRig) row() store.PR {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	return r.fixes.looks[shopPR].PR
}

// attentionKind is the kind of magnum's attention of the shop PR.
func (r *lookRig) attentionKind() string {
	r.fixes.mu.Lock()
	defer r.fixes.mu.Unlock()
	return r.fixes.looks[shopPR].Attention
}

// wantRow fails unless magnum's row of the shop PR is in state.
func (r *lookRig) wantRow(state string) store.PR {
	r.t.Helper()
	pr := r.row()
	if pr.State != state {
		r.t.Fatalf("magnum's row is %s (%q), want %s", pr.State, store.Deref(pr.LastError), state)
	}
	return pr
}

// raises and lifts are the look's attention requests of each kind.
func (r *lookRig) raises() []fixwork.AttentionPayload { return r.attentionsOf(true) }
func (r *lookRig) lifts() []fixwork.AttentionPayload  { return r.attentionsOf(false) }

func (r *lookRig) attentionsOf(raise bool) []fixwork.AttentionPayload {
	r.t.Helper()
	var out []fixwork.AttentionPayload
	for _, a := range r.reqs.attentions(r.t) {
		if a.Raise == raise {
			out = append(out, a)
		}
	}
	return out
}

// alertsWith are the alerts whose words hold s.
func (r *lookRig) alertsWith(s string) []string {
	r.t.Helper()
	var out []string
	for _, ev := range r.events(0, "alert") {
		if strings.Contains(ev.Text, s) {
			out = append(out, ev.Text)
		}
	}
	return out
}

// eventOf is the newest event of kind, false for none.
func (r *lookRig) eventOf(kind string) (string, bool) {
	r.t.Helper()
	evs := r.events(0, kind)
	if len(evs) == 0 {
		return "", false
	}
	return evs[len(evs)-1].Text, true
}

// colleagues are rev-ann's unanswered thread 4322458360, its first comment
// an hour before t0, and others' threads.
func colleague(id int64, by string, body string) github.Thread {
	return thread(id, "lib/sandbox.rb", 185, t0.Add(-time.Hour), []string{by}, body)
}

// handedFile is the fixer's file of a cycle that got ts, unanswered.
func handedFile(ts ...github.Thread) *fixwork.ExternalItems {
	var file []fixwork.ExternalThread
	for _, th := range ts {
		c := th.Comments[0]
		file = append(file, fixwork.ExternalThread{CommentID: c.ID, URL: c.URL, Comments: []fixwork.ExternalComment{{ID: c.ID, Author: c.AuthorLogin}}})
	}
	return fileWith(file...)
}

// lookLeaves runs, on the shop PR (a clean review of magnum's), one cycle
// of the factory's whose fixer got ts and answered none of them on GitHub,
// then the look that sees it ended and raises what it left, and the look
// that reads magnum's answer to the raise (magnumTakesAttention).
func lookLeaves(t *testing.T, ts ...github.Thread) *lookRig {
	t.Helper()
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.tick() // the look's first look: its ledger begins
	r.clock.Add(time.Minute)
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(ts...))
	r.threads.set(7, ts...)
	r.touch(shopPR)
	r.tick() // the look sees the cycle ended, and raises what it left
	r.clock.Add(time.Minute)
	r.tick() // the look reads magnum's answer
	return r
}

// A loop was handed a colleague's thread, and the fixer neither replied nor
// listed it: the next look asks magnum to raise the PR's attention, kind
// fix, by request, with the thread's link and its own cause, once magnum
// took it records the raise in magnum's words, says fix.open_needs_you and
// alerts you; the verdict then needs your attention. Nothing raised it
// before: the loop's settle sees only the fixer's own Needs you entries.
func TestAPersonsItemTheRunLeftUnansweredNeedsYou(t *testing.T) {
	r := lookLeaves(t, colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr"))
	pr := r.wantRow(store.PRNeedsAttention)
	link := shopPage + "#discussion_r4322458360"
	if kind := r.attentionKind(); kind != attention.KindFix || !strings.Contains(store.Deref(pr.LastError), "1 item the fixer left needs you: "+link) {
		t.Errorf("magnum's row: attention %q, last_error %q", kind, store.Deref(pr.LastError))
	}
	raises := r.raises()
	if len(raises) != 1 || raises[0].Cause != causeOpen || raises[0].Why != attention.LookRaiseText(1, []string{link}) {
		t.Fatalf("raises = %+v, want one, cause open, in the look's words", raises)
	}
	l := r.ledger()
	if !slices.Equal(l.Raised, []string{"thread:4322458360@4322458360"}) || l.RaisedMsg != store.Deref(pr.LastError) || l.Asked != nil {
		t.Errorf("ledger raised %v %q, asked %+v; want the raise in magnum's words", l.Raised, l.RaisedMsg, l.Asked)
	}
	if ev, ok := r.eventOf("fix.open_needs_you"); !ok || !strings.Contains(ev, "1 item the fixer left needs you: "+shopShown+"#discussion_r4322458360") {
		t.Errorf("fix.open_needs_you = %q, %v", ev, ok)
	}
	if got := r.alertsWith("example/shop#7 needs you: 1 item the fixer left needs you"); len(got) != 1 {
		t.Errorf("alerts = %v, want one", got)
	}
	r.wantOpen(fixwork.OpenNeedsYou, "needs your attention (fix)")
	r.wantNothingQueued()
}

// talkable#12086 sat in needs_attention for 37 hours on the look's raise:
// its pr.needs_attention event read "fix: fix: ..." and named the fixer's
// pane and `magnum fix`, and `magnum fix --done` was refused with "`magnum
// status` says what". The factory's raise says "fix: " once and is the
// look's raise, whose remedy is the lift (an answer on GitHub or the
// reviewer's approval); the factory's fix_done refuses it with the lift,
// and the PR stays where it is. magnum's own `magnum fix --done` refuses
// the factory's raise too (the engine's TestTheLooksRaiseSaysHowItLifts,
// its row of the factory's raise).
func TestTheLooksRaiseSaysHowItLifts(t *testing.T) {
	r := lookLeaves(t, colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr"))
	msg := store.Deref(r.wantRow(store.PRNeedsAttention).LastError)
	if strings.Count(msg, "fix: ") != 1 || !attention.LookRaise(msg) {
		t.Errorf("magnum's words = %q, want the look's raise, \"fix: \" once", msg)
	}
	if fix := attention.Explain(attention.KindFix, msg, "shop#7").Fix; !strings.HasPrefix(fix, attention.LookLift) ||
		!strings.Contains(fix, "`magnum fix --done` does not apply") {
		t.Errorf("the remedy = %q, want the lift on GitHub", fix)
	}
	for _, seen := range []string{msg, "fix: 2 items the fixer left need you: " + shopPage + "#discussion_r1, " + shopPage + "#discussion_r2"} {
		if _, err := r.e.doneFix(r.ctx, FixDonePayload{PRRef: shopPR, Seen: seen}); err == nil || !strings.HasSuffix(err.Error(), attention.LookLift) ||
			!strings.Contains(err.Error(), "nothing changed") {
			t.Errorf("fix_done of %q: %v, want refused with the lift", seen, err)
		}
	}
	if got := store.Deref(r.wantRow(store.PRNeedsAttention).LastError); got != msg {
		t.Errorf("the refusal changed magnum's words to %q", got)
	}
	if n := len(r.lifts()); n != 0 {
		t.Errorf("lifts = %d after the refusal, want none", n)
	}
}

// A loop's own Needs you put "fix: " twice before its words in magnum's
// pr.needs_attention event, as 23 of them read. The factory's loop end
// says "fix: " once, in its event and in the words magnum stores.
func TestALoopsNeedsYouEventSaysFixOnce(t *testing.T) {
	r := newSettleRig(t)
	w := r.leftADecision()
	ev := r.events(w.TaskID, "fix.needs_you")
	if len(ev) == 0 {
		t.Fatal("no fix.needs_you event")
	}
	if text := ev[len(ev)-1].Text; strings.Count(text, "fix: ") != 1 || strings.Contains(text, "fix: fix: ") {
		t.Errorf("fix.needs_you = %q, want \"fix: \" once", text)
	}
	raised := r.reqs.attentions(t)
	if len(raised) == 0 || !raised[len(raised)-1].Raise {
		t.Fatalf("attention requests = %+v, want the loop's raise", raised)
	}
	if msg := fixwork.AttentionMessage(raised[len(raised)-1].Why); strings.Count(msg, "fix: ") != 1 || !strings.HasPrefix(msg, "fix: ") {
		t.Errorf("magnum's words = %q, want \"fix: \" once", msg)
	}
}

// A bot's receipt on the conversation that the loop left unanswered is
// seen: no attention, and the PR is idle.
func TestABotReceiptTheRunLeftUnansweredIsSeen(t *testing.T) {
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.tick()
	r.clock.Add(time.Minute)
	receipt := github.PRComment{ID: 701, URL: shopPage + "#issuecomment-701", Body: "Review done.", CreatedAt: r.clock.Now(), AuthorLogin: "review-tool",
		AuthorType: "Bot"}
	file := fileWith()
	file.Conversation = []fixwork.ExternalRemark{{Kind: "comment", ID: 701, URL: receipt.URL, Author: "review-tool", Body: receipt.Body}}
	r.cycleWith("run-f1", "r-review", r.clock.Now(), file)
	r.threads.mu.Lock()
	r.threads.comments[7] = []github.PRComment{receipt}
	r.threads.mu.Unlock()
	r.touch(shopPR)
	r.tick()
	r.clock.Add(time.Minute)
	r.tick()
	if _, ok := r.ledger().Handed["remark:701"]; !ok {
		t.Fatalf("handed = %v, want the receipt the fixer had", r.ledger().Handed)
	}
	r.wantRow(store.PRReviewed)
	if n := len(r.raises()); n != 0 {
		t.Errorf("raises = %d for a bot's receipt", n)
	}
	r.wantOpen(fixwork.OpenIdle, "nothing open")
}

// A bot's inline thread is a finding: one the loop left unanswered needs
// you, as a person's does.
func TestABotThreadTheRunLeftUnansweredNeedsYou(t *testing.T) {
	r := lookLeaves(t, thread(4322458500, "app/b.rb", 3, t0.Add(-time.Hour), []string{"review-bot"}, "P1: unsafe call"))
	r.wantRow(store.PRNeedsAttention)
	if raises := r.raises(); len(raises) != 1 || !strings.Contains(raises[0].Why, shopPage+"#discussion_r4322458500") {
		t.Errorf("raises = %+v, want the bot's thread", raises)
	}
}

// answerIn is th with your reply, a minute after its last comment.
func answerIn(th github.Thread, id int64) github.Thread {
	last := th.Comments[len(th.Comments)-1]
	return youSay(th, id, "kept on purpose", last.CreatedAt.Add(time.Minute))
}

// readAgain moves the clock a minute, has GitHub show the shop PR changed
// and runs a tick.
func (r *lookRig) readAgain() {
	r.t.Helper()
	r.clock.Add(time.Minute)
	r.touch(shopPR)
	r.tick()
}

// You answer the thread the fixer left: the look's next whole read sees it
// answered and asks magnum to lift the attention in the raise's words, and
// once magnum lifted it, forgets the raise and says so (fix.open_answered);
// magnum's row is back to reviewed. Your own comment is no item. When the
// reviewer answers you in turn, that is a new item, and the look starts a
// loop for it (T4d.2's start, added at its merge): autofix goes on.
func TestYourAnswerToEveryItemLiftsTheNeedsYou(t *testing.T) {
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r := lookLeaves(t, th)
	raised := store.Deref(r.wantRow(store.PRNeedsAttention).LastError)
	answered := answerIn(th, 4322458400)
	r.threads.set(7, answered)
	r.readAgain() // the look reads your answer, and asks the lift
	lifts := r.lifts()
	if len(lifts) != 1 || lifts[0].Cause != causeOpen || fixwork.AttentionMessage(lifts[0].Why) != raised {
		t.Fatalf("lifts = %+v, want one in the raise's words %q", lifts, raised)
	}
	if l := r.ledger(); l.RaisedMsg != raised || len(l.Raised) == 0 {
		t.Errorf("the ledger forgot the raise before magnum's answer: %+v", l)
	}
	if _, ok := r.eventOf("fix.open_answered"); ok {
		t.Error("fix.open_answered before magnum lifted")
	}
	r.clock.Add(time.Minute)
	r.tick() // the look reads magnum's answer
	r.wantRow(store.PRReviewed)
	if ev, ok := r.eventOf("fix.open_answered"); !ok || !strings.HasSuffix(ev, "you answered what the fixer left; autofix goes on") {
		t.Errorf("fix.open_answered = %q, %v", ev, ok)
	}
	if l := r.ledger(); len(l.Raised) > 0 || l.RaisedMsg != "" || l.Asked != nil {
		t.Errorf("ledger raised %v %q, asked %+v after the lift, want the raise forgotten", l.Raised, l.RaisedMsg, l.Asked)
	}
	again := thread(4322458360, "lib/sandbox.rb", 185, t0.Add(-time.Hour), []string{"rev-ann", "zhuravel", "rev-ann"}, "MINOR: `run` drops stderr")
	r.threads.set(7, again)
	r.readAgain()
	r.wantOpen(fixwork.OpenFixing, "starts a fix loop on 1 thread of a person")
	if n := len(r.raises()); n != 1 {
		t.Errorf("raises = %d, want the reviewer's new answer as work, not raised", n)
	}
	r.e.waitBackground()
	r.tick()
	r.wantAutofixLoop()
	x := r.turnFile()
	if len(x.Threads) != 1 || x.Threads[0].CommentID != 4322458360 || x.Threads[0].Waits {
		t.Errorf("the loop's threads %+v, want the reviewer's answered thread as its fixer's work", x.Threads)
	}
}

// loopsOwn makes magnum's row of the shop PR need you for a loop's own
// Needs you, in its words.
func (r *lookRig) loopsOwn(words string) {
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention, l.PR.UpdatedAt = store.PRNeedsAttention, new(words), attention.KindFix, r.clock.Now()
	})
}

// A loop that ends in its own Needs you (here a push that failed) next to a
// person's leftover: the look leaves magnum's words as the loop's raise
// wrote them, and after you answer the thread the PR stays in
// needs_attention, which only you can lift.
func TestTheLookNeverRewritesOrLiftsALoopsOwnNeedsYou(t *testing.T) {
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
	r.clock.Add(time.Minute)
	r.tick()
	if got := store.Deref(r.wantRow(store.PRNeedsAttention).LastError); got != loops {
		t.Errorf("magnum's words = %q, want the loop's %q", got, loops)
	}
	r.threads.set(7, answerIn(th, 4322458400))
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick()
	if got := store.Deref(r.wantRow(store.PRNeedsAttention).LastError); got != loops {
		t.Errorf("magnum's words = %q after your answer, want the loop's %q", got, loops)
	}
	if a := r.reqs.attentions(t); len(a) != 0 {
		t.Errorf("attention requests = %+v, want none over a loop's own Needs you", a)
	}
}

// The look raised a thread (its message in magnum's words), then a loop on
// the PR ended in its own Needs you (a push that failed), whose raise
// replaced the look's words (the factory's raise replaces its own earlier
// attention): your answer to the raised thread lifts nothing, as the
// loop's Needs you is yours to act on. The look does not even ask the lift
// (which magnum would answer with nothing to lift). The loop's end is its
// raise by request, as the loop's end asks it (raiseAttention).
func TestYourAnswerNeverLiftsALoopsNeedsYouThatFollowedTheLooksRaise(t *testing.T) {
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r := lookLeaves(t, th)
	raised := store.Deref(r.wantRow(store.PRNeedsAttention).LastError)
	if _, err := r.e.askMagnum(r.ctx, fixwork.ReqFixAttention, fixwork.AttentionPayload{Repo: shopPR.Repo, Number: shopPR.Number, Raise: true,
		Cause: causeFailed, Why: "claude-fix's push failed: remote rejected"}); err != nil {
		t.Fatal(err)
	}
	msg := store.Deref(r.wantRow(store.PRNeedsAttention).LastError)
	if msg == raised {
		t.Fatalf("magnum's words = %q: the loop's raise did not replace the look's", msg)
	}
	r.threads.set(7, answerIn(th, 4322458400))
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick()
	if got := store.Deref(r.wantRow(store.PRNeedsAttention).LastError); got != msg {
		t.Errorf("magnum's words = %q, want the loop's %q", got, msg)
	}
	if n := len(r.lifts()); n != 0 {
		t.Errorf("lifts = %d: the look asked to lift the loop's Needs you", n)
	}
	if _, ok := r.eventOf("fix.open_answered"); ok {
		t.Error("the look lifted the loop's Needs you")
	}
}

// The lift is compare-and-set on the look's own words: a Needs you a loop
// writes while the look reads GitHub (after the look read magnum's row) is
// never lifted by your answer to what the look raised. magnum lifts only
// while its words are the raise's, and answers nothing to lift; the look
// keeps its raise and says nothing was answered.
func TestALoopsNeedsYouWrittenDuringTheLooksReadIsNeverLifted(t *testing.T) {
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r := lookLeaves(t, th)
	raised := store.Deref(r.wantRow(store.PRNeedsAttention).LastError)
	const loops = "fix: claude-fix's push failed: remote rejected"
	var once sync.Once
	r.threads.mu.Lock()
	r.threads.onRead = func(string) { once.Do(func() { r.loopsOwn(loops) }) }
	r.threads.mu.Unlock()
	r.threads.set(7, answerIn(th, 4322458400))
	r.readAgain() // the read sees your answer; magnum's row changed during it
	if n := len(r.lifts()); n != 1 {
		t.Fatalf("lifts = %d, want the look's lift on the row it read", n)
	}
	r.clock.Add(time.Minute)
	r.tick() // magnum answered nothing to lift
	if got := store.Deref(r.wantRow(store.PRNeedsAttention).LastError); got != loops {
		t.Errorf("magnum's words = %q, want the loop's %q", got, loops)
	}
	if _, ok := r.eventOf("fix.open_answered"); ok {
		t.Error("fix.open_answered for a lift magnum did not make")
	}
	if l := r.ledger(); l.RaisedMsg != raised || l.Asked != nil {
		t.Errorf("ledger raised %q, asked %+v; want the raise kept, the request answered", l.RaisedMsg, l.Asked)
	}
}

// A failed run's Needs you has no item behind it: the look never lifts it.
func TestAFailedRunsNeedsYouIsNeverLiftedByTheLook(t *testing.T) {
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.edit(shopPR, func(l *FixLook) { l.Stands.Counts[2] = 1 }) // a P2 to fix
	r.loopsOwn("fix: claude-fix's run failed: the fixer's report is missing")
	for range 3 {
		r.clock.Add(40 * time.Minute)
		r.tick()
	}
	r.wantRow(store.PRNeedsAttention)
	if a := r.reqs.attentions(t); len(a) != 0 {
		t.Errorf("attention requests = %+v over a failed run's Needs you", a)
	}
}

// lateReview makes magnum's row of the shop PR wait for its re-review of
// headA, due an hour from now.
func (r *lookRig) lateReview() {
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.ReviewedSHA, l.PR.NextEligibleAt = store.PRRereviewPending, new(strings.Repeat("0", 40)), new(r.clock.Now().Add(time.Hour))
	})
}

// lateAlerts are the alerts of magnum's late review of headA.
func (r *lookRig) lateAlerts() int {
	return len(r.alertsWith("magnum's review of aaaaaaa is late"))
}

// magnum's late review of a head is alerted, and recorded, once per head.
func TestMagnumLateToastsOncePerHead(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.lateReview()
	r.clock.Add(3*time.Hour + time.Minute)
	r.look()
	r.look()
	if n := r.lateAlerts(); n != 1 {
		t.Errorf("late alerts = %d, want one", n)
	}
	evs := r.events(0, "fix.open_magnum_late")
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "magnum has not reviewed aaaaaaa since") || !strings.Contains(evs[0].Text, headA) {
		t.Errorf("fix.open_magnum_late = %+v, want one for the head, in the verdict's words", evs)
	}
	if l := r.ledger(); l.LateToasted != headA {
		t.Errorf("late toasted = %q, want the head", l.LateToasted)
	}
}

// The late alert goes with [factory] fix off too: it raises nothing on
// magnum's row, and only the factory's look sees a PR the factory fixes
// (magnum's own look leaves it alone).
func TestMagnumLateAlertsWithTheKeyOff(t *testing.T) {
	r := newLookRig(t)
	r.cfg.Factory.Fix = config.FactoryFixOff
	r.tick()
	r.lateReview()
	r.clock.Add(3*time.Hour + time.Minute)
	r.tick()
	if n := r.lateAlerts(); n != 1 {
		t.Errorf("late alerts = %d with the key off, want one", n)
	}
}

// No alert of a late review goes out for quiet hours that held it: the
// review due an hour before they began, which their hold kept from
// starting, is late neither inside them nor at their end, when the round
// they held can start at last; the late clock counts from their end, and a
// review still not started magnum_late_after after it is alerted, once.
func TestMagnumLateToastsNothingForQuietHoursThatHeldIt(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.lateReview()
	now := r.clock.Now()
	start, end := now.Add(2*time.Hour).Truncate(time.Minute), now.Add(6*time.Hour).Truncate(time.Minute)
	r.cfg.Daemon.QuietHours = start.Local().Format("15:04") + "-" + end.Local().Format("15:04")
	look := func() int {
		t.Helper()
		r.look()
		return r.lateAlerts()
	}
	r.clock.Add(3*time.Hour + time.Minute) // past due + magnum_late_after, inside quiet hours
	look()
	if n := look(); n != 0 {
		t.Errorf("late alerts inside quiet hours = %d, want none", n)
	}
	r.clock.Set(end)
	if n := look(); n != 0 {
		t.Errorf("late alerts at the end of quiet hours = %d, want none: the clock counts from there", n)
	}
	r.clock.Set(end.Add(2*time.Hour - time.Minute))
	if n := look(); n != 0 {
		t.Errorf("late alerts a minute before magnum_late_after past the window's end = %d, want none", n)
	}
	r.clock.Set(end.Add(2 * time.Hour))
	look()
	if n := look(); n != 1 {
		t.Errorf("late alerts magnum_late_after past the window's end = %d, want one", n)
	}
}

// A review the pause held from starting is not late while it lasts (the
// factory's pause, which `magnum pause` sets on both daemons), and the late
// clock counts from `magnum resume` (the end of magnum's pause, read from
// magnum's events).
func TestMagnumLateCountsFromTheEndOfAPause(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.lateReview()
	paused := r.clock.Now()
	r.pause(time.Time{}, "")
	look := func() int {
		t.Helper()
		r.tick()
		return r.lateAlerts()
	}
	r.clock.Add(3*time.Hour + time.Minute) // past due + magnum_late_after
	if n := look(); n != 0 {
		t.Errorf("late alerts under the pause = %d, want none", n)
	}
	r.wantOpen(fixwork.OpenWaits, "paused by you: magnum's review of aaaaaaa waits for `magnum resume`")
	if err := RemovePause(r.layout); err != nil {
		t.Fatal(err)
	}
	r.fixes.mu.Lock()
	r.fixes.pauses = []fixwork.Hold{{From: paused, To: r.clock.Now()}}
	r.fixes.mu.Unlock()
	if n := look(); n != 0 {
		t.Errorf("late alerts at `magnum resume` = %d, want none: the clock counts from there", n)
	}
	r.clock.Add(2*time.Hour - time.Minute)
	if n := look(); n != 0 {
		t.Errorf("late alerts a minute before magnum_late_after past the resume = %d, want none", n)
	}
	r.clock.Add(time.Minute)
	if n := look(); n != 1 {
		t.Errorf("late alerts magnum_late_after past the resume = %d, want one", n)
	}
}

// A raise magnum's requests table did not take (its write failed) is asked
// again at the next ticks, said once while it fails, and recorded only once
// magnum took it: the ledger holds no raise of a request magnum never had.
func TestALookRaiseMagnumDidNotTakeIsAskedAgain(t *testing.T) {
	r := newLookRig(t)
	r.magnumTakesAttention()
	r.reqs.mu.Lock()
	r.reqs.err = errors.New("database is locked")
	r.reqs.mu.Unlock()
	r.tick()
	r.clock.Add(time.Minute)
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	r.threads.set(7, th)
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick()
	if l := r.ledger(); len(l.Raised) > 0 || l.RaisedMsg != "" || l.Asked == nil || l.Asked.Request != 0 {
		t.Fatalf("ledger raised %v %q, asked %+v; want the raise unsent, not recorded", l.Raised, l.RaisedMsg, l.Asked)
	}
	r.wantRow(store.PRReviewed)
	var said int
	for _, ev := range r.events(0, "fix.attention") {
		if strings.Contains(ev.Text, "magnum could not be asked to raise") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the failed write was said %d times over two ticks, want once", said)
	}
	r.reqs.mu.Lock()
	r.reqs.err = nil
	r.reqs.mu.Unlock()
	r.clock.Add(time.Minute)
	r.tick() // asked again
	r.clock.Add(time.Minute)
	r.tick() // magnum's answer
	r.wantRow(store.PRNeedsAttention)
	if l := r.ledger(); !slices.Equal(l.Raised, []string{"thread:4322458360@4322458360"}) || l.Asked != nil {
		t.Errorf("ledger raised %v, asked %+v; want the raise magnum took", l.Raised, l.Asked)
	}
	if n := len(r.raises()); n != 1 {
		t.Errorf("raises in magnum's table = %d, want one", n)
	}
}

// The look alerts you once per set of keys it raised: a raise magnum took
// alerts once, and looks over the same leftovers ask nothing more and alert
// nothing more. The same set raised again within a day (the reviewer's
// approval accepted it and the look lifted it, then the approval was
// dismissed) alerts nothing more; a new set (an item a later loop left)
// alerts again.
func TestTheLookAlertsOncePerSetOfKeys(t *testing.T) {
	first := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r := lookLeaves(t, first)
	for range 3 {
		r.readAgain()
	}
	if n := len(r.raises()); n != 1 {
		t.Errorf("raises = %d over looks at the same leftovers, want one", n)
	}
	if got := r.alertsWith("needs you: 1 item the fixer left"); len(got) != 1 {
		t.Fatalf("alerts = %v, want one for the set", got)
	}
	approval := github.Review{DatabaseID: 9100, State: "APPROVED", URL: shopPage + "#pullrequestreview-9100", SubmittedAt: r.clock.Now(),
		AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"}
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{approval}
	r.threads.mu.Unlock()
	r.readAgain() // the approval accepts the item: the lift
	r.clock.Add(time.Minute)
	r.tick()
	r.wantRow(store.PRReviewed)
	approval.State = "DISMISSED"
	r.threads.mu.Lock()
	r.threads.reviews[7] = []github.Review{approval}
	r.threads.mu.Unlock()
	r.readAgain() // the same set waits for you again
	r.clock.Add(time.Minute)
	r.tick()
	r.wantRow(store.PRNeedsAttention)
	if n := len(r.raises()); n != 2 {
		t.Fatalf("raises = %d, want the set raised again", n)
	}
	if got := r.alertsWith("needs you: 1 item the fixer left"); len(got) != 1 {
		t.Errorf("alerts = %v, want none more for the same set within a day", got)
	}
	r.threads.set(7, answerIn(first, 4322458400))
	r.readAgain() // your answer: the lift
	r.clock.Add(time.Minute)
	r.tick()
	r.wantRow(store.PRReviewed)
	second := colleague(4322458500, "alice", "And this?")
	r.clock.Add(time.Minute)
	r.cycleWith("run-f2", "r-review", r.clock.Now(), handedFile(second))
	r.threads.set(7, answerIn(first, 4322458400), second)
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick()
	if got := r.alertsWith("needs you: 1 item the fixer left needs you: " + shopShown + "#discussion_r4322458500"); len(got) != 1 {
		t.Errorf("alerts = %v, want one for the new set", r.alertsWith("needs you"))
	}
}

// The look raises only a reviewed PR, as magnum takes the factory's raise
// of no other: a PR in another state has its leftovers listed in the
// verdict, and no raise is asked. With [factory] fix off the look raises
// nothing new either; its verdict lists the leftovers.
func TestTheLookRaisesOnlyAReviewedPRWithTheKeyOn(t *testing.T) {
	for name, edit := range map[string]func(r *lookRig){
		"a PR magnum releases": func(r *lookRig) { r.edit(shopPR, func(l *FixLook) { l.PR.State = store.PRReleasing }) },
		"the key off":          func(r *lookRig) { r.cfg.Factory.Fix = config.FactoryFixOff },
	} {
		t.Run(name, func(t *testing.T) {
			r := newLookRig(t)
			r.magnumTakesAttention()
			r.tick()
			r.clock.Add(time.Minute)
			th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
			r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
			r.threads.set(7, th)
			edit(r)
			r.readAgain()
			if v := r.wantOpen(fixwork.OpenNeedsYou, "1 item needs you: 1 thread of a person"); len(v.Needs) != 1 {
				t.Errorf("needs = %+v, want the leftover listed", v.Needs)
			}
			if n := len(r.raises()); n != 0 {
				t.Errorf("raises = %d, want none", n)
			}
		})
	}
}

// A raise magnum refused (its row moved on between the look's read and its
// answer) is said once, and asked again only once magnum's row changed:
// looks over the same row ask nothing, and the verdict lists the leftovers.
func TestARaiseMagnumRefusedIsSaidOnceAndAskedAgainOnceThePRChanged(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.clock.Add(time.Minute)
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	r.threads.set(7, th)
	r.reqs.mu.Lock()
	r.reqs.attention = func(fixwork.AttentionPayload) (string, string) {
		return store.RequestFailed, "example/shop#7 is queued: the factory raises the attention of a reviewed PR alone"
	}
	r.reqs.mu.Unlock()
	r.readAgain()
	for range 3 {
		r.clock.Add(time.Minute)
		r.tick()
	}
	if n := len(r.raises()); n != 1 {
		t.Errorf("raises = %d over a row that did not change, want one", n)
	}
	var said []string
	for _, ev := range r.events(0, "fix.attention") {
		if strings.Contains(ev.Text, "magnum refused to raise") {
			said = append(said, ev.Text)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], "the factory raises the attention of a reviewed PR alone") {
		t.Errorf("refusals said = %v, want one in magnum's words", said)
	}
	r.wantOpen(fixwork.OpenNeedsYou, "1 item needs you")
	r.readAgain() // the PR changed
	if n := len(r.raises()); n != 2 {
		t.Errorf("raises = %d after the PR changed, want it asked again", n)
	}
	r.clock.Add(time.Minute)
	r.tick()
	said = nil
	for _, ev := range r.events(0, "fix.attention") {
		if strings.Contains(ev.Text, "magnum refused to raise") {
			said = append(said, ev.Text)
		}
	}
	if len(said) != 1 {
		t.Errorf("refusals said = %d after the same refusal again, want it said once", len(said))
	}
}

// A lift magnum refused is said once and asked again openReadRetry later;
// while it waits, the raised keys stay (a whole read does not prune them),
// so the lift is asked again on them.
func TestALiftMagnumRefusedIsAskedAgainShortly(t *testing.T) {
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r := lookLeaves(t, th)
	refuse := true
	take := r.reqs.attention
	r.reqs.mu.Lock()
	r.reqs.attention = func(p fixwork.AttentionPayload) (string, string) {
		if refuse {
			return store.RequestFailed, "example/shop#7 moved on meanwhile: database is locked"
		}
		return take(p)
	}
	r.reqs.mu.Unlock()
	r.threads.set(7, answerIn(th, 4322458400))
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick() // the refusal
	r.clock.Add(time.Minute)
	r.tick()
	if n := len(r.lifts()); n != 1 {
		t.Errorf("lifts = %d within openReadRetry of the refusal, want one", n)
	}
	if l := r.ledger(); len(l.Raised) == 0 || l.Asked == nil || l.Asked.Refused == "" {
		t.Fatalf("ledger raised %v, asked %+v; want the raise and the refused lift kept", l.Raised, l.Asked)
	}
	refuse = false
	r.clock.Add(openReadRetry)
	r.tick() // asked again
	r.clock.Add(time.Minute)
	r.tick() // lifted
	if n := len(r.lifts()); n != 2 {
		t.Errorf("lifts = %d, want it asked again after openReadRetry", n)
	}
	r.wantRow(store.PRReviewed)
	if _, ok := r.eventOf("fix.open_answered"); !ok {
		t.Error("no fix.open_answered after magnum lifted")
	}
	var said int
	for _, ev := range r.events(0, "fix.attention") {
		if strings.Contains(ev.Text, "magnum refused to lift") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("the lift's refusal was said %d times, want once", said)
	}
}

// The lift asks magnum in the words it stored for the raise: a raise of
// many items whose words magnum clips to 500 runes is lifted in those
// clipped words (fixwork.AttentionMessage keeps them as they are), so
// magnum's compare takes it.
func TestTheLookLiftsInTheWordsMagnumStored(t *testing.T) {
	var ts []github.Thread
	for i := range 12 {
		ts = append(ts, colleague(int64(4322458000+i*10), "rev-ann", fmt.Sprintf("nit %d", i)))
	}
	r := lookLeaves(t, ts...)
	raised := store.Deref(r.wantRow(store.PRNeedsAttention).LastError)
	if !strings.HasSuffix(raised, "…") {
		t.Fatalf("magnum's words = %q, want them clipped", raised)
	}
	var answered []github.Thread
	for i, th := range ts {
		answered = append(answered, answerIn(th, int64(4322459000+i)))
	}
	r.threads.set(7, answered...)
	r.readAgain()
	if lifts := r.lifts(); len(lifts) != 1 || lifts[0].Why != raised || fixwork.AttentionMessage(lifts[0].Why) != raised {
		t.Fatalf("lifts = %+v, want one in magnum's words %q", lifts, raised)
	}
	r.clock.Add(time.Minute)
	r.tick()
	r.wantRow(store.PRReviewed)
}

// loopsOwnLifted puts magnum's row of the shop PR back to reviewed with no
// attention, by a step of magnum's own, not the look's lift.
func (r *lookRig) loopsOwnLifted() {
	r.edit(shopPR, func(l *FixLook) {
		l.PR.State, l.PR.LastError, l.Attention, l.PR.UpdatedAt = store.PRReviewed, nil, "", r.clock.Now()
	})
}

// A set of keys the look raised is not raised again (the engine's
// openRaise): magnum's row went back to reviewed by a step of its own, not
// the look's lift, and the same items still wait for you: the verdict
// lists them, and no second raise is asked.
func TestASetTheLookRaisedIsNotRaisedAgain(t *testing.T) {
	r := lookLeaves(t, colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr"))
	r.wantRow(store.PRNeedsAttention)
	r.loopsOwnLifted()
	r.readAgain()
	r.clock.Add(time.Minute)
	r.tick()
	r.wantOpen(fixwork.OpenNeedsYou, "1 item needs you: 1 thread of a person")
	if n := len(r.raises()); n != 1 {
		t.Errorf("raises = %d, want the set raised once", n)
	}
}

// A raise magnum has not answered yet is not asked again, nor recorded:
// looks over the same leftovers wait for magnum's answer. So is a lift.
func TestARaiseWaitsForMagnumsAnswer(t *testing.T) {
	r := newLookRig(t)
	r.tick()
	r.clock.Add(time.Minute)
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
	r.threads.set(7, th)
	for range 3 {
		r.readAgain()
	}
	if n := len(r.raises()); n != 1 {
		t.Errorf("raises = %d while magnum has not answered, want one", n)
	}
	if l := r.ledger(); len(l.Raised) > 0 || !l.Asked.Waiting() {
		t.Errorf("ledger raised %v, asked %+v; want the raise waiting for magnum's answer", l.Raised, l.Asked)
	}

	r = lookLeaves(t, th)
	r.reqs.mu.Lock()
	r.reqs.attention = nil // magnum does not answer the lift
	r.reqs.mu.Unlock()
	r.threads.set(7, answerIn(th, 4322458400))
	for range 3 {
		r.readAgain()
	}
	if n := len(r.lifts()); n != 1 {
		t.Errorf("lifts = %d while magnum has not answered, want one", n)
	}
	if l := r.ledger(); l.RaisedMsg == "" || !l.Asked.Waiting() {
		t.Errorf("ledger raised %q, asked %+v; want the raise kept and the lift waiting", l.RaisedMsg, l.Asked)
	}
}

// A request magnum's table no longer holds (Gone) is read on magnum's row:
// a raise its row shows is the raise taken; one it does not show is asked
// again; a lift is asked again while the raise is still up.
func TestARequestMagnumNoLongerHasIsReadOnItsRow(t *testing.T) {
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	gone := func(r *lookRig) {
		r.fixes.mu.Lock()
		defer r.fixes.mu.Unlock()
		for id := range r.fixes.answers {
			r.fixes.answers[id] = MagnumAnswer{Gone: true}
		}
	}
	pending := func(fixwork.AttentionPayload) (string, string) { return store.RequestPending, "" }
	handed := func(t *testing.T, takes bool) *lookRig {
		t.Helper()
		r := newLookRig(t)
		if takes {
			r.magnumTakesAttention()
		} else {
			r.reqs.attention = pending
		}
		r.tick()
		r.clock.Add(time.Minute)
		r.cycleWith("run-f1", "r-review", r.clock.Now(), handedFile(th))
		r.threads.set(7, th)
		r.readAgain() // the raise
		gone(r)
		r.clock.Add(time.Minute)
		r.tick()
		return r
	}
	t.Run("a raise magnum's row shows", func(t *testing.T) {
		r := handed(t, true)
		if l := r.ledger(); len(l.Raised) != 1 || l.Asked != nil {
			t.Errorf("ledger raised %v, asked %+v; want the raise taken", l.Raised, l.Asked)
		}
	})
	t.Run("a raise magnum's row does not show", func(t *testing.T) {
		r := handed(t, false)
		r.clock.Add(time.Minute)
		r.tick()
		if l := r.ledger(); len(l.Raised) > 0 {
			t.Errorf("ledger raised %v: a raise magnum's row does not show was taken", l.Raised)
		}
		if n := len(r.raises()); n != 2 {
			t.Errorf("raises = %d, want it asked again", n)
		}
	})
	t.Run("a lift", func(t *testing.T) {
		r := lookLeaves(t, th)
		r.reqs.mu.Lock()
		r.reqs.attention = pending
		r.reqs.mu.Unlock()
		r.threads.set(7, answerIn(th, 4322458400))
		r.readAgain() // the lift
		gone(r)
		r.clock.Add(time.Minute)
		r.tick() // gone: dropped
		r.clock.Add(time.Minute)
		r.tick() // asked again
		if n := len(r.lifts()); n != 2 {
			t.Errorf("lifts = %d, want the lift asked again", n)
		}
		if _, ok := r.eventOf("fix.open_answered"); ok {
			t.Error("fix.open_answered for a lift magnum's table no longer has")
		}
	})
}

// The look lifts its raise only with no loop at work, on a whole fresh read
// that did not fail and was not cut, with magnum's review at the head, and
// once no raised item is open; each other case asks no lift.
func TestTheLookLiftsOnlyOnAWholeFreshReadWithNoLoopAndMagnumsReviewAtTheHead(t *testing.T) {
	const key = "thread:4322458360@4322458360"
	link := shopPage + "#discussion_r4322458360"
	raised := fixwork.AttentionMessage(attention.LookRaiseText(1, []string{link}))
	open := fixwork.Item{Key: key, Class: fixwork.ClassPerson, Kind: fixwork.ItemThread, URL: link, By: "rev-ann"}
	for name, c := range map[string]struct {
		edit func(r *lookRig, l *fixwork.Ledger)
		lift bool
	}{
		"answered":           {func(*lookRig, *fixwork.Ledger) {}, true},
		"an item still open": {func(_ *lookRig, l *fixwork.Ledger) { l.Read.Others = []fixwork.Item{open} }, false},
		"a loop at work":     {func(r *lookRig, _ *fixwork.Ledger) { r.atWork(registry.PRWorkFixing, r.clock.Now()) }, false},
		"a loop record that does not read": {func(r *lookRig, _ *fixwork.Ledger) {
			if err := os.MkdirAll(r.layout.FactoryPRWork(shopPR.Repo, shopPR.Number), 0o700); err != nil {
				r.t.Fatal(err)
			}
			if err := os.WriteFile(r.e.loopPath(r.w), []byte("{"), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}, false},
		"a read that failed":      {func(r *lookRig, l *fixwork.Ledger) { l.Read.FailedAt = r.clock.Now() }, false},
		"a read GitHub cut short": {func(_ *lookRig, l *fixwork.Ledger) { l.Read.Cut = []string{"over 1000 review threads"} }, false},
		"no read since the PR changed": {func(r *lookRig, l *fixwork.Ledger) {
			l.Read.Print = "an older fingerprint"
			r.cfg.GitHub.BudgetFloor = 500
			r.fixes.mu.Lock()
			r.fixes.lows["talkable-app"] = engine.GitHubLow{Remaining: 10, Until: r.clock.Now().Add(time.Hour)}
			r.fixes.mu.Unlock()
		}, false},
		"magnum's review not at the head": {func(r *lookRig, _ *fixwork.Ledger) {
			r.edit(shopPR, func(l *FixLook) { l.PR.ReviewedSHA = new(headB) })
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLookRig(t)
			r.magnumTakesAttention()
			r.loopsOwn(raised)
			l := fixwork.Ledger{Since: r.clock.Now().Add(-time.Hour), Raised: []string{key}, RaisedMsg: raised,
				Read: fixwork.LedgerRead{Print: openPrint(r.row()), At: r.clock.Now().Add(-time.Minute), Head: headA}}
			c.edit(r, &l)
			r.seedLedger(l)
			r.look()
			if got := len(r.lifts()) == 1; got != c.lift {
				t.Errorf("lifts = %d, want a lift %v", len(r.lifts()), c.lift)
			}
		})
	}
}

// A lift magnum refused, of a raise no longer up on magnum's row (it moved
// on), is dropped: the look asks it no more, and the raised keys go back to
// the prune of a whole read.
func TestARefusedLiftOfARaiseNoLongerUpIsDropped(t *testing.T) {
	th := colleague(4322458360, "rev-ann", "MINOR: `run` drops stderr")
	r := lookLeaves(t, th)
	r.reqs.mu.Lock()
	r.reqs.attention = func(fixwork.AttentionPayload) (string, string) {
		return store.RequestFailed, "example/shop#7 moved on meanwhile: database is locked"
	}
	r.reqs.mu.Unlock()
	r.threads.set(7, answerIn(th, 4322458400))
	r.readAgain() // the lift
	r.clock.Add(time.Minute)
	r.tick() // refused
	r.loopsOwn("fix: claude-fix's push failed: remote rejected")
	r.clock.Add(openReadRetry)
	r.tick()
	if l := r.ledger(); l.Asked != nil || len(l.Raised) > 0 {
		t.Errorf("ledger asked %+v, raised %v; want the refused lift dropped and the answered key pruned", l.Asked, l.Raised)
	}
	if n := len(r.lifts()); n != 1 {
		t.Errorf("lifts = %d, want none asked again", n)
	}
}
