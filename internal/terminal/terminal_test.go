package terminal_test

import (
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
)

// The idle-shell test of the agents' start: nothing but the shell is in the
// foreground. A pid the backend does not know arrives as 0 (herdr's null),
// and an unknown pid never makes a pane an idle shell.
func TestIdleShellNeedsAKnownShellInTheForeground(t *testing.T) {
	for _, c := range []struct {
		p    terminal.Process
		want bool
	}{
		{terminal.Process{ShellPID: 0, ForegroundGroup: 0}, false},
		{terminal.Process{ShellPID: 100, ForegroundGroup: 0}, false},
		{terminal.Process{ShellPID: 100, ForegroundGroup: 200}, false},
		{terminal.Process{ShellPID: 100, ForegroundGroup: 100}, true},
	} {
		if got := terminal.IdleShell(c.p); got != c.want {
			t.Errorf("IdleShell(shell %d, foreground %d) = %v, want %v", c.p.ShellPID, c.p.ForegroundGroup, got, c.want)
		}
	}
}

// Run's line is one line: a line break in it (\n or \r, which a shell runs
// as a second command) is refused as invalid input, which proves nothing
// was typed, and the error does not quote the line (a command line can hold
// a value of the pane's environment). A key outside the vocabulary is
// refused the same way.
func TestALineBreakIsRefusedAsInvalidInput(t *testing.T) {
	for _, line := range []string{"", "echo hello", "claude --resume 0845dfb5", "printf 'a\\nb'"} {
		if err := terminal.CheckLine(line); err != nil {
			t.Errorf("CheckLine(%q) = %v, want nil", line, err)
		}
	}
	for _, line := range []string{"echo a\necho b", "echo token-1234\r", "\r\n", "\n"} {
		err := terminal.CheckLine(line)
		if !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("CheckLine(%q) = %v, want ErrInvalidInput", line, err)
		}
		if err != nil && strings.Contains(err.Error(), "token-1234") {
			t.Errorf("CheckLine's error quotes the line: %v", err)
		}
	}
	for _, keys := range [][]terminal.Key{{"y", "Enter"}, {}} {
		if err := terminal.CheckKeys(keys...); !errors.Is(err, terminal.ErrInvalidInput) {
			t.Errorf("CheckKeys(%q) = %v, want ErrInvalidInput", keys, err)
		}
	}
}

// Every key magnum sends today is in the vocabulary, in magnum's spelling:
// Claude's exit keys ("/", "e", "x", "i", "t", "enter"), the trust dialog's
// "up" and "down", a round's "esc", the composer's "ctrl+u", an interrupt's
// "ctrl+c" and a shell's "ctrl+d". Another backend's spelling ("Enter",
// "escape"), a word, a space and a broken ctrl combination are not.
func TestValidKeyTakesEveryKeyMagnumSendsToday(t *testing.T) {
	for _, k := range []terminal.Key{"enter", "esc", "up", "down", "ctrl+c", "ctrl+u", "ctrl+d", "/", "e", "x", "i", "t", "1", "y", "é",
		terminal.KeyEnter, terminal.KeyEsc, terminal.KeyUp, terminal.KeyDown, terminal.KeyCtrlC, terminal.KeyCtrlU} {
		if !terminal.ValidKey(k) {
			t.Errorf("ValidKey(%q) = false, want true", k)
		}
	}
	for _, k := range []terminal.Key{"", " ", "Enter", "escape", "hello", "ctrl+", "ctrl+cc", "ctrl+1", "\x03", "ctrl+C"} {
		if terminal.ValidKey(k) {
			t.Errorf("ValidKey(%q) = true, want false", k)
		}
	}
	if err := terminal.CheckKeys("y", "Enter"); err == nil || !strings.Contains(err.Error(), `"Enter"`) {
		t.Errorf("CheckKeys(y, Enter) = %v, want an error naming Enter", err)
	}
	if err := terminal.CheckKeys(terminal.KeyCtrlC, "y", terminal.KeyEnter); err != nil {
		t.Errorf("CheckKeys(ctrl+c, y, enter) = %v", err)
	}
	if err := terminal.CheckKeys(); err == nil {
		t.Error("CheckKeys() of no key = nil, want an error: there is nothing to press")
	}
}

