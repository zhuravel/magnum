package cli

// A watch's own destination of its review panes ([[watch]] panes, bridge
// S13) as `magnum status`, doctor and the board say it: which watches run
// their panes where (status's review daemon line, doctor's row of each
// watch, the board's tag on each PR of a routed watch), and a watch's move
// that is due (its PRs' panes are on another destination than the
// config's) or waits (engine.KVWatchPanesMove: status's pause of the watch,
// doctor's WARN, the titles' fact). With no [[watch]] panes and no routed
// record in the registry, none of them says anything new.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/tui"
)

// routableBackends are the backends a watch's routed destination may be on.
var routableBackends = []string{terminal.BackendHerdr, terminal.BackendRex, terminal.BackendHerdrCore}

// watchPanes is one watch's review panes as status and doctor say them.
type watchPanes struct {
	// Name is the watch's name (config.WatchName: its owner and includes),
	// which every line and row says and its move is recorded under.
	Name string
	// Routed: the config puts its panes on a destination of their own
	// (config.WatchRouted), To; else they are on the daemon's binding.
	Routed bool
	// To is the routed destination's place, by its server's ids when the
	// registry records that place (store.KVRoutedPanes).
	To terminal.Endpoint
	// Due counts its PRs whose panes are on another destination, From says
	// where those are.
	Due  int
	From []string
	// Move is its move that waits (engine.KVWatchPanesMove); nil for none.
	Move *engine.PanesMove
}

// where says where the config puts the watch's panes.
func (w watchPanes) where() string {
	if !w.Routed {
		return "the daemon's binding"
	}
	return w.To.WhereBound()
}

// readWatchPanes reads, in watch order, each watch whose panes are routed,
// whose move is due or whose move waits. Nil while no watch is routed and
// the registry records no routed destination and no watch's move: then no
// PR's ids are read.
func readWatchPanes(ctx context.Context, st *store.Store, cfg *config.Config) []watchPanes {
	if st == nil || cfg == nil {
		return nil
	}
	recs := map[string]terminal.Endpoint{}
	for _, b := range routableBackends {
		if rec, ok, err := app.RecordedRouted(ctx, st, b); err == nil && ok {
			recs[b] = rec
		}
	}
	moves := map[string]engine.PanesMove{}
	for i := range cfg.Watches {
		name := cfg.WatchName(&cfg.Watches[i])
		if mv, ok := engine.ReadWatchPanesMove(ctx, st, name); ok {
			moves[name] = mv
		}
	}
	if len(cfg.RoutedBackends()) == 0 && len(recs) == 0 && len(moves) == 0 {
		return nil
	}
	place := func(b string) string {
		if b == "" {
			return "the daemon's binding"
		}
		if rec, ok := recs[b]; ok {
			return rec.Where()
		}
		return cfg.ReviewPanesOn(b).Where()
	}
	due := watchPanesDue(ctx, st, cfg)
	var out []watchPanes
	for i := range cfg.Watches {
		w := &cfg.Watches[i]
		wp := watchPanes{Name: cfg.WatchName(w), Routed: cfg.WatchRouted(w)}
		if wp.Routed {
			b := cfg.WatchPanesBackend(w)
			wp.To = cfg.WatchPanes(w)
			if rec, ok := recs[b]; ok && rec.Same(wp.To) {
				wp.To = rec
			}
		}
		if d, ok := due[wp.Name]; ok {
			wp.Due = d.n
			for _, b := range slices.Sorted(maps.Keys(d.from)) {
				wp.From = append(wp.From, place(b))
			}
		}
		if mv, ok := moves[wp.Name]; ok {
			wp.Move = &mv
		}
		if wp.Routed || wp.Due > 0 || wp.Move != nil {
			out = append(out, wp)
		}
	}
	return out
}

// dueOf is one watch's PRs whose panes are elsewhere: how many, and the
// destinations (routed backends, "" for the daemon's binding) they are on.
type dueOf struct {
	n    int
	from map[string]bool
}

// watchPanesDue counts, by watch name, the PRs whose sessions hold ids of
// another destination than the one the config puts their watch's panes on
// (config.RepoPanesBackend), as the daemon's next try of the watches' moves
// would move them. Ids no destination knows are left out, as the move
// leaves them.
func watchPanesDue(ctx context.Context, st *store.Store, cfg *config.Config) map[string]dueOf {
	byPR, err := st.HerdrIDsByPR(ctx)
	if err != nil {
		return nil
	}
	names := map[int64]string{}
	out := map[string]dueOf{}
	for _, id := range slices.Sorted(maps.Keys(byPR)) {
		pr, err := st.PRByID(ctx, id)
		if err != nil {
			continue
		}
		name, ok := names[pr.RepoID]
		if !ok {
			if repo, err := st.RepoByID(ctx, pr.RepoID); err == nil {
				name = repo.FullName()
			}
			names[pr.RepoID] = name
		}
		w := cfg.WatchFor(name)
		if w == nil {
			continue
		}
		want := cfg.RepoPanesBackend(name)
		from := map[string]bool{}
		known := true
		for _, x := range byPR[id] {
			b, _, err := terminal.Route(x)
			if err != nil {
				known = false
				break
			}
			if b != want {
				from[b] = true
			}
		}
		if !known || len(from) == 0 {
			continue
		}
		watch := cfg.WatchName(w)
		d := out[watch]
		if d.from == nil {
			d.from = map[string]bool{}
		}
		d.n++
		maps.Copy(d.from, from)
		out[watch] = d
	}
	return out
}

