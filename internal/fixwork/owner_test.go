package fixwork

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The owner rows (KVPRFixOwner) magnum's engine writes with this build, by
// FixOwner.Value, which the factory decodes across processes with the same
// type: testdata/owner holds each row as this build writes it, never written
// again, so a changed JSON name, omitempty or omitzero fails here before a
// factory reads a row it cannot tell from no row.
func TestOwnerRowsWrittenByThisBuildDecodeInFixwork(t *testing.T) {
	flip := time.Date(2026, 11, 13, 9, 30, 0, 0, time.UTC)
	rows := map[string]FixOwner{
		"factory.json":       {Owner: OwnerFactory, At: flip, By: "magnum fix --handover"},
		"factory-no-by.json": {Owner: OwnerFactory, At: flip},
		"returning.json":     {Owner: OwnerReturning, At: flip.Add(75 * time.Minute), By: "magnum fix --handover back", Flipped: flip},
	}
	files, err := filepath.Glob(filepath.Join("testdata", "owner", "*.json"))
	if err != nil || len(files) != len(rows) {
		t.Fatalf("testdata/owner holds %d files (%v), want %d", len(files), err, len(rows))
	}
	for name, want := range rows {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", "owner", name))
			if err != nil {
				t.Fatal(err)
			}
			row := strings.TrimSuffix(string(raw), "\n")
			got, err := want.Value()
			if err != nil || got != row {
				t.Errorf("this build writes %s (%v), the fixture holds %s", got, err, row)
			}
			dec := json.NewDecoder(bytes.NewReader([]byte(row)))
			dec.DisallowUnknownFields()
			var back FixOwner
			if err := dec.Decode(&back); err != nil || back != want {
				t.Errorf("decoded %+v (%v), want %+v", back, err, want)
			}
			if o, err := ParseFixOwner(row); err != nil || o != want || o.Factory() != (want.Owner == OwnerFactory) {
				t.Errorf("ParseFixOwner = %+v, %v, want %+v", o, err, want)
			}
		})
	}
}

// A row that is no owner is a failed read, never no row: no JSON, an owner
// this build does not know (a newer one's), none, or no time.
func TestARowThatIsNoOwnerIsAFailedRead(t *testing.T) {
	for _, raw := range []string{"", "factory", "{", `{"owner":"magnum","at":"2026-11-13T09:30:00Z"}`, `{"at":"2026-11-13T09:30:00Z"}`,
		`{"owner":"factory"}`} {
		if o, err := ParseFixOwner(raw); err == nil {
			t.Errorf("ParseFixOwner(%q) = %+v, want an error", raw, o)
		}
	}
	if _, err := (FixOwner{Owner: "magnum", At: time.Now()}).Value(); err == nil {
		t.Error("Value wrote an owner this build does not know")
	}
}

// The fix records split at the flip the owner row names (FixOwner.Since):
// a PR the factory fixes at its At, and one going back to magnum at the
// flip it returns from (Flipped), else its At.
func TestTheFixRecordsSplitAtTheFlipTheOwnerRowNames(t *testing.T) {
	flip, back := time.Date(2026, 11, 13, 9, 30, 0, 0, time.UTC), time.Date(2026, 11, 14, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		o    FixOwner
		want time.Time
	}{
		{"the factory's", FixOwner{Owner: OwnerFactory, At: flip}, flip},
		{"returning, from its flip", FixOwner{Owner: OwnerReturning, At: back, Flipped: flip}, flip},
		{"returning, with no flip named", FixOwner{Owner: OwnerReturning, At: back}, back},
	} {
		if got := tc.o.Since(); !got.Equal(tc.want) {
			t.Errorf("%s: Since = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A reader of a PR's fix data (the board, `magnum status`, the factory
// screen) takes the PR as the factory's only when its owner row parses and
// names the factory (ruling R3 of T7): no row, a row of the way back and a
// row that does not parse read as magnum's, as the factory screen's verdict
// reads them, and every owner row of a registry is read in one pass
// (FactoryFixed) with each key checked against KVPRFixOwner.
func TestAReaderTakesOnlyAParsedFactoryRowAsTheFactorys(t *testing.T) {
	flip := time.Date(2026, 11, 13, 9, 30, 0, 0, time.UTC)
	value := func(o FixOwner) string {
		t.Helper()
		v, err := o.Value()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	factory, returning := value(FixOwner{Owner: OwnerFactory, At: flip}), value(FixOwner{Owner: OwnerReturning, At: flip})
	for _, tc := range []struct {
		name  string
		raw   string
		found bool
		want  bool
	}{
		{"no row", "", false, false},
		{"the factory's row", factory, true, true},
		{"a row of the way back", returning, true, false},
		{"a row that does not parse", "{", true, false},
		{"a row of a newer owner", `{"owner":"magnum","at":"2026-11-13T09:30:00Z"}`, true, false},
		{"the factory's words with no row", factory, false, false},
	} {
		if got := FactoryFixes(tc.raw, tc.found); got != tc.want {
			t.Errorf("%s: FactoryFixes = %v, want %v", tc.name, got, tc.want)
		}
	}
	got := FactoryFixed(map[string]string{KVPRFixOwner(7): factory, KVPRFixOwner(8): returning, KVPRFixOwner(9): "{",
		"pr.10.fix_owner_old": factory, "pr.x.fix_owner": factory, KVPRFixOwner(11): factory})
	if len(got) != 2 || !got[7] || !got[11] {
		t.Errorf("FactoryFixed = %v, want #7 and #11 alone", got)
	}
	if got := FactoryFixed(nil); len(got) != 0 {
		t.Errorf("FactoryFixed of no rows = %v, want none", got)
	}
}
