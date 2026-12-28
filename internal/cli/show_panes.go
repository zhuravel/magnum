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
// be, and the backend's app raised through run once it is, unless raise is
// false. The result always says where the pane is; an error only when the
// pane could not be found there.
func showPaneOn(ctx context.Context, cfg *config.Config, b terminal.Endpoint, run execx.Runner, pane string, raise bool) (app.Shown, error) {
	p, err := app.OpenPanesWith(cfg, b, nil, factoryBackends)
	if err != nil {
		return app.Shown{}, err
	}
	if raise {
		p = p.OnYourMachine(cfg.Layout.OpenerSocket())
	}
	return p.Show(ctx, run, pane, raise)
}

// offHerdr reports whether b is magnum's panes off herdr, where a pane is
// shown through its backend (showPaneOn), not herdr's focus and reveal.
func offHerdr(b terminal.Endpoint) bool { return b.BackendName() != terminal.BackendHerdr }

// hintOnce is s's hint (app.Shown.Hint) the first time said reads false,
// which it then sets, else "": a command, and a screen through all its
// actions (one at a time), says how a backend's app shows magnum's panes
// once, not on every line.
func hintOnce(said *bool, s app.Shown) string {
	if s.Hint == "" || *said {
		return ""
	}
	*said = true
	return s.Hint
}

// withHint is line with hint on a line of its own above it ("" adds none):
// the screens draw the last line of an action's text (lastLine), which must
// say where the pane is, and a command prints the two in the same order.
func withHint(line, hint string) string {
	if hint == "" {
		return line
	}
	return hint + "\n" + line
}

// shownLine is a shown pane in one line: where it is, the app raised and
// the note, "herdr-core session magnum, space factory, tab t-12, pane
// claude-liaison; Herdr raised", or "... pane claude-liaison (not focused:
// ...; Herdr not raised: the pane is not focused; ...)".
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
