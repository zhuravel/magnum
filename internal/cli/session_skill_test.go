package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/agenthooks"
)

func (f *hooksFixture) claudeSkill() string {
	return filepath.Join(f.claude, "skills", "magnum-session", "SKILL.md")
}

// codexSkill is where Codex reads a user's skills: $HOME/.agents/skills, in
// no Codex home.
func (f *hooksFixture) codexSkill() string {
	return filepath.Join(f.user, ".agents", "skills", "magnum-session", "SKILL.md")
}

// The skill says each rule of a session a person talks to. The description
// carries the core rule itself, since an agent always has the description in
// its context and opens the body only when it uses the skill.
func TestTheSessionSkillHoldsTheOperatorsRules(t *testing.T) {
	text := string(magnum.SessionSkill)
	if len(text) >= 3<<10 {
		t.Errorf("the skill is %d bytes, want under 3 KB", len(text))
	}
	front, body, ok := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---\n")
	if !ok || !strings.HasPrefix(text, "---\n") {
		t.Fatal("the skill does not begin with its frontmatter: no agent would load it")
	}
	name, desc, ok := strings.Cut(front, "\ndescription: ")
	if !ok || name != "name: magnum-session" || strings.Contains(desc, "\n") {
		t.Fatalf("the frontmatter is not a name and a one-line description:\n%s", front)
	}
	// A plain YAML scalar ends at " #" and breaks at ": "; agents cut or
	// refuse a description past 1024 characters.
	if strings.Contains(desc, ": ") || strings.Contains(desc, " #") || len(desc) > 1024 {
		t.Errorf("the description (%d bytes) is no plain YAML scalar of at most 1024: %s", len(desc), desc)
	}
	for _, want := range []string{"a person talks to", "reply in each review thread the commit answers", "right after the push", "without asking again",
		"Never for an agent magnum started"} {
		if !strings.Contains(desc, want) {
			t.Errorf("the description lacks %q: %s", want, desc)
		}
	}
	for _, want := range []string{
		"A yes to a fix or a push also covers its routine steps", "without a question", `"Fixed in <sha7>."`, "what changed",
		"a new review request, if one is still needed", "the full CI run", "the PR description, when the change makes it wrong",
		"right after the push", "Never push a fix of a finding and leave its thread silent",
		"Ask first only when you disagree with a finding, promise something, or a real choice is open",
		"magnum comment <owner/repo#N>", "standard input", "--reply-to <id>", "--request-review <login>", `--title "<text>"`, "--dry-run",
		"does not watch the repository", "plain `gh`", "for another reason", "what it said",
		"follow your own prompt", "never print their values",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the skill's body lacks %q", want)
		}
	}
	// The panes magnum comment refuses are the ones the skill is not for.
	for _, env := range commentPaneEnv {
		if !strings.Contains(desc, env) || !strings.Contains(body, env) {
			t.Errorf("the skill does not name %s in its description and its body", env)
		}
	}
	cmd := newCommentCmd(&Context{})
	for _, flag := range []string{"reply-to", "request-review", "title", "dry-run"} {
		if cmd.Flags().Lookup(flag) == nil {
			t.Errorf("magnum comment has no --%s, which the skill names", flag)
		}
	}
	fix := newFixCmd(&Context{})
	for _, flag := range []string{"off", "on", "session", "yes"} {
		if fix.Flags().Lookup(flag) == nil || !strings.Contains(body, "--"+flag) {
			t.Errorf("magnum fix has no --%s, or the skill does not name it", flag)
		}
	}
	if !strings.Contains(body, "Never run `magnum fix <pr> --off` to protect your own push") {
		t.Error("the skill does not say that a session never switches fixes off for its own push")
	}
	if v, managed := sessionSkillHeader(magnum.SessionSkill); !managed || v != sessionSkillVersion {
		t.Errorf("the skill's header reads v%d, managed %v, want v%d", v, managed, sessionSkillVersion)
	}
}

// The install writes the skill for both agents beside the hooks, and a
// second one changes nothing.
func TestHooksInstallWritesTheSessionSkillForBothAgents(t *testing.T) {
	f := newHooksFixture(t)
	if code := f.run("hooks", "install", "--dry-run"); code != 0 || !strings.Contains(f.Out.String(), "dry-run: claude session skill: would write "+f.claudeSkill()) ||
		!strings.Contains(f.Out.String(), "dry-run: codex session skill: would write "+f.codexSkill()) {
		t.Fatalf("dry run = %d\n%s%s", code, f.Out, f.Err)
	}
	if f.read(f.claudeSkill()) != "" || f.read(f.codexSkill()) != "" {
		t.Fatal("the dry run wrote the skill")
	}
	if code := f.run("hooks", "install"); code != 0 {
		t.Fatalf("install = %d\n%s%s", code, f.Out, f.Err)
	}
	var before []os.FileInfo
	for _, path := range []string{f.claudeSkill(), f.codexSkill()} {
		if f.read(path) != string(magnum.SessionSkill) || !strings.Contains(f.Out.String(), "session skill: wrote "+path+" (v2)") {
			t.Fatalf("%s is not the build's skill, or the install does not name it:\n%s", path, f.Out)
		}
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		before = append(before, fi)
	}
	if code := f.run("hooks", "install"); code != 0 || strings.Contains(f.Out.String(), "wrote") {
		t.Fatalf("second install = %d\n%s%s", code, f.Out, f.Err)
	}
	for i, path := range []string{f.claudeSkill(), f.codexSkill()} {
		if fi, err := os.Stat(path); err != nil || !os.SameFile(fi, before[i]) {
			t.Fatalf("the second install wrote %s again (%v)", path, err)
		}
	}
}

