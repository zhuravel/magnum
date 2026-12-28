package cli

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
)

// rolesTestConfig adds a pipeline to inspTestConfig: the judge and
// claude-review inherited from the built-ins, an on-request droid role with
// an alias, a prompt override in prompts_dir and a watch running two roles.
const rolesTestConfig = `
[pipeline]
prompts_dir = "HOME/prompts"

[[role]]
name = "codex-judge"

[[role]]
name = "claude-review"

[[role]]
name = "droid-lint"
kind = "droid"
runs = "manual"
prompt = "claude-review.md"
aliases = ["lint"]

[kinds.claude]
on_permission_prompt = "wait"

[[watch]]
owner = "example"
include = ["*"]
identity = "zhuravel"
poll_identity = "zhuravel"
clone_root = "HOME"
roles = ["judge", "lint"]
`

// newRolesFixture is an inspect fixture whose config declares rolesTestConfig.
func newRolesFixture(t *testing.T) *inspFixture {
	t.Helper()
	f := newInspFixture(t)
	path := filepath.Join(f.Home, "config.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(b) + strings.ReplaceAll(rolesTestConfig, "HOME", f.Home)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.Home, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.Home, "prompts", "claude-review.md"), []byte("Review {{.URL}}.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// rolesGroups splits `magnum roles` output into its header lines and the
// role names under each.
func rolesGroups(out string) map[string][]string {
	groups := map[string][]string{}
	head := ""
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case line == "" || strings.HasPrefix(line, "prompts_dir:"):
		case !strings.HasPrefix(line, "  "):
			head = line
			groups[head] = []string{}
		case strings.HasPrefix(line, "  NAME"), strings.Contains(line, " runs: "), strings.HasPrefix(line, "  fallback judge: "):
		default:
			groups[head] = append(groups[head], strings.Fields(line)[0])
		}
	}
	return groups
}

func TestRolesPrintsTheEffectiveRolesPerWatch(t *testing.T) {
	f := newRolesFixture(t)
	if code := f.run("roles"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	out := f.Out.String()
	actContains(t, out, "prompts_dir: "+f.Home+"/prompts; spend: medium\n",
		"NAME           KIND    RUNS    MODEL  EFFORT  SESSION   CAPTURE  OUTPUT            PROMPT",
		"claude-review.md (prompts_dir)", "judge-initial.md (embedded)")
	groups := rolesGroups(out)
	want := map[string][]string{
		"watch talkable/talkable, posts as talkable-app, every role": {"codex-judge", "claude-review", "droid-lint"},
		"watch zhuravel/*, posts as zhuravel, every role":            {"codex-judge", "claude-review", "droid-lint"},
		"watch example/*, posts as zhuravel, roles judge, lint":      {"codex-judge", "droid-lint"},
	}
	for head, names := range want {
		if got, ok := groups[head]; !ok || !slices.Equal(got, names) {
			t.Errorf("group %q = %v (present %v), want %v\n%s", head, got, ok, names, out)
		}
	}
	var lint string
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "droid-lint") {
			lint = strings.Join(strings.Fields(line), " ")
			break
		}
	}
	if want := "droid-lint droid manual - - - file droid-lint.md claude-review.md (prompts_dir) - - lint"; lint != want {
		t.Errorf("droid-lint row = %q, want %q", lint, want)
	}

	if code := f.run("roles", "--repo", "example/site"); code != 0 {
		t.Fatalf("--repo exit %d: %s", code, f.Err.String())
	}
	g := rolesGroups(f.Out.String())
	if names := g["example/site: watch example/*, posts as zhuravel, roles judge, lint"]; !slices.Equal(names, []string{"codex-judge", "droid-lint"}) {
		t.Errorf("--repo example/site groups = %v", g)
	}
	if code := f.run("roles", "--repo", "nobody/x"); code != 0 || !strings.Contains(f.Out.String(), "nobody/x: no [[watch]] covers it") {
		t.Errorf("--repo nobody/x: exit %d\n%s", code, f.Out.String())
	}
	if code := f.run("roles", "--repo", "talkable"); code != 0 || !strings.Contains(f.Out.String(), "talkable/talkable: watch talkable/talkable") {
		t.Errorf("--repo talkable (default owner): exit %d\n%s", code, f.Out.String())
	}
	if code := f.run("roles", "--repo", "a/b/c"); code != 2 {
		t.Errorf("--repo a/b/c: exit %d", code)
	}
	if code := f.run("roles", "extra"); code != 2 {
		t.Errorf("extra argument: exit %d", code)
	}
}

