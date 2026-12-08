package agents

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// The T6 fix-1 review's P3-4, P3-5 and P3-8: a read of a Codex session's
// refusals that cannot tell is never clear, a conversation move keeps the
// old conversation in the reads, and a line longer than the read holds is
// read past, with its memory bounded.

// cleanJudge is the judge's Codex session at work on its turn (codexTurn),
// its rollout holding the turn's prompt and a clean end, idle and
// observed: a text goes in. It returns the env and the rollout's path.
func cleanJudge(t *testing.T) (*env, string) {
	t.Helper()
	e := newEnv(t)
	home, run := e.codexTurn(true)
	now := e.clock.Now()
	e.rolloutAt(home, now, codexUserMessage(run.CreatedAt.Add(time.Second), "review"), taskComplete(now.Add(-time.Second), "", ""))
	e.h.setAgentStatus(turnJudge, herdr.StatusIdle)
	e.observe()
	return e, rolloutFile(t, home, codexSID)
}

// submitNext submits a new run of the judge with text, and returns
// whether it typed anything and Submit's error.
func (e *env) submitNext(text string) (bool, error) {
	e.t.Helper()
	before := e.typedCounts()
	next, err := e.m.NewRun(e.ctx, e.pr, RoleJudge, store.RunContinue, 1)
	if err != nil {
		e.t.Fatal(err)
	}
	err = e.m.Submit(e.ctx, next, text)
	return e.typedCounts() != before, err
}

// lockPath takes every permission off path until the test ends or the
// returned func gives them back.
func lockPath(t *testing.T, path string) func() {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	unlock := func() { _ = os.Chmod(path, fi.Mode().Perm()) }
	t.Cleanup(unlock)
	return unlock
}

// P3-4: a rollout of the session that cannot be opened, or a day folder
// of the Codex home that cannot be listed, makes the read unknown, never
// clear: the next text is not typed, its error says why
// (ErrRefusalUnknown), and once the rollout reads again the text goes in.
func TestARolloutThatCannotBeReadHoldsTheNextText(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file with no permissions")
	}
	for _, tc := range []struct {
		name string
		lock func(rollout string) string
	}{
		{"the rollout cannot be opened", func(rollout string) string { return rollout }},
		{"its day folder cannot be listed", filepath.Dir},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, rollout := cleanJudge(t)
			unlock := lockPath(t, tc.lock(rollout))
			te, found, rerr := e.m.SessionRefusal(e.session(RoleJudge))
			if found || rerr == nil {
				t.Fatalf("SessionRefusal = %+v, %v, %v; want unknown (an error), not clear", te, found, rerr)
			}
			typed, err := e.submitNext("go on")
			if typed || !errors.Is(err, ErrRefusalUnknown) {
				t.Fatalf("Submit = %v, typed %v; want nothing typed, ErrRefusalUnknown", err, typed)
			}
			unlock()
			if typed, err := e.submitNext("go on"); err != nil || !typed {
				t.Fatalf("Submit after the rollout reads again = %v, typed %v; want it typed", err, typed)
			}
		})
	}
}

// movedID is the conversation the judge's agent moves to (a /clear or a
// /resume typed in its pane).
const movedID = "01a0fbf8-0000-7000-8000-0000000000c1"

// P3-5: a conversation move keeps the old conversation's rollouts in the
// session's reads: a refusal no read saw in the conversation the session
// ran before its agent moved to another, by T7's proof (takeConversation)
// or by herdr's report of the pane's conversation, holds the next text.
func TestAConversationMoveKeepsTheOldConversationInTheReads(t *testing.T) {
	for _, how := range []string{"the agent's own SessionStart", "herdr's report"} {
		t.Run(how, func(t *testing.T) {
			e := newEnv(t)
			home, run := e.codexTurn(true)
			now := e.clock.Now()
			e.rolloutAt(home, now, codexUserMessage(run.CreatedAt.Add(time.Second), "review"),
				taskComplete(now.Add(-time.Second), cyberWords, CodexCyberPolicy))
			e.h.setAgentStatus(turnJudge, herdr.StatusIdle)
			if how == "herdr's report" {
				e.h.setAgentSession(turnJudge, movedID)
				e.observe()
			} else {
				e.observe()
				e.m.takeConversation(e.ctx, e.session(RoleJudge), codexSID, movedID)
			}
			codexRolloutOf(t, home, movedID, now, codexUserMessage(now.Add(time.Second), "hello"))
			if got := store.Deref(e.session(RoleJudge).SessionID); got != movedID {
				t.Fatalf("session id = %s, want the move to %s", got, movedID)
			}
			typed, err := e.submitNext("go on")
			if r, ok := errors.AsType[*RefusedError](err); typed || !ok || r.End.Info != CodexCyberPolicy {
				t.Fatalf("Submit = %v, typed %v; want the old conversation's refusal, nothing typed", err, typed)
			}
		})
	}
}

// readBytes is how many bytes the refusal reads took from rollouts.
func (e *env) readBytes() int64 {
	e.m.refusals.mu.Lock()
	defer e.m.refusals.mu.Unlock()
	return e.m.refusals.bytes
}

