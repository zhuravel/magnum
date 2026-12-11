package tui

// The factory screen's help (?: its keys and the words of spec 9.E that the
// screen draws, each with its gloss; a word of a feature still to come, such
// as staging, QA, the learning view or the rating, comes with it)
// and its action log (!: the outcome of every action, then every alert the
// factory raised, with its time; spec 9.F: nothing vanishes).

import "github.com/charmbracelet/x/ansi"

// factoryWords are the screen's words and their glosses (spec 9.E), only
// those the screen draws: the stages are the built-in kinds'.
var factoryWords = [][2]string{
	{"needs you", "stopped until you decide or act"},
	{"Nothing waits on you", "no task is blocked on you"},
	{"waits on others", "blocked by someone or something, not you"},
	{"LEFT ALONE", "muted, a draft, a fork's head, open before magnum watched, not watched, not reviewed: no one named, no WAITED"},
	{"3 wait on others, 2 at work", "2 of them have an agent or magnum's fixer at work now (the moving mark)"},
	{"talkable, widget", "the factory's repositories on the title line (\"3 repos\" when they do not fit); with more than one, each row names its own first"},
	{"#4530", "the row's PR on GitHub, beside its Jira key from 120 columns"},
	{"done today", "its PR merged today"},
	{"STATUS", "the task's Jira status and how long the issue has held it (In Code Review 13h), on a screen of 180 columns or more"},
	{"Done, To Do, ?", "STATUS's colors: done green, in progress plain, to do dim; ? no read of the issue worked yet (its card says why)"},
	{"not you, nobody", "after the status: the issue is assigned to someone else, or to nobody"},
	{"assigned", "after the status: assigned, not known to be you (Jira answered for the issue, not for your account)"},
	{"In Code Review 3d ?", "all dim, ? after it: its last try failed or the factory daemon is down, so it may be old (no Jira done of it)"},
	{"Jira done", "yellow: Jira says done while the task's PR is still open (in STATUS when shown): merge or close it, or move the issue back"},
	{"JIRA", "on the task card: the issue key, status and for how long, who has it, the last read's age; now: why it is not read now"},
	{"WAITS ON", "who the task waits on, and why"},
	{"CI", "the PR's checks at its head, as the board says them: ✓ 41/41, ✗ the worst required check, – one that did not run"},
	{"FINDINGS", "what magnum's last review of the PR found, by priority (✗ P1 P2×3), or ✔ clean"},
	{"APPR", "the people's reviews GitHub counts: ✔ 2 approvals (⟳ one of an older commit), ✗ 1 changes request"},
	{"YOUR MOVE", "the step the factory recommends to you; on a narrow screen the help line says it"},
	{"VOID, BART", "the staging servers of the PR's repository, one column each: where the task's PR stands there, read at most once a minute (on a wide screen, how long it has stood so)"},
	{"live 2h", "the PR's head is live on that staging server: its newest successful deployment holds it, since 2h (the age on a wide screen)"},
	{"CI failed: this PR", "the PR's head is on the staging branch and its CI failed on the PR's own change (CI ✗ on a narrow screen)"},
	{"CI failed: env", "the head's CI there failed on the env, not on the PR: another change, or a lost runner (env ✗ on a narrow screen)"},
	{"deploying", "the PR's head is on the staging branch and its CI runs, or magnum's deploy of the head runs (deploy on a narrow screen)"},
	{"pushed, unconfirmed", "the head was pushed there and no deployment confirms it (pushed? on a narrow screen)"},
	{"void: no deploy since Nov 20", "on the title: that staging server has recorded no GitHub deployment for over a day though its branch took pushes since; ! says more"},
	{"1 behind", "an older commit of the PR is on that staging server, 1 commit behind its head (1 old on a narrow screen); the card says why it is not caught up"},
	{"– and unknown", "– the PR was never deployed there; unknown: its state could not be read, or the head moved since the last read (? on a narrow screen; the card says why)"},
	{"QA, QA ✓, QA ✗ 2", "the factory's staging QA of the live head there: walking, passed, or 2 bugs (QA … waits to walk, QA – skipped by you, QA ! needs you); the task card's STAGING QA line says why"},
	{"WAITED", "how long it waited, since what began it (a review, CI's pass, an approval, a push after the approval), else its last change"},
	{"waits on you since 12:09", "the why panel of the row under the cursor: who, since when, why (a short screen keeps the help line)"},
	{"not automatic:, now:", "in the panel: why magnum did not do it, or what the one who acts does now; after: what follows the move"},
	{"planning deploy 0:14", "first in WAITS ON, wherever the cursor is: your E (P, c, enter on a recap) asks magnum's daemon for its plan, so long; sending fix 0:02 a y's request on its way"},
	{"deploy plan ready · E then y", "a plan waits for your y: its key on its row asks it again (the chips count them: 1 plan waits for your y)"},
	{"deploy plan dropped 21:27", "you said n, it waited 10 min, or its row or PR went: nothing ran (shown 10 min, as the next two)"},
	{"fix refused 21:30 (! says why)", "red: the daemon refused an action on the row (fix failed 21:30: it failed otherwise, no answer in time, no daemon); ! says why"},
	{"queued at magnum (request 812)", "magnum's daemon had not answered the request when the screen stopped waiting"},
	{"fix queued at the factory 14:02 (request 31)", "what a daemon holds of the row, read from its registry each frame, so a screen opened since shows it too: queued, refused, answered (10 min); ! lists it with the daemon's words"},
	{"review expired 09:12, nothing ran", "dim: a daemon let the request expire (queued while no daemon ran, or past the factory's 30 minutes): nothing ran it, nobody refused it"},
	{"deploy plan answered 21:17, no y", "a plan's dry run a daemon answered with no y after it (the screen that asked it closed): nothing deployed"},
	{"deploying void, bart: CI 3m", "a staging deploy of the row's PR runs (its newest step, so long); deploy to void needs you: E resumes it"},
	{"2 queued at the daemons", "in the chips: the requests neither daemon has answered yet"},
	{"muted", "M muted the PR: magnum starts no automatic review or autofix loop on it (U unmutes it)"},
	{"snoozed → 16:09", "z snoozed the PR until then: no automatic review or fix loop starts on it (z lifts it)"},
	{"all repos · widget", "the repository scope, as the board's: every repository, or the one magnum factory --repo names (and the rows that name none)"},
	{"all owners · owner alice", "O's owner scope, the board's: every owner (said while the rows span several), or one owner's rows and the rows that name no repository"},
	{`filter "coupon" · 6 hidden`, "the / filter (and the owner scope) hide 6 rows: esc clears the filter, O shows the next owner, after the last every one"},
	{"decisions", "single answers you owe, across all tasks"},
	{"you:", "you are the blocker"},
	{"agent:", "an AI agent is working on it"},
	{"CI:", "GitHub's checks are running or failing"},
	{"alice:, rev-ann:", "that person must act, for example review"},
	{"magnum:", "magnum reviews or reads the PR, or waits for its daemon or a reopen"},
	{"claude-fix:", "what magnum's fixer left you on the PR, from its report (e opens it)"},
	{"reviewers:", "the PR's reviewers must review, approve or settle"},
	{"memory:", "the Mac is short on memory"},
	{"usage:", "an agent plan's limit is reached"},
	{"nothing:", "finished; nobody needs to act"},
	{"memory full: new tasks wait", "new tasks start when memory frees"},
	{"investigate", "agents reproduce, find the cause, read history"},
	{"judge", "an agent weighs the findings and writes the report and its questions"},
	{"critic", "an agent reads a wide plan before coding"},
	{"narrow critic", "an agent reads a narrow plan before coding"},
	{"questions", "agents stopped for your answers"},
	{"reproduction", "the bug must reproduce before the fix"},
	{"coding", "a failing spec first, then the change"},
	{"local review", "magnum's review on this Mac, before the PR"},
	{"pr body", "an agent drafts the PR's description"},
	{"ready", "the ready card waits for your push, send back or drop"},
	{"publish", "the factory pushes the branch and opens the PR"},
	{"FLAGS", "what needs a second look before the push"},
	{"Known", "the local review's notes that do not block, listed in the PR body"},
	{"review unavailable", "the local review did not finish; never read as clean"},
	{"needless", "you flagged a question that the factory did not need to ask"},
	{"ready to push", "committed on this Mac, not on GitHub"},
	{"push + PR", "push the branch, open a PR ready for review"},
	{"you pushed 11:02", "you said y; the factory pushed"},
	{"pushed by your standing rule", "the card recommended the push, and the factory pushed it without your y (push_when_recommended)"},
	{"send back with a note", "the writer tries again with your note"},
	{"drop", "stop, free the copy, keep the branch"},
	{"proof", "the spec failed before the fix, passes after"},
	{"doubts", "what the agents were unsure of or skipped"},
	{"not in the plan", "a changed file the plan did not name"},
	{"recommended", "the factory's pick; its reason is underneath"},
	{"no recommendation", "the evidence favours no answer; you choose"},
	{"ask someone", "post a Jira question; the task waits"},
	{"question 2 of 3", "the second of three questions here"},
	{"head", "the newest commit of your branch"},
	{"queued", "waits for a free copy or memory"},
	{"copy", "the task's own checkout, databases and port"},
	{"step in", "open the real agent pane in herdr"},
}

