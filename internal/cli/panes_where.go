package cli

// Where each daemon's panes are and a move of them (bridge S11), as
// `magnum status`'s daemon lines and the titles of the board and the
// dashboard say it. On herdr with no move they say nothing new: a move
// of the review panes has its own pause or warning in status
// (statusGatherPanesMove), and doctor its own rows (doctorPanesMove,
// doctorPanesElsewhere, doctorFactoryPanes).

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/tui"
)

// reviewPanesText is the review daemon's panes on its status line: where
// its registry records them (store.KVHerdrPanes), with their server's ids
// (terminal.Endpoint.WhereBound), off herdr; "" on herdr or with no
// record.
func reviewPanesText(raw string, ok bool) string {
	if !ok {
		return ""
	}
	rec, ok := panesRecorded(raw)
	if !ok || rec.BackendName() == terminal.BackendHerdr {
		return ""
	}
	return "panes in " + rec.WhereBound()
}

// factoryPanesText is the factory daemon's panes on its status line: where
// its agents store records them off herdr, and on any backend a move of
// them, which no other line of status shows: the running daemon's move
// that waits (to and why, from its hold), else the move its next start
// does because the config puts them in want. "" on herdr with no move, or
// with no record.
func factoryPanesText(rec terminal.Endpoint, ok bool, want terminal.Endpoint, to, why string) string {
	if !ok {
		return ""
	}
	switch {
	case why != "":
		if to == "" {
			to = want.Where()
		}
		return "panes in " + rec.WhereBound() + "; moving them to " + to + " waits: " + why
	case !rec.Same(want):
		return "panes in " + rec.WhereBound() + "; its next start moves them to " + want.Where()
	case rec.BackendName() != terminal.BackendHerdr:
		return "panes in " + rec.WhereBound()
	}
	return ""
}

// factoryMove is the running factory daemon's move of its panes that waits
// (holds.json's HoldPanes): where to and why ("" when it holds none, to ""
// when its reason names no place).
func factoryMove(l paths.Layout) (to, why string) {
	hs, _ := factory.ReadHolds(l) // unread: no move known to wait
	for _, h := range hs {
		if h.Kind != factory.HoldPanes {
			continue
		}
		head, why, ok := strings.Cut(h.Reason, ": nothing new starts; ")
		if !ok {
			return "", h.Reason
		}
		to, _, _ = strings.Cut(strings.TrimPrefix(head, "moving the factory's panes to "), " since ")
		return to, why
	}
	return "", ""
}

// statusPanesOfDaemons fills the daemons' lines with where their panes are
// (reviewPanesText, factoryPanesText): r.Daemons[0] is the review daemon,
// with the watches whose panes are routed (watchesPanesText), a second the
// factory daemon.
func statusPanesOfDaemons(ctx context.Context, d statusDeps, r *statusReport) {
	if len(r.Daemons) == 0 {
		return
	}
	own := reviewPanesText(storeKV(ctx, d.Store)(store.KVHerdrPanes))
	r.Daemons[0].Panes = strings.Join(slices.DeleteFunc([]string{own, watchesPanesText(r.watchPanes)}, func(s string) bool { return s == "" }), "; ")
	if len(r.Daemons) < 2 || d.Config == nil {
		return
	}
	rec, ok := readFactoryPanes(ctx, d.Layout.FactoryAgentsDB())
	to, why := factoryMove(d.Layout)
	r.Daemons[1].Panes = factoryPanesText(rec, ok, d.Config.FactoryPanes(), to, why)
}

// screenPanesFacts are the titles' facts of a move of either daemon's panes
// that waits, as a drain's: the review daemon's from its registry
// (engine.KVHerdrPanesMove), the factory's from its hold.
func screenPanesFacts(kv statusKV, l paths.Layout) []tui.ControlFact {
	var out []tui.ControlFact
	if raw, ok := kv.get(engine.KVHerdrPanesMove); ok {
		var mv engine.PanesMove
		if json.Unmarshal([]byte(raw), &mv) == nil && !mv.Since.IsZero() {
			out = append(out, tui.ControlFact{Full: "review panes moving from " + terminal.Between(mv.From, mv.To) + " " + panesMoveWait(mv),
				Short: daemonReview + " panes moving"})
		}
	}
	if to, why := factoryMove(l); why != "" {
		full := "factory panes moving"
		if to != "" {
			full += " to " + to
		}
		out = append(out, tui.ControlFact{Full: full + " waits: " + why, Short: daemonFactory + " panes moving"})
	}
	return out
}
