package engine

import (
	"cmp"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// replaced is how often magnum replaced a stuck agent.
func (h *harness) replaced() int {
	n := 0
	for _, c := range h.ag.all() {
		if strings.HasPrefix(c, "replace_logged_out:") {
			n++
		}
	}
	return n
}

// restartDaemon is a stop and a start of the daemon on the same registry.
func (h *harness) restartDaemon() {
	h.t.Helper()
	h.e = New(h.d)
	h.startup()
}

// stuckRig is PR #2 reviewed at b1, its judge blocked on a login that is
// gone, with a push that waits (b2).
func (h *harness) stuckRig() (store.PR, store.Session) {
	h.t.Helper()
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	judge := h.liveSessionOf(pr.ID, store.RoleJudge)
	h.loginGone(agents.KindCodex, store.RoleJudge)
	h.loginFailed(pr.ID, store.RoleJudge)
	h.advance(40 * time.Minute) // past min_rereview_interval
	h.pushB2()
	return pr, judge
}

// ticks runs n ticks a minute apart.
func (h *harness) ticks(n int) {
	h.t.Helper()
	for range n {
		h.tick()
		h.advance(time.Minute)
	}
}

// The evening of 2026-12-24, end to end: the login ends in the middle of a
// round, three pushes come while it is gone, the daemon restarts, and the
// login is back. The round waits and says so, nothing fails and no push
// starts a round; then the stuck judge is replaced once, and the PR gets
// exactly one review, of the last push.
func TestALoginLostInARoundEndsInOneReviewOfTheLatestHead(t *testing.T) {
	h := newHarness(t, statusOn)
	pr := h.queuedPR(7, "a1")
	h.ag.mu.Lock()
	h.ag.resumeParked = true // a parked judge resumes its conversation, so a paused round could go on
	h.ag.mu.Unlock()
	var reviews []string // the commit each round reviewed, and its kind
	gone := true
	h.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if !gone {
			reviews = append(reviews, in.TargetSHA+" "+in.Kind)
			return posted(in.TargetSHA, 0), nil
		}
		s, err := h.st.LiveSessionByPRRole(h.ctx, in.PR.ID, store.RoleJudge)
		if err != nil {
			return failRound(t, err)
		}
		h.ag.mu.Lock()
		h.ag.loggedOut = map[string]bool{agents.KindCodex: true}
		h.ag.mu.Unlock()
		// The judge took its prompt, and its turn ended on the login.
		now := h.clock.Now()
		run, err := h.st.CreateRun(h.ctx, store.Run{PRID: in.PR.ID, Round: 1, Role: store.RoleJudge, SessionID: &s.ID, Kind: store.RunInitial,
			TargetSHA: in.PR.HeadSHA, Identity: in.PR.Identity, ReviewerLogin: "x", State: store.RunPending, PromptText: "review"})
		if err == nil {
			err = h.st.TransitionRun(h.ctx, run.ID, nil, store.RunFailed, func(u *store.RunUpdate) {
				u.Set("submitted_at", now)
				u.Set("ended_at", now)
				u.Set("outcome", pipeline.OutcomeLoginRequired)
			})
		}
		if err != nil {
			return failRound(t, err)
		}
		return pipeline.RoundResult{Outcome: pipeline.OutcomeLoginRequired, Round: 1, Error: "judge waits for the login of codex",
			Pause: &pipeline.Pause{Kind: string(agents.HealthLoginRequired), Tool: agents.KindCodex, Detail: "judge waits for the login of codex"}}, nil
	}
	h.advance(5 * time.Minute)
	h.tick()
	h.wantState(7, store.PRPaused)
	h.withSessionIDs(pr.ID)
	judge := h.liveSessionOf(pr.ID, store.RoleJudge)
	h.loginFailed(pr.ID, store.RoleJudge)
	rounds := len(h.rd.all())

	for i, head := range []string{"a2", "a3", "a4"} {
		h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 7, head: head})
		h.ticks(5)
		if i == 1 {
			h.restartDaemon()
		}
		h.ticks(5)
		if st := h.pr(7).State; st != store.PRPaused {
			t.Fatalf("after the push of %s the PR is %s, want it to wait", head, st)
		}
		if body := h.statusComment(7).body; !strings.Contains(body, loginWaitWords) || strings.Contains(body, "fail") {
			t.Fatalf("after the push of %s the comment says:\n%s", head, body)
		}
	}
	if n := len(h.rd.all()) - rounds; n != 0 || h.replaced() != 0 {
		t.Fatalf("while the login is gone: %d rounds, %d replacements, want none", n, h.replaced())
	}

	gone = false
	h.loginBack()
	h.ticks(60)
	if h.replaced() != 1 || h.sessionState(judge.ID) != store.SessionParked {
		t.Fatalf("the judge: %d replacements, now %s; want one, parked", h.replaced(), h.sessionState(judge.ID))
	}
	if len(reviews) != 1 || !strings.HasPrefix(reviews[0], "a4 ") || strings.HasSuffix(reviews[0], kindContinue) {
		t.Fatalf("reviews %q, want exactly one, of a4 and no continue of a1", reviews)
	}
	h.wantState(7, store.PRReviewed)
	for kind, want := range map[string]int{store.EventPRNeedsAttention: 0, eventLoginIncident: 1, eventLoginRepairBegin: 1, eventLoginRepaired: 1, eventLoginNeedsPerson: 0} {
		if got := h.events(kind); len(got) != want {
			t.Errorf("%s events = %+v, want %d", kind, got, want)
		}
	}
}

