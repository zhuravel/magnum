package incidents

import (
	"slices"
	"strings"
)

// How an incident that needed a person ended, whose cause it was, and
// whether an agent could have taken the step that ended it. All of it is
// read from the events recorded after the raise; where they cannot tell, it
// says so (EndNotKnown, OriginNotKnown).

// End is how an incident that needed a person ended.
type End string

// The ends. EndOpen: nothing recorded yet says that it is over.
const (
	EndCommand  End = "command"   // a person's command came after the raise
	EndPush     End = "push"      // a new head
	EndCode     End = "code"      // no command, push or other step is recorded
	EndBuild    End = "build"     // the retry a new build or config made possible
	EndGitHub   End = "github"    // a review request on GitHub, by anyone
	EndClosed   End = "closed"    // the PR was closed or merged
	EndNotKnown End = "not_known" // an event a person's command and the daemon both write
	EndOpen     End = "open"
)

// Origin is whose cause an incident was.
type Origin string

// The origins.
const (
	OriginRepository Origin = "repository" // the checkout's own hook or dependency install failed
	OriginMagnum     Origin = "magnum"     // an agent, a pane, a session, the agent API or a step of magnum's
	OriginNotKnown   Origin = "not_known"
)

// anyCause in Step.Ends stands for every cause.
const anyCause = "*"

// Step is an event after a raise that can say how the incident ended. The
// filters are a Row's.
type Step struct {
	Kind, Level, Lead, Says string
	Data                    Field
	// By is what the step was; "" for one that only shows that the thing
	// works again.
	By End
	// Ends are the causes whose incident is over with this event. A step
	// without them (a review put in line) is no proof: the incident ends with
	// the next event that is.
	Ends []string
	// Command and Words name a person's command (EndCommand). Agent says that
	// an operator agent may take it alone.
	Command, Words string
	Agent          bool
	Why            string
}

func (s Step) matches(e Event) bool {
	return Row{Kind: s.Kind, Level: s.Level, Lead: s.Lead, Says: s.Says, Data: s.Data}.matches(e)
}

func (s Step) ends(cause string) bool {
	return slices.Contains(s.Ends, cause) || slices.Contains(s.Ends, anyCause)
}

// Steps is the table of steps; the first row that matches an event counts.
//
// Agent is the one list of the steps an operator agent may take alone: put a
// review back in line, stop it and start it again, restart or replace a stuck
// session, release or park a PR's sessions. Each can be taken again and
// changes nothing outside magnum. A pause of an agent kind, a login, the
// config, a push and a decision on a finding are a person's.
var Steps = []Step{
	// A person's commands.
	{Kind: "pr.forced", Says: "magnum review: reviewed → ", By: EndNotKnown,
		Why: "the factory asks the same words for a PR whose posted review stored no result, which is in reviewed"},
	{Kind: "pr.forced", Lead: "magnum review", By: EndCommand, Command: "review", Words: "review started again", Agent: true,
		Why: "a request of `magnum review`; the fix loop's, the factory's and a held review's lead with other words"},
	{Kind: "pr.ignored", By: EndCommand, Ends: []string{anyCause}, Command: "ignore", Words: "reviews of the PR switched off",
		Why: "only `magnum ignore` writes it, and whether a PR is reviewed is a person's decision"},
	{Kind: "pr.opened", By: EndCommand, Command: "open", Words: "its panes opened",
		Why: "only `magnum open` writes it; what was then typed in the panes is not recorded"},
	{Kind: "cleanup.release", Level: "info", Says: " (requested", By: EndCommand, Ends: []string{"release"}, Command: "release", Words: "released", Agent: true,
		Why: "`magnum release`; the daemon's own cleanup gives another reason than a request"},
	{Kind: "cleanup.remove_slot", Level: "info", Says: " (requested", By: EndCommand, Ends: []string{"release", "slot"}, Command: "remove_slot", Words: "slot removed",
		Why: "`magnum cleanup --remove`: it deletes the checkout, which is not on the list"},
	{Kind: "slot.repaired", Level: "info", By: EndCommand, Ends: []string{"release", "slot"}, Command: "repair_slot", Words: "slot repaired",
		Why: "`magnum slots repair`; the daemon's own repair is slot.auto_repaired. It is not on the list"},
	{Kind: "slot.repair_failed", By: EndCommand, Command: "repair_slot", Words: "slot repair asked",
		Why: "`magnum slots repair`, which failed"},
	{Kind: "kind.hold_lifted", Data: Field{"by", "request"}, By: EndCommand, Ends: []string{"launches"}, Command: "resume", Words: "agent CLI resumed",
		Why: "`magnum resume`: the end of a pause of an agent kind is a person's"},

	// Events that a person's command and the daemon both write alike.
	{Kind: "pr.abort_requested", Lead: "magnum abort", By: EndNotKnown, Ends: []string{anyCause},
		Why: "`magnum abort`, or the factory that takes back its own re-review"},
	{Kind: "pr.aborted", By: EndNotKnown, Ends: []string{anyCause},
		Why: "`magnum abort`, or the factory that takes back its own re-review"},
	{Kind: "agent.restarted", By: EndNotKnown,
		Why: "`magnum restart-sessions`, a changed login or the drain before a reboot"},
	{Kind: "kind.hold_lifted", Data: Field{"by", ""}, By: EndNotKnown, Ends: []string{"launches"},
		Why: "a build before the field `by`"},

	// What else can bring a PR back in line.
	{Kind: "pr.head_changed", By: EndPush, Why: "the poll saw a new head"},
	{Kind: "pr.retried_after_restart", By: EndBuild, Why: "the daemon's start found another build or config and runs the PR once more"},
	{Kind: "pr.review_requested", By: EndGitHub, Why: "somebody asked for a review on GitHub, or marked a draft ready"},
	{Kind: "pr.closed", By: EndClosed, Ends: []string{anyCause}, Why: "a closed or merged PR waits for nobody"},

	// Events that show that the thing works again.
	{Kind: "engine.round_result", Data: Field{"outcome", "posted"}, Ends: []string{anyCause}, Why: "a round ended with its review"},
	{Kind: "engine.round_result", Data: Field{"outcome", "replied"}, Ends: []string{anyCause}, Why: "a round ended with its answers"},
	{Kind: "engine.round_result", Data: Field{"outcome", "held"}, Ends: []string{anyCause}, Why: "a round ended with a review that waits for your word"},
	{Kind: "engine.round_start", Ends: []string{"agent_busy", "shell_hold"}, Why: "a round got the checkout, so nothing keeps it busy"},
	{Kind: "pr.busy_stale_ended", Ends: []string{"agent_busy"}, Why: "the agent is idle, or no longer magnum's to stop"},
	{Kind: "pr.shell_hold_ended", Ends: []string{"shell_hold"}, Why: "the shell panes are clear"},
	{Kind: "cleanup.release", Level: "info", Ends: []string{"release"}, Why: "the daemon's own cleanup released the slot"},
}

