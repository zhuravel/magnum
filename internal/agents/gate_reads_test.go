package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// The gate's reader (gate.go), the formers' record (the T6 fix-2 review's
// P3-3 and P3-5), the test gaps of its P3-1 and the looks a read makes
// again (its P3-4).

// failFormerWrites makes the registry refuse every write of a session's
// former conversations.
func failFormerWrites(t *testing.T, st *store.Store) {
	t.Helper()
	for _, op := range []string{"INSERT", "UPDATE"} {
		q := fmt.Sprintf(`CREATE TRIGGER no_formers_%s BEFORE %s ON kv WHEN NEW.key GLOB 'session.*.former_conversations'
BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`, strings.ToLower(op), op)
		if _, err := st.DB().ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
}

// The T6 fix-2 review's P3-3: a move of a session's conversation whose
// former the registry does not take is no move: the row keeps the old
// conversation, which every read reads (also after a restart, which keeps
// nothing in memory), and the next pass or proof makes the move again. A
// prompt's report of a move keeps it too (the T6 fix-3 review's M36).
func TestAMoveTheRegistryCannotRecordKeepsTheRowsConversation(t *testing.T) {
	for _, how := range []string{"the agent's own SessionStart", "herdr's report", "RecordSessionID", "a prompt's report"} {
		t.Run(how, func(t *testing.T) {
			e, _ := cleanJudge(t)
			home := e.m.d.CodexHome
			now := e.clock.Now()
			appendRollout(t, rolloutFile(t, home, codexSID), taskComplete(now.Add(time.Second), cyberWords, CodexCyberPolicy))
			failFormerWrites(t, e.st)
			switch how {
			case "herdr's report":
				e.h.setAgentSession(turnJudge, movedID)
				e.observe()
			case "a prompt's report":
				e.m.promptedSession(e.ctx, e.session(RoleJudge), herdr.AgentInfo{AgentSession: &herdr.AgentSession{Kind: "id", Value: movedID}}, now)
			case "RecordSessionID":
				e.h.setAgentSession(turnJudge, movedID)
				if _, err := e.m.RecordSessionID(e.ctx, e.session(RoleJudge)); err == nil {
					t.Fatalf("RecordSessionID: %v, want the move refused", err)
				}
			default:
				e.m.takeConversation(e.ctx, e.session(RoleJudge), codexSID, movedID)
			}
			if got := store.Deref(e.session(RoleJudge).SessionID); got != codexSID {
				t.Fatalf("session id = %s, want %s kept: its move is not recorded", got, codexSID)
			}
			restarted := New(e.m.d)
			if _, found, err := restarted.SessionRefusal(e.session(RoleJudge)); !found {
				t.Fatalf("a restarted manager's read: found %v, %v; want the old conversation's refusal", found, err)
			}
		})
	}
}

// The T6 fix-2 review's P3-5: the record of a session's former
// conversations is a compare-and-set, so moves of one session that two
// writers make in turn all stay in it, though each writer read the record
// before the other's write.
func TestMovesOfOneSessionByTwoWritersAllStayInTheReads(t *testing.T) {
	e, _ := cleanJudge(t)
	s := e.session(RoleJudge)
	second := New(e.m.d)
	var want []string
	for i := range 6 {
		m := e.m
		if i%2 == 1 {
			m = second
		}
		from := fmt.Sprintf("01a0fbf8-0000-7000-8000-0000000001%02d", i)
		want = append(want, from)
		m.keepFormer(e.ctx, s, from, movedID)
	}
	raw, _, err := e.st.GetKV(e.ctx, store.KVSessionFormerConversations(s.ID))
	var got []string
	if err == nil {
		err = json.Unmarshal([]byte(raw), &got)
	}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("record %v, %v; want every move %v", got, err, want)
	}
}

// The T6 fix-3 review's M33: two moves of one session at once, the other's
// record written between this one's read of the record and its write. The
// compare-and-set sends this one back to read the record again, so both
// conversations stay in it; a plain write would drop the other's.
func TestTwoMovesOfOneSessionAtOnceBothStayInTheReads(t *testing.T) {
	e, _ := cleanJudge(t)
	s := e.session(RoleJudge)
	const first, second, third = "01a0fbf8-0000-7000-8000-000000000201", "01a0fbf8-0000-7000-8000-000000000202",
		"01a0fbf8-0000-7000-8000-000000000203"
	e.m.keepFormer(e.ctx, s, first, movedID)
	other := New(e.m.d)
	raced := 0
	e.m.refusals.formerRace = func() {
		if raced++; raced == 1 {
			other.keepFormer(e.ctx, s, second, movedID)
		}
	}
	if !e.m.keepFormer(e.ctx, s, third, movedID) {
		t.Fatal("keepFormer refused the move")
	}
	raw, _, err := e.st.GetKV(e.ctx, store.KVSessionFormerConversations(s.ID))
	var got []string
	if err == nil {
		err = json.Unmarshal([]byte(raw), &got)
	}
	if want := []string{first, second, third}; err != nil || !slices.Equal(got, want) || raced < 2 {
		t.Fatalf("record %v, %v (%d reads); want %v, the other move's kept", got, err, raced, want)
	}
}

