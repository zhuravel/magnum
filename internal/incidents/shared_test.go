package incidents

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	poolApp      = "pool:example/app"
	badgem       = "deps an error occurred while installing badgem"
	sharedMember = `"slots":["review1","review2"],"prs":["example/app#7","example/app#8"],"signatures":["` + badgem + `"]`
)

func opened(d, h int) Event {
	return evData(at(d, h), poolApp, SharedSetupOpened, "the same setup failure in 2 slots", `{`+sharedMember+`}`)
}

func sharedEnd(d, h int, by string) Event {
	return evData(at(d, h), poolApp, SharedSetupEnded, "the setup failure ended", `{`+sharedMember+`,"ended_by":"`+by+`"}`)
}

// stepFailed is the record of slot's failed step for PR pr of example/app.
func stepFailed(d, h int, slot, pr, signature string) Event {
	return evData(at(d, h), "slot:"+slot, SetupStepFailed, slot+" failed at deps",
		`{"pool":"example/app","slot":"`+slot+`","pr":"`+pr+`","step":"deps","signature":"`+signature+`"}`)
}

// parked is a PR parked on its dependency step, a cause in the repository.
func parked(d, h int, subject string) Event {
	return evData(at(d, h), subject, "pr.needs_attention", "failed: x", `{"stage":"dependencies"}`)
}

// givenUp is a slot whose release failed its dependency step.
func givenUp(d, h int, slot string) Event {
	return ev(at(d, h), "slot:"+slot, "slot.release_given_up", "the release of "+slot+" failed: slots: deps "+slot+": x")
}

func reviewed(d, h int, subject string) []Event {
	f, p := forced(d, h), posted(d, h+1)
	f.Subject, p.Subject = subject, subject
	return []Event{f, p}
}

// A shared setup failure needs a person once it opened, and is repaired by
// code when the code's own try ended it with nothing of a person's between.
func TestHowASharedSetupFailureEnds(t *testing.T) {
	for _, tc := range []struct {
		by    string // "" = open
		class Class
		end   End
		line  string
	}{
		{"", NeedsPerson, EndOpen, "still open"},
		{SharedByCode, Repaired, EndCode, "ended by code"},
		{SharedByOperator, RepairedByAgent, EndOperator, "ended by the operator agent"},
		{SharedByCommand, NeedsPerson, EndCommand, "ended by your command: slot repaired or released"},
		{SharedByBuild, NeedsPerson, EndBuild, "ended by a new build or config"},
		{SharedByNothing, NeedsPerson, EndNotKnown, "ended in a way not known"},
	} {
		events := []Event{opened(24, 9)}
		if tc.by != "" {
			events = append(events, sharedEnd(24, 12, tc.by))
		}
		p := Fold(events, at(24, 0), at(24, 23))
		d := p.Days[0]
		if len(d.Incidents) != 1 || d.Incidents[0].Class != tc.class || d.Incidents[0].Subject != "pool example/app" {
			t.Fatalf("%q: day %+v, want one %s", tc.by, d.Incidents, tc.class)
		}
		q := Operator(p)
		if len(q.Shared) != 1 || q.Shared[0].End != tc.end {
			t.Fatalf("%q: shared %+v, want one that ended %s", tc.by, q.Shared, tc.end)
		}
		want := "one cause in several slots or PRs: 1: pool example/app 2026-12-24 09:00 (" + tc.line + ")"
		if got := q.Lines()[0]; got != want {
			t.Errorf("line %q\nwant %q", got, want)
		}
		if last := q.Lines()[1]; !strings.Contains(last, "; 0 in all, each counted once; the line of one cause stands apart from these") {
			t.Errorf("%q: the operator line %q counts it", tc.by, last)
		}
	}
}

