package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// parkedHarness is a harness with the buttons on whose PR #2, at head b1,
// needs attention: its judge posted nothing.
func parkedHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, withButtons)
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.parkRound()
	return h
}

// parkRound runs PR #2's due round, which ends in needs_attention, and lets
// the later ones post.
func (h *harness) parkRound() {
	h.t.Helper()
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeNeedsAttention, Error: "the judge posted nothing"}, nil
	}
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	h.rd.script = nil
}

// offered is what a button for a review of PR #2 is made for now.
func (h *harness) offered() ReviewExpect {
	h.t.Helper()
	f, err := ReviewAgainFactsOf(h.ctx, h.st, h.cfg, h.pr(2).ID)
	if err != nil {
		h.t.Fatal(err)
	}
	x, why := OfferReviewAgain(f)
	if why != "" {
		h.t.Fatalf("no button for a review: %s", why)
	}
	return x
}

func clickedReview(receipt string, x ReviewExpect) ReviewPayload {
	return ReviewPayload{PRTarget: PRTarget{Ref: "talkable/talkable#2"}, Click: click(receipt), Expect: &x}
}

// clicked sends and handles a click for x, which is taken.
func (h *harness) clicked(receipt string, x ReviewExpect) string {
	h.t.Helper()
	state, result := answerOf(h, enqueue(h, ReqReview, clickedReview(receipt, x)))
	if state != store.RequestDone {
		h.t.Fatalf("the click was refused: %s %q", state, result)
	}
	return result
}

func (h *harness) clickRow(receipt string) store.Click {
	h.t.Helper()
	c, ok, err := h.st.ClickByReceipt(h.ctx, receipt)
	if err != nil || !ok {
		h.t.Fatalf("click %s: %v %v", receipt, ok, err)
	}
	return c
}

func TestAClickReviewsAParkedPROnce(t *testing.T) {
	h := parkedHarness(t)
	x := h.offered()
	if want := (ReviewExpect{PRID: h.pr(2).ID, Head: "b1", Attention: attention.KindNoReview, Since: x.Since}); x != want || x.Since.IsZero() {
		t.Fatalf("offer = %+v, want %+v", x, want)
	}
	res := h.clicked("r-1", x)
	if pr := h.pr(2); pr.State != store.PRQueued || !pr.Forced || !strings.Contains(res, "queued talkable/talkable#2") {
		t.Fatalf("after the click: %s forced %v, told %q", pr.State, pr.Forced, res)
	}
	// The other button of the same card, while the round waits.
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-2", x)), "does not need your attention")
	h.tick()
	h.wantState(2, store.PRReviewed)
	in := h.rd.all()
	if last := in[len(in)-1]; len(in) != 2 || last.TargetSHA != "b1" || last.MaxRestarts < 1 || last.DryRun || len(last.Requested) > 0 {
		t.Fatalf("%d rounds, the last %+v", len(in), last)
	}
	if c := h.clickRow("r-1"); c.Head != "b1" || c.Result != res {
		t.Errorf("the record = %+v", c)
	}

	// The same receipt again, with its first result and no second round,
	// also when the buttons are off by then.
	h.cfg.Buttons.Enabled = false
	if got, err := h.e.requestReview(h.ctx, clickedReview("r-1", x)); err != nil || got != res {
		t.Errorf("the receipt again: %q %v, want %q", got, err, res)
	}
	other := x
	other.Head = "b9"
	if _, err := h.e.requestReview(h.ctx, clickedReview("r-1", other)); err == nil {
		t.Error("the receipt was taken for another offer")
	}
	h.tick()
	if n := h.roundsRun(); n != 2 || h.pr(2).Forced {
		t.Errorf("%d rounds, forced %v: the receipt acted twice", n, h.pr(2).Forced)
	}
}

