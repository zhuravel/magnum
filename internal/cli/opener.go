package cli

import (
	"context"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/opener"
	"github.com/zhuravel/magnum/internal/paths"
)

const openerUsage = "usage: magnum opener"

// newOpenerCmd is `magnum opener`, the end on magnum's machine of the
// program on yours that opens the pages of the screens' keys and shows the
// panes.
func newOpenerCmd(c *Context) *cobra.Command {
	cmd := newCommand(groupDaemon, "opener", "pass the pages and panes the screens show to your own machine (it runs this over SSH)",
		"Pass the pages that the screens' keys open (b, t) to your own machine, when magnum runs on another one. Your machine runs "+
			"it over an SSH connection that it keeps open: each page is one JSON line on stdout, {\"v\":1,\"id\":7,\"open\":\"https://…\"}, "+
			"and your machine answers on stdin, {\"id\":7,\"ok\":true} or {\"id\":7,\"error\":\"why\"}. The first line is {\"v\":1,\"hello\":true}. "+
			"It ends with the connection. A newer one takes over.\n\n"+
			"A pane to show (o, magnum open, magnum goto) is a line with \"show\":{\"session\":…,\"space\":…,\"tab\":…,\"terminal\":…} in place of "+
			"\"open\": the ids of herdr-core on this machine. Your machine selects it in its Herdr window and brings that to the front.\n\n"+
			"Your machine must open only the https addresses of hosts that it allows itself. Without a connection the keys show a link.",
		func(pos []string) int {
			if len(pos) > 0 {
				return inspUsage(c, "opener", "it takes no argument", openerUsage)
			}
			ctx, stop := signalContext()
			defer stop()
			return runOpener(ctx, c, os.Stdin)
		})
	cmd.Hidden = true
	return cmd
}

// runOpener serves the opener's socket with the answers read from in, until
// ctx or in ends.
func runOpener(ctx context.Context, c *Context, in io.Reader) int {
	err := c.layoutErr
	if err == nil {
		err = paths.CheckSocketPath(c.Layout.OpenerSocket())
	}
	if err == nil {
		err = opener.Serve(ctx, c.Layout.OpenerSocket(), in, c.Stdout)
	}
	if err != nil {
		return cmdFail(c, "opener", err)
	}
	return 0
}
