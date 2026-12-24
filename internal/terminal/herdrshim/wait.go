package herdrshim

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/terminal"
)

// FailedReadsLimit is how long PaneWaitOutput goes on while every read of its
// pane fails as a request that timed out or a server that could not be
// reached (passing): a wait whose own bound is longer gives up then. It is
// the long wait, for a shell command's done marker on a round's goroutine,
// and a pane server may answer nothing for minutes while the command works.
const FailedReadsLimit = 10 * time.Minute

// idleFailedReads is how many reads of its pane in a row may fail (passing)
// before WaitIdleShell gives up: one failed read is survived, the second in
// a row ends the wait. Its callers' bounds are a minute at most, and some
// run on a daemon's loop (an agent's start), which a wait of its whole bound
// per call would stall for as long as the outage lasts.
const idleFailedReads = 2

// failedReadPause is a wait's pause after a read that failed, where
// Options.Poll is shorter: a server too slow to answer is not asked four
// times a second.
const failedReadPause = 2 * time.Second

// The waits, as their errors name them.
const (
	idleWait   = "the wait for an idle shell"
	outputWait = "the wait for output"
)

// passing reports whether err, a failed read of a wait's pane in herdr's
// shape (herdrError), is one the wait goes on after: a request that timed
// out, or a server that could not be reached, one that does not run
// included (its panes can outlive it). On 2026-12-24 one such read, 12
// minutes into a shell reviewer's 40, ended the wait for its done marker:
// the run failed as timed out and the review lost its findings, though the
// command ran on and the server answered again ten minutes later.
func passing(err error) bool {
	return herdr.IsTimeout(err) || errors.Is(err, herdr.ErrUnavailable)
}

// failedReads are a wait's reads of its pane that failed in a row (passing):
// how many, when the first of them was asked, and the last one's error in
// herdr's shape. A read that answers ends the row.
type failedReads struct {
	n     int
	since time.Time
	last  error
}

// add counts a read asked at asked that failed with err.
func (f *failedReads) add(asked time.Time, err error) {
	if f.n == 0 {
		f.since = asked
	}
	f.n++
	f.last = err
}

// pause is the wait's sleep before its next read: poll, and failedReadPause
// where that is longer once a read failed.
func (f failedReads) pause(poll time.Duration) time.Duration {
	if f.n > 0 {
		return max(poll, failedReadPause)
	}
	return poll
}

// lasted reports whether the row is FailedReadsLimit old at now.
func (f failedReads) lasted(now time.Time) bool {
	return f.n > 0 && now.Sub(f.since) >= FailedReadsLimit
}

// atBound counts err, a read asked at asked that failed once the wait's own
// bound had run out, when it leaves the wait with nothing that says what the
// pane ran: it failed as the reads of an outage do (passing) after reads
// that failed too, or in a wait none of whose reads answered (its one read
// hung to the bound). After a read that answered it is not counted: the
// wait's bound cut it short, and the wait is its timeout (2026-12-09).
func (f *failedReads) atBound(asked time.Time, err error, answered bool) {
	if passing(err) && (f.n > 0 || !answered) {
		f.add(asked, err)
	}
}

// gaveUp is the error of a wait on pane that gave up on its reads: after
// what names what it gave up after ("10m0s of failed reads of the pane in a
// row (300)").
func (f failedReads) gaveUp(wait, pane, after string) error {
	return f.ended(fmt.Sprintf("herdr pane %s: %s gave up after %s", pane, wait, after))
}

// ranOut is the error of a wait on pane whose own bound ran out while its
// reads failed: it names the wait and its bound.
func (f failedReads) ranOut(wait, pane string, bound time.Duration) error {
	return f.ended(fmt.Sprintf("herdr pane %s: %s ran out after %s while its reads of the pane failed (%d in a row)", pane, wait, bound, f.n))
}

