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

// Run's line is one line with no control character, not only one without a
// line break: a control byte can run a second command or change the line
// before Enter (^O is accept-line in zsh and bash, ESC [201~ ends a
// bracketed paste, ^C and ^U throw the line away), and a C1 control as UTF-8
// does the same where the terminal reads it as one. Tab, the space and every
// other character, non-ASCII letters, a joiner (U+200D) and a line separator
// (U+2028), which no terminal reads as a control, pass. A refusal is ErrInvalidInput, which
// proves nothing was typed; it says where the byte is and, for a control
// byte, its value in hex, never the line (it can hold a value of the pane's
// environment) and never the value of a byte that is part of the text.
func TestALineWithAControlByteIsRefusedAsInvalidInput(t *testing.T) {
	for _, c := range []struct{ name, line string }{
		{"empty", ""},
		{"a plain line", "echo hello"},
		{"spaces, quotes and non-ASCII letters", `echo "it's é ü ж" 'a b'`},
		{"a tab", "echo a\tb"},
		{"the backslash escapes, as text", `printf 'a\nb\x0f'`},
		{"the last printable ASCII, ~", "echo ~"},
		{"the first character past the C1 controls, U+00A0", "echo a\u00a0b"},
		{"a valid U+FFFD", "echo \ufffd"},
		{"a zero-width joiner, U+200D", "echo a\u200db"},
		{"a line separator, U+2028, no line break to a terminal", "echo a\u2028b"},
	} {
		if err := terminal.CheckLine(c.line); err != nil {
			t.Errorf("%s: CheckLine(%q) = %v, want nil", c.name, c.line, err)
		}
	}
	const secret = "token-1234"
	for _, c := range []struct {
		name string
		bad  string // put after "echo token-1234 ", byte 16
		want string // what the error says of the byte
	}{
		{"a line feed", "\n", "0x0a"},
		{"a carriage return", "\r", "0x0d"},
		{"a null", "\x00", "0x00"},
		{"^C", "\x03", "0x03"},
		{"^O, accept-line", "\x0f", "0x0f"},
		{"^U", "\x15", "0x15"},
		{"the last C0 byte", "\x1f", "0x1f"},
		{"escape", "\x1b", "0x1b"},
		{"the end of a bracketed paste", "\x1b[201~", "0x1b"},
		{"delete", "\x7f", "0x7f"},
		{"the first C1 control, U+0080", "\u0080", "U+0080"},
		{"the CSI C1 control, U+009B", "\u009b", "U+009B"},
		{"the last C1 control, U+009F", "\u009f", "U+009F"},
		{"a byte that starts no UTF-8 character", "\xff", ""},
		{"a Latin-1 é", "\xe9", ""},
		{"a truncated character", "\xc3", ""},
		{"an overlong NUL", "\xc0\x80", ""},
	} {
		line := "echo " + secret + " " + c.bad + " tail"
		err := terminal.CheckLine(line)
		if !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("%s: CheckLine(%q) = %v, want ErrInvalidInput alone", c.name, line, err)
			continue
		}
		msg := err.Error()
		if strings.Contains(msg, secret) || strings.Contains(msg, "tail") || strings.Contains(msg, "echo") {
			t.Errorf("%s: CheckLine's error quotes the line: %v", c.name, err)
		}
		if !strings.Contains(msg, "byte 16 of "+strconv.Itoa(len(line))) {
			t.Errorf("%s: the error %q does not say where the byte is (byte 16 of %d)", c.name, msg, len(line))
		}
		switch {
		case c.want != "" && !strings.Contains(msg, c.want):
			t.Errorf("%s: the error %q does not give the control byte's value %s", c.name, msg, c.want)
		case c.want == "" && (strings.Contains(msg, "0x") || strings.Contains(msg, "U+") || !strings.Contains(msg, "UTF-8")):
			t.Errorf("%s: the error %q should say the text is not valid UTF-8, with no value of a byte that is text", c.name, msg)
		}
	}
}

