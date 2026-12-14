package cli

// Doctor's checks of SSH, only where magnum or a pool really uses it: a
// remote of a main clone over ssh (the agents' pushes go there), a
// submodule whose URL is ssh, or the nudges' needs_command run through ssh.
// They say whether a key is loaded in an agent or present as a file, and
// whether the host key of each ssh host is known. They never read a private
// key: a key file is only looked at (stat), an agent's keys are only
// counted, and no fingerprint is printed. Nothing connects to a host.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/textx"
)

// doctorSSHUse is what uses ssh: in words, and the hosts of its git URLs
// (the needs_command's host is the command's own, which doctor does not
// parse out of its arguments).
type doctorSSHUse struct {
	what  []string
	hosts []string
}

// doctorSSHUses reads what uses ssh: each main clone's remotes (url and
// pushurl, `git config --get-regexp`), its .gitmodules' URLs, and
// needs_command's program. A clone not on disk is passed over (the clone
// check says so).
func doctorSSHUses(ctx context.Context, d doctorDeps) doctorSSHUse {
	var use doctorSSHUse
	var mu sync.Mutex
	add := func(what, raw string) {
		mu.Lock()
		defer mu.Unlock()
		if !slices.Contains(use.what, what) {
			use.what = append(use.what, what)
		}
		if h := doctorSSHHostOf(raw); h != "" && !slices.Contains(use.hosts, h) {
			use.hosts = append(use.hosts, h)
		}
	}
	var clones []string
	for _, p := range doctorPools(d.Config) {
		if c := p.pool.MainClone; c != "" && !slices.Contains(clones, c) {
			clones = append(clones, c)
		}
	}
	env := map[string]string{"GIT_TERMINAL_PROMPT": "0"}
	var wg sync.WaitGroup
	for _, clone := range clones {
		if _, err := d.stat(filepath.Join(clone, ".git")); err != nil {
			continue
		}
		wg.Go(func() {
			out, _ := doctorExecGit(ctx, d, doctorToolTimeout, env, "-C", clone, "config", "--get-regexp", `^remote\..*\.(url|pushurl)$`)
			for _, u := range doctorConfigValues(out) {
				if gitx.IsSSHURL(u) {
					add("the remotes of "+inspTilde(clone), u)
				}
			}
			modules := filepath.Join(clone, ".gitmodules")
			if _, err := d.stat(modules); err != nil {
				return
			}
			out, _ = doctorExecGit(ctx, d, doctorToolTimeout, env, "config", "-f", modules, "--get-regexp", `^submodule\..*\.url$`)
			for _, u := range doctorConfigValues(out) {
				if gitx.IsSSHURL(u) {
					add("the submodules of "+inspTilde(clone), u)
				}
			}
		})
	}
	wg.Wait()
	slices.Sort(use.what) // the clones' goroutines end in any order
	if n := d.Config.Nudge; execx.OnMac() && n.Enabled && len(n.NeedsCommand) > 0 && filepath.Base(n.NeedsCommand[0]) == "ssh" {
		use.what = append(use.what, "[nudge] needs_command")
	}
	slices.Sort(use.hosts)
	return use
}

// doctorSSHHostOf is the host of an ssh URL (gitx.IsSSHURL): the host of
// ssh://[user@]host[:port]/path, or of git's scp-like [user@]host:path,
// which may be an alias of the ssh config; "" when it names none.
func doctorSSHHostOf(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	host, _, _ := strings.Cut(raw, ":")
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

// doctorConfigValues are the values of `git config --get-regexp`'s lines
// ("key value").
func doctorConfigValues(out string) []string {
	var vals []string
	for line := range strings.Lines(out) {
		if _, v, ok := strings.Cut(strings.TrimSpace(line), " "); ok && strings.TrimSpace(v) != "" {
			vals = append(vals, strings.TrimSpace(v))
		}
	}
	return vals
}

// doctorSSH is the group of ssh: one SKIP when nothing uses it
// (doctorSSHUses), else whether a key is there (doctorSSHKey) and, for each
// host of an ssh URL, whether its host key is known (doctorSSHHost).
func doctorSSH(ctx context.Context, d doctorDeps) []doctorCheck {
	use := doctorSSHUses(ctx, d)
	if len(use.what) == 0 {
		return []doctorCheck{doctorSkipped("ssh", "nothing magnum or a pool runs uses ssh: no main clone's remote or submodule is an ssh URL, "+
			"and needs_command is no ssh")}
	}
	who := strings.Join(use.what, ", ")
	host := "github.com"
	if len(use.hosts) > 0 {
		host = use.hosts[0]
	}
	fns := []func(context.Context, doctorDeps) []doctorCheck{
		func(ctx context.Context, d doctorDeps) []doctorCheck {
			return []doctorCheck{doctorSSHKey(ctx, d, host, who)}
		},
	}
	for _, h := range use.hosts {
		fns = append(fns, func(ctx context.Context, d doctorDeps) []doctorCheck { return []doctorCheck{doctorSSHHost(ctx, d, h)} })
	}
	return doctorParallel(ctx, d, fns...)
}

// doctorSSHOptions are what `ssh -G host` says ssh would use for host, read
// with no connection: its identity files, its known-hosts files (the
// user's, then the system's), and the name its host key is filed under
// there (HostKeyAlias, else HostName, as [name]:port off port 22).
type doctorSSHOptions struct {
	identities, knownHosts []string
	keyName                string
}

// doctorSSHConfig reads `ssh -G host`, each path's ~ expanded to the home.
func doctorSSHConfig(ctx context.Context, d doctorDeps, host string) (doctorSSHOptions, error) {
	out, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, "ssh", "-G", "--", host)
	if err != nil {
		return doctorSSHOptions{}, err
	}
	o := doctorSSHOptions{keyName: host}
	hostname, alias, port := host, "", "22"
	expand := func(p string) string {
		if rest, ok := strings.CutPrefix(p, "~/"); ok && d.UserHome != "" {
			return filepath.Join(d.UserHome, rest)
		}
		return p
	}
	for line := range strings.Lines(out) {
		key, val, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		switch strings.ToLower(key) {
		case "identityfile":
			o.identities = append(o.identities, expand(val))
		case "userknownhostsfile", "globalknownhostsfile":
			for f := range strings.FieldsSeq(val) {
				o.knownHosts = append(o.knownHosts, expand(f))
			}
		case "hostname":
			hostname = val
		case "hostkeyalias":
			alias = val
		case "port":
			port = val
		}
	}
	o.keyName = cmp.Or(alias, hostname)
	if port != "22" {
		o.keyName = "[" + o.keyName + "]:" + port
	}
	return o, nil
}