// Nothing is replaced when any fact speaks against it, or is missing. A pin,
// yours already, raises nothing; the rest needs a person after
// loginNeedsAfter, once.
func TestAnAgentStuckOnItsLoginIsKeptWhenAnythingSpeaksAgainstIt(t *testing.T) {
	storetest.Parallel(t)
	hold := func(l agents.LoginHold) func(h *harness, pr store.PR) {
		return func(h *harness, _ store.PR) {
			h.ag.mu.Lock()
			h.ag.loginHolds = map[string]agents.LoginHold{store.RoleJudge: l}
			h.ag.mu.Unlock()
		}
	}
	set := func(col string, v func(h *harness) any) func(h *harness, pr store.PR) {
		return func(h *harness, pr store.PR) {
			if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set(col, v(h)) }); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name  string
		set   func(h *harness, pr store.PR)
		needs string // the attention's words ("" none)
	}{
		{"a person typed there since", set("human_active_at", func(h *harness) any { return h.clock.Now() }), "someone typed"},
		{"a person typed there before the failure, after the prompt", set("human_active_at", func(h *harness) any {
			h.ag.mu.Lock()
			defer h.ag.mu.Unlock()
			return h.ag.loginEnds[store.RoleJudge].Add(-2 * time.Second) // their own turn failed on the login too
		}), "someone typed"},
		{"a pin", set("pinned", func(*harness) any { return true }), ""},
		{"text in its composer", hold(agents.LoginHoldDraft), "its composer holds text"},
		{"no proof", hold(agents.LoginHoldNoProof), "its own record"},
		{"a dialog on its screen", hold(agents.LoginHoldDialog), "shows a dialog"},
		{"a run in flight", hold(agents.LoginHoldRunning), "a run of it has not ended"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			pr, judge := h.stuckRig()
			c.set(h, pr)
			before := len(h.rd.all())
			h.loginBack()
			h.ticks(60)
			if h.replaced() != 0 || h.sessionState(judge.ID) != store.SessionLive || len(h.rd.all()) != before {
				t.Fatalf("%d replacements, the judge is %s, %d rounds; want none, live, none", h.replaced(), h.sessionState(judge.ID), len(h.rd.all())-before)
			}
			needs := h.events(eventLoginNeedsPerson)
			got := h.pr(2)
			if c.needs == "" {
				if len(needs) != 0 || got.State != store.PRRereviewPending {
					t.Fatalf("the PR is %s, %+v; want it to wait", got.State, needs)
				}
				return
			}
			if len(needs) != 1 || got.State != store.PRNeedsAttention || !strings.Contains(deref(got.LastError), c.needs) {
				t.Fatalf("the PR is %s (%q), %+v; want it to need you once: %s", got.State, deref(got.LastError), needs, c.needs)
			}
			if kind, _ := h.kvOf(KVPRAttention(pr.ID)); kind != attention.KindAgentBusy || h.e.attentionRole(h.ctx, pr.ID, kind) != h.role(store.RoleJudge) {
				t.Fatalf("attention %q of %q", kind, h.e.attentionRole(h.ctx, pr.ID, kind))
			}
		})
	}
}