func TestAClickIsForItsHeadAndItsAttentionAlone(t *testing.T) {
	h := parkedHarness(t)
	x := h.offered()

	t.Run("a push came first", func(t *testing.T) {
		moved := x
		moved.Head = "b0"
		wantRefused(h, enqueue(h, ReqReview, clickedReview("r-head", moved)), store.NewerCommit)
	})
	t.Run("another PR", func(t *testing.T) {
		p := clickedReview("r-pr", x)
		p.Ref = "talkable/talkable#1"
		wantRefused(h, enqueue(h, ReqReview, p), "another PR")
	})
	t.Run("options", func(t *testing.T) {
		for i, mod := range []func(*ReviewPayload){
			func(p *ReviewPayload) { p.Fresh = true }, func(p *ReviewPayload) { p.Full = true },
			func(p *ReviewPayload) { p.Roles = []string{"simplify"} }, func(p *ReviewPayload) { p.Simplify = true },
			func(p *ReviewPayload) { p.As = "zhuravel" }, func(p *ReviewPayload) { p.DryRun = true }, func(p *ReviewPayload) { p.Replies = true },
			func(p *ReviewPayload) { p.Asker = "factory" }, func(p *ReviewPayload) { p.Again = true },
		} {
			p := clickedReview("r-opt"+itoa(int64(i)), x)
			mod(&p)
			wantRefused(h, enqueue(h, ReqReview, p), "takes no options")
		}
	})
	if h.pr(2).Forced {
		t.Fatal("a refused click forced a round")
	}

	// The operator's own review ends the same way: a later attention, at the
	// same head, that the old button is not for.
	h.advance(time.Minute)
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.parkRound()
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-old", x)), "needs your attention again since")
	h.clicked("r-new", h.offered())
}

func TestAClickThatWaitedTooLongDoesNothing(t *testing.T) {
	h := parkedHarness(t)
	id := enqueue(h, ReqReview, clickedReview("r-1", h.offered()))
	h.advance(clickTTL + time.Minute)
	wantRefused(h, id, "waited longer than")
	if h.pr(2).Forced {
		t.Fatal("a late click forced a round")
	}
}

// Once the daemon took the click its review is the one of `magnum review`:
// a push after it is reviewed the same way, at the same time.
func TestAPushAfterAClickIsReviewedAsAfterMagnumReview(t *testing.T) {
	storetest.Parallel(t)
	type seen struct {
		state, reviewed string
		forced          bool
		rounds          int
		in              []string
	}
	run := func(t *testing.T, click bool, push func(h *harness)) (out []seen) {
		t.Helper()
		h := parkedHarness(t)
		if click {
			h.clicked("r-1", h.offered())
		} else {
			h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
			h.e.handleRequests(h.ctx)
		}
		push(h)
		for _, wait := range []time.Duration{0, time.Minute, 6 * time.Minute} {
			h.advance(wait)
			h.tick()
			pr := h.pr(2)
			x := seen{state: pr.State, reviewed: deref(pr.ReviewedSHA), forced: pr.Forced, rounds: h.roundsRun()}
			for _, in := range h.rd.all() {
				x.in = append(x.in, in.Kind+" "+in.TargetSHA)
			}
			out = append(out, x)
		}
		return out
	}
	for name, push := range map[string]func(h *harness){
		"no push":                func(*harness) {},
		"the poll sees it first": func(h *harness) { h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"}) },
		"the checkout finds it":  func(h *harness) { h.sl.moveHead = "b2" },
		"after a daemon restart": func(h *harness) {
			h.e = New(h.d)
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b2"})
			h.startup()
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, want := run(t, true, push), run(t, false, push)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("after a click:\n%+v\nafter `magnum review`:\n%+v", got, want)
			}
			if last := got[len(got)-1]; name != "no push" && last.reviewed != "b2" {
				t.Errorf("reviewed %q, want the newest commit", last.reviewed)
			}
		})
	}
}

// exec runs q on the registry, behind the store's back.
func (h *harness) exec(q string, args ...any) {
	h.t.Helper()
	if _, err := h.st.DB().ExecContext(h.ctx, q, args...); err != nil {
		h.t.Fatalf("%s: %v", q, err)
	}
}

// The attention, its kind and since when come up with the PR's state, or
// none of them: no button of an earlier attention fits in between.
func TestAnAttentionGoesUpWhole(t *testing.T) {
	h := parkedHarness(t)
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}})
	h.advance(time.Minute)
	h.exec("CREATE TRIGGER no_raise BEFORE INSERT ON events WHEN NEW.kind = '" + store.EventPRNeedsAttention + "' BEGIN SELECT RAISE(ABORT, 'cut'); END")
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeNeedsAttention, Error: "the judge posted nothing"}, nil
	}
	h.tick()
	h.rd.script = nil
	if n := h.roundsRun(); n != 2 {
		t.Fatalf("%d rounds, want the second", n)
	}
	if pr := h.pr(2); pr.State == store.PRNeedsAttention {
		t.Fatal("the PR needs attention since an earlier time")
	}
}

