package callguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readsFixture is a reader's rule over a real tree: its own folder, and a
// slot and a home beside it.
type readsFixture struct {
	Reads
	root, slot string
}

func newReadsFixture(t *testing.T) readsFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fx := readsFixture{root: root, slot: filepath.Join(root, "pool", "slot-1")}
	fx.Reads = Reads{Own: filepath.Join(root, "run", "evidence")}
	for path, text := range map[string]string{
		filepath.Join(fx.Own, "failure.json"):                     "{}",
		filepath.Join(fx.Own, "files", "review1", "Gemfile.lock"): "GEM",
		filepath.Join(root, "run", "answer.json"):                 "{}",
		filepath.Join(root, "run", "evidence-2", "x.json"):        "{}",
		filepath.Join(fx.slot, "Gemfile.lock"):                    "GEM",
		filepath.Join(fx.slot, ".env"):                            "KEY=x",
		filepath.Join(root, "home", "notes.txt"):                  "x",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{
		filepath.Join(fx.Own, "lock"):      filepath.Join(fx.Own, "files", "review1", "Gemfile.lock"),
		filepath.Join(fx.Own, "slot.lock"): filepath.Join(fx.slot, "Gemfile.lock"),
		filepath.Join(fx.Own, "home"):      filepath.Join(root, "home"),
	} {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	return fx
}

func call(t *testing.T, tool string, input map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "tool_name": tool, "tool_input": input})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A reader reads, lists and searches its own folder.
func TestAReaderReadsItsFolder(t *testing.T) {
	fx := newReadsFixture(t)
	for name, c := range map[string]struct {
		tool  string
		input map[string]any
	}{
		"its evidence":         {"Read", map[string]any{"file_path": filepath.Join(fx.Own, "failure.json"), "offset": 1, "limit": 20}},
		"a file in a folder":   {"Read", map[string]any{"file_path": filepath.Join(fx.Own, "files", "review1", "Gemfile.lock")}},
		"a link that stays":    {"Read", map[string]any{"file_path": filepath.Join(fx.Own, "lock")}},
		"a glob of its folder": {"Glob", map[string]any{"pattern": "files/*/*.lock", "path": fx.Own}},
		"a grep of its folder": {"Grep", map[string]any{"pattern": "ruby", "path": fx.Own, "output_mode": "content"}},
		"a grep of one file":   {"Grep", map[string]any{"pattern": "ruby", "path": filepath.Join(fx.Own, "failure.json"), "-n": true}},
	} {
		if err := DecideReads(call(t, c.tool, c.input), fx.Reads); err != nil {
			t.Errorf("%s: %v; want it let through", name, err)
		}
	}
}

