package factory

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// Master's migrations, which a task's branch takes and a copy's database
// never ran: two of them, the newer one master's db/schema.rb declares.
const (
	masterMigration1 = "20261014090000"
	masterMigration2 = "20261021113000"
	masterSchema     = "2026_10_21_113000"
)

// advanceBase moves origin's master on to the schema of master's two
// migrations and fetches it into the main clone, as the base a task's
// branch starts from.
func (r *copiesRig) advanceBase() {
	r.t.Helper()
	work := filepath.Join(r.root, "work")
	r.write(filepath.Join(work, "db", "migrate", masterMigration1+"_add_credits.rb"), "class AddCredits; end\n")
	r.write(filepath.Join(work, "db", "migrate", masterMigration2+"_add_expiry.rb"), "class AddExpiry; end\n")
	r.write(filepath.Join(work, "db", "schema.rb"), schemaRB(masterSchema))
	r.gitIn(work, "add", "-A")
	r.gitIn(work, "commit", "--quiet", "-m", "master's migrations")
	r.gitIn(work, "push", "--quiet", "origin", "master")
	r.gitIn(r.main, "fetch", "--quiet", "origin")
}

// branchTask is a task of key with a branch of its own, which its first
// claim creates at origin/master.
func (r *copiesRig) branchTask(key string) registry.Task {
	r.t.Helper()
	task := r.task(key)
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, "", func(u *registry.TaskUpdate) {
		u.Set("branch", "zhuravel-"+key)
	}); err != nil {
		r.t.Fatal(err)
	}
	return r.reload(task.ID)
}

// resetEvents are the copy's factory.copy_reset_db events, "<phase>: <text>"
// ("info" for a row with no phase).
func (r *copiesRig) resetEvents(name string) []string {
	r.t.Helper()
	evs, err := r.st.EventsBySubject(r.ctx, "slot:"+name, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		if ev.Kind == kindCopyResetDB {
			out = append(out, cmpPhase(store.Deref(ev.Phase))+": "+ev.Message)
		}
	}
	return out
}

func cmpPhase(p string) string {
	if p == "" {
		return "info"
	}
	return p
}

// A copy whose development database lacks a migration of the code checked
// out, while its newest is one the code has (foreignSchema's check keeps
// such a database), is reloaded once at the claim, the reset naming what
// it lacked; a second claim with the database at the code's versions
// reloads nothing.
func TestClaimReloadsADatabaseThatLacksOneOfTheCodesMigrations(t *testing.T) {
	r := newCopiesRig(t, 1)
	a := r.task("PR-1")
	c := r.claim(a)
	r.release(a)
	dev := "talkable_development__factory1"
	r.advanceBase()
	r.dbs.load(filepath.Join(r.root, "work"), dev, "talkable_test__factory1") // master's schema, less its older migration
	r.dbs.drop(dev, masterMigration1)
	if v := r.dbs.get(dev); v != masterMigration2 {
		t.Fatalf("precondition: %s at %q, want master's newest %s, which the code has", dev, v, masterMigration2)
	}

	r.claim(r.branchTask("PR-2"))
	if resets := r.calls("bin/rails db:schema:load", c.Path); len(resets) != 1 {
		t.Fatalf("reset_db ran %d times, want once for the migration the database lacks", len(resets))
	}
	if !r.dbs.has(dev, masterMigration1) {
		t.Fatalf("%s still lacks %s after the claim", dev, masterMigration1)
	}
	if evs := r.resetEvents(c.Name); !slices.Contains(evs, "info: "+dev+" lacks 1 of the code's migrations (newest "+masterMigration1+"): reset_db") {
		t.Fatalf("reset_db events %q, want the reset naming what the database lacked", evs)
	}

	r.release(r.reload(2))
	r.claim(r.branchTask("PR-3"))
	if resets := r.calls("bin/rails db:schema:load", c.Path); len(resets) != 1 {
		t.Fatalf("reset_db ran %d times, want no second run for a database at the code's versions", len(resets))
	}
}

