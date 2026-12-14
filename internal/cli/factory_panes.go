package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
)

// factoryBackends opens the factory's panes, and the review panes its
// copies' guard reads, where they are not herdr's (app.OpenPanesWith): nil
// is the adapters; tests give terminaltest fakes, so no Rex or herdr-core
// server is reached.
var factoryBackends app.Backends

// factoryPanes opens the factory daemon's stack of panes, through the one
// constructor the review daemon's go through, where factoryPanesAt puts
// them, bound to their server's ids when no move is owed (factoryBind), and
// records their binding when it says so or the bind changed it. to is the
// destination of a move the daemon owes, nil for none. Panes that do not
// open record nothing.
func factoryPanes(ctx context.Context, cfg *config.Config, st *store.Store, log *slog.Logger) (p app.Panes, to *terminal.Endpoint, err error) {
	b, to, record, err := factoryPanesAt(ctx, cfg, st, log)
	if err != nil {
		return app.Panes{}, nil, err
	}
	if to == nil {
		if bound, ok := factoryBind(ctx, cfg, b, log); ok {
			b, record = bound, true
		}
	}
	p, err = app.OpenPanesWith(cfg, b, app.Printf{Logger: log, Level: slog.LevelDebug, Src: "herdr"}, factoryBackends)
	if err != nil {
		return app.Panes{}, nil, err
	}
	if record {
		if err := recordFactoryPanes(ctx, st, b); err != nil {
			return app.Panes{}, nil, err
		}
	}
	return p, to, nil
}

// factoryPanesAt is where the factory's panes open (b), whether that
// binding is to be recorded, and the destination of a move the daemon owes
// (to). The agents store records where they are (kv store.KVHerdrPanes),
// whose ids their server numbers. With no record, or one of the destination
// the config puts them in (config.Config.FactoryPanes: [panes] factory,
// else [panes] backend; herdr's [factory] herdr_session; compared as
// bindings, terminal.Endpoint.Same), they open where the config says, the
// record lending the binding the ids the backend gave it (Scope, Instance).
// A record of another destination while rows hold ids of it is a move the
// daemon owes (to, the config's destination): the panes open where the
// record says, and the move (factory/panes_move.go, factoryPanesMove) parks
// their sessions there and forgets their ids before it records the
// config's. With no row holding an id, nothing is there to park: the
// config's destination is recorded at once, as every build did. A record
// this build cannot read is replaced the same way, with a warning, while no
// row holds an id; with ids held the daemon refuses to start, since nothing
// says whose server they are of.
func factoryPanesAt(ctx context.Context, cfg *config.Config, st *store.Store, log *slog.Logger) (b terminal.Endpoint, to *terminal.Endpoint, record bool, err error) {
	b = cfg.FactoryPanes()
	rec, ok, rerr := app.RecordedPanes(ctx, st)
	switch {
	case rerr == nil && !ok:
		return b, nil, true, nil
	case rerr == nil && rec.Same(b):
		b.Scope, b.Instance = rec.Scope, rec.Instance
		return b, nil, rec.Recorded() != b.Recorded(), nil
	}
	ids, err := st.PRsWithHerdrIDs(ctx)
	if err != nil {
		return b, nil, false, fmt.Errorf("the factory's agents store: %w", err)
	}
	switch {
	case rerr != nil && len(ids) > 0:
		return b, nil, false, fmt.Errorf("the factory's agents store records where its panes are in a way this build cannot "+
			"read (%v), and %s ids of that place: it does not start until the build that wrote it moves them",
			rerr, textx.Count(len(ids), "row holds", "rows hold"))
	case rerr != nil:
		log.Warn("the factory's agents store records a destination of its panes this build cannot read; no row holds an id of it, "+
			"so it records the config's", "err", rerr)
		return b, nil, true, nil
	case len(ids) == 0:
		log.Info("the factory's panes move where the config puts them; no row holds an id of where its agents store records them, "+
			"so it records the config's", "from", rec.Where(), "to", b.Where())
		return b, nil, true, nil
	}
	log.Info("the factory's panes move: its agents store records them elsewhere than the config puts them", "from", rec.Where(),
		"to", b.Where(), "rows", len(ids))
	dest := b
	return rec, &dest, false, nil
}