// A raise whose slot or PR failed last on a cause of the shared failure
// belongs to it: it counts there, and no longer as left out for the
// repository. One of a member that failed last on something else stays where
// it was, and so does one from long before.
func TestTheRaisesOfASharedFailureCountInIt(t *testing.T) {
	seven, eight := "example/app#7", "example/app#8"
	other := "deps error: no such file: libfoo"
	in := slices.Concat(
		[]Event{stepFailed(22, 9, "review2", eight, badgem), parked(22, 9, "pr:"+eight)}, reviewed(22, 10, "pr:"+eight),
		[]Event{stepFailed(24, 8, "review1", seven, badgem), parked(24, 8, "pr:"+seven), opened(24, 9)},
		reviewed(24, 10, "pr:"+seven),
		[]Event{stepFailed(24, 11, "review2", eight, other), parked(24, 11, "pr:"+eight)}, reviewed(24, 12, "pr:"+eight),
		[]Event{sharedEnd(24, 14, SharedByCode), parked(26, 9, "pr:"+seven)}, reviewed(26, 10, "pr:"+seven),
	)
	q := Operator(Fold(in, at(22, 0), at(26, 23)))
	if len(q.Shared) != 1 || len(q.Shared[0].Raises) != 1 || !q.Shared[0].Raises[0].Raised.Equal(at(24, 8)) {
		t.Fatalf("shared %+v, want one with the raise of the 24th at 8", q.Shared)
	}
	if len(q.LeftOut.Repository) != 3 {
		t.Fatalf("left out %+v, want the other three", q.LeftOut.Repository)
	}
	last := q.Lines()[len(q.Lines())-1]
	if !strings.Contains(last, "; 3 left out (1 more moved to the line of one cause); 0 that no magnum command of yours ended; 4 in all, each counted once") {
		t.Errorf("operator line %q", last)
	}

	joined := evData(at(24, 10), poolApp, SharedSetupJoined, "another cause joins", `{"signatures":["`+badgem+`","`+other+`"]}`)
	in = slices.Concat([]Event{opened(24, 9), joined, stepFailed(24, 11, "review2", eight, other), parked(24, 11, "pr:"+eight)}, reviewed(24, 12, "pr:"+eight))
	if q := Operator(Fold(in, at(24, 0), at(24, 23))); len(q.Shared) != 1 || len(q.Shared[0].Raises) != 1 {
		t.Errorf("shared %+v, want the raise of the cause that joined in it", q.Shared)
	}
}

// Once the failed steps are on record, raises that only came together are not
// one cause.
func TestRaisesWithARecordedCauseAreNotGatheredByTime(t *testing.T) {
	seven, eight := "example/app#7", "example/app#8"
	in := slices.Concat(
		[]Event{stepFailed(24, 8, "review1", seven, badgem), parked(24, 8, "pr:"+seven)}, reviewed(24, 9, "pr:"+seven),
		[]Event{stepFailed(24, 11, "review2", eight, "deps other"), parked(24, 11, "pr:"+eight)}, reviewed(24, 12, "pr:"+eight),
	)
	if q := Operator(Fold(in, at(24, 0), at(24, 23))); len(q.Shared) != 0 || len(q.LeftOut.Repository) != 2 {
		t.Errorf("%+v, want both left out and no shared cause", q)
	}
}

// The time window moves on one raise at a time: two raises of one PR do not
// hide that the second came near another PR's.
func TestAnOldRaiseIsGatheredWithTheNextOneNearIt(t *testing.T) {
	seven, eight := "pr:example/app#7", "pr:example/app#8"
	in := slices.Concat([]Event{parked(24, 0, seven)}, reviewed(24, 1, seven),
		[]Event{parked(24, 23, seven)}, reviewed(25, 0, seven), []Event{parked(25, 1, eight)}, reviewed(25, 2, eight))
	slices.SortStableFunc(in, func(a, b Event) int { return a.At.Compare(b.At) })
	q := Operator(Fold(in, at(24, 0), at(25, 23)))
	if len(q.Shared) != 1 || len(q.Shared[0].Raises) != 2 || len(q.LeftOut.Repository) != 1 {
		t.Errorf("%+v, want the two that are 2 hours apart as one", q)
	}
}

// Three failed tries of a shared failure are the failure's own, not a broken
// slot that needs a person; three failed automatic repairs still are.
func TestTheTriesOfASharedFailureAreNoBrokenSlot(t *testing.T) {
	for data, want := range map[string]int{`{"try_of":"shared_setup"}`: 0, `{}`: 1} {
		var in []Event
		for _, h := range []int{6, 9, 12} {
			in = append(in, evData(at(24, h), "slot:review1", "slot.auto_repair_failed", "the repair of review1 failed", data))
		}
		if p := Fold(in, at(24, 0), at(24, 23)); len(p.NeedsPerson) != want {
			t.Errorf("%s: needs a person %+v, want %d", data, p.NeedsPerson, want)
		}
	}
}

