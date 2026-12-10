package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// emptied is the fake slots' record of an emptying of slot review1's
// databases (Slots.EmptyDatabases): the names its pool lists for its slug.
const emptied = "empty_dbs:review1:talkable_development__review1,talkable_test__review1"

// gaveUpOn3730 is an agent's give-up on MySQL's 3730 in its own words, as a
// live one wrote it (2026-12-10): no MySQL message, the error's number and
// the drop it refused.
const gaveUpOn3730 = "The first schema-load command (bin/rails db:schema:load) failed with exit status 1: MySQL error 3730, " +
	"it cannot drop table batches because foreign key fk_rails_0a1b2c3d refers to it"

// resetLoad is a fixture's pool that offers the resolver's agent its reset_db
// (lazyPool, no prepare): the load MySQL refused with 3730 on 2026-12-10.
func resetLoad(h *harness) {
	lazyPool(h)
	h.cfg.Pools[0].Prepare = nil
}

// slotEvents lists the messages of the events of kind on subject.
func (h *harness) slotEvents(subject, kind string) []store.Event {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, subject, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.DeleteFunc(evs, func(e store.Event) bool { return e.Kind != kind })
}

// A staging resolve's agent ran the pool's reset_db in a slot whose
// databases held a table of another schema that refers to one the load
// drops: MySQL refused the load with 3730, the agent gave up as its prompt
// says, and the deploy failed (2026-12-10). Magnum heals 3730 where it runs
// a reset itself; here the agent runs it. So a job that offers its agent the
// pool's reset_db empties the slot's databases first (Slots.EmptyDatabases,
// with the slot's own pool: its list and its drop guard), after it forgot
// the slot's schema and before its agent starts, once: the agent's load
// starts on empty databases. The slot's schema stays unknown and
// dirty_schema set, so its next round reloads the databases: an empty
// database is never taken for a loaded one.
func TestAResolveThatOffersResetDBEmptiesTheSlotsOwnDatabasesBeforeItsAgentStarts(t *testing.T) {
	storetest.Parallel(t)
	f := newResolveFixture(t, resetLoad)
	f.reviewed()
	h := f.h
	f.resolves("a = 2\nb = 1\n")
	resolve := f.agent.onPrompt
	f.agent.onPrompt = func(a *fakeStagingAgent, n int, p string) {
		calls := h.sl.all()
		forgot, empty := slices.Index(calls, "forget_schema:review1"), slices.Index(calls, emptied)
		if forgot < 0 || empty < forgot {
			t.Errorf("when the agent's prompt is sent the slot calls are %q; want %q after the forgotten schema", calls, emptied)
		}
		resolve(a, n, p)
	}
	id := f.start(1)
	if res := f.await(id); res.State != staging.ResolveDone {
		t.Fatalf("Result = %+v, want done", res)
	}
	if n := countOf(h.sl.all(), emptied); n != 1 {
		t.Errorf("the slot's databases were emptied %d times, want once: %q", n, h.sl.all())
	}
	if j := f.job(id); !j.SchemaLoad || !j.EmptyDBs {
		t.Errorf("the job records schema_load %v, empty_dbs %v; want both", j.SchemaLoad, j.EmptyDBs)
	}
	if evs := h.slotEvents("slot:review1", "slot.databases_recreate_failed"); len(evs) != 0 {
		t.Errorf("warnings %+v of an emptying that passed", evs)
	}
	if sl := h.slot("review1"); sl.SchemaFP != nil || !sl.DirtySchema {
		t.Fatalf("after the resolve the slot records schema %q, dirty_schema %v; want unknown and set", deref(sl.SchemaFP), sl.DirtySchema)
	}
}

// Only the pool's reset_db loads the databases from nothing, as the release
// and a round's reload after MySQL's 3730 do: a job whose agent runs the
// repository's prepare commands (which may expect a schema there), a job
// that offers no load, and a pool that lists no databases (nothing of its
// own to name) empty nothing.
func TestAResolveEmptiesNothingWithoutResetDBOrAList(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		pool func(p *config.Pool)
		load bool // the job offers its agent a load
	}{
		{"prepare's commands", func(p *config.Pool) { p.Prepare = []string{"bin/rails db:test:prepare"} }, true},
		{"no load", func(p *config.Pool) { p.ResetDB = nil }, false},
		{"a pool that lists no databases", func(p *config.Pool) { p.Prepare, p.Databases = nil, nil }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResolveFixture(t, lazyPool, func(h *harness) { tc.pool(&h.cfg.Pools[0]) })
			f.reviewed()
			f.resolves("a = 2\nb = 1\n")
			id := f.start(1)
			if res := f.await(id); res.State != staging.ResolveDone {
				t.Fatalf("Result = %+v, want done", res)
			}
			if calls := f.h.sl.all(); slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "empty_dbs:") }) {
				t.Errorf("the slot's databases were emptied: %q", calls)
			}
			if j := f.job(id); j.SchemaLoad != tc.load || j.EmptyDBs {
				t.Errorf("the job records schema_load %v, empty_dbs %v; want %v and false", j.SchemaLoad, j.EmptyDBs, tc.load)
			}
		})
	}
}

