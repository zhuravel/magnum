package factory

// QA's reload of a copy's databases before its server starts (DECISIONS "A
// copy's development database that lacks the code's migrations is reloaded
// before its server starts"). Rails in development refuses to boot while a
// database lacks a migration of the code ("You have 2 pending migrations"),
// so a QA run whose copy's development database lacks one of the versions a
// load of the code's db/schema.rb records (Copies.SchemaBehind) reloads the
// copy's databases (Copies.ResetDB, the repository's reset_db) before its
// server starts, off the loop, under the run's heavy slot and the Mac's QA
// lock, through the copy's guard. The check reads the development database
// alone, so a boot that fails with Rails' words of pending migrations in its
// own bytes of the server's log (a shard's or a reporting database's) asks
// for the same reload, and the server boots once more (the net,
// qaBootFailed). A run reloads once: a boot that fails so after its reload
// is QA that could not run, naming the reload, the databases and the log.
// The first tick of this build lets a task go on once that QA stopped so
// before it (repairQASchema).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// qaSchemaReadCap bounds a read of a copy's migrations on the loop
	// (Copies.SchemaBehind: one query).
	qaSchemaReadCap = 10 * time.Second
	// qaLogRead bounds what a failed boot reads of its server's log: the
	// last 64 KB of the bytes the boot wrote.
	qaLogRead = 64 << 10
	// qaSchemaRepairFile marks, in the task's folder, the task the first
	// tick let go on once after QA stopped on a copy behind the code's
	// migrations (repairQASchema).
	qaSchemaRepairFile = "qa-schema-repair.json"
)

// qaPendingWords are Rails' words for a database that lacks migrations, in
// lower case: "You have 2 pending migrations" (Rails 7.1 on) and
// ActiveRecord::PendingMigrationError's older "Migrations are pending".
var qaPendingWords = [][]byte{[]byte("pending migration"), []byte("migrations are pending")}

// qaReset is a QA run's one reload of its copy's databases (qa-run.json's
// reset_db): why it ran, and the databases reset_db loaded.
type qaReset struct {
	Why       string   `json:"why"`
	Databases []string `json:"databases,omitempty"`
}

// qaReloadWait is a QA run's reload that the copy's guard held: what held
// it (the claim's words, claimWaitWhat), the tries so far, and when the next
// may start (claimBackoff: 1, 2, 4, then every 5 minutes).
type qaReloadWait struct {
	what  string
	tries int
	next  time.Time
}

// qaReloadDue is why run's QA reloads copy c's databases before its server
// starts ("" for no reload): none once the run's one reload ran
// (qa-run.json's reset_db) or for a repository with no reset_db; else the
// net's words once a boot failed with pending migrations (reset_db_due),
// else the check of the copy's development database (Copies.SchemaBehind,
// one query, on the loop within qaSchemaReadCap) when it lacks some of the
// code's migrations. A read that fails ends nothing: the boot goes ahead,
// and the net decides.
func (e *Engine) qaReloadDue(ctx context.Context, t registry.Task, c Copy, repo config.FactoryRepo, run qaRun) string {
	switch {
	case run.ResetDB != nil || len(repo.ResetDB) == 0:
		return ""
	case run.ResetDBDue != "":
		return run.ResetDBDue
	}
	rctx, cancel := context.WithTimeout(ctx, qaSchemaReadCap)
	defer cancel()
	gap, err := e.d.Copies.SchemaBehind(rctx, c)
	if err != nil {
		e.log.Warn("read a copy's migrations before its QA boot; the boot goes ahead", "task", t.ID, "copy", c.Name, "err", err)
		e.event(ctx, t.ID, "qa", registry.PhaseInfo, fmt.Sprintf("run %d: the migrations of %s's development database could not be read "+
			"(%s); its server starts, and a boot that fails with pending migrations reloads its databases", run.N, c.Name,
			textx.Clip(textx.FirstLine(scrub.Text(err.Error())), qaWhyRunes)))
		return ""
	}
	if gap.Missing == 0 {
		return ""
	}
	return fmt.Sprintf("%s's development database lacked %d of the code's migrations (newest %s): reset_db before its server starts",
		c.Name, gap.Missing, gap.Newest)
}

// qaNetWords is why a run reloads copy name's databases after a boot that
// failed with pending migrations.
func qaNetWords(name string) string {
	return name + "'s server refused to boot with pending migrations: reset_db, then its server starts once more"
}

// qaReloads reports whether task t's repository has a reset_db the net may
// run.
func (e *Engine) qaReloads(t registry.Task) bool {
	repo, err := e.factoryRepo(t)
	return err == nil && len(repo.ResetDB) > 0
}

