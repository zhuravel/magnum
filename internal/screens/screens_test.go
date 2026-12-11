package screens_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/screens"
)

// A screen's pane is the one its environment names: herdr-core's terminal
// on its core's socket first, then Rex's block, then herdr's pane; none
// outside them (a terminal app's own tab), and a herdr-core address
// without its socket names nothing of herdr-core.
func TestAScreensPaneIsTheOneItsEnvironmentNames(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  map[string]string
		want screens.Pane
		ok   bool
	}{
		{"herdr-core", map[string]string{"HC_TERMINAL_ID": "t12", "HC_TERMINAL_SOCKET": "/s/default.sock", "HERDR_PANE_ID": "w1:p2"},
			screens.Pane{Backend: "herdr-core", ID: "t12", Socket: "/s/default.sock"}, true},
		{"rex on its default server", map[string]string{"REX_BLOCK": "block:9f"}, screens.Pane{Backend: "rex", ID: "block:9f"}, true},
		{"rex on a server", map[string]string{"REX_BLOCK": "block:9f", "REX_SERVER": "/s/rex.sock", "REX_SESSION": "session:1a"},
			screens.Pane{Backend: "rex", ID: "block:9f", Socket: "/s/rex.sock", Session: "session:1a"}, true},
		{"herdr", map[string]string{"HERDR_PANE_ID": "w1:p2", "HERDR_SOCKET_PATH": "/s/herdr.sock"},
			screens.Pane{Backend: "herdr", ID: "w1:p2", Socket: "/s/herdr.sock"}, true},
		{"a herdr-core address alone", map[string]string{"HC_TERMINAL_ID": "t12"}, screens.Pane{}, false},
		{"none", map[string]string{}, screens.Pane{}, false},
	} {
		got, ok := screens.PaneFromEnv(func(k string) string { return tc.env[k] })
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: %+v %v, want %+v %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// A screen's record is one file of its pid's: written atomically, read back
// oldest first with its pane, its scope and whether goto opened it, gone with its request once the screen removes it; a file
// that does not read is no record.
func TestAScreensRecordIsOneFileOfItsPid(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "screens")
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	newer := screens.Record{Kind: screens.KindFactory, PID: 41, Start: "Thu Dec 10 10:00:05 2026", Started: at.Add(time.Minute),
		Pane: &screens.Pane{Backend: "herdr-core", ID: "t12", Socket: "/s/default.sock"}, ByGoto: true}
	older := screens.Record{Kind: screens.KindBoard, PID: 7, Start: "Thu Dec 10 10:00:00 2026", Started: at,
		Scope: &screens.Scope{Repo: "example/shop", NeedsMe: true}}
	for _, r := range []screens.Record{newer, older} {
		if err := screens.Save(dir, r); err != nil {
			t.Fatal(err)
		}
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the folder: %v %v, want made private", fi, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "screen-9.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := screens.List(dir)
	if err != nil || len(got) != 2 || got[0].PID != 7 || got[1].PID != 41 || *got[1].Pane != *newer.Pane ||
		!got[1].ByGoto || got[0].ByGoto || got[1].Scope != nil || *got[0].Scope != *older.Scope {
		t.Fatalf("List: %+v %v, want the board's then the factory's", got, err)
	}
	if err := screens.SaveGoto(dir, 41, screens.Goto{Key: "13", Task: 13, At: at}); err != nil {
		t.Fatal(err)
	}
	if err := screens.Remove(dir, 41); err != nil {
		t.Fatal(err)
	}
	if got, _ := screens.List(dir); len(got) != 1 || got[0].PID != 7 {
		t.Fatalf("after Remove: %+v, want the board's alone", got)
	}
	if _, ok, _ := screens.TakeGoto(dir, 41); ok {
		t.Fatal("a removed screen's request is still there")
	}
	if err := screens.Remove(dir, 41); err != nil {
		t.Fatalf("a second Remove: %v, want none", err)
	}
	if got, err := screens.List(filepath.Join(dir, "none")); got != nil || err != nil {
		t.Fatalf("no folder: %+v %v, want none", got, err)
	}
}

// goto shows the screen whose terminal reported the focus last, else the
// newest of its kind.
func TestGotoPicksTheLastFocusedScreenElseTheNewest(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	old := screens.Record{Kind: screens.KindFactory, PID: 1, Started: at}
	young := screens.Record{Kind: screens.KindFactory, PID: 2, Started: at.Add(time.Hour)}
	board := screens.Record{Kind: screens.KindBoard, PID: 3, Started: at.Add(2 * time.Hour)}
	if r, ok := screens.Pick([]screens.Record{old, young, board}, screens.KindFactory); !ok || r.PID != 2 {
		t.Fatalf("no focus: %+v %v, want the newest factory screen", r, ok)
	}
	old.Focused = at.Add(3 * time.Hour)
	if r, ok := screens.Pick([]screens.Record{old, young, board}, screens.KindFactory); !ok || r.PID != 1 {
		t.Fatalf("a focus: %+v %v, want the screen focused last", r, ok)
	}
	if _, ok := screens.Pick([]screens.Record{old, young}, screens.KindBoard); ok {
		t.Fatal("a kind with no screen picked one")
	}
}

// A request is the screen's alone and is taken once: read and removed; one
// that does not read is removed too.
func TestARequestIsTakenOnceByItsScreen(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	want := screens.Goto{Key: "example/shop#7", Repo: "example/shop", PR: 7, At: at}
	if err := screens.SaveGoto(dir, 41, want); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := screens.TakeGoto(dir, 42); ok {
		t.Fatal("another screen took the request")
	}
	got, ok, err := screens.TakeGoto(dir, 41)
	if err != nil || !ok || got != want {
		t.Fatalf("TakeGoto: %+v %v %v, want %+v", got, ok, err, want)
	}
	if _, ok, _ := screens.TakeGoto(dir, 41); ok {
		t.Fatal("the request was taken twice")
	}
	if err := os.WriteFile(filepath.Join(dir, "goto-41.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := screens.TakeGoto(dir, 41); ok || err == nil {
		t.Fatalf("a request with no key: %v %v, want an error", ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "goto-41.json")); !os.IsNotExist(err) {
		t.Fatalf("a request that does not read stayed: %v", err)
	}
	if err := screens.SaveGoto(dir, 0, want); err == nil {
		t.Fatal("a request to no screen was saved")
	}
}

// goto tries every screen of a kind in turn: the one whose terminal
// reported the focus last first, then the others the same way, a screen
// that never reported it after them, newest first. Pick is the first.
func TestGotoTriesEveryScreenOfItsKindInOrder(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	recs := []screens.Record{
		{Kind: screens.KindFactory, PID: 1, Started: at},
		{Kind: screens.KindFactory, PID: 2, Started: at.Add(time.Hour)},
		{Kind: screens.KindFactory, PID: 3, Started: at.Add(30 * time.Minute), Focused: at.Add(2 * time.Hour)},
		{Kind: screens.KindFactory, PID: 4, Started: at.Add(10 * time.Minute), Focused: at.Add(3 * time.Hour)},
		{Kind: screens.KindBoard, PID: 5, Started: at.Add(4 * time.Hour), Focused: at.Add(4 * time.Hour)},
	}
	var pids []int
	for _, r := range screens.Order(recs, screens.KindFactory) {
		pids = append(pids, r.PID)
	}
	if !slices.Equal(pids, []int{4, 3, 2, 1}) {
		t.Fatalf("the factory screens in the order goto tries them: %v, want 4 3 2 1", pids)
	}
	if r, ok := screens.Pick(recs, screens.KindFactory); !ok || r.PID != 4 {
		t.Fatalf("Pick: %+v %v, want the first of Order", r, ok)
	}
}

// A request goto leaves while the screen takes another is kept for its next
// take: a take makes the request its own (a name of its own) before it reads
// it. Of two requests left before a take, the newer is taken, and a screen's
// Remove removes a request it was taking too.
func TestARequestLeftWhileOneIsTakenIsKept(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	first, second := screens.Goto{Key: "7", Task: 7, At: at}, screens.Goto{Key: "8", Task: 8, At: at.Add(time.Second)}
	if err := screens.SaveGoto(dir, 41, first); err != nil {
		t.Fatal(err)
	}
	restore := screens.SetTakeHook(func() {
		if err := screens.SaveGoto(dir, 41, second); err != nil {
			t.Error(err)
		}
	})
	got, ok, err := screens.TakeGoto(dir, 41)
	restore()
	if err != nil || !ok || got != first {
		t.Fatalf("the take: %+v %v %v, want the first request", got, ok, err)
	}
	if got, ok, err := screens.TakeGoto(dir, 41); err != nil || !ok || got != second {
		t.Fatalf("the next take: %+v %v %v, want the request left meanwhile", got, ok, err)
	}
	for _, g := range []screens.Goto{first, second} {
		if err := screens.SaveGoto(dir, 41, g); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok, _ := screens.TakeGoto(dir, 41); !ok || got != second {
		t.Fatalf("two requests: %+v %v, want the newer", got, ok)
	}
	if _, ok, _ := screens.TakeGoto(dir, 41); ok {
		t.Fatal("the older of two requests was taken after the newer")
	}
	restore = screens.SetTakeHook(func() {
		if err := screens.Remove(dir, 41); err != nil {
			t.Error(err)
		}
	})
	defer restore()
	if err := screens.SaveGoto(dir, 41, first); err != nil {
		t.Fatal(err)
	}
	_, _, _ = screens.TakeGoto(dir, 41)
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 0 {
		t.Fatalf("files left after the screen's Remove: %v %v", ents, err)
	}
}

// One goto at a time finds or opens a screen: a second Lock waits while the
// first holds it, gets it once the first lets go, and gives up when its
// context ends.
func TestOneGotoAtATimeFindsOrOpensAScreen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "screens")
	unlock, err := screens.Lock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := screens.Lock(ctx, dir); err == nil {
		t.Fatal("a second lock while the first holds it")
	}
	done := make(chan error, 1)
	go func() {
		u, err := screens.Lock(t.Context(), dir)
		if err == nil {
			u()
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("a second lock while the first holds it: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second lock never got it")
	}
}
