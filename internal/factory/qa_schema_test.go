package factory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/slots"
)

// SchemaBehind answers the gap the test set for the copy (none: it lacks
// nothing), or gapErr.
func (f *fakeCopies) SchemaBehind(_ context.Context, c Copy) (SchemaGap, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gapReads++
	if f.gapErr != nil {
		return SchemaGap{}, f.gapErr
	}
	return f.gaps[c.Name], nil
}

// ResetDB records the reload, runs onReset, and answers the next of
// resetErrs (nil once they run out) with resetDBs; a reload that ran meets
// the check: the copy lacks nothing after it. While resetBlock is set it
// waits for it to close, or ends with its context.
func (f *fakeCopies) ResetDB(ctx context.Context, _ registry.Task, c Copy, why string) ([]string, error) {
	f.mu.Lock()
	f.resets = append(f.resets, c.Name+": "+why)
	block := f.resetBlock
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	var err error
	if len(f.resetErrs) > 0 {
		err, f.resetErrs = f.resetErrs[0], f.resetErrs[1:]
	}
	if err == nil {
		delete(f.gaps, c.Name)
	}
	dbs, on := slices.Clone(f.resetDBs), f.onReset
	f.mu.Unlock()
	if on != nil {
		on(c)
	}
	return dbs, err
}

// ResetFixDB is ResetDB in a fix copy, for PR work w, which it records.
func (f *fakeCopies) ResetFixDB(ctx context.Context, w registry.PRWork, c Copy, why string) ([]string, error) {
	f.mu.Lock()
	f.fix.resets = append(f.fix.resets, w.ID)
	f.mu.Unlock()
	return f.ResetDB(ctx, registry.Task{}, c, why)
}

// reloads are the reloads ResetDB and ResetFixDB ran, "<copy>: <why>".
func (f *fakeCopies) reloads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.resets)
}

// reads is how many times SchemaBehind was asked.
func (f *fakeCopies) reads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gapReads
}

// setGap makes copy name's development database lack n of the code's
// migrations, the newest newest.
func (f *fakeCopies) setGap(name string, n int, newest string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gaps == nil {
		f.gaps = map[string]SchemaGap{}
	}
	f.gaps[name] = SchemaGap{DB: "shop_development__" + name, Missing: n, Newest: newest}
}

// newSchemaQARig is the QA rig whose repository reloads its copies'
// databases with reset_db, as a Rails repository's does.
func newSchemaQARig(t *testing.T) *qaRig {
	t.Helper()
	r := newQARig(t)
	r.cfg.Factory.Repos[0].ResetDB = []string{"bin/rails db:schema:load"}
	return r
}

// The copy's databases as the QA rig's tests name them.
var qaDBs = []string{"shop_development__factory1", "shop_test__factory1", "shop_development_shard_1__factory1"}

// railsPending is what Rails in development writes to the server's log as
// it refuses to boot while a database lacks migrations.
const railsPending = "ActiveRecord::PendingMigrationError: You have 7 pending migrations:\n\n" +
	"20261014090000 AddCreditsToUsers\nRun `bin/rails db:migrate` to update your database then try again.\n"

// appendLog appends text to copy name's server log, as its server writes
// it.
func (h *harness) appendLog(name, text string) {
	h.t.Helper()
	path := serverLogIn(h.layout.Logs(), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		h.t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		h.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		h.t.Fatal(err)
	}
}

// staleDatabases makes each server that starts while the copy's databases
// are stale write Rails' refusal of pending migrations to its log and end
// before it answers. A reload freshens them unless keep is set (a migration
// the code adds without its schema dump stays pending after one).
func (h *harness) staleDatabases(keep bool) *atomic.Bool {
	stale := &atomic.Bool{}
	stale.Store(true)
	h.copies.mu.Lock()
	defer h.copies.mu.Unlock()
	h.copies.resetDBs = qaDBs
	h.copies.onStart = func(c Copy) { // under the fake's lock
		if stale.Load() {
			h.appendLog(c.Name, "=> Booting Puma\n"+railsPending+"Exiting\n")
			h.copies.endAtStart++
		}
	}
	h.copies.onReset = func(Copy) {
		if !keep {
			stale.Store(false)
		}
	}
	return stale
}

