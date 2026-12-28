package incidents

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
)

// How an incident that needed a person ended, whose cause it was, and
// whether an agent could have taken the step that ended it. All of it is
// read from the events recorded after the raise; where they cannot tell, it
// says so (EndNotKnown, OriginNotKnown).

// End is how an incident that needed a person ended.
type End string

// The ends. EndOpen: nothing recorded yet says that it is over.
const (
	EndCommand  End = "command"   // a person's command acted on the thing, and nothing else came between
	EndPush     End = "push"      // a new head
	EndCode     End = "code"      // no command, push or other step is recorded
	EndOperator End = "operator"  // a step the operator agent asked for
	EndBuild    End = "build"     // the retry a new build or config made possible
	EndGitHub   End = "github"    // a review request on GitHub, by anyone
	EndClosed   End = "closed"    // the PR was closed or merged
	EndNotKnown End = "not_known" // a person did something, and the events do not say that it ended the thing
	EndOpen     End = "open"
)

// Origin is whose cause an incident was.
type Origin string

// The origins.
const (
	OriginRepository Origin = "repository" // the checkout's own hook or dependency install failed
	OriginMagnum     Origin = "magnum"     // an agent, a pane, a session, the agent API or a step of magnum's
	OriginPermission Origin = "permission" // macOS held a volume until a person allows it
	OriginNotKnown   Origin = "not_known"
)

// anyCause in Step.Ends stands for every cause.
const anyCause = "*"

// Step is an event after a raise that can say how the incident ended. The
// filters are a Row's.
type Step struct {
	Kind, Level, Lead, Says string
	Data                    Field
	// By is what the step was: EndCommand for a person's command that acts on
	// the thing, EndNotKnown for one that may be a person's or may not have
	// acted; "" for an event that only shows that the thing works again.
	By End
	// Ends are the causes whose incident is over with this event. A step
	// without them (a review put in line) is no proof: the incident ends with
	// the next event that is.
	Ends []string
	// Misses are the causes a command does not act on: a review waits in line
	// behind an agent that stays busy.
	Misses []string
	// Command and Words name a person's command. Agent says that an operator
	// agent may take it alone.
	Command, Words string
	Agent          bool
	// Sessions says that the command ends the PR's sessions itself, so a lost
	// one tells nothing.
	Sessions bool
	// Gone says that a pane or agent went away outside magnum, by a person's
	// hand or by a crash: it can be what helped, not the review.
	Gone bool
	// Look says that the command changed nothing: it never is an end, and a
	// push after it is one.
	Look bool
	Why  string
}

func (s Step) matches(e Event) bool {
	return Row{Kind: s.Kind, Level: s.Level, Lead: s.Lead, Says: s.Says, Data: s.Data}.matches(e)
}

func (s Step) ends(cause string) bool {
	return slices.Contains(s.Ends, cause) || slices.Contains(s.Ends, anyCause)
}

// Who asked for what an event records: the value of its data's field `by`.
// An event of a build before the field does not say.
const (
	ByPerson  = "person"
	ByDaemon  = "daemon"
	ByFactory = "factory"
	// ByOperatorAgent is a step the operator agent asked for and the daemon ran.
	ByOperatorAgent = "operator_agent"
)

var (
	askedByPerson  = Field{"by", ByPerson}
	askedByDaemon  = Field{"by", ByDaemon}
	askedByFactory = Field{"by", ByFactory}
	inLine         = []string{"agent_busy", "shell_hold"} // the causes a review waits behind
	theSlot        = []string{"release", "slot"}
)

