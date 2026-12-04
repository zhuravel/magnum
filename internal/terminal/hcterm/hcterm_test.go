package hcterm_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/hcterm"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// herdr-core through the adapter keeps the terminal contract, its core's
// restart keeping the programs.
func TestHerdrCoreKeepsTheTerminalContract(t *testing.T) {
	terminaltest.Conformance(t, func(t *testing.T) terminaltest.Harness {
		t.Helper()
		return newFakeCore(t).harness()
	})
}

// The backend names its space, its core's socket and herdr-core, and
// herdr-core's traits (no splits; a restart of the core keeps ids and
// programs), and asks the core nothing for either. An endpoint without a
// space or a socket is refused.
func TestTheHerdrCoreBackendNamesItsSpaceAndItsTraits(t *testing.T) {
	f := newFakeCore(t)
	b, err := hcterm.New(terminal.Endpoint{Backend: "herdr", Name: "reviews", Socket: f.path})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := b.Endpoint(), (terminal.Endpoint{Backend: "herdr-core", Name: "reviews", Socket: f.path}); got != want {
		t.Fatalf("Endpoint() = %+v, want %+v", got, want)
	}
	if got := b.Traits(); got != (terminal.Traits{IDsSurviveRestart: true, ProgramsSurviveRestart: true}) {
		t.Fatalf("Traits() = %+v, want ids and programs that survive a restart, and no splits", got)
	}
	if got := f.requests(); len(got) > 0 {
		t.Fatalf("core requests %+v, want none", got)
	}
	for _, ep := range []terminal.Endpoint{{Socket: f.path}, {Name: "reviews"}} {
		if _, err := hcterm.New(ep); err == nil {
			t.Errorf("New(%+v) took an endpoint without a space or a socket", ep)
		}
	}
}

// want is one request the adapter sends: its method and params, the minted
// group id as "<group>".
type want struct {
	method string
	params map[string]any
}

// Each method is the core calls it needs, with the params it needs: a pane's
// method reads the terminal first (it must be a live terminal of the space,
// named by its address), Open and Split start the core's own shell labeled
// for the Herdr app, a close kills and then removes.
func TestEachMethodIsTheCoreCallsItNeeds(t *testing.T) {
	env := map[string]string{"MAGNUM_AGENT": "mg-talkable-5-judge"}
	dir := t.TempDir()
	get := want{"terminal.get", map[string]any{"terminal": "t1"}}
	labels := map[string]any{"herdr.space": "reviews", "herdr.tab": "<group>", "herdr.seen": "0", "magnum.group": "talkable-5"}
	for _, row := range []struct {
		name string
		call func(ctx context.Context, b *hcterm.Backend, g string) error
		want []want
	}{
		{"List", func(ctx context.Context, b *hcterm.Backend, g string) error { _, err := b.List(ctx); return err },
			[]want{{"terminal.list", map[string]any{"labels": map[string]any{"herdr.space": "reviews"}}}}},
		{"Get", func(ctx context.Context, b *hcterm.Backend, g string) error { _, err := b.Get(ctx, "t1"); return err }, []want{get}},
		{"Open", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: dir, Env: env, Focus: true})
			return err
		}, []want{{"terminal.run", map[string]any{"cwd": dir, "env": map[string]any{"MAGNUM_AGENT": "mg-talkable-5-judge"}, "labels": labels}}}},
		{"Split below", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, err := b.Split(ctx, "t1", terminal.PaneSpec{Place: terminal.Below, Cwd: dir, Env: env})
			return err
		}, []want{get, {"terminal.run", map[string]any{"cwd": dir, "env": map[string]any{"MAGNUM_AGENT": "mg-talkable-5-judge"}, "labels": labels}}}},
		{"Split right, no cwd or env", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, err := b.Split(ctx, "t1", terminal.PaneSpec{Place: terminal.Right})
			return err
		}, []want{get, {"terminal.run", map[string]any{"labels": labels}}}},
		{"Label", func(ctx context.Context, b *hcterm.Backend, g string) error { return b.Label(ctx, "t1", "judge") },
			[]want{get, {"terminal.label", map[string]any{"terminal": "t1", "labels": map[string]any{"magnum.label": "judge"}}}}},
		{"Label cleared", func(ctx context.Context, b *hcterm.Backend, g string) error { return b.Label(ctx, "t1", "") },
			[]want{get, {"terminal.label", map[string]any{"terminal": "t1", "labels": map[string]any{"magnum.label": ""}}}}},
		{"ClosePane", func(ctx context.Context, b *hcterm.Backend, g string) error { return b.ClosePane(ctx, "t1") },
			[]want{get, {"terminal.kill", map[string]any{"terminal": "t1"}}, {"terminal.rm", map[string]any{"terminal": "t1"}}}},
		{"CloseGroup", func(ctx context.Context, b *hcterm.Backend, g string) error { return b.CloseGroup(ctx, g) },
			[]want{{"terminal.list", map[string]any{"all": true, "labels": map[string]any{"herdr.space": "reviews", "herdr.tab": "<group>"}}},
				{"terminal.kill", map[string]any{"terminal": "t1"}}, {"terminal.rm", map[string]any{"terminal": "t1"}}}},
		{"Run", func(ctx context.Context, b *hcterm.Backend, g string) error { return b.Run(ctx, "t1", "echo hello") },
			[]want{get, {"terminal.send", map[string]any{"terminal": "t1", "text": "echo hello"}}}},
		{"Keys", func(ctx context.Context, b *hcterm.Backend, g string) error {
			return b.Keys(ctx, "t1", "ctrl+c", "y", "enter")
		},
			[]want{get, {"terminal.keys", map[string]any{"terminal": "t1", "keys": []any{"ctrl+c", "y", "enter"}}}}},
		{"Read recent unwrapped", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, err := b.Read(ctx, "t1", terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 80})
			return err
		}, []want{get, {"terminal.read", map[string]any{"terminal": "t1", "lines": float64(80)}}}},
		{"Read recent, no lines", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, err := b.Read(ctx, "t1", terminal.ReadSpec{Source: terminal.Recent})
			return err
		}, []want{get, {"terminal.read", map[string]any{"terminal": "t1"}}}},
		{"Read visible", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, err := b.Read(ctx, "t1", terminal.ReadSpec{Source: terminal.Visible, Lines: 80, ANSI: true})
			return err
		}, []want{get, {"terminal.read", map[string]any{"terminal": "t1"}}}},
		{"Process", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, err := b.Process(ctx, "t1")
			return err
		}, []want{get}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFakeCore(t)
			b := f.backend("reviews")
			g, root, err := b.Open(t.Context(), terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
			if err != nil || root.ID != "t1" {
				t.Fatalf("Open = %+v, %v", root, err)
			}
			f.clearRequests()
			if err := row.call(t.Context(), b, g.ID); err != nil {
				t.Fatal(err)
			}
			got := f.requests()
			if len(got) != len(row.want) {
				t.Fatalf("core requests %+v, want %d: %+v", got, len(row.want), row.want)
			}
			for i, w := range row.want {
				id := g.ID
				if row.name == "Open" { // a new tab, its id minted for it
					newTab, _ := got[i].Params["labels"].(map[string]any)["herdr.tab"].(string)
					if !strings.HasPrefix(newTab, "mg-") || newTab == g.ID {
						t.Fatalf("Open's tab %q, want a new id (the first Open's is %s)", newTab, g.ID)
					}
					id = newTab
				}
				params := replaceGroup(w.params, id)
				if got[i].Method != w.method || !reflect.DeepEqual(got[i].Params, params) {
					t.Errorf("request %d = %s %v, want %s %v", i, got[i].Method, got[i].Params, w.method, params)
				}
			}
		})
	}
}

