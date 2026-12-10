package factory

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/textx"
)

// A copy's reset_db that MySQL refuses with 3730: a table an earlier
// branch's migration added (the code's db/schema.rb does not know it) refers
// to one the load drops, so every load fails until the copy's databases
// start empty. 2026-12-09: two fix copies failed 33 claims on it.
const (
	fkRefusal = "ActiveRecord::StatementInvalid: Trilogy::ProtocolError: 3730: Cannot drop table 'sites' referenced by " +
		"a foreign key constraint 'fk_rails_0a1b2c3d4e' on table 'site_exports'. (trilogy_query_recv)"
	connRefused = "ActiveRecord::ConnectionNotEstablished: Can't connect to local MySQL server through socket '/tmp/mysql.sock'"
)

// failResets makes the next failures reset_db runs in copy name fail with
// stderr.
func (r *copiesRig) failResets(name string, failures int, stderr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.failScript["bin/rails db:schema:load "+name] = failures
	r.stderrFor[name] = stderr
}

// A claim whose reset_db MySQL refuses with 3730 recreates the copy's own
// databases (its list for its slug, through the pool's drop guard, as the
// step recreate_dbs with its begin and ok rows) and runs reset_db once more:
// the claim goes through. A second refusal fails the claim, its error naming
// 3730, and the claim keeps the copy: its next claim runs reset_db again.
// Any other failure recreates nothing and runs reset_db once. A task's claim
// and a fix's claim run the same reset.
func TestAClaimWhoseResetMySQLRefusesWith3730RecreatesTheCopysDatabases(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		stderr   string
		failures int
		recreate bool
		resets   int
	}{
		{"the load passes on the empty databases", fkRefusal, 1, true, 2},
		{"the load fails again", fkRefusal, 2, true, 2},
		{"another failure", connRefused, 1, false, 1},
	} {
		for _, claimer := range []struct {
			name string
			// copy readies a copy for a claim that runs reset_db: its
			// development database holds an earlier branch's migration.
			copy func(t *testing.T) copyToReset
		}{
			{"a task's claim", taskCopyToReset},
			{"a fix's claim", fixCopyToReset},
		} {
			t.Run(claimer.name+": "+tc.name, func(t *testing.T) {
				cr := claimer.copy(t)
				r, name, claim := cr.r, cr.name, cr.claim
				r.dbs.set(baseMigration, "talkable_development__factory9", "other_development__"+name) // not the copy's
				r.failResets(name, tc.failures, tc.stderr)
				err := claim()

				want := []string{"talkable_development__" + name, "talkable_test__" + name}
				if got := r.dbs.recreates(); tc.recreate != slices.Equal(got, want) || !tc.recreate && len(got) != 0 {
					t.Fatalf("recreated %v; want the copy's own %v: %v", got, want, tc.recreate)
				}
				if v := r.dbs.get("talkable_development__factory9"); v != baseMigration {
					t.Fatalf("another copy's database is at %q, want it untouched", v)
				}
				if n := len(r.calls("bin/rails db:schema:load", "")); n != tc.resets {
					t.Fatalf("reset_db ran %d times, want %d", n, tc.resets)
				}
				if tc.recreate {
					if got := r.stepPhases("slot:" + name + ":recreate_dbs")["recreate_dbs"]; !slices.Equal(got, []string{"begin", "ok"}) {
						t.Fatalf("recreate_dbs phases = %v, want begin and ok", got)
					}
				}
				claimed := r.stepPhases(cr.subject())["reset_db"]
				if tc.recreate && tc.failures == 1 {
					if err != nil || !slices.Equal(claimed, []string{"begin", "ok"}) || r.dbs.get(want[0]) != baseMigration {
						t.Fatalf("claim = %v, reset_db %v, %s at %q; want the claim through, the schema loaded",
							err, claimed, want[0], r.dbs.get(want[0]))
					}
					return
				}
				if err == nil || !slices.Equal(claimed, []string{"begin", "fail"}) {
					t.Fatalf("claim = %v, reset_db %v; want the claim's reset_db failed", err, claimed)
				}
				if names := strings.Contains(err.Error(), "MySQL error 3730"); names != tc.recreate {
					t.Fatalf("claim = %v; naming MySQL error 3730 = %v, want %v", err, names, tc.recreate)
				}
				if err := claim(); err != nil {
					t.Fatalf("the next claim = %v, want reset_db run again in the copy the claim kept", err)
				}
				if got := r.stepPhases(cr.subject())["reset_db"]; !slices.Equal(got, []string{"begin", "fail", "begin", "ok"}) {
					t.Fatalf("reset_db after the next claim = %v, want it run again", got)
				}
			})
		}
	}
}

// copyToReset is a copy whose next claim runs reset_db: its name, that
// claim, and the subject of the claim's steps once it holds the copy.
type copyToReset struct {
	r       *copiesRig
	name    string
	claim   func() error
	subject func() string
}