// factoryBind binds place b of the factory's panes to its server's own ids
// (app.BindPanes: Rex's session by its full id, herdr-core's core by its
// id) when b has none, as the review daemon's move binds its destination,
// so that the factory never finds its panes by a label two sessions could
// share once their binding is recorded. ok when the bind changed b. A place
// on herdr and one bound already ask nothing. A bind that is refused (no
// server, two sessions of the label) leaves b unbound, as every build
// before, with a warning, and the next start asks again.
func factoryBind(ctx context.Context, cfg *config.Config, b terminal.Endpoint, log *slog.Logger) (terminal.Endpoint, bool) {
	if b.BackendName() == terminal.BackendHerdr || b.Scope != "" || b.Instance != "" {
		return b, false
	}
	bound, err := app.BindPanes(ctx, cfg, b, factoryBackends)
	if err != nil {
		log.Warn("the factory's panes are not bound to their server's ids: they open where their label finds them, and the "+
			"next start asks again", "place", b.Where(), "err", err)
		return b, false
	}
	return bound, bound != b
}

// recordFactoryPanes records binding b as where the factory's panes are,
// in its agents store (kv store.KVHerdrPanes; a herdr binding as every build
// wrote it, terminal.Endpoint.Recorded).
func recordFactoryPanes(ctx context.Context, st *store.Store, b terminal.Endpoint) error {
	raw, err := json.Marshal(b.Recorded())
	if err != nil {
		return err
	}
	if err := st.SetKV(ctx, store.KVHerdrPanes, string(raw)); err != nil {
		return fmt.Errorf("record the factory's panes: %w", err)
	}
	return nil
}

// factoryPanesMove is the move of the factory's panes from where its agents
// store st records them (from, where its runtime drives them) to where the
// config puts them (to), for the engine (factory.PanesMove): launchd runs
// the daemon when its job's label is in XPC_SERVICE_NAME, a systemd unit
// when its environment says so (supervisedBy); ToUp asks the new
// destination through its adapter (opened once, at its first ask): off
// herdr it binds it to its server's ids (terminal.Binder: Rex's session by
// its full id, herdr-core's core by its id), as the review daemon's move
// does, which answers for a Rex session label two sessions share with a
// refusal; on herdr it lists the panes. Record writes to into st, bound when
// ToUp bound it; unbound (no server ran there) the next start binds it.
func factoryPanesMove(cfg *config.Config, st *store.Store, from, to terminal.Endpoint, log *slog.Logger) *factory.PanesMove {
	var dest terminal.Backend
	bound := to
	return &factory.PanesMove{From: from, To: to, Supervised: supervisedBy(os.Getenv, factory.LaunchLabel),
		ToUp: func(ctx context.Context) error {
			if dest == nil {
				p, err := app.OpenPanesWith(cfg, to, app.Printf{Logger: log, Level: slog.LevelDebug, Src: "herdr"}, factoryBackends)
				if err != nil {
					return err
				}
				dest = p.Terminal
			}
			if bd, ok := dest.(terminal.Binder); ok {
				got, err := bd.Bind(ctx)
				if err == nil {
					bound = got
				}
				return err
			}
			_, err := dest.List(ctx)
			return err
		},
		Record: func(ctx context.Context) error { return recordFactoryPanes(ctx, st, bound) },
	}
}

// factoryPanesNow is where the factory's agents run now: the place its
// agents store records (readFactoryPanes, read-only), which differs from
// the config's while a move of them waits (S14's move parks them there
// before it records the config's), else the config's (FactoryPanes). The
// CLI's lookups of a factory pane (`magnum open` of a fixer, `factory
// talk`'s step-in, the factory screen's o and T) look there.
func factoryPanesNow(ctx context.Context, cfg *config.Config, l paths.Layout) terminal.Endpoint {
	if rec, ok := readFactoryPanes(ctx, l.FactoryAgentsDB()); ok {
		return rec
	}
	return cfg.FactoryPanes()
}

// factoryHerdrNow is the herdr session of factoryPanesNow when that is on
// herdr, else the config's ([factory] herdr_session).
func factoryHerdrNow(ctx context.Context, cfg *config.Config, l paths.Layout) herdr.Session {
	if b := factoryPanesNow(ctx, cfg, l); !offHerdr(b) && b.Name != "" {
		return herdr.Session{Name: b.Name, Socket: cmp.Or(b.Socket, herdr.SessionSocket(b.Name))}
	}
	return cfg.FactoryHerdr()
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
// while that session is yours, which the factory never opens, off herdr,
// where no herdr client shows them, and off macOS, where no herdr client
// opens on a screen.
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
	if execx.OnMac() && !b.Same(cfg.YourPanes()) {
		open = func(ctx context.Context) error {
			_, err := reveal.Reveal(ctx, run, cfg.Terminal, "", reveal.Options{Session: b.Name, NewWindow: true})
			return err
		}
	}
	return up, open
}