// The registry's kv herdr.panes record, as every build wrote it, names no
// backend: it reads as a herdr endpoint, and an endpoint that names none
// writes the record as before.
func TestAHerdrPanesRecordDecodesAsAHerdrEndpoint(t *testing.T) {
	var ep terminal.Endpoint
	if err := json.Unmarshal([]byte(`{"name":"reviews","socket":"/tmp/x.sock"}`), &ep); err != nil {
		t.Fatal(err)
	}
	if ep.Name != "reviews" || ep.Socket != "/tmp/x.sock" || ep.BackendName() != terminal.BackendHerdr || terminal.BackendHerdr != "herdr" {
		t.Fatalf("decoded %+v, backend %q; want reviews on /tmp/x.sock, herdr", ep, ep.BackendName())
	}
	b, err := json.Marshal(terminal.Endpoint{Name: "reviews", Socket: "/tmp/x.sock"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"name":"reviews","socket":"/tmp/x.sock"}` {
		t.Fatalf("marshaled %s, want the herdr.panes record with no backend key", b)
	}
	if got := (terminal.Endpoint{Backend: "rex"}).BackendName(); got != "rex" {
		t.Fatalf("BackendName() of a rex endpoint = %q", got)
	}
}

// The seam and its adapters import no daemon: the contract only the standard
// library, the fake and the suite only the contract, the bridge (herdrshim:
// agents.Herdr over any backend) only the contract and herdr's types, and
// every other package under internal/terminal (an adapter: herdrterm today)
// only the contract and a backend's client. The test walks the tree, so a new
// adapter is held to the rule without a new row. (depguard is off: this test
// is the guard.)
func TestTheSeamImportsNoDaemon(t *testing.T) {
	const module = "github.com/zhuravel/magnum/"
	clients := []string{"internal/herdr"} // the backends' clients, which an adapter may import
	allowed := func(dir string) []string {
		switch dir {
		case ".":
			return nil
		case "terminaltest":
			return []string{"internal/terminal"}
		case "herdrshim":
			return []string{"internal/terminal", "internal/herdr"}
		}
		return append([]string{"internal/terminal"}, clients...)
	}
	dirs := packageDirs(t)
	for _, want := range []string{".", "terminaltest", "herdrterm", "herdrshim"} {
		if !slices.Contains(dirs, want) {
			t.Fatalf("the walk found the packages %q, without %s", dirs, want)
		}
	}
	for _, dir := range dirs {
		for _, imp := range imports(t, dir) {
			path, err := strconv.Unquote(imp)
			if err != nil {
				t.Fatal(err)
			}
			if first, _, _ := strings.Cut(path, "/"); !strings.Contains(first, ".") {
				continue // the standard library
			}
			if !strings.HasPrefix(path, module) || !slices.Contains(allowed(dir), strings.TrimPrefix(path, module)) {
				t.Errorf("%s imports %s; it may import only the standard library and %v", dir, path, allowed(dir))
			}
		}
	}
}

// packageDirs are the directories under internal/terminal, this one too
// ("."), that hold a package's non-test Go files; testdata and the
// directories go build ignores are left out.
func packageDirs(t *testing.T) []string {
	t.Helper()
	var dirs []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if name := d.Name(); path != "." && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
			return filepath.SkipDir
		}
		files, err := filepath.Glob(filepath.Join(path, "*.go"))
		if err != nil {
			return err
		}
		if slices.ContainsFunc(files, func(f string) bool { return !strings.HasSuffix(f, "_test.go") }) {
			dirs = append(dirs, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return dirs
}

// imports lists the imports of the non-test Go files of dir.
func imports(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	read := 0
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		read++
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		pf, err := parser.ParseFile(fset, f, src, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range pf.Imports {
			out = append(out, imp.Path.Value)
		}
	}
	if read == 0 {
		t.Fatalf("no Go files in %s", dir)
	}
	return out
}
