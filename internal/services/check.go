package services

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

const (
	// Interval is how often one daemon probes a service at most (Check).
	Interval = time.Minute
	// Timeout bounds one probe: a connect that has not answered by then
	// does not answer.
	Timeout = 2 * time.Second
	// FreshAfter is how old the cached answer must be before a failure that
	// may be the service's takes a probe of its own (Fresh).
	FreshAfter = 10 * time.Second
	// StaleAfter is how old a service's newest answer may be before the work
	// that needs the service takes it as unknown (State.Trusted).
	StaleAfter = 2 * Interval
)

// The causes of a service that is down (State.Cause), as the words say them.
const (
	CauseRefuses = "refuses"
	CauseSilent  = "does not answer"
)

// Dialer connects to a service: net.Dialer.DialContext in a daemon (Dial),
// a fake in every test. A probe dials, then closes what it got: no byte goes
// to the service.
type Dialer func(ctx context.Context, network, addr string) (net.Conn, error)

// Dial is the real Dialer, which only the daemons' builders wire.
func Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, addr)
}

// State is what the last probe of a service found: whether one ran (Known),
// whether it is down and why (Cause), since when it is down in a row (the
// first failed probe of the streak; zero while it answers) and when the last
// probe ran (At).
type State struct {
	Known bool
	Down  bool
	Cause string
	Since time.Time
	At    time.Time
}

// Trusted reports whether s, a service's cached answer, is one the work that
// needs the service may go by at now: a probe answered since the daemon
// started, and that answer is younger than StaleAfter or came since since,
// the start of the daemon's previous tick (zero: none). Any other answer is
// unknown: none yet (a daemon that just started, whose first dispatch must
// not meet a service that is down), or one older than StaleAfter that the
// daemon's previous tick did not ask for (the factory checks a service only
// while work needs it, so its cache can hold an "up" from hours ago). The
// work that needs a service whose answer is unknown waits for a probe, which
// it starts (Checker.Check), and goes by that answer at the next tick: the
// answer the daemon's previous tick asked for is trusted however old, so a
// daemon whose ticks come further apart than StaleAfter (a long poll, a slow
// tick) never holds its work for good.
func (s State) Trusted(now, since time.Time) bool {
	return s.Known && (now.Sub(s.At) < StaleAfter || !since.IsZero() && !s.At.Before(since))
}

// Unchecked are the words of the wait of work that needs svc while its
// answer s is not Trusted: "waits for the first check of MySQL on
// 127.0.0.1:3306" before any answer, "waits for a fresh check of MySQL on
// 127.0.0.1:3306" after one too old. Nothing is known of the service yet, so
// they never say it needs you.
func Unchecked(svc Service, s State) string {
	if !s.Known {
		return "waits for the first check of " + svc.String()
	}
	return "waits for a fresh check of " + svc.String()
}

// Checker probes services and caches their answers, for one daemon. A nil
// Checker checks nothing: every service is unknown, never down, so it holds
// nothing (a test fixture, a CLI's App).
type Checker struct {
	dial  Dialer
	now   func() time.Time
	mysql Service

	mu   sync.Mutex
	seen map[Service]*probeState
	wg   sync.WaitGroup
}

// probeState is a service's cache: its state, and whether a probe of Check's
// runs now.
type probeState struct {
	state   State
	running bool
}

// New is a Checker that dials with dial, at the clock now (nil: time.Now),
// for the MySQL mysqlDSN names ("" is mysqlx.DefaultDSN; one the check cannot
// dial is none). A nil dial makes no Checker (nil).
func New(dial Dialer, mysqlDSN string, now func() time.Time) *Checker {
	if dial == nil {
		return nil
	}
	if now == nil {
		now = time.Now
	}
	mysql, _ := MySQLAt(mysqlDSN) // a DSN the check cannot dial: no MySQL is checked
	return &Checker{dial: dial, now: now, mysql: mysql, seen: map[Service]*probeState{}}
}

// MySQL is the machine's MySQL both daemons open (zero for none, and for a
// nil Checker).
func (c *Checker) MySQL() Service {
	if c == nil {
		return Service{}
	}
	return c.mysql
}

// Check starts, off the caller's goroutine, a probe of each of svcs whose
// last one is Interval old or more and none runs: the caller never waits for
// a dial, and reads the answers later (State). Probes end with ctx, bounded
// by Timeout.
func (c *Checker) Check(ctx context.Context, svcs ...Service) {
	if c == nil {
		return
	}
	now := c.now()
	for _, s := range svcs {
		if !s.Valid() {
			continue
		}
		c.mu.Lock()
		p := c.seen[s]
		if p == nil {
			p = &probeState{}
			c.seen[s] = p
		}
		due := !p.running && (!p.state.Known || now.Sub(p.state.At) >= Interval)
		if due {
			p.running = true
			c.wg.Add(1)
		}
		c.mu.Unlock()
		if !due {
			continue
		}
		go func() {
			defer c.wg.Done()
			c.probe(ctx, s, true)
		}()
	}
}