// A reopened PR that needs attention needs it since then: a button of
// before the close is not for it, and a new one is.
func TestAReopenedPRHasANewAttention(t *testing.T) {
	h := parkedHarness(t)
	old := h.offered()
	h.open(prSpec{n: 1, head: "base1"})
	h.gh.closed[2] = "CLOSED"
	for range 3 {
		h.advance(30 * time.Second)
		h.tick()
	}
	h.wantState(2, store.PRClosed)
	h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
	h.advance(time.Minute)
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-old", old)), "needs your attention again since")
	now := h.offered()
	if !now.Since.After(old.Since) || now.Attention != old.Attention {
		t.Errorf("the reopened PR's attention = %+v, before %+v", now, old)
	}
	h.clicked("r-new", now)
}

// So does one that a review with --no-post put back: that round came between
// the button and the click.
func TestADryRunLeavesANewAttention(t *testing.T) {
	h := parkedHarness(t)
	old := h.offered()
	h.advance(time.Minute)
	h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
		return pipeline.RoundResult{Outcome: pipeline.OutcomeDryRun, Event: "COMMENTED"}, nil
	}
	h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, DryRun: true})
	h.tick()
	h.wantState(2, store.PRNeedsAttention)
	if n := h.roundsRun(); n != 2 {
		t.Fatalf("%d rounds, want the dry run too", n)
	}
	h.rd.script = nil
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-old", old)), "needs your attention again since")
	h.clicked("r-new", h.offered())
}

// A `magnum open` that ends while the click is checked pins the PR before it
// lets go of it: the click sees the pin.
func TestAClickSeesThePinOfAnOpenThatJustEnded(t *testing.T) {
	lease := &fakeLease{}
	h := newHarness(t, withButtons, func(h *harness) { h.d.FixLeaseOf = lease.reader(h.clock.Now) })
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.parkRound()
	x := h.offered()
	factoryOwns(h)
	read := h.e.d.FixLeaseOf
	h.e.d.FixLeaseOf = func(ctx context.Context, repo string, number int) (FixLease, error) { // the last look before the reservation's
		h.setPR("pinned", true)
		return read(ctx, repo, number)
	}
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-1", x)), "the PR is pinned")
}

// Only a pause of a CLI that the forced round would start refuses the click.
func TestAClickPassesThePauseOfACLIItsRoundDoesNotUse(t *testing.T) {
	h := parkedHarness(t)
	for i := range h.cfg.Roles {
		if r := &h.cfg.Roles[i]; r.Kind == config.KindClaude {
			r.Runs = config.RunsManual
		}
	}
	x := h.offered()
	h.e.setKV(h.ctx, store.KVToolPausedUntil(config.KindClaude), store.FormatTime(h.clock.Now().Add(time.Hour)))
	h.e.addRequested(h.ctx, h.pr(2).ID, "claude-review")
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-1", x)), "magnum paused claude")
	h.e.delKV(h.ctx, store.KVPRRoles(h.pr(2).ID))
	h.clicked("r-2", x)
}

// What magnum cannot read is told in fixed words, never with the error,
// which may name a path.
func TestARefusedClickNamesNoPath(t *testing.T) {
	const secret = "open /work/example/factory.db: permission denied"
	lease := &fakeLease{}
	lease.set(FixLease{}, errors.New(secret))
	links := error(nil)
	h := newHarness(t, withButtons, factoryServes, func(h *harness) {
		h.d.FixLeaseOf = lease.reader(h.clock.Now)
		read := linksReader(h.layout)
		h.d.FactoryLinks = func(ctx context.Context) (*factoryread.Links, error) {
			if links != nil {
				return nil, links
			}
			return read(ctx)
		}
	})
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.parkRound()
	x := h.offered()
	for i, tc := range []struct {
		name            string
		breakIt, mendIt func()
	}{
		{"the stack links", func() { links = errors.New(secret) }, func() { links = nil }},
		{"the lease", func() { factoryOwns(h) }, func() { h.e.delKV(h.ctx, fixwork.KVPRFixOwner(x.PRID)) }},
		{"the repositories", func() { h.exec("ALTER TABLE repos RENAME COLUMN owner TO owner_gone") },
			func() { h.exec("ALTER TABLE repos RENAME COLUMN owner_gone TO owner") }},
		{"the slots", func() { h.exec("ALTER TABLE slots RENAME COLUMN pinned TO pinned_gone") },
			func() { h.exec("ALTER TABLE slots RENAME COLUMN pinned_gone TO pinned") }},
	} {
		tc.breakIt()
		_, err := h.e.requestReview(h.ctx, clickedReview("r-"+itoa(int64(i)), x))
		tc.mendIt()
		if err == nil || err.Error() != clickUnread {
			t.Errorf("%s: told %v, want %q", tc.name, err, clickUnread)
		}
	}
	if h.pr(2).Forced {
		t.Error("a click that magnum could not check forced a round")
	}
}

