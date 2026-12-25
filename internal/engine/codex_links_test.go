package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The rows of magnum's rounds going by the factory's stack links at once
// (DECISIONS "magnum's rounds go by the factory's stack links at once"):
// tasks A and B of the factory, published as talkable/talkable#1 and #2, B
// stacked on A, so B's PR holds A's code; A's flag in this registry, or a
// linked task's mark, flags B's PR before any round of it runs Codex, with
// no request of the factory's.

// linkFactory is a factory's registry and task folders beside the
// harness's daemon, which reads them through factoryread.
type linkFactory struct {
	h   *harness
	reg *registry.Registry
}

// linksReader is Deps.FactoryLinks over layout l, as FromApp wires it.
func linksReader(l paths.Layout) func(context.Context) (*factoryread.Links, error) {
	return func(ctx context.Context) (*factoryread.Links, error) { return factoryread.ReadLinks(ctx, l) }
}

// withLinks gives the harness a factory registry file and the daemon its
// read of the links (*fx).
func withLinks(fx **linkFactory) func(*harness) {
	return func(h *harness) {
		reg := registrytest.OpenFile(h.t, h.layout.FactoryDB(), registry.Options{Clock: h.clock.Now})
		*fx = &linkFactory{h: h, reg: reg}
		h.d.FactoryLinks = linksReader(h.layout)
	}
}

// linkHarness is newHarness with a factory beside it (withLinks).
func linkHarness(t *testing.T, mods ...func(*harness)) (*harness, *linkFactory) {
	t.Helper()
	var fx *linkFactory
	h := newHarness(t, append([]func(*harness){withLinks(&fx)}, mods...)...)
	return h, fx
}

// task creates a factory task of talkable/talkable.
func (fx *linkFactory) task(key string) registry.Task {
	fx.h.t.Helper()
	t, err := fx.reg.CreateTask(fx.h.ctx, registry.Task{JiraKey: key, Kind: "bug", Repo: "talkable/talkable", Title: key + " title",
		State: registry.TaskActive, Stage: "investigate", Branch: "zhuravel-" + key})
	if err != nil {
		fx.h.t.Fatal(err)
	}
	return t
}

// published makes task t the factory's work of talkable/talkable#n.
func (fx *linkFactory) published(t registry.Task, n int) {
	fx.h.t.Helper()
	if err := fx.reg.LinkPR(fx.h.ctx, registry.PRLink{TaskID: t.ID, Repo: "talkable/talkable", Number: n, Branch: t.Branch}); err != nil {
		fx.h.t.Fatal(err)
	}
	if err := fx.reg.TransitionTask(fx.h.ctx, t.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", n) }); err != nil {
		fx.h.t.Fatal(err)
	}
}

// file writes name in task id's folder.
func (fx *linkFactory) file(id int64, name, text string) {
	fx.h.t.Helper()
	dir := fx.h.layout.FactoryTaskDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fx.h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		fx.h.t.Fatal(err)
	}
}

// held writes the links of b stacked on a in both held.json files.
func (fx *linkFactory) held(b, a registry.Task) {
	fx.file(b.ID, "held.json", fmt.Sprintf(`[{"on": %d, "key": %q, "head": "a1", "at": "2026-10-05T09:00:00Z"}]`, a.ID, a.JiraKey))
	fx.file(a.ID, "held.json", fmt.Sprintf(`[{"on": %d, "key": %q, "head": "", "above": true, "at": "2026-10-05T09:00:00Z"}]`, b.ID, b.JiraKey))
}

// stacked writes b's stack on a (stack.json) and both links.
func (fx *linkFactory) stacked(b, a registry.Task) {
	fx.file(b.ID, "stack.json", fmt.Sprintf(`{"on": %d, "key": %q, "base": "a1", "stacked": "2026-10-05T09:00:00Z"}`, a.ID, a.JiraKey))
	fx.held(b, a)
}

// stackRequest records the factory's done request that stacked b on a,
// and nothing else.
func (fx *linkFactory) stackRequest(b, a registry.Task) {
	fx.h.t.Helper()
	id, err := fx.reg.EnqueueRequest(fx.h.ctx, "stack", map[string]any{"TaskID": b.ID, "On": a.ID, "Surface": "screen"})
	if err != nil {
		fx.h.t.Fatal(err)
	}
	if err := fx.reg.CompleteRequest(fx.h.ctx, id, registry.RequestDone, "stacked"); err != nil {
		fx.h.t.Fatal(err)
	}
}

