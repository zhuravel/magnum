package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/nudge"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// phone gives h's toasts a push program (a fake runner answers for it) and
// returns the messages it was given, "title | body".
func (h *harness) phone() func() []string {
	h.t.Helper()
	prog := filepath.Join(h.t.TempDir(), "phone-push")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	r := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{prog}, Fn: func(execx.Cmd) (execx.Result, error) { return execx.Result{}, h.phoneErr }}}}
	h.e.d.Notifier.Runner, h.e.d.Notifier.UrgentPush = r, prog
	h.e.d.Notifier.Sleep = func(context.Context, time.Duration) error { return nil }
	return func() (out []string) {
		h.settle()
		for _, c := range r.CallsWithPrefix(prog) {
			if c.Args[1] != "--error" || c.Args[2] != "--strict" {
				h.t.Errorf("not marked and checked: %q", c.Args)
			}
			out = append(out, c.Args[6]+" | "+c.Args[8])
		}
		return out
	}
}

// An attention's banner says why, which can be an agent's own words or a
// line of its screen; the phone gets the PR and the kind's fixed words
// alone. A leaked review's says no login and no owner.
func TestThePhoneGetsAnAttentionsFixedWords(t *testing.T) {
	storetest.Parallel(t)
	const screen = "waits at: Rotate the signing keys? alice"
	for outcome, want := range map[string][]string{
		pipeline.OutcomeBlocked: {"magnum: talkable#2 needs attention | needs you: its judge is blocked"},
		pipeline.OutcomeIdentityLeak: {"magnum: IDENTITY LEAK on talkable#2 | a review went out under the wrong login; its watch is paused",
			"magnum: talkable#2 needs attention | needs you: a review went out under the wrong login"},
	} {
		t.Run(outcome, func(t *testing.T) {
			h := newHarness(t)
			pushed := h.phone()
			h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
				return pipeline.RoundResult{Outcome: outcome, Round: 1, Error: screen}, nil
			}
			h.reviewedPRExpect(2, "b1", store.PRNeedsAttention)
			got := pushed()
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("pushed %q\nwant   %q", got, want)
			}
			if !strings.Contains(strings.Join(h.nh.all(), "\n"), screen) {
				t.Errorf("no banner says why: %q", h.nh.all())
			}
		})
	}
}

// phoneEvents are the tries on record, "kind alert/key/try/result".
func (h *harness) phoneEvents() (out []string) {
	h.t.Helper()
	rows, err := h.st.DB().QueryContext(h.ctx, "SELECT kind, data_json FROM events WHERE kind LIKE 'phone.%' ORDER BY id")
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, data string
		var try store.PhoneTry
		if err := rows.Scan(&kind, &data); err != nil {
			h.t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(data), &try); err != nil {
			h.t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s %s/%s/%d/%s", kind, try.Alert, try.Key, try.Try, try.Result))
	}
	return out
}

// A login pause pushes fixed words, never the screen's line that proved it.
// A refused try is on record and no message: it goes again a minute and three
// minutes later, and at the next step once three failed, the quiet hours
// included. Three that fail say the channel failed.
func TestARefusedLoginMessageIsTriedUntilItIsTaken(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	h.clock.Set(time.Date(2026, 12, 10, 23, 0, 0, 0, time.Local))
	pushed := h.phone()
	h.phoneErr = &execx.ExitError{Code: 1}
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired), Detail: "Please run /login"})
	h.wantPushes(pushed, "at the expiry", 1)
	h.phoneAt(pushed, time.Minute, 2)
	h.phoneAt(pushed, 2*time.Minute, 2)
	h.phoneAt(pushed, time.Minute, 3)
	want := []string{"phone.alert login/pause:claude/1/refused", "phone.alert login/pause:claude/2/refused",
		"phone.alert login/pause:claude/3/refused", "phone.failed login/pause:claude/3/refused"}
	if got := h.phoneEvents(); !slices.Equal(got, want) {
		t.Errorf("events %q\nwant   %q", got, want)
	}
	if v, _, _ := h.st.GetKV(h.ctx, store.KVPhoneFailed); !strings.Contains(v, "refused") {
		t.Errorf("the channel's failure = %q", v)
	}
	h.phoneErr = nil
	h.phoneAt(pushed, 11*time.Minute, 4)
	h.phoneAt(pushed, 20*time.Minute, 4) // taken: the quiet hours hold its repeats
	if got := pushed(); !strings.Contains(got[0], "| log in to claude: its login expired at 23:00") || strings.Contains(got[0], "/login") {
		t.Errorf("pushed %q", got)
	}
}

// phoneAt is the daemon's look at the phone's alerts d later, after which
// pushed holds want messages.
func (h *harness) phoneAt(pushed func() []string, d time.Duration, want int) {
	h.t.Helper()
	h.clock.Add(d)
	h.e.sendPhone(h.ctx)
	h.wantPushes(pushed, d.String()+" more", want)
}

func (h *harness) wantPushes(pushed func() []string, when string, want int) {
	h.t.Helper()
	if got := pushed(); len(got) != want {
		h.t.Errorf("%s: %d messages, want %d: %q", when, len(got), want, got)
	}
}

