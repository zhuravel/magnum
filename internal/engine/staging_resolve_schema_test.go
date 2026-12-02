package engine

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// migrateBan is a prompt's rule against migrating.
var migrateBan = regexp.MustCompile(`(?i)\b(never|do not) migrate\b`)

// The merge of a PR into a staging branch brings the branch's schema (the
// migrations other PRs deployed there), which the slot's test database
// lacks, so every spec that touches it failed and the resolver gave up. Its
// agent now loads the merge's schema into the slot's own test database
// before its specs, with the repository's configured prepare commands (a
// [[repo]] block's replacing the pool's, as for a round's readiness), each
// a whole line through the db-lock line, run as a round runs it (`zsh
// -lc`): never the pool's reset_db, which loads and seeds the development
// database too, and still never a migration.
func TestTheResolversPromptLoadsTheMergesSchemaWithTheConfiguredPrepare(t *testing.T) {
	storetest.Parallel(t)
	reset := []string{"bin/rails db:schema:load", "bin/rails db:seed"}
	for _, tc := range []struct {
		name     string
		repo     []string // the [[repo]] block's prepare (nil: no block)
		want     []string // the commands of the load lines
		notLines []string // commands no load line runs
	}{
		{"the pool's prepare", nil, []string{"bin/rails db:test:prepare"}, reset},
		{"a [[repo]] block's prepare", []string{"bin/test-schema", "RAILS_ENV=test bin/test-schema --it's"},
			[]string{"bin/test-schema", "RAILS_ENV=test bin/test-schema --it'\\''s"}, append([]string{"bin/rails db:test:prepare"}, reset...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResolveFixture(t, func(h *harness) {
				p := &h.cfg.Pools[0]
				p.SchemaPaths, p.ResetDB, p.Prepare = []string{"db/"}, reset, []string{"bin/rails db:test:prepare"}
				if tc.repo != nil {
					h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "talkable/talkable", Prepare: tc.repo})
				}
			})
			f.reviewed()
			f.resolves("a = 2\nb = 1\n")
			id := f.start(1)
			if res := f.await(id); res.State != staging.ResolveDone {
				t.Fatalf("Result = %+v, want done", res)
			}
			// The load is offered only by a job that forgot the slot's schema
			// first (one prepared under a config without prepare commands).
			j := f.job(id)
			if !j.SchemaLoad {
				t.Error("the job does not record that it offered the load")
			}
			j.SchemaLoad = false
			if p, err := f.h.e.resolvePrompt(j, f.slot, "/x/result.json", ""); err != nil || strings.Contains(p, " zsh -lc ") {
				t.Errorf("a job that forgot no schema offers a load (%v):\n%s", err, p)
			}
			p := f.agent.prompts[0]
			lock := agents.DBLockLine(f.h.e.d.Layout.Binary(), f.slot, "staging-resolve")
			for _, c := range tc.want {
				if line := "`" + lock + " zsh -lc '" + c + "'`"; !strings.Contains(p, line) {
					t.Errorf("the prompt has no load line %s:\n%s", line, p)
				}
			}
			for _, c := range tc.notLines {
				if strings.Contains(p, "'"+c+"'") || strings.Contains(p, "-- "+c) {
					t.Errorf("the prompt runs %q, which is no prepare command of the repository:\n%s", c, p)
				}
			}
			switch {
			case !migrateBan.MatchString(p):
				t.Errorf("the prompt no longer forbids migrating:\n%s", p)
			case strings.Contains(p, "or load a schema"):
				t.Errorf("the prompt still forbids the load it offers:\n%s", p)
			case !strings.Contains(p, "test database"):
				t.Errorf("the prompt does not say the load is for the checkout's test database:\n%s", p)
			}
		})
	}
}