// P3-8, the review's K3: a line longer than the read's buffer moves the
// read past all of it, so the next read of the rollout takes nothing of
// it again.
func TestALongLineIsReadOnce(t *testing.T) {
	g := newRefusalRig(t)
	g.own(t)
	own := rolloutFile(t, g.home, codexSID)
	appendRollout(t, own, codexUserMessage(g.now.Add(2*time.Minute), strings.Repeat("x", 200<<10)))
	if _, found, err := g.e.m.SessionRefusal(g.s); found || err != nil {
		t.Fatalf("SessionRefusal = %v, %v; want clear", found, err)
	}
	before := g.e.readBytes()
	if _, found, err := g.e.m.SessionRefusal(g.s); found || err != nil {
		t.Fatalf("SessionRefusal = %v, %v; want clear", found, err)
	}
	if n := g.e.readBytes() - before; n != 0 {
		t.Fatalf("the second read took %d bytes, want 0: the long line was read already", n)
	}
}

// overLine is a user message of the turn longer than the read holds
// (rolloutLineMax), its text holding words.
func overLine(at time.Time, words string) map[string]any {
	return codexUserMessage(at, strings.Repeat("x", 17<<20)+words)
}

// P3-8, the line over the read's limit: a line longer than the read holds
// never ends the read, so a refusal after it is found; one that holds a
// refusal's or a helper's marker, which the read cannot parse, makes the
// read unknown, never clear, also at the reads after it, and nothing is
// typed. A refusal found after it still wins.
func TestALineOverTheReadsLimitHidesNoRefusal(t *testing.T) {
	t.Run("a refusal after it", func(t *testing.T) {
		g := newRefusalRig(t)
		g.own(t)
		own := rolloutFile(t, g.home, codexSID)
		appendRollout(t, own, overLine(g.now.Add(2*time.Minute), ""))
		if te, found, err := g.e.m.SessionRefusal(g.s); found || err != nil {
			t.Fatalf("SessionRefusal = %+v, %v, %v; want clear: the long line holds nothing the read parses", te, found, err)
		}
		appendRollout(t, own, taskComplete(g.now.Add(3*time.Minute), cyberWords, CodexCyberPolicy))
		if te, found, err := g.e.m.SessionRefusal(g.s); !found || te.Info != CodexCyberPolicy {
			t.Fatalf("SessionRefusal = %+v, %v, %v; want the refusal after the long line", te, found, err)
		}
	})
	t.Run("a marker in it", func(t *testing.T) {
		e, own := cleanJudge(t)
		appendRollout(t, own, overLine(e.clock.Now(), " codex_error_info "+CodexCyberPolicy), agentMessage(e.clock.Now()))
		s := e.session(RoleJudge)
		for range 2 { // the second read takes only the line after it: still unknown
			if te, found, err := e.m.SessionRefusal(s); found || err == nil {
				t.Fatalf("SessionRefusal = %+v, %v, %v; want unknown: the line over the limit may hold a refusal", te, found, err)
			}
		}
		if typed, err := e.submitNext("go on"); typed || !errors.Is(err, ErrRefusalUnknown) {
			t.Fatalf("Submit = %v, typed %v; want nothing typed, ErrRefusalUnknown", err, typed)
		}
		appendRollout(t, own, taskComplete(e.clock.Now(), cyberWords, CodexCyberPolicy))
		if te, found, err := e.m.SessionRefusal(s); !found || te.Info != CodexCyberPolicy {
			t.Fatalf("SessionRefusal = %+v, %v, %v; want the refusal after the line", te, found, err)
		}
	})
}

// P3-8, memory: a line longer than the read's buffer that holds nothing
// the read parses is read past held in no part, so the read of a rollout
// with a 17 MB line allocates far less than the line, and finds the
// refusal after it. (Sequential: a parallel test's allocations would
// count.)
func TestALongLineIsReadPastInBoundedMemory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-2026-01-01T10-00-00-"+codexSID+".jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	appendRollout(t, path, codexUserMessage(at, "review"), overLine(at, ""), taskComplete(at, cyberWords, CodexCyberPolicy))
	size := fileSize(t, path)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	sc := &rolloutScan{}
	n, err := sc.read(path, "")
	runtime.ReadMemStats(&after)
	if err != nil || n != size || sc.off != size || !sc.found || sc.unread != nil {
		t.Fatalf("read = %d, %v, offset %d, found %v, unread %v; want the whole %d bytes read, clear but for the refusal found",
			n, err, sc.off, sc.found, sc.unread, size)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 2<<20 {
		t.Fatalf("the read of a rollout with a 17 MB line allocated %d MB, want under 2 MB", got>>20)
	}
}

// A marker that spans two of the read's chunks of a line longer than its
// buffer is seen: a long refusal line whose codex_error_info falls across
// the end of the line's first chunk is parsed, and its refusal found.
func TestAMarkerAcrossTheReadsChunksIsSeen(t *testing.T) {
	g := newRefusalRig(t)
	g.own(t)
	own := rolloutFile(t, g.home, codexSID)
	head := `{"timestamp":"2026-10-03T12:00:00.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","pad":"`
	mid := `","error":{"message":"` + cyberWords + `","codex_error_info":"`
	pad := rolloutReadBuf - 4 - len(head) - len(mid) // the marker begins 4 bytes before the first chunk's end
	f, err := os.OpenFile(own, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(head + strings.Repeat("x", pad) + mid + CodexCyberPolicy + `"}}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if te, found, err := g.e.m.SessionRefusal(g.s); !found || te.Info != CodexCyberPolicy {
		t.Fatalf("SessionRefusal = %+v, %v, %v; want the refusal whose marker spans the read's chunks", te, found, err)
	}
}
