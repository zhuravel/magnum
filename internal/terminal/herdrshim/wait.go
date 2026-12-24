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

// FailedReadsLimit is how long WaitIdleShell and PaneWaitOutput go on while
// every read of their pane fails as a request that timed out or a server
// that could not be reached (passing): a wait whose own bound is longer
// gives up then, with the last read's error.
const FailedReadsLimit = 10 * time.Minute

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

// failedReads are a wait's reads of its pane that failed in a row (passing)
// while the wait still had time: how many, when the first of them was
// asked, and the last one's error in herdr's shape. A read that answers
// ends the row.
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

// gaveUp is the error of wait (idleWait, outputWait) on pane once its reads
// failed for FailedReadsLimit in a row: it names the wait, those minutes
// and the last read's error, whose class it keeps.
func (f failedReads) gaveUp(wait, pane string) error {
	return fmt.Errorf("herdr pane %s: %s gave up after %s of failed reads of the pane in a row (%d), the last one: %w",
		pane, wait, FailedReadsLimit, f.n, f.last)
}

// ranOut is the error of wait on pane whose own bound ran out while its
// reads failed: it names the wait, its bound and the last read's error,
// whose class it keeps. No read says what the pane did meanwhile, so it is
// not the wait's timeout: a caller that reads a timeout as a busy pane
// (which gets a new pane, or a hard quit) never reads an outage as one.
func (f failedReads) ranOut(wait, pane string, bound time.Duration) error {
	return fmt.Errorf("herdr pane %s: %s ran out after %s while its reads of the pane failed (%d in a row), the last one: %w",
		pane, wait, bound, f.n, f.last)
}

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
// live) is that timeout, whatever its error's class: a dial at the wait's
// end fails in the backend's words ("i/o timeout", which herdr-core's
// adapter once classed unavailable), and a quit whose agent stayed in its
// pane must read as one, not as an outage. A pane gone (pane_not_found) is
// the exception, checked first: it stays gone, which a quit reads as its
// agent quit. No poll starts once the bound has run out.
//
// A poll that fails while the wait has time, as a request that timed out
// or a server that could not be reached (passing), does not end the wait:
// it polls again after failedReadPause, until a poll answers, its bound
// runs out or its polls failed for FailedReadsLimit in a row. The error is
// then the last poll's, in its own class, with the wait and its bound
// (failedReads.ranOut) or those minutes (gaveUp) named: a wait that ends in
// such a row is no timeout of its own, since no poll says what the pane
// ran. Any other error ends the wait at once, and so does the caller's
// context.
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
	// ranOut is the wait's error once its bound ran out: its timeout, or
	// what its polls failed with when none answered to its end.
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
			fails, last = failedReads{}, pi
			if herdr.IdleShell(pi) {
				return pi, nil
			}
		case herdr.IsCode(err, herdr.CodePaneNotFound) || parent.Err() != nil: // a pane gone stays gone: its agent quit
			return last, err
		case expired():
			return last, ranOut()
		case !passing(err):
			return last, err
		default:
			if fails.add(asked, err); fails.lasted(s.o.Clock.Now()) {
				return last, fails.gaveUp(idleWait, paneID)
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
// context still live), whatever its error's class but a pane gone
// (pane_not_found), as WaitIdleShell's. A read that fails while the wait
// has time, as a request that timed out or a server that could not be
// reached, does not end the wait either, as WaitIdleShell's: it ends when a
// read answers with the match, at its bound or after FailedReadsLimit of
// failed reads in a row, with the last read's error in its own class.
// MatchedLine is the whole line the match starts on.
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
	// ranOut is the wait's error once its bound ran out: herdr's timeout
	// code, or what its reads failed with when none answered to its end.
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
			fails = failedReads{}
			if at, ok := find(scr.Text); ok {
				return herdr.OutputMatch{PaneID: paneID, Revision: scr.Revision, MatchedLine: lineAt(scr.Text, at),
					Read: readResult(paneID, src, herdr.FormatText, scr)}, nil
			}
		case parent.Err() != nil:
			return herdr.OutputMatch{}, ctxError(mWaitOutput, parent.Err())
		case errors.Is(err, terminal.ErrGone): // a pane gone stays gone
			return herdr.OutputMatch{}, herdrError(onPane(mWaitOutput), err)
		case over():
			return herdr.OutputMatch{}, ranOut()
		default:
			herr := herdrError(onPane(mWaitOutput), err)
			if !passing(herr) {
				return herdr.OutputMatch{}, herr
			}
			if fails.add(asked, herr); fails.lasted(s.o.Clock.Now()) {
				return herdr.OutputMatch{}, fails.gaveUp(outputWait, paneID)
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
