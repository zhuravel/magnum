package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// noBrowserErr is OpenBrowser's error on a machine that is not yours.
type noBrowserErr struct{ link string }

func (e noBrowserErr) Error() string    { return "no browser here" }
func (e noBrowserErr) YourLink() string { return e.link }

// copied is the text a clipboard command among msgs carries ("" for none).
func copied(msgs []tea.Msg) string {
	for _, m := range msgs {
		if s := fmt.Sprintf("%T", m); strings.Contains(s, "setClipboardMsg") {
			return fmt.Sprint(m)
		}
	}
	return ""
}

// On a machine without a browser of yours the board's b shows the PR's
// address as a link, which stays until a key, and copies it; the action log
// keeps it.
func TestBWithoutABrowserShowsALinkAndCopiesIt(t *testing.T) {
	const page = "https://github.com/talkable/talkable/pull/1"
	m, _, act := newDash(t, 140, 50)
	act.err = fmt.Errorf("open: %w", noBrowserErr{page})
	m, msgs := dashAct(t, m, "b")
	if raw := m.View().Content; !strings.Contains(raw, ansi.SetHyperlink(page)) {
		t.Fatalf("no link to %s in the frame:\n%s", page, viewOf(m))
	}
	mustContain(t, viewOf(m), "click to open", page)
	if got := copied(msgs); got != page {
		t.Fatalf("copied %q, want %s", got, page)
	}
	m, _ = send(t, m, flashExpireMsg{seq: m.flashSeq})
	mustContain(t, viewOf(m), page)
	m, _ = send(t, m, keys("j")...)
	if raw := m.View().Content; strings.Contains(raw, ansi.SetHyperlink(page)) || strings.Contains(viewOf(m), page) {
		t.Fatalf("the link outlived a key:\n%s", viewOf(m))
	}
}

// The factory screen's b and t do the same, cut to a narrow screen too.
func TestTheFactorysLinksWithoutABrowser(t *testing.T) {
	for _, w := range []int{140, 60} {
		h := testFactory(t, w, 50)
		h.links(5, linkPR12330, "PR-12330", linkIssue12330)
		h.act.browseErr = noBrowserErr{linkIssue12330}
		h.press("g")
		h.selectRow("PR-12330")
		h.press("t")
		if raw := h.m.View().Content; !strings.Contains(raw, ansi.SetHyperlink(linkIssue12330)) {
			t.Fatalf("width %d: no link in the frame:\n%s", w, h.view())
		}
		mustContain(t, h.view(), "click to open")
		mustNotContain(t, h.view(), "failed:")
		h.press("k")
		if raw := h.m.View().Content; strings.Contains(raw, ansi.SetHyperlink(linkIssue12330)) {
			t.Fatalf("width %d: the link outlived a key", w)
		}
	}
}

// Only a plain web address becomes a link: nothing that ends the escape
// sequence, names a file or a user, or is no address.
func TestOnlyAPlainWebAddressBecomesALink(t *testing.T) {
	for _, bad := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "https://", "https://a@b.example/x",
		"https://example.com/\x1b]52;c;aGk=\x07", "https://example.com/a b", "https://example.com/é", "-a Calculator"} {
		fail := noBrowserErr{bad}
		res, err := openLink(context.Background(), func(context.Context, string) error { return fail }, "u", "opened")
		if !errors.Is(err, fail) || res.Link != "" {
			t.Errorf("%q: link %q, err %v; want the error alone", bad, res.Link, err)
		}
	}
	if safeLink(linkIssue12330) == "" || safeLink("https://github.com/a/b/pull/1#discussion_r2") == "" {
		t.Error("a plain address is no link")
	}
}