// factoryKeyHelp are the screen's keys, view by view.
var factoryKeyHelp = []struct {
	title string
	keys  []hint
}{
	{"Home", []hint{{"j k g G", "move"}, {"enter", "the row's card: its decision when it needs you, else its task card; your PR's card on its row"},
		{"a", "the oldest card that needs you, then the next: the red line's oldest first, a task's decision, a PR's card (a on a card goes on)"},
		{"o", "step into the pane the row waits on (asks nothing); magnum's pane on your PR's row and while magnum fixes the PR (y/N to restore a parked one; " +
			"a PR the factory fixes is never restored): the fixer's while it works, the pane of magnum's review while the fix loop waits on magnum's " +
			"re-review of its push (the fixer rests then; with no pane of the review live, o says so and what the review waits for); " +
			"while no agent of the task works and the factory runs something for it (its checks, a copy's setup, its QA server's boot), " +
			"follow that output live in less +F (ctrl-c, then q, comes back)"},
		{"b t", "the row's PR, its Jira issue in the browser (asks nothing)"},
		{"f F K P", "on a row with a PR magnum read, yours or a task's: magnum fixes what is open, fix off (or on again), stop its fix loop, " +
			"merge its parent as the fixer App's bot (the daemon's plan first; y/N)"},
		{"D", "on a row whose factory fix failed to start 3 times in a row because its fix copy's databases could not be reset: " +
			"recreate that copy's databases (its own alone), then retry the fix (y/N)"},
		{"c", "on a row with a PR magnum read, yours or a task's: fix its failed required CI as magnum's fixer, as the board's c " +
			"(the daemon's plan first, then y/N; y starts it bound to the plan)"},
		{"E", "on a row with a PR whose repository has staging servers: deploy to staging (choose, y/N): 1-9 toggle a server, " +
			"a all, enter asks magnum's daemon for its plan, y deploys; the move, offered first, of a PR that waits on your merge, " +
			"changes a migration and is on no staging"},
		{"r R", "on a row with a PR: magnum reviews it now, or afresh in new agent sessions, as the board's r and R (y/N)"},
		{"d", "on a row with a PR: you did on GitHub what its fixer left you, as the board's d (y/N): back to reviewed, no review runs"},
		{"z", "on a row with a PR: snooze its automatic reviews for 2h, or lift the snooze (y/N)"},
		{"M U", "on a row with a PR: mute its automatic reviews, unmute them (y/N); a task's PR's question says what it does to its fix loop"},
		{"T", "on a task's row: talk with its liaison, the agent that explains the task and acts on your word, as magnum factory talk " +
			"(y/N): the daemon starts it or finds it, then you step into its pane; on a task that ended it explains how and records nothing; not on your PR's row"},
		{"/", "filter the rows by key, title, repository or PR number as you type: enter keeps it, esc clears it"},
		{"O", "the owner scope, the board's O: every owner, each one alone (daemon.default_repo's first), every one again; both screens open in the one you left (the walk a ignores it and the filter)"},
		{reportKey, "the fixer's report (claude-fix.md) in the pager, on a row whose fix loop left you items, else QA's summary.md (asks nothing); " +
			heldMergeName + " first while magnum holds a merge of the parent for your y, which P then pushes"},
		{"n", "new task"},
		{nudgeSnoozeKey, "on every view: snooze the nudges (magnum nudge: the voice and the notifications of what waits on you) for 1h (y/N); " +
			"the red line says till when"},
		{logKey, "the action log and the alerts"}, {"?", "this help"}, {settingsKey, "settings"},
		{"m", "mouse on / off"}, {"ctrl+r", "refresh"}, {"q", "quit"}}},
	{"Question card", []hint{{"j k", "move the mark"}, {"1-9", "answer and move on (nothing is sent yet)"},
		{"enter", "take the marked one"}, {"−", "then a digit: the question was needless, and why"},
		{"pgdn pgup", "scroll the question, its context and its example when the pane is too short for them (also ctrl+d, ctrl+u)"},
		{"backspace", "the previous question"}, {"esc", "back, the answers kept"},
		{"o", "on an answer the factory gave from your past answers: override it with the marked option, or your own words (y/N)"},
		{"T", "talk with the task's liaison about the questions, as on home (y/N); your answers here stay"}}},
	{"Recap", []hint{{"y", "send the batch (the one y)"}, {"1-9", "change that answer"}, {"pgdn pgup", "scroll a recap longer than the pane (j k a line, the wheel)"},
		{"esc", "back to the questions"}}},
	{"Call card", []hint{{"", "the decision calls a PR's fixer left you (enter on its row, a walks to it): the finding, the fixer's words, " +
		"its options, then your own reply and won't fix with why; a call the fixer wrote its parts for draws its question, what " +
		"clashes, a box per option (what it means for each person its examples name, its effect and size), the fixer's pick (★) and " +
		"why the call is yours"},
		{"1-9", "reply with that option, as the card draws it, its words whole (nothing is posted yet)"}, {"j k", "move the mark"},
		{"enter", "take the marked one"},
		{filesKey, "on a call drawn in parts: each option's reply whole, as y posts it, and the files and the specs it touches; pgdn pgup " +
			"(j k, the wheel) scroll it, f or esc back to the call"},
		{"b", "the call's thread on GitHub (asks nothing)"}, {reportKey, "the fixer's report in the pager (asks nothing)"},
		{"d", "you did what the fixer left on GitHub: the board's d, back to reviewed, no review (y/N)"},
		{"T", "talk about the calls with the PR's call liaison, as magnum factory talk <owner/name#N> (y/N): the daemon starts " +
			"it or finds it, then you step into its pane; it explains the calls and posts a reply only on your yes there " +
			"(also on the recap; the replies here stay)"},
		{"esc", "back, the replies kept"},
		{"recap", "each reply as it goes out, as you, in its thread: enter asks the PR's daemon for its plan, " +
			"whose words are the y/N; y posts the replies and the fixer builds them; 1-9 change a reply. A recap longer than " +
			"the pane scrolls (pgdn pgup, j k, the wheel), and enter reads on until its end was on screen, the rule saying " +
			"how many lines are left"}}},
	{"Ready card", []hint{{"d", "the diff in the pager"}, {"j k", "move the mark"}, {"1", "push + PR (y/N)"},
		{"2", "send back: a reason's digit, then a note (y/N)"}, {"3", "drop: free the copy, keep the branch (y/N)"},
		{"enter", "the marked one"},
		{knownKey, "send the defects KNOWN lists back to the writer, in one key (y/N names how many; offered when the local review " +
			"left some; not the simplifications, doubts or declined findings)"},
		{reportKey, "the QA run's report (summary.md) in the pager, when QA walked the change (asks nothing)"},
		{"o", "the answers the factory gave from your past answers (ANSWERED FOR YOU), to override one (y/N); offered when it lists some"},
		{"T", "talk with the task's liaison about the card, as on home (y/N)"}}},
	{"Task card", []hint{{"j k", "move"}, {"enter", "the decision card its task waits on: its questions, its ready card"},
		{"r", "retry: it goes on at its stage (y/N, when it can); on a card that offers no retry, the review of its PR, as on home"},
		{"R z M U", "on a card with a PR: a fresh review, snooze, mute, unmute, as on home (y/N)"},
		{acceptQAKey, "accept what QA left you at the task's head: the writer's declines, fixes QA did not walk again, states it could not reach (y/N)"},
		{acceptQAKey, "at the local review's stop: accept the findings the writer declined in its loop, as retry --accept-declined (y/N)"},
		{finishKey, "end its local review now, as magnum factory finish-review: the round in flight finishes, none starts after it (y/N); " +
			"a safe stop goes to the ready card with its open findings under KNOWN, any other waits on you (a task in its local review at work)"},
		{stackKey, "stack it on the task of its repository whose plan shares the most files with its own, as magnum factory stack: its " +
			"base becomes that task's reviewed head, which it merges, and its PR opens on that task's branch once it is pushed (y/N names " +
			"both); on a stacked task's card, undo the stack before its publish (y/N says what its branch keeps)"},
		{"d", "the diff"},
		{"+ −", "on a published or a done task's card: rate the task, then a digit says why (1 the cause and the fix, 2 how much it changed, " +
			"3 how it followed my words, 4 the tests, 5 the time it took me) and esc skips the reason; asks nothing: rating again stores a new rating"},
		{"T", "talk with the task's liaison, as on home (y/N)"},
		{"x", "drop: stop its agents, free its copy, keep the branch (y/N)"}, {"o", "step into its pane, or follow what the factory runs for it (OUTPUT names it; ctrl-c, then q, comes back); with neither, it says why nothing opens"},
		{"b t", "its PR, its Jira issue in the browser (asks nothing)"},
		{reportKey, "the report of magnum's fixer, when its fix loop left you items, else QA's summary.md where A is offered (asks nothing)"},
		{"f F K", "on a card with a PR: magnum fixes what is open, fix off (or on again), stop its fix loop (y/N)"},
		{"D", "on a card whose factory fix failed to start for its fix copy's databases: recreate them, then retry (y/N), as on home"},
		{"c", "on a card with a PR: fix its failed required CI, as on home (the daemon's plan first; y/N)"},
		{"E", "on a card with a PR and staging servers: deploy to staging (choose, y/N), as on home, offered first where the PR's " +
			"deploy comes before its merge; its deploys show under STAGINGS"},
		{"a", "the next card that needs you (a walk; off one, its first)"},
		{"", "your PR's card has the PR's keys alone: f c F K r R z M U, E (offered first where the PR's deploy comes before its merge), " +
			"d (the board's, as on home), o magnum's pane, b t e, a the next, D as on home; no task to retry, diff or drop"},
		{"esc", "back"}}},
	{"New task", []hint{{"enter", "start (y/N)"}, {"ctrl+j", "a new line (shift+enter too, where the terminal tells it)"},
		{"ctrl+g", "your editor"}, {"tab", "the kind: bug, feature, chore"}, {repoKey, "the repository, when the factory has several"},
		{"esc", "back, the draft kept"},
		{"← → alt+← alt+→", "move a character, a word (ctrl+b ctrl+f, alt+b alt+f); ↑ ↓ a line; home end (ctrl+a ctrl+e) the line's ends, " +
			"alt+< alt+> the text's; ctrl+w alt+d ctrl+u ctrl+k delete a word before, after, to the line's start, end; " +
			"the same keys edit every line you type, the filter's ↑ ↓ excepted"}}},
}