// nudgeJob writes the nudge job's record: a pass age ago that claims to send.
func (h *harness) nudgeJob(age time.Duration, sends bool) {
	h.t.Helper()
	job := filepath.Join(h.t.TempDir(), "nudge.json")
	if err := os.WriteFile(job, fmt.Appendf(nil, `{"at":%q,"phone":%v}`, time.Now().Add(-age).Format(time.RFC3339), sends), 0o600); err != nil {
		h.t.Fatal(err)
	}
	h.e.d.Notifier.NudgeState = job
}

// While no nudge job sends, the daemon repeats a login pause itself: on the
// reminders' steps, up to the day's limit, from a schedule a restart reads.
// A pause that ends and returns goes on in the same count.
func TestALoginPauseRepeatsOnThePhoneUntilItEndsOrItsLimit(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	h.e.cfg.Nudge.QuietHours = ""
	pushed := h.phone()
	pause := func() {
		h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired)})
	}
	pause()
	h.wantPushes(pushed, "at the expiry", 1)
	h.phoneAt(pushed, 14*time.Minute, 1)
	h.phoneAt(pushed, time.Minute, 2)
	h.e.clearToolPause(h.ctx, "claude")
	h.phoneAt(pushed, time.Minute, 2)
	pause()
	h.wantPushes(pushed, "back after a minute", 2)
	h.clock.Add(15 * time.Minute)
	h.e.toolPauseForTest(h.ctx, "claude")
	h.e.health(h.ctx) // the daemon's own tick looks
	h.wantPushes(pushed, "the 30 minutes' step", 3)
	h.phoneAt(pushed, 30*time.Minute, 4)
	for i := range nudge.PushLimit - 4 {
		h.phoneAt(pushed, time.Hour+time.Minute, 5+i)
	}
	h.phoneAt(pushed, 3*time.Hour, nudge.PushLimit)
	if got := pushed(); !strings.HasSuffix(got[nudge.PushLimit-1], nudge.LastToday) {
		t.Errorf("the last one: %q", got[nudge.PushLimit-1])
	}
}

// toolPauseForTest keeps tool's pause past the health check's own probe.
func (e *Engine) toolPauseForTest(ctx context.Context, tool string) {
	e.setKV(ctx, store.KVToolPausedUntil(tool), store.FormatTime(e.now().Add(time.Hour)))
}

// An alert raised while the nudge job says it sends is owed until a message
// about it is on record: the daemon sends it itself after a minute, whether
// the job died, hangs or could not send, and leaves it alone once the job
// did. Every kind of alert, not the login alone.
func TestTheDaemonSendsWhatTheNudgeJobDidNot(t *testing.T) {
	storetest.Parallel(t)
	raise := map[string]func(h *harness) string{
		"login": func(h *harness) string {
			h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired)})
			return "pause:claude"
		},
		"attention": func(h *harness) string {
			h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
				return pipeline.RoundResult{Outcome: pipeline.OutcomeBlocked, Round: 1, Error: "x"}, nil
			}
			h.reviewedPRExpect(2, "b1", store.PRNeedsAttention)
			return h.pr2Key()
		},
	}
	for name, raise := range raise {
		for _, c := range []struct {
			job       string
			age       time.Duration
			sends     bool
			told      bool
			first, by int // messages at once and after a minute
		}{
			{"at work and silent", 0, true, false, 0, 1},
			{"dead for a minute", time.Minute, true, false, 0, 1},
			{"dead for longer", 6 * time.Minute, true, false, 1, 1},
			{"cannot read the list", 0, false, false, 1, 1},
			{"at work", 0, true, true, 0, 0},
		} {
			t.Run(name+", the job "+c.job, func(t *testing.T) {
				h := newHarness(t)
				pushed := h.phone()
				h.nudgeJob(c.age, c.sends)
				key := raise(h)
				h.wantPushes(pushed, "at once", c.first)
				h.phoneAt(pushed, 30*time.Second, c.first)
				if c.told {
					if err := h.st.RecordPhoneTries(h.ctx, []store.PhoneTry{{Alert: name, Key: key, Try: 1, Result: "accepted"}}, false); err != nil {
						t.Fatal(err)
					}
				}
				h.phoneAt(pushed, 30*time.Second, c.by)
				h.phoneAt(pushed, 5*time.Minute, c.by)
			})
		}
	}
}

func (h *harness) pr2Key() string {
	h.t.Helper()
	rows, err := h.st.KVValues(h.ctx, kvPhoneAlert("*#2"))
	if err != nil || len(rows) != 1 {
		h.t.Fatalf("the PR's alert is not on record: %v, %v", rows, err)
	}
	for k := range rows {
		return strings.TrimPrefix(k, kvPhoneAlert(""))
	}
	return ""
}

// An alert whose cause ended is owed to nobody, and its record goes a day
// later.
func TestAnEndedAlertIsNotSent(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	pushed := h.phone()
	h.nudgeJob(0, true)
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired)})
	h.e.clearToolPause(h.ctx, "claude")
	h.phoneAt(pushed, 2*time.Minute, 0)
	if _, ok, _ := h.st.GetKV(h.ctx, kvPhoneAlert("pause:claude")); !ok {
		t.Error("its count is gone at once")
	}
	h.phoneAt(pushed, 25*time.Hour, 0)
	if v, ok, _ := h.st.GetKV(h.ctx, kvPhoneAlert("pause:claude")); ok {
		t.Errorf("its record stays: %s", v)
	}
}