// NotSteps are a person's commands that end no incident of Rows, each with
// why.
var NotSteps = []Skip{
	{Kind: "pr.muted", Why: "the PR's attention stays"},
	{Kind: "pr.snoozed", Why: "the PR's attention stays"},
	{Kind: "pr.unsnoozed", Why: "the PR's attention stays"},
	{Kind: "pr.pinned", Why: "it keeps magnum off the slot"},
	{Kind: "pr.unpinned", Why: "a review that comes with it writes pr.forced"},
	{Kind: "pr.codex_flag_cleared", Why: "it ends a stop for safety, which is no incident"},
	{Kind: "fix.decided", Why: "a decision on a finding, which is no incident"},
	{Kind: "fix.acknowledged", Why: "it ends what a fix left to you, which is no incident"},
	{Kind: "tool.resumed", Why: "a pause of an agent kind is no incident"},
	{Kind: "daemon.paused", Why: "it repairs nothing"},
}

// OriginRow says whose cause the raises of Cause are that pass its filters.
type OriginRow struct {
	Cause string
	Data  Field
	Says  string // fixed words of magnum's own in the message before a command's output
	Is    Origin
	Why   string
}

// Origins is the table of causes; the first row that matches a raise counts,
// and a raise no row matches is not known. A failed round's stage is the
// one attention.Explain recorded; "checkout" is its answer for every failure
// it cannot place.
var Origins = []OriginRow{
	{Cause: "failed", Says: ": the judge reported an error", Is: OriginNotKnown, Why: "the rest is the judge's own text, which the stage was read from"},
	{Cause: "failed", Says: ` hook "`, Is: OriginRepository, Why: "a hook of the checkout failed"},
	{Cause: "failed", Says: "slots: per-PR hooks: ", Is: OriginRepository, Why: "the checkout's worktree config does not read"},
	{Cause: "failed", Data: Field{"stage", "dependencies"}, Is: OriginRepository, Why: "the checkout's dependency install failed"},
	{Cause: "failed", Data: Field{"stage", "agents"}, Is: OriginMagnum, Why: "an agent's start, prompt or quit failed"},
	{Cause: "failed", Data: Field{"stage", "fetch"}, Is: OriginMagnum, Why: "magnum's own fetch failed"},
	{Cause: "failed", Says: ", so the checkout cannot move: ", Is: OriginMagnum, Why: "an agent did not quit"},
	{Cause: "failed", Says: " did not quit before the checkout moves: ", Is: OriginMagnum, Why: "an agent did not quit"},
	{Cause: "failed", Says: ": pipeline: judge ", Is: OriginMagnum, Why: "the judge's prompt or session failed"},
	{Cause: "failed", Data: Field{"stage", "worktree"}, Is: OriginNotKnown, Why: "the checkout's own worktree config and git fail there alike"},
	{Cause: "failed", Data: Field{"stage", "checkout"}, Is: OriginNotKnown, Why: "the stage of every failure that no other stage fits"},
	{Cause: "overloaded", Is: OriginMagnum, Why: "the agent API"},
	{Cause: "needs_attention", Is: OriginMagnum, Why: "the judge, an agent"},
	{Cause: "agent_busy", Is: OriginMagnum, Why: "an agent"},
	{Cause: "shell_hold", Is: OriginMagnum, Why: "a pane"},
	{Cause: "incomplete", Is: OriginMagnum, Why: "a reviewer, an agent"},
	{Cause: "launches", Is: OriginMagnum, Why: "an agent CLI"},
	{Cause: "release", Data: Field{"state", "releasing"}, Is: OriginMagnum, Why: "magnum's own release step"},
	{Cause: "release", Is: OriginNotKnown, Why: "the schema reload runs the checkout's own commands"},
	{Cause: "slot", Is: OriginNotKnown, Why: "a repair runs the checkout's own setup, and its event does not say which step failed"},
}

