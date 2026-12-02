package engine

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// migrateBan is a prompt's rule against migrating.
var migrateBan = regexp.MustCompile(`(?i)\b(never|do not) migrate\b`)

// resetCommands is a pool's reset_db, as talkable's: the development
// schema's load, the test schema's and the seed.
var resetCommands = []string{"bin/rails db:schema:load", "RAILS_ENV=test bin/rails db:schema:load", "bin/rails db:seed"}

// lazyPool makes h's pool reload a slot's databases when a round's
// checkout needs another schema (slots.LazySchema): schema_paths and
// reset_db (resetCommands), reset_db_on_schema_change on by default.
func lazyPool(h *harness) {
	p := &h.cfg.Pools[0]
	p.SchemaPaths, p.ResetDB = []string{"db/"}, resetCommands
}

// The merge of a PR into a staging branch brings the branch's schema (the
// migrations other PRs deployed there), which the slot's databases lack, so
// every spec that touches it failed and the resolver gave up. Its agent now
// loads the merge's schema into the slot's own databases before its specs,
// with the commands magnum's configuration gives the checkout: the
// repository's prepare commands (a [[repo]] block's replacing the pool's,
// as for a round's readiness), each a whole line through the db-lock line,
// run as a round runs it (`zsh -lc`); else, for a repository with none
// (talkable configures none), its pool's reset_db, all of it in order, each
// through the db-lock line and run as the release runs it (`mise -C <slot>
// exec -- env <the slot's env> /bin/sh -c`), in a pool whose rounds reload
// a slot's databases on a schema change. The prompt says the commands run
// in this order and that a failure of one is a reason to give up, naming
// the command and its exit status; it still forbids migrating, and its
// template has no Rails word.
func TestTheResolversPromptLoadsTheMergesSchemaWithPrepareElseResetDB(t *testing.T) {
	storetest.Parallel(t)
	shell := func(c string) string { return " zsh -lc '" + c + "'" }
	mise := func(c string) string { return " mise -C {slot} exec -- env WT_BRANCH=review1 /bin/sh -c '" + c + "'" }
	for _, tc := range []struct {
		name     string
		prepare  []string // the pool's prepare
		repo     []string // the [[repo]] block's prepare (nil: no block)
		want     []string // the load lines after the db-lock line, in order ({slot}: the slot's path)
		notLines []string // commands no load line runs
	}{
		{"the pool's prepare", []string{"bin/rails db:test:prepare"}, nil, []string{shell("bin/rails db:test:prepare")}, resetCommands},
		{"a [[repo]] block's prepare", []string{"bin/rails db:test:prepare"}, []string{"bin/test-schema", "RAILS_ENV=test bin/test-schema --it's"},
			[]string{shell("bin/test-schema"), shell("RAILS_ENV=test bin/test-schema --it'\\''s")},
			append([]string{"bin/rails db:test:prepare"}, resetCommands...)},
		{"the pool's reset_db, with no prepare", nil, nil,
			[]string{mise("bin/rails db:schema:load"), mise("RAILS_ENV=test bin/rails db:schema:load"), mise("bin/rails db:seed")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResolveFixture(t, lazyPool, func(h *harness) {
				h.cfg.Pools[0].Prepare = tc.prepare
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
			// first (one prepared under a config without load commands).
			j := f.job(id)
			if !j.SchemaLoad {
				t.Error("the job does not record that it offered the load")
			}
			j.SchemaLoad = false
			if p, err := f.h.e.resolvePrompt(j, f.h.slot("review1"), "/x/result.json", ""); err != nil ||
				strings.Contains(p, " zsh -lc ") || strings.Contains(p, " exec -- ") {
				t.Errorf("a job that forgot no schema offers a load (%v):\n%s", err, p)
			}
			p := f.agent.prompts[0]
			lock := agents.DBLockLine(f.h.e.d.Layout.Binary(), f.slot, "staging-resolve")
			at := -1
			for _, c := range tc.want {
				line := "`" + lock + strings.ReplaceAll(c, "{slot}", execx.ShellQuote(f.slot)) + "`"
				i := strings.Index(p, line)
				if i <= at {
					t.Errorf("the prompt has no load line %s after the one before it:\n%s", line, p)
				}
				at = i
			}
			for _, c := range tc.notLines {
				if strings.Contains(p, "'"+c+"'") || strings.Contains(p, "-- "+c) {
					t.Errorf("the prompt runs %q, which is no load command of the repository:\n%s", c, p)
				}
			}
			switch {
			case !migrateBan.MatchString(p):
				t.Errorf("the prompt no longer forbids migrating:\n%s", p)
			case strings.Contains(p, "or load a schema"):
				t.Errorf("the prompt still forbids the load it offers:\n%s", p)
			case !strings.Contains(p, "in this order"):
				t.Errorf("the prompt does not say that the load's commands run in order:\n%s", p)
			case !strings.Contains(p, "give up") || !strings.Contains(p, "which command failed and its exit status"):
				t.Errorf("the prompt does not make a failed load command a give-up that names it and its exit status:\n%s", p)
			}
			tmpl, err := f.h.cfg.ResolvePrompt(StagingResolvePrompt)
			if err != nil || regexp.MustCompile(`(?i)rails`).MatchString(tmpl.Text) {
				t.Errorf("the prompt's template names Rails (%v)", err)
			}
		})
	}
}

// A resolve whose agent may load the merge's schema into the slot's
// databases leaves the slot's recorded schema unknown (Slots.ForgetSchema)
// and dirty_schema set from before its agent starts, however the job ends
// and whichever commands it offered (prepare's, or reset_db's for a
// repository with none): the slot's next round reloads its databases (the
// pool's reset_db, as a round of a schema change does) instead of finding
// them at the schema it recorded before the job, so no review round runs
// against the staging branch's schema, and a pool that reloads at its
// release loads the base schema there. A slot.schema_forgotten event says
// why.
func TestAResolveThatLoadsTheMergesSchemaMakesTheSlotsNextRoundReload(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name    string
		prepare []string // the pool's prepare
		agent   func(f *resolveFixture)
		state   string
	}{
		{"resolved", []string{"bin/rails db:test:prepare"}, func(f *resolveFixture) { f.resolves("a = 2\nb = 1\n") }, staging.ResolveDone},
		{"gave up", []string{"bin/rails db:test:prepare"}, func(f *resolveFixture) {
			f.agent.onPrompt = func(a *fakeStagingAgent, _ int, _ string) {
				a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeGaveUp, Why: "spec/a_spec.rb fails after the merge",
					Specs: []string{"spec/a_spec.rb"}, SpecsResult: resolveSpecsFailed})
			}
		}, staging.ResolveFailed},
		{"resolved with reset_db's commands", nil, func(f *resolveFixture) { f.resolves("a = 2\nb = 1\n") }, staging.ResolveDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResolveFixture(t, lazyPool, func(h *harness) { h.cfg.Pools[0].Prepare = tc.prepare })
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
			if !slices.Equal(rd.ResetDB, resetCommands) || rd.SchemaNote != "reloading the schema: the schema its databases carry is unknown" {
				t.Fatalf("the next round's readiness = reset_db %q, note %q; want %q, the schema unknown", rd.ResetDB, rd.SchemaNote, resetCommands)
			}
		})
	}
}