// State is svc's cached answer (unknown before a probe ran, and for a nil
// Checker).
func (c *Checker) State(svc Service) State {
	if c == nil {
		return State{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.seen[svc]; p != nil {
		return p.state
	}
	return State{}
}

// Fresh is svc's answer for a failure that may be the service's (a fix
// claim's refusal, a schema reset that failed): one probe now, on the
// caller's goroutine and bounded by Timeout, unless the cached answer is
// younger than FreshAfter, which it returns. A nil Checker answers unknown.
func (c *Checker) Fresh(ctx context.Context, svc Service) State {
	if c == nil || !svc.Valid() {
		return State{}
	}
	c.mu.Lock()
	if p := c.seen[svc]; p != nil && p.state.Known && c.now().Sub(p.state.At) < FreshAfter {
		st := p.state
		c.mu.Unlock()
		return st
	}
	c.mu.Unlock()
	return c.probe(ctx, svc, false)
}

// PoolDown is the first service pool's slots need (ForPool) that a fresh
// probe finds down, in words (Down: "Redis on 127.0.0.1:6379 refuses"); ""
// when none is, and for a nil Checker. It answers a failure that may be the
// service's: the slots' reload of the databases (slots.Deps.ServiceDown).
func (c *Checker) PoolDown(ctx context.Context, cfg *config.Config, pool config.Pool) string {
	if c == nil {
		return ""
	}
	return c.firstDown(ctx, ForPool(cfg, pool, c.mysql))
}

// firstDown is the first of svcs a fresh probe finds down, in words (Down);
// "" when none is.
func (c *Checker) firstDown(ctx context.Context, svcs []Service) string {
	for _, s := range svcs {
		if st := c.Fresh(ctx, s); st.Down {
			return Down(s, st.Cause)
		}
	}
	return ""
}

// PoolsDown is PoolDown for cfg's pools as slots.Deps.ServiceDown takes it,
// so the review slots' manager asks the check before it breaks a slot whose
// reload failed (the factory's copies ask CopiesDown); nil for a nil
// Checker, which asks nothing.
func (c *Checker) PoolsDown(cfg *config.Config) func(ctx context.Context, pool config.Pool) string {
	if c == nil {
		return nil
	}
	return func(ctx context.Context, pool config.Pool) string { return c.PoolDown(ctx, cfg, pool) }
}

// CopiesDown is PoolsDown for the factory's copies, whose slot manager is
// handed a repository's copies as a Pool (config.FactoryRepo.Pool): a copy
// needs its repository's services (ForFactoryRepo: its [[factory.repo]]'s
// joined with its [[pool]]'s, a Postgres that pool alone lists among them),
// never only those that Pool infers, which knows the factory block alone. A
// pool of a repository with no [[factory.repo]] is PoolDown's. nil for a nil
// Checker, which asks nothing.
func (c *Checker) CopiesDown(cfg *config.Config) func(ctx context.Context, pool config.Pool) string {
	if c == nil {
		return nil
	}
	return func(ctx context.Context, pool config.Pool) string {
		r, ok := cfg.FactoryRepo(pool.Repo)
		if !ok {
			return c.PoolDown(ctx, cfg, pool)
		}
		return c.firstDown(ctx, ForFactoryRepo(cfg, r, c.mysql))
	}
}

// Wait waits for the probes Check started (a stop, a test).
func (c *Checker) Wait() {
	if c != nil {
		c.wg.Wait()
	}
}

// probe connects to svc and closes the connection at once, and records the
// answer; checked says Check started it (its running mark ends with it).
func (c *Checker) probe(ctx context.Context, svc Service, checked bool) State {
	pctx, cancel := context.WithTimeout(ctx, Timeout)
	conn, err := c.dial(pctx, svc.Network, svc.Addr)
	cancel()
	if conn != nil {
		_ = conn.Close()
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.seen[svc]
	if p == nil {
		p = &probeState{}
		c.seen[svc] = p
	}
	if checked {
		p.running = false
	}
	if ctx.Err() != nil { // a stop cut it: it says nothing of the service
		return p.state
	}
	st := State{Known: true, At: now}
	if err != nil {
		st.Down, st.Cause, st.Since = true, cause(err), now
		if p.state.Down {
			st.Since = p.state.Since
		}
	}
	p.state = st
	return st
}

// cause is why a connect failed, in the words' terms: a refusal, or no
// answer (a timeout, an unreachable host, any other failure).
func cause(err error) string {
	if errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(strings.ToLower(err.Error()), "connection refused") {
		return CauseRefuses
	}
	return CauseSilent
}
