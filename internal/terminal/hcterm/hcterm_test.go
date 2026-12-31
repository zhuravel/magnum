package hcterm_test

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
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
// programs; a status's time and turn are the core's), and asks the core
// nothing for either, not even a hello. An endpoint without a space or a
// socket is refused.
func TestTheHerdrCoreBackendNamesItsSpaceAndItsTraits(t *testing.T) {
	f := newFakeCore(t)
	b, err := hcterm.New(terminal.Endpoint{Backend: "herdr", Name: "reviews", Socket: f.path})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := b.Endpoint(), (terminal.Endpoint{Backend: "herdr-core", Name: "reviews", Socket: f.path}); got != want {
		t.Fatalf("Endpoint() = %+v, want %+v", got, want)
	}
	if got := b.Traits(); got != (terminal.Traits{IDsSurviveRestart: true, ProgramsSurviveRestart: true, StatusTimes: true, Turns: true, SendsOnlyAtRest: true}) {
		t.Fatalf("Traits() = %+v, want ids and programs that survive a restart, status times and turns, a Send only to a program at rest, and no splits", got)
	}
	if got, hellos := f.requests(), f.helloes(); len(got)+len(hellos) > 0 {
		t.Fatalf("core requests %+v and hellos %+v, want none", got, hellos)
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

// agentProc is the program a test's Send prompts, in its terminal's
// foreground: Send types nothing where the shell alone runs.
var agentProc = terminal.Proc{PID: 4343, Name: "claude", Argv: []string{"claude"}}

// Each method is the core calls it needs, with the params it needs: a pane's
// method reads the terminal first (it must be a live terminal of the space,
// named by its address), Open and Split start the core's own shell labeled
// for the Herdr app, a close kills and then removes. Run and Send are one
// terminal.send each, never forced, Send's only to a program whose status is
// still the idle it read (if "idle"); a recent read asks for no history while the screen (120 rows)
// holds its lines, and past the screen for the lines beyond it alone.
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
			[]want{get, {"terminal.send", map[string]any{"terminal": "t1", "text": "echo hello", "force": false}}}},
		{"Send", func(ctx context.Context, b *hcterm.Backend, g string) error {
			return b.Send(ctx, "t1", "Review PR #12 at 4f2a91c.\n\tRead the diff first.\n\nThen post.")
		}, []want{get, {"terminal.send", map[string]any{"terminal": "t1", "text": "Review PR #12 at 4f2a91c.\n\tRead the diff first.\n\nThen post.",
			"force": false, "if": "idle"}}}},
		{"Keys", func(ctx context.Context, b *hcterm.Backend, g string) error {
			return b.Keys(ctx, "t1", "ctrl+c", "y", "enter")
		},
			[]want{get, {"terminal.keys", map[string]any{"terminal": "t1", "keys": []any{"ctrl+c", "y", "enter"}}}}},
		{"Read recent unwrapped, within the screen", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, err := b.Read(ctx, "t1", terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 80})
			return err
		}, []want{get, {"terminal.read", map[string]any{"terminal": "t1", "lines": float64(80)}}}},
		{"Read recent unwrapped, past the screen", func(ctx context.Context, b *hcterm.Backend, g string) error {
			_, err := b.Read(ctx, "t1", terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 125})
			return err
		}, []want{get, {"terminal.read", map[string]any{"terminal": "t1", "lines": float64(125)}}}},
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
			f.setForeground("t1", agentProc) // Send prompts a program at rest, never the shell
			f.setStatus("t1", map[string]any{"state": "idle"})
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
// shifted sign, a letter outside ASCII), a line with a line break, a text
// Send may not paste, an unknown place or an unknown source never reach the
// core, not even its hello: nothing is typed and the refusal says so
// (ErrInvalidInput, never ErrUncertain).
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
	for _, text := range []string{"", "a\rb", "a\x1b[201~echo b", "a\x7f", "a\xe9"} {
		if err := b.Send(ctx, "t1", text); !errors.Is(err, terminal.ErrInvalidInput) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("Send(%q) = %v, want ErrInvalidInput", text, err)
		}
	}
	if _, err := b.Split(ctx, "t1", terminal.PaneSpec{Place: "diagonal"}); !errors.Is(err, terminal.ErrInvalidInput) {
		t.Errorf("Split at the place \"diagonal\" = %v, want ErrInvalidInput: Place is a hint, an unknown one still refused", err)
	}
	if _, err := b.Read(ctx, "t1", terminal.ReadSpec{Source: "scrollback"}); err == nil {
		t.Error("Read took the source \"scrollback\"")
	}
	if got, hellos := f.requests(), f.helloes(); len(got)+len(hellos) > 0 {
		t.Fatalf("core requests %+v and hellos %+v, want none: a refusal makes no connection", got, hellos)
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
		"ErrUnsupported": terminal.ErrUnsupported, "ErrInvalidInput": terminal.ErrInvalidInput, "ErrNotReady": terminal.ErrNotReady,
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
		"Run": b.Run(ctx, "t1", "echo hello"), "Keys": b.Keys(ctx, "t1", terminal.KeyEnter), "Send": b.Send(ctx, "t1", "hello\nfrom alice")}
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
// does not match (ErrNotReady: Send's rest word), a config error, an unknown
// machine, an unknown method. Any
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
			[]string{"ErrNotReady"}},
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
			f.setForeground("t1", agentProc) // Send's look finds a program, never the shell alone
			f.fail("terminal.send", fakeAnswer{line: c.line})
			f.fail("terminal.keys", fakeAnswer{line: c.line})
			for m, err := range map[string]error{"Run": b.Run(t.Context(), "t1", "echo hello"), "Keys": b.Keys(t.Context(), "t1", "y"),
				"Send": b.Send(t.Context(), "t1", "hello\nfrom alice")} {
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
			f.setForeground("t1", agentProc) // Send's look finds a program, never the shell alone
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
				"Send": call(func(ctx context.Context) error { return b.Send(ctx, "t1", "hello\nfrom alice") }),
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
		// The deadline passed but the context's timer has not fired yet (a
		// wait's poll right at its end, a loaded machine): the dial fails
		// with net's "i/o timeout" before the context says so. On
		// 2026-12-09 that read as "herdr unavailable" and every quit whose
		// wait for an idle shell ran out failed as an outage.
		{"a dial past a deadline its context's timer has not marked yet", func() context.Context {
			return timerLate{Context: ctx, deadline: time.Now().Add(-time.Second)}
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
		Groups:   []terminal.Group{{ID: g.ID, Label: "talkable-5"}, {ID: "7"}},
		Panes:    []terminal.Pane{r, {ID: loose}, {ID: apps, Group: "7"}},
		Instance: "a1d33657636bf2d43a9751c4270ab92a",
	}
	for i := range v.Panes { // the core's live facts, which the test does not pin
		v.Panes[i].Cwd, v.Panes[i].ForegroundCwd, v.Panes[i].Title, v.Panes[i].Foreground = "", "", "", terminal.Foreground{}
	}
	want.Panes[0].Foreground = terminal.Foreground{}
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
	if err := reviews.Send(ctx, fr.ID, "hello\nfrom alice"); !errors.Is(err, terminal.ErrGone) || len(f.typed(fr.ID)) > 0 {
		t.Errorf("Send to factory's pane on reviews = %v, typed %q; want ErrGone and nothing typed", err, f.typed(fr.ID))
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
	if err := b.Send(ctx, "judge", "hello\nfrom alice"); !errors.Is(err, terminal.ErrGone) {
		t.Errorf("Send(judge) = %v, want ErrGone", err)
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
		"Label": b.Label(ctx, id, "judge"), "Run": b.Run(ctx, id, "echo hello"), "Keys": b.Keys(ctx, id, terminal.KeyEnter),
		"Send": b.Send(ctx, id, "hello\nfrom alice")}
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
	// A core whose list answers a finished terminal too (one that lists them
	// all) still shows the live ones alone.
	f.fail("terminal.list", fakeAnswer{line: `{"id":1,"jsonrpc":"2.0","result":{"hidden_finished":0,"machines":[],"terminals":[` +
		`{"address":"t9","labels":{"herdr.space":"reviews","herdr.tab":"mg-x"},"pid":4200,"state":"finished","status":null},` +
		`{"address":"t10","labels":{"herdr.space":"reviews","herdr.tab":"mg-y"},"pid":4201,"state":"live","status":null}]}}`})
	if v, err := b.List(ctx); err != nil || len(v.Panes) != 1 || v.Panes[0].ID != "t10" || len(v.Groups) != 1 || v.Groups[0].ID != "mg-y" {
		t.Fatalf("List of an answer with a finished terminal = %+v, %v; want t10 and its group alone", v, err)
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

// firstCall is the core method each of every's calls sends first: the one
// whose hello a core of another generation refuses.
var firstCall = map[string]string{"List": "terminal.list", "Get": "terminal.get", "Open": "terminal.run", "Split": "terminal.get",
	"Read": "terminal.get", "Process": "terminal.get", "Label": "terminal.get", "ClosePane": "terminal.get", "CloseGroup": "terminal.list",
	"Run": "terminal.get", "Keys": "terminal.get", "Send": "terminal.get"}

// A core that does not speak generation 1 is unsupported, never read with
// generation 1's shapes: every method fails with ErrUnsupported alone, the
// error names the call's method and its hello and both generations (or the
// core's version), and the request never goes out, so Run, Keys and Send
// typed nothing and are not uncertain.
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
				if want := "hc " + firstCall[m] + ": hello: "; !strings.HasPrefix(err.Error(), want) {
					t.Errorf("%s = %q, want it to name its call and the hello, %q", m, err.Error(), want)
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

// Destroy takes the space away (the volume probe's scratch space, by its
// nonce label; bridge T2, the T1 review's P3-3): every terminal labeled
// with it, live or finished and in any tab, also one the core made for an
// Open whose answer never came (no group id to close it by), is killed and
// removed; the terminals of every other space stay. A space with no
// terminal left is no error.
func TestDestroyTakesTheSpaceAwayWithEveryTerminalInIt(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("magnum-volume-probe-c0ffee17")
	ctx := t.Context()
	_, root, err := b.Open(ctx, terminal.GroupSpec{Label: "magnum-volume-probe-c0ffee17", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.fail("terminal.run", fakeAnswer{hang: true, once: true})
	octx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, _, err := b.Open(octx, terminal.GroupSpec{Cwd: t.TempDir()}); err == nil {
		t.Fatal("an Open whose answer never came succeeded")
	}
	made := f.runAs("", map[string]string{"herdr.space": "magnum-volume-probe-c0ffee17", "herdr.tab": "mg-unknown"}) // the core made it
	done := f.runAs("", map[string]string{"herdr.space": "magnum-volume-probe-c0ffee17"})
	f.exit(done)
	reviews := f.runAs("", map[string]string{"herdr.space": "reviews", "herdr.tab": "mg-1"})
	if err := b.Destroy(ctx); err != nil {
		t.Fatalf("Destroy = %v", err)
	}
	for _, addr := range []string{root.ID, made, done} {
		if f.find(addr) != nil {
			t.Errorf("%s of the space stays after Destroy", addr)
		}
	}
	if tm := f.find(reviews); tm == nil || tm.state != "live" {
		t.Fatalf("another space's terminal %s after Destroy: %+v, want it live", reviews, tm)
	}
	if err := b.Destroy(ctx); err != nil {
		t.Fatalf("Destroy of a space with nothing left = %v, want nil", err)
	}
	// A terminal that went between the list and its kill does not stop it,
	// and a core that answers another space's terminal too kills none of it.
	gone := f.runAs("", map[string]string{"herdr.space": "magnum-volume-probe-c0ffee17"})
	left := f.runAs("", map[string]string{"herdr.space": "magnum-volume-probe-c0ffee17"})
	f.fail("terminal.kill", fakeAnswer{once: true,
		line: `{"error":{"code":-32000,"data":{"hint":"see ` + "`hc ls --all`" + `","kind":"not_found"},"message":"no terminal \"` + gone + `\""},"id":1,"jsonrpc":"2.0"}`})
	if err := b.Destroy(ctx); err != nil || f.find(left) != nil {
		t.Fatalf("Destroy with %s gone before its kill = %v, %s kept %v; want the rest taken away", gone, err, left, f.find(left) != nil)
	}
	f.fail("terminal.list", fakeAnswer{once: true, line: `{"id":1,"jsonrpc":"2.0","result":{"hidden_finished":0,"machines":[],"terminals":[` +
		`{"address":"` + reviews + `","cwd":"/tmp","labels":{"herdr.space":"reviews","herdr.tab":"mg-1"},"pid":4102,"state":"live","title":""}]}}`})
	if err := b.Destroy(ctx); err != nil || f.find(reviews).state != "live" {
		t.Fatalf("Destroy of a list that names another space's terminal = %v, %s %s; want it live", err, reviews, f.find(reviews).state)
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
// uncertain, also for the input itself (the hello of Run's and Send's
// terminal.send, of Keys' terminal.keys, after their terminal.get), with the
// context's error kept, and the error names the call whose hello it was.
func TestAHelloWithNoAnswerSentNothing(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	if _, _, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	f.setForeground("t1", agentProc) // Send's look finds a program, never the shell alone
	for _, c := range []struct {
		name, method string
		call         func(context.Context) error
	}{
		{"Run", "terminal.send", func(ctx context.Context) error { return b.Run(ctx, "t1", "echo hello") }},
		{"Keys", "terminal.keys", func(ctx context.Context) error { return b.Keys(ctx, "t1", "y") }},
		{"Send", "terminal.send", func(ctx context.Context) error { return b.Send(ctx, "t1", "hello\nfrom alice") }},
	} {
		f.fail("hello", fakeAnswer{hang: true, once: true, skip: 1}) // the terminal.get's hello answers, the input's does not
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		err := c.call(ctx)
		cancel()
		if got := classesOf(err); !slices.Equal(got, []string{"ErrTimeout"}) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s = %v in %v, want a timeout alone with the context's error", c.name, err, got)
		}
		if want := "hc " + c.method + ": hello: "; err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("%s = %v, want it to name its call's hello, %q", c.name, err, want)
		}
	}
	if typed := f.typed("t1"); len(typed) > 0 {
		t.Errorf("typed %q, want nothing", typed)
	}
	if reqs := f.requests(); slices.ContainsFunc(reqs, func(r fakeReq) bool { return r.Method == "terminal.send" || r.Method == "terminal.keys" }) {
		t.Errorf("the core got %v, want no input", reqs)
	}
}

// The hello has a bound of its own, the input's request none but the
// caller's: a hello that gets no answer fails at its bound when the caller's
// context has no deadline (Run's, Send's and Keys' never do), a timeout that
// sent nothing; and once it answered, a send or keys the core holds past
// that bound (a person typing in a viewer, up to hc's draft_wait of 60 s)
// still succeeds.
func TestTheHelloHasItsOwnBoundAndTheInputNone(t *testing.T) {
	const bound = 100 * time.Millisecond
	f := newFakeCore(t)
	b := f.backend("reviews")
	hcterm.SetHelloWait(b, bound)
	if _, _, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	f.setForeground("t1", agentProc) // Send prompts a program at rest
	f.setStatus("t1", map[string]any{"state": "idle"})
	calls := []struct {
		name string
		call func(context.Context) error
	}{
		{"Run", func(ctx context.Context) error { return b.Run(ctx, "t1", "echo hello") }},
		{"Keys", func(ctx context.Context) error { return b.Keys(ctx, "t1", "y") }},
		{"Send", func(ctx context.Context) error { return b.Send(ctx, "t1", "hello\nfrom alice") }},
	}
	f.fail("terminal.send", fakeAnswer{delay: 4 * bound})
	f.fail("terminal.keys", fakeAnswer{delay: 4 * bound})
	for _, c := range calls {
		if err := c.call(t.Context()); err != nil {
			t.Errorf("%s that the core held %v, past the hello's bound of %v = %v, want it done", c.name, 4*bound, bound, err)
		}
	}
	if got, want := f.typed("t1"), []string{"paste:echo hello", "key:enter", "key:y", "paste:hello\nfrom alice", "key:enter"}; !slices.Equal(got, want) {
		t.Errorf("typed %q, want %q", got, want)
	}
	for _, c := range calls {
		f.fail("hello", fakeAnswer{hang: true, once: true, skip: 1})
		ctx, cancel := context.WithCancel(t.Context()) // no deadline: the hello's own bound alone ends it
		done := make(chan error, 1)
		start := time.Now()
		go func() { done <- c.call(ctx) }()
		select {
		case err := <-done:
			if got := classesOf(err); !slices.Equal(got, []string{"ErrTimeout"}) || errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s whose hello got no answer = %v in %v, want a timeout alone, and no context's error: its context has no deadline", c.name, err, got)
			}
			if took := time.Since(start); took < bound {
				t.Errorf("%s failed after %v, before the hello's bound of %v", c.name, took, bound)
			}
		case <-time.After(30 * bound):
			t.Errorf("%s whose hello got no answer still waits after %v: the hello has no bound of its own", c.name, 30*bound)
			cancel()
			<-done
		}
		cancel()
	}
}

// A request that cannot be encoded is never sent: the call makes no
// connection (no hello, no request), and input that fails so typed nothing
// (not uncertain).
func TestARequestThatDoesNotEncodeSentNothing(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	for _, method := range []string{"terminal.send", "terminal.keys", "terminal.get"} {
		err := hcterm.CallForTest(t.Context(), b, method, map[string]any{"terminal": "t1", "text": make(chan int)})
		if err == nil || len(classesOf(err)) > 0 || !strings.HasPrefix(err.Error(), "hc "+method+": ") {
			t.Errorf("%s of params that do not encode = %v in %v, want an error of no class, named for %s", method, err, classesOf(err), method)
		}
	}
	if got, hellos := f.requests(), f.helloes(); len(got)+len(hellos) > 0 {
		t.Fatalf("core requests %+v and hellos %+v, want none", got, hellos)
	}
}

// canned is a fake core's answer of a terminal record of space reviews (t1
// in tab mg-1), with fields, raw JSON, beside the address and the labels:
// for terminal.get alone, or listed for terminal.list.
func canned(fields string, listed bool) string {
	rec := `{"address":"t1","labels":{"herdr.space":"reviews","herdr.tab":"mg-1"},"state":"live",` + fields + `}`
	if listed {
		return `{"id":1,"jsonrpc":"2.0","result":{"hidden_finished":0,"machines":[],"terminals":[` + rec + `]}}`
	}
	return `{"id":1,"jsonrpc":"2.0","result":` + rec + `}`
}

// getAndList are Get's and List's pane t1 from a core that answers each with
// the record fields says.
func getAndList(t *testing.T, f *fakeCore, b *hcterm.Backend, fields string) []terminal.Pane {
	t.Helper()
	f.fail("terminal.get", fakeAnswer{line: canned(fields, false)})
	f.fail("terminal.list", fakeAnswer{line: canned(fields, true)})
	p, err := b.Get(t.Context(), "t1")
	if err != nil {
		t.Fatal(err)
	}
	v, err := b.List(t.Context())
	if err != nil || len(v.Panes) != 1 {
		t.Fatalf("List = %+v, %v; want t1", v, err)
	}
	return []terminal.Pane{p, v.Panes[0]}
}

// A pane's StatusAt is when its program's status word last changed by the
// core's clock (status_ms, its milliseconds), zero when it never said, and
// its Turn the core's turn, the times the word left working. List and Get
// read them alike.
func TestStatusAtAndTurnAreTheCoresOwn(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	for _, c := range []struct {
		fields string
		at     time.Time
		turn   uint64
	}{
		{`"pid":4101,"status":{"app":"claude","state":"idle"},"status_ms":1796365298054,"turn":7`, time.UnixMilli(1796365298054), 7},
		{`"pid":4101,"status":{"app":"claude","state":"working"},"status_ms":1796365301067,"turn":7`, time.UnixMilli(1796365301067), 7},
		{`"pid":4101,"status":null,"status_ms":null,"turn":0`, time.Time{}, 0},
		{`"pid":4101,"status":null,"status_ms":1796365527847,"turn":1`, time.UnixMilli(1796365527847), 1}, // a program that went
	} {
		for _, p := range getAndList(t, f, b, c.fields) {
			if !p.StatusAt.Equal(c.at) || p.Turn != c.turn {
				t.Errorf("a record of %s = StatusAt %v, Turn %d; want %v, %d", c.fields, p.StatusAt, p.Turn, c.at, c.turn)
			}
		}
	}
}

// List and Get read a pane's foreground from the record (Foreground.Known):
// an idle shell when its foreground leader is the terminal's own process (as
// Process's IdleShell says), else the leader's name; a foreground the core
// has not sampled yet (none for about a quarter of a second after a start),
// or a terminal whose pid it does not know, is no shell and has no name yet.
// The terminal's pid is its shell's (ShellPID), 0 when it is not known.
func TestListAndGetReadTheForeground(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	for _, c := range []struct {
		name, fields string
		want         terminal.Foreground
	}{
		{"its shell", `"pid":4101,"foreground":{"pid":4101,"name":"zsh","argv":["-zsh"],"cwd":"/tmp"}`,
			terminal.Foreground{Known: true, Shell: true, Name: "zsh", Argv0: "-zsh", ShellPID: 4101}},
		{"a program", `"pid":4101,"foreground":{"pid":4242,"name":"claude","argv":["claude"],"cwd":"/tmp"}`,
			terminal.Foreground{Known: true, Name: "claude", Argv0: "claude", ShellPID: 4101}},
		{"a program named by its version", `"pid":4101,"foreground":{"pid":4243,"name":"2.1.336","argv":["claude","--name","PR #5"],"cwd":"/tmp"}`,
			terminal.Foreground{Known: true, Name: "2.1.336", Argv0: "claude", ShellPID: 4101}},
		{"a program with no argv", `"pid":4101,"foreground":{"pid":4244,"name":"codex","argv":[],"cwd":"/tmp"}`,
			terminal.Foreground{Known: true, Name: "codex", ShellPID: 4101}},
		{"not sampled yet", `"pid":4101`, terminal.Foreground{Known: true, ShellPID: 4101}},
		{"not sampled yet, null", `"pid":4101,"foreground":null`, terminal.Foreground{Known: true, ShellPID: 4101}},
		{"no pid known", `"pid":null,"foreground":{"pid":4101,"name":"zsh","argv":["-zsh"],"cwd":"/tmp"}`,
			terminal.Foreground{Known: true, Name: "zsh", Argv0: "-zsh"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, p := range getAndList(t, f, b, c.fields) {
				if p.Foreground != c.want {
					t.Errorf("Foreground of a record of %s = %+v, want %+v", c.fields, p.Foreground, c.want)
				}
			}
			f.fail("terminal.get", fakeAnswer{line: canned(c.fields, false)})
			pi, err := b.Process(t.Context(), "t1")
			if err != nil {
				t.Fatal(err)
			}
			if terminal.IdleShell(pi) != c.want.Shell {
				t.Errorf("Process = %+v, an idle shell %v; Foreground's Shell %v: one reading", pi, terminal.IdleShell(pi), c.want.Shell)
			}
		})
	}
}

// List's Instance is the core's id, the hello's core.id on the connection
// that answered it: the same across Lists and the core's restart, and
// another once the core's state was wiped (its addresses start from t1
// again, so an id of before names another terminal).
func TestTheInstanceIsTheCoresID(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	list := func() terminal.View {
		t.Helper()
		v, err := b.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if _, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5", Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if v := list(); v.Instance != "a1d33657636bf2d43a9751c4270ab92a" {
		t.Fatalf("List's instance = %q, want the core's id", v.Instance)
	}
	f.restart()
	if v := list(); v.Instance != "a1d33657636bf2d43a9751c4270ab92a" {
		t.Fatalf("List's instance after the core's restart = %q, want the core's id", v.Instance)
	}
	f.wipe()
	f.restart()
	if v := list(); v.Instance != "5f0c2be1d8a9437e6b02c1f4a7d3e980" {
		t.Fatalf("List's instance after the core's state was wiped = %q, want its new id", v.Instance)
	}
}

// A recent read of Lines lines asks the core for Lines lines of history
// above the screen (terminal.read's lines), whatever the screen holds, and
// returns the last Lines lines of the answer. A screen that a clear left with
// less text than its rows (none, or one line under a long history) still
// gives a whole read of Lines lines, the rest from the history: never a short
// one that is not Truncated and could hide a done marker. A read of no lines
// is the screen.
func TestARecentReadIsItsLastLinesEvenOverAClearedScreen(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	ctx := t.Context()
	_, root, err := b.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	lines := make([]string, 2000)
	for i := range lines {
		lines[i] = "row-" + strconv.Itoa(i+1)
	}
	f.print(root.ID, strings.Join(lines, "\n"))
	last := func(n int) []string { return slices.Clone(lines[len(lines)-n:]) }
	read := func(screen string, rs terminal.ReadSpec, history float64, want []string) {
		t.Helper()
		f.clearRequests()
		s, err := b.Read(ctx, root.ID, rs)
		if err != nil {
			t.Fatal(err)
		}
		reqs := f.requests()
		if len(reqs) != 2 || reqs[1].Method != "terminal.read" {
			t.Fatalf("Read(%+v) of %s sent %v, want terminal.get and terminal.read", rs, screen, reqs)
		}
		if asked, _ := reqs[1].Params["lines"].(float64); asked != history {
			t.Errorf("Read(%+v) of %s asked for %v lines of history, want %v", rs, screen, asked, history)
		}
		if got := strings.Split(s.Text, "\n"); !slices.Equal(got, want) || s.Truncated {
			t.Errorf("Read(%+v) of %s = %d lines, %q to %q, truncated %v; want %d, %q to %q",
				rs, screen, len(got), got[0], got[len(got)-1], s.Truncated, len(want), want[0], want[len(want)-1])
		}
	}
	read("a full screen", terminal.ReadSpec{Source: terminal.Recent, Lines: 3}, 3, last(3))
	read("a full screen", terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: 3}, 3, last(3))
	read("a full screen", terminal.ReadSpec{Lines: 3}, 3, last(3))
	read("a full screen", terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: fakeRows + 7}, fakeRows+7, last(fakeRows+7))
	read("a full screen", terminal.ReadSpec{Source: terminal.Recent}, 0, last(fakeRows))

	f.clear(root.ID)
	read("a cleared screen", terminal.ReadSpec{Source: terminal.Recent, Lines: 50}, 50, last(50))
	f.print(root.ID, "DONE 4f2a91c")
	read("a cleared screen with one line", terminal.ReadSpec{Source: terminal.Recent, Lines: 50}, 50, append(last(49), "DONE 4f2a91c"))
	read("a cleared screen with one line", terminal.ReadSpec{Source: terminal.RecentUnwrapped, Lines: fakeRows + 7}, fakeRows+7,
		append(last(fakeRows+6), "DONE 4f2a91c"))
	read("a cleared screen with one line", terminal.ReadSpec{Source: terminal.Recent}, 0, []string{"DONE 4f2a91c"})
}

// Send to a program that reports itself blocked on a dialog, of a kind or of
// none, types nothing: hc refuses it before the paste (kind blocked), and the
// error says so in hc's words, with nothing uncertain.
func TestSendToABlockedProgramTypesNothing(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	_, root, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.setForeground(root.ID, agentProc)
	for _, st := range []map[string]any{{"app": "claude", "state": "blocked", "kind": "permission"}, {"app": "codex", "state": "blocked"}} {
		f.setStatus(root.ID, st)
		err := b.Send(t.Context(), root.ID, "Review PR #12.\nThen post.")
		if got := classesOf(err); !slices.Equal(got, []string{"ErrBlocked"}) || !strings.Contains(err.Error(), root.ID+" is blocked") {
			t.Errorf("Send to a program blocked (%v) = %v in %v, want ErrBlocked alone in hc's words", st, err, got)
		}
	}
	if got := f.typed(root.ID); len(got) > 0 {
		t.Fatalf("typed %q into a blocked program", got)
	}
	f.setStatus(root.ID, map[string]any{"app": "claude", "state": "idle"})
	if err := b.Send(t.Context(), root.ID, "Review PR #12.\nThen post."); err != nil {
		t.Fatal(err)
	}
	if got, want := f.typed(root.ID), []string{"paste:Review PR #12.\nThen post.", "key:enter"}; !slices.Equal(got, want) {
		t.Fatalf("typed %q, want the text as one paste and one Enter: %q", got, want)
	}
}

// stillStarting is hc 0.1.23's refusal of a send to a new terminal whose
// output still moves, word for word.
const stillStarting = `{"error":{"code":-32000,"data":{"kind":"unavailable"},"message":"t1 is still starting: its output has not settled"},"id":1,"jsonrpc":"2.0"}`

// hc types nothing with this refusal, so a Send it answers so is ErrNotReady
// alone, in words agents reads back (terminal.StillStarting): the same text
// may go again. A Run's stays uncertain, and so does a Send's failure of the
// same kind in other words, which may have typed.
func TestASendToATerminalStillStartingTookNothing(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	_, root, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.setForeground(root.ID, agentProc)
	f.setStatus(root.ID, map[string]any{"app": "claude", "state": "idle"})
	f.fail("terminal.send", fakeAnswer{line: stillStarting})
	err = b.Send(t.Context(), root.ID, "Fix PR #12.")
	if got := classesOf(err); !slices.Equal(got, []string{"ErrNotReady"}) || !strings.Contains(err.Error(), terminal.StillStarting+"; nothing was typed") {
		t.Errorf("Send to a terminal still starting = %v in %v, want ErrNotReady alone", err, got)
	}
	if got := classesOf(b.Run(t.Context(), root.ID, "echo hello")); !slices.Contains(got, "ErrUncertain") {
		t.Errorf("Run to a terminal still starting is in %v, want ErrUncertain among them", got)
	}
	f.fail("terminal.send", fakeAnswer{line: strings.Replace(stillStarting, "t1 is still starting: its output has not settled", "the core is stopping", 1)})
	if got := classesOf(b.Send(t.Context(), root.ID, "Fix PR #12.")); !slices.Contains(got, "ErrUncertain") {
		t.Errorf("Send to a core that stops is in %v, want ErrUncertain among them", got)
	}
}

// Send asks hc to type only while the program's status is still the one at
// rest that the terminal's read showed: idle, which hc checks in the same
// step as the paste. hc takes no if of done (invalid_params, probed on hc
// 0.1.23), so a program that reports done, or error (a turn that ended on
// one), is read a second time after the look at its foreground, and the send
// asks for no status. A program that reports working, or nothing, gets
// nothing, ErrNotReady
// alone in hc's words, and hc is asked for idle, which it refuses for them;
// Run asks for no status.
func TestSendTypesOnlyAtTheRestItRead(t *testing.T) {
	f := newFakeCore(t)
	b := f.backend("reviews")
	_, root, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	f.setForeground(root.ID, agentProc)
	for _, c := range []struct {
		state string
		asked any
		gets  int
		typed bool
	}{{"idle", "idle", 1, true}, {"done", nil, 2, true}, {"error", nil, 2, true}, {"working", "idle", 1, false}, {"", "idle", 1, false}} {
		if c.state == "" {
			f.setStatus(root.ID, nil)
		} else {
			f.setStatus(root.ID, map[string]any{"app": "claude", "state": c.state})
		}
		f.clearRequests()
		before := len(f.typed(root.ID))
		err := b.Send(t.Context(), root.ID, "Review PR #12.\nThen post.")
		var asked any
		gets := 0
		for _, r := range f.requests() {
			switch r.Method {
			case "terminal.send":
				asked = r.Params["if"]
			case "terminal.get":
				gets++
			}
		}
		typed := len(f.typed(root.ID)) > before
		switch {
		case asked != c.asked || gets != c.gets:
			t.Errorf("Send to a program that reports %q asked hc for %v after %d reads, want %v after %d", c.state, asked, gets, c.asked, c.gets)
		case c.typed && (err != nil || !typed):
			t.Errorf("Send to a program that reports %q = %v, typed %v; want the text", c.state, err, typed)
		case !c.typed && (!slices.Equal(classesOf(err), []string{"ErrNotReady"}) || typed || !strings.Contains(err.Error(), "not idle")):
			t.Errorf("Send to a program that reports %q = %v in %v, typed %v; want ErrNotReady alone in hc's words, nothing typed",
				c.state, err, classesOf(err), typed)
		}
	}
	f.clearRequests()
	if err := b.Run(t.Context(), root.ID, "echo hello"); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.requests() {
		if _, ok := r.Params["if"]; r.Method == "terminal.send" && ok {
			t.Errorf("Run asked hc for a status: %v", r.Params)
		}
	}
}

// A program that reports done, or error, gets a Send only while a second
// read, right after the look at its foreground, still shows it so, of the same turn,
// with the same foreground: a turn it starts between the reads (a person's
// draft, its own notification) or a status it clears gets nothing,
// ErrNotReady alone, with no terminal.send at all.
func TestSendToAProgramWhoseTurnEndedReadsItAgainAfterTheLook(t *testing.T) {
	for _, c := range []struct {
		name   string
		state  string
		change func(f *fakeCore, addr string)
	}{
		{"it went working", "done", func(f *fakeCore, addr string) { f.setStatus(addr, map[string]any{"app": "claude", "state": "working"}) }},
		{"it went working after an error", "error", func(f *fakeCore, addr string) { f.setStatus(addr, map[string]any{"app": "claude", "state": "working"}) }},
		{"the error was cleared", "error", func(f *fakeCore, addr string) { f.setStatus(addr, map[string]any{"app": "claude", "state": "done"}) }},
		{"a turn went by", "done", func(f *fakeCore, addr string) {
			f.setStatus(addr, map[string]any{"app": "claude", "state": "working"})
			f.setStatus(addr, map[string]any{"app": "claude", "state": "done"})
		}},
		{"another program leads the foreground", "done", func(f *fakeCore, addr string) {
			f.setForeground(addr, terminal.Proc{PID: 4344, Name: "claude", Argv: []string{"claude"}})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCore(t)
			b := f.backend("reviews")
			_, root, err := b.Open(t.Context(), terminal.GroupSpec{Cwd: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			f.setForeground(root.ID, agentProc)
			f.setStatus(root.ID, map[string]any{"app": "claude", "state": c.state})
			f.onLook(func() { c.change(f, root.ID) })
			f.clearRequests()
			err = b.Send(t.Context(), root.ID, "Review PR #12.\nThen post.")
			if got := classesOf(err); !slices.Equal(got, []string{"ErrNotReady"}) || !strings.Contains(err.Error(), "changed while magnum looked") {
				t.Fatalf("Send = %v in %v, want ErrNotReady alone, saying the program changed", err, got)
			}
			if slices.ContainsFunc(f.requests(), func(r fakeReq) bool { return r.Method == "terminal.send" }) || len(f.typed(root.ID)) > 0 {
				t.Fatalf("requests %v, typed %q: want no terminal.send", f.requests(), f.typed(root.ID))
			}
		})
	}
}

// Right before a Send types, the program the terminal's record names in its
// foreground is looked at on this machine (the core samples a foreground
// about twice a second, so a program that has just ended still reads as
// itself, with its status): the look gets the shell's pid, the program's and
// its name, and a program that no longer runs gets nothing, ErrNotReady
// alone, with no terminal.send. A record that shows the shell alone, or no
// foreground yet, or names a terminal of another machine (machine/t7, whose
// processes no look here sees) is ErrNotReady with no look at all. Run, a
// line for a shell, makes no look.
func TestSendLooksAtTheForegroundOnThisMachineFirst(t *testing.T) {
	ctx := t.Context()
	f := newFakeCore(t)
	b := f.backend("reviews")
	_, root, err := b.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	shell := f.term(root.ID).pid
	f.setForeground(root.ID, agentProc)
	f.setStatus(root.ID, map[string]any{"app": "claude", "state": "idle"})
	if err := b.Send(ctx, root.ID, "first"); err != nil {
		t.Fatal(err)
	}
	if got, want := f.lookedAt(), []fakeLook{{shell, agentProc.PID, agentProc.Name}}; !slices.Equal(got, want) {
		t.Fatalf("looks %+v, want %+v: the shell's pid, the program's and its name, as the core named them", got, want)
	}

	f.die(root.ID) // it ended; the core has not sampled the shell back yet, and still says idle
	f.clearRequests()
	before := len(f.typed(root.ID))
	err = b.Send(ctx, root.ID, "second\nline")
	if got := classesOf(err); !slices.Equal(got, []string{"ErrNotReady"}) || !strings.Contains(err.Error(), "no process runs") {
		t.Fatalf("Send to a program that ended = %v in %v, want ErrNotReady alone, saying why", err, got)
	}
	if slices.ContainsFunc(f.requests(), func(r fakeReq) bool { return r.Method == "terminal.send" }) || len(f.typed(root.ID)) > before {
		t.Fatalf("requests %v: want no terminal.send to a program that ended", f.requests())
	}

	n := len(f.lookedAt())
	for _, c := range []struct{ name, id, fields, want string }{
		{"the shell alone", "t1", `"pid":4101,"foreground":{"pid":4101,"name":"zsh","argv":["-zsh"],"cwd":"/"},"status":{"app":"claude","state":"idle"}`, "shell alone"},
		{"no foreground yet", "t1", `"pid":4101,"foreground":null,"status":{"app":"claude","state":"idle"}`, "no foreground"},
		{"another machine's terminal", "mac/t9", `"pid":4101,"foreground":{"pid":4343,"name":"claude","argv":["claude"],"cwd":"/"},"status":{"app":"claude","state":"idle"}`,
			"another machine"},
	} {
		line := strings.Replace(canned(c.fields, false), `"address":"t1"`, `"address":"`+c.id+`"`, 1)
		f.fail("terminal.get", fakeAnswer{line: line, once: true})
		f.clearRequests()
		err := b.Send(ctx, c.id, "third")
		if got := classesOf(err); !slices.Equal(got, []string{"ErrNotReady"}) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Send = %v in %v, want ErrNotReady alone, saying %q", c.name, err, got, c.want)
		}
		if slices.ContainsFunc(f.requests(), func(r fakeReq) bool { return r.Method == "terminal.send" }) {
			t.Errorf("%s: requests %v, want no terminal.send", c.name, f.requests())
		}
	}
	if got := f.lookedAt(); len(got) != n {
		t.Fatalf("looks %+v after records that show no program, want none of them looked at", got[n:])
	}
	if err := b.Run(ctx, root.ID, "echo hello"); err != nil {
		t.Fatal(err)
	}
	if got := f.lookedAt(); len(got) != n {
		t.Fatalf("Run looked at the foreground: %+v", got[n:])
	}
}

// A park's and a quit's keys (KeysToLeader) go only to the process the
// caller proved leads the pane's foreground, as this machine shows it right
// before them, as Send's text does (the T5 review's P3-6: the core samples
// the foreground about twice a second, so its record can still name an
// agent that has just ended): the record must name that leader, and the look
// on this machine must find it running there. Anything else is ErrNotReady
// alone with no terminal.keys: another leader in the record (no look), a
// leader that ended since the core's sample, a record that shows the shell
// alone or no foreground, or a terminal of another machine. A key outside
// what hc presses is refused before any read; Keys alone makes no look.
func TestKeysToLeaderPressOnlyWhileTheLeaderLeadsTheForegroundOnThisMachine(t *testing.T) {
	ctx := t.Context()
	f := newFakeCore(t)
	b := f.backend("reviews")
	_, root, err := b.Open(ctx, terminal.GroupSpec{Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	shell := f.term(root.ID).pid
	f.setForeground(root.ID, agentProc)
	keysSent := func() bool {
		return slices.ContainsFunc(f.requests(), func(r fakeReq) bool { return r.Method == "terminal.keys" })
	}
	refused := func(name string, err error, want string) {
		t.Helper()
		if got := classesOf(err); !slices.Equal(got, []string{"ErrNotReady"}) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: KeysToLeader = %v in %v, want ErrNotReady alone, saying %q", name, err, got, want)
		}
		if keysSent() {
			t.Errorf("%s: requests %v, want no terminal.keys", name, f.requests())
		}
	}

	if err := b.KeysToLeader(ctx, root.ID, agentProc.PID, "ctrl+c"); err != nil {
		t.Fatal(err)
	}
	if got, want := f.lookedAt(), []fakeLook{{shell, agentProc.PID, agentProc.Name}}; !slices.Equal(got, want) {
		t.Fatalf("looks %+v, want %+v: the shell's pid, the leader's and its name, as the core named them", got, want)
	}
	if got := f.typed(root.ID); len(got) == 0 || got[len(got)-1] != "key:ctrl+c" {
		t.Fatalf("typed %q, want the ctrl+c pressed", got)
	}

	f.clearRequests()
	refused("another leader in the record", b.KeysToLeader(ctx, root.ID, agentProc.PID+1, "ctrl+c"), "not process 4344")
	if got := f.lookedAt(); len(got) != 1 {
		t.Errorf("looks %+v: want no look at a record that names another leader", got)
	}
	refused("no leader", b.KeysToLeader(ctx, root.ID, 0, "ctrl+c"), "not process 0")

	f.die(root.ID) // it ended; the core has not sampled the shell back yet
	f.clearRequests()
	refused("a leader that ended", b.KeysToLeader(ctx, root.ID, agentProc.PID, "/", "e", "x", "i", "t", "enter"), "no process runs")

	for _, c := range []struct{ name, id, fields, want string }{
		{"the shell alone", "t1", `"pid":4101,"foreground":{"pid":4101,"name":"zsh","argv":["-zsh"],"cwd":"/"}`, "shell alone"},
		{"another machine's terminal", "mac/t9", `"pid":4101,"foreground":{"pid":4343,"name":"claude","argv":["claude"],"cwd":"/"}`,
			"another machine"},
	} {
		line := strings.Replace(canned(c.fields, false), `"address":"t1"`, `"address":"`+c.id+`"`, 1)
		f.fail("terminal.get", fakeAnswer{line: line, once: true})
		f.clearRequests()
		leader := 4343
		if c.name == "the shell alone" {
			leader = 4101
		}
		refused(c.name, b.KeysToLeader(ctx, c.id, leader, "ctrl+c"), c.want)
	}

	f.clearRequests()
	n := len(f.lookedAt())
	if err := b.KeysToLeader(ctx, root.ID, agentProc.PID, "!"); !errors.Is(err, terminal.ErrInvalidInput) || len(f.requests()) > 0 {
		t.Fatalf("KeysToLeader of a key hc does not press = %v, requests %v: want ErrInvalidInput before any read", err, f.requests())
	}
	if err := b.Keys(ctx, root.ID, "ctrl+c"); err != nil {
		t.Fatal(err)
	}
	if got := f.lookedAt(); len(got) != n {
		t.Fatalf("Keys looked at the foreground: %+v", got[n:])
	}
}

// The look reads ps's rows of the shell and the program: the program runs,
// is no zombie, leads its terminal's foreground group and has the name the
// core gave it (or one cut at the system's limit), and the shell runs with
// that group in its terminal's foreground. The rows are as ps printed them on
// macOS during the probe (pid, tpgid, stat, ucomm).
func TestTheLookReadsPsRows(t *testing.T) {
	const shell, fg = 88553, 88588
	for _, c := range []struct {
		name, out, core, want string
	}{
		{"a fake agent at work", "88553 88588 Ss   zsh\n88588 88588 S+   Python\n", "Python", ""},
		{"a native Claude Code, named by its version", "88553 88588 Ss   zsh\n88588 88588 S+   2.1.334\n", "2.1.334", ""},
		{"a name ps cut", "88553 88588 Ss   zsh\n88588 88588 S+   com.example.agen\n", "com.example.agent-helper", ""},
		{"a name Linux cut at 15", "88553 88588 Ss   zsh\n88588 88588 S+   com.example.age\n", "com.example.agent-helper", ""},
		{"a name of 14 that only starts the core's", "88553 88588 Ss   zsh\n88588 88588 S+   com.example.ag\n", "com.example.agent-helper", `is "com.example.ag" now`},
		{"a name with spaces", "88553 88588 Ss   zsh\n88588 88588 S+   Code Helper\n", "Code Helper", ""},
		{"the program ended, its shell back", "88553 88553 Ss+  zsh\n", "Python", "no process runs"},
		{"the program a zombie", "88553 88588 Ss   zsh\n88588 88588 Z+   Python\n", "Python", "zombie"},
		{"the program no longer leads the foreground", "88553 88553 Ss+  zsh\n88588 88553 S    Python\n", "Python", "no longer leads"},
		{"another program under the pid", "88553 88588 Ss   zsh\n88588 88588 S+   sleep\n", "Python", `is "sleep" now`},
		{"a short name that only starts the core's", "88553 88588 Ss   zsh\n88588 88588 S+   2.1.33\n", "2.1.334", `is "2.1.33" now`},
		{"the shell ended", "88588 88588 S+   Python\n", "Python", "shell (pid 88553) no longer runs"},
		{"another terminal's foreground", "88553 90000 Ss   zsh\n88588 88588 S+   Python\n", "Python", "foreground is process group 90000"},
		{"nothing", "", "Python", "no process runs"},
	} {
		err := hcterm.ForegroundNow(c.out, shell, fg, c.core)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v, want the program found in the foreground", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want an error saying %q", c.name, err, c.want)
		}
	}
}

// The default look's one ps asks for the shell's row and the program's,
// each column in its own -o with an empty header (procps may read a header
// after "=" to the end of its argument), and this system's ps answers both
// rows with the four columns and no header line. The probe's ps of the
// program alone would miss the shell's row, and every real Send would be
// refused.
func TestTheLooksPsAsksForTheShellAndTheProgram(t *testing.T) {
	want := []string{"-o", "pid=", "-o", "tpgid=", "-o", "stat=", "-o", "ucomm=", "-p", "88553,88588"}
	if got := hcterm.PsArgs(88553, 88588); !slices.Equal(got, want) {
		t.Fatalf("ps %q, want ps %q", got, want)
	}
	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	shell, fg := os.Getpid(), cmd.Process.Pid
	out, err := exec.CommandContext(t.Context(), "ps", hcterm.PsArgs(shell, fg)...).Output()
	if err != nil {
		t.Fatalf("ps %q: %v", hcterm.PsArgs(shell, fg), err)
	}
	rows := map[string]int{}
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) < 4 {
			t.Fatalf("ps printed %q, want rows of pid, tpgid, stat and name alone", out)
		}
		rows[f[0]] = len(f)
	}
	if len(rows) != 2 || rows[strconv.Itoa(shell)] == 0 || rows[strconv.Itoa(fg)] == 0 {
		t.Fatalf("ps printed %q, want the rows of pids %d and %d", out, shell, fg)
	}
}

// The default look asks the system's own table of processes (ps), never the
// core's sample: a program that runs but leads no terminal's foreground is
// refused, and one that has ended is a pid where no process runs.
func TestTheDefaultLookAsksTheSystem(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	// The look's ps gets a deadline of the test's own: macOS's ps reads the
	// kernel's whole table of processes even for two pids (about 0.25 s of
	// system time on a busy laptop), and beside a gate's other test
	// binaries, under a load average above 100, it was preempted thousands
	// of times and took more than the look's own psWait (2 s).
	const wait = time.Minute
	if err := hcterm.PsForegroundWithin(t.Context(), wait, os.Getpid(), pid, "sleep"); err == nil || !strings.Contains(err.Error(), "no longer leads") {
		t.Fatalf("look at a sleep in no terminal's foreground = %v, want it refused as no foreground's leader", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err := hcterm.PsForegroundWithin(t.Context(), wait, os.Getpid(), pid, "sleep"); err == nil || !strings.Contains(err.Error(), "no process runs") {
		t.Fatalf("look at a sleep that ended = %v, want no process there", err)
	}
}

// timerLate is a context whose deadline has passed while its timer has not
// fired yet: Deadline is in the past, Err still nil.
type timerLate struct {
	context.Context
	deadline time.Time
}

func (c timerLate) Deadline() (time.Time, bool) { return c.deadline, true }
