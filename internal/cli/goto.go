package cli

// `magnum goto <key>`: what a click on an alert of what waits on you runs
// (a toast, a Needs you row, the goto argv of `magnum needs --json`). It
// finds the wait in the list `magnum needs` prints and shows the place
// where you act on it:
//
//   - a live agent of the wait's PR blocked on a dialog, or the live agent
//     pane of a PR that needs attention: that pane, as `magnum attention`
//     focuses it (a parked session is never restored: a click claims no
//     slot);
//   - a wait of the factory daemon (a task's questions or ready card, a
//     fixer's call, your own PR's staging QA, a blocker), or of your own PR
//     while the factory screen lists them ([board] own_prs = "factory"): the
//     factory screen, the wait's card open;
//   - any other PR's wait: the PR board, the PR selected.
//
// A screen of yours that runs (internal/screens: the most recently focused,
// else the newest) is shown where it runs, in your own Herdr window too (the
// click is the one exception to magnum never touching that window:
// DECISIONS), and left a request it takes within a second; with none, or
// one that cannot be shown (herdr focuses agents only), a new one opens on
// the wait in a tab of its own in magnum's panes (`--goto`), and is shown
// there. It asks nothing, starts, restores or stops no agent, writes nothing
// to a registry, and for a key always exits 0 after one line on stderr, which
// logs/goto.log keeps too.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/screens"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

const gotoUsage = "goto <key>"

// gotoBudget bounds a whole goto: a click must never leave a process
// behind.
const gotoBudget = 15 * time.Second

// gotoShellWait bounds the wait for a new tab's shell before the screen's
// command is typed (typed anyway after it: the shell reads it once its
// startup ends).
const gotoShellWait = 3 * time.Second

// gotoLogMax is the size at which logs/goto.log rotates (one old copy kept).
const gotoLogMax = 1 << 20

// What goto says of each screen, the command that opens one, and the label
// of the tab a new one opens in.
var (
	gotoScreenWords = map[string]string{screens.KindFactory: "the factory screen", screens.KindBoard: "the PR board"}
	gotoScreenCmd   = map[string]string{screens.KindFactory: "factory", screens.KindBoard: "tui"}
	gotoScreenLabel = map[string]string{screens.KindFactory: "magnum-factory", screens.KindBoard: "magnum-tui"}
)

// The seams of goto; tests replace them.
var (
	// gotoSelf is this binary's absolute path, which a new screen runs and
	// `magnum needs --json` gives in each item's goto.
	gotoSelf = os.Executable
	// gotoShowScreen shows the pane a running screen of yours is in
	// (showScreenPane).
	gotoShowScreen = showScreenPane
	// gotoTerminal is the terminal of magnum's panes on binding b, where
	// goto opens a new screen.
	gotoTerminal = func(cfg *config.Config, b terminal.Endpoint) (terminal.Backend, error) {
		p, err := app.OpenPanesWith(cfg, b, nil, factoryBackends)
		if err != nil {
			return nil, err
		}
		if p.Terminal == nil {
			return nil, fmt.Errorf("no terminal of magnum's panes in %s", b.Where())
		}
		return p.Terminal, nil
	}
)

func newGotoCmd(c *Context) *cobra.Command {
	cmd := newCommand(groupAct, gotoUsage, "show where a wait on you is acted on: its card, its PR's row or its agent's pane",
		"Show the place where you act on one wait on you, the one of this key in `magnum needs` (a task's number, a PR's "+
			"owner/repo#N, or the whole key, such as \"example/shop#7 QA on void\" or \"factory:disk\"; a task's number or a "+
			"PR's key that names exactly one wait is that wait). A click on an alert or on a Needs you row runs it, and "+
			"`magnum needs --json` gives each item's command as goto. A live agent of the wait's PR that is blocked on a "+
			"dialog, or the live agent pane of a PR that needs attention, is focused as `magnum attention` focuses it; a "+
			"parked session is never restored. A wait of the factory daemon (a task's questions or ready card, a fixer's "+
			"call, your own PR's staging QA, a blocker), and your own PR's while [board] own_prs = \"factory\", opens on "+
			"the factory screen with its card open; any other PR's on the PR board with the PR selected. A screen of "+
			"yours that runs is shown where it runs (its pane focused, in your own Herdr window too, and the app raised) "+
			"and takes the wait within a second; with none, or on herdr, which focuses agents only, a new one opens on "+
			"the wait (`magnum factory --goto <key>`, `magnum tui --goto <key>`) in a tab of its own in magnum's panes, "+
			"which is then shown as `magnum open` shows a pane. A wait that is gone says so and opens its screen all "+
			"the same; a key that names nothing says so. It asks nothing, starts, restores or stops no agent, writes "+
			"to no registry, and for a key exits 0 after one line on stderr, which logs/goto.log keeps too.",
		func(pos []string) int { return runGoto(c, pos) })
	cmd.ValidArgsFunction = completeFirst(c.completePRs)
	return cmd
}

