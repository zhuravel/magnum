package agents

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// The read of a Codex session's refusals (refusal_read.go): its helpers'
// own helpers to any depth, a helper not written yet hiding none after it,
// and a read that takes only what each rollout gained since the last one.

const cyberWords = "This content was flagged for possible cybersecurity risk."

// appendRollout appends lines to the rollout at path, one JSON line each,
// as Codex appends its events.
func appendRollout(t *testing.T, path string, lines ...map[string]any) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
}

// rolloutFile is the one rollout of thread id under home.
func rolloutFile(t *testing.T, home, id string) string {
	t.Helper()
	p, err := rolloutIn(home, id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// fileSize is the size of the file at path.
func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// refusalRig is a live Codex session of the judge's role, its run and its
// rollouts' home.
type refusalRig struct {
	e    *env
	home string
	s    store.Session
	run  store.Run
	now  time.Time
}

func newRefusalRig(t *testing.T) refusalRig {
	t.Helper()
	e := newEnv(t)
	home := t.TempDir()
	e.m.d.CodexHome = home
	run := e.codexRun(RoleJudge, nil)
	s, err := e.st.SessionByID(e.ctx, *run.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	return refusalRig{e: e, home: home, s: s, run: run, now: e.clock.Now()}
}

// own writes the session's rollout: the run's turn, which started the
// helpers named, each in its turn, and ended clean.
func (g refusalRig) own(t *testing.T, helpers ...string) {
	t.Helper()
	lines := []map[string]any{codexUserMessage(g.now.Add(time.Second), g.run.PromptText)}
	for i, h := range helpers {
		lines = append(lines, subAgentActivity(g.now.Add(time.Duration(10+i)*time.Second), "started", h))
	}
	codexRollout(t, g.home, g.now.Add(-time.Hour), append(lines, taskComplete(g.now.Add(time.Minute), "", ""))...)
}

// end is the turn's end as TurnEnd reads it.
func (g refusalRig) end() (TurnError, bool) { return g.e.m.TurnEnd(g.e.ctx, g.s, g.run) }

// A helper agent's own helpers are read too, to any depth, each against
// its own parent (the T4 fix-2 review's P3-1): a helper's helper whose
// turn Codex refused refuses the session, naming it, as a helper's own
// refusal does, also when another helper messaged it first. One whose
// rollout names another parent holds nothing of the session's, and
// helpers that list each other end the walk.
func TestARefusalOfAHelpersOwnHelperRefusesTheSession(t *testing.T) {
	const (
		qa       = "01a0fbf8-0000-7000-8000-0000000000e1"
		qa2      = "01a0fbf8-0000-7000-8000-0000000000e2" // qa's helper
		qa3      = "01a0fbf8-0000-7000-8000-0000000000e3" // qa2's helper
		stranger = "01a0fbf8-ffff-7000-8000-00000000000f"
	)
	refused := func(t *testing.T, g refusalRig, helper string) {
		t.Helper()
		if te, ok := g.end(); !ok || te.Info != CodexCyberPolicy || te.Helper != helper {
			t.Fatalf("TurnEnd = %+v, %v; want the refusal of helper %s", te, ok, helper)
		}
	}
	clean := func(t *testing.T, g refusalRig) {
		t.Helper()
		if te, ok := g.end(); !ok || te != (TurnError{}) {
			t.Fatalf("TurnEnd = %+v, %v; want the turn's clean end", te, ok)
		}
	}
	t.Run("a helper's helper refused", func(t *testing.T) {
		g := newRefusalRig(t)
		g.own(t, qa)
		helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), subAgentActivity(g.now.Add(20*time.Second), "started", qa2),
			taskComplete(g.now.Add(40*time.Second), "", ""))
		helperRollout(t, g.home, qa2, qa, g.now.Add(20*time.Second), taskComplete(g.now.Add(30*time.Second), cyberWords, CodexCyberPolicy))
		refused(t, g, qa2)
	})
	t.Run("three helpers deep", func(t *testing.T) {
		g := newRefusalRig(t)
		g.own(t, qa)
		helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), subAgentActivity(g.now.Add(20*time.Second), "started", qa2))
		helperRollout(t, g.home, qa2, qa, g.now.Add(20*time.Second), subAgentActivity(g.now.Add(25*time.Second), "interacted", qa3),
			taskComplete(g.now.Add(35*time.Second), "", ""))
		helperRollout(t, g.home, qa3, qa2, g.now.Add(25*time.Second), codexErrorEvent(g.now.Add(30*time.Second), cyberWords,
			map[string]any{CodexCyberPolicy: map[string]any{}}))
		refused(t, g, qa3)
	})
	t.Run("a helper's helper whose rollout names another parent", func(t *testing.T) {
		g := newRefusalRig(t)
		g.own(t, qa)
		helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), subAgentActivity(g.now.Add(20*time.Second), "started", qa2))
		helperRollout(t, g.home, qa2, stranger, g.now.Add(20*time.Second), taskComplete(g.now.Add(30*time.Second), cyberWords, CodexCyberPolicy))
		clean(t, g)
	})
	t.Run("a helper's helper that names the session, not the helper, as its parent", func(t *testing.T) {
		g := newRefusalRig(t)
		g.own(t, qa)
		helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), subAgentActivity(g.now.Add(20*time.Second), "started", qa2))
		helperRollout(t, g.home, qa2, codexSID, g.now.Add(20*time.Second), taskComplete(g.now.Add(30*time.Second), cyberWords, CodexCyberPolicy))
		clean(t, g)
	})
	t.Run("a helper's helper another helper messaged first", func(t *testing.T) {
		g := newRefusalRig(t)
		g.own(t, qa, qa2)
		helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), subAgentActivity(g.now.Add(20*time.Second), "interacted", qa3))
		helperRollout(t, g.home, qa2, codexSID, g.now.Add(11*time.Second), subAgentActivity(g.now.Add(15*time.Second), "started", qa3))
		helperRollout(t, g.home, qa3, qa2, g.now.Add(15*time.Second), taskComplete(g.now.Add(30*time.Second), cyberWords, CodexCyberPolicy))
		refused(t, g, qa3)
	})
	t.Run("helpers that list each other", func(t *testing.T) {
		g := newRefusalRig(t)
		g.own(t, qa)
		helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), subAgentActivity(g.now.Add(20*time.Second), "started", qa2))
		helperRollout(t, g.home, qa2, qa, g.now.Add(20*time.Second), subAgentActivity(g.now.Add(25*time.Second), "interacted", qa),
			taskComplete(g.now.Add(30*time.Second), "", ""))
		clean(t, g)
		helperRollout(t, g.home, qa2, qa, g.now.Add(20*time.Second), subAgentActivity(g.now.Add(25*time.Second), "interacted", qa),
			subAgentActivity(g.now.Add(26*time.Second), "started", qa3))
		helperRollout(t, g.home, qa3, qa2, g.now.Add(26*time.Second), taskComplete(g.now.Add(30*time.Second), cyberWords, CodexCyberPolicy))
		refused(t, g, qa3)
	})
}