// An emptying that fails (a dry run, a pool without a drop guard, MySQL)
// ends nothing: the agent starts as it did before, on the databases as they
// are, and one warning on the slot says that they were not emptied and
// why, in one line with no secret in it.
func TestAResolveWhoseEmptyingFailsStillStartsItsAgentAndWarns(t *testing.T) {
	storetest.Parallel(t)
	f := newResolveFixture(t, resetLoad)
	f.reviewed()
	h := f.h
	token := "ghp_" + strings.Repeat("a", 36)
	h.sl.mu.Lock()
	h.sl.emptyErr = errors.New("slots: recreate the databases of review1: the pool's databases have no drop guard\n" + token)
	h.sl.mu.Unlock()
	f.resolves("a = 2\nb = 1\n")
	if res := f.await(f.start(1)); res.State != staging.ResolveDone {
		t.Fatalf("Result = %+v, want done: the agent starts after a failed emptying", res)
	}
	if prompts, _, _, _ := f.agent.counts(); prompts != 1 {
		t.Fatalf("prompts = %d, want 1", prompts)
	}
	evs := h.slotEvents("slot:review1", "slot.databases_recreate_failed")
	if len(evs) != 1 {
		t.Fatalf("warnings = %+v, want one", evs)
	}
	switch m := evs[0].Message; {
	case evs[0].Level != "warn":
		t.Errorf("the warning's level is %q", evs[0].Level)
	case !strings.Contains(m, "no drop guard") || !strings.Contains(m, "not emptied"):
		t.Errorf("the warning %q does not say that the databases were not emptied and why", m)
	case strings.ContainsAny(m, "\n\r") || strings.Contains(m, token):
		t.Errorf("the warning %q is not one scrubbed line", m)
	}
}

// The backstop: an agent that gives up on MySQL's 3730 all the same (the
// emptying failed, or a later load met it) in a job that empties its slot's
// databases asks the deploy for its next try (Result's Again), saying so
// after the agent's why; the next try empties them again before its agent
// starts, which reads try 1's why. Its last try asks for nothing, nor does
// a job that empties nothing (prepare's commands), nor a give-up for any
// other reason: those end the deploy as before.
func TestAGiveUpOnMySQLs3730AsksTheDeployForTheNextTry(t *testing.T) {
	storetest.Parallel(t)
	gaveUp := func(f *resolveFixture, why string) func(a *fakeStagingAgent, n int, p string) {
		return func(a *fakeStagingAgent, _ int, _ string) {
			a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeGaveUp, Why: why, SpecsResult: resolveSpecsNotRun})
		}
	}
	t.Run("the first try asks, and the next one empties the databases again", func(t *testing.T) {
		f := newResolveFixture(t, resetLoad)
		f.reviewed()
		h := f.h
		f.agent.onPrompt = gaveUp(f, gaveUpOn3730)
		first := f.await(f.start(1))
		const note = " (MySQL error 3730: try 2 empties the slot's databases before its agent starts)"
		if first.State != staging.ResolveFailed || !first.Again || first.Why != "the agent gave up: "+gaveUpOn3730+note {
			t.Fatalf("Result = %+v, want failed, asking for try 2, with the agent's why and the note", first)
		}
		var emptiedFirst atomic.Bool
		resolve := func(a *fakeStagingAgent, _ int, p string) {
			emptiedFirst.Store(countOf(h.sl.all(), emptied) == 2)
			if !strings.Contains(p, "This is the second try") || !strings.Contains(p, "MySQL error 3730") {
				t.Errorf("try 2's prompt does not carry try 1's why:\n%s", p)
			}
			writeFile(f.h.t, a.job.Cwd, "app/a.rb", "a = 2\nb = 1\n")
			a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeResolved, Specs: []string{"spec/a_spec.rb"}, SpecsResult: resolveSpecsPassed})
		}
		f.agent.mu.Lock()
		f.agent.onPrompt = resolve
		f.agent.mu.Unlock()
		if second := f.await(f.start(2)); second.State != staging.ResolveDone || second.Again {
			t.Fatalf("Result of try 2 = %+v, want done", second)
		}
		if !emptiedFirst.Load() {
			t.Errorf("try 2's agent started before its slot's databases were emptied again: %q", h.sl.all())
		}
	})
	for _, tc := range []struct {
		name string
		pool func(h *harness)
		try  int
		why  string
	}{
		{"the last try", resetLoad, 2, gaveUpOn3730},
		{"a job that empties nothing", func(h *harness) {
			lazyPool(h)
			h.cfg.Pools[0].Prepare = []string{"bin/rails db:test:prepare"}
		}, 1, gaveUpOn3730},
		{"another reason", resetLoad, 1, "spec/a_spec.rb fails after the merge: 3730 examples, 2 failures"},
	} {
		t.Run(tc.name+" asks for nothing", func(t *testing.T) {
			f := newResolveFixture(t, tc.pool)
			f.reviewed()
			f.agent.onPrompt = gaveUp(f, tc.why)
			res := f.await(f.start(tc.try))
			if res.State != staging.ResolveFailed || res.Again || res.Why != "the agent gave up: "+tc.why {
				t.Fatalf("Result = %+v, want failed with the agent's why alone, asking for nothing", res)
			}
		})
	}
	// An emptying that failed: one the slot's configuration or the run
	// refuses (no drop guard, no list, a dry run, no MySQL that can) fails
	// try 2's emptying the same way, so a 3730 give-up asks for nothing and
	// its why says that the databases cannot be emptied and why; MySQL's
	// own failure may pass on try 2, which the job still asks for.
	for _, tc := range []struct {
		name    string
		err     error
		refused string // the refusal's why the job records ("": none)
		note    string
	}{
		{"an emptying the configuration refuses asks for nothing",
			fmt.Errorf("empty: %w", slots.RecreateRefusal{Slot: "review1", Why: "the pool's databases have no drop guard"}),
			"the pool's databases have no drop guard",
			" (MySQL error 3730; no try 2: the slot's databases cannot be emptied: the pool's databases have no drop guard)"},
		{"an emptying MySQL failed still asks", errors.New("Error 2013 (HY000): Lost connection to MySQL server during query"), "",
			" (MySQL error 3730: try 2 empties the slot's databases before its agent starts)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResolveFixture(t, resetLoad)
			f.reviewed()
			f.h.sl.mu.Lock()
			f.h.sl.emptyErr = tc.err
			f.h.sl.mu.Unlock()
			f.agent.onPrompt = gaveUp(f, gaveUpOn3730)
			id := f.start(1)
			res := f.await(id)
			again := tc.refused == ""
			if res.State != staging.ResolveFailed || res.Again != again ||
				!strings.HasPrefix(res.Why, "the agent gave up: The first schema-load command") ||
				!strings.HasSuffix(res.Why, tc.note) || utf8.RuneCountInString(res.Why) > 300 {
				t.Fatalf("Result = %+v, want failed, asking for try 2: %v, the agent's why ending %q, at most 300 runes", res, again, tc.note)
			}
			if j := f.job(id); j.EmptyFailed == "" || j.EmptyRefused != tc.refused {
				t.Errorf("the job records the failed emptying %q, refused %q; want why, refused %q", j.EmptyFailed, j.EmptyRefused, tc.refused)
			}
		})
	}
}