// A reader reads nothing outside its folder, a checkout included, not
// through "..", a symlink or another case of a key either.
func TestAReaderIsRefusedEverythingElse(t *testing.T) {
	fx := newReadsFixture(t)
	read := func(path string) map[string]any { return map[string]any{"file_path": path} }
	own := filepath.Join(fx.Own, "failure.json")
	for name, c := range map[string]struct {
		tool  string
		input map[string]any
	}{
		"a slot's lock file":       {"Read", read(filepath.Join(fx.slot, "Gemfile.lock"))},
		"a slot's env file":        {"Read", read(filepath.Join(fx.slot, ".env"))},
		"the run's own folder":     {"Read", read(filepath.Join(fx.root, "run", "answer.json"))},
		"a folder of a like name":  {"Read", read(filepath.Join(fx.root, "run", "evidence-2", "x.json"))},
		"a home's file":            {"Read", read(filepath.Join(fx.root, "home", "notes.txt"))},
		"dot dot":                  {"Read", read(fx.Own + "/../answer.json")},
		"dot dot that comes back":  {"Read", read(fx.Own + "/files/../failure.json")},
		"a link out":               {"Read", read(filepath.Join(fx.Own, "slot.lock"))},
		"a file behind a link out": {"Read", read(filepath.Join(fx.Own, "home", "notes.txt"))},
		"a relative path":          {"Read", read("failure.json")},
		"a home path":              {"Read", read("~/.zshrc")},
		"a blank before the path":  {"Read", read(" " + own)},
		"no path":                  {"Read", map[string]any{}},
		"a path that is no text":   {"Read", map[string]any{"file_path": []string{own}}},
		"a path in another case":   {"Read", map[string]any{"file_path": own, "File_Path": filepath.Join(fx.slot, ".env")}},
		"a file that is not there": {"Read", read(filepath.Join(fx.Own, "nothing.json"))},
		"a folder":                 {"Read", read(filepath.Join(fx.Own, "files"))},
		"a grep of a slot":         {"Grep", map[string]any{"pattern": "KEY", "path": fx.slot}},
		"a grep of a slot's file":  {"Grep", map[string]any{"pattern": "GEM", "path": filepath.Join(fx.slot, "Gemfile.lock")}},
		"a grep behind a link":     {"Grep", map[string]any{"pattern": "x", "path": filepath.Join(fx.Own, "home")}},
		"a grep with no path":      {"Grep", map[string]any{"pattern": "KEY"}},
		"a grep glob that leaves":  {"Grep", map[string]any{"pattern": "KEY", "path": fx.Own, "glob": "../**"}},
		"a glob with no path":      {"Glob", map[string]any{"pattern": "**"}},
		"a glob outside":           {"Glob", map[string]any{"pattern": "*", "path": fx.slot}},
		"a glob that leaves":       {"Glob", map[string]any{"pattern": "../*", "path": fx.Own}},
		"an absolute glob":         {"Glob", map[string]any{"pattern": fx.root + "/home/*", "path": fx.Own}},
		"a glob with braces":       {"Glob", map[string]any{"pattern": "{..,files}/*", "path": fx.Own}},
		"a glob through a link":    {"Glob", map[string]any{"pattern": "home/*", "path": fx.Own}},
		"a tool with no input":     {"ListMcpResources", map[string]any{}},
		"a shell":                  {"Bash", map[string]any{"command": "cat " + own}},
		"a write":                  {"Write", map[string]any{"file_path": filepath.Join(fx.Own, "x"), "content": "x"}},
		"an MCP tool":              {"mcp__files__read", map[string]any{"path": fx.Own}},
		"a subagent":               {"Task", map[string]any{"prompt": "read"}},
	} {
		if err := DecideReads(call(t, c.tool, c.input), fx.Reads); err == nil {
			t.Errorf("%s: let through, want it refused", name)
		} else if !strings.HasSuffix(err.Error(), ": refused") {
			t.Errorf("%s: %q, want a refusal the agent can read", name, err)
		}
	}
}

// A guard with nothing to guard, or a call it cannot read, refuses.
func TestAReadersGuardFailsClosed(t *testing.T) {
	fx := newReadsFixture(t)
	good := call(t, "Read", map[string]any{"file_path": filepath.Join(fx.Own, "failure.json")})
	for name, r := range map[string]Reads{
		"no rule":            {},
		"a relative folder":  {Own: "evidence"},
		"the root of a disk": {Own: "/"},
		"a folder not there": {Own: filepath.Join(fx.root, "gone")},
	} {
		if DecideReads(good, r) == nil {
			t.Errorf("%s: let through, want it refused", name)
		}
	}
	for _, raw := range []string{"", "Read", "null", "[]", `{"tool_name":"Read"}`, `{"tool_name":"Read","tool_input":null}`, `{"tool_name":"Read","tool_input":"x"}`} {
		if DecideReads([]byte(raw), fx.Reads) == nil {
			t.Errorf("%q: let through, want it refused", raw)
		}
	}
}

// KeepAnswer writes the last message of a turn, whole, to the answer's file.
func TestKeepAnswerWritesTheLastMessage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answer.json")
	if err := KeepAnswer([]byte(`{"hook_event_name":"Stop","last_assistant_message":"{\"done\":true}"}`), path); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != `{"done":true}` {
		t.Fatalf("the answer is %q (%v)", b, err)
	}
	for _, raw := range []string{"", "x", `{"hook_event_name":"PreToolUse","last_assistant_message":"x"}`} {
		if KeepAnswer([]byte(raw), path) == nil {
			t.Errorf("%q: kept", raw)
		}
	}
	if KeepAnswer([]byte(`{"hook_event_name":"Stop","last_assistant_message":"x"}`), "answer.json") == nil {
		t.Error("a relative file: kept")
	}
}
