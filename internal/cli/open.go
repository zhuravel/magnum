package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

const openUsage = "open <ref> [--role <role>] [--no-reveal] [--new-window] [--json] [--yes] [--timeout 5m] [--workspace id] [--cwd path]"

type openOpts struct {
	role, workspace, cwd           string
	noReveal, newWindow, json, yes bool
	timeout                        time.Duration
	// factory is set for one of magnum's review panes of a PR the factory
	// fixes (--role): open's rule for them, but no restore (openRestore).
	factory bool
}

func newOpenCmd(c *Context) *cobra.Command {
	var o openOpts
	cmd := newCommand(groupAct, openUsage, "focus a PR's agent pane in herdr and bring herdr to the front",
		"Focus a PR's agent pane (its watch's judge by default, the fixer's while a fix loop's fixer works, or any role of the watch with --role; "+
			"`magnum roles` lists them) in herdr and bring the terminal to the front; without a herdr client a "+
			"new terminal tab (or --new-window) is opened. A parked PR is restored by the daemon first: a slot "+
			"is claimed, reviewed_sha checked out, the judge resumed, and the PR and slot held for you as a pin "+
			"holds them, until the later of [daemon] open_hold (30m) after the open and human_cooldown after your "+
			"last input in its panes, when the hold ends by itself (open_hold = \"0\" pins them until `magnum unpin`; "+
			"`magnum pin` makes the hold lasting). A terminal asks y/N before a restore (--yes does not; nor do "+
			"--json and a script, which restore at once); a focus of a live pane asks nothing. When the "+
			"role's pane is gone (its session lost or closed, as magnum closes a retired session's pane), a live agent "+
			"pane of the PR is focused instead, the judge's first; with none, a parked session of another role the watch runs "+
			"restores the PR when no --role is given (the newest one), else `magnum review` lays out new panes.\n\n"+
			"On a PR the factory fixes (handed over: `magnum fix --handover`), open with no --role (or --role fx-fixer) shows the "+
			"factory's fixer: its open session on the PR's fix work, read from the factory's agents store, focused in the "+
			"factory's herdr session ([factory] herdr_session) and revealed there. A fixer with no pane open, a pane herdr no "+
			"longer has, or no agent of the factory yet says so and what brings the fixer back: `magnum fix <ref>` when no loop "+
			"runs, else the loop's step (the factory brings the fixer back at its next turn), when a fix in line starts, or what a "+
			"loop held for you waits for; nothing is queued, and magnum never restores a session of such a PR. While the factory's "+
			"loop waits on magnum's re-review of its push, its fixer rests, and open with no --role focuses magnum's review instead: "+
			"the judge's live pane, else another live pane of the PR's review roles; with none it says that the fixer rests while "+
			"magnum re-reviews the head and what the review waits for. --role naming a review role of the watch focuses magnum's live "+
			"pane as before (a parked one is refused, not restored), and magnum's own fix role is refused.",
		func(pos []string) int { return runOpen(c, o, pos) })
	fs := cmd.Flags()
	fs.StringVar(&o.role, "role", "", "pane to focus: "+roleFlagHelp)
	fs.BoolVar(&o.noReveal, "no-reveal", false, "only focus inside herdr; do not bring the terminal to the front")
	fs.BoolVar(&o.newWindow, "new-window", false, "open a new terminal window (not a tab) when no herdr client is found")
	fs.BoolVar(&o.json, "json", false, "print what was focused and revealed as JSON (a restore does not ask first)")
	fs.BoolVar(&o.yes, "yes", false, "restore a parked PR without asking first")
	fs.DurationVar(&o.timeout, "timeout", 5*time.Minute, "how long to wait for the daemon to restore a parked PR")
	fs.StringVar(&o.workspace, "workspace", "", "herdr workspace id instead of a PR (plugin context)")
	fs.StringVar(&o.cwd, "cwd", "", "directory inside a magnum slot instead of a PR (plugin context)")
	c.completeRole(cmd)
	completePluginContext(cmd)
	cmd.ValidArgsFunction = completeFirst(c.completePRs)
	return cmd
}