// role is the name of the PR's judge as its session row has it.
func (h *harness) role(r string) string { return h.liveSessionOf(h.pr(2).ID, r).Role }

// An agent on a real approval dialog is no incident at all: no replacement,
// no key, and its PR needs a person as before.
func TestAnApprovalDialogIsNeverReplacedForALogin(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	h.withSessionIDs(pr.ID)
	judge := h.liveSessionOf(pr.ID, store.RoleJudge)
	h.loginGone(agents.KindCodex)
	h.agentStatus(pr.ID, store.RoleJudge, herdr.StatusBlocked)
	h.advance(40 * time.Minute)
	h.pushB2()
	h.loginBack()
	h.ticks(60)
	if h.replaced() != 0 || h.sessionState(judge.ID) != store.SessionLive || len(h.events(eventLoginIncident)) != 0 {
		t.Fatalf("%d replacements, the judge is %s, incidents %+v; want an untouched dialog", h.replaced(), h.sessionState(judge.ID), h.events(eventLoginIncident))
	}
}

// A login check alone proves no login: it passes with a login its service
// no longer takes. The agent is kept and a person asked, unless the login
// changed after the failure, or a turn of the same kind prompted after it
// brought its result.
func TestALoginThatCameBackUnchangedReplacesNothingWithoutProof(t *testing.T) {
	storetest.Parallel(t)
	codexTurn := func(at time.Duration, state string) func(h *harness) {
		return func(h *harness) {
			pr := h.pr(1)
			s := h.liveSession(pr.ID, store.RoleJudge, agents.KindCodex, h.clock.Now(), herdr.StatusIdle)
			run, err := h.st.CreateRun(h.ctx, store.Run{PRID: pr.ID, Round: 1, Role: store.RoleJudge, SessionID: &s.ID, Kind: store.RunInitial,
				TargetSHA: "base1", Identity: pr.Identity, ReviewerLogin: "x", State: store.RunPending, PromptText: "review"})
			if err == nil {
				h.ag.mu.Lock()
				failed := h.ag.loginEnds[store.RoleJudge]
				h.ag.mu.Unlock()
				err = h.st.TransitionRun(h.ctx, run.ID, nil, state, func(u *store.RunUpdate) { u.Set("submitted_at", failed.Add(at)) })
			}
			if err != nil {
				h.t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name   string
		since  func(h *harness)
		proven bool
	}{
		{"nothing since", func(*harness) {}, false},
		{"the login file changed", func(h *harness) {
			h.ag.mu.Lock()
			defer h.ag.mu.Unlock()
			h.ag.loginStamp = map[string]string{agents.KindCodex: itoa(h.clock.Now().UnixNano()) + ":10"}
		}, true},
		{"a turn of the kind brought its result", codexTurn(time.Minute, store.RunVerified), true},
		{"a turn prompted before the failure did", codexTurn(-time.Minute, store.RunVerified), false},
		{"a turn since that failed", codexTurn(time.Minute, store.RunFailed), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			pr := h.reviewedPR(2, "b1")
			h.withSessionIDs(pr.ID)
			judge := h.liveSessionOf(pr.ID, store.RoleJudge)
			h.loginGone(agents.KindCodex, store.RoleJudge)
			h.loginFailed(pr.ID, store.RoleJudge)
			h.ag.mu.Lock()
			h.ag.loggedOut = nil // the check passes all along
			h.ag.mu.Unlock()
			h.advance(40 * time.Minute)
			h.pushB2()
			c.since(h)
			h.ticks(int(loginNeedsAfter/time.Minute) + 5)
			want := 0
			if c.proven {
				want = 1
			}
			if h.e.LoginPaused(h.ctx, agents.KindCodex) || h.replaced() != want || (h.sessionState(judge.ID) == store.SessionLive) == c.proven {
				t.Fatalf("paused %v, %d replacements, the judge is %s; want the pause over and %d", h.e.LoginPaused(h.ctx, agents.KindCodex), h.replaced(), h.sessionState(judge.ID), want)
			}
			if got := h.pr(2); (got.State == store.PRNeedsAttention && strings.Contains(deref(got.LastError), "nothing proves that the login works")) == c.proven {
				t.Fatalf("the PR is %s (%q)", got.State, deref(got.LastError))
			}
		})
	}
}

// loginCauses are the names and values of the holds and causes the code
// declares, read from its source, so that a new one cannot be missed.
func loginCauses(t *testing.T) map[string]loginCause {
	t.Helper()
	out := map[string]loginCause{}
	for _, path := range []string{"../agents/login_repair.go", "login_repair.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			v, ok := n.(*ast.ValueSpec)
			if !ok || len(v.Names) != 1 || len(v.Values) != 1 {
				return true
			}
			name := v.Names[0].Name
			if lit, ok := v.Values[0].(*ast.BasicLit); ok && (strings.HasPrefix(name, "LoginHold") || strings.HasPrefix(name, "cause")) {
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out[name] = loginCause(s)
			}
			return true
		})
	}
	if len(out) < 16 {
		t.Fatalf("found the causes %v, fewer than the code has", out)
	}
	return out
}

