package services

import (
	"context"
	"errors"
	"net"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeConn is the connection a fake dial hands out: a probe may only close
// it. Any read or write fails the test that owns it.
type fakeConn struct {
	net.Conn // nil: any other method panics
	t        *testing.T
	d        *fakeDialer
}

func (c fakeConn) Read([]byte) (int, error) {
	c.t.Error("the check read from a service")
	return 0, errors.New("no reads")
}

func (c fakeConn) Write([]byte) (int, error) {
	c.t.Error("the check wrote to a service")
	return 0, errors.New("no writes")
}

func (c fakeConn) Close() error {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	c.d.closes++
	return nil
}

// fakeDialer answers the dials of the services it is told are down with
// err, the others with a fakeConn; it counts the dials, by address, and the
// closes, and holds every dial while gate is set.
type fakeDialer struct {
	t      *testing.T
	mu     sync.Mutex
	down   map[string]error
	dials  map[string]int
	closes int
	gate   chan struct{}
}

func newFakeDialer(t *testing.T) *fakeDialer {
	t.Helper()
	return &fakeDialer{t: t, down: map[string]error{}, dials: map[string]int{}}
}

// refused is the error a connect to a stopped server gets.
var refused = &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}

func (d *fakeDialer) set(addr string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err == nil {
		delete(d.down, addr)
		return
	}
	d.down[addr] = err
}

func (d *fakeDialer) count(addr string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dials[addr]
}

func (d *fakeDialer) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > Timeout {
		d.t.Errorf("a dial of %s with no bound of %s", addr, Timeout)
	}
	d.mu.Lock()
	gate := d.gate
	d.mu.Unlock()
	if gate != nil {
		<-gate
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dials[addr]++
	if err := d.down[addr]; err != nil {
		return nil, err
	}
	return fakeConn{t: d.t, d: d}, nil
}

// clock is a test's clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

var t0 = time.Date(2026, 11, 24, 15, 35, 0, 0, time.Local)

// check runs one Check of svcs and waits for its probes.
func check(c *Checker, svcs ...Service) {
	c.Check(context.Background(), svcs...)
	c.Wait()
}

// The check only connects and closes: it reads nothing, writes nothing and
// asks nothing of the service, so it can neither change nor start one.
func TestTheCheckOnlyConnectsAndCloses(t *testing.T) {
	d, clk := newFakeDialer(t), &clock{now: t0}
	c := New(d.dial, "", clk.Now)
	check(c, mysql, shopRedis)
	if d.count(mysql.Addr) != 1 || d.count(shopRedis.Addr) != 1 || d.closes != 2 {
		t.Fatalf("dials %v, closes %d: want one connect and one close of each", d.dials, d.closes)
	}
	if st := c.State(mysql); !st.Known || st.Down {
		t.Fatalf("an answering MySQL is %+v", st)
	}
}

// A daemon probes a service at most once a minute: the answer is cached
// between, and a failure keeps the time of the first one of its streak.
func TestACheckProbesEachServiceAtMostOnceAMinute(t *testing.T) {
	d, clk := newFakeDialer(t), &clock{now: t0}
	c := New(d.dial, "", clk.Now)
	d.set(mysql.Addr, refused)
	check(c, mysql)
	clk.add(59 * time.Second)
	check(c, mysql)
	if n := d.count(mysql.Addr); n != 1 {
		t.Fatalf("%d dials within the minute, want one", n)
	}
	clk.add(time.Second)
	check(c, mysql)
	if n := d.count(mysql.Addr); n != 2 {
		t.Fatalf("%d dials after the minute, want two", n)
	}
	st := c.State(mysql)
	if !st.Down || st.Cause != CauseRefuses || !st.Since.Equal(t0) || !st.At.Equal(t0.Add(time.Minute)) {
		t.Fatalf("a refusing MySQL is %+v, want down since the first failure", st)
	}
	d.set(mysql.Addr, context.DeadlineExceeded)
	clk.add(time.Minute)
	check(c, mysql)
	if st := c.State(mysql); st.Cause != CauseSilent || !st.Since.Equal(t0) {
		t.Fatalf("a MySQL that stops answering is %+v, want silent, down since the first failure", st)
	}
	d.set(mysql.Addr, nil)
	clk.add(time.Minute)
	check(c, mysql)
	if st := c.State(mysql); st.Down || !st.Since.IsZero() {
		t.Fatalf("a MySQL that answers again is %+v", st)
	}
}

// A tick never waits for a dial: Check returns while the probe hangs, and
// the cache answers unknown until it ends; a second Check meanwhile starts
// no second probe.
func TestTheCheckNeverWaitsForADial(t *testing.T) {
	d, clk := newFakeDialer(t), &clock{now: t0}
	d.gate = make(chan struct{})
	c := New(d.dial, "", clk.Now)
	done := make(chan struct{})
	go func() {
		c.Check(context.Background(), mysql)
		clk.add(2 * time.Minute)
		c.Check(context.Background(), mysql)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Check waited for the dial")
	}
	if st := c.State(mysql); st.Known {
		t.Fatalf("the state %+v before the probe ended, want unknown", st)
	}
	d.mu.Lock()
	close(d.gate)
	d.gate = nil
	d.mu.Unlock()
	c.Wait()
	if n := d.count(mysql.Addr); n != 1 {
		t.Fatalf("%d dials, want one: a probe ran already", n)
	}
	if st := c.State(mysql); !st.Known || st.Down {
		t.Fatalf("the state %+v after the probe", st)
	}
}

