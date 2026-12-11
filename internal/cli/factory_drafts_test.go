package cli

import (
	"os"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/tui"
)

// The factory screen's answers not sent yet are kept in answer-drafts.json
// beside the factory's registry: a save writes them all (0600, the
// operator's own words), a load reads them back, a first run loads none, an
// empty save removes the file, and a file that does not read is an error
// (the screen then starts with none).
func TestTheFactoryScreensDraftsLiveInAFile(t *testing.T) {
	l := paths.Layout{DataDir: t.TempDir()}
	d := factoryDraftsFile{path: l.FactoryDrafts()}
	if got, err := d.Load(); err != nil || len(got) != 0 {
		t.Fatalf("a first load: %v, %v, want none", got, err)
	}
	at := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	want := map[int64]tui.FactoryDraft{7: {Rev: 3, Answers: map[string]tui.FactoryDraftAnswer{"When?": {Option: -1, Text: "next week", At: at}},
		Needless: map[string]string{"Why?": "ticket-answers"}}}
	if err := d.Save(want); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(l.FactoryDrafts()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the file: %v, %v, want mode 0600", fi, err)
	}
	got, err := d.Load()
	if err != nil || len(got) != 1 || got[7].Rev != 3 || got[7].Answers["When?"] != want[7].Answers["When?"] ||
		got[7].Needless["Why?"] != "ticket-answers" {
		t.Fatalf("load after save: %+v, %v, want %+v", got, err, want)
	}
	if err := d.Save(map[int64]tui.FactoryDraft{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(l.FactoryDrafts()); !os.IsNotExist(err) {
		t.Fatalf("an empty save left the file: %v", err)
	}
	if err := os.WriteFile(l.FactoryDrafts(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Load(); err == nil {
		t.Fatal("a file that does not read loaded")
	}
}
