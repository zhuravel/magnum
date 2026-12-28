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
// The first screen of yours that runs and can be shown (internal/screens:
// the most recently focused first; a PR board whose scope leaves out the
// wait's PR is skipped) is shown where it runs, in your own Herdr window too
// (the click is the one exception to magnum never touching that window:
// DECISIONS), and left a request it takes within a second. With none that
// can be shown (herdr focuses agents only), a screen goto opened in magnum's
// panes takes it there; with none of those either, a new one opens on the
// wait in a tab of its own in magnum's panes (`--goto`), and is shown there.
// One goto at a time finds or opens a screen (screens.Lock). It asks
// nothing, starts, restores or stops no agent, writes nothing to a registry,
// and for a key always exits 0 after one line on stderr, which logs/goto.log
// keeps too.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/attention"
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
// behind. Its work gets gotoWorkBudget of it, and the close of a tab whose
// command did not start the rest, gotoCloseWait (gotoCloseContext).
const (
	gotoBudget     = 15 * time.Second
	gotoCloseWait  = 2 * time.Second
	gotoWorkBudget = gotoBudget - gotoCloseWait
)

// gotoShellWait bounds the wait for a new tab's shell before the screen's
// command is typed (typed anyway after it: the shell reads it once its
// startup ends).
const gotoShellWait = 3 * time.Second

// gotoLogMax is the size at which logs/goto.log rotates (one old copy kept).
const gotoLogMax = 1 << 20

// gotoLockWait bounds the wait for another goto that finds or opens a
// screen (screens.Lock).
const gotoLockWait = 10 * time.Second

// gotoOpenWait bounds the wait for a screen goto opened to record itself,
// before goto lets the lock go; tests shorten it.
var gotoOpenWait = 5 * time.Second

// What goto says of each screen (one, and several), the command that opens
// one, and the label of the tab a new one opens in.
var (
	gotoScreenWords  = map[string]string{screens.KindFactory: "the factory screen", screens.KindBoard: "the PR board"}
	gotoScreenPlural = map[string]string{screens.KindFactory: "factory screens", screens.KindBoard: "PR boards"}
	gotoScreenCmd    = map[string]string{screens.KindFactory: "factory", screens.KindBoard: "tui"}
	gotoScreenLabel  = map[string]string{screens.KindFactory: "magnum-factory", screens.KindBoard: "magnum-tui"}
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
			"owner/repo#N, or the whole key, such as \"example/shop#7 QA on void\" or \"factory:disk\"; a PR's waits are one "+
			"item, which its key and the key of each of its waits name, and a task's number that names exactly one item "+
			"is that item). A click on an alert or on a Needs you row runs it, and "+
			"`magnum needs --json` gives each item's command as goto. A live agent of the wait's PR that is blocked on a "+
			"dialog, or the live agent pane of a PR that needs attention, is focused as `magnum attention` focuses it; a "+
			"parked session is never restored. A wait of the factory daemon (a task's questions or ready card, a fixer's "+
			"call, your own PR's staging QA, a blocker), and your own PR's while [board] own_prs = \"factory\", opens on "+
			"the factory screen with its card open; any other PR's on the PR board with the PR selected. The first "+
			"screen of yours that runs and can be shown, the one you focused last first, is shown where it runs (its "+
			"pane focused, in your own Herdr window too, and the app raised) and takes the wait within a second; a "+
			"board run with --repo, --needs-me or --auto-approved that leaves out the PR, or with --limit, which may "+
			"cut it, is skipped. With none that can be shown (herdr focuses agents only), a screen goto opened in "+
			"magnum's panes takes the wait there; with none of those either, a new one opens on the wait (`magnum "+
			"factory --goto <key>`, `magnum tui --goto <key>`) in a tab of its own in magnum's panes, which is then "+
			"shown as `magnum open` shows a pane. One goto at a time finds or opens a screen, and a goto takes 15 s "+
			"at most. A screen busy with what you type takes the wait once you are done, unless that is more than a "+
			"minute after the click. A wait that is gone says so and opens its screen all the same; a key that names "+
			"nothing says so. It asks nothing, starts, restores or stops no agent, writes "+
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
	ctx, cancel := context.WithTimeout(ctx, gotoWorkBudget) // the close of a tab has the rest of gotoBudget
	defer cancel()
	line := "magnum goto: " + actClean(gotoRun(ctx, c, key))
	fmt.Fprintln(c.Stderr, line)
	gotoLog(c.Layout, line)
	return 0
}