// mark marks task t never for Codex, with the event every mark writes, at
// the harness's clock.
func (fx *linkFactory) mark(t registry.Task) {
	fx.h.t.Helper()
	if err := fx.reg.TransitionTask(fx.h.ctx, t.ID, nil, "", func(u *registry.TaskUpdate) { u.Set("codex_never", true) }); err != nil {
		fx.h.t.Fatal(err)
	}
	if err := fx.reg.AppendEvent(fx.h.ctx, t.ID, "codex_never", registry.PhaseInfo, "a Codex refusal; Codex never works on "+t.JiraKey+" again"); err != nil {
		fx.h.t.Fatal(err)
	}
}

// pair is A and B, published as #1 and #2, B stacked on A.
func (fx *linkFactory) pair(ka, kb string) (a, b registry.Task) {
	a, b = fx.task(ka), fx.task(kb)
	fx.published(a, 1)
	fx.published(b, 2)
	fx.stacked(b, a)
	return a, b
}

// runsKind reports whether one of roles runs on kind.
func runsKind(roles []config.Role, kind string) bool {
	return slices.ContainsFunc(roles, func(r config.Role) bool { return r.AgentKind() == kind })
}

// wantFallbackRound fails unless round i ran no Codex role, with
// claude-judge as judge.
func (h *harness) wantFallbackRound(i int) {
	h.t.Helper()
	in := h.rd.all()[i]
	if runsKind(in.Roles, config.KindCodex) || !slices.Contains(roleNames(in.Roles), "claude-judge") {
		h.t.Fatalf("round %d's roles = %v, want no Codex role and claude-judge", i, roleNames(in.Roles))
	}
}

// wantCodexRound fails unless round i ran its Codex roles.
func (h *harness) wantCodexRound(i int) {
	h.t.Helper()
	in := h.rd.all()[i]
	if !slices.Contains(roleNames(in.Roles), "codex-judge") || !slices.Contains(roleNames(in.Roles), "codex-review") {
		h.t.Fatalf("round %d's roles = %v, want the Codex roles", i, roleNames(in.Roles))
	}
}

// wantLinkFlag fails unless PR #n has its own flag through the links,
// naming what.
func (h *harness) wantLinkFlag(n int, what string) CodexFlag {
	h.t.Helper()
	f, ok := h.flagOf(n)
	if !ok || f.By != linkFlagBy || f.Kind != config.KindCodex || f.Fallback != "claude-judge" || !strings.Contains(f.Detail, what) {
		h.t.Fatalf("#%d's flag = %+v, %v, want its own through the factory's links, naming %s", n, f, ok, what)
	}
	return f
}

// Row (a): A's PR flagged in this registry, B's not: B's next round starts
// with no Codex role and claude-judge, B's PR has its own flag naming A's
// PR, and no request of the factory's was needed. The control: A not
// flagged, B's round has its Codex roles.
func TestAStackedPRWhoseLinkedPRIsFlaggedRunsWithoutCodexAtOnce(t *testing.T) {
	h, fx := linkHarness(t)
	fx.pair("PR-12950", "PR-12951")
	h.queuedPR(2, "b1")
	h.rawFlag(1)
	h.advance(5 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 1)
	h.wantFallbackRound(0)
	h.wantLinkFlag(2, "talkable/talkable#1, a PR the factory's stacks link it to, is flagged")
	if evs := h.events("pr.codex_flagged"); len(evs) != 1 || !strings.Contains(evs[0].Message, "through the factory's stack links") {
		t.Fatalf("flag events %+v, want one, through the links", evs)
	}
	var reqs int
	if err := h.st.DB().QueryRowContext(h.ctx, "SELECT COUNT(*) FROM requests").Scan(&reqs); err != nil || reqs != 0 {
		t.Fatalf("%d requests (%v), want none: the flag needed no request of the factory's", reqs, err)
	}

	g, gx := linkHarness(t)
	gx.pair("PR-12952", "PR-12953")
	g.queuedPR(2, "b1")
	g.advance(5 * time.Minute)
	g.tick()
	reqWantRounds(t, g, 1)
	g.wantCodexRound(0)
	if _, ok := g.flagOf(2); ok {
		t.Fatal("B is flagged with A unflagged")
	}
}