// A repository with no load command keeps the resolver as it was: no
// prepare command (neither its [[pool]] nor a [[repo]] block names one) and
// no reset_db that its pool's rounds reload a slot's databases with (none,
// or a pool that reloads at its release only: no schema_paths, or
// reset_db_on_schema_change off). Its prompt offers no load and forbids
// migrating and loading a schema, the slot's recorded schema and
// dirty_schema stay as they were, and a job whose agent gave up with its
// specs red says, after the agent's why, that nothing loaded the merge's
// schema and which keys would, so the deploy's why names what to
// configure.
func TestAResolveWithoutLoadCommandsLoadsNoSchemaAndSaysWhy(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name string
		pool func(p *config.Pool)
		note string
	}{
		{"no prepare and no reset_db", func(p *config.Pool) { p.SchemaPaths = []string{"db/"} },
			"(nothing loaded the merge's schema: talkable/talkable configures neither prepare nor reset_db)"},
		{"a reset_db that runs at release only", func(p *config.Pool) { p.ResetDB = resetCommands },
			"(nothing loaded the merge's schema: talkable/talkable configures no prepare, and its pool's reset_db runs at release only)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResolveFixture(t, func(h *harness) { tc.pool(&h.cfg.Pools[0]) })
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
			want := "the agent gave up: spec/a_spec.rb fails: the test database lacks the merge's schema " + tc.note
			if res.State != staging.ResolveFailed || !strings.HasPrefix(res.Why, want) {
				t.Fatalf("Result = %+v, want failed with %q", res, want)
			}
			p := f.agent.prompts[0]
			if !migrateBan.MatchString(p) || !strings.Contains(p, "or load a schema") || strings.Contains(p, " zsh -lc ") || strings.Contains(p, " exec -- ") {
				t.Errorf("the prompt of a repository without load commands offers a load or allows one:\n%s", p)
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
			// An agent's why as long as a Why keeps (200 runes) is cut so that
			// the note still fits the job's Why (300).
			f.agent.onPrompt = func(a *fakeStagingAgent, _ int, _ string) {
				a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeGaveUp, Why: strings.Repeat("the staging branch's column breaks spec/a_spec.rb ", 5),
					Specs: []string{"spec/a_spec.rb"}, SpecsResult: resolveSpecsFailed})
			}
			res = f.await(f.start(2))
			if res.State != staging.ResolveFailed || !strings.HasPrefix(res.Why, "the agent gave up: the staging branch's column") ||
				!strings.HasSuffix(res.Why, tc.note) || utf8.RuneCountInString(res.Why) > 300 {
				t.Fatalf("Result of a long why = %+v, want failed, at most 300 runes, ending %q", res, tc.note)
			}
		})
	}
}

