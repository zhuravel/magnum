package herdrterm

import (
	"errors"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// classify puts herdr's err in the contract's class, herdr's own error kept
// in the chain, so herdr.IsCode, herdr.NoServer and errors.Is of
// herdr.ErrUnavailable still answer as before. An error of no class comes
// back as it was; nil stays nil.
func classify(err error) error {
	if err == nil {
		return nil
	}
	return classed(err, classes(err))
}

// input is classify for Run and Keys: their error is also ErrUncertain when
// input may have arrived (mayHaveArrived).
func input(err error) error {
	if err == nil {
		return nil
	}
	cls := classes(err)
	if mayHaveArrived(err) {
		cls = append(cls, terminal.ErrUncertain)
	}
	return classed(err, cls)
}

// classes are the contract's classes of herdr's err: the socket's, the
// timeouts', or its code's.
func classes(err error) []error {
	if cls := reachClasses(err); cls != nil {
		return cls
	}
	if herdr.IsTimeout(err) {
		return []error{terminal.ErrTimeout}
	}
	return codeClasses(err)
}

// reachClasses are the classes of a socket herdr's client could not reach:
// no server runs (the socket is missing, or stale), or one may.
func reachClasses(err error) []error {
	switch {
	case herdr.NoServer(err):
		return []error{terminal.ErrUnavailable, terminal.ErrNoServer}
	case errors.Is(err, herdr.ErrUnavailable):
		return []error{terminal.ErrUnavailable}
	}
	return nil
}

// codeClass is the class of each herdr error code that has one.
var codeClass = map[string]error{
	herdr.CodePaneNotFound:      terminal.ErrGone,
	herdr.CodeWorkspaceNotFound: terminal.ErrGone,
	herdr.CodeTabNotFound:       terminal.ErrGone,
	herdr.CodeUnknownMethod:     terminal.ErrUnsupported,
	herdr.CodeAgentBlocked:      terminal.ErrBlocked,
}

// codeClasses is the class of herdr's answer, when its code has one.
func codeClasses(err error) []error {
	if he, ok := errors.AsType[*herdr.Error](err); ok {
		if c := codeClass[he.Code]; c != nil {
			return []error{c}
		}
	}
	return nil
}

// mayHaveArrived reports whether input may have reached the pane before err:
// not when the dial failed on its own (herdr.ErrUnavailable: nothing was
// sent), nor when herdr answered with an error other than its timeout (it
// checks a request before it types); a timeout, a cancel or an answer lost
// after the request went out may have. A dial the context cut short counts
// as uncertain, the safe side: nothing was sent, but herdr's client returns
// it without herdr.ErrUnavailable, so it cannot be told from a cancel that
// came after the request.
func mayHaveArrived(err error) bool {
	if errors.Is(err, herdr.ErrUnavailable) {
		return false
	}
	if he, ok := errors.AsType[*herdr.Error](err); ok {
		return he.Code == herdr.CodeTimeout
	}
	return true
}

// classed is err in classes cls; err alone without any.
func classed(err error, cls []error) error {
	if len(cls) == 0 {
		return err
	}
	return &classedError{classes: cls, err: err}
}

// classedError is herdr's error in the contract's classes: errors.Is finds
// each class and everything in herdr's error, and its message is herdr's
// alone, so what a caller prints is what it printed reading herdr directly.
type classedError struct {
	classes []error
	err     error
}

func (e *classedError) Error() string { return e.err.Error() }

func (e *classedError) Unwrap() []error { return append(append([]error{}, e.classes...), e.err) }
