package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

// factoryBackends opens the factory's panes, and the review panes its
// copies' guard reads, where they are not herdr's (app.OpenPanesWith): nil
// is the adapters; tests give terminaltest fakes, so no Rex or herdr-core
// server is reached.
var factoryBackends app.Backends

// factoryPanes opens the factory daemon's stack of panes where the config
// puts them (config.Config.FactoryPanes: [panes] factory, else [panes]
// backend; herdr's [factory] herdr_session), through the one constructor the
// review daemon's go through, and records that binding in its agents store
// (kv store.KVHerdrPanes), whose ids its server numbers. The config wins, as
// it did in every build: a record of the same destination lends the binding
// the ids the backend gave it (Scope, Instance), and one of another, or one
// this build cannot read, is replaced with a warning. Panes that do not
// open record nothing.
func factoryPanes(ctx context.Context, cfg *config.Config, st *store.Store, log *slog.Logger) (app.Panes, error) {
	b := cfg.FactoryPanes()
	rec, ok, err := app.RecordedPanes(ctx, st)
	switch {
	case err != nil:
		log.Warn("the factory's agents store records a destination of its panes this build cannot read; it records the config's",
			"err", err)
	case ok && rec.Same(b):
		b.Scope, b.Instance = rec.Scope, rec.Instance
	case ok:
		log.Warn("the factory's panes are no longer where its agents store recorded them", "from", rec.Where(), "to", b.Where())
	}
	p, err := app.OpenPanesWith(cfg, b, app.Printf{Logger: log, Level: slog.LevelDebug, Src: "herdr"}, factoryBackends)
	if err != nil {
		return app.Panes{}, err
	}
	if !ok || rec.Recorded() != b.Recorded() {
		raw, err := json.Marshal(b.Recorded())
		if err != nil {
			return app.Panes{}, err
		}
		if err := st.SetKV(ctx, store.KVHerdrPanes, string(raw)); err != nil {
			return app.Panes{}, fmt.Errorf("record the factory's panes: %w", err)
		}
	}
	return p, nil
}

// factoryYourPanes is your herdr session as the factory daemon reads it:
// [terminal] session on [herdr] socket, herdr's default socket when that is
// unset.
func factoryYourPanes(cfg *config.Config) terminal.Endpoint {
	return config.HerdrPanes(herdr.Session{Name: cfg.YourHerdr().Name, Socket: cmp.Or(cfg.Herdr.Socket, herdr.DefaultSocket())})
}

// factoryGuard is the herdr the copies' guard sees, and your herdr session
// the factory toasts in. own is the factory's agents as its runtime reads
// them (runtime.Runtime.Herdr). Your session is a view of its own unless
// the factory's panes are in it (a binding comparison: on herdr one socket);
// it is yours where they are. Magnum's review panes are a third view where
// they are neither (the local review's rounds open there, in the copies).
func factoryGuard(cfg *config.Config, p app.Panes, own herdr.View, log *slog.Logger) (herdr.GuardView, *herdr.Client) {
	herdrLog := app.Printf{Logger: log, Level: slog.LevelDebug, Src: "herdr"}
	g := herdr.GuardView{Own: own}
	yb := factoryYourPanes(cfg)
	yours := p.Herdr
	if !p.Binding.Same(yb) {
		yours = &herdr.Client{Socket: yb.Socket, Logger: herdrLog}
		g.Yours = yours
	}
	if rb := cfg.ReviewPanes(); rb.Socket != "" && !rb.Same(p.Binding) && !rb.Same(yb) {
		rp, err := app.OpenPanesWith(cfg, rb, herdrLog, factoryBackends)
		if err != nil {
			log.Warn("the copies' guard does not read magnum's review panes", "where", rb.Where(), "err", err)
		} else {
			g.Review = rp.Agents
		}
	}
	return g, yours
}

// factoryReviewSession is how the local review sees magnum's review panes
// (Config.ReviewPanes: [herdr] review_session on herdr, yours by default),
// where its rounds open their panes: up pings them, and open opens a client
// of their herdr session in a new terminal window (internal/reveal), nil
// while that session is yours, which the factory never opens, and off herdr,
// where no herdr client shows them.
func factoryReviewSession(cfg *config.Config, run execx.Runner, log execx.Logger) (up, open func(ctx context.Context) error) {
	b := cfg.ReviewPanes()
	if b.BackendName() != terminal.BackendHerdr {
		p, err := app.OpenPanesWith(cfg, b, log, factoryBackends)
		if err != nil {
			return func(context.Context) error { return err }, nil
		}
		return func(ctx context.Context) error {
			_, err := p.Terminal.List(ctx)
			return err
		}, nil
	}
	h := &herdr.Client{Socket: b.Socket, Logger: log}
	up = func(ctx context.Context) error {
		_, err := h.Ping(ctx)
		return err
	}
	if !b.Same(cfg.YourPanes()) {
		open = func(ctx context.Context) error {
			_, err := reveal.Reveal(ctx, run, cfg.Terminal, "", reveal.Options{Session: b.Name, NewWindow: true})
			return err
		}
	}
	return up, open
}