// replaceGroup is params with "<group>" read as id, at any depth.
func replaceGroup(params map[string]any, id string) map[string]any {
	out := map[string]any{}
	for k, v := range params {
		switch x := v.(type) {
		case string:
			if x == "<group>" {
				v = id
			}
		case map[string]any:
			v = replaceGroup(x, id)
		}
		out[k] = v
	}
	return out
}

// A key outside magnum's vocabulary, one herdr-core does not press (a
// shifted sign, a letter outside ASCII), a line with a line break, an
// unknown place or an unknown source never reach the core: nothing is typed
// and the refusal says so (ErrInvalidInput, never ErrUncertain).
func TestARefusalBeforeTheCallMakesNoCoreCall(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	for _, keys := range [][]terminal.Key{{"y", "Enter"}, {"!"}, {"y", "?"}, {"é"}, {"_"}, {"Y"}} {
		err := b.Keys(ctx, "t1", keys...)
		if !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("Keys(%q) = %v, want ErrInvalidInput", keys, err)
		}
	}
	for _, line := range []string{"echo a\necho b", "echo a\r", "echo a\x0f", "echo a\x1b[201~; echo b"} {
		if err := b.Run(ctx, "t1", line); !errors.Is(err, terminal.ErrInvalidInput) {
			t.Errorf("Run(%q) = %v, want ErrInvalidInput", line, err)
		}
	}
	if _, err := b.Split(ctx, "t1", terminal.PaneSpec{Place: "diagonal"}); !errors.Is(err, terminal.ErrInvalidInput) {
		t.Errorf("Split at the place \"diagonal\" = %v, want ErrInvalidInput: Place is a hint, an unknown one still refused", err)
	}
	if _, err := b.Read(ctx, "t1", terminal.ReadSpec{Source: "scrollback"}); err == nil {
		t.Error("Read took the source \"scrollback\"")
	}
	if got := f.requests(); len(got) > 0 {
		t.Fatalf("core requests %+v, want none", got)
	}
}

