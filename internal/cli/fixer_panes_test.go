package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// fixerNeeds is the attention a fix loop's end raises on a PR when its
// fixer left a call to you (attention.KindFix).
const fixerNeeds = "fix: 1 finding needs your call: /state/reviews/zhuravel/trial/1/c3c3c3c/claude-fix.md"

// paneAt is a session of role on PR prID in st, in state, its agent's
// status (herdr's, as the observe pass records it) set; a closed one has
// its closed_at.
func paneAt(t *testing.T, st *store.Store, prID int64, role, state string, status herdr.Status) store.Session {
	t.Helper()
	s := store.Session{PRID: prID, Role: role, State: state, AgentKind: new("claude"), AgentStatus: new(string(status)),
		AgentStatusAt: new(time.Now().Add(-20 * time.Minute)), StartedAt: time.Now().Add(-time.Hour)}
	if state == store.SessionClosed {
		s.ClosedAt = new(time.Now().Add(-time.Minute))
	}
	s, err := st.CreateSession(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// setPaneStatus records status as session id's agent status in st.
func setPaneStatus(t *testing.T, st *store.Store, id int64, status herdr.Status) {
	t.Helper()
	if err := st.UpdateSession(context.Background(), id, func(u *store.SessionUpdate) { u.Set("agent_status", string(status)) }); err != nil {
		t.Fatal(err)
	}
}

// boardAt is the board's rows of repo by number, its clock at now.
func boardAt(t *testing.T, d statusDeps, now time.Time, repo string) map[int]tui.PRBoardRow {
	t.Helper()
	prev := inspNow
	inspNow = func() time.Time { return now }
	defer func() { inspNow = prev }()
	rows, err := prsSource(d.Store, d.Config, store.BoardFilter{}, nil, d.Layout)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	by := map[int]tui.PRBoardRow{}
	for _, r := range rows {
		if r.Owner+"/"+r.Repo == repo {
			by[r.Number] = r
		}
	}
	return by
}

// tickAt records at as magnum's daemon's last tick in st.
func tickAt(t *testing.T, st *store.Store, at time.Time) {
	t.Helper()
	if err := st.SetKV(context.Background(), store.KVDaemonLastTick, store.FormatTime(at)); err != nil {
		t.Fatal(err)
	}
}

// needsYou seeds PR n of repo in st needing you for what its fixer left
// (fixerNeeds), as a fix loop's end leaves it.
func needsYou(t *testing.T, st *store.Store, repo string, n int) store.PR {
	t.Helper()
	_, pr := inspSeedPR(t, st, repo, n, store.PRNeedsAttention, func(u *store.PRUpdate) { u.Set("last_error", fixerNeeds) })
	return pr
}

// After a fix loop of magnum's ended needing you, you type into its
// fixer's pane: while that pane works (its open session of the fixer role,
// claude-fix, has agent status working, and magnum's daemon ticked within
// four polls, so the status still holds), the board's fix cell says
// "fixing · claude-fix" and the row keeps its attention (its state, its
// kind and its words with their digest, which d sends; the title's mark),
// with no loop for K to stop; `magnum status`' card says both, the fixer
// at work on your prompt and the attention that still waits. Once the pane
// is idle the cell says attention again and the card drops the line. A loop
// at work keeps its own words, and the card says no prompt of yours then.
func TestTheBoardSaysFixingWhileMagnumsFixerWorksOnYourPrompt(t *testing.T) {
	storetest.Serial(t)
	_, st, d, now := statusFixture(t)
	pr := needsYou(t, st, trialRepo, 1)
	tickAt(t, st, now.Add(-20*time.Second))
	fixer := paneAt(t, st, pr.ID, "claude-fix", store.SessionLive, herdr.StatusWorking)
	paneAt(t, st, pr.ID, store.RoleClaude, store.SessionLive, herdr.StatusIdle)

	r := boardAt(t, d, now, trialRepo)[1]
	if r.Fixing != "fixing · claude-fix" || r.FixLoop || r.State != store.PRNeedsAttention || r.AttentionKind != "fix" ||
		!strings.Contains(r.LastError, "1 finding needs your call") || r.AttentionSum != attentionSum(fixerNeeds) {
		t.Errorf("the row while the fixer works on your prompt: Fixing %q, FixLoop %v, State %q, AttentionKind %q, LastError %q, AttentionSum %q",
			r.Fixing, r.FixLoop, r.State, r.AttentionKind, r.LastError, r.AttentionSum)
	}
	if s := prsStateCell(r, now); !strings.Contains(s, "needs_attention") || !strings.Contains(s, ",fixing") {
		t.Errorf("STATE = %q, want the attention and fixing", s)
	}
	card, js := statusCard(t, d, trialRepo+"#1")
	if !strings.Contains(card, "  fix:       claude-fix works on your prompt; the attention below still waits for you\n") ||
		!strings.Contains(card, "  why:       ") {
		t.Errorf("the card does not say both:\n%s", card)
	}
	if !strings.Contains(js, `"on_your_prompt": "claude-fix"`) {
		t.Errorf("--json lacks on_your_prompt:\n%s", js)
	}

	setPaneStatus(t, st, fixer.ID, herdr.StatusIdle)
	if r := boardAt(t, d, now, trialRepo)[1]; r.Fixing != "" || r.State != store.PRNeedsAttention || r.AttentionKind != "fix" {
		t.Errorf("the row once the pane is idle: Fixing %q, State %q, AttentionKind %q", r.Fixing, r.State, r.AttentionKind)
	}
	if card, _ := statusCard(t, d, trialRepo+"#1"); strings.Contains(card, "works on your prompt") || !strings.Contains(card, "  why:       ") {
		t.Errorf("the card once the pane is idle:\n%s", card)
	}

	setPaneStatus(t, st, fixer.ID, herdr.StatusWorking)
	f := &fixFactory{t: t, st: st, l: d.Layout}
	f.fixRow(pr, engine.FixPhaseFixing, 1)
	if r := boardAt(t, d, now, trialRepo)[1]; r.Fixing != "fixing 1/3 · claude-fix" || !r.FixLoop {
		t.Errorf("a loop at work: Fixing %q, FixLoop %v, want the loop's words", r.Fixing, r.FixLoop)
	}
	if card, _ := statusCard(t, d, trialRepo+"#1"); strings.Contains(card, "works on your prompt") {
		t.Errorf("the card of a loop at work names your prompt:\n%s", card)
	}
	f.fixRow(pr, engine.FixPhaseReviewing, 1)
	if r := boardAt(t, d, now, trialRepo)[1]; r.Fixing != "fixing · claude-fix" || !r.FixLoop {
		t.Errorf("the fixer at work while its loop waits for its re-review: Fixing %q, FixLoop %v", r.Fixing, r.FixLoop)
	}
	if card, _ := statusCard(t, d, trialRepo+"#1"); !strings.Contains(card, "  fix:       cycle 1 of 3 · claude-fix") ||
		!strings.Contains(card, "claude-fix works on your prompt") {
		t.Errorf("the card of a loop in re-review with its fixer at work:\n%s", card)
	}
}

// Only the PR's open session of the fixer's role, its status working and
// still held by a daemon that looks, says "fixing": a status a stopped
// daemon left (its last tick past four polls, or none), a closed, parked
// or lost fixer session, a review role at work on a person's prompt (the
// PR's human_active_at set, which any pane of the PR sets) or the judge at
// work, and a fixer session of another PR each leave the cell as the PR's
// state says (attention), and the card names no prompt of yours.
func TestOnlyTheFixersOpenSessionAtWorkSaysFixing(t *testing.T) {
	storetest.Serial(t)
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, st *store.Store, pr, other store.PR, now time.Time)
	}{
		{"a stopped daemon's last working", func(t *testing.T, st *store.Store, pr, _ store.PR, now time.Time) {
			t.Helper()
			tickAt(t, st, now.Add(-time.Hour))
			paneAt(t, st, pr.ID, "claude-fix", store.SessionLive, herdr.StatusWorking)
		}},
		{"a last tick five polls old", func(t *testing.T, st *store.Store, pr, _ store.PR, now time.Time) {
			t.Helper()
			tickAt(t, st, now.Add(-5*30*time.Second)) // [daemon] poll_interval = "30s"
			paneAt(t, st, pr.ID, "claude-fix", store.SessionLive, herdr.StatusWorking)
		}},
		{"a daemon that never ticked", func(t *testing.T, st *store.Store, pr, _ store.PR, now time.Time) {
			t.Helper()
			paneAt(t, st, pr.ID, "claude-fix", store.SessionLive, herdr.StatusWorking)
		}},
		{"a closed fixer session", func(t *testing.T, st *store.Store, pr, _ store.PR, now time.Time) {
			t.Helper()
			tickAt(t, st, now)
			paneAt(t, st, pr.ID, "claude-fix", store.SessionClosed, herdr.StatusWorking)
		}},
		{"a parked fixer session", func(t *testing.T, st *store.Store, pr, _ store.PR, now time.Time) {
			t.Helper()
			tickAt(t, st, now)
			paneAt(t, st, pr.ID, "claude-fix", store.SessionParked, herdr.StatusWorking)
		}},
		{"a lost fixer session", func(t *testing.T, st *store.Store, pr, _ store.PR, now time.Time) {
			t.Helper()
			tickAt(t, st, now)
			paneAt(t, st, pr.ID, "claude-fix", store.SessionLost, herdr.StatusWorking)
		}},
		{"a reviewer at work on your prompt", func(t *testing.T, st *store.Store, pr, _ store.PR, now time.Time) {
			t.Helper()
			tickAt(t, st, now)
			if err := st.UpdatePR(context.Background(), pr.ID, func(u *store.PRUpdate) { u.Set("human_active_at", now.Add(-time.Minute)) }); err != nil {
				t.Fatal(err)
			}
			paneAt(t, st, pr.ID, store.RoleClaude, store.SessionLive, herdr.StatusWorking)
			paneAt(t, st, pr.ID, "claude-fix", store.SessionLive, herdr.StatusIdle)
		}},
		{"the judge at work", func(t *testing.T, st *store.Store, pr, _ store.PR, now time.Time) {
			t.Helper()
			tickAt(t, st, now)
			paneAt(t, st, pr.ID, store.RoleJudge, store.SessionLive, herdr.StatusWorking)
		}},
		{"the fixer of another PR at work", func(t *testing.T, st *store.Store, _, other store.PR, now time.Time) {
			t.Helper()
			tickAt(t, st, now)
			paneAt(t, st, other.ID, "claude-fix", store.SessionLive, herdr.StatusWorking)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, st, d, now := statusFixture(t)
			pr, other := needsYou(t, st, trialRepo, 1), needsYou(t, st, trialRepo, 2)
			tc.seed(t, st, pr, other, now)
			if r := boardAt(t, d, now, trialRepo)[1]; r.Fixing != "" || r.State != store.PRNeedsAttention || r.AttentionKind != "fix" {
				t.Errorf("Fixing %q, State %q, AttentionKind %q; want the attention alone", r.Fixing, r.State, r.AttentionKind)
			}
			if card, js := statusCard(t, d, trialRepo+"#1"); strings.Contains(card, "works on your prompt") || strings.Contains(js, "on_your_prompt") {
				t.Errorf("the card names your prompt:\n%s", card)
			}
		})
	}
}