// ended is the error of a wait that ended while its reads failed: what says
// how, and the last read's error follows in its own words.
func (f failedReads) ended(what string) error {
	e := &readsFailed{msg: what + ", the last one: " + f.last.Error()}
	if !herdr.IsTimeout(f.last) {
		e.cause = f.last
	}
	return e
}

// readsFailed is the error of a wait that ended while its reads of the pane
// failed: it gave up on them, or its bound ran out after them. No read said
// what the pane ran then, so the wait is no timeout, also when its reads
// failed as requests that timed out: the callers read a wait's timeout as a
// busy pane, which gets a hard quit, a new pane, ErrBusy or a role that
// "timed out", and an outage must never read as one. It is
// herdr.ErrUnavailable to errors.Is, the class of a pane server that cannot
// be reached, and never herdr.IsTimeout: a last read that timed out
// (herdr.ErrTimeout, a context's deadline) is kept in the words alone, any
// other is unwrapped too (herdr.NoServer reads its errno).
type readsFailed struct {
	msg   string
	cause error // the last read's error, nil when that was a timeout
}

func (e *readsFailed) Error() string { return e.msg }

// Is reports whether target is herdr.ErrUnavailable.
func (e *readsFailed) Is(target error) bool { return target == herdr.ErrUnavailable }

// Unwrap is the last read's error when that was no timeout.
func (e *readsFailed) Unwrap() error { return e.cause }

// waitRanOut is the error of a wait whose own bound ran out, in words that
// name the wait and its bound. It is herdr.ErrTimeout to errors.Is (so to
// herdr.IsTimeout too) without that error's text, "herdr request timed
// out", which read as a request herdr was slow to answer when every request
// had been answered.
type waitRanOut struct{ msg string }

func (e *waitRanOut) Error() string { return e.msg }

// Is reports whether target is herdr.ErrTimeout.
func (e *waitRanOut) Is(target error) bool { return target == herdr.ErrTimeout }

// WaitIdleShell polls the pane's Process every Options.Poll until it is an
// idle shell (herdr.IdleShell) or timeout elapses, as herdr's client does:
// the timeout bounds the whole wait, each poll too, and a non-positive one
// expires at once, before any call. Its timeout is herdr.ErrTimeout naming
// the wait, its bound and the foreground of the last poll that answered
// (idleTimeoutErr); it returns the last process info seen. A poll that
// fails once the wait's own bound has run out (the caller's context still
// live), after a poll that answered, is that timeout, whatever its error's
// class: a dial at the wait's end fails in the backend's words ("i/o
// timeout", which herdr-core's adapter once classed unavailable), and a
// quit whose agent stayed in its pane must read as one, not as an outage. A
// pane gone (pane_not_found) is the exception, checked first: it stays
// gone, which a quit reads as its agent quit. No poll starts once the bound
// has run out.
//
// A poll that fails while the wait has time, as a request that timed out
// or a server that could not be reached (passing), does not end the wait:
// it polls again after failedReadPause, and gives up at the second such
// poll in a row (idleFailedReads): one slow answer is survived, an outage
// is not waited out, since some callers are on a daemon's loop. A wait that
// gives up, or whose bound runs out after a poll that failed or with no
// poll answered (atBound), is no timeout: no poll says what the pane runs,
// and the callers read a timeout as a busy pane. Its error is an
// unreachable pane server's (readsFailed: herdr.ErrUnavailable, never
// herdr.IsTimeout) and names the wait, the reads or the bound, and the last
// poll's error. Any other error ends the wait at once, and so does the
// caller's context.
func (s *Shim) WaitIdleShell(ctx context.Context, paneID string, timeout time.Duration) (herdr.ProcessInfo, error) {
	var last herdr.ProcessInfo
	if timeout <= 0 {
		return last, idleTimeoutErr(paneID, timeout, last)
	}
	parent := ctx
	deadline := s.o.Clock.Now().Add(timeout)
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	// expired: the wait's own bound ran out while the caller's context is
	// live, by the clock or by the poll's context.
	expired := func() bool {
		return parent.Err() == nil && (ctx.Err() != nil || !s.o.Clock.Now().Before(deadline))
	}
	var fails failedReads
	answered := false // a poll of this wait answered
	// ranOut is the wait's error once its bound ran out: its timeout, or
	// what its polls failed with when the last of them did.
	ranOut := func() error {
		if fails.n > 0 {
			return fails.ranOut(idleWait, paneID, timeout)
		}
		return idleTimeoutErr(paneID, timeout, last)
	}
	for {
		asked := s.o.Clock.Now()
		pi, err := s.PaneProcessInfo(ctx, paneID)
		switch {
		case err == nil:
			fails, last, answered = failedReads{}, pi, true
			if herdr.IdleShell(pi) {
				return pi, nil
			}
		case herdr.IsCode(err, herdr.CodePaneNotFound) || parent.Err() != nil: // a pane gone stays gone: its agent quit
			return last, err
		case expired():
			fails.atBound(asked, err, answered)
			return last, ranOut()
		case !passing(err):
			return last, err
		default:
			if fails.add(asked, err); fails.n >= idleFailedReads {
				return last, fails.gaveUp(idleWait, paneID, fmt.Sprintf("%d failed reads of the pane in a row", fails.n))
			}
		}
		left := deadline.Sub(s.o.Clock.Now())
		if left <= 0 {
			return last, ranOut()
		}
		if err := s.o.Clock.Sleep(ctx, min(fails.pause(s.o.Poll), left)); err != nil {
			if perr := parent.Err(); perr != nil {
				return last, fmt.Errorf("herdr pane %s: wait for idle shell: %w", paneID, perr)
			}
			return last, ranOut()
		}
		if expired() {
			return last, ranOut()
		}
	}
}

