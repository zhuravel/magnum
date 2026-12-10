package cli

// What waits on you, from both daemons (needyou.List): the factory daemon's
// needs.json while it runs, the rows the factory screen's home puts in
// NEEDS YOU (tui.HomeNeeds of factory.ScreenData: its tasks, your own PRs),
// and the review daemon's registry as the board's rows read it
// (tui.ReviewNeeds), joined one item per PR (needyou.Merge), each item about
// its PR's title or its task's summary. The PR board's and the factory
// screen's waits lines, the factory screen's count, `magnum needs` and
// `magnum factory status --json`'s needs_you all read it here.

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// readFactoryNeeds is what the factory daemon of pid last listed as waiting
// on you (needs.json); ok is false for no daemon, no record, another pid's
// (a daemon that stopped left it) or one that does not read.
func readFactoryNeeds(l paths.Layout, pid int) ([]needyou.Item, bool) {
	if pid <= 0 {
		return nil, false
	}
	rec, ok, err := factory.ReadNeeds(l)
	if err != nil || !ok || rec.PID != pid {
		return nil, false
	}
	return rec.Items, true
}

// openMagnumQuery is magnum's registry in layout l for a read: query only,
// never created and never migrated (a registry of another schema than this
// build's is not read); nil when there is none or it does not open.
func openMagnumQuery(l paths.Layout) *store.Store {
	if !fsx.Exists(l.DB()) {
		return nil
	}
	st, err := store.OpenWith(l.DB(), store.Options{QueryOnly: true, BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("magnum's registry is at schema %d and this build reads %d", from, to)
	}})
	if err != nil {
		return nil
	}
	return st
}

// needsOf is the list of what waits on you at now: the factory daemon's
// items (factoryOK: they were read) and its home's tasks in NEEDS YOU
// (home's KindTask items, which the factory's registry gives with or
// without its daemon), and what the review daemon's rows say waits on you
// (reviewOK: they were read) with home's own PRs in NEEDS YOU (its KindPR
// items, from magnum's registry), merged; an item without a topic (the fix
// lane names a PR by its key alone) takes its PR's title from the rows.
func needsOf(factoryItems []needyou.Item, factoryOK bool, home []needyou.Item, rows []tui.PRBoardRow, reviewOK bool, now time.Time) needyou.List {
	fside, rside := slices.Clone(factoryItems), tui.ReviewNeeds(rows)
	for _, it := range home {
		if it.Kind == needyou.KindPR {
			rside = append(rside, it)
		} else {
			fside = append(fside, it)
		}
	}
	items := needyou.Merge(fside, rside)
	byPR := make(map[string]tui.PRBoardRow, len(rows))
	for _, r := range rows {
		byPR[needyou.PRKey(r.Owner+"/"+r.Repo, r.Number)] = r
	}
	for i := range items {
		if r, ok := byPR[items[i].PRKey()]; ok && items[i].Topic == "" {
			items[i].Topic = needyou.Topic(r.Title, r.Issue)
		}
	}
	return needyou.List{At: now.UTC(), Factory: factoryOK, Review: reviewOK, Items: items}
}

// needsRefresh is how often a screen reads again the part of what waits on
// you that its own frame does not read: the review daemon's rows on the
// factory screen and on a PR board of one repository, home's rows on the
// PR board.
const needsRefresh = 5 * time.Second

// fresh reports whether a read at at still stands at now (needsRefresh); a
// clock that went back reads again.
func fresh(at, now time.Time) bool {
	return !at.IsZero() && !now.Before(at) && now.Sub(at) < needsRefresh
}

// reviewNeedsRows are the review daemon's rows for what waits on you on a
// screen whose own load does not give them: one board source (prsSource,
// unfiltered) for the screen's life, read at most once per needsRefresh.
// The board's own store serves it; without one (the factory screen) it
// opens magnum's registry for a read (openMagnumQuery) once it exists,
// keeps it, and close closes it.
type reviewNeedsRows struct {
	c *Context

	mu   sync.Mutex
	st   *store.Store
	own  bool // st is its own opening, which close closes
	src  tui.PRBoardSourceFunc
	at   time.Time
	rows []tui.PRBoardRow
	ok   bool
}

