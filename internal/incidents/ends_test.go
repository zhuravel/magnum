package incidents

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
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
	by := func(h int, kind, who string) Event {
		return evData(at(24, h), pr12, kind, "magnum review: reviewed → rereview_pending (forced)", `{"by":"`+who+`"}`)
	}
	raise := raised(24, 8, "failed")
	for name, c := range map[string]struct {
		events []Event
		want   string
	}{
		"nothing followed":                {nil, "failed open"},
		"a command with no result yet":    {[]Event{forced(24, 9)}, "failed open review"},
		"a command":                       {[]Event{forced(24, 9), posted(24, 10)}, "failed command review"},
		"a push":                          {[]Event{pushed(24, 9), posted(24, 10)}, "failed push"},
		"a push before a command":         {[]Event{pushed(24, 9), forced(24, 10), posted(24, 11)}, "failed not_known review"},
		"a command before a push":         {[]Event{forced(24, 9), pushed(24, 10), posted(24, 11)}, "failed not_known review"},
		"no step":                         {[]Event{posted(24, 10)}, "failed code"},
		"a new build":                     {[]Event{other(9, "pr.retried_after_restart", "x"), posted(24, 10)}, "failed build"},
		"a request on GitHub":             {[]Event{other(9, "pr.review_requested", "x; the next round skips the timing rules"), posted(24, 10)}, "failed github"},
		"the PR closed":                   {[]Event{forced(24, 9), other(10, "pr.closed", "merged on GitHub")}, "failed closed review"},
		"reviews switched off":            {[]Event{other(9, "pr.ignored", "x")}, "failed command ignore"},
		"the fix loop's review":           {[]Event{other(9, "pr.forced", "magnum fix: needs_attention → queued (forced)"), posted(24, 10)}, "failed code"},
		"the factory's review":            {[]Event{other(9, "pr.forced", "the factory's fix: needs_attention → queued (forced)"), posted(24, 10)}, "failed code"},
		"a review the factory may ask":    {[]Event{other(9, "pr.forced", "magnum review: reviewed → rereview_pending (forced)"), posted(24, 10)}, "failed not_known review"},
		"an abort anybody may have asked": {[]Event{other(9, "pr.aborted", "x"), posted(24, 10)}, "failed not_known abort"},
		"sessions a new login restarted":  {[]Event{other(9, "agent.restarted", "parked claude-review (the Claude login changed): x"), posted(24, 10)}, "failed code"},
		"sessions you restarted":          {[]Event{other(9, "agent.restarted", "parked claude-review (magnum restart-sessions): x"), posted(24, 10)}, "failed command restart"},
		"an abort alone":                  {[]Event{by(9, "pr.aborted", "person")}, "failed open abort"},
		"an abort, then a review":         {[]Event{by(9, "pr.aborted", "person"), by(10, "pr.forced", "person"), posted(24, 11)}, "failed command review"},
		"an old abort, then a review":     {[]Event{other(9, "pr.aborted", "x"), other(10, "pr.forced", "magnum review: reviewed → rereview_pending (forced)"), posted(24, 11)}, "failed not_known review"},
		"the factory's abort":             {[]Event{by(9, "pr.aborted", "factory"), posted(24, 11)}, "failed code"},
		"a review the factory asked":      {[]Event{by(9, "pr.forced", "factory"), posted(24, 11)}, "failed code"},
		"a look at the panes":             {[]Event{forced(24, 9), other(10, "pr.opened", "x"), posted(24, 11)}, "failed command review"},
		"a look, then the PR closed":      {[]Event{other(9, "pr.opened", "x"), other(10, "pr.closed", "merged on GitHub")}, "failed closed"},
		"a look, and nothing yet":         {[]Event{other(9, "pr.opened", "x")}, "failed open"},
		"a look, then a push":             {[]Event{other(9, "pr.opened", "x"), pushed(24, 10), posted(24, 11)}, "failed push"},
		"a look alone":                    {[]Event{other(9, "pr.opened", "x"), posted(24, 11)}, "failed not_known open"},
		"a request that starts no round":  {[]Event{other(9, "pr.review_requested", "x; manual repository: no round starts by itself"), posted(24, 11)}, "failed code"},
		"a round that failed again":       {[]Event{forced(24, 9), evData(at(24, 10), pr12, "engine.round_result", "x", `{"outcome":"error"}`)}, "failed open review"},
		"a push after a command failed":   {[]Event{forced(24, 9), raised(24, 10, "failed"), pushed(24, 11), posted(24, 12)}, "failed push"},
		"nothing after a command failed":  {[]Event{forced(24, 9), raised(24, 10, "failed"), posted(24, 12)}, "failed not_known review"},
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
// event records, and then the agent read idle. That is one incident to judge by
// hand, and no repair by code, on that day or the next.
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
	if got := ends(d); got[0] != "agent_busy not_known review" {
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
		{"cleanup.release", "release example/app#12 (merged 14m ago): ok", "release not_known release"},
		{"slot.evicted", "review1 released for another PR", "release code"},
		{"slot.schema_unchanged", "schema unchanged", "release code"},
		{"cleanup.remove_slot", "remove_slot slot:review1 (requested): ok", "release command remove_slot"},
		{"slot.repaired", "review1 repaired (request)", "release command repair_slot"},
	} {
		if got := ends(day(t, 24, up, evData(at(24, 10), "slot:review1", c.kind, c.msg, ""))); got[0] != c.want {
			t.Errorf("%s: %q, want %q", c.msg, got, c.want)
		}
	}
	for who, want := range map[string]string{"person": "release command release", "daemon": "release code"} {
		if got := ends(day(t, 24, up, evData(at(24, 10), "slot:review1", "cleanup.release", "release example/app#12 (merged 14m ago): ok", `{"by":"`+who+`"}`))); got[0] != want {
			t.Errorf("a closed PR's release by the %s: %q, want %q", who, got, want)
		}
	}
	if got := ends(day(t, 24, up, ev(at(24, 10), "slot:review1", "slot.repair_failed", "x"), evData(at(24, 11), "slot:review1", "slot.evicted", "x", ""))); got[0] != "release not_known repair_slot" {
		t.Errorf("a repair that failed: %q", got)
	}
	failed := ev(at(24, 10), "slot:review1", "cleanup.release", "release slot:review1 (requested) failed: x")
	failed.Level = "error"
	if got := ends(day(t, 24, up, failed)); got[0] != "release open" {
		t.Errorf("a release that failed: %q", got)
	}
	// The release of a PR's slot is a command for the PR too, with a pool slot,
	// by the slot's name, or with a worktree of its own.
	for _, c := range []struct{ kind, data string }{
		{"cleanup.release", `{"subject":"example/app#12"}`},
		{"cleanup.release", `{"subject":"slot:review1","why":"requested, holds example/app#12"}`},
		{"cleanup.remove_worktree", `{"subject":"example/app#12"}`},
	} {
		rel := evData(at(24, 9), "slot:review1", c.kind, "x (requested (PR open)): ok", c.data)
		if got := ends(day(t, 24, raised(24, 8, "agent_busy"), rel, ev(at(24, 10), pr12, "pr.busy_stale_ended", "x"))); got[0] != "agent_busy command release" {
			t.Errorf("a PR released by %+v: %q", c, got)
		}
	}
}

