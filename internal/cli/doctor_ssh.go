package cli

// Doctor's checks of SSH, only where magnum or a pool really uses it: a
// remote of a main clone over ssh (the agents' pushes go there), a
// submodule whose URL is ssh, or the nudges' needs_command run through ssh.
// A URL counts as git uses it, not as the config writes it: git's
// url.<base>.insteadOf and pushInsteadOf can turn an ssh URL into an HTTPS
// one, and the other way round (doctorRemoteURLs, doctorSubmoduleURLs).
// They say whether a key is loaded in an agent or present as a file for
// each host ssh reaches, and whether the host key of each is known. They
// never read a private key: a key file is only looked at (stat), an agent's
// keys are only counted, and no fingerprint is printed. Nothing here
// connects to a host (`ssh -G` only prints what ssh would use, and git's
// get-url only a URL); the ssh that does is needs_command's own run
// (doctorNudgeNeeds).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/textx"
)

// doctorSSHTarget is one host ssh reaches: its name as the config names it
// (a git URL's host, with the URL's port when it has one; needs_command's
// destination), and the arguments with which `ssh -G` reads what ssh uses
// for it.
type doctorSSHTarget struct {
	name string
	args []string
}

// doctorSSHUse is what uses ssh: in words, and the hosts it reaches.
type doctorSSHUse struct {
	what    []string
	targets []doctorSSHTarget
}

// add records what uses ssh to reach t (when ok), each name once.
func (u *doctorSSHUse) add(what string, t doctorSSHTarget, ok bool) {
	if !slices.Contains(u.what, what) {
		u.what = append(u.what, what)
	}
	if ok && !slices.ContainsFunc(u.targets, func(o doctorSSHTarget) bool { return o.name == t.name }) {
		u.targets = append(u.targets, t)
	}
}

// doctorSSHUses reads what uses ssh: each main clone's remotes, for a fetch
// and for a push (doctorRemoteURLs), its .gitmodules' URLs
// (doctorSubmoduleURLs), and needs_command when it runs ssh. A clone not on
// disk is passed over (the clone check says so).
func doctorSSHUses(ctx context.Context, d doctorDeps) doctorSSHUse {
	var use doctorSSHUse
	var mu sync.Mutex
	add := func(what, raw string) {
		t, ok := doctorSSHTargetOf(raw)
		mu.Lock()
		defer mu.Unlock()
		use.add(what, t, ok)
	}
	var clones []string
	for _, p := range doctorPools(d.Config) {
		if c := p.pool.MainClone; c != "" && !slices.Contains(clones, c) {
			clones = append(clones, c)
		}
	}
	var wg sync.WaitGroup
	for _, clone := range clones {
		if _, err := d.stat(filepath.Join(clone, ".git")); err != nil {
			continue
		}
		wg.Go(func() {
			for _, u := range doctorRemoteURLs(ctx, d, clone) {
				if gitx.IsSSHURL(u) {
					add("the remotes of "+inspTilde(clone), u)
				}
			}
			for _, u := range doctorSubmoduleURLs(ctx, d, clone) {
				if gitx.IsSSHURL(u) {
					add("the submodules of "+inspTilde(clone), u)
				}
			}
		})
	}
	wg.Wait()
	slices.Sort(use.what) // the clones' goroutines end in any order
	if n := d.Config.Nudge; execx.OnMac() && n.Enabled && doctorRunsSSH(n.NeedsCommand) {
		t, ok := doctorSSHNeedsTarget(n.NeedsCommand)
		use.add("[nudge] needs_command", t, ok)
	}
	slices.SortFunc(use.targets, func(a, b doctorSSHTarget) int { return strings.Compare(a.name, b.name) })
	return use
}

// doctorGitEnv keeps the git commands here from asking for a password.
var doctorGitEnv = map[string]string{"GIT_TERMINAL_PROMPT": "0"}