// Every key magnum sends today is one herdr-core presses, in magnum's
// spelling: Claude's exit keys, the trust dialog's arrows, esc, the
// composer's ctrl+u, an interrupt's ctrl+c, a shell's ctrl+d and an option's
// digit; and the signs of a US keyboard that need no shift.
func TestEveryKeyMagnumSendsTodayIsOneTheCorePresses(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	_, root, err := b.Open(t.Context(), terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	keys := []terminal.Key{"/", "e", "x", "i", "t", "enter", "up", "down", "esc", "ctrl+u", "ctrl+c", "ctrl+d", "1", "y",
		"left", "right", "tab", "backspace", "'", ",", "-", ".", ";", "=", "[", "\\", "]", "`"}
	if err := b.Keys(t.Context(), root.ID, keys...); err != nil {
		t.Fatal(err)
	}
	if got := f.typed(root.ID); len(got) != len(keys) {
		t.Fatalf("typed %q, want the %d keys", got, len(keys))
	}
}

// classesOf names the contract's classes err is in.
func classesOf(err error) []string {
	var out []string
	for name, class := range map[string]error{
		"ErrNoServer": terminal.ErrNoServer, "ErrUnavailable": terminal.ErrUnavailable, "ErrGone": terminal.ErrGone,
		"ErrBlocked": terminal.ErrBlocked, "ErrTimeout": terminal.ErrTimeout, "ErrUncertain": terminal.ErrUncertain,
		"ErrUnsupported": terminal.ErrUnsupported, "ErrInvalidInput": terminal.ErrInvalidInput,
	} {
		if errors.Is(err, class) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// every calls each method of b on pane t1 and group g once and returns its
// error by method name.
func every(ctx context.Context, b *hcterm.Backend, g string) map[string]error {
	_, errList := b.List(ctx)
	_, errGet := b.Get(ctx, "t1")
	_, _, errOpen := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: "/tmp/example"})
	_, errSplit := b.Split(ctx, "t1", terminal.PaneSpec{Cwd: "/tmp/example"})
	_, errRead := b.Read(ctx, "t1", terminal.ReadSpec{})
	_, errProcess := b.Process(ctx, "t1")
	return map[string]error{"List": errList, "Get": errGet, "Open": errOpen, "Split": errSplit, "Read": errRead, "Process": errProcess,
		"Label": b.Label(ctx, "t1", "judge"), "ClosePane": b.ClosePane(ctx, "t1"), "CloseGroup": b.CloseGroup(ctx, g),
		"Run": b.Run(ctx, "t1", "echo hello"), "Keys": b.Keys(ctx, "t1", terminal.KeyEnter)}
}

// coreMethods are the core's methods the adapter calls.
var coreMethods = []string{"terminal.list", "terminal.get", "terminal.run", "terminal.label", "terminal.kill", "terminal.rm",
	"terminal.read", "terminal.send", "terminal.keys"}

// The core's errors, as it answers them, come through in the contract's
// class, with hc's words and kind kept (the error says the core's message,
// and errors.AsType finds the kind): a terminal not found or finished is
// gone, an unavailable machine unavailable, an unknown method unsupported,
// and the kinds with no class (a bad param, a cwd it cannot start a shell
// in, a terminal still live, a name taken) keep none. An answer of the core
// never makes input uncertain, as the core checks a request before it types
// any of it: a first call of Run and Keys (the terminal's read) never makes
// it uncertain either.
func TestTheCoresErrorsGainOneClassAndKeepTheirWords(t *testing.T) {
	for _, c := range []struct {
		name, line, words string
		want              []string
	}{
		{"not_found", `{"error":{"code":-32000,"data":{"hint":"see ` + "`hc ls --all`" + `","kind":"not_found"},"message":"no terminal \"t1\""},"id":1,"jsonrpc":"2.0"}`,
			`no terminal "t1"`, []string{"ErrGone"}},
		{"finished", `{"error":{"code":-32000,"data":{"hint":"hc read t1","kind":"finished"},"message":"t1 has finished"},"id":1,"jsonrpc":"2.0"}`,
			"t1 has finished", []string{"ErrGone"}},
		{"unavailable", `{"error":{"code":-32000,"data":{"kind":"unavailable"},"message":"unavailable"},"id":1,"jsonrpc":"2.0"}`,
			"unavailable", []string{"ErrUnavailable"}},
		{"unknown_method", `{"error":{"code":-32601,"data":{"hint":"see ` + "`hc schema`" + `","kind":"unknown_method"},"message":"unknown method \"terminal.get\""},"id":1,"jsonrpc":"2.0"}`,
			`unknown method "terminal.get"`, []string{"ErrUnsupported"}},
		{"invalid_params", `{"error":{"code":-32602,"data":{"hint":"see ` + "`hc schema`" + `","kind":"invalid_params"},"message":"invalid value: integer ` + "`-1`" + `, expected usize"},"id":1,"jsonrpc":"2.0"}`,
			"expected usize", nil},
		{"spawn_failed", `{"error":{"code":-32000,"data":{"hint":"check the program name and cwd","kind":"spawn_failed"},"message":"cannot start \"/bin/zsh\": No such file or directory (os error 2)"},"id":1,"jsonrpc":"2.0"}`,
			"cannot start", nil},
		{"live", `{"error":{"code":-32000,"data":{"hint":"kill it first: hc kill t1","kind":"live"},"message":"t1 is still running"},"id":1,"jsonrpc":"2.0"}`,
			"t1 is still running", nil},
		{"name_taken", `{"error":{"code":-32000,"data":{"hint":"pick another name, or kill the one holding it","kind":"name_taken"},"message":"a live terminal is already named \"judge\""},"id":1,"jsonrpc":"2.0"}`,
			`already named "judge"`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCore(t)
			b := f.backend("reviews")
			for _, m := range coreMethods {
				f.fail(m, fakeAnswer{line: c.line})
			}
			for m, err := range every(t.Context(), b, "mg-1") {
				if err == nil {
					t.Errorf("%s = nil, want the core's %s", m, c.name)
					continue
				}
				if got := classesOf(err); !slices.Equal(got, c.want) {
					t.Errorf("%s = %v in %v, want %v", m, err, got, c.want)
				}
				if !strings.Contains(err.Error(), c.words) {
					t.Errorf("%s = %q, want the core's words %q", m, err.Error(), c.words)
				}
				if want := "(kind " + c.name + ")"; !strings.HasSuffix(err.Error(), want) {
					t.Errorf("%s = %q, want the core's kind after its words, %s", m, err.Error(), want)
				}
			}
		})
	}
}

// What the core answers to the input itself. Only a kind hc checks before it
// types proves that nothing was typed: a blocked program (ErrBlocked), a
// terminal gone or finished meanwhile (ErrGone), bad params, a status that
// does not match, a config error, an unknown machine, an unknown method. Any
// other kind may come after typing (a cancelled send, an unavailable core, a
// kind hc adds later, none at all), and so may an answer that cannot be read:
// ErrUncertain beside the kind's own class.
func TestTheCoresAnswerToInputSaysWhetherItMayHaveArrived(t *testing.T) {
	for _, c := range []struct {
		name, line string
		want       []string
	}{
		{"blocked", `{"error":{"code":-32000,"data":{"hint":"typing would answer its dialog; read its screen first (hc read t1), or --force","kind":"blocked"},"message":"t1 is blocked (permission)"},"id":1,"jsonrpc":"2.0"}`,
			[]string{"ErrBlocked"}},
		{"finished", `{"error":{"code":-32000,"data":{"hint":"hc read t1","kind":"finished"},"message":"t1 has finished"},"id":1,"jsonrpc":"2.0"}`,
			[]string{"ErrGone"}},
		{"cancelled", `{"error":{"code":-32000,"data":{"kind":"cancelled"},"message":"cancelled"},"id":1,"jsonrpc":"2.0"}`,
			[]string{"ErrUncertain"}},
		{"invalid_params", `{"error":{"code":-32602,"data":{"hint":"see ` + "`hc schema`" + `","kind":"invalid_params"},"message":"unknown key \"!\" (try enter, esc, up, ctrl+c, alt+x, f5, a)"},"id":1,"jsonrpc":"2.0"}`,
			nil},
		{"not_found", `{"error":{"code":-32000,"data":{"hint":"see ` + "`hc ls --all`" + `","kind":"not_found"},"message":"no terminal \"t1\""},"id":1,"jsonrpc":"2.0"}`,
			[]string{"ErrGone"}},
		{"status_mismatch", `{"error":{"code":-32000,"data":{"hint":"hc get t1","kind":"status_mismatch"},"message":"t1 is working, not idle"},"id":1,"jsonrpc":"2.0"}`,
			nil},
		{"config", `{"error":{"code":-32000,"data":{"hint":"check config.toml","kind":"config"},"message":"config.toml: invalid draft_wait"},"id":1,"jsonrpc":"2.0"}`,
			nil},
		{"machine_unknown", `{"error":{"code":-32000,"data":{"hint":"hc machine ls","kind":"machine_unknown"},"message":"no machine \"staging-a\""},"id":1,"jsonrpc":"2.0"}`,
			nil},
		{"unknown_method", `{"error":{"code":-32601,"data":{"hint":"see ` + "`hc schema`" + `","kind":"unknown_method"},"message":"unknown method \"terminal.send\""},"id":1,"jsonrpc":"2.0"}`,
			[]string{"ErrUnsupported"}},
		{"unavailable", `{"error":{"code":-32000,"data":{"kind":"unavailable"},"message":"unavailable"},"id":1,"jsonrpc":"2.0"}`,
			[]string{"ErrUnavailable", "ErrUncertain"}},
		{"a kind hc may add later", `{"error":{"code":-32000,"data":{"hint":"try again","kind":"draft_lost"},"message":"the draft was lost"},"id":1,"jsonrpc":"2.0"}`,
			[]string{"ErrUncertain"}},
		{"an error with no kind", `{"error":{"code":-32603,"message":"internal error"},"id":1,"jsonrpc":"2.0"}`,
			[]string{"ErrUncertain"}},
		{"a line that is not JSON", `{"id":1,"jsonrpc":"2.0","result":`, []string{"ErrUncertain"}},
		{"an answer to another request", `{"id":99,"jsonrpc":"2.0","result":{}}`, []string{"ErrUncertain"}},
		{"neither a result nor an error", `{"id":1,"jsonrpc":"2.0"}`, []string{"ErrUncertain"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCore(t)
			b := f.backend("reviews")
			if _, _, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()}); err != nil {
				t.Fatal(err)
			}
			f.fail("terminal.send", fakeAnswer{line: c.line})
			f.fail("terminal.keys", fakeAnswer{line: c.line})
			for m, err := range map[string]error{"Run": b.Run(t.Context(), "t1", "echo hello"), "Keys": b.Keys(t.Context(), "t1", "y")} {
				if got := classesOf(err); err == nil || !slices.Equal(got, c.want) {
					t.Errorf("%s = %v in %v, want %v", m, err, got, c.want)
				}
			}
		})
	}
}

