package agents

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// The delivery-intent records (deliver.go): what each path that types into
// an agent writes, how the transcript settles a record, and how an open
// record holds the next text where the records decide (Rex, herdr-core)
// while herdr goes on as before.

const claudePrompt = "/code-review https://github.com/talkable/talkable/pull/11920 high"

// deliveries is the records of run id, oldest first.
func (e *env) deliveries(id string) []store.Delivery {
	e.t.Helper()
	ds, err := e.st.DeliveriesOfRun(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return ds
}

// deliveryOf is record id as the registry holds it now.
func (e *env) deliveryOf(id int64) store.Delivery {
	e.t.Helper()
	d, err := e.st.DeliveryByID(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

// sessionDeliveries is every record of session id, oldest first, as
// "what state proof".
func (e *env) sessionDeliveries(id int64) []string {
	e.t.Helper()
	rows, err := e.st.DB().QueryContext(e.ctx, "SELECT what, state, COALESCE(proof, '') FROM deliveries WHERE session_id = ? ORDER BY id", id)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var what, state, proof string
		if err := rows.Scan(&what, &state, &proof); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(what+" "+state+" "+proof))
	}
	return out
}

func proofOf(d store.Delivery) string { return store.Deref(d.Proof) }

// On herdr a prompt's record is written before it is typed and settled by
// herdr's ack (yes, ack) in shadow: the digest and length of the text,
// never the text, the session's generation and pane, the backend herdr.
func TestAPromptOnHerdrIsRecordedAndSettledByItsAck(t *testing.T) {
	e := newEnv(t)
	id := e.promptClaude()
	ds := e.deliveries(id)
	s := e.session(RoleClaude)
	if len(ds) != 1 {
		t.Fatalf("records %+v, want one", ds)
	}
	d := ds[0]
	if d.What != store.DeliverPrompt || d.Backend != "herdr" || d.State != store.DeliveryYes || proofOf(d) != store.ProofAck ||
		d.SentAt == nil || d.SettledAt == nil {
		t.Fatalf("record %+v, want a prompt on herdr, sent and settled yes by its ack", d)
	}
	if d.Digest != PromptDigest(claudePrompt) || d.Bytes != len(claudePrompt) || d.SessionID != s.ID ||
		d.Generation != s.Generation || d.Pane != store.Deref(s.HerdrPaneID) {
		t.Fatalf("record %+v, want the prompt's digest and length in session %+v", d, s)
	}
	var texts int
	if err := e.st.DB().QueryRowContext(e.ctx, "SELECT COUNT(*) FROM deliveries WHERE cursor_json LIKE '%code-review%' OR digest LIKE '%code-review%'").Scan(&texts); err != nil || texts != 0 {
		t.Fatalf("the text is in %d records (%v), want none", texts, err)
	}
}

// On herdr a new prompt never waits for an earlier one's proof: the open
// record (a stalled prompt left unknown) is abandoned and the new one goes
// at once, nothing slept.
func TestASecondPromptOnHerdrAbandonsTheOpenRecord(t *testing.T) {
	e := newEnv(t)
	e.started()
	e.h.setAgentSession(claudeAgent, claudeSID)
	e.h.errs = map[string]error{"AgentPrompt": &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentPromptStalled, Message: "no ack"}}
	first, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunInitial, claudePrompt)
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("Prompt = %v, want stalled", err)
	}
	if ds := e.deliveries(first); len(ds) != 1 || ds[0].State != store.DeliveryUnknown {
		t.Fatalf("the stalled prompt's records %+v, want one unknown", ds)
	}
	e.h.errs = nil
	if err := e.st.TransitionRun(e.ctx, first, []string{store.RunSubmitted}, store.RunWorking, nil); err != nil {
		t.Fatal(err)
	}
	second, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunRereview, "Look again.")
	if err != nil {
		t.Fatal(err)
	}
	if d := e.deliveries(first)[0]; d.State != store.DeliveryAbandoned {
		t.Fatalf("the earlier record is %s, want abandoned", d.State)
	}
	if ds := e.deliveries(second); len(ds) != 1 || ds[0].State != store.DeliveryYes || len(e.slept) != 0 {
		t.Fatalf("the new prompt's records %+v after sleeps %v, want one acked and no wait", ds, e.slept)
	}
}

// On herdr a record the registry will not take is logged, and the prompt
// goes all the same: herdr behaves as before.
func TestARecordTheRegistryRefusesNeverStopsAPromptOnHerdr(t *testing.T) {
	e := newEnv(t)
	e.failSQL("no_deliveries", "INSERT ON deliveries")
	id := e.promptClaude()
	if r := e.run1(id); r.State != store.RunWorking || len(e.h.prompts) != 1 {
		t.Fatalf("run %s after %d prompts, want it at work on the one prompt", r.State, len(e.h.prompts))
	}
	e.logged(t, "delivery record", "typed all the same")
}

