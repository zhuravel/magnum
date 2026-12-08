package agents

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// The gate's edges the T6 fix-3 review found unpinned (its P3-2 M37, P3-3,
// P3-4 and P3-5).

// failingReader is a gate's reader that cannot read the work's sessions.
func failingReader(context.Context, int64) ([]WorkSession, error) {
	return nil, errors.New("database is locked")
}

// The T6 fix-3 review's M37: a read that cannot tell types nothing into a
// Codex session by any path a text takes besides Submit and Prompt (whose
// session's own read comes first): a note (Tell), a note to a run that
// ended (Retell) and a command of magnum's (/compact).
func TestAnUnknownReadTypesNothingByAnyPathOfAText(t *testing.T) {
	for _, path := range []string{"tell", "retell", "compact"} {
		t.Run(path, func(t *testing.T) {
			e, _ := cleanJudge(t)
			run := e.lastRun()
			for range CompletionIdleTicks + 1 { // idle ticks end the run
				if run.State == store.RunEnded {
					break
				}
				e.clock.Add(CompletionGap + time.Second)
				e.observe()
				run = e.lastRun()
			}
			e.m.d.Refusals = failingReader
			before := e.typedCounts()
			var err error
			switch path {
			case "tell":
				err = e.m.Tell(e.ctx, run, "Time is up.")
			case "retell":
				if run.State != store.RunEnded {
					t.Fatalf("run %s is %s, want ended", run.ID, run.State)
				}
				err = e.m.Retell(e.ctx, run, "Write the report again.")
			case "compact":
				err = e.m.Compact(e.ctx, e.session(RoleJudge))
			}
			if !errors.Is(err, ErrRefusalUnknown) {
				t.Fatalf("err = %v, want ErrRefusalUnknown", err)
			}
			if got := e.typedCounts(); got != before {
				t.Fatalf("typed %+v after %+v, want nothing", got, before)
			}
		})
	}
}

// The T6 fix-3 review's P3-3: a text whose caller holds a copy of the
// session's row older than a move of its conversation reads the
// conversation the registry's row names now, not only the copy's: a
// refusal in the new conversation types nothing.
func TestATextReadsTheConversationTheRowNamesNotTheCallersOldCopy(t *testing.T) {
	e, _ := cleanJudge(t)
	stale := e.session(RoleJudge)
	home := e.m.d.CodexHome
	now := e.clock.Now()
	e.m.takeConversation(e.ctx, stale, codexSID, movedID)
	if got := store.Deref(e.session(RoleJudge).SessionID); got != movedID {
		t.Fatalf("session id = %s, want the move to %s", got, movedID)
	}
	codexRolloutOf(t, home, movedID, now, codexUserMessage(now.Add(time.Second), "hello"),
		taskComplete(now.Add(time.Minute), cyberWords, CodexCyberPolicy))
	before := e.typedCounts()
	err := e.m.Compact(e.ctx, stale)
	if r, ok := errors.AsType[*RefusedError](err); !ok || r.Session != stale.ID {
		t.Fatalf("Compact with the old copy = %v, want the new conversation's refusal", err)
	}
	if got := e.typedCounts(); got != before {
		t.Fatalf("typed %+v after %+v, want nothing", got, before)
	}
}

// The T6 fix-4 review's P3-4: the same for a session the operator's clear
// marks (it started before `magnum codex-flag clear`): the registry's row
// of the session typed into is read whatever its clear mark, so a text
// with an old copy of the row never types into a conversation that holds
// a refusal.
func TestATextReadsTheConversationTheRowNamesWhenTheClearMarksTheRow(t *testing.T) {
	e, _ := cleanJudge(t)
	stale := e.session(RoleJudge)
	home := e.m.d.CodexHome
	now := e.clock.Now()
	e.m.takeConversation(e.ctx, stale, codexSID, movedID)
	codexRolloutOf(t, home, movedID, now, codexUserMessage(now.Add(time.Second), "hello"),
		taskComplete(now.Add(time.Minute), cyberWords, CodexCyberPolicy))
	st := e.m.d.Store
	e.m.d.Refusals = func(ctx context.Context, prID int64) ([]WorkSession, error) {
		ws, err := RegistrySessions(ctx, st, "", prID)
		for i := range ws {
			ws[i].Cleared = true // started before the PR's last clear by hand
		}
		return ws, err
	}
	before := e.typedCounts()
	err := e.m.Compact(e.ctx, stale)
	if r, ok := errors.AsType[*RefusedError](err); !ok || r.Session != stale.ID {
		t.Fatalf("Compact with the old copy of a cleared session = %v, want the new conversation's refusal", err)
	}
	if got := e.typedCounts(); got != before {
		t.Fatalf("typed %+v after %+v, want nothing", got, before)
	}
}