// A click lifts, passes and interrupts nothing that `magnum review` does:
// it is refused in fixed words, and nothing changes.
func TestAClickIsRefusedWhileSomethingHoldsThePR(t *testing.T) {
	storetest.Parallel(t)
	const private = "/work/example/secret"
	in := func(h *harness, d time.Duration) string { return store.FormatTime(h.clock.Now().Add(d)) }
	reserve := func(h *harness, rh *roundHandle) {
		rh.cancel = func() { h.t.Error("the click stopped the work on the PR") }
		if !h.e.reserve(h.pr(2).ID, rh) {
			h.t.Fatal("the PR could not be reserved")
		}
	}
	free := func(h *harness) {
		h.e.mu.Lock()
		delete(h.e.rounds, h.pr(2).ID)
		h.e.mu.Unlock()
	}
	for _, tc := range []struct {
		name       string
		hold, free func(h *harness)
		words      string
	}{
		{"your pause", func(h *harness) {
			h.e.setKV(h.ctx, store.KVDaemonPaused, "1")
			h.e.setKV(h.ctx, store.KVDaemonPausedReason, private)
		}, func(h *harness) { h.e.delKV(h.ctx, store.KVDaemonPaused) }, "magnum is paused"},
		{"the watch's pause", func(h *harness) { h.e.setKV(h.ctx, store.KVWatchPaused("talkable"), private) },
			func(h *harness) { h.e.delKV(h.ctx, store.KVWatchPaused("talkable")) }, "the PR's repository are paused"},
		{"the pause of the judge's kind", func(h *harness) {
			h.e.setKV(h.ctx, store.KVToolPausedUntil("codex"), in(h, time.Hour))
			h.e.setKV(h.ctx, store.KVToolPausedReason("codex"), private)
		}, func(h *harness) { h.e.delKV(h.ctx, store.KVToolPausedUntil("codex")) }, "magnum paused codex"},
		{"a snooze", func(h *harness) {
			h.enqueue(ReqSnooze, SnoozePayload{PRTarget: PRTarget{Ref: "2"}, Until: h.clock.Now().Add(time.Hour)})
			h.e.handleRequests(h.ctx)
		}, func(h *harness) { h.e.delKV(h.ctx, KVPRSnooze(h.pr(2).ID)) }, "the PR is snoozed until"},
		{"a mute", func(h *harness) { h.setPR("muted", true) }, func(h *harness) { h.setPR("muted", false) }, "the PR is muted"},
		{"a pin of the PR", func(h *harness) { h.setPR("pinned", true) }, func(h *harness) { h.setPR("pinned", false) }, "the PR is pinned"},
		{"a pin of its slot", func(h *harness) { h.exec("UPDATE slots SET pinned = 1 WHERE pr_id = ?", h.pr(2).ID) },
			func(h *harness) { h.exec("UPDATE slots SET pinned = 0") }, "the PR is pinned"},
		{"a whiteboard", func(h *harness) { reserve(h, &roundHandle{whiteboard: true}) }, free, "magnum writes a whiteboard"},
		{"other work", func(h *harness) { reserve(h, &roundHandle{}) }, free, "magnum works on the PR already"},
		{"the staging resolver", func(h *harness) {
			if !h.e.reserveSlotWork(h.pr(2).ID, resolveHeld) {
				h.t.Fatal("the PR's slot could not be reserved")
			}
		}, func(h *harness) { h.e.endEviction(h.pr(2).ID) }, "magnum works on the PR already"},
		{"a memory hold that lets a round start", func(h *harness) {
			h.e.mem.level = MemoryWarn
			h.e.mem.hold.on.Store(&MemoryHold{HighSince: h.clock.Now(), Rounds: 1})
		}, func(h *harness) { h.e.mem.hold.on.Store(nil) }, "short of memory"},
		{"the memory hold", func(h *harness) { h.e.mem.hold.on.Store(&MemoryHold{HighSince: h.clock.Now()}) },
			func(h *harness) { h.e.mem.hold.on.Store(nil) }, "short of memory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := parkedHarness(t)
			x := h.offered()
			dry := store.KVPRDryRun(h.pr(2).ID)
			h.e.setKV(h.ctx, dry, store.PRNeedsAttention)
			tc.hold(h)
			before := h.pr(2)
			id := enqueue(h, ReqReview, clickedReview("r-1", x))
			wantRefused(h, id, tc.words)
			if _, result := requestEnd(h, id); strings.Contains(result, private) {
				t.Errorf("the click was told the reason: %q", result)
			}
			if after := h.pr(2); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused click changed the PR:\n%+v\n%+v", before, after)
			}
			if _, ok := h.kvOf(dry); !ok {
				t.Error("the refused click dropped the dry run's marker")
			}
			tc.free(h)
			h.clicked("r-2", h.offered())
			if _, ok := h.kvOf(dry); ok {
				t.Error("the click's review would be a dry run")
			}
		})
	}
}