func runOpen(c *Context, o openOpts, pos []string) int {
	if len(pos) > 1 {
		return actUsage(c, "open", "one PR at a time", openUsage)
	}
	ref := ""
	if len(pos) == 1 {
		ref = pos[0]
	}
	if ref == "" && o.workspace == "" && o.cwd == "" {
		return actUsage(c, "open", "which PR?", openUsage)
	}
	d, err := actNewDeps(c, actFull)
	if err != nil {
		return cmdFail(c, "open", err)
	}
	defer d.Close()
	ctx, stop := signalContext()
	defer stop()
	return openMain(ctx, c, d, ref, o)
}

func openMain(ctx context.Context, c *Context, d *actDeps, ref string, o openOpts) int {
	if err := actKnownRole(d.Cfg, o.role); err != nil && !isFactoryFixer(d.Cfg, o.role) {
		return actUsage(c, "open", err.Error(), openUsage)
	}
	t, err := d.resolve(ctx, ref, o.workspace, o.cwd)
	if err != nil {
		return cmdFail(c, "open", verbFix("open", err))
	}
	if !t.hasPR() {
		return cmdFail(c, "open", fmt.Errorf("slot %s holds no PR", t.Slot.Name))
	}
	// A PR the factory fixes (open_factory.go): its fixer's pane is the
	// factory's, and magnum restores none of its panes.
	owned, err := fixOwnerOf(ctx, d.Store, t.PR.ID)
	if err != nil {
		label := d.actLabel(t.full(), t.PR.Number)
		return openFail(c, o, actFocusResult{PR: label, URL: t.PR.URL}, fmt.Errorf("%s: %w", label, err))
	}
	if owned {
		label := d.actLabel(t.full(), t.PR.Number)
		fixer, err := openFactoryRole(d.Cfg, t, label, o.role)
		switch {
		case err != nil:
			return openFail(c, o, actFocusResult{PR: label, URL: t.PR.URL, Role: o.role}, err)
		case fixer:
			return openFactory(ctx, c, d, t, label, o)
		}
		o.factory = true
	}
	named := strings.TrimSpace(o.role) != ""
	if !named {
		// While a fix loop's fixer works in the slot, its pane is the one to
		// see: the judge's may be parked, or laid out and never started.
		if fs, _ := statusFix(ctx, d.Store, t.PR.ID); fs != nil && fs.Phase == engine.FixPhaseFixing && fs.Role != "" {
			o.role = fs.Role
		}
	}
	spec, err := actRoleFor(d.Cfg, t.full(), o.role)
	if err != nil {
		return cmdFail(c, "open", err)
	}
	flag := d.openFlagNow(ctx, t.PR.ID)
	if !named {
		// The judge's session gone (lost or closed) and another role's
		// parked: that conversation restores the PR, as --role would (none
		// of the kind of the PR's Codex flag, which the daemon refuses).
		if all, err := d.Store.SessionsByPR(ctx, t.PR.ID); err == nil {
			if r := engine.OpenRestoreRole(all, spec.Name, engine.OpenRestorableFor(d.Cfg, t.full(), flag)); r != spec.Name {
				if alt, err := actRoleFor(d.Cfg, t.full(), r); err == nil {
					spec = alt
				}
			}
		}
	}
	// On a Codex-flagged PR the daemon opens the fallback judge in the
	// judge's place (engine.OpenFlaggedRole): that is the pane to focus
	// and wait for, while the request still names the role asked for.
	asked := spec.Name
	spec = openedRole(d.Cfg, spec, flag)
	role := spec.Name
	label := d.actLabel(t.full(), t.PR.Number)
	res := actFocusResult{PR: label, URL: t.PR.URL, Role: role}

	judge := actJudgeFor(d.Cfg, t.full())
	sess, err := d.Store.LiveSessionByPRRole(ctx, t.PR.ID, role)
	if err == nil && store.Deref(sess.HerdrPaneID) == "" && store.Deref(sess.AgentName) == "" {
		err = store.ErrNotFound // still starting: wait for its pane like a restore
	}
	focused := false
	if errors.Is(err, store.ErrNotFound) {
		sess, err = openRestore(ctx, c, d, t, asked, role, label, flag, o)
		if err == nil {
			res.Role = sess.Role // the role the daemon opened: the fallback judge, when the flag came with the restore
		}
		if gone, ok := errors.AsType[*openGoneError](err); ok {
			// The role's pane was closed with its session (lost, or closed):
			// any live pane of the PR beats an error.
			note := fmt.Sprintf("the %s session is %s and its pane gone; focused %%s (`magnum review %s` lays out new panes)",
				actRoleName(role), gone.state, label)
			if ok, ferr := d.focusLivePane(ctx, &res, t.PR.ID, judge, role, note, o); ok {
				err, focused = ferr, true
			}
		}
	}
	if err == nil && !focused {
		err = d.focus(ctx, &res, sess, o.noReveal, o.newWindow)
		if err != nil && herdr.IsCode(err, herdr.CodeAgentNotFound) {
			// herdr focuses agents only: a shell role's pane is a plain shell
			// beside the judge, and an agent role's pane may be gone (closed
			// by hand before a tick saw it), so focus a live agent of the PR.
			note := fmt.Sprintf("the %s pane is gone; focused %%s", actRoleName(role))
			if spec.IsShell() {
				note = fmt.Sprintf("herdr focuses agents only; focused %%s beside the %s pane", actRoleName(role))
			}
			if ok, ferr := d.focusLivePane(ctx, &res, t.PR.ID, judge, role, note, o); ok {
				err = ferr
			}
		}
	}
	if errors.Is(err, errOpenDeclined) {
		fmt.Fprintln(c.Stderr, "nothing restored")
		if ctx.Err() != nil {
			return 130
		}
		return 1
	}
	if err != nil {
		return openFail(c, o, res, err)
	}
	if o.json {
		_ = writeJSON(c.Stdout, res)
		return 0
	}
	fmt.Fprintln(c.Stdout, actFocusLine(res))
	return 0
}

