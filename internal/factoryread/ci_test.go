package factoryread

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
)

// ciRow sets the CI records of PR number's work row to start and rerun, as
// JSON.
func ciRow(number, start, rerun string) string {
	return `UPDATE pr_work SET ci_dispatch_json = '` + start + `', ci_rerun_json = '` + rerun + `' WHERE number = ` + number
}

// magnum's poll reads the factory's own CI records of a PR it fixes as its
// row has them: its start of the CI workflow (the look's or the push's) and
// its read and re-run of the head's runs, in fixwork's types. A PR the
// factory has no row of, and a registry that does not exist, give the zero
// records and no error, and the read creates nothing.
func TestTheFactorysCIRecordsReadAsItsRowHasThem(t *testing.T) {
	path := fixture(t, workRow("talkable/talkable", 900011, "idle", 0, "", time.Time{}, "", "", ""),
		ciRow("900011", `{"head":"c3c3c3c","workflow":"ci.yml","at":"2026-11-13T09:00:00Z","run":{"id":7,"status":"in_progress"}}`,
			`{"head":"c3c3c3c","read_at":"2026-11-13T09:01:00Z","run":{"id":42,"workflow":"ci.yml","attempt":1,"conclusion":"failure"},`+
				`"at":"2026-11-13T09:02:00Z","seen":{"attempt":2,"status":"queued"}}`),
		workRow("talkable/talkable", 900012, "idle", 0, "", time.Time{}, "", "", ""))
	got, err := CIOf(context.Background(), path, "Talkable/Talkable", 900011)
	if err != nil {
		t.Fatal(err)
	}
	if s := got.Start; s.Head != "c3c3c3c" || s.Workflow != "ci.yml" || !s.At.Equal(time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)) ||
		s.Run == nil || s.Run.ID != 7 || !s.Run.Running() {
		t.Errorf("the start = %+v, want the row's", s)
	}
	if r := got.Rerun; r.Head != "c3c3c3c" || r.Run == nil || r.Run.ID != 42 || !r.Asked() || r.Seen == nil || r.Seen.Attempt != 2 || !r.Seen.Running() {
		t.Errorf("the re-run = %+v, want the row's", r)
	}
	for _, n := range []int{900012, 900013} { // a row with no records, and no row
		if got, err := CIOf(context.Background(), path, "talkable/talkable", n); err != nil || got.Start != (fixwork.CIStart{}) ||
			got.Rerun.Head != "" || got.Rerun.Run != nil {
			t.Errorf("CIOf(#%d) = %+v, %v; want none and no error", n, got, err)
		}
	}
	missing := filepath.Join(t.TempDir(), "factory", "factory.db")
	if got, err := CIOf(context.Background(), missing, "talkable/talkable", 900011); err != nil || got.Start.Head != "" || got.Rerun.Head != "" {
		t.Errorf("CIOf on no registry = %+v, %v; want none and no error", got, err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("CIOf created the registry: %v", err)
	}
}

// A file that is no registry, and a record that does not parse, are
// errors, never no records: magnum's poll cannot tell, and says so.
func TestFactoryCIRecordsThatCannotBeReadAreAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "factory.db")
	if err := os.WriteFile(path, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := CIOf(context.Background(), path, "talkable/talkable", 1); err == nil {
		t.Errorf("CIOf on a file that is no registry = %+v, want an error", got)
	}
	bad := fixture(t, workRow("talkable/talkable", 5, "idle", 0, "", time.Time{}, "", "", ""), ciRow("5", "{", "{}"))
	if got, err := CIOf(context.Background(), bad, "talkable/talkable", 5); err == nil {
		t.Errorf("CIOf of a start that does not parse = %+v, want an error", got)
	}
}

// Magnum's own staging deploy waits for the start of the CI workflow the
// factory's push owes (the window between the push and the start): CIIn
// reads the push the factory recorded in the PR work's folder (named as its
// row names the repository) beside the row's records. No record is no
// push, and a record that does not parse is an error, never no push.
func TestCIInReadsTheFactorysPushBesideItsRecords(t *testing.T) {
	ctx := context.Background()
	l := loopsLayout(t, workRow("Example/Shop", 7, "idle", 0, "", time.Time{}, "", "", ""),
		ciRow("7", `{"head":"c3c3c3c","workflow":"ci.yml","at":"2026-11-13T09:00:00Z"}`, `{}`))
	got, err := CIIn(ctx, l, "example/shop", 7)
	if err != nil || got.Push != (fixwork.CIPush{}) || got.Start.Head != "c3c3c3c" {
		t.Fatalf("CIIn with no push = %+v, %v; want the start and no push", got, err)
	}
	at := time.Date(2026, 11, 13, 9, 5, 0, 0, time.UTC)
	writeWork(t, l, "Example/Shop", 7, CIPushedFile, fixwork.CIPush{Head: "d4d4d4d", At: at})
	got, err = CIIn(ctx, l, "example/shop", 7)
	if err != nil || got.Push.Head != "d4d4d4d" || !got.Push.At.Equal(at) || got.Start.Head != "c3c3c3c" {
		t.Fatalf("CIIn = %+v, %v; want the push and the start", got, err)
	}
	if got, err := CIOf(ctx, l.FactoryDB(), "example/shop", 7); err != nil || got.Push != (fixwork.CIPush{}) {
		t.Errorf("CIOf = %+v, %v; want no push (CIIn alone reads it)", got, err)
	}
	if got, err := CIIn(ctx, l, "example/shop", 8); err != nil || got.Push != (fixwork.CIPush{}) {
		t.Errorf("CIIn of a PR with no row = %+v, %v; want nothing", got, err)
	}
	writeWork(t, l, "Example/Shop", 7, CIPushedFile, "{")
	if got, err := CIIn(ctx, l, "example/shop", 7); err == nil {
		t.Errorf("CIIn of a push that does not parse = %+v, want an error", got)
	}
}