// A failure that may be the service's takes one probe of its own, unless
// the cache is younger than 10 seconds.
func TestAFreshProbeRunsUnlessTheAnswerIsYoungerThanTenSeconds(t *testing.T) {
	d, clk := newFakeDialer(t), &clock{now: t0}
	c := New(d.dial, "", clk.Now)
	check(c, mysql)
	d.set(mysql.Addr, refused)
	clk.add(9 * time.Second)
	if st := c.Fresh(context.Background(), mysql); st.Down || d.count(mysql.Addr) != 1 {
		t.Fatalf("a fresh probe within 10 seconds = %+v after %d dials, want the cache", st, d.count(mysql.Addr))
	}
	clk.add(time.Second)
	if st := c.Fresh(context.Background(), mysql); !st.Down || !st.Since.Equal(t0.Add(10*time.Second)) || d.count(mysql.Addr) != 2 {
		t.Fatalf("a fresh probe after 10 seconds = %+v after %d dials, want it down from now", st, d.count(mysql.Addr))
	}
	if st := c.State(mysql); !st.Down {
		t.Fatalf("the cache %+v after a fresh probe that failed", st)
	}
}

// A fixture with no dialer checks nothing: no Checker, every service
// unknown, never down.
func TestNoDialerChecksNothing(t *testing.T) {
	c := New(nil, "", nil)
	if c != nil {
		t.Fatalf("New with no dialer = %v, want none", c)
	}
	c.Check(context.Background(), mysql)
	c.Wait()
	if st := c.State(mysql); st.Known || st.Down {
		t.Fatalf("a nil Checker's state %+v", st)
	}
	if st := c.Fresh(context.Background(), mysql); st.Known || st.Down {
		t.Fatalf("a nil Checker's fresh probe %+v", st)
	}
	if s := c.MySQL(); s.Valid() {
		t.Fatalf("a nil Checker's MySQL %+v", s)
	}
}

// The slots' question at a failed reload: the first service the pool needs
// that a fresh probe finds down, in words; "" for a pool that needs none,
// and with no Checker.
func TestPoolDownNamesTheFirstServiceThePoolNeedsThatIsDown(t *testing.T) {
	d, clk := newFakeDialer(t), &clock{now: t0}
	c := New(d.dial, "", clk.Now)
	cfg := needsConfig()
	d.set(shopRedis.Addr, refused)
	if got := c.PoolDown(context.Background(), cfg, cfg.Pools[0]); got != "Redis on 127.0.0.1:6379 refuses" {
		t.Fatalf("example/shop's pool: %q", got)
	}
	if got := c.PoolDown(context.Background(), cfg, cfg.Pools[1]); got != "" {
		t.Fatalf("example/web's pool, which needs nothing: %q", got)
	}
	var none *Checker
	if got := none.PoolDown(context.Background(), cfg, cfg.Pools[0]); got != "" {
		t.Fatalf("no Checker: %q", got)
	}
}

// An answer the work may go by (State.Trusted): none before the first probe
// answers (a daemon that just started), one younger than 2 × Interval, or
// one the daemon's previous tick asked for however old (ticks further apart
// than that never hold the work for good); one older that the previous tick
// did not ask for (the factory checked the service hours ago) is unknown.
// The words of the wait for the check never say the service needs you.
func TestAnAnswerIsUnknownBeforeAProbeAndOnceTooOldUnlessTheLastTickAskedForIt(t *testing.T) {
	now := t0
	for _, c := range []struct {
		name  string
		st    State
		since time.Time
		want  bool
	}{
		{"no answer yet", State{}, time.Time{}, false},
		{"no answer, a tick before", State{}, now.Add(-time.Minute), false},
		{"90 seconds old", State{Known: true, At: now.Add(-90 * time.Second)}, time.Time{}, true},
		{"a down answer 90 seconds old", State{Known: true, Down: true, At: now.Add(-90 * time.Second)}, time.Time{}, true},
		{"2 minutes old", State{Known: true, At: now.Add(-StaleAfter)}, time.Time{}, false},
		{"hours old, the last tick did not ask", State{Known: true, At: now.Add(-3 * time.Hour)}, now.Add(-45 * time.Second), false},
		{"5 minutes old, the last tick asked for it", State{Known: true, At: now.Add(-5 * time.Minute)}, now.Add(-5 * time.Minute), true},
	} {
		if got := c.st.Trusted(now, c.since); got != c.want {
			t.Errorf("%s: Trusted = %v, want %v", c.name, got, c.want)
		}
	}
	if got := Unchecked(mysql, State{}); got != "waits for the first check of MySQL on 127.0.0.1:3306" {
		t.Errorf("before any answer %q", got)
	}
	if got := Unchecked(mysql, State{Known: true, At: now.Add(-time.Hour)}); got != "waits for a fresh check of MySQL on 127.0.0.1:3306" {
		t.Errorf("after one too old %q", got)
	}
}