// A line magnum types into a shell goes after exactly one space, its own
// leading spaces left out, and is a line Run takes.
func TestSpaceFirstPutsOneSpaceBeforeALine(t *testing.T) {
	for line, want := range map[string]string{"echo hi": " echo hi", " echo hi": " echo hi", "   echo  hi ": " echo  hi ", "": " "} {
		got := terminal.SpaceFirst(line)
		if got != want {
			t.Errorf("SpaceFirst(%q) = %q, want %q", line, got, want)
		}
		if err := terminal.CheckLine(got); err != nil {
			t.Errorf("CheckLine(%q) = %v, want nil", got, err)
		}
	}
}

// Send's text is a prompt: it may hold line breaks (\n) and tabs, and every
// character with no control in it, since it goes as one paste and then one
// Enter. Refused, as ErrInvalidInput that proves nothing was typed, are an
// empty text (Send would press Enter alone, which answers a dialog), \r (a
// line break is \n; \r is Enter), every other control byte (ESC [201~ ends
// a bracketed paste early, so the rest would run as typed), DEL, the C1
// controls and text that is not valid UTF-8. The error says where the byte
// is and its value, never the text.
func TestATextWithAControlByteOtherThanALineBreakOrTabIsRefused(t *testing.T) {
	for _, text := range []string{"x", "Review PR #12 at 4f2a91c.\nRead the diff first.\n\n\tThen the tests.", "line\n", `it's é ü ж "q"`,
		"a b", "�", "\u200d "} {
		if err := terminal.CheckText(text); err != nil {
			t.Errorf("CheckText(%q) = %v, want nil", text, err)
		}
	}
	if err := terminal.CheckText(""); !errors.Is(err, terminal.ErrInvalidInput) {
		t.Errorf("CheckText(\"\") = %v, want ErrInvalidInput: an Enter alone answers a dialog", err)
	}
	const secret = "token-1234"
	for _, c := range []struct{ name, bad, want string }{
		{"a carriage return", "\r", "0x0d"},
		{"a CRLF", "\r\n", "0x0d"},
		{"a null", "\x00", "0x00"},
		{"^C", "\x03", "0x03"},
		{"^O", "\x0f", "0x0f"},
		{"escape", "\x1b", "0x1b"},
		{"the end of a bracketed paste", "\x1b[201~", "0x1b"},
		{"delete", "\x7f", "0x7f"},
		{"the CSI C1 control, U+009B", "\u009b", "U+009B"},
		{"a byte that starts no UTF-8 character", "\xff", "UTF-8"},
	} {
		text := "use " + secret + "\nnext " + c.bad + " tail"
		err := terminal.CheckText(text)
		if !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("%s: CheckText(%q) = %v, want ErrInvalidInput alone", c.name, text, err)
			continue
		}
		msg := err.Error()
		if strings.Contains(msg, secret) || strings.Contains(msg, "tail") || strings.Contains(msg, "next") {
			t.Errorf("%s: CheckText's error quotes the text: %v", c.name, err)
		}
		if !strings.Contains(msg, c.want) || !strings.Contains(msg, "byte 20 of "+strconv.Itoa(len(text))) {
			t.Errorf("%s: the error %q does not say %s at byte 20 of %d", c.name, msg, c.want, len(text))
		}
	}
}