// promptedWithTranscript prompts the claude-review agent over the shim
// (promptedOverShim) with Claude's config dir in place first, so the record
// knows its project folder (the conversation has no transcript before its
// first prompt), and returns the transcript the agent will write.
func promptedWithTranscript(t *testing.T, onPaste []terminal.Status) (*env, *shellBackend, string, store.Run, *transcript) {
	t.Helper()
	var tx *transcript
	e, b, pane, run, err := promptedOverShim(t, onPaste, func(e *env, _ *shellBackend, _ string) { tx = e.claudeTranscript() })
	if err != nil {
		t.Fatal(err)
	}
	return e, b, pane, run, tx
}

// Over the shim a prompt acked by the agent's working is only sent: the
// pane's status never proves delivery. Its record names the project folder
// of the fresh conversation, and the observe pass settles it yes once the
// transcript there holds the prompt, with the conversation it found.
func TestAPromptOverTheShimStaysSentUntilItsTranscriptProvesIt(t *testing.T) {
	e, _, _, run, tx := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
	d := e.deliveries(run.ID)[0]
	if d.State != store.DeliverySent || d.Backend != "rex" || d.SentAt == nil {
		t.Fatalf("record %+v, want sent over rex", d)
	}
	if d.Cursor.Dir != filepath.Join(e.m.d.ClaudeDir, "projects", claudeProject) || d.Cursor.Path != "" {
		t.Fatalf("cursor %+v, want the project folder of a conversation with no transcript yet", d.Cursor)
	}
	e.observe()
	if d := e.deliveryOf(d.ID); d.State != store.DeliverySent {
		t.Fatalf("with no transcript the record is %s, want still sent", d.State)
	}
	tx.add(humanPrompt(e.clock.Now(), "/code-review https://x high"))
	e.observe()
	if d := e.deliveryOf(d.ID); d.State != store.DeliveryYes || proofOf(d) != store.ProofTranscript || store.Deref(d.Conversation) != claudeSID {
		t.Fatalf("record %+v, want yes by the transcript of %s", d, claudeSID)
	}
}

// Over the shim an open record holds the next prompt to its session: the
// prompt waits, reading the transcript every deliveryPoll, and is refused
// after DeliveryWait with ErrDeliveryOpen (an ErrBusy), nothing typed and
// the run still pending.
func TestAnOpenRecordHoldsTheNextPromptOverTheShim(t *testing.T) {
	e, b, pane, _, _ := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	before := len(b.Typed(pane))
	run, err := e.m.NewRun(e.ctx, e.pr, RoleClaude, store.RunRereview, 1)
	if err != nil {
		t.Fatal(err)
	}
	err = e.m.Submit(e.ctx, run, "Look again.")
	if !errors.Is(err, ErrDeliveryOpen) || !errors.Is(err, ErrBusy) || !strings.Contains(err.Error(), "not proven yet") {
		t.Fatalf("Submit = %v, want ErrDeliveryOpen", err)
	}
	if got := b.Typed(pane)[before:]; len(got) > 0 {
		t.Fatalf("typed %q while the last prompt is not proven", got)
	}
	if r := e.run1(run.ID); r.State != store.RunPending {
		t.Fatalf("run %s, want pending", r.State)
	}
	if n := len(e.slept); n != int(DeliveryWait/deliveryPoll) || e.slept[0] != deliveryPoll {
		t.Fatalf("slept %v, want %s every %s", e.slept, DeliveryWait, deliveryPoll)
	}
	if ds := e.deliveries(run.ID); len(ds) != 0 {
		t.Fatalf("the held prompt has records %+v, want none", ds)
	}
}

// A note waits as a prompt does: where the records decide, Tell to a
// session whose prompt is not proven yet types nothing and refuses busy
// after DeliveryWait, with no record of its own.
func TestAnOpenRecordHoldsANoteOverTheShim(t *testing.T) {
	e, b, pane, first, _ := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	before := len(b.Typed(pane))
	err := e.m.Tell(e.ctx, e.run1(first.ID), "Time is up: write your report now.")
	if !errors.Is(err, ErrDeliveryOpen) || !errors.Is(err, ErrBusy) {
		t.Fatalf("Tell = %v, want ErrDeliveryOpen", err)
	}
	if got := b.Typed(pane)[before:]; len(got) > 0 {
		t.Fatalf("typed %q while the prompt is not proven", got)
	}
	if n := len(e.slept); n != int(DeliveryWait/deliveryPoll) {
		t.Fatalf("slept %v, want %s every %s", e.slept, DeliveryWait, deliveryPoll)
	}
	if ds := e.deliveries(first.ID); len(ds) != 1 || ds[0].What != store.DeliverPrompt {
		t.Fatalf("records %+v, want the prompt's alone", ds)
	}
}