// The socket: no file or a file no core is bound to is no server (and
// unavailable), a socket the process may not open is unavailable alone; a
// call that runs out of time is a timeout, a connection the core closes with
// no answer unavailable. Before the request goes out nothing can be typed;
// after it, a send or keys that got no answer may have been typed.
func TestTheSocketsFailuresSayWhetherInputMayHaveArrived(t *testing.T) {
	ctx := t.Context()
	t.Run("no socket", func(t *testing.T) {
		f := newFakeCore(t)
		f.stop()
		for m, err := range every(ctx, f.backend("reviews"), "mg-1") {
			if got := classesOf(err); !slices.Equal(got, []string{"ErrNoServer", "ErrUnavailable"}) {
				t.Errorf("%s = %v in %v, want no server", m, err, got)
			}
		}
	})
	t.Run("a stale socket", func(t *testing.T) {
		path := filepath.Join(shortTempDir(t), "reviews.sock")
		ln, err := listenUnix(path)
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		ln.Close()
		b, err := hcterm.New(terminal.Endpoint{Name: "reviews", Socket: path})
		if err != nil {
			t.Fatal(err)
		}
		for m, err := range every(ctx, b, "mg-1") {
			if got := classesOf(err); !slices.Equal(got, []string{"ErrNoServer", "ErrUnavailable"}) {
				t.Errorf("%s = %v in %v, want no server", m, err, got)
			}
		}
	})
	t.Run("a core that accepts nothing", func(t *testing.T) {
		// A core that runs but no longer accepts (a stalled accept loop, a
		// stopped process) refuses a dial once its queue is full, as a stale
		// socket does (macOS answers ECONNREFUSED); its terminals live on.
		path := filepath.Join(shortTempDir(t), "reviews.sock")
		ln, err := listenUnix(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() }) // never accepts
		for range 4096 {
			c, err := net.DialTimeout("unix", path, time.Second)
			if err != nil {
				break // the queue is full
			}
			c.Close() // an unaccepted connection stays queued after the client closes it
		}
		b, err := hcterm.New(terminal.Endpoint{Name: "reviews", Socket: path})
		if err != nil {
			t.Fatal(err)
		}
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		for m, err := range every(short, b, "mg-1") {
			if got := classesOf(err); errors.Is(err, terminal.ErrNoServer) || errors.Is(err, terminal.ErrUncertain) || !errors.Is(err, terminal.ErrUnavailable) && !errors.Is(err, terminal.ErrTimeout) {
				t.Errorf("%s = %v in %v, want unavailable (or a timeout) and never no server: the core runs", m, err, got)
			}
		}
	})
	t.Run("no permission", func(t *testing.T) {
		f := newFakeCore(t)
		dir := filepath.Dir(f.path)
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o700) })
		for m, err := range every(ctx, f.backend("reviews"), "mg-1") {
			if got := classesOf(err); !slices.Equal(got, []string{"ErrUnavailable"}) {
				t.Errorf("%s = %v in %v, want unavailable alone: a core may be up", m, err, got)
			}
		}
	})
	// A call its context ends keeps the context's error in the chain, as
	// herdr's client and the contract's fake do: callers tell a cancel from a
	// failure by errors.Is(err, context.Canceled).
	for _, c := range []struct {
		name   string
		answer fakeAnswer
		cancel bool
		read   []string // the classes of a read that fails so
		input  []string // of a send or keys that fails so
		ctxErr error    // the context's error, kept in the chain
	}{
		{"no answer in time", fakeAnswer{hang: true}, false, []string{"ErrTimeout"}, []string{"ErrTimeout", "ErrUncertain"}, context.DeadlineExceeded},
		{"a cancel", fakeAnswer{hang: true}, true, nil, []string{"ErrUncertain"}, context.Canceled},
		{"the connection closed", fakeAnswer{drop: true}, false, []string{"ErrUnavailable"}, []string{"ErrUnavailable", "ErrUncertain"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCore(t)
			b := f.backend("reviews")
			if _, _, err := b.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()}); err != nil {
				t.Fatal(err)
			}
			for _, m := range []string{"terminal.read", "terminal.send", "terminal.keys"} {
				f.fail(m, c.answer)
			}
			call := func(do func(context.Context) error) error {
				cctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
				if c.cancel {
					cctx, cancel = context.WithCancel(ctx)
					time.AfterFunc(50*time.Millisecond, cancel)
				}
				defer cancel()
				return do(cctx)
			}
			errRead := call(func(ctx context.Context) error { _, err := b.Read(ctx, "t1", terminal.ReadSpec{}); return err })
			if got := classesOf(errRead); errRead == nil || !slices.Equal(got, c.read) {
				t.Errorf("Read = %v in %v, want %v", errRead, got, c.read)
			}
			if c.ctxErr != nil && !errors.Is(errRead, c.ctxErr) {
				t.Errorf("Read = %v, want %v kept in the chain", errRead, c.ctxErr)
			}
			for m, err := range map[string]error{
				"Run":  call(func(ctx context.Context) error { return b.Run(ctx, "t1", "echo hello") }),
				"Keys": call(func(ctx context.Context) error { return b.Keys(ctx, "t1", "y") }),
			} {
				if got := classesOf(err); err == nil || !slices.Equal(got, c.input) {
					t.Errorf("%s = %v in %v, want %v", m, err, got, c.input)
				}
				if c.ctxErr != nil && !errors.Is(err, c.ctxErr) {
					t.Errorf("%s = %v, want %v kept in the chain", m, err, c.ctxErr)
				}
			}
		})
	}
	// A context that ended before the dial: nothing was sent, so no call is
	// uncertain, and each keeps the context's error.
	for _, c := range []struct {
		name   string
		ctx    func() context.Context
		want   []string
		ctxErr error
	}{
		{"a dial with a cancelled context", func() context.Context {
			cctx, cancel := context.WithCancel(ctx)
			cancel()
			return cctx
		}, nil, context.Canceled},
		{"a dial past the context's deadline", func() context.Context {
			cctx, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
			t.Cleanup(cancel)
			return cctx
		}, []string{"ErrTimeout"}, context.DeadlineExceeded},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCore(t)
			for m, err := range every(c.ctx(), f.backend("reviews"), "mg-1") {
				if got := classesOf(err); err == nil || !slices.Equal(got, c.want) || !errors.Is(err, c.ctxErr) {
					t.Errorf("%s = %v in %v, want %v and %v kept in the chain", m, err, got, c.want, c.ctxErr)
				}
			}
			if reqs := f.requests(); len(reqs) > 0 {
				t.Errorf("the core got %v, want nothing", reqs)
			}
		})
	}
	t.Run("the core stops between the terminal's read and the send", func(t *testing.T) {
		f := newFakeCore(t)
		b := f.backend("reviews")
		if _, _, err := b.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		f.fail("terminal.get", fakeAnswer{stopAfter: true})
		if err := b.Run(ctx, "t1", "echo hello"); !slices.Equal(classesOf(err), []string{"ErrNoServer", "ErrUnavailable"}) {
			t.Fatalf("Run = %v in %v, want no server and nothing typed", err, classesOf(err))
		}
	})
}

