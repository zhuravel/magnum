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

// A login pause pushes fixed words, never the screen's line that proved it,
// and each try is on record; three that fail say the channel failed.
func TestThePhoneGetsNoScreenLineOfALoginPause(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	pushed := h.phone()
	h.phoneErr = &execx.ExitError{Code: 1}
	h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired), Detail: "Please run /login"})
	got := pushed()
	if len(got) != 3 || !strings.Contains(got[0], "| log in to claude: its login expired at ") || strings.Contains(got[0], "/login") {
		t.Errorf("pushed %q", got)
	}
	want := []string{"phone.alert login/pause:claude/1/refused", "phone.alert login/pause:claude/2/refused",
		"phone.alert login/pause:claude/3/refused", "phone.failed login/pause:claude/3/refused"}
	if got := h.phoneEvents(); !slices.Equal(got, want) {
		t.Errorf("events %q\nwant   %q", got, want)
	}
	if v, _, _ := h.st.GetKV(h.ctx, store.KVPhoneFailed); !strings.Contains(v, "refused") {
		t.Errorf("the channel's failure = %q", v)
	}
}

// While no nudge job sends, the daemon repeats a login pause itself: on the
// reminders' steps, up to the limit, from a schedule a restart reads, until
// the pause ends. While the job is at work the daemon sends nothing.
func TestALoginPauseRepeatsOnThePhoneUntilItEndsOrItsLimit(t *testing.T) {
	storetest.Parallel(t)
	h := newHarness(t)
	pushed := h.phone()
	pause := func() {
		h.e.pauseTool(h.ctx, pipeline.Pause{Tool: "claude", Kind: string(agents.HealthLoginRequired)})
	}
	at := func(d time.Duration, want int) {
		t.Helper()
		h.clock.Add(d)
		h.e.repeatLogin(h.ctx, "claude")
		if got := pushed(); len(got) != want {
			t.Errorf("after %v more: %d messages, want %d", d, len(got), want)
		}
	}
	pause()
	h.e.health(h.ctx) // its look at the pauses starts the schedule
	if _, ok, _ := h.st.GetKV(h.ctx, kvPhoneRepeat("claude")); !ok {
		t.Error("the health check keeps no schedule of the pause")
	}
	at(0, 1)
	at(13*time.Minute, 1)
	at(3*time.Minute, 2)
	at(time.Minute, 2)
	at(15*time.Minute, 3)
	at(30*time.Minute, 4)
	for i := range nudge.PushLimit - 4 {
		at(time.Hour+time.Minute, 5+i)
	}
	at(3*time.Hour, nudge.PushLimit)
	h.e.clearToolPause(h.ctx, "claude")
	if v, ok, _ := h.st.GetKV(h.ctx, kvPhoneRepeat("claude")); ok {
		t.Errorf("the ended pause keeps its schedule: %s", v)
	}

	job := filepath.Join(t.TempDir(), "nudge.json")
	if err := os.WriteFile(job, fmt.Appendf(nil, `{"at":%q,"phone":true}`, time.Now().Format(time.RFC3339)), 0o600); err != nil {
		t.Fatal(err)
	}
	h.e.d.Notifier.NudgeState = job
	pause()
	at(time.Minute, nudge.PushLimit)
	at(time.Hour, nudge.PushLimit)
	if len(h.nh.all()) < 2 {
		t.Errorf("the banner of the second pause is missing: %q", h.nh.all())
	}
}
