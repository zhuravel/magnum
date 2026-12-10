package cli

// What waits on you, from both daemons (needyou.List): the factory daemon's
// needs.json while it runs, and the review daemon's registry as the board's
// rows read it (tui.ReviewNeeds), joined a PR once (needyou.Merge), each
// item about its PR's title or its task's summary. The PR board's and the
// factory screen's waits lines, the factory screen's count, `magnum needs`
// and `magnum factory status --json`'s needs_you all read it here.

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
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

// reviewRows are the board's rows of every PR magnum's registry st lists
// open, whatever a screen's scope (prsSource, unfiltered); ok is false
// without a registry or when the read fails.
func reviewRows(ctx context.Context, st *store.Store, cfg *config.Config, l paths.Layout) ([]tui.PRBoardRow, bool) {
	if st == nil || cfg == nil {
		return nil, false
	}
	rows, err := prsSource(st, cfg, store.BoardFilter{}, prsSelfLogins(cfg), l)(ctx)
	return rows, err == nil
}

// needsOf is the list of what waits on you at now: the factory daemon's
// items (factoryOK: they were read) and what the review daemon's rows say
// waits on you (reviewOK: they were read), merged; an item without a topic
// (the fix lane names a PR by its key alone) takes its PR's title from the
// rows.
func needsOf(factoryItems []needyou.Item, factoryOK bool, rows []tui.PRBoardRow, reviewOK bool, now time.Time) needyou.List {
	items := needyou.Merge(factoryItems, tui.ReviewNeeds(rows))
	titles := make(map[string]string, len(rows))
	for _, r := range rows {
		titles[needyou.PRKey(r.Owner+"/"+r.Repo, r.Number)] = r.Title
	}
	for i := range items {
		if items[i].Topic == "" {
			items[i].Topic = needyou.Topic(titles[items[i].PRKey()])
		}
	}
	return needyou.List{At: now.UTC(), Factory: factoryOK, Review: reviewOK, Items: items}
}

// gatherNeeds is what waits on you now: the running factory daemon's list
// (its pid by the screens' cheap check) and the review daemon's registry st.
func gatherNeeds(ctx context.Context, l paths.Layout, st *store.Store, cfg *config.Config) needyou.List {
	fitems, fok := readFactoryNeeds(l, controlSys.FactoryAlive(l))
	rows, rok := reviewRows(ctx, st, cfg, l)
	return needsOf(fitems, fok, rows, rok, inspNow())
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
// (tap; the board calls Needs right after its rows), else from a read of
// its own, and the factory daemon's list.
func boardNeeds(c *Context, d statusDeps, tap *rowsTap) func(ctx context.Context) needyou.List {
	return func(ctx context.Context) needyou.List {
		fitems, fok := readFactoryNeeds(c.Layout, controlSys.FactoryAlive(c.Layout))
		var kept *[]tui.PRBoardRow
		if tap != nil {
			kept = tap.rows.Load()
		}
		rows, rok := []tui.PRBoardRow(nil), false
		if kept != nil {
			rows, rok = *kept, true
		} else {
			rows, rok = reviewRows(ctx, d.Store, d.Config, c.Layout)
		}
		return needsOf(fitems, fok, rows, rok, inspNow())
	}
}

const needsUsage = "[--json]"

func newNeedsCmd(c *Context) *cobra.Command {
	var asJSON bool
	cmd := newCommand(groupInspect, "needs "+needsUsage, "what waits on you, from both daemons, oldest first",
		"Print everything that waits on you, the one list the red line at the top of the PR board and of the factory "+
			"screen counts: what the running factory daemon lists (its toast's \"N need you\": a task's questions or ready "+
			"card, a PR its fix lane holds for your call, your own PR's staging QA, the factory's own blockers) and what "+
			"magnum's registry says of the open PRs (an attention no fixer works on, a thread magnum stopped arguing in, "+
			"your own PR's verdict or staging deploy before the merge, magnum's approval that GitHub still blocks on yours), "+
			"each PR once, the oldest wait first. Each line is how long it has waited, its key, what it is about (its PR's "+
			"title or its task's summary, without the tracker key, cut to about 40 characters) and its short wait. "+
			"--json prints the list: at, whether the factory daemon's list was read (factory: false while it does not run) "+
			"and magnum's registry (review), count, and items, each with its key, kind (task, pr, factory), daemon (factory, "+
			"review), line, short wait, words, topic, the fixer's report of a PR held for you, its repository, task and PR, "+
			"since when it waits, and goto, the command that shows where it is acted on (this binary's path, goto and its "+
			"key: `magnum goto`).",
		func(pos []string) int { return runNeeds(c, asJSON, pos) })
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// needsJSON is `magnum needs --json`: the list, each item with the command
// that shows where it is acted on, and its count.
type needsJSON struct {
	At      time.Time       `json:"at"`
	Factory bool            `json:"factory"`
	Review  bool            `json:"review"`
	Items   []needsJSONItem `json:"items"`
	Count   int             `json:"count"`
}

// needsJSONItem is one item of `magnum needs --json`: the item, and Goto,
// the argv of `magnum goto` of its key (this binary by its absolute path),
// which a click on an alert or a Needs you row runs; none when the
// binary's path is not known.
type needsJSONItem struct {
	needyou.Item
	Goto []string `json:"goto,omitempty"`
}

// needsJSONOf is l as `magnum needs --json` prints it.
func needsJSONOf(l needyou.List) needsJSON {
	self, err := gotoSelf()
	out := needsJSON{At: l.At, Factory: l.Factory, Review: l.Review, Items: make([]needsJSONItem, 0, len(l.Items)), Count: l.Len()}
	for _, it := range l.Items {
		x := needsJSONItem{Item: it}
		if err == nil && self != "" {
			x.Goto = []string{self, "goto", it.Key}
		}
		out.Items = append(out.Items, x)
	}
	return out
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
	l := gatherNeeds(ctx, c.Layout, d.Store, d.Config)
	if asJSON {
		if err := writeJSON(c.Stdout, needsJSONOf(l)); err != nil {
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
// factory daemon of pid's list and magnum's registry st as the frame
// opened it (nil: not read).
func (s *factoryScreenSource) needs(ctx context.Context, st *store.Store, pid int) needyou.List {
	fitems, fok := readFactoryNeeds(s.c.Layout, pid)
	rows, rok := reviewRows(ctx, st, s.c.Config, s.c.Layout)
	return needsOf(fitems, fok, rows, rok, s.now())
}