// doctorRemoteURLs are the URLs git reaches the remotes of clone at, for a
// fetch and for a push, as git itself says them (`git remote get-url`, and
// `--push --all`): insteadOf and pushInsteadOf applied, with no connection. A
// remote whose URL git does not say keeps those of the config (its url and
// pushurl).
func doctorRemoteURLs(ctx context.Context, d doctorDeps, clone string) []string {
	out, _ := doctorExecGit(ctx, d, doctorToolTimeout, doctorGitEnv, "-C", clone, "config", "--get-regexp", `^remote\..*\.(url|pushurl)$`)
	var names, urls []string
	raw := map[string][]string{}
	for _, kv := range doctorConfigLines(out) {
		name := strings.TrimPrefix(kv[0], "remote.")
		if i := strings.LastIndexByte(name, '.'); i >= 0 {
			name = name[:i]
		}
		if _, ok := raw[name]; !ok {
			names = append(names, name)
		}
		raw[name] = append(raw[name], kv[1])
	}
	for _, name := range names {
		for _, args := range [][]string{{name}, {"--push", "--all", name}} { // a fetch takes the first URL alone, a push each one
			got, err := doctorExecGit(ctx, d, doctorToolTimeout, doctorGitEnv, append([]string{"-C", clone, "remote", "get-url"}, args...)...)
			if err != nil || strings.TrimSpace(got) == "" {
				urls = append(urls, raw[name]...)
				continue
			}
			urls = append(urls, strings.Split(strings.TrimSpace(got), "\n")...)
		}
	}
	return urls
}

// doctorSubmoduleURLs are the URLs git reaches the submodules in clone's
// .gitmodules at, as git itself says them (`git ls-remote --get-url`:
// insteadOf applied, with no connection); one git does not say stays as the
// file has it. The clone's own submodule.<name>.url, which an init writes,
// comes before the file's, as it does for git. A relative URL of a submodule
// that was never initialized is left alone: its remote's own check covers
// the host.
func doctorSubmoduleURLs(ctx context.Context, d doctorDeps, clone string) []string {
	modules := filepath.Join(clone, ".gitmodules")
	if _, err := d.stat(modules); err != nil {
		return nil
	}
	out, _ := doctorExecGit(ctx, d, doctorToolTimeout, doctorGitEnv, "config", "-f", modules, "--get-regexp", `^submodule\..*\.url$`)
	own := map[string]string{}
	set, _ := doctorExecGit(ctx, d, doctorToolTimeout, doctorGitEnv, "-C", clone, "config", "--get-regexp", `^submodule\..*\.url$`)
	for _, kv := range doctorConfigLines(set) {
		own[kv[0]] = kv[1]
	}
	var urls []string
	for _, kv := range doctorConfigLines(out) {
		kv[1] = cmp.Or(own[kv[0]], kv[1])
		// -- keeps a URL the repository's file names from being read as an option.
		got, err := doctorExecGit(ctx, d, doctorToolTimeout, doctorGitEnv, "-C", clone, "ls-remote", "--get-url", "--", kv[1])
		if got = strings.TrimSpace(got); err != nil || got == "" {
			got = kv[1]
		}
		urls = append(urls, got)
	}
	return urls
}

// doctorRunsSSH reports whether argv runs ssh.
func doctorRunsSSH(argv []string) bool { return len(argv) > 0 && filepath.Base(argv[0]) == "ssh" }

// doctorSSHTargetOf is the host of an ssh URL (gitx.IsSSHURL): the host of
// ssh://[user@]host[:port]/path, its port passed to `ssh -G -p` (ssh alone
// would read port 22), or of git's scp-like [user@]host:path, which may be
// an alias of the ssh config. ok is false when it names none.
func doctorSSHTargetOf(raw string) (doctorSSHTarget, bool) {
	raw = strings.TrimSpace(raw)
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return doctorSSHTarget{}, false
		}
		return doctorSSHTargetAt(strings.ToLower(u.Hostname()), u.Port()), true
	}
	host, _, _ := strings.Cut(raw, ":")
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	return doctorSSHTargetAt(host, ""), host != ""
}

// doctorSSHTargetAt is host, at port when it is not "".
func doctorSSHTargetAt(host, port string) doctorSSHTarget {
	if port == "" {
		return doctorSSHTarget{name: host, args: []string{"--", host}}
	}
	return doctorSSHTarget{name: net.JoinHostPort(host, port), args: []string{"-p", port, "--", host}}
}