// fixerStore is the factory's agents store in layout l (agents.db, magnum's
// schema), made for the test.
func fixerStore(t *testing.T, l paths.Layout) *store.Store {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(l.FactoryAgentsDB()), 0o700); err != nil {
		t.Fatal(err)
	}
	return storetest.OpenFile(t, l.FactoryAgentsDB())
}

// fixerPane is a session of role in the factory's agents store as, on the
// owner row of PR work w (factory-fix/fix, numbered by w's id, as the fix
// claim makes it), in state, its agent's status set.
func fixerPane(t *testing.T, as *store.Store, w registry.PRWork, role, state string, status herdr.Status) store.Session {
	t.Helper()
	ctx := context.Background()
	repo, err := as.UpsertRepo(ctx, store.Repo{NodeID: runtime.FixRowOwner, Owner: runtime.FixRowOwner, Name: runtime.FixRowName,
		WatchOwner: runtime.FixRowOwner, Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	title := w.Repo
	up, err := as.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: runtime.FixNode(w.ID), Number: int(w.ID),
		URL: "https://github.com/" + w.Repo + "/pull/1", HeadSHA: "c3c3c3c3c3c3", Title: &title, GHState: store.GHOpen,
		InitialState: store.PRClaiming, Identity: "fixer-app"})
	if err != nil {
		t.Fatal(err)
	}
	return paneAt(t, as, up.PR.ID, role, state, status)
}