// Split's place is Right (the zero value too) or Below; any other place is
// refused as invalid input, which a backend does before it calls anything.
func TestAnUnknownPlaceIsRefusedAsInvalidInput(t *testing.T) {
	for _, p := range []terminal.Place{"", terminal.Right, terminal.Below} {
		if err := terminal.CheckPlace(p); err != nil {
			t.Errorf("CheckPlace(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []terminal.Place{"diagonal", "Right", " below", "down"} {
		if err := terminal.CheckPlace(p); !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("CheckPlace(%q) = %v, want ErrInvalidInput alone", p, err)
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
	if ep.Scope != "" || ep.Instance != "" {
		t.Fatalf("an old record decoded with a scope or an instance: %+v", ep)
	}
}

// The record a herdr binding writes is the one every build wrote, so a build
// before the backends reads it, whether the binding names herdr or not; a
// binding of another backend names it, with its scope and instance, and
// reads back as itself.
func TestTheRecordOfABindingNamesItsBackendOffHerdrAlone(t *testing.T) {
	for _, ep := range []terminal.Endpoint{
		{Backend: terminal.BackendHerdr, Name: "reviews", Socket: "/tmp/x.sock"},
		{Name: "reviews", Socket: "/tmp/x.sock"},
	} {
		b, err := json.Marshal(ep.Recorded())
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != `{"name":"reviews","socket":"/tmp/x.sock"}` {
			t.Fatalf("the record of %+v = %s, want the herdr.panes record every build wrote", ep, b)
		}
	}
	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/tmp/rex.sock", Scope: "session:1"}
	b, err := json.Marshal(rex.Recorded())
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"backend":"rex","name":"reviews","socket":"/tmp/rex.sock","scope":"session:1"}` {
		t.Fatalf("the record of a rex binding = %s", b)
	}
	var back terminal.Endpoint
	if err := json.Unmarshal(b, &back); err != nil || back != rex {
		t.Fatalf("the rex record read back as %+v, %v; want %+v", back, err, rex)
	}
	if terminal.BackendRex != "rex" || terminal.BackendHerdrCore != "herdr-core" {
		t.Fatalf("the backends' names changed: %q, %q", terminal.BackendRex, terminal.BackendHerdrCore)
	}
}

// The binding comparison: on herdr a server is its socket, so two sessions
// on one socket are one destination, as every herdr comparison was; Rex's
// sessions and herdr-core's spaces share their server's socket, so there
// the name tells them apart, and a scope or an instance both sides know.
func TestSameComparesBindingsNotSockets(t *testing.T) {
	const sock = "/tmp/magnum/one.sock"
	herdrEP := func(name, socket string) terminal.Endpoint { return terminal.Endpoint{Name: name, Socket: socket} }
	hc := func(space string) terminal.Endpoint {
		return terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: space, Socket: sock}
	}
	rex := func(label, scope string) terminal.Endpoint {
		return terminal.Endpoint{Backend: terminal.BackendRex, Name: label, Socket: sock, Scope: scope}
	}
	for _, c := range []struct {
		name string
		a, b terminal.Endpoint
		want bool
	}{
		{"herdr: one socket, two names", herdrEP("reviews", sock), herdrEP("default", sock), true},
		{"herdr: one path spelled twice", herdrEP("reviews", sock), herdrEP("reviews", "/tmp//magnum/./one.sock"), true},
		{"herdr: two sockets, one name", herdrEP("reviews", sock), herdrEP("reviews", "/tmp/magnum/two.sock"), false},
		{"herdr: no backend is herdr's", herdrEP("reviews", sock), terminal.Endpoint{Backend: "herdr", Name: "x", Socket: sock}, true},
		{"hc: one socket, two spaces", hc("reviews"), hc("factory"), false},
		{"hc: one space", hc("reviews"), hc("reviews"), true},
		{"hc: one space, two cores", terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: sock, Instance: "c1"},
			terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: sock, Instance: "c2"}, false},
		{"hc: an instance one side knows", terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: sock, Instance: "c1"},
			hc("reviews"), true},
		{"hc: one space on two sockets", hc("reviews"), terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "reviews", Socket: "/tmp/o.sock"}, false},
		{"rex: one socket, two sessions", rex("reviews", ""), rex("factory", ""), false},
		{"rex: one label, two sessions", rex("reviews", "s1"), rex("reviews", "s2"), false},
		{"rex: a scope one side knows", rex("reviews", "s1"), rex("reviews", ""), true},
		{"two backends on one socket", herdrEP("reviews", sock), hc("reviews"), false},
		{"rex and herdr-core on one socket", rex("reviews", ""), hc("reviews"), false},
	} {
		if got := c.a.Same(c.b); got != c.want {
			t.Errorf("%s: %+v.Same(%+v) = %v, want %v", c.name, c.a, c.b, got, c.want)
		}
		if got := c.b.Same(c.a); got != c.want {
			t.Errorf("%s, the other way: %+v.Same(%+v) = %v, want %v", c.name, c.b, c.a, got, c.want)
		}
	}
}

// Two destinations are on one server when their backend and socket are
// one, whatever their names: a restart of that server ends both's programs.
func TestSameServerIsOneBackendAndOneSocket(t *testing.T) {
	const sock = "/tmp/magnum/one.sock"
	rex := func(name, socket string) terminal.Endpoint {
		return terminal.Endpoint{Backend: terminal.BackendRex, Name: name, Socket: socket}
	}
	for _, c := range []struct {
		name string
		a, b terminal.Endpoint
		want bool
	}{
		{"two Rex sessions on one socket", rex("reviews", sock), rex("factory", "/tmp/magnum//one.sock"), true},
		{"one Rex session name on two sockets", rex("reviews", sock), rex("reviews", "/tmp/magnum/two.sock"), false},
		{"two backends on one socket", rex("reviews", sock), terminal.Endpoint{Name: "reviews", Socket: sock}, false},
		{"herdr with no backend named", terminal.Endpoint{Name: "a", Socket: sock}, terminal.Endpoint{Backend: "herdr", Name: "b", Socket: sock}, true},
	} {
		if got := c.a.SameServer(c.b); got != c.want {
			t.Errorf("%s: SameServer = %v, want %v", c.name, got, c.want)
		}
	}
}

// A binding is named by its backend's word for its place, and a move between
// two herdr sessions in the words every build used ("herdr session default
// to reviews"); a move that leaves herdr names both places.
func TestABindingIsNamedByItsBackendsPlace(t *testing.T) {
	herdrDefault := terminal.Endpoint{Name: "default", Socket: "/run/herdr/herdr.sock"}
	herdrReviews := terminal.Endpoint{Backend: terminal.BackendHerdr, Name: "reviews", Socket: "/run/herdr/reviews.sock"}
	rex := terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/run/rex.sock"}
	hc := terminal.Endpoint{Backend: terminal.BackendHerdrCore, Name: "factory", Socket: "/run/hc.sock"}
	boundRex, boundHC := rex, hc
	boundRex.Scope, boundHC.Instance = "session:01a2488a-22db-7e57-b58d-58eabe301c6d", "core-7"
	for _, c := range []struct{ got, want string }{
		{herdrDefault.Where(), "herdr session default"},
		{rex.Where(), "Rex session reviews"},
		{hc.Where(), "herdr-core space factory"},
		{terminal.Between(herdrDefault, herdrReviews), "herdr session default to reviews"},
		{terminal.Between(herdrDefault, rex), "herdr session default to Rex session reviews"},
		{terminal.Between(hc, herdrReviews), "herdr-core space factory to herdr session reviews"},
		// Bridge S11: a place bound to its server's ids names them, and a
		// rebind of one place (its bound session gone, or its core's new
		// state) names the old ids.
		{boundRex.WhereBound(), "Rex session reviews (id session:01a2488a-22db-7e57-b58d-58eabe301c6d)"},
		{boundHC.WhereBound(), "herdr-core space factory (core core-7)"},
		{rex.WhereBound(), "Rex session reviews"},
		{terminal.Between(boundRex, rex), "Rex session reviews (id session:01a2488a-22db-7e57-b58d-58eabe301c6d) to Rex session reviews, bound again"},
		{terminal.Between(boundHC, hc), "herdr-core space factory (core core-7) to herdr-core space factory, bound again"},
		{terminal.Between(boundRex, hc), "Rex session reviews to herdr-core space factory"},
	} {
		if c.got != c.want {
			t.Errorf("%q, want %q", c.got, c.want)
		}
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