// One agent's install leaves the other agent's skill alone.
func TestHooksInstallOfOneAgentWritesItsSkillAlone(t *testing.T) {
	f := newHooksFixture(t)
	if code := f.run("hooks", "install", "codex"); code != 0 || f.read(f.codexSkill()) == "" || f.read(f.claudeSkill()) != "" {
		t.Fatalf("install codex = %d\n%s%s", code, f.Out, f.Err)
	}
}

// A SKILL.md that is not magnum's, a newer magnum's, and a link to nothing
// (the file's or a folder's above it) are refused, and nothing changes
// anywhere, the hooks included.
func TestHooksInstallRefusesASkillThatIsNotMagnumsAndChangesNothing(t *testing.T) {
	newer := strings.Replace(string(magnum.SessionSkill), "session skill v2;", "session skill v3;", 1)
	for name, tc := range map[string]struct {
		content, link, want string
	}{
		"foreign":         {content: "---\nname: magnum-session\n---\nmine\n", want: "is not magnum's"},
		"newer":           {content: newer, want: "a newer magnum's (v3 > v2)"},
		"dangling file":   {link: "magnum-session/SKILL.md", want: "which does not exist"},
		"dangling folder": {link: "", want: "which does not exist"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHooksFixture(t)
			if tc.content != "" {
				f.write(f.claudeSkill(), tc.content)
			} else {
				link := filepath.Join(f.claude, "skills", tc.link)
				if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(f.Home, "gone"), link); err != nil {
					t.Fatal(err)
				}
			}
			for _, args := range [][]string{{"install"}, {"install", "--dry-run"}} {
				if code := f.run("hooks", args...); code != 1 || !strings.Contains(f.Err.String(), tc.want) || !strings.Contains(f.Err.String(), "nothing changed") {
					t.Fatalf("%v = %d\n%s%s", args, code, f.Out, f.Err)
				}
			}
			if f.read(f.claudeSkill()) != tc.content || f.read(f.claudeScript()) != "" || f.read(f.claudeSettings()) != "" ||
				f.read(f.codexScript()) != "" || f.read(f.codexSkill()) != "" {
				t.Fatal("a refused install changed a file")
			}
		})
	}
}

