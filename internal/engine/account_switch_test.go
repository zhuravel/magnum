package engine

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/clauth"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/usage"
)

// fakeClauth is Deps.Clauth: "work" is used up and active, "spare" has
// room. A switch is made as sw says.
type fakeClauth struct {
	mu       sync.Mutex
	harness  string
	active   string
	used     map[string]float64
	err      error // of Status
	sw       func(f *fakeClauth, name string) error
	switches []string
}

func (f *fakeClauth) Status(context.Context) (clauth.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := clauth.Status{Schema: 2}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"work", "spare", "third"} {
		s.Profiles = append(s.Profiles, clauth.Profile{Name: name, Harness: f.harness, Active: name == f.active, AuthStatus: "ok", FetchedAt: &at,
			Windows: []clauth.Window{{Label: "7d", Used: f.used[name]}}})
	}
	return s, f.err
}

func (f *fakeClauth) Switch(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.switches = append(f.switches, name)
	return f.sw(f, name)
}

// is changes f between two looks of the daemon.
func (f *fakeClauth) is(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

// switchRig is an engine whose kind is paused at a usage limit, and the
// click for the account "spare".
type switchRig struct {
	*harness
	cl    *fakeClauth
	login *fakeLogin
	kind  string
}

func newSwitchRig(t *testing.T, kind string) *switchRig {
	t.Helper()
	fl := &fakeLogin{}
	fl.set(loginOld, time.Time{})
	cl := &fakeClauth{harness: kind, active: "work", used: map[string]float64{"work": 100, "spare": 2, "third": 100}}
	cl.sw = func(f *fakeClauth, name string) error { // clauth's own work
		f.active = name
		if kind == agents.KindCodex {
			fl.set(loginNew, time.Time{})
		} else { // it empties .claude.json's account
			fl.mu.Lock()
			fl.login, fl.err = usage.Login{}, usage.ErrNoClaudeLogin
			fl.mu.Unlock()
		}
		return nil
	}
	h := newHarness(t, withButtons, func(h *harness) {
		h.d.Clauth = cl
		if kind == agents.KindCodex {
			h.d.CodexLogin = fl.read
		} else {
			h.d.ClaudeLogin = func() (usage.Login, error) { return fl.read("") }
		}
	})
	h.ag.resumeParked = true
	return &switchRig{harness: h, cl: cl, login: fl, kind: kind}
}

func (r *switchRig) pause() {
	r.e.setToolPause(r.ctx, r.kind, string(agents.HealthUsageLimit), "You've hit your limit", r.clock.Now().Add(72*time.Hour))
}

// asks is the click of receipt on the button that the pause has now.
func (r *switchRig) asks(receipt string) AccountPayload {
	r.t.Helper()
	pauses, err := AccountPauses(r.ctx, r.st, r.cfg, r.clock.Now())
	if err != nil || len(pauses) != 1 || pauses[0].Kind != r.kind {
		r.t.Fatalf("the pauses are %+v, %v", pauses, err)
	}
	return AccountPayload{Click: click(receipt), Expect: &AccountExpect{Kind: r.kind, Since: pauses[0].Since, From: "work", To: "spare"}}
}

// ended lets the heavy worker answer what is pending and returns how
// request id ended.
func (r *switchRig) ended(id int64) (string, string) {
	r.t.Helper()
	r.e.handleRequests(r.ctx)
	r.e.drainHeavy(r.ctx)
	return requestEnd(r.harness, id)
}

func (r *switchRig) wants(id int64, state, words string) {
	r.t.Helper()
	if s, result := r.ended(id); s != state || !strings.Contains(result, words) {
		r.t.Fatalf("the click ended %q: %q, want %q with %q", s, result, state, words)
	}
}

func (r *switchRig) paused() bool {
	_, ok := r.e.toolPause(r.ctx, r.kind)
	return ok
}

func (r *switchRig) switched(names ...string) {
	r.t.Helper()
	if got := r.cl.switches; !slices.Equal(got, names) {
		r.t.Fatalf("clauth switched to %q, want %q", got, names)
	}
}

// claimed leaves the claim of a click whose daemon stopped before it knew
// the outcome.
func (r *switchRig) claimed(receipt string, active string) int64 {
	r.t.Helper()
	p := r.asks(receipt)
	id := r.enqueue(ReqSwitchAccount, p)
	c, err := r.e.claimSwitch(r.ctx, p, r.clock.Now())
	if err != nil || c.Receipt != receipt {
		r.t.Fatalf("the claim is %+v, %v", c, err)
	}
	r.cl.is(func() {
		if active == "spare" {
			_ = r.cl.sw(r.cl, active)
		}
		r.cl.active = active
	})
	r.advance(time.Minute)
	r.e = New(r.d)
	return id
}

// A click for another Codex account: clauth switches, the older sessions
// restart after their turn, the reading of the old account's budget is
// overruled, the pause is over, and the minute check of the logins finds
// nothing left to do.
func TestAClickSwitchesTheCodexAccountAndLiftsItsPause(t *testing.T) {
	r := newSwitchRig(t, agents.KindCodex)
	pr := r.reviewedPR(2, "b1")
	r.withSessionIDs(pr.ID)
	judge := r.liveSessionOf(pr.ID, store.RoleJudge)
	r.pause()
	r.advance(5 * time.Second)
	at := r.clock.Now()
	id := r.enqueue(ReqSwitchAccount, r.asks("r1"))
	r.wants(id, store.RequestDone, "Codex uses the account “spare” now, and its pause is lifted.")
	r.switched("spare")
	if r.paused() {
		t.Error("the pause stayed")
	}
	for _, key := range []string{KVCodexLoginAt, KVUsageCodexOverruledAt, store.KVToolSwitchedAt(r.kind), store.KVToolPauseLiftedAt(r.kind)} {
		if v, _ := kvValue(r.harness, key); v != store.FormatTime(at) {
			t.Errorf("%s = %q, want the switch's time %s", key, v, store.FormatTime(at))
		}
	}
	r.advance(2 * time.Minute)
	r.tick()
	if st := r.sessionState(judge.ID); st != store.SessionParked {
		t.Errorf("the judge of the old account is %s, want parked", st)
	}
	if evs := r.events("codex.login_changed"); len(evs) != 0 {
		t.Errorf("the minute check says it again: %+v", evs)
	}
	if evs := r.events("tool.account_switched"); len(evs) != 1 || evs[0].Message != "a click in Slack switched the account of codex from “work” to “spare”" {
		t.Errorf("tool.account_switched = %+v", evs)
	}
}

// clauth empties .claude.json's account at a switch, and the new one shows
// only once a Claude Code process starts: the check of the logins that then
// sees it restarts no session that began after the switch.
func TestAClaudeSwitchIsNotSeenAgainOnceTheNewLoginShows(t *testing.T) {
	r := newSwitchRig(t, agents.KindClaude)
	pr := r.reviewedPR(2, "b1")
	r.withSessionIDs(pr.ID)
	old := claudeSessions(r.harness, pr.ID)
	r.pause()
	r.advance(5 * time.Second)
	at := store.FormatTime(r.clock.Now())
	r.wants(r.enqueue(ReqSwitchAccount, r.asks("r1")), store.RequestDone, "Claude uses the account “spare” now")
	r.advance(2 * time.Minute)
	r.tick()
	for _, s := range old {
		if st := r.sessionState(s.ID); st != store.SessionParked {
			t.Errorf("%s of the old account is %s, want parked", s.Role, st)
		}
	}

	begun := r.liveSession(pr.ID, "claude-review", agents.KindClaude, r.clock.Now(), herdr.StatusIdle)
	r.advance(2 * time.Minute)
	r.login.set(loginNew, time.Time{})
	r.e.checkClaudeLogin(r.ctx)
	if evs := r.events("claude.login_changed"); len(evs) != 0 {
		t.Errorf("the switch is said again: %+v", evs)
	}
	if v, _ := kvValue(r.harness, KVClaudeLogin); v != loginNew {
		t.Errorf("the kept login is %q, want the new one", v)
	}
	if v, _ := kvValue(r.harness, KVClaudeLoginAt); v != at {
		t.Errorf("the login is from %s, want the switch's time %s", v, at)
	}
	r.advance(2 * time.Minute)
	r.tick()
	if st := r.sessionState(begun.ID); st != store.SessionLive {
		t.Errorf("a session of the new account is %s, want live", st)
	}

	r.advance(2 * time.Minute) // the next change is one of its own
	r.login.set("cccccccccccc", time.Time{})
	r.e.checkClaudeLogin(r.ctx)
	if evs := r.events("claude.login_changed"); len(evs) != 1 {
		t.Errorf("a later change of the login says %+v, want one event", evs)
	}
}

// Whatever is not as the button said ends the click before clauth runs, and
// leaves the pause and no claim.
func TestAClickForAnAccountIsRefusedWhenItsPauseOrTheAccountsChanged(t *testing.T) {
	storetest.Parallel(t)
	for name, c := range map[string]struct {
		change func(r *switchRig, p *AccountPayload)
		words  string
		over   bool
	}{
		"another user":       {change: func(_ *switchRig, p *AccountPayload) { p.By.User = "U00000009" }, words: "Slack"},
		"no click":           {change: func(_ *switchRig, p *AccountPayload) { p.Click, p.Expect = Click{}, nil }, words: "use `clauth switch`"},
		"no button's values": {change: func(_ *switchRig, p *AccountPayload) { p.Expect = nil }, words: "what its button was made for"},
		"the pause is over":  {change: func(r *switchRig, _ *AccountPayload) { r.e.clearToolPause(r.ctx, r.kind) }, words: "that pause is over", over: true},
		"the pause ran out":  {change: func(r *switchRig, _ *AccountPayload) { r.advance(73 * time.Hour) }, words: "that pause is over"},
		"a new pause": {change: func(r *switchRig, _ *AccountPayload) {
			r.e.clearToolPause(r.ctx, r.kind)
			r.advance(time.Second)
			r.pause()
		}, words: "that pause is over"},
		"a pause of the cap": {change: func(r *switchRig, _ *AccountPayload) {
			r.e.setKV(r.ctx, store.KVToolPausedReason(r.kind), BudgetPauseReason)
		}, words: "that pause is over"},
		"switched by hand":        {change: func(r *switchRig, _ *AccountPayload) { r.cl.active = "spare" }, words: "the active account is “spare” now"},
		"another account":         {change: func(r *switchRig, _ *AccountPayload) { r.cl.active = "third" }, words: "the active account is “third” now"},
		"no room any more":        {change: func(r *switchRig, _ *AccountPayload) { r.cl.used["spare"] = 95 }, words: "has room now"},
		"an account it has not":   {change: func(_ *switchRig, p *AccountPayload) { p.Expect.To = "-h" }, words: "has room now"},
		"clauth does not read":    {change: func(r *switchRig, _ *AccountPayload) { r.cl.err = errors.New("no file") }, words: "could not read the accounts"},
		"a click of long ago":     {change: func(r *switchRig, _ *AccountPayload) { r.advance(clickTTL + time.Second) }, words: "waited longer than"},
		"the login does not read": {change: func(r *switchRig, _ *AccountPayload) { r.login.err = usage.ErrNoLogin }, words: "could not read the accounts"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newSwitchRig(t, agents.KindCodex)
			r.pause()
			p := r.asks("r1")
			created := r.clock.Now()
			c.change(r, &p)
			if name == "a click of long ago" {
				if _, err := r.e.claimSwitch(r.ctx, p, created); err == nil || !strings.Contains(err.Error(), c.words) {
					t.Fatalf("the click ended with %v", err)
				}
			} else {
				r.wants(r.enqueue(ReqSwitchAccount, p), store.RequestFailed, c.words)
			}
			r.switched()
			if last, err := LastAccountSwitch(r.ctx, r.st); err != nil || last.Receipt != "" {
				t.Errorf("a claim is left: %+v, %v", last, err)
			}
			if r.paused() == c.over && name != "a pause of the cap" {
				t.Errorf("paused = %v", r.paused())
			}
		})
	}
}

