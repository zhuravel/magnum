package pipeline

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

const (
	devLoad  = "bin/rails db:schema:load"
	testLoad = "RAILS_ENV=test bin/rails db:schema:load"
	dbSeed   = "bin/rails db:seed"

	lostCause    = "ActiveRecord::ConnectionFailed: Trilogy::SSLError: trilogy_query_recv: SSL Error: unexpected eof while reading"
	refusedCause = "ActiveRecord::StatementInvalid: Trilogy::ProtocolError: 3730: Cannot drop table 'accounts' referenced by " +
		"a foreign key constraint 'fk_x' on table 'ai_credentials'. (trilogy_query_recv)"
	otherCause = "ActiveRecord::NoDatabaseError: Unknown database 'talkable_development__review4'"
	mysqlDown  = "MySQL on 127.0.0.1:3306 refuses"
)

// resetRun is a round whose reset_db list (a dev load, a test load, a seed)
// fails as fail says: by the run of the list, from 1, and the script, the
// cause its rake task prints ("" passes). Each command takes a minute.
type resetRun struct {
	e        *env
	rd       *round
	ran      []string // the scripts that ran, in order
	recreate int
	asked    int      // calls of ServicesDown
	loaded   int      // calls of Loaded
	causes   []string // ResetFailed's
}

func newResetRun(t *testing.T, fail func(run int, script string) string, down func(asked int) string) *resetRun {
	t.Helper()
	r := &resetRun{e: newEnv(t)}
	run := 0
	r.e.exec.Rules = []execx.Rule{{Prefix: []string{"mise"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		script := readinessScript(c)
		if script == devLoad {
			run++
		}
		r.ran = append(r.ran, script)
		r.e.clock.Add(time.Minute)
		if cause := fail(run, script); cause != "" {
			return execx.Result{Code: 1, Stderr: []byte("bin/rails aborted!\n" + cause + "\n\nTasks: TOP => db:schema:load\n")}, &execx.ExitError{Code: 1}
		}
		return execx.Result{}, nil
	}}}
	r.rd = readinessRound(t, r.e, KindInitial, t.TempDir(), ReadinessPlan{ResetDB: []string{devLoad, testLoad, dbSeed},
		SchemaNote:   "reloading the schema: its databases carry the schema of abc1234",
		Loaded:       func(context.Context) { r.loaded++ },
		ResetFailed:  func(_ context.Context, c string) { r.causes = append(r.causes, c) },
		Recreate:     func(context.Context) error { r.recreate++; return nil },
		ServicesDown: func(context.Context) string { r.asked++; return down(r.asked) }})
	return r
}

// schema runs the step and returns the readiness file's schema line, which
// the round.readiness event must end with.
func (r *resetRun) schema(t *testing.T) string {
	t.Helper()
	if err := r.rd.readiness(r.e.ctx); err != nil {
		t.Fatal(err)
	}
	f := readReadinessFile(t, r.rd.dir)
	evs := eventsOfKind(r.e.events(), "round.readiness")
	if len(evs) != 1 || !strings.HasSuffix(evs[0].Message, "; "+f.Schema) {
		t.Fatalf("round.readiness = %+v, want one that ends with %q", evs, f.Schema)
	}
	return f.Schema
}

func answers(int) string { return "" }

// On 2026-12-24 MySQL crashed for five minutes while a slot's test schema
// loaded: the load lost its connection, the seed ran after it and failed
// too, and the round's reviewers and judge had no test database for an hour.
// The commands after the lost connection are skipped, the round waits until
// the slot's services answer, and the whole list runs once more: the slot is
// ready, and its schema is recorded.
func TestReadinessRunsTheResetAgainAfterALostConnection(t *testing.T) {
	r := newResetRun(t, func(run int, script string) string {
		if run == 1 && script != devLoad {
			return lostCause // the test load, and the seed if it ran
		}
		return ""
	}, func(asked int) string {
		if asked <= 20 { // five minutes, 15 s apart
			return mysqlDown
		}
		return ""
	})
	schema := r.schema(t)
	if want := []string{devLoad, testLoad, devLoad, testLoad, dbSeed}; !slices.Equal(r.ran, want) {
		t.Fatalf("ran %q, want no seed after the failed load, then the whole list once more: %q", r.ran, want)
	}
	if r.asked != 21 {
		t.Fatalf("asked %d times whether the services answer, want 21: the list runs again once they do", r.asked)
	}
	if got := r.rd.readinessData(); got.Failed != 0 || len(got.Checks) != 3 {
		t.Fatalf("readiness = %+v, want the second run's three checks, all ok", got)
	}
	if r.loaded != 1 || len(r.causes) != 0 || r.recreate != 0 {
		t.Fatalf("Loaded %d times, ResetFailed %q, Recreate %d times; want the schema recorded and nothing else", r.loaded, r.causes, r.recreate)
	}
	if !strings.Contains(schema, "lost its connection") || !strings.HasSuffix(schema, "the reset passed") {
		t.Fatalf("schema line %q, want it to say that the connection was lost and the reset passed", schema)
	}
}