// idleTimeoutErr is WaitIdleShell's timeout (herdr.ErrTimeout to
// errors.Is): it names the wait, its bound and the foreground processes of
// the last poll that answered.
func idleTimeoutErr(paneID string, timeout time.Duration, pi herdr.ProcessInfo) error {
	names := make([]string, 0, len(pi.Foreground))
	for _, p := range pi.Foreground {
		names = append(names, p.Name)
	}
	fg := cmp.Or(strings.Join(names, ","), "unknown")
	return &waitRanOut{fmt.Sprintf("herdr pane %s: %s ran out after %s (foreground: %s)", paneID, idleWait, timeout, fg)}
}

// PaneWaitOutput polls the pane's Read every Options.Poll until its text
// matches o.Match, a literal substring or, with o.Regex, a regular
// expression (Go's syntax, which takes magnum's patterns as herdr's Rust
// one does). The text already there counts. The source is o.Source (""
// is herdr's default, recent) and its last o.Lines lines. A pattern that
// does not compile, or a source the contract has no word for, is refused
// before the backend is called (invalid_request). o.Timeout bounds the
// wait (zero: until ctx is done); running out of it is herdr's own timeout
// code, and so is a read that fails once it has run out (the caller's
// context still live) after a read that answered, whatever its error's
// class but a pane gone (pane_not_found), as WaitIdleShell's. A read that
// fails while the wait has time, as a request that timed out or a server
// that could not be reached, does not end the wait either: it reads again
// after failedReadPause until a read answers, its bound runs out or its
// reads failed for FailedReadsLimit in a row. A wait that gives up then, or
// whose bound runs out after a read that failed or with no read answered,
// is no timeout, as WaitIdleShell's (readsFailed): the role whose command
// it waits for does not end as timed out. MatchedLine is the whole line the
// match starts on.
func (s *Shim) PaneWaitOutput(ctx context.Context, paneID string, o herdr.WaitOutputOptions) (herdr.OutputMatch, error) {
	src := cmp.Or(o.Source, herdr.SourceRecent)
	spec, err := readSpec(mWaitOutput, src, herdr.FormatText, o.Lines)
	if err != nil {
		return herdr.OutputMatch{}, err
	}
	find, err := finder(o)
	if err != nil {
		return herdr.OutputMatch{}, err
	}
	parent := ctx
	var deadline time.Time
	if o.Timeout > 0 {
		deadline = s.o.Clock.Now().Add(o.Timeout)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, o.Timeout)
		defer cancel()
	}
	var fails failedReads
	answered := false // a read of this wait answered
	// ranOut is the wait's error once its bound ran out: herdr's timeout
	// code, or what its reads failed with when the last of them did.
	ranOut := func() error {
		if fails.n > 0 {
			return fails.ranOut(outputWait, paneID, o.Timeout)
		}
		return &herdr.Error{Method: mWaitOutput, Code: herdr.CodeTimeout,
			Message: fmt.Sprintf("pane %s: no match after %s", paneID, o.Timeout)}
	}
	// over: the wait's own bound ran out, by its context or by the clock.
	over := func() bool { return ctx.Err() != nil || o.Timeout > 0 && !s.o.Clock.Now().Before(deadline) }
	for {
		asked := s.o.Clock.Now()
		scr, err := s.b.Read(ctx, paneID, spec)
		switch {
		case err == nil:
			fails, answered = failedReads{}, true
			if at, ok := find(scr.Text); ok {
				return herdr.OutputMatch{PaneID: paneID, Revision: scr.Revision, MatchedLine: lineAt(scr.Text, at),
					Read: readResult(paneID, src, herdr.FormatText, scr)}, nil
			}
		case parent.Err() != nil:
			return herdr.OutputMatch{}, ctxError(mWaitOutput, parent.Err())
		case errors.Is(err, terminal.ErrGone): // a pane gone stays gone
			return herdr.OutputMatch{}, herdrError(onPane(mWaitOutput), err)
		case over():
			fails.atBound(asked, herdrError(onPane(mWaitOutput), err), answered)
			return herdr.OutputMatch{}, ranOut()
		default:
			herr := herdrError(onPane(mWaitOutput), err)
			if !passing(herr) {
				return herdr.OutputMatch{}, herr
			}
			if fails.add(asked, herr); fails.lasted(s.o.Clock.Now()) {
				return herdr.OutputMatch{}, fails.gaveUp(outputWait, paneID,
					fmt.Sprintf("%s of failed reads of the pane in a row (%d)", FailedReadsLimit, fails.n))
			}
		}
		wait := fails.pause(s.o.Poll)
		if o.Timeout > 0 {
			left := deadline.Sub(s.o.Clock.Now())
			if left <= 0 {
				return herdr.OutputMatch{}, ranOut()
			}
			wait = min(wait, left)
		}
		if err := s.o.Clock.Sleep(ctx, wait); err != nil {
			if perr := parent.Err(); perr != nil {
				return herdr.OutputMatch{}, ctxError(mWaitOutput, perr)
			}
			return herdr.OutputMatch{}, ranOut()
		}
	}
}

// finder is o's match: where in a text it starts, false for none.
func finder(o herdr.WaitOutputOptions) (func(string) (int, bool), error) {
	if !o.Regex {
		return func(text string) (int, bool) {
			i := strings.Index(text, o.Match)
			return i, i >= 0
		}, nil
	}
	re, err := regexp.Compile(o.Match)
	if err != nil {
		return nil, &herdr.Error{Method: mWaitOutput, Code: herdr.CodeInvalidRequest, Message: "match: " + err.Error()}
	}
	return func(text string) (int, bool) {
		loc := re.FindStringIndex(text)
		if loc == nil {
			return 0, false
		}
		return loc[0], true
	}, nil
}

// lineAt is the line of text that byte at is on, without its line break.
func lineAt(text string, at int) string {
	start := strings.LastIndexByte(text[:at], '\n') + 1
	end := strings.IndexByte(text[at:], '\n')
	if end < 0 {
		return text[start:]
	}
	return text[start : at+end]
}