// originOf is whose cause the raise e of cause is.
func originOf(cause string, e Event) Origin {
	head, _, _ := strings.Cut(e.Message, "\n")
	head, _, _ = strings.Cut(head, " exited ") // a command's output follows
	for _, o := range Origins {
		if o.Cause == cause && strings.Contains(head, o.Says) && (o.Data == Field{} || dataString(e.Data, o.Data.Name) == o.Data.Value) {
			return o.Is
		}
	}
	return OriginNotKnown
}

// trouble is one thing that needed a person, from its first raise to the
// event that shows it is over; a raise that follows before that belongs to it.
type trouble struct {
	command *Step // the last command after the last raise
	earlier *Step // the last command before it: it did not end the thing alone
	other   End   // the last push, build or GitHub request after the last raise
	unclear bool  // an event both sides write came after the last raise
	end     End   // "" while it is open
	by      *Step // the command that ended it
}

// raise notes that the thing is still, or again, broken.
func (t *trouble) raise() {
	if t.command != nil {
		t.earlier = t.command
	}
	t.command, t.other, t.unclear = nil, "", false
}

// commanded reports whether a person's command came since the first raise.
func (t *trouble) commanded() bool { return t.command != nil || t.earlier != nil }

// note takes a step that came after the raise.
func (t *trouble) note(s *Step) {
	switch s.By {
	case EndCommand:
		t.command = s
	case EndNotKnown:
		t.unclear = true
	case EndPush, EndBuild, EndGitHub:
		t.other = s.By
	}
}

// close ends the thing. A command after the last raise ended it, whatever
// else came: code could not. Then a push or the like, then a command before
// the last raise.
func (t *trouble) close(closed bool) {
	switch {
	case closed:
		t.end = EndClosed
	case t.command != nil:
		t.end, t.by = EndCommand, t.command
	case t.other != "":
		t.end = t.other
	case t.earlier != nil:
		t.end, t.by = EndCommand, t.earlier
	case t.unclear:
		t.end = EndNotKnown
	default:
		t.end = EndCode
	}
}

// troubles are the things that need a person now, by subject and cause.
type troubles map[key]*trouble

func (ts troubles) raise(k key) *trouble {
	if ts[k] == nil {
		ts[k] = &trouble{}
	}
	ts[k].raise()
	return ts[k]
}

// commanded reports whether a person's command came for subject since a raise
// that still stands: what then works again is no repair by code.
func (ts troubles) commanded(subject string) bool {
	for k, t := range ts {
		if k.subject == subject && t.commanded() {
			return true
		}
	}
	return false
}

// end closes the trouble k, if it stands.
func (ts troubles) end(k key, closed bool) {
	if t := ts[k]; t != nil {
		t.close(closed)
		delete(ts, k)
	}
}

// step takes what e says of the troubles of its subject.
func (ts troubles) step(e Event) {
	i := slices.IndexFunc(Steps, func(s Step) bool { return s.matches(e) })
	if i < 0 {
		return
	}
	s := &Steps[i]
	for k, t := range ts {
		if k.subject != e.Subject && k.subject != prOfAction(e) {
			continue
		}
		if t.note(s); s.ends(k.cause) {
			ts.end(k, s.By == EndClosed)
		}
	}
}

// prOfAction is the subject of the PR a cleanup event was asked for: the
// event itself is the slot's. "-", which is no subject, for any other event.
func prOfAction(e Event) string {
	pr := dataString(e.Data, "subject")
	if !strings.HasPrefix(e.Kind, "cleanup.") || !strings.Contains(pr, "#") {
		return "-"
	}
	return "pr:" + pr
}
