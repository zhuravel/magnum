package opener

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const page = "https://github.com/example/shop/pull/83"

// mac is the program at your end: it answers each page with reply, and
// opened gets what it was asked to open.
type mac struct {
	in     *io.PipeWriter
	opened chan string
	done   chan error
}

func connect(t *testing.T, socket string, reply func(Line) *Answer) *mac {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	m := &mac{in: inW, opened: make(chan string, 8), done: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { m.done <- Serve(ctx, socket, inR, outW); _ = outW.Close() }()
	sc := bufio.NewScanner(outR)
	var hello Line
	if !sc.Scan() || json.Unmarshal(sc.Bytes(), &hello) != nil || !hello.Hello || hello.V != Version {
		cancel()
		t.Fatalf("first line %q (%v)", sc.Text(), <-m.done)
	}
	go func() {
		for sc.Scan() {
			var l Line
			if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
				t.Errorf("line %q: %v", sc.Text(), err)
				continue
			}
			m.opened <- l.Open
			if a := reply(l); a != nil {
				b, _ := json.Marshal(a)
				_, _ = inW.Write(append(b, '\n'))
			}
		}
	}()
	t.Cleanup(func() { cancel(); _ = inW.Close() })
	return m
}

func opens(l Line) *Answer { return &Answer{ID: l.ID, OK: true} }

// A socket path is short on every system: the test's own folder may not be.
func socketIn(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "opn") //nolint:usetesting // t.TempDir is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "run", "opener.sock")
}

func TestAPageReachesYourMachineAndTheScreenHearsIt(t *testing.T) {
	sock := socketIn(t)
	m := connect(t, sock, opens)
	if err := Ask(t.Context(), sock, page); err != nil {
		t.Fatal(err)
	}
	if got := <-m.opened; got != page {
		t.Fatalf("opened %q", got)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket %v, %v; want mode 0600", fi, err)
	}
}

func TestARefusalOfYourMachineIsTheScreensError(t *testing.T) {
	sock := socketIn(t)
	connect(t, sock, func(l Line) *Answer { return &Answer{ID: l.ID, Error: "host not\x1b[2J allowed"} })
	err := Ask(t.Context(), sock, page)
	if err == nil || !strings.Contains(err.Error(), "host not [2J allowed") {
		t.Fatalf("err = %v, want the refusal without control characters", err)
	}
}

func TestWithoutAConnectionNobodyOpensIt(t *testing.T) {
	sock := socketIn(t)
	if err := Ask(t.Context(), sock, page); !errors.Is(err, ErrNobody) {
		t.Fatalf("err = %v, want ErrNobody", err)
	}
	m := connect(t, sock, opens)
	_ = m.in.Close() // the SSH connection ends
	if err := <-m.done; err != nil {
		t.Fatalf("Serve = %v, want nil at the end of its connection", err)
	}
	if err := Ask(t.Context(), sock, page); !errors.Is(err, ErrNobody) {
		t.Fatalf("after the connection: %v, want ErrNobody", err)
	}
}

// A machine that never answers (a connection that hangs) lets the screen go
// on after its wait, not later.
func TestASilentMachineEndsWithTheWait(t *testing.T) {
	sock := socketIn(t)
	connect(t, sock, func(Line) *Answer { return nil })
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := Ask(ctx, sock, page); err == nil {
		t.Fatal("Ask said it was opened")
	}
}

// A new connection takes over from one that hangs, which then ends and
// leaves the new one's socket alone.
func TestANewConnectionTakesOver(t *testing.T) {
	sock := socketIn(t)
	old := connect(t, sock, opens)
	fresh := connect(t, sock, opens)
	if err := Ask(t.Context(), sock, page); err != nil {
		t.Fatal(err)
	}
	if got := <-fresh.opened; got != page || len(old.opened) != 0 {
		t.Fatalf("the new one opened %q, the old one %d pages", got, len(old.opened))
	}
	if err := <-old.done; !errors.Is(err, errTaken) { // its machine connects again
		t.Fatalf("the old one ended with %v, want errTaken", err)
	}
	if err := Ask(t.Context(), sock, page); err != nil {
		t.Fatalf("after the old one ended: %v", err)
	}
}

