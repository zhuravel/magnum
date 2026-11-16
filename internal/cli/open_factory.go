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
// work, or a pane herdr no longer has, says so and how to get the fixer
// back (`magnum fix <ref>`), and nothing is queued: magnum's restore
// (ReqOpen) is never sent for such a PR. --role naming one of magnum's
// review roles keeps open's rule for magnum's panes, the restore aside;
// magnum's fix role does not fix the PR, and is refused.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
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

// openFactoryFixer focuses the pane of the factory's fixer of PR t, which
// the factory fixes, through a client of the factory's herdr session, and
// reveals that session in the configured terminal (unless --no-reveal).
// Its fix work comes from the factory's registry, its session from the
// factory's agents store; what keeps it from a live pane is the error, with
// how to get the fixer back, and nothing is queued.
func openFactoryFixer(ctx context.Context, c *Context, d *actDeps, t actTarget, label string, o openOpts) int {
	role, _ := factoryFixer(d.Cfg, t.full())
	role = cmp.Or(role, config.FactoryFixerRole)
	res := actFocusResult{PR: label, URL: t.PR.URL, Role: role}
	back := fmt.Sprintf("`magnum fix %s` brings it back", label)
	loop, err := factoryLoopOf(ctx, d, t)
	switch {
	case err != nil:
		return openFail(c, o, res, fmt.Errorf("%s: the factory's fix loop cannot be read (%w), so neither can its fixer's pane", label, err))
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
	fs := d.Cfg.FactoryHerdr()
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