// A helper whose rollout Codex has not written yet hides no later
// helper's refusal (the T4 fix-2 review's mutant A2): the read goes on to
// the next helper, and the next read reads the first once its rollout is
// there, however soon (the T6 fix-1 review's P2-1: only an idle read waits
// rolloutListAge for it).
func TestAHelperNotWrittenYetHidesNoLaterHelpersRefusal(t *testing.T) {
	const (
		early = "01a0fbf8-0000-7000-8000-0000000000f1" // its rollout not written yet
		qa    = "01a0fbf8-0000-7000-8000-0000000000f2"
	)
	g := newRefusalRig(t)
	g.own(t, early, qa)
	helperRollout(t, g.home, qa, codexSID, g.now.Add(11*time.Second), taskComplete(g.now.Add(30*time.Second), cyberWords, CodexCyberPolicy))
	if te, ok := g.end(); !ok || te.Info != CodexCyberPolicy || te.Helper != qa {
		t.Fatalf("TurnEnd = %+v, %v; want helper %s's refusal past %s, whose rollout is not there", te, ok, qa, early)
	}
	g = newRefusalRig(t)
	g.own(t, early, qa)
	helperRollout(t, g.home, qa, codexSID, g.now.Add(11*time.Second), taskComplete(g.now.Add(30*time.Second), "", ""))
	if te, ok := g.end(); !ok || te != (TurnError{}) {
		t.Fatalf("TurnEnd = %+v, %v; want the turn's clean end while %s's rollout is not there", te, ok, early)
	}
	helperRollout(t, g.home, early, codexSID, g.now.Add(10*time.Second), taskComplete(g.now.Add(20*time.Second), cyberWords, CodexCyberPolicy))
	if te, ok := g.end(); !ok || te.Info != CodexCyberPolicy || te.Helper != early {
		t.Fatalf("TurnEnd = %+v, %v; want helper %s's refusal once its rollout is written", te, ok, early)
	}
}

