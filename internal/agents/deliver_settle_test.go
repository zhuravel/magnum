package agents

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// commandRecord writes the record of a command, word, typed into session s
// (sent when sent), as sendExitKeys writes an exit's.
func (e *env) commandRecord(s store.Session, word string, sent bool) store.Delivery {
	e.t.Helper()
	d, err := e.st.OpenDelivery(e.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, What: store.DeliverCommand,
		Backend: "rex", Pane: store.Deref(s.HerdrPaneID), Digest: PromptDigest(word), Bytes: len(word),
		Cursor: store.DeliveryCursor{At: e.clock.Now()}}, true)
	if err != nil {
		e.t.Fatal(err)
	}
	if sent {
		if err := e.st.DeliverySent(e.ctx, d.ID); err != nil {
			e.t.Fatal(err)
		}
	}
	return d
}

// Where the records decide, an exit the agent did not take (still at rest
// at its composer when the quit's wait gives up) settles its record no by
// the screen: it never holds the session's next text, which goes at once.
func TestAnExitTheAgentDidNotTakeSettlesNoOverTheShim(t *testing.T) {
	e, b := newShimEnv(t)
	script(b, atRest, []terminal.Status{terminal.StatusWorking}, nil)
	ws := e.started()
	pane := ws.Panes[RoleClaude]
	s := e.session(RoleClaude)
	sent, waited, err := e.m.sendExitKeys(e.ctx, s, pane, e.exitKeys(KindClaude))
	if !sent || waited == nil || err != nil {
		t.Fatalf("sendExitKeys = %v, %v, %v; want sent and the wait's timeout", sent, waited, err)
	}
	if got := e.sessionDeliveries(s.ID); !slices.Equal(got, []string{"command no screen"}) {
		t.Fatalf("records %q, want the exit settled no by the screen", got)
	}
	run, err := e.m.NewRun(e.ctx, e.pr, RoleClaude, store.RunRereview, 1)
	if err != nil {
		t.Fatal(err)
	}
	slept := len(e.slept)
	if err := e.m.Submit(e.ctx, run, "Look again."); errors.Is(err, ErrDeliveryOpen) {
		t.Fatalf("Submit = %v, want the prompt typed", err)
	}
	if n := len(e.slept) - slept; n > 0 && slices.Contains(e.slept[slept:], deliveryPoll) {
		t.Fatalf("the prompt waited %v for the exit's record", e.slept[slept:])
	}
}

// Where the records decide, an open command record (no transcript proves a
// command) settles by the process once its quit's wait (QuitIdleTimeout)
// is over: the pane an idle shell is yes (the agent quit), the agent at
// rest at its composer with no dialog no; an agent at work or behind a
// dialog, or a record still within the wait, stays open. On herdr nothing
// looks (its next text displaces the record).
func TestAnOpenCommandRecordSettlesByTheProcessOverTheShim(t *testing.T) {
	cases := []struct {
		name  string
		age   time.Duration
		setup func(e *env, b *shellBackend, pane string)
		want  string
	}{
		{"at rest, within the wait", QuitIdleTimeout - time.Second, nil, store.DeliverySent},
		{"at rest, after the wait", QuitIdleTimeout, nil, store.DeliveryNo + " " + store.ProofScreen},
		{"an idle shell", QuitIdleTimeout, func(_ *env, b *shellBackend, pane string) { b.SetForeground(pane) },
			store.DeliveryYes + " " + store.ProofScreen},
		{"at work", time.Minute, func(_ *env, b *shellBackend, pane string) {
			b.SetStatus(pane, KindClaude, terminal.StatusWorking)
		}, store.DeliverySent},
		{"a dialog", time.Minute, func(_ *env, b *shellBackend, pane string) { show(b, pane, claudeTrustScreen) }, store.DeliverySent},
		{"no composer", time.Minute, func(_ *env, b *shellBackend, pane string) { show(b, pane, "Compacting conversation…\n") }, store.DeliverySent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, b := newShimEnv(t)
			script(b, atRest, nil, nil)
			ws := e.started()
			pane := ws.Panes[RoleClaude]
			s := e.session(RoleClaude)
			d := e.commandRecord(s, "/exit", true)
			if c.setup != nil {
				c.setup(e, b, pane)
			}
			e.clock.Add(c.age)
			if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
				t.Fatal(err)
			}
			got := e.deliveryOf(d.ID)
			if s := trimJoin(got.State, proofOf(got)); s != c.want {
				t.Fatalf("record %q, want %q", s, c.want)
			}
		})
	}
	t.Run("on herdr", func(t *testing.T) {
		e := newEnv(t)
		e.started()
		s := e.session(RoleClaude)
		d := e.commandRecord(s, "/exit", true)
		e.clock.Add(time.Minute)
		calls := len(e.h.callsWith(""))
		if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
			t.Fatal(err)
		}
		if got := e.deliveryOf(d.ID); got.State != store.DeliverySent {
			t.Fatalf("record %s, want still sent", got.State)
		}
		if got := e.h.callsWith("")[calls:]; len(got) > 0 {
			t.Fatalf("herdr got %v, want no look", got)
		}
	})
}

