package agents

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
)

// scratchVolume gives e's Manager a review daemon's scratch space whose
// home folder is on one fake disk and vol, a temporary directory, on
// another (the work volume), and returns vol and the slot on it.
func (e *env) scratchVolume() (vol, slot string) {
	e.t.Helper()
	base := e.t.TempDir()
	vol = filepath.Join(base, "Work")
	if err := os.MkdirAll(filepath.Join(vol, "talkable.review1"), 0o700); err != nil {
		e.t.Fatal(err)
	}
	e.newScratch = func() *scratch.Space {
		return scratch.New(scratch.Review, filepath.Join(base, "home")).WithDevice(func(p string) (uint64, error) {
			if p == vol || strings.HasPrefix(p, vol+"/") {
				return 2, nil
			}
			return 1, nil
		})
	}
	e.m.d.Scratch = e.newScratch()
	return vol, filepath.Join(vol, "talkable.review1")
}

// scratchWorkspace lays out the classic workspace in slot.
func (e *env) scratchWorkspace(slot string) Workspace {
	e.t.Helper()
	ws, err := e.m.EnsureWorkspace(e.ctx, e.pr, slot, map[string]string{"WT_BRANCH": "review1", "MAGNUM_PR_URL": e.pr.URL},
		"talkable#11920", e.coreRoles())
	if err != nil {
		e.t.Fatalf("EnsureWorkspace: %v", err)
	}
	return ws
}

// paneEnvs are the env each role's pane was made with, as its session
// records it, once every pane herdr made got a TMPDIR.
func (e *env) paneEnvs(ws Workspace) map[Role]map[string]string {
	e.t.Helper()
	e.h.mu.Lock()
	made := []map[string]string{}
	for _, c := range e.h.creates {
		made = append(made, c.Env)
	}
	for _, s := range e.h.splits {
		made = append(made, s.Opts.Env)
	}
	e.h.mu.Unlock()
	for i, env := range made {
		if env["TMPDIR"] == "" {
			e.t.Fatalf("herdr made pane %d with no TMPDIR: %v", i, env)
		}
	}
	out := map[Role]map[string]string{}
	for _, r := range ws.Roles {
		out[r] = e.session(r).Env
	}
	return out
}

func TestARoundsPanesGetTheirScratchFolderOnTheSlotsVolume(t *testing.T) {
	e := newEnv(t)
	vol, slot := e.scratchVolume()
	ws := e.scratchWorkspace(slot)
	envs := e.paneEnvs(ws)
	root := filepath.Join(vol, scratch.Top, scratch.Review)
	for _, r := range []Role{RoleJudge, RoleClaude, RoleCodexReview} {
		env := envs[r]
		dir := env["TMPDIR"]
		if filepath.Dir(dir) != root || env[scratch.EnvDir] != dir {
			t.Fatalf("%s's pane: TMPDIR %q, %s %q; want its folder in %s", r, dir, scratch.EnvDir, env[scratch.EnvDir], root)
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			t.Fatalf("%s's folder %s was not made: %v", r, dir, err)
		}
		if got := e.session(r).Env[scratch.EnvDir]; got != dir {
			t.Fatalf("%s's session records %q, want %q", r, got, dir)
		}
		_, claude := env["CLAUDE_CODE_TMPDIR"]
		if want := r == RoleClaude; claude != want {
			t.Fatalf("%s's pane: CLAUDE_CODE_TMPDIR set %v, want %v (env %v)", r, claude, want, env)
		}
	}
	if envs[RoleClaude]["CLAUDE_CODE_TMPDIR"] != envs[RoleClaude]["TMPDIR"] {
		t.Fatalf("claude's CLAUDE_CODE_TMPDIR %q is not its folder", envs[RoleClaude]["CLAUDE_CODE_TMPDIR"])
	}
	if envs[RoleJudge]["TMPDIR"] == envs[RoleClaude]["TMPDIR"] {
		t.Fatal("two roles share a folder")
	}
}

// The longest folder the configured slots give fits macOS's own TMPDIR's
// length (scratch.MaxPath), so a Unix socket a tool puts under it stays
// within 104 bytes: every pool slot and clone root on the work volume and
// on the home disk, for every configured role.
func TestTheLongestScratchFolderOfTheConfiguredSlotsFitsTMPDIRsLength(t *testing.T) {
	sp := scratch.New(scratch.Review, "/Users/zhuravel").WithDevice(func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/Volumes/Work") {
			return 2, nil
		}
		return 1, nil
	})
	checkouts := []string{
		"/Volumes/Work/magnum/pools/talkable/talkable.review12",
		"/Volumes/Work/Projects/talkable-talkable__worktrees/pr-12345",
		"/Users/zhuravel/Projects/wordpress__worktrees/pr-98765",
		"/Volumes/Work/magnum/factory/copies/talkable/talkable-copy-9",
	}
	e := newEnv(t)
	longest := ""
	for _, c := range checkouts {
		for _, r := range e.cfg.Roles {
			d, err := sp.Dir(c, r.Name)
			if err != nil {
				t.Fatal(err)
			}
			if len(d) > len(longest) {
				longest = d
			}
		}
	}
	if len(longest) > scratch.MaxPath {
		t.Fatalf("the longest folder, %s, is %d characters, more than %d", longest, len(longest), scratch.MaxPath)
	}
}