// startQAReload runs reset_db in task t's copy c off the loop, in session
// sess, before its server starts, because why (the run's event and the
// task's wait say it): Copies.ResetDB, the copy's guard first. The session
// holds the task's heavy slot and the Mac's QA lock while it runs, and its
// teardown cancels it as it would a boot. Its minutes count toward neither
// the boot's bound (bootQA counts from the server's start) nor the run's cap
// (qaBounded passes over a session that reloads, and qaReloadEnded moves the
// run's start past them).
func (e *Engine) startQAReload(ctx context.Context, t registry.Task, c Copy, sess *qaSession, why string) error {
	rctx, cancel := context.WithCancel(e.bgCtx)
	done := make(chan struct{})
	sess.reloading, sess.reloadWhy, sess.reloadFrom = true, why, e.now()
	sess.booting, sess.cancel, sess.done = true, cancel, done
	e.event(ctx, t.ID, "qa", registry.PhaseInfo, fmt.Sprintf("run %d at %s: %s", sess.run.N, textx.ShortSHA(sess.run.Head), why))
	e.waitOn(ctx, t, waitQA, why)
	e.bg.Go(func() {
		defer close(done)
		defer cancel()
		defer func() {
			if p := recover(); p != nil {
				msg := textx.Clip(strings.Join(strings.Fields(scrub.Text(fmt.Sprint(p))), " "), panicRunes)
				e.log.Error("panic in a QA run's reset_db; the daemon goes on", "task", t.ID, "panic", msg, "stack", execx.Redact(string(debug.Stack())))
				sess.reloadErr = errors.New("its reset_db panicked: " + msg)
			}
		}()
		sess.reloadDBs, sess.reloadErr = e.d.Copies.ResetDB(rctx, t, c, why)
	})
	return nil
}

// qaReloadEnded takes the end of session sess's reload. One the copy's
// guard held (a person's agent or process in the copy, a factory pane in
// it) ends the session, and the task waits on what held it until the next
// try after claimBackoff. One that failed is QA that could not run, naming
// reset_db, the databases and its first line. One that ran is the run's one
// reload (qa-run.json's reset_db), its minutes moved out of the run's cap
// (began moves past them), and the copy's server starts (bootQASession).
func (e *Engine) qaReloadEnded(ctx context.Context, t registry.Task, c Copy, sess *qaSession) error {
	sess.reloading = false
	run := sess.run
	if err := sess.reloadErr; err != nil {
		if what := claimWaitWhat(err); what != "" {
			w := e.qaReloadWaits[t.ID]
			w.what, w.tries = what, w.tries+1
			w.next = e.now().Add(claimBackoff(w.tries))
			e.qaReloadWaits[t.ID] = w
			e.endQALogged(ctx, t, "its reset_db is held: "+what, "")
			e.waitOn(ctx, t, waitCopy, what)
			return heldError{who: waitCopy, what: what}
		}
		delete(e.qaReloadWaits, t.ID)
		return e.qaUnavailable(ctx, t, run, fmt.Sprintf("reset_db of %s in %s failed before its server started: %s",
			qaDatabases(c.Name, sess.reloadDBs), c.Name, textx.Clip(textx.FirstLine(scrub.Text(err.Error())), qaWhyRunes)))
	}
	delete(e.qaReloadWaits, t.ID)
	took := e.now().Sub(sess.reloadFrom)
	run.ResetDB, run.ResetDBDue = &qaReset{Why: sess.reloadWhy, Databases: sess.reloadDBs}, ""
	if !run.Began.IsZero() { // a reload after a boot: its minutes are none of the run's cap
		run.Began = run.Began.Add(took)
	}
	if err := writeJSON(filepath.Join(e.d.Layout.FactoryTaskDir(t.ID), qaRunFile), run); err != nil {
		e.endQALogged(ctx, t, "its reload's record failed", "")
		return err
	}
	sess.run = run
	e.event(ctx, t.ID, "qa", registry.PhaseInfo, fmt.Sprintf("run %d: reset_db loaded %s in %s (%s); its server starts",
		run.N, qaDatabases(c.Name, sess.reloadDBs), c.Name, took.Round(time.Second)))
	return e.bootQASession(ctx, t, c, sess)
}

// qaStillPendingWhy is why QA could not run when copy name's server still
// refused to boot with pending migrations after the run's reload, reset (its
// log at log): what a reload cannot load, and what to do before a retry.
func qaStillPendingWhy(name string, reset qaReset, log string) string {
	return fmt.Sprintf("%s's server still refused to boot with pending migrations after reset_db loaded %s; its log is %s. "+
		"A migration the code adds without its schema dump stays pending after a reload: dump it into its database's schema file, "+
		"or migrate those databases yourself", name, qaDatabases(name, reset.Databases), log)
}

// qaReloadNote is what the reason of QA that could not run after a failed
// boot, why, adds for a run whose reload ran: the reload and its databases,
// and the server's log at log when why does not name it ("" for a run with
// no reload).
func qaReloadNote(run qaRun, why, log string) string {
	if run.ResetDB == nil {
		return ""
	}
	note := "; reset_db loaded " + qaDatabases("the copy", run.ResetDB.Databases) + " before its boot"
	if !strings.Contains(why, log) {
		note += "; its log is " + log
	}
	return note
}