// sshValueOptions are the options of ssh(1) that take a value (OpenSSH's
// getopt string): the argument after one, or the rest of its word, is its
// value and not the destination.
const sshValueOptions = "BbcDEeFIiJLlmOoPpQRSWw"

// doctorSSHNeedsTarget is the host needs_command (an ssh argv) reaches: its
// destination, the first argument that is no option nor an option's value,
// named by its host ([user@]host, or ssh://[user@]host[:port]); `ssh -G`
// reads it with all of needs_command's arguments, so its -p, -i, -F and -o
// count. ok is false when it names no destination.
func doctorSSHNeedsTarget(argv []string) (doctorSSHTarget, bool) {
	if !doctorRunsSSH(argv) || len(argv) < 2 {
		return doctorSSHTarget{}, false
	}
	args, dest := argv[1:], ""
	for i := 0; i < len(args) && dest == ""; i++ {
		a := args[i]
		switch {
		case a == "--":
			if i+1 < len(args) {
				dest = args[i+1]
			}
			i = len(args)
		case !strings.HasPrefix(a, "-") || a == "-":
			dest = a
		default:
			for j := 1; j < len(a); j++ {
				if strings.IndexByte(sshValueOptions, a[j]) >= 0 {
					if j == len(a)-1 {
						i++ // its value is the next argument
					}
					break
				}
			}
		}
	}
	if dest == "" {
		return doctorSSHTarget{}, false
	}
	name := dest
	if strings.Contains(dest, "://") {
		t, ok := doctorSSHTargetOf(dest)
		if !ok {
			return doctorSSHTarget{}, false
		}
		name = t.name
	} else if i := strings.LastIndex(dest, "@"); i >= 0 {
		name = dest[i+1:]
	}
	name = strings.ToLower(name)
	return doctorSSHTarget{name: name, args: slices.Clone(args)}, name != ""
}

// doctorURLLine is one line of `git config --get-regexp` for a URL's key: the
// key ends at its variable's name, since a remote's or submodule's name may
// hold spaces.
var doctorURLLine = regexp.MustCompile(`^(.+?\.(?:push)?url) +(\S.*)$`)

// doctorConfigLines are the keys and values of `git config --get-regexp`'s
// lines ("key value") for url and pushurl, those with no value left out.
func doctorConfigLines(out string) [][2]string {
	var kvs [][2]string
	for line := range strings.Lines(out) {
		if m := doctorURLLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			kvs = append(kvs, [2]string{m[1], m[2]})
		}
	}
	return kvs
}

// doctorSSH is the group of ssh: one SKIP when nothing uses it
// (doctorSSHUses), else whether a key is there for each host ssh reaches
// (doctorSSHKey) and, for each, whether its host key is known
// (doctorSSHHost).
func doctorSSH(ctx context.Context, d doctorDeps) []doctorCheck {
	use := doctorSSHUses(ctx, d)
	if len(use.what) == 0 {
		return []doctorCheck{doctorSkipped("ssh", "nothing magnum or a pool runs uses ssh: no main clone's remote or submodule is an ssh URL "+
			"as git uses it (its insteadOf applied), and needs_command is no ssh")}
	}
	who := strings.Join(use.what, ", ")
	fns := []func(context.Context, doctorDeps) []doctorCheck{
		func(ctx context.Context, d doctorDeps) []doctorCheck {
			return []doctorCheck{doctorSSHKey(ctx, d, use.targets, who)}
		},
	}
	for _, t := range use.targets {
		fns = append(fns, func(ctx context.Context, d doctorDeps) []doctorCheck { return []doctorCheck{doctorSSHHost(ctx, d, t)} })
	}
	return doctorParallel(ctx, d, fns...)
}

// doctorSSHOptions are what `ssh -G` says ssh would use for a host, read
// with no connection: its identity files, its known-hosts files (the
// user's, then the system's), its HostName, HostKeyAlias and port, and the
// name its host key is filed under there (HostKeyAlias, else HostName, as
// [name]:port off port 22).
type doctorSSHOptions struct {
	identities, knownHosts         []string
	hostname, alias, port, keyName string
}