// Steps is the table of steps; the first row that matches an event counts.
//
// Agent is the one list of the steps an operator agent may take alone: put a
// review back in line, stop it and start it again, restart or replace a stuck
// session, release or park a PR's sessions. Each can be taken again and
// changes nothing outside magnum. A pause of an agent kind, a login, the
// config, a push and a decision on a finding are a person's.
var Steps = []Step{
	// A person's commands, and the same events of the daemons.
	{Kind: "pr.forced", Data: askedByFactory, Why: "the factory asked"},
	{Kind: "pr.forced", Data: askedByPerson, By: EndCommand, Misses: inLine, Command: "review", Words: "review started again", Agent: true,
		Why: "`magnum review`"},
	{Kind: "pr.forced", Says: "magnum review: reviewed → ", By: EndNotKnown, Command: "review", Words: "review started again",
		Why: "before the field `by`, the factory asked in the same words for a PR in reviewed"},
	{Kind: "pr.forced", Lead: "magnum review", By: EndCommand, Misses: inLine, Command: "review", Words: "review started again", Agent: true,
		Why: "`magnum review`; the fix loop's, the factory's and a held review's lead with other words"},
	{Kind: "pr.aborted", Data: askedByFactory, Why: "the factory took back its own re-review"},
	{Kind: "pr.aborted", Says: "took back the ", Data: askedByPerson, By: EndCommand, Misses: inLine, Command: "abort", Words: "waiting review taken back", Agent: true,
		Why: "`magnum abort` of a review in line leaves the agents and their sessions as they are"},
	{Kind: "pr.aborted", Data: askedByPerson, By: EndCommand, Sessions: true, Command: "abort", Words: "review stopped", Agent: true,
		Why: "`magnum abort` interrupts the agents and parks their sessions; it is no end, since no review follows by itself"},
	{Kind: "pr.aborted", By: EndNotKnown, Command: "abort", Words: "review stopped", Why: "before the field `by`: you or the factory"},
	{Kind: "agent.restarted", Says: "(magnum restart-sessions)", By: EndCommand, Sessions: true, Command: "restart", Words: "sessions restarted", Agent: true,
		Why: "`magnum restart-sessions`; a changed login and the drain for a reboot give their own reason"},
	{Kind: "cleanup.release", Level: "info", Data: askedByPerson, By: EndCommand, Sessions: true, Ends: theSlot, Command: "release", Words: "released", Agent: true,
		Why: "`magnum release` parks the PR's sessions and frees the slot"},
	{Kind: "cleanup.release", Level: "info", Says: " (requested", By: EndCommand, Sessions: true, Ends: theSlot, Command: "release", Words: "released", Agent: true,
		Why: "`magnum release` before the field `by`"},
	{Kind: "cleanup.release", Level: "info", Data: askedByDaemon, Ends: theSlot, Why: "the daemon's own cleanup"},
	{Kind: "cleanup.release", Level: "info", By: EndNotKnown, Ends: theSlot, Command: "release", Words: "released", Why: "before the field `by`: a closed PR's release reads alike"},
	{Kind: "cleanup.remove_worktree", Level: "info", Data: askedByPerson, By: EndCommand, Sessions: true, Command: "release", Words: "released", Agent: true,
		Why: "`magnum release` of a PR with a worktree of its own"},
	{Kind: "cleanup.remove_worktree", Level: "info", Says: " (requested", By: EndCommand, Sessions: true, Command: "release", Words: "released", Agent: true,
		Why: "the same before the field `by`"},
	{Kind: "cleanup.remove_slot", Level: "info", Data: askedByDaemon, Ends: theSlot, Why: "the pool shrank"},
	{Kind: "cleanup.remove_slot", Level: "info", By: EndCommand, Ends: theSlot, Command: "remove_slot", Words: "slot removed",
		Why: "it deletes the checkout, which is not on the list"},
	{Kind: "slot.repaired", Level: "info", By: EndCommand, Ends: theSlot, Command: "repair_slot", Words: "slot repaired",
		Why: "`magnum slots repair`; the daemon's own repair is slot.auto_repaired. It is not on the list"},
	{Kind: "slot.repair_failed", By: EndNotKnown, Look: true, Command: "repair_slot", Words: "a slot repair that failed", Why: "`magnum slots repair`"},
	{Kind: "pr.opened", By: EndNotKnown, Look: true, Command: "open", Words: "its panes opened",
		Why: "`magnum open`; what was then typed in the panes is not recorded"},
	{Kind: "pr.ignored", By: EndCommand, Ends: []string{anyCause}, Command: "ignore", Words: "reviews of the PR switched off",
		Why: "only `magnum ignore` writes it, and whether a PR is reviewed is a person's decision"},
	{Kind: "kind.hold_lifted", Data: Field{"by", "request"}, By: EndCommand, Ends: []string{"launches"}, Command: "resume", Words: "agent CLI resumed",
		Why: "`magnum resume`: the end of a pause of an agent kind is a person's"},
	{Kind: "kind.hold_lifted", Data: Field{"by", ""}, By: EndNotKnown, Ends: []string{"launches"}, Command: "resume", Words: "agent CLI resumed",
		Why: "before the field `by`: you or a probe"},
	{Kind: "pr.unpinned", Data: Field{"by", "magnum review"}, Why: "pr.forced says who asked: the factory's re-review unpins too"},
	{Kind: "pr.unpinned", By: EndNotKnown, Command: "unpin", Words: "unpinned",
		Why: "`magnum unpin`, or another command that unpins first: a pin keeps magnum off the PR, so its end can be what let a repair or a round go on"},
	{Kind: "agent.lost", Says: " session lost (pane or agent gone)", Gone: true,
		Why: "closed by hand or crashed; magnum's own ends of a session, and one it resumes by itself, use other words"},

	// What else can bring a PR back in line.
	{Kind: "pr.head_changed", By: EndPush, Why: "the poll saw a new head"},
	{Kind: "pr.retried_after_restart", By: EndBuild, Why: "the daemon's start found another build or config and runs the PR once more"},
	{Kind: "pr.review_requested", Says: "; the next round skips ", By: EndGitHub,
		Why: "somebody asked for a review on GitHub, or marked a draft ready; without these words the request starts no round"},
	{Kind: "pr.closed", By: EndClosed, Ends: []string{anyCause}, Why: "a closed or merged PR waits for nobody"},

	// Events that show that the thing works again.
	{Kind: "engine.round_result", Data: Field{"outcome", "posted"}, Ends: []string{anyCause}, Why: "a round ended with its review"},
	{Kind: "engine.round_result", Data: Field{"outcome", "replied"}, Ends: []string{anyCause}, Why: "a round ended with its answers"},
	{Kind: "engine.round_result", Data: Field{"outcome", "held"}, Ends: []string{anyCause}, Why: "a round ended with a review that waits for your word"},
	{Kind: "engine.round_start", Ends: inLine, Why: "a round got the checkout, so nothing keeps it busy"},
	{Kind: "pr.busy_stale_ended", Ends: []string{"agent_busy"}, Why: "the agent is idle, or no longer magnum's to stop"},
	{Kind: "pr.shell_hold_ended", Ends: []string{"shell_hold"}, Why: "the shell panes are clear"},
	{Kind: "slot.evicted", Ends: []string{"release"}, Why: "the daemon ended the release for another PR"},
	{Kind: SharedSetupEnded, Data: Field{"ended_by", SharedByCommand}, By: EndCommand, Ends: []string{sharedCause}, Command: "repair_slot", Words: "slot repaired or released",
		Why: "a repair or a release somebody asked for, while it was open"},
	{Kind: SharedSetupEnded, Data: Field{"ended_by", SharedByOperator}, By: EndOperator, Ends: []string{sharedCause}, Why: "a slot of it passed in a step the operator agent asked for"},
	{Kind: SharedSetupEnded, Data: Field{"ended_by", SharedByBuild}, By: EndBuild, Ends: []string{sharedCause}, Why: "a slot of it passed after another build or config"},
	{Kind: SharedSetupEnded, Data: Field{"ended_by", SharedByNothing}, Gone: true, Ends: []string{sharedCause}, Why: "no slot of it was left to try, so nothing shows what helped"},
	{Kind: "slot.schema_unchanged", Ends: []string{"release"}, Why: "a round uses the slot"},
}

