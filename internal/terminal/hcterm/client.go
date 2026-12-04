package hcterm

import (
	"bufio"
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
// (they hold while a person types in a viewer, up to hc's draft_wait).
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

// call sends one request to the core at b.ep.Socket, on a connection of its
// own, and decodes the answer's result into out. A call that is not input
// gets callTimeout on top of ctx; input (terminal.send, terminal.keys) has
// ctx alone, and its failures after the dial are also ErrUncertain: the core
// may have typed it. The error is in the contract's classes (dial, sent,
// decode).
func (b *Backend) call(ctx context.Context, method string, params, out any) error {
	input := method == "terminal.send" || method == "terminal.keys"
	if !input {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, callTimeout)
		defer cancel()
	}
	conn, err := b.dial(ctx, method)
	if err != nil {
		return err
	}
	defer conn.Close()
	dl, _ := ctx.Deadline()
	if err := conn.SetDeadline(dl); err != nil { // before the request: nothing was sent
		return classed(fmt.Errorf("hc %s: %w", method, err), []error{terminal.ErrUnavailable})
	}
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Unix(1, 0)) // unblocks the read; a closed connection's error is no news
	})
	defer stop()

	id := reqSeq.Add(1)
	req, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      uint64 `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{"2.0", id, method, params})
	if err != nil {
		return fmt.Errorf("hc %s: encode request: %w", method, err)
	}
	if _, err := conn.Write(append(req, '\n')); err != nil {
		return sent(ctx, method, input, err)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
		return sent(ctx, method, input, err)
	}
	return decode(method, input, id, line, out)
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
	err = fmt.Errorf("hc %s: %w", method, err)
	switch {
	case ctx.Err() != nil:
		return nil, classed(err, ctxClasses(ctx))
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

// sent is a failure after the request may have gone out: the context's
// timeout (ErrTimeout), a connection the core closed or reset without an
// answer (ErrUnavailable: it stopped or restarted mid-call), and for input
// ErrUncertain too.
func sent(ctx context.Context, method string, input bool, err error) error {
	err = fmt.Errorf("hc %s: %w", method, err)
	var cls []error
	switch {
	case ctx.Err() != nil:
		cls = ctxClasses(ctx)
	case errors.Is(err, os.ErrDeadlineExceeded): // the context's deadline, which the connection reached first
		cls = []error{terminal.ErrTimeout}
	case errors.Is(err, io.EOF), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		cls = []error{terminal.ErrUnavailable}
	}
	if input {
		cls = append(cls, terminal.ErrUncertain)
	}
	return classed(err, cls)
}

// ctxClasses are the classes of a call its context ended: its deadline is
// ErrTimeout, a cancel none.
func ctxClasses(ctx context.Context) []error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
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