// doctorSSHConfig reads `ssh -G` for t, each path's ~ expanded to the home.
func doctorSSHConfig(ctx context.Context, d doctorDeps, t doctorSSHTarget) (doctorSSHOptions, error) {
	out, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, "ssh", append([]string{"-G"}, t.args...)...)
	if err != nil {
		return doctorSSHOptions{}, err
	}
	o := doctorSSHOptions{hostname: t.name, port: "22"}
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
			o.hostname = val
		case "hostkeyalias":
			o.alias = val
		case "port":
			o.port = val
		}
	}
	o.keyName = cmp.Or(o.alias, o.hostname)
	if o.port != "22" {
		o.keyName = "[" + o.keyName + "]:" + o.port
	}
	return o, nil
}

// doctorSSHKey checks that a key is there for ssh: one an agent holds
// (`ssh-add -l`, only counted), else, for each host ssh reaches, an
// identity file ssh would offer it (`ssh -G`), only looked at. A host with
// neither fails: ssh has no key to offer it.
func doctorSSHKey(ctx context.Context, d doctorDeps, targets []doctorSSHTarget, who string) doctorCheck {
	const name = "ssh key"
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
	if len(targets) == 0 {
		return doctorWarned(name, fmt.Sprintf("%s, and doctor cannot tell which host [nudge] needs_command reaches (%s use ssh)", agent, who),
			"load your key into the agent (`ssh-add`), or name the host as needs_command's ssh destination")
	}
	var offers, lacks, hosts []string
	for _, t := range targets {
		o, err := doctorSSHConfig(ctx, d, t)
		if err != nil {
			lacks, hosts = append(lacks, fmt.Sprintf("`ssh -G` for %s failed: %s", t.name, err.Error())), append(hosts, t.name)
			continue
		}
		var present []string
		for _, f := range o.identities {
			if fi, err := d.stat(f); err == nil && fi.Mode().IsRegular() {
				present = append(present, inspTilde(f))
			}
		}
		if len(present) == 0 {
			lacks, hosts = append(lacks, "none of the identity files ssh offers "+t.name+" is there"), append(hosts, t.name)
			continue
		}
		offers = append(offers, "ssh offers "+t.name+" "+strings.Join(present, ", "))
	}
	if len(lacks) > 0 {
		return doctorFailed(name, fmt.Sprintf("%s, and %s (%s use ssh)", agent, strings.Join(lacks, "; "), who),
			"load your key into the agent (`ssh-add`), or make one (`ssh-keygen -t ed25519`) and add its public half where "+
				strings.Join(hosts, " and ")+" "+textx.Plural(len(hosts), "takes", "take")+" it")
	}
	return doctorOK(name, fmt.Sprintf("%s; %s (a key with a passphrase needs the agent: `ssh-add`) (%s use ssh)",
		agent, strings.Join(offers, "; "), who))
}

// doctorSSHHost checks that t's host key is known in a known-hosts file ssh
// reads for it (`ssh -G`; `ssh-keygen -F`, whose output, a public key, is
// never printed): without it a first ssh asks to confirm the key, and the
// daemons', the agents' and the nudges' ssh, which no one answers, fails.
func doctorSSHHost(ctx context.Context, d doctorDeps, t doctorSSHTarget) doctorCheck {
	name := "ssh host " + t.name
	fix := "compare " + t.name + "'s host key fingerprints with the ones its owner publishes, then answer yes once to a first ssh there by hand"
	o, err := doctorSSHConfig(ctx, d, t)
	if err != nil {
		return doctorWarned(name, fmt.Sprintf("`ssh -G` for %s failed, so whether its host key is known is unknown: %s", t.name, err.Error()), fix)
	}
	if o.alias == "" {
		port := ""
		if o.port != "22" {
			port = "-p " + o.port + " "
		}
		fix = "compare " + t.name + "'s host key fingerprints with the ones its owner publishes, then add it: `ssh-keyscan " + port + o.hostname +
			" >> ~/.ssh/known_hosts` (or answer yes once to a first ssh there by hand)"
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
			return doctorOK(name, fmt.Sprintf("%s's host key is known (%s)", t.name, inspTilde(f)))
		}
	}
	return doctorFailed(name, fmt.Sprintf("%s's host key is in no known-hosts file ssh reads: the first ssh there asks, and no one answers "+
		"the daemons', the agents' or the nudges'", t.name), fix)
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