// The incident's own order: the first run met MySQL's 3730, the run on the
// recreated databases lost its connection. Each trouble is healed once, so
// the third run makes the slot ready, whichever came first.
func TestReadinessHealsA3730AndALostConnectionOnceEach(t *testing.T) {
	storetest.Parallel(t)
	for name, causes := range map[string][]string{
		"3730 first":                {refusedCause, lostCause},
		"the lost connection first": {lostCause, refusedCause},
	} {
		t.Run(name, func(t *testing.T) {
			r := newResetRun(t, func(run int, script string) string {
				if script == testLoad && run <= len(causes) {
					return causes[run-1]
				}
				return ""
			}, answers)
			schema := r.schema(t)
			if r.recreate != 1 || r.asked != 1 || r.loaded != 1 || len(r.causes) != 0 {
				t.Fatalf("Recreate %d times, ServicesDown %d, Loaded %d, ResetFailed %q; want one each and no failure", r.recreate, r.asked, r.loaded, r.causes)
			}
			if !strings.Contains(schema, slots.Refused3730) || !strings.Contains(schema, "lost its connection") || !strings.HasSuffix(schema, "the reset passed") {
				t.Fatalf("schema line %q, want both troubles and the pass", schema)
			}
		})
	}
}

// One retry only: a second lost connection ends the reset, its commands
// after it are skipped again, and the slot hears why (ResetFailed). So does
// a service that never answers within the reset's budget, after which
// nothing runs again.
func TestReadinessLostConnectionRetriesOnce(t *testing.T) {
	t.Run("the connection is lost again", func(t *testing.T) {
		r := newResetRun(t, func(_ int, script string) string {
			if script == testLoad {
				return lostCause
			}
			return ""
		}, answers)
		schema := r.schema(t)
		if want := []string{devLoad, testLoad, devLoad, testLoad}; !slices.Equal(r.ran, want) {
			t.Fatalf("ran %q, want %q", r.ran, want)
		}
		if r.loaded != 0 || len(r.causes) != 1 || !strings.Contains(r.causes[0], " again after ") || !strings.HasSuffix(r.causes[0], ": "+lostCause) {
			t.Fatalf("Loaded %d times, ResetFailed %q; want one failure that says it was lost again and why", r.loaded, r.causes)
		}
		if !strings.HasSuffix(schema, r.causes[0]) {
			t.Fatalf("schema line %q, want it to end with %q", schema, r.causes[0])
		}
		checks := r.rd.readinessData().Checks
		if len(checks) != 3 || checks[1].Status != agents.ReadinessFailed || checks[2].Status != agents.ReadinessSkipped ||
			!strings.Contains(checks[2].Detail, "lost its connection") {
			t.Fatalf("checks = %+v, want the seed skipped for the lost connection", checks)
		}
	})
	t.Run("the service does not answer within the budget", func(t *testing.T) {
		r := newResetRun(t, func(_ int, script string) string {
			if script == testLoad {
				return lostCause
			}
			return ""
		}, func(int) string { return mysqlDown })
		start := r.e.clock.Now()
		r.schema(t)
		if want := []string{devLoad, testLoad}; !slices.Equal(r.ran, want) {
			t.Fatalf("ran %q, want %q alone", r.ran, want)
		}
		if took := r.e.clock.Now().Sub(start); took > slots.ResetDBTimeout || took < slots.ResetDBTimeout-time.Minute {
			t.Fatalf("the step took %s, want the wait to end with the reset's budget (%s)", took, slots.ResetDBTimeout)
		}
		if len(r.causes) != 1 || !strings.Contains(r.causes[0], mysqlDown) || !strings.HasSuffix(r.causes[0], ": "+lostCause) {
			t.Fatalf("ResetFailed %q, want the service that is down and the cause", r.causes)
		}
	})
}

