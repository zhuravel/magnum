// Command magnum-slack shows what waits on you in one Slack channel, with buttons, and passes your click on to
// `magnum buttons serve` (internal/slackbridge; the README's "Slack buttons" sets it up). It runs on Linux, as
// a systemd unit of its own system user, and holds the two Slack tokens.
//
//	magnum-slack run [-config /etc/magnum-slack/config.json]   work until SIGTERM
//	magnum-slack whoami --json                                 print whose bot token it is
//	magnum-slack hello --channel <name or id> --json           post one line there and print the channel's id
//	magnum-slack --version                                     print the version and the commit
//
// The tokens are systemd credentials: $CREDENTIALS_DIRECTORY/slack-app-token and slack-bot-token. whoami and
// hello read the bot's alone, and no config. The exit statuses are below.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/zhuravel/magnum/internal/slackbridge"
)

// version is set by the build (-ldflags "-X main.version=..."); "" is the module's own.
var version string

// The exit statuses. The unit should not start again by itself after 2 to 6: a person must change something.
const (
	exitFailed  = 1 // whoami, hello: no good answer came from Slack, or the last write of the state or the health file failed
	exitUsage   = 2
	exitOff     = 3 // no config file or no credential: magnum-slack is not set up
	exitConfig  = 4 // the config or a credential is there and not valid, or this is not Linux
	exitHealth  = 5 // the health file's folder is missing or cannot be written
	exitState   = 6 // the state directory cannot be used, or its file is broken
	exitRefused = 7 // whoami, hello: Slack refused the token or the call; stderr holds its error code alone
	exitChannel = 8 // hello: the app cannot post in that channel; stderr says what to do
)

const usage = `usage: magnum-slack run [-config /etc/magnum-slack/config.json]
       magnum-slack whoami --json
       magnum-slack hello --channel <name or id> --json
       magnum-slack --version
`

// deps are what a test gives in place of Slack, root and systemd.
type deps struct {
	api   string
	owner int // the user id the config must belong to
	peer  func(uid int, cgroup string) (slackbridge.PeerCheck, error)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr, deps{slackbridge.SlackAPI, 0, slackbridge.NewPeerCheck})
	stop()
	os.Exit(code)
}

var errUsage = errors.New("the command line is not valid")

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, d deps) int {
	cmd := ""
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	err := errUsage
	switch cmd {
	case "run":
		err = serve(ctx, args, getenv, stderr, d)
	case "whoami":
		if len(args) == 1 && (args[0] == "--json" || args[0] == "-json") {
			err = whoami(ctx, getenv, stdout, d)
		}
	case "hello":
		err = hello(ctx, args, getenv, stdout, d)
	case "version", "--version", "-version":
		v, commit := build()
		fmt.Fprintf(stdout, "magnum-slack %s commit %s\n", v, commit)
		return 0
	}
	if err == nil {
		return 0
	}
	if e, ok := errors.AsType[*slackbridge.SlackError](err); ok && !errors.Is(err, slackbridge.ErrMaybePosted) {
		if advice := channelAdvice[e.Code]; cmd == "hello" && advice != "" {
			fmt.Fprintf(stderr, "magnum-slack: %s: %s\n", e.Code, advice)
			return exitChannel
		}
		fmt.Fprintln(stderr, e.Code)
		return exitRefused
	}
	fmt.Fprintf(stderr, "magnum-slack: %v\n", err)
	for _, s := range []struct {
		err  error
		code int
	}{
		{slackbridge.ErrOff, exitOff}, {slackbridge.ErrConfig, exitConfig},
		{slackbridge.ErrHealthFolder, exitHealth}, {slackbridge.ErrState, exitState},
	} {
		if errors.Is(err, s.err) {
			return s.code
		}
	}
	if errors.Is(err, errUsage) {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	return exitFailed
}

// build gives the version and the commit that Go stamped into the binary.
func build() (v, commit string) {
	v, commit = "dev", "unknown"
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return v, commit
	}
	if info.Main.Version != "" {
		v = info.Main.Version
	}
	dirty := ""
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			commit = s.Value
		case s.Key == "vcs.modified" && s.Value == "true":
			dirty = "-dirty"
		}
	}
	if version != "" {
		v = version
	}
	return v, commit + dirty
}

func whoami(ctx context.Context, getenv func(string) string, stdout io.Writer, d deps) error {
	bot, err := slackbridge.ReadToken(getenv("CREDENTIALS_DIRECTORY"), slackbridge.BotCredential)
	if err != nil {
		return err
	}
	who, err := slackbridge.Whoami(ctx, d.api, bot)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(who)
}

// channelAdvice says what to do about a channel that hello cannot post in, by Slack's code.
var channelAdvice = map[string]string{
	"channel_not_found": "the channel is private or the app is not invited. Invite the app. If that does not help, give the channel's id, which is in About in Slack",
	"not_in_channel":    "the app is not in the channel: invite the app",
}

func hello(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer, d deps) error {
	fs := flag.NewFlagSet("hello", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	channel := fs.String("channel", "", "the channel's name or id")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if fs.NArg() > 0 || !*asJSON || *channel == "" {
		return errUsage
	}
	bot, err := slackbridge.ReadToken(getenv("CREDENTIALS_DIRECTORY"), slackbridge.BotCredential)
	if err != nil {
		return err
	}
	g, err := slackbridge.SayHello(ctx, d.api, bot, *channel)
	if errors.Is(err, slackbridge.ErrChannelName) {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(g)
}

func serve(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer, d deps) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "/etc/magnum-slack/config.json", "the config file")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if fs.NArg() > 0 {
		return errUsage
	}
	cfg, err := slackbridge.LoadConfig(*path, d.owner)
	if err != nil {
		return err
	}
	dir := getenv("CREDENTIALS_DIRECTORY")
	app, err := slackbridge.ReadToken(dir, slackbridge.AppCredential)
	if err != nil {
		return err
	}
	bot, err := slackbridge.ReadToken(dir, slackbridge.BotCredential)
	if err != nil {
		return err
	}
	peer, err := d.peer(cfg.ServeUID, cfg.ServeCgroup)
	if err != nil {
		return err
	}
	v, commit := build()
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	b, err := slackbridge.New(slackbridge.Options{
		Config: cfg, App: app, Bot: bot, Peer: peer, Commit: commit, Log: log, APIBase: d.api, Timing: slackbridge.DefaultTiming(),
	})
	if err != nil {
		return err
	}
	log.Info("magnum-slack starts", "version", v, "commit", commit)
	if err := b.Run(ctx); err != nil {
		return err
	}
	log.Info("magnum-slack ended")
	return nil
}
