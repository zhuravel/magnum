package rexterm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/terminal"
)

// Error is a rex call that failed, in Rex's words: the CLI's message (its
// stderr's first line) and exit status, or the API's error of one call in a
// script. Its message never holds the text sent to a pane or a pane's
// environment value (redact).
type Error struct {
	// Op is the CLI command (send, capture, do) or the API method.
	Op string
	// Exit is rex's exit status: 1 a failed request, 2 a bad command line,
	// 3 a target it did not find, 4 no connection to the server; 0 for an
	// API call's error inside a script that ran; -1 when rex did not exit
	// on its own (it did not start, or the context ended it).
	Exit int
	// Msg is Rex's message as it wrote it.
	Msg string
	// Status and Code are the API's answer in the message ("(status=404
	// code=not_found)"); 0 and "" when it carries none.
	Status int
	Code   string
	// Target is the session a "session target ... not found" names.
	Target string
	err    error
}

func (e *Error) Error() string {
	switch {
	case e.err != nil:
		return "rex " + e.Op + ": " + e.err.Error()
	case e.Exit > 0:
		return fmt.Sprintf("rex %s: %s (exit %d)", e.Op, e.Msg, e.Exit)
	}
	return "rex " + e.Op + ": " + e.Msg
}

// Unwrap is why rex did not run: exec's error, or the context's.
func (e *Error) Unwrap() error { return e.err }

// errNoSession marks a call whose session does not exist: List reads it as
// no groups, Open as a session to make; any other call is ErrGone.
var errNoSession = errors.New("rex session not found")

// startError is a runner's error for a rex that never started: exec could
// not run the binary, or the context had ended first. Nothing reached the
// server.
type startError struct{ err error }

func (e *startError) Error() string { return e.err.Error() }

func (e *startError) Unwrap() error { return e.err }

// notStarted is err, the reason rex never started, as a startError.
func notStarted(err error) error { return &startError{err: err} }

var (
	apiCodeRe = regexp.MustCompile(`\(status=(\d+) code=([a-z_]+)\)\s*$`)
	// sessionMissingRe is Rex's word that -s found no session (probed): `rex
	// do` says "session target "X" not found", a block command (send,
	// send-key, capture) "block target ... not found: session scope:
	// session "X" not found".
	sessionMissingRe = regexp.MustCompile(`session (?:target|scope: session) "([^"]*)" not found`)
)

// maxMsg caps Rex's message in an Error.
const maxMsg = 512

// cliError is the Error of a rex run that exited non-zero.
func cliError(op string, out output) *Error {
	msg := firstLine(string(out.stderr))
	if msg == "" {
		msg = firstLine(string(out.stdout))
	}
	e := apiError(op, strings.TrimPrefix(msg, "Error: "))
	e.Exit = out.exit
	if m := sessionMissingRe.FindStringSubmatch(e.Msg); m != nil {
		e.Target = m[1]
	}
	return e
}

// apiError is the Error of one API call's error message.
func apiError(op, msg string) *Error {
	msg = firstLine(msg)
	if len(msg) > maxMsg {
		msg = msg[:maxMsg] + "..."
	}
	e := &Error{Op: op, Msg: msg}
	if m := apiCodeRe.FindStringSubmatch(msg); m != nil {
		e.Status, _ = strconv.Atoi(m[1])
		e.Code = m[2]
	}
	return e
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// sessionMissing reports whether rex found no session of -s's name.
func (e *Error) sessionMissing() bool { return e.Exit == 3 && e.Target != "" }

// classify puts e in the contract's classes, e kept in the chain.
func classify(e *Error) error { return classed(e, classes(e)) }

// classes are the contract's classes of a failed rex call.
func classes(e *Error) []error {
	if e.err != nil {
		return runClasses(e.err)
	}
	switch e.Exit {
	case 4: // rex reached no server
		return reachClasses(e.Msg)
	case 3: // rex found no such target, or more than one
		if strings.Contains(e.Msg, "is ambiguous") {
			return []error{terminal.ErrUnavailable}
		}
		if e.sessionMissing() {
			return []error{terminal.ErrGone, errNoSession}
		}
		return []error{terminal.ErrGone}
	}
	if c := codeClass[e.Code]; c != nil {
		return []error{c}
	}
	if strings.Contains(e.Msg, "deadline exceeded") || strings.Contains(e.Msg, "timed out") {
		return []error{terminal.ErrTimeout}
	}
	if e.Exit == 0 && e.Status == 0 {
		// A script's call that the server never answered: its connection
		// broke (probed: "reading API control: ... EOF" when the server
		// stopped during a script).
		return []error{terminal.ErrUnavailable}
	}
	return nil
}

// runClasses are the classes of a rex that did not run to its own exit: the
// context's (ErrTimeout for a deadline, none for a cancel), else
// ErrUnavailable (the binary could not run, or something killed it).
func runClasses(err error) []error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return []error{terminal.ErrTimeout}
	case errors.Is(err, context.Canceled):
		return nil
	}
	return []error{terminal.ErrUnavailable}
}