func trimJoin(state, proof string) string {
	if proof == "" {
		return state
	}
	return state + " " + proof
}

// missedPrompt is a Claude prompt over the shim acked by the agent's
// working whose transcript (the file the session's id names) never shows
// it: the agent then wrote past it (written) and is at rest at an empty
// composer.
func missedPrompt(t *testing.T, written bool) (*env, *shellBackend, string, store.Run, *transcript) {
	t.Helper()
	e, b, pane, run, tx := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
	if err := e.st.UpdateSession(e.ctx, e.session(RoleClaude).ID, func(u *store.SessionUpdate) { u.Set("session_id", claudeSID) }); err != nil {
		t.Fatal(err)
	}
	tx.add(assistantSays(e.clock.Now().Add(-time.Minute), "Ready."))
	if written {
		tx.add(assistantSays(e.clock.Now().Add(time.Second), "Done with something else."))
	}
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	return e, b, pane, run, tx
}

// Where the records decide, a prompt its transcript never shows settles no
// by the transcript after two looks MissAfter apart, each finding the agent
// at rest at an empty composer and its transcript written past the record
// (the factory's proof of a miss). A look that finds the agent at work
// starts the count again; a transcript not written since, or a composer
// that holds text, proves nothing.
func TestAPromptItsTranscriptNeverShowsSettlesNoAfterTwoLooks(t *testing.T) {
	look := func(e *env) {
		e.t.Helper()
		if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
			e.t.Fatal(err)
		}
	}
	t.Run("two looks at rest", func(t *testing.T) {
		e, _, _, run, _ := missedPrompt(t, true)
		look(e)
		e.clock.Add(MissAfter - time.Second)
		look(e)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliverySent {
			t.Fatalf("record %s within MissAfter, want sent", d.State)
		}
		e.clock.Add(time.Second)
		look(e)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryNo || proofOf(d) != store.ProofTranscript {
			t.Fatalf("record %s %s after two looks, want no by the transcript", d.State, proofOf(d))
		}
	})
	t.Run("at work between them", func(t *testing.T) {
		e, b, pane, run, _ := missedPrompt(t, true)
		look(e)
		e.clock.Add(MissAfter / 2)
		b.SetStatus(pane, KindClaude, terminal.StatusWorking)
		look(e)
		b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		e.clock.Add(MissAfter / 2)
		look(e)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliverySent {
			t.Fatalf("record %s, want sent: the count starts again after the agent worked", d.State)
		}
		e.clock.Add(MissAfter)
		look(e)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryNo {
			t.Fatalf("record %s, want no", d.State)
		}
	})
	t.Run("a transcript not written since", func(t *testing.T) {
		e, _, _, run, _ := missedPrompt(t, false)
		look(e)
		e.clock.Add(2 * MissAfter)
		look(e)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliverySent {
			t.Fatalf("record %s, want sent", d.State)
		}
	})
	t.Run("text in the composer", func(t *testing.T) {
		e, b, pane, run, _ := missedPrompt(t, true)
		show(b, pane, "╭────────────╮\n│ > Look aga │\n╰────────────╯\n")
		look(e)
		e.clock.Add(2 * MissAfter)
		look(e)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliverySent {
			t.Fatalf("record %s, want sent", d.State)
		}
	})
}

