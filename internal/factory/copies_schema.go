package factory

// A copy's development database that lacks a migration of the code checked
// out (DECISIONS "A copy's development database that lacks the code's
// migrations is reloaded before its server starts"). foreignSchema reloads a
// database whose newest migration the code does not have; a database whose
// newest the code has can still lack older ones, when the code took a base
// whose migrations the copy's database never ran, and Rails in development
// then refuses to boot ("You have 2 pending migrations"). schemaGap reads
// the versions a load of the code's db/schema.rb records against the
// database's schema_migrations, in one query, and a claim (readyData) and
// QA's boot (qa_schema.go) reload the copy's databases (reset_db) when it
// lacks one.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
)

// CopyDatabases is what the copies read of their databases: magnum's slot
// code's MySQL, which of the code's migration versions a database holds
// (mysqlx.Client.SchemaMigrationsIn, one query of at most
// mysqlx.SchemaVersionsMax versions), and the recreation of a copy's own
// database after MySQL refused its reset_db with 3730 (slots.DBRecreator,
// which the daemon's slot manager of the copies gets as its MySQL).
type CopyDatabases interface {
	slots.MySQL
	slots.DBRecreator
	SchemaMigrationsIn(ctx context.Context, dbName string, versions []string) (map[string]bool, error)
}

// The MySQL client the daemon wires reads the copies' databases.
var _ CopyDatabases = (*mysqlx.Client)(nil)

// kindCopyResetDB is the kind of a copy's reset_db events in the agents
// store: a claim's (an info row beside its step's rows) and the reload of
// QA or of a retake before its server starts (begin, ok and fail rows).
const kindCopyResetDB = "factory.copy_reset_db"

// SchemaGap is how a copy's development database lacks the code checked out
// in the copy: the database it read (devDatabase), how many of the versions
// a load of the code's db/schema.rb records it lacks (dumpedVersions), and
// the newest of them. Absent is a database with no schema_migrations (no
// such table, or no such database: a recreation whose reset_db failed after
// it), which lacks every one of those versions. Missing is 0 when it lacks
// none, and when nothing was read: no MySQL, no reset_db, or no db/schema.rb
// that declares a version.
type SchemaGap struct {
	DB      string
	Missing int
	Newest  string
	Absent  bool
}

// lacks says what gap lacks ("" for nothing), as a claim's reset_db names
// it: "<db> lacks 3 of the code's migrations (newest <v>)", or "<db> has no
// schema_migrations".
func (g SchemaGap) lacks() string {
	switch {
	case g.Missing == 0:
		return ""
	case g.Absent:
		return noSchemaMigrations(g.DB)
	}
	return fmt.Sprintf("%s lacks %d of the code's migrations (newest %s)", g.DB, g.Missing, g.Newest)
}

// noSchemaMigrations is why database db, which has no schema_migrations
// (mysqlx.ErrNotFound: no such table or no such database), needs reset_db.
func noSchemaMigrations(db string) string { return db + " has no schema_migrations" }

// schemaGap is how copy cp's development database lacks the code checked
// out in it: one query (SchemaMigrationsIn) for the versions a load of the
// code's db/schema.rb records. A version of db/migrate above the declared
// one is a migration not dumped yet (a task's own, which its writer runs
// and whose migrate dumps db/schema.rb): it is never asked, so it never
// reloads the database, and since a schema load records every version it
// asks, one reload meets the check. A database with no schema_migrations
// lacks them all (Absent). Only the development database is read: a reload
// loads every database, and a shard or reporting database that is behind
// shows in QA's boot (qaPendingMigrations).
func (c *copySet) schemaGap(ctx context.Context, repo config.FactoryRepo, sl store.Slot, cp Copy) (SchemaGap, error) {
	db := devDatabase(repo.Pool().DBNames(slots.SlotDBSlug(sl)))
	if c.my == nil || db == "" || len(repo.ResetDB) == 0 {
		return SchemaGap{}, nil
	}
	want, err := dumpedVersions(cp.Path)
	if err != nil || len(want) == 0 {
		return SchemaGap{}, err
	}
	have, err := c.my.SchemaMigrationsIn(ctx, db, want)
	switch {
	case errors.Is(err, mysqlx.ErrNotFound):
		return SchemaGap{DB: db, Missing: len(want), Newest: want[0], Absent: true}, nil
	case err != nil:
		return SchemaGap{}, fmt.Errorf("the migrations of %s: %w", db, err)
	}
	gap := SchemaGap{DB: db}
	for _, v := range want { // newest first
		if !have[v] {
			if gap.Missing == 0 {
				gap.Newest = v
			}
			gap.Missing++
		}
	}
	return gap, nil
}

// dumpedVersions are the versions a load of the checkout at dir's
// db/schema.rb records in schema_migrations (Rails'
// assume_migrated_upto_version): the version it declares and each version
// of db/migrate at or below it, newest first, the newest
// mysqlx.SchemaVersionsMax of them; none without a db/schema.rb that
// declares a version.
func dumpedVersions(dir string) ([]string, error) {
	declared, err := declaredVersion(dir)
	if err != nil || declared == "" {
		return nil, err
	}
	known, err := migrationVersions(dir)
	if err != nil {
		return nil, err
	}
	known[declared] = true
	var out []string
	for v := range known {
		if !versionLess(declared, v) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b string) int { return -compareVersions(a, b) })
	return out[:min(len(out), mysqlx.SchemaVersionsMax)], nil
}