// A hold ends as soon as the transcript proves the open record: the next
// prompt goes after one poll.
func TestAHoldEndsWhenTheTranscriptProvesTheOpenRecord(t *testing.T) {
	e, b, pane, first, tx := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	e.onSleep = func() { tx.add(humanPrompt(e.clock.Now(), "/code-review https://x high")) }
	id, err := e.m.Prompt(e.ctx, e.pr, RoleClaude, store.RunRereview, "Look again.")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.slept) != 1 {
		t.Fatalf("slept %v, want one poll", e.slept)
	}
	if d := e.deliveries(first.ID)[0]; d.State != store.DeliveryYes {
		t.Fatalf("the first record is %s, want yes", d.State)
	}
	if ds := e.deliveries(id); len(ds) != 1 || ds[0].State != store.DeliverySent {
		t.Fatalf("the next prompt's records %+v, want one sent", ds)
	}
}

// Where the records decide, a record the registry will not take means
// nothing is typed: agent_not_ready, which proves nothing left.
func TestARecordTheRegistryRefusesTypesNothingOverTheShim(t *testing.T) {
	_, b, pane, run, err := promptedOverShim(t, []terminal.Status{terminal.StatusWorking}, func(e *env, _ *shellBackend, _ string) {
		e.failSQL("no_deliveries", "INSERT ON deliveries")
	})
	if !herdr.IsCode(err, herdr.CodeAgentNotReady) || !strings.Contains(err.Error(), "nothing was typed") {
		t.Fatalf("Prompt = %v, want agent_not_ready with nothing typed", err)
	}
	if slices.ContainsFunc(b.Typed(pane), func(s string) bool { return strings.HasPrefix(s, "paste:") }) {
		t.Fatalf("typed %q with no record", b.Typed(pane))
	}
	if run.State != store.RunFailed {
		t.Fatalf("run %s, want failed: nothing was sent", run.State)
	}
}

// A send that proves nothing was typed (the agent blocked) settles its
// record no by the backend's answer; one that may have typed it
// (ErrUncertain) leaves it unknown, open, and holds the next prompt.
func TestASendSettlesItsRecordByWhatTheContractProves(t *testing.T) {
	t.Run("blocked: no", func(t *testing.T) {
		e, _, _, run, err := promptedOverShim(t, nil, func(_ *env, b *shellBackend, pane string) {
			b.SetBlocked(pane, KindClaude, "permission")
		})
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("Prompt = %v, want blocked", err)
		}
		if ds := e.deliveries(run.ID); len(ds) != 1 || ds[0].State != store.DeliveryNo || proofOf(ds[0]) != store.ProofAck || ds[0].SentAt != nil {
			t.Fatalf("records %+v, want one settled no by the backend's answer, never sent", ds)
		}
	})
	t.Run("uncertain: unknown", func(t *testing.T) {
		e, _, _, run, _ := promptedOverShim(t, nil, func(_ *env, b *shellBackend, _ string) {
			b.Fail("Send", errors.Join(terminal.ErrUncertain, errors.New("rex do: the answer was lost")))
		})
		ds := e.deliveries(run.ID)
		if len(ds) != 1 || ds[0].State != store.DeliveryUnknown || ds[0].SettledAt != nil {
			t.Fatalf("records %+v, want one unknown, still open", ds)
		}
		next, err := e.m.NewRun(e.ctx, e.pr, RoleClaude, store.RunRereview, 1)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.m.Submit(e.ctx, next, "Look again."); !errors.Is(err, ErrDeliveryOpen) {
			t.Fatalf("Submit after an uncertain send = %v, want held", err)
		}
	})
}