// setPR sets a column of PR #2.
func (h *harness) setPR(column string, v any) {
	h.t.Helper()
	if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set(column, v) }); err != nil {
		h.t.Fatal(err)
	}
}

// Which attentions another review can end, and what the others wait for.
func TestWhichAttentionsMayBeReviewedAgain(t *testing.T) {
	at := time.Now()
	base := ReviewAgainFacts{PRID: 7, State: store.PRNeedsAttention, GHState: store.GHOpen, Head: "b1", Attention: attention.KindFailed, Since: at, Watched: true}
	with := func(mod func(*ReviewAgainFacts)) ReviewAgainFacts { f := base; mod(&f); return f }
	kinds := []string{attention.KindFailed, attention.KindOverloaded, attention.KindNoReview}
	for _, kind := range append(attention.Kinds(), "", "made_up") {
		x, why := OfferReviewAgain(with(func(f *ReviewAgainFacts) { f.Attention = kind }))
		if offered := slices.Contains(kinds, kind); offered != (why == "") || offered != (x.PRID != 0) {
			t.Errorf("kind %q: offer %+v, why %q", kind, x, why)
		}
	}
	if x, _ := OfferReviewAgain(base); !reflect.DeepEqual(x, ReviewExpect{PRID: 7, Head: "b1", Attention: attention.KindFailed, Since: at}) {
		t.Errorf("offer = %+v", x)
	}
	for name, mod := range map[string]func(*ReviewAgainFacts){
		"closed":        func(f *ReviewAgainFacts) { f.GHState = store.GHMerged },
		"another state": func(f *ReviewAgainFacts) { f.State = store.PRReviewed },
		"no start":      func(f *ReviewAgainFacts) { f.Since = time.Time{} },
		"no head":       func(f *ReviewAgainFacts) { f.Head = "" },
		"not watched":   func(f *ReviewAgainFacts) { f.Watched = false },
		"muted":         func(f *ReviewAgainFacts) { f.Muted = true },
		"Codex flag":    func(f *ReviewAgainFacts) { f.CodexHeld = true },
		"held review":   func(f *ReviewAgainFacts) { f.HeldReview = true },
		"a fix loop":    func(f *ReviewAgainFacts) { f.Fixing = true },
	} {
		if x, why := OfferReviewAgain(with(mod)); why == "" || x != (ReviewExpect{}) {
			t.Errorf("%s: offered %+v", name, x)
		}
	}
}

// The daemon never clears a Codex flag for a click.
func TestAClickLeavesACodexFlag(t *testing.T) {
	h := parkedHarness(t)
	x := h.offered()
	key := store.KVPRCodexFlag(h.pr(2).ID)
	h.setFlag(2, "cyber") // the fallback judge takes the PR over
	h.offered()
	raw, _ := h.kvOf(key)
	f := ParseCodexFlag(raw)
	f.Fallback = "" // none does
	held, err := f.marshal()
	if err != nil {
		t.Fatal(err)
	}
	h.e.setKV(h.ctx, key, held)
	wantRefused(h, enqueue(h, ReqReview, clickedReview("r-1", x)), "Codex flagged")
	if after, _ := h.kvOf(key); after != held || h.pr(2).Forced {
		t.Errorf("flag %q → %q", held, after)
	}
}
