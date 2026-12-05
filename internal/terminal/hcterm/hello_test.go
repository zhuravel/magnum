package hcterm_test

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal/hcterm"
)

// Hello is the core's handshake and nothing after it: the core's protocol
// generation, version, id and name, and the methods and features it says it
// has, as the core says them, full or short. It sends no request, so a
// doctor's look at the core changes nothing in it.
func TestHelloIsTheHandshakeAlone(t *testing.T) {
	for _, c := range []struct {
		name string
		says helloAnswer
	}{
		{"hc 0.1.23's full answer", fullHello},
		{"a short answer", helloAnswer{methods: []string{"hello", "terminal.list"}, features: []string{}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCore(t)
			f.answerHello(c.says)
			b := f.backend("reviews")
			h, err := b.Hello(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if h.Generation != 1 || h.Version != "0.1.23" || h.CoreID != "a1d33657636bf2d43a9751c4270ab92a" || h.CoreName != "example" {
				t.Errorf("Hello = %+v, want generation 1, hc 0.1.23 and the core's id and name", h)
			}
			if !slices.Equal(h.Methods, c.says.methods) || !slices.Equal(h.Features, c.says.features) {
				t.Errorf("Hello's methods %q and features %q, want %q and %q", h.Methods, h.Features, c.says.methods, c.says.features)
			}
			if hellos, reqs := f.helloes(), f.requests(); len(hellos) != 1 || len(reqs) > 0 {
				t.Errorf("the core got %d hellos and the requests %v, want one hello and nothing after it", len(hellos), reqs)
			}
		})
	}
}

// Hello fails in the classes of every other call: no core is no server, a
// core of another generation is unsupported (never read with generation 1's
// shapes), and a hello that gets no answer fails at its own bound. Each
// error names the hello.
func TestHelloFailsInTheContractsClasses(t *testing.T) {
	for _, c := range []struct {
		name    string
		setup   func(f *fakeCore, b *hcterm.Backend)
		classes []string
		words   []string
	}{
		{"no core", func(f *fakeCore, _ *hcterm.Backend) { f.stop() }, []string{"ErrNoServer", "ErrUnavailable"}, nil},
		{"a core that refuses generation 1", func(f *fakeCore, _ *hcterm.Backend) { f.speak(2) }, []string{"ErrUnsupported"},
			[]string{"protocol generation 1 not supported", "this core speaks generation 2"}},
		{"a hello that answers another generation", func(f *fakeCore, _ *hcterm.Backend) {
			f.fail("hello", fakeAnswer{line: `{"id":1,"jsonrpc":"2.0","result":{"core":{"id":"a1d33657636bf2d43a9751c4270ab92a","name":"example"},"features":["status"],"framed":false,"generation":2,"methods":["hello"],"version":"0.2.0"}}`})
		}, []string{"ErrUnsupported"}, []string{"generation 2", "0.2.0", "generation 1"}},
		{"a hello that gets no answer", func(f *fakeCore, b *hcterm.Backend) {
			hcterm.SetHelloWait(b, 100*time.Millisecond)
			f.fail("hello", fakeAnswer{hang: true})
		}, []string{"ErrTimeout"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCore(t)
			b := f.backend("reviews")
			c.setup(f, b)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			start := time.Now()
			h, err := b.Hello(ctx)
			took := time.Since(start)
			if got := classesOf(err); !slices.Equal(got, c.classes) {
				t.Fatalf("Hello = %+v, %v in %v, want %v", h, err, got, c.classes)
			}
			if !strings.HasPrefix(err.Error(), "hc hello: ") {
				t.Errorf("Hello = %q, want it to name the hello", err.Error())
			}
			for _, w := range c.words {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("Hello = %q, want it to say %q", err.Error(), w)
				}
			}
			if took > 2*time.Second {
				t.Errorf("Hello took %v, the caller's deadline, want its own bound", took)
			}
		})
	}
}

// methodRef is a method of the core's API quoted in the adapter's code.
var methodRef = regexp.MustCompile(`"(hello|(?:terminal|server)\.[a-z_]+)"`)

