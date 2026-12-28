// Package opener hands a page that a screen wants to show to your own
// machine, when magnum runs on another one (stdlib only).
//
// Your machine keeps one SSH connection open and runs `magnum opener` over
// it (Serve). A screen gives it a page's address through a Unix socket of
// magnum's state folder (Ask), whatever terminal the screen runs in. Serve
// writes the address to stdout as one JSON line, the program at your end
// opens it and answers on stdin, and the screen hears what became of it.
//
// The program at your end trusts nothing that arrives: it takes only the
// addresses it allows itself. This side sends only an https address.
package opener

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Version is the version of the lines between Serve and your machine.
const Version = 1

const (
	// AnswerWait bounds how long an Ask waits for your machine: a screen's
	// key falls back to a link after it.
	AnswerWait = 4 * time.Second
	// maxLine bounds one line, of the socket and of your machine.
	maxLine = 4096
	// maxURL bounds an address.
	maxURL = 2048
	// ownEvery is how often a Serve looks whether the socket is still its own.
	ownEvery = 2 * time.Second
)

// ErrNobody is Ask's answer when no machine of yours is connected.
var ErrNobody = errors.New("no machine of yours is connected (magnum opener)")

// errTaken ends a Serve whose socket is a newer one's.
var errTaken = errors.New("a newer connection took over")

// Line is a line of Serve to your machine: the first says Hello, each other
// one asks to open the page Open and is answered with an Answer of its ID.
type Line struct {
	V     int    `json:"v"`
	Hello bool   `json:"hello,omitempty"`
	ID    int64  `json:"id,omitempty"`
	Open  string `json:"open,omitempty"`
}

