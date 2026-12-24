package cli

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/runaway"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// statusRunawayFor is how long `magnum status` shows a record of the
	// runaway guard, statusRunawayMax how many of the newest it prints.
	statusRunawayFor = 24 * time.Hour
	statusRunawayMax = 5
)

// statusGatherRunaways reads the runaway guard's stops and warnings of the
// last 24 hours from its own file, not the registry: they show while the
// daemon's loop is stalled too.
func statusGatherRunaways(d statusDeps, r *statusReport) {
	r.RunawayGuard = statusRunawayGuard(d.Config)
	if !d.Layout.Valid() {
		return
	}
	rs, err := runaway.ReadSince(d.Layout.Runaways(), r.GeneratedAt.Add(-statusRunawayFor))
	if err != nil {
		r.Warnings = append(r.Warnings, "runaway guard's records: "+err.Error())
	}
	r.Runaways = rs
}

// statusRunawayGuard is the guard as config.toml sets it, not whether it
// runs (daemon.log says that at the daemon's start); "" without a config.
func statusRunawayGuard(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	var limits []string
	if n := cfg.Daemon.RunawayProcs; n > 0 {
		limits = append(limits, fmt.Sprintf("%d processes", n))
	}
	if n := cfg.Daemon.RunawayMemoryPercent; n > 0 {
		limits = append(limits, fmt.Sprintf("%d%% of the memory under pressure", n))
	}
	if len(limits) == 0 {
		return "guard off"
	}
	return "guard set to stop an agents' process group at " + strings.Join(limits, " or ")
}

// statusRenderRunaways prints the guard's limits and a line per record, the
// newest first.
func statusRenderRunaways(w io.Writer, guard string, rs []runaway.Record, now time.Time) {
	if guard != "" {
		fmt.Fprintf(w, "runaway:  %s\n", guard)
	}
	for i := range min(len(rs), statusRunawayMax) {
		fmt.Fprintf(w, "runaway:  %s\n", statusSafe(statusRunawayText(rs[len(rs)-1-i], now), 0))
	}
	if more := len(rs) - statusRunawayMax; more > 0 {
		fmt.Fprintf(w, "runaway:  %d more in the last 24 hours (`magnum status --json` lists them)\n", more)
	}
}

// statusRunawayText is one record: "stopped 2039 processes of
// talkable/talkable#12 at 10:25 (node x2039; pgid 5000): 2039 killed, none
// left", or "left 500 processes alone at 10:25 (node x499, sh x1; pgid
// 5000): not proven: no environment shown and no tie to a proven member:
// 5251 (sh)". A memory rule's adds the memory, and members whose environment
// is hidden their count, a later try to stop the group its number.
func statusRunawayText(r runaway.Record, now time.Time) string {
	of := r.PR
	if of == "" {
		of = inspTilde(r.Folder)
	}
	if of != "" {
		of = " of " + of
	}
	what := textx.Count(r.Procs, "process", "processes")
	in := []string{r.Names}
	if r.MemoryBytes > 0 {
		in = append(in, fmt.Sprintf("%.1f GB", float64(r.MemoryBytes)/(1<<30)))
	}
	if r.Accepted > 0 {
		in = append(in, fmt.Sprintf("%d accepted by parentage", r.Accepted))
	}
	if r.Tries > 1 {
		in = append(in, fmt.Sprintf("try %d", r.Tries))
	}
	in = append(in, fmt.Sprintf("pgid %d", r.PGID))
	tail := fmt.Sprintf(" at %s (%s): ", inspClock(now, r.At), strings.Join(in, "; "))
	if r.Kind != runaway.KindStopped {
		return "left " + what + of + " alone" + tail + r.Why
	}
	left := "none left"
	if r.Left > 0 {
		left = fmt.Sprintf("%d still there", r.Left)
	}
	out := "stopped " + what + of + tail + fmt.Sprintf("%d killed, %s", r.Killed, left)
	if r.Why != "" {
		out += "; " + r.Why
	}
	return out
}