// A prompt held by an earlier prompt its transcript never shows goes once
// the miss is proven within the hold: the earlier record settles no, and
// the held prompt is typed.
func TestAHeldPromptGoesOnceTheMissIsProven(t *testing.T) {
	e, b, pane, first, _ := missedPrompt(t, true)
	e.sleepMoves = true
	before := len(b.Typed(pane))
	id, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunRereview, "Look again.")
	if err != nil {
		t.Fatalf("Prompt = %v, want typed once the miss is proven", err)
	}
	if d := e.deliveries(first.ID)[0]; d.State != store.DeliveryNo {
		t.Fatalf("the first record is %s, want no", d.State)
	}
	if got := b.Typed(pane)[before:]; !slices.Contains(got, "paste:Look again.") {
		t.Fatalf("typed %q, want the held prompt", got)
	}
	if ds := e.deliveries(id); len(ds) != 1 {
		t.Fatalf("the held prompt's records %+v, want one", ds)
	}
}

// magnum's own commands (/compact, /model, a rename) are commands with a
// record, settled yes by their ack on herdr (no transcript proves a
// command), where nothing waits for a record.
func TestMagnumsCommandsAreRecordedAndSettledByTheirAck(t *testing.T) {
	t.Run("compact", func(t *testing.T) {
		e := newEnv(t)
		e.started()
		s := e.session(RoleClaude)
		if err := e.m.Compact(e.ctx, s); err != nil {
			t.Fatal(err)
		}
		if got := e.sessionDeliveries(s.ID); !slices.Equal(got, []string{"command yes ack"}) {
			t.Fatalf("records %q, want the command acked", got)
		}
	})
	t.Run("model", func(t *testing.T) {
		e := newEnv(t)
		e.started()
		s := e.session(RoleClaude)
		e.h.reads["mg-11920-claude-review-5d01cf"] = "> /model opus\n  ⎿  Set model to Opus 5.5\n"
		if err := e.m.SwitchModel(e.ctx, s, "opus", SwitchLimitHit); err != nil {
			t.Fatal(err)
		}
		if got := e.sessionDeliveries(s.ID); !slices.Equal(got, []string{"command yes ack"}) {
			t.Fatalf("records %q, want the command acked", got)
		}
	})
	t.Run("rename", func(t *testing.T) {
		e := newEnv(t)
		e.started()
		e.h.setAgentTitle("mg-11920-codex-judge-5d01cf", "talkable.review1")
		if _, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunInitial, "review"); err != nil {
			t.Fatal(err)
		}
		if got := e.sessionDeliveries(e.session(RoleJudge).ID); !slices.Equal(got, []string{"command yes ack", "prompt yes ack"}) {
			t.Fatalf("records %q, want the rename's (at the start) and the prompt's, each acked", got)
		}
	})
}

// Where the records decide, magnum's commands wait for the session's open
// record as a prompt does: /compact and /model wait DeliveryWait and are
// refused with ErrDeliveryOpen, nothing typed; a rename (on an observe
// pass or a Submit) never waits: it is skipped with its attempt not spent,
// and goes once the record settled, with a record of its own acked.
func TestMagnumsCommandsWaitForAnOpenRecordOverTheShim(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(e *env, s store.Session) error
	}{
		{"compact", func(e *env, s store.Session) error { return e.m.Compact(e.ctx, s) }},
		{"model", func(e *env, s store.Session) error { return e.m.SwitchModel(e.ctx, s, "opus", SwitchLimitHit) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, b, pane, _, _ := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
			b.SetStatus(pane, KindClaude, terminal.StatusIdle)
			before := len(b.Typed(pane))
			if err := c.run(e, e.session(RoleClaude)); !errors.Is(err, ErrDeliveryOpen) {
				t.Fatalf("%s = %v, want ErrDeliveryOpen", c.name, err)
			}
			if got := b.Typed(pane)[before:]; len(got) > 0 {
				t.Fatalf("typed %q while the prompt is not proven", got)
			}
			if n := len(e.slept); n < int(DeliveryWait/deliveryPoll) {
				t.Fatalf("slept %v, want the hold's polls", e.slept)
			}
		})
	}
	t.Run("rename", func(t *testing.T) {
		e, b := newShimEnv(t)
		script(b, atRest, nil, nil)
		ws := e.started()
		pane := ws.Panes[RoleJudge]
		s := e.session(RoleJudge)
		attempts := func() int {
			e.m.mu.Lock()
			defer e.m.mu.Unlock()
			if st := e.m.titles[s.ID]; st != nil {
				return st.attempts
			}
			return 0
		}
		nextTick := func() { // past titleRetry, in another observe tick
			e.clock.Add(time.Minute)
			e.m.mu.Lock()
			e.m.tick++
			e.m.mu.Unlock()
		}
		records := len(e.sessionDeliveries(s.ID)) // the start's rename's
		d := e.record(s, "review", "", "", true)
		before, spent := len(b.Typed(pane)), attempts()
		nextTick()
		e.m.nameAgent(e.ctx, s, pane, "talkable.review1")
		if got := b.Typed(pane)[before:]; len(got) > 0 {
			t.Fatalf("typed %q while the prompt is not proven", got)
		}
		if n := attempts(); n != spent {
			t.Fatalf("%d rename attempts spent on a held rename, want %d", n, spent)
		}
		if err := e.st.SettleDelivery(e.ctx, d.ID, store.DeliveryYes, store.ProofTranscript, ""); err != nil {
			t.Fatal(err)
		}
		nextTick()
		e.m.nameAgent(e.ctx, s, pane, "talkable.review1")
		if got := b.Typed(pane)[before:]; len(got) != 1 || !strings.HasPrefix(got[0], "run:/rename ") {
			t.Fatalf("typed %q, want the rename once the record settled", got)
		}
		if got := e.sessionDeliveries(s.ID)[records:]; !slices.Equal(got, []string{"prompt yes transcript", "command yes ack"}) {
			t.Fatalf("records %q, want the rename's acked", got)
		}
	})
}

