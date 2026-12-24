package incidents

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const pr12 = "pr:example/app#12"

// at is day d of December 2026 at hour h, local time.
func at(d, h int) time.Time { return time.Date(2026, 12, d, h, 0, 0, 0, time.Local) }

func ev(t time.Time, subject, kind, msg string) Event {
	return Event{At: t, Level: "warn", Subject: subject, Kind: kind, Message: msg}
}

// day is the one day d of events.
func day(t *testing.T, d int, events ...Event) Day {
	t.Helper()
	days := Days(events, at(d, 0), at(d, 23))
	if len(days) != 1 {
		t.Fatalf("%d days, want 1", len(days))
	}
	return days[0]
}

// classes are a day's incidents as "subject cause class".
func classes(d Day) []string {
	out := []string{}
	for _, i := range d.Incidents {
		out = append(out, i.Subject+" "+i.Cause+" "+string(i.Class))
	}
	return out
}

func wantClasses(t *testing.T, d Day, want ...string) {
	t.Helper()
	if got := classes(d); !slices.Equal(got, want) {
		t.Fatalf("incidents of %s: %q, want %q", d.Date, got, want)
	}
}

// Each row of the table names one of the three classes and why, and a row
// that needs a person has the words the daily line shows.
func TestEveryRowHasAClassAndAReason(t *testing.T) {
	for _, r := range Rows {
		if r.Kind == "" || r.Cause == "" || r.Why == "" || r.Words == "" {
			t.Errorf("row %+v lacks its kind, cause, words or reason", r)
		}
		if !slices.Contains([]Class{Repaired, FailedTry, NeedsPerson}, r.Class) {
			t.Errorf("row %s: class %q", r.Kind, r.Class)
		}
	}
	for _, s := range NotCounted {
		if s.Kind == "" || s.Why == "" {
			t.Errorf("%+v lacks its kind or reason", s)
		}
	}
}