func openFail(c *Context, o openOpts, res actFocusResult, err error) int {
	if o.json {
		_ = writeJSON(c.Stdout, struct {
			actFocusResult
			Error string `json:"error"`
		}{res, err.Error()})
		return 1
	}
	return cmdFail(c, "open", err)
}

// errOpenDeclined is openRestore's answer when the operator said no to the
// restore's question.
var errOpenDeclined = errors.New("restore declined")

// openRolesOf are the roles `magnum open` of the PR without --role asks the
// daemon for and opens, as openMain resolves them (engine.OpenRoles): the
// fixer's while a fix loop's fixer works (statusFix), else the watch's
// judge, or the parked role that stands in for it; on a PR with flag, its
// Codex flag (nil: none), the fallback judge opened in the judge's place.
func openRolesOf(ctx context.Context, st *store.Store, cfg *config.Config, prID int64, full string, flag *engine.CodexFlag,
	all []store.Session) (asked, opened string) {
	fs, _ := statusFix(ctx, st, prID)
	return engine.OpenRoles(cfg, full, fs, flag, all)
}

// openRoleOf is the role `magnum open` of the PR opens without --role
// (openRolesOf, with the PR's Codex flag as its record says: on a flagged
// PR the fallback judge in the judge's place).
func openRoleOf(ctx context.Context, st *store.Store, cfg *config.Config, prID int64, full string, all []store.Session) string {
	_, opened := openRolesOf(ctx, st, cfg, prID, full, openFlagOf(ctx, st, prID), all)
	return opened
}