func TestAHeldAgentCLIsEnd(t *testing.T) {
	held := ev(at(24, 1), "tool:codex", "kind.held", "x")
	for data, want := range map[string]string{`{"by":"request"}`: "launches command resume", `{"by":"probe"}`: "launches code", `{}`: "launches not_known resume"} {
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
		{tries + "start codex-judge: agents: start x: timeout; the pane's folder /v is on /v, and macOS may hold x from reading it", "agents", OriginPermission},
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
	for msg, want := range map[string]Origin{
		"failed in 3 resumptions in a row: slots: deps review1: make assets: mise exited 1: x": OriginRepository,
		"failed in 3 resumptions in a row: slots: release review1: x":                          OriginNotKnown,
	} {
		if got := day(t, 24, ev(at(24, 9), "slot:review1", "slot.release_given_up", msg)).Incidents[0].Origin; got != want {
			t.Errorf("%s: %s, want %s", msg, got, want)
		}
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
		if o.Why == "" || !slices.Contains([]Origin{OriginRepository, OriginMagnum, OriginPermission, OriginNotKnown}, o.Is) {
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
		if s.Kind == "" || s.Why == "" || (s.By == EndCommand || s.By == EndNotKnown) != (s.Command != "" && s.Words != "") || s.Agent && s.By != EndCommand {
			t.Errorf("step %+v is not whole", s)
		}
		agent[s.Command] = agent[s.Command] || s.Agent
	}
	maps.DeleteFunc(agent, func(_ string, on bool) bool { return !on })
	if got := slices.Sorted(maps.Keys(agent)); !slices.Equal(got, []string{"abort", "release", "restart", "review"}) {
		t.Errorf("an agent may take %q alone", got)
	}
}

// Two incidents of one PR and cause on one day are two, each with its end,
// and the line names the PR once.
func TestAThingThatBrokeTwiceInADayIsTwoIncidents(t *testing.T) {
	p := Fold([]Event{raised(24, 8, "agent_busy"), evData(at(24, 9), pr12, "pr.aborted", "x", `{"by":"person"}`), ev(at(24, 10), pr12, "engine.round_start", "x"),
		raised(24, 14, "agent_busy"), pushed(24, 15), ev(at(24, 16), pr12, "engine.round_start", "x")}, at(24, 0), at(24, 23))
	if got := ends(p.Days[0]); !slices.Equal(got, []string{"agent_busy command abort", "agent_busy push"}) {
		t.Fatalf("ends %q", got)
	}
	if got, want := p.Days[0].Line("incidents today"), "incidents today: 2 stayed broken and needed you: "+
		"example/app#12 (an agent that did not stop, 2 times; ended by your command: review stopped and by a new push)"; got != want {
		t.Errorf("line %q\nwant %q", got, want)
	}
	if q := Operator(p); q.Clear.Count != 1 {
		t.Errorf("operator question %+v", q)
	}
	if total := Sum(p); total.Ends != (Ends{Command: 1, Push: 1}) || total.Things != 1 {
		t.Errorf("total %+v", total)
	}
}

// An incident belongs to the period when it was raised or ended in it, once.
func TestAnIncidentThatBeganBeforeThePeriodAndEndedInIt(t *testing.T) {
	events := []Event{raised(10, 9, "agent_busy"), evData(at(24, 9), pr12, "pr.aborted", "x", `{"by":"person"}`), ev(at(24, 10), pr12, "engine.round_start", "x")}
	p := Fold(events, at(24, 0), at(25, 0))
	if len(p.Before) != 1 || !p.Before[0].Raised.Equal(at(10, 9)) || len(p.Days[0].Incidents) != 0 || Sum(p).NeedsPerson != 1 || Operator(p).Clear.Count != 1 {
		t.Fatalf("period %+v", p)
	}
	for name, p := range map[string]Period{"ended before": Fold(events, at(25, 0), at(26, 0)), "still open": Fold(events[:1], at(24, 0), at(25, 0))} {
		if len(p.Before) != 0 || len(p.NeedsPerson) != 0 {
			t.Errorf("%s: %+v", name, p)
		}
	}
	if p := Fold(events, at(10, 0), at(24, 23)); len(p.Before) != 0 || len(p.NeedsPerson) != 1 {
		t.Errorf("raised in the period: %+v", p)
	}
}

// The answer names every incident a person ended or may have ended, in the
// list it belongs to; those of one cause raised within ten minutes are one
// moment.
func TestTheOperatorQuestion(t *testing.T) {
	one := func(n, minutes int, msg, stage string, steps ...Event) []Event {
		subject := "pr:example/app#" + string(rune('0'+n))
		out := []Event{evData(at(24, 8).Add(time.Duration(minutes)*time.Minute), "", "pr.needs_attention", "failed: "+msg, `{"stage":"`+stage+`"}`)}
		out = append(out, steps...)
		out = append(out, posted(24, 12))
		for i := range out {
			out[i].Subject = subject
		}
		return out
	}
	ignored := ev(at(24, 9), "", "pr.ignored", "x")
	in := slices.Concat(
		one(1, 0, "x", "agents", forced(24, 9)),
		one(2, 5, "x", "agents", forced(24, 9)),
		one(3, 30, "x", "agents", forced(24, 9)),
		one(4, 0, "x", "agents", pushed(24, 9)),
		one(5, 0, "x", "agents", pushed(24, 9), forced(24, 10)),
		one(6, 1, "x", "checkout", forced(24, 9)),
		one(7, 30, "start x: agents: x is on /v, and macOS may hold x", "agents", forced(24, 9)),
		one(8, 0, "x", "dependencies", forced(24, 9)),
		one(9, 0, "x", "agents", ignored),
	)
	slices.SortStableFunc(in, func(a, b Event) int { return a.At.Compare(b.At) })
	p := Fold(in, at(24, 0), at(24, 23))
	const words = " (review started again"
	want := []string{
		"ended by a step an agent could take: example/app#1 2026-12-24 08:00" + words + "), example/app#2 2026-12-24 08:05" + words + "), example/app#3 2026-12-24 08:30" + words + ")",
		"to judge by hand: example/app#5 2026-12-24 08:00" + words + "; not known: whether the step ended it), example/app#6 2026-12-24 08:01" + words +
			"; not known: whose cause it was), example/app#7 2026-12-24 08:30" + words + "; not known: whether a macOS permission you gave ended it)",
		"left out, the cause is in the repository: example/app#8 2026-12-24 08:00" + words + ")",
		"left out, a step only a person may take: example/app#9 2026-12-24 08:00 (reviews of the PR switched off)",
		"for the operator question: 3 incidents in 2 moments that a person ended with a step an agent could take; 3 incidents in 2 moments to judge by hand (look at each before you count); 2 left out; 1 that no magnum command of yours ended; 9 in all, each counted once",
	}
	if got := Operator(p).Lines(); !slices.Equal(got, want) {
		t.Errorf("lines\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got, want := Sum(p).Line(), "9 incidents stayed broken after a repair (9 different things): 7 ended by your command, 1 by a new push, 1 ended, how is not known; 0 repaired by code"; got != want {
		t.Errorf("total %q\nwant  %q", got, want)
	}
	if got, want := Operator(Period{}).Lines(), []string{"for the operator question: 0 incidents in 0 moments that a person ended with a step an agent could take; 0 incidents in 0 moments to judge by hand; 0 left out; 0 that no magnum command of yours ended; 0 in all, each counted once"}; !slices.Equal(got, want) {
		t.Errorf("lines %q\nwant %q", got, want)
	}
	if got, want := (Total{NeedsPerson: 1, Things: 1, Ends: Ends{Push: 1}}).Line(), "1 incident stayed broken after a repair (1 thing): 1 ended by a new push; 0 repaired by code"; got != want {
		t.Errorf("total %q\nwant  %q", got, want)
	}
}

// The day's line names the end once it is known.
func TestTheDailyLineNamesTheEnd(t *testing.T) {
	if got, want := day(t, 24, raised(24, 8, "agent_busy"), evData(at(24, 9), pr12, "pr.aborted", "x", `{"by":"person"}`), ev(at(24, 10), pr12, "engine.round_start", "x")).Line("incidents today"),
		"incidents today: 1 stayed broken and needed you: example/app#12 (an agent that did not stop; ended by your command: review stopped)"; got != want {
		t.Errorf("line %q\nwant %q", got, want)
	}
}

// An abort ends nothing by itself; the review after it names both steps.
func TestAReviewAfterAnAbortSaysBoth(t *testing.T) {
	stop := evData(at(24, 9), pr12, "pr.aborted", "x", `{"by":"person"}`)
	for want, events := range map[string][]Event{
		"review started again":             {raised(24, 8, "failed"), forced(24, 10), posted(24, 11)},
		"review stopped and started again": {raised(24, 8, "failed"), stop, forced(24, 10), posted(24, 11)},
	} {
		if got := day(t, 24, events...).Incidents[0].Ended; got != want {
			t.Errorf("ended by %q, want %q", got, want)
		}
	}
}

// lost is the plain agent.lost: a pane or agent that went away outside magnum.
func lost(d, h int) Event {
	return ev(at(d, h), pr12, "agent.lost", "claude-review session lost (pane or agent gone)")
}

// asked is a person's command of kind, as an event with `by` records it.
func asked(d, h int, kind, msg string) Event {
	return evData(at(d, h), pr12, kind, msg, `{"by":"person"}`)
}

const queuedAbort = "took back the queued review of example/app#12 before it started: PR reviewed"

// What the events cannot tell goes to the list to judge by hand, with the
// reason: an agent that went away outside magnum, a PR closed after a
// person's step, and a step nothing followed yet.
func TestADoubtfulEndIsJudgedByHand(t *testing.T) {
	stop, review := asked(24, 9, "pr.aborted", "aborted example/app#12"), forced(24, 10)
	closed := ev(at(24, 12), pr12, "pr.closed", "merged on GitHub")
	release := evData(at(24, 9), "slot:review1", "cleanup.release", "release x: ok", `{"by":"person","subject":"example/app#12"}`)
	idle := ev(at(24, 23), pr12, "pr.busy_stale_ended", "x")
	first := func(d, h int) Event {
		return evData(at(d, h), pr12, "pr.needs_attention", "failed: x", `{"stage":"agents"}`)
	}
	const gone, before, open = "an agent of the PR went away outside magnum, so the review may not be what helped", "whether the step ended it before the PR closed", "whether the step ended it: nothing shows yet that it works again"
	for name, c := range map[string]struct {
		cause  string
		events []Event
		why    string // "" for the clear list
	}{
		"the agent gone during the review":   {"failed", []Event{review, ev(at(24, 10), pr12, "engine.round_start", "x"), lost(24, 11), posted(24, 12)}, gone},
		"the agent gone after the review":    {"failed", []Event{review, lost(24, 11), posted(24, 12)}, gone},
		"the agent gone before the review":   {"failed", []Event{lost(24, 9), review, posted(24, 12)}, gone},
		"gone, and a queued review taken":    {"failed", []Event{asked(24, 9, "pr.aborted", queuedAbort), review, lost(24, 11), posted(24, 12)}, gone},
		"gone after an abort":                {"failed", []Event{stop, review, lost(24, 11), posted(24, 12)}, ""},
		"gone after a release":               {"failed", []Event{release, review, lost(24, 11), posted(24, 12)}, ""},
		"gone after a restart":               {"failed", []Event{ev(at(24, 9), pr12, "agent.restarted", "x (magnum restart-sessions)"), review, lost(24, 11), posted(24, 12)}, ""},
		"gone before the last raise":         {"failed", []Event{lost(24, 9), first(24, 9), review, posted(24, 12)}, ""},
		"a session that resumes by itself":   {"failed", []Event{review, ev(at(24, 11), pr12, "agent.lost", "claude-review session lost: x; it resumes its conversation"), posted(24, 12)}, ""},
		"closed after a review":              {"failed", []Event{review, closed}, before},
		"closed after a release":             {"agent_busy", []Event{release, closed}, before},
		"closed after an old abort":          {"failed", []Event{ev(at(24, 9), pr12, "pr.aborted", "x"), closed}, before},
		"open after a release":               {"failed", []Event{release}, open},
		"open after an abort":                {"failed", []Event{stop}, open},
		"open after a review that failed":    {"failed", []Event{review, first(24, 11)}, open},
		"a busy agent and a queued abort":    {"agent_busy", []Event{asked(24, 10, "pr.aborted", queuedAbort), idle}, "whether the step ended it"},
		"a busy agent and an abort that ran": {"agent_busy", []Event{asked(24, 10, "pr.aborted", "aborted example/app#12"), idle}, ""},
	} {
		up := evData(at(24, 8), pr12, "pr.needs_attention", c.cause+": x", `{"stage":"agents"}`)
		q := Operator(Fold(append([]Event{up}, c.events...), at(24, 0), at(24, 23)))
		in, other := q.Judge.Incidents, q.Clear.Incidents
		if c.why == "" {
			in, other = other, in
		}
		if len(in) != 1 || len(other) != 0 || in[0].Why != c.why || in[0].Ended == "" {
			t.Errorf("%s: clear %+v, judge %+v, want why %q", name, q.Clear.Incidents, q.Judge.Incidents, c.why)
		}
	}
}

// An open incident from before the period belongs to it when a person did
// something about it in the period.
func TestAnOpenIncidentBelongsToThePeriodOfItsStep(t *testing.T) {
	events := []Event{raised(10, 9, "failed"), asked(24, 9, "pr.aborted", "aborted example/app#12")}
	if p := Fold(events, at(24, 0), at(25, 0)); len(p.Before) != 1 || Operator(p).Judge.Count != 1 {
		t.Errorf("the step in the period: %+v", p)
	}
	if p := Fold(events, at(25, 0), at(26, 0)); len(p.NeedsPerson) != 0 {
		t.Errorf("the step before the period: %+v", p)
	}
}

// Every incident of a period that needed a person is in exactly one list,
// whatever followed its raise, and the last line's counts add up to all.
func TestEveryIncidentIsInOneList(t *testing.T) {
	data := func(kind, msg, data string) Event { return evData(at(24, 0), pr12, kind, msg, data) }
	follow := []Event{forced(24, 0), pushed(24, 0), lost(24, 0), posted(24, 0), raised(24, 0, "failed"), raised(24, 0, "agent_busy"),
		asked(24, 0, "pr.aborted", queuedAbort), asked(24, 0, "pr.aborted", "x"), data("pr.opened", "x", ""), data("pr.ignored", "x", ""),
		data("pr.closed", "x", ""), data("cleanup.release", "x (requested): ok", `{"subject":"example/app#12"}`), data("pr.busy_stale_ended", "x", "")}
	stages := []string{"agents", "dependencies", "checkout"}
	for n := range len(stages) * len(follow) * len(follow) * len(follow) {
		first := evData(at(23, 8), pr12, "pr.needs_attention", "failed: x", `{"stage":"`+stages[n%len(stages)]+`"}`)
		events, rest := []Event{first}, n/len(stages)
		for h := range 3 {
			e := follow[rest%len(follow)]
			e.At, rest = at(24, 9+h), rest/len(follow)
			events = append(events, e)
		}
		p := Fold(events, at(23, 0), at(24, 23))
		q, seen := Operator(p), map[string]int{}
		sizes := []int{len(q.Clear.Incidents), len(q.Judge.Incidents), len(q.LeftOut.Repository) + len(q.LeftOut.PersonOnly), len(q.NoCommand)}
		for _, i := range slices.Concat(q.Clear.Incidents, q.Judge.Incidents, q.LeftOut.Repository, q.LeftOut.PersonOnly, q.NoCommand) {
			seen[i.Cause+i.Raised.String()]++
		}
		for _, i := range p.NeedsPerson {
			if seen[i.Cause+i.Raised.String()] != 1 {
				t.Fatalf("%+v is in %d lists; events %+v", i, seen[i.Cause+i.Raised.String()], events)
			}
		}
		if sum := sizes[0] + sizes[1] + sizes[2] + sizes[3]; sum != len(p.NeedsPerson) {
			t.Fatalf("lists of %v for %d incidents; events %+v", sizes, len(p.NeedsPerson), events)
		}
		lines := q.Lines()
		var got [5]int
		for i, m := range regexp.MustCompile(`(\d+) (?:incidents? in \d+ moments? (?:that|to)|left out|that no magnum command|in all)`).FindAllStringSubmatch(lines[len(lines)-1], -1) {
			got[i], _ = strconv.Atoi(m[1])
		}
		if want := [5]int{sizes[0], sizes[1], sizes[2], sizes[3], len(p.NeedsPerson)}; got != want {
			t.Fatalf("counts %v, want %v: %q", got, want, lines[len(lines)-1])
		}
	}
}
