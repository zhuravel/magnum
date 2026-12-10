package slots

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// fkRefusal is what db:schema:load printed when a table the base schema
// does not know (a PR's) referred to one it drops: 2026-11-04, review14
// stayed broken 32 hours on it.
const fkRefusal = "ActiveRecord::StatementInvalid: Trilogy::ProtocolError: 3730: Cannot drop table 'accounts' referenced by " +
	"a foreign key constraint 'fk_rails_c239f4c879' on table 'ai_credentials'. (trilogy_query_recv)"

func TestForeignKeyDropRefusedReadsMySQLs3730(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		fkRefusal: true,
		"Mysql2::Error: Cannot drop table 'sites' referenced by a foreign key constraint 'fk_x' on table 'y'.":     true,
		"ERROR 3730 (HY000): Cannot drop table 'sites' referenced by a foreign key constraint 'fk_x' on table 'y'": true,
		"ActiveRecord::NoDatabaseError: Unknown database 'talkable_development__review1'":                          false,
		"Cannot add or update a child row: a foreign key constraint fails":                                         false,
		"loaded 3730 rows": false,
	} {
		if got := ForeignKeyDropRefused(text); got != want {
			t.Errorf("ForeignKeyDropRefused(%q) = %v, want %v", text, got, want)
		}
	}
}

// A release whose schema load MySQL refuses with 3730 empties the slot's
// databases (its own list, through the pool's drop guard: drop, then
// create) and loads the schema once more: the slot is free again, with
// begin and ok events of the recreation. A second refusal breaks the slot
// as today, and its error names 3730.
func TestAReleaseResetThatMySQLRefusesWith3730RecreatesTheSlotsDatabases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		failures int
		broken   bool
	}{
		{"the load passes on the empty databases", 1, false},
		{"the load fails again", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.eager()
			sl, _ := h.claimedCheckout(7, h.shaPR7)
			h.my.add("1", "talkable_development__review2", "other_development__review1") // not the slot's
			h.failStderr = fkRefusal
			h.failScript[h.pool.ResetDB[0]] = tc.failures
			h.clearScripts()
			err := h.m.Release(h.ctx, sl, h.pool, "pr_closed")
			want := h.pool.DBNames(SlotDBSlug(sl))
			if got := h.my.recreates(); !slices.Equal(got, want) {
				t.Fatalf("recreated %v, want the slot's own databases %v", got, want)
			}
			if !h.my.has("talkable_development__review2") || !h.my.has("other_development__review1") {
				t.Fatal("a database outside the slot's list was touched")
			}
			if n := len(h.scriptCalls(h.pool.ResetDB[0])); n != 2 {
				t.Fatalf("schema loads = %d, want the first and one more", n)
			}
			got := h.slot(sl.Name)
			if !tc.broken {
				if err != nil || got.State != store.SlotFree || got.DirtySchema {
					t.Fatalf("Release = %v, slot %s dirty=%v; want it free with the schema loaded", err, got.State, got.DirtySchema)
				}
				if phases := h.stepPhases("slot:"+sl.Name+":recreate_dbs", "recreate_dbs"); !slices.Equal(phases, []string{store.PhaseBegin, store.PhaseOK}) {
					t.Fatalf("recreate_dbs phases = %v, want begin and ok", phases)
				}
				return
			}
			if !errors.Is(err, ErrBroken) || got.State != store.SlotBroken || !strings.Contains(err.Error(), "MySQL error 3730") ||
				!strings.Contains(store.Deref(got.LastError), "MySQL error 3730") {
				t.Fatalf("Release = %v, slot %s last_error %q; want broken, naming MySQL error 3730", err, got.State, store.Deref(got.LastError))
			}
		})
	}
}

