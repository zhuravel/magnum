package terminal

import "errors"

// StillStarting is what an ErrNotReady of Send says of a terminal whose
// output has not settled since its start (herdr-core's refusal): the same
// text may go some seconds later. agents reads it back from herdr's shape.
const StillStarting = "is still starting: its output has not settled"

// The error classes of the contract. An adapter adds the class to its
// backend's error chain and keeps the backend's message as it is: the
// backend's own error stays in the chain for its callers, a caller asks
// errors.Is of the class, and what a caller prints is the backend's words.
var (
	// ErrNoServer: no server answers at the endpoint (no socket, or a stale
	// one). It always comes with ErrUnavailable. It says nothing of the
	// panes: where programs outlive their server (herdr-core's holder keeps
	// them through a restart or a crash of its core, for about 0.36 s of a
	// planned restart or until something starts a core again) or come back
	// with it (Rex's resume rules), they may still run. So a caller never
	// reads it as no panes, no processes or nothing busy, never releases,
	// counts as empty or starts again on its strength: it waits for the
	// server, or reads what the backend saved where it says.
	ErrNoServer = errors.New("no terminal server runs")
	// ErrUnavailable: the server cannot be reached. Alone it says the server
	// may be up, with panes that may be busy (a permission error, a server
	// that accepts no connections).
	ErrUnavailable = errors.New("terminal unavailable")
	// ErrGone: the pane or group is not there (closed, its root program
	// ended, or an id of another server or of before a restart).
	ErrGone = errors.New("terminal pane or group gone")
	// ErrBlocked: the backend refused input for a program that waits on a
	// dialog. Send always refuses it where the program reports it before the
	// paste; after the paste only where the backend looks again before its
	// Enter (herdr-core cannot, so magnum's Send there types only into a
	// program that reports itself at rest: Traits.SendsOnlyAtRest). Run may.
	ErrBlocked = errors.New("terminal program blocked")
	// ErrNotReady: Send typed nothing because the pane's program cannot take
	// a text now: its shell alone runs there (the program ended, or never
	// started: a shell would run each line of the text as a command), or,
	// on a backend that types only into a program that reports itself at
	// rest (Traits.SendsOnlyAtRest), the program reports a status other than
	// idle, done or error, or none.
	ErrNotReady = errors.New("terminal program not ready for text")
	// ErrTimeout: the call ran out of time, the client's or the backend's.
	ErrTimeout = errors.New("terminal call timed out")
	// ErrUncertain: Run, Send or Keys failed after input may have arrived (a
	// timeout, an answer lost, Enter that failed or was held back after the
	// text). Any other error of theirs proves that nothing was typed.
	ErrUncertain = errors.New("terminal input may have arrived")
	// ErrUnsupported: the backend has no such call.
	ErrUnsupported = errors.New("terminal call not supported")
	// ErrInvalidInput: Run, Send, Keys or Split refused its input before
	// doing any of it (a line or a text with a control byte, an empty text,
	// a key outside the vocabulary, a place other than right or below), so
	// nothing was typed or made and the backend was never called: it comes
	// also when no server runs, never with ErrNoServer.
	ErrInvalidInput = errors.New("terminal input refused")
)
