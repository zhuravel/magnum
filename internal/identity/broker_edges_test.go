package identity

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// opCount counts the requests of op the fake broker read.
func (f *fakeBroker) opCount(op string) int {
	n := 0
	for _, o := range f.ops() {
		if o == op {
			n++
		}
	}
	return n
}

// slowConn is a connection whose writes start after a pause: long enough
// for a cancel of the caller's ctx to land between the dial and the write.
type slowConn struct{ net.Conn }

func (c slowConn) Write(p []byte) (int, error) {
	time.Sleep(50 * time.Millisecond)
	return c.Conn.Write(p)
}

// A ctx that ends between the dial and the write (a daemon's shutdown, a
// caller's deadline) still sends the whole request line: a connection
// closed with no bytes, or with part of a line, is a bad_request from an
// allowed peer to the broker, and every such refusal pages its admin.
func TestACancelBetweenTheDialAndTheWriteStillSendsTheWholeLine(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(kb.clock.Now))
	ctx, cancel := context.WithCancel(t.Context())
	dial := b.dial
	b.dial = func(ctx context.Context, socket string) (net.Conn, error) {
		conn, err := dial(ctx, socket)
		cancel()
		if err != nil {
			return nil, err
		}
		return slowConn{conn}, nil
	}
	_, _ = b.Hello(ctx, true)
	deadline := time.Now().Add(5 * time.Second)
	for kb.connCount() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	for len(kb.ops()) < kb.connCount() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got, conns := kb.ops(), kb.connCount(); conns != 1 || !slices.Equal(got, []string{"hello"}) {
		t.Fatalf("the broker saw %d connections and the requests %v, want one whole hello line", conns, got)
	}

	// A ctx that ended before the dial opens no connection at all.
	done, stop := context.WithCancel(t.Context())
	stop()
	if _, err := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001)).Hello(done, true); err == nil {
		t.Error("Hello on an ended ctx = nil, want its error")
	}
	if n := kb.connCount(); n != 1 {
		t.Errorf("an ended ctx connected: %d connections, want 1", n)
	}
}