func TestTwoRoundsOnOneSlotKeepThePanesAndAResumedSessionsFolder(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	ws := e.scratchWorkspace(slot)
	first := e.paneEnvs(ws)
	e.h.mu.Lock()
	made := len(e.h.creates) + len(e.h.splits)
	e.h.mu.Unlock()
	if err := e.m.TidyScratch(e.ctx, e.pr); err != nil { // round 1 ends
		t.Fatal(err)
	}
	again := e.scratchWorkspace(slot) // round 2
	e.h.mu.Lock()
	remade := len(e.h.creates) + len(e.h.splits)
	e.h.mu.Unlock()
	if remade != made || !maps2Equal(again.Panes, ws.Panes) {
		t.Fatalf("round 2 made %d panes more (%v, then %v): the panes were renewed", remade-made, ws.Panes, again.Panes)
	}
	// The judge's session parks, and round 3 resumes it in a new pane: the
	// same folder, so the resumed conversation's paths still hold.
	if err := e.m.Quit(e.ctx, e.session(RoleJudge)); err != nil {
		t.Fatal(err)
	}
	third := e.scratchWorkspace(slot)
	if got, want := e.session(RoleJudge).Env[scratch.EnvDir], first[RoleJudge]["TMPDIR"]; got != want || third.Panes[RoleJudge] == ws.Panes[RoleJudge] {
		t.Fatalf("the judge's new pane (%s, was %s) names %q, want its folder %q", third.Panes[RoleJudge], ws.Panes[RoleJudge], got, want)
	}
	if _, err := os.Stat(first[RoleJudge]["TMPDIR"]); err != nil {
		t.Fatalf("the resumed judge's folder is not there: %v", err)
	}
}

