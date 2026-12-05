package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/eval"
)

// statusTrials reads the eval runs statusShadowOf sums (eval.RunsSince): the
// tests' seam.
var statusTrials = eval.RunsSince

// statusShadowOf is the shadow tally of each backend whose agents report
// their own status through the pane, over the hour of now and the 23 before
// it, sorted by backend: the registry's (agents.ReadShadowAgreement: a
// daemon's panes on that backend, none while both daemons stay on herdr)
// and the trials' (`magnum eval run --panes`: each case of a run that names
// its panes, replayed in that window, eval.CaseRun.Shadow), summed per kind
// and pair. A tally that cannot be read counts for nothing: status shows
// what it can.
func statusShadowOf(ctx context.Context, d statusDeps, now time.Time) []statusShadow {
	sums := map[string][]eval.Shadow{}
	if as, err := agents.ReadShadowAgreement(ctx, d.Store, now); err == nil {
		for _, a := range as {
			sums[a.Panes] = append(sums[a.Panes], eval.Shadow{Kind: a.Kind, Pair: a.Pair, Agreed: a.Agreed, Differed: a.Differed})
		}
	}
	from := now.UTC().Truncate(time.Hour).Add(-23 * time.Hour)
	// A run's id dates its start; one that started a day before the window
	// can still hold a case replayed in it.
	runs, _ := statusTrials(evalRunsRoot(d.Layout), from.Add(-24*time.Hour))
	for _, r := range runs {
		if r.Panes == "" {
			continue
		}
		for _, c := range r.Cases {
			if !eval.ReplayedAt(r, c).Before(from) {
				sums[r.Panes] = append(sums[r.Panes], c.Shadow...)
			}
		}
	}
	var out []statusShadow
	for _, panes := range slices.Sorted(maps.Keys(sums)) {
		if counts := eval.AddShadow(sums[panes]); len(counts) > 0 {
			out = append(out, statusShadow{Panes: panes, Counts: counts})
		}
	}
	return out
}

// statusShadowRender writes one shadow line per backend: "shadow:
// herdr-core in the last 24 h: claude hooks/pane 91% of 200, turn ends
// pane/transcript 97% of 30" (eval.ShadowText).
func statusShadowRender(w io.Writer, ss []statusShadow) {
	for _, s := range ss {
		fmt.Fprintf(w, "shadow:   %s in the last 24 h: %s\n", statusSafe(s.Panes, 0), statusSafe(eval.ShadowText(s.Counts), 0))
	}
}
