package incidents

import (
	"slices"
	"testing"
)

// login is an event of an agent stuck on a lost login (the engine's
// login_repair.go), with its cause.
func login(h int, what, cause string) Event {
	return evData(at(24, h), pr12, "login."+what, "claude-judge x", `{"incident":"7@x","cause":"`+cause+`"}`)
}

// An agent stuck on a lost login is one incident, of the cause of the
// attention it raises: repaired when magnum replaced it, and in need of a
// person when the one try failed or magnum had to leave it.
func TestAnAgentStuckOnALostLoginIsOneIncident(t *testing.T) {
	busy := ev(at(24, 10), pr12, "pr.needs_attention", "agent_busy: claude-judge of the last round is stuck on its old login; magnum leaves it: x")
	started := ev(at(24, 12), pr12, "engine.round_start", "x")
	const repaired, person = "example/app#12 agent_busy repaired", "example/app#12 agent_busy needs_person"
	for name, c := range map[string]struct {
		events []Event
		want   []string
		end    string // of the one that needed a person
	}{
		"replaced":                        {[]Event{login(8, "incident", ""), login(9, "repair_begin", ""), login(9, "repaired", "")}, []string{repaired}, ""},
		"changed right before, then done": {[]Event{login(8, "repair_begin", ""), login(8, "repair_none", ""), login(9, "repair_begin", ""), login(9, "repaired", "")}, []string{repaired}, ""},
		"changed right before":            {[]Event{login(8, "repair_begin", ""), login(8, "repair_none", "")}, nil, ""},
		"the try failed":                  {[]Event{login(8, "repair_begin", ""), login(8, "repair_failed", "replace_failed"), login(9, "needs_person", "replace_failed"), busy}, []string{person}, "agent_busy open"},
		"no try was allowed":              {[]Event{login(8, "incident", ""), login(9, "needs_person", "draft"), busy}, []string{person}, "agent_busy open"},
		"nothing waits for the PR":        {[]Event{login(9, "needs_person", "draft")}, []string{person}, "agent_busy open"},
		"replaced after it asked":         {[]Event{login(9, "needs_person", "draft"), busy, login(11, "repaired", "")}, []string{person}, "agent_busy code"},
		"unpinned, then replaced":         {[]Event{login(9, "needs_person", "pinned"), busy, evData(at(24, 10), pr12, "pr.unpinned", "x", `{"by":"magnum unpin"}`), login(11, "repaired", "")}, []string{person}, "agent_busy not_known unpin"},
		"unpinned, then the PR closed":    {[]Event{login(9, "needs_person", "pinned"), busy, evData(at(24, 10), pr12, "pr.unpinned", "x", `{"by":"magnum unpin"}`), ev(at(24, 11), pr12, "pr.closed", "x")}, []string{person}, "agent_busy closed unpin"},
		"its agent ended outside magnum":  {[]Event{login(9, "needs_person", "replace_failed"), busy, lost(24, 11), started}, []string{person}, "agent_busy not_known"},
		"a review only waits behind it":   {[]Event{login(9, "needs_person", "replace_failed"), busy, forced(24, 11), started}, []string{person}, "agent_busy not_known review"},
	} {
		d := day(t, 24, c.events...)
		if got := classes(d); !slices.Equal(got, append([]string{}, c.want...)) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
			continue
		}
		if got := ends(d); c.end != "" && got[0] != c.end {
			t.Errorf("%s ended %q, want %q", name, got[0], c.end)
		}
	}
}

// A login that a person renews is no failed repair, and what goes on by
// itself after it is no repair by code.
func TestALoginAPersonRenewedIsNoIncident(t *testing.T) {
	wantClasses(t, day(t, 24,
		ev(at(24, 8), "tool:claude", "tool.paused", "login_required"), login(8, "incident", ""),
		ev(at(24, 8), pr12, "pr.needs_attention", "blocked: x"), ev(at(24, 9), "tool:claude", "tool.resumed", "the login check passes"),
		ev(at(24, 9), pr12, "pr.login_back", "back in line"), ev(at(24, 9), pr12, "agent.restarted", "parked claude-review (it sat on a login error, and the login is back): x")))
}

// Whatever a person keeps, or a login that nothing proves, is no cause of
// magnum's alone: such an incident is judged by hand, whatever ended it.
func TestAStuckLoginAPersonKeptIsJudgedByHand(t *testing.T) {
	release := evData(at(24, 10), "slot:review1", "cleanup.release", "release x: ok", `{"by":"person","subject":"example/app#12"}`)
	closing := ev(at(24, 12), pr12, "engine.round_start", "x")
	for cause, sure := range map[string]int{"replace_failed": 1, "draft": 1, "pinned": 0, "person": 0, "login_unproven": 0} {
		q := Operator(Fold([]Event{login(9, "needs_person", cause), release, closing}, at(24, 0), at(24, 23)))
		if q.Clear.Count != sure || q.Judge.Count != 1-sure {
			t.Errorf("%s: clear %+v, judge %+v", cause, q.Clear.Incidents, q.Judge.Incidents)
		}
	}
}

// A review that takes a pin off first is still the command that ended it,
// and an agent that went away with no command of yours names none.
func TestAnUnpinAndALostAgentInTheWords(t *testing.T) {
	unpin := evData(at(24, 9), pr12, "pr.unpinned", "x", `{"by":"magnum review"}`)
	for name, c := range map[string]struct {
		events []Event
		want   string
	}{
		"a review that unpins": {[]Event{unpin, forced(24, 9), posted(24, 10)}, "; ended by your command: review started again)"},
		"a lost agent alone":   {[]Event{lost(24, 9), posted(24, 10)}, "; ended in a way not known)"},
	} {
		want := "incidents today: 1 stayed broken and needed you: example/app#12 (its rounds failed on every try" + c.want
		if got := day(t, 24, append([]Event{raised(24, 8, "failed")}, c.events...)...).Line("incidents today"); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}