// qaEventTexts are the task's qa events' texts.
func (r *qaRig) qaEventTexts(id int64) []string {
	var out []string
	for _, ev := range r.events(id, "qa") {
		out = append(out, ev.Text)
	}
	return out
}

// hasText reports whether one of texts has want in it.
func hasText(texts []string, want string) bool {
	return slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(s, want) })
}

// A copy whose development database lacks some of the code's migrations
// (master's, which the task's branch took) is reloaded before QA starts its
// server: the reload runs first, the run records it, the event and the
// task's wait name it, and the boot goes on to the walk.
func TestACopyBehindTheCodesMigrationsIsReloadedBeforeQAStartsItsServer(t *testing.T) {
	r := newSchemaQARig(t)
	r.copies.setGap("factory1", 3, "20261021113000")
	r.copies.resetDBs = qaDBs
	var order []string
	r.copies.onReset = func(Copy) { order = append(order, "reset_db") }
	r.copies.onStart = func(Copy) { order = append(order, "server") }
	task, _ := r.qaTask("PR-12450")
	r.toWalk(task)
	words := "factory1's development database lacked 3 of the code's migrations (newest 20261021113000): reset_db before its server starts"
	if got := r.copies.reloads(); !slices.Equal(got, []string{"factory1: " + words}) {
		t.Fatalf("reloads %q, want one before the server, saying why", got)
	}
	if !slices.Equal(order, []string{"reset_db", "server"}) {
		t.Fatalf("order %q, want reset_db before the server's start", order)
	}
	if texts := r.qaEventTexts(task.ID); !hasText(texts, "run 1 at ") || !hasText(texts, words) ||
		!hasText(texts, "reset_db loaded "+strings.Join(qaDBs, ", ")+" in factory1") {
		t.Fatalf("qa events %q, want the reload's line and its end", texts)
	}
	run, _ := readQARun(r.layout.FactoryTaskDir(task.ID))
	if run.ResetDB == nil || run.ResetDB.Why != words || !slices.Equal(run.ResetDB.Databases, qaDBs) || run.ResetDBDue != "" {
		t.Fatalf("qa-run.json %+v, want the run's one reload recorded", run)
	}
}

// A database at the code's versions is not reloaded: the check reads it,
// and the server starts.
func TestADatabaseAtTheCodesVersionsIsNotReloadedBeforeQA(t *testing.T) {
	r := newSchemaQARig(t)
	task, _ := r.qaTask("PR-12451")
	r.toWalk(task)
	if got := r.copies.reloads(); len(got) != 0 {
		t.Fatalf("reloads %q, want none for a database at the code's versions", got)
	}
	if n := r.copies.reads(); n != 1 {
		t.Fatalf("the check read the database %d times, want once, before the boot", n)
	}
	if run, _ := readQARun(r.layout.FactoryTaskDir(task.ID)); run.ResetDB != nil {
		t.Fatalf("qa-run.json records a reload %+v", run.ResetDB)
	}
}

