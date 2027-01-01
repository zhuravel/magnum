package buttonserve

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	parkedKey  = "example/shop#7"
	parkedHead = "0123456789abcdef0123456789abcdef01234567"
	newerHead  = "fedcba9876543210fedcba9876543210fedcba98"
	inLine     = "Magnum put the review in line."
)

// parks has a PR of example/shop need your attention of kind now, and gives its id.
func (r *rig) parks(number int, kind string) int64 {
	r.t.Helper()
	ctx := r.t.Context()
	repo, err := r.st.UpsertRepo(ctx, store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", Mode: "pool"})
	if err != nil {
		r.t.Fatal(err)
	}
	n := strconv.Itoa(number)
	up, err := r.st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_" + n, Number: number, URL: "https://github.com/example/shop/pull/" + n,
		Title: new("Coupon expiry"), AuthorLogin: new("alice"), HeadRef: new("coupon"), BaseRef: new("master"), HeadSHA: parkedHead, GHState: store.GHOpen, InitialState: store.PRQueued, Identity: "zhuravel"})
	if err != nil {
		r.t.Fatal(err)
	}
	r.parkAgain(up.PR.ID, kind)
	return up.PR.ID
}

// parkAgain ends the round of PR id as the engine's needsAttention does: the state, the kind, the event.
func (r *rig) parkAgain(id int64, kind string) {
	r.t.Helper()
	ctx, pr := r.t.Context(), r.pr(id)
	err := r.st.TransitionPR(ctx, id, []string{pr.State}, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("forced", false)
		u.Set("last_error", "token ghp_0123456789abcdef0123456789abcdef0123 in /srv/magnum/log")
	})
	if err == nil {
		err = r.st.SetKV(ctx, engine.KVPRAttention(id), kind)
	}
	if err == nil {
		time.Sleep(2 * time.Millisecond) // the registry keeps milliseconds
		_, err = r.st.AppendEvent(ctx, store.Event{Level: "warn", Subject: new("pr:example/shop#" + strconv.Itoa(pr.Number)), Kind: store.EventPRNeedsAttention, Message: kind,
			Data: []byte(`{"stage":"dependencies","cause":"fatal: ghp_0123456789abcdef0123456789abcdef0123 in /srv/magnum/log","what":"build","blame":""}`)})
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) pr(id int64) store.PR {
	r.t.Helper()
	pr, err := r.st.PRByID(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return pr
}

func (r *rig) setPR(id int64, set func(*store.PRUpdate)) {
	r.t.Helper()
	if err := r.st.UpdatePR(r.t.Context(), id, set); err != nil {
		r.t.Fatal(err)
	}
}

// pushes gives PR id a newer commit, as the poll writes it.
func (r *rig) pushes(id int64) {
	r.t.Helper()
	r.setPR(id, func(u *store.PRUpdate) { u.Set("head_sha", newerHead) })
}

// reviews ends the round of PR id with a posted review of the parked head.
func (r *rig) reviews(id int64) {
	r.t.Helper()
	if err := r.st.TransitionPR(r.t.Context(), id, []string{r.pr(id).State}, store.PRReviewed, func(u *store.PRUpdate) {
		u.Set("forced", false)
		u.Set("reviewed_sha", parkedHead)
		u.Set("reviewed_at", time.Now().Add(time.Millisecond))
	}); err != nil {
		r.t.Fatal(err)
	}
}

// reviewRequests are the requests that the review daemon got.
func (r *rig) reviewRequests() []store.Request {
	r.t.Helper()
	qs, err := r.st.RecentRequests(r.t.Context(), 100)
	if err != nil {
		r.t.Fatal(err)
	}
	return qs
}

// endedPR looks now and gives the end of the wait of key.
func (r *rig) endedPR(key string) buttonwire.Ended {
	r.t.Helper()
	r.server.look(r.t.Context())
	for _, e := range r.list().Ended {
		if e.Key == key {
			return e
		}
	}
	r.t.Fatalf("the wait of %s did not end: %+v", key, r.list())
	return buttonwire.Ended{}
}

func TestAParkedPRGetsAButtonAndTheClickPutsItsReviewInLine(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	stale := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	r.needs = []needyou.Item{{Key: parkedKey, Since: stale}}
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	if w.Title != "example/shop#7: “Coupon expiry”" || w.Link != "https://github.com/example/shop/pull/7" || w.Since.IsZero() || w.Since.Equal(stale) || w.AskedRevision != 0 ||
		w.Kind != "needs your attention" || !strings.HasPrefix(w.Question, "The agents reviewed the PR, but no review was posted. ") || len(w.Options) != 0 || !strings.Contains(w.Context, "commit 0123456.") ||
		!strings.Contains(w.Context, "an ordinary review of the PR's newest commit, under the usual rules for posting") {
		t.Fatalf("the wait is %+v", w)
	}
	if o := w.Offers[0]; o.Label != "Review again" || o.Group != buttonwire.GroupOption || o.Number != 0 || o.Style != buttonwire.StylePrimary || len(w.Offers) != 4 {
		t.Fatalf("the buttons are %+v, want Review again in green and three reminders", w.Offers)
	}
	first := takeOf(w.Offers[0], "e1", "")
	res := r.take(first)
	r.wants("the click", res, buttonwire.StateDone, inLine)
	if strings.Contains(res.Words, "posted") || strings.Contains(res.Words, "reviewed") {
		t.Errorf("the words %q claim a review", res.Words)
	}
	if pr := r.pr(id); !pr.Forced || pr.State != store.PRQueued {
		t.Errorf("the PR is %s, forced %v; want its review in line", pr.State, pr.Forced)
	}
	r.wants("another click", r.take(takeOf(w.Offers[0], "e2", "")), buttonwire.StateUsed, "Already sent for review from Slack at ", "changed nothing")
	if e := r.endedPR(parkedKey); !strings.HasPrefix(e.Words, "Sent for review from Slack at ") || e.Revision != w.Revision {
		t.Errorf("the end is %+v", e)
	}
	r.restart()
	if again := r.take(first); again != res {
		t.Errorf("the click again after a restart: %+v, want %+v", again, res)
	}
	if n := len(r.reviewRequests()); n != 1 || len(r.requests()) != 0 {
		t.Errorf("%d requests of a review and %d of the factory, want 1 and none", n, len(r.requests()))
	}
}

func TestOfTwoReviewClicksThatRunOneCounts(t *testing.T) {
	r := newRig(t)
	r.parks(7, attention.KindFailed)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = time.Millisecond })
	a, b := r.take(takeOf(w.Offers[0], "e1", "")), r.take(takeOf(w.Offers[0], "e2", ""))
	r.wants("the first click", a, buttonwire.StateRunning, "works on it")
	for len(r.reviewRequests()) < 2 {
		time.Sleep(time.Millisecond)
	}
	r.tickReview()
	a, b = r.ends(a.Receipt), r.ends(b.Receipt)
	if a.State != buttonwire.StateDone {
		a, b = b, a
	}
	r.wants("the winner", a, buttonwire.StateDone, inLine)
	r.wants("the loser", b, buttonwire.StateUsed, "Already sent for review from Slack")
}