// The T6 fix-3 review's P3-4: a read whose context a push or a stop ended
// is the context's error, never a read that cannot tell (whose words send
// the operator to `magnum factory codex-never`).
func TestAReadWhoseContextEndedIsTheContextsError(t *testing.T) {
	ended := map[string]func(context.Context) (context.Context, context.CancelFunc){
		"cancelled": context.WithCancel,
		"expired": func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Unix(1, 0))
		},
	}
	for name, end := range ended {
		for _, path := range []string{"workrefusal", "compact", "readwork"} {
			t.Run(name+"/"+path, func(t *testing.T) {
				e, _ := cleanJudge(t)
				ctx, cancel := end(e.ctx)
				cancel()
				want := ctx.Err()
				before := e.typedCounts()
				var err error
				switch path {
				case "workrefusal":
					err = e.m.WorkRefusal(ctx, e.pr.ID)
				case "compact":
					err = e.m.Compact(ctx, e.session(RoleJudge))
				case "readwork":
					err = e.m.ReadWork(ctx, []WorkSession{{Session: e.session(RoleJudge)}})
				}
				if !errors.Is(err, want) || errors.Is(err, ErrRefusalUnknown) {
					t.Fatalf("err = %v, want %v and not ErrRefusalUnknown", err, want)
				}
				if got := e.typedCounts(); got != before {
					t.Fatalf("typed %+v after %+v, want nothing", got, before)
				}
			})
		}
	}
}

// The T6 fix-3 review's P3-5: a row of another registry that records no
// agent kind, of a role this Manager does not configure, is read as a
// Codex session when its conversation has a rollout id's form, whatever
// the Manager's roles say; one whose conversation has none holds no Codex
// conversation.
func TestAForeignRowWithNoKindIsReadByItsConversation(t *testing.T) {
	const theirs = "01a0fbf8-0000-7000-8000-0000000000f7"
	e, _ := cleanJudge(t)
	home := e.m.d.CodexHome
	at := e.clock.Now().Add(-time.Hour)
	codexRolloutOf(t, home, theirs, at, codexUserMessage(at.Add(time.Second), "plan"),
		taskComplete(at.Add(time.Minute), cyberWords, CodexCyberPolicy))
	foreign := func(sid string) []WorkSession {
		return []WorkSession{{Registry: "the factory's agents store", Session: store.Session{ID: 7, PRID: 3, Role: "fx-plan",
			AgentName: new("factory-7-plan"), SessionID: new(sid), State: store.SessionClosed, StartedAt: at}}}
	}
	err := e.m.ReadWork(e.ctx, foreign(theirs))
	if r, ok := errors.AsType[*RefusedError](err); !ok || r.Registry != "the factory's agents store" {
		t.Fatalf("a foreign row with no kind on a rollout id: %v, want its refusal", err)
	}
	if err := e.m.ReadWork(e.ctx, foreign("not a rollout id")); err != nil {
		t.Fatalf("a foreign row with no kind and no rollout id: %v, want none (no Codex conversation)", err)
	}
	// An id another agent could name its conversation by, which a Codex
	// home's file names could hold too, but not of a rollout id's form.
	const other = "claude-session-7"
	codexRolloutOf(t, home, other, at, codexUserMessage(at.Add(time.Second), "plan"),
		taskComplete(at.Add(time.Minute), cyberWords, CodexCyberPolicy))
	if err := e.m.ReadWork(e.ctx, foreign(other)); err != nil {
		t.Fatalf("a foreign row with no kind on %q: %v, want none (no Codex conversation)", other, err)
	}
}