// A note waits for an open record without the session's turn at its pane
// (turnAt): a quit of the session never waits behind the hold.
func TestANoteWaitsForAnOpenRecordWithoutThePanesTurn(t *testing.T) {
	e, b, pane, first, _ := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	sid := e.session(RoleClaude).ID
	held := 0
	e.onSleep = func() {
		if e.m.turnHolders(sid) > 0 {
			held++
		}
	}
	if err := e.m.Tell(e.ctx, e.run1(first.ID), "Time is up: write your report now."); !errors.Is(err, ErrDeliveryOpen) {
		t.Fatalf("Tell = %v, want ErrDeliveryOpen", err)
	}
	if held > 0 {
		t.Fatalf("the note held the session's turn through %d of its %d polls, want none", held, len(e.slept))
	}
}

// A record opened while a note waited for the session's turn refuses the
// note once it has the turn (ErrDeliveryOpen), nothing typed.
func TestARecordOpenedWhileANoteWaitsForTheTurnRefusesIt(t *testing.T) {
	e, b, pane, first, _ := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	if err := e.st.SettleDelivery(e.ctx, e.deliveries(first.ID)[0].ID, store.DeliveryYes, store.ProofTranscript, ""); err != nil {
		t.Fatal(err)
	}
	s := e.session(RoleClaude)
	release := holdTurn(t, e.m, s.ID)
	done := make(chan error, 1)
	go func() { done <- e.m.Tell(e.ctx, e.run1(first.ID), "Time is up: write your report now.") }()
	waitTurns(t, e.m, s.ID, 2)
	e.record(s, "Look again.", "", "", true)
	before := len(b.Typed(pane))
	release()
	if err := <-done; !errors.Is(err, ErrDeliveryOpen) {
		t.Fatalf("Tell = %v, want ErrDeliveryOpen", err)
	}
	if got := b.Typed(pane)[before:]; len(got) > 0 {
		t.Fatalf("typed %q over an open record", got)
	}
}

// A transcript may stamp a text up to deliverySlack (5 s) before its
// record (the CLI's clock and the daemon's are one machine's): a turn
// stamped 4 s earlier proves the record, one stamped 6 s earlier does not.
func TestATranscriptMayStampATextUpTo5sBeforeItsRecord(t *testing.T) {
	for _, c := range []struct {
		early  time.Duration
		proven bool
	}{{4 * time.Second, true}, {6 * time.Second, false}} {
		t.Run(c.early.String(), func(t *testing.T) {
			const text = "Review the PR."
			e := newEnv(t)
			tx := e.claudeTranscript()
			s := e.liveSession(RoleClaude, KindClaude, claudeSID)
			tx.add(assistantSays(e.clock.Now().Add(-time.Minute), "Ready."))
			d := e.record(s, text, tx.path, "", true)
			tx.add(humanPrompt(d.CreatedAt.Add(-c.early), text))
			if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
				t.Fatal(err)
			}
			if got := e.deliveryOf(d.ID); (got.State == store.DeliveryYes) != c.proven {
				t.Fatalf("record %s with a turn stamped %s before it, want proven %v", got.State, c.early, c.proven)
			}
		})
	}
}