// A boot that fails with Rails' words of pending migrations in its log
// reloads the copy's databases once and boots again, and the run goes on:
// here the check's read failed (it ends nothing: the boot went ahead). The
// reload's minutes count toward neither the boot's bound nor the run's cap.
func TestABootThatFailsWithPendingMigrationsReloadsOnceAndBootsAgain(t *testing.T) {
	r := newSchemaQARig(t)
	r.copies.gapErr = fmt.Errorf("the migrations of shop_development__factory1: %w", context.DeadlineExceeded)
	r.staleDatabases(false)
	reset := r.copies.onReset
	r.copies.onReset = func(c Copy) {
		reset(c)
		r.clock.Add(55 * time.Minute) // longer than the run's cap of 50 minutes
	}
	task, _ := r.qaTask("PR-12452")
	r.toWalk(task)
	net := "factory1's server refused to boot with pending migrations: reset_db, then its server starts once more"
	if got := r.copies.reloads(); !slices.Equal(got, []string{"factory1: " + net}) {
		t.Fatalf("reloads %q, want one after the failed boot", got)
	}
	if l := r.copies.log(); len(l.started) != 2 || len(l.browsers) != 1 {
		t.Fatalf("servers started %v, browsers %v; want the failed boot, the one after the reload and the walk's browser", l.started, l.browsers)
	}
	texts := r.qaEventTexts(task.ID)
	if !hasText(texts, "the migrations of factory1's development database could not be read") || !hasText(texts, net) {
		t.Fatalf("qa events %q, want the failed read and the reload named", texts)
	}
	if hasText(texts, "went over its cap") {
		t.Fatalf("qa events %q: the reload's minutes counted toward the cap", texts)
	}
	run, _ := readQARun(r.layout.FactoryTaskDir(task.ID))
	if run.ResetDB == nil || run.ResetDB.Why != net || run.ResetDBDue != "" || run.BootTries != 1 {
		t.Fatalf("qa-run.json %+v, want the net's reload recorded and one boot more", run)
	}
}

// A second failed boot after the reload (a migration the code adds without
// its schema dump stays pending) ends QA unavailable at once: the wait on
// you names the reload, the databases, the server's log and what a reload
// cannot load, and ends in the retry after it; no second reload runs.
func TestASecondFailedBootAfterTheReloadEndsQAUnavailableNamingTheReload(t *testing.T) {
	r := newSchemaQARig(t)
	r.staleDatabases(true)
	task, head := r.qaTask("PR-12453")
	got := r.toYou(task)
	if n := len(r.copies.reloads()); n != 1 {
		t.Fatalf("%d reloads, want one per run", n)
	}
	if l := r.copies.log(); len(l.started) != 2 {
		t.Fatalf("servers started %v, want the boot, and one after the reload", l.started)
	}
	log := serverLogIn(r.layout.Logs(), "factory1")
	for _, want := range []string{
		"factory1's server still refused to boot with pending migrations after reset_db loaded " + strings.Join(qaDBs, ", "),
		"its log is " + log,
		"A migration the code adds without its schema dump stays pending after a reload",
		fmt.Sprintf("; then `magnum factory retry %d`", task.ID),
	} {
		if !strings.Contains(got.WaitsWhat, want) {
			t.Errorf("the task waits %q, want %q in it", got.WaitsWhat, want)
		}
	}
	if res := r.qaResult(task.ID, 1, head); res.Outcome != QAOutcomeUnavailable || !strings.Contains(res.Why, "after reset_db loaded") {
		t.Fatalf("result.json %+v, want unavailable naming the reload", res)
	}
	if strings.Contains(got.WaitsWhat, "PendingMigrationError") || strings.Contains(got.WaitsWhat, "AddCreditsToUsers") {
		t.Fatalf("the task waits %q: the server's log is quoted", got.WaitsWhat)
	}
	r.qaFree(task.ID)
}