// The T6 fix-2 review's R1: a record of the former conversations that
// cannot be read makes the read unknown, and nothing is typed.
func TestARecordOfFormersThatCannotBeReadHoldsTheNextText(t *testing.T) {
	e, _ := cleanJudge(t)
	s := e.session(RoleJudge)
	if err := e.st.SetKV(e.ctx, store.KVSessionFormerConversations(s.ID), "not json"); err != nil {
		t.Fatal(err)
	}
	sleep := e.m.sleep
	e.m = New(e.m.d) // a daemon's start: the record not read yet
	e.m.sleep = sleep
	if _, found, err := e.m.SessionRefusal(s); found || err == nil {
		t.Fatalf("SessionRefusal = %v, %v; want unknown", found, err)
	}
	if typed, err := e.submitNext("go on"); typed || !errors.Is(err, ErrRefusalUnknown) {
		t.Fatalf("typed %v, err %v; want ErrRefusalUnknown and nothing typed", typed, err)
	}
}

// The T6 fix-2 review's R5, R6, R7: the moves of a session's conversation
// at its id's record (RecordSessionID), at a prompt's report and at the
// adoption of its agent keep the old conversation in the reads, as T7's
// proof and herdr's report do (TestAConversationMoveKeepsTheOldConversationInTheReads).
func TestEveryMoveOfAConversationKeepsTheOldOneInTheReads(t *testing.T) {
	for _, how := range []string{"RecordSessionID", "a prompt's report", "an adopted agent"} {
		t.Run(how, func(t *testing.T) {
			e, _ := cleanJudge(t)
			home := e.m.d.CodexHome
			now := e.clock.Now()
			appendRollout(t, rolloutFile(t, home, codexSID), taskComplete(now.Add(time.Second), cyberWords, CodexCyberPolicy))
			codexRolloutOf(t, home, movedID, now, codexUserMessage(now.Add(2*time.Second), "hello"))
			e.h.setAgentSession(turnJudge, movedID)
			judge := e.session(RoleJudge)
			switch how {
			case "RecordSessionID":
				if _, err := e.m.RecordSessionID(e.ctx, judge); err != nil {
					t.Fatal(err)
				}
			case "a prompt's report":
				e.m.promptedSession(e.ctx, judge, herdr.AgentInfo{AgentSession: &herdr.AgentSession{Kind: "id", Value: movedID}}, now)
			default:
				a := herdr.AgentInfo{Name: store.Deref(judge.AgentName), PaneID: store.Deref(judge.HerdrPaneID), Agent: "codex",
					AgentStatus: herdr.StatusIdle, AgentSession: &herdr.AgentSession{Kind: "id", Value: movedID}}
				if err := e.m.markStarted(e.ctx, judge, a, store.Deref(judge.AgentName), KindCodex, "", time.Time{}); err != nil {
					t.Fatal(err)
				}
			}
			if got := store.Deref(e.session(RoleJudge).SessionID); got != movedID {
				t.Fatalf("session id = %s, want the move to %s", got, movedID)
			}
			if _, found, err := New(e.m.d).SessionRefusal(e.session(RoleJudge)); !found {
				t.Fatalf("a restarted manager's read: found %v, %v; want the old conversation's refusal", found, err)
			}
		})
	}
}

// The T6 fix-2 review's probe L1 and R4: a helper whose session_meta line
// is longer than the read's buffer (Codex writes its base instructions
// there) is read as its parent's, and its refusal found.
func TestAHelperWithALongSessionMetaIsRead(t *testing.T) {
	const qa = "01a0fbf8-0000-7000-8000-0000000000e1"
	g := newRefusalRig(t)
	g.own(t, qa)
	helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), taskComplete(g.now.Add(30*time.Second), cyberWords, CodexCyberPolicy))
	path := rolloutFile(t, g.home, qa)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	first, rest, _ := strings.Cut(string(b), "\n")
	first = strings.Replace(first, `"payload":{`, `"payload":{"base_instructions":"`+strings.Repeat("x", 100<<10)+`",`, 1)
	if err := os.WriteFile(path, []byte(first+"\n"+rest), 0o600); err != nil {
		t.Fatal(err)
	}
	if te, found, err := g.e.m.SessionRefusal(g.s); !found || te.Helper != qa {
		t.Fatalf("SessionRefusal = %+v, %v, %v; want helper %s's refusal behind its long session_meta", te, found, err, qa)
	}
}