// Row (b): the link held by held.json alone (B once stacked on A, its
// stack.json gone), and by the factory's stack history alone (both files
// gone): as row (a).
func TestALinkOnlyHeldJSONOrTheHistoryHoldsFlagsTheStackedPR(t *testing.T) {
	storetest.Parallel(t)
	for _, only := range []string{"held.json", "history"} {
		t.Run(only, func(t *testing.T) {
			h, fx := linkHarness(t)
			a, b := fx.task("PR-12954"), fx.task("PR-12955")
			fx.published(a, 1)
			fx.published(b, 2)
			if only == "held.json" {
				fx.held(b, a)
			} else {
				fx.stackRequest(b, a)
			}
			h.queuedPR(2, "b1")
			h.rawFlag(1)
			h.advance(5 * time.Minute)
			h.tick()
			reqWantRounds(t, h, 1)
			h.wantFallbackRound(0)
			h.wantLinkFlag(2, "talkable/talkable#1")
		})
	}
}

// Row (c): a linked task with no PR, marked never for Codex, flags B's PR
// naming its key; and B's own task's mark flags B's PR at once.
func TestATaskMarkFlagsTheStackedPRAtOnce(t *testing.T) {
	h, fx := linkHarness(t)
	a, b := fx.task("PR-12956"), fx.task("PR-12957")
	fx.published(b, 2)
	fx.stacked(b, a)
	fx.mark(a)
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 1)
	h.wantFallbackRound(0)
	h.wantLinkFlag(2, "PR-12956, a task the factory's stacks link it to, is marked never for Codex")

	g, gx := linkHarness(t)
	own := gx.task("PR-12958")
	gx.published(own, 2)
	gx.mark(own)
	g.queuedPR(2, "b1")
	g.wantLinkFlag(2, "the factory's task PR-12958, which this PR is the work of, is marked never for Codex")
}

// factoryServes makes talkable/talkable a repository the factory serves.
func factoryServes(h *harness) {
	h.cfg.Factory.Repos = append(h.cfg.Factory.Repos, config.FactoryRepo{Repo: "talkable/talkable"})
}

// Row (d): while the links cannot be read, B's round does not start, and
// its wait names what cannot be read: a factory registry that is no
// database (for the PRs of the repositories the factory serves), or a
// held.json on B's walk that does not parse. No caller gets a Codex role
// meanwhile, the fallback judge's included. Once both read clean, the round
// starts with its Codex roles.
func TestAStackedPRWaitsWhileTheFactorysLinksCannotBeRead(t *testing.T) {
	storetest.Parallel(t)
	t.Run("factory.db", func(t *testing.T) {
		h := newHarness(t, factoryServes, func(h *harness) { h.d.FactoryLinks = linksReader(h.layout) })
		path := h.layout.FactoryDB()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not a database, and long enough to have a header of sixteen bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		h.queuedPR(2, "b1")
		h.advance(5 * time.Minute)
		h.tick()
		h.wantLinksWait(2, "the factory's registry")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		registrytest.Seed(t, path)
		h.tick()
		reqWantRounds(t, h, 1)
		h.wantCodexRound(0)
	})
	t.Run("held.json", func(t *testing.T) {
		h, fx := linkHarness(t)
		a, _ := fx.pair("PR-12960", "PR-12961")
		fx.file(a.ID, "held.json", `[{"on": `)
		h.queuedPR(2, "b1")
		h.advance(5 * time.Minute)
		h.tick()
		h.wantLinksWait(2, "PR-12960's held.json cannot be read (held.json does not parse")
		h.wantLinksWait(2, "moving that file aside lifts the wait")
		fx.file(a.ID, "held.json", `[]`)
		h.tick()
		reqWantRounds(t, h, 1)
		h.wantCodexRound(0)
	})
	t.Run("not a factory repository", func(t *testing.T) {
		h := newHarness(t, func(h *harness) { h.d.FactoryLinks = linksReader(h.layout) })
		path := h.layout.FactoryDB()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("not a database, and long enough to have a header of sixteen bytes"), 0o600); err != nil {
			t.Fatal(err)
		}
		h.queuedPR(2, "b1")
		h.advance(5 * time.Minute)
		h.tick()
		reqWantRounds(t, h, 1) // the read cannot rule out only the factory's repositories' PRs
		h.wantCodexRound(0)
	})
}