// A run reloads once (qaReloadDue): one whose reload ran before its boot,
// and whose boot then failed for another cause (no words of pending
// migrations), boots once more with no second reload, though the check
// still says the copy lacks the code's migrations (a reset_db that exited 0
// and loaded nothing); QA is then unavailable, naming the reload.
func TestARunThatReloadedBootsOnceMoreWithNoSecondReload(t *testing.T) {
	r := newSchemaQARig(t)
	r.copies.setGap("factory1", 3, "20261021113000")
	r.copies.resetDBs = qaDBs
	r.copies.onReset = func(c Copy) { r.copies.setGap(c.Name, 3, "20261021113000") } // it loaded nothing
	r.copies.endAtStart = 2
	task, _ := r.qaTask("PR-12462")
	got := r.toYou(task)
	if rl := r.copies.reloads(); len(rl) != 1 || !strings.Contains(rl[0], "lacked 3 of the code's migrations") {
		t.Fatalf("reloads %q, want the run's one, before its first boot", rl)
	}
	if l := r.copies.log(); len(l.started) != 2 {
		t.Fatalf("servers started %v, want the boot and one more", l.started)
	}
	for _, want := range []string{qaUnavailablePrefix + qaServerEndedWords, "reset_db loaded " + strings.Join(qaDBs, ", ") + " before its boot"} {
		if !strings.Contains(got.WaitsWhat, want) {
			t.Errorf("the task waits %q, want %q in it", got.WaitsWhat, want)
		}
	}
	r.qaFree(task.ID)
}

// The check reads the development database alone: a boot that fails with
// pending migrations while it is at the code's versions (a shard's lacks
// them) reloads once through the log's net, and the run goes on.
func TestABootThatFailsWithPendingMigrationsOfAShardReloadsThroughTheNet(t *testing.T) {
	r := newSchemaQARig(t)
	r.staleDatabases(false)
	task, _ := r.qaTask("PR-12454")
	r.toWalk(task)
	if got := r.copies.reloads(); len(got) != 1 || !strings.Contains(got[0], "refused to boot with pending migrations") {
		t.Fatalf("reloads %q, want the net's one", got)
	}
	if n := r.copies.reads(); n != 1 {
		t.Fatalf("the check read the database %d times, want once, before the first boot", n)
	}
}

// A boot reads only its own bytes of the server's log (the log keeps every
// boot): an earlier boot's pending words reload nothing for a boot that
// failed otherwise, which goes on as before (one boot more, then QA is
// unavailable naming the end).
func TestAnEarlierBootsPendingWordsTriggerNoReload(t *testing.T) {
	r := newSchemaQARig(t)
	r.appendLog("factory1", "=> Booting Puma\n"+railsPending+"Exiting\n") // a boot before this run's
	r.copies.endAtStart = 2
	task, _ := r.qaTask("PR-12455")
	got := r.toYou(task)
	if rl := r.copies.reloads(); len(rl) != 0 {
		t.Fatalf("reloads %q, want none: the words were an earlier boot's", rl)
	}
	if !strings.HasPrefix(got.WaitsWhat, qaUnavailablePrefix+qaServerEndedWords+" /up") {
		t.Fatalf("the task waits %q, want QA unavailable for the server's end", got.WaitsWhat)
	}
}

// The boot's own bytes are those after the log's size before its start, the
// last 64 KB of them, matched in any case on Rails' words, old and new.
func TestTheBootReadsOnlyItsOwnBytesOfTheServerLog(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	before := "=> Booting Puma\nYou have 3 pending migrations:\n"
	noise := strings.Repeat("Started GET \"/up\" for 127.0.0.1\n", qaLogRead/32+64)
	for _, tc := range []struct {
		name, log string
		from      int64
		want      bool
	}{
		{"this boot's words", before + "ActiveRecord::PendingMigrationError", 0, true},
		{"an earlier boot's words", before + "Exiting\n=> Booting Puma\nListening on 3001\n", int64(len(before)), false},
		{"older words, another case", "MIGRATIONS ARE PENDING. To resolve this issue, run: bin/rails db:migrate", 0, true},
		{"beyond the last 64 KB", before + noise, 0, false},
		{"a new log, shorter than the size before", "You have 1 pending migration:\n", 1 << 20, true},
		{"none", "=> Booting Puma\nListening on 3001\n", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := qaPendingMigrations(write(strings.ReplaceAll(tc.name, " ", "-")+".log", tc.log), tc.from); got != tc.want {
				t.Fatalf("qaPendingMigrations = %v, want %v", got, tc.want)
			}
		})
	}
	if qaPendingMigrations(filepath.Join(dir, "none.log"), 0) {
		t.Fatal("a log that does not exist holds the words")
	}
}

