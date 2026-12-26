package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
)

const operatorUsage = "operator [on | off]"

func newOperatorCmd(c *Context) *cobra.Command {
	return newCommand(groupAct, operatorUsage, "the agent that looks at a setup failure several slots share: what it found, and its off switch",
		"Without a word: whether the operator agent may start, its starts of the last 24 hours against [operator] per_day, and what "+
			"its last runs found. `magnum operator off` keeps it from starting and ends a run in flight within seconds, with no "+
			"restart, also when the config does not load; `magnum operator on` lifts that. It starts only while [operator] enabled = true too, on a setup failure that "+
			"several slots of a pool share and that the daemon's own try did not repair. It reads; the daemon checks and runs the "+
			"repairs, releases and retries it asks for, and shows what it proposes.",
		func(pos []string) int {
			if slices.Equal(pos, []string{"off"}) {
				return operatorOff(c)
			}
			d, err := actNewDeps(c, actFull)
			if err != nil {
				return cmdFail(c, "operator", err)
			}
			defer d.Close()
			ctx, stop := signalContext()
			defer stop()
			return operatorMain(ctx, c, d, pos)
		})
}

// operatorOff is `magnum operator off`. It opens the registry alone: the off
// switch works with a config that does not load, too.
func operatorOff(c *Context) int {
	ctx, stop := signalContext()
	defer stop()
	if !fsx.Exists(c.Layout.DB()) { // another user's, under sudo: an off there would stop nothing
		return cmdFail(c, "operator", fmt.Errorf("no registry at %s, so nothing was switched off: run it as the user the daemon runs as", c.Layout.DB()))
	}
	st, err := store.OpenWith(c.Layout.DB(), store.Options{BeforeMigrate: migrateGuard(c.Layout)})
	if err != nil {
		return cmdFail(c, "operator", err)
	}
	defer st.Close()
	if err := operatorSwitchOff(ctx, c.Stdout, st, time.Now); err != nil {
		return cmdFail(c, "operator", err)
	}
	return 0
}

// operatorOffLine says since when it is off.
const operatorOffLine = "operator agent: off since %s (`magnum operator off`; `magnum operator on` lifts it)\n"

// operatorSwitchOff sets the flag, which the daemon reads at each tick and,
// during a run, every two seconds, and the time of the last off, which an on
// leaves: a run that began before it ends even when on follows at once. That
// time is read once the flag is written, so no run that saw no flag began after it.
func operatorSwitchOff(ctx context.Context, w io.Writer, st *store.Store, clock func() time.Time) error {
	now := clock()
	if err := st.SetKV(ctx, engine.KVOperatorOff, store.FormatTime(now)); err != nil {
		return err
	}
	if err := st.SetKV(ctx, engine.KVOperatorLastOff, store.FormatTime(clock())); err != nil {
		return err
	}
	fmt.Fprintf(w, operatorOffLine, inspClock(now, now))
	return nil
}

// operatorMain is `magnum operator` and `magnum operator on`.
func operatorMain(ctx context.Context, c *Context, d *actDeps, pos []string) int {
	on := slices.Equal(pos, []string{"on"})
	if len(pos) > 0 && !on {
		return actUsage(c, "operator", "want on, off or nothing", operatorUsage)
	}
	var err error
	if on {
		if code, refused := refuseInAgentPane(c, "operator on"); refused {
			return code
		}
		err = d.Store.DeleteKV(ctx, engine.KVOperatorOff)
	}
	if err == nil {
		err = operatorShow(ctx, c.Stdout, d.Store, d.Cfg, d.now(), !on)
	}
	if err != nil {
		return cmdFail(c, "operator", err)
	}
	return 0
}

// operatorShow prints the agent's state and, when runs is set, its starts
// and its last runs, the latest first.
func operatorShow(ctx context.Context, w io.Writer, st *store.Store, whole *config.Config, now time.Time, runs bool) error {
	cfg := whole.Operator
	at, off, err := st.GetKV(ctx, engine.KVOperatorOff)
	if err != nil {
		return err
	}
	switch since, terr := store.ParseTime(at); {
	case off && terr == nil:
		fmt.Fprintf(w, operatorOffLine, inspClock(now, since))
	case off:
		fmt.Fprintln(w, "operator agent: off (`magnum operator off`; `magnum operator on` lifts it)")
	case cfg.Enabled:
		fmt.Fprintln(w, "operator agent: on")
	}
	if !cfg.Enabled {
		fmt.Fprintln(w, "operator agent: off ([operator] enabled = false in config.toml)")
	}
	version, _, err := st.GetKV(ctx, engine.KVKindVersion(cfg.Kind))
	if err != nil {
		return err
	}
	if why := engine.OperatorCLIHold(version); cfg.Enabled && why != "" {
		fmt.Fprintf(w, "it does not start: %s\n", why)
	}
	for _, p := range whole.Pools {
		sls, err := st.ListSlots(ctx, store.SlotFilter{RepoFullName: p.Repo, Kind: store.SlotKindPool})
		if err != nil {
			return err
		}
		if why := engine.OperatorEnvHold(p, sls); cfg.Enabled && why != "" {
			fmt.Fprintf(w, "it does not start for %s: %s\n", p.Repo, why)
		}
	}
	if !runs {
		return nil
	}
	raw, _, err := st.GetKV(ctx, engine.KVOperatorRuns)
	if err != nil {
		return err
	}
	list, err := engine.ParseOperatorRuns(raw)
	if err != nil {
		return fmt.Errorf("%w; no run starts while it cannot be read", err)
	}
	fmt.Fprintf(w, "starts: %d of %d in the last 24 hours\n", engine.OperatorStarts(list, now), cfg.PerDay)
	for _, r := range slices.Backward(list) {
		outcome := r.Outcome
		if outcome == "" {
			outcome = "it runs, or a stop cut it"
		}
		fmt.Fprintf(w, "%s  %s: %s\n", inspClock(now, r.At), statusSafe(r.Pool, 0), statusSafe(outcome, 0))
		for _, l := range [][2]string{{"cause", r.Cause}, {"it proposes", r.Proposal}} {
			if l[1] != "" {
				fmt.Fprintf(w, "  %s: %s\n", l[0], statusSafe(l[1], 0))
			}
		}
		for _, s := range r.Steps {
			fmt.Fprintf(w, "  %s: %s\n", statusSafe(s.Step, 0), statusSafe(s.Result, 0))
		}
	}
	return nil
}