func maps2Equal(a, b map[Role]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// claudeTree writes a fake Claude Code tree with files into dir, as Claude
// keeps it under CLAUDE_CODE_TMPDIR, and returns its session's scratchpad
// and tasks folders.
func claudeTree(t *testing.T, dir string) (scratchpad, tasks string) {
	t.Helper()
	session := filepath.Join(dir, "claude-501", "-Volumes-Work-talkable-review1", "6f1d2a3b-session")
	scratchpad, tasks = filepath.Join(session, "scratchpad"), filepath.Join(session, "tasks")
	for _, f := range []string{filepath.Join(scratchpad, "own-head", "src", "a.js"), filepath.Join(tasks, "b7.output"), filepath.Join(dir, "own-build", "out.js")} {
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return scratchpad, tasks
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestARoundsEndEmptiesIdlePanesFoldersRemovesRetiredOnesAndLeavesAWorkingOne(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	idle, working, retired := e.session(RoleClaude), e.session(RoleCodexReview), e.session(RoleJudge)
	scratchpad, tasks := claudeTree(t, idle.Env[scratch.EnvDir])
	claudeTree(t, working.Env[scratch.EnvDir])
	claudeTree(t, retired.Env[scratch.EnvDir])
	if err := e.st.UpdateSession(e.ctx, working.ID, func(u *store.SessionUpdate) { u.Set("agent_status", "working") }); err != nil {
		t.Fatal(err)
	}
	// A session parked by a build before the folders (no removal at its
	// retire): its folder is still there at the round's end.
	if err := e.st.TransitionSession(e.ctx, retired.ID, []string{store.SessionStarting, store.SessionLive}, store.SessionParked, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.m.TidyScratch(e.ctx, e.pr); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{scratchpad, tasks} {
		if got := entries(t, d); len(got) != 0 {
			t.Fatalf("the idle pane's %s still holds %v", d, got)
		}
	}
	if got := entries(t, idle.Env[scratch.EnvDir]); !slices.Equal(got, []string{"claude-501"}) {
		t.Fatalf("the idle pane's folder holds %v, want only Claude's emptied tree", got)
	}
	if got := entries(t, working.Env[scratch.EnvDir]); !slices.Equal(got, []string{"claude-501", "own-build"}) {
		t.Fatalf("the working pane's folder holds %v, want it as it was", got)
	}
	if _, err := os.Stat(retired.Env[scratch.EnvDir]); !os.IsNotExist(err) {
		t.Fatalf("the parked session's folder: %v, want it removed", err)
	}
	if evs := e.eventsOf(EventScratchOK); len(evs) != 2 {
		t.Fatalf("%d %s events, want 2 (one empty, one removal)", len(evs), EventScratchOK)
	}
}

func TestARetiredSessionsFolderGoesWithItsRetire(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	for _, r := range []Role{RoleJudge, RoleClaude} {
		if err := e.m.StartAgent(e.ctx, e.pr, e.spec(r), store.Deref(e.session(r).HerdrPaneID), ""); err != nil {
			t.Fatal(err)
		}
	}
	s := e.session(RoleClaude)
	dir := s.Env[scratch.EnvDir]
	claudeTree(t, dir)
	if err := e.m.Quit(e.ctx, s); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the retired session's folder: %v, want it removed", err)
	}
	if e.m.d.Scratch.Held(dir) {
		t.Fatal("the removed folder is still held")
	}
}

// A TMPDIR the operator set in a kind's or a role's env stays the pane's:
// the folder is still made and named by MAGNUM_SCRATCH (which the removal
// reads), and the variables the operator left alone name it.
func TestAnOperatorsTMPDIRInAKindsOrARolesEnvWins(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.setKind("claude", func(k *config.Kind) { k.Env = map[string]string{"TMPDIR": "/Volumes/Fast/claude-tmp"} })
	for i := range e.cfg.Roles {
		if e.cfg.Roles[i].Name == string(RoleCodexReview) {
			e.cfg.Roles[i].Env = map[string]string{"TMPDIR": "/Volumes/Fast/codex-tmp"}
		}
	}
	envs := e.paneEnvs(e.scratchWorkspace(slot))
	for role, want := range map[Role]string{RoleClaude: "/Volumes/Fast/claude-tmp", RoleCodexReview: "/Volumes/Fast/codex-tmp"} {
		env := envs[role]
		dir := env[scratch.EnvDir]
		if env["TMPDIR"] != want || dir == "" || dir == want {
			t.Fatalf("%s's pane: TMPDIR %q, %s %q; want the operator's %q and its own folder", role, env["TMPDIR"], scratch.EnvDir, dir, want)
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			t.Fatalf("%s's folder %s was not made: %v", role, dir, err)
		}
	}
	if got := envs[RoleClaude]["CLAUDE_CODE_TMPDIR"]; got != envs[RoleClaude][scratch.EnvDir] {
		t.Fatalf("claude's CLAUDE_CODE_TMPDIR %q, want its folder %q", got, envs[RoleClaude][scratch.EnvDir])
	}
	if judge := envs[RoleJudge]; judge["TMPDIR"] != judge[scratch.EnvDir] {
		t.Fatalf("the judge's TMPDIR %q, want its folder %q: nothing of the operator's sets it", judge["TMPDIR"], judge[scratch.EnvDir])
	}
}

// A lost session's pane may still run: its folder is its own, so a round's
// end empties it (never removes it) and a sweep keeps it however old.
func TestALostSessionsFolderIsStillItsOwn(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	lost := e.session(RoleClaude)
	dir := lost.Env[scratch.EnvDir]
	scratchpad, _ := claudeTree(t, dir)
	if err := e.st.TransitionSession(e.ctx, lost.ID, []string{store.SessionStarting, store.SessionLive}, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.m.TidyScratch(e.ctx, e.pr); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(scratchpad); err != nil {
		t.Fatalf("the lost session's scratchpad: %v, want its folder emptied, never removed", err)
	}
	now := e.clock.Now()
	if err := os.Chtimes(dir, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.m.d.Scratch = e.newScratch() // a new daemon: nothing held
	if err := e.m.SweepScratch(e.ctx, []string{slot}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(scratchpad); err != nil {
		t.Fatalf("the lost session's folder after the sweep: %v, want it kept", err)
	}
}

// A fresh session of a role in the same checkout has the old one's folder
// (the id is the checkout's and the role's): when the old session, lost,
// retires after the fresh one started, the folder stays under the fresh
// session's process.
func TestARetireKeepsTheFolderAFreshSessionOfTheRoleUses(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	old := e.session(RoleClaude)
	dir := old.Env[scratch.EnvDir]
	if err := e.st.TransitionSession(e.ctx, old.ID, []string{store.SessionStarting, store.SessionLive}, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateSession(e.ctx, store.Session{PRID: e.pr.ID, Role: old.Role, AgentKind: old.AgentKind, Cwd: old.Cwd,
		Env: old.Env, State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
	scratchpad, _ := claudeTree(t, dir) // the fresh session's Claude writes there
	if err := e.m.retireAs(e.ctx, old, store.SessionClosed); err != nil {
		t.Fatal(err)
	}
	if got, err := e.st.SessionByID(e.ctx, old.ID); err != nil || got.State != store.SessionClosed {
		t.Fatalf("the old session: %+v, %v; want it closed", got, err)
	}
	if _, err := os.Stat(scratchpad); err != nil {
		t.Fatalf("the fresh session's folder after the old one's retire: %v, want it kept", err)
	}
}

// The sweep runs off the daemons' loops and stops with the daemon: once its
// context ended (here right after it read the owners) it removes no folder
// more.
func TestASweepWhoseDaemonStopsRemovesNoFolderMore(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	orphan := filepath.Join(filepath.Dir(e.session(RoleClaude).Env[scratch.EnvDir]), "abcdefgh")
	if err := os.MkdirAll(orphan, 0o700); err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	if err := os.Chtimes(orphan, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(e.ctx)
	defer stop()
	e.m.d.Clock = func() time.Time { stop(); return e.clock.Now() } // the daemon stops as the sweep starts its removals
	if err := e.m.SweepScratch(ctx, []string{slot}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("the orphan after a sweep whose daemon stopped: %v, want it kept for the next sweep", err)
	}
}

func TestTheSweepKeepsALiveSessionsOldFolderAndRemovesOnlyOrphansInItsRoot(t *testing.T) {
	e := newEnv(t)
	vol, slot := e.scratchVolume()
	e.scratchWorkspace(slot)
	live := e.session(RoleClaude).Env[scratch.EnvDir]
	root := filepath.Dir(live)
	orphan := filepath.Join(root, "abcdefgh")
	factory := filepath.Join(vol, scratch.Top, scratch.Factory, "abcdefgh")
	oldTmp := filepath.Join(t.TempDir(), "private", "tmp", "claude-501", "-Volumes-Work-talkable-review1", "abcdefgh")
	for _, d := range []string{orphan, factory, filepath.Join(oldTmp, "scratchpad")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A pane of a build before the folders names the system's temp folder.
	old := e.session(RoleCodexReview)
	if err := e.st.UpdateSession(e.ctx, old.ID, func(u *store.SessionUpdate) {
		u.Set("env_json", `{"TMPDIR":"`+filepath.Dir(oldTmp)+`"}`)
	}); err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	for _, d := range []string{live, orphan, factory, oldTmp} {
		if err := os.Chtimes(d, now.Add(-3*time.Hour), now.Add(-3*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	e.m.d.Scratch = e.newScratch() // a new daemon: nothing held
	if err := e.m.SweepScratch(e.ctx, []string{slot}); err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{live, factory, filepath.Join(oldTmp, "scratchpad")} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("%s: %v, want it kept", kept, err)
		}
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("the orphan: %v, want it removed", err)
	}
}

// A refused judge's files outlive its folder: the small text files of the
// session's own folder are copied into the round's reports, and a session
// without a folder of the space gives none.
func TestASessionsScratchFilesAreKeptForTheNextJudge(t *testing.T) {
	e := newEnv(t)
	_, slot := e.scratchVolume()
	e.paneEnvs(e.scratchWorkspace(slot))
	judge := e.session(RoleJudge)
	probe := filepath.Join(judge.Env[scratch.EnvDir], "probe.rb")
	if err := os.WriteFile(probe, []byte("puts 1\npassword: hunter2hunter2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	reports := t.TempDir()
	kept, err := e.m.KeepScratch(e.ctx, judge.ID, time.Time{}, reports, "refused-files")
	if err != nil || !slices.Equal(kept.Files, []string{"probe.rb"}) {
		t.Fatalf("KeepScratch = %+v, %v", kept, err)
	}
	if b, err := os.ReadFile(filepath.Join(reports, "refused-files", "probe.rb")); err != nil || !strings.HasPrefix(string(b), "puts 1\n") || strings.Contains(string(b), "hunter2") {
		t.Errorf("the copy = %q, %v", b, err)
	}
	if _, err := os.Stat(probe); err != nil {
		t.Errorf("the session's own file: %v", err)
	}
	// The judge's session ends and another one takes the folder: its files are
	// that session's.
	if err := e.st.TransitionSession(e.ctx, judge.ID, []string{store.SessionStarting, store.SessionLive}, store.SessionLost, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.CreateSession(e.ctx, store.Session{PRID: e.pr.ID, Role: judge.Role, AgentKind: judge.AgentKind, Cwd: judge.Cwd,
		Env: judge.Env, State: store.SessionLive}); err != nil {
		t.Fatal(err)
	}
	if kept, err := e.m.KeepScratch(e.ctx, judge.ID, time.Time{}, reports, "other"); err != nil || len(kept.Files) != 0 {
		t.Errorf("a folder another session took: %+v, %v", kept, err)
	}
	e.m.d.Scratch = nil
	if kept, err := e.m.KeepScratch(e.ctx, judge.ID, time.Time{}, reports, "other"); err != nil || len(kept.Files) != 0 {
		t.Errorf("without a scratch space: %+v, %v", kept, err)
	}
}