// The pre-boot reload goes through the copy's guard: a person's console in
// the copy holds it, the task waits on what holds it with nothing of the run
// held (no server, no lock, no heavy slot), and the reload runs at its next
// try after the claims' backoff.
func TestAPersonInTheCopyHoldsTheReloadBeforeQA(t *testing.T) {
	r := newSchemaQARig(t)
	r.copies.setGap("factory1", 1, "20261014090000")
	r.copies.resetErrs = []error{slots.ErrHold{Reason: slots.HoldForegroundProcess, Detail: "pane yours:w1:p2 runs bin/rails console"}}
	task, _ := r.qaTask("PR-12456")
	r.run(6, func() bool { return len(r.copies.reloads()) == 1 && r.reload(task.ID).WaitsWho == waitCopy })
	got := r.reload(task.ID)
	if got.WaitsWho != waitCopy || got.WaitsWhat != "held: "+slots.HoldForegroundProcess+": pane yours:w1:p2 runs bin/rails console" {
		t.Fatalf("the task waits %q: %q, want the guard's hold", got.WaitsWho, got.WaitsWhat)
	}
	if l := r.copies.log(); len(l.started) != 0 {
		t.Fatalf("servers started %v, want none while the reload is held", l.started)
	}
	r.qaFree(task.ID)
	r.tick() // within the backoff: no try
	r.e.waitBackground()
	if n := len(r.copies.reloads()); n != 1 {
		t.Fatalf("%d reloads within the backoff, want the one held", n)
	}
	r.clock.Add(time.Minute)
	r.toWalk(task)
	if n := len(r.copies.reloads()); n != 2 {
		t.Fatalf("%d reloads, want the held one and the one that ran", n)
	}
}

// stopQAOnServerEnd runs task key's QA as a build before the reload left
// it: its server ends before it answers at both boots, with no words of
// pending migrations in its log, and the task needs you.
func stopQAOnServerEnd(r *qaRig, key string) registry.Task {
	r.t.Helper()
	r.copies.endAtStart = 2
	task, _ := r.qaTask(key)
	got := r.toYou(task)
	if !strings.HasPrefix(got.WaitsWhat, qaUnavailablePrefix+qaServerEndedWords) {
		r.t.Fatalf("the task waits %q, want QA's stop on the server's end", got.WaitsWhat)
	}
	return got
}