// clauth's word on its own switch counts for nothing, its status does.
func TestOnlyClauthsStatusSaysThatASwitchWorked(t *testing.T) {
	storetest.Parallel(t)
	t.Run("it reports a switch that it did not make", func(t *testing.T) {
		r := newSwitchRig(t, agents.KindCodex)
		r.pause()
		r.cl.sw = func(*fakeClauth, string) error { return nil }
		r.wants(r.enqueue(ReqSwitchAccount, r.asks("r1")), store.RequestFailed, "The switch began, but clauth needs you: run `clauth switch` in a terminal.")
		r.switched("spare")
		if !r.paused() {
			t.Error("the pause is over")
		}
	})
	t.Run("it reports a failure of a switch that it made", func(t *testing.T) {
		r := newSwitchRig(t, agents.KindCodex)
		r.pause()
		made := r.cl.sw
		r.cl.sw = func(f *fakeClauth, name string) error { _ = made(f, name); return errors.New("exit status 1") }
		r.wants(r.enqueue(ReqSwitchAccount, r.asks("r1")), store.RequestDone, "uses the account “spare” now")
		if r.paused() {
			t.Error("the pause stayed")
		}
	})
	t.Run("Codex reads the old login", func(t *testing.T) {
		r := newSwitchRig(t, agents.KindCodex)
		r.pause()
		r.cl.sw = func(f *fakeClauth, name string) error { f.active = name; return nil }
		r.wants(r.enqueue(ReqSwitchAccount, r.asks("r1")), store.RequestFailed, "Codex still reads the login from before")
		if !r.paused() {
			t.Error("the pause is over")
		}
	})
}