// compareVersions orders two migration versions as numbers, as Rails does
// (to_i): a longer digit string without its leading zeros is the larger.
func compareVersions(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
}

// versionLess reports whether migration version a is below b (compareVersions).
func versionLess(a, b string) bool { return compareVersions(a, b) < 0 }

// SchemaBehind is how copy cp's development database lacks the migrations
// of the code checked out in it (schemaGap): read only, one query. A name no
// [[factory.repo]] or slot has is an error.
func (c *copySet) SchemaBehind(ctx context.Context, cp Copy) (SchemaGap, error) {
	repo, n, ok := c.repoOf(cp.Name)
	if !ok {
		return SchemaGap{}, fmt.Errorf("the migrations of %s: no [[factory.repo]] has that copy", cp.Name)
	}
	sl, err := c.st.SlotByName(ctx, cp.Name)
	if err != nil {
		return SchemaGap{}, fmt.Errorf("the migrations of %s: %w", cp.Name, err)
	}
	cp.Path = cmp.Or(cp.Path, sl.Path, repo.Pool().Path(n))
	return c.schemaGap(ctx, repo, sl, cp)
}

// ResetDB runs the repository's reset_db in task t's copy cp before its
// server starts, because why (QA's reload, qa_schema.go), after the copy's
// guard (guard: no factory pane works in it, and magnum's slot guard lets it
// go, so a person's agent or process in it holds it): resetForBoot.
func (c *copySet) ResetDB(ctx context.Context, t registry.Task, cp Copy, why string) ([]string, error) {
	return c.resetForBoot(ctx, cp, why, func(ctx context.Context, sl store.Slot, cp Copy) error {
		pr, err := c.owner(ctx, t)
		if err != nil {
			return fmt.Errorf("reset_db in %s: %w", cp.Name, err)
		}
		return c.guard(ctx, t, pr, sl, cp)
	})
}

// ResetFixDB is ResetDB in fix copy cp, which PR work w holds (a retake's
// reload, retake_schema.go): with the work's owner row (fixOwnerOf) and the
// guard of a fix claim's steps that move no HEAD (fixDataGuard, w's own
// sessions as at a move: fixAtWork), so a person's agent or process in the
// copy holds it, and commits its fixer left on HEAD do not. A copy that w
// does not hold now is refused.
func (c *copySet) ResetFixDB(ctx context.Context, w registry.PRWork, cp Copy, why string) ([]string, error) {
	return c.resetForBoot(ctx, cp, why, func(ctx context.Context, sl store.Slot, cp Copy) error {
		owner, err := c.fixOwnerOf(ctx, w.ID)
		if err != nil {
			return fmt.Errorf("reset_db in %s: %w", cp.Name, err)
		}
		switch held, err := c.st.SlotByPR(ctx, owner.ID); {
		case errors.Is(err, store.ErrNotFound) || err == nil && held.ID != sl.ID:
			return fmt.Errorf("reset_db in %s: %s does not hold it: %w", cp.Name, workKey(w), store.ErrConflict)
		case err != nil:
			return fmt.Errorf("reset_db in %s: %w", cp.Name, err)
		}
		return c.fixDataGuard(ctx, w, owner, sl, c.fixAtWork(w))
	})
}

// resetForBoot runs the repository's reset_db in copy cp before its server
// starts, because why: under the copy's own lock, after guard, with begin,
// ok and fail events of kind factory.copy_reset_db in the agents store. Each
// command has slots.ResetDBTimeout, and a run that MySQL refused with 3730
// recreates the copy's own databases and runs once more (runResetDB). It
// returns the copy's databases, which reset_db loads, with its error too
// (nil for a copy no [[factory.repo]] or slot has).
func (c *copySet) resetForBoot(ctx context.Context, cp Copy, why string,
	guard func(ctx context.Context, sl store.Slot, cp Copy) error) ([]string, error) {
	repo, n, ok := c.repoOf(cp.Name)
	if !ok {
		return nil, fmt.Errorf("reset_db in %s: no [[factory.repo]] has that copy", cp.Name)
	}
	sl, err := c.st.SlotByName(ctx, cp.Name)
	if err != nil {
		return nil, fmt.Errorf("reset_db in %s: %w", cp.Name, err)
	}
	dbs := repo.Pool().DBNames(slots.SlotDBSlug(sl))
	if len(repo.ResetDB) == 0 {
		return dbs, fmt.Errorf("reset_db in %s: %s has no reset_db", cp.Name, repo.Repo)
	}
	cp.Env = copyEnv(repo, n)
	cp.Path = cmp.Or(cp.Path, sl.Path, repo.Pool().Path(n))
	unlock := c.lockCopy(cp.Name)
	defer unlock()
	if err := guard(ctx, sl, cp); err != nil {
		return dbs, err
	}
	c.phase(ctx, cp.Name, kindCopyResetDB, store.PhaseBegin, why)
	if err := c.runResetDB(ctx, repo, sl, cp); err != nil {
		c.phase(ctx, cp.Name, kindCopyResetDB, store.PhaseFail, "reset_db in "+cp.Name+": "+err.Error())
		return dbs, err
	}
	c.phase(ctx, cp.Name, kindCopyResetDB, store.PhaseOK, "reset_db loaded "+strings.Join(dbs, ", ")+" in "+cp.Name)
	return dbs, nil
}