func runGoto(c *Context, pos []string) int {
	key := strings.Join(strings.Fields(strings.Join(pos, " ")), " ")
	if key == "" { // a click always names its wait: a person typed the command alone
		return actUsage(c, "goto", "which wait? `magnum needs` lists them by key", gotoUsage)
	}
	ctx, stop := signalContext()
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, gotoBudget)
	defer cancel()
	line := "magnum goto: " + actClean(gotoRun(ctx, c, key))
	fmt.Fprintln(c.Stderr, line)
	gotoLog(c.Layout, line)
	return 0
}

// gotoRun is goto of key, in its one line.
func gotoRun(ctx context.Context, c *Context, key string) string {
	d, err := actNewDeps(c, actFull)
	if err != nil {
		return key + ": " + textx.FirstLine(err.Error())
	}
	defer d.Close()
	return gotoMain(ctx, d, key)
}

// gotoMain shows the place of the wait key names, and says what it did.
func gotoMain(ctx context.Context, d *actDeps, key string) string {
	l, rows := gotoNeeds(ctx, d)
	it, found, many := gotoFind(l, key)
	switch {
	case len(many) > 1:
		return fmt.Sprintf("%s names %d waits on you (%s): `magnum goto` one of them by its key", key, len(many), strings.Join(many, ", "))
	case !found:
		it = gotoItem(key)
		if it.Task == 0 && it.PR == 0 && !strings.HasPrefix(key, needyou.KindFactory+":") {
			return key + " names nothing that waits on you (`magnum needs` lists what does)"
		}
	}
	note := ""
	if found {
		line, why, ok := gotoAgent(ctx, d, it)
		if ok {
			return cmp.Or(it.Line, it.Key) + ": " + line
		}
		if why != "" {
			note = " (its agent's pane was not focused: " + why + ")"
		}
	}
	kind := gotoKind(d.Cfg, it, found, rows)
	line := gotoScreen(ctx, d, kind, it) + note
	if !found {
		return key + gotoGone(l, kind) + "; " + line
	}
	return cmp.Or(it.Line, it.Key) + ": " + line
}

// gotoGone says of a wait l does not hold, which the screen of kind shows,
// that it no longer waits, or that it may when the part of l it would be in
// was not read.
func gotoGone(l needyou.List, kind string) string {
	switch {
	case kind == screens.KindFactory && !l.Factory:
		return " may still wait on you (the factory daemon does not run, so its list was not read)"
	case kind == screens.KindBoard && !l.Review:
		return " may still wait on you (magnum's registry was not read)"
	}
	return " no longer waits on you"
}

// gotoNeeds is what waits on you now, as `magnum needs` reads it, and the
// review daemon's rows it read.
func gotoNeeds(ctx context.Context, d *actDeps) (needyou.List, []tui.PRBoardRow) {
	fitems, fok := readFactoryNeeds(d.Layout, controlSys.FactoryAlive(d.Layout))
	rows, rok := reviewRows(ctx, d.Store, d.Cfg, d.Layout)
	return needsOf(fitems, fok, rows, rok, inspNow()), rows
}