// doctorSSHKey checks that a key is there for ssh: one an agent holds
// (`ssh-add -l`, only counted), else an identity file ssh would offer host
// (`ssh -G`), only looked at. Neither fails: ssh has no key to offer.
func doctorSSHKey(ctx context.Context, d doctorDeps, host, who string) doctorCheck {
	const name = "ssh key"
	fix := "load your key into the agent (`ssh-add`), or make one (`ssh-keygen -t ed25519`) and add its public half where " + host + " takes it"
	agent := "no ssh agent answers"
	if d.Run != nil {
		// ssh-add -l exits 1 for an agent with no key and 2 for no agent.
		res, err := d.Run.Run(ctx, execx.Cmd{Name: "ssh-add", Args: []string{"-l"}, Timeout: doctorToolTimeout, Label: "doctor"})
		if n := doctorLines(res.Out()); err == nil && n > 0 {
			return doctorOK(name, fmt.Sprintf("the ssh agent holds %s (%s use ssh)", textx.Count(n, "key", "keys"), who))
		}
		if ee, ok := errors.AsType[*execx.ExitError](err); err == nil || ok && ee.Code == 1 {
			agent = "the ssh agent holds no key"
		}
	}
	o, err := doctorSSHConfig(ctx, d, host)
	if err != nil {
		return doctorFailed(name, fmt.Sprintf("%s, and `ssh -G %s` failed: %s (%s use ssh)", agent, host, err.Error(), who), fix)
	}
	var present []string
	for _, f := range o.identities {
		if fi, err := d.stat(f); err == nil && fi.Mode().IsRegular() {
			present = append(present, inspTilde(f))
		}
	}
	if len(present) == 0 {
		return doctorFailed(name, fmt.Sprintf("%s, and none of the identity files ssh offers %s is there (%s use ssh)", agent, host, who), fix)
	}
	return doctorOK(name, fmt.Sprintf("%s; ssh offers %s %s (a key with a passphrase needs the agent: `ssh-add`) (%s use ssh)",
		agent, host, strings.Join(present, ", "), who))
}

// doctorSSHHost checks that host's host key is known in a known-hosts file
// ssh reads for it (`ssh -G`; `ssh-keygen -F`, whose output, a public key,
// is never printed): without it a first ssh asks to confirm the key, and
// the daemons' and the agents' ssh, which no one answers, fails.
func doctorSSHHost(ctx context.Context, d doctorDeps, host string) doctorCheck {
	name := "ssh host " + host
	fix := "compare " + host + "'s host key fingerprints with the ones its owner publishes, then add it: `ssh-keyscan " + host +
		" >> ~/.ssh/known_hosts` (or answer yes once to `ssh -T git@" + host + "`)"
	o, err := doctorSSHConfig(ctx, d, host)
	if err != nil {
		return doctorWarned(name, fmt.Sprintf("`ssh -G %s` failed, so whether its host key is known is unknown: %s", host, err.Error()), fix)
	}
	files := o.knownHosts
	if len(files) == 0 && d.UserHome != "" {
		files = []string{filepath.Join(d.UserHome, ".ssh", "known_hosts")}
	}
	for _, f := range files {
		if _, err := d.stat(f); err != nil {
			continue
		}
		if out, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, "ssh-keygen", "-F", o.keyName, "-f", f); err == nil && strings.TrimSpace(out) != "" {
			return doctorOK(name, fmt.Sprintf("%s's host key is known (%s)", host, inspTilde(f)))
		}
	}
	return doctorFailed(name, fmt.Sprintf("%s's host key is in no known-hosts file ssh reads: the first ssh there asks, and no one answers the daemons' or the agents'", host), fix)
}

// doctorLines counts out's lines that are not blank.
func doctorLines(out string) int {
	n := 0
	for line := range strings.Lines(out) {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}
