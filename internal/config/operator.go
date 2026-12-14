package config

import (
	"cmp"
	"strings"
)

// OperatorIdentity is the gh identity of the operator's own account for
// watch w: the login whose review requests start a round, whose PRs count
// as self-authored and whom the review footer names. It is w's poll
// identity when that is a gh identity (its identity when it has no
// poll_identity, as Normalize sets it), else w's auto_approve_as when that
// names a gh identity, else a gh identity with gh_config_dir that another
// key ties to w's owner (ownerGhIdentity), else gh's default login: the
// first gh identity without gh_config_dir; nil when none resolves. A gh
// identity with a gh_config_dir is one owner's token (one per owner on a
// server), so it never stands for an owner no key ties it to; a config
// without any (a Mac's) gets its first gh identity, as before. An App that polls is never
// the operator: GitHub offers no bot as a reviewer, and its login authors
// no one's PRs.
func (c *Config) OperatorIdentity(w Watch) *Identity {
	if c == nil {
		return nil
	}
	for _, name := range []string{cmp.Or(w.PollIdentity, w.Identity), w.AutoApproveAs} {
		if id := c.ghIdentity(name); id != nil {
			return id
		}
	}
	if id := c.ownerGhIdentity(w.Owner); id != nil {
		return id
	}
	for i := range c.Identities {
		if id := &c.Identities[i]; id.Kind == "gh" && id.GHConfigDir == "" {
			return id
		}
	}
	return nil
}

// ghIdentity is the gh identity called name, nil for none or another kind.
func (c *Config) ghIdentity(name string) *Identity {
	if id := c.IdentityByName(name); id != nil && id.Kind == "gh" {
		return id
	}
	return nil
}

// ownerGhIdentity is the first gh identity with gh_config_dir that a key
// of owner's names, in config order: a watch of owner's poll identity (its
// identity without one) or auto_approve_as, then a [[repo]] of owner's
// ci_dispatch_as; nil when none does (or owner is "").
func (c *Config) ownerGhIdentity(owner string) *Identity {
	if owner == "" {
		return nil
	}
	for _, w := range c.Watches {
		if !strings.EqualFold(w.Owner, owner) {
			continue
		}
		for _, name := range []string{cmp.Or(w.PollIdentity, w.Identity), w.AutoApproveAs} {
			if id := c.ghIdentity(name); id != nil && id.GHConfigDir != "" {
				return id
			}
		}
	}
	for _, r := range c.Repos {
		if o, _, ok := strings.Cut(r.Repo, "/"); ok && strings.EqualFold(o, owner) {
			if id := c.ghIdentity(r.CIDispatchAs); id != nil && id.GHConfigDir != "" {
				return id
			}
		}
	}
	return nil
}

// OperatorLogin is OperatorIdentity's login; when none resolves, the first
// gh identity's, as before: every gh identity is your own account (one
// token per owner on a server), so its login is yours even where its token
// is another owner's and acts for no other. "" when no gh identity is
// declared.
func (c *Config) OperatorLogin(w Watch) string {
	if id := c.OperatorIdentity(w); id != nil {
		return id.Login
	}
	if c == nil {
		return ""
	}
	for _, id := range c.Identities {
		if id.Kind == "gh" {
			return id.Login
		}
	}
	return ""
}
