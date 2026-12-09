package agents

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// Claude Code (2.1.333 on) records a prompt that came as a paste, as every
// text magnum types does, wrapped in a block of its own, and one whose bytes
// reached it in several reads as one block per read: the delivery proof, the
// turn's end and the turn watch read the text as it was typed (claudeTyped).
// Every text here is a placeholder in the exact wrapping Claude Code writes.

// pasted is text as Claude Code records a paste of it in one read.
func pasted(id, text string) string {
	return "\n\n<pasted_content id=\"" + id + "\">\n" + text + "\n</pasted_content id=\"" + id + "\">\n"
}

// pastedInReads is text as Claude Code records a paste whose bytes came in
// reads of size bytes: a block per full read, "\n\n\n" between two, and the
// last part plain after "\n\n" when it is short (plainTail), else a block too.
func pastedInReads(text string, size int, plainTail bool) string {
	var parts []string
	for len(text) > size {
		parts = append(parts, text[:size])
		text = text[size:]
	}
	var b strings.Builder
	for i, p := range parts {
		id := fmt.Sprintf("%x", 0xa10+i)
		b.WriteString("\n\n<pasted_content id=\"" + id + "\">\n" + p + "\n</pasted_content id=\"" + id + "\">")
		if i < len(parts)-1 {
			b.WriteString("\n")
		}
	}
	if plainTail {
		b.WriteString("\n\n" + text)
	} else {
		b.WriteString("\n\n<pasted_content id=\"fff\">\n" + text + "\n</pasted_content id=\"fff\">\n")
	}
	return b.String()
}

// placeholderPrompt is a long prompt of placeholder lines.
func placeholderPrompt(lines int) string {
	var b strings.Builder
	b.WriteString("Review https://github.com/example/widgets/pull/1 as the reviewer.\n\n")
	for i := range lines {
		fmt.Fprintf(&b, "- placeholder rule %d: read the files the change touches, then the callers.\n", i)
	}
	b.WriteString("Write the report to the file the round names.")
	return b.String()
}

func TestClaudeTypedTakesOffThePasteWrapping(t *testing.T) {
	long := placeholderPrompt(60)
	for _, c := range []struct {
		name, in, want string
	}{
		{"no block", "Review the PR.", "Review the PR."},
		{"one block", pasted("2772", "Review the PR.\nThen post."), "Review the PR.\nThen post."},
		{"blocks per read, the last one plain", pastedInReads(long, 1022, true), long},
		{"blocks per read, all of them blocks", pastedInReads(long, 1022, false), long},
		{"typed text before a block", "Look at this:\n\n<pasted_content id=\"b1\">\nthe log\n</pasted_content id=\"b1\">\n", "Look at this:the log"},
		{"ids that differ", "\n\n<pasted_content id=\"a1\">\nx\n</pasted_content id=\"a2\">\n", "\n\n<pasted_content id=\"a1\">\nx\n</pasted_content id=\"a2\">\n"},
		{"not closed", "\n\n<pasted_content id=\"a1\">\nx and no end", "\n\n<pasted_content id=\"a1\">\nx and no end"},
		{"a quoted tag", `the tag <pasted_content id="a1">x</pasted_content id="a1"> in a sentence`, `the tag <pasted_content id="a1">x</pasted_content id="a1"> in a sentence`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := claudeTyped(c.in); got != c.want {
				t.Fatalf("claudeTyped = %q, want %q", got, c.want)
			}
		})
	}
	if PromptDigest(claudeTyped(pasted("2772", long))) != PromptDigest(long) {
		t.Fatal("the digest of a pasted prompt read back differs from the digest of the prompt typed")
	}
}

// A prompt's record over the shim, whose transcript records the prompt as
// a paste in one read or in several, is proven by the transcript; before
// claudeTyped no Claude record ever settled by its transcript.
func TestAPastedPromptIsProvenByItsTranscript(t *testing.T) {
	long := placeholderPrompt(80)
	for _, c := range []struct {
		name, recorded string
	}{
		{"one read", pasted("2772", long)},
		{"several reads", pastedInReads(long, 1022, true)},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			tx := e.claudeTranscript()
			s := e.liveSession(RoleClaude, KindClaude, claudeSID)
			tx.add(assistantSays(e.clock.Now().Add(-time.Minute), "Ready."))
			d := e.record(s, long, tx.path, "", true)
			tx.add(humanPrompt(e.clock.Now(), c.recorded))
			if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
				t.Fatal(err)
			}
			if got := e.deliveryOf(d.ID); got.State != store.DeliveryYes || proofOf(got) != store.ProofTranscript {
				t.Fatalf("record %+v, want yes by the transcript", got)
			}
		})
	}
}