// liveSession is a live session of role and kind, with the agent session
// id sid ("" for none) in the review checkout.
func (e *env) liveSession(role Role, kind, sid string) store.Session {
	e.t.Helper()
	s := store.Session{PRID: e.pr.ID, Role: string(role), AgentName: new("magnum-" + string(role)), AgentKind: new(kind),
		HerdrPaneID: new("p9"), Cwd: new("/Users/x/Projects/talkable.review1"), State: store.SessionLive,
		StartedAt: e.clock.Now().Add(-time.Hour)}
	if sid != "" {
		s.SessionID = new(sid)
	}
	s, err := e.st.CreateSession(e.ctx, s)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

// record writes the record of text to session s as an earlier daemon left
// it: the cursor where the file at path stood (path "" for a folder dir),
// moved to sent when sent.
func (e *env) record(s store.Session, text, path, dir string, sent bool) store.Delivery {
	e.t.Helper()
	c := store.DeliveryCursor{Path: path, Dir: dir, At: e.clock.Now()}
	if path != "" {
		if fi, err := os.Stat(path); err == nil {
			c.Size = fi.Size()
		}
	}
	d, err := e.st.OpenDelivery(e.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, What: store.DeliverPrompt,
		Backend: "rex", Pane: store.Deref(s.HerdrPaneID), Digest: PromptDigest(text), Bytes: len(text), Conversation: s.SessionID,
		Cursor: c}, false)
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

// restart has a new daemon's Manager take over: it started now, after
// every record written so far.
func (e *env) restart() {
	e.clock.Add(time.Minute)
	e.m.started = e.clock.Now()
}

// codexUserMessage is the record of text typed into a Codex session at at,
// as Codex 0.175 to 0.180 writes it (codexUserItem); codexUserMessageOld
// writes the older user_message event.
func codexUserMessage(at time.Time, text string) map[string]any {
	return codexUserItem(at, text)
}

func codexMeta(at time.Time) map[string]any {
	return map[string]any{"timestamp": stamp(at), "type": "session_meta", "payload": map[string]any{"id": codexSID, "cwd": "/Users/x/Projects/talkable.review1"}}
}

// A daemon that stopped while it typed leaves a record in intent or sent.
// The next daemon settles it from the transcript or rollout read after the
// record's cursor: yes when the prompt is there (the Enter went), else
// unknown (a crash proves nothing either way), for Claude and Codex alike.
// A turn of the same text from before the cursor proves nothing.
func TestARecordACrashLeftIsSettledFromTheTranscript(t *testing.T) {
	const text = "Review the PR."
	for _, kind := range []string{KindClaude, KindCodex} {
		for _, c := range []struct {
			name  string
			sent  bool
			enter bool
			want  string
		}{
			{"at intent", false, false, store.DeliveryUnknown},
			{"at sent", true, false, store.DeliveryUnknown},
			{"after the Enter", true, true, store.DeliveryYes},
			{"intent, then the Enter", false, true, store.DeliveryYes},
		} {
			t.Run(kind+" "+c.name, func(t *testing.T) {
				e := newEnv(t)
				start := e.clock.Now().Add(-time.Hour)
				var s store.Session
				var path string
				var write func(lines ...any)
				switch kind {
				case KindClaude:
					tx := e.claudeTranscript()
					s = e.liveSession(RoleClaude, KindClaude, claudeSID)
					path = tx.path
					write = func(lines ...any) {
						for _, l := range lines {
							tx.add(l.(tline))
						}
					}
				case KindCodex:
					home := e.t.TempDir()
					e.m.d.CodexHome = home
					s = e.liveSession(RoleJudge, KindCodex, codexSID)
					var all []map[string]any
					write = func(lines ...any) {
						for _, l := range lines {
							all = append(all, l.(map[string]any))
						}
						codexRolloutOf(t, home, codexSID, start, all...)
					}
				}
				// The same text, typed a moment before the intent (within the
				// slack): already in the file, before the cursor.
				old := e.clock.Now().Add(-time.Second)
				if kind == KindClaude {
					write(humanPrompt(old, text))
				} else {
					write(codexMeta(start), codexUserMessage(old, text))
					path, _ = e.m.rolloutPath(s, codexSID)
				}
				d := e.record(s, text, path, "", c.sent)
				if c.enter {
					if kind == KindClaude {
						write(humanPrompt(e.clock.Now(), text))
					} else {
						write(codexUserMessage(e.clock.Now(), text))
					}
				}
				e.restart()
				if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
					t.Fatal(err)
				}
				got := e.deliveryOf(d.ID)
				if got.State != c.want {
					t.Fatalf("record %+v, want %s", got, c.want)
				}
				if c.want == store.DeliveryYes && proofOf(got) != store.ProofTranscript {
					t.Fatalf("proof %q, want the transcript", proofOf(got))
				}
			})
		}
	}
}

// A record this daemon wrote is never taken for a crash's: still in sent
// with no proof, it stays sent.
func TestARecordOfThisDaemonStaysSentUntilProven(t *testing.T) {
	e := newEnv(t)
	tx := e.claudeTranscript()
	s := e.liveSession(RoleClaude, KindClaude, claudeSID)
	tx.add(assistantSays(e.clock.Now(), "Ready."))
	d := e.record(s, "Review the PR.", tx.path, "", true)
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliverySent {
		t.Fatalf("record %s, want still sent", got.State)
	}
}