// The live repair: a task QA stopped on a server that ended before it
// answered, both boots spent, whose copy's development database lacks the
// code's migrations now, goes on once at the new build's first tick, with an
// event naming the evidence and a mark in its folder; its fresh run reloads
// the databases before the server starts. A second stop is not repaired, on
// a later tick or after a restart.
func TestAQATaskStoppedOnACopyBehindTheCodeGoesOnOnceAtTheFirstTick(t *testing.T) {
	r := newSchemaQARig(t)
	task := stopQAOnServerEnd(r, "PR-12457")
	r.copies.setGap("factory1", 3, "20261021113000")
	r.restartDaemon()
	r.tick()
	r.e.waitBackground()
	got := r.reload(task.ID)
	if got.State == registry.TaskNeedsYou {
		t.Fatalf("the task still needs you: %q", got.WaitsWhat)
	}
	dir := r.layout.FactoryTaskDir(task.ID)
	if _, err := os.Stat(filepath.Join(dir, qaSchemaRepairFile)); err != nil {
		t.Fatalf("no mark of the repair: %v", err)
	}
	if texts := r.qaEventTexts(task.ID); !hasText(texts, "QA run 1's server ended before it answered, and factory1's development "+
		"database lacks 3 of the code's migrations (newest 20261021113000): the factory lets it go on once by itself") {
		t.Fatalf("qa events %q, want the go-on naming its evidence", texts)
	}
	r.toWalk(r.reload(task.ID))
	if got := r.copies.reloads(); len(got) != 1 || !strings.Contains(got[0], "lacked 3 of the code's migrations") {
		t.Fatalf("reloads %q, want the fresh run's one before its server", got)
	}

	// QA stops it again the same way: no second go-on.
	stopAgain := func() {
		t.Helper()
		cur := r.reload(task.ID)
		run, _ := readQARun(dir)
		run.BootTries = qaBootMore
		if err := writeJSON(filepath.Join(dir, qaRunFile), run); err != nil {
			t.Fatal(err)
		}
		r.e.toOperator(r.ctx, cur, qaUnavailableWhat(cur, qaServerEndedWords+" /up (last: connection refused)"), becauseQAUnrun)
		r.copies.setGap("factory1", 3, "20261021113000")
	}
	stopAgain()
	for _, step := range []string{"a later tick", "a restart"} {
		if step == "a restart" {
			r.restartDaemon()
		}
		r.tick()
		r.e.waitBackground()
		if got := r.reload(task.ID); got.State != registry.TaskNeedsYou {
			t.Fatalf("after %s the task is %s, want it still needing you: the repair goes on once per task", step, got.State)
		}
	}
}

// A task QA stopped so whose copy is at the code's versions now stays
// needing you (the database check is the repair's evidence), as does one QA
// stopped for another cause; neither is marked.
func TestAQATaskWhoseCopyIsAtTheCodesVersionsStaysNeedingYou(t *testing.T) {
	r := newSchemaQARig(t)
	task := stopQAOnServerEnd(r, "PR-12458")
	other := r.reload(r.task("PR-12459", registry.TaskActive, "qa").ID)
	if err := r.reg.TransitionTask(r.ctx, other.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("copy", "factory2") }); err != nil {
		t.Fatal(err)
	}
	other = r.reload(other.ID)
	if err := writeJSON(filepath.Join(r.layout.FactoryTaskDir(other.ID), qaRunFile), qaRun{N: 1, BootTries: qaBootMore}); err != nil {
		t.Fatal(err)
	}
	r.e.toOperator(r.ctx, other, qaUnavailableWhat(other, "the copy's server did not answer /up within 5m0s (last: connection refused)"), becauseQAUnrun)
	r.copies.setGap("factory2", 3, "20261021113000")
	reads := r.copies.reads()
	r.restartDaemon()
	r.tick()
	r.e.waitBackground()
	for _, id := range []int64{task.ID, other.ID} {
		if got := r.reload(id); got.State != registry.TaskNeedsYou {
			t.Fatalf("task %d is %s, want it still needing you", id, got.State)
		}
		if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(id), qaSchemaRepairFile)); err == nil {
			t.Fatalf("task %d is marked as repaired", id)
		}
	}
	if n := r.copies.reads() - reads; n != 1 {
		t.Fatalf("the repair read %d copies, want the one QA stopped on the server's end", n)
	}
}

// repairEvent is the go-on the live repair of task id names, once per go-on.
const repairEvent = "the factory lets it go on once by itself"

// repairs counts the go-ons of the live repair among task id's qa events.
func (r *qaRig) repairs(id int64) int {
	n := 0
	for _, s := range r.qaEventTexts(id) {
		if strings.Contains(s, repairEvent) {
			n++
		}
	}
	return n
}