// wantLinksWait fails unless PR #n waits, queued, with no round started,
// its wait naming what, and no caller gets a Codex role for it: the
// roles (with the fallback judge), the setup's, a Codex fixer's start.
func (h *harness) wantLinksWait(n int, what string) {
	h.t.Helper()
	reqWantRounds(h.t, h, 0)
	pr := h.wantState(n, store.PRQueued)
	if g, _ := h.getKV(store.KVPRGate(pr.ID)); !strings.Contains(g, what) {
		h.t.Fatalf("#%d's wait %q, want it naming %q", n, g, what)
	}
	if roles := h.e.rolesForPR(h.ctx, &h.cfg.Watches[0], pr.ID); runsKind(roles, config.KindCodex) ||
		!slices.Contains(roleNames(roles), "claude-judge") {
		h.t.Fatalf("rolesForPR while unread = %v, want no Codex role and the fallback judge", roleNames(roles))
	}
	if _, _, serr := h.e.setupRoles(h.ctx, &h.cfg.Watches[0], pr.ID); serr == nil || !strings.Contains(serr.Error(), what) {
		h.t.Fatalf("setupRoles while unread = %v, want the setup refused naming %q", serr, what)
	}
	codex := config.Role{Name: "codex-fixer", Kind: config.KindCodex}
	if err := h.e.flaggedRole(h.ctx, "talkable/talkable#2", pr.ID, codex); err == nil || !strings.Contains(err.Error(), what) {
		h.t.Fatalf("flaggedRole of a Codex role while unread = %v, want it refused naming %q", err, what)
	}
	if _, ok := h.flagOf(n); ok {
		h.t.Fatalf("#%d got a flag of its own from a read that failed", n)
	}
}

// getKV reads a registry value.
func (h *harness) getKV(key string) (string, bool) {
	h.t.Helper()
	v, ok, err := h.st.GetKV(h.ctx, key)
	if err != nil {
		h.t.Fatal(err)
	}
	return v, ok
}

// Row (e): with no factory registry, every PR runs as before, those of the
// repositories the factory serves too (a missing registry is no factory,
// never a read that fails), and the links cost one stat each time they are
// read: once per tick, and once at the round's setup.
func TestWithNoFactoryEveryPRRunsAsBefore(t *testing.T) {
	var reads atomic.Int32
	h := newHarness(t, factoryServes, func(h *harness) {
		read := linksReader(h.layout)
		h.d.FactoryLinks = func(ctx context.Context) (*factoryread.Links, error) {
			reads.Add(1)
			return read(ctx)
		}
	})
	h.queuedPR(2, "b1")
	before := reads.Load()
	h.advance(5 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 1)
	h.wantCodexRound(0)
	if n := reads.Load() - before; n > 2 {
		t.Fatalf("%d reads of the links in a tick with one round, want at most 2 (the tick's, the setup's)", n)
	}
	if _, err := os.Stat(h.layout.FactoryDB()); !os.IsNotExist(err) {
		t.Fatalf("the read made a factory registry: %v", err)
	}
}

// Fresh at the start (item 1e): A is flagged after the tick read B's links
// (its dispatch found B unflagged) and before B's round chose its roles,
// in the same tick: the setup reads the links again, and the round runs
// without Codex.
func TestARoundsSetupReadsTheLinksAgain(t *testing.T) {
	h, fx := linkHarness(t)
	fx.pair("PR-12976", "PR-12977")
	h.queuedPR(2, "b1")
	h.advance(5 * time.Minute)
	gate, started := make(chan struct{}), make(chan struct{}, 1)
	h.sl.mu.Lock()
	h.sl.checkoutGate, h.sl.checkoutStarted = gate, started
	h.sl.mu.Unlock()
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("B's round never reached its checkout")
	}
	if _, ok := h.flagOf(2); ok {
		t.Fatal("B is flagged before A is")
	}
	h.rawFlag(1) // after the tick's read, before the setup's
	close(gate)
	h.settle()
	reqWantRounds(t, h, 1)
	h.wantFallbackRound(0)
	h.wantLinkFlag(2, "talkable/talkable#1")
}