func TestAReviewInMagnumWinsAndEndsTheMessage(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindOverloaded)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.server.looking.Lock()
	if _, err := r.st.EnqueueRequest(t.Context(), engine.ReqReview, engine.ReviewPayload{PRTarget: engine.PRTarget{Ref: parkedKey}}); err != nil {
		t.Fatal(err)
	}
	r.tickReview()
	r.server.looking.Unlock()
	if pr := r.pr(id); !pr.Forced {
		t.Fatalf("`magnum review` left the PR %s, not forced: %+v", pr.State, r.reviewRequests())
	}
	r.wants("the click", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateUsed, "Already sent for review in Magnum.", "changed nothing")
	if e := r.endedPR(parkedKey); e.Words != "Sent for review in Magnum." {
		t.Errorf("the end is %+v", e)
	}
	if n := len(r.reviewRequests()); n != 1 {
		t.Errorf("%d requests, want yours alone", n)
	}
}

func TestALaterAttentionIsANewMessageAndTheOldButtonDoesNothing(t *testing.T) {
	for name, looks := range map[string]bool{"seen in line between them": true, "between two looks": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.parks(7, attention.KindNoReview)
			r.serve()
			old := r.post(r.waitOf(parkedKey))
			r.server.looking.Lock()
			r.setPR(id, func(u *store.PRUpdate) { u.Set("forced", true) })
			if err := r.st.TransitionPR(t.Context(), id, []string{store.PRNeedsAttention}, store.PRQueued, nil); err != nil {
				t.Fatal(err)
			}
			if !looks {
				r.parkAgain(id, attention.KindNoReview)
			}
			r.server.looking.Unlock()
			state, words := buttonwire.StateStale, "needs your attention again"
			if looks {
				if e := r.endedPR(parkedKey); e.Words != "Sent for review in Magnum." {
					t.Errorf("the end is %+v", e)
				}
				r.parkAgain(id, attention.KindNoReview)
			}
			r.wants("the old button", r.take(takeOf(old.Offers[0], "e1", "")), state, words, "Nothing was done")
			w := r.waitOf(parkedKey)
			if w.Revision <= old.Revision || w.Offers[0].ID == old.Offers[0].ID || !looks && w.Reminded <= old.Reminded {
				t.Errorf("the later wait is %+v, want a new revision with new buttons, in a new message", w)
			}
			if pr := r.pr(id); pr.State != store.PRNeedsAttention {
				t.Errorf("the PR is %s: the old button moved it", pr.State)
			}
			r.post(w)
			r.wants("its own button", r.take(takeOf(w.Offers[0], "e2", "")), buttonwire.StateDone, inLine)
		})
	}
}

