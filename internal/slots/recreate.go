package slots

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/steps"
	"github.com/zhuravel/magnum/internal/store"
)

// DBRecreator is the part of *mysqlx.Client that empties a database: it
// drops it and creates it again (Recreate). A Deps.MySQL without it
// recreates nothing.
type DBRecreator interface {
	Recreate(ctx context.Context, name string, g mysqlx.Guard) error
}

// fkDropRe is MySQL's refusal to drop a table another table's foreign key
// refers to (ER_FK_CANNOT_DROP_PARENT, 3730), as every client prints it:
// "3730: Cannot drop table 'accounts' referenced by a foreign key
// constraint ... on table 'ai_credentials'".
var fkDropRe = regexp.MustCompile(`(?i)cannot drop table\b.*\breferenced by a foreign key constraint`)

// Refused3730 names MySQL's refusal in the errors and events of a reset
// that hit it.
const Refused3730 = "MySQL error 3730 (a table the schema does not know refers to one the load drops)"

// ForeignKeyDropRefused reports whether text, a failed reset_db's output or
// error, is MySQL's 3730: a table the schema load does not know (a PR's
// schema added it) refers to one the load drops, so every load fails until
// the databases start empty (RecreateDatabases).
func ForeignKeyDropRefused(text string) bool {
	return fkDropRe.MatchString(text)
}

// connLostRe is a connection to MySQL or Redis that was lost or could not
// be made, as the drivers print it: Trilogy's and Active Record's classes,
// the MySQL clients' messages 2013, 2002 and 2003, Redis's class. A class
// is matched with its library where another library has one of the same
// name (OpenSSL's SSLError, Ruby's EOFError, Faraday's ConnectionFailed).
// ConnectionNotEstablished counts only for a refused connect: Active Record
// raises it for a missing pool too, a failure of the code.
var connLostRe = regexp.MustCompile(`\bTrilogy::(?:SSLError|EOFError)\b|\bActiveRecord::ConnectionFailed\b|\bCannotConnectError\b|` +
	`\bActiveRecord::ConnectionNotEstablished\b.*(?i:\bconnection refused\b)|` +
	`(?i:\blost connection to (?:mysql |mariadb )?server\b|\bcan't connect to (?:local )?(?:mysql |mariadb )?server\b)`)

// ConnectionLost reports whether text, the cause a failed reset_db printed,
// says that its connection to MySQL or Redis was lost or could not be made:
// the same reset may pass once the service answers.
func ConnectionLost(text string) bool {
	return connLostRe.MatchString(text)
}

// RecreateDatabases empties the slot's databases for a reset_db that MySQL
// refused with 3730 (ForeignKeyDropRefused): each database of the slot's own
// list (the pool's databases for its slug, pool.DBNames), and none other,
// is dropped and created again through the pool's drop guard (DropGuard), as
// the step recreate_dbs of subject slot:<name>:recreate_dbs with its begin,
// ok or fail event; the caller then runs the reset once more. A dry run, a
// pool without databases or a guard, a listed database the guard refuses,
// or a MySQL that cannot recreate (DBRecreator) drops nothing and says why
// (RecreateRefusal).
func (m *Manager) RecreateDatabases(ctx context.Context, slot store.Slot, pool config.Pool) error {
	return m.recreateDatabases(ctx, slot, pool, func(names string) string {
		return Refused3730 + ": recreating " + names + ", then the reset once more"
	})
}

// EmptyDatabases empties the slot's databases before a load that starts
// them from nothing and that magnum does not run itself (the staging
// resolver's agent runs the pool's reset_db), so that no table another load
// left there refers to one the load drops, which MySQL refuses with 3730:
// as RecreateDatabases does (the slot's own list, through the pool's drop
// guard, the step recreate_dbs with its events; a dry run, a pool without
// databases or a guard, or a MySQL that cannot drops nothing and says
// why), its slot.databases_recreate event saying why in the caller's words.
func (m *Manager) EmptyDatabases(ctx context.Context, slot store.Slot, pool config.Pool, why string) error {
	return m.recreateDatabases(ctx, slot, pool, func(names string) string { return why + ": recreating " + names })
}

// RecreateDatabasesFor is RecreateDatabases for another reason than 3730,
// why, and then what the caller does after, as its event says them ("<why>:
// recreating <names>, <then>"): the factory's fix claim whose copy's
// databases you asked it to recreate.
func (m *Manager) RecreateDatabasesFor(ctx context.Context, slot store.Slot, pool config.Pool, why, then string) error {
	return m.recreateDatabases(ctx, slot, pool, func(names string) string { return why + ": recreating " + names + ", " + then })
}

