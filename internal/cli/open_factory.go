package cli

// `magnum open` and o on a PR the factory fixes (DECISIONS "`magnum fix
// --wait` and `magnum open` on a PR the factory fixes"): the PR's fixer is
// the factory's, whose pane is in the factory's herdr session ([factory]
// herdr_session on its herdr_socket, Config.FactoryHerdr), not in magnum's:
// open shows that pane. The session is the factory's fixer session of the
// PR's fix work, in the factory's agents store, read only (openFactoryAgents:
// never made, never migrated): an open session of the fixer role
// (config.FactoryFixerFor) on the work's owner row, which runtime.FixWorkOf
// of the row's node id names, never a row by its number (a task's row may
// share it). A live pane is focused through a client of the factory's
// session and revealed there, as openMain focuses magnum's; a fixer not at
// work, or a pane herdr no longer has, says so and what brings the fixer
// back by where its loop is (factoryFixerBack: `magnum fix <ref>` only when
// no loop runs), and nothing is queued: magnum's restore (ReqOpen) is never
// sent for such a PR. While the loop waits on magnum's re-review of its
// push, its fixer rests, and open with no --role opens the pane of magnum's
// review instead (openFactoryReview). --role naming one of magnum's review
// roles keeps open's rule for magnum's panes, the restore aside; magnum's
// fix role does not fix the PR, and is refused. Off herdr (the factory's
// panes on Rex or herdr-core, Config.FactoryPanes) the fixer's pane is
// shown through their backend instead, and where it is printed
// (openFactoryFixerShown).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/textx"
)

// isFactoryFixer reports whether role s (a name or an alias) is the
// factory's fixer (config.FactoryFixerRole), which `magnum open --role`
// takes for a PR the factory fixes though no watch of magnum's runs it.
func isFactoryFixer(cfg *config.Config, s string) bool {
	r, ok := cfg.FactoryRole(config.FactoryFixerRole)
	return ok && strings.TrimSpace(s) != "" && r.Matches(s)
}

// factoryHerdrOf is a client of the factory's herdr session s (its socket):
// FactoryHerdr when set (tests), else herdr's own client.
func (d *actDeps) factoryHerdrOf(s herdr.Session) actHerdr {
	if d.FactoryHerdr != nil {
		return d.FactoryHerdr(s)
	}
	return &herdr.Client{Socket: s.Socket}
}

// openFactoryRole says how `magnum open` of PR t, which the factory fixes,
// takes --role (role, "" for none): the factory's fixer (true) with none or
// with the factory's fixer named; magnum's review panes for a review role of
// the PR's watch (false, nil), whose open keeps its rule but its restore;
// an error for magnum's fix role, which does not fix the PR.
func openFactoryRole(cfg *config.Config, t actTarget, label, role string) (bool, error) {
	if strings.TrimSpace(role) == "" || isFactoryFixer(cfg, role) {
		return true, nil
	}
	if r, ok := cfg.FixRoleFor(cfg.WatchFor(t.full())); ok && r.Matches(role) {
		fixer, _ := factoryFixer(cfg, t.full())
		return false, fmt.Errorf("%s: the factory fixes this PR, so magnum's %s has no pane of its fixes: the factory's fixer is %s "+
			"(`magnum open %s` shows it)", label, actRoleName(r.Name), cmp.Or(fixer, config.FactoryFixerRole), label)
	}
	return false, nil
}

// openFactory is `magnum open` of PR t, which the factory fixes, with no
// --role or with the factory's fixer named (openFactoryRole), and so the
// screens' o: while the factory's fix loop waits on magnum's re-review of
// its push and no role is named, the pane of magnum's review
// (openFactoryReview: its fixer rests then); else the factory's fixer's
// (openFactoryFixer). The loop is read once, from the factory's registry.
func openFactory(ctx context.Context, c *Context, d *actDeps, t actTarget, label string, o openOpts) int {
	loop, err := factoryLoopOf(ctx, d, t)
	if err == nil && loop.Phase == registry.PRWorkReviewing && strings.TrimSpace(o.role) == "" {
		return openFactoryReview(ctx, c, d, t, label, o, loop)
	}
	return openFactoryFixer(ctx, c, d, t, label, o, loop, err)
}

