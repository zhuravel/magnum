package incidents

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func evData(t time.Time, subject, kind, msg, data string) Event {
	e := ev(t, subject, kind, msg)
	e.Level, e.Data = "info", []byte(data)
	return e
}

func raised(d, h int, lead string) Event { return ev(at(d, h), pr12, "pr.needs_attention", lead+": x") }
func forced(d, h int) Event {
	return ev(at(d, h), pr12, "pr.forced", "magnum review: needs_attention → rereview_pending (forced)")
}
func pushed(d, h int) Event { return ev(at(d, h), pr12, "pr.head_changed", "new head abcdef0") }
func posted(d, h int) Event {
	return evData(at(d, h), pr12, "engine.round_result", "x", `{"outcome":"posted"}`)
}

// ends are a day's incidents that needed a person, as "cause end command".
func ends(d Day) []string {
	out := []string{}
	for _, i := range d.Incidents {
		if i.Class == NeedsPerson {
			out = append(out, strings.TrimSpace(i.Cause+" "+string(i.End)+" "+i.Command))
		}
	}
	return out
}

// How an incident ended is read from what came after its last raise, up to
// the event that shows it is over; a step alone is no end.
func TestHowAnIncidentEnded(t *testing.T) {
	other := func(h int, kind, msg string) Event { return ev(at(24, h), pr12, kind, msg) }
	raise := raised(24, 8, "failed")
	for name, c := range map[string]struct {
		events []Event
		want   string
	}{
		"nothing followed":                {nil, "failed open"},
		"a command with no result yet":    {[]Event{forced(24, 9)}, "failed open"},
		"a command":                       {[]Event{forced(24, 9), posted(24, 10)}, "failed command review"},
		"a push":                          {[]Event{pushed(24, 9), posted(24, 10)}, "failed push"},
		"a push before a command":         {[]Event{pushed(24, 9), forced(24, 10), posted(24, 11)}, "failed command review"},
		"a command before a push":         {[]Event{forced(24, 9), pushed(24, 10), posted(24, 11)}, "failed command review"},
		"no step":                         {[]Event{posted(24, 10)}, "failed code"},
		"a new build":                     {[]Event{other(9, "pr.retried_after_restart", "x"), posted(24, 10)}, "failed build"},
		"a request on GitHub":             {[]Event{other(9, "pr.review_requested", "x"), posted(24, 10)}, "failed github"},
		"the PR closed":                   {[]Event{forced(24, 9), other(10, "pr.closed", "merged on GitHub")}, "failed closed"},
		"reviews switched off":            {[]Event{other(9, "pr.ignored", "x")}, "failed command ignore"},
		"the fix loop's review":           {[]Event{other(9, "pr.forced", "magnum fix: needs_attention → queued (forced)"), posted(24, 10)}, "failed code"},
		"the factory's review":            {[]Event{other(9, "pr.forced", "the factory's fix: needs_attention → queued (forced)"), posted(24, 10)}, "failed code"},
		"a review the factory may ask":    {[]Event{other(9, "pr.forced", "magnum review: reviewed → rereview_pending (forced)"), posted(24, 10)}, "failed not_known"},
		"an abort anybody may have asked": {[]Event{other(9, "pr.aborted", "aborted example/app#12")}, "failed not_known"},
		"sessions anybody restarted":      {[]Event{other(9, "agent.restarted", "x"), posted(24, 10)}, "failed not_known"},
		"a round that failed again":       {[]Event{forced(24, 9), evData(at(24, 10), pr12, "engine.round_result", "x", `{"outcome":"error"}`)}, "failed open"},
		"a push after a command failed":   {[]Event{forced(24, 9), raised(24, 10, "failed"), pushed(24, 11), posted(24, 12)}, "failed push"},
		"nothing after a command failed":  {[]Event{forced(24, 9), raised(24, 10, "failed"), posted(24, 12)}, "failed command review"},
		"another PR's command":            {[]Event{ev(at(24, 9), "pr:example/app#13", "pr.forced", "magnum review: x → y (forced)"), posted(24, 10)}, "failed code"},
	} {
		if got := ends(day(t, 24, append([]Event{raise}, c.events...)...)); !slices.Equal(got, []string{c.want}) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A thing that works and breaks again is a new incident with an end of its
// own; one raised on two days without that is one, whose days end alike.
func TestAnEndBelongsToItsOwnRaise(t *testing.T) {
	days := Days([]Event{raised(24, 9, "failed"), forced(24, 10), posted(24, 11), raised(25, 9, "failed")}, at(24, 0), at(25, 23))
	if a, b := ends(days[0]), ends(days[1]); a[0] != "failed command review" || b[0] != "failed open" {
		t.Fatalf("ends %q and %q", a, b)
	}
	days = Days([]Event{raised(24, 9, "failed"), raised(25, 9, "failed"), pushed(25, 10), posted(25, 11)}, at(24, 0), at(25, 23))
	if a, b := ends(days[0]), ends(days[1]); a[0] != "failed push" || b[0] != "failed push" {
		t.Fatalf("ends %q and %q", a, b)
	}
}

// An agent that stayed busy for three hours: two pushes and two forced
// reviews did not free the PR, a person ended the process by hand, which no
// event records, and then the agent read idle. That is one incident a person
// ended, and no repair by code, on that day or the next.
func TestAnAgentAPersonFreedIsNoRepairByCode(t *testing.T) {
	m := func(d, h, minute int, kind, msg string) Event {
		return ev(at(d, h).Add(time.Duration(minute)*time.Minute), pr12, kind, msg)
	}
	const busy = "agent_busy: claude-simplify of round 5 still works 51m after the round ended"
	before := []Event{
		m(24, 18, 50, "pr.busy_stale", "x"), m(24, 18, 50, "pr.needs_attention", busy),
		m(24, 18, 57, "pr.head_changed", "new head abcdef0"), m(24, 18, 57, "pr.queued", "x"), m(24, 18, 57, "pr.needs_attention", busy),
		m(24, 19, 22, "pr.head_changed", "new head abcdef1"), m(24, 19, 22, "pr.queued", "x"), m(24, 19, 22, "pr.needs_attention", busy),
		m(24, 19, 27, "pr.forced", "magnum review: needs_attention → rereview_pending (forced)"),
		m(24, 19, 40, "pr.forced", "magnum review: rereview_pending → rereview_pending (forced)"),
	}
	after := func(d, h int) []Event {
		return []Event{
			m(d, h, 4, "pr.session_parked", "x"), m(d, h, 4, "agent.restarted", "x"),
			m(d, h, 4, "pr.park_stuck", "x"),
			m(d, h, 4, "pr.busy_stale_ended", "claude-simplify of round 5: it is idle 4h after it ended"),
			m(d, h, 5, "engine.round_start", "x"),
		}
	}
	d := day(t, 24, append(slices.Clone(before), after(24, 22)...)...)
	wantClasses(t, d, "example/app#12 agent_busy needs_person")
	if got := ends(d); got[0] != "agent_busy command review" {
		t.Fatalf("end %q", got)
	}
	days := Days(append(slices.Clone(before), after(25, 1)...), at(24, 0), at(25, 23))
	wantClasses(t, days[0], "example/app#12 agent_busy needs_person")
	wantClasses(t, days[1])

	// Once it is over, code gets its credit again.
	days = Days(append(append(slices.Clone(before), after(24, 22)...), m(25, 9, 0, "pr.park_stuck", "x")), at(24, 0), at(25, 23))
	wantClasses(t, days[1], "example/app#12 park repaired")
}

// A slot's release that you asked for ended it by your command; the daemon's
// own by code; a repair or removal you asked for is a command of its own.
func TestHowASlotsIncidentEnded(t *testing.T) {
	up := ev(at(24, 9), "slot:review1", "slot.release_given_up", "x")
	for _, c := range []struct{ kind, msg, want string }{
		{"cleanup.release", "release slot:review1 (requested, holds example/app#12): ok", "release command release"},
		{"cleanup.release", "release example/app#12 (merged 14m ago): ok", "release code"},
		{"cleanup.remove_slot", "remove_slot slot:review1 (requested): ok", "release command remove_slot"},
		{"slot.repaired", "review1 repaired (request)", "release command repair_slot"},
	} {
		if got := ends(day(t, 24, up, evData(at(24, 10), "slot:review1", c.kind, c.msg, ""))); got[0] != c.want {
			t.Errorf("%s: %q, want %q", c.msg, got, c.want)
		}
	}
	failed := ev(at(24, 10), "slot:review1", "cleanup.release", "release slot:review1 (requested) failed: x")
	failed.Level = "error"
	if got := ends(day(t, 24, up, failed)); got[0] != "release open" {
		t.Errorf("a release that failed: %q", got)
	}
	// The release of a PR's slot is a command for the PR too.
	rel := evData(at(24, 9), "slot:review1", "cleanup.release", "release example/app#12 (requested (PR open)): ok", `{"subject":"example/app#12"}`)
	if got := ends(day(t, 24, raised(24, 8, "failed"), rel, posted(24, 10))); got[0] != "failed command release" {
		t.Errorf("a PR whose slot was released: %q", got)
	}
}

func TestAHeldAgentCLIsEnd(t *testing.T) {
	held := ev(at(24, 1), "tool:codex", "kind.held", "x")
	for data, want := range map[string]string{`{"by":"request"}`: "launches command resume", `{"by":"probe"}`: "launches code", `{}`: "launches not_known"} {
		if got := ends(day(t, 24, held, evData(at(24, 12), "tool:codex", "kind.hold_lifted", "x", data))); got[0] != want {
			t.Errorf("%s: %q, want %q", data, got, want)
		}
	}
}

// Whose cause it was comes from the raise's recorded stage and magnum's own
// fixed words before a command's output, never from that output.
func TestWhoseCauseAnIncidentWas(t *testing.T) {
	const tries = "failed: 3 attempts on abcdef0: "
	for _, c := range []struct {
		msg, stage string
		want       Origin
	}{
		{tries + "checkout in review1: deps review1: bundle install: mise -C x exited 1: y", "dependencies", OriginRepository},
		{tries + `per-PR worktree: post-create hook "setup": x exited 1: y`, "worktree", OriginRepository},
		{tries + "quit claude-review before the checkout moves: agents: quit session 1: x", "agents", OriginMagnum},
		{tries + "claude-review has not quit for 50m1s, so the checkout cannot move: x", "checkout", OriginMagnum},
		{tries + "error: pipeline: judge prompt refused, also after a restart of the judge: x", "checkout", OriginMagnum},
		{tries + "error: the judge reported an error: bundle install fails", "dependencies", OriginNotKnown},
		{tries + "checkout in review1: git exited 1: x, so the checkout cannot move: y", "checkout", OriginNotKnown},
		{tries + "checkout in review1: git\nerror: pipeline: judge x", "checkout", OriginNotKnown},
		{tries + "x", "", OriginNotKnown},
		{"agent_busy: x", "agents", OriginMagnum},
		{"overloaded: x", "review", OriginMagnum},
	} {
		d := day(t, 24, evData(at(24, 9), pr12, "pr.needs_attention", c.msg, `{"stage":"`+c.stage+`","cause":"bundle install hook \"x\""}`))
		if got := d.Incidents[0].Origin; got != c.want {
			t.Errorf("%s (stage %q): %s, want %s", c.msg, c.stage, got, c.want)
		}
	}
	given := func(state string) Origin {
		return day(t, 24, evData(at(24, 9), "slot:review1", "slot.release_given_up", "x", `{"state":"`+state+`"}`)).Incidents[0].Origin
	}
	if a, b := given("releasing"), given("dirty_schema"); a != OriginMagnum || b != OriginNotKnown {
		t.Errorf("a release: %s, a schema reload: %s", a, b)
	}
}

// Every cause that can need a person has a row that says whose it is, and
// every stage of a failure that attention can record for a failed round one
// of its own.
func TestEveryCauseSaysWhoseItIs(t *testing.T) {
	missing := map[string]bool{}
	for _, r := range Rows {
		missing[r.Cause] = r.Class == NeedsPerson || missing[r.Cause]
	}
	for _, r := range Rules {
		missing[r.Cause] = r.Class == NeedsPerson || missing[r.Cause]
	}
	src, err := os.ReadFile("../attention/attention.go")
	if err != nil {
		t.Fatal(err)
	}
	stages := regexp.MustCompile(`(?m)^\tStage\w+ += "(\w+)"`).FindAllStringSubmatch(string(src), -1)
	if len(stages) < 5 {
		t.Fatalf("read only %d stages", len(stages))
	}
	for _, s := range stages {
		// stageOf gives these to the other kinds of attention alone.
		if !slices.Contains([]string{"judge", "identity", "review", "fix"}, s[1]) {
			missing["failed/"+s[1]] = true
		}
	}
	for _, o := range Origins {
		if o.Why == "" || !slices.Contains([]Origin{OriginRepository, OriginMagnum, OriginNotKnown}, o.Is) {
			t.Errorf("origin %+v lacks its reason or a known answer", o)
		}
		delete(missing, o.Cause)
		if o.Data.Name == "stage" {
			delete(missing, o.Cause+"/"+o.Data.Value)
		}
	}
	maps.DeleteFunc(missing, func(k string, need bool) bool { return !need || k == "failed" })
	if len(missing) > 0 {
		t.Errorf("no origin for %q", slices.Sorted(maps.Keys(missing)))
	}
}

// Every step says why, a command its words, and only a command is on the
// list of steps an agent may take alone: exactly these.
func TestTheStepsAnAgentMayTakeAlone(t *testing.T) {
	agent := map[string]bool{}
	for _, s := range Steps {
		if s.Kind == "" || s.Why == "" || (s.By == EndCommand) != (s.Command != "" && s.Words != "") || s.Agent && s.By != EndCommand {
			t.Errorf("step %+v is not whole", s)
		}
		if was, ok := agent[s.Command]; ok && s.Command != "" && was != s.Agent {
			t.Errorf("command %s is on the list and off it", s.Command)
		}
		agent[s.Command] = s.Agent
	}
	maps.DeleteFunc(agent, func(_ string, on bool) bool { return !on })
	if got := slices.Sorted(maps.Keys(agent)); !slices.Equal(got, []string{"release", "review"}) {
		t.Errorf("an agent may take %q alone", got)
	}
}

// The total says how the incidents ended, and the operator question counts
// each different one that a person ended with a step an agent may take, and
// names those whose cause nobody recorded.
func TestTheOperatorQuestion(t *testing.T) {
	on := func(n string, e Event) Event {
		e.Subject = "pr:example/app#" + n
		return e
	}
	failed := func(n, stage string, d int) Event {
		return on(n, evData(at(d, 8), "", "pr.needs_attention", "failed: x", `{"stage":"`+stage+`"}`))
	}
	fixedBy := func(n string, d int, step Event) []Event { return []Event{on(n, step), on(n, posted(d, 12))} }
	var in []Event
	in = append(in, failed("1", "agents", 24))
	in = append(in, fixedBy("1", 24, forced(24, 9))...) // counts, once, though it broke twice
	in = append(in, failed("2", "dependencies", 24))
	in = append(in, fixedBy("2", 24, forced(24, 9))...) // the repository's
	in = append(in, failed("3", "checkout", 24))
	in = append(in, fixedBy("3", 24, forced(24, 9))...) // not known
	in = append(in, failed("4", "agents", 24))
	in = append(in, fixedBy("4", 24, pushed(24, 9))...) // no command
	in = append(in, failed("5", "agents", 24), on("5", ev(at(24, 9), "", "pr.ignored", "x")), failed("1", "agents", 25))
	in = append(in, fixedBy("1", 25, forced(25, 9))...)
	in = append(in, evData(at(25, 13), "slot:review1", "slot.release_given_up", "x", `{"state":"releasing"}`),
		evData(at(25, 14), "slot:review1", "cleanup.release", "release slot:review1 (requested): ok", ""),
		failed("6", "agents", 25), ev(at(25, 9), "slot:review2", "slot.auto_repaired", "x"))
	slices.SortStableFunc(in, func(a, b Event) int { return a.At.Compare(b.At) })
	days := Days(in, at(24, 0), at(25, 23))

	total := Sum(days)
	if want := (Ends{Command: 6, Push: 1, Open: 1}); total.Ends != want {
		t.Errorf("ends %+v, want %+v", total.Ends, want)
	}
	if got, want := total.Line(), "8 incidents stayed broken after a repair (7 different things): 6 ended by your command, 1 by a new push, 1 still open; 1 repaired by code"; got != want {
		t.Errorf("total %q\nwant  %q", got, want)
	}
	q := Operator(days)
	if q.Count != 2 || len(q.Incidents) != 2 || len(q.LeftOut.Repository) != 1 || len(q.LeftOut.NotKnown) != 1 || len(q.LeftOut.OtherStep) != 1 {
		t.Errorf("operator question %+v", q)
	}
	if got, want := q.Line(), "for the operator question: 2 different incidents a person ended with a step an agent could take: "+
		"example/app#1 (review started again), slot review1 (released); left out: 1 with the cause in the repository, "+
		"1 with the cause not known: example/app#3 (review started again), 1 ended with a step that is a person's alone"; got != want {
		t.Errorf("line %q\nwant %q", got, want)
	}
	if got, want := Operator(nil).Line(), "for the operator question: 0 different incidents a person ended with a step an agent could take"; got != want {
		t.Errorf("line %q\nwant %q", got, want)
	}
	if got, want := (Total{Repaired: 5}).Line(), "0 incidents stayed broken after a repair; 5 repaired by code"; got != want {
		t.Errorf("total %q\nwant  %q", got, want)
	}
	if got, want := (Total{NeedsPerson: 1, Things: 1, Ends: Ends{Push: 1}}).Line(), "1 incident stayed broken after a repair (1 thing): 1 ended by a new push; 0 repaired by code"; got != want {
		t.Errorf("total %q\nwant  %q", got, want)
	}
}

// The day's line names the end once it is known.
func TestTheDailyLineNamesTheEnd(t *testing.T) {
	if got, want := day(t, 24, raised(24, 8, "agent_busy"), forced(24, 9), ev(at(24, 10), pr12, "engine.round_start", "x")).Line("incidents today"),
		"incidents today: 1 stayed broken and needed you: example/app#12 (an agent that did not stop; ended by your command: review started again)"; got != want {
		t.Errorf("line %q\nwant %q", got, want)
	}
}

// A thing that broke twice, once from a cause nobody recorded and once from
// magnum's, counts once, for the end an agent could have made.
func TestTheOperatorQuestionCountsAThingAtItsBest(t *testing.T) {
	failed := func(d int, stage string) Event {
		return evData(at(d, 8), pr12, "pr.needs_attention", "failed: x", `{"stage":"`+stage+`"}`)
	}
	for _, stages := range [][2]string{{"checkout", "agents"}, {"agents", "checkout"}} {
		q := Operator(Days([]Event{failed(24, stages[0]), forced(24, 9), posted(24, 10), failed(25, stages[1]), forced(25, 9), posted(25, 10)}, at(24, 0), at(25, 23)))
		if q.Count != 1 || len(q.LeftOut.NotKnown) != 0 {
			t.Errorf("stages %v: %+v", stages, q)
		}
	}
}