// One attention takes one click: a PR that is back in it with no new raise on record is not offered again.
func TestAnAttentionThatAClickTookGetsNoCard(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	r.serve()
	r.wants("the click", r.take(takeOf(r.post(r.waitOf(parkedKey)).Offers[0], "e1", "")), buttonwire.StateDone)
	r.endedPR(parkedKey)
	if err := r.st.TransitionPR(t.Context(), id, []string{store.PRQueued}, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("forced", false) }); err != nil {
		t.Fatal(err)
	}
	r.server.look(t.Context())
	if l := r.list(); len(l.Waits) != 0 {
		t.Errorf("the list is %+v, want no card for the attention that ended", l)
	}
	r.parkAgain(id, attention.KindNoReview)
	r.waitOf(parkedKey)
}

func TestANewerCommitGivesTheMessageItsOwnButtonAndTheOldOneDoesNothing(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindFailed)
	r.serve()
	old := r.post(r.waitOf(parkedKey))
	r.server.looking.Lock()
	r.pushes(id)
	r.server.looking.Unlock()
	r.wants("the old button", r.take(takeOf(old.Offers[0], "e1", "")), buttonwire.StateRefused, "The PR has a newer commit", "Nothing was done")
	w := r.waitOf(parkedKey)
	if w.Revision <= old.Revision || w.Reminded != old.Reminded || !strings.Contains(w.Context, "commit fedcba9.") {
		t.Errorf("the wait is %+v, want the newer commit in the same message", w)
	}
	if n := len(r.reviewRequests()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
}

// The message says that the review is in line and no more, whatever became of the review before serve looked.
func TestAClickedReviewIsSaidToBeInLineWhateverBecameOfIt(t *testing.T) {
	for name, change := range map[string]func(r *rig, id int64){"reviewed": (*rig).reviews, "a newer commit": (*rig).pushes} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.parks(7, attention.KindNoReview)
			r.serve()
			w := r.post(r.waitOf(parkedKey))
			r.stop()
			r.sends(w)
			r.tickReview()
			change(r, id)
			r.serve()
			if res := r.ends("receipt-1"); res.State != buttonwire.StateDone || res.Words != inLine {
				t.Errorf("the click = %+v, want %q", res, inLine)
			}
			if e := r.endedPR(parkedKey); !strings.HasPrefix(e.Words, "Sent for review from Slack at ") || strings.Contains(e.Words, "eviewed") {
				t.Errorf("the end is %+v", e)
			}
		})
	}
}

