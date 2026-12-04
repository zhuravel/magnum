package terminal

import "errors"

// The error classes of the contract. An adapter adds the class to its
// backend's error chain and keeps the backend's message as it is: the
// backend's own error stays in the chain for its callers, a caller asks
// errors.Is of the class, and what a caller prints is the backend's words.
var (
	// ErrNoServer: no server runs at the endpoint (no socket, or a stale
	// one). It always comes with ErrUnavailable: a session without a server
	// has no panes, so nothing of it can be busy.
	ErrNoServer = errors.New("no terminal server runs")
	// ErrUnavailable: the server cannot be reached. Alone it says the server
	// may be up, with panes that may be busy (a permission error, a server
	// that accepts no connections).
	ErrUnavailable = errors.New("terminal unavailable")
	// ErrGone: the pane or group is not there (closed, or an id of another
	// server or of before a restart).
	ErrGone = errors.New("terminal pane or group gone")
	// ErrBlocked: the backend refused input for a program that waits on a
	// dialog.
	ErrBlocked = errors.New("terminal program blocked")
	// ErrTimeout: the call ran out of time, the client's or the backend's.
	ErrTimeout = errors.New("terminal call timed out")
	// ErrUncertain: Run or Keys failed after input may have arrived (a
	// timeout, an answer lost, Enter that failed after the text). Any other
	// error of theirs proves that nothing was typed.
	ErrUncertain = errors.New("terminal input may have arrived")
	// ErrUnsupported: the backend has no such call.
	ErrUnsupported = errors.New("terminal call not supported")
	// ErrInvalidInput: Run, Keys or Split refused its input before doing
	// any of it (a line with a control byte, a key outside the vocabulary,
	// a place other than right or below), so nothing was typed or made and
	// the backend was never called: it comes also when no server runs.
	ErrInvalidInput = errors.New("terminal input refused")
)