// openFactoryReview opens magnum's review of the push the factory's fix
// loop on PR t waits on (its phase reviewing): its fixer rests until the
// review ends, so open goes on as --role <the watch's judge> does for a PR
// the factory fixes, on magnum's panes and never with a restore (o.factory:
// no ReqOpen): the judge's live pane, else the first live pane of the PR's
// review roles (focusLivePane's order: the judge's first, then the others
// in the order they started; magnum's fix and whiteboard roles are no part
// of a review, and its fixer from before the flip is not the factory's).
// With none, the error says that the fixer rests while magnum re-reviews
// the loop's head, that the loop goes on by itself after the review, and
// what magnum's round waits for while it waits to start
// (factoryReviewWaits); never `magnum fix`, which would start another loop.
func openFactoryReview(ctx context.Context, c *Context, d *actDeps, t actTarget, label string, o openOpts, loop factoryread.FixLoop) int {
	o.factory = true
	fixer, _ := factoryFixer(d.Cfg, t.full())
	fixer = cmp.Or(fixer, config.FactoryFixerRole)
	sha, judge := textx.ShortSHA(cmp.Or(loop.Head, t.PR.HeadSHA)), actJudgeFor(d.Cfg, t.full())
	res := actFocusResult{PR: label, URL: t.PR.URL, Role: judge,
		Note: fmt.Sprintf("magnum's re-review of %s: the factory's fixer %s rests until it ends", sha, fixer)}
	sess, err := d.Store.LiveSessionByPRRole(ctx, t.PR.ID, judge)
	switch {
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return openFail(c, o, res, err)
	case err == nil && cmp.Or(store.Deref(sess.AgentName), store.Deref(sess.HerdrPaneID)) != "":
		saved := res
		if err := d.focus(ctx, &res, sess, o.noReveal, o.newWindow); !herdr.IsCode(err, herdr.CodeAgentNotFound) {
			return openShown(c, o, res, err)
		}
		res = saved // its pane is gone: a live pane of the review's other roles
	}
	note := fmt.Sprintf("magnum's re-review of %s: the %s has no live pane; focused %%s", sha, actRoleName(judge))
	review := func(role string) bool {
		return role != judge && !slices.ContainsFunc(d.Cfg.AllRoles(), func(r config.Role) bool { return (r.Fix || r.Whiteboard) && r.Matches(role) })
	}
	if ok, err := d.focusLivePaneOf(ctx, &res, t.PR.ID, judge, note, o, review); ok || err != nil {
		return openShown(c, o, res, err)
	}
	return openFail(c, o, res, fmt.Errorf("%s: the factory's fixer %s %s; %s", label, fixer, factoryRests(sha), factoryReviewWaits(ctx, d, t, label)))
}

// factoryRests is what a fixer of the factory's does while its loop waits
// on magnum's re-review of the head (sha7) it pushed.
func factoryRests(sha string) string {
	return fmt.Sprintf("rests while magnum re-reviews %s, and the loop goes on by itself after the review", sha)
}

// factoryReviewWaits is what openFactoryReview says of magnum's round of PR
// t (named label) when no pane of it is live: what the round waits for
// while it waits to start (queued, rereview_pending), in the words the
// status card has for such a PR (the daemon's wait, engine.Wait.Sentence,
// else statusNextWithGate), else that no pane of the review is live.
func factoryReviewWaits(ctx context.Context, d *actDeps, t actTarget, label string) string {
	if t.PR.State != store.PRQueued && t.PR.State != store.PRRereviewPending {
		return "no pane of magnum's review is live"
	}
	if w, ok := statusWait(ctx, d.Store, t.PR); ok {
		return w.Sentence(label, d.now())
	}
	return "magnum's round: " + statusNextWithGate(ctx, d.Store, t.PR, d.now())
}