// Every reason that holds the replacement ends: it asks a person, once, in
// words of its own, within loginNeedsAfter of the login's return. Only a
// person's own hold asks nobody, and it ends when they end it (a pin) or
// with their cooldown. A new reason with no end fails here.
func TestEveryHoldOfALoginIncidentHasAnEnd(t *testing.T) {
	storetest.Parallel(t)
	fake := func(set func(f *fakeAgents)) func(h *harness, judge store.Session) {
		return func(h *harness, _ store.Session) {
			h.ag.mu.Lock()
			defer h.ag.mu.Unlock()
			set(h.ag)
		}
	}
	pin := func(v bool) func(h *harness) {
		return func(h *harness) {
			if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("pinned", v) }); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	begin := map[loginCause]func(h *harness, judge store.Session){
		causeUnread:  fake(func(f *fakeAgents) { f.loginErr = errors.New("no screen") }),
		causeFailed:  fake(func(f *fakeAgents) { f.replaceErr = errors.New("it did not end") }),
		causeChanged: fake(func(f *fakeAgents) { f.replaceErr = agents.ErrLoginChanged }),
		causePinned:  func(h *harness, _ store.Session) { pin(true)(h) },
		causeActive: func(h *harness, _ store.Session) {
			at := h.clock.Now().Add(10 * time.Minute) // still at it for a while
			if err := h.st.UpdatePR(h.ctx, h.pr(2).ID, func(u *store.PRUpdate) { u.Set("human_active_at", at) }); err != nil {
				h.t.Fatal(err)
			}
		},
		causeUnproven: func(h *harness, _ store.Session) {
			h.e.clearToolPause(h.ctx, agents.KindCodex)
			h.e.delKV(h.ctx, kvLoginLost(agents.KindCodex))
		},
		causeInterrupted: func(h *harness, judge store.Session) {
			in, ok := h.e.loginIncidentOf(h.ctx, judge.ID)
			if !ok {
				h.t.Fatal("no incident")
			}
			in.TriedAt = h.clock.Now()
			if err := h.e.saveLogin(h.ctx, in); err != nil {
				h.t.Fatal(err)
			}
			h.restartDaemon()
		},
	}
	person := map[loginCause]struct { // the holds that are a person's own, and what follows them
		end    func(h *harness)
		asks   string
		parked bool
	}{
		causePinned: {pin(false), "", true},
		causeActive: {func(h *harness) { h.advance(h.cfg.Daemon.HumanCooldown.Duration) }, "someone typed", false},
	}
	for name, cause := range loginCauses(t) {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			_, judge := h.stuckRig()
			start := begin[cause]
			switch {
			case start != nil:
			case strings.HasPrefix(name, "LoginHold"):
				start = fake(func(f *fakeAgents) { f.loginHolds = map[string]agents.LoginHold{store.RoleJudge: cause} })
			default:
				t.Fatalf("no way to bring %s about: add one, and its end", name)
			}
			start(h, judge)
			h.loginBack()
			own, isOwn := person[cause]
			if isOwn {
				h.ticks(5)
				if n := len(h.events(eventLoginNeedsPerson)); n != 0 || h.sessionState(judge.ID) != store.SessionLive {
					t.Fatalf("a person's own hold asked %d times, the judge is %s", n, h.sessionState(judge.ID))
				}
				own.end(h)
			}
			h.ticks(int(loginNeedsAfter/time.Minute) + 5)
			if isOwn && own.parked {
				if h.sessionState(judge.ID) != store.SessionParked {
					t.Fatalf("the judge is %s after the hold ended, want it replaced", h.sessionState(judge.ID))
				}
				return
			}
			words := cmp.Or(own.asks, loginCauseWords[cause])
			got := h.pr(2)
			if n := len(h.events(eventLoginNeedsPerson)); n != 1 || got.State != store.PRNeedsAttention || words == "" || !strings.Contains(deref(got.LastError), words) {
				t.Fatalf("after %s: asked %d times, the PR is %s (%q); want one, with the words %q", loginNeedsAfter, n, got.State, deref(got.LastError), words)
			}
			if h.sessionState(judge.ID) != store.SessionLive {
				t.Fatalf("the judge is %s, want it left", h.sessionState(judge.ID))
			}
		})
	}
}