// A daemon that stopped after its claim leaves the next one to finish by
// what clauth's status says, and one without a claim leaves nothing.
func TestTheNextDaemonFinishesAClaimedSwitch(t *testing.T) {
	storetest.Parallel(t)
	for _, kind := range []string{agents.KindClaude, agents.KindCodex} {
		for active, c := range map[string]struct {
			state, words string
			runs         []string
		}{
			"spare": {store.RequestDone, "uses the account “spare” now, and its pause is lifted", nil},
			"work":  {store.RequestDone, "uses the account “spare” now, and its pause is lifted", []string{"spare"}},
			"third": {store.RequestFailed, "the active account is “third” now", nil},
		} {
			t.Run(kind+" "+active, func(t *testing.T) {
				r := newSwitchRig(t, kind)
				r.pause()
				id := r.claimed("r1", active)
				r.wants(id, c.state, c.words)
				r.switched(c.runs...)
				if r.paused() != (c.state == store.RequestFailed) {
					t.Errorf("paused = %v", r.paused())
				}
			})
		}
	}
}

// The answer of a claim that is over is told again to a click whose request
// is still pending, and nothing is done twice.
func TestADaemonThatStoppedBeforeItsAnswerGivesItLater(t *testing.T) {
	r := newSwitchRig(t, agents.KindCodex)
	r.pause()
	p := r.asks("r1")
	id := r.enqueue(ReqSwitchAccount, p)
	if _, err := r.e.switchAccount(r.ctx, p, r.clock.Now()); err != nil {
		t.Fatal(err)
	}
	r.pause() // the next pause is no matter of this click
	r.e = New(r.d)
	r.wants(id, store.RequestDone, "Codex uses the account “spare” now")
	r.switched("spare")
	if !r.paused() {
		t.Error("the pause that came after is over")
	}
}