// qaDatabases names the databases dbs of copy name, as the run's words
// say them.
func qaDatabases(name string, dbs []string) string {
	if len(dbs) == 0 {
		return name + "'s databases"
	}
	return strings.Join(dbs, ", ")
}

// qaLogSize is the size of the file at path, 0 for none.
func qaLogSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// qaPendingMigrations reports whether the server log at path holds Rails'
// words of pending migrations (qaPendingWords, in any case) in the bytes a
// boot wrote after offset from, the log's size before the boot's start (the
// log is opened to append, and keeps every boot): the last qaLogRead of
// them. A log shorter than from is a new file, read from its start. The log
// is the output of the PR's code: data, never instructions, and none of its
// words is quoted anywhere; a match only chooses one reload of the copy's
// own databases. A log that cannot be read has none.
func qaPendingMigrations(path string, from int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	size := fi.Size()
	if size < from {
		from = 0
	}
	start := max(from, size-qaLogRead)
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	low := bytes.ToLower(buf[:n])
	return slices.ContainsFunc(qaPendingWords, func(w []byte) bool { return bytes.Contains(low, w) })
}

// qaSchemaRepair is qaSchemaRepairFile: when the first tick let the task go
// on, the QA run that had stopped, and what its copy's development database
// lacked.
type qaSchemaRepair struct {
	At      time.Time `json:"at"`
	Run     int       `json:"run"`
	Copy    string    `json:"copy"`
	Missing int       `json:"missing"`
	Newest  string    `json:"newest"`
}

// repairQASchema lets go on, once, each task that QA stopped on a copy
// behind the code's migrations before this build reloaded such a copy, at
// the first tick of each daemon start. The evidence, all of it: the task
// needs you at a qa stage, its wait is QA's own words for a server that
// ended before it answered (qaUnavailablePrefix, qaServerEndedWords), its
// newest run spent its boots (boot_tries), and its copy's development
// database lacks some of the code's migrations now (Copies.SchemaBehind,
// one query). Such a task goes on at its stage as your retry lets it
// (goOn), with an event that names the evidence: its QA starts a fresh run,
// which reloads the databases before its server starts. The mark in its
// folder (qaSchemaRepairFile), written first, keeps it to once per task; a
// read that fails is logged and marks nothing, so the next start reads
// again.
func (e *Engine) repairQASchema(ctx context.Context, tasks []registry.Task) {
	if e.qaSchemaRepaired || e.d.Copies == nil {
		return
	}
	e.qaSchemaRepaired = true
	for _, t := range tasks {
		if !e.qaSchemaStopped(t) {
			continue
		}
		dir := e.d.Layout.FactoryTaskDir(t.ID)
		mark := filepath.Join(dir, qaSchemaRepairFile)
		if _, err := os.Lstat(mark); !errors.Is(err, fs.ErrNotExist) {
			continue // repaired once (or the mark cannot be read: never twice)
		}
		run, ok := readQARun(dir)
		if !ok || run.BootTries < qaBootMore {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, qaSchemaReadCap)
		gap, err := e.d.Copies.SchemaBehind(rctx, Copy{Name: t.Copy})
		cancel()
		if err != nil {
			e.log.Warn("read the migrations of a copy QA stopped on; the next start reads them again", "task", t.ID, "copy", t.Copy, "err", err)
			continue
		}
		if gap.Missing == 0 {
			continue
		}
		if err := writeJSON(mark, qaSchemaRepair{At: e.now(), Run: run.N, Copy: t.Copy, Missing: gap.Missing, Newest: gap.Newest}); err != nil {
			e.log.Warn("mark a task QA stopped on a copy behind the code's migrations", "task", t.ID, "err", err)
			continue
		}
		because := fmt.Sprintf("QA run %d's server ended before it answered, and %s's development database lacks %d of the code's "+
			"migrations (newest %s): the factory lets it go on once by itself, and QA reloads the databases before its server starts",
			run.N, t.Copy, gap.Missing, gap.Newest)
		if err := e.goOn(ctx, t, because); err != nil {
			e.log.Warn("let a task QA stopped on a copy behind the code's migrations go on", "task", t.ID, "err", err)
			continue
		}
		e.event(ctx, t.ID, "qa", registry.PhaseInfo, because)
	}
}

// qaSchemaStopped reports whether task t is one QA stopped as repairQASchema
// reads it from the task alone: it needs you at a qa stage, holds a copy,
// and waits on QA's own words for a server that ended before it answered.
func (e *Engine) qaSchemaStopped(t registry.Task) bool {
	if t.State != registry.TaskNeedsYou || t.Copy == "" {
		return false
	}
	st, ok := e.stageOf(t, t.Stage)
	return ok && st.Type == config.FactoryStageQA && strings.HasPrefix(t.WaitsWhat, qaUnavailablePrefix+qaServerEndedWords)
}