// lookAt records at as the factory's last look (look.json) in layout l.
func lookAt(t *testing.T, l paths.Layout, at time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(l.FactoryLook()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.FactoryLook(), []byte(`{"at":"`+at.UTC().Format(time.RFC3339Nano)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The twin of TestTheBoardSaysFixingWhileMagnumsFixerWorksOnYourPrompt for
// a PR the factory fixes: its loop ended held for you, and you type into
// the factory's fixer pane. The signal is the factory's own agents store
// (its fixer session, fx-fixer, on the owner row of the PR's work), fresh
// while the factory's look (look.json) is within four of its polls: the
// cell says "fixing · fx-fixer", the row keeps the attention the factory
// raised, and the card says both; once the pane is idle, attention again.
// Magnum's own fixer session of the PR, from before the flip, at work says
// nothing: the factory fixes the PR.
func TestTheBoardSaysFixingWhileTheFactorysFixerWorksOnYourPrompt(t *testing.T) {
	storetest.Serial(t)
	_, st, d, now := statusFixture(t)
	withFactoryFixer(t, d.Config)
	f := newFixFactory(t, st, d.Layout)
	pr := needsYou(t, st, trialRepo, 1)
	f.own(pr)
	w := f.work(trialRepo, 1, registry.PRWorkHeld, 1, nil)
	f.file(trialRepo, 1, "loop.json", map[string]any{"work": w.ID, "by": "magnum fix", "ended": "needs_you"})
	as := fixerStore(t, d.Layout)
	fixer := fixerPane(t, as, w, "fx-fixer", store.SessionLive, herdr.StatusWorking)
	tickAt(t, st, now.Add(-time.Hour)) // magnum's daemon stopped: the factory's clock alone holds its fixer's status
	lookAt(t, d.Layout, now.Add(-3*45*time.Second))

	r := boardAt(t, d, now, trialRepo)[1]
	if r.Fixing != "fixing · fx-fixer" || r.FixLoop || r.State != store.PRNeedsAttention || r.AttentionKind != "fix" ||
		r.AttentionSum != attentionSum(fixerNeeds) || r.FixUnread != "" {
		t.Errorf("the row while the factory's fixer works on your prompt: Fixing %q, FixLoop %v, State %q, AttentionKind %q, AttentionSum %q, FixUnread %q",
			r.Fixing, r.FixLoop, r.State, r.AttentionKind, r.AttentionSum, r.FixUnread)
	}
	card, js := statusCard(t, d, trialRepo+"#1")
	if !strings.Contains(card, "  fix:       fx-fixer works on your prompt; the attention below still waits for you\n") ||
		!strings.Contains(card, "  why:       ") {
		t.Errorf("the card does not say both:\n%s", card)
	}
	if !strings.Contains(js, `"on_your_prompt": "fx-fixer"`) || !strings.Contains(js, `"factory": true`) {
		t.Errorf("--json lacks on_your_prompt of the factory's fixer:\n%s", js)
	}

	setPaneStatus(t, as, fixer.ID, herdr.StatusIdle)
	if r := boardAt(t, d, now, trialRepo)[1]; r.Fixing != "" || r.State != store.PRNeedsAttention {
		t.Errorf("the row once the factory's pane is idle: Fixing %q, State %q", r.Fixing, r.State)
	}
	tickAt(t, st, now)
	paneAt(t, st, pr.ID, "claude-fix", store.SessionLive, herdr.StatusWorking) // magnum's, from before the flip
	if r := boardAt(t, d, now, trialRepo)[1]; r.Fixing != "" {
		t.Errorf("magnum's own fixer of a PR the factory fixes says %q", r.Fixing)
	}
	setPaneStatus(t, as, fixer.ID, herdr.StatusWorking)
	f.work(trialRepo, 1, registry.PRWorkLocalReview, 1, nil)
	if r := boardAt(t, d, now, trialRepo)[1]; r.Fixing != "fixing 1/3 · local review" {
		t.Errorf("the factory's loop at work: Fixing %q, want its own words", r.Fixing)
	}
	if card, _ := statusCard(t, d, trialRepo+"#1"); strings.Contains(card, "works on your prompt") {
		t.Errorf("the card of the factory's loop at work names your prompt:\n%s", card)
	}
}

// The factory's side of the signal reads only what it can trust: a status
// the factory left when its look stopped (look.json past four of its
// polls, or none), a closed fixer session, another role's session at work,
// the fixer of another PR's work, a session on a task's row numbered like
// the PR's work, no agents.db (none is made), one that is no database and
// one at another schema, newer or older (never migrated), each leave the
// cell as the factory's loop says, and nothing fails.
func TestTheFactorysFixerSaysFixingOnlyWhenItsStoreReadsAndItsLookHolds(t *testing.T) {
	storetest.Serial(t)
	working := func(t *testing.T, l paths.Layout, w registry.PRWork, role, state string) *store.Store {
		t.Helper()
		as := fixerStore(t, l)
		fixerPane(t, as, w, role, state, herdr.StatusWorking)
		return as
	}
	atSchema := func(t *testing.T, as *store.Store, v func(int) int) func(t *testing.T) {
		t.Helper()
		cur, err := as.SchemaVersion(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want := v(cur)
		if _, err := as.DB().Exec("PRAGMA user_version = " + strconv.Itoa(want)); err != nil {
			t.Fatal(err)
		}
		return func(t *testing.T) {
			t.Helper()
			if got, err := as.SchemaVersion(context.Background()); err != nil || got != want {
				t.Errorf("the factory's agents store is at schema %d (%v), want %d: the board migrated it", got, err, want)
			}
		}
	}
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, l paths.Layout, w, other registry.PRWork, now time.Time) func(t *testing.T)
	}{
		{"the factory's look stopped", func(t *testing.T, l paths.Layout, w, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now.Add(-time.Hour))
			working(t, l, w, "fx-fixer", store.SessionLive)
			return nil
		}},
		{"a last look five of the factory's polls old", func(t *testing.T, l paths.Layout, w, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now.Add(-5*45*time.Second)) // [factory] poll = "45s"
			working(t, l, w, "fx-fixer", store.SessionLive)
			return nil
		}},
		{"the factory never looked", func(t *testing.T, l paths.Layout, w, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			working(t, l, w, "fx-fixer", store.SessionLive)
			return nil
		}},
		{"a closed fixer session", func(t *testing.T, l paths.Layout, w, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now)
			working(t, l, w, "fx-fixer", store.SessionClosed)
			return nil
		}},
		{"another role at work", func(t *testing.T, l paths.Layout, w, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now)
			working(t, l, w, "fx-writer", store.SessionLive)
			return nil
		}},
		{"the fixer of another PR's work", func(t *testing.T, l paths.Layout, _, other registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now)
			working(t, l, other, "fx-fixer", store.SessionLive)
			return nil
		}},
		{"a task's row numbered like the work", func(t *testing.T, l paths.Layout, w, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now)
			as := fixerStore(t, l)
			_, task := inspSeedPR(t, as, "factory/tasks", int(w.ID), store.PRReviewed, nil)
			paneAt(t, as, task.ID, "fx-fixer", store.SessionLive, herdr.StatusWorking)
			return nil
		}},
		{"no agents store", func(t *testing.T, l paths.Layout, _, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now)
			return func(t *testing.T) {
				t.Helper()
				if _, err := os.Stat(l.FactoryAgentsDB()); !os.IsNotExist(err) {
					t.Errorf("the board made the factory's agents store (%v)", err)
				}
			}
		}},
		{"an agents store that is no database", func(t *testing.T, l paths.Layout, _, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now)
			if err := os.MkdirAll(filepath.Dir(l.FactoryAgentsDB()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(l.FactoryAgentsDB(), []byte("not a database"), 0o600); err != nil {
				t.Fatal(err)
			}
			return func(t *testing.T) {
				t.Helper()
				if b, err := os.ReadFile(l.FactoryAgentsDB()); err != nil || string(b) != "not a database" {
					t.Errorf("the board changed the file: %q, %v", b, err)
				}
			}
		}},
		{"an agents store at a newer schema", func(t *testing.T, l paths.Layout, w, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now)
			return atSchema(t, working(t, l, w, "fx-fixer", store.SessionLive), func(cur int) int { return cur + 1 })
		}},
		{"an agents store a schema behind", func(t *testing.T, l paths.Layout, _, _ registry.PRWork, now time.Time) func(t *testing.T) {
			t.Helper()
			lookAt(t, l, now)
			if err := os.MkdirAll(filepath.Dir(l.FactoryAgentsDB()), 0o700); err != nil {
				t.Fatal(err)
			}
			db := olderSchemaAt(t, l.FactoryAgentsDB(), store.LatestSchemaVersion()-1)
			return func(t *testing.T) {
				t.Helper()
				var v int
				if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != store.LatestSchemaVersion()-1 {
					t.Errorf("the factory's agents store is at schema %d (%v), want %d: the board migrated it", v, err, store.LatestSchemaVersion()-1)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, st, d, now := statusFixture(t)
			withFactoryFixer(t, d.Config)
			f := newFixFactory(t, st, d.Layout)
			pr := needsYou(t, st, trialRepo, 1)
			_, otherPR := inspSeedPR(t, st, trialRepo, 2, store.PRReviewed, nil)
			f.own(pr)
			f.own(otherPR)
			w := f.work(trialRepo, 1, registry.PRWorkHeld, 1, nil)
			other := f.work(trialRepo, 2, registry.PRWorkIdle, 0, nil)
			tickAt(t, st, now)
			check := tc.seed(t, d.Layout, w, other, now)
			if r := boardAt(t, d, now, trialRepo)[1]; r.Fixing != "" || r.State != store.PRNeedsAttention || r.FixUnread != "" {
				t.Errorf("Fixing %q, State %q, FixUnread %q; want the attention alone", r.Fixing, r.State, r.FixUnread)
			}
			if card, _ := statusCard(t, d, trialRepo+"#1"); strings.Contains(card, "works on your prompt") {
				t.Errorf("the card names your prompt:\n%s", card)
			}
			if check != nil {
				check(t)
			}
		})
	}
}