// List is the endpoint's space alone: another space's terminals of the same
// core are not its panes, and no call of its reaches them (gone). A terminal
// of the space with no tab is a pane with no group, and no group is made up
// for it; a tab someone else made (the Herdr app's own) is a group with no
// label.
func TestAnEndpointIsItsSpaceAlone(t *testing.T) {
	f := newFakeCore(t)
	reviews, factory := f.backend("reviews"), f.backend("factory")
	ctx := t.Context()
	g, r, err := reviews.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	fg, fr, err := factory.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	loose := f.runAs("", map[string]string{"herdr.space": "reviews"})
	apps := f.runAs("", map[string]string{"herdr.space": "reviews", "herdr.tab": "7"})
	f.runAs("", map[string]string{"magnum.label": "judge"})
	v, err := reviews.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := terminal.View{
		Groups: []terminal.Group{{ID: g.ID, Label: "talkable-5"}, {ID: "7"}},
		Panes:  []terminal.Pane{r, {ID: loose}, {ID: apps, Group: "7"}},
	}
	for i := range v.Panes { // the core's live facts, which the test does not pin
		v.Panes[i].Cwd, v.Panes[i].ForegroundCwd, v.Panes[i].Title = "", "", ""
	}
	want.Panes[0].Cwd, want.Panes[0].Title = "", ""
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("List of reviews\n got %+v\nwant %+v", v, want)
	}
	if _, err := reviews.Get(ctx, fr.ID); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Get of factory's pane on reviews = %v, want ErrGone", err)
	}
	if err := reviews.Run(ctx, fr.ID, "echo hello"); !errors.Is(err, terminal.ErrGone) || len(f.typed(fr.ID)) > 0 {
		t.Errorf("Run of factory's pane on reviews = %v, typed %q; want ErrGone and nothing typed", err, f.typed(fr.ID))
	}
	if err := reviews.ClosePane(ctx, fr.ID); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("ClosePane of factory's pane on reviews = %v, want ErrGone", err)
	}
	if err := reviews.CloseGroup(ctx, fg.ID); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("CloseGroup of factory's group on reviews = %v, want ErrGone", err)
	}
	if fv, err := factory.List(ctx); err != nil || len(fv.Panes) != 1 || fv.Panes[0].ID != fr.ID {
		t.Fatalf("factory's List after reviews' calls = %+v, %v; want its pane %s, untouched", fv, err, fr.ID)
	}
	// A core that answers more than the label filter asked for (one that
	// ignores it) still shows reviews its own space alone.
	f.fail("terminal.list", fakeAnswer{line: `{"id":1,"jsonrpc":"2.0","result":{"terminals":[` +
		`{"address":"t9","cwd":"/tmp","labels":{"herdr.space":"factory","herdr.tab":"mg-x"},"pid":4200,"state":"live","title":""},` +
		`{"address":"t10","cwd":"/tmp","labels":{"herdr.tab":"mg-y"},"pid":4201,"state":"live","title":""}]}}`})
	if v, err := reviews.List(ctx); err != nil || len(v.Panes)+len(v.Groups) != 0 {
		t.Errorf("List of reviews from an answer of other spaces' terminals = %+v, %v; want nothing", v, err)
	}
}

// A pane's id is the terminal's address, never its name: hc finds a terminal
// by either, so a name (another client's: the adapter names none) reaches no
// terminal through the adapter, and nothing is typed into it.
func TestAnIdIsATerminalsAddressNeverItsName(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	addr := f.runAs("judge", map[string]string{"herdr.space": "reviews", "herdr.tab": "mg-1"})
	if _, err := b.Get(ctx, "judge"); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Get(judge) = %v, want ErrGone", err)
	}
	if err := b.Run(ctx, "judge", "echo hello"); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Run(judge) = %v, want ErrGone", err)
	}
	if err := b.Keys(ctx, "judge", "y"); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Keys(judge) = %v, want ErrGone", err)
	}
	if err := b.ClosePane(ctx, "judge"); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("ClosePane(judge) = %v, want ErrGone", err)
	}
	if _, err := b.Get(ctx, ""); !errors.Is(err, terminal.ErrGone) {
		t.Errorf(`Get("") = %v, want ErrGone`, err)
	}
	if got := f.typed(addr); len(got) > 0 {
		t.Fatalf("typed %q into the terminal named judge", got)
	}
	if p, err := b.Get(ctx, addr); err != nil || p.ID != addr {
		t.Fatalf("Get(%s) = %+v, %v; want the terminal by its address", addr, p, err)
	}
}