// openFlagOf is the PR's Codex flag record (codexFlagOf), nil for none:
// the screens' y/N for o reads it.
func openFlagOf(ctx context.Context, st *store.Store, prID int64) *engine.CodexFlag {
	f, ok := codexFlagOf(ctx, st, prID)
	if !ok {
		return nil
	}
	return &f
}

// openFlagNow is the PR's Codex flag as the daemon's open reads it
// (engine.CodexFlagNow: its own record, else the factory's stack links,
// read now; a read that fails counts), nil for none: `magnum open` resolves
// its roles and hints by it.
func (d *actDeps) openFlagNow(ctx context.Context, prID int64) *engine.CodexFlag {
	if d.Store == nil || prID == 0 {
		return nil
	}
	f, ok := engine.CodexFlagNow(ctx, d.Store, d.Cfg, d.FactoryLinks, prID)
	if !ok {
		return nil
	}
	return &f
}

// openedRole is the role `magnum open` asked for spec opens on a PR with
// flag (nil: none), as the daemon does (engine.OpenFlaggedRole).
func openedRole(cfg *config.Config, spec config.Role, flag *engine.CodexFlag) config.Role {
	if flag == nil {
		return spec
	}
	return engine.OpenFlaggedRole(cfg, spec, *flag, true)
}

// openHintOf is the hint to resume session s by hand (openResumeHint), none
// for a session of the kind of flag, the PR's Codex flag (nil: none): a
// flagged PR's Codex conversation is never one to go on with.
func openHintOf(cfg *config.Config, s *store.Session, flag *engine.CodexFlag) string {
	if s == nil || flag != nil && openSessionKind(cfg, *s) == cmp.Or(flag.Kind, config.KindCodex) {
		return ""
	}
	return openResumeHint(cfg, s)
}

// openSessionKind is the agent kind of session s: its own, else its role's.
func openSessionKind(cfg *config.Config, s store.Session) string {
	if k := store.Deref(s.AgentKind); k != "" {
		return k
	}
	if r, ok := cfg.RoleByNameOrAlias(nil, s.Role); ok {
		return r.AgentKind()
	}
	return ""
}

// openHoldEnd is when h, the hold `magnum open` set on PR prID, ends: its
// Until, or human_cooldown after the PR's last input when that is later
// (engine.OpenHold.End; d is the zero Daemon without a config).
func openHoldEnd(ctx context.Context, st *store.Store, d config.Daemon, h engine.OpenHold, prID int64) time.Time {
	var at *time.Time
	if pr, err := st.PRByID(ctx, prID); err == nil {
		at = pr.HumanActiveAt
	}
	return h.End(d, at)
}