// Answer is your machine's answer to the Line ID: OK, or Error with why it
// did not open the page.
type Answer struct {
	ID    int64  `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// request is a screen's line on the socket; its answer is an Answer.
type request struct {
	Open string `json:"open"`
}

// CheckURL refuses an address that this side does not send: anything but an
// https address of a host, without a user, in printable ASCII.
func CheckURL(s string) error {
	if len(s) > maxURL || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return errors.New("the address is too long or holds a character that no address has")
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("only an https address of a host is opened")
	}
	return nil
}

// Ask has your machine open page, through the Serve that listens on socket,
// and returns once it did: ErrNobody when none listens, your machine's
// refusal, or no answer within AnswerWait.
func Ask(ctx context.Context, socket, page string) error {
	if err := CheckURL(page); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, AnswerWait)
	defer cancel()
	conn, err := new(net.Dialer).DialContext(ctx, "unix", socket)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNobody, err)
	}
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if err := json.NewEncoder(conn).Encode(request{Open: page}); err != nil {
		return fmt.Errorf("ask your machine: %w", err)
	}
	var a Answer
	if err := json.NewDecoder(io.LimitReader(conn, maxLine)).Decode(&a); err != nil {
		return fmt.Errorf("your machine gave no answer: %w", err)
	}
	if !a.OK {
		return fmt.Errorf("your machine did not open it: %s", clean(a.Error))
	}
	return nil
}

// clean is a reason from the other side, short and on one line.
func clean(s string) string {
	s = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))), " ")
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	if s == "" {
		return "no reason given"
	}
	return s
}

// server is one Serve: its lines to your machine, which one goroutine
// writes, so an ask waits for a connection that takes nothing no longer than
// for an answer, and the asks that wait.
type server struct {
	lines chan Line

	mu   sync.Mutex
	next int64
	wait map[int64]chan Answer
}

// Serve listens on socket (its folder is made, for you alone) and passes
// each page to your machine over out, its answers read from in. It ends
// when in ends (the connection closed), out cannot be written, ctx is done,
// or a newer Serve took the socket over, so a connection that hangs never
// keeps a new one out. The socket's file stays: nobody listens on it then,
// and the next Serve replaces it (removing it could take a newer one's). A
// read of in or a write of out that hangs outlives Serve: the process ends.
func Serve(ctx context.Context, socket string, in io.Reader, out io.Writer) error {
	ln, own, err := listen(ctx, socket)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer func() { _ = ln.Close() }()
	s := &server{lines: make(chan Line), wait: map[int64]chan Answer{}}
	enc := json.NewEncoder(out)
	if err := enc.Encode(Line{V: Version, Hello: true}); err != nil {
		return err
	}
	go func() { cancel(s.answers(in)) }()
	go func() {
		for {
			select {
			case l := <-s.lines:
				if err := enc.Encode(l); err != nil {
					cancel(err)
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		t := time.NewTicker(ownEvery)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if fi, err := os.Lstat(socket); err != nil || !os.SameFile(fi, own) {
					cancel(errTaken)
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	context.AfterFunc(ctx, func() { _ = ln.Close() })
	var asks sync.WaitGroup
	defer asks.Wait()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				cancel(err)
			}
			if cause := context.Cause(ctx); !errors.Is(cause, io.EOF) && !errors.Is(cause, context.Canceled) {
				return cause
			}
			return nil
		}
		asks.Go(func() {
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(AnswerWait))
			var r request
			var a Answer
			if err := json.NewDecoder(io.LimitReader(conn, maxLine)).Decode(&r); err != nil {
				return
			}
			if err := s.pass(ctx, r.Open); err != nil {
				a.Error = err.Error()
			} else {
				a.OK = true
			}
			_ = json.NewEncoder(conn).Encode(a)
		})
	}
}

// tmps numbers the names listen opens a socket in.
var tmps atomic.Int64

// listen opens the socket in a name of its own, for you alone, and moves it
// to its place, over one that an earlier run left; own is the file that is
// this listener's.
func listen(ctx context.Context, socket string) (*net.UnixListener, fs.FileInfo, error) {
	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		return nil, nil, err
	}
	// Shorter than the socket's own name: a path that fits for it fits here.
	tmp := filepath.Join(filepath.Dir(socket), ".o"+strconv.FormatInt(int64(os.Getpid()), 36)+strconv.FormatInt(tmps.Add(1), 36))
	_ = os.Remove(tmp)
	l, err := new(net.ListenConfig).Listen(ctx, "unix", tmp)
	if err != nil {
		return nil, nil, err
	}
	ln := l.(*net.UnixListener) //nolint:forcetypeassert // a unix listener is one
	ln.SetUnlinkOnClose(false)
	fail := func(err error) (*net.UnixListener, fs.FileInfo, error) {
		_ = ln.Close()
		_ = os.Remove(tmp)
		return nil, nil, err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return fail(err)
	}
	if fi, err := os.Lstat(socket); err == nil && fi.Mode().Type() != fs.ModeSocket {
		return fail(fmt.Errorf("%s is there and is no socket: move it away", socket))
	}
	own, err := os.Lstat(tmp)
	if err != nil {
		return fail(err)
	}
	if err := os.Rename(tmp, socket); err != nil {
		return fail(err)
	}
	return ln, own, nil
}

// pass sends page to your machine and waits for its answer.
func (s *server) pass(ctx context.Context, page string) error {
	if err := CheckURL(page); err != nil {
		return err
	}
	answer := make(chan Answer, 1)
	s.mu.Lock()
	s.next++
	id := s.next
	s.wait[id] = answer
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.wait, id)
		s.mu.Unlock()
	}()
	t := time.NewTimer(AnswerWait)
	defer t.Stop()
	select {
	case s.lines <- Line{V: Version, ID: id, Open: page}:
	case <-t.C:
		return errors.New("the connection takes nothing")
	case <-ctx.Done():
		return errors.New("the connection to your machine closed")
	}
	select {
	case a := <-answer:
		if !a.OK {
			return errors.New(clean(a.Error))
		}
		return nil
	case <-t.C:
		return errors.New("no answer")
	case <-ctx.Done():
		return errors.New("the connection to your machine closed")
	}
}

// answers reads your machine's answers from in until it ends (io.EOF).
func (s *server) answers(in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, maxLine)
	for sc.Scan() {
		var a Answer
		if json.Unmarshal(sc.Bytes(), &a) != nil {
			continue
		}
		s.mu.Lock()
		c := s.wait[a.ID]
		delete(s.wait, a.ID)
		s.mu.Unlock()
		if c != nil {
			c <- a
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}