// NotSteps are a person's commands that end no incident of Rows, each with
// why.
var NotSteps = []Skip{
	{Kind: "pr.abort_requested", Why: "pr.aborted follows once the review stopped"},
	{Kind: "pr.muted", Why: "the PR's attention stays"},
	{Kind: "pr.snoozed", Why: "the PR's attention stays"},
	{Kind: "pr.unsnoozed", Why: "the PR's attention stays"},
	{Kind: "pr.pinned", Why: "it keeps magnum off the slot"},
	{Kind: "pr.codex_flag_cleared", Why: "it ends a stop for safety, which is no incident"},
	{Kind: "fix.start", Why: "`magnum fix` or the daemon's own fix: it answers a review, and its push counts as a push"},
	{Kind: "fix.decided", Why: "a decision on a finding, which is no incident"},
	{Kind: "fix.acknowledged", Why: "it ends what a fix left to you, which is no incident"},
	{Kind: "tool.resumed", Why: "a pause of an agent kind is no incident"},
	{Kind: "tool.account_switched", Why: "a pause of an agent kind is no incident"},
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
	{Cause: "failed", Says: ", and macOS may hold ", Is: OriginPermission, Why: "an agent's start timed out on a volume that only a person can allow"},
	{Cause: "failed", Data: Field{"stage", "agents"}, Is: OriginMagnum, Why: "an agent's start, prompt or quit failed"},
	{Cause: "failed", Data: Field{"stage", "fetch"}, Is: OriginMagnum, Why: "magnum's own fetch failed"},
	{Cause: "failed", Says: ", so the checkout cannot move: ", Is: OriginMagnum, Why: "an agent did not quit"},
	{Cause: "failed", Says: " did not quit before the checkout moves: ", Is: OriginMagnum, Why: "an agent did not quit"},
	{Cause: "failed", Says: ": pipeline: judge ", Is: OriginMagnum, Why: "the judge's prompt or session failed"},
	{Cause: "failed", Data: Field{"stage", "worktree"}, Is: OriginNotKnown, Why: "the checkout's own worktree config and git fail there alike"},
	{Cause: "failed", Data: Field{"stage", "checkout"}, Is: OriginNotKnown, Why: "the stage of every failure that no other stage fits"},
	{Cause: "overloaded", Is: OriginMagnum, Why: "the agent API"},
	{Cause: "needs_attention", Is: OriginMagnum, Why: "the judge, an agent"},
	{Cause: "agent_busy", Data: Field{"cause", "pinned"}, Is: OriginNotKnown, Why: "a pin of a person's kept magnum from the agent"},
	{Cause: "agent_busy", Data: Field{"cause", "person"}, Is: OriginNotKnown, Why: "a person typed in the PR's panes, so magnum left the agent"},
	{Cause: "agent_busy", Data: Field{"cause", "draft"}, Is: OriginNotKnown, Why: "text in the agent's composer, a person's draft perhaps, so magnum left the agent"},
	{Cause: "agent_busy", Data: Field{"cause", "login_unproven"}, Is: OriginNotKnown, Why: "the login may still be gone, which only a person can renew"},
	{Cause: "agent_busy", Is: OriginMagnum, Why: "an agent"},
	{Cause: "shell_hold", Is: OriginMagnum, Why: "a pane"},
	{Cause: "incomplete", Is: OriginMagnum, Why: "a reviewer, an agent"},
	{Cause: "launches", Is: OriginMagnum, Why: "an agent CLI"},
	{Cause: "release", Says: ": slots: deps ", Is: OriginRepository, Why: "the checkout's own dependency or build command failed"},
	{Cause: "release", Says: ` hook "`, Is: OriginRepository, Why: "a hook of the checkout failed"},
	{Cause: "release", Is: OriginNotKnown, Why: "git, MySQL and the checkout's own schema reload fail there alike"},
	{Cause: sharedCause, Is: OriginNotKnown, Why: "the machine's tools, the config and the checkout's own setup fail there alike"},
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
	key
	raises []*hit
	ended  time.Time
	end    End // "" while it is open

	// What came after the last raise: a command that acted on the thing, one
	// that may not have, the last push, build or GitHub request, and an abort.
	acted   *Step
	doubt   bool
	other   End
	stopped bool
	// gone: an agent went away outside magnum; parked: a command ended the
	// sessions itself.
	gone, parked bool
	// Since the first raise: a person's last step that was more than a look
	// and when, and the last step of any kind.
	did   *Step
	didAt time.Time
	last  *Step
}