// The T6 fix-5 review's P3-1: a refusal the gate finds in a session that is
// not one of the work's own rows names where it is, so the flag it writes
// can say so: a session of a PR a stack links to the work names that PR
// (Linked, Where: "of talkable/talkable#7, which a stack links to it"), one
// of another registry its registry and session, and one of the work's own
// rows in the Manager's registry nothing more.
func TestARefusalInASessionOfTheLinkedWorkNamesWhereItIs(t *testing.T) {
	const sid = "01a0fbf8-0000-7000-8000-0000000000f8"
	e, _ := cleanJudge(t)
	home := e.m.d.CodexHome
	at := e.clock.Now().Add(-time.Hour)
	codexRolloutOf(t, home, sid, at, codexUserMessage(at.Add(time.Second), "judge"),
		taskComplete(at.Add(time.Minute), cyberWords, CodexCyberPolicy))
	row := store.Session{ID: 12, PRID: 7, Role: "codex-judge", AgentKind: new(KindCodex), AgentName: new("talkable-7-codex-judge"),
		SessionID: new(sid), State: store.SessionClosed, StartedAt: at}
	for _, c := range []struct {
		name            string
		w               WorkSession
		where, inError  string
		own             bool
		linked, regName string
	}{
		{name: "a session of a PR a stack links to the work",
			w:     WorkSession{Session: row, Registry: "magnum's registry", Linked: "talkable/talkable#7"},
			where: "of talkable/talkable#7, which a stack links to it", linked: "talkable/talkable#7", regName: "magnum's registry",
			inError: "codex-judge of talkable/talkable#7, which a stack links to the work: Codex refused content in the session (session 12 in magnum's registry)"},
		{name: "a session of another registry", w: WorkSession{Session: row, Registry: "the factory's agents store"},
			where: "(session 12 in the factory's agents store)", regName: "the factory's agents store",
			inError: "codex-judge: Codex refused content in the session (session 12 in the factory's agents store)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := e.m.ReadWork(e.ctx, []WorkSession{c.w})
			r, ok := errors.AsType[*RefusedError](err)
			if !ok || r.Own() != c.own || r.Linked != c.linked || r.Registry != c.regName || r.Session != 12 {
				t.Fatalf("ReadWork = %v (%+v), want the refusal of session 12, linked %q, in %q", err, r, c.linked, c.regName)
			}
			if got := r.Where(); got != c.where {
				t.Fatalf("Where() = %q, want %q", got, c.where)
			}
			if !strings.Contains(err.Error(), c.inError) {
				t.Fatalf("err %q, want it to say %q", err, c.inError)
			}
		})
	}
	if where := (&RefusedError{Session: 3, Role: "codex-judge"}).Where(); where != "" {
		t.Fatalf("the work's own row: Where() = %q, want none", where)
	}
}

// The T6 fix-3 review's P3-6: the gate reads every work of a Manager into
// one state, so its cap drops the state used least lately, never all of
// it: the rollouts a read took just before the cap filled keep how far it
// got, and are not read again from their first byte; the oldest go.
func TestTheRefusalReadsCapDropsTheOldestStateOnly(t *testing.T) {
	e := newEnv(t)
	r := &e.m.refusals
	recent := r.scan("rollout-recent.jsonl", "")
	recent.off = 4096
	for i := range refusalKeep {
		r.scan(fmt.Sprintf("rollout-%d.jsonl", i), "")
		if i == refusalKeep/2 {
			r.scan("rollout-recent.jsonl", "") // read again: used lately
		}
	}
	if got := r.scan("rollout-recent.jsonl", ""); got != recent || got.off != 4096 {
		t.Fatalf("the recent rollout's state %p (off %d), want %p kept (off 4096)", got, got.off, recent)
	}
	r.mu.Lock()
	n := r.scans.len()
	_, oldest := r.scans.get(scanKey("rollout-0.jsonl", ""))
	r.mu.Unlock()
	if n > refusalKeep || n < refusalKeep/2 || oldest {
		t.Fatalf("%d rollouts kept (the oldest kept: %v), want at most %d, the oldest dropped", n, oldest, refusalKeep)
	}
	e.m.keptFormers(1, []string{movedID}, true)
	for i := range refusalKeep + 1 {
		e.m.keptFormers(int64(i+2), nil, true)
		if i == refusalKeep/2 {
			e.m.keptFormers(1, []string{movedID}, true)
		}
	}
	r.mu.Lock()
	formers, kept := r.formers.get(1)
	r.mu.Unlock()
	if !kept || len(formers) != 1 {
		t.Fatalf("the recent session's formers %v (kept %v), want them kept", formers, kept)
	}
}