// Each watch's roles end with the fallback judge as it resolves: the
// built-in claude-judge for a watch whose judge is codex-judge, none under
// a base config whose own [[role]] list has no claude-judge (the built-in
// default is off there, with no error); --json carries it per group.
func TestRolesNamesTheFallbackJudgeThatResolves(t *testing.T) {
	type group struct {
		Watch         string `json:"watch"`
		JudgeFallback string `json:"judge_fallback"`
	}
	for _, c := range []struct {
		name string
		f    func(*testing.T) *inspFixture
		want string
		line string
	}{
		{"built-in roles", newInspFixture, "claude-judge", "  fallback judge: claude-judge (takes over a PR the judge's kind refuses)\n"},
		{"a base without claude-judge", newRolesFixture, "", "  fallback judge: none (a PR the judge's kind refuses is never reviewed again)\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := c.f(t)
			if code := f.run("roles"); code != 0 {
				t.Fatalf("exit %d: %s", code, f.Err.String())
			}
			out := f.Out.String()
			if n := strings.Count(out, c.line); n == 0 || n != strings.Count(out, "\nwatch ") {
				t.Errorf("%q appears %d times, want once per watch:\n%s", c.line, n, out)
			}
			if code := f.run("roles", "--json"); code != 0 {
				t.Fatalf("--json exit %d: %s", code, f.Err.String())
			}
			var groups []group
			if err := json.Unmarshal(f.Out.Bytes(), &groups); err != nil {
				t.Fatal(err)
			}
			if len(groups) == 0 {
				t.Fatal("no groups")
			}
			for _, g := range groups {
				if g.JudgeFallback != c.want {
					t.Errorf("watch %s: judge_fallback = %q, want %q", g.Watch, g.JudgeFallback, c.want)
				}
			}
		})
	}
}

// The header names the [pipeline] spend profile once, and the EFFORT column
// shows what it makes of the built-in roles' efforts; a role that is not
// built in and sets none still shows none.
func TestRolesPrintsTheSpendProfile(t *testing.T) {
	f := newRolesFixture(t)
	path := filepath.Join(f.Home, "config.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(b), "[pipeline]\n", "[pipeline]\nspend = \"high\"\n", 1)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := f.run("roles", "--repo", "talkable/talkable"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	out := f.Out.String()
	if n := strings.Count(out, "spend: "); n != 1 {
		t.Errorf("spend named %d times, want once:\n%s", n, out)
	}
	actContains(t, out, "prompts_dir: "+f.Home+"/prompts; spend: high\n")
	rows := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if fs := strings.Fields(line); len(fs) > 0 {
			rows[fs[0]] = strings.Join(fs, " ")
		}
	}
	for role, want := range map[string]string{
		"codex-judge":   "codex-judge codex always - xhigh 6 rounds",
		"claude-review": "claude-review claude always opus xhigh -",
		"droid-lint":    "droid-lint droid manual - - -",
	} {
		if !strings.HasPrefix(rows[role], want) {
			t.Errorf("%s row = %q, want it to start %q", role, rows[role], want)
		}
	}
}