// sends writes a click on the first button of w down as receipt-1 and sends it, while serve is stopped.
func (r *rig) sends(w buttonwire.Wait) {
	r.t.Helper()
	take := takeOf(w.Offers[0], "e1", "")
	take.Offer = hashID(take.Offer)
	c, _, err := r.journal.begin(r.t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
	if err == nil {
		err = (reviewDesk{nil, r.server}).send(r.t.Context(), c)
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

// New buttons while a click still runs would be a second message, whose click asks for a second review.
func TestNoOfferIsRenewedWhileItsClickIsPending(t *testing.T) {
	r := newRig(t)
	r.parks(7, attention.KindNoReview)
	r.serve()
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = time.Millisecond })
	w := r.post(r.waitOf(parkedKey))
	res := r.take(takeOf(w.Offers[0], "e1", ""))
	r.wants("the click", res, buttonwire.StateRunning)
	r.server.looking.Lock()
	if _, err := r.journal.db.ExecContext(t.Context(), "UPDATE waits SET minted_at = ?", stamp(time.Now().Add(-renewAfter-time.Minute))); err != nil {
		t.Fatal(err)
	}
	r.server.looking.Unlock()
	r.server.look(t.Context())
	if again := r.waitOf(parkedKey); again.Revision != w.Revision {
		t.Errorf("the card has revision %d, want %d while its click runs", again.Revision, w.Revision)
	}
	r.tickReview()
	r.wants("the click", r.ends(res.Receipt), buttonwire.StateDone, inLine)
}

// A reminder that falls due while a click runs comes after it, and only when the wait still stands.
func TestADueReminderWaitsForTheClickThatRuns(t *testing.T) {
	for name, taken := range map[string]bool{"the click is taken": true, "the click is refused": false} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.parks(7, attention.KindNoReview)
			r.serve()
			w := r.post(r.waitOf(parkedKey))
			r.wants("the reminder", r.take(takeOf(offerOf(t, w, "Remind me in 1 hour"), "e1", "")), buttonwire.StateDone, "Quiet until ")
			r.set(func() { r.held = true })
			r.change(func(o *Options) { o.Timing.First = time.Millisecond })
			res := r.take(takeOf(w.Offers[0], "e2", ""))
			r.wants("the click", res, buttonwire.StateRunning)
			r.server.looking.Lock()
			if _, err := r.journal.db.ExecContext(t.Context(), "UPDATE waits SET remind_at = ?", stamp(time.Now().Add(-time.Minute))); err != nil {
				t.Fatal(err)
			}
			r.server.looking.Unlock()
			r.server.look(t.Context())
			if again := r.waitOf(parkedKey); again.Revision != w.Revision || again.Reminded != w.Reminded {
				t.Errorf("the reminder came while the click runs: %+v", again)
			}
			if !taken {
				r.setPR(id, func(u *store.PRUpdate) { u.Set("pinned", true) })
			}
			r.tickReview()
			if taken {
				r.wants("the click", r.ends(res.Receipt), buttonwire.StateDone, inLine)
				r.endedPR(parkedKey)
				return
			}
			r.wants("the click", r.ends(res.Receipt), buttonwire.StateRefused, "the PR is pinned")
			r.server.look(t.Context())
			if due := r.waitOf(parkedKey); due.Revision == w.Revision || due.Reminded <= w.Reminded || len(due.Offers) != 4 {
				t.Errorf("after the click the wait is %+v, want the reminder's new message", due)
			}
		})
	}
}

func TestOnlyTheAttentionsOfMagnumsRuleGetACard(t *testing.T) {
	r := newRig(t)
	want := map[string]bool{attention.KindFailed: true, attention.KindOverloaded: true, attention.KindNoReview: true}
	keys := map[string]string{}
	for i, kind := range append(attention.Kinds(), "of_a_later_build") {
		r.parks(i+1, kind)
		keys["example/shop#"+strconv.Itoa(i+1)] = kind
	}
	r.serve()
	l := r.list()
	if len(l.Waits) != len(want) || len(l.Ended) != 0 {
		t.Errorf("%d waits and %d ends, want %d and none", len(l.Waits), len(l.Ended), len(want))
	}
	for _, w := range l.Waits {
		if !want[keys[w.Key]] {
			t.Errorf("an attention of the kind %s has a card", keys[w.Key])
		}
	}
}

func TestARefusalOfTheReviewDaemonLeavesTheButtonsAndSaysWhy(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.server.looking.Lock()
	r.setPR(id, func(u *store.PRUpdate) { u.Set("muted", true) })
	r.wants("a click on a muted PR", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateRefused, "Nothing was done: the PR is muted.")
	r.wants("its reminder", r.take(takeOf(w.Offers[1], "e2", "")), buttonwire.StateRefused, "the PR is muted")
	r.setPR(id, func(u *store.PRUpdate) { u.Set("muted", false) })
	r.server.looking.Unlock()
	r.set(func() { r.held = true })
	r.change(func(o *Options) { o.Timing.First = time.Millisecond })
	res := r.take(takeOf(w.Offers[0], "e3", ""))
	for len(r.reviewRequests()) == 0 {
		time.Sleep(time.Millisecond)
	}
	r.setPR(id, func(u *store.PRUpdate) { u.Set("muted", true) })
	r.tickReview()
	r.wants("a click that the daemon refuses", r.ends(res.Receipt), buttonwire.StateRefused, "Nothing was done: the PR is muted")
	if l := r.list(); len(l.Ended) != 0 || r.pr(id).Forced {
		t.Errorf("ended %+v, forced %v; want the wait to stand", l.Ended, r.pr(id).Forced)
	}
}

func TestAPRThatIsMergedOrClosedEndsItsCard(t *testing.T) {
	for state, words := range map[string]string{store.GHMerged: "The PR is merged", store.GHClosed: "The PR is closed"} {
		t.Run(state, func(t *testing.T) {
			r := newRig(t)
			id := r.parks(7, attention.KindNoReview)
			r.serve()
			w := r.post(r.waitOf(parkedKey))
			r.setPR(id, func(u *store.PRUpdate) { u.Set("gh_state", state) })
			r.wants("a click after the end", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateStale, words, "Nothing was done")
			if e := r.endedPR(parkedKey); e.Words != words+". This is not asked any more." {
				t.Errorf("the end is %+v", e)
			}
		})
	}
}