// gotoRun is goto of key, in its one line.
func gotoRun(ctx context.Context, c *Context, key string) string {
	if err := c.LoadConfig(); err != nil { // what waits on you reads it (gatherNeedsRows)
		return key + ": " + textx.FirstLine(err.Error())
	}
	d, err := actNewDeps(c, actFull)
	if err != nil {
		return key + ": " + textx.FirstLine(err.Error())
	}
	defer d.Close()
	return gotoMain(ctx, c, d, key)
}

// gotoMain shows the place of the wait key names, and says what it did:
// what waits on you is read as `magnum needs` reads it, the review
// daemon's rows from d's registry.
func gotoMain(ctx context.Context, c *Context, d *actDeps, key string) string {
	l, rows := gatherNeedsRows(ctx, c, d.Store)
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
		line, why, ok := gotoAgent(ctx, d, it, rows)
		if ok {
			return cmp.Or(it.Line, it.Key) + ": " + line
		}
		if why != "" {
			note = " (its agent's pane was not focused: " + why + ")"
		}
	}
	kind := gotoKind(d.Cfg, it, found, rows)
	line := gotoScreen(ctx, d, kind, it, rows) + note
	if !found {
		return key + gotoGone(l, kind) + "; " + line
	}
	return cmp.Or(it.Line, it.Key) + ": " + line
}

// gotoGone says of a wait l does not hold, which the screen of kind shows,
// that it no longer waits, or that it may when the part of l it would be in
// was not read, or the factory's home was not read in full (its tasks or
// your own PRs, which either screen's waits can be).
func gotoGone(l needyou.List, kind string) string {
	switch {
	case kind == screens.KindFactory && !l.Factory:
		return " may still wait on you (the factory daemon does not run, so its list was not read)"
	case kind == screens.KindBoard && !l.Review:
		return " may still wait on you (magnum's registry was not read)"
	case l.HomeUnread:
		return " may still wait on you (the factory's home was not read in full: its tasks or your own PRs)"
	}
	return " no longer waits on you"
}

