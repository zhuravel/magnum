package config

import "testing"

// operatorConfig declares the operator's gh identity me, a second gh
// identity me-too and the App reviewer-app, and one watch posting as the
// App.
func operatorConfig(poll, approveAs string, ids ...Identity) *Config {
	cfg := Defaults()
	cfg.Identities = ids
	cfg.Watches = []Watch{{Owner: "example", Include: []string{"*"}, Identity: "reviewer-app", PollIdentity: poll, AutoApproveAs: approveAs}}
	return cfg
}

var (
	opMe    = Identity{Name: "me", Kind: "gh", Login: "your-login"}
	opMeToo = Identity{Name: "me-too", Kind: "gh", Login: "your-other-login"}
	opApp   = Identity{Name: "reviewer-app", Kind: "app", Login: "your-app[bot]"}
)

// The operator's own login (review requests, own PRs, the footer) is the
// watch's poll identity when that is a gh identity, as before; under an App
// poll identity it is auto_approve_as, else the first gh identity declared,
// else none: an App's login is never the operator's.
func TestTheOperatorIdentityIsTheGhPollerElseAutoApproveAsElseTheFirstGhIdentity(t *testing.T) {
	for _, tc := range []struct {
		name            string
		poll, approveAs string
		ids             []Identity
		want            string
	}{
		{"a gh poll identity", "me-too", "", []Identity{opApp, opMe, opMeToo}, "me-too"},
		{"a gh poll identity wins over auto_approve_as", "me-too", "me", []Identity{opApp, opMe, opMeToo}, "me-too"},
		{"an App polls: auto_approve_as", "reviewer-app", "me-too", []Identity{opApp, opMe, opMeToo}, "me-too"},
		{"an App polls without auto_approve_as: the first gh identity", "reviewer-app", "", []Identity{opApp, opMeToo, opMe}, "me-too"},
		{"no poll identity set: the posting identity, an App", "", "", []Identity{opApp, opMe}, "me"},
		{"an App polls and no gh identity is declared", "reviewer-app", "", []Identity{opApp}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := operatorConfig(tc.poll, tc.approveAs, tc.ids...)
			got := cfg.OperatorIdentity(cfg.Watches[0])
			switch {
			case tc.want == "" && got != nil:
				t.Fatalf("OperatorIdentity = %+v, want none", *got)
			case tc.want != "" && (got == nil || got.Name != tc.want):
				t.Fatalf("OperatorIdentity = %+v, want %s", got, tc.want)
			}
			wantLogin := ""
			if got != nil {
				wantLogin = got.Login
			}
			if login := cfg.OperatorLogin(cfg.Watches[0]); login != wantLogin {
				t.Fatalf("OperatorLogin = %q, want %q", login, wantLogin)
			}
		})
	}
}

// For a watch that polls as a gh identity, which every config did before
// an App could poll, the operator's login is the poll login it always was.
func TestAGhPollersOperatorLoginIsItsPollLogin(t *testing.T) {
	cfg := operatorConfig("me", "me-too", opApp, opMeToo, opMe)
	cfg.Watches = append(cfg.Watches, Watch{Owner: "your-login", Include: []string{"*"}, Identity: "me-too", PollIdentity: "me-too"})
	for _, w := range cfg.Watches {
		if got, want := cfg.OperatorLogin(w), cfg.IdentityByName(w.PollIdentity).Login; got != want {
			t.Errorf("watch %s: OperatorLogin = %q, want its poll login %q", w.Owner, got, want)
		}
	}
}

// One gh identity per owner on a server (gh_config_dir, each owner's own
// token): the operator of a watch that polls as an App is a gh identity
// another key ties to the watch's owner (another watch of the owner, a
// [[repo]]'s ci_dispatch_as), else gh's default login (a gh identity
// without gh_config_dir), never the first gh identity declared when that
// is another owner's dir: that owner's token would act on this one's.
func TestTheOperatorIdentityIsPickedByTheWatchsOwner(t *testing.T) {
	selfAcme := Identity{Name: "self-acme", Kind: "gh", Login: "your-login", GHConfigDir: "/gh/acme"}
	selfOther := Identity{Name: "self-other", Kind: "gh", Login: "your-login", GHConfigDir: "/gh/other"}
	for _, tc := range []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"another watch of the owner approves as it", func(c *Config) {
			c.Watches = append(c.Watches, Watch{Owner: "Example", Include: []string{"docs"}, Identity: "reviewer-app", AutoApproveAs: "self-acme"})
		}, "self-acme"},
		{"a repository of the owner dispatches CI as it", func(c *Config) {
			c.Repos = append(c.Repos, Repo{Repo: "example/app", CIDispatch: "ci.yml", CIDispatchAs: "self-acme"})
		}, "self-acme"},
		{"another owner's repository dispatches as another", func(c *Config) {
			c.Repos = append(c.Repos, Repo{Repo: "other/app", CIDispatch: "ci.yml", CIDispatchAs: "self-other"})
		}, ""},
		{"no tie: gh's default login", func(c *Config) { c.Identities = append(c.Identities, opMe) }, "me"},
		{"no tie and only other owners' dirs", func(*Config) {}, ""},
		{"no gh identity has a dir (a Mac): the first one, as before", func(c *Config) {
			c.Identities = []Identity{opApp, {Name: "first", Kind: "gh", Login: "your-login"}, {Name: "second", Kind: "gh", Login: "your-login"}}
			c.Watches = append(c.Watches, Watch{Owner: "example", Include: []string{"docs"}, Identity: "reviewer-app", AutoApproveAs: "second"})
		}, "first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := operatorConfig("reviewer-app", "", opApp, selfOther, selfAcme)
			tc.edit(cfg)
			got := cfg.OperatorIdentity(cfg.Watches[0])
			switch {
			case tc.want == "" && got != nil:
				t.Fatalf("OperatorIdentity = %s, want none", got.Name)
			case tc.want != "" && (got == nil || got.Name != tc.want):
				t.Fatalf("OperatorIdentity = %+v, want %s", got, tc.want)
			}
		})
	}
}

// Your login is the same in every gh identity (one token per owner on a
// server, all of them yours): a watch whose owner no gh identity with
// gh_config_dir is tied to still knows your login, so review requests to
// you start rounds and your PRs count as yours, while no token of another
// owner's acts for it (OperatorIdentity stays nil).
func TestYourLoginIsKnownWhereNoGhIdentityIsTiedToTheOwner(t *testing.T) {
	selfOther := Identity{Name: "self-other", Kind: "gh", Login: "your-login", GHConfigDir: "/gh/other"}
	cfg := operatorConfig("reviewer-app", "", opApp, selfOther)
	if id := cfg.OperatorIdentity(cfg.Watches[0]); id != nil {
		t.Fatalf("OperatorIdentity = %s, want none: its token is another owner's", id.Name)
	}
	if got := cfg.OperatorLogin(cfg.Watches[0]); got != "your-login" {
		t.Fatalf("OperatorLogin = %q, want your-login", got)
	}
	if got := operatorConfig("reviewer-app", "", opApp).OperatorLogin(cfg.Watches[0]); got != "" {
		t.Fatalf("OperatorLogin without a gh identity = %q, want none", got)
	}
}