// A fresh Claude conversation has no transcript at the intent: the record
// names its project folder, and the one transcript there that holds the
// text, changed since, proves it (its name is the conversation). Two that
// hold it prove nothing.
func TestAFreshClaudeConversationIsProvenThroughItsProjectFolder(t *testing.T) {
	const text = "Review the PR."
	for _, c := range []struct {
		name  string
		files []string
		want  string
	}{
		{"one transcript", []string{claudeSID}, store.DeliveryYes},
		{"two transcripts", []string{claudeSID, "0a1b2c3d-0000-4000-8000-00000000c1a1"}, store.DeliverySent},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.claudeTranscript()
			s := e.liveSession(RoleClaude, KindClaude, "")
			dir := filepath.Join(e.m.d.ClaudeDir, "projects", claudeProject)
			d := e.record(s, text, "", dir, true)
			for _, sid := range c.files {
				tx := &transcript{t: t, path: filepath.Join(dir, sid+".jsonl")}
				tx.add(humanPrompt(e.clock.Now(), text))
			}
			if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
				t.Fatal(err)
			}
			got := e.deliveryOf(d.ID)
			if got.State != c.want || (c.want == store.DeliveryYes && store.Deref(got.Conversation) != claudeSID) {
				t.Fatalf("record %+v, want %s", got, c.want)
			}
		})
	}
}

// A Codex session whose id was not known at the intent (its rollout is
// written at its first prompt) has no cursor file: once the session's id is
// known, its rollout proves the record, which records that conversation.
func TestTheConversationNamedSinceTheIntentProvesARecord(t *testing.T) {
	const text = "Review the PR."
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	s := e.liveSession(RoleJudge, KindCodex, "")
	d := e.record(s, text, "", "", true)
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliverySent {
		t.Fatalf("with no conversation known the record is %s, want sent", got.State)
	}
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", codexSID) }); err != nil {
		t.Fatal(err)
	}
	codexRolloutOf(t, home, codexSID, e.clock.Now(), codexMeta(e.clock.Now()), codexUserMessage(e.clock.Now(), text))
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliveryYes || store.Deref(got.Conversation) != codexSID {
		t.Fatalf("record %+v, want yes in conversation %s", got, codexSID)
	}
}

// An open record no transcript proves is abandoned with its session
// (parked, closed, gone or launched again) or its run (ended after the
// record); a run that ended before the record (a Retell's, back at work)
// keeps it open.
func TestARecordIsAbandonedWithItsSessionOrItsRun(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(e *env, s store.Session, run store.Run) store.Session
		want string
	}{
		{"parked", func(e *env, s store.Session, _ store.Run) store.Session {
			if err := e.st.TransitionSession(e.ctx, s.ID, []string{store.SessionLive}, store.SessionParked, nil); err != nil {
				e.t.Fatal(err)
			}
			return s
		}, store.DeliveryAbandoned},
		{"launched again", func(e *env, s store.Session, _ store.Run) store.Session {
			s.Generation++
			return s
		}, store.DeliveryAbandoned},
		{"lost", func(e *env, s store.Session, _ store.Run) store.Session {
			if err := e.st.TransitionSession(e.ctx, s.ID, []string{store.SessionLive}, store.SessionLost, nil); err != nil {
				e.t.Fatal(err)
			}
			return s
		}, store.DeliverySent},
		{"its run failed", func(e *env, s store.Session, run store.Run) store.Session {
			e.endRun(run.ID, store.RunFailed, e.clock.Now())
			return s
		}, store.DeliveryAbandoned},
		{"its run ended before it", func(e *env, s store.Session, run store.Run) store.Session {
			e.endRun(run.ID, store.RunEnded, e.clock.Now().Add(-time.Minute))
			return s
		}, store.DeliverySent},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			s := e.liveSession(RoleClaude, KindClaude, "")
			run, err := e.m.NewRun(e.ctx, e.pr, RoleClaude, store.RunInitial, 1)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.st.TransitionRun(e.ctx, run.ID, []string{store.RunPending}, store.RunWorking, func(u *store.RunUpdate) {
				u.Set("session_id", s.ID)
			}); err != nil {
				t.Fatal(err)
			}
			rec := c.set(e, s, run)
			d, err := e.st.OpenDelivery(e.ctx, store.Delivery{SessionID: s.ID, Generation: s.Generation, RunID: &run.ID,
				What: store.DeliverTell, Backend: "rex", Pane: "p9", Digest: PromptDigest("Time is up."), Bytes: 11}, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.st.DeliverySent(e.ctx, d.ID); err != nil {
				t.Fatal(err)
			}
			if rec.Generation != s.Generation {
				if _, err := e.st.DB().ExecContext(e.ctx, "UPDATE sessions SET generation = ? WHERE id = ?", rec.Generation, s.ID); err != nil {
					t.Fatal(err)
				}
			}
			e.clock.Add(time.Second)
			if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
				t.Fatal(err)
			}
			if got := e.deliveryOf(d.ID); got.State != c.want {
				t.Fatalf("record %s, want %s", got.State, c.want)
			}
		})
	}
}