// Events from before the shared failure had one of its own: repository raises
// on different subjects within 24 hours were one cause. The other counts stay
// as they were, and the line says what moved.
func TestOldRepositoryRaisesTogetherAreOneCause(t *testing.T) {
	seven, eight := "pr:example/app#7", "pr:example/app#8"
	in := slices.Concat(
		[]Event{parked(24, 8, seven)}, reviewed(24, 10, seven),
		[]Event{parked(25, 7, eight), givenUp(25, 8, "review2")}, reviewed(25, 10, eight),
	)
	slices.SortStableFunc(in, func(a, b Event) int { return a.At.Compare(b.At) })
	p := Fold(in, at(24, 0), at(25, 23))
	q := Operator(p)
	if len(q.Shared) != 1 || len(q.Shared[0].Raises) != 3 || len(q.LeftOut.Repository) != 0 || len(q.NoCommand) != 1 || q.Clear.Count+q.Judge.Count != 0 {
		t.Fatalf("answer %+v", q)
	}
	want := []string{
		"one cause in several slots or PRs: 1: example/app#7 and example/app#8 and slot review2 2026-12-24 08:00 (example/app#7 ended by your command: review started again, " +
			"example/app#8 ended by your command: review started again, slot review2 still open)",
		"for the operator question: 0 incidents in 0 moments that a person ended with a step an agent could take; 0 incidents in 0 moments to judge by hand; " +
			"0 left out (2 more moved to the line of one cause); 1 that no magnum command of yours ended; 3 in all, each counted once; the line of one cause stands apart from these",
	}
	if got := q.Lines(); !slices.Equal(got, want) {
		t.Errorf("lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if total := Sum(p); total.NeedsPerson != 3 || total.Things != 3 {
		t.Errorf("total %+v, want the three raises as before", total)
	}

	for name, in := range map[string][]Event{
		"one PR twice":   slices.Concat([]Event{parked(24, 8, seven)}, reviewed(24, 10, seven), []Event{parked(24, 13, seven)}, reviewed(24, 14, seven)),
		"25 hours apart": slices.Concat([]Event{parked(24, 8, seven)}, reviewed(24, 10, seven), []Event{parked(25, 9, eight)}, reviewed(25, 10, eight)),
	} {
		if q := Operator(Fold(in, at(24, 0), at(25, 23))); len(q.Shared) != 0 || len(q.LeftOut.Repository) != 2 || len(q.Lines()) != 2 {
			t.Errorf("%s: %+v, want both left out and no shared cause", name, q)
		}
	}
}

// A shared failure from before the period that ended in it, or still stands,
// belongs to the period; one that ended before does not.
func TestASharedFailureBelongsToThePeriodsItStoodIn(t *testing.T) {
	events := []Event{opened(20, 9), sharedEnd(24, 9, SharedByCommand)}
	if n := len(Fold(events, at(24, 0), at(25, 0)).Shared); n != 1 {
		t.Errorf("%d in the period it ended in, want 1", n)
	}
	if n := len(Fold(events, at(25, 0), at(26, 0)).Shared); n != 0 {
		t.Errorf("%d in the period after it, want 0", n)
	}
	if n := len(Fold(events[:1], at(25, 0), at(25, 0).Add(time.Hour)).Shared); n != 1 {
		t.Errorf("%d while it is open, want 1", n)
	}
}

// A shared failure the operator agent's step ended stands apart from what
// code repaired and from what needed a person, in the day and in the total.
func TestAFailureTheOperatorAgentEndedIsCountedApart(t *testing.T) {
	p := Fold([]Event{opened(24, 9), sharedEnd(24, 12, SharedByOperator)}, at(24, 0), at(24, 23))
	if got, want := p.Days[0].Line("incidents today"), "incidents today: 1 ended by the operator agent"; got != want {
		t.Errorf("the day %q, want %q", got, want)
	}
	sum := Sum(p)
	if want := (Total{ByOperator: 1}); sum != want {
		t.Errorf("the total %+v, want %+v", sum, want)
	}
	if got, want := sum.Line(), "0 incidents stayed broken after a repair; 0 repaired by code; 1 ended by the operator agent"; got != want {
		t.Errorf("the total %q, want %q", got, want)
	}
}

// A slot the operator agent's step repaired is no repair by code: the shared
// failure's end counts it, once.
func TestARepairTheOperatorAgentAskedForIsNotCodes(t *testing.T) {
	mine, agents := ev(at(24, 9), "slot:review1", "slot.auto_repaired", "x"), ev(at(24, 10), "slot:review2", "slot.auto_repaired", "x")
	agents.Data = json.RawMessage(`{"by":"operator_agent"}`)
	if sum := Sum(Fold([]Event{opened(24, 8), agents, sharedEnd(24, 11, SharedByOperator)}, at(24, 0), at(24, 23))); sum != (Total{ByOperator: 1}) {
		t.Errorf("%+v, want the end alone", sum)
	}
	if sum := Sum(Fold([]Event{mine, agents}, at(24, 0), at(24, 23))); sum != (Total{Repaired: 1}) {
		t.Errorf("%+v, want the daemon's own repair alone", sum)
	}
}