// gotoFind is the wait of l that key names: the one of that key, else the
// one wait of the task or of the PR (owner/repo#N alone) key names; found
// is false for none, and many are the keys of the waits it names when it
// names several.
func gotoFind(l needyou.List, key string) (it needyou.Item, found bool, many []string) {
	for _, x := range l.Items {
		if strings.EqualFold(x.Key, key) {
			return x, true, nil
		}
	}
	want := gotoItem(key)
	var hits []needyou.Item
	for _, x := range l.Items {
		if want.Task > 0 && x.Task == want.Task || want.PR > 0 && !strings.Contains(key, " ") && x.PRKey() == want.PRKey() {
			hits = append(hits, x)
		}
	}
	if len(hits) == 1 {
		return hits[0], true, nil
	}
	for _, x := range hits {
		many = append(many, x.Key)
	}
	return needyou.Item{}, false, many
}

// gotoKind is the screen where you act on it: the factory screen for a
// wait of the factory daemon, a task's, a blocker's, a staging QA's, and
// your own PR's while the factory screen lists them; the PR board for any
// other PR's. found is false for a wait that is gone, known by its key's
// shape alone.
func gotoKind(cfg *config.Config, it needyou.Item, found bool, rows []tui.PRBoardRow) string {
	switch {
	case found && it.Daemon == needyou.DaemonFactory, it.Task > 0, it.Kind == needyou.KindFactory,
		strings.HasPrefix(it.Key, needyou.KindFactory+":"), strings.Contains(it.Key, " QA on "):
		return screens.KindFactory
	case cfg.OwnPRsOnFactory() && it.PRKey() != "":
		self := cfg.SelfMatch()
		for _, r := range rows {
			if needyou.PRKey(r.Owner+"/"+r.Repo, r.Number) == it.PRKey() && ownOnFactory(cfg, self, r) {
				return screens.KindFactory
			}
		}
	}
	return screens.KindBoard
}

// gotoAgent focuses the live agent pane of the review daemon's wait it, as
// `magnum attention` does: an agent of its PR that is blocked on a dialog,
// else, for a PR that needs attention, its judge's pane or another live
// one (attentionPick). ok is false with no such pane (a parked PR's are
// never restored); why then says why a pane there was not focused.
func gotoAgent(ctx context.Context, d *actDeps, it needyou.Item) (line, why string, ok bool) {
	if it.Daemon != needyou.DaemonReview || it.PRKey() == "" || d.Store == nil || d.Herdr == nil {
		return "", "", false
	}
	t, err := d.resolveRef(ctx, it.PRKey())
	if err != nil || !t.hasPR() {
		return "", "", false
	}
	all, err := d.Store.SessionsByPR(ctx, t.PR.ID)
	if err != nil {
		return "", "", false
	}
	var live []store.Session
	for _, s := range all {
		if s.State == store.SessionLive && (store.Deref(s.HerdrPaneID) != "" || store.Deref(s.AgentName) != "") {
			live = append(live, s)
		}
	}
	sess, reason := gotoBlocked(ctx, d, live), "blocked"
	if sess == nil && it.Wait == tui.WaitNeedsAttention {
		sess, reason = attentionPick(d.Cfg, live), attentionKinds[attentionNeeds]
	}
	if sess == nil {
		return "", "", false
	}
	res := actFocusResult{PR: d.actLabel(t.full(), t.PR.Number), URL: t.PR.URL, Role: sess.Role, Reason: reason}
	if err := d.focus(ctx, &res, *sess, false, false); err != nil {
		return "", textx.FirstLine(err.Error()), false
	}
	return strings.ReplaceAll(actFocusLine(res), "\n", "; "), "", true
}

// gotoBlocked is the session of live whose agent herdr shows blocked on a
// dialog; nil for none, and when the panes do not answer.
func gotoBlocked(ctx context.Context, d *actDeps, live []store.Session) *store.Session {
	if len(live) == 0 {
		return nil
	}
	snap, err := d.Herdr.Snapshot(ctx)
	if err != nil {
		return nil
	}
	for i := range live {
		if ag, ok := attentionAgent(snap, live[i]); ok && ag.AgentStatus == herdr.StatusBlocked {
			return &live[i]
		}
	}
	return nil
}

