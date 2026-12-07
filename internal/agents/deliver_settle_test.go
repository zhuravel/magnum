package agents

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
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
	sent, waited, err := e.m.sendExitKeys(e.ctx, s, pane, e.exitKeys(KindClaude), 0)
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
		{"the command still in the composer", QuitIdleTimeout, func(_ *env, b *shellBackend, pane string) {
			show(b, pane, "╭────────────╮\n│ > /exit    │\n╰────────────╯\n")
		}, store.DeliverySent},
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

// missedPrompt is a Claude prompt over the shim whose transcript (the file
// the session's id names) never shows it: acked by the agent's working
// (acked), or never acked (its run submitted); the agent then wrote past it
// (written) and is at rest at an empty composer.
func missedPrompt(t *testing.T, written, acked bool) (*env, *shellBackend, string, store.Run, *transcript) {
	t.Helper()
	var onPaste []terminal.Status
	if acked {
		onPaste = []terminal.Status{terminal.StatusWorking}
	}
	var tx *transcript
	e, b, pane, run, _ := promptedOverShim(t, onPaste, func(e *env, _ *shellBackend, _ string) { tx = e.claudeTranscript() })
	if want := map[bool]string{true: store.RunWorking, false: store.RunSubmitted}[acked]; run.State != want {
		t.Fatalf("run %s after the prompt, want %s", run.State, want)
	}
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

// look settles the open delivery records it can, as an observe pass's end
// does.
func (e *env) look() {
	e.t.Helper()
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

// Where the records decide, a prompt its transcript never shows, which
// nothing shows the agent took, settles no by the transcript after two
// looks MissAfter apart, each finding the agent at rest at an empty
// composer and its transcript written past the record (the factory's proof
// of a miss), and its run, never acked, ends as not delivered. A look that
// finds the agent at work starts the count again; a composer that holds
// text proves nothing.
func TestAPromptItsTranscriptNeverShowsSettlesNoAfterTwoLooks(t *testing.T) {
	t.Run("two looks at rest", func(t *testing.T) {
		e, _, _, run, _ := missedPrompt(t, true, false)
		ended := e.m.Ended()
		e.look()
		e.clock.Add(MissAfter - time.Second)
		e.look()
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryUnknown {
			t.Fatalf("record %s within MissAfter, want still open (unknown: its ack never came)", d.State)
		}
		e.clock.Add(time.Second)
		e.look()
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryNo || proofOf(d) != store.ProofTranscript {
			t.Fatalf("record %s %s after two looks, want no by the transcript", d.State, proofOf(d))
		}
		if r := e.run1(run.ID); r.State != store.RunAbandoned || !strings.Contains(store.Deref(r.Error), "never reached") {
			t.Fatalf("run %s (%q), want abandoned as not delivered", r.State, store.Deref(r.Error))
		}
		if !closed(ended) {
			t.Fatal("the run ended and Ended's channel is still open")
		}
	})
	t.Run("at work between them", func(t *testing.T) {
		e, b, pane, run, _ := missedPrompt(t, true, false)
		e.look()
		e.clock.Add(MissAfter / 2)
		b.SetStatus(pane, KindClaude, terminal.StatusWorking)
		e.look()
		b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		e.clock.Add(MissAfter / 2)
		e.look()
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryUnknown {
			t.Fatalf("record %s, want still open (unknown: its ack never came): the count starts again after the agent worked", d.State)
		}
		e.clock.Add(MissAfter)
		e.look()
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryNo {
			t.Fatalf("record %s, want no", d.State)
		}
	})
	t.Run("the transcript written between them", func(t *testing.T) {
		e, _, _, run, tx := missedPrompt(t, false, false)
		e.look() // the transcript shows nothing after the record: a look by the screen
		e.clock.Add(MissAfter)
		tx.add(assistantSays(e.clock.Now(), "Done with something else."))
		e.look() // written past the record now: another proof, the count starts again
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryUnknown {
			t.Fatalf("record %s, want still open: the two looks found different proofs", d.State)
		}
		e.clock.Add(MissAfter)
		e.look()
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryNo || proofOf(d) != store.ProofTranscript {
			t.Fatalf("record %s %s, want no by the transcript", d.State, proofOf(d))
		}
	})
	t.Run("text in the composer", func(t *testing.T) {
		e, b, pane, run, _ := missedPrompt(t, true, false)
		show(b, pane, "╭────────────╮\n│ > Look aga │\n╰────────────╯\n")
		e.look()
		e.clock.Add(2 * MissAfter)
		e.look()
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryUnknown {
			t.Fatalf("record %s, want still open (unknown: its ack never came)", d.State)
		}
		if r := e.run1(run.ID); r.State != store.RunSubmitted {
			t.Fatalf("run %s, want still submitted", r.State)
		}
	})
}

// A tell the agent never took (two looks MissAfter apart find it at rest at
// an empty composer, nothing shows it took the note) settles its record no
// and ends nothing: the run it was told within goes on, though its ack
// never came. Only a missed prompt or continuation of a run ends that run
// as not delivered.
func TestATellsMissNeverEndsItsRun(t *testing.T) {
	e, _, pane, run, _ := missedPrompt(t, true, false)
	prompt := e.deliveries(run.ID)[0]
	if err := e.st.SettleDelivery(e.ctx, prompt.ID, store.DeliveryYes, store.ProofTranscript, claudeSID); err != nil {
		t.Fatal(err)
	}
	s := e.session(RoleClaude)
	note := "Write the report now."
	tell, err := e.st.OpenDelivery(e.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, RunID: &run.ID, What: store.DeliverTell,
		Backend: "rex", Pane: pane, Digest: PromptDigest(note), Bytes: len(note), Cursor: store.DeliveryCursor{At: e.clock.Now()}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.DeliverySent(e.ctx, tell.ID); err != nil {
		t.Fatal(err)
	}

	e.look()
	e.clock.Add(MissAfter)
	e.look()

	if d := e.deliveryOf(tell.ID); d.State != store.DeliveryNo {
		t.Fatalf("the tell's record %s %s, want no", d.State, proofOf(d))
	}
	if r := e.run1(run.ID); r.State != store.RunSubmitted || r.EndedAt != nil {
		t.Fatalf("run %s (%q), want still submitted: a tell's miss ends no run", r.State, store.Deref(r.Error))
	}
}

// A miss is never proven of a text something shows the agent took since
// its record: its run moved to working (the prompt's ack, or a pass that
// saw the agent at work on it), its hooks said it took a prompt, or its
// pane reported it at work since the typing. Two looks MissAfter apart
// settle such a record unknown, never no, and its run goes on; the record
// holds the session's next text until the run ends, which abandons it.
func TestAMissIsNeverProvenOfATextTheAgentTook(t *testing.T) {
	cases := []struct {
		name  string
		acked bool
		took  func(e *env, b *shellBackend, pane string, tx *transcript)
		want  string
	}{
		{name: "nothing shows it", want: store.DeliveryNo},
		{name: "the prompt acked by working", acked: true, want: store.DeliveryUnknown},
		{name: "the hooks working from before the typing", want: store.DeliveryUnknown,
			took: func(e *env, _ *shellBackend, _ string, _ *transcript) {
				s := e.session(RoleClaude)
				e.m.mu.Lock()
				e.m.hookStates[s.ID] = &hookShadow{kind: KindClaude, state: HookWorking, at: e.clock.Now().Add(-time.Hour),
					workAt: e.clock.Now().Add(-time.Hour), told: map[hookPair]bool{}}
				e.m.mu.Unlock()
			}},
		{name: "the hooks took a prompt since", want: store.DeliveryUnknown,
			took: func(e *env, _ *shellBackend, _ string, _ *transcript) {
				e.wake(e.hookEv(RoleClaude, agenthooks.NameUserPromptSubmit, claudeSID))
				s := e.session(RoleClaude)
				e.m.mu.Lock()
				e.m.hookStates[s.ID].state = HookIdle // its Stop came since, its look aside
				e.m.mu.Unlock()
			}},
		{name: "the pane reported working since", want: store.DeliveryUnknown,
			took: func(e *env, b *shellBackend, pane string, tx *transcript) {
				// A turn the transcript shows ended (its end decides: the
				// run stays submitted) while the pane reports work.
				tx.add(turnEnded(e.clock.Now().Add(2 * time.Second)))
				e.clock.Add(3 * time.Second)
				b.SetStatus(pane, KindClaude, terminal.StatusWorking)
				if o := e.passes(1, time.Second)[0]; o.Status != herdr.StatusIdle {
					e.t.Fatalf("observation %+v, want idle by the transcript", o)
				}
				b.SetStatus(pane, KindClaude, terminal.StatusIdle)
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, b, pane, run, tx := missedPrompt(t, true, c.acked)
			if c.took != nil {
				c.took(e, b, pane, tx)
			}
			if r := e.run1(run.ID); !c.acked && r.State != store.RunSubmitted {
				t.Fatalf("run %s before the looks, want submitted", r.State)
			}
			e.look()
			e.clock.Add(MissAfter)
			e.look()
			d := e.deliveries(run.ID)[0]
			if d.State != c.want {
				t.Fatalf("record %s %s, want %s", d.State, proofOf(d), c.want)
			}
			if c.want == store.DeliveryNo {
				return
			}
			if r := e.run1(run.ID); r.State == store.RunAbandoned {
				t.Fatalf("run %s, want it to go on", r.State)
			}
			e.clock.Add(2 * MissAfter)
			e.look()
			e.clock.Add(MissAfter)
			e.look()
			if d := e.deliveryOf(d.ID); d.State != store.DeliveryUnknown {
				t.Fatalf("record %s later, want still unknown", d.State)
			}
			if err := e.st.TransitionRun(e.ctx, run.ID, []string{store.RunSubmitted, store.RunWorking}, store.RunEnded, func(u *store.RunUpdate) {
				u.Set("ended_at", e.clock.Now())
			}); err != nil {
				t.Fatal(err)
			}
			e.look()
			if d := e.deliveryOf(d.ID); d.State != store.DeliveryAbandoned {
				t.Fatalf("record %s after its run ended, want abandoned", d.State)
			}
		})
	}
}

// Where the records decide, a prompt that never reached an agent at rest
// (the paste or its Enter lost: its ack never came, its transcript shows
// nothing after it, its hooks and its pane said nothing since) is proven
// missed by the screen: two looks MissAfter apart, each finding the agent at
// rest at an empty composer, settle its record no by the screen, end its
// run as not delivered, and let the next text go at once. A composer that
// holds text, or a pane that reported work since, proves nothing. With no
// transcript to show the turn, no event says it showed no end.
func TestAPromptThatNeverReachedAnIdleAgentEndsItsRunOverTheShim(t *testing.T) {
	t.Run("missed", func(t *testing.T) {
		e, b, pane, run, _ := hintPrompted(t, nil)
		show(b, pane, claudeIdleScreen)
		ended := e.m.Ended()
		e.passes(1, 10*time.Second)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryUnknown {
			t.Fatalf("record %s at the first look, want still open (unknown: its ack never came)", d.State)
		}
		e.passes(1, MissAfter)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryNo || proofOf(d) != store.ProofScreen {
			t.Fatalf("record %s %s, want no by the screen", d.State, proofOf(d))
		}
		if r := e.run1(run.ID); r.State != store.RunAbandoned || r.EndedAt == nil || !strings.Contains(store.Deref(r.Error), "never reached") {
			t.Fatalf("run %s (%q), want abandoned as not delivered", r.State, store.Deref(r.Error))
		}
		if !closed(ended) {
			t.Fatal("the run ended and Ended's channel is still open")
		}
		if evs := e.eventsOf("agent.transcript_missing"); len(evs) != 0 {
			t.Fatalf("events %+v, want none", evs)
		}
		next, err := e.m.NewRun(e.ctx, e.pr, RoleClaude, store.RunRereview, 1)
		if err != nil {
			t.Fatal(err)
		}
		slept := len(e.slept)
		if err := e.m.Submit(e.ctx, next, "Look again."); errors.Is(err, ErrDeliveryOpen) {
			t.Fatalf("Submit = %v, want the next prompt typed", err)
		}
		if slices.Contains(e.slept[slept:], deliveryPoll) {
			t.Fatalf("the next prompt waited %v for the missed one's record", e.slept[slept:])
		}
	})
	t.Run("text in the composer", func(t *testing.T) {
		e, b, pane, run, _ := hintPrompted(t, nil)
		show(b, pane, "╭────────────╮\n│ > /code-re │\n╰────────────╯\n")
		e.passes(1, 10*time.Second)
		e.passes(2, MissAfter)
		if d := e.deliveries(run.ID)[0]; d.State != store.DeliveryUnknown {
			t.Fatalf("record %s, want still open (unknown: its ack never came)", d.State)
		}
		if r := e.run1(run.ID); r.State != store.RunSubmitted {
			t.Fatalf("run %s, want still submitted", r.State)
		}
	})
	t.Run("the pane worked since", func(t *testing.T) {
		e, b, pane, run, _ := hintPrompted(t, nil)
		show(b, pane, claudeIdleScreen)
		b.SetStatus(pane, KindClaude, terminal.StatusWorking)
		e.passes(1, 10*time.Second)
		b.SetStatus(pane, KindClaude, terminal.StatusIdle)
		e.passes(1, 10*time.Second)
		e.passes(2, MissAfter)
		if d := e.deliveries(run.ID)[0]; d.State == store.DeliveryNo {
			t.Fatalf("record %s %s, want no miss: the pane worked since the typing", d.State, proofOf(d))
		}
	})
}

// A prompt held by an earlier prompt its transcript never shows goes once
// the miss is proven within the hold: the earlier record settles no, and
// the held prompt is typed.
func TestAHeldPromptGoesOnceTheMissIsProven(t *testing.T) {
	e, b, pane, first, _ := missedPrompt(t, true, false)
	e.sleepMoves = true
	b.OnInput(func(pane string, typed []string) { // the held prompt is acked
		if slices.ContainsFunc(typed, func(in string) bool { return strings.HasPrefix(in, "paste:") }) {
			b.SetStatus(pane, KindClaude, terminal.StatusWorking)
		}
	})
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
	if _, _, err := e.m.sendExitKeys(e.ctx, s, pane, e.exitKeys(KindClaude), 0); err != nil {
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