// Methods are the core's methods the adapter calls, every one and no other:
// each method quoted in the package's code is in it, and each of it is
// quoted somewhere but in hello.go, where Methods itself lists them. A call
// of a new method fails this test until Methods names it, so the doctor's
// check of a core's methods keeps up.
func TestMethodsAreTheMethodsTheAdapterCalls(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	all, outside := map[string]bool{}, map[string]bool{}
	for _, e := range files {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range methodRef.FindAllStringSubmatch(string(src), -1) {
			all[m[1]] = true
			if name != "hello.go" {
				outside[m[1]] = true
			}
		}
	}
	methods := hcterm.Methods()
	if !slices.IsSorted(methods) {
		t.Errorf("Methods() = %q, want them sorted", methods)
	}
	for m := range all {
		if !slices.Contains(methods, m) {
			t.Errorf("the adapter calls %s, which Methods() = %q leaves out", m, methods)
		}
	}
	for _, m := range methods {
		if !outside[m] {
			t.Errorf("Methods() names %s, which the adapter never calls", m)
		}
	}
	if len(methods) == 0 {
		t.Fatal("Methods() is empty")
	}
	methods[0] = "changed"
	if hcterm.Methods()[0] == "changed" {
		t.Error("Methods() shares its slice with its caller")
	}
}

// The core the adapter needs says the status feature (each terminal's
// program status, which the agents' states are read from) and is hc 0.1.23
// or later, whose answers the adapter's shapes are.
func TestTheAdapterNeedsTheStatusFeatureAndHc0123(t *testing.T) {
	if got := hcterm.Features(); !slices.Equal(got, []string{"status"}) {
		t.Errorf("Features() = %q, want status", got)
	}
	if hcterm.MinVersion != "0.1.23" {
		t.Errorf("MinVersion = %q, want 0.1.23", hcterm.MinVersion)
	}
}

// ParseServerStatus reads what `hc server start`, `restart` and `status`
// print with --json: the core's id and name, its version, its pid and its
// live terminals. An answer with no pid (`hc server stop`'s, or none at all)
// or that is not JSON is an error.
func TestParseServerStatusReadsTheCoresRecord(t *testing.T) {
	const probed = `{"core":{"id":"36dbf7f16242d6eee2a92531835363da","name":"example"},"finished":0,"holder":null,"holders":[],` +
		`"installed_by":null,"keeps_running_after_logout":null,"live":2,"logout_linger_user":null,"pid":12478,"uptime_ms":0,"version":"0.1.23"}` + "\n"
	got, err := hcterm.ParseServerStatus([]byte(probed))
	if err != nil {
		t.Fatal(err)
	}
	if want := (hcterm.ServerStatus{CoreID: "36dbf7f16242d6eee2a92531835363da", CoreName: "example", Version: "0.1.23", PID: 12478, Live: 2}); got != want {
		t.Errorf("ParseServerStatus = %+v, want %+v", got, want)
	}
	for _, bad := range []string{`{"stopped":true}`, `{"stopped":false}`, `{"core":{"id":"x"},"pid":null,"version":"0.1.23"}`,
		`{"core":{"id":"x"},"pid":0,"version":"0.1.23"}`, "", "hc: no such command"} {
		if got, err := hcterm.ParseServerStatus([]byte(bad)); err == nil {
			t.Errorf("ParseServerStatus(%q) = %+v, want an error", bad, got)
		}
	}
}

// EnvUnset names, and never shows the value of, every variable that would
// send an hc call or the core it starts elsewhere: HC_* (the session, the
// socket, a terminal's id) and REX_*, from the environment it is given, and
// XDG_STATE_HOME and XDG_RUNTIME_DIR always (hc keeps the session's state
// and socket under them).
func TestEnvUnsetNamesWhatWouldMoveTheSession(t *testing.T) {
	environ := []string{"PATH=/usr/bin:/bin", "HOME=/Users/alice", "HC_SESSION=alice-own", "HC_SOCKET=/tmp/alice.sock",
		"REX_SERVER=unix:///tmp/rex.sock", "XDG_STATE_HOME=/tmp/alice-state", "XDG_CONFIG_HOME=/tmp/alice-config", "HCX=1",
		"MY_HC_THING=1", "HC_SESSION=twice"}
	got := hcterm.EnvUnset(environ)
	want := []string{"HC_SESSION", "HC_SOCKET", "REX_SERVER", "XDG_RUNTIME_DIR", "XDG_STATE_HOME"}
	if !slices.Equal(got, want) {
		t.Errorf("EnvUnset = %q, want %q", got, want)
	}
	for _, name := range got {
		if strings.Contains(name, "=") || strings.Contains(name, "/") {
			t.Errorf("EnvUnset gave %q, want names alone", name)
		}
	}
	if got := hcterm.EnvUnset(nil); !slices.Equal(got, []string{"XDG_RUNTIME_DIR", "XDG_STATE_HOME"}) {
		t.Errorf("EnvUnset(nil) = %q, want the XDG names alone", got)
	}
}
