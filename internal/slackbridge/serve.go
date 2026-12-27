package slackbridge

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

// serveTimeout bounds one question to serve that no click waits for.
const serveTimeout = 10 * time.Second

// errNoReply marks a request that went out and got no answer: serve may have worked on it.
var errNoReply = errors.New("magnum buttons serve did not answer")

// errServe is serve's own refusal of a request.
var errServe = errors.New("magnum buttons serve could not do it")

// ask puts one question to serve on a connection of its own, so an answer that comes late never meets another
// question. Who listens is checked before anything is written or read.
func (b *Bridge) ask(ctx context.Context, req buttonwire.Request) (buttonwire.Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, serveTimeout)
	defer cancel()
	var none buttonwire.Reply
	c, err := new(net.Dialer).DialContext(ctx, "unix", b.o.Config.Socket)
	if err != nil {
		return none, err
	}
	defer c.Close()
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return none, ErrPeer
	}
	if err := b.o.Peer.Check(uc); err != nil {
		return none, err
	}
	// The end of ctx, whether its time ran out or the run ends, ends the reads and writes.
	defer context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })()
	w, err := buttonwire.Handshake(c, buttonwire.Hello{Program: "magnum-slack", Commit: b.o.Commit})
	if err != nil {
		return none, err
	}
	if err := w.WriteRequest(req); err != nil {
		return none, fmt.Errorf("%w: %w", errNoReply, err)
	}
	rep, err := w.ReadReply()
	if err != nil {
		return none, fmt.Errorf("%w: %w", errNoReply, err)
	}
	if rep.Type == buttonwire.ReplyError {
		return none, fmt.Errorf("%w: %s", errServe, oneLine(rep.Error))
	}
	want := map[buttonwire.RequestType]buttonwire.ReplyType{
		buttonwire.RequestList: buttonwire.ReplyWaits, buttonwire.RequestPosted: buttonwire.ReplyOK,
		buttonwire.RequestTake: buttonwire.ReplyResult, buttonwire.RequestResult: buttonwire.ReplyResult,
	}
	if rep.Type != want[req.Type] {
		return none, fmt.Errorf("%w: %w: another reply than the request's", errNoReply, buttonwire.ErrInvalid)
	}
	return rep, nil
}
