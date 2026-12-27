package buttonserve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/paths"
)

// maxConns bounds the connections at a time. magnum-slack opens one per question and may have a list and a click
// open together. When one more comes, the oldest is closed: a client that hangs never keeps a new one out.
const maxConns = 8

// CheckSocket refuses a path that no new start can make a socket of: one that is too long, or that another kind of
// file has, or that cannot be looked at.
func CheckSocket(path string) error {
	if err := paths.CheckSocketPath(path); err != nil {
		return err
	}
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case fi.Mode().Type() != fs.ModeSocket:
		return fmt.Errorf("%s is there and is no socket: move it away", path)
	}
	return nil
}

// Listen opens the socket at path, mode 0660. A socket that a run left there is replaced; anything else there is
// refused. The caller holds the lock that keeps a second serve away.
func Listen(ctx context.Context, path string) (*net.UnixListener, error) {
	if err := CheckSocket(path); err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ln, err := new(net.ListenConfig).Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	// The peer check guards the socket in the moment before this, whatever the umask gave it.
	if err := os.Chmod(path, 0o660); err != nil { //nolint:gosec // magnum-slack, another user, connects by the group
		_ = ln.Close()
		return nil, err
	}
	return ln.(*net.UnixListener), nil //nolint:forcetypeassert // a unix listener is one
}

// conns are the open connections, the oldest first.
type conns struct {
	mu   sync.Mutex
	open []*net.UnixConn
}

func (c *conns) add(n *net.UnixConn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.open) == maxConns {
		_ = c.open[0].Close()
		c.open = slices.Delete(c.open, 0, 1)
	}
	c.open = append(c.open, n)
}

func (c *conns) drop(n *net.UnixConn) {
	_ = n.Close()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open = slices.DeleteFunc(c.open, func(o *net.UnixConn) bool { return o == n })
}

func (c *conns) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.open {
		_ = n.Close()
	}
}

// Run looks at what waits, follows the clicks of an earlier run and answers on ln until ctx ends. It closes ln.
func (s *Server) Run(ctx context.Context, ln *net.UnixListener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.look(ctx)
	if err := s.resume(ctx); err != nil {
		_ = ln.Close()
		if ctx.Err() != nil {
			return nil // told to end while it started
		}
		return err
	}
	var open conns
	var handlers sync.WaitGroup
	handlers.Go(func() { s.lookLoop(ctx) })
	stop := context.AfterFunc(ctx, func() { _ = ln.Close(); open.closeAll() })
	defer stop()
	err := s.accept(ctx, ln, &open, &handlers)
	cancel()
	_ = ln.Close()
	open.closeAll()
	handlers.Wait()
	s.work.Wait()
	return err
}

func (s *Server) accept(ctx context.Context, ln *net.UnixListener, open *conns, handlers *sync.WaitGroup) error {
	for {
		c, err := ln.AcceptUnix()
		if ctx.Err() != nil {
			if err == nil {
				_ = c.Close()
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("the socket: %w", err)
		}
		if err := s.o.Peer(c); err != nil {
			_ = c.Close()
			s.badConn("a connection was refused", err)
			continue
		}
		open.add(c)
		handlers.Go(func() {
			defer open.drop(c)
			if err := s.talk(ctx, c); err != nil && ctx.Err() == nil {
				s.badConn("a connection ended", err)
			}
		})
	}
}

// badConn logs a bad connection, at most one a minute: magnum-slack asks every few seconds, and any program may knock.
func (s *Server) badConn(what string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.said) > time.Minute {
		s.said = time.Now()
		s.o.Log.Warn(what, "err", err)
	}
}

// talk answers the requests of one connection until the other side is done.
func (s *Server) talk(ctx context.Context, c *net.UnixConn) error {
	deadline := func() error { return c.SetDeadline(time.Now().Add(s.o.Timing.Idle)) }
	if err := deadline(); err != nil {
		return err
	}
	w, err := buttonwire.Handshake(c, buttonwire.Hello{Program: "magnum buttons serve", Commit: s.o.Commit})
	if err != nil {
		return err
	}
	for {
		if err := deadline(); err != nil {
			return err
		}
		req, err := w.ReadRequest()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := w.WriteReply(s.reply(ctx, req)); err != nil {
			return err
		}
	}
}

func (s *Server) reply(ctx context.Context, req buttonwire.Request) buttonwire.Reply {
	switch req.Type {
	case buttonwire.RequestList:
		l, err := s.waiting(ctx, req.Open)
		if err != nil {
			s.o.Log.Error("the waits that ended were not read", "err", err)
			return buttonwire.Reply{Type: buttonwire.ReplyError, Error: "the waits were not read"}
		}
		return buttonwire.Reply{Type: buttonwire.ReplyWaits, List: l}
	case buttonwire.RequestTake:
		r, err := s.take(ctx, *req.Take)
		if err != nil {
			s.o.Log.Error("a click was not taken", "err", err)
			return buttonwire.Reply{Type: buttonwire.ReplyError, Error: "the click was not written down"}
		}
		return buttonwire.Reply{Type: buttonwire.ReplyResult, Result: &r}
	case buttonwire.RequestResult:
		r := s.result(ctx, req.Receipt)
		return buttonwire.Reply{Type: buttonwire.ReplyResult, Result: &r}
	case buttonwire.RequestPosted:
		if err := s.j.post(ctx, *req.Posted); err != nil {
			s.o.Log.Error("a message was not written down", "err", err)
			return buttonwire.Reply{Type: buttonwire.ReplyError, Error: "the message was not written down"}
		}
		return buttonwire.Reply{Type: buttonwire.ReplyOK}
	}
	return buttonwire.Reply{Type: buttonwire.ReplyError, Error: "not a request this build knows"}
}