// openRestore handles a PR without a live session for role: a parked one is
// handed to the daemon (request "open": claim a slot, resume the sessions,
// hold the PR) and waited for, after a y on a terminal (not with --yes or
// --json: integrations call open, and a declined question is
// errOpenDeclined); anything else gets the exact next step. asked is the
// role the request names: role itself, or on a Codex-flagged PR the judge
// whose place the fallback judge (role) takes, whose sessions restore the
// PR while role has none of its own. flag is the PR's flag as openMain read
// it, as the daemon reads it (openFlagNow: its own, or the links', read
// now; nil for none). Once the daemon
// answers, the flag is read again (it may have written a link's), and the
// wait is for the role it opened; for a Codex judge asked for, a live
// session of the watch's fallback judge ends the wait too, as the daemon
// starts it when it cannot read the flag or the links
// (engine.OpenFallbackFor). No hint to resume a session of the flagged kind
// by hand is printed (openHintOf), with no daemon either and while the flag
// cannot be read, nor after the daemon's refusal of that kind
// (engine.OpenFlagWords).
func openRestore(ctx context.Context, c *Context, d *actDeps, t actTarget, asked, role, label string, flag *engine.CodexFlag,
	o openOpts) (store.Session, error) {
	all, err := d.Store.SessionsByPR(ctx, t.PR.ID)
	if err != nil {
		return store.Session{}, err
	}
	parked, latest, starting := engine.OpenSessions(all, role)
	if parked == nil && !starting && asked != role {
		// The fallback judge has no session of its own yet: the judge's
		// restore the PR, and the daemon starts the fallback.
		parked, latest, starting = engine.OpenSessions(all, asked)
		if starting {
			parked, starting = latest, false
		}
	}
	if parked == nil && !starting {
		if latest != nil {
			return store.Session{}, &openGoneError{state: latest.State,
				msg: fmt.Sprintf("the %s session of %s is %s: `magnum review %s` starts a new round with fresh sessions", actRoleName(role), label, latest.State, label)}
		}
		return store.Session{}, fmt.Errorf("%s has no %s session yet (PR state %s): `magnum review %s` starts one", label, actRoleName(role), t.PR.State, label)
	}
	hint := openHintOf(d.Cfg, parked, flag)
	if o.factory && !starting {
		// A restore claims a slot of magnum's and holds the PR there for you:
		// on a PR the factory fixes it is never asked (nothing is queued).
		return store.Session{}, fmt.Errorf("the %s session of %s is parked, and the factory fixes this PR: magnum restores no session of it "+
			"(the restore would hold the PR in a slot of magnum's); `magnum review %s` lays out new panes%s", actRoleName(role), label, label, hint)
	}
	reqID := int64(0)
	hold := d.Cfg.Daemon.OpenHold.Duration
	if !starting && d.StdinTTY && d.StdoutTTY && !o.yes && !o.json && !d.confirm(ctx, c.Stderr, tui.OpenRestoreQuestion(label, hold)) {
		return store.Session{}, errOpenDeclined
	}
	if !starting {
		// Restoring is for now: with no daemon nothing stays queued to
		// restore and hold the PR whenever one starts.
		out, err := d.reqs().send(ctx, actReqOpen, engine.OpenPayload{PRTarget: t.prTarget(), Role: asked}, reqSend{NeedDaemon: true})
		switch {
		case errors.Is(err, errNoDaemon):
			return store.Session{}, fmt.Errorf("%s is parked and no daemon is running to restore it (%s)%s", label, actDaemonFix, hint)
		case err != nil:
			return store.Session{}, err
		}
		reqID = out.ID()
		if !o.json {
			out.printNotes(c.Stderr)
			fmt.Fprintf(c.Stderr, "%s is parked; asked the daemon to restore its sessions in a slot, held for you %s (request %d)…\n",
				label, tui.OpenHoldPhrase(hold), reqID)
		}
	} else if !o.json {
		fmt.Fprintf(c.Stderr, "waiting for the %s session of %s to start…\n", actRoleName(role), label)
	}
	deadline := d.now().Add(o.timeout)
	// The judge the daemon starts in the place of a Codex judge asked for
	// on a PR whose flag or links it could not read (engine.OpenFallbackFor):
	// once it is done, that judge's live session is the one to focus when
	// the role waited for has none.
	var fallback string
	if spec, err := actRoleFor(d.Cfg, t.full(), asked); err == nil {
		if fb, ok := engine.OpenFallbackFor(d.Cfg, t.full(), spec); ok {
			fallback = fb.Name
		}
	}
	done := false
	for {
		sess, err := d.Store.LiveSessionByPRRole(ctx, t.PR.ID, role)
		if err == nil && (store.Deref(sess.HerdrPaneID) != "" || store.Deref(sess.AgentName) != "") {
			return sess, nil
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return store.Session{}, err
		}
		if done && fallback != "" && fallback != role {
			fs, err := d.Store.LiveSessionByPRRole(ctx, t.PR.ID, fallback)
			if err == nil && (store.Deref(fs.HerdrPaneID) != "" || store.Deref(fs.AgentName) != "") {
				return fs, nil
			}
		}
		if reqID != 0 && !done {
			req, err := d.Store.RequestByID(ctx, reqID)
			if err != nil {
				return store.Session{}, err
			}
			if req.State == store.RequestFailed {
				why := store.Deref(req.Result)
				if strings.Contains(why, engine.OpenFlagWords) {
					hint = "" // the daemon refused a role of the PR's flagged kind: no conversation of it to go on with
				}
				if strings.Contains(why, "unknown request kind") {
					return store.Session{}, fmt.Errorf("this daemon cannot restore parked sessions yet: `magnum review %s` restores them with a new round%s", label, hint)
				}
				return store.Session{}, fmt.Errorf("the daemon could not restore %s: %s%s", label, why, hint)
			}
			if req.State == store.RequestDone {
				// The daemon read the PR's flag at the open and may have
				// written it (a link's): the role it opened is the one to
				// wait for.
				done = true
				if spec, err := actRoleFor(d.Cfg, t.full(), asked); err == nil {
					role = openedRole(d.Cfg, spec, d.openFlagNow(ctx, t.PR.ID)).Name
				}
				continue // the role's session, or the fallback's, may be up already
			}
		}
		if o.timeout > 0 && !d.now().Before(deadline) {
			return store.Session{}, fmt.Errorf("timed out after %s waiting for the %s session of %s (`magnum status %s` shows why)", o.timeout, actRoleName(role), label, label)
		}
		if err := d.sleep(ctx, d.Poll); err != nil {
			return store.Session{}, err
		}
	}
}