// A kind the table names must still be written by the code: the test reads
// the string literals of the packages that write events (comments do not
// count), so a renamed or dropped kind fails here instead of silently
// counting nothing.
func TestEveryKindOfTheTableIsStillInTheCode(t *testing.T) {
	missing := map[string]bool{}
	for _, k := range Kinds() {
		missing[k] = true
	}
	for _, s := range NotCounted {
		missing[s.Kind] = true
	}
	if len(missing) < len(Rows)/2 {
		t.Fatalf("only %d kinds read from the table", len(missing))
	}
	for _, dir := range []string{"agents", "app", "engine", "pipeline", "slots", "store"} {
		err := filepath.WalkDir(filepath.Join("..", dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for k := range missing {
				if strings.Contains(string(src), `"`+k+`"`) && slices.Contains(literals(src), k) {
					delete(missing, k)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(missing) > 0 {
		t.Errorf("no code writes these kinds any more: %q; change their rows", slices.Sorted(maps.Keys(missing)))
	}
}

// literals are the string literals of a Go source, without its comments.
func literals(src []byte) []string {
	files := token.NewFileSet()
	var s scanner.Scanner
	s.Init(files.AddFile("", files.Base(), len(src)), src, nil, 0)
	var out []string
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.STRING {
			if v, err := strconv.Unquote(lit); err == nil {
				out = append(out, v)
			}
		}
	}
}

func TestARepeatedEventIsOneIncidentADay(t *testing.T) {
	const kind, msg = "pr.needs_attention", "failed: 3 attempts on abcdef0: x"
	events := []Event{
		ev(at(24, 9), pr12, kind, msg), ev(at(24, 10), pr12, kind, msg), ev(at(24, 23), pr12, kind, msg),
		ev(at(25, 1), pr12, kind, msg),
		ev(at(25, 2), "pr:example/app#13", kind, msg),
	}
	days := Days(events, at(24, 12), at(26, 1))
	if len(days) != 3 || days[0].Date != "2026-12-24" || days[2].Date != "2026-12-26" {
		t.Fatalf("days %+v, want the three from the 24th on, the empty one too", days)
	}
	wantClasses(t, days[0], "example/app#12 failed needs_person")
	wantClasses(t, days[1], "example/app#12 failed needs_person", "example/app#13 failed needs_person")
	wantClasses(t, days[2])
}

func TestOneSubjectWithTwoCausesIsTwoIncidents(t *testing.T) {
	d := day(t, 24, ev(at(24, 9), pr12, "pr.needs_attention", "failed: x"), ev(at(24, 10), pr12, "pr.needs_attention", "agent_busy: y"))
	wantClasses(t, d, "example/app#12 failed needs_person", "example/app#12 agent_busy needs_person")
}

// A failed try whose next try works is a repair; an incident that needed a
// person stays one, whatever works after it.
func TestTheLastResultCountsAndANeededPersonStays(t *testing.T) {
	failed, repaired := ev(at(24, 3), "slot:review1", "slot.auto_repair_failed", "x"), ev(at(24, 9), "slot:review1", "slot.auto_repaired", "y")
	wantClasses(t, day(t, 24, failed), "slot review1 slot failed_try")
	wantClasses(t, day(t, 24, failed, repaired), "slot review1 slot repaired")
	wantClasses(t, day(t, 24, ev(at(24, 9), pr12, "pr.needs_attention", "agent_busy: x"),
		ev(at(24, 10), pr12, "pr.busy_stale_ended", "judge of round 2: it is idle 1h after it ended")), "example/app#12 agent_busy needs_person")
}

// A decision, a held review or a stop for safety is no broken thing, and an
// event no row names counts nowhere.
func TestAttentionThatFollowsNoRepairIsNotCounted(t *testing.T) {
	for _, msg := range []string{"review_held: review held: split", "fix: 2 findings need your call", "blocked: x", "identity_error: x", "identity_leak: x", "failed"} {
		wantClasses(t, day(t, 24, ev(at(24, 9), pr12, "pr.needs_attention", msg)))
	}
	wantClasses(t, day(t, 24, ev(at(24, 9), pr12, "pr.queued", "x")))
}

// An attention the code took back by itself needed nobody: the round it runs
// once more (its result is not said), or the late result it adopts. A new
// raise after it counts again, and an earlier raise of the same day stays.
func TestARaiseTheCodeTookBackNeededNobody(t *testing.T) {
	raise := func(d, h int) Event { return ev(at(d, h), pr12, "pr.needs_attention", "failed: x") }
	retry := func(d, h int) Event { return ev(at(d, h), pr12, "pr.retried_agent_fault", "one more round") }
	wantClasses(t, day(t, 24, raise(24, 9), retry(24, 10)), "example/app#12 failed failed_try")
	wantClasses(t, day(t, 24, raise(24, 9), retry(24, 10), raise(24, 11)), "example/app#12 failed needs_person")
	wantClasses(t, day(t, 24, raise(24, 8), raise(24, 9), retry(24, 10)), "example/app#12 failed needs_person")
	wantClasses(t, day(t, 24, raise(24, 23), retry(25, 1)), "example/app#12 failed failed_try")
	wantClasses(t, day(t, 24, ev(at(24, 9), pr12, "pr.needs_attention", "needs_attention: x"), ev(at(24, 10), pr12, "round.late_result", "y")),
		"example/app#12 needs_attention repaired")
}

// A repair you asked for is no repair by code.
func TestAPersonsOwnRepairIsNotTheCodes(t *testing.T) {
	bySelf, byYou := ev(at(24, 9), "slot:review1", "slot.repaired", "x"), ev(at(24, 9), "slot:review1", "slot.repaired", "x")
	byYou.Level = "info"
	wantClasses(t, day(t, 24, bySelf), "slot review1 slot_busy repaired")
	wantClasses(t, day(t, 24, byYou))

	lift := ev(at(24, 9), "tool:codex", "kind.hold_lifted", "x")
	wantClasses(t, day(t, 24, lift))
	lift.Data = []byte(`{"probes":1,"by":"request"}`)
	wantClasses(t, day(t, 24, lift))
	lift.Data = []byte(`{"probes":1,"by":"probe"}`)
	wantClasses(t, day(t, 24, lift), "codex launches repaired")
}
