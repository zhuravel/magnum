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

// WaitIdleShell polls the pane's Process every Options.Poll until it is an
// idle shell (herdr.IdleShell) or timeout elapses, as herdr's client does:
// the timeout bounds the whole wait, each poll too, and a non-positive one
// expires at once, before any call. Its timeout is herdr.ErrTimeout naming
// the foreground of the last poll that answered; it returns the last
// process info seen. A poll that fails once the wait's own bound has run
// out (the caller's context still live) is that timeout, whatever its
// error's class: a dial at the wait's end fails in the backend's words
// ("i/o timeout", which herdr-core's adapter once classed unavailable), and
// a quit whose agent stayed in its pane must read as one, not as an outage.
// A pane gone (pane_not_found) is the exception, checked first: it stays
// gone, which a quit reads as its agent quit. No poll starts once the bound
// has run out.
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
	for {
		pi, err := s.PaneProcessInfo(ctx, paneID)
		if err != nil {
			if !herdr.IsCode(err, herdr.CodePaneNotFound) && expired() { // a pane gone stays gone: its agent quit
				return last, idleTimeoutErr(paneID, timeout, last)
			}
			return last, err
		}
		last = pi
		if herdr.IdleShell(pi) {
			return pi, nil
		}
		left := deadline.Sub(s.o.Clock.Now())
		if left <= 0 {
			return last, idleTimeoutErr(paneID, timeout, last)
		}
		if err := s.o.Clock.Sleep(ctx, min(s.o.Poll, left)); err != nil {
			if perr := parent.Err(); perr != nil {
				return last, fmt.Errorf("herdr pane %s: wait for idle shell: %w", paneID, perr)
			}
			return last, idleTimeoutErr(paneID, timeout, last)
		}
		if expired() {
			return last, idleTimeoutErr(paneID, timeout, last)
		}
	}
}

// idleTimeoutErr is WaitIdleShell's herdr.ErrTimeout in herdr's words,
// naming the foreground processes of the last poll that answered.
func idleTimeoutErr(paneID string, timeout time.Duration, pi herdr.ProcessInfo) error {
	names := make([]string, 0, len(pi.Foreground))
	for _, p := range pi.Foreground {
		names = append(names, p.Name)
	}
	fg := cmp.Or(strings.Join(names, ","), "unknown")
	return fmt.Errorf("herdr pane %s: shell not idle after %s (foreground: %s): %w", paneID, timeout, fg, herdr.ErrTimeout)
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
// (pane_not_found), as WaitIdleShell's.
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
	timedOut := func() error {
		return &herdr.Error{Method: mWaitOutput, Code: herdr.CodeTimeout,
			Message: fmt.Sprintf("pane %s: no match after %s", paneID, o.Timeout)}
	}
	// over: the wait's own bound ran out, by its context or by the clock.
	over := func() bool { return ctx.Err() != nil || o.Timeout > 0 && !s.o.Clock.Now().Before(deadline) }
	for {
		scr, err := s.b.Read(ctx, paneID, spec)
		switch {
		case err != nil && parent.Err() != nil:
			return herdr.OutputMatch{}, ctxError(mWaitOutput, parent.Err())
		case err != nil && !errors.Is(err, terminal.ErrGone) && over(): // a pane gone stays gone
			return herdr.OutputMatch{}, timedOut()
		case err != nil:
			return herdr.OutputMatch{}, herdrError(onPane(mWaitOutput), err)
		}
		if at, ok := find(scr.Text); ok {
			return herdr.OutputMatch{PaneID: paneID, Revision: scr.Revision, MatchedLine: lineAt(scr.Text, at),
				Read: readResult(paneID, src, herdr.FormatText, scr)}, nil
		}
		wait := s.o.Poll
		if o.Timeout > 0 {
			left := deadline.Sub(s.o.Clock.Now())
			if left <= 0 {
				return herdr.OutputMatch{}, timedOut()
			}
			wait = min(wait, left)
		}
		if err := s.o.Clock.Sleep(ctx, wait); err != nil {
			if perr := parent.Err(); perr != nil {
				return herdr.OutputMatch{}, ctxError(mWaitOutput, perr)
			}
			return herdr.OutputMatch{}, timedOut()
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