// Someone in the PR's panes within human_cooldown keeps its agents though
// they typed before the prompt whose turn failed; after it that is over.
func TestAPersonWithinTheCooldownKeepsTheLoggedOutAgent(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	at := h.clock.Now()
	if err := h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", at) }); err != nil {
		t.Fatal(err)
	}
	h.advance(time.Minute)
	prompted := h.clock.Now()
	if got := h.e.loginKept(h.ctx, pr.ID, prompted); got != causeActive {
		t.Fatalf("a minute after they typed: %q, want %q", got, causeActive)
	}
	h.advance(h.cfg.Daemon.HumanCooldown.Duration)
	if got := h.e.loginKept(h.ctx, pr.ID, prompted); got != "" {
		t.Fatalf("after the cooldown: %q, want nothing", got)
	}
}

// A pin, a held slot or a person that comes between the engine's last look
// and the signal is seen: the look is repeated inside the pane's turn, and
// the agent stays.
func TestAPersonWhoComesRightBeforeTheSignalKeepsTheAgent(t *testing.T) {
	storetest.Parallel(t)
	for name, come := range map[string]func(h *harness, pr store.PR) error{
		"a pin": func(h *harness, pr store.PR) error {
			return h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("pinned", true) })
		},
		"a person": func(h *harness, pr store.PR) error {
			return h.st.UpdatePR(h.ctx, pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", h.clock.Now()) })
		},
		"a held slot": func(h *harness, _ store.PR) error {
			return h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("hold_reason", "you hold it") })
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			pr, judge := h.stuckRig()
			h.ag.mu.Lock()
			h.ag.replaceHook = func() {
				if err := come(h, pr); err != nil {
					t.Error(err)
				}
			}
			h.ag.mu.Unlock()
			h.loginBack()
			h.ticks(3)
			if h.replaced() != 1 || h.sessionState(judge.ID) != store.SessionLive || len(h.events(eventLoginRepaired)) != 0 {
				t.Fatalf("%d tries, the judge is %s, repaired %+v; want one try that did nothing", h.replaced(), h.sessionState(judge.ID), h.events(eventLoginRepaired))
			}
		})
	}
}