// A read of the copy's migrations that fails at a start's first tick (its
// MySQL not up yet) marks nothing and reads again at the next tick, which
// lets the task go on, once: the repair reads each task it listed until
// it was read once, with no restart.
func TestAFailedFirstReadRepairsTheTaskAtALaterTick(t *testing.T) {
	r := newSchemaQARig(t)
	task := stopQAOnServerEnd(r, "PR-12460")
	r.copies.setGap("factory1", 3, "20261021113000")
	r.copies.mu.Lock()
	r.copies.gapErr = errors.New("dial tcp 127.0.0.1:3306: connect: connection refused")
	r.copies.mu.Unlock()
	reads := r.copies.reads()
	r.restartDaemon()
	r.tick()
	r.e.waitBackground()
	if n := r.copies.reads() - reads; n != 1 {
		t.Fatalf("the first tick read %d copies, want the one QA stopped on", n)
	}
	dir := r.layout.FactoryTaskDir(task.ID)
	if got := r.reload(task.ID); got.State != registry.TaskNeedsYou {
		t.Fatalf("after a failed read the task is %s, want it still needing you", got.State)
	}
	if _, err := os.Stat(filepath.Join(dir, qaSchemaRepairFile)); err == nil {
		t.Fatal("a failed read marked the task as repaired")
	}
	r.copies.mu.Lock()
	r.copies.gapErr = nil
	r.copies.mu.Unlock()
	r.tick()
	r.e.waitBackground()
	if got := r.reload(task.ID); got.State == registry.TaskNeedsYou {
		t.Fatalf("after the read worked the task still needs you: %q", got.WaitsWhat)
	}
	if _, err := os.Stat(filepath.Join(dir, qaSchemaRepairFile)); err != nil {
		t.Fatalf("no mark of the repair: %v", err)
	}
	for range 3 {
		r.tick()
		r.e.waitBackground()
	}
	if n := r.repairs(task.ID); n != 1 {
		t.Fatalf("%d go-ons of the repair, want one", n)
	}
}

// A go-on that fails (the registry did not take it) marks nothing, and a
// later tick lets the task go on, once, and marks it then.
func TestAGoOnThatFailsLeavesNoMarkAndALaterTickGoesOn(t *testing.T) {
	r := newSchemaQARig(t)
	task := stopQAOnServerEnd(r, "PR-12461")
	r.copies.setGap("factory1", 3, "20261021113000")
	r.restartDaemon()
	tasks, err := r.reg.Tasks(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	cut, cancel := context.WithCancel(r.ctx)
	cancel()
	r.e.repairQASchema(cut, tasks) // the first tick's repair, whose go-on the registry refuses: its context ended
	dir := r.layout.FactoryTaskDir(task.ID)
	if got := r.reload(task.ID); got.State != registry.TaskNeedsYou {
		t.Fatalf("after a failed go-on the task is %s, want it still needing you", got.State)
	}
	if _, err := os.Stat(filepath.Join(dir, qaSchemaRepairFile)); err == nil {
		t.Fatal("a go-on that failed marked the task as repaired")
	}
	r.tick()
	r.e.waitBackground()
	if got := r.reload(task.ID); got.State == registry.TaskNeedsYou {
		t.Fatalf("a later tick left the task needing you: %q", got.WaitsWhat)
	}
	if _, err := os.Stat(filepath.Join(dir, qaSchemaRepairFile)); err != nil {
		t.Fatalf("no mark of the repair: %v", err)
	}
	if n := r.repairs(task.ID); n != 1 {
		t.Fatalf("%d go-ons of the repair, want one", n)
	}
}

// A task whose QA run of this build reloaded its copy's databases, then
// stopped on a server that ended before it answered at both boots, is no
// task QA sent to you before this build: after a restart the repair lists
// it not, reads nothing and lets it not go on, so its databases are not
// reloaded a second time (the run's reload met them already).
func TestARunThatReloadedThenStoppedStaysNeedingYouAfterARestart(t *testing.T) {
	r := newSchemaQARig(t)
	r.copies.setGap("factory1", 3, "20261021113000")
	r.copies.resetDBs = qaDBs
	r.copies.onReset = func(c Copy) { r.copies.setGap(c.Name, 3, "20261021113000") } // it loaded nothing
	r.copies.endAtStart = 2
	task, _ := r.qaTask("PR-12463")
	got := r.toYou(task)
	if !strings.HasPrefix(got.WaitsWhat, qaUnavailablePrefix+qaServerEndedWords) {
		t.Fatalf("the task waits %q, want QA's stop on the server's end", got.WaitsWhat)
	}
	if run, _ := readQARun(r.layout.FactoryTaskDir(task.ID)); run.ResetDB == nil {
		t.Fatalf("qa-run.json %+v, want the run's reload in it", run)
	}
	reads := r.copies.reads()
	r.restartDaemon()
	for range 3 {
		r.tick()
		r.e.waitBackground()
	}
	if got := r.reload(task.ID); got.State != registry.TaskNeedsYou {
		t.Fatalf("after a restart the task is %s, want it still needing you: its run reloaded", got.State)
	}
	if n := r.repairs(task.ID); n != 0 {
		t.Fatalf("%d go-ons of the repair, want none", n)
	}
	if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(task.ID), qaSchemaRepairFile)); err == nil {
		t.Fatal("the task is marked as repaired")
	}
	if n := r.copies.reads() - reads; n != 0 {
		t.Fatalf("the repair read %d copies, want none", n)
	}
	if rl := r.copies.reloads(); len(rl) != 1 {
		t.Fatalf("reloads %q, want the run's one alone", rl)
	}
}