// reachClasses are the classes of a server rex could not reach: none runs
// (no socket, or a stale one), or one may (no permission, a connection that
// timed out). A connection that timed out is ErrUnavailable alone, as
// herdrterm's dial that failed is: the server may be up, nothing was sent.
func reachClasses(msg string) []error {
	if strings.Contains(msg, "no Rex server is running") {
		return []error{terminal.ErrUnavailable, terminal.ErrNoServer}
	}
	return []error{terminal.ErrUnavailable}
}

// codeClass is the class of each API code that has one.
var codeClass = map[string]error{
	"not_found":         terminal.ErrGone,
	"method_not_found":  terminal.ErrUnsupported,
	"timeout":           terminal.ErrTimeout,
	"deadline_exceeded": terminal.ErrTimeout,
	"unavailable":       terminal.ErrUnavailable,
}

// inputErr is a failed `rex send` or `rex send-key` in its classes, and
// ErrUncertain when input may have arrived (mayHaveArrived).
func inputErr(err error) error {
	e, ok := errors.AsType[*Error](err)
	if !ok || !mayHaveArrived(e) {
		return err
	}
	return typedSome(err)
}

// typedSome is err, also ErrUncertain: input may have arrived before it.
func typedSome(err error) error {
	if errors.Is(err, terminal.ErrUncertain) {
		return err
	}
	return classed(err, []error{terminal.ErrUncertain})
}

// mayHaveArrived reports whether the input of a failed send may have
// reached the pane: not when rex never started (the context had ended, or
// the binary could not run), refused its command line (exit 2), found no
// target (3), reached no server (4), or the server refused the request (a
// 4xx answer: it checks a request before it types); a rex that started and
// did not exit on its own (the context or a signal ended it), a server
// error or a timeout may have typed it.
func mayHaveArrived(e *Error) bool {
	if e.err != nil {
		_, never := errors.AsType[*startError](e.err)
		return !never
	}
	switch e.Exit {
	case 2, 3, 4:
		return false
	}
	return e.Status < 400 || e.Status >= 500 || e.Code == "timeout" || e.Code == "deadline_exceeded"
}

// redact removes each value of secrets (4 bytes or more) from the message
// of err's Error: Rex may quote what it was sent in its message, and an
// error never carries a pane's environment value or the text typed into it.
func redact(err error, secrets ...string) error {
	e, ok := errors.AsType[*Error](err)
	if !ok {
		return err
	}
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) }) // a value inside another goes after it
	for _, s := range secrets {
		if len(s) >= 4 {
			e.Msg = strings.ReplaceAll(e.Msg, s, "[redacted]")
		}
	}
	e.Msg = redactCut(e.Msg, secrets)
	return err
}

// redactCut redacts the start of a secret a message cut at maxMsg ends with
// (apiError cuts it and adds "..."): Rex may quote a request whose text runs
// past the cut, so the message ends inside it. The longest such start of 4
// bytes or more goes.
func redactCut(msg string, secrets []string) string {
	body, cut := strings.CutSuffix(msg, "...")
	if !cut {
		return msg
	}
	for i := max(0, len(body)-maxMsg); i <= len(body)-4; i++ {
		tail := body[i:]
		if slices.ContainsFunc(secrets, func(s string) bool { return len(s) >= 4 && strings.HasPrefix(s, tail) }) {
			return body[:i] + "[redacted]..."
		}
	}
	return msg
}

// redactEnv is redact of an environment's values.
func redactEnv(err error, env map[string]string) error {
	vals := make([]string, 0, len(env))
	for _, v := range env {
		vals = append(vals, v)
	}
	return redact(err, vals...)
}

// classed is err in classes cls; err alone without any.
func classed(err error, cls []error) error {
	if len(cls) == 0 {
		return err
	}
	return &classedError{classes: cls, err: err}
}

// classedError is rex's error in the contract's classes: errors.Is finds
// each class and errors.As the *Error, and its message is the Error's.
type classedError struct {
	classes []error
	err     error
}

func (e *classedError) Error() string { return e.err.Error() }

func (e *classedError) Unwrap() []error { return append(append([]error{}, e.classes...), e.err) }
