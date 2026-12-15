package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
)

// doctorGH checks gh's logins: each gh identity with a gh config dir of its
// own (gh_config_dir) in that dir (doctorGHDir), and gh's default login,
// which every other gh identity expects. The default login goes unchecked
// only when gh identities exist and every one has its own dir: a server
// keeps gh's default login empty.
func doctorGH(ctx context.Context, d doctorDeps) []doctorCheck {
	var out []doctorCheck
	var onDefault []config.Identity
	for _, id := range d.Config.Identities {
		switch {
		case id.Kind != "gh":
		case id.GHConfigDir != "":
			out = append(out, doctorGHDir(ctx, d, id))
		default:
			onDefault = append(onDefault, id)
		}
	}
	if len(out) > 0 && len(onDefault) == 0 {
		return out
	}
	login, err := doctorExec(ctx, d, 20*time.Second, "", map[string]string{"GH_PROMPT_DISABLED": "1", "GH_NO_UPDATE_NOTIFIER": "1"},
		"gh", "api", "user", "--jq", ".login")
	if err != nil {
		return append(out, doctorFailed("gh", "gh cannot read the GitHub API: "+err.Error(), "run `gh auth login --hostname github.com` as your user"))
	}
	login = strings.TrimSpace(login)
	for _, id := range onDefault {
		if !strings.EqualFold(id.Login, login) {
			return append(out, doctorFailed("gh", fmt.Sprintf("gh is logged in as %s but identity %s expects %s", login, id.Name, id.Login),
				"run `gh auth switch --user "+id.Login+"` (or `gh auth login`)"))
		}
	}
	return append(out, doctorOK("gh", "gh is logged in as "+login))
}

// doctorGHDir checks gh identity id's own gh config dir (gh_config_dir):
// `gh api user` there, none of the environment's GitHub tokens over it,
// must answer the identity's login.
func doctorGHDir(ctx context.Context, d doctorDeps, id config.Identity) doctorCheck {
	name, dir := "gh "+id.Name, inspTilde(id.GHConfigDir)
	env := map[string]string{"GH_PROMPT_DISABLED": "1", "GH_NO_UPDATE_NOTIFIER": "1", "GH_CONFIG_DIR": id.GHConfigDir, "GH_TOKEN": "",
		"GITHUB_TOKEN": "", "GH_HOST": "github.com"}
	fix := doctorGHDirLogin(dir, id.Login)
	login, err := doctorExec(ctx, d, 20*time.Second, "", env, "gh", "api", "user", "--jq", ".login")
	if err != nil {
		return doctorFailed(name, fmt.Sprintf("gh cannot read the GitHub API in %s (identity %s's gh_config_dir): %v", dir, id.Name, err), fix)
	}
	if login = strings.TrimSpace(login); !strings.EqualFold(login, id.Login) {
		return doctorFailed(name, fmt.Sprintf("gh is logged in as %s in %s but identity %s expects %s", login, dir, id.Name, id.Login), fix)
	}
	return doctorOK(name, fmt.Sprintf("gh is logged in as %s in %s", login, dir))
}

// doctorGHDirLogin is the login that fills gh config dir dir (a gh
// identity's gh_config_dir) with a token of login's, read from stdin. On
// macOS gh keeps keyring tokens per host and user, not per config dir, so
// without --insecure-storage the login could replace the default login's
// keychain token; with it gh writes the token to the dir's hosts.yml.
func doctorGHDirLogin(dir, login string) string {
	return "GH_CONFIG_DIR=" + dir + " gh auth login --hostname github.com --with-token --insecure-storage (a token of " + login + "'s on stdin)"
}

func doctorIdentities(ctx context.Context, d doctorDeps) []doctorCheck {
	var out []doctorCheck
	kv := func(key string) string {
		if d.Store == nil {
			return ""
		}
		v, _, _ := d.Store.GetKV(ctx, key)
		return v
	}
	for _, id := range d.Config.Identities {
		name := "identity " + id.Name
		head := fmt.Sprintf("identity %s (%s, %s)", id.Name, id.Kind, id.Login)
		if id.Former {
			out = append(out, doctorOK(name, head+": former: "+formerWords))
			continue
		}
		if id.Kind == "app" && id.PrivateKeyEnv != "" && d.Getenv != nil && d.Getenv(id.PrivateKeyEnv) == "" {
			key := "~/.config/magnum/keys/" + id.Name + ".pem"
			if dir := d.Layout.ConfigDir(); dir != "" {
				key = inspTilde(filepath.Join(dir, "keys", id.Name+".pem"))
			}
			out = append(out, doctorWarned(name, head+": "+id.PrivateKeyEnv+" is not set in this environment",
				"save the App PEM as "+key+" (chmod 600) and set private_key_file = \""+key+"\" on the identity; then `magnum identities check --name "+id.Name+"`"))
			continue
		}
		switch kv(store.KVIdentityCheck(id.Name)) {
		case "pass":
			detail := head + ": last check passed"
			if exp := kv(store.KVIdentityTokenExpiry(id.Name)); exp != "" {
				if t, err := store.ParseTime(exp); err == nil {
					detail += ", token valid until " + t.Local().Format("15:04")
				}
			}
			out = append(out, doctorOK(name, detail))
		case "fail":
			out = append(out, doctorFailed(name, head+": last check failed: "+kv(store.KVIdentityError(id.Name)),
				"fix it, then `magnum identities check --name "+id.Name+"`"))
		default:
			out = append(out, doctorWarned(name, head+": never checked", "magnum identities check --name "+id.Name))
		}
	}
	out = append(out, doctorKeyBrokers(ctx, d.Config)...)
	return append(out, doctorOperatorLogins(d.Config)...)
}