// gotoFind is the wait of l that key names: the one of that key, else the
// one wait of the task or of the PR that a bare key (a task's number,
// owner/repo#N) names. A PR's waits are one item of l under the key of one
// of them (needyou.Merge), which keeps the key of each (Keys), so the key
// of another of its waits ("example/shop#7 QA on bart") names that item
// too, and the whole key of a wait that is gone names none, even while its
// PR still waits on something else. found is false for none, and many are
// the keys of the waits it names when it names several (a task's PRs).
func gotoFind(l needyou.List, key string) (it needyou.Item, found bool, many []string) {
	for _, x := range l.Items {
		if gotoKeyOf(x, key) {
			return x, true, nil
		}
	}
	if strings.Contains(key, " ") { // a whole key is a wait's own
		return needyou.Item{}, false, nil
	}
	want := gotoItem(key)
	var hits []needyou.Item
	for _, x := range l.Items {
		if want.Task > 0 && x.Task == want.Task || want.PR > 0 && x.PRKey() == want.PRKey() {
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

// gotoKeyOf reports whether key is item x's key or the key of a wait it
// joins (needyou.Item.Keys), the case aside.
func gotoKeyOf(x needyou.Item, key string) bool {
	return strings.EqualFold(x.Key, key) || slices.ContainsFunc(x.Keys, func(k string) bool { return strings.EqualFold(k, key) })
}

// gotoKind is the screen where you act on it: the factory screen for a
// wait of the factory daemon, a task's, a blocker's, a staging QA's, home's
// wait of your own PR that is the factory's (its lane, needyou.Item.From:
// its staging QA, what its fix lane left you), and your own PR's while the
// factory screen lists them; the PR board for any other PR's. found is
// false for a wait that is gone, known by its key's shape alone.
func gotoKind(cfg *config.Config, it needyou.Item, found bool, rows []tui.PRBoardRow) string {
	switch {
	case found && it.Daemon == needyou.DaemonFactory, it.Task > 0, it.Kind == needyou.KindFactory,
		strings.HasPrefix(it.Key, needyou.KindFactory+":"), strings.Contains(it.Key, " QA on "), it.From != "":
		return screens.KindFactory
	case cfg.OwnPRsOnFactory() && it.PRKey() != "":
		mine := ownBoardRow(cfg)
		for _, r := range rows {
			if needyou.PRKey(r.Owner+"/"+r.Repo, r.Number) == it.PRKey() && mine(r) {
				return screens.KindFactory
			}
		}
	}
	return screens.KindBoard
}

// gotoAgent focuses the live agent pane of the review daemon's wait it, as
// `magnum attention` does: an agent of its PR that is blocked on a dialog,
// else, for a PR that needs attention (gotoAttention, by the review
// daemon's rows), its judge's pane or another live one (attentionPick). ok
// is false with no such pane (a parked PR's are never restored); why then
// says why a pane there was not focused.
func gotoAgent(ctx context.Context, d *actDeps, it needyou.Item, rows []tui.PRBoardRow) (line, why string, ok bool) {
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
	if sess == nil && gotoAttention(it, rows) {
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

// gotoAttention reports whether wait it is its PR's attention (its Cause,
// needyou.Item), or the review daemon's rows (rows) say so, as the board's
// own part of the list does (tui.ReviewNeeds); a held review's is not: you
// edit and post it on the board.
func gotoAttention(it needyou.Item, rows []tui.PRBoardRow) bool {
	stuck := func(x needyou.Item) bool { return x.MustAct() && x.Cause != attention.KindReviewHeld }
	return stuck(it) || slices.ContainsFunc(tui.ReviewNeeds(rows), func(r needyou.Item) bool { return r.PRKey() == it.PRKey() && stuck(r) })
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

// gotoMiss is a running screen goto did not show, and why.
type gotoMiss struct {
	pid int
	why string
}

// gotoScreen shows it on a screen of kind, one goto at a time
// (screens.Lock), so two clicks open one screen: the first running screen
// of kind whose pane it shows (gotoRunning's order; a PR board whose scope
// leaves out the wait's PR is skipped), which takes its request; else a
// screen goto opened in magnum's panes, which takes it there unshown (on
// herdr, which focuses no screen, magnum's session revealed); else a new
// screen on it in magnum's panes. The line says why each other screen was
// not shown.
func gotoScreen(ctx context.Context, d *actDeps, kind string, it needyou.Item, rows []tui.PRBoardRow) string {
	words, dir := gotoScreenWords[kind], d.Layout.Screens()
	lctx, cancel := context.WithTimeout(ctx, gotoLockWait)
	unlock, err := screens.Lock(lctx, dir)
	cancel()
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return fmt.Sprintf("%s was not shown: another `magnum goto` still opens a screen (%s)", words, textx.FirstLine(err.Error()))
	case err != nil: // no folder or file for the lock: a click goes on without it
		gotoLog(d.Layout, "magnum goto: went on without the lock of finding or opening a screen: "+textx.FirstLine(err.Error()))
	default:
		defer unlock()
	}
	var misses []gotoMiss
	var ours *screens.Record
	oursWhy := ""
	for _, rec := range gotoRunning(ctx, dir, kind) {
		if kind == screens.KindBoard {
			if why := gotoScopeLeaves(rec.Scope, it, rows); why != "" {
				misses = append(misses, gotoMiss{rec.PID, why})
				continue
			}
		}
		s, err := gotoShowRecord(ctx, d, rec)
		if err == nil {
			return gotoHand(dir, rec.PID, it, fmt.Sprintf("%s shows it at %s", words, shownLine(s))) + gotoMissed(kind, misses)
		}
		why := textx.FirstLine(err.Error())
		if ours == nil && rec.ByGoto && gotoInPanes(rec.Pane, d.Binding) {
			ours, oursWhy = &rec, why
		}
		misses = append(misses, gotoMiss{rec.PID, why})
	}
	if ours != nil {
		misses = slices.DeleteFunc(misses, func(m gotoMiss) bool { return m.pid == ours.PID })
		return gotoHand(dir, ours.PID, it, gotoOurs(ctx, d, words, *ours, oursWhy)) + gotoMissed(kind, misses)
	}
	before := map[int]bool{}
	if recs, err := screens.List(dir); err == nil {
		for _, r := range recs {
			before[r.PID] = true
		}
	}
	line, err := gotoNewScreen(ctx, d, kind, it.Key)
	if err != nil {
		return fmt.Sprintf("%s does not run here and none opened: %s; `magnum %s --goto %s` opens it%s", words,
			textx.FirstLine(err.Error()), gotoScreenCmd[kind], actShellQuote(it.Key), gotoMissed(kind, misses))
	}
	gotoAwaitRecord(ctx, dir, kind, before)
	return line + gotoMissed(kind, misses)
}

// gotoHand leaves the screen of pid in dir the request to show it, and
// says line, or that the request was not written.
func gotoHand(dir string, pid int, it needyou.Item, line string) string {
	g := screens.Goto{Key: it.Key, Task: it.Task, Repo: it.Repo, PR: it.PR, At: inspNow().UTC()}
	if err := screens.SaveGoto(dir, pid, g); err != nil {
		return fmt.Sprintf("%s, but the request to show it there was not written: %s", line, textx.FirstLine(err.Error()))
	}
	return line
}

// gotoMissed says why the running screens of kind that misses names were
// not shown; "" for none.
func gotoMissed(kind string, misses []gotoMiss) string {
	switch len(misses) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf(" (%s that runs as pid %d was not shown: %s)", gotoScreenWords[kind], misses[0].pid, misses[0].why)
	}
	var parts []string
	for _, m := range misses {
		parts = append(parts, fmt.Sprintf("pid %d: %s", m.pid, m.why))
	}
	return fmt.Sprintf(" (%d %s that run were not shown: %s)", len(misses), gotoScreenPlural[kind], strings.Join(parts, "; "))
}

// gotoOurs says that rec, a screen goto opened in magnum's panes that was
// not shown (why), takes the request there, shown as a new screen is:
// through magnum's panes off herdr (said where it is when that fails too),
// on herdr, which focuses no screen, with magnum's session revealed.
func gotoOurs(ctx context.Context, d *actDeps, words string, rec screens.Record, why string) string {
	b := d.Binding
	if offHerdr(b) {
		if d.Show != nil {
			s, err := d.Show(ctx, b, rec.Pane.ID, true)
			if err == nil {
				return fmt.Sprintf("%s goto opened takes it at %s", words, shownLine(s))
			}
			why = textx.FirstLine(err.Error())
		}
		return fmt.Sprintf("%s goto opened takes it in pane %s of %s (not shown: %s)", words, rec.Pane.ID, b.Where(), why)
	}
	line := fmt.Sprintf("%s goto opened takes it in a tab of %s", words, b.Where())
	if d.Reveal == nil {
		return line
	}
	out, err := d.Reveal(ctx, reveal.Options{Session: b.Name})
	if err != nil {
		return fmt.Sprintf("%s (not revealed: %s)", line, textx.FirstLine(err.Error()))
	}
	return line + "; " + out.String()
}

// gotoInPanes reports whether pane p is in magnum's panes on binding b: of
// its backend, on its server's socket.
func gotoInPanes(p *screens.Pane, b terminal.Endpoint) bool {
	sock := func(s string) string { return filepath.Clean(strings.TrimPrefix(s, "unix://")) }
	return p != nil && p.Socket != "" && p.Backend == b.BackendName() && sock(p.Socket) == sock(b.Socket)
}

// gotoScopeLeaves says how the PR board of scope s leaves out the PR of it
// ("" when it shows it): its --repo names another repository, its --limit
// caps its rows (which may leave the PR out), or its --needs-me or
// --auto-approved leaves out the PR's row of rows (the review daemon's), or
// a PR rows does not have.
func gotoScopeLeaves(s *screens.Scope, it needyou.Item, rows []tui.PRBoardRow) string {
	if s == nil || it.PRKey() == "" {
		return ""
	}
	if repo := strings.TrimSpace(s.Repo); repo != "" && !gotoRepoIn(repo, it.Repo) {
		return "its --repo " + repo + " leaves the PR out"
	}
	if s.Limit > 0 { // the board cuts its rows after its own view, filter and sort
		return fmt.Sprintf("its --limit %d may leave the PR out", s.Limit)
	}
	o := prsOptions{NeedsMe: s.NeedsMe, AutoApproved: s.AutoApproved}
	if !o.NeedsMe && !o.AutoApproved {
		return ""
	}
	i := slices.IndexFunc(rows, func(r tui.PRBoardRow) bool { return needyou.PRKey(r.Owner+"/"+r.Repo, r.Number) == it.PRKey() })
	switch {
	case i >= 0 && !o.leaves(rows[i]):
		return ""
	case o.NeedsMe && (i < 0 || (prsOptions{NeedsMe: true}).leaves(rows[i])):
		return "its --needs-me leaves the PR out"
	}
	return "its --auto-approved leaves the PR out"
}

// gotoRepoIn reports whether a board's --repo scope (owner/name, or a name
// of any owner, as the board reads it) holds the repository repo
// (owner/name).
func gotoRepoIn(scope, repo string) bool {
	if strings.Contains(scope, "/") {
		return strings.EqualFold(scope, repo)
	}
	_, name, _ := strings.Cut(repo, "/")
	return strings.EqualFold(scope, name)
}

// gotoRunning is the screens of kind in dir that still run, in the order
// goto tries them (screens.Order); a record whose process ended, or whose
// pid another process has now, is removed.
func gotoRunning(ctx context.Context, dir, kind string) []screens.Record {
	recs, err := screens.List(dir)
	if err != nil {
		return nil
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
	return screens.Order(live, kind)
}

// gotoAwaitRecord waits, at most gotoOpenWait, for the screen of kind goto
// just opened to record itself in dir (a pid before does not have): the
// lock is let go only then, so the next click finds it.
func gotoAwaitRecord(ctx context.Context, dir, kind string, before map[int]bool) {
	ctx, cancel := context.WithTimeout(ctx, gotoOpenWait)
	defer cancel()
	for {
		if recs, err := screens.List(dir); err == nil && slices.ContainsFunc(recs, func(r screens.Record) bool { return r.Kind == kind && !before[r.PID] }) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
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
		win := hcterm.App{Bin: hcterm.FindApp(home), Home: gotoWindowHome(d.Cfg, p.Socket)}
		if win.Home == "" && execx.OnMac() { // elsewhere your machine knows its window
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
		if !execx.OnMac() { // the window is on your machine, which raises it too
			win, raise = app.YourWindow(d.Cfg.Layout.OpenerSocket(), p.Socket), func(context.Context, string) error { return nil }
		}
		return app.ShowPane(ctx, b.WithApp(win), ep, p.ID, app.ShowOptions{Raise: raise})
	case screens.BackendRex:
		ep, err := screenRexEndpoint(p, home, execx.HostOS(), execx.RuntimeDir())
		if err != nil {
			return app.Shown{}, err
		}
		cli, err := rexterm.FindCLI(d.Cfg.Rex.Binary, home)
		if err != nil {
			return app.Shown{}, err
		}
		b, err := rexterm.New(cli, ep)
		if err != nil {
			return app.Shown{}, err
		}
		return app.ShowPane(ctx, b, ep, p.ID, app.ShowOptions{Raise: raise})
	}
	return app.Shown{}, errors.New("herdr focuses agents only, not the pane of a screen")
}

// screenRexEndpoint is the endpoint of the session of the Rex block p names
// on its server: a block whose environment names no server (REX_SERVER is
// set off the default server alone) is on the default one, Rex for Mac's
// own on macOS (rexterm.MacSocket under home) and elsewhere the one under
// the user's runtime directory runtimeDir (execx.RuntimeDir:
// $XDG_RUNTIME_DIR, else /run/user/<uid>), <runtimeDir>/rex/server.sock. A
// block of no named session, and one of the default server with neither
// known, is an error.
func screenRexEndpoint(p screens.Pane, home, goos, runtimeDir string) (terminal.Endpoint, error) {
	sock := p.Socket
	switch {
	case sock != "":
	case goos == "darwin" && home != "":
		sock = filepath.Join(home, rexterm.MacSocket)
	case goos != "darwin" && runtimeDir != "":
		sock = filepath.Join(runtimeDir, "rex", "server.sock")
	}
	switch {
	case p.Session == "":
		return terminal.Endpoint{}, errors.New("its environment names no Rex session of its block")
	case sock == "" && goos == "darwin":
		return terminal.Endpoint{}, errors.New("its environment names no Rex server, and no home names Rex for Mac's own")
	case sock == "":
		return terminal.Endpoint{}, errors.New("its environment names no Rex server, and with no XDG_RUNTIME_DIR and no /run/user/<uid> the default one is not known")
	}
	return terminal.Endpoint{Backend: terminal.BackendRex, Name: "screen", Scope: p.Session, Socket: sock}, nil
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
// own in magnum's panes (d.Binding, where `magnum open` shows a pane), its
// environment saying goto opened it (screens.EnvOpenedBy), and shows it
// there as open does: through its backend off herdr, herdr's reveal on
// herdr. A command line no pane takes opens no tab, and a tab whose command
// does not start is closed: a click leaves no bare shell.
func gotoNewScreen(ctx context.Context, d *actDeps, kind, key string) (string, error) {
	self, err := gotoSelf()
	if err != nil {
		return "", fmt.Errorf("this binary's path: %w", err)
	}
	line := actShellQuote(self) + " " + gotoScreenCmd[kind] + " --goto " + actShellQuote(key)
	if err := terminal.CheckLine(line); err != nil {
		return "", fmt.Errorf("its command line: %w", err)
	}
	b, words := d.Binding, gotoScreenWords[kind]
	t, err := gotoTerminal(d.Cfg, b)
	if err != nil {
		return "", err
	}
	home, _ := os.UserHomeDir()
	grp, pane, err := t.Open(ctx, terminal.GroupSpec{Label: gotoScreenLabel[kind], Cwd: home,
		Env: map[string]string{screens.EnvOpenedBy: screens.OpenedByGoto}, Focus: true})
	if err != nil {
		return "", fmt.Errorf("open a tab in %s: %w", b.Where(), err)
	}
	gotoAwaitShell(ctx, t, pane.ID)
	if err := t.Run(ctx, pane.ID, line); err != nil {
		cctx, cancel := gotoCloseContext(ctx)
		defer cancel()
		closed := "its tab was closed"
		if cerr := t.CloseGroup(cctx, grp.ID); cerr != nil {
			closed = "its tab " + grp.ID + " was not closed: " + textx.FirstLine(cerr.Error())
		}
		return "", fmt.Errorf("start it in pane %s of %s: %w; %s", pane.ID, b.Where(), err, closed)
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

// gotoCloseContext is the context of the close of a tab whose command did
// not start: it holds after ctx (the work's, gotoWorkBudget) ends, for at
// most gotoCloseWait, and never past ctx's deadline and gotoCloseWait, so
// a click ends within gotoBudget.
func gotoCloseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	end := time.Now().Add(gotoCloseWait)
	if d, ok := ctx.Deadline(); ok && d.Add(gotoCloseWait).Before(end) {
		end = d.Add(gotoCloseWait)
	}
	return context.WithDeadline(context.WithoutCancel(ctx), end)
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
