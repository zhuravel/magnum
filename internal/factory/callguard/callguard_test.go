package callguard

import (
	"encoding/json"
	"strings"
	"testing"
)

// rule is the guard of the call liaison of example/app#12.
var rule = Rule{Bin: "/opt/magnum/bin/magnum", PR: "example/app#12", Dir: "/data/factory/calls/example/app/pr-12"}

// bash is the hook payload of a Bash tool call of line.
func bash(line string) []byte {
	b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": line}})
	return b
}

// tool is the hook payload of a call of tool with input.
func tool(name string, input map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"tool_name": name, "tool_input": input})
	return b
}

// The liaison's shell runs `magnum fix <the PR> --decide <thread>=<reply>`
// alone, its PR by key or link, one or more --decide values (a thread's id
// or link), a dry run of it, the values quoted as a shell quotes them. A
// post (no --dry-run) waits for the operator's "Post it" besides
// (ask_test.go).
func TestTheShellRunsTheDecisionOfItsPRAlone(t *testing.T) {
	for _, line := range []string{
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Keep the retry, it covers the timeout.'`,
		`/opt/magnum/bin/magnum fix example/app#12 --decide=1234='Go with (b).'`,
		`/opt/magnum/bin/magnum fix 'Example/App#12' --decide '1234=It'\''s fine as it is.' --decide '99=No.'`,
		`/opt/magnum/bin/magnum fix https://github.com/example/app/pull/12 --decide "1234=Use the cache."`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide 'https://github.com/example/app/pull/12#discussion_r1234=Yes, (a).'`,
		`/opt/magnum/bin/magnum fix --decide '1234=Yes.' 'example/app#12'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --dry-run`,
		"  /opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes, (b).'  ",
		`'/opt/magnum/bin/magnum' fix 'example/app#12' --decide '1234=Yes.'`,
	} {
		if err := rule.Command(line); err != nil {
			t.Errorf("Command(%q): %v, want it let through", line, err)
		}
		if err := Decide(bash(line+" --dry-run"), ruleIn(t)); err != nil {
			t.Errorf("Decide(%q --dry-run): %v, want it let through", line, err)
		}
	}
}

// Anything else the shell would run is refused: another command, another
// PR, any flag of fix but --decide and --dry-run, a --decide with no
// thread or reply, and any line a shell could make more of (pipes, lists,
// substitutions, redirections, globs, variables, comments, other
// binaries, a command before the binary).
func TestTheShellRefusesAnythingElse(t *testing.T) {
	for _, line := range []string{
		``,
		`ls`,
		`cat report.md`,
		`gh pr comment 12 --body hi`,
		`gh api -X POST repos/example/app/issues/12/comments -f body=hi`,
		`git push`,
		`magnum fix 'example/app#12' --decide '1234=Yes.'`,
		`/usr/local/bin/magnum fix 'example/app#12' --decide '1234=Yes.'`,
		`/opt/magnum/bin/magnum comment 'example/app#12'`,
		`/opt/magnum/bin/magnum fix 'example/app#13' --decide '1234=Yes.'`,
		`/opt/magnum/bin/magnum fix 'other/app#12' --decide '1234=Yes.'`,
		`/opt/magnum/bin/magnum fix https://github.com/example/app/pull/13 --decide '1234=Yes.'`,
		`/opt/magnum/bin/magnum fix 'example/app#12'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --dry-run`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --yes`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --wait`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --ci`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --handover all`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --off`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --drop-push`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' --config /tmp/x.toml`,
		`/opt/magnum/bin/magnum fix 'example/app#12' 'example/app#12' --decide '1234=Yes.'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '=Yes.'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide 'abc=Yes.'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=   '`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' -- --decide '1234=Yes.'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' -d '1234=Yes.'`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.'; gh pr merge 12`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' && git push`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' || git push`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' | sh`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' &`,
		"/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.'\ngit push",
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide "1234=$(cat ~/.config/gh/hosts.yml)"`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide "1234=` + "`id`" + `"`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide "1234=$HOME"`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide 1234=$HOME`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' > /tmp/out`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide 1234=* `,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide 1234={a,b}`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide 1234=~`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' #`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide "1234=Yes.`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.' \`,
		"/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Two lines:\nthe second.'",
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide "1234=Yes\" now"`,
		`/opt/magnum/bin/magnum fix 'example/app#12' --decide "1234=Yes!"`,
		`GH_TOKEN=x /opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.'`,
		`env /opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.'`,
		`exec /opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.'`,
		`(/opt/magnum/bin/magnum fix 'example/app#12' --decide '1234=Yes.')`,
		`=magnum fix 'example/app#12' --decide '1234=Yes.'`,
	} {
		if err := Decide(bash(line), rule); err == nil {
			t.Errorf("Decide(%q) let it through, want a refusal", line)
		}
	}
}

