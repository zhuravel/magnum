package hcterm

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
)

// callTimeout bounds a call that waits for no person: every call but
// terminal.send and terminal.keys, which the caller's context alone bounds
// (they hold while a person types in a viewer, up to hc's draft_wait), and
// every hello, theirs too, unless the Backend's helloWait says otherwise.
const callTimeout = 10 * time.Second

// hcError is the core's answer of an error: its JSON-RPC code, its stable
// kind (data.kind), its hint and its message. Error is the method and the
// message: hc's own words, which name terminals and keys, never what was typed
// or read.
type hcError struct {
	Method  string
	Code    int
	Kind    string
	Hint    string
	Message string
}

func (e *hcError) Error() string {
	if e.Kind == "" {
		return fmt.Sprintf("hc %s: %s", e.Method, e.Message)
	}
	return fmt.Sprintf("hc %s: %s (kind %s)", e.Method, e.Message, e.Kind)
}

// errNotAccepting is a dial refused by a socket a core is bound to.
var errNotAccepting = errors.New("a core holds the socket but accepts no connections")

var reqSeq atomic.Uint64

// generation is the protocol generation the adapter speaks: hc 0.1.23's,
// whose API only grows within it.
const generation = 1

// call is callCore without the core's id.
func (b *Backend) call(ctx context.Context, method string, params, out any) error {
	_, err := b.callCore(ctx, method, params, out)
	return err
}

