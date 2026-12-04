package herdrshim

import (
	"context"
	"errors"
	"fmt"
	"syscall"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// call is what an error is about: the socket method herdr's client would
// have called, the code herdr gives when what it names is not there, and
// the code it gives input it refuses.
type call struct{ method, gone, invalid string }

// onPane is a call that names a pane; onWorkspace one that names a
// workspace; onKeys one that presses keys in a pane.
func onPane(method string) call {
	return call{method, herdr.CodePaneNotFound, herdr.CodeInvalidRequest}
}

func onWorkspace(method string) call {
	return call{method, herdr.CodeWorkspaceNotFound, herdr.CodeInvalidRequest}
}

func onKeys(method string) call { return call{method, herdr.CodePaneNotFound, herdr.CodeInvalidKey} }

// herdrError is err, a backend's, in the shape herdr's client gives an error
// of the same meaning, so herdr.IsCode, herdr.NoServer and herdr.IsTimeout
// answer as they do on herdr; nil stays nil. The backend's words stay in
// the message.
//
//   - ErrInvalidInput: herdr's refusal of a request (invalid_key for keys,
//     invalid_request otherwise), which no caller retries: nothing was typed.
//   - ErrUncertain: a timeout, the answer magnum never sends again after
//     (uncertain); it comes before the reach classes, since input that may
//     have arrived must not read as a server that took none.
//   - ErrNoServer: herdr.ErrUnavailable with ECONNREFUSED, a stale socket's
//     dial (herdr.NoServer).
//   - ErrUnavailable alone: herdr.ErrUnavailable with the backend's words but
//     not its chain, so an errno in it (a server that holds its socket but
//     accepts nothing) never reads as no server.
//   - ErrTimeout, or the context's deadline: herdr.ErrTimeout, the backend's
//     chain kept.
//   - ErrBlocked: agent_blocked. ErrGone: the call's not-found code.
//     ErrUnsupported: unknown_method.
//   - Any other error keeps its chain (a cancel stays context.Canceled).
func herdrError(c call, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, terminal.ErrInvalidInput):
		return &herdr.Error{Method: c.method, Code: c.invalid, Message: err.Error()}
	case errors.Is(err, terminal.ErrUncertain):
		return uncertain(c.method, err)
	case errors.Is(err, terminal.ErrNoServer):
		return fmt.Errorf("herdr %s: %w: %w (%s)", c.method, herdr.ErrUnavailable, syscall.ECONNREFUSED, err.Error())
	case errors.Is(err, terminal.ErrUnavailable):
		return fmt.Errorf("herdr %s: %w (%s)", c.method, herdr.ErrUnavailable, err.Error())
	case errors.Is(err, terminal.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("herdr %s: %w: %w", c.method, herdr.ErrTimeout, err)
	case errors.Is(err, terminal.ErrBlocked):
		return &herdr.Error{Method: c.method, Code: herdr.CodeAgentBlocked, Message: err.Error()}
	case errors.Is(err, terminal.ErrGone):
		return &herdr.Error{Method: c.method, Code: c.gone, Message: err.Error()}
	case errors.Is(err, terminal.ErrUnsupported):
		return &herdr.Error{Method: c.method, Code: herdr.CodeUnknownMethod, Message: err.Error()}
	}
	return fmt.Errorf("herdr %s: %w", c.method, err)
}

// uncertain is err, input that may have arrived, as herdr's client says it:
// a cancel stays context.Canceled; a deadline, the caller's or the
// backend's own (ErrTimeout), is herdr.ErrTimeout, with the context's
// DeadlineExceeded where it was one; any other (an answer lost) is herdr's
// own timeout code. None keeps the backend's chain, so a reach class in it
// (ErrNoServer, ErrUnavailable) never reads as a server that took nothing;
// the backend's words stay in the message.
func uncertain(method string, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("herdr %s: %w (%s)", method, context.Canceled, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("herdr %s: %w: %w (%s)", method, herdr.ErrTimeout, context.DeadlineExceeded, err.Error())
	case errors.Is(err, terminal.ErrTimeout):
		return fmt.Errorf("herdr %s: %w (%s)", method, herdr.ErrTimeout, err.Error())
	}
	return &herdr.Error{Method: method, Code: herdr.CodeTimeout, Message: err.Error()}
}

// ctxError is herdr's client's error for a wait the caller's context ended:
// its deadline herdr.ErrTimeout, a cancel as it is.
func ctxError(method string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("herdr %s: %w: %w", method, herdr.ErrTimeout, err)
	}
	return fmt.Errorf("herdr %s: %w", method, err)
}