// openShown ends an open that focused res's pane: err is what the reveal
// said (openFail), else res printed, as JSON with --json.
func openShown(c *Context, o openOpts, res actFocusResult, err error) int {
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

// factoryFixerBack is what brings the factory's fixer of PR label back
// when no pane of it is open, by where its loop is (loop): `magnum fix
// <ref>` only when no loop runs (its work idle: none yet, or the loop
// ended), as a fix is then what brings the fixer back. A running loop never
// gets it: one that waits on magnum's re-review of its push rests its fixer
// and goes on by itself after the review; a first cycle in line starts when
// the factory's verdict says (FixLoop.Starts); a loop held for you names what
// waits for you (factoryHeldFor), with `magnum fix` only as the way to start
// a new fix in its place; any other step of a running loop (fixing while the
// claim of its copy and the merge of the parent run first, its local
// review, its push, a next cycle in line) is named, and the factory brings
// the fixer back at its next turn.
func factoryFixerBack(loop factoryread.FixLoop, label string) string {
	step := fmt.Sprintf("its loop's cycle %d of %d", loop.Cycle, loop.Cap)
	const next = ", and the factory brings the fixer back at its next turn"
	switch {
	case loop.Phase == registry.PRWorkReviewing:
		return "it " + factoryRests(textx.ShortSHA(loop.Head))
	case loop.Queued():
		return "its fix waits in line: it starts " + loop.Starts()
	case loop.Phase == registry.PRWorkHeld:
		return fmt.Sprintf("its loop is held for you: %s; `magnum fix %s` starts a new fix in its place", factoryHeldFor(loop, label), label)
	case loop.Phase == registry.PRWorkFixing:
		return step + " is fixing: the claim of its copy and the merge of the parent come before the fixer's turn" + next
	case loop.Phase == registry.PRWorkLocalReview:
		return step + " is at its local review" + next
	case loop.Phase == registry.PRWorkPushing:
		return step + " pushes its fix" + next
	case loop.Running(): // a next cycle in line
		return step + " waits in line" + next
	}
	return fmt.Sprintf("`magnum fix %s` brings it back", label)
}

// factoryHeldFor is what the factory's loop held for you on PR label waits
// for, as its records name it: the merge of the parent it holds for your y,
// the calls its fixer left you (counted: their words stay in the PR's
// card), the attention its end raised while it stands; else where to read
// it.
func factoryHeldFor(loop factoryread.FixLoop, label string) string {
	status := fmt.Sprintf("`magnum status %s`", label)
	switch a := loop.Attention; {
	case loop.HeldMerge != nil:
		return "the merge of the parent waits for your y"
	case len(loop.NeedsYou) > 0:
		return fmt.Sprintf("its fixer left you %s (%s lists them)", textx.Count(len(loop.NeedsYou), "call", "calls"), status)
	case a != nil && a.Lifted.IsZero() && a.Refused == "":
		return "the attention its end raised stands (" + status + " says it)"
	}
	return status + " says what"
}

// openFactoryFixer focuses the pane of the factory's fixer of PR t, which
// the factory fixes, through a client of the factory's herdr session, and
// reveals that session in the configured terminal (unless --no-reveal).
// Its fix work comes from the factory's registry (loop, or lerr, why it
// could not be read), its session from the factory's agents store; what
// keeps it from a live pane is the error, with what brings the fixer back
// (factoryFixerBack), and nothing is queued.
func openFactoryFixer(ctx context.Context, c *Context, d *actDeps, t actTarget, label string, o openOpts, loop factoryread.FixLoop,
	lerr error) int {
	role, _ := factoryFixer(d.Cfg, t.full())
	role = cmp.Or(role, config.FactoryFixerRole)
	res := actFocusResult{PR: label, URL: t.PR.URL, Role: role}
	back := factoryFixerBack(loop, label)
	switch {
	case lerr != nil:
		return openFail(c, o, res, fmt.Errorf("%s: the factory's fix loop cannot be read (%w), so neither can its fixer's pane", label, lerr))
	case loop.Work == 0:
		return openFail(c, o, res, fmt.Errorf("%s: the factory's fixer %s has not worked on this PR: `magnum fix %s` starts it", label, role, label))
	}
	as, err := openFactoryAgents(d.Layout)
	switch {
	case err != nil:
		return openFail(c, o, res, fmt.Errorf("%s: the factory's agents store cannot be read (%w), so neither can its fixer's pane", label, err))
	case as == nil:
		return openFail(c, o, res, fmt.Errorf("%s: the factory's fixer %s has no pane: no agent of the factory ran here yet; %s", label, role, back))
	}
	defer as.Close()
	sess, ok, err := factoryFixerSession(ctx, as, loop.Work, role)
	switch {
	case err != nil:
		return openFail(c, o, res, fmt.Errorf("%s: the factory's agents store cannot be read (%w), so neither can its fixer's pane", label, err))
	case !ok:
		return openFail(c, o, res, fmt.Errorf("%s: the factory's fixer %s is not at work: no pane of it is open; %s", label, role, back))
	}
	target := cmp.Or(store.Deref(sess.AgentName), store.Deref(sess.HerdrPaneID))
	res.Agent, res.PaneID, res.WorkspaceID = store.Deref(sess.AgentName), store.Deref(sess.HerdrPaneID), store.Deref(sess.HerdrWorkspaceID)
	if fb := factoryPanesNow(ctx, d.Cfg, d.Layout); offHerdr(fb) { // where the agents run: the recorded place while a move waits
		return openFactoryFixerShown(ctx, c, d, label, o, res, fb, back)
	}
	fs := factoryHerdrNow(ctx, d.Cfg, d.Layout)
	res.Note = "in the factory's herdr session " + fs.Name
	if err := d.factoryHerdrOf(fs).AgentFocus(ctx, target); err != nil {
		if herdr.IsCode(err, herdr.CodeAgentNotFound) {
			return openFail(c, o, res, fmt.Errorf("%s: the factory's fixer pane is gone (herdr's %s session has no agent %s); %s", label, fs.Name,
				target, back))
		}
		return openFail(c, o, res, fmt.Errorf("focus %s in the factory's herdr session %s: %w", target, fs.Name, err))
	}
	if !o.noReveal {
		out, err := d.Reveal(ctx, reveal.Options{Session: fs.Name, NewWindow: o.newWindow})
		if _, denied := errors.AsType[*reveal.AutomationError](err); denied {
			return openFail(c, o, res, fmt.Errorf("focused %s in herdr, but %w", target, err))
		}
		if err != nil {
			return openFail(c, o, res, fmt.Errorf("focused %s in herdr, but revealing it in %s failed: %w (fix [terminal] in config.toml, or pass --no-reveal)",
				target, d.Cfg.Terminal.App, err))
		}
		res.Reveal = &out
	}
	if o.json {
		_ = writeJSON(c.Stdout, res)
		return 0
	}
	fmt.Fprintln(c.Stdout, actFocusLine(res))
	return 0
}

// openFactoryFixerShown is openFactoryFixer's step into the fixer's pane
// off herdr, on the factory's panes at fb: shown through their backend
// (actDeps.show), never through a client of the factory's herdr session,
// and where it is printed. A pane the backend does not list says how the
// fixer comes back (back), as a pane herdr no longer has does.
func openFactoryFixerShown(ctx context.Context, c *Context, d *actDeps, label string, o openOpts, res actFocusResult, fb terminal.Endpoint,
	back string) int {
	res.Note = "in the factory's panes"
	if err := d.show(ctx, &res, fb, res.PaneID, o.noReveal); err != nil {
		if herdr.IsCode(err, herdr.CodeAgentNotFound) {
			return openFail(c, o, res, fmt.Errorf("%s: the factory's fixer pane is gone (%s lists no pane %s); %s", label, fb.Where(), res.PaneID, back))
		}
		return openFail(c, o, res, err)
	}
	return openShown(c, o, res, nil)
}

// factoryFixerSession is the open session of role (starting or live, with
// a pane recorded; a row holds one open session of a role) on the owner
// row of PR work id in the factory's agents store as: a row whose node id
// names that work (runtime.FixWorkOf), never one that only shares its
// number; ok is false when there is none.
func factoryFixerSession(ctx context.Context, as *store.Store, id int64, role string) (store.Session, bool, error) {
	ss, err := as.LiveSessions(ctx)
	if err != nil {
		return store.Session{}, false, err
	}
	for _, s := range ss {
		if s.Role != role || cmp.Or(store.Deref(s.AgentName), store.Deref(s.HerdrPaneID)) == "" {
			continue
		}
		pr, err := as.PRByID(ctx, s.PRID)
		if err != nil {
			continue
		}
		if work, fix := runtime.FixWorkOf(pr.NodeID); fix && work == id {
			return s, true, nil
		}
	}
	return store.Session{}, false, nil
}