// RecreateRefusal is a recreation of slot Slot's databases refused before
// anything was dropped, for a reason another try meets the same way (Why):
// a dry run, a slot with no list of databases, a pool without a drop guard
// or with a listed database its guard refuses, a MySQL that cannot
// recreate. MySQL's own failure during a recreation is none.
type RecreateRefusal struct{ Slot, Why string }

func (r RecreateRefusal) Error() string {
	return "slots: recreate the databases of " + r.Slot + ": " + r.Why
}

// recreateDatabases is RecreateDatabases and EmptyDatabases: its
// slot.databases_recreate event says says(the databases' names). Each name
// passes the pool's drop guard before any is dropped.
func (m *Manager) recreateDatabases(ctx context.Context, slot store.Slot, pool config.Pool, says func(names string) string) error {
	names := pool.DBNames(SlotDBSlug(slot))
	rc, ok := m.d.MySQL.(DBRecreator)
	guard := DropGuard(pool)
	refuse := func(why string) error { return RecreateRefusal{Slot: slot.Name, Why: why} }
	switch {
	case m.d.DryRun:
		m.dryRun("recreate the databases of %s", slot.Name)
		return refuse("a dry run recreates nothing")
	case slot.Kind != store.SlotKindPool || len(names) == 0:
		return refuse("the slot has no list of databases")
	case guard.AllowRegexp == nil:
		return refuse("the pool's databases have no drop guard")
	case !ok:
		return refuse("no MySQL that can")
	}
	for _, n := range names { // all of them before any drop: none goes when one may not
		if err := guard.Check(n); err != nil {
			return refuse(fmt.Sprintf("the pool's drop guard refuses %s (%v)", n, err))
		}
	}
	subject := "slot:" + slot.Name + ":recreate_dbs"
	if err := steps.ResetSubject(ctx, m.d.Store, subject); err != nil {
		return err
	}
	m.event(ctx, "slot:"+slot.Name, "info", "slot.databases_recreate", says(strings.Join(names, ", ")))
	return m.step(ctx, subject, "recreate_dbs", func(ctx context.Context) error {
		var errs []error
		for _, n := range names {
			if err := rc.Recreate(ctx, n, guard); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	})
}

// ResetRecovering3730 runs reset, a run of slot sl's reset_db commands, and
// recovers from MySQL's 3730: a run that MySQL refused with it
// (ForeignKeyDropRefused) while ctx is live recreates the slot's databases
// (RecreateDatabases: its own list, through the pool's drop guard) and runs
// reset once more, whose failure names 3730 (after3730). Any other failure,
// or one after ctx ended, is reset's error as it is, and recreates nothing.
// EnsureSchema runs its reload through it, and so do the factory's copies.
func (m *Manager) ResetRecovering3730(ctx context.Context, sl store.Slot, pool config.Pool, reset func(context.Context) error) error {
	err := reset(ctx)
	if err == nil {
		return nil
	}
	fk, recreateErr := m.recreateAfter3730(ctx, sl, pool, err.Error())
	if !fk {
		return err
	}
	if err := reset(ctx); err != nil {
		return after3730(err, recreateErr)
	}
	return nil
}

// recreateAfter3730 is a reset's recovery from its failure (failed, the
// error's text): when MySQL refused it with 3730 the slot's databases are
// recreated (RecreateDatabases) and fk is true, the caller runs the reset
// once more; recreateErr is the recreation's failure, which the caller's
// error names.
func (m *Manager) recreateAfter3730(ctx context.Context, sl store.Slot, pool config.Pool, failed string) (fk bool, recreateErr error) {
	if ctx.Err() == nil && ForeignKeyDropRefused(failed) {
		return true, m.RecreateDatabases(ctx, sl, pool)
	}
	return false, nil // another failure, or the caller gave up: nothing to recover
}

// after3730 is the error of a reset that failed (err) after recreateAfter3730
// recreated its databases, or failed to (recreateErr): it names 3730.
func after3730(err, recreateErr error) error {
	if recreateErr != nil {
		return fmt.Errorf("%s, and recreating the slot's databases failed (%w): %w", Refused3730, recreateErr, err)
	}
	return fmt.Errorf("%s again after magnum recreated the slot's databases: %w", Refused3730, err)
}