// callCore sends one request to the core at b.ep.Socket, on a connection of
// its own after a hello in the adapter's protocol generation, decodes the
// answer's result into out, and returns the id of the core that answered
// (the hello's core.id). The request is encoded first: one that does not
// encode is an error of no class, with no connection made. A call that is
// not input gets callTimeout on top of ctx; input (terminal.send,
// terminal.keys) has ctx alone, and its failures after the request may have
// gone out are also ErrUncertain: the core may have typed it. The hello
// waits for no person, so it has a bound of its own (helloWait, else
// callTimeout, or ctx's deadline when sooner), input's too, and the
// connection's deadline goes back to ctx's before the request; it sends
// nothing, so its failures are never uncertain. The error is in the
// contract's classes (dial, sent, decode), with the context's error in its
// chain when the context ended the call. A bound backend (its endpoint's
// Instance, terminal.Binder) whose hello names another core sends nothing
// after it: newState, whose error comes with that other core's id (the
// core's own error of the request comes with the id of the core that
// answered, the bound one).
func (b *Backend) callCore(ctx context.Context, method string, params, out any) (string, error) {
	input := method == "terminal.send" || method == "terminal.keys"
	id := reqSeq.Add(1)
	req, err := encode(id, method, params)
	if err != nil { // nothing was sent, not even a hello
		return "", fmt.Errorf("hc %s: %w", method, err)
	}
	if !input {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	conn, r, h, done, err := b.greet(ctx, method, method+": hello")
	if err != nil {
		return "", err
	}
	defer done()
	if err := b.newState(method, h.Core.ID); err != nil {
		return h.Core.ID, err
	}
	if err := ready(ctx, conn, method); err != nil {
		return "", err
	}
	line, err := exchange(conn, r, req)
	if err != nil {
		return "", sent(ctx, method, input, err)
	}
	return h.Core.ID, decode(method, input, id, line, out)
}

// newState is the error of a call of method by a backend bound to a core
// (its endpoint's Instance, terminal.Binder) whose hello named core, another
// one: the session's state was wiped and a core started again at the
// socket, its addresses numbered from t1 again, so an address the caller
// holds may name another terminal there, and a terminal it makes there is
// one no registry of the bound place knows. Nothing is sent: ErrGone, as a
// bound Rex backend's call in a session that is gone, until the place is
// bound again (Bind reads the new id). nil for an unbound backend (eval's
// scratch place) and for the bound core, which a restart of its own keeps.
func (b *Backend) newState(method, core string) error {
	if b.ep.Instance == "" || core == b.ep.Instance {
		return nil
	}
	return gone(method, b.ep.Where(), fmt.Sprintf("is bound to core %s, and the core at %s is core %s: its state is a new one, "+
		"so nothing of the place is there and nothing is made there until it is bound again", b.ep.Instance, b.ep.Socket, core))
}

// greet dials the core for a call of method and says hello on the
// connection, its deadline helloBy, and returns the connection with its
// reader and the hello's answer. done stops ctx's watch over the connection
// and closes it; the caller calls it once greet succeeded. name is how the
// hello's errors name it. Nothing but the hello was sent when it fails.
func (b *Backend) greet(ctx context.Context, method, name string) (conn net.Conn, r *bufio.Reader, h helloResult, done func(), err error) {
	conn, err = b.dial(ctx, method)
	if err != nil {
		return nil, nil, h, nil, err
	}
	if derr := conn.SetDeadline(b.helloBy(ctx)); derr != nil { // nothing was sent
		_ = conn.Close()
		return nil, nil, h, nil, classed(fmt.Errorf("hc %s: %w", method, derr), []error{terminal.ErrUnavailable})
	}
	// The watch and done hold the connection of their own: the failure return
	// below writes conn (a named result) while the watch may still run on
	// its goroutine (a core that never answers the hello, its deadline and
	// ctx's timer firing together).
	c := conn
	stop := context.AfterFunc(ctx, func() {
		_ = c.SetDeadline(time.Unix(1, 0)) // unblocks the read; a closed connection's error is no news
	})
	done = func() {
		stop()
		_ = c.Close()
	}
	r = bufio.NewReader(c)
	if h, err = hello(ctx, c, r, name); err != nil {
		done()
		return nil, nil, h, nil, err
	}
	return conn, r, h, done, nil
}

// helloBy is when a hello on a connection of ctx must have answered: its own
// bound (helloWait, else callTimeout) from now, or ctx's deadline when
// sooner.
func (b *Backend) helloBy(ctx context.Context) time.Time {
	by := time.Now().Add(cmp.Or(b.helloWait, callTimeout))
	if dl, ok := ctx.Deadline(); ok && dl.Before(by) {
		return dl
	}
	return by
}

// ready gives conn, its hello answered, ctx's deadline (none when ctx has
// none) for the request of method. Nothing of the request has been sent when
// it fails.
func ready(ctx context.Context, conn net.Conn, method string) error {
	dl, _ := ctx.Deadline()
	if err := conn.SetDeadline(dl); err != nil {
		return classed(fmt.Errorf("hc %s: %w", method, err), []error{terminal.ErrUnavailable})
	}
	if cerr := ctx.Err(); cerr != nil { // it ended meanwhile, and the line above may have undone the unblocking
		return classed(fmt.Errorf("hc %s: %w", method, cerr), ctxClasses(cerr))
	}
	return nil
}

// encode is the line of one request.
func encode(id uint64, method string, params any) ([]byte, error) {
	req, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      uint64 `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", id, method, params})
	if err != nil {
		return nil, fmt.Errorf("encode the request: %w", err)
	}
	return append(req, '\n'), nil
}

// exchange writes one encoded request and reads its answer line. A failed
// write of input may have reached the core in part, so the caller counts
// both as sent.
func exchange(conn net.Conn, r *bufio.Reader, req []byte) ([]byte, error) {
	if _, err := conn.Write(req); err != nil {
		return nil, err
	}
	line, err := r.ReadBytes('\n')
	if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
		return nil, err
	}
	return line, nil
}

// hello is the handshake on conn for a call of method: the adapter speaks
// protocol generation 1, and a core that refuses it (unsupported_generation,
// the connection kept open) or answers another generation is ErrUnsupported,
// with both generations or the core's version in the error. It returns the
// core's answer, whose core.id is random and kept until its state is wiped.
// name is how its errors name it: the call and its hello ("hc
// terminal.send: hello: ..."). They are never ErrUncertain: the caller's
// request has not gone out.
func hello(ctx context.Context, conn net.Conn, r *bufio.Reader, name string) (helloResult, error) {
	id := reqSeq.Add(1)
	req, err := encode(id, "hello", map[string]any{"generation": generation})
	if err != nil {
		return helloResult{}, fmt.Errorf("hc %s: %w", name, err)
	}
	line, err := exchange(conn, r, req)
	if err != nil {
		return helloResult{}, sent(ctx, name, false, err)
	}
	var res helloResult
	if err := decode(name, false, id, line, &res); err != nil {
		if he, ok := errors.AsType[*hcError](err); ok && he.Kind == "unsupported_generation" {
			return helloResult{}, fmt.Errorf("%w: %s; the adapter speaks generation %d", err, he.Hint, generation)
		}
		return helloResult{}, err
	}
	if res.Generation != generation {
		return helloResult{}, classed(fmt.Errorf("hc %s: the core (hc %s) speaks protocol generation %d; the adapter speaks generation %d",
			name, res.Version, res.Generation, generation), []error{terminal.ErrUnsupported})
	}
	return res, nil
}

// dial connects to the core's socket. Nothing was sent when it fails, so its
// error is never ErrUncertain: no file, or a file no core is bound to, is no
// server; a refusal by a bound socket, or a socket the process may not open,
// is a core that may be up.
func (b *Backend) dial(ctx context.Context, method string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", b.ep.Socket)
	if err == nil {
		return conn, nil
	}
	cerr := ctxErr(ctx, err)
	err = wrap(method, cerr, err)
	switch {
	case cerr != nil:
		return nil, classed(err, ctxClasses(cerr))
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, classed(err, []error{terminal.ErrTimeout})
	case errors.Is(err, syscall.ECONNREFUSED) && socketBound(ctx, b.ep.Socket):
		return nil, classed(fmt.Errorf("%w: %w", err, errNotAccepting), []error{terminal.ErrUnavailable})
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ECONNREFUSED):
		return nil, classed(err, []error{terminal.ErrUnavailable, terminal.ErrNoServer})
	}
	return nil, classed(err, []error{terminal.ErrUnavailable})
}

// socketBound reports whether a socket is bound at path, for a stream dial
// that path refused (herdr's client asks the same): a datagram connect never
// joins a stream server's queue, so it fails on the socket's type while one
// is bound, and is refused, or finds no file, only when none is.
func socketBound(ctx context.Context, path string) bool {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unixgram", path)
	if err == nil {
		c.Close()
		return true
	}
	return !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, syscall.ENOENT)
}

// sent is a failure after the request may have gone out: the context's end
// (its deadline ErrTimeout, a cancel no class, its error kept in the chain),
// the hello's own deadline (ErrTimeout), a connection the core closed or reset
// without an answer (ErrUnavailable: it stopped or restarted mid-call), and
// for input ErrUncertain too.
func sent(ctx context.Context, method string, input bool, err error) error {
	cerr := ctxErr(ctx, err)
	err = wrap(method, cerr, err)
	var cls []error
	switch {
	case cerr != nil:
		cls = ctxClasses(cerr)
	case errors.Is(err, os.ErrDeadlineExceeded):
		cls = []error{terminal.ErrTimeout}
	case errors.Is(err, io.EOF), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		cls = []error{terminal.ErrUnavailable}
	}
	if input {
		cls = append(cls, terminal.ErrUncertain)
	}
	return classed(err, cls)
}

// ctxErr is the context's error when the context ended the call: ctx.Err(),
// or its deadline's when the call reached that deadline before the context
// said so: the connection's (os.ErrDeadlineExceeded), or the dial's, which
// net fails with its own "i/o timeout" (errors.Is context.DeadlineExceeded)
// once the deadline has passed even while the context's timer has not fired
// yet (a wait's last poll right at its end; on 2026-12-09 that read as
// herdr-core unavailable). Else nil.
func ctxErr(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if dl, ok := ctx.Deadline(); ok && (errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)) &&
		!time.Now().Before(dl) {
		return context.DeadlineExceeded
	}
	return nil
}

// wrap is err of method, with the context's error cerr in its chain beside
// the socket's (callers tell a cancel from a failure by errors.Is of
// context.Canceled), unless the chain holds it already.
func wrap(method string, cerr, err error) error {
	if cerr != nil && !errors.Is(err, cerr) {
		return fmt.Errorf("hc %s: %w: %w", method, cerr, err)
	}
	return fmt.Errorf("hc %s: %w", method, err)
}

// ctxClasses are the classes of a call its context ended: its deadline is
// ErrTimeout, a cancel none.
func ctxClasses(cerr error) []error {
	if errors.Is(cerr, context.DeadlineExceeded) {
		return []error{terminal.ErrTimeout}
	}
	return nil
}

// decode reads one answer line into out, or into the core's error in its
// class.
func decode(method string, input bool, id uint64, line []byte, out any) error {
	var env struct {
		ID     *uint64         `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code int `json:"code"`
			Data struct {
				Kind string `json:"kind"`
				Hint string `json:"hint"`
			} `json:"data"`
			Message string `json:"message"`
		} `json:"error"`
	}
	// An answer the adapter cannot read says nothing of the input: the core
	// may have typed it before it answered.
	malformed := func(err error) error {
		if input {
			return classed(err, []error{terminal.ErrUncertain})
		}
		return err
	}
	if err := json.Unmarshal(line, &env); err != nil {
		return malformed(fmt.Errorf("hc %s: decode the answer (%d bytes): %w", method, len(line), err))
	}
	if e := env.Error; e != nil {
		he := &hcError{Method: method, Code: e.Code, Kind: e.Data.Kind, Hint: e.Data.Hint, Message: e.Message}
		return classed(he, kindClasses(he.Kind, input))
	}
	if env.ID == nil || *env.ID != id {
		return malformed(fmt.Errorf("hc %s: the answer is not to request %d", method, id))
	}
	if len(env.Result) == 0 {
		return malformed(fmt.Errorf("hc %s: the answer has neither a result nor an error", method))
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Result, out); err != nil {
		return malformed(fmt.Errorf("hc %s: decode the result: %w", method, err))
	}
	return nil
}
