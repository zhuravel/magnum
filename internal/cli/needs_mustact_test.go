package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store"
)

// needsNow is what `magnum needs --json` of f prints.
func needsNow(t *testing.T, f *inspFixture) needyou.List {
	t.Helper()
	if code := f.run("needs", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	var l needyou.List
	if err := json.Unmarshal(f.Out.Bytes(), &l); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	return l
}

// The evening of 2026-12-24: an agent kind paused for a login and a PR in
// needs_attention that Codex had flagged stood in no list. Both lead it
// now, the pause first, in the words of what you do, and so on every reader
// (the board, the factory screen, the factory's status), until each ends. A
// pause that ends by itself waits on nobody.
func TestNeedsLeadsWithAPauseAndAFlaggedPRsAttention(t *testing.T) {
	f, _ := needsFixture(t)
	ctx, st := context.Background(), f.store()
	_, pr := inspSeedPR(t, st, "talkable/talkable", 11990, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("last_error", "the judge still works on a dialog: Rotate the signing keys?")
	})
	set := func(kv ...string) {
		t.Helper()
		for i := 0; i < len(kv); i += 2 {
			if err := st.SetKV(ctx, kv[i], kv[i+1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	set(store.KVPRCodexFlag(pr.ID), `{"kind":"warning","by":"magnum","fallback":"claude-judge"}`, engine.KVPRAttention(pr.ID), "agent_busy",
		store.KVToolPausedReason("claude"), "login_required", store.KVToolPausedUntil("claude"), store.FormatTime(time.Now().Add(-time.Minute)),
		store.KVToolPausedReason("codex"), "usage_limit", store.KVToolPausedUntil("codex"), store.FormatTime(time.Now().Add(time.Hour)))

	l := needsNow(t, f)
	if len(l.Items) != 7 || !slices.Equal(needKeys(l.Items)[:3], []string{"pause:claude", "talkable/talkable#11970", "talkable/talkable#11990"}) {
		t.Fatalf("needs = %v", needKeys(l.Items))
	}
	if it := l.Items[0]; it.Kind != needyou.KindPause || !strings.HasPrefix(it.Line, "log in to claude: its login expired at ") || it.Since.IsZero() {
		t.Errorf("the pause: %+v", it)
	}
	if it := l.Items[2]; it.Line != "talkable/talkable#11990 needs you: an agent of its last round is stuck" || it.Cause != "agent_busy" {
		t.Errorf("the flagged PR: %+v", it)
	}

	c := loaded(t, f.Ctx)
	want := needKeys(l.Items)
	if s := factoryNeeds(c, needsPID, nil, true); s == nil || !slices.Equal(needKeys(s.Items), want) {
		t.Errorf("factory status's needs_you = %+v, want %v", s, want)
	}
	src := &factoryScreenSource{c: c, now: inspNow}
	defer src.close()
	if got := src.needs(ctx, needsPID, nil, true); !slices.Equal(needKeys(got.Items), want) {
		t.Errorf("the factory screen's list = %v, want %v", needKeys(got.Items), want)
	}
	board := newBoardNeeds(c, statusDeps{Store: st}, nil)
	defer board.close()
	if got := board.list(ctx); !slices.Equal(needKeys(got.Items), want) {
		t.Errorf("the board's list = %v, want %v", needKeys(got.Items), want)
	}

	// A hooks' review and a watch paused after a leak wait on you too; a
	// kind no role launches and a watch that is no more do not.
	set(store.KVToolPausedReason("codex"), engine.HooksReviewPauseReason, store.KVWatchPaused("talkable"), "identity leak on x: posted as alice",
		store.KVToolPausedReason("other"), "login_required", store.KVWatchPaused("gone"), "identity leak")
	if got := needKeys(needsNow(t, f).Items); !slices.Equal(got[:3], []string{"pause:claude", "pause:codex", "pause:watch:talkable"}) {
		t.Errorf("needs = %v", got)
	}
	for _, k := range []string{store.KVToolPausedReason("claude"), store.KVToolPausedReason("codex"), store.KVWatchPaused("talkable")} {
		if err := st.DeleteKV(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	if got := needKeys(needsNow(t, f).Items); got[0] != "talkable/talkable#11970" || len(got) != 6 {
		t.Errorf("the pauses ended: %v", got)
	}
}

// phone gives h's config an [herdr] urgent_push program, which the fake
// runner answers for with err (nil: sent), and returns its messages so far.
func (h *nudgeHarness) phone(t *testing.T, err *error) func() []string {
	t.Helper()
	prog := filepath.Join(t.TempDir(), "phone-push")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.fake.Rules = append([]execx.Rule{{Prefix: []string{prog}, Fn: func(execx.Cmd) (execx.Result, error) { return execx.Result{}, *err }}}, h.fake.Rules...)
	cfg := *h.ctx.preset
	cfg.Herdr.UrgentPush, cfg.Herdr.Notify = prog, true
	h.ctx.preset = &cfg
	return func() (out []string) {
		for _, c := range h.fake.CallsWithPrefix(prog) {
			out = append(out, strings.Join(c.Args, " "))
		}
		return out
	}
}

// stuck is a PR in needs_attention whose title and words hold what the
// phone must not get.
func stuck(n int, since time.Time) needyou.Item {
	it := talkable(n, "Rotate the signing keys", since)
	it.Cause, it.Wait = "blocked", needyou.AttentionWait("blocked")
	it.Line, it.Words = it.Key+" "+it.Wait, it.Key+" needs you: magnum: waits at: Allow this command?"
	return it
}

// A pass sends what only you can end through [herdr] urgent_push, in fixed
// words, also on a call; the next pass and a restart send nothing more
// before the first reminder's step; an ordinary wait never goes there. The
// log says how many, never the words.
func TestANudgePassPushesWhatOnlyYouCanEndToThePhone(t *testing.T) {
	var fail error
	h := newNudgeHarness(t, daemonRuleOK([]string{"on-call"}, "")) // exits 0: a call is on
	pushed := h.phone(t, &fail)
	h.ctx.preset.Nudge.OnCallCommand = []string{"on-call"}
	h.items = []needyou.Item{stuck(7, h.now.Add(-40*time.Minute)), talkable(9, "Topic", h.now)}
	h.loop(t).pass(t.Context())
	const want = "notify --source magnum --title magnum needs you -- talkable#7 needs you: its judge is blocked, for 40 minutes"
	if got := pushed(); !slices.Equal(got, []string{want}) {
		t.Fatalf("pushed %q\nwant   %q", got, want)
	}
	if len(h.said()) != 0 {
		t.Errorf("said %q on a call", h.said())
	}
	h.now = h.now.Add(30 * time.Second)
	h.loop(t).pass(t.Context()) // a restart
	if got := pushed(); len(got) != 1 {
		t.Errorf("a restart pushed again: %q", got)
	}
	h.now = h.now.Add(15 * time.Minute)
	h.loop(t).pass(t.Context())
	if got := pushed(); len(got) != 2 || !strings.HasSuffix(got[1], "for 55 minutes") {
		t.Errorf("the first reminder: %q", got)
	}
	if log := h.log.String(); !strings.Contains(log, "nudge: pushed to the phone") || strings.Contains(log, "judge is blocked") {
		t.Errorf("the log:\n%s", log)
	}
}

// A push that fails is logged once an hour and tried again five minutes
// later; the rest of the pass goes on. Without a program nothing is counted
// as pushed, so setting the key sends at the next pass, with no restart.
func TestAFailedPhonePushIsTriedAgainAndTheKeyAppliesAtOnce(t *testing.T) {
	fail := errors.New("exit status 2")
	h := newNudgeHarness(t)
	h.items = []needyou.Item{stuck(7, h.now)}
	n := h.loop(t)
	n.pass(t.Context())
	if len(h.said()) != 1 {
		t.Fatalf("said %q", h.said())
	}
	pushed := h.phone(t, &fail)
	step := func(d time.Duration, want int) {
		t.Helper()
		h.now = h.now.Add(d)
		n.pass(t.Context())
		if got := pushed(); len(got) != want {
			t.Errorf("after %v more: %d tries, want %d", d, len(got), want)
		}
	}
	step(30*time.Second, 1)
	step(30*time.Second, 1)
	fail = nil
	step(5*time.Minute, 2)
	step(30*time.Second, 2)
	if got := strings.Count(h.log.String(), "the phone push failed"); got != 1 {
		t.Errorf("the failure was logged %d times:\n%s", got, h.log)
	}
	h.ctx.preset.Herdr.Notify = false
	step(2*time.Hour, 2)
}