// A terminal whose program finished on its own (a shell that exited) is gone
// to every call and not listed; closing it removes what the core kept of it.
// A group whose terminals all finished is gone, and closing it removes them.
func TestAFinishedTerminalIsGone(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	g2, other, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-6", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.exit(root.ID)
	id := root.ID
	_, errGet := b.Get(ctx, id)
	_, errRead := b.Read(ctx, id, terminal.ReadSpec{})
	_, errProcess := b.Process(ctx, id)
	_, errSplit := b.Split(ctx, id, terminal.PaneSpec{Cwd: t.TempDir()})
	errs := map[string]error{"Get": errGet, "Read": errRead, "Process": errProcess, "Split": errSplit,
		"Label": b.Label(ctx, id, "judge"), "Run": b.Run(ctx, id, "echo hello"), "Keys": b.Keys(ctx, id, terminal.KeyEnter)}
	for m, err := range errs {
		if !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("%s of a finished terminal = %v, want ErrGone", m, err)
		}
	}
	v, err := b.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := []terminal.Group{{ID: g2.ID, Label: "talkable-6"}}; len(v.Panes) != 1 || v.Panes[0].ID != other.ID || !reflect.DeepEqual(v.Groups, want) {
		t.Fatalf("List = %+v, want the live %s and its group alone", v, other.ID)
	}
	if err := b.ClosePane(ctx, id); !errors.Is(err, terminal.ErrGone) || f.find(id) != nil {
		t.Fatalf("ClosePane of a finished terminal = %v, kept %v; want ErrGone and the terminal removed", err, f.find(id) != nil)
	}
	if got := f.typed(id); len(got) > 0 {
		t.Fatalf("typed %q into a finished terminal", got)
	}
	f.exit(other.ID)
	if err := b.CloseGroup(ctx, g2.ID); !errors.Is(err, terminal.ErrGone) || f.find(other.ID) != nil {
		t.Fatalf("CloseGroup of a group whose terminals finished = %v, kept %v; want ErrGone and none kept", err, f.find(other.ID) != nil)
	}
	if err := b.CloseGroup(ctx, g.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("CloseGroup of a group closed already = %v, want ErrGone", err)
	}
}

// listenUnix listens on path, a Unix socket.
func listenUnix(path string) (*net.UnixListener, error) {
	return net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
}

// A pane's status is its program's own OSC 7501 report as hc keeps it: the
// protocol's five states as they are, a word outside them unknown, none
// when it reports none; its app is the program, and its kind only that of a
// blocked program. List and Get agree.
func TestStatusIsTheProgramsOwnReport(t *testing.T) {
	for _, c := range []struct {
		status      map[string]any
		program     string
		st          terminal.Status
		kind        string
		description string
	}{
		{nil, "", "", "", "none reported"},
		{map[string]any{"app": "claude", "msg": "Reviewing PR 101", "progress": 40, "state": "working"}, "claude", terminal.StatusWorking, "", "working"},
		{map[string]any{"app": "claude", "kind": "permission", "msg": "Approve running tests?", "state": "blocked"}, "claude", terminal.StatusBlocked, "permission", "blocked, a permission"},
		{map[string]any{"app": "fake", "state": "blocked"}, "fake", terminal.StatusBlocked, "", "blocked, no kind"},
		{map[string]any{"app": "codex", "msg": "Review posted", "state": "done", "kind": "question"}, "codex", terminal.StatusDone, "", "done, a stray kind"},
		{map[string]any{"app": "codex", "msg": "gh failed", "state": "error"}, "codex", terminal.StatusError, "", "error"},
		{map[string]any{"app": "codex", "state": "idle"}, "codex", terminal.StatusIdle, "", "idle"},
		{map[string]any{"app": "codex", "state": "thinking"}, "codex", terminal.StatusUnknown, "", "a word outside the protocol"},
	} {
		t.Run(c.description, func(t *testing.T) {
			f := newFakeCore(t)
			b := f.backend("reviews")
			_, root, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			f.setStatus(root.ID, c.status)
			p, err := b.Get(t.Context(), root.ID)
			if err != nil {
				t.Fatal(err)
			}
			v, err := b.List(t.Context())
			if err != nil || len(v.Panes) != 1 {
				t.Fatalf("List = %+v, %v", v, err)
			}
			for _, q := range []terminal.Pane{p, v.Panes[0]} {
				if q.Program != c.program || q.Status != c.st || q.Kind != c.kind {
					t.Errorf("pane = program %q, status %q, kind %q; want %q, %q, %q", q.Program, q.Status, q.Kind, c.program, c.st, c.kind)
				}
			}
		})
	}
}

