package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/mysqlx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

type fakeDoctorHerdr struct {
	info    herdr.ServerInfo
	pingErr error
	plugins []string
	pings   atomic.Int32
}

func (f *fakeDoctorHerdr) Ping(context.Context) (herdr.ServerInfo, error) {
	f.pings.Add(1)
	return f.info, f.pingErr
}

func (f *fakeDoctorHerdr) Call(_ context.Context, method string, _, out any) error {
	if f.pingErr != nil {
		return f.pingErr
	}
	if method != "plugin.list" {
		return fmt.Errorf("unexpected method %s", method)
	}
	var ps []map[string]any
	for _, p := range f.plugins {
		ps = append(ps, map[string]any{"plugin_id": p, "enabled": true})
	}
	b, _ := json.Marshal(map[string]any{"plugins": ps})
	return json.Unmarshal(b, out)
}

type fakeDoctorAgents struct {
	wrapper   map[string]bool
	codexHome string // every role's Codex home
	// noDaemon is NoDaemon's answer per kind; a kind not in it has its
	// help list the flag.
	noDaemon map[string]string
}

func (f *fakeDoctorAgents) Wrapper(_ context.Context, kind string) (bool, error) {
	return f.wrapper[kind], nil
}

func (f *fakeDoctorAgents) NoDaemon(_ context.Context, kind string) (bool, string) {
	if why, ok := f.noDaemon[kind]; ok {
		return false, why
	}
	return true, "`" + kind + " --help` and `" + kind + " resume --help` list --no-daemon"
}

func (f *fakeDoctorAgents) CodexHome(config.Role) string { return f.codexHome }

type fakeDoctorMySQL struct {
	pingErr error
	dbs     []mysqlx.Database
}

func (f *fakeDoctorMySQL) Ping(context.Context) error { return f.pingErr }
func (f *fakeDoctorMySQL) ListSuffixed(context.Context) ([]mysqlx.Database, error) {
	return f.dbs, f.pingErr
}

// doctorSchema is a minimal `herdr api schema --json`.
func doctorSchema(methods []string) string {
	var one []string
	for _, m := range methods {
		one = append(one, fmt.Sprintf(`{"properties":{"method":{"const":%q}}}`, m))
	}
	return `{"protocol":22,"schemas":{"request":{"oneOf":[` + strings.Join(one, ",") + `]}}}`
}