// taskCopyToReset is copy factory1, which task PR-1 claimed and released,
// its development database at an earlier branch's migration, and the claim
// of task PR-2, which runs reset_db there.
func taskCopyToReset(t *testing.T) copyToReset {
	t.Helper()
	r := newCopiesRig(t, 1)
	a := r.task("PR-1")
	r.claim(a)
	r.release(a)
	r.dbs.set("20261101000000", "talkable_development__factory1")
	b := r.task("PR-2")
	return copyToReset{r: r, name: "factory1", claim: func() error {
		r.clock.Add(time.Minute)
		_, err := r.c.Claim(r.ctx, b)
		return err
	}, subject: func() string { return r.claimSubject("factory1") }}
}

// fixCopyToReset is fix copy factory3, which PR 7's fix claimed and
// released, its development database at an earlier branch's migration, and
// the fix's next claim at the PR's head, which runs reset_db there.
func fixCopyToReset(t *testing.T) copyToReset {
	t.Helper()
	r := newFixRig(t, 2, 1)
	head := r.pushPR(r.origin, 7, "fix.txt", "v1\n")
	w := r.prWork("talkable/talkable", 7)
	if fc := r.claimFix(w); fc.Name != "factory3" {
		t.Fatalf("the fix claimed %s, want fix copy factory3", fc.Name)
	}
	r.releaseFix(w)
	r.dbs.set("20261101000000", "talkable_development__factory3")
	return copyToReset{r: r, name: "factory3", claim: func() error {
		r.clock.Add(time.Minute)
		_, err := r.c.ClaimFix(r.ctx, w)
		return err
	}, subject: func() string {
		a, err := r.st.OpenAssignmentBySlot(r.ctx, r.slot("factory3").ID)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("slot:factory3:fix:%d:%s", a.ID, textx.ShortSHA(head))
	}}
}

// QA's reload before a copy's server starts recovers from 3730 as a claim
// does: the copy's own databases recreated, reset_db once more, and its
// begin and ok rows; a second refusal is its fail row and error, both naming
// 3730; any other failure recreates nothing.
func TestQAsReloadThatMySQLRefusesWith3730RecreatesTheCopysDatabases(t *testing.T) {
	t.Parallel()
	why := "factory1's development database lacked 1 of the code's migrations (newest 20261014090000): reset_db before its server starts"
	for _, tc := range []struct {
		name     string
		stderr   string
		failures int
		recreate bool
		resets   int
	}{
		{"the load passes on the empty databases", fkRefusal, 1, true, 2},
		{"the load fails again", fkRefusal, 2, true, 2},
		{"another failure", connRefused, 1, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newCopiesRig(t, 1)
			task := r.branchTask("PR-1")
			c := r.claim(task)
			r.dbs.set(baseMigration, "talkable_development__factory9") // not the copy's
			r.failResets(c.Name, tc.failures, tc.stderr)
			dbs, err := r.c.ResetDB(r.ctx, task, c, why)

			want := []string{"talkable_development__factory1", "talkable_test__factory1"}
			if !slices.Equal(dbs, want) {
				t.Fatalf("ResetDB's databases = %v, want %v", dbs, want)
			}
			if got := r.dbs.recreates(); tc.recreate != slices.Equal(got, want) || !tc.recreate && len(got) != 0 {
				t.Fatalf("recreated %v; want the copy's own %v: %v", got, want, tc.recreate)
			}
			if n := len(r.calls("bin/rails db:schema:load", c.Path)); n != tc.resets {
				t.Fatalf("reset_db ran %d times, want %d", n, tc.resets)
			}
			evs := r.resetEvents(c.Name)
			if !slices.Contains(evs, "begin: "+why) {
				t.Fatalf("reset_db events %q, want its begin row", evs)
			}
			if tc.recreate && tc.failures == 1 {
				if err != nil || !slices.ContainsFunc(evs, func(s string) bool { return strings.HasPrefix(s, "ok: reset_db loaded ") }) {
					t.Fatalf("ResetDB = %v, events %q; want the reload through with its ok row", err, evs)
				}
				return
			}
			fail := slices.IndexFunc(evs, func(s string) bool { return strings.HasPrefix(s, "fail: reset_db in factory1: ") })
			if err == nil || fail < 0 {
				t.Fatalf("ResetDB = %v, events %q; want its failure and fail row", err, evs)
			}
			if names := strings.Contains(err.Error(), "MySQL error 3730") && strings.Contains(evs[fail], "MySQL error 3730"); names != tc.recreate {
				t.Fatalf("ResetDB = %v, fail row %q; naming MySQL error 3730 = %v, want %v", err, evs[fail], names, tc.recreate)
			}
		})
	}
}
