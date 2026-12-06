package cli

import (
	"context"
	"strings"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/terminal"
)

// showPaneOn shows pane of magnum's panes on binding b off herdr to a
// person (app.Panes.Show over b's adapter: factoryBackends in tests, so no
// Rex or herdr-core server is reached): focused in its backend where it can
// be, and the backend's app raised through run unless raise is false. The
// result always says where the pane is; an error only when the pane could
// not be found there.
func showPaneOn(ctx context.Context, cfg *config.Config, b terminal.Endpoint, run execx.Runner, pane string, raise bool) (app.Shown, error) {
	p, err := app.OpenPanesWith(cfg, b, nil, factoryBackends)
	if err != nil {
		return app.Shown{}, err
	}
	return p.Show(ctx, run, pane, raise)
}

// offHerdr reports whether b is magnum's panes off herdr, where a pane is
// shown through its backend (showPaneOn), not herdr's focus and reveal.
func offHerdr(b terminal.Endpoint) bool { return b.BackendName() != terminal.BackendHerdr }

// shownLine is a shown pane in one line: where it is, the app raised and
// the note, "herdr-core session magnum, space factory, tab t-12, pane
// claude-liaison; Herdr raised (not focused: ...)".
func shownLine(s app.Shown) string {
	var b strings.Builder
	b.WriteString(s.Where.String())
	if s.Raised != "" {
		b.WriteString("; " + s.Raised + " raised")
	}
	if s.Note != "" {
		b.WriteString(" (" + s.Note + ")")
	}
	return b.String()
}
