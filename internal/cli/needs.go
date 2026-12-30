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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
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
	st, err := store.OpenWith(l.DB(), store.Options{QueryOnly: true, MustExist: true, BeforeMigrate: func(from, to int) error {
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
// without its daemon), and what the review daemon's rows and pauses say
// waits on you (review.ok: they were read) with home's own PRs in NEEDS YOU (its KindPR
// items, from magnum's registry, whose words lead the board's), merged;
// homeOK says home was read in full. An item without a topic (the fix
// lane names a PR by its key alone) takes its PR's title from the rows.
func needsOf(factoryItems []needyou.Item, factoryOK bool, home []needyou.Item, homeOK bool, review reviewWaits,
	now time.Time) needyou.List {
	fside, rside := slices.Clone(factoryItems), []needyou.Item(nil)
	for _, it := range home {
		if it.Kind == needyou.KindPR {
			rside = append(rside, it)
		} else {
			fside = append(fside, it)
		}
	}
	rside = append(rside, review.pauses...)
	rside = append(rside, tui.ReviewNeeds(review.rows)...) // after home's: its words of your own PR lead the board's
	items := needyou.Merge(fside, rside)
	byPR := make(map[string]tui.PRBoardRow, len(review.rows))
	for _, r := range review.rows {
		byPR[needyou.PRKey(r.Owner+"/"+r.Repo, r.Number)] = r
	}
	for i := range items {
		if r, ok := byPR[items[i].PRKey()]; ok && items[i].Topic == "" {
			items[i].Topic = needyou.Topic(r.Title, r.Issue)
		}
	}
	return needyou.List{At: now.UTC(), Factory: factoryOK, Review: review.ok, HomeUnread: !homeOK, Items: items}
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

	pausesAt time.Time // the pauses only you can end (waits)
	pauses   []needyou.Item
	pausesOK bool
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
	if !r.open() {
		return nil, false
	}
	if r.src == nil {
		r.src = prsSource(r.st, r.c.Config, store.BoardFilter{}, prsSelfLogins(r.c.Config), r.c.Layout)
	}
	rows, err := r.src(ctx)
	r.rows, r.ok = rows, err == nil
	return r.rows, r.ok
}

// open reports whether it has a config and a registry to read, which it
// opens when it was given none; mu is held.
func (r *reviewNeedsRows) open() bool {
	if r.c.Config == nil {
		return false
	}
	if r.st == nil {
		if r.st = openMagnumQuery(r.c.Layout); r.st == nil {
			return false
		}
		r.own = true
	}
	return true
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
// another schema than this build's (openFactoryRead) gives your own PRs
// alone, and home reads as not read in full.
type homeNeedsRows struct {
	src *factoryScreenSource

	mu    sync.Mutex
	at    time.Time
	items []needyou.Item
	ok    bool
	own   bool
}

func newHomeNeedsRows(c *Context) *homeNeedsRows {
	return &homeNeedsRows{src: &factoryScreenSource{c: c, now: inspNow, magnum: factoryStatusMagnum(c.Layout, c.Config)}}
}

// read is home's items while the factory daemon of pid runs (0: none),
// whether home was read in full (ok: false when its registry is there but
// does not open for a read, its tasks then not read and your own PRs
// read, or the read fails), and whether your own PRs were read (own: false
// when their read failed, whatever the factory's registry).
func (h *homeNeedsRows) read(ctx context.Context, pid int) (items []needyou.Item, ok, own bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.src.now()
	if fresh(h.at, now) {
		return h.items, h.ok, h.own
	}
	h.at = now
	whole := true
	if h.src.heldRegistry() == nil && fsx.Exists(h.src.c.Layout.FactoryDB()) {
		if reg, err := openFactoryRead(h.src.c.Layout); err == nil {
			h.src.setRegistry(reg)
		} else if !errors.Is(err, fs.ErrNotExist) { // moved away since: there is none
			whole = false
		}
	}
	items, ok, own = h.src.homeNeeds(ctx, pid, h.src.heldRegistry())
	h.items, h.ok, h.own = items, ok && whole, own
	return h.items, h.ok, h.own
}

// openFactoryRead is the factory's registry for a read that never migrates
// it and never makes it: a registry of another schema than this build's is
// not read, and a missing one is an fs.ErrNotExist.
func openFactoryRead(l paths.Layout) (*registry.Registry, error) {
	return registry.Open(l.FactoryDB(), registry.Options{MustExist: true, BeforeMigrate: func(from, to int) error {
		return fmt.Errorf("the factory registry is at schema %d and this build reads %d", from, to)
	}})
}

func (h *homeNeedsRows) close() { h.src.close() }

// gatherNeeds is what waits on you now: the running factory daemon's list
// (its pid by the screens' cheap check), home's rows and the review
// daemon's registry st.
func gatherNeeds(ctx context.Context, c *Context, st *store.Store) needyou.List {
	l, _ := gatherNeedsRows(ctx, c, st)
	return l
}

// gatherNeedsRows is gatherNeeds and the review daemon's rows it read,
// which `magnum goto` routes a PR's wait by.
func gatherNeedsRows(ctx context.Context, c *Context, st *store.Store) (needyou.List, []tui.PRBoardRow) {
	r := gatherNeedsRead(ctx, c, st)
	return r.list, r.rows
}

// needsRead is one read of what waits on you (gatherNeedsRead): the list,
// the review daemon's rows it read, and whether home read your own PRs,
// which the list's HomeUnread does not tell apart from a factory registry
// this build does not read.
type needsRead struct {
	list    needyou.List
	rows    []tui.PRBoardRow
	calls   map[string]*tui.QuestionCard // your own PRs' call cards, by needyou.PRKey
	ownRead bool
}

func gatherNeedsRead(ctx context.Context, c *Context, st *store.Store) needsRead {
	pid := controlSys.FactoryAlive(c.Layout)
	fitems, fok := readFactoryNeeds(c.Layout, pid)
	home := newHomeNeedsRows(c)
	defer home.close()
	review := newReviewNeedsRows(c, st)
	defer review.close()
	waits := review.waits(ctx, inspNow())
	hitems, hok, own := home.read(ctx, pid)
	r := needsRead{list: needsOf(fitems, fok, hitems, hok, waits, inspNow()), rows: waits.rows, ownRead: own}
	if calls := home.src.homeCalls.Load(); calls != nil {
		r.calls = *calls
	}
	return r
}

// errReviewUnread is reviewNeedsCount's error when the list could not read
// magnum's registry (the list's Review is false).
var errReviewUnread = errors.New("magnum's registry was not read")

// errOwnUnread is reviewNeedsCount's error when home's read of your own
// PRs failed.
var errOwnUnread = errors.New("your own PRs were not read")

// reviewNeedsCount is the review daemon's part of what waits on you, as
// `magnum needs` shows it: the items of gatherNeeds's list (the same read
// of the same registries and local files, st magnum's; no GitHub, network,
// git or gh) that come from the review daemon; a PR the factory daemon
// lists too is the factory's (needyou.Merge). It fails when magnum's
// registry was not read, when home's read of your own PRs (review waits)
// failed, and when ctx ended before the read did. A factory registry this
// build does not read leaves your own PRs read, so the count stands.
func reviewNeedsCount(ctx context.Context, c *Context, st *store.Store) (int, error) {
	n, err := reviewNeeds(ctx, c, st)
	return n.Count, err
}

// reviewNeeds is reviewNeedsCount's read with the first of its items as
// the alert spool's needs-review.json has them (needs_file.go).
func reviewNeeds(ctx context.Context, c *Context, st *store.Store) (alertspool.Needs, error) {
	r := gatherNeedsRead(ctx, c, st)
	if err := ctx.Err(); err != nil {
		return alertspool.Needs{}, err
	}
	if !r.list.Review {
		return alertspool.Needs{}, errReviewUnread
	}
	if !r.ownRead {
		return alertspool.Needs{}, errOwnUnread
	}
	var n alertspool.Needs
	for _, it := range r.list.Items {
		if it.Daemon != needyou.DaemonReview {
			continue
		}
		if n.Count++; len(n.Items) < alertspool.MaxNeeds {
			n.Items = append(n.Items, reviewNeed(c.Config, it, r.rows, r.calls))
		}
	}
	return n, nil
}

// daemonNeeds gives the review daemon's own engine its count of what waits
// on you (engine.Deps.ReviewNeeds: reviewNeedsCount over the App's
// registry), which its review_needs_you record of the alert spool carries;
// the engine reads it only while the spool is on. A dry run, an engine of
// another app (a tag: a replay, the factory's local review) and a config
// that did not load get none.
func daemonNeeds(c *Context, a *app.App) func(*engine.Deps) {
	return func(d *engine.Deps) {
		if a.DryRun || a.AgentTag != "" || a.Config == nil {
			return
		}
		st := a.Store
		d.ReviewNeeds = func(ctx context.Context) (alertspool.Needs, error) { return reviewNeeds(ctx, c, st) }
	}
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
// factory daemon's list. own keeps, with [board] own_prs = "factory", the
// PRs of yours the last list read (ownOnFactory).
type boardNeeds struct {
	c      *Context
	tap    *rowsTap
	review *reviewNeedsRows
	home   *homeNeedsRows
	own    atomic.Pointer[map[string]bool]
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
	var waits reviewWaits
	if now := inspNow(); kept != nil {
		waits = b.review.waitsWith(ctx, now, *kept, true)
	} else {
		waits = b.review.waits(ctx, now)
	}
	hitems, hok, _ := b.home.read(ctx, pid)
	if b.c.Config.OwnPRsOnFactory() {
		own := ownKeys(b.c.Config, hitems, waits.rows)
		b.own.Store(&own)
	}
	return needsOf(fitems, fok, hitems, hok, waits, inspNow())
}

// ownKeys are your own open PRs among home's items (its own PRs) and the
// rows (ownBoardRow), as needyou.PRKey says them.
func ownKeys(cfg *config.Config, home []needyou.Item, rows []tui.PRBoardRow) map[string]bool {
	own := map[string]bool{}
	for _, it := range home {
		if k := it.PRKey(); it.Kind == needyou.KindPR && k != "" {
			own[k] = true
		}
	}
	mine := ownBoardRow(cfg)
	for _, r := range rows {
		if mine(r) {
			own[needyou.PRKey(r.Owner+"/"+r.Repo, r.Number)] = true
		}
	}
	return own
}

// ownOnFactory is the board's PRBoardOptions.OwnOnFactory with [board]
// own_prs = "factory": whether pr ("owner/name#N", needyou.PRKey) is one of
// your own open PRs as the last list read them, home's (its own PRs) and
// the rows' (ownBoardRow), which the board leaves to the factory screen.
func (b *boardNeeds) ownOnFactory(pr string) bool {
	own := b.own.Load()
	return own != nil && (*own)[pr]
}

func (b *boardNeeds) close() {
	b.review.close()
	b.home.close()
}

const needsUsage = "[--json]"

func newNeedsCmd(c *Context) *cobra.Command {
	var asJSON bool
	cmd := newCommand(groupInspect, "needs "+needsUsage, "what waits on you, from both daemons, what only you can end first",
		"Print everything that waits on you, the one list the red line at the top of the PR board and of the factory "+
			"screen counts: what the running factory daemon lists (its toast's \"N need you\": a task's questions or ready "+
			"card, a PR its fix lane holds for your call, your own PR's staging QA, the factory's own blockers), every row "+
			"the factory screen's home puts in NEEDS YOU (a task that waits on you, your own PR whose merge is yours, whose "+
			"CI failed or whose reviewers asked for changes) and what magnum's registry says of the open PRs (an attention "+
			"no fixer works on and no fix in line will take, a thread magnum stopped arguing in, your own PR's verdict or "+
			"staging deploy before the merge, magnum's approval that GitHub still blocks on yours), one item per PR that "+
			"lists each of its waits. First come the review daemon's pauses only you can end (an agent kind that needs your "+
			"login or its hooks trusted, a watch paused since a review went out under the wrong login), then every PR in "+
			"needs_attention, then the rest, each the oldest wait first. Each line is how long it has waited (an attention since magnum "+
			"raised it, a stalemate since magnum flagged it; - when no record keeps its start), its key, what it is about "+
			"(its PR's title or its task's summary, without a leading tracker key, cut to about 40 characters) and its "+
			"short wait; a last note says which part was not read. The command only reads: it creates no registry and "+
			"migrates none. "+
			"--json prints the list: at, whether the factory daemon's list was read (factory: false while it does not run) "+
			"and magnum's registry (review), whether home was not read in full (home_unread: the factory's registry or your "+
			"own PRs could not be read), until when the nudges are snoozed on this machine (nudges_snoozed_until, left out when "+
			"they are not), count, and items, each with its key, kind (task, pr, factory, pause), daemon (factory, "+
			"review), line, short wait, each wait of a PR with its lane (waits) and its key (keys), words, topic, the fixer's "+
			"report of a PR held for you, its repository, task and PR, since when it waits, the lane (qa or fix) of home's "+
			"item of your own PR whose wait is the factory's (its staging QA, what its fix lane left you), why only you can end it (cause: a pause's reason, the kind of the "+
			"PR's attention; none for the rest), and goto, the command that "+
			"shows where it is acted on (this binary's path, goto and its key: `magnum goto`).",
		func(pos []string) int { return runNeeds(c, asJSON, pos) })
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// needsJSON is `magnum needs --json`: the list, its items each with the
// command that shows where it is acted on (Items, which JSON prints in
// place of the list's own), its count, and until when the nudges are
// snoozed on this machine (left out when they are not), which the nudges
// of another machine that read this list hold for too (nudgeNeeds). The
// snooze is this command's alone: the other readers of the list (the
// screens, the factory's needs_you) do not carry it.
type needsJSON struct {
	needyou.List
	Items              []needsJSONItem `json:"items"`
	Count              int             `json:"count"`
	NudgesSnoozedUntil time.Time       `json:"nudges_snoozed_until,omitzero"`
}

// needsJSONItem is one item of `magnum needs --json`: the item, and Goto,
// the argv of `magnum goto` of its key (this binary by its absolute path),
// which a click on an alert or a Needs you row runs; none when the
// binary's path is not known.
type needsJSONItem struct {
	needyou.Item
	Goto []string `json:"goto,omitempty"`
	// Question is what the first call of a PR's fixer asks you (callAsks).
	Question string `json:"question,omitempty"`
}

// gotoArgv is the command that shows where the item of key is acted on:
// bin (this binary by its absolute path), goto and the key. `magnum needs
// --json` gives it as each item's goto, and a click on a nudge's
// notification runs it (nudgeNotifyCmd).
func gotoArgv(bin, key string) []string {
	return []string{bin, "goto", key}
}

// needsJSONOf is l as `magnum needs --json` prints it.
func needsJSONOf(l needyou.List, calls map[string]*tui.QuestionCard) needsJSON {
	self, err := gotoSelf()
	out := needsJSON{List: l, Items: make([]needsJSONItem, 0, len(l.Items)), Count: l.Len()}
	out.List.Items = nil // printed as Items, each with its goto
	for _, it := range l.Items {
		x := needsJSONItem{Item: it}
		x.Question, _ = callAsks(it, calls)
		if err == nil && self != "" {
			x.Goto = gotoArgv(self, it.Key)
		}
		out.Items = append(out.Items, x)
	}
	return out
}

// runNeeds prints what waits on you. It only reads: magnum's registry
// opens for a query (openMagnumQuery: never created, never migrated) and
// the factory's for a read (openFactoryRead).
func runNeeds(c *Context, asJSON bool, pos []string) int {
	if len(pos) > 0 {
		return inspUsage(c, "needs", fmt.Sprintf("unexpected argument %q", pos[0]), needsUsage)
	}
	if err := c.LoadConfig(); err != nil {
		return cmdFail(c, "needs", err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	st := openMagnumQuery(c.Layout)
	if st != nil {
		defer st.Close()
	}
	r := gatherNeedsRead(ctx, c, st)
	if asJSON {
		out := needsJSONOf(r.list, r.calls)
		out.NudgesSnoozedUntil = nudgeSnoozedUntil(c.Layout, inspNow()).UTC()
		if err := writeJSON(c.Stdout, out); err != nil {
			return cmdFail(c, "needs", err)
		}
		return 0
	}
	renderNeeds(c.Stdout, r.list, r.calls, inspNow())
	return 0
}

// needsAskMax bounds what a call asks on `magnum needs`' line under its PR.
const needsAskMax = 300

// callAsks is what the first call of item it's PR asks you, in the fixer's
// words, scrubbed as the alert spool's are, and how many calls wait; calls
// are the call cards by PR. "" for an item with no call.
func callAsks(it needyou.Item, calls map[string]*tui.QuestionCard) (string, int) {
	var n alertspool.Need
	if pr := it.PRKey(); pr != "" && (it.Lane() != "qa" || it.Cause == needyou.CauseFix) {
		factory.CallNeed(calls[pr], &n)
	}
	factory.ScrubNeed(&n)
	return n.Question, n.Questions
}

// renderNeeds prints l, one line per item: "  7h12m  example/shop#7
// Upgrade Alpine… · your call (fix)", and under a PR whose fixer left you
// calls what the first one asks (callAsks).
func renderNeeds(w io.Writer, l needyou.List, calls map[string]*tui.QuestionCard, now time.Time) {
	var unread []string
	if !l.Factory {
		unread = append(unread, "the factory daemon's list not read (it does not run)")
	}
	if !l.Review {
		unread = append(unread, "magnum's registry not read")
	}
	if l.HomeUnread {
		unread = append(unread, "the factory's home not read (its tasks or your own PRs)")
	}
	switch n := l.Len(); n {
	case 0:
		fmt.Fprintln(w, "nothing waits on you")
	case 1:
		fmt.Fprintln(w, "1 waits on you")
	default:
		order := "oldest first"
		if l.Items[0].MustAct() {
			order = "what only you can end first, then the oldest"
		}
		fmt.Fprintf(w, "%d wait on you, %s\n", n, order)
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
		if ask, count := callAsks(it, calls); ask != "" {
			more := ""
			if count > 1 {
				more = fmt.Sprintf(" (and %d more)", count-1)
			}
			fmt.Fprintf(w, "  %-7s   asks: %s%s\n", "", textx.Clip(statusSafe(ask, 0), needsAskMax), more)
		}
	}
	if len(unread) > 0 {
		fmt.Fprintf(w, "note: %s\n", strings.Join(unread, "; "))
	}
}

// needs is what waits on you for a frame of the factory screen: the
// factory daemon of pid's list, its home's rows in NEEDS YOU (home, from
// the frame's own read, homeOK when it read your PRs) and the review
// daemon's rows, read at most once per needsRefresh (review).
func (s *factoryScreenSource) needs(ctx context.Context, pid int, home []needyou.Item, homeOK bool) needyou.List {
	fitems, fok := readFactoryNeeds(s.c.Layout, pid)
	return needsOf(fitems, fok, home, homeOK, s.reviewNeeds().waits(ctx, s.now()), s.now())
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
// reads home (Frame) from the factory's registry reg (nil: your own PRs
// alone) while the factory daemon of pid runs (0: none), for a screen that
// draws no home, whether it read every row (whole), and whether it read
// your own PRs (own; true with no magnum registry to read them from): a
// read of reg that fails reads your own PRs alone, and a read of your PRs
// that fails leaves them out, both reported as not whole, the second as
// not own too.
func (s *factoryScreenSource) homeNeeds(ctx context.Context, pid int, reg *registry.Registry) (items []needyou.Item, whole, own bool) {
	if reg == nil && s.magnum == nil {
		return nil, true, true
	}
	agents, _ := s.agentsStore() // without them, home's rows still say what waits on you
	read := func(reg *registry.Registry) ([]needyou.Item, bool, error) {
		var own *ownReadWatch
		var magnum factory.Magnum
		if s.magnum != nil {
			own = &ownReadWatch{Magnum: s.magnum}
			magnum = own
		}
		d, err := factory.ScreenData(ctx, reg, agents, s.now(), time.Time{}, factory.ScreenOptions{Config: s.c.Config, Layout: s.c.Layout,
			DaemonDown: pid == 0, DaemonPID: pid, Magnum: magnum})
		s.homeCalls.Store(ownCalls(d))
		return tui.HomeNeeds(d.Rows), own == nil || !own.failed, err
	}
	items, ok, err := read(reg)
	switch {
	case err == nil:
		return items, ok, ok
	case reg != nil && s.magnum != nil:
		items, ok, err = read(nil) // the registry did not read: your own PRs still do
		if err == nil {
			return items, false, ok
		}
	}
	return nil, false, s.magnum == nil
}