// gotoScreen shows it on the screen of kind: the running one's pane, then
// its request; else a new screen on it in magnum's panes.
func gotoScreen(ctx context.Context, d *actDeps, kind string, it needyou.Item) string {
	words, dir := gotoScreenWords[kind], d.Layout.Screens()
	why := ""
	if rec, ok := gotoRunning(ctx, dir, kind); ok {
		s, err := gotoShowRecord(ctx, d, rec)
		if err == nil {
			g := screens.Goto{Key: it.Key, Task: it.Task, Repo: it.Repo, PR: it.PR, At: inspNow().UTC()}
			if err := screens.SaveGoto(dir, rec.PID, g); err != nil {
				return fmt.Sprintf("%s is at %s, but the request to show it there was not written: %s", words, shownLine(s), textx.FirstLine(err.Error()))
			}
			return fmt.Sprintf("%s shows it at %s", words, shownLine(s))
		}
		why = fmt.Sprintf(" (%s that runs as pid %d was not shown: %s)", words, rec.PID, textx.FirstLine(err.Error()))
	}
	line, err := gotoNewScreen(ctx, d, kind, it.Key)
	if err != nil {
		return fmt.Sprintf("%s does not run here and none opened: %s; `magnum %s --goto %s` opens it%s", words,
			textx.FirstLine(err.Error()), gotoScreenCmd[kind], actShellQuote(it.Key), why)
	}
	return line + why
}

// gotoRunning is the screen of kind goto shows (screens.Pick) among the
// records in dir of screens that still run; a record whose process ended,
// or whose pid another process has now, is removed.
func gotoRunning(ctx context.Context, dir, kind string) (screens.Record, bool) {
	recs, err := screens.List(dir)
	if err != nil {
		return screens.Record{}, false
	}
	var live []screens.Record
	for _, r := range recs {
		start, err := screenStart(ctx, r.PID)
		switch {
		case err == nil && start == r.Start:
			live = append(live, r)
		case err == nil, errors.Is(err, syscall.ESRCH):
			_ = screens.Remove(dir, r.PID)
		}
	}
	return screens.Pick(live, kind)
}

// gotoShowRecord shows the pane of the running screen rec: an error when
// it runs in no pane magnum knows or the pane was not focused.
func gotoShowRecord(ctx context.Context, d *actDeps, rec screens.Record) (app.Shown, error) {
	if rec.Pane == nil {
		return app.Shown{}, errors.New("it runs in no pane magnum knows (a terminal app's own tab)")
	}
	s, err := gotoShowScreen(ctx, d, *rec.Pane)
	switch {
	case err != nil:
		return app.Shown{}, err
	case !s.Focused:
		return app.Shown{}, errors.New(cmp.Or(s.Note, "its pane was not focused"))
	}
	return s, nil
}

// showScreenPane shows pane p of a screen of yours where it runs, its app
// raised once it is focused (app.ShowPane): on herdr-core in the Herdr
// window of its core session (magnum's, [herdr_core] app_home; your own
// core session's, your own window's home: the click's exception), its
// space found by its address (hcterm.SpaceOf); on Rex in its session on its
// server. herdr focuses agents only, so a screen there is never shown.
func showScreenPane(ctx context.Context, d *actDeps, p screens.Pane) (app.Shown, error) {
	var raise func(context.Context, string) error
	if d.Run != nil {
		raise = func(ctx context.Context, a string) error { return reveal.RaiseApp(ctx, d.Run, a) }
	}
	home, _ := os.UserHomeDir()
	switch p.Backend {
	case screens.BackendHerdrCore:
		window := gotoWindowHome(d.Cfg, p.Socket)
		if window == "" {
			return app.Shown{}, fmt.Errorf("no Herdr window of core session %q is known", app.CoreSession(p.Socket))
		}
		space, err := hcterm.SpaceOf(ctx, p.Socket, p.ID)
		if err != nil {
			return app.Shown{}, err
		}
		ep := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: space, Socket: p.Socket}
		b, err := hcterm.New(ep)
		if err != nil {
			return app.Shown{}, err
		}
		return app.ShowPane(ctx, b.WithApp(hcterm.App{Bin: hcterm.FindApp(home), Home: window}), ep, p.ID, app.ShowOptions{Raise: raise})
	case screens.BackendRex:
		if p.Session == "" || p.Socket == "" {
			return app.Shown{}, errors.New("its environment names no Rex session or server of its block")
		}
		cli, err := rexterm.FindCLI(d.Cfg.Rex.Binary, home)
		if err != nil {
			return app.Shown{}, err
		}
		ep := terminal.Endpoint{Backend: terminal.BackendRex, Name: "screen", Scope: p.Session, Socket: p.Socket}
		b, err := rexterm.New(cli, ep)
		if err != nil {
			return app.Shown{}, err
		}
		return app.ShowPane(ctx, b, ep, p.ID, app.ShowOptions{Raise: raise})
	}
	return app.Shown{}, errors.New("herdr focuses agents only, not the pane of a screen")
}