func TestARestartBetweenAReviewClickAndItsResultSendsItOnce(t *testing.T) {
	for name, before := range map[string]func(r *rig, c click) error{
		"written down, not sent": func(*rig, click) error { return nil },
		"sent":                   func(r *rig, c click) error { return (reviewDesk{nil, r.server}).send(r.t.Context(), c) },
		"sent and taken": func(r *rig, c click) error {
			defer r.tickReview()
			return (reviewDesk{nil, r.server}).send(r.t.Context(), c)
		},
		"taken, and it is parked again": func(r *rig, c click) error {
			err := (reviewDesk{nil, r.server}).send(r.t.Context(), c)
			r.tickReview()
			r.parkAgain(1, attention.KindNoReview)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			id := r.parks(7, attention.KindNoReview)
			r.serve()
			w := r.post(r.waitOf(parkedKey))
			r.stop()
			take := takeOf(w.Offers[0], "e1", "")
			take.Offer = hashID(take.Offer)
			c, _, err := r.journal.begin(t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
			if err == nil {
				err = before(r, c)
			}
			if err != nil {
				t.Fatal(err)
			}
			state := r.pr(id).State
			r.serve()
			r.tickReview()
			r.wants("the click", r.ends("receipt-1"), buttonwire.StateDone, inLine)
			if n := len(r.reviewRequests()); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
			if name == "taken, and it is parked again" && (state != store.PRNeedsAttention || r.pr(id).State != state) {
				t.Errorf("the first click moved the later attention: %s", r.pr(id).State)
			}
		})
	}
}

func TestAReviewClickWhileTheReviewDaemonIsStopped(t *testing.T) {
	r := newRig(t)
	r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.set(func() { r.up = false })
	r.change(func(o *Options) { o.Timing.First = 300 * time.Millisecond })
	res := r.take(takeOf(w.Offers[0], "e1", ""))
	for end := time.Now().Add(15 * time.Second); res.Words == wordsRuns && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		res = *r.ask(buttonwire.Request{Type: buttonwire.RequestResult, Receipt: res.Receipt}).Result
	}
	r.wants("the click", res, buttonwire.StateRunning, "Nothing was done yet: the review daemon does not run", "It takes this click if it starts by ")
	r.set(func() { r.ahead = requestOver + time.Minute })
	r.wants("the click, too late", r.ends(res.Receipt), buttonwire.StateRefused, "Nothing was done: the review daemon did not run in time")
	r.set(func() { r.ahead, r.up = 0, true })
}

// Each registry stands for itself: what one does not say ends no wait and leaves no card of the other out.
func TestAReadThatFailsInOneRegistryTouchesNoWaitOfEither(t *testing.T) {
	for name, gone := range map[string]func(*Options){
		"magnum's":      func(o *Options) { o.MagnumDB += ".gone" },
		"the factory's": func(o *Options) { o.FactoryDB += ".gone" },
		"both":          func(o *Options) { o.MagnumDB += ".gone"; o.FactoryDB += ".gone" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.parks(7, attention.KindNoReview)
			id := r.waitsAt("PR-1", "coding")
			r.serve()
			pr, task := r.post(r.waitOf(parkedKey)), r.post(r.waits(id))
			lost := buttonwire.Card{Key: "example/shop#99", Revision: 5}
			r.cards[lost.Key], r.cards["99"] = lost, buttonwire.Card{Key: "99", Revision: 5}
			r.change(gone)
			r.list() // names the lost cards
			r.server.look(t.Context())
			l := r.list()
			if len(l.Waits) != 2 {
				t.Errorf("the list holds %d waits, want both", len(l.Waits))
			}
			for _, e := range l.Ended {
				if name == "both" || ofPR(e.Key) == (name == "magnum's") {
					t.Errorf("%s ended while its registry did not read", e.Key)
				}
			}
			if want := map[string]int{"magnum's": 1, "the factory's": 1, "both": 0}[name]; len(l.Ended) != want {
				t.Errorf("ended %+v, want %d: the card that the registry which reads does not hold", l.Ended, want)
			}
			if name != "the factory's" {
				r.wants("a click", r.take(takeOf(pr.Offers[0], "e1", "")), buttonwire.StateRefused, "Nothing was done", "cannot be read")
			} else {
				r.wants("a click", r.take(takeOf(pr.Offers[0], "e1", "")), buttonwire.StateDone, inLine)
			}
			if name == "magnum's" {
				r.wants("a click on the task", r.take(takeOf(task.Offers[0], "e2", "")), buttonwire.StateDone, wordsWentOn)
			}
		})
	}
}