// A resolve that offered its agent the load of the merge's schema forgot
// the slot's (forgetSchema): the slot's databases may carry the staging
// branch's schema, loaded and seeded, and a fix job in the PR's slot before
// its next round would run the fixer's specs on it. A fix job whose slot's
// recorded schema is unknown or dirty reloads its databases before the
// fixer starts, as magnum open's claim does (ensureSchema:
// Slots.EnsureSchema, in a pool that reloads a slot's databases on a schema
// change), and the fix.start event says what it did. A slot whose schema is
// recorded and clean is not reloaded, and a job that claimed its slot loads
// it once, at the claim.
func TestAFixJobReloadsTheDatabasesThatAResolveLeftUnknown(t *testing.T) {
	storetest.Parallel(t)
	const loaded = "loaded the schema of c3c3c3c (the schema its databases carry is unknown)"
	t.Run("after a resolve that loaded a schema", func(t *testing.T) {
		git := &fixGit{}
		f := newResolveFixture(t, lazyPool, func(h *harness) {
			h.cfg.Pools[0].Prepare = nil
			h.d.Git = git
		})
		git.setHead(f.head)
		pr := f.reviewed()
		h := f.h
		if err := h.sl.setSchema(h.ctx, h.slot("review1").ID, "base", f.head); err != nil {
			t.Fatal(err)
		}
		f.resolves("a = 2\nb = 1\n")
		if res := f.await(f.start(1)); res.State != staging.ResolveDone {
			t.Fatalf("Result = %+v, want done", res)
		}
		if sl := h.slot("review1"); sl.SchemaFP != nil {
			t.Fatalf("the resolve kept the slot's schema %q", deref(sl.SchemaFP))
		}
		recordReviewResult(h, pr, map[string]any{"event": "COMMENTED", "findings": map[string]int{"P2": 1}})
		h.sl.mu.Lock()
		h.sl.ensureNote = loaded
		h.sl.mu.Unlock()
		var reloadedFirst atomic.Bool
		fixer(h, git, "", func(run store.Run) string {
			reloadedFirst.Store(slices.Contains(h.sl.all(), "ensure_schema:review1"))
			return fixReport(run.ID, "nothing", fixReplied, "none")
		})
		id := h.fix(FixPayload{})
		h.handle()
		h.wantDone(id)
		if n := h.ag.count("submit:claude-fix:"); n != 1 {
			t.Fatalf("fixer prompts = %d, want 1: %v", n, h.ag.all())
		}
		if !reloadedFirst.Load() {
			t.Errorf("the fixer started before the slot's databases were reloaded: slot calls %v", h.sl.all())
		}
		if ev, ok := h.fixEvent("fix.start"); !ok || !strings.HasSuffix(ev.Message, "; "+loaded) {
			t.Errorf("fix.start = %q, %v; want it to end with %q", ev.Message, ok, loaded)
		}
	})
	for _, tc := range []struct {
		name         string
		dirty, loads bool
	}{
		{"a slot whose schema is recorded and clean", false, false},
		{"a slot whose schema is recorded but dirty", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, git := fixHarness(t, lazyPool)
			fixablePR(h, "zhuravel", map[string]int{"P2": 1})
			if err := h.sl.setSchema(h.ctx, h.slot("review1").ID, "base", fixHead); err != nil {
				t.Fatal(err)
			}
			if err := h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("dirty_schema", tc.dirty) }); err != nil {
				t.Fatal(err)
			}
			// EnsureSchema finds the databases at the checkout's schema: it
			// loads nothing, and the fix.start event says nothing of it.
			h.sl.mu.Lock()
			h.sl.ensureNote = "schema unchanged since a1a1a1a: no reset"
			h.sl.mu.Unlock()
			fixer(h, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
			id := h.fix(FixPayload{})
			h.handle()
			h.wantDone(id)
			if n := h.ag.count("submit:claude-fix:"); n != 1 {
				t.Fatalf("fixer prompts = %d, want 1: %v", n, h.ag.all())
			}
			if calls := h.sl.all(); slices.Contains(calls, "ensure_schema:review1") != tc.loads {
				t.Errorf("reloaded = %v, want %v: %v", !tc.loads, tc.loads, calls)
			}
			if ev, ok := h.fixEvent("fix.start"); !ok || strings.Contains(ev.Message, "schema") {
				t.Errorf("fix.start = %q, %v; want it to say nothing of the schema", ev.Message, ok)
			}
		})
	}
	t.Run("a slot the job claims", func(t *testing.T) {
		h, git := fixHarness(t, lazyPool)
		fixablePR(h, "zhuravel", map[string]int{"P2": 1})
		handBack(h)
		h.sl.mu.Lock()
		h.sl.ensureErr = errors.New("reset_db failed")
		h.sl.mu.Unlock()
		fixer(h, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
		id := h.fix(FixPayload{})
		h.handle()
		h.wantDone(id)
		if n := h.ag.count("submit:claude-fix:"); n != 1 {
			t.Fatalf("fixer prompts = %d, want 1: %v", n, h.ag.all())
		}
		ensures := slices.DeleteFunc(h.sl.all(), func(c string) bool { return c != "ensure_schema:review1" })
		if len(ensures) != 1 {
			t.Errorf("the slot's databases were loaded %d times, want once, at the claim", len(ensures))
		}
	})
}