// A daemon that stopped after the signal ended the agent, before it put the
// PR back in line, does so at its next start: no second signal, one review.
func TestAStopRightAfterTheSignalStillEndsInOneReview(t *testing.T) {
	h := newHarness(t)
	_, judge := h.stuckRig()
	h.tick()
	in, ok := h.e.loginIncidentOf(h.ctx, judge.ID)
	if !ok {
		t.Fatal("no incident")
	}
	in.TriedAt = h.clock.Now()
	if err := h.e.saveLogin(h.ctx, in); err != nil {
		t.Fatal(err)
	}
	h.ag.mu.Lock()
	h.ag.onLogin = nil
	h.ag.mu.Unlock()
	if err := h.st.TransitionSession(h.ctx, judge.ID, []string{store.SessionLive}, store.SessionParked, nil); err != nil {
		t.Fatal(err)
	}
	before := len(h.rd.all())
	h.restartDaemon()
	h.loginBack()
	h.ticks(30)
	h.wantState(2, store.PRReviewed)
	if n := len(h.rd.all()) - before; n != 1 || h.replaced() != 0 || len(h.events(eventLoginRepaired)) != 1 || len(h.events(eventLoginNeedsPerson)) != 0 {
		t.Fatalf("%d rounds, %d more signals, repaired %+v, asked %+v; want one round and one repair", n, h.replaced(), h.events(eventLoginRepaired), h.events(eventLoginNeedsPerson))
	}
	if _, ok := h.e.loginIncidentOf(h.ctx, judge.ID); ok {
		t.Fatal("the incident outlives its session")
	}
}