// newReviewNeedsRows reads the rows from st, or from its own opening of
// magnum's registry when st is nil.
func newReviewNeedsRows(c *Context, st *store.Store) *reviewNeedsRows {
	return &reviewNeedsRows{c: c, st: st}
}

// read is the rows at now, ok false without a registry or a config, or
// when the read fails.
func (r *reviewNeedsRows) read(ctx context.Context, now time.Time) ([]tui.PRBoardRow, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if fresh(r.at, now) {
		return r.rows, r.ok
	}
	r.at, r.rows, r.ok = now, nil, false
	if r.c.Config == nil {
		return nil, false
	}
	if r.st == nil {
		if r.st = openMagnumQuery(r.c.Layout); r.st == nil {
			return nil, false
		}
		r.own = true
	}
	if r.src == nil {
		r.src = prsSource(r.st, r.c.Config, store.BoardFilter{}, prsSelfLogins(r.c.Config), r.c.Layout)
	}
	rows, err := r.src(ctx)
	r.rows, r.ok = rows, err == nil
	return r.rows, r.ok
}

func (r *reviewNeedsRows) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.own && r.st != nil {
		r.st.Close()
	}
	r.st, r.src, r.own = nil, nil, false
}

// homeNeedsRows are home's rows in NEEDS YOU (tui.HomeNeeds) for what waits
// on you where no frame of the factory screen reads them: the PR board,
// at most once per needsRefresh, and `magnum needs`. It reads them as the
// screen does (factoryScreenSource.homeNeeds), magnum's registry through
// factoryStatusMagnum, but never migrates the factory's registry: one of
// another schema than this build's gives no rows (openFactoryRead).
type homeNeedsRows struct {
	src *factoryScreenSource

	mu    sync.Mutex
	at    time.Time
	items []needyou.Item
}

func newHomeNeedsRows(c *Context) *homeNeedsRows {
	return &homeNeedsRows{src: &factoryScreenSource{c: c, now: inspNow, magnum: factoryStatusMagnum(c.Layout, c.Config)}}
}

// read is home's items while the factory daemon of pid runs (0: none).
func (h *homeNeedsRows) read(ctx context.Context, pid int) []needyou.Item {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.src.now()
	if fresh(h.at, now) {
		return h.items
	}
	h.items, h.at = nil, now
	if !h.src.hasRegistry() && fsx.Exists(h.src.c.Layout.FactoryDB()) {
		reg, err := openFactoryRead(h.src.c.Layout)
		if err != nil {
			return nil
		}
		h.src.setRegistry(reg)
	}
	h.items = h.src.homeNeeds(ctx, pid)
	return h.items
}

// openFactoryRead is the factory's registry for a read that never migrates
// it: a registry of another schema than this build's is not read.
func openFactoryRead(l paths.Layout) (*registry.Registry, error) {
	return registry.Open(l.FactoryDB(), registry.Options{BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("the factory registry is at schema %d and this build reads %d", from, to)
	}})
}

func (h *homeNeedsRows) close() { h.src.close() }

// gatherNeeds is what waits on you now: the running factory daemon's list
// (its pid by the screens' cheap check), home's rows and the review
// daemon's registry st.
func gatherNeeds(ctx context.Context, c *Context, st *store.Store) needyou.List {
	pid := controlSys.FactoryAlive(c.Layout)
	fitems, fok := readFactoryNeeds(c.Layout, pid)
	home := newHomeNeedsRows(c)
	defer home.close()
	rows, rok := newReviewNeedsRows(c, st).read(ctx, inspNow())
	return needsOf(fitems, fok, home.read(ctx, pid), rows, rok, inspNow())
}