// A queued prompt (typed while the agent worked) is recorded wrapped too,
// in its enqueue and in the queued command the agent takes in: FindPrompt
// finds both by the digest of the text typed.
func TestAPastedQueuedPromptIsFound(t *testing.T) {
	e := newEnv(t)
	tx := e.claudeTranscript()
	at := e.clock.Now()
	note := "Stop your background tasks and write the report now."
	tx.add(enqueued(at, pasted("b07", note)))
	if _, found, err := FindPrompt(KindClaude, tx.path, at.Add(-time.Second), PromptDigest(note), nil); err != nil || !found {
		t.Fatalf("FindPrompt of a pasted enqueue = %t, %v; want found", found, err)
	}
	other := &transcript{t: t, path: filepath.Join(filepath.Dir(tx.path), "0a1b2c3d-0000-4000-8000-00000000c1a2.jsonl")}
	other.add(absorbed(at, at.Add(time.Second), pasted("b08", note))...)
	turns, err := ClaudeQueuedTurns(other.path, time.Time{})
	if err != nil || len(turns) != 1 || turns[0].Text != note {
		t.Fatalf("queued turns %+v, %v; want the note as typed", turns, err)
	}
}

// The end of a run's turn is found for a prompt the transcript records as a
// paste: TurnEnd's read matches the turn by the digest of the text typed.
func TestATurnOfAPastedPromptEnds(t *testing.T) {
	e := newEnv(t)
	tx := e.claudeTranscript()
	long := placeholderPrompt(40)
	at := e.clock.Now()
	tx.add(humanPrompt(at, pastedInReads(long, 1022, true)), assistantSays(at.Add(time.Second), "Done."))
	last := assistantSays(at.Add(2*time.Second), "Report written.")
	last["message"].(map[string]any)["stop_reason"] = "end_turn"
	tx.add(last, turnEnded(at.Add(3*time.Second)))
	if _, ok, err := claudeTurnEnd(tx.path, 0, at.Add(-time.Second), PromptDigest(long)); err != nil || !ok {
		t.Fatalf("claudeTurnEnd = %t, %v; want the pasted prompt's turn ended", ok, err)
	}
}

// A Claude session whose SessionStart hook never reported has no id: the
// proof of a text typed to it finds its transcript in its project folder,
// and that conversation becomes the session's id (compare-and-set, with an
// EventSessionID of source transcript), so its later texts are proven by
// that file and the session resumes and parks like the others. An id
// another session holds is never taken.
func TestAProvenConversationBecomesTheSessionsID(t *testing.T) {
	long := placeholderPrompt(30)
	for _, c := range []struct {
		name   string
		held   bool
		wantID string
	}{
		{"no other session holds it", false, claudeSID},
		{"another session holds it", true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.claudeTranscript()
			if c.held {
				e.liveSession(RoleJudge, KindClaude, claudeSID)
			}
			s := e.liveSession(RoleClaude, KindClaude, "")
			dir := filepath.Join(e.m.d.ClaudeDir, "projects", claudeProject)
			d := e.record(s, long, "", dir, true)
			tx := &transcript{t: t, path: filepath.Join(dir, claudeSID+".jsonl")}
			tx.add(humanPrompt(e.clock.Now(), pasted("2772", long)))
			if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
				t.Fatal(err)
			}
			if got := e.deliveryOf(d.ID); got.State != store.DeliveryYes || store.Deref(got.Conversation) != claudeSID {
				t.Fatalf("record %+v, want yes in conversation %s", got, claudeSID)
			}
			got, err := e.st.SessionByID(e.ctx, s.ID)
			if err != nil {
				t.Fatal(err)
			}
			if store.Deref(got.SessionID) != c.wantID {
				t.Fatalf("session id %q, want %q", store.Deref(got.SessionID), c.wantID)
			}
			evs := e.eventsOf(EventSessionID)
			if c.wantID == "" {
				if len(evs) != 0 {
					t.Fatalf("events %+v, want none", evs)
				}
				return
			}
			if len(evs) != 1 || !strings.Contains(string(evs[0].Data), `"source":"`+SessionIDFromTranscript+`"`) {
				t.Fatalf("events %+v, want one session id event from the transcript", evs)
			}
		})
	}
}

// A session that has an id keeps it: a proof through another file never
// replaces it.
func TestAProvenConversationNeverReplacesAnID(t *testing.T) {
	e := newEnv(t)
	tx := e.claudeTranscript()
	s := e.liveSession(RoleClaude, KindClaude, claudeSID)
	tx.add(assistantSays(e.clock.Now().Add(-time.Minute), "Ready."))
	d := e.record(s, "Review the PR.", tx.path, "", true)
	tx.add(humanPrompt(e.clock.Now(), pasted("1a", "Review the PR.")))
	e.m.adoptProvenID(e.ctx, s, "0a1b2c3d-0000-4000-8000-00000000c1a9")
	if err := e.m.ReconcileDeliveries(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := e.deliveryOf(d.ID); got.State != store.DeliveryYes {
		t.Fatalf("record %+v, want yes", got)
	}
	if got, _ := e.st.SessionByID(e.ctx, s.ID); store.Deref(got.SessionID) != claudeSID {
		t.Fatalf("session id %q, want %q kept", store.Deref(got.SessionID), claudeSID)
	}
}