// doctorKeyBroker is the client of the key broker at a socket (tests
// replace it).
var doctorKeyBroker = identity.SharedBroker

// doctorKeyBrokers checks that each key broker the App identities name
// (key_broker) answers its hello, which counts toward no rate cap and
// pages no one; whether its policy covers token_repositories and
// token_permissions is the identity check's, whose verdict the identity's
// line above shows. From a process the broker refuses (a pane) it does not
// ask: a refusal there would page the operator.
func doctorKeyBrokers(ctx context.Context, cfg *config.Config) []doctorCheck {
	var out []doctorCheck
	var seen []string
	for _, id := range cfg.Identities {
		if id.Kind != "app" || id.Former || id.KeyBroker == "" || slices.Contains(seen, id.KeyBroker) {
			continue
		}
		seen = append(seen, id.KeyBroker)
		name := "key broker " + id.KeyBroker
		b := doctorKeyBroker(id.KeyBroker, identity.BrokerUnits(cfg)...)
		if err := b.Place(); err != nil {
			out = append(out, doctorSkipped(name, "not asked from here: "+err.Error()+"; run `magnum doctor` from an SSH login as this account"))
			continue
		}
		inst, err := b.Hello(ctx, true)
		var be *identity.BrokerError
		switch {
		case err == nil:
			out = append(out, doctorOK(name, fmt.Sprintf("the key broker answers (instance %s); `magnum identities check` reads its policy", inst[:min(8, len(inst))])))
		case errors.As(err, &be) && be.Word == "peer":
			out = append(out, doctorFailed(name, err.Error(), "run magnum's daemons as their system units, and magnum from an SSH login as this account"))
		default:
			out = append(out, doctorFailed(name, err.Error(),
				"the server's admin checks the key broker (magnum-keys status: its socket unit runs, and this account is in the socket's group)"))
		}
	}
	return out
}

// doctorOperatorLogins warns of each watch that polls as an App while no gh
// identity stands for the operator (config.OperatorIdentity). With none
// declared, magnum knows no login of his, so review requests to it start
// no round and his own PRs do not count as his. With gh identities that
// each hold another owner's gh_config_dir, the operator's login is known,
// but a local round, the factory's PR open and `magnum fix --decide` of
// the watch have no token of the operator's for its owner.
func doctorOperatorLogins(cfg *config.Config) []doctorCheck {
	var out []doctorCheck
	for _, w := range cfg.Watches {
		poll := cfg.IdentityByName(cmp.Or(w.PollIdentity, w.Identity))
		if poll == nil || poll.Kind != "app" || cfg.OperatorIdentity(w) != nil {
			continue
		}
		if cfg.OperatorLogin(w) != "" {
			out = append(out, doctorWarned("identity of watch "+w.Owner,
				fmt.Sprintf("watch %s polls as the App %s and no gh identity is tied to %s (each holds another owner's gh_config_dir): "+
					"a local round, the factory's PR open and fix --decide there have no token of yours for it", w.Owner, poll.Name, w.Owner),
				fmt.Sprintf("name your gh identity for %s (a gh_config_dir of its own) as the watch's auto_approve_as", w.Owner)))
			continue
		}
		out = append(out, doctorWarned("identity of watch "+w.Owner,
			fmt.Sprintf("watch %s polls as the App %s and no gh identity is declared: review requests to your login start no round, "+
				"the footer names the App's login, and your own PRs do not count as yours (the App may approve them)", w.Owner, poll.Name),
			`declare your own account as an [[identity]] with kind = "gh" (magnum takes it as yours: auto_approve_as when that names it, else the first gh identity)`))
	}
	return out
}