// A task the repair listed, whose read failed, and that you let go on is
// dropped from the repair's list once it no longer qualifies: when its next
// QA run sends it to you for another cause (a server that never answers),
// the repair lets it not go on, though its copy reads behind the code's
// migrations by then.
func TestATaskYouLetGoOnDropsOffTheRepairsList(t *testing.T) {
	r := newSchemaQARig(t)
	task := stopQAOnServerEnd(r, "PR-12464")
	r.copies.setGap("factory1", 3, "20261021113000")
	r.copies.mu.Lock()
	r.copies.gapErr = errors.New("dial tcp 127.0.0.1:3306: connect: connection refused")
	r.copies.mu.Unlock()
	r.restartDaemon()
	r.tick()
	r.e.waitBackground()
	if _, listed := r.e.qaSchemaRepairs[task.ID]; !listed {
		t.Fatal("the repair did not list the task QA stopped on the server's end")
	}
	r.setProbe(func(bool, int) (int, error) { return 0, errRefused }) // the next run's server never answers
	if _, err := r.reg.EnqueueRequest(r.ctx, ReqRetry, RetryPayload{TaskID: task.ID, Surface: "cli"}); err != nil {
		t.Fatal(err)
	}
	r.run(2, nil) // your retry, then its QA run's start
	if got := r.reload(task.ID); got.State == registry.TaskNeedsYou {
		t.Fatalf("your retry left the task needing you: %q", got.WaitsWhat)
	}
	got := r.toYou(task)
	if strings.HasPrefix(got.WaitsWhat, qaUnavailablePrefix+qaServerEndedWords) || !strings.Contains(got.WaitsWhat, "did not answer /up") {
		t.Fatalf("the task waits %q, want QA's stop on a server that never answered", got.WaitsWhat)
	}
	r.copies.mu.Lock()
	r.copies.gapErr = nil // MySQL answers now, and the copy reads behind
	r.copies.mu.Unlock()
	for range 3 {
		r.tick()
		r.e.waitBackground()
	}
	if got := r.reload(task.ID); got.State != registry.TaskNeedsYou {
		t.Fatalf("the task is %s, want it still needing you: you let it go on, and it needs you for another cause", got.State)
	}
	if n := r.repairs(task.ID); n != 0 {
		t.Fatalf("%d go-ons of the repair, want none", n)
	}
	if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(task.ID), qaSchemaRepairFile)); err == nil {
		t.Fatal("the task is marked as repaired")
	}
}