// One PR that does not read ends nothing, and the others are read.
func TestAPRThatDoesNotReadKeepsItsCard(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	r.parks(8, attention.KindNoReview)
	r.serve()
	r.post(r.waitOf(parkedKey))
	r.post(r.waitOf("example/shop#8"))
	r.server.looking.Lock()
	r.setPR(id, func(u *store.PRUpdate) { u.Set("gh_state", store.GHClosed) })
	if _, err := r.magnumDB().ExecContext(t.Context(), "UPDATE events SET at = 'broken' WHERE subject = ?", "pr:"+parkedKey); err != nil {
		t.Fatal(err)
	}
	r.server.looking.Unlock()
	r.server.look(t.Context())
	if l := r.list(); len(l.Waits) != 1 || l.Waits[0].Key != "example/shop#8" || len(l.Ended) != 0 {
		t.Errorf("the list is %+v, want the other PR and no end", l)
	}
}

func TestAMagnumRegistryOfAnotherBuildIsNotTouched(t *testing.T) {
	r := newRig(t)
	r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.server.looking.Lock()
	defer r.server.looking.Unlock()
	db := r.magnumDB()
	if _, err := db.ExecContext(t.Context(), "PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	r.wants("a click", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateRefused, "cannot be read")
	c := click{receipt: "x", offer: offer{purpose: purpose{expect: "{}"}, key: parkedKey}}
	if err := (reviewDesk{nil, r.server}).send(t.Context(), c); err == nil || !strings.Contains(err.Error(), "schema 1") {
		t.Errorf("send: %v, want a refusal that names the schema", err)
	}
	var v int
	if err := db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&v); err != nil || v != 1 {
		t.Errorf("the registry is at schema %d, %v: serve migrated it", v, err)
	}
}

// The journal knows no click after it was lost: magnum's registry does, also when the review is over.
func TestALostJournalStillSaysThatAClickSentThePR(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.server.looking.Lock()
	r.wants("the click", r.take(takeOf(w.Offers[0], "e1", "")), buttonwire.StateDone)
	if _, err := r.journal.db.ExecContext(t.Context(), "DELETE FROM clicks"); err != nil {
		t.Fatal(err)
	}
	r.reviews(id)
	r.server.looking.Unlock()
	if e := r.endedPR(parkedKey); !strings.HasPrefix(e.Words, "Sent for review from Slack at ") {
		t.Errorf("the end is %+v", e)
	}
}

func TestAReminderOnAParkedPRAsksAgainInANewMessage(t *testing.T) {
	r := newRig(t)
	r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.wants("the reminder", r.take(takeOf(offerOf(t, w, "Remind me in 1 hour"), "e1", "")), buttonwire.StateDone, "Quiet until ")
	if q := r.waitOf(parkedKey); q.Revision != w.Revision || len(q.Offers) != 1 {
		t.Errorf("the quiet wait is %+v", q)
	}
	r.set(func() { r.ahead = 61 * time.Minute })
	if due := r.waitOf(parkedKey); due.Reminded == 0 || len(due.Offers) != 4 {
		t.Errorf("the due reminder gives %+v, want a new message", due)
	}
	if n := len(r.reviewRequests()); n != 0 {
		t.Errorf("a reminder sent %d requests", n)
	}
}

func TestAReviewClickTakesNoTextAndNoOtherUser(t *testing.T) {
	r := newRig(t)
	r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.wants("a text", r.take(takeOf(w.Offers[0], "e1", "accept")), buttonwire.StateRefused, "Nothing was done")
	other := takeOf(w.Offers[0], "e2", "")
	other.User = "U0000000001"
	r.wants("another user", r.take(other), buttonwire.StateRefused, "Only the Slack user")
	if n := len(r.reviewRequests()); n != 0 {
		t.Errorf("%d requests, want none", n)
	}
}

// The error beside an attention can hold a command's output. No message shows it, and a title is cleaned.
func TestNoErrorAndNoSecretOfAPRIsInItsMessage(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindFailed)
	r.setPR(id, func(u *store.PRUpdate) {
		u.Set("title", "Use ghp_0123456789abcdef0123456789abcdef0123\x1b[31m in /srv/magnum/log")
	})
	r.serve()
	w := r.waitOf(parkedKey)
	b, err := json.Marshal(w)
	if err != nil || strings.Contains(string(b), "ghp_") || strings.Contains(string(b), "/srv/") || strings.Contains(w.Title, "\x1b") || !strings.HasPrefix(w.Question, "Magnum could not build the front-end code of this PR in its own folder on the server. ") {
		t.Errorf("the message is %s, %v", b, err)
	}
}