// A round cancelled during the wait stops at once: it runs nothing again
// and counts no failed reset.
func TestReadinessCancelledWhileItWaitsForTheServicesRunsNothingAgain(t *testing.T) {
	r := newResetRun(t, func(int, string) string { return lostCause }, func(int) string { return mysqlDown })
	ctx, cancel := context.WithCancel(r.e.ctx)
	defer cancel()
	r.rd.in.Readiness.ServicesDown = func(context.Context) string { cancel(); return mysqlDown }
	if err := r.rd.readiness(ctx); err == nil {
		t.Fatal("readiness = nil, want the cancel")
	}
	if len(r.ran) != 1 || r.loaded != 0 || len(r.causes) != 0 {
		t.Fatalf("ran %q, Loaded %d times, ResetFailed %q; want the first load alone and nothing counted", r.ran, r.loaded, r.causes)
	}
}

// MySQL can die between two commands of the list: the next one then finds
// its port closed. That is a lost connection too, so the list ends there and
// runs once more.
func TestReadinessRunsTheResetAgainAfterARefusedConnection(t *testing.T) {
	r := newResetRun(t, func(run int, script string) string {
		if run == 1 && script != devLoad {
			return `ActiveRecord::ConnectionNotEstablished: Connection refused - Connection refused - connect(2) for "127.0.0.1" port 3306`
		}
		return ""
	}, answers)
	schema := r.schema(t)
	if want := []string{devLoad, testLoad, devLoad, testLoad, dbSeed}; !slices.Equal(r.ran, want) {
		t.Fatalf("ran %q, want %q", r.ran, want)
	}
	if r.loaded != 1 || len(r.causes) != 0 || !strings.HasSuffix(schema, "magnum waited until the machine's services answered and the reset passed") {
		t.Fatalf("Loaded %d times, ResetFailed %q, schema line %q; want the slot ready", r.loaded, r.causes, schema)
	}
}

// A pool with no service magnum can ask still gets the wait and the second
// run, but its note never says that a service answered: none was asked.
func TestReadinessNeverSaysThatAServiceItDidNotAskAnswered(t *testing.T) {
	r := newResetRun(t, func(run int, script string) string {
		if run == 1 && script == testLoad {
			return lostCause
		}
		return ""
	}, answers)
	r.rd.in.Readiness.NoServices = true
	schema := r.schema(t)
	if r.loaded != 1 || strings.Contains(schema, "answered") ||
		!strings.HasSuffix(schema, ": magnum waited 15s (the pool names no service to ask) and the reset passed") {
		t.Fatalf("Loaded %d times, schema line %q; want the second run and no word of an answer", r.loaded, schema)
	}
}

// The second reset's note names its own cause. On 2026-12-24 a run that
// followed a recreation lost MySQL's connection, and the note said "3730
// again".
func TestReadinessSecondResetFailureNamesItsOwnCause(t *testing.T) {
	storetest.Parallel(t)
	for name, tc := range map[string]struct {
		second string
		want   string
	}{
		"3730 again":    {refusedCause, slots.Refused3730 + " again after magnum recreated the slot's databases: " + refusedCause},
		"another cause": {otherCause, slots.Refused3730 + ": magnum recreated the slot's databases, and the reset then failed on another cause: " + otherCause},
	} {
		t.Run(name, func(t *testing.T) {
			r := newResetRun(t, func(run int, script string) string {
				switch {
				case script != devLoad:
					return ""
				case run == 1:
					return refusedCause
				}
				return tc.second
			}, answers)
			schema := r.schema(t)
			if !slices.Equal(r.causes, []string{tc.want}) || !strings.HasSuffix(schema, "; "+tc.want) {
				t.Fatalf("ResetFailed %q, schema line %q; want both to say %q", r.causes, schema, tc.want)
			}
		})
	}
}