// A read: visible is the screen alone; a recent read the last lines asked
// for, from the history above the screen, unwrapped and with no escapes
// whatever ANSI says; with no lines hc's default, the screen. The revision
// moves when the text does. Truncated says the core no longer keeps lines
// the read asked for.
func TestAReadIsTheScreenOrTheLastLinesAskedFor(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	_, root, err := b.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for i := range fakeRows + 30 {
		lines = append(lines, "row-"+strings.Repeat("x", i%3)+string(rune('a'+i%26)))
	}
	f.print(root.ID, strings.Join(lines, "\n"))
	read := func(rs terminal.ReadSpec) terminal.Screen {
		t.Helper()
		s, err := b.Read(ctx, root.ID, rs)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	screen := strings.Join(lines[30:], "\n")
	if s := read(terminal.ReadSpec{Source: terminal.Visible}); s.Text != screen || s.Truncated {
		t.Fatalf("visible = %d bytes, truncated %v; want the screen's %d", len(s.Text), s.Truncated, len(screen))
	}
	for _, rs := range []terminal.ReadSpec{{Source: terminal.Recent, Lines: 3, ANSI: true}, {Source: terminal.RecentUnwrapped, Lines: 3}, {Lines: 3}} {
		if s := read(rs); s.Text != strings.Join(lines[len(lines)-3:], "\n") || s.Truncated {
			t.Errorf("Read(%+v) = %q, truncated %v; want the last 3 lines", rs, s.Text, s.Truncated)
		}
	}
	if s := read(terminal.ReadSpec{Lines: fakeRows + 30}); s.Text != strings.Join(lines, "\n") || s.Truncated {
		t.Fatalf("a read of every line = %d bytes, truncated %v; want them all", len(s.Text), s.Truncated)
	}
	if s := read(terminal.ReadSpec{}); s.Text != screen {
		t.Fatalf("a read with no source and no lines = %d bytes, want the screen", len(s.Text))
	}
	before := read(terminal.ReadSpec{Lines: 3})
	f.print(root.ID, "bye from alice")
	if after := read(terminal.ReadSpec{Lines: 3}); after.Revision == before.Revision {
		t.Fatalf("the text changed and the revision stayed %d", after.Revision)
	}
	var many []string
	for range fakeHistory {
		many = append(many, "more")
	}
	f.print(root.ID, strings.Join(many, "\n"))
	if s := read(terminal.ReadSpec{Lines: fakeHistory + 10}); !s.Truncated {
		t.Fatal("a read past what the core keeps is not truncated")
	}
	if s := read(terminal.ReadSpec{Lines: 10}); s.Truncated {
		t.Fatal("a read of lines the core keeps is truncated")
	}
}

// A process is the terminal's pid, its shell's, and its foreground leader
// (the core's foreground process group); a terminal whose foreground the
// core has not sampled yet, or whose pid it does not know, is no idle shell.
func TestAProcessIsTheShellAndItsForegroundLeader(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	_, root, err := b.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.setForeground(root.ID, terminal.Proc{PID: 4242, Name: "claude", Argv: []string{"claude", "--resume"}, Cwd: "/tmp/example"})
	p, err := b.Process(ctx, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := terminal.Process{ShellPID: 4101, ForegroundGroup: 4242,
		Foreground: []terminal.Proc{{PID: 4242, Name: "claude", Argv: []string{"claude", "--resume"}, Cwd: "/tmp/example"}}}
	if !reflect.DeepEqual(p, want) || terminal.IdleShell(p) {
		t.Fatalf("Process = %+v, want %+v, no idle shell", p, want)
	}
	if got, _ := b.Get(ctx, root.ID); got.ForegroundCwd != "/tmp/example" {
		t.Fatalf("the pane's foreground cwd = %q, want the foreground's", got.ForegroundCwd)
	}
	f.fail("terminal.get", fakeAnswer{line: `{"id":1,"jsonrpc":"2.0","result":{"address":"t1","labels":{"herdr.space":"reviews"},"pid":null,"state":"live","status":null}}`})
	if p, err := b.Process(ctx, root.ID); err != nil || terminal.IdleShell(p) || p.ShellPID != 0 || p.ForegroundGroup != 0 {
		t.Fatalf("a terminal of no known pid and no foreground = %+v, %v; want pids 0 and no idle shell", p, err)
	}
}

// Open labels its terminal for the Herdr app (its space, a tab of a new id,
// a turn seen of 0) and keeps the group's label in magnum's own label; Split
// labels its terminal for the anchor's tab, with the group's label; Label
// sets the pane's label in magnum's own label, and "" removes it. Two opens
// of one label are two tabs.
func TestTheTerminalsCarryTheirSpaceTabAndLabels(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	p, err := b.Split(ctx, root.ID, terminal.PaneSpec{Place: terminal.Below, Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Label(ctx, p.ID, "judge"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(g.ID, "mg-") || root.Group != g.ID || p.Group != g.ID {
		t.Fatalf("Open's group %+v, root %+v, split %+v; want both panes in the group", g, root, p)
	}
	f.mu.Lock()
	rootLabels, splitLabels := f.term(root.ID).labels, f.term(p.ID).labels
	f.mu.Unlock()
	wantRoot := map[string]string{"herdr.space": "reviews", "herdr.tab": g.ID, "herdr.seen": "0", "magnum.group": "talkable-5"}
	wantSplit := map[string]string{"herdr.space": "reviews", "herdr.tab": g.ID, "herdr.seen": "0", "magnum.group": "talkable-5", "magnum.label": "judge"}
	if !reflect.DeepEqual(rootLabels, wantRoot) || !reflect.DeepEqual(splitLabels, wantSplit) {
		t.Fatalf("labels: root %v, split %v; want %v and %v", rootLabels, splitLabels, wantRoot, wantSplit)
	}
	if err := b.Label(ctx, p.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Get(ctx, p.ID); err != nil || got.Label != "" {
		t.Fatalf("the label after Label(\"\") = %q, %v", got.Label, err)
	}
	g2, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil || g2.ID == g.ID {
		t.Fatalf("a second Open of talkable-5 = %+v, %v; want a tab of its own", g2, err)
	}
}

// The adapter reaches the core at the endpoint's socket alone: the caller's
// HC_SOCKET and HC_SESSION, which hc's CLI would follow, take no part.
func TestTheEndpointsSocketAloneReachesTheCore(t *testing.T) {
	ours, theirs := newFakeCore(t), newFakeCore(t)
	t.Setenv("HC_SOCKET", theirs.path)
	t.Setenv("HC_SESSION", "default")
	if _, _, err := ours.backend("reviews").Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if len(ours.requests()) != 1 || len(theirs.requests()) > 0 {
		t.Fatalf("requests: ours %+v, the environment's %+v; want one to ours alone", ours.requests(), theirs.requests())
	}
}

// Each call says hello in protocol generation 1 on its connection before its
// request (the fake fails a test whose request comes first), so a core of
// another generation is never read with generation 1's shapes.
func TestEachCallSaysHelloInGenerationOneFirst(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	g, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.clearRequests()
	every(ctx, b, g.ID)
	hellos, reqs := f.helloes(), f.requests()
	if len(reqs) == 0 || len(hellos) != len(reqs) {
		t.Errorf("%d hellos for %d requests, want one per request: %v", len(hellos), len(reqs), reqs)
	}
	for _, h := range hellos {
		if !reflect.DeepEqual(h.Params, map[string]any{"generation": float64(1)}) {
			t.Errorf("hello %v, want generation 1 alone", h.Params)
		}
	}
}

// A core that does not speak generation 1 is unsupported, never read with
// generation 1's shapes: every method fails with ErrUnsupported alone, the
// error names both generations (or the core's version), and the request
// never goes out, so Run and Keys typed nothing and are not uncertain.
func TestACoreOfAnotherGenerationIsUnsupported(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(f *fakeCore)
		words []string
	}{
		{"it refuses generation 1", func(f *fakeCore) { f.speak(2) },
			[]string{"protocol generation 1 not supported", "this core speaks generation 2"}},
		{"its hello answers another generation", func(f *fakeCore) {
			f.fail("hello", fakeAnswer{line: `{"id":1,"jsonrpc":"2.0","result":{"core":{"id":"a1d33657636bf2d43a9751c4270ab92a","name":"example"},"features":[],"framed":false,"generation":2,"methods":["hello"],"version":"0.2.0"}}`})
		}, []string{"generation 2", "0.2.0", "generation 1"}},
		{"it has no hello", func(f *fakeCore) {
			f.fail("hello", fakeAnswer{line: `{"error":{"code":-32601,"data":{"hint":"see ` + "`hc schema`" + `","kind":"unknown_method"},"message":"unknown method \"hello\""},"id":1,"jsonrpc":"2.0"}`})
		}, []string{`unknown method "hello"`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCore(t)
			b := f.backend("reviews")
			if _, _, err := b.Open(t.Context(), terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()}); err != nil {
				t.Fatal(err)
			}
			c.setup(f)
			f.clearRequests()
			for m, err := range every(t.Context(), b, "mg-1") {
				if got := classesOf(err); !slices.Equal(got, []string{"ErrUnsupported"}) {
					t.Errorf("%s = %v in %v, want unsupported alone", m, err, got)
					continue
				}
				for _, w := range c.words {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("%s = %q, want it to say %q", m, err.Error(), w)
					}
				}
			}
			if reqs := f.requests(); len(reqs) > 0 {
				t.Errorf("the core got %v after a hello it failed, want nothing", reqs)
			}
			if typed := f.typed("t1"); len(typed) > 0 {
				t.Errorf("typed %q, want nothing", typed)
			}
		})
	}
}

// CloseGroup kills the terminals of its own space and tab alone, also when
// the core answers more than its label filter asked for (a core that ignores
// the filter): another space's terminal of the same tab id and another tab of
// the space live on, and no kill or rm names them.
func TestCloseGroupKillsItsOwnSpaceAndTabAlone(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	other := f.runAs("", map[string]string{"herdr.space": "reviews", "herdr.tab": "mg-other"})
	foreign := f.runAs("", map[string]string{"herdr.space": "factory", "herdr.tab": g.ID})
	f.fail("terminal.list", fakeAnswer{line: `{"id":1,"jsonrpc":"2.0","result":{"hidden_finished":0,"machines":[],"terminals":[` +
		`{"address":"` + root.ID + `","cwd":"/tmp","labels":{"herdr.space":"reviews","herdr.tab":"` + g.ID + `"},"pid":4101,"state":"live","title":""},` +
		`{"address":"` + other + `","cwd":"/tmp","labels":{"herdr.space":"reviews","herdr.tab":"mg-other"},"pid":4102,"state":"live","title":""},` +
		`{"address":"` + foreign + `","cwd":"/tmp","labels":{"herdr.space":"factory","herdr.tab":"` + g.ID + `"},"pid":4103,"state":"live","title":""}]}}`})
	f.clearRequests()
	if err := b.CloseGroup(ctx, g.ID); err != nil {
		t.Fatalf("CloseGroup = %v", err)
	}
	for _, r := range f.requests() {
		if r.Method != "terminal.list" && r.Params["terminal"] != root.ID {
			t.Errorf("CloseGroup sent %s %v, want kills and removals of %s alone", r.Method, r.Params, root.ID)
		}
	}
	for _, addr := range []string{other, foreign} {
		if st := f.term(addr).state; st != "live" {
			t.Errorf("%s is %s after CloseGroup of %s, want live", addr, st, g.ID)
		}
	}
}

// A terminal of the group that goes between CloseGroup's list and its kill
// (gone) does not stop CloseGroup: it closes the rest and succeeds.
func TestCloseGroupGoesOnPastATerminalThatWentMeanwhile(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	p, err := b.Split(ctx, root.ID, terminal.PaneSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.fail("terminal.kill", fakeAnswer{once: true,
		line: `{"error":{"code":-32000,"data":{"hint":"see ` + "`hc ls --all`" + `","kind":"not_found"},"message":"no terminal \"` + root.ID + `\""},"id":1,"jsonrpc":"2.0"}`})
	if err := b.CloseGroup(ctx, g.ID); err != nil {
		t.Fatalf("CloseGroup with %s gone before its kill = %v, want the rest closed", root.ID, err)
	}
	if _, err := b.Get(ctx, p.ID); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Get(%s) after CloseGroup = %v, want ErrGone", p.ID, err)
	}
}

// Truncated is a read that holds fewer lines than asked, as hc says when its
// read is incomplete: a read of a program at work is the screen alone
// (complete false), and still not truncated when the screen holds every line
// asked for; a read that is complete is never truncated.
func TestTruncatedIsAnIncompleteReadShortOfTheLinesAsked(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	_, root, err := b.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		complete bool
		rs       terminal.ReadSpec
		want     bool
	}{
		{false, terminal.ReadSpec{Source: terminal.Recent, Lines: 3}, false},
		{false, terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 10}, true},
		{false, terminal.ReadSpec{Source: terminal.Visible}, true},
		{true, terminal.ReadSpec{Source: terminal.Recent, Lines: 10}, false},
		{true, terminal.ReadSpec{Source: terminal.Visible}, false},
	} {
		f.fail("terminal.read", fakeAnswer{line: `{"id":1,"jsonrpc":"2.0","result":{"complete":` + strconv.FormatBool(c.complete) +
			`,"how":"screen","text":"row-1\nrow-2\nrow-3\nrow-4","why":"working"}}`})
		s, err := b.Read(ctx, root.ID, c.rs)
		if err != nil || s.Truncated != c.want {
			t.Errorf("Read(%+v) of an answer complete=%v with 4 lines = %+v, %v; want Truncated %v", c.rs, c.complete, s, err, c.want)
		}
	}
}

// A hello that gets no answer is a call that sent nothing: a timeout, never
// uncertain, also for Run and Keys, with the context's error kept.
func TestAHelloWithNoAnswerSentNothing(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	if _, _, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	f.fail("hello", fakeAnswer{hang: true})
	for m, call := range map[string]func(context.Context) error{
		"Run":  func(ctx context.Context) error { return b.Run(ctx, "t1", "echo hello") },
		"Keys": func(ctx context.Context) error { return b.Keys(ctx, "t1", "y") },
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		err := call(ctx)
		cancel()
		if got := classesOf(err); !slices.Equal(got, []string{"ErrTimeout"}) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s = %v in %v, want a timeout alone with the context's error", m, err, got)
		}
	}
	if typed := f.typed("t1"); len(typed) > 0 {
		t.Errorf("typed %q, want nothing", typed)
	}
}
