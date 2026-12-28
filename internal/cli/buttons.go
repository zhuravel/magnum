package cli

// `magnum buttons serve`: the magnum side of the Slack buttons
// (internal/buttonserve), a program a systemd unit runs beside the daemons.
// It is hidden from --help: nobody runs it by hand.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/buttonserve"
	"github.com/zhuravel/magnum/internal/clauth"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
)

const buttonsServeUsage = "buttons serve --peer-uid <uid> [--socket <path>]"

// buttonsSocket is the socket's name in $RUNTIME_DIRECTORY.
const buttonsSocket = "buttons.sock"

// The exit statuses of `magnum buttons serve` besides 0, 1 (a failure a new
// start may end) and 2 (usage): a unit should not start again by itself
// after these, as after magnum-slack's of the same numbers.
const (
	buttonsExitOff    = 3 // [buttons] is off
	buttonsExitConfig = 4 // the config, the socket's place or the system does not allow it
)

// buttonsSys is what a test gives in place of the system.
var buttonsSys = struct {
	Signals func() (context.Context, context.CancelFunc)
	Getenv  func(string) string
	Peer    func(uid int) (buttonserve.PeerCheck, error)
	Timing  func() buttonserve.Timing
	Kick    func(l paths.Layout) (int, error) // wakes the review daemon
	Alive   func(l paths.Layout) (int, error) // its pid, 0 for none
}{signalContext, os.Getenv, buttonserve.NewPeerCheck, buttonserve.DefaultTiming, engine.KickDaemon, engine.DaemonPID}

func newButtonsCmd(c *Context) *cobra.Command {
	cmd := newCommand(groupDaemon, "buttons serve", "the magnum side of the Slack buttons (a systemd unit runs it)",
		"The magnum side of the Slack buttons, for a systemd unit. With no subcommand it prints its usage.",
		func([]string) int { return inspUsage(c, "buttons", "name a subcommand: serve", buttonsServeUsage) })
	cmd.Hidden = true
	var uid int
	var socket string
	serve := newCommand("", "serve --peer-uid <uid> [--socket <path>]", "offer what waits on you to magnum-slack and carry its clicks to the daemons",
		"Read which tasks of the factory and which PRs wait on you, offer the answers to a task's questions, its go-on, or another "+
			"review of a PR to magnum-slack over a Unix socket, and carry each click to the factory daemon as an answer or a retry, "+
			"or to the review daemon as a review. It holds no Slack token, never migrates a registry, and refuses to start while [buttons] is off. "+
			"It runs on Linux only: the kernel must say who connects.\n\n"+
			"--peer-uid is the user id magnum-slack runs as: every other connection is closed unread. --socket is the socket's path "+
			"(default: "+buttonsSocket+" in $RUNTIME_DIRECTORY, which systemd sets for a unit with RuntimeDirectory=). Its mode is 0660.\n\n"+
			"Its journal is buttons.db in the state directory. Exit statuses: 0 when a signal ended it, 1 a failure, 2 usage, 3 the "+
			"buttons are off, 4 the config, the socket's place or this system does not allow it.",
		func(pos []string) int {
			switch {
			case len(pos) > 0:
				return inspUsage(c, "buttons serve", fmt.Sprintf("unexpected argument %q", pos[0]), buttonsServeUsage)
			case uid < 0:
				return inspUsage(c, "buttons serve", "--peer-uid names the user id magnum-slack runs as", buttonsServeUsage)
			}
			return runButtonsServe(c, uid, socket)
		})
	serve.Flags().IntVar(&uid, "peer-uid", -1, "the `uid` magnum-slack runs as; no other may connect")
	serve.Flags().StringVar(&socket, "socket", "", "the socket's `path` (default: "+buttonsSocket+" in $RUNTIME_DIRECTORY)")
	_ = serve.MarkFlagFilename("socket", "sock")
	cmd.AddCommand(serve)
	return cmd
}

func runButtonsServe(c *Context, uid int, socket string) int {
	fail := func(code int, err error) int {
		cmdFail(c, "buttons serve", err)
		return code
	}
	if err := c.LoadConfig(); err != nil {
		return fail(buttonsExitConfig, err)
	}
	if !c.Config.Buttons.Enabled {
		return fail(buttonsExitOff, buttonserve.ErrOff)
	}
	peer, err := buttonsSys.Peer(uid)
	if err != nil {
		return fail(buttonsExitConfig, err)
	}
	if socket == "" {
		// systemd lists several directories with a colon between them: which one is meant is not known.
		dir := buttonsSys.Getenv("RUNTIME_DIRECTORY")
		if !filepath.IsAbs(dir) || len(filepath.SplitList(dir)) != 1 {
			return fail(buttonsExitConfig, errors.New("--socket is not given and $RUNTIME_DIRECTORY names no single directory"))
		}
		socket = filepath.Join(dir, buttonsSocket)
	}
	if err := buttonserve.CheckSocket(socket); err != nil {
		return fail(buttonsExitConfig, err)
	}
	if err := c.Layout.EnsureDirs(); err != nil {
		return fail(1, err)
	}
	unlock, held, err := engine.AcquireLock(c.Layout.ButtonsLock())
	if err != nil {
		return fail(1, err)
	}
	if held {
		return fail(1, errors.New("another one runs"))
	}
	defer unlock()
	ctx, stop := buttonsSys.Signals()
	defer stop()
	journal, err := buttonserve.OpenJournal(ctx, c.Layout.ButtonsDB())
	if err != nil {
		return fail(1, err)
	}
	defer journal.Close()
	log := slog.New(slog.NewTextHandler(c.Stderr, nil))
	s, err := buttonserve.New(buttonserve.Options{
		Config: c.Config, Journal: journal, FactoryDB: c.Layout.FactoryDB(), MagnumDB: c.Layout.DB(),
		Needs: func(ctx context.Context) []needyou.Item { return buttonsNeeds(ctx, c) },
		Asked: func(task int64, revision int, qs []registry.Question) (map[int]bool, error) {
			return factory.AskedOfOthers(c.Layout, task, revision, qs)
		},
		Kick:        func() error { _, err := controlSys.FactoryKick(c.Layout); return err },
		Alive:       func() bool { return controlSys.FactoryAlive(c.Layout) > 0 },
		KickReview:  func() error { _, err := buttonsSys.Kick(c.Layout); return err },
		AliveReview: func() bool { pid, err := buttonsSys.Alive(c.Layout); return err == nil && pid > 0 },
		Clauth:      clauth.New(),
		Peer:        peer, Commit: engine.CurrentBuild(c.Version, "").Revision, Log: log, Now: inspNow, Timing: buttonsSys.Timing(),
	})
	if err != nil {
		return fail(1, err)
	}
	ln, err := buttonserve.Listen(ctx, socket)
	if err != nil {
		return fail(1, err)
	}
	log.Info("magnum buttons serve: started", "version", c.Version, "socket", socket, "peer_uid", uid)
	if err := s.Run(ctx, ln); err != nil {
		return fail(1, err)
	}
	log.Info("magnum buttons serve: ended")
	return 0
}

// buttonsNeeds is what waits on you as `magnum needs` reads it.
func buttonsNeeds(ctx context.Context, c *Context) []needyou.Item {
	st := openMagnumQuery(c.Layout)
	if st != nil {
		defer st.Close()
	}
	return gatherNeeds(ctx, c, st).Items
}