// watchMoveDue is the sentence of watch w's move that is due.
func watchMoveDue(w watchPanes) string {
	return fmt.Sprintf("watch %s's review panes go to %s, and %d of its PRs' panes are on %s", w.Name, w.where(), w.Due,
		strings.Join(w.From, " and "))
}

// watchMoveFix is what lifts a watch's move that waits.
const watchMoveFix = "the daemon tries again at each tick: lift what holds it (`magnum logs` shows herdr.watch_panes_move_waits)"

// statusGatherWatchPanes reads the watches' panes for status
// (r.watchPanes, which statusPanesOfDaemons puts on the review daemon's
// line): a move that waits is the watch's pause, one that is due a
// warning.
func statusGatherWatchPanes(ctx context.Context, d statusDeps, r *statusReport) {
	r.watchPanes = readWatchPanes(ctx, d.Store, d.Config)
	for _, w := range r.watchPanes {
		switch {
		case w.Move != nil:
			mv := *w.Move
			r.Pauses = append(r.Pauses, statusPause{Scope: "watch:" + w.Name, Since: &mv.Since,
				Reason: fmt.Sprintf("moving watch %s's review panes to %s", w.Name, mv.To.Where()),
				Detail: panesMoveWait(mv) + "; its PRs' new rounds wait, the other watches go on",
				Fix:    watchMoveFix})
		case w.Due > 0:
			r.Warnings = append(r.Warnings, "herdr: "+watchMoveDue(w)+": the daemon that runs this config parks and moves them at "+
				"its next tick, and their new rounds wait until then (`magnum daemon-restart --drain` for a daemon started before the change)")
		}
	}
}

// watchesPanesText is where the routed watches' panes are, for the review
// daemon's line: "watch talkable [sandbox]'s panes in Rex session reviews
// (id session:…)"; "" for none.
func watchesPanesText(ws []watchPanes) string {
	var out []string
	for _, w := range ws {
		if w.Routed {
			out = append(out, fmt.Sprintf("watch %s's panes in %s", w.Name, w.where()))
		}
	}
	return strings.Join(out, "; ")
}

// doctorWatchPanes is a row per watch whose panes are routed or move: a
// WARN for a move that waits or is due, else a PASS naming the place.
func doctorWatchPanes(ctx context.Context, d doctorDeps) []doctorCheck {
	var out []doctorCheck
	for _, w := range readWatchPanes(ctx, d.Store, d.Config) {
		name := "watch " + w.Name + " panes"
		switch {
		case w.Move != nil:
			mv := *w.Move
			out = append(out, doctorWarned(name, fmt.Sprintf("the move of watch %s's review panes to %s %s (since %s); its PRs' "+
				"new rounds wait, the other watches go on", w.Name, mv.To.Where(), panesMoveWait(mv), inspClock(time.Now(), mv.Since)),
				watchMoveFix))
		case w.Due > 0:
			out = append(out, doctorWarned(name, watchMoveDue(w)+": the daemon that runs this config parks and moves them at its next tick",
				"a daemon started before the change: `magnum daemon-restart --drain`"))
		default:
			out = append(out, doctorOK(name, fmt.Sprintf("watch %s's review panes are in %s", w.Name, w.where())))
		}
	}
	return out
}

// screenWatchFacts are the titles' facts of each watch's move that waits,
// as the daemon's own move's (screenPanesFacts).
func screenWatchFacts(ctx context.Context, st *store.Store, cfg *config.Config) []tui.ControlFact {
	if st == nil || cfg == nil {
		return nil
	}
	var out []tui.ControlFact
	for i := range cfg.Watches {
		name := cfg.WatchName(&cfg.Watches[i])
		if mv, ok := engine.ReadWatchPanesMove(ctx, st, name); ok {
			out = append(out, tui.ControlFact{Full: fmt.Sprintf("watch %s's panes moving to %s %s", name, mv.To.Where(), panesMoveWait(mv)),
				Short: name + " panes moving"})
		}
	}
	return out
}