// gotoWindowHome is the home of the Herdr window that shows the core
// session whose socket is sock: [herdr_core] app_home for magnum's core,
// your own window's for your own core session (config.HerdrCoreYours:
// $XDG_CONFIG_HOME/herdr-app when that is set, else config.HerdrAppYours,
// as the app reads it); "" for another core session.
func gotoWindowHome(cfg *config.Config, sock string) string {
	switch {
	case cfg.HerdrCore.Socket != "" && filepath.Clean(sock) == filepath.Clean(cfg.HerdrCore.Socket):
		return cfg.HerdrCore.AppHome
	case !strings.EqualFold(app.CoreSession(sock), config.HerdrCoreYours):
		return ""
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "herdr-app")
	}
	return paths.Expand(config.HerdrAppYours)
}

// gotoNewScreen opens a screen of kind on the wait of key in a tab of its
// own in magnum's panes (d.Binding, where `magnum open` shows a pane), and
// shows it there as open does: through its backend off herdr, herdr's
// reveal on herdr.
func gotoNewScreen(ctx context.Context, d *actDeps, kind, key string) (string, error) {
	self, err := gotoSelf()
	if err != nil {
		return "", fmt.Errorf("this binary's path: %w", err)
	}
	b, words := d.Binding, gotoScreenWords[kind]
	t, err := gotoTerminal(d.Cfg, b)
	if err != nil {
		return "", err
	}
	home, _ := os.UserHomeDir()
	_, pane, err := t.Open(ctx, terminal.GroupSpec{Label: gotoScreenLabel[kind], Cwd: home, Focus: true})
	if err != nil {
		return "", fmt.Errorf("open a tab in %s: %w", b.Where(), err)
	}
	gotoAwaitShell(ctx, t, pane.ID)
	line := actShellQuote(self) + " " + gotoScreenCmd[kind] + " --goto " + actShellQuote(key)
	if err := t.Run(ctx, pane.ID, line); err != nil {
		return "", fmt.Errorf("start it in pane %s of %s: %w", pane.ID, b.Where(), err)
	}
	if offHerdr(b) {
		if d.Show == nil {
			return fmt.Sprintf("opened %s in pane %s of %s", words, pane.ID, b.Where()), nil
		}
		s, err := d.Show(ctx, b, pane.ID, true)
		if err != nil {
			return fmt.Sprintf("opened %s in pane %s of %s (not shown: %s)", words, pane.ID, b.Where(), textx.FirstLine(err.Error())), nil
		}
		return fmt.Sprintf("opened %s at %s", words, shownLine(s)), nil
	}
	if d.Reveal == nil {
		return fmt.Sprintf("opened %s in a tab of %s", words, b.Where()), nil
	}
	out, err := d.Reveal(ctx, reveal.Options{Session: b.Name})
	if err != nil {
		return fmt.Sprintf("opened %s in a tab of %s (not revealed: %s)", words, b.Where(), textx.FirstLine(err.Error())), nil
	}
	return fmt.Sprintf("opened %s in a tab of %s; %s", words, b.Where(), out.String()), nil
}

// gotoAwaitShell waits, at most gotoShellWait, for the new pane's shell to
// be idle (terminal.IdleShell), so the screen's command is not typed while
// its startup files run.
func gotoAwaitShell(ctx context.Context, t terminal.Backend, pane string) {
	ctx, cancel := context.WithTimeout(ctx, gotoShellWait)
	defer cancel()
	for {
		if p, err := t.Process(ctx, pane); err == nil && terminal.IdleShell(p) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// gotoLog appends line to logs/goto.log, best effort.
func gotoLog(l paths.Layout, line string) {
	if !l.Valid() {
		return
	}
	f, err := app.OpenRotating(filepath.Join(l.Logs(), "goto.log"), gotoLogMax, 1)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", time.Now().UTC().Format(time.RFC3339), execx.Redact(line))
}
