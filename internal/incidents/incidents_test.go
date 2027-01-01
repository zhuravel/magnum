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
		if !slices.Contains([]Class{Repaired, RepairedByAgent, FailedTry, NeedsPerson}, r.Class) {
			t.Errorf("row %s: class %q", r.Kind, r.Class)
		}
	}
	for _, s := range slices.Concat(NotCounted, NotSteps) {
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
	for _, s := range slices.Concat(NotCounted, NotSteps) {
		missing[s.Kind] = true
	}
	for k := range missing { // the planner writes "cleanup." and its action's kind
		if action, ok := strings.CutPrefix(k, "cleanup."); ok {
			delete(missing, k)
			missing["cleanup."], missing[action] = true, true
		}
	}
	if len(missing) < len(Rows)/2 {
		t.Fatalf("only %d kinds read from the table", len(missing))
	}
	for _, dir := range []string{"agents", "app", "cleanup", "cli", "engine", "pipeline", "slots", "store"} {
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

// The daily line names each incident that needed a person, three at most,
// and counts the rest; tries that failed stay out of it, as nobody has to
// act on them yet.
func TestTheDailyLine(t *testing.T) {
	need := func(n int) Event {
		return ev(at(24, 9), "pr:example/app#"+strconv.Itoa(n), "pr.needs_attention", "failed: PR text that must not show")
	}
	repaired := ev(at(24, 9), "slot:review1", "slot.auto_repaired", "x")
	const words = " (its rounds failed on every try)"
	for _, c := range []struct {
		events []Event
		want   string
	}{
		{nil, "incidents today: none"},
		{[]Event{ev(at(24, 9), "slot:review1", "slot.auto_repair_failed", "x")}, "incidents today: none"},
		{[]Event{repaired}, "incidents today: 1 repaired by code"},
		{[]Event{need(12)}, "incidents today: 1 stayed broken and needed you: example/app#12" + words},
		{[]Event{repaired, need(12)}, "incidents today: 1 repaired by code, 1 stayed broken and needed you: example/app#12" + words},
		{[]Event{need(1), need(2), need(3), need(4), need(5)}, "incidents today: 5 stayed broken and needed you: example/app#1" + words +
			", example/app#2" + words + ", example/app#3" + words + " and 2 more"},
	} {
		if got := day(t, 24, c.events...).Line("incidents today"); got != c.want {
			t.Errorf("line %q\nwant %q", got, c.want)
		}
	}
}

// Over a period each day's incidents add up, and the things behind them
// count once: a slot broken for two days is two incidents of one thing.
func TestSumAddsTheDaysAndCountsAThingOnce(t *testing.T) {
	broken := func(d int, subject string) Event { return ev(at(d, 9), subject, "slot.release_given_up", "x") }
	s := Sum(Fold([]Event{broken(24, "slot:review1"), ev(at(24, 9), "slot:review3", "slot.auto_repaired", "x"),
		ev(at(24, 10), pr12, "slot.auto_repair_failed", "x"), broken(25, "slot:review1"), broken(25, "slot:review2")}, at(24, 0), at(26, 0)))
	if want := (Total{NeedsPerson: 3, Things: 2, Ends: Ends{Open: 3}, Repaired: 1, FailedTries: 1}); s != want {
		t.Fatalf("total %+v, want %+v", s, want)
	}
}

// Each rule names what it counts, a limit and what follows, and what
// follows is one thing: a class with its words, or a mention.
func TestEveryRuleIsWhole(t *testing.T) {
	for _, r := range Rules {
		if r.Name == "" || r.Why == "" || r.Window <= 0 || (r.Limit <= 0) == (r.Until == "") {
			t.Errorf("rule %+v lacks its name, reason, window or its one limit", r)
		}
		if r.Class != "" && (r.Mention != "" || r.Cause == "" || r.Words == "") || r.Class == "" && r.Mention == "" {
			t.Errorf("rule %s: want a class with its cause and words, or a mention", r.Name)
		}
		if (len(r.Kinds) == 0) == (len(r.Levels) == 0) {
			t.Errorf("rule %s counts kinds %q and levels %q, want one of them", r.Name, r.Kinds, r.Levels)
		}
		if r.Window > Lookback {
			t.Errorf("rule %s looks back %s, more than Lookback", r.Name, r.Window)
		}
	}
}

// Three failed repairs of one slot within 24 hours needed a person, once a
// day, on the day of the third; two, three slots' one each, or three over
// more than a day do not.
func TestARepairThatFailsThreeTimesInADayNeedsAPerson(t *testing.T) {
	fail := func(d, h int, slot string) Event { return ev(at(d, h), "slot:"+slot, "slot.auto_repair_failed", "x") }
	wantClasses(t, day(t, 24, fail(24, 1, "review1"), fail(24, 7, "review1")), "slot review1 slot failed_try")
	wantClasses(t, day(t, 24, fail(24, 1, "review1"), fail(24, 7, "review1"), fail(24, 13, "review1"), fail(24, 19, "review1")),
		"slot review1 slot needs_person")
	wantClasses(t, day(t, 24, fail(24, 1, "review1"), fail(24, 1, "review2"), fail(24, 1, "review3")),
		"slot review1 slot failed_try", "slot review2 slot failed_try", "slot review3 slot failed_try")

	across := []Event{fail(23, 13, "review1"), fail(23, 19, "review1"), fail(24, 1, "review1")}
	wantClasses(t, day(t, 24, across...), "slot review1 slot needs_person")
	wantClasses(t, day(t, 23, across...), "slot review1 slot failed_try")
	wantClasses(t, day(t, 24, fail(22, 13, "review1"), fail(23, 19, "review1"), fail(24, 1, "review1")), "slot review1 slot failed_try")
}

// A CLI held for longer than 6 hours needed a person, on the day the limit
// passed; a hold lifted before it, or one that has not lasted yet, did not.
func TestAnAgentCLIHeldForLongNeedsAPerson(t *testing.T) {
	held := func(d, h int) Event { return ev(at(d, h), "tool:codex", "kind.held", "x") }
	lifted := ev(at(24, 12), "tool:codex", "kind.hold_lifted", "x")
	wantClasses(t, day(t, 24, held(24, 9), lifted))
	wantClasses(t, day(t, 24, held(24, 5), lifted), "codex launches needs_person")
	wantClasses(t, day(t, 24, held(23, 20), lifted), "codex launches needs_person")
	wantClasses(t, day(t, 23, held(23, 20), lifted))
	wantClasses(t, Days([]Event{held(24, 9)}, at(24, 0), at(24, 14))[0])
	wantClasses(t, Days([]Event{held(24, 9)}, at(24, 0), at(24, 16))[0], "codex launches needs_person")
}

// A kind of warning over the limit within 24 hours, whatever its subjects,
// is mentioned with its largest count; info events and fewer warnings are not.
func TestAWarningThatRepeatsIsMentioned(t *testing.T) {
	many := func(n int, level, kind string) []Event {
		var out []Event
		for i := range n {
			e := ev(at(24, 9).Add(time.Duration(i)*time.Second), "pr:example/app#"+strconv.Itoa(i), kind, "")
			e.Level = level
			out = append(out, e)
		}
		return out
	}
	if d := day(t, 24, append(many(99, "warn", "slot.evict_failed"), many(300, "info", "pr.queued")...)...); len(d.Mentions) != 0 {
		t.Fatalf("mentions %q, want none", d.Mentions)
	}
	d := day(t, 24, append(many(400, "warn", "slot.evict_failed"), many(120, "error", "engine.panic")...)...)
	if got, want := d.Line("incidents today"), "incidents today: none; the warning slot.evict_failed repeated 400 times; the warning engine.panic repeated 120 times"; got != want {
		t.Fatalf("line %q\nwant %q", got, want)
	}
}

// A repair that works and does not hold, and a network that drops again and
// again, are mentioned: each single event looks like good news.
func TestARepairThatDoesNotHoldIsMentioned(t *testing.T) {
	repaired := func(h int) Event { return ev(at(24, h), "slot:review1", "slot.auto_repaired", "x") }
	if got, want := day(t, 24, repaired(1), repaired(8), repaired(15)).Line("incidents today"),
		"incidents today: 1 repaired by code; slot review1 broke again after its repair: 3 repairs in 24 h"; got != want {
		t.Fatalf("line %q\nwant %q", got, want)
	}
	var down []Event
	for h := range 5 {
		down = append(down, ev(at(24, h), "", "infra.paused", "x"))
	}
	if got, want := day(t, 24, down...).Mentions, []string{"the network or git host failed 5 times in 24 h"}; !slices.Equal(got, want) {
		t.Fatalf("mentions %q, want %q", got, want)
	}
}

// A slot whose damaged packages were installed again is one the code
// repaired, and so is a PR's setup that passed in another slot. An install
// that did not help and the change of slots itself count nothing: what the
// round or the slot's repair then says does.
func TestRenewedPackagesAndAnotherSlotAreRepairsOnceTheyWorked(t *testing.T) {
	info := func(h int, subject, kind string) Event {
		e := ev(at(24, h), subject, kind, "x")
		e.Level = "info"
		return e
	}
	wantClasses(t, day(t, 24, info(9, "slot:review1", "slot.packages_renewed"), ev(at(24, 10), pr12, "round.other_slot", "x"), info(11, pr12, "round.other_slot_ok")),
		"slot review1 slot repaired", "example/app#12 slot_failed repaired")
	wantClasses(t, day(t, 24, ev(at(24, 9), "slot:review1", "slot.packages_renewed", "x")))
	// The automatic repair of a slot installs them too: one repair.
	wantClasses(t, day(t, 24, info(9, "slot:review1", "slot.packages_renewed"), info(9, "slot:review1", "slot.auto_repaired")), "slot review1 slot repaired")
}