// raise notes that the thing is still, or again, broken.
func (t *trouble) raise(h *hit) {
	t.raises = append(t.raises, h)
	t.acted, t.doubt, t.other, t.stopped = nil, false, "", false
	t.gone, t.parked = false, false
}

// note takes a step that came after the raise.
func (t *trouble) note(s *Step, at time.Time) {
	if s.Command != "" {
		if t.last = s; !s.Look {
			t.did, t.didAt = s, at
		}
	}
	t.gone, t.parked = t.gone || s.Gone, t.parked || s.Sessions
	switch {
	case s.Look:
	case s.By == EndCommand && !slices.Contains(s.Misses, t.cause):
		t.acted = s
		t.stopped = t.stopped || s.Command == "abort"
	case s.By == EndCommand, s.By == EndNotKnown:
		t.doubt = true
	case s.By == EndPush, s.By == EndBuild, s.By == EndGitHub, s.By == EndOperator:
		t.other = s.By
	}
}

// lost reports whether an agent's end outside magnum, and not the command,
// may be what helped.
func (t *trouble) lost() bool {
	return t.gone && !t.parked && t.acted != nil && t.acted.Agent
}

// close ends the thing at at. A command ended it only when it acted on the
// thing after the last raise and nothing else did; when a person did anything
// else, the end is not known, unless a push or the like came after no more
// than a look or a command that had failed.
func (t *trouble) close(at time.Time, closed bool) {
	t.ended = at
	switch {
	case closed:
		t.end = EndClosed
	case t.acted != nil && t.other == "" && !t.lost():
		t.end = EndCommand
	case t.acted != nil, t.doubt:
		t.end = EndNotKnown
	case t.other != "":
		t.end = t.other
	case t.last != nil, t.gone: // an agent that went away outside magnum is no repair of its
		t.end = EndNotKnown
	default:
		t.end = EndCode
	}
}