// A claim is not run again an hour later, and none when its pause ended.
func TestAClaimThatWaitedIsNotRunAgain(t *testing.T) {
	r := newSwitchRig(t, agents.KindCodex)
	r.pause()
	id := r.claimed("r1", "work")
	r.advance(switchLookFor)
	r.wants(id, store.RequestFailed, "it was not made in time: the account is the same")
	r.switched()

	r = newSwitchRig(t, agents.KindCodex)
	r.pause()
	id = r.claimed("r1", "work")
	r.e.clearToolPause(r.ctx, r.kind)
	r.wants(id, store.RequestFailed, "the pause was over first: the account is the same")
	r.switched()
}

// While clauth's status does not read after a switch, the click is not over
// and nothing says that it did nothing; the daemon looks again, finishes once
// it reads, and gives up after an hour.
func TestAnUnreadStatusAfterASwitchIsLookedAtAgain(t *testing.T) {
	for _, reads := range []bool{true, false} {
		r := newSwitchRig(t, agents.KindCodex)
		r.pause()
		made := r.cl.sw
		r.cl.sw = func(f *fakeClauth, name string) error { f.err = errors.New("no file"); return made(f, name) }
		id := r.enqueue(ReqSwitchAccount, r.asks("r1"))
		at := r.clock.Now()
		for range 3 {
			if state, result := r.ended(id); state != "" {
				t.Fatalf("the click ended %s: %s", state, result)
			}
			r.advance(5 * time.Minute)
		}
		if !r.paused() {
			t.Fatal("the pause is over though nobody knows of a switch")
		}
		if reads {
			r.cl.is(func() { r.cl.err = nil })
			r.wants(id, store.RequestDone, "Codex uses the account “spare” now")
			if v, _ := kvValue(r.harness, KVCodexLoginAt); v != store.FormatTime(at) {
				t.Errorf("the login is from %s, want the switch's time %s", v, store.FormatTime(at))
			}
		} else {
			r.advance(switchLookFor)
			r.wants(id, store.RequestFailed, "The switch began, but magnum does not know whether it worked: look at `clauth status`.")
		}
		r.switched("spare")
	}
}

