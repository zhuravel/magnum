package agents

import (
	"errors"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// A gate call reads each session once: a text into a Codex session reads
// that session first, and the reader lists it again among its work's
// sessions; a live session's thread none was found of is looked for once
// per call, not once per listing.
func TestAGateCallReadsASessionListedTwiceOnce(t *testing.T) {
	e := newEnv(t)
	e.m.d.CodexHome = t.TempDir()
	s, err := e.st.CreateSession(e.ctx, store.Session{PRID: e.pr.ID, Role: "codex-judge", AgentKind: new(KindCodex),
		SessionID: new("01a0fbf8-0000-7000-8000-0000000000e1"), State: store.SessionLive, StartedAt: e.clock.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.m.readWork(e.ctx, []WorkSession{{Session: s}, {Session: s}}, &s, ""); err != nil {
		t.Fatalf("readWork = %v, want clear", err)
	}
	if looks, _ := e.readCounts(); looks != 1 {
		t.Fatalf("%d looks for the session's thread in one gate call, want 1", looks)
	}
}

// A session of the work with no agent kind recorded may be a Codex
// session (its role's kind says so): the gate reads it, and its refusal
// holds the work.
func TestTheGateReadsASessionWithNoKindRecorded(t *testing.T) {
	const sid = "01a0fbf8-0000-7000-8000-0000000000e2"
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	at := e.clock.Now().Add(-time.Hour)
	s, err := e.st.CreateSession(e.ctx, store.Session{PRID: e.pr.ID, Role: "codex-judge", SessionID: new(sid),
		State: store.SessionClosed, StartedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	codexRolloutOf(t, home, sid, at, codexUserMessage(at, "review"),
		taskComplete(at.Add(time.Minute), "This content was flagged for possible cybersecurity risk.", CodexCyberPolicy))
	err = e.m.WorkRefusal(e.ctx, e.pr.ID)
	if rerr, ok := errors.AsType[*RefusedError](err); !ok || rerr.Session != s.ID {
		t.Fatalf("WorkRefusal = %v, want session %d's refusal", err, s.ID)
	}
}