func TestTheFirstMagnumSlackReadsAReviewCardToo(t *testing.T) {
	r := newRig(t)
	r.parks(7, attention.KindNoReview)
	r.waitsAt("PR-1", "coding")
	r.serve()
	rep := r.ask(buttonwire.Request{Type: buttonwire.RequestList})
	line, err := json.Marshal(rep)
	if err == nil {
		err = firstReader(line)
	}
	if err != nil || len(rep.List.Waits) != 2 || buttonwire.Version != 1 {
		t.Errorf("version %d, %d waits: %v; want both cards read by the first version", buttonwire.Version, len(rep.List.Waits), err)
	}
}

func TestJointAParkedPRIsReviewedAgainAndTheMessageSaysSo(t *testing.T) {
	j, id := newJointOf(t, func(r *rig) int64 { return r.parks(7, attention.KindNoReview) })
	ts := j.shown(0)
	for _, words := range []string{"example/shop#7: “Coupon expiry”", "needs your attention", "The agents reviewed the PR, but no review was posted.", "commit 0123456"} {
		j.slack.Shows(ts, words)
	}
	first, second := j.slack.Click(ts, "Review again"), j.slack.Click(ts, "Review again")
	j.slack.Deliver("e1", first)
	j.closed(ts, "chose, ", "“Review again”", inLine)
	j.slack.Deliver("e2", second)
	j.told("lready sent for review from Slack")
	if pr, n := j.pr(id), len(j.reviewRequests()); !pr.Forced || n != 1 {
		t.Errorf("the PR is %s, forced %v, after %d requests", pr.State, pr.Forced, n)
	}
	// Its round posts nothing again: a new message, whose button works.
	j.tickReview()
	j.parkAgain(id, attention.KindNoReview)
	next := j.shown(1)
	j.slack.Deliver("e3", j.slack.Click(next, "Review again"))
	j.closed(next, "chose, ", "“Review again”", inLine)
	if n := len(j.slack.Made("chat.postMessage")); n != 2 {
		t.Errorf("%d messages, want one for each attention", n)
	}
}

// Serve was down while the review daemon refused a click that had waited for too long.
func TestAReviewClickThatTheDaemonFoundTooLateSaysSo(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.stop()
	take := takeOf(w.Offers[0], "e1", "")
	take.Offer = hashID(take.Offer)
	c, _, err := r.journal.begin(t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
	if err == nil {
		err = (reviewDesk{nil, r.server}).send(t.Context(), c)
	}
	if err == nil {
		_, err = r.magnumDB().ExecContext(t.Context(), "UPDATE requests SET created_at = ?", store.FormatTime(time.Now().Add(-requestOver)))
	}
	if err != nil {
		t.Fatal(err)
	}
	r.tickReview()
	r.serve()
	r.wants("the click", r.ends("receipt-1"), buttonwire.StateRefused, "Nothing was done: the review daemon did not run in time")
	if r.pr(id).Forced {
		t.Error("the late click put a review in line")
	}
}

// Serve read a request just before its deadline and was suspended after it. The daemon took the click meanwhile.
func TestADeadlineJudgesNoReadMadeBeforeIt(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.stop()
	c := r.cut(w)
	if err := (reviewDesk{nil, r.server}).send(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	r.server.o.Now = func() time.Time { // the first look at the clock comes after the suspension
		once.Do(r.tickReview)
		return time.Now().Add(requestOver + time.Minute)
	}
	res, err := r.server.step(t.Context(), c)
	if err != nil || res == nil || res.State != buttonwire.StateDone || !r.pr(id).Forced {
		t.Errorf("the outcome is %+v, %v, forced %v; want the click that the daemon took", res, err, r.pr(id).Forced)
	}
}

// cut is a click on the first button of w that serve wrote down and did not send before it ended.
func (r *rig) cut(w buttonwire.Wait) click {
	r.t.Helper()
	take := takeOf(w.Offers[0], "e1", "")
	take.Offer = hashID(take.Offer)
	c, _, err := r.journal.begin(r.t.Context(), click{take: take, receipt: "receipt-1", state: buttonwire.StateRunning, outcome: wordsRuns, at: r.server.now()})
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}

// The registry forgets a request before it forgets what its click did.
func TestAClickWhoseRequestIsForgottenIsFoundByItsReceipt(t *testing.T) {
	for name, tc := range map[string]struct {
		wait  func(r *rig) buttonwire.Wait
		send  func(r *rig, c click) error
		tick  func(r *rig)
		db    func(r *rig) *sql.DB
		words string
	}{
		"a review": {func(r *rig) buttonwire.Wait {
			r.parks(7, attention.KindNoReview)
			r.serve()
			return r.waitOf(parkedKey)
		},
			func(r *rig, c click) error { return (reviewDesk{nil, r.server}).send(r.t.Context(), c) }, (*rig).tickReview, (*rig).magnumDB, inLine},
		"a go-on": {func(r *rig) buttonwire.Wait { id := r.waitsAt("PR-1", "coding"); r.serve(); return r.waits(id) },
			func(r *rig, c click) error { return r.server.enqueue(r.t.Context(), c) }, (*rig).tick, (*rig).rawDB, wordsWentOn},
		"an answer": {func(r *rig) buttonwire.Wait {
			id := r.asks("PR-1", ordinary("When?", "Now"))
			r.serve()
			return r.waits(id)
		},
			func(r *rig, c click) error { return r.server.enqueue(r.t.Context(), c) }, (*rig).tick, (*rig).rawDB, wordsDone},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			w := r.post(tc.wait(r))
			r.stop()
			if err := tc.send(r, r.cut(w)); err != nil {
				t.Fatal(err)
			}
			tc.tick(r)
			if _, err := tc.db(r).ExecContext(t.Context(), "DELETE FROM requests"); err != nil {
				t.Fatal(err)
			}
			r.serve()
			r.wants("the click", r.ends("receipt-1"), buttonwire.StateDone, tc.words)
		})
	}
}