// An older or edited copy of magnum's is written anew, through a link to a
// dotfiles checkout, which stays a link.
func TestHooksInstallUpdatesTheSkillThroughItsLink(t *testing.T) {
	f := newHooksFixture(t)
	dotfile := filepath.Join(f.Home, "dotfiles", "SKILL.md")
	f.write(dotfile, strings.Replace(string(magnum.SessionSkill), "session skill v2;", "session skill v0;", 1))
	if err := os.MkdirAll(filepath.Dir(f.claudeSkill()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dotfile, f.claudeSkill()); err != nil {
		t.Fatal(err)
	}
	if code := f.run("hooks", "install", "claude"); code != 0 || f.read(dotfile) != string(magnum.SessionSkill) {
		t.Fatalf("install = %d\n%s%s", code, f.Out, f.Err)
	}
	if target, err := os.Readlink(f.claudeSkill()); err != nil || target != dotfile {
		t.Fatalf("the link was replaced: %q %v", target, err)
	}
}

// Status has a line per skill and exits 1 while one is not current.
func TestHooksStatusShowsTheSessionSkill(t *testing.T) {
	f := newHooksFixture(t)
	status := func() (int, string) {
		t.Helper()
		code := f.run("hooks", "status", "claude")
		for line := range strings.Lines(f.Out.String()) {
			if strings.HasPrefix(line, "claude session skill: ") {
				return code, strings.TrimSpace(line)
			}
		}
		t.Fatalf("status has no skill line:\n%s", f.Out)
		return 0, ""
	}
	if code, line := status(); code != 1 || line != "claude session skill: missing ("+f.claudeSkill()+")" {
		t.Fatalf("missing = %d %q", code, line)
	}
	if code := f.run("hooks", "install", "claude"); code != 0 {
		t.Fatal(f.Err)
	}
	if code, line := status(); code != 0 || line != "claude session skill: current (v2) ("+f.claudeSkill()+")" {
		t.Fatalf("current = %d %q", code, line)
	}
	text := string(magnum.SessionSkill)
	for _, tc := range []struct{ content, want string }{
		{strings.Replace(text, "session skill v2;", "session skill v0;", 1), "claude session skill: outdated (v0 < v2) (" + f.claudeSkill() + ")"},
		{text + "more\n", "differs from this build's (v2)"},
		{"mine\n", "is not magnum's"},
	} {
		f.write(f.claudeSkill(), tc.content)
		if code, line := status(); code != 1 || !strings.Contains(line, tc.want) {
			t.Fatalf("status = %d %q, want %q", code, line, tc.want)
		}
	}
}

// Uninstall removes magnum's skill and the folder it leaves empty, and
// leaves a file that is not magnum's, and one beside the skill, alone.
func TestHooksUninstallRemovesOnlyMagnumsSkill(t *testing.T) {
	f := newHooksFixture(t)
	if code := f.run("hooks", "install"); code != 0 {
		t.Fatal(f.Err)
	}
	beside := filepath.Join(filepath.Dir(f.codexSkill()), "notes.md")
	f.write(beside, "mine\n")
	if code := f.run("hooks", "uninstall", "--dry-run"); code != 0 || f.read(f.claudeSkill()) == "" ||
		!strings.Contains(f.Out.String(), "dry-run: claude session skill: would remove "+f.claudeSkill()) {
		t.Fatalf("dry run = %d\n%s%s", code, f.Out, f.Err)
	}
	if code := f.run("hooks", "uninstall"); code != 0 {
		t.Fatalf("uninstall = %d\n%s%s", code, f.Out, f.Err)
	}
	if _, err := os.Lstat(filepath.Dir(f.claudeSkill())); !os.IsNotExist(err) {
		t.Fatalf("Claude's skill folder is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.claude, "skills")); err != nil {
		t.Fatalf("the skills folder went too: %v", err)
	}
	if f.read(f.codexSkill()) != "" || f.read(beside) != "mine\n" {
		t.Fatal("Codex's skill stayed, or the file beside it went")
	}
	f.write(f.claudeSkill(), "mine\n")
	if code := f.run("hooks", "uninstall"); code != 0 || f.read(f.claudeSkill()) != "mine\n" ||
		!strings.Contains(f.Out.String(), f.claudeSkill()+" is not magnum's; left alone") {
		t.Fatalf("foreign = %d\n%s%s", code, f.Out, f.Err)
	}
}

// Doctor warns, with the install as the fix, once the hooks are installed
// and the skill is missing or older; without the hooks it says nothing of
// it. It only warns where magnum's own panes need the hooks: no pane needs
// the skill.
func TestDoctorWarnsWhileTheSessionSkillIsMissingOrOld(t *testing.T) {
	_, d, _, ag := doctorFixture(t)
	const fix = "magnum hooks install claude"
	for _, c := range doctorAgentHooks(context.Background(), d) {
		if strings.Contains(c.Name, "session skill") {
			t.Fatalf("a skill check without the hooks: %+v", c)
		}
	}
	d.PaneServers = []string{"herdr-core"}
	ag.codexHome = t.TempDir()
	claude := hookTarget{agent: agenthooks.AgentClaude, dir: filepath.Join(d.UserHome, ".claude")}
	installHookFiles(t, claude)
	installHookFiles(t, hookTarget{agent: agenthooks.AgentCodex, dir: ag.codexHome})
	if c := doctorHookCheck(t, d, "claude session skill"); c.Status != doctorWarn || c.Fix != fix || !strings.Contains(c.Detail, "missing") {
		t.Fatalf("missing = %+v", c)
	}
	if c := doctorHookCheck(t, d, "codex session skill"); c.Status != doctorWarn || c.Fix != "magnum hooks install codex" ||
		!strings.Contains(c.Detail, filepath.Join(d.UserHome, ".agents", "skills", "magnum-session", "SKILL.md")) {
		t.Fatalf("Codex, missing = %+v", c)
	}
	path := filepath.Join(claude.dir, "skills", "magnum-session", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ content, status, detail, fix string }{
		{strings.Replace(string(magnum.SessionSkill), "session skill v2;", "session skill v0;", 1), doctorWarn, "outdated (v0 < v2)", fix},
		{"mine\n", doctorWarn, "not magnum's", "move " + path + " away (it is not magnum's), then " + fix},
		{string(magnum.SessionSkill), doctorPass, "current (v2)", ""},
	} {
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if c := doctorHookCheck(t, d, "claude session skill"); c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) || c.Fix != tc.fix {
			t.Fatalf("%s = %+v", tc.detail, c)
		}
	}
}

// Several Codex homes read one ~/.agents/skills: the skill is one file, with
// one line. A home magnum refuses gets none.
func TestTheSessionSkillIsOneFileForEveryCodexHome(t *testing.T) {
	t.Parallel()
	got := sessionSkills([]hookTarget{{agent: agenthooks.AgentClaude, dir: "relative"}, {agent: agenthooks.AgentCodex, dir: "/a"}, {agent: agenthooks.AgentCodex, dir: "/b"}}, "/home/u")
	if len(got) != 1 || got[0].path != "/home/u/.agents/skills/magnum-session/SKILL.md" {
		t.Fatalf("skills = %+v", got)
	}
}
