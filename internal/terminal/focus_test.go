package terminal_test

import (
	"context"
	"errors"
	"testing"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/terminaltest"
)

// Where an agent is reads as its backend's app names the places: Rex's
// session, window and block; herdr-core's core session, space, tab and
// pane; herdr's session, workspace and pane. A part that is not known is
// left out, never said empty.
func TestALocationReadsInItsBackendsWords(t *testing.T) {
	for _, c := range []struct {
		l    terminal.Location
		want string
	}{
		{terminal.Location{Backend: terminal.BackendRex, Place: "reviews", Group: "PR #123", Pane: "judge"},
			"Rex session reviews, window PR #123, block judge"},
		{terminal.Location{Backend: terminal.BackendRex, Server: "magnum", Place: "reviews", Group: "PR #123", Pane: "judge"},
			"Rex host magnum, session reviews, window PR #123, block judge"},
		{terminal.Location{Backend: terminal.BackendHerdrCore, Server: "magnum", Place: "reviews", Group: "talkable#123", Pane: "claude-judge"},
			"herdr-core session magnum, space reviews, tab talkable#123, pane claude-judge"},
		{terminal.Location{Backend: terminal.BackendHerdrCore, Place: "reviews", Pane: "t7"},
			"herdr-core space reviews, pane t7"},
		{terminal.Location{Place: "reviews", Group: "talkable#123", Pane: "p_1"},
			"herdr session reviews, workspace talkable#123, pane p_1"},
	} {
		if got := c.l.String(); got != c.want {
			t.Errorf("%+v reads %q, want %q", c.l, got, c.want)
		}
	}
}

// Locate finds a pane in one List: its group's label and its own, each its
// id where it has none; a pane the backend does not list is ErrGone, and a
// backend that does not answer is its own error.
func TestLocateNamesThePanesGroupAndLabelInOneList(t *testing.T) {
	ctx := context.Background()
	f := terminaltest.NewFake(terminal.Endpoint{Backend: terminal.BackendRex, Name: "reviews", Socket: "/run/rex.sock"}, terminal.Traits{Splits: true})
	_, root, err := f.Open(ctx, terminal.GroupSpec{Label: "PR #123"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Label(ctx, root.ID, "judge"); err != nil {
		t.Fatal(err)
	}
	g2, bare, err := f.Open(ctx, terminal.GroupSpec{})
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.Calls())
	l, err := terminal.Locate(ctx, f, root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := (terminal.Location{Backend: terminal.BackendRex, Place: "reviews", Group: "PR #123", Pane: "judge"}); l != want {
		t.Fatalf("Locate = %+v, want %+v", l, want)
	}
	if calls := f.Calls()[before:]; len(calls) != 1 || calls[0].Method != "List" {
		t.Fatalf("Locate called %+v, want one List", calls)
	}
	if l, err := terminal.Locate(ctx, f, bare.ID); err != nil || l.Group != g2.ID || l.Pane != bare.ID {
		t.Fatalf("a pane with no labels: %+v, %v; want its group's id and its own", l, err)
	}
	if err := f.ClosePane(ctx, bare.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := terminal.Locate(ctx, f, bare.ID); !errors.Is(err, terminal.ErrGone) {
		t.Fatalf("a closed pane: %v, want ErrGone", err)
	}
	f.Stop()
	if _, err := terminal.Locate(ctx, f, root.ID); !errors.Is(err, terminal.ErrNoServer) {
		t.Fatalf("a stopped server: %v, want its own error", err)
	}
}
