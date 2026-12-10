package cli

// `magnum heartbeat [--dry-run]`: the factory daemon's heartbeat (the
// factory's heartbeat.go), through its requests table: a sweep now, or with
// --dry-run what its next sweep would do, a line per PR work a rule finds.
// The daemon runs a sweep at each tick by itself while [factory.heartbeat]
// has it on.

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
)

const heartbeatUsage = "heartbeat [--dry-run]"

func newHeartbeatCmd(c *Context) *cobra.Command {
	var dry bool
	cmd := newCommand(groupDaemon, heartbeatUsage, "recheck what holds the factory's fix loops now, or say what the next recheck would do",
		"The factory's daemon rechecks what holds its fix loops at each tick, with no agent ([factory.heartbeat]): it frees the "+
			"lease of a loop whose daemon is gone (dead_lease), lifts the hold of a loop that ended because magnum's re-review "+
			"did not post once that re-review posted (rereview_posted), of a loop held only on defaults the fixer took that the "+
			"local review's round proves the author's call (default_proven), and of a loop whose PR's head moved on while "+
			"magnum's row no longer holds its attention (moved_on), and asks you once about a person's review that waits behind "+
			"the PR's attention (review_waits). Each lift, free and ask is a heartbeat event that names its rule and the facts "+
			"it checked; any other hold stays where it is. This command asks the daemon for a sweep now; --dry-run prints what "+
			"the next sweep would do, a line per PR a rule finds (what it would leave too, and why), and changes nothing. It "+
			"waits for the daemon's answer as `magnum factory retry` does.",
		func(pos []string) int { return runHeartbeatCmd(c, dry, pos) })
	cmd.Flags().BoolVar(&dry, "dry-run", false, "print what the next sweep would do; change nothing")
	return cmd
}

func runHeartbeatCmd(c *Context, dry bool, pos []string) int {
	const name = "heartbeat"
	if len(pos) != 0 {
		return inspUsage(c, name, "it takes no argument", heartbeatUsage)
	}
	if !fsx.Exists(c.Layout.FactoryDB()) {
		fmt.Fprintln(c.Stderr, "magnum heartbeat: the factory has no registry yet (`magnum factory install` starts its daemon)")
		return 1
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum %s: %v\n", name, err)
		return 1
	}
	defer reg.Close()
	ctx, stop := daemonSys.signals()
	defer stop()
	does := "it sweeps"
	if dry {
		does = "it says what its next sweep would do"
	}
	return sendFactoryRequest(ctx, c, reg, name, factory.ReqHeartbeat, factory.HeartbeatPayload{DryRun: dry, Surface: "cli"}, does)
}