func TestOnlyAnHTTPSAddressIsSent(t *testing.T) {
	sock := socketIn(t)
	m := connect(t, sock, opens)
	for _, bad := range []string{"", "http://example.com", "file:///etc/passwd", "https://", "https://a@example.com/", "-a Calculator",
		"https://example.com/\n", "https://example.com/é", "https://example.com/" + strings.Repeat("a", maxURL)} {
		if err := Ask(t.Context(), sock, bad); err == nil {
			t.Errorf("%.40q was sent", bad)
		}
		if err := (&server{}).pass(t.Context(), request{Open: bad}); err == nil { // a request that did not come through Ask
			t.Errorf("%.40q was passed on", bad)
		}
	}
	if len(m.opened) != 0 {
		t.Fatalf("%d pages reached your machine", len(m.opened))
	}
}

func TestAFileInTheSocketsPlaceIsKept(t *testing.T) {
	sock := socketIn(t)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sock, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Serve(t.Context(), sock, strings.NewReader(""), io.Discard); err == nil {
		t.Fatal("Serve took the place of a file")
	}
	if b, err := os.ReadFile(sock); err != nil || string(b) != "mine" {
		t.Fatalf("file = %q, %v", b, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(sock), ".o*")); len(left) != 0 {
		t.Fatalf("left %v", left)
	}
}

// A connection that takes no line holds neither a screen's answer nor the
// end of Serve.
func TestAConnectionThatTakesNothingEnds(t *testing.T) {
	sock := socketIn(t)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer func() { _ = outR.Close() }()
	done := make(chan error, 1)
	go func() { done <- Serve(t.Context(), sock, inR, outW) }()
	if _, err := bufio.NewReaderSize(outR, 16).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	for range 2 { // the first one's line is stuck in the pipe
		if err := Ask(ctx, sock, page); err == nil {
			t.Fatal("Ask said it was opened")
		}
	}
	_ = inW.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not end")
	}
}

var pane = Pane{Session: "magnum", Space: "reviews", Tab: "mg-abc", Terminal: "t5y"}

func TestAPaneReachesYourMachineWithItsPlace(t *testing.T) {
	sock := socketIn(t)
	got := make(chan Line, 1)
	connect(t, sock, func(l Line) *Answer { got <- l; return opens(l) })
	if err := Show(t.Context(), sock, pane); err != nil {
		t.Fatal(err)
	}
	if l := <-got; l.Open != "" || l.Show == nil || *l.Show != pane {
		t.Fatalf("your machine got %+v", l)
	}
}

func TestAPaneThatYourMachineRefusesIsAnError(t *testing.T) {
	sock := socketIn(t)
	connect(t, sock, func(l Line) *Answer { return &Answer{ID: l.ID, Error: "no window"} })
	if err := Show(t.Context(), sock, pane); err == nil || !strings.Contains(err.Error(), "no window") {
		t.Fatalf("Show = %v, want the refusal", err)
	}
	if err := Show(t.Context(), socketIn(t), pane); !errors.Is(err, ErrNobody) {
		t.Fatalf("Show with no connection = %v, want ErrNobody", err)
	}
}

func TestOnlyIdsAreSentAsAPane(t *testing.T) {
	for name, p := range map[string]Pane{
		"no terminal": {Session: "magnum", Space: "reviews", Tab: "mg-abc"},
		"a space":     {Session: "magnum", Space: "my reviews", Tab: "mg-abc", Terminal: "t5y"},
		"a quote":     {Session: "magnum", Space: "reviews", Tab: `mg"abc`, Terminal: "t5y"},
		"a machine":   {Session: "magnum", Space: "reviews", Tab: "mg-abc", Terminal: "other/t5y"},
		"too long":    {Session: "magnum", Space: strings.Repeat("a", maxID+1), Tab: "mg-abc", Terminal: "t5y"},
	} {
		if CheckPane(p) == nil {
			t.Errorf("%s: %+v is sent", name, p)
		}
	}
	if err := (request{Open: page, Show: &pane}).check(); err == nil {
		t.Error("a page and a pane in one request are sent")
	}
	if err := (request{}).check(); err == nil {
		t.Error("an empty request is sent")
	}
}