// The T6 fix-2 review's R3: the longest marker, a helper's record, is seen
// however it spans the read's chunks, 17 bytes in the first and 1 in the
// next included.
func TestAHelpersMarkerAcrossTheReadsChunksIsSeen(t *testing.T) {
	const qa = "01a0fbf8-0000-7000-8000-0000000000e3"
	const marker = `"SubAgentActivity"`
	for before := 1; before < len(marker); before++ {
		t.Run(fmt.Sprintf("%d|%d", before, len(marker)-before), func(t *testing.T) {
			g := newRefusalRig(t)
			g.own(t)
			helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), taskComplete(g.now.Add(30*time.Second), cyberWords, CodexCyberPolicy))
			head := `{"timestamp":"2026-10-03T12:00:00.000Z","type":"event_msg","payload":{"type":"item_completed","pad":"`
			mid := `","item":{"type":`
			tail := `,"agent_thread_id":"` + qa + `"}}}` + "\n"
			pad := rolloutReadBuf - before - len(head) - len(mid)
			f, err := os.OpenFile(rolloutFile(t, g.home, codexSID), os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(head + strings.Repeat("x", pad) + mid + marker + tail); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if te, found, err := g.e.m.SessionRefusal(g.s); !found || te.Helper != qa {
				t.Fatalf("SessionRefusal = %+v, %v, %v; want helper %s's refusal, its record's marker split %d|%d",
					te, found, err, qa, before, len(marker)-before)
			}
		})
	}
}

// readCounts are the refusal reads' looks for rollouts and listings of day
// folders so far.
func (e *env) readCounts() (looks, listings int) {
	e.m.refusals.mu.Lock()
	defer e.m.refusals.mu.Unlock()
	return e.m.refusals.globs, e.m.refusals.listings
}

// The T6 fix-2 review's P3-4: a read never looks again for the own thread
// of a session whose agent is gone (closed, parked, lost) once it looked
// for it as such, found or not, nor for a former conversation found; a
// former none was found of only past rolloutListAge. A list a read made
// while the session was live is looked again once it is gone: its rollout
// may have been written since. A live session's own thread none was found
// of is looked for at every read.
func TestAReadLooksForAGoneSessionsThreadsOnce(t *testing.T) {
	const noRollout, former, formerNone = "01a0fbf8-0000-7000-8000-0000000000f1", "01a0fbf8-0000-7000-8000-0000000000f2",
		"01a0fbf8-0000-7000-8000-0000000000f3"
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	at := e.clock.Now().Add(-time.Hour)
	codexRolloutOf(t, home, former, at, codexUserMessage(at.Add(time.Second), "review"))
	mk := func(sid, state string) store.Session {
		s, err := e.st.CreateSession(e.ctx, store.Session{PRID: e.pr.ID, Role: "codex-" + sid[len(sid)-2:], AgentKind: new(KindCodex),
			SessionID: new(sid), State: state, StartedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	read := func(s store.Session) {
		t.Helper()
		if _, found, err := e.m.SessionRefusal(s); found || err != nil {
			t.Fatalf("SessionRefusal = %v, %v; want clear", found, err)
		}
	}
	looked := func(want int, what string) {
		t.Helper()
		before, _ := e.readCounts()
		e.m.refusals.mu.Lock()
		e.m.refusals.globs = 0
		e.m.refusals.mu.Unlock()
		if before != want {
			t.Fatalf("%s: %d looks, want %d", what, before, want)
		}
	}
	for _, state := range []string{store.SessionClosed, store.SessionParked, store.SessionLost} {
		gone := mk(noRollout[:len(noRollout)-2]+state[:2], state)
		read(gone)
		looked(1, state+": the first read")
		e.clock.Add(2 * rolloutListAge)
		read(gone)
		looked(0, state+": a read past rolloutListAge")
	}
	live := mk(noRollout, store.SessionLive)
	read(live)
	read(live)
	looked(2, "a live session's own thread none was found of, twice")
	if err := e.st.TransitionSession(e.ctx, live.ID, []string{store.SessionLive}, store.SessionClosed, nil); err != nil {
		t.Fatal(err)
	}
	live.State = store.SessionClosed
	read(live)
	read(live)
	looked(1, "the session closed: looked for once as gone")
	moved := mk("01a0fbf8-0000-7000-8000-0000000000f4", store.SessionClosed)
	for _, id := range []string{former, formerNone} {
		e.m.keepFormer(e.ctx, moved, id, store.Deref(moved.SessionID))
	}
	read(moved)
	looked(3, "the first read: its own thread and two formers")
	read(moved)
	looked(0, "a read within rolloutListAge")
	e.clock.Add(rolloutListAge)
	read(moved)
	looked(1, "a read past rolloutListAge: the former none was found of")
}