// After the broker restarts while GitHub fails, the App still waits the
// backoff of a failed mint (30 s) before it asks again: the restart drops
// the cached token once, not the backoff at every Token call, so the
// broker's hourly budget does not burn on retries.
func TestABrokerRestartKeepsTheBackoffOfAFailedMint(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	a, _, b := newBrokerApp(t, kb, reviewUnitCgroup)
	if _, err := a.Token(t.Context()); err != nil {
		t.Fatal(err)
	}
	kb.setInstance(testInstanceB)
	kb.setAnswer(func(req map[string]any) string {
		if req["op"] == "mint" {
			return `{"error":"github","status":502,"why":"bad gateway"}`
		}
		return kb.ok(req)
	})
	if _, err := b.Hello(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	before := kb.opCount("mint")
	for range 4 {
		if _, err := a.Token(t.Context()); err == nil {
			t.Fatal("Token after the restart = nil error, want the failed mint's")
		}
		clock.Advance(5 * time.Second)
	}
	if n := kb.opCount("mint") - before; n != 1 {
		t.Fatalf("%d mints in 20 s after the restart, want 1 (ops %v)", n, kb.ops())
	}
	clock.Advance(15 * time.Second)
	_, _ = a.Token(t.Context())
	if n := kb.opCount("mint") - before; n != 2 {
		t.Fatalf("%d mints once the backoff passed, want 2", n)
	}
}

// A mint in flight across a broker restart answers from the old instance
// after a hello saw the new one: the broker revoked that token at its
// stop. The client neither takes the old instance back (which would count
// a restart again) nor hands the dead token out: it asks the new instance
// once more.
func TestALateAnswerOfTheBrokerBeforeItsRestartIsNeverUsed(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(clock.Now))
	if _, err := b.Hello(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	asked, release := make(chan struct{}), make(chan struct{})
	var answered atomic.Bool
	kb.setAnswer(func(req map[string]any) string {
		if req["op"] == "mint" && answered.CompareAndSwap(false, true) {
			close(asked)
			<-release
			exp := clock.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05Z")
			return fmt.Sprintf(`{"expires_at":%q,"instance":%q,"ok":true,"token":"ghs_testbrokerdeadxxxxxxxxxxxxxx"}`, exp, testInstanceA)
		}
		return kb.ok(req)
	})
	type minted struct {
		tok brokerToken
		err error
	}
	got := make(chan minted, 1)
	go func() {
		tok, err := b.Mint(context.Background(), "kb", []string{"example-repo"}, map[string]string{"contents": "read"})
		got <- minted{tok, err}
	}()
	<-asked
	kb.setInstance(testInstanceB)
	if _, err := b.Hello(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if g := b.Generation(); g != 1 {
		t.Fatalf("generation after the restart = %d, want 1", g)
	}
	close(release)
	m := <-got
	if m.err != nil || strings.Contains(m.tok.Token, "dead") || !strings.HasPrefix(m.tok.Token, "ghs_testbroker") {
		t.Fatalf("Mint = %q, %v; want a token of the new instance", m.tok.Token, m.err)
	}
	if g, inst := b.Generation(), b.instanceOf(); g != 1 || inst != testInstanceB {
		t.Fatalf("after the late answer: generation %d, instance %s; want 1 and the new instance", g, inst)
	}
}

// A late refusal of the broker before its restart (a policy the admin
// fixed with the restart) is neither returned nor remembered: the request
// goes once more, to the new instance.
func TestALateRefusalOfTheBrokerBeforeItsRestartIsNeverRemembered(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(clock.Now))
	if _, err := b.Hello(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	asked, release := make(chan struct{}), make(chan struct{})
	var answered atomic.Bool
	kb.setAnswer(func(req map[string]any) string {
		if req["op"] == "mint" && answered.CompareAndSwap(false, true) {
			close(asked)
			<-release
			return fmt.Sprintf(`{"error":"policy","instance":%q,"status":422,"why":"identity kb: contents not allowed"}`, testInstanceA)
		}
		return kb.ok(req)
	})
	got := make(chan error, 1)
	go func() {
		_, err := b.Mint(context.Background(), "kb", []string{"example-repo"}, map[string]string{"contents": "read"})
		got <- err
	}()
	<-asked
	kb.setInstance(testInstanceB)
	if _, err := b.Hello(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-got; err != nil {
		t.Fatalf("Mint = %v, want a token of the new instance", err)
	}
	if _, err := b.Mint(t.Context(), "kb", []string{"example-repo"}, map[string]string{"contents": "read"}); err != nil {
		t.Fatalf("the next Mint = %v: the late refusal was remembered", err)
	}
}

// No token in an answer reaches an error's words: a mint answer whose
// token or expiry the client cannot use, and a refusal whose reason holds
// a token, both go through the fake broker's socket.
func TestATokenInAnAnswerNeverReachesTheError(t *testing.T) {
	const tok = "ghs_abcdefghijklmnopqrstuvwxyz0123456789"
	for name, answer := range map[string]string{
		"a token of another shape": `{"expires_at":"2099-01-01T00:00:00Z","instance":"` + testInstanceA + `","ok":true,"token":"` + tok + `!"}`,
		"no usable expiry":         `{"expires_at":"soon","instance":"` + testInstanceA + `","ok":true,"token":"` + tok + `"}`,
		"a field of another shape": `{"expires_at":7,"instance":"` + testInstanceA + `","ok":true,"token":"` + tok + `"}`,
		"a refusal naming it":      `{"error":"policy","status":422,"why":"denied ` + tok + `"}`,
		"github naming it":         `{"error":"github","status":502,"why":"upstream said ` + tok + `"}`,
		"not one JSON object":      `{"token":"` + tok + `"`,
	} {
		t.Run(name, func(t *testing.T) {
			kb := newFakeBroker(t, newClock())
			kb.setAnswer(func(req map[string]any) string {
				if req["op"] == "mint" {
					return answer
				}
				return kb.ok(req)
			})
			b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(kb.clock.Now))
			_, err := b.Mint(t.Context(), "kb", []string{"example-repo"}, map[string]string{"contents": "read"})
			if err == nil {
				t.Fatal("Mint = nil error")
			}
			if strings.Contains(err.Error(), "ghs_") || strings.Contains(err.Error(), "abcdefghijklmnop") {
				t.Errorf("the error carries the token: %v", err)
			}
		})
	}
}

// The cgroups the client asks from follow the daemons' configured units
// ([daemon] and [factory] systemd_unit, the server's infrastructure names
// them): a unit of another name is refused like any other, and no units
// given are the defaults.
func TestTheBrokerClientAsksFromTheConfiguredDaemonUnits(t *testing.T) {
	units := WithBrokerUnits("example-review.service", "example-factory.service")
	for cg, ok := range map[string]bool{
		"/user.slice/user-1001.slice/example-review.service":  true,
		"/user.slice/user-1001.slice/example-factory.service": true,
		"/user.slice/user-1001.slice/session-3.scope":         true,
		reviewUnitCgroup: false,
		"/user.slice/user-1001.slice/magnum-factory.service": false,
	} {
		b := NewBroker("/nonexistent", WithBrokerCgroup(cgroupOf(cg), 1001), units)
		if err := b.Place(); (err == nil) != ok {
			t.Errorf("Place in %s = %v, want allowed %v", cg, err, ok)
		}
	}
	if err := NewBroker("/nonexistent", WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerUnits()).Place(); err != nil {
		t.Errorf("Place with no units given = %v, want the default units allowed", err)
	}
	one, other := SharedBroker("/nonexistent-l5c", "a.service", "b.service"), SharedBroker("/nonexistent-l5c", "c.service", "d.service")
	if one == other || one != SharedBroker("/nonexistent-l5c", "a.service", "b.service") {
		t.Error("SharedBroker keys on the socket alone, want the socket and the units")
	}
	if SharedBroker("/nonexistent-l5c") != SharedBroker("/nonexistent-l5c", "magnum-review.service", "magnum-factory.service") {
		t.Error("the defaults named and unnamed give two clients of one broker")
	}
	var pe *BrokerPlaceError
	err := NewBroker("/nonexistent", WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), units).Place()
	if !errors.As(err, &pe) || !strings.Contains(err.Error(), "example-review.service") {
		t.Errorf("Place's refusal = %v, want the units it allows named", err)
	}
}
