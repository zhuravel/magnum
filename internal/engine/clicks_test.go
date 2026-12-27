package engine

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

const (
	clickTeam = "T00000001"
	clickUser = "U00000001"
)

// withButtons turns the Slack buttons on for the test's one user.
func withButtons(h *harness) {
	h.cfg.Buttons.Enabled, h.cfg.Buttons.SlackTeam, h.cfg.Buttons.SlackUser = true, clickTeam, clickUser
}

// click is the configured user's click of receipt.
func click(receipt string) Click {
	return Click{Surface: SurfaceSlack, Receipt: receipt, By: &ClickBy{Team: clickTeam, User: clickUser}}
}

// answerOf handles the pending requests and returns how request id ended
// ("" and "" while it is pending).
func answerOf(h *harness, id int64) (state, result string) {
	h.t.Helper()
	h.e.handleRequests(h.ctx)
	return requestEnd(h, id)
}

func requestEnd(h *harness, id int64) (state, result string) {
	h.t.Helper()
	req, err := h.st.RequestByID(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	if req.State == store.RequestPending {
		return "", ""
	}
	return req.State, store.Deref(req.Result)
}

func enqueue(h *harness, kind string, payload any) int64 {
	h.t.Helper()
	id, err := h.st.EnqueueRequest(h.ctx, kind, payload)
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

func wantRefused(h *harness, id int64, words string) {
	h.t.Helper()
	if state, result := answerOf(h, id); state != store.RequestFailed || !strings.Contains(result, words) {
		h.t.Fatalf("request = %s: %q, want it refused with %q", state, result, words)
	}
}

// Only a review and a release have a button: any other request that says it
// is from Slack is refused, whatever else it asks.
func TestNoOtherRequestIsTakenFromSlack(t *testing.T) {
	h := newHarness(t, withButtons)
	for _, kind := range []string{ReqPin, ReqUnpin, ReqMute, ReqUnmute, ReqAbort, ReqIgnore, ReqPause, ReqResume, ReqApprove, ReqRequestChanges, ReqUnapprove,
		ReqFix, ReqOpen, ReqCleanup, ReqKick, ReqSnooze, ReqCodexFlag, ReqPostHeld, ReqTalkHeld, ReqLearnLand, ReqRestartSessions, ReqStagingDeploy, "made_up"} {
		id := enqueue(h, kind, map[string]any{"surface": "slack", "ref": "talkable/talkable#1"})
		wantRefused(h, id, "a "+kind+" request is not taken from Slack")
	}
}

// Half a click is refused: it must not run as the operator's own request.
func TestAnIncompleteClickIsRefused(t *testing.T) {
	h := newHarness(t, withButtons)
	h.open(prSpec{n: 1, head: "a1"})
	h.tick()
	h.settle()
	at := time.Now()
	target := PRTarget{Ref: "talkable/talkable#1"}
	for name, p := range map[string]any{
		"no receipt":                     ReviewPayload{PRTarget: target, Click: Click{Surface: SurfaceSlack, By: &ClickBy{Team: clickTeam, User: clickUser}}, Expect: &ReviewExpect{Head: "a1", Since: at}},
		"no user":                        ReviewPayload{PRTarget: target, Click: Click{Surface: SurfaceSlack, Receipt: "r-a"}, Expect: &ReviewExpect{Head: "a1", Since: at}},
		"no offer":                       ReviewPayload{PRTarget: target, Click: click("r-b")},
		"a long receipt":                 ReviewPayload{PRTarget: target, Click: click(strings.Repeat("r", 201)), Expect: &ReviewExpect{Head: "a1", Since: at}},
		"no surface":                     ReviewPayload{PRTarget: target, Expect: &ReviewExpect{Head: "a1", Since: at}},
		"another surface":                ReviewPayload{PRTarget: target, Click: Click{Surface: "email", Receipt: "r-c", By: &ClickBy{}}, Expect: &ReviewExpect{}},
		"release: no offer":              TargetPayload{PRTarget: target, Click: click("r-d")},
		"release: no surface, a receipt": TargetPayload{PRTarget: target, Click: Click{Receipt: "r-e"}},
	} {
		t.Run(name, func(t *testing.T) {
			kind := ReqReview
			if _, release := p.(TargetPayload); release {
				kind = ReqRelease
			}
			forced := h.pr(1).Forced
			state, result := answerOf(h, enqueue(h, kind, p))
			if state != store.RequestFailed || !strings.Contains(result, "slack") && !strings.Contains(result, "Slack") {
				t.Fatalf("request = %s: %q, want it refused", state, result)
			}
			if h.pr(1).Forced != forced {
				t.Fatal("a refused click forced a round")
			}
		})
	}
}

// Who clicked is checked first, against the daemon's own config.
func TestOnlyTheConfiguredUserMayClick(t *testing.T) {
	h := newHarness(t)
	by := func(team, user string) Click {
		return Click{Surface: SurfaceSlack, Receipt: "r-" + team + user, By: &ClickBy{Team: team, User: user}}
	}
	ask := func(c Click) {
		t.Helper()
		words := "only the Slack user of [buttons] may click"
		if !h.cfg.Buttons.Enabled {
			words = "buttons in Slack are off"
		}
		wantRefused(h, enqueue(h, ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "talkable/talkable#1"}, Click: c, Expect: &ReviewExpect{Head: "a1"}}), words)
		c.Receipt += "-release"
		wantRefused(h, enqueue(h, ReqRelease, TargetPayload{Slot: "review1", Click: c, Expect: &ReleaseExpect{SlotID: 1}}), words)
	}
	ask(by(clickTeam, clickUser)) // the buttons are off
	h.cfg.Buttons.Enabled = true
	ask(by("", "")) // on, with no ids configured
	withButtons(h)
	ask(by("T00000002", clickUser))
	ask(by(clickTeam, "U00000002"))
}

// The requests of the CLI, the screens and the factory keep their payload:
// no field of a click shows in it, and none has a receipt.
func TestOtherRequestsCarryNothingOfAClick(t *testing.T) {
	for _, p := range []store.Receipted{ReviewPayload{PRTarget: PRTarget{Ref: "a/b#1"}, Fresh: true}, TargetPayload{Slot: "review1", Force: true}} {
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"surface", "receipt", `"by"`, "expect"} {
			if strings.Contains(string(b), field) {
				t.Errorf("%s names %s", b, field)
			}
		}
		if p.RequestReceipt() != "" {
			t.Errorf("%s has a receipt", b)
		}
	}
}
