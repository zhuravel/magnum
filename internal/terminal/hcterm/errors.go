package hcterm

import (
	"errors"
	"fmt"
	"strings"

	"github.com/zhuravel/magnum/internal/terminal"
)

// kindClass is the class of each of hc's error kinds (data.kind, stable
// across its protocol generation) that has one. A terminal that is not there
// and one whose program has finished are both gone: the contract has no
// pane whose program ended. A program whose status is not the one a send
// asked for (Send's if "idle") is not ready for text. A core of another
// protocol generation is unsupported. Kinds without a class (invalid_params,
// spawn_failed, live, config, machine_unknown, invalid_request) come back in
// none.
var kindClass = map[string]error{
	"not_found":              terminal.ErrGone,
	"finished":               terminal.ErrGone,
	"blocked":                terminal.ErrBlocked,
	"status_mismatch":        terminal.ErrNotReady,
	"unavailable":            terminal.ErrUnavailable,
	"unknown_method":         terminal.ErrUnsupported,
	"unsupported_generation": terminal.ErrUnsupported,
}

// beforeTyping are the kinds hc answers a send or keys with only before it
// types any of it: the terminal is not there or has finished, its program
// is blocked, a param (a key, the text) is refused, the status asked for
// does not match, the config or the machine is wrong, or hc has no such
// method. A refused key types none of the keys before it, and a blocked
// program none of the text.
var beforeTyping = map[string]bool{
	"not_found": true, "finished": true, "blocked": true, "invalid_params": true,
	"status_mismatch": true, "config": true, "machine_unknown": true, "unknown_method": true,
}

// kindClasses are the classes of an answer of kind for a call: its kind's,
// and for input also ErrUncertain unless hc gives that kind only before it
// types (beforeTyping). So a cancelled send (cut between the paste and
// Enter), an unavailable core, a kind a later hc adds and an error with no
// kind may all have typed: a wrong "nothing typed" can make a caller type a
// prompt twice, a wrong "uncertain" only marks it sent.
func kindClasses(kind string, input bool) []error {
	var cls []error
	if c := kindClass[kind]; c != nil {
		cls = append(cls, c)
	}
	if input && !beforeTyping[kind] {
		cls = append(cls, terminal.ErrUncertain)
	}
	return cls
}

// startingWords are hc 0.1.23's words of a send it refuses because a new
// terminal's output still moves ("t6 is still starting: its output has not
// settled"). Its kind is unavailable, which other failures share, so the
// words alone tell it apart: an hc that words it otherwise leaves the send
// uncertain, as before.
const startingWords = " " + terminal.StillStarting

// stillStarting reports whether err is hc's refusal of a send to a terminal
// that is still starting. hc types nothing then (probed on hc 0.1.23, and
// held by the live test: docs/spikes.md, 2026-12-28).
func stillStarting(err error) bool {
	he, ok := errors.AsType[*hcError](err)
	return ok && he.Kind == "unavailable" && strings.HasSuffix(he.Message, startingWords)
}

// gone is the adapter's own ErrGone, for an id that names no live terminal
// of the endpoint's space: why says what it names instead.
func gone(method, id, why string) error {
	return classed(fmt.Errorf("hc %s: %s %s", method, id, why), []error{terminal.ErrGone})
}

// classed is err in classes cls; err alone without any.
func classed(err error, cls []error) error {
	if len(cls) == 0 {
		return err
	}
	return &classedError{classes: cls, err: err}
}

// classedError is an error in the contract's classes: errors.Is finds each
// class and everything in the error, and its message is the error's alone.
type classedError struct {
	classes []error
	err     error
}

func (e *classedError) Error() string { return e.err.Error() }

func (e *classedError) Unwrap() []error { return append(append([]error{}, e.classes...), e.err) }

// isKind reports whether err is hc's answer of kind.
func isKind(err error, kind string) bool {
	he, ok := errors.AsType[*hcError](err)
	return ok && he.Kind == kind
}
