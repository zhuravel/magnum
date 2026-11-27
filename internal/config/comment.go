package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/github"
)

// CommentIdentity is the watch that covers repository fullName
// ("owner/name") and the identity `magnum comment` posts on its PRs as:
// the watch's fix_identity, which must be a GitHub App of the fixer's own
// (DedicatedFixApp) whose tokens reach the repository (token_repositories).
// The identity is a copy whose Login is in Account form (with its "[bot]",
// which the config may leave out): the author GitHub must show.
// It never falls back to another identity (FixRoleFor's fix role or poll
// identity, the operator's gh login): each refusal names the key to set.
func (c *Config) CommentIdentity(fullName string) (*Watch, *Identity, error) {
	w := c.WatchFor(fullName)
	if w == nil {
		return nil, nil, fmt.Errorf("magnum watches no repository %s: magnum comment posts only on the PRs of a [[watch]]'s repositories", fullName)
	}
	const setApp = `set fix_identity in that [[watch]] to a dedicated [[identity]] with kind = "app"`
	if w.FixIdentity == "" {
		return nil, nil, fmt.Errorf("the [[watch]] of %s sets no fix_identity: magnum comment posts only as the watch's fixer GitHub App, "+
			"never as your login; %s", fullName, setApp)
	}
	id := c.IdentityByName(w.FixIdentity)
	switch {
	case id == nil:
		return nil, nil, fmt.Errorf("fix_identity %q of the [[watch]] of %s names no [[identity]]: %s", w.FixIdentity, fullName, setApp)
	case id.Kind != "app":
		return nil, nil, fmt.Errorf("fix_identity %q of the [[watch]] of %s is kind = %q, your own login: magnum comment posts only as a GitHub App, "+
			"never as your login; %s", id.Name, fullName, id.Kind, setApp)
	case !c.DedicatedFixApp(id.Name):
		return nil, nil, fmt.Errorf("fix_identity %q of the [[watch]] of %s is the App magnum reviews as (%s): its comments would read as magnum's review; %s",
			id.Name, fullName, c.reviewAppUse(id.Name), setApp)
	case strings.TrimSpace(id.Login) == "":
		return nil, nil, fmt.Errorf("[[identity]] %s sets no login: set login to the App's bot login (name[bot])", id.Name)
	}
	_, name, _ := strings.Cut(fullName, "/")
	if !slices.ContainsFunc(id.TokenRepositories, func(r string) bool { return strings.EqualFold(r, name) }) {
		return nil, nil, fmt.Errorf("the App %s's tokens do not reach %s: add %q to token_repositories of [[identity]] %s", id.Name, fullName, name, id.Name)
	}
	out := *id
	out.Login = accountOf(out)
	return w, &out, nil
}

// MagnumThreadLogins are the logins whose review threads magnum's review
// started, in Account form, each once: every watch's posting identity (the
// operator's gh login too, in a config that posts as it) and every App
// identity, whatever it is for (a former reviewer's identity is a declared
// one). On a PR of the operator's own (SelfMatch) `magnum comment` posts
// its reply in such a thread as a fix reply (postreview.FixReplyMarker),
// the author's answer to magnum's finding: the daemon's poll, which reads
// no comment text, takes the fixer App's reply there for the author's and
// starts a reply round, and every other reader takes it as the fixer's
// answer. On a colleague's PR it refuses the reply there.
func (c *Config) MagnumThreadLogins() []string {
	var out []string
	add := func(l string) {
		if l != "" && !slices.ContainsFunc(out, func(o string) bool { return github.SameAccount(o, l) }) {
			out = append(out, l)
		}
	}
	for _, w := range c.Watches {
		if id := c.IdentityByName(w.Identity); id != nil {
			add(accountOf(*id))
		}
	}
	for _, id := range c.Identities {
		if id.Kind == "app" {
			add(accountOf(id))
		}
	}
	return out
}

// PRThreadLogins is MagnumThreadLogins with one PR's own logins: the
// identity it posts as (a pin of `magnum review --as`, or its watch's; one
// no longer declared counts by its name) and its former identities still
// declared (the engine's KVPRFormerIdentities), as the engine's ownLogins
// and the threads file take them for magnum's on that PR.
func (c *Config) PRThreadLogins(identity string, former []string) []string {
	out := c.MagnumThreadLogins()
	add := func(l string) {
		if l != "" && !slices.ContainsFunc(out, func(o string) bool { return github.SameAccount(o, l) }) {
			out = append(out, l)
		}
	}
	if id := c.IdentityByName(identity); id != nil {
		add(accountOf(*id))
	} else {
		add(strings.TrimSpace(identity))
	}
	for _, name := range former {
		if id := c.IdentityByName(name); id != nil {
			add(accountOf(*id))
		}
	}
	return out
}

// accountOf is id's login in Account form: an App's with its "[bot]" (the
// config may leave it out), a gh identity's as it is.
func accountOf(id Identity) string {
	l := strings.TrimSpace(id.Login)
	if id.Kind == "app" {
		return github.Account(l, "Bot")
	}
	return l
}