// The refusal read is incremental (the T4 fix-2 review's P3-2): a read
// takes only what each rollout gained since the last one (a rollout only
// grows), and finds each rollout once, where a glob of every day folder of
// the Codex home per helper per read cost about a second on a long
// session. A refusal line still half-written at a read is read again once
// whole, before its newline too; a rollout written anew, shorter or with other bytes before where
// the last read stopped, is read again from its start; a rollout that
// moved is found again; a second rollout of the session is read within
// rolloutListAge.
func TestTheRefusalReadTakesOnlyWhatTheRolloutsGained(t *testing.T) {
	const qa = "01a0fbf8-0000-7000-8000-0000000000a9"
	reads := func(g refusalRig) (bytes int64, globs int) {
		g.e.m.refusals.mu.Lock()
		defer g.e.m.refusals.mu.Unlock()
		return g.e.m.refusals.bytes, g.e.m.refusals.globs
	}
	none := func(t *testing.T, g refusalRig) {
		t.Helper()
		if te, found, _ := g.e.m.SessionRefusal(g.s); found {
			t.Fatalf("SessionRefusal = %+v, want none", te)
		}
	}
	refused := func(t *testing.T, g refusalRig, helper string) {
		t.Helper()
		if te, found, _ := g.e.m.SessionRefusal(g.s); !found || te.Info != CodexCyberPolicy || te.Helper != helper {
			t.Fatalf("SessionRefusal = %+v, %v; want the refusal, helper %q", te, found, helper)
		}
	}
	start := func(t *testing.T) (refusalRig, string, string) {
		t.Helper()
		g := newRefusalRig(t)
		g.own(t, qa)
		helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), taskComplete(g.now.Add(20*time.Second), "", ""))
		return g, rolloutFile(t, g.home, codexSID), rolloutFile(t, g.home, qa)
	}

	t.Run("only what the rollouts gained", func(t *testing.T) {
		g, own, helper := start(t)
		none(t, g)
		b, n := reads(g)
		if want := fileSize(t, own) + fileSize(t, helper); b != want || n != 2 {
			t.Fatalf("the first read took %d bytes in %d globs, want %d in 2: both rollouts, each found once", b, n, want)
		}
		none(t, g)
		if b2, n2 := reads(g); b2 != b || n2 != n {
			t.Fatalf("a read of rollouts that gained nothing took %d bytes in %d globs, want none", b2-b, n2-n)
		}
		before := fileSize(t, helper)
		appendRollout(t, helper, codexUserMessage(g.now.Add(2*time.Minute), "go on"), taskComplete(g.now.Add(3*time.Minute), "", ""))
		none(t, g)
		if b3, n3 := reads(g); b3-b != fileSize(t, helper)-before || n3 != n {
			t.Fatalf("a read after the helper gained %d bytes took %d bytes in %d globs, want those bytes alone, no glob",
				fileSize(t, helper)-before, b3-b, n3-n)
		}
		appendRollout(t, helper, taskComplete(g.now.Add(4*time.Minute), cyberWords, CodexCyberPolicy))
		refused(t, g, qa)
	})
	t.Run("a refusal line half-written at a read", func(t *testing.T) {
		g, _, helper := start(t)
		none(t, g)
		line, err := json.Marshal(taskComplete(g.now.Add(time.Minute), cyberWords, CodexCyberPolicy))
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(helper, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		cut := len(line) - 20
		if _, err := f.Write(line[:cut]); err != nil {
			t.Fatal(err)
		}
		none(t, g)
		// Whole, its newline not written yet: read, and read again with it.
		if _, err := f.Write(line[cut:]); err != nil {
			t.Fatal(err)
		}
		refused(t, g, qa)
		if _, err := f.WriteString("\n"); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		refused(t, g, qa)
	})
	t.Run("a rollout written anew", func(t *testing.T) {
		g, _, _ := start(t)
		none(t, g)
		// Longer than the one read, its refusal where that read stopped:
		// the bytes before that point are other ones.
		helperRollout(t, g.home, qa, codexSID, g.now.Add(10*time.Second), taskComplete(g.now.Add(15*time.Second), cyberWords, CodexCyberPolicy),
			taskComplete(g.now.Add(20*time.Second), "", ""))
		refused(t, g, qa)
		g, _, _ = start(t)
		none(t, g)
		codexRollout(t, g.home, g.now.Add(-time.Hour), taskComplete(g.now.Add(time.Minute), cyberWords, CodexCyberPolicy)) // shorter
		refused(t, g, "")
	})
	t.Run("a rollout that moved", func(t *testing.T) {
		g, _, helper := start(t)
		none(t, g)
		dir := filepath.Join(g.home, "sessions", "2026", "01", "01")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		moved := filepath.Join(dir, filepath.Base(helper))
		if err := os.Rename(helper, moved); err != nil {
			t.Fatal(err)
		}
		appendRollout(t, moved, taskComplete(g.now.Add(time.Minute), cyberWords, CodexCyberPolicy))
		refused(t, g, qa)
	})
	t.Run("a second rollout of the session", func(t *testing.T) {
		g, _, _ := start(t)
		none(t, g)
		dir := filepath.Join(g.home, "sessions", "2026", "01", "02")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		second := filepath.Join(dir, "rollout-2026-01-02T10-00-00-"+codexSID+".jsonl")
		if err := os.WriteFile(second, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		appendRollout(t, second, taskComplete(g.now.Add(time.Minute), cyberWords, CodexCyberPolicy))
		g.e.clock.Add(rolloutListAge)
		refused(t, g, "")
	})
	// The T6 review's R2: each read moves the offset past what it read, so
	// a third read after a second growth takes that growth alone.
	t.Run("three reads with growth between", func(t *testing.T) {
		g, _, helper := start(t)
		none(t, g)
		for i := range 2 {
			b, _ := reads(g)
			before := fileSize(t, helper)
			appendRollout(t, helper, codexUserMessage(g.now.Add(time.Duration(2+2*i)*time.Minute), "go on"),
				taskComplete(g.now.Add(time.Duration(3+2*i)*time.Minute), "", ""))
			none(t, g)
			if b2, _ := reads(g); b2-b != fileSize(t, helper)-before {
				t.Fatalf("read %d after the helper gained %d bytes took %d bytes, want those bytes alone", i+2, fileSize(t, helper)-before, b2-b)
			}
		}
		appendRollout(t, helper, taskComplete(g.now.Add(9*time.Minute), cyberWords, CodexCyberPolicy))
		refused(t, g, qa)
	})
}

// The T6 review's P3-7: a helper none was found of is looked for again
// only past rolloutListAge by an observe pass's read of an idle session
// (IdleRefusal), not at each of its passes (a glob of every day folder
// each); every other read looks for it each time (the T6 fix-1 review's
// P2-1: a read before a text, a start, a renewal or a turn's end).
func TestAMissingHelperIsLookedForAgainOnlyPastRolloutListAge(t *testing.T) {
	const a, b, c = "01a0fbf8-0000-7000-8000-0000000000c1", "01a0fbf8-0000-7000-8000-0000000000c2", "01a0fbf8-0000-7000-8000-0000000000c3"
	g := newRefusalRig(t)
	g.own(t, a, b, c) // three helpers, none of them written
	looks := func() int {
		g.e.m.refusals.mu.Lock()
		defer g.e.m.refusals.mu.Unlock()
		return g.e.m.refusals.globs
	}
	idle := func() {
		t.Helper()
		if te, found, _ := g.e.m.IdleRefusal(g.s); found {
			t.Fatalf("IdleRefusal = %+v, want none", te)
		}
	}
	idle()
	if n := looks(); n != 4 {
		t.Fatalf("the first read looked %d times, want 4: the session and its 3 helpers", n)
	}
	for range 3 {
		idle()
	}
	if n := looks(); n != 4 {
		t.Fatalf("three more idle reads within rolloutListAge looked %d more times, want none", n-4)
	}
	if te, found, _ := g.e.m.SessionRefusal(g.s); found {
		t.Fatalf("SessionRefusal = %+v, want none", te)
	}
	if n := looks(); n != 7 {
		t.Fatalf("a read before a text within rolloutListAge looked %d more times, want 3: each helper not found", n-4)
	}
	g.e.clock.Add(rolloutListAge)
	idle()
	if n := looks(); n != 11 {
		t.Fatalf("an idle read past rolloutListAge looked %d more times, want 4: the session and its 3 helpers again", n-7)
	}
}

// An idle read waits for no session's own thread: Codex writes its rollout
// at its first turn, so one not found yet is looked for at the next idle
// read, and its refusal is found then.
func TestAnIdleReadLooksForTheSessionsOwnRolloutEachTime(t *testing.T) {
	g := newRefusalRig(t)
	if te, found, _ := g.e.m.IdleRefusal(g.s); found {
		t.Fatalf("IdleRefusal = %+v, want none: no rollout yet", te)
	}
	codexRollout(t, g.home, g.now.Add(-time.Hour), codexUserMessage(g.now.Add(time.Second), g.run.PromptText),
		taskComplete(g.now.Add(time.Minute), cyberWords, CodexCyberPolicy))
	if te, found, _ := g.e.m.IdleRefusal(g.s); !found || te.Info != CodexCyberPolicy || te.Helper != "" {
		t.Fatalf("IdleRefusal = %+v, %v; want the session's own refusal at the next idle read", te, found)
	}
}

// A read lists the Codex home's day folders once, however many threads it
// looks for (the T6 review's P3-7), and an idle read that looks for none
// lists nothing.
func TestTheRefusalReadListsTheDayFoldersOncePerRead(t *testing.T) {
	const a, b = "01a0fbf8-0000-7000-8000-0000000000d1", "01a0fbf8-0000-7000-8000-0000000000d2"
	g := newRefusalRig(t)
	g.own(t, a, b)
	helperRollout(t, g.home, a, codexSID, g.now.Add(10*time.Second), taskComplete(g.now.Add(20*time.Second), "", ""))
	counts := func() (looks, listings int) {
		g.e.m.refusals.mu.Lock()
		defer g.e.m.refusals.mu.Unlock()
		return g.e.m.refusals.globs, g.e.m.refusals.listings
	}
	if te, found, _ := g.e.m.SessionRefusal(g.s); found {
		t.Fatalf("SessionRefusal = %+v, want none", te)
	}
	if looks, listings := counts(); looks != 3 || listings != 1 {
		t.Fatalf("the first read looked %d times in %d listings of the day folders, want 3 in one", looks, listings)
	}
	if _, found, _ := g.e.m.IdleRefusal(g.s); found {
		t.Fatal("IdleRefusal found a refusal, want none")
	}
	if looks, listings := counts(); looks != 3 || listings != 1 {
		t.Fatalf("an idle read that looked for nothing made %d looks in %d listings, want none", looks-3, listings-1)
	}
	helperRollout(t, g.home, b, codexSID, g.now.Add(11*time.Second), taskComplete(g.now.Add(20*time.Second), cyberWords, CodexCyberPolicy))
	if te, found, _ := g.e.m.SessionRefusal(g.s); !found || te.Helper != b {
		t.Fatalf("SessionRefusal = %+v, %v; want helper %s's refusal, found at once", te, found, b)
	}
	if looks, listings := counts(); looks != 4 || listings != 2 {
		t.Fatalf("a read before a text looked %d more times in %d more listings, want 1 (%s) in one", looks-3, listings-1, b)
	}
}

// The first read of a large rollout streams it (the T6 review's P3-1): it
// holds a line at a time, never the whole rollout, so the read of a 16 MB
// rollout allocates far less than its size.
func TestTheRefusalReadNeverHoldsAWholeRollout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-2026-01-01T10-00-00-"+codexSID+".jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	line := codexUserMessage(time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC), strings.Repeat("x", 2000))
	lines := make([]map[string]any, 8<<10) // about 16 MB
	for i := range lines {
		lines[i] = line
	}
	appendRollout(t, path, lines...)
	size := fileSize(t, path)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	sc := &rolloutScan{}
	n, err := sc.read(path, "")
	runtime.ReadMemStats(&after)
	if err != nil || n != size || sc.off != size {
		t.Fatalf("read = %d, %v, offset %d; want the whole %d bytes read", n, err, sc.off, size)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 2<<20 {
		t.Fatalf("the read of a %d MB rollout allocated %d MB, want under 2 MB", size>>20, got>>20)
	}
}

