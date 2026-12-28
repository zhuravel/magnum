package tui

// A link a screen cannot open itself. The daemons and the screens may run on
// a machine that is not yours (a server you reach over SSH), which has no
// browser of yours: there a key that opens a page puts the page's address in
// the footer as a real terminal link (OSC 8), which a click in your own
// terminal opens, and hands it to your terminal's clipboard (OSC 52).

import (
	"context"
	"errors"
	"net/url"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// noBrowser is the error of an OpenBrowser on a machine without a browser of
// yours; YourLink is the address that you open yourself ("" for none).
type noBrowser interface {
	error
	YourLink() string
}

// openLink opens url through open (a screen's OpenBrowser): done says what
// was opened. Where no browser of yours is, its result carries the address
// as Link instead of a failure.
func openLink(ctx context.Context, open func(context.Context, string) error, url, done string) (ActionResult, error) {
	err := open(ctx, url)
	if err == nil {
		return ActionResult{Text: done}, nil
	}
	if e, ok := errors.AsType[noBrowser](err); ok {
		if link := safeLink(e.YourLink()); link != "" {
			return ActionResult{Text: linkText(link), Link: link}, nil
		}
	}
	return ActionResult{}, err
}

// linkText is the footer line of link.
func linkText(link string) string {
	return "click to open (⌘-click in most terminals), or paste it: " + link
}

// safeLink is link when it may stand in an escape sequence and be opened by
// a click: an https (or http) address of a host, of printable ASCII alone;
// else "".
func safeLink(link string) string {
	if strings.ContainsFunc(link, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return link
}

// linked is text as a terminal link to link, a safeLink; text for "".
func linked(text, link string) string {
	if link == "" || text == "" {
		return text
	}
	return ansi.SetHyperlink(link) + text + ansi.ResetHyperlink()
}

// copyLink hands link to the clipboard of the terminal that shows the
// screen; a terminal that forbids it ignores it.
func copyLink(link string) tea.Cmd { return tea.SetClipboard(link) }