// Where the records decide, a command (an exit) displaces the session's
// open record, which is abandoned: an exit must reach an agent whose
// prompt is not proven.
func TestACommandDisplacesAnOpenRecordOverTheShim(t *testing.T) {
	e, b := newShimEnv(t)
	script(b, atRest, nil, nil)
	ws := e.started()
	pane := ws.Panes[RoleClaude]
	s := e.session(RoleClaude)
	d := e.record(s, "Review the PR.", "", "", true)
	before := len(b.Typed(pane))
	if _, _, err := e.m.sendExitKeys(e.ctx, s, pane, e.exitKeys(KindClaude)); err != nil {
		t.Fatal(err)
	}
	if len(b.Typed(pane)) == before {
		t.Fatal("the exit keys were held by the open record, want them typed")
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliveryAbandoned {
		t.Fatalf("the prompt's record is %s, want abandoned", got.State)
	}
}

// Where the records decide, a typing settles its record by its error: none
// leaves a Claude or Codex text sent for its transcript to prove, and
// settles a command or a text to a kind with no transcript yes by the ack;
// an error that proves nothing was typed (not ready, herdr unreachable) is
// no by the ack; any other one is unknown.
func TestATypingSettlesItsRecordByItsError(t *testing.T) {
	notReady := &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotReady, Message: "not ready"}
	for _, c := range []struct {
		name, kind, what string
		err              error
		want             string
	}{
		{"a Claude prompt", KindClaude, store.DeliverPrompt, nil, store.DeliverySent},
		{"a prompt with no transcript", "gemini", store.DeliverPrompt, nil, "yes ack"},
		{"a command", KindClaude, store.DeliverCommand, nil, "yes ack"},
		{"not ready", KindClaude, store.DeliverPrompt, notReady, "no ack"},
		{"herdr unreachable", KindClaude, store.DeliverPrompt, fmt.Errorf("dial: %w", herdr.ErrUnavailable), "no ack"},
		{"anything else", KindClaude, store.DeliverPrompt, errors.New("the answer was lost"), store.DeliveryUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _ := newShimEnv(t)
			s := e.liveSession(RoleClaude, c.kind, "")
			d := e.record(s, "Review the PR.", "", "", true)
			e.m.settleTyped(e.ctx, s, d.ID, c.what, c.err)
			got := e.deliveryOf(d.ID)
			if s := trimJoin(got.State, proofOf(got)); s != c.want {
				t.Fatalf("record %q, want %q", s, c.want)
			}
		})
	}
}

// A transcript written anew, smaller than where the record's cursor
// stood, is read from its start.
func TestAFileWrittenAnewIsReadFromItsStart(t *testing.T) {
	const text = "Review the PR."
	e := newEnv(t)
	tx := e.claudeTranscript()
	s := e.liveSession(RoleClaude, KindClaude, claudeSID)
	tx.add(tline{"type": "system", "subtype": "pad", "pad": strings.Repeat("x", 2000), "timestamp": stamp(e.clock.Now().Add(-time.Minute))})
	d := e.record(s, text, tx.path, "", true)
	if err := os.Remove(tx.path); err != nil {
		t.Fatal(err)
	}
	tx.add(humanPrompt(e.clock.Now(), text))
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliveryYes {
		t.Fatalf("record %s, want yes by the file written anew", got.State)
	}
}

// Where the records decide, a registry the hold cannot read refuses the
// text (ErrDeliveryOpen), nothing typed.
func TestAnUnreadableRegistryTypesNothingOverTheShim(t *testing.T) {
	_, b, pane, _, err := promptedOverShim(t, []terminal.Status{terminal.StatusWorking}, func(e *env, _ *shellBackend, _ string) {
		if _, err := e.st.DB().ExecContext(e.ctx, "ALTER TABLE deliveries RENAME TO deliveries_gone"); err != nil {
			t.Fatal(err)
		}
	})
	if !errors.Is(err, ErrDeliveryOpen) {
		t.Fatalf("Prompt = %v, want ErrDeliveryOpen", err)
	}
	if slices.ContainsFunc(b.Typed(pane), func(s string) bool { return strings.HasPrefix(s, "paste:") }) {
		t.Fatalf("typed %q with an unreadable registry", b.Typed(pane))
	}
}