// The task's own migration, a file of db/migrate above the version
// db/schema.rb declares (not dumped yet: its writer runs it, and its
// migrate dumps the schema), never reloads the copy's databases: not at a
// claim, and not before QA's boot (SchemaBehind lacks nothing).
func TestTheTasksOwnMigrationAboveTheDeclaredVersionTriggersNoReload(t *testing.T) {
	r := newCopiesRig(t, 1)
	task := r.branchTask("PR-1")
	c := r.claim(task)
	r.write(filepath.Join(c.Path, "db", "migrate", "20261028150000_add_own.rb"), "class AddOwn; end\n")
	r.gitIn(c.Path, "add", "db/migrate")
	r.gitIn(c.Path, "commit", "--quiet", "-m", "the task's own migration")

	gap, err := r.c.SchemaBehind(r.ctx, Copy{Name: c.Name})
	if err != nil || gap.Missing != 0 {
		t.Fatalf("SchemaBehind = %+v, %v; want nothing lacking: the task's own migration is not dumped yet", gap, err)
	}
	r.release(task)
	r.claim(r.reload(task.ID))
	if resets := r.calls("bin/rails db:schema:load", c.Path); len(resets) != 0 {
		t.Fatalf("reset_db ran %d times for the task's own migration, want none", len(resets))
	}
	if n := r.dbs.reads(); n < 2 {
		t.Fatalf("%d reads of the database's migrations, want the check at the claim and before QA", n)
	}
}

// QA's reload goes through the copy's guard, under the copy's own lock: your
// console in the copy holds it, and nothing is reloaded; once you leave, it
// runs reset_db with its begin and ok rows and names the copy's databases.
func TestTheCopysReloadBeforeQAGoesThroughItsGuard(t *testing.T) {
	r := newCopiesRig(t, 1)
	task := r.branchTask("PR-1")
	c := r.claim(task)
	r.yourHerdr.pane("w1", "w1:p2", filepath.Join(c.Path, "app"), "", herdr.Process{PID: 77, Name: "ruby", Cmdline: "bin/rails console"})
	why := "factory1's development database lacked 1 of the code's migrations (newest 20261014090000): reset_db before its server starts"
	_, err := r.c.ResetDB(r.ctx, task, c, why)
	if h, ok := slots.AsHold(err); !ok || h.Reason != slots.HoldForegroundProcess {
		t.Fatalf("ResetDB = %v, want the guard's hold for your console", err)
	}
	if resets := r.calls("bin/rails db:schema:load", c.Path); len(resets) != 0 {
		t.Fatalf("reset_db ran %d times under your console", len(resets))
	}
	r.yourHerdr.mu.Lock()
	r.yourHerdr.snap = herdr.Snapshot{}
	r.yourHerdr.mu.Unlock()
	dbs, err := r.c.ResetDB(r.ctx, task, c, why)
	if err != nil || !slices.Equal(dbs, []string{"talkable_development__factory1", "talkable_test__factory1"}) {
		t.Fatalf("ResetDB = %v, %v; want the copy's databases", dbs, err)
	}
	if resets := r.calls("bin/rails db:schema:load", c.Path); len(resets) != 1 || resets[0].Env["WT_BRANCH"] != c.Name {
		t.Fatalf("reset_db ran %+v, want once in the copy with its env", resets)
	}
	evs := r.resetEvents(c.Name)
	if !slices.Contains(evs, "begin: "+why) || !slices.ContainsFunc(evs, func(s string) bool {
		return strings.HasPrefix(s, "ok: reset_db loaded talkable_development__factory1, talkable_test__factory1 in factory1")
	}) {
		t.Fatalf("reset_db events %q, want its begin and ok rows", evs)
	}
}