// ResetRecovering3730, the factory's copies' reset (and EnsureSchema's): a
// reset that MySQL refused with 3730 recreates the slot's own databases and
// runs once more, and a second refusal names 3730. Another failure, or a
// 3730 after the caller's context ended, recreates nothing and runs the
// reset once.
func TestResetRecovering3730RecreatesOnlyAfterALive3730(t *testing.T) {
	t.Parallel()
	cancelled := func(t *testing.T) context.Context {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		return ctx
	}
	for _, tc := range []struct {
		name     string
		ctx      func(t *testing.T) context.Context
		failures []string
		recreate bool
		runs     int
		with3730 bool
	}{
		{"the reset passes on the empty databases", (*testing.T).Context, []string{fkRefusal}, true, 2, false},
		{"MySQL refuses it again", (*testing.T).Context, []string{fkRefusal, fkRefusal}, true, 2, true},
		{"another failure", (*testing.T).Context, []string{"Errno::ECONNREFUSED: Connection refused"}, false, 1, false},
		{"the caller gave up", cancelled, []string{fkRefusal}, false, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			sl := h.provisioned(1)
			runs := 0
			err := h.m.ResetRecovering3730(tc.ctx(t), sl, h.pool, func(context.Context) error {
				runs++
				if runs <= len(tc.failures) {
					return errors.New(tc.failures[runs-1])
				}
				return nil
			})
			want := h.pool.DBNames(SlotDBSlug(sl))
			if got := h.my.recreates(); tc.recreate != slices.Equal(got, want) || !tc.recreate && len(got) != 0 {
				t.Fatalf("recreated %v; want the slot's own %v: %v", got, want, tc.recreate)
			}
			if runs != tc.runs {
				t.Fatalf("the reset ran %d times, want %d", runs, tc.runs)
			}
			if passes := len(tc.failures) < tc.runs; passes != (err == nil) {
				t.Fatalf("ResetRecovering3730 = %v; want it to pass: %v", err, passes)
			}
			if err != nil && strings.Contains(err.Error(), "MySQL error 3730") != tc.with3730 {
				t.Fatalf("ResetRecovering3730 = %v; naming MySQL error 3730 = %v", err, !tc.with3730)
			}
		})
	}
}

// magnum open's EnsureSchema recovers from 3730 as a release does: a reload
// that MySQL refuses with it recreates the slot's own databases and loads
// once more, and the schema is recorded. A second refusal fails the reload,
// naming 3730, and leaves the schema unknown.
func TestEnsureSchemaRecreatesTheSlotsDatabasesWhenMySQLRefusesWith3730(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		failures int
		fails    bool
	}{
		{"the load passes on the empty databases", 1, false},
		{"the load fails again", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			sl, _ := h.claimedCheckout(7, h.shaPR7)
			h.my.add("1", "talkable_development__review2", "other_development__review1") // not the slot's
			h.failStderr = fkRefusal
			h.failScript[h.pool.ResetDB[0]] = tc.failures
			h.clearScripts()
			note, err := h.m.EnsureSchema(h.ctx, sl, h.pool)
			want := h.pool.DBNames(SlotDBSlug(sl))
			if got := h.my.recreates(); !slices.Equal(got, want) {
				t.Fatalf("recreated %v, want the slot's own databases %v", got, want)
			}
			if n := len(h.scriptCalls(h.pool.ResetDB[0])); n != 2 {
				t.Fatalf("schema loads = %d, want the first and one more", n)
			}
			got := h.slot(sl.Name)
			if !tc.fails {
				if err != nil || !strings.HasPrefix(note, "loaded the schema of "+textx.ShortSHA(h.shaPR7)) || store.Deref(got.SchemaSHA) != h.shaPR7 {
					t.Fatalf("EnsureSchema = %q, %v; recorded schema of %s; want the schema loaded and recorded", note, err, store.Deref(got.SchemaSHA))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "MySQL error 3730") || got.SchemaFP != nil {
				t.Fatalf("EnsureSchema = %v, schema %v; want an error naming MySQL error 3730 and an unknown schema", err, store.Deref(got.SchemaSHA))
			}
		})
	}
}

// A recreation drops only the databases the slot's pool lists for its slug,
// and only through the pool's guard; without a list, a guard or a MySQL
// that can recreate, in a dry run, or with a listed database its guard
// refuses, it drops nothing, not even the databases the guard allows, and
// says why, as a RecreateRefusal: a refusal another try meets the same
// way. So does an emptying before a load magnum does not run itself
// (EmptyDatabases).
func TestRecreateDatabasesNeverDropsADatabaseOutsideTheSlotsList(t *testing.T) {
	h := newHarness(t)
	h.provisioned(1)
	sl := h.slot(h.pool.Slot(1))
	// refused checks that both calls refuse, their Why saying says.
	refused := func(name string, m *Manager, pool config.Pool, says string) {
		t.Helper()
		var r RecreateRefusal
		if err := m.RecreateDatabases(h.ctx, sl, pool); !errors.As(err, &r) || r.Slot != sl.Name || !strings.Contains(r.Why, says) {
			t.Errorf("%s: RecreateDatabases = %v, want a refusal that says %q", name, err, says)
		}
		if err := m.EmptyDatabases(h.ctx, sl, pool, "an agent loads them next"); !errors.As(err, &r) || r.Slot != sl.Name || !strings.Contains(r.Why, says) {
			t.Errorf("%s: EmptyDatabases = %v, want a refusal that says %q", name, err, says)
		}
	}
	for _, tc := range []struct {
		name string
		pool config.Pool
		says string
	}{
		{"no databases", func() config.Pool { p := h.pool; p.Databases = nil; return p }(), "no list of databases"},
		{"no guard", func() config.Pool { p := h.pool; p.SlotName = "review"; return p }(), "no drop guard"},
		{"a database its guard refuses", func() config.Pool {
			p := h.pool
			p.Databases = append(slices.Clone(p.Databases), "talkable_shared")
			return p
		}(), "the pool's drop guard refuses talkable_shared"},
	} {
		refused(tc.name, h.m, tc.pool, tc.says)
	}
	m := h.newManager(Deps{})
	m.d.MySQL = dropOnlyMySQL{h.my}
	refused("a MySQL that cannot", m, h.pool, "no MySQL that can")
	refused("a dry run", h.newManager(Deps{DryRun: true}), h.pool, "a dry run")
	if got := h.my.recreates(); len(got) != 0 {
		t.Fatalf("recreated %v, want nothing", got)
	}
}

