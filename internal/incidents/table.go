package incidents

// Rows is the table: which event says what of an incident. The first row
// that matches an event counts it; an event no row matches counts nowhere.
// To count a new incident, add a row with the event's kind (and, when the
// kind alone does not say enough, one of its fixed words or data fields).
//
// The line between the classes: code repaired it when a step of its own
// (a repair, a quit, a new launch, a resumed conversation) was followed by
// proof that the thing works again. A wait that ended by itself (a usage
// limit's reset, a network or a service that came back) is no repair. An
// incident needed a person when that step, or its retries, had failed first.
var Rows = []Row{
	// Repaired by code.
	{Kind: "slot.auto_repaired", Not: Field{"by", ByOperatorAgent}, Class: Repaired, Cause: "slot", Words: "a broken slot",
		Why: "the daemon's own repair of a broken slot ended with the slot free; one the operator agent asked for is counted once, as the end of the shared failure"},
	{Kind: "slot.repaired", Level: "warn", Class: Repaired, Cause: "slot_busy", Words: "a slot left busy without a round",
		Why: "dispatch put a slot left busy back to held; the info event of the same kind is a repair you asked for"},
	{Kind: "slot.packages_renewed", Level: "info", Class: Repaired, Cause: "slot", Words: "a broken slot",
		Why: "the packages were installed again and the setup then passed, in a round or in a repair, which is then counted once; the warn event of the same kind is one that still failed, which the round's or the repair's result says"},
	{Kind: "round.other_slot_ok", Class: Repaired, Cause: "slot_failed", Words: "a slot where a PR's setup kept failing",
		Why: "the PR's checkout passed in another slot"},
	{Kind: "kind.hold_lifted", Data: Field{"by", "probe"}, Class: Repaired, Cause: "launches", Words: "an agent CLI that did not launch",
		Why: "a probe launched the held CLI again; a hold you lifted has by = request"},
	{Kind: "pr.park_stuck", Class: Repaired, Cause: "park", Words: "an agent that did not quit",
		Why: "written once the hard quit of an agent stuck on a dialog worked; a quit that failed is pr.park_failed"},
	{Kind: "pr.busy_stale_ended", Says: ": it is idle ", Class: Repaired, Cause: "agent_busy", Words: "an agent that did not stop",
		Why: "the agent of a finished round is idle after the stop key and note; the other ends say that it is no longer magnum's"},
	{Kind: "login.repaired", Class: Repaired, Cause: "agent_busy", Words: "an agent stuck on a lost login",
		Why: "the login was back, and magnum replaced the agent that sat on its login error"},
	{Kind: "agent.resumed", Class: Repaired, Cause: "lost_agent", Words: "a session the pane server's restart ended",
		Why: "the session resumed its conversation in its pane"},
	{Kind: "engine.recovered", Class: Repaired, Cause: "interrupted", Words: "a round the daemon's stop cut",
		Why: "the daemon's start put the PR of a cut round back in line"},
	{Kind: "machine.stray_stopped", Class: Repaired, Cause: "strays", Words: "stray processes",
		Why: "the sweep ended processes a finished round left"},
	{Kind: "round.late_result", TakesBack: true, Class: Repaired, Cause: "needs_attention", Words: "a judge that left no review",
		Why: "the judge's review landed after the round gave up, and the PR went back in line by itself"},

	{Kind: SharedSetupEnded, Data: Field{"ended_by", SharedByCode}, TakesBack: true, Class: Repaired, Cause: sharedCause, Words: "one setup failure in several slots",
		Why: "a slot of it passed the step it had failed, with no command, build or config change between"},
	{Kind: SharedSetupEnded, Data: Field{"ended_by", SharedByOperator}, TakesBack: true, Class: RepairedByAgent, Cause: sharedCause, Words: "one setup failure in several slots",
		Why: "a step the operator agent asked for, which the daemon checked and ran, passed what a slot of it had failed"},

	// One try failed, more follow.
	{Kind: "slot.auto_repair_failed", Class: FailedTry, Cause: "slot", Words: "a broken slot",
		Why: "the daemon repairs the slot again after slot_auto_repair_every"},
	{Kind: "kind.hold_renewed", Class: FailedTry, Cause: "launches", Words: "an agent CLI that did not launch",
		Why: "the probe failed as the launches before it, and the next round probes again"},
	{Kind: "pr.park_failed", Class: FailedTry, Cause: "park", Words: "an agent that did not quit",
		Why: "the park is tried again with a longer wait"},
	{Kind: "pr.busy_stale_tell_failed", Class: FailedTry, Cause: "agent_busy", Words: "an agent that did not stop",
		Why: "the stop note was refused, and the next tick types it again"},
	{Kind: "pr.busy_stale_leftovers_failed", Class: FailedTry, Cause: "agent_busy", Words: "an agent that did not stop",
		Why: "its leftover processes could not be ended; the attention follows if it still works"},
	{Kind: "pr.retried_agent_fault", TakesBack: true, Class: FailedTry, Cause: "failed", Words: "its rounds failed on every try",
		Why: "the daemon runs one more round by itself; if that fails, a new raise counts"},

	// Stayed broken after its repair and needed a person.
	{Kind: "pr.needs_attention", Lead: "failed", Class: NeedsPerson, Cause: "failed", Words: "its rounds failed on every try",
		Why: "raised once every retry of the round failed on one head"},
	{Kind: "pr.needs_attention", Lead: "overloaded", Class: NeedsPerson, Cause: "overloaded", Words: "the agent API stayed overloaded",
		Why: "raised once every retry with its longer wait met the overload"},
	{Kind: "pr.needs_attention", Lead: "needs_attention", Class: NeedsPerson, Cause: "needs_attention", Words: "a judge that left no review",
		Why: "the judge posted nothing after the nudge, or its result does not hold together"},
	{Kind: "pr.needs_attention", Lead: "agent_busy", Class: NeedsPerson, Cause: "agent_busy", Words: "an agent that did not stop",
		Why: "the stop key, the stop note and the end of its leftovers did not free the PR"},
	// An agent stuck on a lost login. The PR it raises is an agent_busy one,
	// so these share its cause: one stuck agent is one incident. Known limit:
	// two stuck agents of one PR share the key, so they count as one too.
	{Kind: "login.repair_failed", Class: NeedsPerson, Cause: "agent_busy", Words: "an agent stuck on a lost login",
		Why: "the one try to replace the agent failed, and magnum does not try again"},
	{Kind: "login.needs_person", Class: NeedsPerson, Cause: "agent_busy", Words: "an agent stuck on a lost login",
		Why: "magnum could not or must not replace the agent"},
	{Kind: "pr.needs_attention", Lead: "shell_hold", Class: NeedsPerson, Cause: "shell_hold", Words: "a command that kept its shell pane busy",
		Why: "the cleanup of the pane and the looks of 15 minutes did not free it"},
	{Kind: "pr.complete_gave_up", Class: NeedsPerson, Cause: "incomplete", Words: "a review that stayed without a reviewer",
		Why: "the rounds that should add the missing reviewer are spent, and the approval stays refused"},
	{Kind: "slot.release_given_up", Class: NeedsPerson, Cause: "release", Words: "a slot that does not release",
		Why: "the resumed release failed as often as it may, and magnum stops resuming it"},
	{Kind: SharedSetupOpened, Class: NeedsPerson, Cause: sharedCause, Words: "one setup failure in several slots",
		Why: "every slot fails the same way, so a repair of one fails too: the cause is outside the slots"},
}