// A retake's reload of a fix copy has the copy's own owner and guard: the
// fixer's commit on its HEAD, on no remote, does not hold it and stays; the
// PR's fixer at work, you in its pane and your console in the copy each do,
// with nothing reloaded; and no other PR's work reloads a copy it does not
// hold. Once nobody is in it, reset_db runs with its begin and ok rows.
// Mutant: a task's owner and guard, which know no fix work's sessions.
func TestARetakesReloadOfAFixCopyGoesThroughTheFixWorksGuard(t *testing.T) {
	r := newFixRig(t, 1, 2)
	r.pushPR(r.origin, 7, "fix.txt", "v1\n")
	r.pushPR(r.origin, 8, "other.txt", "v1\n")
	w, other := r.prWork("talkable/talkable", 7), r.prWork("talkable/talkable", 8)
	fc := r.claimFix(w)
	cp := Copy{Name: fc.Name, Path: fc.Path, Number: fc.Number}
	mine := r.commit(fc.Path, "fix.txt", "v2\n")
	owner, err := r.c.fixOwnerOf(r.ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.CreateSession(r.ctx, store.Session{PRID: owner.ID, Role: "fx-fixer", State: store.SessionLive, Cwd: new(fc.Path)}); err != nil {
		t.Fatal(err)
	}
	why := fc.Name + "'s server refused to boot with pending migrations: reset_db, then its server starts once more"
	loads := func() int { return len(r.calls("bin/rails db:schema:load", fc.Path)) }
	before := loads()

	if _, err := r.c.ResetFixDB(r.ctx, other, cp, why); err == nil || claimWaitWhat(err) != "" {
		t.Fatalf("ResetFixDB for a PR with no copy = %v, want it refused", err)
	}
	if _, err := r.c.fixOwner(r.ctx, other, fc.Head); err != nil {
		t.Fatal(err)
	}
	refused := func(which string) {
		t.Helper()
		if _, err := r.c.ResetFixDB(r.ctx, other, cp, why); !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), "talkable/talkable#8 does not hold it") {
			t.Fatalf("ResetFixDB for a PR's work with %s = %v, want it refused", which, err)
		}
	}
	refused("no copy")
	if theirs := r.claimFix(other); theirs.Name == fc.Name {
		t.Fatalf("both PRs hold %s", fc.Name)
	}
	refused("a copy of its own")
	for _, you := range []bool{false, true} {
		r.setFixAtWork("fx-fixer", you)
		if _, err := r.c.ResetFixDB(r.ctx, w, cp, why); !errors.Is(err, ErrPaneInCopy) || claimWaitWhat(err) == "" {
			t.Fatalf("ResetFixDB with the fixer at work (you in its pane: %v) = %v, want a wait on it", you, err)
		}
	}
	r.setFixAtWork("", false)
	r.yourHerdr.pane("w1", "w1:p2", filepath.Join(fc.Path, "app"), "", herdr.Process{PID: 77, Name: "ruby", Cmdline: "bin/rails console"})
	if _, err := r.c.ResetFixDB(r.ctx, w, cp, why); !strings.HasPrefix(claimWaitWhat(err), "held: "+slots.HoldForegroundProcess) {
		t.Fatalf("ResetFixDB = %v, want the guard's hold for your console", err)
	}
	if n := loads() - before; n != 0 {
		t.Fatalf("reset_db ran %d times while the copy was held, want none", n)
	}
	r.yourHerdr.mu.Lock()
	r.yourHerdr.snap = herdr.Snapshot{}
	r.yourHerdr.mu.Unlock()

	dbs, err := r.c.ResetFixDB(r.ctx, w, cp, why)
	if err != nil || !slices.Equal(dbs, []string{"talkable_development__" + fc.Name, "talkable_test__" + fc.Name}) {
		t.Fatalf("ResetFixDB = %v, %v; want the copy's databases", dbs, err)
	}
	if n := loads() - before; n != 1 {
		t.Fatalf("reset_db ran %d times, want once", n)
	}
	if got, _ := r.head(fc.Path); got != mine {
		t.Fatalf("%s is at %s after the reload, want the fixer's commit %s still on HEAD", fc.Name, got, mine)
	}
	if evs := r.resetEvents(fc.Name); !slices.Contains(evs, "begin: "+why) || !slices.ContainsFunc(evs, func(s string) bool {
		return strings.HasPrefix(s, "ok: reset_db loaded "+strings.Join(dbs, ", ")+" in "+fc.Name)
	}) {
		t.Fatalf("reset_db events %q, want its begin and ok rows", evs)
	}
}

// A read of the database's migrations that fails fails the claim's step, as
// foreignSchema's does: the next claim reads again.
func TestAFailedReadOfTheMigrationsFailsTheClaim(t *testing.T) {
	r := newCopiesRig(t, 1)
	task := r.branchTask("PR-1")
	r.claim(task)
	r.release(task)
	r.dbs.mu.Lock()
	r.dbs.inErr = errors.New("mysql: connection refused")
	r.dbs.mu.Unlock()
	if _, err := r.c.Claim(r.ctx, r.reload(task.ID)); err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("Claim = %v, want the read's failure", err)
	}
	r.dbs.mu.Lock()
	r.dbs.inErr = nil
	r.dbs.mu.Unlock()
	r.claim(r.reload(task.ID))
}
