package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
)

// sshFixture is a pool whose main clone's remotes are remotes, a home with
// a known_hosts file and, when key, a key file (whose content no check may
// read), and doctor's deps with rules first.
func sshFixture(t *testing.T, remotes string, key bool, rules ...execx.Rule) (doctorDeps, *execx.Fake, string) {
	t.Helper()
	dir := t.TempDir()
	clone, home := filepath.Join(dir, "app"), filepath.Join(dir, "home")
	for _, p := range []string{filepath.Join(clone, ".git"), filepath.Join(home, ".ssh")} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{filepath.Join(home, ".ssh", "known_hosts"): "github.com ssh-ed25519 AAAA\n"}
	if key {
		files[filepath.Join(home, ".ssh", "id_ed25519")] = "not a key: no check reads it\n"
	}
	for p, s := range files {
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	options := "hostname github.com\nport 22\nidentityfile ~/.ssh/id_ed25519\nuserknownhostsfile " + filepath.Join(home, ".ssh", "known_hosts") +
		" " + filepath.Join(home, ".ssh", "known_hosts2") + "\nglobalknownhostsfile " + filepath.Join(dir, "etc", "ssh_known_hosts") + "\n"
	rules = append(rules,
		execx.Rule{Prefix: []string{"git", "-C", clone, "config", "--get-regexp"}, Result: out(remotes)},
		execx.Rule{Prefix: []string{"ssh", "-G", "--", "github.com"}, Result: out(options)},
		execx.Rule{Prefix: []string{"ssh-keygen", "-F", "github.com", "-f", filepath.Join(home, ".ssh", "known_hosts")},
			Result: out("# Host github.com found: line 1\ngithub.com ssh-ed25519 AAAA\n")},
	)
	d, f := toolsDeps(&config.Config{Pools: []config.Pool{{Repo: "example/app", MainClone: clone}}}, rules...)
	d.UserHome = home
	return d, f, clone
}

const sshRemotes = "remote.origin.url git@github.com:example/app.git\nremote.origin.pushurl git@github.com:example/app.git\n"

// A main clone whose remote is an ssh URL makes doctor check ssh: a key the
// agent holds passes (counted, never printed), and so does github.com's host
// key in the known-hosts file `ssh -G` names. No check reads a key file or
// asks for a fingerprint.
func TestDoctorChecksTheSSHKeyAndHostKeyOfAnSSHRemote(t *testing.T) {
	d, f, _ := sshFixture(t, sshRemotes, true,
		execx.Rule{Prefix: []string{"ssh-add", "-l"}, Result: out("256 SHA256:AbCdEf alice@laptop (ED25519)\n")})
	m := doctorByName(doctorSSH(t.Context(), d))
	if c := m["ssh key"]; c.Status != doctorPass || !strings.Contains(c.Detail, "the ssh agent holds 1 key (the remotes of") ||
		strings.Contains(c.Detail, "SHA256") || strings.Contains(c.Detail, "alice@laptop") {
		t.Errorf("ssh key = %+v, want a PASS that counts the keys and prints none", c)
	}
	if c := m["ssh host github.com"]; c.Status != doctorPass || !strings.Contains(c.Detail, "known_hosts") {
		t.Errorf("ssh host = %+v", c)
	}
	for _, c := range f.Calls {
		if !slices.Contains([]string{"git", "ssh-add", "ssh", "ssh-keygen"}, c.Name) || (c.Name == "ssh-keygen" && c.Args[0] != "-F") ||
			(c.Name == "ssh-add" && !slices.Equal(c.Args, []string{"-l"})) || slices.ContainsFunc(c.Args, func(a string) bool {
			return strings.Contains(a, "id_ed25519")
		}) {
			t.Errorf("doctor ran %s %v, which may read a key or its fingerprint", c.Name, c.Args)
		}
	}
}

// With no key in the agent, a key file ssh offers passes (only looked at);
// with neither, the key check fails with ssh-add as the fix. A host key in
// no known-hosts file fails with the scan after a check of the fingerprints.
func TestDoctorFailsSSHWithNoKeyOrNoKnownHost(t *testing.T) {
	noKey := execx.Rule{Prefix: []string{"ssh-add", "-l"}, Result: execx.Result{Code: 1, Stdout: []byte("The agent has no identities.\n")}}
	d, _, _ := sshFixture(t, sshRemotes, true, noKey)
	if c := doctorByName(doctorSSH(t.Context(), d))["ssh key"]; c.Status != doctorPass ||
		!strings.Contains(c.Detail, "the ssh agent holds no key; ssh offers github.com") || !strings.Contains(c.Detail, "id_ed25519") {
		t.Errorf("a key file, an empty agent = %+v, want a PASS naming the file", c)
	}
	noAgent := execx.Rule{Prefix: []string{"ssh-add", "-l"}, Err: &execx.ExitError{Code: 2, Stderr: "Could not open a connection to your authentication agent."}}
	unknown := execx.Rule{Prefix: []string{"ssh-keygen", "-F"}, Result: execx.Result{Code: 1}}
	d, _, _ = sshFixture(t, sshRemotes, false, noAgent, unknown)
	m := doctorByName(doctorSSH(t.Context(), d))
	if c := m["ssh key"]; c.Status != doctorFail || !strings.Contains(c.Detail, "no ssh agent answers") || !strings.Contains(c.Fix, "ssh-add") ||
		!strings.Contains(c.Fix, "ssh-keygen -t ed25519") {
		t.Errorf("no agent, no key file = %+v, want a FAIL", c)
	}
	if c := m["ssh host github.com"]; c.Status != doctorFail || !strings.Contains(c.Fix, "ssh-keyscan github.com >> ~/.ssh/known_hosts") ||
		!strings.Contains(c.Fix, "fingerprints") {
		t.Errorf("an unknown host key = %+v, want a FAIL with the scan", c)
	}
}

// Nothing over ssh is a SKIP that says so and runs no ssh; [nudge]
// needs_command run through ssh is a use.
func TestDoctorSkipsSSHWhenNothingUsesIt(t *testing.T) {
	d, f, _ := sshFixture(t, "remote.origin.url https://github.com/example/app.git\n", true)
	cs := doctorSSH(t.Context(), d)
	if len(cs) != 1 || cs[0].Name != "ssh" || cs[0].Status != doctorSkip || !strings.Contains(cs[0].Detail, "no main clone's remote or submodule") {
		t.Fatalf("no ssh = %+v, want one SKIP", cs)
	}
	if calls := slices.DeleteFunc(slices.Clone(f.Calls), func(c execx.Cmd) bool { return c.Name == "git" }); len(calls) != 0 {
		t.Errorf("doctor ran %v with nothing over ssh", calls)
	}

	// The nudges' needs_command over ssh uses it: a key is checked.
	d.Config.Nudge = config.Nudge{Enabled: true, NeedsCommand: []string{"/usr/bin/ssh", "-o", "BatchMode=yes", "mac", "magnum", "needs", "--json"}}
	f.Rules = append([]execx.Rule{{Prefix: []string{"ssh-add", "-l"}, Result: out("256 SHA256:AbCdEf alice@laptop (ED25519)\n")}}, f.Rules...)
	if c := doctorByName(doctorSSH(t.Context(), d))["ssh key"]; c.Status != doctorPass || !strings.Contains(c.Detail, "[nudge] needs_command use ssh") {
		t.Errorf("needs_command over ssh = %+v, want its key checked", c)
	}
}

// What counts is the URL git really uses: git's config can rewrite a URL
// (`url.<base>.insteadOf`, pushInsteadOf), so an ssh remote and an ssh
// submodule that git reaches over HTTPS use no ssh, and an HTTPS remote
// that git pushes to over ssh does. Git itself says each URL, with no
// connection; one it does not say stays as the config has it.
func TestDoctorJudgesTheURLGitReallyUses(t *testing.T) {
	const (
		ssh, https   = "git@github.com:example/app.git", "https://github.com/example/app.git"
		libSSH, libs = "git@github.com:example/lib.git", "https://github.com/example/lib.git"
	)
	key := execx.Rule{Prefix: []string{"ssh-add", "-l"}, Result: out("256 SHA256:AbCdEf alice@laptop (ED25519)\n")}
	check := func(remotes, submodules string, git map[string]string) map[string]doctorCheck {
		t.Helper()
		d, f, clone := sshFixture(t, remotes, true, key)
		modules := filepath.Join(clone, ".gitmodules")
		if err := os.WriteFile(modules, []byte("[submodule \"lib\"]\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rules := []execx.Rule{{Prefix: []string{"git", "config", "-f", modules, "--get-regexp"}, Result: out(submodules)}}
		for args, url := range git {
			rules = append(rules, execx.Rule{Prefix: append([]string{"git", "-C", clone}, strings.Fields(args)...), Result: out(url + "\n")})
		}
		f.Rules = append(rules, f.Rules...)
		return doctorByName(doctorSSH(t.Context(), d))
	}
	sshRemote, sshLib := "remote.origin.url "+ssh+"\nremote.origin.pushurl "+ssh+"\n", "submodule.lib.url "+libSSH+"\n"

	m := check(sshRemote, sshLib, map[string]string{"remote get-url origin": https, "remote get-url --push --all origin": https,
		"ls-remote --get-url -- " + libSSH: libs})
	if c := m["ssh"]; len(m) != 1 || c.Status != doctorSkip {
		t.Errorf("ssh URLs that git rewrites to HTTPS = %+v, want one SKIP", m)
	}

	m = check("remote.origin.url "+https+"\n", "submodule.lib.url "+libs+"\n", map[string]string{"remote get-url origin": https,
		"remote get-url --push --all origin": ssh, "ls-remote --get-url -- " + libs: libs})
	if c := m["ssh key"]; c.Status != doctorPass || !strings.Contains(c.Detail, "the remotes of") || strings.Contains(c.Detail, "submodules") {
		t.Errorf("an HTTPS remote pushed to over ssh = %+v (checks %v), want its key checked", c, m)
	}
	if c := m["ssh host github.com"]; c.Status != doctorPass {
		t.Errorf("ssh host = %+v", c)
	}

	m = check("remote.origin.url "+https+"\n", "submodule.lib.url "+libs+"\n", map[string]string{"remote get-url origin": https,
		"remote get-url --push --all origin": https, "ls-remote --get-url -- " + libs: libSSH})
	if c := m["ssh key"]; c.Status != doctorPass || !strings.Contains(c.Detail, "the submodules of") || strings.Contains(c.Detail, "remotes") {
		t.Errorf("an HTTPS submodule that git reaches over ssh = %+v (checks %v), want its key checked", c, m)
	}

	m = check("remote.origin.url "+https+"\n", "submodule.lib.url "+libs+"\n", map[string]string{
		"config --get-regexp ^submodule\\..*\\.url$": "submodule.lib.url " + libSSH, "ls-remote --get-url -- " + libSSH: libSSH})
	if c := m["ssh key"]; c.Status != doctorPass || !strings.Contains(c.Detail, "the submodules of") {
		t.Errorf("a submodule the clone itself sets to ssh = %+v (checks %v), want its key checked", c, m)
	}

	const spaced = "ssh://git@github.com/example/lib.git"
	m = check("remote.origin.url "+https+"\n", "submodule.shared lib.url "+libs+"\n", map[string]string{
		"config --get-regexp ^submodule\\..*\\.url$": "submodule.shared lib.url " + spaced, "ls-remote --get-url -- " + spaced: spaced})
	if c := m["ssh host github.com"]; c.Status != doctorPass {
		t.Errorf("a submodule with a space in its name, set to ssh = %+v, want its host checked", m)
	}

	m = check(sshRemote, sshLib, nil) // no answer from git
	if c := m["ssh key"]; !strings.Contains(c.Detail, "the remotes of") || !strings.Contains(c.Detail, "the submodules of") {
		t.Errorf("URLs git does not say = %+v (checks %v), want both as the config has them", c, m)
	}
	m = check(sshRemote, sshLib, map[string]string{"remote get-url": "", "ls-remote --get-url": ""})
	if c := m["ssh key"]; !strings.Contains(c.Detail, "the remotes of") || !strings.Contains(c.Detail, "the submodules of") {
		t.Errorf("an empty answer = %+v (checks %v), want both as the config has them", c, m)
	}
}

// With needs_command as the only use of ssh, the key and the host key
// checked are those of the host it reaches, read with its own arguments
// (`ssh -G <its args>`), never github.com's: a key file only that host's
// config offers passes, and the rows name the host as needs_command does.
func TestDoctorChecksTheKeyOfTheHostNeedsCommandReaches(t *testing.T) {
	noKey := execx.Rule{Prefix: []string{"ssh-add", "-l"}, Result: execx.Result{Code: 1, Stdout: []byte("The agent has no identities.\n")}}
	argv := []string{"ssh", "-o", "BatchMode=yes", "magnum-server", "magnum", "needs", "--json"}
	check := func(keyFile bool) (map[string]doctorCheck, *execx.Fake) {
		t.Helper()
		d, f, _ := sshFixture(t, "remote.origin.url https://github.com/example/app.git\n", false, noKey)
		known := filepath.Join(d.UserHome, ".ssh", "known_hosts")
		if keyFile {
			if err := os.WriteFile(filepath.Join(d.UserHome, ".ssh", "server_key"), []byte("not a key\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		f.Rules = append([]execx.Rule{
			{Prefix: append([]string{"ssh", "-G"}, argv[1:]...), Result: out("hostname 203.0.113.7\nport 22\nbatchmode yes\n" +
				"identityfile ~/.ssh/server_key\nuserknownhostsfile " + known + "\n")},
			{Prefix: []string{"ssh-keygen", "-F", "203.0.113.7", "-f", known}, Result: out("203.0.113.7 ssh-ed25519 AAAA\n")},
		}, f.Rules...)
		d.Config.Nudge = config.Nudge{Enabled: true, NeedsCommand: argv}
		return doctorByName(doctorSSH(t.Context(), d)), f
	}
	m, f := check(true)
	if c := m["ssh key"]; c.Status != doctorPass || !strings.Contains(c.Detail, "ssh offers magnum-server") || !strings.Contains(c.Detail, "server_key") ||
		!strings.Contains(c.Detail, "[nudge] needs_command") {
		t.Errorf("ssh key = %+v, want a PASS naming the server's key file", c)
	}
	if c := m["ssh host magnum-server"]; c.Status != doctorPass {
		t.Errorf("ssh host = %+v (checks %v)", c, m)
	}
	if calls := f.CallsWithPrefix("ssh", "-G", "--", "github.com"); len(calls) != 0 {
		t.Errorf("doctor read github.com's ssh config with no ssh remote: %v", calls)
	}
	m, _ = check(false)
	c := m["ssh key"]
	if c.Status != doctorFail || !strings.Contains(c.Detail, "ssh offers magnum-server") || !strings.Contains(c.Fix, "magnum-server") {
		t.Errorf("no key for the server = %+v, want a FAIL naming it", c)
	}
	for _, c := range m {
		if strings.Contains(c.Name+c.Detail+c.Fix, "github.com") {
			t.Errorf("a row names github.com with no ssh remote: %+v", c)
		}
	}
}

// A submodule over ssh counts too, and its host's key is looked up as ssh
// files it: HostName and, off port 22, [host]:port. The port of an ssh://
// URL goes to `ssh -G -p`, since ssh alone would answer port 22.
func TestDoctorChecksTheHostKeyOfAnSSHSubmodule(t *testing.T) {
	d, _, clone := sshFixture(t, "remote.origin.url https://github.com/example/app.git\n", true,
		execx.Rule{Prefix: []string{"ssh-add", "-l"}, Result: out("256 SHA256:AbCdEf alice@laptop (ED25519)\n")},
		execx.Rule{Prefix: []string{"ssh", "-G", "-p", "2222", "--", "git.example.com"}, Result: out("hostname git.example.com\nport 2222\n")},
		execx.Rule{Prefix: []string{"ssh", "-G", "--", "git.example.com"}, Result: out("hostname git.example.com\nport 22\n")},
		execx.Rule{Prefix: []string{"ssh-keygen", "-F", "git.example.com"}, Result: execx.Result{Code: 1}})
	modules := filepath.Join(clone, ".gitmodules")
	if err := os.WriteFile(modules, []byte("[submodule \"lib\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	known := filepath.Join(d.UserHome, ".ssh", "known_hosts")
	f := d.Run.(*execx.Fake)
	f.Rules = append([]execx.Rule{
		{Prefix: []string{"git", "config", "-f", modules, "--get-regexp"}, Result: out("submodule.lib.url ssh://git@git.example.com:2222/team/lib.git\n")},
		{Prefix: []string{"ssh-keygen", "-F", "[git.example.com]:2222", "-f", known}, Result: out("[git.example.com]:2222 ssh-ed25519 AAAA\n")},
	}, f.Rules...)
	m := doctorByName(doctorSSH(t.Context(), d))
	if c := m["ssh key"]; c.Status != doctorPass || !strings.Contains(c.Detail, "the submodules of") {
		t.Errorf("ssh key = %+v, want a PASS naming the submodules", c)
	}
	if c := m["ssh host git.example.com:2222"]; c.Status != doctorPass {
		t.Errorf("the submodule's host = %+v (checks %v)", c, m)
	}
	if _, ok := m["ssh host github.com"]; ok {
		t.Errorf("checked github.com's host key with no ssh remote there: %v", m)
	}
}

// The host of an ssh URL is the one of ssh://, with its port, or of git's
// scp-like form; `ssh -G` reads it with that port.
func TestDoctorSSHTargetOfAnSSHURL(t *testing.T) {
	for raw, want := range map[string]doctorSSHTarget{
		"git@github.com:example/app.git":            {name: "github.com", args: []string{"--", "github.com"}},
		"ssh://git@git.example.com:2222/a/b/c.git":  {name: "git.example.com:2222", args: []string{"-p", "2222", "--", "git.example.com"}},
		"github-work:example/app.git":               {name: "github-work", args: []string{"--", "github-work"}},
		"git+ssh://GitHub.com/example/app.git":      {name: "github.com", args: []string{"--", "github.com"}},
		"ssh://alice@[2001:db8::1]:2200/team/x.git": {name: "[2001:db8::1]:2200", args: []string{"-p", "2200", "--", "2001:db8::1"}},
	} {
		if got, ok := doctorSSHTargetOf(raw); !ok || got.name != want.name || !slices.Equal(got.args, want.args) {
			t.Errorf("doctorSSHTargetOf(%q) = %+v, %v, want %+v", raw, got, ok, want)
		}
	}
}

// The host needs_command reaches is its destination, the first argument
// that is no option nor an option's value; `ssh -G` reads it with all of
// its arguments.
func TestDoctorSSHTargetOfTheNeedsCommand(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		name string
	}{
		{[]string{"ssh", "-o", "BatchMode=yes", "magnum-server", "magnum", "needs", "--json"}, "magnum-server"},
		{[]string{"/usr/bin/ssh", "-p2222", "-i", "~/.ssh/k", "alice@server.example", "magnum needs --json"}, "server.example"},
		{[]string{"ssh", "-vT", "-oBatchMode=yes", "server"}, "server"},
		{[]string{"ssh", "-l", "alice", "--", "server"}, "server"},
		{[]string{"ssh", "ssh://alice@server.example:2200", "magnum"}, "server.example:2200"},
		{[]string{"ssh", "-o", "BatchMode=yes"}, ""},
	} {
		got, ok := doctorSSHNeedsTarget(tc.argv)
		if ok != (tc.name != "") || got.name != tc.name || (ok && !slices.Equal(got.args, tc.argv[1:])) {
			t.Errorf("doctorSSHNeedsTarget(%q) = %+v, %v, want %q", tc.argv, got, ok, tc.name)
		}
	}
}