// Row (f): with a Codex role on B and A flagged, the fix start and the
// staging resolver refuse it at once through the link; the forced review of
// B is refused without a fallback judge, and runs with claude-judge with
// one.
func TestTheFixerTheResolverAndTheForcedReviewGoByTheLink(t *testing.T) {
	var fx *linkFactory
	h, hgit := fixHarness(t, codexFixRole, withLinks(&fx))
	fx.pair("PR-12962", "PR-12963")
	pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
	h.rawFlag(1)
	fixer(h, hgit, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
	id := h.fix(FixPayload{})
	h.handle()
	if r := h.request(id); r.State != store.RequestFailed || !strings.Contains(store.Deref(r.Result), "claude-fix runs on Codex, and the PR is flagged") {
		t.Fatalf("magnum fix of B = %s %q, want it refused through the link", r.State, store.Deref(r.Result))
	}
	if h.ag.count("submit:") != 0 {
		t.Fatal("a Codex fixer started on B")
	}
	h.wantLinkFlag(2, "talkable/talkable#1")
	if _, err := h.e.resolveRole(h.ctx, "talkable/talkable", pr.Number, 10*time.Minute); err == nil ||
		!strings.Contains(err.Error(), "claude-fix runs on Codex, and the PR is flagged") {
		t.Fatalf("the staging resolver's role on B = %v, want it refused through the link", err)
	}

	g, gx := linkHarness(t, noFallback)
	gx.pair("PR-12964", "PR-12965")
	g.reviewedPR(2, "b1")
	g.rawFlag(1)
	rid := g.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}})
	g.handle()
	if r := g.request(rid); r.State != store.RequestFailed || !strings.Contains(store.Deref(r.Result), "talkable/talkable#1, a PR the factory's stacks link") {
		t.Fatalf("magnum review of B without a fallback = %s %q, want it refused through the link", r.State, store.Deref(r.Result))
	}

	k, kx := linkHarness(t)
	kx.pair("PR-12966", "PR-12967")
	k.reviewedPR(2, "b1")
	k.rawFlag(1)
	rid = k.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}})
	k.tick()
	if r := k.request(rid); r.State == store.RequestFailed {
		t.Fatalf("magnum review of B with a fallback = %s %q", r.State, store.Deref(r.Result))
	}
	reqWantRounds(t, k, 2)
	k.wantFallbackRound(1)
}

// Row (g): a clear stands. After `magnum codex-flag clear` of B, flagged
// through the link, B's next round has its Codex roles; a flag of A's set
// after the clear flags B again.
func TestAClearOfALinkedFlagStands(t *testing.T) {
	h, fx := linkHarness(t)
	fx.pair("PR-12968", "PR-12969")
	h.reviewedPR(2, "b1")
	h.rawFlag(1)
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b2"}) // the push's eligibility reads B's flag: through the link
	h.wantLinkFlag(2, "talkable/talkable#1")
	h.advance(time.Minute)
	id := h.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, Clear: true})
	h.handle()
	if r := h.request(id); r.State != store.RequestDone || !strings.Contains(store.Deref(r.Result), ClearStandsWords) {
		t.Fatalf("clear = %s %q, want it done, saying the clear stands", r.State, store.Deref(r.Result))
	}
	h.advance(30 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 2)
	h.wantCodexRound(1)
	if _, ok := h.flagOf(2); ok {
		t.Fatal("B is flagged again by the link its clear passed over")
	}

	h.advance(time.Minute)
	if err := h.st.DeleteKV(h.ctx, store.KVPRCodexFlag(h.pr(1).ID)); err != nil {
		t.Fatal(err)
	}
	h.rawFlag(1) // A flagged again, after B's clear
	h.advance(time.Minute)
	reqPoll(h, prSpec{n: 2, head: "b3"})
	h.wantLinkFlag(2, "talkable/talkable#1")
}