func doctorFixture(t *testing.T) (*inspFixture, doctorDeps, *fakeDoctorHerdr, *fakeDoctorAgents) {
	t.Helper()
	f := newInspFixture(t)
	st := f.store()
	if err := f.Ctx.LoadConfig(); err != nil {
		t.Fatal(err)
	}
	cfg := f.Ctx.Config
	skill := cfg.JudgeFor(nil).Skill
	fix, _ := cfg.FixRoleFor(&cfg.Watches[0])
	fixSkill := config.RoleSkillPath(fix, f.Ctx.Layout)
	// Main clone, the judge's and the fixer's skills, one provisioned slot,
	// the user's codex staging dir.
	for _, d := range []string{cfg.Pools[0].MainClone + "/.git", f.Home + "/talkable.review1", f.Home + "/user/.codex/.tmp/marketplaces/.staging",
		filepath.Dir(skill), filepath.Dir(fixSkill)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{skill, fixSkill} {
		if err := os.WriteFile(p, []byte("skill"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inspSeedSlot(t, st, f.Home, "review1", store.SlotFree, nil)
	if err := st.SetKV(context.Background(), store.KVIdentityCheck("zhuravel"), "pass"); err != nil {
		t.Fatal(err)
	}
	f.Runner.Rules = []execx.Rule{
		{Prefix: []string{"herdr", "--version"}, Result: execx.Result{Stdout: []byte("herdr 0.9.3\n")}},
		{Prefix: []string{"herdr", "api", "schema"}, Result: execx.Result{Stdout: []byte(doctorSchema(append(herdr.RequiredMethods(), herdr.OptionalMethods()...)))}},
		{Prefix: []string{"codex", "--version"}, Result: execx.Result{Stdout: []byte("codex-cli 0.160.0\n")}},
		{Prefix: []string{"claude", "--version"}, Result: execx.Result{Stdout: []byte("2.1.287 (Claude Code)\n")}},
		{Prefix: []string{"zsh", "-ic", "whence -w codex"}, Result: execx.Result{Stdout: []byte("codex: function\n")}},
		{Prefix: []string{"zsh", "-ic", "whence -w claude"}, Result: execx.Result{Stdout: []byte("claude: command\n")}},
		{Prefix: []string{"codex", "login", "status"}, Result: execx.Result{Stderr: []byte("Logged in using ChatGPT\n")}},
		{Prefix: []string{"claude", "auth", "status"}, Result: execx.Result{Stdout: []byte(`{"loggedIn": true, "authMethod": "claude.ai"}`)}},
		{Prefix: []string{"gh", "api", "user"}, Result: execx.Result{Stdout: []byte("zhuravel\n")}},
		{Prefix: []string{"git", "-C", cfg.Pools[0].MainClone, "ls-remote"}, Result: execx.Result{Stdout: []byte("0123456789abcdef\trefs/heads/master\n")}},
		{Prefix: []string{"mise", "-C", f.Home + "/talkable.review1", "exec", "--", "ruby", "-v"}, Result: execx.Result{Stdout: []byte("ruby 3.4.1\n")}},
		{Prefix: []string{"du", "-sk"}, Result: execx.Result{Stdout: []byte("256976\t/x\n")}},
		{Prefix: []string{"zsh", "-lc", "print -r -- $PATH"}, Result: execx.Result{Stdout: []byte(f.Home + "/user/.local/share/mise/shims:/usr/local/bin:/usr/bin:/bin\n")}},
		{Prefix: []string{"whiteboard", "version", "--json"}, Result: execx.Result{Stdout: []byte(`{"event":"version","version":"0.2.4"}` + "\n")}},
		{Prefix: []string{"whiteboard", "api", "whiteboard_status"}, Result: execx.Result{Stdout: []byte(`{"event":"whiteboard_status","running":true}` + "\n")}},
		{Prefix: []string{"/usr/sbin/sysctl", "-n", "kern.memorystatus_vm_pressure_level"}, Result: execx.Result{Stdout: []byte("1\n")}},
		{Prefix: []string{"/usr/sbin/sysctl", "-n", "vm.swapusage"}, Result: execx.Result{Stdout: []byte("total = 2048.00M  used = 0.00M  free = 2048.00M  (encrypted)\n")}},
		{Prefix: []string{"git", "version"}, Result: execx.Result{Stdout: []byte("git version 2.52.0\n")}},
		{Prefix: []string{"git", "-C", cfg.Pools[0].MainClone, "config", "--get-regexp"}, Result: execx.Result{Stdout: []byte("remote.origin.url https://github.com/talkable/talkable.git\n")}},
		{Prefix: []string{"gh", "--version"}, Result: execx.Result{Stdout: []byte("gh version 2.83.1 (2026-11-20)\nhttps://github.com/cli/cli/releases/tag/v2.83.1\n")}},
		{Prefix: []string{"clauth", "--version"}, Err: &execx.RunError{Cmd: execx.Cmd{Name: "clauth"}, Err: &exec.Error{Name: "clauth", Err: exec.ErrNotFound}}},
		{Prefix: []string{"mise", "--version"}, Result: execx.Result{Stdout: []byte("2026.12.1 macos-arm64 (2026-12-10)\n")}},
		{Prefix: []string{"mise", "-C", f.Home + "/talkable.review1", "ls", "--current"}, Result: execx.Result{Stdout: []byte(`{"ruby":[{"version":"3.4.1","requested_version":"3.4.1","installed":true}]}`)}},
		{Prefix: []string{"ps", "-A"}, Result: execx.Result{Stdout: []byte(fmt.Sprintf("%6d     1 %6d S    Mon Dec 14 10:15:00 2026     magnum.test\n", os.Getpid(), os.Getpid()))}},
		{Prefix: []string{"lsof", "-b", "-w", "-a", "-d", "cwd"}, Result: execx.Result{Stdout: []byte(fmt.Sprintf("p%d\nfcwd\nn%s\n", os.Getpid(), f.Home))}},
		{Prefix: []string{"docker", "version"}, Err: &execx.RunError{Cmd: execx.Cmd{Name: "docker"}, Err: &exec.Error{Name: "docker", Err: exec.ErrNotFound}}},
	}
	h := &fakeDoctorHerdr{info: herdr.ServerInfo{Version: "0.9.1", Protocol: 22}, plugins: []string{"other.plugin", "zhuravel.magnum"}}
	ag := &fakeDoctorAgents{wrapper: map[string]bool{"codex": true, "claude": true}}
	d := doctorDeps{
		Config: cfg, Layout: f.Ctx.Layout, Store: st, Run: f.Runner, Herdr: h, Agents: ag,
		MySQL:     &fakeDoctorMySQL{dbs: make([]mysqlx.Database, 16)},
		Inventory: &fakeScanner{inv: inventory.Inventory{DatabasesListed: true}},
		Launchd: func(context.Context) (launchd.Info, error) {
			return launchd.Info{State: launchd.Running, PID: 77}, nil
		},
		DiskFree: func(string) (uint64, error) { return 30 << 30, nil },
		Getenv:   func(string) string { return "" },
		UserHome: f.Home + "/user",
		// The machine's file system off macOS: a /proc with doctor's own cwd
		// link, so no Linux run reads the real /proc or /sys/fs/cgroup.
		Root: fstest.MapFS{fmt.Sprintf("proc/%d/cwd", os.Getpid()): {Data: []byte(f.Home), Mode: fs.ModeSymlink | 0o777}},
	}
	return f, d, h, ag
}

func doctorByName(cs []doctorCheck) map[string]doctorCheck {
	m := map[string]doctorCheck{}
	for _, c := range cs {
		m[c.Name] = c
	}
	return m
}

// Doctor warns when a logged-in agent CLI bills an API key or a cloud
// provider rather than the subscription whose usage limit pauses the kind:
// Claude Code takes ANTHROPIC_API_KEY (or an apiKeyHelper) before its
// claude.ai login, so a key left in the environment the panes start with
// bills every review per token with no limit to stop it. A subscription login, and a login
// check whose output says nothing of it, get no such line.
func TestDoctorWarnsWhenAnAgentBillsAnAPIKey(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	fake := d.Run.(*execx.Fake)
	status := func(s string) {
		fake.Rules = slices.DeleteFunc(fake.Rules, func(r execx.Rule) bool { return slices.Equal(r.Prefix, []string{"claude", "auth", "status"}) })
		fake.Rules = append([]execx.Rule{{Prefix: []string{"claude", "auth", "status"}, Result: execx.Result{Stdout: []byte(s)}}}, fake.Rules...)
	}
	m := doctorByName(doctorAgentChecks(context.Background(), d))
	if c, ok := m["claude billing"]; ok {
		t.Fatalf("claude billing under a claude.ai login = %+v, want no line", c)
	}
	if c := m["claude login"]; c.Status != doctorPass {
		t.Fatalf("claude login = %+v", c)
	}

	status(`{"loggedIn": true, "authMethod": "api_key", "apiProvider": "firstParty", "apiKeySource": "ANTHROPIC_API_KEY"}`)
	m = doctorByName(doctorAgentChecks(context.Background(), d))
	c := m["claude billing"]
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "claude bills an API key (ANTHROPIC_API_KEY)") ||
		!strings.Contains(c.Detail, "usage limit") || !strings.Contains(c.Fix, "ANTHROPIC_API_KEY") {
		t.Fatalf("claude billing under ANTHROPIC_API_KEY = %+v", c)
	}
	if c := m["claude login"]; c.Status != doctorPass {
		t.Fatalf("claude login under ANTHROPIC_API_KEY = %+v, want it still logged in", c)
	}

	status(`{"loggedIn": true, "authMethod": "api_key", "apiKeySource": "apiKeyHelper"}`)
	if c := doctorByName(doctorAgentChecks(context.Background(), d))["claude billing"]; c.Status != doctorWarn ||
		!strings.Contains(c.Detail, "(apiKeyHelper)") || !strings.Contains(c.Fix, "apiKeyHelper") {
		t.Fatalf("claude billing under an apiKeyHelper = %+v", c)
	}

	// A key /login made with an Anthropic Console account bills per token too,
	// and no environment variable holds it: the fix is a new login.
	status(`{"loggedIn": true, "authMethod": "api_key", "apiKeySource": "/login managed key"}`)
	if c := doctorByName(doctorAgentChecks(context.Background(), d))["claude billing"]; c.Status != doctorWarn ||
		!strings.Contains(c.Detail, "(/login managed key)") || strings.Contains(c.Fix, "environment") ||
		!strings.Contains(c.Fix, "/logout") || !strings.Contains(c.Fix, "claude.ai subscription") {
		t.Fatalf("claude billing under a Console login's key = %+v", c)
	}

	status(`{"loggedIn": true, "authMethod": "third_party", "apiProvider": "bedrock"}`)
	if c := doctorByName(doctorAgentChecks(context.Background(), d))["claude billing"]; c.Status != doctorWarn ||
		!strings.Contains(c.Detail, "claude bills the bedrock provider") {
		t.Fatalf("claude billing on bedrock = %+v", c)
	}

	// An OAuth token is a subscription's (CLAUDE_CODE_OAUTH_TOKEN) or a
	// gateway's bearer token (ANTHROPIC_AUTH_TOKEN, which Claude Code takes
	// first); the output cannot tell them apart, so doctor's environment does.
	status(`{"loggedIn": true, "authMethod": "oauth_token", "apiProvider": "firstParty"}`)
	if c, ok := doctorByName(doctorAgentChecks(context.Background(), d))["claude billing"]; ok {
		t.Fatalf("claude billing under a subscription's OAuth token = %+v, want no line", c)
	}
	d.Getenv = func(k string) string {
		if k == "ANTHROPIC_AUTH_TOKEN" {
			return "made-up"
		}
		return ""
	}
	if c := doctorByName(doctorAgentChecks(context.Background(), d))["claude billing"]; c.Status != doctorWarn ||
		!strings.Contains(c.Detail, "claude bills a bearer token (ANTHROPIC_AUTH_TOKEN)") || strings.Contains(c.Detail, "made-up") ||
		!strings.Contains(c.Fix, "ANTHROPIC_AUTH_TOKEN") {
		t.Fatalf("claude billing under ANTHROPIC_AUTH_TOKEN = %+v", c)
	}
	d.Getenv = func(string) string { return "" }

	// A logged-out CLI says nothing of its billing: the login line is the
	// one to fix.
	status(`{"loggedIn": false, "authMethod": "api_key", "apiKeySource": "ANTHROPIC_API_KEY"}`)
	if c, ok := doctorByName(doctorAgentChecks(context.Background(), d))["claude billing"]; ok {
		t.Fatalf("claude billing while logged out = %+v, want no line", c)
	}
	// Codex's text check has no JSON: no billing line.
	if c, ok := m["codex billing"]; ok {
		t.Fatalf("codex billing = %+v, want no line", c)
	}
}

// The shell probes run detached from the terminal (NoTTY): from a CLI in a
// terminal an interactive zsh shares it from a background process group,
// where shell startup that touches it stops zsh until the timeout.
func TestDoctorShellProbesHaveNoTerminal(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	doctorRun(context.Background(), d)
	probes := d.Run.(*execx.Fake).CallsWithPrefix("zsh", "-ic")
	if len(probes) == 0 {
		t.Fatal("no zsh probe ran")
	}
	for _, c := range probes {
		if !c.NoTTY {
			t.Errorf("%s runs on the terminal", c.String())
		}
	}
}

// Doctor says in one line whether the Codex launches pass --no-daemon, so
// none runs in a shared background server started from another terminal's
// environment: what the probe of the help found, and, when the help does
// not list the flag or could not be read, that the lines go without it and
// what to do. A kind without no_daemon args (claude) and a CLI not on PATH
// get no such line.
func TestDoctorSaysWhetherCodexLaunchesPassNoDaemon(t *testing.T) {
	_, d, _, ag := doctorFixture(t)
	m := doctorByName(doctorAgentChecks(context.Background(), d))
	c := m["codex daemon"]
	if c.Status != "PASS" || c.Detail != "this machine's `codex --help` and `codex resume --help` list --no-daemon: the daemons pass it to every "+
		"codex launch and resume (a daemon started under a codex whose help did not list it keeps that answer until it restarts, "+
		"and one goes without it after a launch that died on it, which its log says)" {
		t.Fatalf("codex daemon = %+v", c)
	}
	if _, ok := m["claude daemon"]; ok {
		t.Fatalf("claude daemon = %+v, want no line (claude has no no_daemon args)", m["claude daemon"])
	}
	fake := d.Run.(*execx.Fake)
	// A zsh codex function that passes the flag itself: a fresh launch would
	// carry it twice, which Codex refuses.
	body := func(s string) {
		fake.Rules = slices.DeleteFunc(fake.Rules, func(r execx.Rule) bool { return slices.Equal(r.Prefix, []string{"zsh", "-ic", "whence -f codex"}) })
		fake.Rules = append([]execx.Rule{{Prefix: []string{"zsh", "-ic", "whence -f codex"}, Result: execx.Result{Stdout: []byte(s)}}}, fake.Rules...)
	}
	body("codex () {\n\tcommand codex --no-daemon \"$@\"\n}\n")
	c = doctorByName(doctorAgentChecks(context.Background(), d))["codex daemon"]
	if c.Status != "WARN" || !strings.Contains(c.Detail, "the zsh codex function passes --no-daemon itself") ||
		!strings.Contains(c.Detail, "cannot be used multiple times") || !strings.Contains(c.Detail, "once it reads such a death") ||
		!strings.Contains(c.Fix, "[kinds.codex] no_daemon = []") ||
		!strings.Contains(c.Fix, `wrapper = "bypass"`) {
		t.Fatalf("codex daemon under a function with the flag = %+v", c)
	}
	k := d.Config.Kinds[config.KindCodex]
	k.Wrapper = config.WrapperBypass // magnum runs the binary, never the function
	d.Config.Kinds[config.KindCodex] = k
	if c := doctorByName(doctorAgentChecks(context.Background(), d))["codex daemon"]; c.Status != "PASS" {
		t.Fatalf("codex daemon with wrapper bypass = %+v", c)
	}
	k.Wrapper = config.WrapperAuto
	d.Config.Kinds[config.KindCodex] = k
	for _, s := range []string{"codex () {\n\tcommand codex --no-daemonize \"$@\"\n}\n", "codex () {\n\tcommand codex \"$@\"\n}\n"} {
		body(s)
		if c := doctorByName(doctorAgentChecks(context.Background(), d))["codex daemon"]; c.Status != "PASS" {
			t.Fatalf("codex daemon under %q = %+v", s, c)
		}
	}
	for _, why := range []string{"`codex --help` does not list --no-daemon", "`codex --help` failed: exec: \"codex\": executable file not found in $PATH"} {
		ag.noDaemon = map[string]string{config.KindCodex: why}
		c := doctorByName(doctorAgentChecks(context.Background(), d))["codex daemon"]
		if c.Status != "WARN" || c.Detail != "this machine's "+why+": codex launches and resumes go without --no-daemon, as before it" ||
			!strings.Contains(c.Fix, "update codex to a version whose help lists --no-daemon") || !strings.Contains(c.Fix, "restart the daemons") {
			t.Fatalf("codex daemon (%s) = %+v", why, c)
		}
	}
	fake.Rules = append([]execx.Rule{{Prefix: []string{"zsh", "-ic", "whence -w codex"}, Result: execx.Result{Stdout: []byte("codex: none\n")}}}, fake.Rules...)
	if c, ok := doctorByName(doctorAgentChecks(context.Background(), d))["codex daemon"]; ok {
		t.Fatalf("codex daemon without codex on PATH = %+v, want no line", c)
	}
}

// Off macOS doctor asks the user's login shell (bash on the server) where
// each agent CLI is and what its function says, in that shell's words
// (`type -t`, `type`), and names that shell, never zsh: a file on PATH is
// bash's "file" (zsh's "command"), and a function that passes --no-daemon
// itself still warns.
func TestDoctorAgentChecksOffMacOSAskTheUsersShell(t *testing.T) {
	storetest.Serial(t) // sets the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	_, d, _, _ := doctorFixture(t)
	d.Getenv = func(k string) string {
		if k == "SHELL" {
			return "/bin/bash"
		}
		return ""
	}
	fake := d.Run.(*execx.Fake)
	fake.Rules = append([]execx.Rule{
		{Prefix: []string{"/bin/bash", "-ic", `printf '%s: %s\n' codex "$(type -t codex)"`}, Result: execx.Result{Stdout: []byte("codex: function\n")}},
		{Prefix: []string{"/bin/bash", "-ic", `printf '%s: %s\n' claude "$(type -t claude)"`}, Result: execx.Result{Stdout: []byte("claude: file\n")}},
		{Prefix: []string{"/bin/bash", "-ic", "type codex"}, Result: execx.Result{Stdout: []byte("codex is a function\ncodex () \n{ \n    command codex --no-daemon \"$@\"\n}\n")}},
	}, fake.Rules...)
	m := doctorByName(doctorAgentChecks(context.Background(), d))
	if c := m["claude"]; c.Status != doctorPass || !strings.Contains(c.Detail, "(bash command;") {
		t.Fatalf("claude = %+v, want a PASS naming bash's answer", c)
	}
	if c := m["codex daemon"]; c.Status != doctorWarn || !strings.Contains(c.Detail, "the bash codex function passes --no-daemon itself") {
		t.Fatalf("codex daemon = %+v, want the warning of a bash function that passes the flag", c)
	}
	if n := len(fake.CallsWithPrefix("zsh")); n != 0 {
		t.Fatalf("zsh ran %d times off macOS", n)
	}
}

// A zsh probe that does not answer is not a missing CLI: the fix says what
// to check in the shell's startup, and the login check says why it did not run.
func TestDoctorShellProbeTimeoutSaysWhatToCheck(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	fake := d.Run.(*execx.Fake)
	fake.Rules = append([]execx.Rule{{Prefix: []string{"zsh", "-ic", "whence -w codex"}, Err: context.DeadlineExceeded}}, fake.Rules...)
	m := doctorByName(doctorRun(context.Background(), d))
	if c := m["codex"]; c.Status != doctorFail || !strings.Contains(c.Fix, "must answer within seconds") || strings.Contains(c.Fix, "install") {
		t.Fatalf("codex = %+v", c)
	}
	if c := m["codex login"]; c.Status != "SKIP" || !strings.Contains(c.Detail, "not run: zsh did not say where codex is") {
		t.Fatalf("codex login = %+v", c)
	}
}

func TestDoctorHealthy(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	cs := doctorRun(context.Background(), d)
	m := doctorByName(cs)
	want := map[string]string{
		"config": "PASS", "herdr": "PASS", "herdr version": "WARN", "herdr methods": "PASS",
		"codex": "PASS", "claude": "PASS", "codex login": "PASS", "claude login": "PASS", "codex wrapper": "PASS", "claude wrapper": "PASS",
		"codex daemon": "PASS", "skill": "PASS", "prompts": "PASS", "gh": "PASS", "identity zhuravel": "PASS", "identity talkable-app": "WARN",
		"mysql": "PASS", "clone talkable/talkable": "PASS", "origin talkable/talkable": "PASS",
		"mise exec": "PASS", "login shell": "PASS", "disk": "PASS", "codex staging": "PASS", "launchd": "PASS", "plugin": "PASS", "registry": "PASS",
		"memory": "PASS",
	}
	for name, status := range want {
		c, ok := m[name]
		if !ok {
			t.Errorf("missing check %q", name)
			continue
		}
		if c.Status != status {
			t.Errorf("%s = %s %q (fix %q), want %s", name, c.Status, c.Detail, c.Fix, status)
		}
	}
	if !strings.Contains(m["herdr version"].Detail, "0.9.3") || !strings.Contains(m["herdr version"].Detail, "0.9.1") {
		t.Errorf("version detail = %q", m["herdr version"].Detail)
	}
	if !strings.Contains(m["mysql"].Detail, "16") || !strings.Contains(m["mise exec"].Detail, "ruby 3.4.1") ||
		!strings.Contains(m["codex"].Detail, "0.160.0") || !strings.Contains(m["codex staging"].Detail, "251M") {
		t.Errorf("details: mysql=%q mise=%q codex=%q staging=%q", m["mysql"].Detail, m["mise exec"].Detail, m["codex"].Detail, m["codex staging"].Detail)
	}
	if !strings.Contains(m["identity talkable-app"].Fix, "MAGNUM_TEST_NO_KEY") && !strings.Contains(m["identity talkable-app"].Fix, "identities check") {
		t.Errorf("app identity fix = %q", m["identity talkable-app"].Fix)
	}
	for _, c := range cs {
		if _, ok := want[c.Name]; !ok && c.Status == doctorFail {
			t.Errorf("unexpected FAIL outside want: %s %q (fix %q)", c.Name, c.Detail, c.Fix)
		}
	}
	// Ordered as defined.
	if cs[0].Name != "config" || cs[len(cs)-1].Name != "registry" {
		t.Errorf("order: first %s last %s", cs[0].Name, cs[len(cs)-1].Name)
	}
}

func TestDoctorFailures(t *testing.T) {
	_, d, h, ag := doctorFixture(t)
	h.pingErr = fmt.Errorf("dial: %w", herdr.ErrUnavailable)
	ag.wrapper["codex"] = false
	doctorKindArgs(t, d, "codex") // a plain binary without the autonomy flag
	d.MySQL = &fakeDoctorMySQL{pingErr: errors.New("connection refused")}
	d.DiskFree = func(string) (uint64, error) { return 2 << 30, nil }
	d.Config.Daemon.MinFreeDiskGB = 15
	d.Launchd = func(context.Context) (launchd.Info, error) { return launchd.Info{State: launchd.NotLoaded}, nil }
	if err := os.Remove(d.Config.JudgeFor(nil).Skill); err != nil {
		t.Fatal(err)
	}
	d.Inventory = &fakeScanner{inv: inventory.Inventory{Drift: []inventory.Finding{{Kind: "lost_slot", Safe: true}, {Kind: "head_drift"}}}}
	f := d.Run.(*execx.Fake)
	f.Rules = append([]execx.Rule{
		{Prefix: []string{"gh", "api", "user"}, Err: &execx.ExitError{Code: 1, Stderr: "gh: To get started with GitHub CLI, please run:  gh auth login"}},
		{Prefix: []string{"herdr", "api", "schema"}, Result: execx.Result{Stdout: []byte(doctorSchema([]string{"ping"}))}},
		{Prefix: []string{"codex", "login", "status"}, Result: execx.Result{Code: 1, Stderr: []byte("Not logged in\n")}},
		{Prefix: []string{"zsh", "-ic", "whence -w claude"}, Result: execx.Result{Code: 1, Stdout: []byte("claude: none\n")}},
	}, f.Rules...)

	m := doctorByName(doctorRun(context.Background(), d))
	want := map[string]struct{ status, fix string }{
		"herdr":         {"FAIL", "start herdr"},
		"herdr methods": {"FAIL", "upgrade herdr"},
		"codex":         {"PASS", ""},
		"codex login":   {"FAIL", "run `codex login`"},
		"claude":        {"FAIL", "install Claude Code"},
		"claude login":  {"SKIP", ""},
		"codex wrapper": {"FAIL", "--dangerously-bypass-approvals-and-sandbox"},
		"skill":         {"FAIL", "judge role's skill"},
		"gh":            {"FAIL", "gh auth login"},
		"mysql":         {"FAIL", "DBngin"},
		"disk":          {"FAIL", "magnum cleanup"},
		"launchd":       {"WARN", "magnum install"},
		"plugin":        {"WARN", "herdr"},
		"registry":      {"WARN", "magnum status"},
	}
	for name, w := range want {
		c := m[name]
		if c.Status != w.status || !strings.Contains(c.Fix, w.fix) {
			t.Errorf("%s = %s %q fix %q, want %s with fix containing %q", name, c.Status, c.Detail, c.Fix, w.status, w.fix)
		}
	}
	if !strings.Contains(m["registry"].Detail, "2 drift findings") {
		t.Errorf("registry detail = %q", m["registry"].Detail)
	}
}

func TestDoctorRender(t *testing.T) {
	cs := []doctorCheck{
		{Name: "a", Status: doctorPass, Detail: "fine"},
		{Name: "b", Status: doctorWarn, Detail: "meh", Fix: "do x"},
		{Name: "c", Status: doctorFail, Detail: "bad", Fix: "do y"},
	}
	f := newInspFixture(t)
	code := doctorPrint(f.Ctx, cs, false)
	out := f.Out.String()
	if code != 1 || !strings.Contains(out, "PASS  fine") || !strings.Contains(out, "WARN  meh\n      fix: do x") ||
		!strings.Contains(out, "1 PASS, 1 WARN, 1 FAIL") {
		t.Fatalf("code %d out:\n%s", code, out)
	}
	f.Out.Reset()
	if code := doctorPrint(f.Ctx, cs[:2], true); code != 0 {
		t.Fatalf("json code %d", code)
	}
	var got []doctorCheck
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil || len(got) != 2 {
		t.Fatalf("json %s err %v", f.Out.String(), err)
	}
}

// doctorSandbox points the command-level doctor at the fixture: HOME, the
// mise data dir, the app key variable and the disk probe are the fixture's, so
// no check reads the real machine. It returns the fixture user's home.
func doctorSandbox(t *testing.T, f *inspFixture) string {
	t.Helper()
	home := filepath.Join(f.Home, "user")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("MISE_DATA_DIR", "")
	t.Setenv("MAGNUM_TEST_NO_KEY", "")
	oldDisk := doctorDiskFree
	doctorDiskFree = func(string) (uint64, error) { return 30 << 30, nil }
	t.Cleanup(func() { doctorDiskFree = oldDisk })
	return home
}

// TestDoctorCommandRuns runs `magnum doctor --json` through the command tree
// with every source faked or unreachable, and checks named results.
func TestDoctorCommandRuns(t *testing.T) {
	f := newInspFixture(t)
	storetest.Seed(t, f.Ctx.Layout.DB())
	home := doctorSandbox(t, f)
	staging := filepath.Join(home, ".codex", ".tmp", "marketplaces", ".staging")
	skill := filepath.Join(f.Home, "skills", "magnum-review", "SKILL.md")
	for _, dir := range []string{staging, filepath.Dir(skill)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(skill, []byte("skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Everything else the runner is asked fails ("no rule"): doctor must
	// still finish and report FAIL or WARN lines rather than crash.
	f.Runner.Rules = []execx.Rule{{Prefix: []string{"du", "-sk"}, Result: execx.Result{Stdout: []byte("256976\t" + staging + "\n")}}}

	code := f.run("doctor", "--json")
	var got []doctorCheck
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil {
		t.Fatalf("code %d json err %v out %s stderr %s", code, err, f.Out.String(), f.Err.String())
	}
	if code != 1 {
		t.Fatalf("an unreachable herdr must fail doctor, code %d", code)
	}
	m := doctorByName(got)
	want := map[string]struct{ status, detail string }{
		"config":                  {doctorPass, filepath.Join(f.Home, "config.toml")},
		"herdr":                   {doctorFail, "no-herdr.sock"},
		"mysql":                   {doctorFail, "MySQL does not answer"},
		"gh":                      {doctorFail, "gh cannot read the GitHub API"},
		"clone talkable/talkable": {doctorFail, "missing at " + filepath.Join(f.Home, "talkable")},
		"identity talkable-app":   {doctorWarn, "MAGNUM_TEST_NO_KEY is not set"},
		"codex staging":           {doctorPass, "~/.codex/.tmp/marketplaces/.staging is 251M"},
		"disk":                    {doctorPass, "free on the disk holding ~ "},
		"launchd":                 {doctorWarn, "could not ask launchctl"},
	}
	for name, w := range want {
		c, ok := m[name]
		if !ok {
			t.Errorf("missing check %q in %d checks", name, len(got))
			continue
		}
		if c.Status != w.status || !strings.Contains(c.Detail, w.detail) {
			t.Errorf("%s = %s %q, want %s containing %q", name, c.Status, c.Detail, w.status, w.detail)
		}
	}
	if c, ok := m["skill"]; !ok || c.Status != doctorPass || !strings.Contains(c.Detail, skill) {
		t.Errorf("skill = %+v", c)
	}
	if _, ok := m["registry"]; !ok {
		t.Error("missing check \"registry\"")
	}
	if last := got[len(got)-1].Name; got[0].Name != "config" || !strings.HasPrefix(last, "registry") {
		t.Errorf("order: first %s last %s", got[0].Name, last)
	}
	// Every command the command runs is offline for mise, the app's own
	// clients' (launchctl, the inventory's git) included: doctor installs
	// nothing, not even through a mise shim.
	if len(f.Runner.Calls) == 0 || len(f.Runner.CallsWithPrefix("launchctl")) == 0 {
		t.Errorf("doctor ran %d commands and no launchctl", len(f.Runner.Calls))
	}
	for _, c := range f.Runner.Calls {
		if c.Env["MISE_OFFLINE"] != "1" {
			t.Errorf("doctor ran %s %q without MISE_OFFLINE=1", c.Name, c.Args)
		}
	}
	if code := f.run("doctor", "extra"); code != 2 {
		t.Fatalf("extra arg code %d", code)
	}
}

func TestDoctorCrashedLaunchdJobPointsAtLaunchdLog(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	d.Launchd = func(context.Context) (launchd.Info, error) {
		return launchd.Info{State: launchd.State("waiting"), Exited: true, LastExitCode: 2}, nil
	}
	c := doctorByName(doctorRun(context.Background(), d))["launchd"]
	if c.Status != "WARN" || !strings.Contains(c.Detail, "last exit code 2") || !strings.Contains(c.Fix, "launchd.log") || !strings.Contains(c.Fix, "magnum logs") {
		t.Fatalf("launchd check = %+v", c)
	}
}

func TestDoctorChecksEveryRoleKind(t *testing.T) {
	_, d, _, ag := doctorFixture(t)
	cfg := d.Config
	cfg.Roles = []config.Role{
		{Name: "omp-judge", Kind: config.KindOMP, Judge: true, Prompt: "judge-initial.md"},
		{Name: "droid-lint", Kind: config.KindShell, Tool: config.KindDroid, Command: "droid exec lint"},
		{Name: "claude-review", Kind: config.KindClaude, Prompt: "nope.md"},
	}
	cfg.Normalize()
	ag.wrapper[config.KindOMP] = true
	f := d.Run.(*execx.Fake)
	f.Rules = append([]execx.Rule{
		{Prefix: []string{"zsh", "-ic", "whence -w omp"}, Result: execx.Result{Stdout: []byte("noise from .zshrc\nomp: command\n")}},
		{Prefix: []string{"zsh", "-ic", "whence -w droid"}, Result: execx.Result{Stdout: []byte("droid: alias\n")}},
		{Prefix: []string{"omp", "--version"}, Result: execx.Result{Stdout: []byte("omp 18.4\n")}},
		{Prefix: []string{"droid", "--version"}, Result: execx.Result{Stdout: []byte("0.232\n")}},
	}, f.Rules...)

	cs := doctorAgentChecks(context.Background(), d)
	var names []string
	for _, c := range cs {
		names = append(names, c.Name+"="+c.Status)
	}
	want := "omp=PASS,omp login=SKIP,droid=PASS,droid login=SKIP,claude=PASS,claude login=PASS,omp wrapper=PASS,droid wrapper=WARN,claude wrapper=PASS"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("checks = %s\nwant     %s", got, want)
	}
	m := doctorByName(cs)
	if !strings.Contains(m["droid"].Detail, "used by droid-lint") || !strings.Contains(m["omp"].Detail, "omp 18.4") ||
		!strings.Contains(m["omp login"].Detail, "[kinds.omp] login_check") {
		t.Errorf("details: droid=%q omp=%q omp login=%q", m["droid"].Detail, m["omp"].Detail, m["omp login"].Detail)
	}
	if n := len(f.CallsWithPrefix("codex")); n != 0 {
		t.Errorf("codex probed %d times though no role uses it", n)
	}

	pm := doctorByName(doctorPrompts(context.Background(), d))
	if c := pm["prompt nope.md"]; c.Status != doctorFail || !strings.Contains(c.Detail, "role claude-review") || !strings.Contains(c.Fix, "magnum roles") {
		t.Errorf("missing prompt check = %+v", c)
	}
	if _, ok := pm["prompts"]; ok {
		t.Error("prompts PASS despite a missing prompt")
	}
}

// Codex and Claude run tool commands as `zsh -lc`; the mise shims must come
// before /usr/bin there, or reviews see the system Ruby and Node.
func TestDoctorLoginShellSeesMiseShims(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	fake := d.Run.(*execx.Fake)
	cases := []struct{ name, path, want string }{
		{"shims first", d.UserHome + "/.local/share/mise/shims:/usr/bin:/bin", "PASS"},
		{"shims after /usr/bin", "/usr/local/bin:/usr/bin:/bin:" + d.UserHome + "/.local/share/mise/shims", "FAIL"},
		{"no shims", "/usr/local/bin:/usr/bin:/bin", "FAIL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake.Rules = append([]execx.Rule{{Prefix: []string{"zsh", "-lc", "print -r -- $PATH"}, Result: execx.Result{Stdout: []byte(tc.path + "\n")}}}, fake.Rules...)
			c := doctorLoginShell(context.Background(), d)[0]
			if c.Status != tc.want {
				t.Fatalf("status = %s %q, want %s", c.Status, c.Detail, tc.want)
			}
			if tc.want == "FAIL" && !strings.Contains(c.Fix, "mise activate zsh --shims") {
				t.Fatalf("fix = %q", c.Fix)
			}
		})
	}
}

// Off macOS the agents' tool commands run in the user's login shell
// ($SHELL: bash on the server), so doctor asks that shell as a login shell
// for its PATH, and its fix names that shell's profile; zsh is never run.
func TestDoctorLoginShellOffMacOSAsksTheUsersShell(t *testing.T) {
	storetest.Serial(t) // sets the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	_, d, _, _ := doctorFixture(t)
	d.Getenv = func(k string) string {
		if k == "SHELL" {
			return "/bin/bash"
		}
		return ""
	}
	fake := d.Run.(*execx.Fake)
	for _, tc := range []struct{ name, path, want string }{
		{"shims first", d.UserHome + "/.local/share/mise/shims:/usr/bin:/bin", "PASS"},
		{"no shims", "/usr/local/bin:/usr/bin:/bin", "FAIL"},
	} {
		fake.Rules = append([]execx.Rule{{Prefix: []string{"/bin/bash", "-lc", `printf '%s\n' "$PATH"`},
			Result: execx.Result{Stdout: []byte(tc.path + "\n")}}}, fake.Rules...)
		c := doctorLoginShell(context.Background(), d)[0]
		if c.Status != tc.want || !strings.Contains(c.Detail, "`bash -lc`") {
			t.Fatalf("%s: %s %q, want %s naming `bash -lc`", tc.name, c.Status, c.Detail, tc.want)
		}
		if tc.want == "FAIL" && (!strings.Contains(c.Fix, "mise activate bash --shims") || !strings.Contains(c.Fix, "~/.bash_profile")) {
			t.Fatalf("%s: fix %q, want bash's profile and mise's bash shims", tc.name, c.Fix)
		}
	}
	if n := len(fake.CallsWithPrefix("zsh")); n != 0 {
		t.Fatalf("zsh ran %d times off macOS", n)
	}
}

// A second machine without a pool, MySQL or mise gets SKIP for what it does
// not use, not failures with fixes it does not need.
func TestDoctorChecksOnlyWhatTheConfigUses(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Pools = nil
	d.Config = &cfg
	d.MySQL = &fakeDoctorMySQL{pingErr: errors.New("connection refused")} // would FAIL if asked
	fake := d.Run.(*execx.Fake)
	m := doctorByName(doctorRun(context.Background(), d))
	for _, name := range []string{"mysql", "mise exec", "login shell", "launchd mise"} {
		if m[name].Status != doctorSkip {
			t.Errorf("%s = %s %q, want SKIP", name, m[name].Status, m[name].Detail)
		}
	}
	if n := len(fake.CallsWithPrefix("zsh", "-lc")); n != 0 {
		t.Errorf("the login shell was probed %d times without mise", n)
	}

	// A pool without databases still needs mise, never MySQL.
	cfg.Pools = []config.Pool{{Repo: "talkable/talkable", MainClone: d.Config.Watches[0].CloneRoot}}
	m = doctorByName(doctorRun(context.Background(), d))
	if m["mysql"].Status != doctorSkip || m["login shell"].Status != doctorPass {
		t.Errorf("pool without databases: mysql %s, login shell %s %q", m["mysql"].Status, m["login shell"].Status, m["login shell"].Detail)
	}

	// mise on PATH alone turns the login-shell check on.
	cfg.Pools = nil
	fake.Rules = append([]execx.Rule{{Prefix: []string{"/bin/sh", "-c", "command -v mise"}, Result: execx.Result{Stdout: []byte("/opt/homebrew/bin/mise\n")}}}, fake.Rules...)
	if c := doctorLoginShell(context.Background(), d)[0]; c.Status != doctorPass {
		t.Errorf("mise on PATH: login shell %s %q", c.Status, c.Detail)
	}
}

// The LaunchAgent starts the daemon through mise (magnum install); a
// missing mise means launchd cannot start magnum at all.
func TestDoctorChecksTheMiseTheLaunchAgentUses(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Pools = nil
	d.Config = &cfg
	plist := launchd.AgentPath(d.UserHome, launchd.DefaultLabel)
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(program string) {
		t.Helper()
		args := []string{program, "-C", d.Layout.Home, "exec", "--", d.Layout.Binary(), "daemon"}
		if !isMiseProgram(program) {
			args = []string{program, "daemon"}
		}
		b := launchd.Plist(launchd.Options{Label: launchd.DefaultLabel, ProgramArguments: args,
			Env: map[string]string{"PATH": "/usr/bin", "ProgramArguments": "decoy"}})
		if err := os.WriteFile(plist, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mise := filepath.Join(t.TempDir(), "mise")

	write(mise) // not installed
	c := doctorLaunchdMise(context.Background(), d)[0]
	if c.Status != doctorFail || !strings.Contains(c.Detail, "does not exist") || !strings.Contains(c.Fix, "magnum install") {
		t.Fatalf("missing mise: %+v", c)
	}
	if ls := doctorLoginShell(context.Background(), d)[0]; ls.Status == doctorSkip {
		t.Errorf("a LaunchAgent that uses mise must turn the login-shell check on: %+v", ls)
	}

	if err := os.WriteFile(mise, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if c := doctorLaunchdMise(context.Background(), d)[0]; c.Status != doctorPass {
		t.Fatalf("installed mise: %+v", c)
	}

	write(d.Layout.Binary()) // a LaunchAgent written without mise
	if c := doctorLaunchdMise(context.Background(), d)[0]; c.Status != doctorSkip {
		t.Fatalf("no mise in the LaunchAgent: %+v", c)
	}
	if err := os.WriteFile(plist, []byte("<plist><dict><key>Label</key>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c := doctorLaunchdMise(context.Background(), d)[0]; c.Status != doctorWarn {
		t.Fatalf("unreadable plist: %+v", c)
	}
}

// launchd throttles the disk and the CPU of a job whose plist sets no
// ProcessType, or a class other than Interactive, while the machine is
// busy, and every git and setup command the daemon starts with it: doctor
// reads each daemon's plist, runs no launchctl, and warns with the install
// that writes the key and loads the job again. A daemon with no plist is
// not installed by launchd; a plist doctor cannot read or parse is named as
// such.
func TestDoctorWarnsWhenADaemonsJobIsThrottled(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	d.Launchd = func(context.Context) (launchd.Info, error) {
		t.Error("the launchd class row asked launchctl")
		return launchd.Info{}, nil
	}
	write := func(label, class string) string {
		t.Helper()
		path := launchd.AgentPath(d.UserHome, label)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		opts := magnumPlistOptions(label, d.Layout, d.UserHome, nil, "", "")
		opts.ProcessType = class
		opts.Env["ProcessType"] = launchd.ProcessTypeInteractive // a decoy: not the job's own key
		if err := os.WriteFile(path, launchd.Plist(opts), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	rows := func() (review, fact doctorCheck) {
		t.Helper()
		cs := doctorLaunchdClass(context.Background(), d)
		if len(cs) != 2 || cs[0].Name != "launchd class" || cs[1].Name != "launchd class" {
			t.Fatalf("rows %+v, want one launchd class row per daemon", cs)
		}
		if !strings.Contains(cs[0].Detail, "the review daemon") || !strings.Contains(cs[1].Detail, "the factory daemon") {
			t.Fatalf("rows %+v do not name their daemons", cs)
		}
		return cs[0], cs[1]
	}
	const throttled = "launchd throttles its disk and CPU while the machine is busy"

	review, fact := rows() // neither installed
	for _, c := range []doctorCheck{review, fact} {
		if c.Status != doctorSkip || !strings.Contains(c.Detail, "not installed by launchd") {
			t.Errorf("no plist: %+v, want SKIP: not installed by launchd", c)
		}
	}

	reviewPlist := write(launchd.DefaultLabel, "") // installed before the key
	factoryPlist := write(factory.LaunchLabel, "")
	review, fact = rows()
	for _, tc := range []struct {
		c   doctorCheck
		fix string
	}{{review, "magnum install --drain"}, {fact, "magnum factory install --drain"}} {
		if tc.c.Status != doctorWarn || !strings.Contains(tc.c.Detail, throttled) || !strings.Contains(tc.c.Fix, tc.fix) {
			t.Errorf("no ProcessType: %+v, want WARN %q with the fix %q", tc.c, throttled, tc.fix)
		}
	}

	write(factory.LaunchLabel, "Background")
	if _, fact = rows(); fact.Status != doctorWarn || !strings.Contains(fact.Detail, "Background") || !strings.Contains(fact.Detail, throttled) {
		t.Errorf("ProcessType Background: %+v, want WARN naming it", fact)
	}

	write(launchd.DefaultLabel, launchd.ProcessTypeInteractive)
	write(factory.LaunchLabel, launchd.ProcessTypeInteractive)
	review, fact = rows()
	for _, c := range []doctorCheck{review, fact} {
		if c.Status != doctorPass || !strings.Contains(c.Detail, "Interactive") {
			t.Errorf("ProcessType Interactive: %+v, want PASS", c)
		}
	}

	if err := os.WriteFile(reviewPlist, []byte("<plist><dict><key>Label</key>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(factoryPlist); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(factoryPlist, 0o755); err != nil { // a directory: no file to read
		t.Fatal(err)
	}
	review, fact = rows()
	if review.Status != doctorWarn || !strings.Contains(review.Detail, "cannot parse") || !strings.Contains(review.Fix, "magnum install --drain") {
		t.Errorf("a cut plist: %+v, want WARN: cannot parse", review)
	}
	if fact.Status != doctorWarn || !strings.Contains(fact.Detail, "cannot read") || !strings.Contains(fact.Fix, "magnum factory install --drain") {
		t.Errorf("an unreadable plist: %+v, want WARN: cannot read", fact)
	}
	if calls := d.Run.(*execx.Fake).CallsWithPrefix("launchctl"); len(calls) != 0 {
		t.Errorf("the launchd class row ran launchctl: %+v", calls)
	}
}

// Doctor never scripts the terminal: an AppleScript call would start a
// terminal that is not running and, before the operator decided, raise
// macOS's Automation dialog, and doctor must not open windows or take
// focus. On macOS a terminal magnum scripts with AppleScript gets a SKIP
// line that names where the permission is granted; nothing runs osascript.
// A terminal it does not script that way, or another OS, gets no line.
func TestDoctorNamesTheAutomationPermissionWithoutScriptingTheTerminal(t *testing.T) {
	storetest.Serial(t) // sets the host's system
	_, d, _, _ := doctorFixture(t)
	fake := d.Run.(*execx.Fake)
	for _, tc := range []struct {
		goos, app string
		want      string // the terminal named in the fix; "" = no line
	}{
		{"darwin", "iTerm2", "iTerm"},
		{"darwin", "Terminal", "Terminal"},
		{"darwin", "Ghostty", "Ghostty"},
		{"darwin", "WezTerm", ""},
		{"darwin", "custom", ""},
		{"linux", "iTerm2", ""},
	} {
		t.Run(tc.goos+" "+tc.app, func(t *testing.T) {
			t.Cleanup(execx.SetHostOS(tc.goos))
			cfg := *d.Config
			cfg.Terminal.App = tc.app
			d := d
			d.Config = &cfg
			calls := len(fake.Calls)
			c, ok := doctorByName(doctorRun(context.Background(), d))["terminal"]
			for _, call := range fake.Calls[calls:] {
				if strings.Contains(call.Name, "osascript") || call.Name == "open" || strings.HasSuffix(call.Name, "/open") {
					t.Errorf("doctor ran %s %q", call.Name, call.Args)
				}
			}
			if tc.want == "" {
				if ok {
					t.Fatalf("terminal check = %+v, want none", c)
				}
				return
			}
			if !ok || c.Status != doctorSkip || !strings.Contains(c.Fix, "Privacy & Security → Automation → allow "+tc.want) {
				t.Fatalf("terminal check = %+v (found %v), want SKIP naming the Automation permission for %s", c, ok, tc.want)
			}
		})
	}
}

// A pool that names schema_paths without reset_db never loads a PR's schema
// (neither before the reviewers nor on release): doctor warns with the fix.
// A pool that has both says when reset_db runs; one without schema_paths
// gets no line.
func TestDoctorWarnsAboutSchemaPathsWithoutResetDB(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	off := false
	for _, tc := range []struct {
		name       string
		pool       config.Pool
		status     string
		detail     string
		fixMention string
	}{
		{"schema_paths without reset_db", config.Pool{Repo: "talkable/talkable", SchemaPaths: []string{"db/"}}, doctorWarn,
			"schema_paths without reset_db", "reset_db"},
		{"both", config.Pool{Repo: "talkable/talkable", SchemaPaths: []string{"db/"}, ResetDB: []string{"bin/rails db:schema:load"}}, doctorPass,
			"before the reviewers", ""},
		{"turned off", config.Pool{Repo: "talkable/talkable", SchemaPaths: []string{"db/"}, ResetDB: []string{"bin/rails db:schema:load"},
			ResetDBOnSchemaChange: &off}, doctorPass, "on release only", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := *d.Config
			cfg.Pools = []config.Pool{tc.pool}
			d := d
			d.Config = &cfg
			c, ok := doctorByName(doctorRun(context.Background(), d))["schema talkable/talkable"]
			if !ok || c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) || !strings.Contains(c.Fix, tc.fixMention) {
				t.Fatalf("schema check = %+v (found %v), want %s with %q, fix naming %q", c, ok, tc.status, tc.detail, tc.fixMention)
			}
		})
	}
	cfg := *d.Config
	cfg.Pools = []config.Pool{{Repo: "talkable/talkable", ResetDB: []string{"bin/rails db:schema:load"}}}
	d.Config = &cfg
	if c, ok := doctorByName(doctorRun(context.Background(), d))["schema talkable/talkable"]; ok {
		t.Fatalf("a pool without schema_paths got a schema check: %+v", c)
	}
}

// The learn editor runs the checkout's go offline: a go that the checkout
// pins and this machine lacks makes the row say so, and mise installs
// nothing.
func TestDoctorRunsTheCheckoutsGoOffline(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	home := d.Layout.Home
	if err := os.MkdirAll(filepath.Join(home, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	fake := d.Run.(*execx.Fake)
	prefix := []string{"mise", "-C", home, "exec", "--", "go", "version"}
	fake.Rules = append([]execx.Rule{{Prefix: prefix, Err: &execx.ExitError{Code: 1, Stderr: "mise ERROR offline mode is enabled"}}}, fake.Rules...)
	c := doctorByName(doctorLearnEditor(t.Context(), d))["learn editor"]
	if !strings.Contains(c.Detail, "go does not run") || !strings.Contains(c.Detail, "offline mode is enabled") {
		t.Errorf("learn editor = %+v, want the go that does not run", c)
	}
	calls := fake.CallsWithPrefix(prefix...)
	if len(calls) != 1 || calls[0].Env["MISE_OFFLINE"] != "1" {
		t.Errorf("the learn editor ran %v, want one `mise exec -- go version` with MISE_OFFLINE=1", calls)
	}
}

// The learn editor check says why the skill editor is off: [learn] editor
// itself, no checkout of magnum (an installed binary), or go that does not
// run in the checkout's mise environment, where the format gate runs it; it
// fails only when [learn] editor is on and the editor cannot run.
func TestDoctorSaysWhyTheEditorIsOff(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	home := d.Layout.Home
	fake := d.Run.(*execx.Fake)
	goVersion := execx.Rule{Prefix: []string{"mise", "-C", home, "exec", "--", "go", "version"},
		Result: execx.Result{Stdout: []byte("go version go1.27.0 darwin/arm64\n")}}
	fake.Rules = append([]execx.Rule{goVersion}, fake.Rules...)
	check := func(on bool) doctorCheck {
		t.Helper()
		cfg := *d.Config
		cfg.Learn.Editor = on
		d := d
		d.Config = &cfg
		c, ok := doctorByName(doctorRun(context.Background(), d))["learn editor"]
		if !ok {
			t.Fatal("no learn editor check")
		}
		return c
	}
	if c := check(false); c.Status != doctorSkip || !strings.Contains(c.Detail, "[learn] editor = false") || !strings.Contains(c.Detail, "not a git checkout") {
		t.Fatalf("off, no checkout = %+v", c)
	}
	if c := check(true); c.Status != doctorFail || !strings.Contains(c.Detail, "not a git checkout") || !strings.Contains(c.Fix, "[learn] editor = false") {
		t.Fatalf("on, no checkout = %+v", c)
	}
	if err := os.MkdirAll(filepath.Join(home, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if c := check(true); c.Status != doctorPass || !strings.Contains(c.Detail, "go1.27.0") || !strings.Contains(c.Detail, "once a day") {
		t.Fatalf("on, checkout and go = %+v", c)
	}
	if c := check(false); c.Status != doctorSkip || !strings.Contains(c.Detail, "--propose") {
		t.Fatalf("off, checkout and go = %+v", c)
	}
	fake.Rules[0] = execx.Rule{Prefix: goVersion.Prefix, Err: &execx.ExitError{Code: 127, Stderr: "mise ERROR go not found"}}
	if c := check(true); c.Status != doctorFail || !strings.Contains(c.Detail, "go does not run") || !strings.Contains(c.Detail, "go not found") ||
		!strings.Contains(c.Fix, "mise") {
		t.Fatalf("on, no go = %+v", c)
	}
}

// doctorWithFixSkill is d with the fix skill in the checkout and the login
// check of the operator's gh identity (zhuravel, the watches' poll identity,
// which the built-in claude-fix acts as) set to check ("" = never run).
func doctorWithFixSkill(t *testing.T, d doctorDeps, check string) doctorDeps {
	t.Helper()
	cfg := *d.Config
	cfg.Watches = slices.Clone(cfg.Watches)
	cfg.Identities = slices.Clone(cfg.Identities)
	d.Config = &cfg
	fix, ok := cfg.FixRoleFor(&cfg.Watches[0])
	if !ok {
		t.Fatal("no fix role")
	}
	skill := config.RoleSkillPath(fix, d.Layout)
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte("skill"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if check == "" {
		if err := d.Store.DeleteKV(ctx, store.KVIdentityCheck("zhuravel")); err != nil {
			t.Fatal(err)
		}
	} else if err := d.Store.SetKV(ctx, store.KVIdentityCheck("zhuravel"), check); err != nil {
		t.Fatal(err)
	}
	return d
}

// withFixRoleIdentity is d with the claude-fix role naming identity id.
func withFixRoleIdentity(d doctorDeps, id string) doctorDeps {
	cfg := *d.Config
	cfg.Roles = cfg.AllRoles()
	for i := range cfg.Roles {
		if cfg.Roles[i].Fix {
			cfg.Roles[i].Identity = id
		}
	}
	d.Config = &cfg
	return d
}

// The fix role line says whether the fix job can run: the role's skill and
// prompt resolve (a checkout's file, else the binary's own copy), and the
// identity it acts as (each watch's poll identity unless the role names one)
// is a gh identity whose login check passes; a role that acts as two
// identities gets a line for each. A configuration that does not use the fix
// job (no fix role, or an identity it never declared, with no autofix to
// start the job by itself) gets a SKIP, not a failure; a watch whose autofix
// = "own" names a fix role that does not resolve fails.
func TestDoctorChecksTheFixRole(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	fixChecks := func(d doctorDeps) []doctorCheck {
		t.Helper()
		var found []doctorCheck
		for _, c := range doctorRun(context.Background(), d) {
			if c.Name == "fix role" {
				found = append(found, c)
			}
		}
		return found
	}
	fixCheck := func(d doctorDeps) doctorCheck {
		t.Helper()
		found := fixChecks(d)
		if len(found) != 1 {
			t.Fatalf("%d fix role checks: %+v", len(found), found)
		}
		return found[0]
	}
	own := func(d doctorDeps) doctorDeps {
		cfg := *d.Config
		cfg.Watches = slices.Clone(cfg.Watches)
		for i := range cfg.Watches {
			cfg.Watches[i].Autofix = config.AutofixOwn
		}
		d.Config = &cfg
		return d
	}

	// The built-in claude-fix acts as the watches' poll identity, zhuravel,
	// whose login check passed: with the skill in the checkout the job can run.
	ok := doctorWithFixSkill(t, d, "pass")
	c := fixCheck(ok)
	fix, _ := ok.Config.FixRoleFor(&ok.Config.Watches[0])
	if c.Status != doctorPass || !strings.Contains(c.Detail, "fix role claude-fix") || !strings.Contains(c.Detail, inspTilde(config.RoleSkillPath(fix, ok.Layout))) ||
		!strings.Contains(c.Detail, "identity zhuravel (gh, zhuravel): last check passed") {
		t.Fatalf("healthy = %+v", c)
	}

	// A role naming an identity the configuration never declared is skipped;
	// with autofix = "own" the job would start by itself and cannot: that fails.
	ghost := withFixRoleIdentity(ok, "me")
	if c := fixCheck(ghost); c.Status != doctorSkip || !strings.Contains(c.Detail, `fix role claude-fix: identity "me" is not declared`) ||
		!strings.Contains(c.Detail, "`magnum fix` is refused") {
		t.Fatalf("undeclared identity = %+v", c)
	}
	if c := fixCheck(own(ghost)); c.Status != doctorFail || !strings.Contains(c.Detail, `identity "me" is not declared`) || !strings.Contains(c.Fix, `a gh [[identity]] named "me"`) {
		t.Fatalf("undeclared identity under autofix = %+v", c)
	}

	// A watch that polls as another gh identity gives the role a second line.
	two := doctorWithFixSkill(t, d, "pass")
	two.Config.Identities = append(two.Config.Identities, config.Identity{Name: "me", Kind: "gh", Login: "zhuravel", NoFindingsEvent: "APPROVE"})
	two.Config.Watches[1].PollIdentity = "me"
	if got := fixChecks(two); len(got) != 2 || !strings.Contains(got[0].Detail, "identity zhuravel") || !strings.Contains(got[1].Detail, "identity me") {
		t.Fatalf("two identities = %+v", got)
	}

	// A checkout without the skill file fails, as a missing judge skill does.
	missing := doctorWithFixSkill(t, d, "pass")
	if err := os.Remove(config.RoleSkillPath(fix, missing.Layout)); err != nil {
		t.Fatal(err)
	}
	if c := fixCheck(missing); c.Status != doctorFail || !strings.Contains(c.Detail, "fix skill missing at") || !strings.Contains(c.Fix, "skills/magnum-fix/SKILL.md") {
		t.Fatalf("missing skill = %+v", c)
	}

	// An installed binary has no checkout: the skill is its own copy.
	bare := doctorWithFixSkill(t, d, "pass")
	bare.Layout = paths.Layout{}
	bcfg := *bare.Config
	bcfg.Roles = bcfg.AllRoles()
	for i := range bcfg.Roles {
		if bcfg.Roles[i].Fix {
			bcfg.Roles[i].Skill = ""
		}
	}
	bare.Config = &bcfg
	if c := fixCheck(bare); c.Status != doctorPass || !strings.Contains(c.Detail, "skill is the binary's own copy") {
		t.Fatalf("no checkout = %+v", c)
	}

	// The identity must be a gh identity: a watch polling as the App gives the
	// role the App, which the job refuses. Polling as an App is a valid config,
	// so that is a SKIP, and a FAIL only where autofix = "own" would start the
	// job by itself.
	app := doctorWithFixSkill(t, d, "pass")
	app.Config.Watches = app.Config.Watches[:1]
	app.Config.Watches[0].PollIdentity = "talkable-app"
	if c := fixCheck(app); c.Status != doctorSkip || !strings.Contains(c.Detail, "`magnum fix` refuses: watch talkable polls as an App") {
		t.Fatalf("app identity, autofix never = %+v", c)
	}
	if c := fixCheck(own(app)); c.Status != doctorFail || !strings.Contains(c.Detail, "identity talkable-app is an app identity") || !strings.Contains(c.Fix, "poll_identity") {
		t.Fatalf("app identity under autofix = %+v", c)
	}

	// Its login check: failed fails with the error, never run warns.
	failed := doctorWithFixSkill(t, d, "fail")
	if err := failed.Store.SetKV(context.Background(), store.KVIdentityError("zhuravel"), "gh: bad credentials"); err != nil {
		t.Fatal(err)
	}
	if c := fixCheck(failed); c.Status != doctorFail || !strings.Contains(c.Detail, "last check failed: gh: bad credentials") || !strings.Contains(c.Fix, "magnum identities check --name zhuravel") {
		t.Fatalf("failed login = %+v", c)
	}
	if c := fixCheck(doctorWithFixSkill(t, d, "")); c.Status != doctorWarn || !strings.Contains(c.Detail, "never checked") || !strings.Contains(c.Fix, "magnum identities check --name zhuravel") {
		t.Fatalf("unchecked login = %+v", c)
	}

	// The pipeline resolves no fix role: nothing to check, with autofix too,
	// since fix_role = "" switches the job off on purpose.
	none := doctorWithFixSkill(t, d, "pass")
	none.Config.Pipeline.FixRole = ""
	for _, dd := range []doctorDeps{none, own(none)} {
		if c := fixCheck(dd); c.Status != doctorSkip || !strings.Contains(c.Detail, "no fix role") {
			t.Fatalf("no fix role = %+v", c)
		}
	}
	// A fix_role that names no declared fix role (a [[role]] list of one's own
	// leaves claude-fix out) is skipped, and fails where autofix = "own" would
	// start the job by itself.
	gone := doctorWithFixSkill(t, d, "pass")
	gone.Config.Roles = slices.DeleteFunc(gone.Config.AllRoles(), func(r config.Role) bool { return r.Fix })
	if c := fixCheck(gone); c.Status != doctorSkip || !strings.Contains(c.Detail, `fix_role "claude-fix" names no declared fix role`) ||
		strings.Contains(c.Detail, "names none") {
		t.Fatalf("a fix role left out, autofix never = %+v", c)
	}
	gone = own(gone)
	gone.Config.Watches = gone.Config.Watches[:1]
	if c := fixCheck(gone); c.Status != doctorFail || !strings.Contains(c.Detail, `watch talkable: autofix = "own" but fix_role "claude-fix" names no declared fix role`) ||
		!strings.Contains(c.Fix, "fix = true") {
		t.Fatalf("a fix role left out under autofix = %+v", c)
	}
}

// autofix = "open" starts the fix job by itself as "own" does, so the
// doctor checks its fix job the same way: a fix_role that names no declared
// fix role, or an App the fix role would act as, fails.
func TestDoctorChecksTheFixJobUnderAutofixOpen(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	fixCheck := func(d doctorDeps) doctorCheck {
		t.Helper()
		var found []doctorCheck
		for _, c := range doctorRun(context.Background(), d) {
			if c.Name == "fix role" {
				found = append(found, c)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%d fix role checks: %+v", len(found), found)
		}
		return found[0]
	}
	open := func(d doctorDeps) doctorDeps {
		cfg := *d.Config
		cfg.Watches = slices.Clone(cfg.Watches[:1])
		cfg.Watches[0].Autofix = config.AutofixOpen
		d.Config = &cfg
		return d
	}
	gone := doctorWithFixSkill(t, d, "pass")
	gone.Config.Roles = slices.DeleteFunc(gone.Config.AllRoles(), func(r config.Role) bool { return r.Fix })
	if c := fixCheck(open(gone)); c.Status != doctorFail || !strings.Contains(c.Detail, `watch talkable: autofix = "open" but fix_role "claude-fix" names no declared fix role`) {
		t.Fatalf("a fix role left out under autofix open = %+v", c)
	}
	app := doctorWithFixSkill(t, d, "pass")
	app.Config.Watches = app.Config.Watches[:1]
	app.Config.Watches[0].PollIdentity = "talkable-app"
	if c := fixCheck(open(app)); c.Status != doctorFail || !strings.Contains(c.Detail, "identity talkable-app is an app identity") {
		t.Fatalf("app identity under autofix open = %+v", c)
	}
}

// A fixer App of its own (a watch's fix_identity, no watch reviewing, polling
// or approving as it) is an identity the fix job runs as: the doctor checks
// it as it checks a gh fixer, by its last identity check, and never says an
// App cannot fix.
func TestDoctorAcceptsADedicatedFixerApp(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	app := doctorWithFixSkill(t, d, "pass")
	app.Config.Identities = append(app.Config.Identities, config.Identity{Name: "fixer-app", Kind: "app", Login: "fixer-app[bot]",
		AppID: 7, ClientID: "Iv-fix", InstallationID: 8, PrivateKeyEnv: "FIX_KEY", TokenRepositories: []string{"talkable"},
		TokenPermissions: map[string]string{"contents": "write", "pull_requests": "write"}, UserID: 4242})
	app.Config.Watches = app.Config.Watches[:1]
	app.Config.Watches[0].FixIdentity = "fixer-app"
	app.Config.Watches[0].Autofix = config.AutofixOpen
	if err := app.Store.SetKV(context.Background(), store.KVIdentityCheck("fixer-app"), "pass"); err != nil {
		t.Fatal(err)
	}
	var found []doctorCheck
	for _, c := range doctorRun(context.Background(), app) {
		if c.Name == "fix role" {
			found = append(found, c)
		}
	}
	if len(found) != 1 || found[0].Status != doctorPass || !strings.Contains(found[0].Detail, "identity fixer-app (app, fixer-app[bot]): last check passed") {
		t.Fatalf("fix role checks = %+v, want one pass for the fixer App", found)
	}
}

// The whiteboard line says whether the whiteboard job can run: skipped, with
// nothing run, while no watch has whiteboards on; with them on, the
// `whiteboard` CLI must be on PATH (a failure: the job cannot run at all)
// and a Whiteboard server must answer (a warning: the daemon skips
// whiteboards until one runs); both pass with the CLI's version.
func TestDoctorChecksWhiteboard(t *testing.T) {
	_, d, _, _ := doctorFixture(t)
	check := func(d doctorDeps) doctorCheck {
		t.Helper()
		var found []doctorCheck
		for _, c := range doctorRun(context.Background(), d) {
			if c.Name == "whiteboard" {
				found = append(found, c)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%d whiteboard checks: %+v", len(found), found)
		}
		return found[0]
	}
	fake := d.Run.(*execx.Fake)
	base := fake.Rules

	// Off by default: nothing is run.
	if c := check(d); c.Status != doctorSkip || !strings.Contains(c.Detail, "whiteboards are off") {
		t.Fatalf("off = %+v", c)
	}
	if n := len(fake.CallsWithPrefix("whiteboard")); n != 0 {
		t.Errorf("the whiteboard CLI was run %d times with whiteboards off", n)
	}

	// On through [pipeline], or through one watch's override.
	on := d
	cfg := *d.Config
	cfg.Pipeline.Whiteboard = true
	on.Config = &cfg
	if c := check(on); c.Status != doctorPass || !strings.Contains(c.Detail, "whiteboard 0.2.4 is on PATH") || !strings.Contains(c.Detail, "Whiteboard runs") ||
		!strings.Contains(c.Detail, "watches talkable, zhuravel") {
		t.Fatalf("on = %+v", c)
	}
	one := d
	wcfg := *d.Config
	wcfg.Watches = slices.Clone(wcfg.Watches)
	yes := true
	wcfg.Watches[0].Whiteboard = &yes
	one.Config = &wcfg
	if c := check(one); c.Status != doctorPass || !strings.Contains(c.Detail, "watch talkable") || strings.Contains(c.Detail, "zhuravel") {
		t.Fatalf("one watch = %+v", c)
	}

	// The CLI is not on PATH: the server is not asked.
	fake.Rules = append([]execx.Rule{{Prefix: []string{"whiteboard", "version"}, Err: errors.New(`exec: "whiteboard": executable file not found in $PATH`)}}, base...)
	before := len(fake.CallsWithPrefix("whiteboard", "api"))
	if c := check(on); c.Status != doctorFail || !strings.Contains(c.Detail, "`whiteboard` is not on PATH") || !strings.Contains(c.Detail, "not found in $PATH") ||
		!strings.Contains(c.Fix, "install dev.fast Whiteboard and put its `whiteboard` CLI on PATH") {
		t.Fatalf("missing CLI = %+v", c)
	}
	if n := len(fake.CallsWithPrefix("whiteboard", "api")); n != before {
		t.Errorf("the server was asked %d times without the CLI", n-before)
	}

	// The CLI answers but no server runs: a warning, the job skips whiteboards.
	fake.Rules = append([]execx.Rule{{Prefix: []string{"whiteboard", "api", "whiteboard_status"}, Result: execx.Result{Code: 1, Stderr: []byte("error: no Whiteboard server is running\n")}}}, base...)
	if c := check(on); c.Status != doctorWarn ||
		!strings.Contains(c.Detail, "Whiteboard is not running: the job skips whiteboards until Whiteboard Desktop or `whiteboard server start` runs") ||
		!strings.Contains(c.Detail, "whiteboard 0.2.4") || !strings.Contains(c.Fix, "whiteboard server start") {
		t.Fatalf("down = %+v", c)
	}

	// A version the CLI does not report as JSON still passes, unnamed.
	fake.Rules = append([]execx.Rule{{Prefix: []string{"whiteboard", "version"}, Result: execx.Result{Stdout: []byte("whiteboard dev\n")}}}, base...)
	if c := check(on); c.Status != doctorPass || !strings.Contains(c.Detail, "whiteboard is on PATH and Whiteboard runs") {
		t.Fatalf("unparsed version = %+v", c)
	}
}