// The agent says MySQL's 3730 in its own words, rarely as MySQL prints it:
// the error's number with the drop it refused (of a table, or of a name
// alone), the foreign key ("FK", "referenced") or MySQL's name of the
// error, as the live give-ups of 2026-12-09 and 12-10 put it, or MySQL's
// message. A why with the number alone, with a drop of a column or an index,
// or with a foreign key that fails otherwise, is no 3730.
func TestTheResolverReadsMySQLs3730InItsAgentsWords(t *testing.T) {
	t.Parallel()
	for why, want := range map[string]bool{
		gaveUpOn3730: true,
		"The first schema command (SKIP_TEST_DATABASE=1 bin/rails db:schema:load) failed with exit status 1 (Trilogy 3730: cannot drop table batches…": true,
		"The first schema-load command failed with exit status 1: Trilogy::ProtocolError 3730, cannot drop table 'batches' ref…":                       true,
		"reset_db failed: Cannot drop table 'accounts' referenced by a foreign key constraint 'fk_x' on table 'y'":                                     true,
		"the load failed with error 3730 on a foreign key":                                                                                             true,
		"the load failed with 3730 while dropping table x":                                                                                             true,
		"the load failed: ER_FK_CANNOT_DROP_PARENT (3730)":                                                                                             true,
		"the load failed with a foreign-key error 3730":                                                                                                true,
		"MySQL 3730: cannot drop `accounts`":                                                                                                           true,
		"error 3730: cannot DROP 'accounts'":                                                                                                           true,
		"3730 (can't drop accounts: referenced by FK)":                                                                                                 true,
		"issue 3730: drop the column":                                                                                                                  false,
		"issue 3730: dropped the index":                                                                                                                false,
		"spec/a_spec.rb fails: 3730 examples, 2 failures":                                                                                              false,
		"Cannot add or update a child row: a foreign key constraint fails (errno 1452)":                                                                false,
		"the load failed: cannot drop table x (fk_rails_3730)":                                                                                         false,
	} {
		if got := named3730(why); got != want {
			t.Errorf("named3730(%q) = %v, want %v", why, got, want)
		}
	}
}

// countOf counts s in list.
func countOf(list []string, s string) int {
	n := 0
	for _, c := range list {
		if c == s {
			n++
		}
	}
	return n
}