// standing are the raises the code did not take back.
func (t *trouble) standing() []*hit {
	var out []*hit
	for _, h := range t.raises {
		if h.class == NeedsPerson {
			out = append(out, h)
		}
	}
	return out
}

// incident is what became of t, which has a raise that stands.
func (t *trouble) incident() Incident {
	raises := t.standing()
	first := raises[0]
	i := Incident{Subject: label(t.subject), Cause: t.cause, Class: NeedsPerson, Words: first.words,
		Raised: first.at, EndedAt: t.ended, End: t.end, Origin: first.origin}
	if t.end == "" {
		i.End = EndOpen
	}
	for _, h := range raises {
		if h.origin != first.origin {
			i.Origin = OriginNotKnown
		}
	}
	by := t.did // of a push or code none: it had not helped
	switch i.End {
	case EndCommand:
		by = t.acted
	case EndNotKnown:
		by, i.Doubt = cmp.Or(t.did, t.last), "whether the step ended it"
		if t.lost() {
			i.Doubt = "an agent of the PR went away outside magnum, so the review may not be what helped"
		}
		if by == nil && t.cause == sharedCause {
			i.Doubt = "what helped: nothing of it was left to try"
		} else if by == nil { // no step, so an agent that went away (close)
			i.Doubt = "whether you closed the agent's pane or it ended by itself"
		}
	case EndClosed:
		i.Doubt = "whether the step ended it before the PR closed"
	case EndOpen:
		i.Doubt = "whether the step ended it: nothing shows yet that it works again"
	default:
		by = nil
	}
	if i.End == EndCommand || by == nil && i.End != EndNotKnown {
		i.Doubt = ""
	}
	if by != nil {
		i.Command, i.Ended = by.Command, by.Words
		if by.Command == "review" && t.stopped {
			i.Ended = "review stopped and started again"
		}
	}
	return i
}

// troubles are the things that needed a person: those that do now by subject
// and cause, and all in the order they began.
type troubles struct {
	open map[key]*trouble
	all  []*trouble
}

func (ts *troubles) raise(k key, h *hit) {
	t := ts.open[k]
	if t == nil {
		t = &trouble{key: k}
		ts.open[k], ts.all = t, append(ts.all, t)
	}
	t.raise(h)
	h.of = t
}

// takeBack gives the last raise of k the result r; false when k has none.
func (ts *troubles) takeBack(k key, r Row) bool {
	t := ts.open[k]
	if t == nil || len(t.standing()) == 0 {
		return false
	}
	last := t.standing()[len(t.standing())-1]
	last.class, last.words, last.of = r.Class, r.Words, nil
	return true
}

// commanded reports whether a person did anything about subject since a raise
// that still stands: what then works again is no repair by code.
func (ts *troubles) commanded(subject string) bool {
	for k, t := range ts.open {
		if k.subject == subject && t.last != nil {
			return true
		}
	}
	return false
}

// end closes the trouble k, if it stands.
func (ts *troubles) end(k key, at time.Time, closed bool) {
	if t := ts.open[k]; t != nil {
		t.close(at, closed)
		delete(ts.open, k)
	}
}

// step takes what e says of the troubles of its subject.
func (ts *troubles) step(e Event) {
	i := slices.IndexFunc(Steps, func(s Step) bool { return s.matches(e) })
	if i < 0 {
		return
	}
	s := &Steps[i]
	for k, t := range ts.open {
		if k.subject != e.Subject && k.subject != prOfAction(e) {
			continue
		}
		if t.note(s, e.At); s.ends(k.cause) {
			ts.end(k, e.At, s.By == EndClosed)
		}
	}
}

// heldPR is the PR a named slot held, in the reason of its cleanup.
var heldPR = regexp.MustCompile(`^requested, holds (\S+#\d+)`)

// prOfAction is the subject of the PR a cleanup event was asked for, or whose
// slot was named: the event itself is the slot's. "-", which is no subject,
// for any other event.
func prOfAction(e Event) string {
	if !strings.HasPrefix(e.Kind, "cleanup.") {
		return "-"
	}
	if pr := dataString(e.Data, "subject"); strings.Contains(pr, "#") {
		return "pr:" + pr
	}
	if m := heldPR.FindStringSubmatch(dataString(e.Data, "why")); m != nil {
		return "pr:" + m[1]
	}
	return "-"
}