// helpContent is the help's lines at screen width w: the keys, the mouse,
// then the words.
func (m factoryModel) helpContent(w int) []string {
	width := max(w-6, 20)
	lines := []string{m.st.Title.Render("Keys"), m.st.Dim.Render("y only confirms: any other key cancels a question."),
		truncate(m.st.Dim.Render("A plan's question (E P c, enter on a recap): n or esc drops it; any other key holds it and acts as usual."), width)}
	for _, sec := range factoryKeyHelp {
		lines = append(lines, "", m.st.Section.Render(sec.title))
		for _, h := range sec.keys {
			lines = append(lines, truncate(m.st.hints(0, h), width))
		}
	}
	lines = append(lines, "", m.st.Section.Render("Mouse"))
	for _, h := range mouseHelp(false, "opens its card") {
		lines = append(lines, truncate(m.st.hints(0, h), width))
	}
	lines = append(lines, "", m.st.Title.Render("Words"))
	for _, wd := range factoryWords {
		lines = append(lines, truncate(m.st.Label.Render(wd[0])+m.st.Dim.Render("  "+wd[1]), width))
	}
	return lines
}

// logContent is at screen width w what the daemons hold of home's rows
// (daemonLines), the action log's lines, then the alerts, newest first,
// each with its time.
func (m factoryModel) logContent(w int) []string {
	width := max(w-6, 20)
	entries, _ := m.bar.log.snapshot()
	lines := append(m.daemonLines(width), "")
	lines = append(lines, logContent(m.st, m.g, entries, width)...)
	lines = append(lines, "", m.st.Title.Render("Alerts (newest first)"))
	if len(m.data.Alerts) == 0 {
		return append(lines, m.st.Dim.Render("no alerts yet"))
	}
	for _, a := range m.data.Alerts {
		line := m.st.Dim.Render(a.At.Local().Format("15:04:05")) + " " + cleanText(a.Text)
		lines = append(lines, ansi.Truncate(line, width, "…"))
	}
	return lines
}