// endRun moves run id to state, ended at at.
func (e *env) endRun(id, state string, at time.Time) {
	e.t.Helper()
	if err := e.st.TransitionRun(e.ctx, id, []string{store.RunWorking}, state, func(u *store.RunUpdate) {
		u.Set("ended_at", at)
	}); err != nil {
		e.t.Fatal(err)
	}
}

// Tell and Retell write a note's record within their run, and the
// after-deny continuation a continuation's, each settled by herdr's answer.
func TestNotesAndContinuationsAreRecordedWithinTheirRun(t *testing.T) {
	t.Run("tell and retell", func(t *testing.T) {
		e := newEnv(t)
		id := e.promptClaude()
		if err := e.m.Tell(e.ctx, e.run1(id), "Your time is up."); err != nil {
			t.Fatal(err)
		}
		e.endRun(id, store.RunEnded, e.clock.Now())
		e.clock.Add(time.Minute)
		if err := e.m.Retell(e.ctx, e.run1(id), "Rewrite your report."); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range e.deliveries(id) {
			got = append(got, d.What+" "+d.State+" "+proofOf(d))
		}
		if want := []string{"prompt yes ack", "tell yes ack", "tell yes ack"}; !slices.Equal(got, want) {
			t.Fatalf("records %q, want %q", got, want)
		}
	})
	t.Run("the continuation after a deny", func(t *testing.T) {
		e := newEnv(t)
		e.started()
		run := e.denyThenIdle()
		e.clock.Add(30 * time.Second)
		if o := e.observe()[RoleClaude]; o.Kind != ObsDenyContinued {
			t.Fatalf("idle tick = %+v, want deny_continued", o)
		}
		ds := e.deliveries(run)
		if len(ds) == 0 || ds[len(ds)-1].What != store.DeliverContinue || ds[len(ds)-1].State != store.DeliveryYes {
			t.Fatalf("records %+v, want the continuation's last, acked", ds)
		}
	})
}

// Quit's exit keys are a command with a record of their word (/exit), no
// run: yes by the screen once the pane is an idle shell again.
func TestTheExitKeysAreACommandWithARecord(t *testing.T) {
	e, ws := parkSessionsEnv(t)
	pane := ws.Panes[RoleClaude]
	e.atPrompt(pane)
	e.h.onKeys = deafToCtrlC(pane)
	claude := e.session(RoleClaude)
	if err := e.m.Quit(e.ctx, claude); err != nil {
		t.Fatal(err)
	}
	if got := e.sessionDeliveries(claude.ID); !slices.Equal(got, []string{"command yes screen"}) {
		t.Fatalf("records %q, want the exit command, proven by the screen", got)
	}
	var digest string
	if err := e.st.DB().QueryRowContext(e.ctx, "SELECT digest FROM deliveries WHERE session_id = ?", claude.ID).Scan(&digest); err != nil ||
		digest != PromptDigest(keysWord(e.exitKeys(KindClaude))) {
		t.Fatalf("digest %q (%v), want the exit word's", digest, err)
	}
}

// A session parked or closed abandons its open record: nothing will prove
// it now.
func TestRetiringASessionAbandonsItsOpenRecord(t *testing.T) {
	e := newEnv(t)
	s := e.liveSession(RoleClaude, KindClaude, "")
	d := e.record(s, "Review the PR.", "", "", true)
	if err := e.m.retireAs(e.ctx, s, store.SessionClosed); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliveryAbandoned {
		t.Fatalf("record %s, want abandoned", got.State)
	}
}