// Slack was away while the first attention ended: its card is still open there, and an edit would tell nobody.
func TestALaterWaitIsANewMessageAlsoAfterAnEndThatSlackDidNotSee(t *testing.T) {
	r := newRig(t)
	id, task := r.parks(7, attention.KindNoReview), r.waitsAt("PR-1", "coding")
	r.serve()
	oldPR, oldTask := r.post(r.waitOf(parkedKey)), r.post(r.waits(task))
	r.reviews(id)
	r.retryInMagnum(task)
	r.endedPR(parkedKey)
	r.ended(task)
	r.parkAgain(id, attention.KindNoReview)
	r.waitAgain(task, planGone)
	if w := r.waitOf(parkedKey); w.Reminded <= oldPR.Reminded {
		t.Errorf("the later attention has reminded %d after %d, want a new message", w.Reminded, oldPR.Reminded)
	}
	if w := r.waits(task); w.Reminded <= oldTask.Reminded {
		t.Errorf("the later wait has reminded %d after %d, want a new message", w.Reminded, oldTask.Reminded)
	}
}

// An older copy of the journal was restored: it knows an end, and Slack shows a card that came after it.
func TestAnOlderJournalClosesNoNewerCardBeforeTheRegistrySaysSo(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	r.serve()
	w := r.post(r.waitOf(parkedKey))
	r.stop()
	if err := r.journal.end(t.Context(), parkedKey, "Reviewed.", r.now()); err != nil {
		t.Fatal(err)
	}
	card := buttonwire.Card{Key: parkedKey, Revision: w.Revision + 5}
	r.cards[parkedKey] = card
	r.stGone = ".gone"
	r.serve()
	r.list()
	r.server.look(t.Context())
	if l := r.list(); len(l.Ended) != 0 {
		t.Errorf("ended %+v while the registry did not read", l.Ended)
	}
	r.stop()
	r.reviews(id)
	r.stGone = ""
	r.serve()
	r.list()
	if e := r.endedPR(parkedKey); e.Revision < card.Revision || e.Words == "Reviewed." {
		t.Errorf("the end is %+v, want the card's own, in words that are true of it", e)
	}
}

// A mute hides the offer and ends nothing, also when the journal does not know the card.
func TestAMutedPREndsNoCardThatTheJournalForgot(t *testing.T) {
	r := newRig(t)
	id := r.parks(7, attention.KindNoReview)
	r.serve()
	old := r.post(r.waitOf(parkedKey))
	r.stop()
	if _, err := r.journal.db.ExecContext(t.Context(), "DELETE FROM waits"); err != nil {
		t.Fatal(err)
	}
	r.setPR(id, func(u *store.PRUpdate) { u.Set("muted", true) })
	r.serve()
	r.list()
	r.server.look(t.Context())
	if l := r.list(); len(l.Ended) != 0 || len(l.Waits) != 0 {
		t.Errorf("the list of a muted PR is %+v, want no end and no card", l)
	}
	r.setPR(id, func(u *store.PRUpdate) { u.Set("muted", false) })
	if w := r.waitOf(parkedKey); w.Revision <= old.Revision || w.Reminded != old.Reminded {
		t.Errorf("without the mute the wait is %+v, want the same message", w)
	}
	// The kind of another attention was never offered: the card is over.
	r.stop()
	if _, err := r.journal.db.ExecContext(t.Context(), "DELETE FROM waits"); err != nil {
		t.Fatal(err)
	}
	r.parkAgain(id, attention.KindBlocked)
	r.serve()
	r.list()
	r.endedPR(parkedKey)
}