// rowsTap keeps the rows of a board source's last load, before any filter
// after it drops some (they delete in place, so it keeps a copy).
type rowsTap struct {
	rows atomic.Pointer[[]tui.PRBoardRow]
}

// wrap is src, keeping the rows of each load that succeeds.
func (t *rowsTap) wrap(src tui.PRBoardSourceFunc) tui.PRBoardSourceFunc {
	return func(ctx context.Context) ([]tui.PRBoardRow, error) {
		rows, err := src(ctx)
		if err == nil {
			kept := slices.Clone(rows)
			t.rows.Store(&kept)
		}
		return rows, err
	}
}

// boardNeeds is the board's PRBoardOptions.Needs: the review daemon's part
// from the rows of the board's own load when it reads every repository
// (tap; the board calls Needs right after its rows), else from its own
// board source on the board's store (review), home's rows (home) and the
// factory daemon's list.
type boardNeeds struct {
	c      *Context
	tap    *rowsTap
	review *reviewNeedsRows
	home   *homeNeedsRows
}

func newBoardNeeds(c *Context, d statusDeps, tap *rowsTap) *boardNeeds {
	return &boardNeeds{c: c, tap: tap, review: newReviewNeedsRows(c, d.Store), home: newHomeNeedsRows(c)}
}

// list is what waits on you now.
func (b *boardNeeds) list(ctx context.Context) needyou.List {
	pid := controlSys.FactoryAlive(b.c.Layout)
	fitems, fok := readFactoryNeeds(b.c.Layout, pid)
	var kept *[]tui.PRBoardRow
	if b.tap != nil {
		kept = b.tap.rows.Load()
	}
	rows, rok := []tui.PRBoardRow(nil), false
	if kept != nil {
		rows, rok = *kept, true
	} else {
		rows, rok = b.review.read(ctx, inspNow())
	}
	return needsOf(fitems, fok, b.home.read(ctx, pid), rows, rok, inspNow())
}

func (b *boardNeeds) close() {
	b.review.close()
	b.home.close()
}

const needsUsage = "[--json]"

