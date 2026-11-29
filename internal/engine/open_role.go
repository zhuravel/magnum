package engine

// What `magnum open` of a PR does without --role, from the PR's sessions:
// which role's pane it opens (OpenRole) and whether it restores the PR in a
// slot first (OpenWouldRestore: it claims a slot, resumes the sessions and
// holds the PR, so the screens ask y/N before it). The CLI's open, the PR
// board and the factory screen all read it here.

import (
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// OpenSessions is what the PR's sessions of role say an open of it does:
// latest is the newest, parked the newest parked one, and starting says the
// newest is starting or live (the open waits for its pane). An open
// restores when one is parked and none is starting (OpenWouldRestore).
func OpenSessions(all []store.Session, role string) (parked, latest *store.Session, starting bool) {
	for i := range all {
		s := &all[i]
		if s.Role != role {
			continue
		}
		latest = s
		if s.State == store.SessionParked {
			parked = s
		}
	}
	starting = latest != nil && (latest.State == store.SessionStarting || latest.State == store.SessionLive)
	return parked, latest, starting
}

// OpenRestoreRole is the role `magnum open` without --role restores the PR
// through when role, the one it would open, has nothing to open: its newest
// session is lost or closed, none of its sessions is parked or up, and no
// session of the PR is starting or live (a live pane is what the open
// focuses). The newest parked session by started_at (the later one of two
// that started together) of a role the daemon's open restores (restorable,
// OpenRestorable) then stands in for it; with none, role stays and the open
// refuses, as it did. A role named with --role is never replaced.
func OpenRestoreRole(all []store.Session, role string, restorable func(string) bool) string {
	parked, latest, starting := OpenSessions(all, role)
	if parked != nil || starting || latest == nil {
		return role
	}
	var newest *store.Session
	for i := range all {
		s := &all[i]
		switch s.State {
		case store.SessionStarting, store.SessionLive:
			return role
		case store.SessionParked:
			if restorable(s.Role) && (newest == nil || !s.StartedAt.Before(newest.StartedAt)) {
				newest = s
			}
		}
	}
	if newest == nil {
		return role
	}
	return newest.Role
}

// OpenRestorable reports whether a parked session of a role may stand in
// for the judge's in `magnum open` of a PR of repository full
// (OpenRestoreRole): the role is one the daemon's open restores, one the
// repository's watch runs (config.Config.RolesFor). Park parks every
// session with a session id, the fixer's, the whiteboard writer's and a
// judge's in reserve too, and the daemon refuses those roles ("unknown
// role"). Without a config any role may.
func OpenRestorable(cfg *config.Config, full string) func(string) bool {
	if cfg == nil {
		return func(string) bool { return true }
	}
	roles := cfg.RolesFor(cfg.WatchFor(full))
	return func(role string) bool {
		return slices.ContainsFunc(roles, func(r config.Role) bool { return r.Name == role })
	}
}

// OpenWouldRestore reports whether `magnum open` of role (as it opens
// without --role) asks the daemon to restore the PR (claim a slot, resume
// its sessions, hold it): no session of role is up (starting, or live with a
// pane or an agent: the open focuses it), and one is parked, role's own or,
// when role's session is gone, a restorable role's (OpenRestoreRole). The
// screens' o asks first when it does.
func OpenWouldRestore(all []store.Session, role string, restorable func(string) bool) bool {
	role = OpenRestoreRole(all, role, restorable)
	for _, s := range all {
		if s.Role == role && (s.State == store.SessionStarting || s.State == store.SessionLive) {
			return false
		}
	}
	parked, _, starting := OpenSessions(all, role)
	return parked != nil && !starting
}

// OpenRole is the role `magnum open` of a PR of repository full opens
// without --role, as the CLI's open resolves it under cfg: the fixer's
// while a fix loop's fixer works (fix: the PR's loop, nil for none), else
// the watch's judge; the parked role that stands in for it when its session
// is gone (OpenRestoreRole over all, the PR's sessions, among the roles the
// daemon's open restores, OpenRestorable, none of the kind of flag, the
// PR's Codex flag, nil for none: OpenRestorableFor); and on a flagged PR
// the role the daemon opens in its place (OpenFlaggedRole: the fallback
// judge for a judge of the flag's kind), so no screen names a Codex role
// the open never starts.
func OpenRole(cfg *config.Config, full string, fix *FixState, flag *CodexFlag, all []store.Session) string {
	_, opened := OpenRoles(cfg, full, fix, flag, all)
	return opened
}

// OpenRoles are the role `magnum open` without --role asks the daemon for
// (asked: the fixer's or the judge's, or the parked role that stands in,
// none of the flag's kind) and the role it opens in its place (opened:
// OpenFlaggedRole; asked itself on a PR with no flag). The CLI sends asked
// and waits for opened; the screens ask y/N by them (OpenWouldRestoreAs).
func OpenRoles(cfg *config.Config, full string, fix *FixState, flag *CodexFlag, all []store.Session) (asked, opened string) {
	named := ""
	if fix != nil && fix.Phase == FixPhaseFixing && fix.Role != "" {
		named = fix.Role
	}
	role := store.RoleJudge
	if cfg != nil {
		w := cfg.WatchFor(full)
		if j := cfg.JudgeFor(w); j.Name != "" {
			role = j.Name
		}
		if r, ok := cfg.RoleByNameOrAlias(w, named); ok {
			role = r.Name
		} else if r, ok := cfg.FixRoleFor(w); ok && strings.TrimSpace(named) != "" && r.Matches(named) {
			role = r.Name // the fixer's pane while its loop works
		}
	}
	asked = OpenRestoreRole(all, role, OpenRestorableFor(cfg, full, flag))
	if cfg == nil || flag == nil {
		return asked, asked
	}
	if r, ok := cfg.RoleByNameOrAlias(cfg.WatchFor(full), asked); ok {
		return asked, OpenFlaggedRole(cfg, r, *flag, true).Name
	}
	return asked, asked
}

// OpenWouldRestoreAs is OpenWouldRestore of an open asked for role asked
// that opens role opened in its place (OpenRoles: the fallback judge on a
// flagged PR): opened's own sessions decide when one is parked or up; with
// none, the open restores the PR through asked's, parked or up, and the
// daemon starts opened.
func OpenWouldRestoreAs(all []store.Session, asked, opened string, restorable func(string) bool) bool {
	if asked == opened {
		return OpenWouldRestore(all, opened, restorable)
	}
	parked, _, starting := OpenSessions(all, opened)
	switch {
	case starting:
		return false
	case parked != nil:
		return true
	}
	parked, _, starting = OpenSessions(all, asked)
	return parked != nil || starting
}

// OpenRestorableFor is OpenRestorable without the roles of the kind of
// flag, the PR's Codex flag (nil: none): a parked session of that kind
// never stands in for the judge, as the daemon's open would refuse it.
func OpenRestorableFor(cfg *config.Config, full string, flag *CodexFlag) func(string) bool {
	restorable := OpenRestorable(cfg, full)
	if cfg == nil || flag == nil {
		return restorable
	}
	w := cfg.WatchFor(full)
	return func(name string) bool {
		r, ok := cfg.RoleByNameOrAlias(w, name)
		return restorable(name) && (!ok || r.AgentKind() != cmpKind(flag.Kind))
	}
}