// MySQL's own failure to recreate a database (a lost connection) is no
// refusal: another try may pass.
func TestARecreationMySQLFailsIsNoRefusal(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	m := h.newManager(Deps{})
	m.d.MySQL = failingRecreateMySQL{dropOnlyMySQL{h.my}}
	err := m.EmptyDatabases(h.ctx, sl, h.pool, "an agent loads them next")
	var r RecreateRefusal
	if err == nil || errors.As(err, &r) || !strings.Contains(err.Error(), "Lost connection") {
		t.Fatalf("EmptyDatabases = %v, want MySQL's failure, no refusal", err)
	}
}

// failingRecreateMySQL is a MySQL whose Recreate fails as a lost
// connection does.
type failingRecreateMySQL struct{ dropOnlyMySQL }

func (failingRecreateMySQL) Recreate(context.Context, string, mysqlx.Guard) error {
	return errors.New("Error 2013 (HY000): Lost connection to MySQL server during query")
}

// The staging resolver's agent runs the pool's reset_db itself, so magnum
// empties the slot's databases before it starts (EmptyDatabases): the
// databases of the slot's own list, and none other, are dropped and created
// again through the pool's drop guard, as the step recreate_dbs with its
// begin and ok events, and the slot.databases_recreate event says why in
// the caller's words, naming no MySQL error 3730 that nothing met.
func TestEmptyDatabasesRecreatesOnlyTheSlotsOwnDatabasesAndSaysWhy(t *testing.T) {
	h := newHarness(t)
	sl := h.provisioned(1)
	h.my.add("1", "talkable_development__review2", "other_development__review1") // not the slot's
	const why = "the staging resolver's agent loads the merge's schema with the pool's reset_db next"
	if err := h.m.EmptyDatabases(h.ctx, sl, h.pool, why); err != nil {
		t.Fatal(err)
	}
	want := h.pool.DBNames(SlotDBSlug(sl))
	if got := h.my.recreates(); !slices.Equal(got, want) {
		t.Fatalf("recreated %v, want the slot's own databases %v", got, want)
	}
	if !h.my.has("talkable_development__review2") || !h.my.has("other_development__review1") {
		t.Fatal("a database outside the slot's list was touched")
	}
	if phases := h.stepPhases("slot:"+sl.Name+":recreate_dbs", "recreate_dbs"); !slices.Equal(phases, []string{store.PhaseBegin, store.PhaseOK}) {
		t.Fatalf("recreate_dbs phases = %v, want begin and ok", phases)
	}
	evs, err := h.st.EventsBySubject(h.ctx, "slot:"+sl.Name, 0)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, e := range evs {
		if e.Kind == "slot.databases_recreate" {
			said = append(said, e.Message)
		}
	}
	if wantSaid := why + ": recreating " + strings.Join(want, ", "); len(said) != 1 || said[0] != wantSaid {
		t.Fatalf("slot.databases_recreate = %q, want %q alone", said, wantSaid)
	}
}

// dropOnlyMySQL is a MySQL without Recreate.
type dropOnlyMySQL struct{ f *fakeMySQL }

func (d dropOnlyMySQL) ListPrefixed(ctx context.Context, prefixes []string) ([]mysqlx.Database, error) {
	return d.f.ListPrefixed(ctx, prefixes)
}

func (d dropOnlyMySQL) SchemaMigrationsMax(ctx context.Context, db string) (string, error) {
	return d.f.SchemaMigrationsMax(ctx, db)
}

func (d dropOnlyMySQL) DropAll(ctx context.Context, names []string, g mysqlx.Guard) []mysqlx.DropResult {
	return d.f.DropAll(ctx, names, g)
}

// stepPhases lists the phases of step name's events of subject, oldest
// first.
func (h *harness) stepPhases(subject, name string) []string {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, subject, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		if e.Kind == store.KindStep && store.Deref(e.Step) == name {
			out = append(out, store.Deref(e.Phase))
		}
	}
	return out
}