// openGoneError is openRestore's answer for a role whose newest session is
// lost or closed, with no parked conversation to restore: its pane is gone
// (magnum closes a retired session's pane), and openMain focuses a live
// pane of the PR instead when there is one.
type openGoneError struct {
	state string // the session's state: lost or closed
	msg   string
}

func (e *openGoneError) Error() string { return e.msg }

// focusLivePane focuses a live agent pane of the PR other than except's
// (the judge's first, then the others in the order they started) when
// except's own pane cannot be focused, with note, whose %s is the role
// focused, in res.Note. herdr focuses agents only, so a pane without a live
// agent (a workspace holding nothing but the operator's shell) cannot take
// the focus. focused reports that herdr took it; err is then what the
// reveal said (unfocused, why the sessions could not be read, if so).
// Nothing focused leaves res as it was.
func (d *actDeps) focusLivePane(ctx context.Context, res *actFocusResult, prID int64, judge, except, note string, o openOpts) (focused bool, err error) {
	return d.focusLivePaneOf(ctx, res, prID, judge, note, o, func(role string) bool { return role != except })
}

// focusLivePaneOf is focusLivePane among the live agent panes of the roles
// keep takes.
func (d *actDeps) focusLivePaneOf(ctx context.Context, res *actFocusResult, prID int64, judge, note string, o openOpts,
	keep func(role string) bool) (focused bool, err error) {
	all, err := d.Store.SessionsByPR(ctx, prID)
	if err != nil {
		return false, err
	}
	var live []store.Session
	for _, first := range []bool{true, false} {
		for _, s := range all {
			if s.State == store.SessionLive && keep(s.Role) && store.Deref(s.AgentName) != "" && (s.Role == judge) == first {
				live = append(live, s)
			}
		}
	}
	for _, s := range live {
		saved := *res
		res.Note = fmt.Sprintf(note, actRoleName(s.Role))
		err := d.focus(ctx, res, s, o.noReveal, o.newWindow)
		if herdr.IsCode(err, herdr.CodeAgentNotFound) {
			*res = saved
			continue
		}
		return true, err
	}
	return false, nil
}

// openResumeHint is the manual resume command of a parked session.
func openResumeHint(cfg *config.Config, s *store.Session) string {
	if s == nil {
		return ""
	}
	argv := actResumeArgv(cfg, *s)
	if argv == nil {
		return ""
	}
	for i, a := range argv {
		argv[i] = actShellQuote(a)
	}
	cmd := strings.Join(argv, " ")
	if cwd := store.Deref(s.Cwd); cwd != "" {
		cmd = "cd " + actShellQuote(cwd) + " && " + cmd
	}
	return "\nresume by hand: " + cmd
}