func newNeedsCmd(c *Context) *cobra.Command {
	var asJSON bool
	cmd := newCommand(groupInspect, "needs "+needsUsage, "what waits on you, from both daemons, oldest first",
		"Print everything that waits on you, the one list the red line at the top of the PR board and of the factory "+
			"screen counts: what the running factory daemon lists (its toast's \"N need you\": a task's questions or ready "+
			"card, a PR its fix lane holds for your call, your own PR's staging QA, the factory's own blockers), every row "+
			"the factory screen's home puts in NEEDS YOU (a task that waits on you, your own PR whose merge is yours, whose "+
			"CI failed or whose reviewers asked for changes) and what magnum's registry says of the open PRs (an attention "+
			"no fixer works on and no fix in line will take, a thread magnum stopped arguing in, your own PR's verdict or "+
			"staging deploy before the merge, magnum's approval that GitHub still blocks on yours), one item per PR that "+
			"lists each of its waits, the oldest wait first. Each line is how long it has waited (an attention since magnum "+
			"raised it, a stalemate since magnum flagged it), its key, what it is about (its PR's title or its task's "+
			"summary, without a leading tracker key, cut to about 40 characters) and its short wait. "+
			"--json prints the list: at, whether the factory daemon's list was read (factory: false while it does not run) "+
			"and magnum's registry (review), count, and items, each with its key, kind (task, pr, factory), daemon (factory, "+
			"review), line, short wait, each wait of a PR with its lane (waits), words, topic, the fixer's report of a PR "+
			"held for you, its repository, task and PR, and since when it waits.",
		func(pos []string) int { return runNeeds(c, asJSON, pos) })
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// needsJSON is `magnum needs --json`: the list and its count.
type needsJSON struct {
	needyou.List
	Count int `json:"count"`
}

func runNeeds(c *Context, asJSON bool, pos []string) int {
	if len(pos) > 0 {
		return inspUsage(c, "needs", fmt.Sprintf("unexpected argument %q", pos[0]), needsUsage)
	}
	a, err := inspOpenApp(c, false)
	if err != nil {
		return cmdFail(c, "needs", err)
	}
	defer a.Close()
	ctx, cancel := signalContext()
	defer cancel()
	d := newStatusDeps(a, c.Version)
	l := gatherNeeds(ctx, c, d.Store)
	if l.Items == nil {
		l.Items = []needyou.Item{}
	}
	if asJSON {
		if err := writeJSON(c.Stdout, needsJSON{List: l, Count: l.Len()}); err != nil {
			return cmdFail(c, "needs", err)
		}
		return 0
	}
	renderNeeds(c.Stdout, l, inspNow())
	return 0
}

// renderNeeds prints l, one line per item: "  7h12m  example/shop#7
// Upgrade Alpine… · your call (fix)".
func renderNeeds(w io.Writer, l needyou.List, now time.Time) {
	var unread []string
	if !l.Factory {
		unread = append(unread, "the factory daemon's list not read (it does not run)")
	}
	if !l.Review {
		unread = append(unread, "magnum's registry not read")
	}
	switch n := l.Len(); n {
	case 0:
		fmt.Fprintln(w, "nothing waits on you")
	case 1:
		fmt.Fprintln(w, "1 waits on you")
	default:
		fmt.Fprintf(w, "%d wait on you, oldest first\n", n)
	}
	for _, it := range l.Items {
		age := "-"
		if !it.Since.IsZero() {
			age = tui.HumanDuration(now.Sub(it.Since))
		}
		name, wait := it.Parts()
		line := statusSafe(name, 0)
		if it.Topic != "" {
			line += " " + statusSafe(it.Topic, 0)
		}
		if wait != "" {
			line += " · " + statusSafe(wait, 0)
			if lane := it.Lane(); lane != "" {
				line += " (" + lane + ")"
			}
		}
		fmt.Fprintf(w, "  %-7s %s\n", age, line)
	}
	if len(unread) > 0 {
		fmt.Fprintf(w, "note: %s\n", strings.Join(unread, "; "))
	}
}

// needs is what waits on you for a frame of the factory screen: the
// factory daemon of pid's list, its home's rows in NEEDS YOU (home, from
// the frame's own read) and the review daemon's rows, read at most once
// per needsRefresh (review).
func (s *factoryScreenSource) needs(ctx context.Context, pid int, home []needyou.Item) needyou.List {
	fitems, fok := readFactoryNeeds(s.c.Layout, pid)
	rows, rok := s.reviewNeeds().read(ctx, s.now())
	return needsOf(fitems, fok, home, rows, rok, s.now())
}

// reviewNeeds is the screen's one reader of the review daemon's rows.
func (s *factoryScreenSource) reviewNeeds() *reviewNeedsRows {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.review == nil {
		s.review = newReviewNeedsRows(s.c, nil)
	}
	return s.review
}

// homeNeeds is what home puts in NEEDS YOU (tui.HomeNeeds), read as a frame
// reads home (Frame) while the factory daemon of pid runs (0: none), for a
// screen that draws no home; none when nothing can be read.
func (s *factoryScreenSource) homeNeeds(ctx context.Context, pid int) []needyou.Item {
	reg, err := s.registryFor(false)
	if err != nil || reg == nil && s.magnum == nil {
		return nil
	}
	agents, _ := s.agentsStore() // without them, home's rows still say what waits on you
	d, err := factory.ScreenData(ctx, reg, agents, s.now(), time.Time{}, factory.ScreenOptions{Config: s.c.Config, Layout: s.c.Layout,
		DaemonDown: pid == 0, DaemonPID: pid, Magnum: s.magnum})
	if err != nil {
		return nil
	}
	return tui.HomeNeeds(d.Rows)
}