// One board refresh reads the fixers' sessions once: magnum's live
// sessions in one read of its registry, and, when the factory fixes a PR
// of the refresh, the factory's agents store opened once, never per row;
// with no PR the factory fixes, that store is never opened.
func TestOneBoardRefreshReadsTheFixersSessionsOnce(t *testing.T) {
	storetest.Serial(t)
	_, st, d, now := statusFixture(t)
	withFactoryFixer(t, d.Config)
	tickAt(t, st, now)
	lookAt(t, d.Layout, now)
	var reads, opens int
	prevRead, prevOpen := readLiveSessions, openFactoryAgents
	readLiveSessions = func(ctx context.Context, s *store.Store) ([]store.Session, error) {
		reads++
		return prevRead(ctx, s)
	}
	openFactoryAgents = func(l paths.Layout) (*store.Store, error) {
		opens++
		return prevOpen(l)
	}
	t.Cleanup(func() { readLiveSessions, openFactoryAgents = prevRead, prevOpen })
	for n := 1; n <= 3; n++ {
		pr := needsYou(t, st, trialRepo, n)
		paneAt(t, st, pr.ID, "claude-fix", store.SessionLive, herdr.StatusWorking)
	}
	if by := boardAt(t, d, now, trialRepo); by[1].Fixing != "fixing · claude-fix" || by[3].Fixing != "fixing · claude-fix" {
		t.Fatalf("the rows: %q, %q", by[1].Fixing, by[3].Fixing)
	}
	if reads != 1 || opens != 0 {
		t.Errorf("a refresh with no PR the factory fixes read magnum's sessions %d times and opened the factory's store %d times, want 1 and 0", reads, opens)
	}

	f := newFixFactory(t, st, d.Layout)
	as := fixerStore(t, d.Layout)
	var works []registry.PRWork
	for n := 4; n <= 6; n++ {
		pr := needsYou(t, st, trialRepo, n)
		f.own(pr)
		works = append(works, f.work(trialRepo, n, registry.PRWorkHeld, 1, nil))
	}
	for _, w := range works {
		fixerPane(t, as, w, "fx-fixer", store.SessionLive, herdr.StatusWorking)
	}
	reads, opens = 0, 0
	by := boardAt(t, d, now, trialRepo)
	var fixing []int
	for n, r := range by {
		if r.Fixing != "" {
			fixing = append(fixing, n)
		}
	}
	slices.Sort(fixing)
	if !slices.Equal(fixing, []int{1, 2, 3, 4, 5, 6}) || by[5].Fixing != "fixing · fx-fixer" {
		t.Errorf("the rows that say fixing: %v (#5: %q)", fixing, by[5].Fixing)
	}
	if reads != 1 || opens != 1 {
		t.Errorf("one refresh read magnum's sessions %d times and opened the factory's store %d times, want once each", reads, opens)
	}
}