// A round that paused for the login before its judge got a prompt was given
// back to the day's cap at its own end. The judge's run of the round before
// it, whose head differs too, gives nothing back a second time.
func TestARoundPausedBeforeItsJudgeIsGivenBackOnce(t *testing.T) {
	h := newHarness(t)
	pr := h.reviewedPR(2, "b1")
	judge := h.liveSessionOf(pr.ID, store.RoleJudge)
	run, err := h.st.CreateRun(h.ctx, store.Run{PRID: pr.ID, Round: 1, Role: store.RoleJudge, SessionID: &judge.ID, Kind: store.RunInitial,
		TargetSHA: "b1", Identity: pr.Identity, ReviewerLogin: "x", State: store.RunPending, PromptText: "review"})
	if err == nil {
		err = h.st.TransitionRun(h.ctx, run.ID, nil, store.RunFailed, func(u *store.RunUpdate) {
			u.Set("submitted_at", h.clock.Now())
			u.Set("outcome", pipeline.OutcomeTimeout)
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	h.advance(40 * time.Minute)
	h.pushB2()
	now := h.clock.Now()
	if err := h.st.TransitionPR(h.ctx, pr.ID, []string{store.PRRereviewPending}, store.PRPaused, func(u *store.PRUpdate) {
		u.Set("last_error", pipeline.OutcomeLoginRequired+": the preflight")
		u.Set("last_round_started_at", now)
		u.Set("rounds_day", store.DayKey(now))
		u.Set("rounds_today", 1)
	}); err != nil {
		t.Fatal(err)
	}
	h.e.requeueMovedLogin(h.ctx)
	if got := h.wantState(2, store.PRPaused); got.RoundsToday != 1 {
		t.Fatalf("rounds_today = %d, want 1: the paused round prompted no judge", got.RoundsToday)
	}
}

// One try an incident, whatever happens to it: a failed one is not repeated
// by later ticks or a restart, and the PR needs a person. Once the agent is
// gone the PR goes back in line by itself.
func TestAFailedReplacementIsNeverRepeated(t *testing.T) {
	h := newHarness(t)
	pr, judge := h.stuckRig()
	h.ag.mu.Lock()
	h.ag.replaceErr = errors.New("the pane did not close")
	h.ag.mu.Unlock()
	h.loginBack()
	h.ticks(3)
	h.restartDaemon()
	h.ticks(30)
	if h.replaced() != 1 || len(h.events(eventLoginRepairFailed)) != 1 || len(h.events(eventLoginNeedsPerson)) != 1 {
		t.Fatalf("%d tries, failed %+v, needs %+v; want one of each", h.replaced(), h.events(eventLoginRepairFailed), h.events(eventLoginNeedsPerson))
	}
	if got := h.wantState(2, store.PRNeedsAttention); !strings.Contains(deref(got.LastError), "the one try") {
		t.Fatalf("the PR says %q", deref(got.LastError))
	}

	h.ag.mu.Lock()
	h.ag.onLogin = nil
	h.ag.mu.Unlock()
	if err := h.st.TransitionSession(h.ctx, judge.ID, []string{store.SessionLive}, store.SessionClosed, nil); err != nil {
		t.Fatal(err)
	}
	h.ticks(1)
	if got := h.pr(2).State; got == store.PRNeedsAttention {
		t.Fatal("the PR still needs a person after its stuck agent is gone")
	}
	if _, ok := h.kvOf(kvLoginIncident(judge.ID)); ok {
		t.Fatalf("the incident of PR %d outlives its session", pr.ID)
	}
}

// A daemon that stopped between the record of its try and the result does
// not try again.
func TestATryTheDaemonStoppedInIsNotRepeated(t *testing.T) {
	h := newHarness(t)
	_, judge := h.stuckRig()
	h.tick()
	in, ok := h.e.loginIncidentOf(h.ctx, judge.ID)
	if !ok {
		t.Fatal("no incident")
	}
	h.ag.mu.Lock()
	in.FailedAt = h.ag.loginEnds[store.RoleJudge]
	h.ag.mu.Unlock()
	in.TriedAt = h.clock.Now()
	if err := h.e.saveLogin(h.ctx, in); err != nil {
		t.Fatal(err)
	}
	h.ag.mu.Lock()
	h.ag.loggedOut = nil
	h.ag.mu.Unlock()
	h.e.clearToolPause(h.ctx, agents.KindCodex)
	if err := h.e.loginRepairJob(judge.ID, in.PR)(h.ctx); err != nil {
		t.Fatal(err)
	}
	if h.replaced() != 0 {
		t.Fatal("the job itself tried a second time")
	}
	h.restartDaemon()
	h.loginBack()
	h.ticks(30)
	if got := h.wantState(2, store.PRNeedsAttention); h.replaced() != 0 || !strings.Contains(deref(got.LastError), "the daemon stopped") {
		t.Fatalf("%d more tries, the PR says %q", h.replaced(), deref(got.LastError))
	}
}

// A session found changed right before the act was not touched, so that try
// does not count: the next look tries again.
func TestATryThatFoundTheSessionChangedDoesNotCount(t *testing.T) {
	h := newHarness(t)
	_, judge := h.stuckRig()
	h.ag.mu.Lock()
	h.ag.replaceErr = agents.ErrLoginChanged
	h.ag.mu.Unlock()
	h.loginBack()
	h.ticks(1)
	if in, _ := h.e.loginIncidentOf(h.ctx, judge.ID); h.replaced() != 1 || !in.TriedAt.IsZero() || len(h.events(eventLoginRepairNone)) != 1 {
		t.Fatalf("%d tries, the incident %+v", h.replaced(), in)
	}
	h.ag.mu.Lock()
	h.ag.replaceErr = nil
	h.ag.mu.Unlock()
	h.ticks(2)
	if h.sessionState(judge.ID) != store.SessionParked || len(h.events(eventLoginRepaired)) != 1 {
		t.Fatalf("the judge is %s, %+v; want it replaced", h.sessionState(judge.ID), h.events(eventLoginRepaired))
	}
}

// The wait for a login ends with its PR, though the login never comes back:
// a closed PR leaves the line, and the login's return starts nothing.
func TestAPRClosedWhileItsLoginIsGoneWaitsForNothing(t *testing.T) {
	h := newHarness(t)
	h.stuckRig()
	before := len(h.rd.all())
	h.gh.mu.Lock()
	h.gh.closed[2] = "CLOSED"
	h.gh.mu.Unlock()
	h.open(prSpec{n: 1, head: "base1"})
	h.ticks(3)
	pr := h.pr(2)
	if pr.GHState == store.GHOpen || h.e.reviewWaitsForLogin(h.ctx, pr) {
		t.Fatalf("a closed PR (%s, %s) still waits for a login", pr.GHState, pr.State)
	}
	h.loginBack()
	h.ticks(5)
	if n := len(h.rd.all()) - before; n != 0 || len(h.events(store.EventPRNeedsAttention)) != 0 {
		t.Fatalf("a closed PR got %d rounds, attention %+v", n, h.events(store.EventPRNeedsAttention))
	}
}
