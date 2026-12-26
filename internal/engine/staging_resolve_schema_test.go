package engine

import (
	"context"
	"errors"
	"fmt"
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
// the command and its exit status; that each can take several minutes, so
// the agent runs it with the longest time limit its shell allows, and that
// one a time limit cut has not finished (run again with a longer limit, or
// in the background until it finishes, never worked around: an agent's
// shell tool may cut a command after two minutes); it still forbids migrating, and its template has no Rails word.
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
			case !strings.Contains(p, "can take several minutes") || !strings.Contains(p, "the longest time limit your shell allows") ||
				!strings.Contains(p, "has not finished") || !strings.Contains(p, "run it again with a longer limit") ||
				!strings.Contains(p, "or run it in the background and wait for it to finish"):
				t.Errorf("the prompt does not say that a load command takes minutes and that one a time limit cut has not finished:\n%s", p)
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
// why. The record is gone when the agent's prompt is sent, before it can
// load anything, so a job cut after its agent loaded (its deadline, a
// cancel, a restart) never ends with the record kept.
func TestAResolveThatLoadsTheMergesSchemaMakesTheSlotsNextRoundReload(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name    string
		prepare []string // the pool's prepare
		agent   func(f *resolveFixture)
		state   string
		why     string // what the job's Why says ("": anything)
	}{
		{"resolved", []string{"bin/rails db:test:prepare"}, func(f *resolveFixture) { f.resolves("a = 2\nb = 1\n") }, staging.ResolveDone, ""},
		{"gave up", []string{"bin/rails db:test:prepare"}, func(f *resolveFixture) {
			f.agent.onPrompt = func(a *fakeStagingAgent, _ int, _ string) {
				a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeGaveUp, Why: "spec/a_spec.rb fails after the merge",
					Specs: []string{"spec/a_spec.rb"}, SpecsResult: resolveSpecsFailed})
			}
		}, staging.ResolveFailed, "the agent gave up"},
		{"resolved with reset_db's commands", nil, func(f *resolveFixture) { f.resolves("a = 2\nb = 1\n") }, staging.ResolveDone, ""},
		{"cut by its deadline after its agent's prompt", []string{"bin/rails db:test:prepare"}, func(f *resolveFixture) {
			f.resolves("a = 2\nb = 1\n")
			f.agent.mu.Lock()
			f.agent.wait = func(context.Context, time.Time) (bool, error) {
				f.h.advance(resolveRunFor + time.Minute)
				return false, nil
			}
			f.agent.mu.Unlock()
		}, staging.ResolveFailed, "ran over 45 minutes"},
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
			agent := f.agent.onPrompt
			f.agent.onPrompt = func(a *fakeStagingAgent, n int, p string) {
				if sl, err := h.lookupSlot("review1"); err != nil || sl.SchemaFP != nil || !sl.DirtySchema {
					t.Errorf("when the agent's prompt is sent the slot records schema %q, dirty_schema %v (%v); want unknown and set before the agent can load",
						deref(sl.SchemaFP), sl.DirtySchema, err)
				}
				agent(a, n, p)
			}
			res := f.await(f.start(1))
			if res.State != tc.state || !strings.Contains(res.Why, tc.why) {
				t.Fatalf("Result = %+v, want %s: %s", res, tc.state, tc.why)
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
// reset_db_on_schema_change off). So does one whose prepare commands would
// load into a slot that nothing reloads before the PR's next round: a pool
// that reloads at its release only (a prepare that migrates rather than
// reloads would leave the staging branch's migrations there), or a per-PR
// worktree. Its prompt offers no load and forbids migrating and loading a
// schema, the slot's recorded schema and dirty_schema stay as they were,
// and a job whose agent gave up with its specs red says, after the agent's
// why, that nothing loaded the merge's schema and why, so the deploy's why
// names what to configure.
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
		{"a prepare in a pool without schema_paths", func(p *config.Pool) { p.Prepare, p.ResetDB = []string{"bin/worktree-setup"}, resetCommands },
			"(nothing loaded the merge's schema: talkable/talkable configures prepare, but its pool does not reload a slot's databases on a schema change)"},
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
	t.Run("a per-PR worktree", func(t *testing.T) {
		h := newHarness(t, lazyPool, func(h *harness) { h.cfg.Pools[0].Prepare = []string{"bin/rails db:test:prepare"} })
		perPR := store.Slot{Name: "talkable-pr-2", Kind: store.SlotKindPerPR}
		if commands, _ := h.e.resolveLoads("talkable/talkable", perPR); len(commands) > 0 {
			t.Errorf("a per-PR worktree is offered the load %q", commands)
		}
		const want = "slot talkable-pr-2 is a per-PR worktree: no round reloads its databases on a schema change"
		if why := h.e.noLoadWhy("talkable/talkable", perPR); why != want {
			t.Errorf("noLoadWhy = %q, want %q", why, want)
		}
		if commands, _ := h.e.resolveLoads("talkable/talkable", store.Slot{Name: "review1", Kind: store.SlotKindPool}); len(commands) != 1 {
			t.Errorf("a slot of the same pool is offered %q, want its prepare", commands)
		}
	})
}