// NotCounted are the events a reader may miss in Rows, each with why it is
// no incident: a test holds each attention kind to one of the two lists.
var NotCounted = []Skip{
	{Kind: "pr.needs_attention", Lead: "blocked", Why: "the judge reports a blocker or waits on a dialog: no repair was tried"},
	{Kind: "pr.needs_attention", Lead: "identity_error", Why: "raised at the first failed check: no repair was tried"},
	{Kind: "pr.needs_attention", Lead: "identity_leak", Why: "a stop for safety, which only a person may lift"},
	{Kind: "pr.needs_attention", Lead: "fix", Why: "mostly a decision on a finding; its message alone tells a failed fix run apart"},
	{Kind: "pr.needs_attention", Lead: "review_held", Why: "a decision: the review waits for your word"},
	{Kind: "pr.retried_after_restart", Why: "a new build or config, a person's work, made the retry possible: the raise stays counted"},
	{Kind: "pr.shell_hold_ended", Why: "the command mostly ended by itself: a wait, not a repair"},
	{Kind: "pr.session_park_failed", Why: "one session's part of a park, whose failure pr.park_failed records"},
	{Kind: "pr.codex_flagged", Why: "a stop for safety, for good"},
	{Kind: "slot.auto_repair", Why: "a repair's start: its result has an event of its own"},
	{Kind: "slot.repair_failed", Why: "a repair you asked for"},
	{Kind: "slot.setup_step_failed", Why: "one step's failure: the round's, the repair's or the release's result has an event of its own"},
	{Kind: "round.other_slot", Why: "a repair's start: round.other_slot_ok says when the checkout passed in another slot, and a PR that fails there too is raised as failed"},
	{Kind: "slot.shared_failure_joined", Why: "a second cause of the shared failure that slot.shared_failure counts"},
	{Kind: "slot.shared_failure_try", Why: "a try's start: slot.shared_failure_ended says when one passed"},
	{Kind: "operator.started", Why: "the start of a look at a shared failure, which slot.shared_failure counts"},
	{Kind: "operator.step", Why: "one step the operator agent asked for: slot.shared_failure_ended says when one passed"},
	{Kind: "operator.ended", Why: "the look's end: whether the failure ended has an event of its own"},
	{Kind: "agent.restarted", Why: "a repair's start: no event says whether the next prompt worked"},
	{Kind: "agents.prompt_retried", Why: "a repair's start: no event says whether the second prompt worked"},
	{Kind: "round.judge_restarted", Why: "a repair's start: a round that still fails is raised as failed"},
	{Kind: "round.model_fallback", Why: "a configured switch at a model's limit"},
	{Kind: "round.go_on", Why: "a repair's start: a reviewer whose report still misses is raised by its own event"},
	{Kind: "login.incident", Why: "a wait for the login; what became of the agent has an event of its own"},
	{Kind: "login.repair_begin", Why: "a repair's start: its result has an event of its own"},
	{Kind: "login.repair_none", Why: "the agent changed right before the try, so none was made and nobody is asked: magnum looks again, and login.needs_person follows if that lasts"},
	{Kind: "pr.login_back", Why: "a person logged in again, or the login came back: the review goes on by itself"},
	{Kind: "phone.alert", Why: "a message about a wait: what waits is counted by its own event"},
	{Kind: "phone.failed", Why: "a message that did not go out: what waits is counted by its own event, and the board says that the phone fails"},
	{Kind: "nudge.restart_failed", Why: "part of a restart you ran, which says so and names the command; no event says when the nudges run again"},
	{Kind: "tool.paused", Why: "a usage limit or a login: a wait or a person's step, with no repair before it"},
	{Kind: "tool.resumed", Why: "the wait ended, or a person logged in or resumed it"},
	{Kind: "tool.account_switched", Why: "a person's click: the CLI goes on with another account"},
	{Kind: "infra.resumed", Why: "the network came back by itself"},
	{Kind: "github.budget_recovered", Why: "the budget's hour ended"},
	{Kind: "daemon.service_down", Why: "magnum does not start services: no repair was tried"},
	{Kind: "daemon.service_up", Why: "something else started the service"},
	{Kind: "identity.unhealthy", Why: "no repair was tried"},
}