// The digest is the one the factory's ledger keeps: the text with CRLF as
// LF and its ends trimmed, as a transcript records it; FindPrompt finds a
// turn by it, queued prompts of Claude's included.
// padded is line as JSON with a pad field that makes it n bytes long, its
// newline included.
func padded(t *testing.T, line tline, n int) []byte {
	t.Helper()
	l := maps.Clone(line)
	l["pad"] = ""
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if len(b)+1 > n {
		t.Fatalf("a line of %d bytes does not fit %d", len(b)+1, n)
	}
	l["pad"] = strings.Repeat("x", n-len(b)-1)
	if b, err = json.Marshal(l); err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

// An open record's proof reads each file only past where its last look
// stopped: a second pass reads only the bytes the transcript gained, never
// again what the first read (here rewritten in place to hold the text,
// which a whole read would take for the proof).
func TestASecondLookAtARecordReadsOnlyWhatItsTranscriptGained(t *testing.T) {
	const text = "Review the PR."
	e := newEnv(t)
	tx := e.claudeTranscript()
	s := e.liveSession(RoleClaude, KindClaude, claudeSID)
	tx.add(assistantSays(e.clock.Now().Add(-time.Minute), "Ready."))
	d := e.record(s, text, tx.path, "", true)
	fi, err := os.Stat(tx.path)
	if err != nil {
		t.Fatal(err)
	}
	const n = 400
	f, err := os.OpenFile(tx.path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(padded(t, tline{"type": "system", "subtype": "pad", "timestamp": stamp(e.clock.Now())}, n)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliverySent {
		t.Fatalf("record %s after the first look, want sent", got.State)
	}
	f, err = os.OpenFile(tx.path, os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(padded(t, humanPrompt(e.clock.Now(), text), n), fi.Size()); err != nil {
		t.Fatal(err)
	}
	f.Close()
	tx.add(assistantSays(e.clock.Now(), "Working on it."))
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliverySent {
		t.Fatalf("record %s after the second look, want sent: it read bytes the first look had read", got.State)
	}
	tx.add(humanPrompt(e.clock.Now(), text))
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliveryYes {
		t.Fatalf("record %s once the transcript gained the turn, want yes", got.State)
	}
}

// A line the agent was still writing at a look (no line end yet) is read
// again whole at the next: the look's offset stops before it.
func TestALineStillBeingWrittenIsReadAgainWhole(t *testing.T) {
	const text = "Review the PR."
	e := newEnv(t)
	tx := e.claudeTranscript()
	s := e.liveSession(RoleClaude, KindClaude, claudeSID)
	tx.add(assistantSays(e.clock.Now().Add(-time.Minute), "Ready."))
	d := e.record(s, text, tx.path, "", true)
	line := padded(t, humanPrompt(e.clock.Now(), text), 400)
	appendBytes := func(b []byte) {
		t.Helper()
		f, err := os.OpenFile(tx.path, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	appendBytes(line[:150])
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliverySent {
		t.Fatalf("record %s with half a line, want sent", got.State)
	}
	appendBytes(line[150:])
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliveryYes {
		t.Fatalf("record %s once the line was whole, want yes", got.State)
	}
}

// A fresh Claude conversation's record looks in its project folder only
// while the session's id names no file: once it does, the session's own
// transcript decides, and another conversation's transcript there that
// holds the same text proves nothing.
func TestAFolderIsNoLongerReadOnceTheSessionsIDNamesItsFile(t *testing.T) {
	const text = "Review the PR."
	e := newEnv(t)
	tx := e.claudeTranscript()
	s := e.liveSession(RoleClaude, KindClaude, "")
	dir := filepath.Join(e.m.d.ClaudeDir, "projects", claudeProject)
	d := e.record(s, text, "", dir, true)
	tx.add(assistantSays(e.clock.Now(), "Ready."))
	if err := e.st.UpdateSession(e.ctx, s.ID, func(u *store.SessionUpdate) { u.Set("session_id", claudeSID) }); err != nil {
		t.Fatal(err)
	}
	other := &transcript{t: t, path: filepath.Join(dir, "0a1b2c3d-0000-4000-8000-00000000c1a1.jsonl")}
	other.add(humanPrompt(e.clock.Now(), text))
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliverySent {
		t.Fatalf("record %+v, want sent: another conversation's transcript proves nothing once the session's own is named", got)
	}
}

func TestFindPromptMatchesATurnByItsDigest(t *testing.T) {
	if PromptDigest("  Review.\r\nPost.\n") != PromptDigest("Review.\nPost.") {
		t.Fatal("the digest of a text with CRLF and spaces differs from its plain form")
	}
	e := newEnv(t)
	tx := e.claudeTranscript()
	at := e.clock.Now()
	tx.add(humanPrompt(at.Add(-time.Hour), "Old."), enqueued(at, "Queued note."))
	if got, found, err := FindPrompt(KindClaude, tx.path, at.Add(-time.Second), PromptDigest("Queued note."), nil); err != nil || !found || !got.Equal(at.Truncate(time.Millisecond)) {
		t.Fatalf("FindPrompt = %v, %t, %v; want the queued note at %v", got, found, err, at)
	}
	if _, found, _ := FindPrompt(KindClaude, tx.path, at.Add(-time.Second), PromptDigest("Old."), nil); found {
		t.Fatal("FindPrompt found a turn stamped before since")
	}
}

// A first Codex prompt a startup dialog ate is settled no by the screen
// before it goes again, and the prompt sent again gets a record of its own.
func TestAPromptADialogAteIsSettledNoByTheScreen(t *testing.T) {
	e, name := codexFirstPrompt(t)
	e.h.mu.Lock()
	e.h.onPrompt = func() {
		if len(e.h.prompts) == 1 {
			e.h.reads[name] = codexHooksScreen
			e.h.errs["AgentPrompt"] = codexStalled
			return
		}
		delete(e.h.errs, "AgentPrompt")
	}
	e.h.mu.Unlock()
	id, err := e.m.Prompt(e.ctx, e.pr, RoleJudge, store.RunInitial, "review")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range e.deliveries(id) {
		got = append(got, d.State+" "+proofOf(d))
	}
	if want := []string{"no screen", "yes ack"}; !slices.Equal(got, want) {
		t.Fatalf("records %q, want %q", got, want)
	}
}

// Over the shim a prompt is sent once its Send returned, before the ack's
// wait (the phased prompt): one the agent never acks (stalled) was typed,
// its record unknown with the time it was sent.
func TestAPromptOverTheShimIsSentBeforeItsAck(t *testing.T) {
	e, _, _, run, err := promptedOverShim(t, nil, nil)
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("Prompt = %v, want stalled", err)
	}
	if ds := e.deliveries(run.ID); len(ds) != 1 || ds[0].State != store.DeliveryUnknown || ds[0].SentAt == nil {
		t.Fatalf("records %+v, want one unknown that was sent", ds)
	}
}

// Over the shim the continuation after a deny goes only once the last text
// to the session is proven: on an observe pass it never waits, so a pass
// that finds the record open sends nothing and says why; the one after the
// transcript proves it sends the continuation.
func TestAContinuationWaitsForTheLastTextsProofOverTheShim(t *testing.T) {
	e, b, pane, run, tx := promptedWithTranscript(t, []terminal.Status{terminal.StatusWorking})
	b.SetStatus(pane, KindClaude, terminal.StatusIdle)
	show(b, pane, claudeRejected)
	s := e.session(RoleClaude)
	e.m.mu.Lock()
	e.m.denies[s.ID] = &denyState{run: run.ID, cont: true}
	e.m.mu.Unlock()
	ref := paneRef{name: store.Deref(s.AgentName), pane: pane}
	before := len(b.Typed(pane))
	if e.m.continueAfterDeny(e.ctx, s, run, ref) || len(b.Typed(pane)) != before {
		t.Fatalf("continued while the prompt is not proven: typed %q", b.Typed(pane)[before:])
	}
	e.logged(t, "after a deny", "not proven yet")
	tx.add(humanPrompt(e.clock.Now(), "/code-review https://x high"))
	if !e.m.continueAfterDeny(e.ctx, s, run, ref) {
		t.Fatal("no continuation once the prompt is proven")
	}
	if ds := e.deliveries(run.ID); len(ds) != 2 || ds[0].State != store.DeliveryYes || ds[1].What != store.DeliverContinue {
		t.Fatalf("records %+v, want the proven prompt and the continuation", ds)
	}
}

// Typed reads a run's newest record of a text: no record means nothing was
// typed where every text gets one first (the shim), and nothing known on
// herdr, whose records are shadow.
func TestTypedReadsTheNewestRecordOfAText(t *testing.T) {
	t.Run("no record", func(t *testing.T) {
		e := newEnv(t)
		if got, err := e.m.Typed(e.ctx, "r-none", PromptDigest("Review.")); err != nil || got != TypedUnrecorded {
			t.Fatalf("Typed on herdr = %v, %v; want unrecorded", got, err)
		}
		se, _ := newShimEnv(t)
		if got, err := se.m.Typed(se.ctx, "r-none", PromptDigest("Review.")); err != nil || got != TypedNever {
			t.Fatalf("Typed over the shim = %v, %v; want never", got, err)
		}
	})
	t.Run("records", func(t *testing.T) {
		e := newEnv(t)
		id := e.promptClaude()
		if got, _ := e.m.Typed(e.ctx, id, PromptDigest(claudePrompt)); got != TypedProven {
			t.Fatalf("Typed of an acked prompt = %v, want proven", got)
		}
		e.h.errs = map[string]error{"AgentPrompt": &herdr.Error{Method: "agent.prompt", Code: herdr.CodeTimeout, Message: "timed out"}}
		if err := e.m.Tell(e.ctx, e.run1(id), "Your time is up."); err == nil {
			t.Fatal("Tell with herdr's timeout = nil")
		}
		if got, _ := e.m.Typed(e.ctx, id, PromptDigest("Your time is up.")); got != TypedMaybe {
			t.Fatalf("Typed of a note herdr may have typed = %v, want maybe", got)
		}
		e.h.errs = map[string]error{"AgentPrompt": &herdr.Error{Method: "agent.prompt", Code: herdr.CodeAgentNotReady, Message: "not ready"}}
		if err := e.m.Tell(e.ctx, e.run1(id), "Your time is up."); err == nil {
			t.Fatal("Tell refused by herdr = nil")
		}
		if got, _ := e.m.Typed(e.ctx, id, PromptDigest("Your time is up.")); got != TypedNever {
			t.Fatalf("Typed of the newest note, refused = %v, want never", got)
		}
	})
}