// A give-up whose specs passed gave up for another reason than the schema
// (the two sides contradict each other): its Why is the agent's alone, with
// no note that nothing loaded the merge's schema, though the repository
// configures no load command.
func TestAGiveUpWhoseSpecsPassedSaysNothingOfTheSchema(t *testing.T) {
	storetest.Parallel(t)
	f := newResolveFixture(t)
	f.reviewed()
	const why = "the PR sets the limit to 5 and the staging branch to 10, which no reading of their intent reconciles"
	f.agent.onPrompt = func(a *fakeStagingAgent, _ int, _ string) {
		a.result(f.h.t, resolveResultFile{Outcome: resolveOutcomeGaveUp, Why: why, Specs: []string{"spec/a_spec.rb"}, SpecsResult: resolveSpecsPassed})
	}
	if res := f.await(f.start(1)); res.State != staging.ResolveFailed || res.Why != "the agent gave up: "+why {
		t.Fatalf("Result = %+v, want failed with the agent's why alone", res)
	}
}

// A resolve that offered its agent the load of the merge's schema forgot
// the slot's (forgetSchema): the slot's databases may carry the staging
// branch's schema, loaded and seeded, and a fix job in the PR's slot before
// its next round would run the fixer's specs on it. A fix job whose slot's
// recorded schema is unknown or dirty reloads its databases before the
// fixer starts, as magnum open's claim does (ensureSchema:
// Slots.EnsureSchema, in a pool that reloads a slot's databases on a schema
// change), and the fix.start event says what it did: a slot whose schema is
// recorded but dirty, and one whose schema a round's failed reload left
// unknown, dirty_schema clear. A slot whose schema is recorded and clean is
// not reloaded, and a job that claimed its slot loads it once, at the claim.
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
		fp           string // the slot's recorded schema ("": unknown)
		dirty, loads bool
		loaded       bool // EnsureSchema loads (the fix.start event says so), else it finds the checkout's schema
	}{
		{"a slot whose schema is recorded and clean", "base", false, false, false},
		{"a slot whose schema is recorded but dirty", "base", true, true, false},
		// A round's reload that failed leaves the schema unknown with
		// dirty_schema clear.
		{"a slot whose schema is unknown but not dirty", "", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, git := fixHarness(t, lazyPool)
			fixablePR(h, "zhuravel", map[string]int{"P2": 1})
			if err := h.sl.setSchema(h.ctx, h.slot("review1").ID, tc.fp, fixHead); err != nil {
				t.Fatal(err)
			}
			if err := h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("dirty_schema", tc.dirty) }); err != nil {
				t.Fatal(err)
			}
			// EnsureSchema loads the checkout's schema, or finds the databases
			// at it: then it loads nothing, and the fix.start event says
			// nothing of it.
			h.sl.mu.Lock()
			h.sl.ensureNote = "schema unchanged since a1a1a1a: no reset"
			if tc.loaded {
				h.sl.ensureNote = loaded
			}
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
			if reloadedFirst.Load() != tc.loads {
				t.Errorf("reloaded before the fixer started = %v, want %v: %v", !tc.loads, tc.loads, h.sl.all())
			}
			ev, ok := h.fixEvent("fix.start")
			switch {
			case tc.loaded && (!ok || !strings.HasSuffix(ev.Message, "; "+loaded)):
				t.Errorf("fix.start = %q, %v; want it to end with %q", ev.Message, ok, loaded)
			case !tc.loaded && (!ok || strings.Contains(ev.Message, "schema")):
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

// A fix job that merges the PR's parent first, in a slot whose databases a
// resolve left unknown and dirty: the merge changes no schema file, so the
// parent merge loads nothing (parentSchema), and the job has not loaded the
// slot yet. The reload before the fixer (fix.schema) still runs, once,
// after the merge is told and before the fixer starts, and the fix.start
// event says what it did.
func TestAFixJobWhoseParentMergeChangesNoSchemaStillReloadsAResolvesSlot(t *testing.T) {
	storetest.Parallel(t)
	const loaded = "loaded the schema of c3c3c3c (the schema its databases carry is unknown)"
	h, mg := mergeHarness(t, withFixerApp, lazyPool)
	fixablePR(h, "zhuravel", map[string]int{"P2": 1})
	mg.behind = true // mg.schema is empty: the merge changes no schema path
	// unknown and dirty, as a resolve's forgetSchema leaves it
	if err := h.sl.setSchema(h.ctx, h.slot("review1").ID, "", fixHead); err != nil {
		t.Fatal(err)
	}
	if err := h.st.UpdateSlotFields(h.ctx, h.slot("review1").ID, func(u *store.SlotUpdate) { u.Set("dirty_schema", true) }); err != nil {
		t.Fatal(err)
	}
	var afterTheMerge atomic.Bool
	h.sl.mu.Lock()
	h.sl.ensureNote = loaded
	h.sl.onEnsure = func(context.Context) error {
		_, told := h.fixEvent("fix.parent_merged")
		afterTheMerge.Store(told)
		return nil
	}
	h.sl.mu.Unlock()
	var reloadedFirst atomic.Bool
	fixer(h, mg.fixGit, fixPushed, func(run store.Run) string {
		reloadedFirst.Store(slices.Contains(h.sl.all(), "ensure_schema:review1"))
		return fixReport(run.ID, "b2b2b2b Fix the total (review comment 4100000001)", fixOneFixed, "none")
	})
	id := h.fix(FixPayload{})
	h.handle()
	h.wantDone(id)
	if n := h.ag.count("submit:claude-fix:"); n != 1 {
		t.Fatalf("fixer prompts = %d, want 1: %v", n, h.ag.all())
	}
	if ev, ok := h.fixEvent("fix.parent_merged"); !ok || strings.Contains(ev.Message, "schema") {
		t.Errorf("fix.parent_merged = %q, %v; want the merge told, saying nothing of the schema", ev.Message, ok)
	}
	if ensures := slices.DeleteFunc(h.sl.all(), func(c string) bool { return c != "ensure_schema:review1" }); len(ensures) != 1 {
		t.Fatalf("the slot's databases were loaded %d times, want once, before the fixer", len(ensures))
	}
	if !afterTheMerge.Load() || !reloadedFirst.Load() {
		t.Errorf("the reload ran after the parent merge %v, before the fixer %v; want both (fix.schema)", afterTheMerge.Load(), reloadedFirst.Load())
	}
	if ev, ok := h.fixEvent("fix.start"); !ok || !strings.Contains(ev.Message, "; "+loaded+"; on magnum's merge of master") {
		t.Errorf("fix.start = %q, %v; want it to say %q before the merge", ev.Message, ok, loaded)
	}
}

// `magnum abort` cancels a fix job's context, and so does the daemon's
// stop. A reload of the slot's databases before the fixer (fixSchema) that
// the cancel cuts is no load that failed, which the fixer would start
// after: fixSchema returns the cancel, the fix.schema step ends
// interrupted, no slot.schema_reset_failed warning is written, and the
// fixer does not start.
func TestAFixJobWhoseReloadIsCancelledStartsNoFixer(t *testing.T) {
	storetest.Parallel(t)
	h, git := fixHarness(t, lazyPool)
	pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
	if err := h.sl.setSchema(h.ctx, h.slot("review1").ID, "", fixHead); err != nil { // unknown: fixSchema reloads
		t.Fatal(err)
	}
	h.sl.mu.Lock()
	h.sl.onEnsure = func(ctx context.Context) error {
		h.e.mu.Lock()
		rh := h.e.rounds[pr.ID]
		h.e.mu.Unlock()
		if rh == nil {
			return errors.New("no reservation holds the PR")
		}
		rh.cancel() // what an abort and the daemon's stop do to the job's context
		<-ctx.Done()
		return fmt.Errorf("reset_db: %w", ctx.Err())
	}
	h.sl.mu.Unlock()
	fixer(h, git, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
	id := h.fix(FixPayload{})
	h.handle()
	h.wantDone(id)
	if n := h.ag.count("submit:claude-fix:"); n != 0 {
		t.Errorf("fixer prompts = %d after its reload was cancelled, want none: %v", n, h.ag.all())
	}
	rows, err := h.st.DB().QueryContext(h.ctx, "SELECT phase, message FROM events WHERE kind = ? AND step = 'fix.schema' ORDER BY id", store.KindStep)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var steps []string
	for rows.Next() {
		var phase, msg string
		if err := rows.Scan(&phase, &msg); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, phase+": "+msg)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"begin: begin fix.schema", "fail: fix.schema interrupted: reset_db: context canceled"}; !slices.Equal(steps, want) {
		t.Errorf("fix.schema's rows = %q, want %q: the cancel is fixSchema's error", steps, want)
	}
	if evs := h.events("slot.schema_reset_failed"); len(evs) != 0 {
		t.Errorf("slot.schema_reset_failed = %+v: a cancelled reload is no failed one", evs)
	}
}

// On Linux the resolver's agent runs a prepare load line in the user's
// login shell ($SHELL: execx.LoginShell), as a round's readiness runs it
// there, never zsh; a reset_db line keeps mise exec's /bin/sh.
func TestOnLinuxTheResolversLoadLinesRunInTheUsersLoginShell(t *testing.T) {
	storetest.Serial(t) // swaps the host's system and $SHELL
	t.Cleanup(execx.SetHostOS("linux"))
	t.Setenv("SHELL", "/bin/bash")
	h := newHarness(t, lazyPool, func(h *harness) { h.cfg.Pools[0].Prepare = []string{"bin/rails db:test:prepare"} })
	lines := h.e.resolveLoadLines("LOCK", "talkable/talkable", h.slot("review1"))
	if want := []string{"LOCK /bin/bash -lc 'bin/rails db:test:prepare'"}; !slices.Equal(lines, want) {
		t.Fatalf("load lines %q, want %q", lines, want)
	}
}

// A reset_db load line is one the agent's shell runs: it carries the values
// of the slot's env, which no other text of the command shows.
func TestAResetLoadLineCarriesTheValuesOfTheSlotsEnv(t *testing.T) {
	h := newHarness(t, lazyPool, func(h *harness) {
		h.cfg.Pools[0].Prepare = nil
		h.cfg.Pools[0].ResetDB = []string{"bin/rails db:seed"}
		h.cfg.Pools[0].Env = map[string]string{"FAKE_AWS": "1", "NAME": "a b"}
	})
	lines := h.e.resolveLoadLines("LOCK", "talkable/talkable", h.slot("review1"))
	if len(lines) != 1 || !strings.Contains(lines[0], " env FAKE_AWS=1 'NAME=a b' /bin/sh -c 'bin/rails db:seed'") {
		t.Fatalf("load lines %q", lines)
	}
}