// A line longer than the streamed read's buffer is read whole, and so are
// the lines after it: a refusal line past a long line is found, and so is
// a long refusal line.
func TestARolloutLineLongerThanTheReadsBufferIsReadWhole(t *testing.T) {
	long := strings.Repeat("x", 200<<10)
	for _, longRefusal := range []bool{false, true} {
		t.Run(map[bool]string{false: "a refusal after a long line", true: "a long refusal line"}[longRefusal], func(t *testing.T) {
			g := newRefusalRig(t)
			g.own(t)
			own := rolloutFile(t, g.home, codexSID)
			appendRollout(t, own, codexUserMessage(g.now.Add(2*time.Minute), long))
			if te, found, _ := g.e.m.SessionRefusal(g.s); found {
				t.Fatalf("SessionRefusal = %+v, want none", te)
			}
			words := cyberWords
			if longRefusal {
				words += " " + long
			}
			appendRollout(t, own, codexUserMessage(g.now.Add(3*time.Minute), long), taskComplete(g.now.Add(4*time.Minute), words, CodexCyberPolicy))
			if te, found, _ := g.e.m.SessionRefusal(g.s); !found || te.Info != CodexCyberPolicy || te.Helper != "" {
				t.Fatalf("SessionRefusal = %+v, %v; want the session's own refusal", te, found)
			}
		})
	}
}