// The header adds the kinds whose own spend level ([kinds.<name>] spend)
// differs from [pipeline] spend, in kind name order; a kind that names the
// same level is left out, and the EFFORT column shows the kind's level.
func TestRolesNamesTheKindsWithTheirOwnSpendLevel(t *testing.T) {
	fixture := func(kinds string) *inspFixture {
		f := newRolesFixture(t)
		path := filepath.Join(f.Home, "config.toml")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		cfg := strings.Replace(string(b), "[pipeline]\n", "[pipeline]\nspend = \"high\"\n", 1)
		cfg = strings.Replace(cfg, "[kinds.claude]\n", "[kinds.claude]\nspend = \"high\"\n", 1)
		if err := os.WriteFile(path, []byte(cfg+kinds), 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := fixture("\n[kinds.codex]\nspend = \"low\"\n")
	if code := f.run("roles", "--repo", "talkable/talkable"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	out := f.Out.String()
	actContains(t, out, "prompts_dir: "+f.Home+"/prompts; spend: high (codex: low)\n")
	rows := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if fs := strings.Fields(line); len(fs) > 0 {
			rows[fs[0]] = strings.Join(fs, " ")
		}
	}
	for role, want := range map[string]string{
		"codex-judge":   "codex-judge codex always - high 6 rounds",
		"claude-review": "claude-review claude always opus xhigh -",
	} {
		if !strings.HasPrefix(rows[role], want) {
			t.Errorf("%s row = %q, want it to start %q", role, rows[role], want)
		}
	}

	f = fixture("\n[kinds.droid]\nspend = \"medium\"\n\n[kinds.codex]\nspend = \"low\"\n")
	if code := f.run("roles"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	actContains(t, f.Out.String(), "; spend: high (codex: low, droid: medium)\n")
}

// The rounds one session of a role serves (max_session_rounds) are shown
// with the other role keys: the built-in judge's 6, "-" for no limit and for
// a shell role, which keeps no session; --json keys it like config.toml.
func TestRolesPrintsMaxSessionRounds(t *testing.T) {
	f := newRolesFixture(t)
	if code := f.run("roles", "--repo", "talkable/talkable"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	out := f.Out.String()
	actContains(t, out, "EFFORT  SESSION   CAPTURE")
	rows := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if fs := strings.Fields(line); len(fs) > 0 {
			rows[fs[0]] = strings.Join(fs, " ")
		}
	}
	for role, want := range map[string]string{
		"codex-judge":   "codex-judge codex always - xhigh 6 rounds file codex-judge.json",
		"claude-review": "claude-review claude always opus high - file claude-review.md",
		"droid-lint":    "droid-lint droid manual - - - file droid-lint.md",
	} {
		if !strings.HasPrefix(rows[role], want) {
			t.Errorf("%s row = %q, want it to start %q", role, rows[role], want)
		}
	}

	if code := f.run("roles", "--repo", "example/site", "--json"); code != 0 {
		t.Fatalf("--json exit %d: %s", code, f.Err.String())
	}
	var got []struct {
		Roles []map[string]any `json:"roles"`
	}
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	if len(got) != 1 || len(got[0].Roles) != 2 || got[0].Roles[0]["max_session_rounds"] != float64(6) {
		t.Fatalf("roles = %+v, want the judge's max_session_rounds 6", got)
	}
}

func TestRolesJSONIsKeyedLikeConfig(t *testing.T) {
	f := newRolesFixture(t)
	if code := f.run("roles", "--repo", "example/site", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	var got []struct {
		Watch string           `json:"watch"`
		Repo  string           `json:"repo"`
		Roles []map[string]any `json:"roles"`
	}
	if err := json.Unmarshal(f.Out.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	if len(got) != 1 || got[0].Watch != "example" || got[0].Repo != "example/site" || len(got[0].Roles) != 2 {
		t.Fatalf("groups = %+v", got)
	}
	judge, lint := got[0].Roles[0], got[0].Roles[1]
	if judge["name"] != "codex-judge" || judge["judge"] != true || judge["timeout"] != "1h30m0s" || judge["prompt_source"] != "embedded" {
		t.Errorf("judge = %v", judge)
	}
	if lint["name"] != "droid-lint" || lint["runs"] != "manual" || lint["prompt_source"] != "prompts_dir" ||
		!slices.Equal(anyStrings(lint["aliases"]), []string{"lint"}) {
		t.Errorf("droid-lint = %v", lint)
	}
	if !strings.Contains(f.Out.String(), `"name": "codex-judge",`+"\n"+`        "kind": "codex"`) {
		t.Errorf("keys not in config order:\n%s", f.Out.String())
	}
}

func anyStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestRolesKinds(t *testing.T) {
	f := newRolesFixture(t)
	if code := f.run("roles", "--kinds"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	out := f.Out.String()
	actContains(t, out, "codex (used by codex-judge)\n", "claude (used by claude-review)\n", "droid (used by droid-lint)\n",
		"omp (no role uses it)\n", "codex login status (logged in: text:Logged in; fix: codex login)", "--resume {session}",
		"-c model_reasoning_effort={effort}", "codex -c model_reasoning_effort=xhigh", "claude --name {title}",
		"-c agents.max_concurrent_threads_per_session={subagents} (none: -c agents.enabled=false)",
		"mcp:", "-c features.apps=false -c skills.include_instructions=false (once, whatever the servers' names); -c mcp_servers.{server}.enabled=false per MCP server of the Codex config (allowed: -)",
		"--strict-mcp-config (none of your MCP servers load)",
		"project:", "-c projects={projects} when the PR changes .codex/, AGENTS.md or AGENTS.override.md (the checkout untrusted for the session); "+
			"-c project_doc_max_bytes=0 instead when it changes only AGENTS.md or AGENTS.override.md (no AGENTS.md of the checkout); else its MCP servers: off "+
			`(first -c mcp_servers.{server}.url="https://mcp.invalid" for a url server and -c mcp_servers.{server}.command="true" for a command server that your config does not declare)`,
		"--setting-sources user when the PR changes .mcp.json, or a .claude/, CLAUDE.md, CLAUDE.local.md or AGENTS.md in any directory "+
			"(the session loads your user settings only)\n",
		"no daemon:", "--no-daemon (every launch and resume, a wrapper's too, when the CLI's help lists --no-daemon; `magnum doctor` says whether yours does)\n")
	if !regexp.MustCompile(`(?m)^  starts codex-judge: +codex .* --no-daemon( |$)`).MatchString(out) {
		t.Errorf("the codex judge's line lacks --no-daemon:\n%s", out)
	}
	if regexp.MustCompile(`(?m)^  starts claude-review: .*--no-daemon`).MatchString(out) {
		t.Errorf("the claude line carries --no-daemon:\n%s", out)
	}
	if i, j := strings.Index(out, "droid (used by"), strings.Index(out, "omp (no role"); i < 0 || j < i {
		t.Errorf("kinds the roles use come first:\n%s", out)
	}
	// Each kind says what magnum does at a permission prompt.
	permission := map[string]string{}
	for section := range strings.SplitSeq(out, "\n\n") {
		kind, _, _ := strings.Cut(section, " ")
		for line := range strings.SplitSeq(section, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "permission prompts:"); ok {
				permission[kind] = strings.TrimSpace(v)
			}
		}
	}
	if want := map[string]string{"codex": "deny", "claude": "wait", "droid": "deny", "omp": "deny"}; !maps.Equal(permission, want) {
		t.Errorf("permission prompts = %v, want %v\n%s", permission, want, out)
	}
	if code := f.run("roles", "--kinds", "--json"); code != 0 {
		t.Fatalf("--json exit %d: %s", code, f.Err.String())
	}
	var kinds []struct {
		Name   string         `json:"name"`
		UsedBy []string       `json:"used_by"`
		Spec   map[string]any `json:"spec"`
	}
	if err := json.Unmarshal(f.Out.Bytes(), &kinds); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	if len(kinds) != 4 || kinds[0].Name != "codex" || kinds[0].Spec["login_check"] != "codex login status" ||
		kinds[1].Spec["on_permission_prompt"] != "wait" ||
		!slices.Equal(kinds[2].UsedBy, []string{"droid-lint"}) || kinds[3].Name != "omp" || len(kinds[3].UsedBy) != 0 {
		t.Errorf("kinds = %+v", kinds)
	}
	if code := f.run("roles", "--kinds", "--repo", "talkable/talkable"); code != 2 {
		t.Errorf("--kinds with --repo: exit %d", code)
	}
}

func TestRoleCompletionListsConfiguredRoles(t *testing.T) {
	f := newRolesFixture(t)
	names := func(args ...string) string {
		var out []string
		for _, c := range complete(t, f.Ctx, args...) {
			name, _, _ := strings.Cut(c, "\t")
			out = append(out, name)
		}
		return strings.Join(out, ",")
	}
	if got := names("open", "5", "--role", ""); got != "codex-judge,claude-review,droid-lint,judge,claude,lint" {
		t.Errorf("open --role = %s", got)
	}
	if got := names("review", "5", "--role", ""); got != "droid-lint,codex-judge,claude-review" {
		t.Errorf("review --role = %s", got)
	}
	if got := names("resume", "--tool", ""); got != "codex,claude,droid,omp,all" {
		t.Errorf("resume --tool = %s", got)
	}
	if got := strings.Join(complete(t, f.Ctx, "watch", "5", "--role", ""), "\n"); !strings.Contains(got, "droid-lint\tdroid session, runs manual") ||
		!strings.Contains(got, "lint\talias of droid-lint") || !strings.Contains(got, "codex-judge\tcodex session, the judge that posts the review") {
		t.Errorf("descriptions:\n%s", got)
	}
}

func TestReviewRoleRequestsOnDemandRoles(t *testing.T) {
	h := newActHarness(t)
	h.pid = 4242 // a daemon runs: reviews and verdicts are queued only then
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	if code := h.cmd("review", "5", "--role", "simplify", "--role", "claude-simplify", "--role", "CLAUDE"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	reqs := h.requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %+v", reqs)
	}
	if p := actDecode[engine.ReviewPayload](t, reqs[0].Payload); !slices.Equal(p.Roles, []string{"claude-simplify", "claude-review"}) || p.Simplify {
		t.Fatalf("payload = %+v", p)
	}

	// --simplify stays the old flag.
	h.out.Reset()
	if code := h.cmd("review", "5", "--simplify", "--dry-run"); code != 0 {
		t.Fatalf("--simplify exit %d: %s", code, h.errb.String())
	}
	actContains(t, h.out.String(), `"simplify":true`)
	if strings.Contains(h.out.String(), `"roles"`) {
		t.Errorf("--simplify sent roles: %s", h.out.String())
	}

	cases := []struct {
		setup func(cfg *config.Config)
		args  []string
		code  int
		want  string
	}{
		{nil, []string{"5", "--role", "nope"}, 2, `unknown role "nope": use codex-judge, claude-review, codex-review or claude-simplify (aliases judge, claude, codex, codex_review, simplify)`},
		{nil, []string{"5", "--role", ""}, 2, "--role needs a role name"},
		{func(cfg *config.Config) { cfg.Watches[0].Roles = []string{"codex-judge", "claude-review"} },
			[]string{"5", "--role", "simplify"}, 1, `talkable/talkable does not run role "simplify": use codex-judge or claude-review (aliases judge, claude)`},
		{func(cfg *config.Config) {
			cfg.Watches[0].Roles = nil
			cfg.Roles[3].Runs = config.RunsNever
		}, []string{"5", "--role", "simplify"}, 1, `role claude-simplify is disabled (runs = "never" in config.toml)`},
	}
	for _, tc := range cases {
		if tc.setup != nil {
			tc.setup(h.d.Cfg)
		}
		h.errb.Reset()
		if code := h.cmd("review", tc.args...); code != tc.code || !strings.Contains(h.errb.String(), tc.want) {
			t.Errorf("review %v: exit %d, stderr %q; want %d and %q", tc.args, code, h.errb.String(), tc.code, tc.want)
		}
	}
	if n := len(h.requests()); n != 1 {
		t.Errorf("refused --role requests were queued: %d requests", n)
	}
}

func TestOpenRoleIsResolvedAgainstThePRsWatch(t *testing.T) {
	h := newActHarness(t)
	h.seedPR("talkable/talkable", 5, store.PRReviewed)
	h.d.Cfg.Watches[0].Roles = []string{"codex-judge", "codex-review"}
	if code := h.cmd("open", "5", "--role", "claude"); code != 1 || !strings.Contains(h.errb.String(), `talkable/talkable does not run role "claude"`) {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
	h.errb.Reset()
	if code := h.cmd("watch", "5", "--role", "claude"); code != 1 || !strings.Contains(h.errb.String(), `does not run role "claude"`) {
		t.Fatalf("watch: exit %d: %s", code, h.errb.String())
	}
	h.errb.Reset()
	if code := h.cmd("open", "5"); code != 1 || !strings.Contains(h.errb.String(), "has no codex-judge session yet") {
		t.Fatalf("default role: exit %d: %s", code, h.errb.String())
	}
}

func TestResumeArgvUsesTheKindsResumeArgs(t *testing.T) {
	cfg := config.Defaults()
	id, cwd := "s-1", "/tmp/x"
	kind := func(k string) *string { return &k }
	cases := []struct {
		s    store.Session
		want string
	}{
		{store.Session{Role: "codex-judge", SessionID: &id, AgentKind: kind("codex")}, "codex resume s-1 -c tui.resume_cwd=current"},
		{store.Session{Role: "claude-simplify", SessionID: &id}, "claude --resume s-1"},
		{store.Session{Role: "x", SessionID: &id, AgentKind: kind("omp")}, "omp --resume=s-1"},
		{store.Session{Role: "codex-review", SessionID: &id}, ""},
		{store.Session{Role: "codex-judge", AgentKind: kind("codex")}, ""},
	}
	for _, tc := range cases {
		if got := strings.Join(actResumeArgv(cfg, tc.s), " "); got != tc.want {
			t.Errorf("%s/%s: %q, want %q", tc.s.Role, store.Deref(tc.s.AgentKind), got, tc.want)
		}
	}
	s := store.Session{Role: "claude-review", SessionID: &id, Cwd: &cwd}
	if got := statusResume(nil, s); got != "cd /tmp/x && claude --resume s-1" {
		t.Errorf("statusResume = %q", got)
	}
	if got := openResumeHint(cfg, &s); got != "\nresume by hand: cd /tmp/x && claude --resume s-1" {
		t.Errorf("openResumeHint = %q", got)
	}
}

// A fix role has no runs setting (it runs when the fix job asks for it, never
// in a round), so its RUNS cell is a dash, as the other empty cells are.
func TestRolesPrintsADashForTheRunsOfAFixRole(t *testing.T) {
	cfg := config.Defaults()
	fix, ok := cfg.FixRoleFor(nil)
	if !ok {
		t.Fatal("the built-in defaults have no fix role")
	}
	var buf bytes.Buffer
	rolesRender(&buf, cfg, []rolesGroup{{Roles: []config.Role{fix}}}, false)
	for line := range strings.SplitSeq(buf.String(), "\n") {
		if f := strings.Fields(line); len(f) > 3 && f[0] == fix.Name {
			if f[2] != "-" {
				t.Errorf("RUNS of %s = %q, want a dash:\n%s", fix.Name, f[2], buf.String())
			}
			return
		}
	}
	t.Fatalf("no row for %s:\n%s", fix.Name, buf.String())
}

// rolesRows maps the first word of each line of out to the line's words,
// joined by one space.
func rolesRows(out string) map[string]string {
	rows := map[string]string{}
	for line := range strings.SplitSeq(out, "\n") {
		if fs := strings.Fields(line); len(fs) > 0 {
			rows[fs[0]] = strings.Join(fs, " ")
		}
	}
	return rows
}

// The factory's roles take the spend level as the review roles do, and
// `magnum roles` shows them after the watches' roles, under the same spend
// line: the level's notch on the built-in efforts and its table's model. A
// --repo selects one watch's review roles and leaves them out; --factory
// prints them alone, and with --json keyed like config.toml.
func TestRolesPrintsTheFactoryRolesAtTheirSpendLevel(t *testing.T) {
	f := newRolesFixture(t)
	path := filepath.Join(f.Home, "config.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(b), "[pipeline]\n", "[pipeline]\nspend = \"high\"\n", 1) +
		"\n[spend.high]\nfx-judge = { model = \"fable\" }\n"
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := f.run("roles"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	out := f.Out.String()
	if n := strings.Count(out, "spend: "); n != 1 {
		t.Errorf("spend named %d times, want once:\n%s", n, out)
	}
	groups := rolesGroups(out)
	names := groups[rolesFactoryHeader]
	if len(names) != len(config.DefaultFactoryRoles()) || !slices.Contains(names, "fx-judge") || slices.Contains(names, "codex-judge") {
		t.Fatalf("factory group = %v, want the %d factory roles alone:\n%s", names, len(config.DefaultFactoryRoles()), out)
	}
	if strings.Index(out, rolesFactoryHeader) < strings.LastIndex(out, "  fallback judge: ") {
		t.Errorf("the factory group is not after the watches:\n%s", out)
	}
	rows := rolesRows(out)
	for role, want := range map[string]string{
		"fx-judge":   "fx-judge claude fable xhigh factory-judge.md (embedded) weighing the findings",
		"fx-history": "fx-history claude opus medium factory-history.md (embedded) reading the history", // no notch moves it
		"fx-critic":  "fx-critic codex - xhigh factory-critic.md (embedded) criticizing the plan",
		"fx-writer":  "fx-writer claude opus xhigh factory-writer.md (embedded) writing the change",
	} {
		if rows[role] != want {
			t.Errorf("%s row = %q, want %q", role, rows[role], want)
		}
	}

	if code := f.run("roles", "--repo", "talkable/talkable"); code != 0 {
		t.Fatalf("--repo exit %d: %s", code, f.Err.String())
	}
	if strings.Contains(f.Out.String(), "fx-judge") {
		t.Errorf("--repo printed the factory roles:\n%s", f.Out.String())
	}

	if code := f.run("roles", "--factory"); code != 0 {
		t.Fatalf("--factory exit %d: %s", code, f.Err.String())
	}
	out = f.Out.String()
	actContains(t, out, "prompts_dir: "+f.Home+"/prompts; spend: high\n", rolesFactoryHeader+"\n")
	if strings.Contains(out, "\nwatch ") || strings.Contains(out, "codex-judge") {
		t.Errorf("--factory printed the watches' roles:\n%s", out)
	}

	if code := f.run("roles", "--factory", "--json"); code != 0 {
		t.Fatalf("--factory --json exit %d: %s", code, f.Err.String())
	}
	var roles []map[string]any
	if err := json.Unmarshal(f.Out.Bytes(), &roles); err != nil {
		t.Fatalf("%v\n%s", err, f.Out.String())
	}
	byName := map[string]map[string]any{}
	for _, r := range roles {
		byName[r["name"].(string)] = r
	}
	if j := byName["fx-judge"]; len(roles) != len(config.DefaultFactoryRoles()) || j["model"] != "fable" || j["effort"] != "xhigh" ||
		j["doing"] != "weighing the findings" || j["prompt_source"] != "embedded" {
		t.Errorf("--factory --json: %d roles, fx-judge = %v", len(roles), j)
	}

	for _, args := range [][]string{{"roles", "--factory", "--repo", "talkable/talkable"}, {"roles", "--factory", "--kinds"}} {
		if code := f.run(args[0], args[1:]...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
}

// `magnum config` names the spend level the review and the factory roles
// run at, each kind whose own level differs too, and where to see the
// models it gives them.
func TestConfigNamesTheSpendLevelOfTheReviewAndFactoryRoles(t *testing.T) {
	f := newRolesFixture(t)
	path := filepath.Join(f.Home, "config.toml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(string(b), "[pipeline]\n", "[pipeline]\nspend = \"high\"\n", 1) + "\n[kinds.codex]\nspend = \"low\"\n"
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := f.run("config"); code != 0 {
		t.Fatalf("exit %d: %s", code, f.Err.String())
	}
	actContains(t, f.Out.String(), "spend:   high (codex: low) for the review and the factory roles; `magnum roles` shows their models and efforts\n")
}