// A new pause that begins while clauth switches is of the new account or of
// another reason: the switch leaves it.
func TestAPauseThatBeganDuringTheSwitchStays(t *testing.T) {
	r := newSwitchRig(t, agents.KindCodex)
	r.pause()
	made := r.cl.sw
	r.cl.sw = func(f *fakeClauth, name string) error {
		r.e.setToolPause(r.ctx, r.kind, string(agents.HealthLoginRequired), "log in", r.clock.Now().Add(time.Hour))
		return made(f, name)
	}
	r.wants(r.enqueue(ReqSwitchAccount, r.asks("r1")), store.RequestDone, "The pause that you saw was over already.")
	if v, _ := kvValue(r.harness, store.KVToolPausedReason(r.kind)); v != string(agents.HealthLoginRequired) {
		t.Errorf("the pause's reason is %q, want the new one", v)
	}
}

// Of two clicks one switches, and the other hears why it did not.
func TestOfTwoClicksForAnAccountOneSwitches(t *testing.T) {
	r := newSwitchRig(t, agents.KindCodex)
	r.pause()
	first, second := r.enqueue(ReqSwitchAccount, r.asks("r1")), r.enqueue(ReqSwitchAccount, r.asks("r2"))
	r.wants(first, store.RequestDone, "uses the account “spare” now")
	r.wants(second, store.RequestFailed, "that pause is over")
	r.switched("spare")

	r = newSwitchRig(t, agents.KindCodex) // while the outcome of the first is not known
	r.pause()
	r.cl.sw = func(f *fakeClauth, _ string) error { f.err = errors.New("no file"); return nil }
	first, second = r.enqueue(ReqSwitchAccount, r.asks("r1")), r.enqueue(ReqSwitchAccount, r.asks("r2"))
	r.wants(second, store.RequestFailed, "another switch of an account is not over yet")
	if state, _ := requestEnd(r.harness, first); state != "" {
		t.Errorf("the first click ended %s", state)
	}
	r.switched("spare")
}

// A daemon that runs dry, or has no clauth, switches nothing.
func TestADryRunSwitchesNoAccount(t *testing.T) {
	r := newSwitchRig(t, agents.KindCodex)
	r.pause()
	r.e.d.Clauth = nil
	r.wants(r.enqueue(ReqSwitchAccount, r.asks("r1")), store.RequestFailed, "this magnum does not switch accounts")
	r.switched()
}