// A resolve whose agent may load the merge's schema into the slot's test
// database leaves the slot's recorded schema unknown (Slots.ForgetSchema)
// and dirty_schema set from before its agent starts, however the job ends:
// the slot's next round reloads its databases (the pool's reset_db, as a
// round of a schema change does) instead of finding them at the schema it
// recorded before the job, so no review round runs against the staging
// branch's schema, and a pool that reloads at its release loads the base
// schema there. A slot.schema_forgotten event says why.
func TestAResolveThatLoadsTheMergesSchemaMakesTheSlotsNextRoundReload(t *testing.T) {
	storetest.Parallel(t)
	reset := []string{"bin/rails db:schema:load", "RAILS_ENV=test bin/rails db:schema:load"}
	for _, tc := range []struct {
		name  string
		agent func(f *resolveFixture)
		state string
	}{
		{"resolved", func(f *resolveFixture) { f.resolves("a = 2\nb = 1\n") }, staging.ResolveDone},
		{"gave up", func(f *resolveFixture) {
			f.agent.onPrompt = func(a *fakeStagingAgent, _ int, _ string) {
				a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeGaveUp, Why: "spec/a_spec.rb fails after the merge",
					Specs: []string{"spec/a_spec.rb"}, SpecsResult: resolveSpecsFailed})
			}
		}, staging.ResolveFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResolveFixture(t, func(h *harness) {
				p := &h.cfg.Pools[0]
				p.SchemaPaths, p.ResetDB, p.Prepare = []string{"db/"}, reset, []string{"bin/rails db:test:prepare"}
			})
			f.reviewed()
			h := f.h
			// The round's reload passed: the slot's databases carry the PR's schema.
			if err := h.sl.setSchema(h.ctx, h.slot("review1").ID, "base", f.head); err != nil {
				t.Fatal(err)
			}
			tc.agent(f)
			res := f.await(f.start(1))
			if res.State != tc.state {
				t.Fatalf("Result = %+v, want %s", res, tc.state)
			}
			if strings.Contains(res.Why, "nothing loaded the merge's schema") {
				t.Errorf("Why %q says nothing loaded the schema, which the agent was offered", res.Why)
			}
			sl := h.slot("review1")
			if sl.SchemaFP != nil || !sl.DirtySchema {
				t.Fatalf("after the resolve the slot records schema %q, dirty_schema %v; want unknown and set", deref(sl.SchemaFP), sl.DirtySchema)
			}
			if !h.hasEvent("slot:review1", "slot.schema_forgotten") {
				t.Error("no slot.schema_forgotten event")
			}
			const next = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
			h.advance(time.Minute)
			h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: next, author: "zhuravel"})
			h.reviewTo(2, next)
			ins := h.rd.all()
			rd := ins[len(ins)-1].Readiness
			if !slices.Equal(rd.ResetDB, reset) || rd.SchemaNote != "reloading the schema: the schema its databases carry is unknown" {
				t.Fatalf("the next round's readiness = reset_db %q, note %q; want %q, the schema unknown", rd.ResetDB, rd.SchemaNote, reset)
			}
		})
	}
}

// A repository with no prepare command (neither its [[pool]] nor a [[repo]]
// block names one) keeps the resolver as it was: its prompt offers no load
// and forbids migrating and loading a schema, the slot's recorded schema
// and dirty_schema stay as they were, and a job whose agent gave up with
// its specs red says, after the agent's why, that nothing loaded the
// merge's schema because the repository configures no prepare command, so
// the deploy's why names what to configure.
func TestAResolveWithoutPrepareCommandsLoadsNoSchemaAndSaysWhy(t *testing.T) {
	f := newResolveFixture(t, func(h *harness) {
		p := &h.cfg.Pools[0]
		p.SchemaPaths, p.ResetDB = []string{"db/"}, []string{"bin/rails db:schema:load"}
	})
	f.reviewed()
	h := f.h
	if err := h.sl.setSchema(h.ctx, h.slot("review1").ID, "base", f.head); err != nil {
		t.Fatal(err)
	}
	forgets := func() int {
		return len(slices.DeleteFunc(h.sl.all(), func(c string) bool { return c != "forget_schema:review1" }))
	}
	before := forgets()
	f.agent.onPrompt = func(a *fakeStagingAgent, _ int, _ string) {
		a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeGaveUp, Why: "spec/a_spec.rb fails: the test database lacks the merge's schema",
			Specs: []string{"spec/a_spec.rb"}, SpecsResult: resolveSpecsFailed})
	}
	res := f.await(f.start(1))
	want := "the agent gave up: spec/a_spec.rb fails: the test database lacks the merge's schema " +
		"(nothing loaded the merge's schema: talkable/talkable configures no prepare command)"
	if res.State != staging.ResolveFailed || !strings.HasPrefix(res.Why, want) {
		t.Fatalf("Result = %+v, want failed with %q", res, want)
	}
	p := f.agent.prompts[0]
	if !migrateBan.MatchString(p) || !strings.Contains(p, "or load a schema") || strings.Contains(p, " zsh -lc ") {
		t.Errorf("the prompt of a repository without prepare commands offers a load or allows one:\n%s", p)
	}
	sl := h.slot("review1")
	switch {
	case deref(sl.SchemaFP) != "base" || sl.DirtySchema:
		t.Errorf("the slot records schema %q, dirty_schema %v; want base kept, not dirty", deref(sl.SchemaFP), sl.DirtySchema)
	case forgets() != before || h.hasEvent("slot:review1", "slot.schema_forgotten"):
		t.Error("the slot's schema was forgotten, though no load was offered")
	}
	if sl.State != store.SlotClaimed && sl.State != store.SlotHeld {
		t.Errorf("slot review1 is %s, want the PR's again", sl.State)
	}
	// An agent's why as long as a Why keeps (200 runes) is cut so that the
	// note still fits the job's Why (300).
	f.agent.onPrompt = func(a *fakeStagingAgent, _ int, _ string) {
		a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeGaveUp, Why: strings.Repeat("the staging branch's column breaks spec/a_spec.rb ", 5),
			Specs: []string{"spec/a_spec.rb"}, SpecsResult: resolveSpecsFailed})
	}
	res = f.await(f.start(2))
	note := "(nothing loaded the merge's schema: talkable/talkable configures no prepare command)"
	if res.State != staging.ResolveFailed || !strings.HasPrefix(res.Why, "the agent gave up: the staging branch's column") || !strings.HasSuffix(res.Why, note) {
		t.Fatalf("Result of a long why = %+v, want failed, ending %q", res, note)
	}
}
