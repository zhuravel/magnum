package factory

// A retake's reload of its fix copy's databases before the copy's server
// starts (DECISIONS "A retake reloads its fix copy's databases that lack the
// code's migrations"): QA's own (qa_schema.go), for the walk of a retake
// (retake.go). A walk whose copy's development database lacks the code's
// migrations (bootReloadDue) reloads the copy's databases first
// (Copies.ResetFixDB), off the loop, in a session of its own that holds the
// machine's QA lock and a heavy slot as a boot's does; a boot that Rails
// refused for pending migrations, which the check cannot see in a shard or
// a reporting database, asks for the same reload (the net). A pass reloads
// once, and its boots count from that reload. A server that still refuses
// after it fails the retake at once: every later pass would load the same
// schema files. The reload is due in the record (retake.json's
// reset_db_due) from before it starts until it ran, so one a daemon stop
// cut runs again. One that the copy's guard held is due no more: after the
// wait the walk looks at its copy again.

import (
	"context"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// retakeReload is the reload a retake's session runs: why, since when, and,
// once the session's done closed, the databases reset_db loaded and its
// error.
type retakeReload struct {
	why  string
	from time.Time
	dbs  []string
	err  error
}

// retakeReloadDue is why PR work w's walk reloads fix copy c's databases
// before its server starts ("" for no reload: bootReloadDue). A read that
// fails is an event.
func (e *Engine) retakeReloadDue(ctx context.Context, w registry.PRWork, rec *retakeRecord, c Copy) string {
	repo, _ := e.cfg.FactoryRepo(w.Repo) // startRetakeSession fails a retake with none first
	why, err := e.bootReloadDue(ctx, c, repo, rec.ResetDB, rec.ResetDBDue)
	if err != nil {
		e.log.Warn("fix lane: read a fix copy's migrations before its retake's boot; the boot goes ahead", "work", w.ID, "copy", c.Name, "err", err)
		e.retakeNote(ctx, w, registry.PhaseInfo, qaUnreadWords(c.Name, err))
	}
	return why
}

// startRetakeReload runs reset_db in the fix copy of session sess off the
// loop (Copies.ResetFixDB: PR work w's owner row and the copy's guard),
// because why, recorded as due and said first. The session's end cancels it
// as it would a boot. Its minutes count toward neither the boot's bound,
// which starts with the server, nor the walk's cap, which starts with the
// browser.
func (e *Engine) startRetakeReload(ctx context.Context, w registry.PRWork, rec *retakeRecord, sess *retakeSession, why string) {
	if rec.ResetDBDue != why {
		rec.ResetDBDue = why
		e.saveRetake(w, rec)
		e.retakeNote(ctx, w, registry.PhaseInfo, why)
	}
	rctx, cancel := context.WithCancel(e.bgCtx)
	c, reload := sess.server, &retakeReload{why: why, from: e.now()}
	sess.reload, sess.cancel = reload, cancel
	e.bg.Go(func() {
		defer close(sess.done)
		defer cancel()
		reload.dbs, reload.err = e.bootReload(c.Name, func() ([]string, error) { return e.d.Copies.ResetFixDB(rctx, w, c, why) })
	})
}

// retakeReloadEnded takes the end of session sess's reload. One the copy's
// guard held (a person's agent or process in the copy, a factory pane in it)
// is a wait of the walk (retakeHeld). One that failed fails the
// pass, naming reset_db, the databases and its first line. One that ran is
// the pass's one reload: the pass's boots count from it, so the boot after
// it is never one too many, and the copy's server starts in a session of
// its own.
func (e *Engine) retakeReloadEnded(ctx context.Context, w registry.PRWork, rec *retakeRecord, sess *retakeSession) {
	name, reload := sess.server.Name, sess.reload
	if what := claimWaitWhat(reload.err); what != "" {
		e.retakeHeld(ctx, w, rec, heldError{who: waitCopy, what: what})
		return
	}
	e.endRetakeSession(ctx, w, false)
	if reload.err != nil {
		e.retakePassFailed(ctx, w, rec, qaResetFailedWhy(name, reload.dbs, reload.err), "")
		return
	}
	rec.ResetDB, rec.ResetDBDue, rec.Boots = &qaReset{Why: reload.why, Databases: reload.dbs}, "", 0
	e.saveRetake(w, rec)
	e.retakeNote(ctx, w, registry.PhaseInfo, fmt.Sprintf("reset_db loaded %s in %s (%s); its server starts", qaDatabases(name, reload.dbs),
		name, e.now().Sub(reload.from).Round(time.Second)))
	e.startRetakeSession(ctx, w, rec)
}

// retakePendingBoot reports whether the boot of session sess, which failed,
// is one Rails refused for pending migrations, in a repository of PR work w
// that has a reset_db: the boot's own bytes of the server's log (logs) hold
// Rails' words (qaPendingMigrations). A boot that started no server wrote
// none.
func (e *Engine) retakePendingBoot(w registry.PRWork, sess *retakeSession, logs string) bool {
	repo, ok := e.cfg.FactoryRepo(w.Repo)
	return ok && len(repo.ResetDB) > 0 && sess.booted && qaPendingMigrations(logs, sess.logFrom)
}

// retakePending takes a boot of PR work w's walk that Rails refused for
// pending migrations (why; copy name's server, its log at logs): the pass's
// reload is due, whatever boots the pass had. After that reload the retake
// has failed, its copy let go: a pass more at this head would load the same
// schema files and meet the same refusal, and the end of the PR's next fix
// loop takes the images on (carriedShots).
func (e *Engine) retakePending(ctx context.Context, w registry.PRWork, rec *retakeRecord, name, why, logs string) {
	if rec.ResetDB != nil {
		e.releaseFix(ctx, w, "", "its retake failed")
		e.failRetake(ctx, w, rec, qaStillPendingWhy(name, *rec.ResetDB, logs)+"; the end of the PR's next fix loop retakes the images")
		return
	}
	rec.ResetDBDue = qaNetWords(name)
	e.saveRetake(w, rec)
	e.retakeNote(ctx, w, registry.PhaseFail, fmt.Sprintf("the server's boot %d failed (%s): %s", rec.Boots, why, rec.ResetDBDue))
}