// Its reads stay in its folder: Read of a file in it, Glob and Grep in it
// (their path left out is the folder, where the liaison runs); a read
// elsewhere, a way out with "..", and a Glob pattern that leaves it (with
// "..", braces or a leading ~) are refused. Its question dialog goes
// through.
func TestItReadsItsFolderAndAsksYou(t *testing.T) {
	rule := ruleIn(t)
	ok := map[string][]byte{
		"Read in the folder":   tool("Read", map[string]any{"file_path": rule.Dir + "/calls.json"}),
		"Read with an offset":  tool("Read", map[string]any{"file_path": rule.Dir + "/diff.patch", "offset": 200, "limit": 100}),
		"Glob in the folder":   tool("Glob", map[string]any{"pattern": "*.json"}),
		"Glob with its path":   tool("Glob", map[string]any{"pattern": "**/*", "path": rule.Dir}),
		"Grep in the folder":   tool("Grep", map[string]any{"pattern": "retry", "path": rule.Dir + "/diff.patch"}),
		"Grep with no path":    tool("Grep", map[string]any{"pattern": "retry", "glob": "*.patch"}),
		"AskUserQuestion":      tool("AskUserQuestion", map[string]any{"questions": []any{map[string]any{"question": "Post it?"}}}),
		"Read of the folder's": tool("Read", map[string]any{"file_path": rule.Dir + "/./threads.json"}),
	}
	for name, payload := range ok {
		if err := Decide(payload, rule); err != nil {
			t.Errorf("%s: %v, want it let through", name, err)
		}
	}
	refused := map[string][]byte{
		"Read elsewhere":              tool("Read", map[string]any{"file_path": "/Users/alice/.config/gh/hosts.yml"}),
		"Read out with ..":            tool("Read", map[string]any{"file_path": rule.Dir + "/../pr-13/calls.json"}),
		"Read of a sibling's prefix":  tool("Read", map[string]any{"file_path": rule.Dir + "-x/calls.json"}),
		"Read of a relative path":     tool("Read", map[string]any{"file_path": "calls.json"}),
		"Read with no path":           tool("Read", map[string]any{}),
		"Glob of an absolute pattern": tool("Glob", map[string]any{"pattern": "/Users/alice/**/*.pem"}),
		"Glob out with ..":            tool("Glob", map[string]any{"pattern": "../**/*"}),
		"Glob elsewhere":              tool("Glob", map[string]any{"pattern": "*", "path": "/Users/alice"}),
		"Grep elsewhere":              tool("Grep", map[string]any{"pattern": "token", "path": "/Users/alice/.config"}),
		"Grep with a glob out":        tool("Grep", map[string]any{"pattern": "token", "glob": "../../**"}),
		"Glob with braces":            tool("Glob", map[string]any{"pattern": "{..,x}/**"}),
		"Glob with a brace in it":     tool("Glob", map[string]any{"pattern": "x/{a,b}.json"}),
		"Glob from home":              tool("Glob", map[string]any{"pattern": "~/.ssh/*"}),
		"Grep with braces":            tool("Grep", map[string]any{"pattern": "token", "glob": "{..,x}/**"}),
		"Grep from home":              tool("Grep", map[string]any{"pattern": "token", "glob": "~/.ssh/*"}),
		"Write":                       tool("Write", map[string]any{"file_path": rule.Dir + "/x", "content": "y"}),
		"Edit":                        tool("Edit", map[string]any{"file_path": rule.Dir + "/calls.json"}),
		"WebFetch":                    tool("WebFetch", map[string]any{"url": "https://example.com"}),
		"an MCP tool":                 tool("mcp__github__add_issue_comment", map[string]any{"body": "hi"}),
		"Task":                        tool("Task", map[string]any{"prompt": "push it"}),
		"no tool":                     []byte(`{}`),
		"not JSON":                    []byte(`Bash`),
	}
	for name, payload := range refused {
		if err := Decide(payload, rule); err == nil {
			t.Errorf("%s: let through, want a refusal", name)
		}
	}
}

// A guard with no binary, PR or folder refuses everything: it never
// guesses what it guards.
func TestAGuardWithNoRuleRefusesEverything(t *testing.T) {
	for _, r := range []Rule{{}, {Bin: rule.Bin, PR: rule.PR}, {Bin: rule.Bin, Dir: rule.Dir}, {PR: rule.PR, Dir: rule.Dir},
		{Bin: rule.Bin, PR: "example/app", Dir: rule.Dir}, {Bin: "magnum", PR: rule.PR, Dir: rule.Dir}} {
		if err := Decide(tool("Read", map[string]any{"file_path": rule.Dir + "/calls.json"}), r); err == nil {
			t.Errorf("Decide under %+v let a read through, want a refusal", r)
		}
	}
}

// A refusal says what the liaison may do, so the agent can take the one
// way it has.
func TestARefusalSaysWhatItMayDo(t *testing.T) {
	err := Decide(bash(`gh pr comment 12 --body hi`), rule)
	if err == nil || !strings.Contains(err.Error(), "/opt/magnum/bin/magnum fix 'example/app#12' --decide") {
		t.Fatalf("the refusal %v, want it to name the one command it may run", err)
	}
}