// Row (h): B's round runs a Codex reviewer when A is flagged: the next tick
// ends it, nothing of it posts, B is flagged and goes back in line, and its
// next round runs without Codex. A round of B with no Codex role goes on.
func TestARoundInFlightEndsWhenItsLinkFlagsIt(t *testing.T) {
	h, fx := linkHarness(t)
	fx.pair("PR-12970", "PR-12971")
	pr := h.runningRound(2, "b1", false)
	h.wantCodexRound(0)
	h.rawFlag(1)
	if err := h.e.Tick(h.ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); h.e.roundActive(pr.ID); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(deadline) {
			h.rd.mu.Lock()
			close(h.rd.gate) // the round ends, so the test does
			h.rd.mu.Unlock()
			t.Fatal("B's Codex round runs on after its link flagged B")
		}
	}
	h.settle()
	h.wantLinkFlag(2, "talkable/talkable#1")
	cur := h.wantState(2, store.PRQueued)
	if deref(cur.LastError) != "" { // its fallback judge reviews it
		t.Fatalf("B's last error %q", deref(cur.LastError))
	}
	if evs := h.events("round.stopped"); len(evs) != 1 || !strings.Contains(evs[0].Message, "its round ran Codex while the PR was flagged") ||
		!strings.Contains(evs[0].Message, "nothing of it posts") {
		t.Fatalf("round.stopped events %+v", evs)
	}
	if deref(cur.ReviewedSHA) != "" {
		t.Fatal("the stopped round's review was recorded")
	}
	h.rd.mu.Lock()
	h.rd.gate = nil
	h.rd.mu.Unlock()
	h.advance(10 * time.Minute)
	h.tick()
	reqWantRounds(t, h, 2)
	h.wantFallbackRound(1)

	// B flagged already: its round runs with claude-judge alone, and a tick
	// while it runs lets it go on.
	g, gx := linkHarness(t)
	gx.pair("PR-12972", "PR-12973")
	g.open(prSpec{n: 1, head: "base1"})
	g.startup()
	g.tick() // #1 baseline
	g.rawFlag(1)
	g.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "b1"})
	g.tick() // #2 queued, flagged through the link
	g.advance(time.Hour)
	g.rd.mu.Lock()
	g.rd.gate = make(chan struct{})
	g.rd.mu.Unlock()
	if err := g.e.Tick(g.ctx); err != nil {
		t.Fatal(err)
	}
	g.awaitRound(0)
	gpr := g.pr(2)
	g.wantFallbackRound(0)
	if err := g.e.Tick(g.ctx); err != nil {
		t.Fatal(err)
	}
	if !g.e.roundActive(gpr.ID) {
		t.Fatal("B's round without a Codex role was stopped")
	}
	g.rd.mu.Lock()
	close(g.rd.gate)
	g.rd.mu.Unlock()
	g.settle()
	g.wantState(2, store.PRReviewed)
}

// Row (j): the factory's request for B after the links flagged B changes
// nothing: the first flag stands, and B has one flag event.
func TestTheFactorysRequestAfterTheLinkFlaggedThePRChangesNothing(t *testing.T) {
	h, fx := linkHarness(t)
	fx.pair("PR-12974", "PR-12975")
	h.queuedPR(2, "b1")
	h.rawFlag(1)
	h.advance(5 * time.Minute)
	h.tick()
	before := h.wantLinkFlag(2, "talkable/talkable#1")
	id := h.enqueue(ReqCodexFlag, CodexFlagPayload{PRTarget: PRTarget{Repo: "talkable/talkable", Number: 2}, By: "the factory",
		Reason: "the factory's task 2 is marked never for Codex: Codex refused its work as a cybersecurity risk", Kind: config.KindCodex})
	h.handle()
	if r := h.request(id); r.State != store.RequestDone || !strings.Contains(store.Deref(r.Result), "the first flag stands") {
		t.Fatalf("the factory's request = %s %q", r.State, store.Deref(r.Result))
	}
	if after, _ := h.flagOf(2); after != before {
		t.Fatalf("B's flag %+v, was %+v", after, before)
	}
	if evs := h.events("pr.codex_flagged"); len(evs) != 1 {
		t.Fatalf("flag events %+v, want one", evs)
	}
}
