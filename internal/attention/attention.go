// Package attention explains why a PR needs the user. The engine stores the
// error that sent a PR to needs_attention as it came: often a chain of
// contexts ending in a command's whole output (a 300-line Ruby build log, a
// git transcript), whose first line says nothing useful. Explain turns that
// text into a stage, the one line of the output that names the cause, a
// one-line summary and the next step, so every screen can say why in a line
// and what to do in another. It is pure text work, so rows written before it
// existed are explained too.
package attention

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/textx"
)

// Kinds: why the engine parked the PR (engine needsAttention's why).
const (
	KindFailed        = "failed"          // setup failed maxAttempts times on one head
	KindOverloaded    = "overloaded"      // the agent API stayed overloaded
	KindBlocked       = "blocked"         // the judge reported a blocker or waits on a dialog
	KindNoReview      = "needs_attention" // the judge posted nothing after a nudge, or its result was inconsistent
	KindIdentityError = "identity_error"  // the judge's identity check failed
	KindIdentityLeak  = "identity_leak"   // a review with the run's marker came from another login
	// KindFix: the fix job (a fixer fixing magnum's findings on the
	// operator's PR) needs the author: findings it left to them, or a fix
	// run that failed. Its message is the job's sentence ("fix: 2 findings
	// need your call: <report>", "fix run failed: …", "fix guard failed: …",
	// "fix settle failed: …"), with the fixer's report path when it has one,
	// or a call per finding with its thread's link and the report last
	// ("fix: reply fixed in <sha7> in … and resolve it: <url>; …; details:
	// <report>", FixCallsText), which Reason.NeedsYou and Steps carry; or
	// the look's raise of what loops left open ("fix: 2 items the fixer
	// left need you: <url>, <url>", LookRaiseText), which GitHub lifts,
	// with the calls of a fix loop held for you after its links when the
	// loop's own attention still stands (its NeedsYou, and LookLift before
	// their steps).
	KindFix = "fix"
	// KindShellHold: a command keeps one of the PR's shell panes in its slot
	// busy, so nothing switches the slot's checkout, and the hold lasted 15
	// minutes. Its message is the hold's plain reason ("a command magnum did
	// not start keeps the shell pane of review1 busy", "magnum cannot stop
	// its own command in review1: …"); the reconcile looks again every 10
	// minutes and puts the PR back in line once the pane is free.
	KindShellHold = "shell_hold"
	// KindReviewHeld: a strict round's review that asks for a split, a new
	// start or a product decision waits for the operator, who edits it with
	// the judge (T) and posts it (P). Its message is the hold's sentence
	// ("review held: split: …", engine HeldReviewWords). It is no failure:
	// the status comment shows the review in progress.
	KindReviewHeld = "review_held"
	// KindAgentBusy: an agent of a round, fix job or whiteboard job that
	// ended still works or waits on a dialog long after that end, and holds
	// the PR's next round (the engine's busy_stale.go): one at work kept on
	// after its stop key and the stop note, one on a dialog got no key. Its
	// message names the role, the round and what magnum did ("claude-simplify
	// of round 5 still works 51m after the round ended: magnum pressed esc at
	// 10:26 and could not tell it …"); the PR goes back in line by itself once
	// the agent is idle.
	KindAgentBusy = "agent_busy"
)

// Kinds are every kind above: Explain reads each as a message's leading
// "<kind>: ", and the PR board names each in its attention pill.
func Kinds() []string {
	return []string{KindFailed, KindOverloaded, KindBlocked, KindNoReview, KindIdentityError, KindIdentityLeak, KindFix, KindShellHold, KindReviewHeld,
		KindAgentBusy}
}

// OnMagnumsSide reports whether kind (a Reason's Kind) is a failure on
// magnum's side rather than in the PR: a setup or round that failed, the
// agent API overloaded, the judge blocked or stopped without a review, or
// magnum's own identity. The PR status comment tells its author so. The
// fix job's attention (KindFix) asks the author for a call on the
// findings its fixer left, on the operator's own PR, and is not one.
func OnMagnumsSide(kind string) bool {
	switch kind {
	case KindFailed, KindOverloaded, KindBlocked, KindNoReview, KindIdentityError, KindIdentityLeak, KindShellHold, KindAgentBusy:
		return true
	}
	return false
}

// Stages: where the failure happened.
const (
	StageFetch        = "fetch"
	StageWorktree     = "worktree"
	StageCheckout     = "checkout"
	StageDependencies = "dependencies"
	StageAgents       = "agents"
	StageJudge        = "judge"
	StageIdentity     = "identity"
	StageReview       = "review"
	StageFix          = "fix"
)

// SummaryMax bounds Summary and Cause (runes).
const SummaryMax = 160

// Reason is why a PR needs the user, in screen-sized parts.
type Reason struct {
	Kind     string `json:"kind,omitempty"`
	Stage    string `json:"stage"`
	Attempts int    `json:"attempts,omitempty"`
	Head     string `json:"head,omitempty"` // the short sha the attempts were on
	// Step is the configured step that failed (a dependency command), "" when
	// not one.
	Step string `json:"step,omitempty"`
	// Cause is the line of the error that names what went wrong.
	Cause string `json:"cause"`
	// Summary is one line: the stage, the attempts and the cause.
	Summary string `json:"summary"`
	// Fix is the next step, with the PR's reference filled in.
	Fix string `json:"fix"`
	// Steps are Fix's parts, one per line for a detail view, when it has
	// several: a fix job's call per finding its fixer left to the author,
	// then the report ("details: <path>"); Fix joins them with "; ". Empty
	// for a one-part step.
	Steps []string `json:"steps,omitempty"`
	// NeedsYou are the calls of a fix job's message (KindFix): each finding
	// its fixer left to the author with its thread and what to do there.
	// Empty for every other reason, and for a message in the older words.
	NeedsYou []FixCall `json:"needs_you,omitempty"`
	// Tail is the end of the failing command's output, cleaned (at most
	// TailLines lines), for a detail view; empty when there was none.
	Tail []string `json:"tail,omitempty"`
}

// TailLines bounds Reason.Tail.
const TailLines = 8

var (
	attemptsRe = regexp.MustCompile(`^(\d+) attempts on ([0-9a-f]{7,40}): `)
	exitedRe   = regexp.MustCompile(` exited (\d+): `)
	depsStepRe = regexp.MustCompile(`deps [^:]+: (.+?): (?:mise -C|/bin/sh|env )`)
	ansiRe     = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)`)
	// errorLineRe: "configure: error: …", "fatal: …", "ERROR: …", "Error: …".
	errorLineRe = regexp.MustCompile(`(?i)(^|[\s:])(fatal|error)\s*:\s*\S`)
	// failLineRe: lines that name a failure without the error: label.
	failLineRe = regexp.MustCompile(`(?i)\b(denied|not found|cannot|can't|could not|couldn't|failed|refused|timed out|no such|unable to|missing)\b`)
	// noiseRe: lines that are never the cause.
	noiseRe    = regexp.MustCompile(`(?i)(run with --verbose|mise_verbose|^mise error version:|you can inspect the build directory|^please make sure you have the correct access|and the repository exists\.?$|^external command failed|[░█]{3,}|^browserslist: |^(?:npx|pnpm|yarn|bunx?)\b.*\bupdate-browserslist-db@latest$|^why you should do it regularly: |^\s*\d+\s+[\d.]+[kmg]?\s+\d+\s|% total\s+% received)`)
	toolRe     = regexp.MustCompile(`Failed to install (?:core:)?([A-Za-z0-9_-]+)@`)
	toolVerRe  = regexp.MustCompile(`(?m)^mise ([A-Za-z0-9_-]+)@([0-9][0-9A-Za-z.\-]*) `)
	jemallocRe = regexp.MustCompile(`jemalloc requested but not found`)
	sshKeyRe   = regexp.MustCompile(`Permission denied \(publickey\)`)
	// fixReportRe finds the fixer's report in a fix job's message: an
	// absolute path to a .md file.
	fixReportRe = regexp.MustCompile(`/[^\s:;,]+\.md\b`)
	// deadLaunchRes find a launch that never came up holding a role's agent
	// name in a start's error (talkable#11932): herdr refusing the name
	// (agents.StartAgent's "start <agent> in <pane>: herdr agent.start:
	// agent_name_taken"), or the start finding it in another pane (the
	// agents' endedAgentError, "herdr still lists in pane <pane> …; the agent
	// never came up"), each after the engine's "start <role>: ". Groups:
	// role (may be empty), agent, pane.
	// launchRe is a round setup's error for an agent role that did not
	// start (the engine's startRoles: "start <role>: …"), the only error
	// cliChangeRe is read from. Group: the role.
	launchRe = regexp.MustCompile(`^start ([\w.-]+): `)
	// agentBusyRoleRe is the role a KindAgentBusy message names first
	// ("claude-simplify of round 5 still works …"). Group: the role.
	agentBusyRoleRe = regexp.MustCompile(`^([\w.-]+) of `)
	// cliChangeRe is the note CLIChange writes at the end of an error.
	cliChangeRe   = regexp.MustCompile(`; (the [\w.-]+ CLI changed at (?:[A-Z][a-z]{2} \d{1,2} )?\d{2}:\d{2})$`)
	deadLaunchRes = []*regexp.Regexp{
		regexp.MustCompile(`(?:start ([\w.-]+): )?agents: start ([a-z][a-z0-9_-]*) in (\S+): herdr agent\.start: agent_name_taken\b`),
		regexp.MustCompile(`(?:start ([\w.-]+): )?agents: start ([a-z][a-z0-9_-]*): herdr still lists in pane (\S+) the agent of session \d+, which magnum [^;]*; the agent never came up`),
	}
	// heldVolumeRe finds the likely cause a start's error ends with when a
	// launch's wait on a fresh shell timed out on Rex or herdr-core in a
	// pane whose folder is on a volume other than the boot volume (the
	// agents' volumeHint). Groups: the volume, the program, the fix.
	heldVolumeRe = regexp.MustCompile(`; the pane's folder .+? is on (.+?), and macOS may hold (.+?) from reading it until you (allow .+ > Removable Volumes)`)
)

// heldVolume is the cause and the fix of a start whose launch timed out
// while macOS may have held the pane server from reading the pane's folder
// (heldVolumeRe); ok is false for any other chain.
func heldVolume(chain, ref string) (cause, fix string, ok bool) {
	m := heldVolumeRe.FindStringSubmatch(chain)
	if m == nil {
		return "", "", false
	}
	return "macOS may hold " + m[2] + " from reading " + m[1] + ", where the pane's shell starts: the launch timed out",
		m[3] + " (a prompt may be waiting there), then `magnum review " + ref + "`", true
}

// deadLaunch is the cause of a start a launch that never came up refused
// (deadLaunchRes), naming the role, its pane and the agent, and that the
// next retry closes it (agents.StartAgent clears such a launch first); ok
// is false for any other chain.
func deadLaunch(chain string) (string, bool) {
	for _, re := range deadLaunchRes {
		m := re.FindStringSubmatch(chain)
		if m == nil {
			continue
		}
		whose := "the"
		if m[1] != "" {
			whose = "the " + m[1] + "'s"
		}
		return fmt.Sprintf("a dead launch holds %s pane %s (agent %s): closed on the next retry", whose, m[3], m[2]), true
	}
	return "", false
}

// Explain reads why a PR needs the user from the stored error msg (the PR's
// last_error) and kind (the engine's why, "" when unknown: then inferred).
// ref is how the user names the PR (talkable#9992), used in Fix.
func Explain(kind, msg, ref string) Reason {
	text := strings.ReplaceAll(strings.ReplaceAll(msg, "\r\n", "\n"), "\r", "\n")
	text = ansiRe.ReplaceAllString(text, "")
	r := Reason{Kind: kind}
	if m := attemptsRe.FindStringSubmatch(text); m != nil {
		r.Attempts, _ = strconv.Atoi(m[1])
		r.Head = m[2][:min(7, len(m[2]))]
		text = text[len(m[0]):]
		if r.Kind == "" {
			r.Kind = KindFailed
		}
	}
	note := "" // a launch failure's CLIChange, without its "; "
	if m := cliChangeRe.FindStringSubmatchIndex(text); m != nil && launchRe.MatchString(text) {
		note, text = text[m[2]:m[3]], text[:m[0]]
	}
	// "identity_error: …": the engine's event form, and older rows, lead with the kind.
	for _, k := range Kinds() {
		if rest, ok := strings.CutPrefix(text, k+": "); ok {
			text = rest
			if r.Kind == "" {
				r.Kind = k
			}
			break
		}
	}
	chain, output := text, ""
	if loc := exitedRe.FindStringIndex(text); loc != nil {
		chain, output = text[:loc[0]], text[loc[1]:]
	} else if i := strings.IndexByte(text, '\n'); i >= 0 {
		chain, output = text[:i], text[i+1:]
	}
	if _, ok := deadLaunch(chain); ok && r.Kind == "" {
		r.Kind = KindFailed // a setup's refusal, whatever herdr's message says
	}
	if _, _, ok := heldVolume(chain, ref); ok && r.Kind == "" {
		r.Kind = KindFailed // a setup's launch, whatever its words say
	}
	if r.Kind == "" {
		r.Kind = inferKind(chain)
	}
	r.Stage = stageOf(r.Kind, chain)
	if m := depsStepRe.FindStringSubmatch(chain); m != nil {
		r.Step = m[1]
	}
	lines := cleanLines(output)
	r.Tail = lines[max(0, len(lines)-TailLines):]
	if prefix, calls, steps, ok := fixCalls(textx.FirstLine(chain)); ok && r.Kind == KindFix {
		r.NeedsYou, r.Steps = calls, steps
		r.Cause, r.Fix = fixCallsCause(prefix, calls, steps), strings.Join(steps, "; ")
		if next := heldNext(chain, ref); next != "" { // a held merge's, or a dropped one's, with the calls the loop left
			r.Fix = next + "; " + r.Fix
		}
		if LookRaise(chain) { // the look's raise, with the calls a held loop still asks after its items
			r.Fix = LookLift + "; " + r.Fix
		}
	} else {
		r.Cause, r.Fix = cause(r, chain, output, lines, ref)
	}
	r.Cause = clip(r.Cause)
	r.Summary = clip(summary(r))
	if note != "" {
		r.Cause, r.Summary = withNote(r.Cause, note), withNote(r.Summary, note)
	}
	return r
}

// CLIChange is the note the engine ends a launch failure's stored error
// with when the agent CLI of the role that did not start (kind) changed
// shortly before, at at: "; the codex CLI changed at 11:24", with the date
// ("Oct 16 11:24") when at is of an earlier day than now. Explain moves it
// to the end of the reason's Cause and Summary, and reads it only from an
// error of a role's start ("start <role>: …"), so a command's output that
// ends the same way says nothing of a CLI.
func CLIChange(kind string, at, now time.Time) string {
	at, now = at.Local(), now.Local()
	layout := "15:04"
	if y, m, d := at.Date(); y != now.Year() || m != now.Month() || d != now.Day() {
		layout = "Jan 2 15:04"
	}
	return "; the " + kind + " CLI changed at " + at.Format(layout)
}

// LaunchRole is the agent role a round setup's error msg says did not
// start (the engine's "start <role>: …"), whose CLI a CLIChange note may
// name; ok is false for any other error.
func LaunchRole(msg string) (role string, ok bool) {
	m := launchRe.FindStringSubmatch(msg)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// withNote is s clipped to leave room for "; "+note within SummaryMax,
// then the note.
func withNote(s, note string) string {
	return textx.Clip(s, max(0, SummaryMax-utf8.RuneCountInString(note)-2)) + "; " + note
}

// inferKind guesses the engine's why from the message of an older row.
func inferKind(chain string) string {
	l := strings.ToLower(chain)
	switch {
	case strings.HasPrefix(l, "fix run "), strings.HasPrefix(l, "fix guard "), strings.HasPrefix(l, "fix settle "):
		return KindFix // before "blocked": a fixer's run can fail on a blocked agent
	case strings.Contains(l, "identity check failed"):
		return KindIdentityError
	case strings.Contains(l, "carrying the run's marker was posted as"):
		return KindIdentityLeak
	case strings.Contains(l, "blocked"):
		return KindBlocked
	case strings.Contains(l, "overloaded"), strings.Contains(l, "rate limit"):
		return KindOverloaded
	case strings.Contains(l, "checkout in"), strings.Contains(l, "per-pr worktree"), strings.Contains(l, "gitx:"),
		strings.Contains(l, "slots:"), strings.Contains(l, "deps "), strings.Contains(l, "workspace:"):
		return KindFailed
	}
	return KindNoReview
}

// stageOf places the failure.
func stageOf(kind, chain string) string {
	switch kind {
	case KindIdentityError, KindIdentityLeak:
		return StageIdentity
	case KindBlocked:
		return StageJudge
	case KindNoReview, KindOverloaded, KindReviewHeld:
		return StageReview
	case KindFix:
		return StageFix
	case KindAgentBusy:
		return StageAgents
	}
	l := strings.ToLower(chain)
	switch {
	case strings.Contains(l, "deps "), strings.Contains(l, "bundle install"), strings.Contains(l, "pnpm install"),
		strings.Contains(l, "yarn install"), strings.Contains(l, "npm install"):
		return StageDependencies
	case strings.Contains(l, "fetch pr"), strings.Contains(l, "git fetch"), strings.Contains(l, " fetch --no-tags"):
		return StageFetch
	case strings.Contains(l, "per-pr worktree"), strings.Contains(l, "worktree add"):
		return StageWorktree
	case strings.Contains(l, "workspace"), strings.Contains(l, "agents:"), strings.Contains(l, "preflight"):
		return StageAgents
	}
	return StageCheckout
}

// cause finds the line that names what went wrong and the fix for it.
func cause(r Reason, chain, output string, lines []string, ref string) (string, string) {
	retry := fmt.Sprintf("`magnum review %s`", ref)
	generic := "fix the cause, then " + retry + " (or `magnum ignore " + ref + "` to stop reviewing it)"
	if c, ok := deadLaunch(chain); ok {
		return c, "the next retry closes the pane when it shows only a shell and starts the agent in a new one; " + retry +
			" retries now, and `magnum open " + ref + "` shows the pane when it runs something"
	}
	if c, fix, ok := heldVolume(chain, ref); ok {
		return c, fix
	}
	switch r.Kind {
	case KindShellHold:
		return textx.FirstLine(chain), "`magnum open " + ref + "` shows the PR's panes: end the command that keeps the shell pane busy (or wait for magnum's own to end); " +
			"magnum looks again every 10 minutes and reviews the PR once the pane is free"
	case KindAgentBusy:
		open := "`magnum open " + ref + "`"
		if m := agentBusyRoleRe.FindStringSubmatch(chain); m != nil {
			open = "`magnum open " + ref + " --role " + m[1] + "`"
		}
		if strings.Contains(chain, "magnum unpin ") { // the engine's loginWords: a pin or a held slot keeps it
			return textx.FirstLine(chain), "`magnum unpin " + ref + "` hands it back: magnum then restarts the agent and reviews the PR by itself; " +
				open + " shows its pane"
		}
		return textx.FirstLine(chain), open + " shows its pane: end what keeps it busy there (a background shell it left, or the dialog's answer), " +
			"or press esc; magnum puts the PR back in line by itself once the agent is idle"
	case KindBlocked, KindNoReview, KindOverloaded:
		c := strings.TrimSpace(strings.TrimPrefix(textx.FirstLine(chain), "judge blocked:"))
		fix := "`magnum open " + ref + "` shows the judge's pane; fix what it reports, then " + retry
		if r.Kind == KindOverloaded {
			fix = "the agent's API stayed overloaded; " + retry + " retries"
		}
		return c, fix
	case KindIdentityError:
		return strings.TrimSpace(strings.TrimPrefix(textx.FirstLine(chain), "judge identity check failed:")),
			"`magnum identities check` shows what fails; then " + retry
	case KindIdentityLeak:
		return textx.FirstLine(chain), "check that review on GitHub and the identity's token; automation for the watch is paused until `magnum resume`"
	case KindFix:
		return fixCause(textx.FirstLine(chain)), fixRemedy(chain, output, ref)
	case KindReviewHeld:
		return textx.FirstLine(chain), "T on magnum's board edits it with the judge; P posts it"
	}

	all := chain + "\n" + output
	if sshKeyRe.MatchString(all) {
		return "GitHub refused the SSH key (Permission denied (publickey)): the SSH agent served no key",
			"magnum fetches over HTTPS through gh now; " + retry + " retries"
	}
	if m := toolRe.FindStringSubmatch(output); m != nil {
		tool := m[1]
		ver := tool
		if v := toolVerRe.FindStringSubmatch(output); v != nil && v[1] == tool {
			ver = tool + "@" + v[2]
		}
		why := salient(lines)
		c := "mise could not install " + ver + ", which the PR pins"
		if why != "" {
			c += ": " + why
		}
		fix := "make `mise install " + ver + "` work (in any slot), then " + retry + "; `magnum ignore " + ref + "` if the PR is stale"
		if jemallocRe.MatchString(output) {
			fix = "`brew install jemalloc` (mise builds Ruby with jemalloc), then " + retry + "; `magnum ignore " + ref + "` if the PR is stale"
		}
		return c, fix
	}
	if c := salient(lines); c != "" {
		return c, generic
	}
	return lastSegment(chain), generic
}

// salient is the line of a command's output that names the failure
// (failure), else the last line; noise (progress, hints, version banners),
// rake's trailer and the frames of a backtrace never count.
func salient(lines []string) string {
	if c := failure(lines); c != "" {
		return c
	}
	if lines = withoutTrace(lines); len(lines) > 0 {
		return UncaughtError(lines[len(lines)-1])
	}
	return ""
}

// failure is the line that names one: a failed native build's own cause
// (NativeBuildCause), else the first "error:"/"fatal:" line, else the first
// line naming a failure, else a failed rake task's error (AfterAborted); ""
// when lines hold none.
func failure(lines []string) string {
	if c := NativeBuildCause(lines); c != "" {
		return c
	}
	lines = withoutTrace(lines)
	for _, re := range []*regexp.Regexp{errorLineRe, failLineRe} {
		if i := slices.IndexFunc(lines, re.MatchString); i >= 0 {
			return UncaughtError(lines[i])
		}
	}
	return AfterAborted(lines)
}

// withoutTrace is lines without the frames of a backtrace and rake's trailer.
func withoutTrace(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return BacktraceFrame(l) || RakeTrailer(l) })
}

// cleanLines splits a command's output into trimmed, non-blank lines with
// the noise removed; a tool's "mise ruby@3.4.11 " prefix is dropped.
func cleanLines(output string) []string {
	var out []string
	for l := range strings.SplitSeq(output, "\n") {
		l = strings.TrimSpace(l)
		if m := toolVerRe.FindStringSubmatch(l + " "); m != nil && strings.HasPrefix(l+" ", m[0]) {
			l = strings.TrimSpace(l[min(len(m[0]), len(l)):])
		}
		if l == "" || noiseRe.MatchString(l) {
			continue
		}
		out = append(out, l)
	}
	return out
}

// summary is the one-line why.
func summary(r Reason) string {
	switch r.Kind {
	case KindBlocked:
		return "judge blocked: " + r.Cause
	case KindNoReview, KindShellHold, KindReviewHeld, KindAgentBusy:
		return r.Cause // the pipeline's, the hold's or the engine's own sentence
	case KindOverloaded:
		return "agent API overloaded: " + r.Cause
	case KindIdentityError:
		return "identity check failed: " + r.Cause
	case KindIdentityLeak:
		return "identity leak: " + r.Cause
	case KindFix:
		if strings.HasPrefix(r.Cause, "fix ") { // "fix run failed: …"
			return r.Cause
		}
		return "fix: " + r.Cause // the "fix: " Explain took off "fix: 2 findings need your call: …"
	}
	s := r.Stage + " failed"
	if l := stepLabel(r.Step); l != "" {
		s = r.Stage + " (" + l + ") failed"
	}
	if r.Attempts > 0 {
		s += fmt.Sprintf(" %d× on %s", r.Attempts, r.Head)
	}
	return s + ": " + r.Cause
}

// fixCause is a fix job's message line as the cause: a line that would not
// fit Summary ("fix: " in front of it) with the fixer's report path at its
// end (the cap's "5 fix cycles (14 on this PR), 3 findings left: 1 new, ...:
// <path>") loses the path, which fixRemedy names in full, instead of
// having it cut in the middle by clip; a line that fits stays whole.
func fixCause(line string) string {
	if len([]rune(line))+len("fix: ") <= SummaryMax {
		return line
	}
	loc := fixReportRe.FindAllStringIndex(line, -1)
	if len(loc) == 0 || loc[len(loc)-1][1] != len(line) {
		return line
	}
	return strings.TrimRight(line[:loc[len(loc)-1][0]], ": ")
}

// fixRemedy is the next step of a fix job's attention: the fixer's report
// when chain names one, with the fixer named by the report's file name (a
// role's report is <role>.md unless the role sets another output), else
// the fixer's pane; then, when chain counts the calls the fixer left and
// --done would take them (fixDoneFits: no loop's words before them, and
// nothing in output, the lines under chain), `magnum fix --done` for once
// the author did them all; then `magnum fix` for another loop once the
// author answered what it left, and `magnum abort` for a loop still
// running. The look's raise (LookRaise) has neither a report nor a pane,
// and only GitHub lifts it: its remedy is LookLift. A held merge's
// (MergeReady) is its push's y/N (MergeReadyNext), and a dropped one's
// (MergeDropped) a new merge of the parent (MergeDroppedNext).
func fixRemedy(chain, output, ref string) string {
	if next := heldNext(chain, ref); next != "" {
		return next
	}
	if LookRaise(chain) {
		return LookLift + "; `magnum fix --done` does not apply to it"
	}
	who, report := "the fixer", lastReport(chain)
	if report != "" {
		who = strings.TrimSuffix(filepath.Base(report), ".md")
	}
	again := "`magnum fix " + ref + "` runs " + who + " again once you answered what it left; `magnum abort " + ref + "` stops a loop still running"
	if fixDoneFits(chain, output) {
		again = "`magnum fix --done " + ref + "` once you did all it left (back to reviewed, no review runs); " + again
	}
	if report == "" {
		return "`magnum open " + ref + "` shows " + who + "'s pane; " + again
	}
	return "read " + who + "'s report " + report + "; " + again
}

// stepLabel names a step command by its last alternative's first two words:
// "bundle check >/dev/null || bundle install --jobs 4" → "bundle install".
func stepLabel(step string) string {
	parts := strings.FieldsFunc(step, func(r rune) bool { return r == '|' || r == '&' || r == ';' })
	if len(parts) == 0 {
		return ""
	}
	f := strings.Fields(parts[len(parts)-1])
	return strings.Join(f[:min(2, len(f))], " ")
}

// lastSegment is the innermost context of an error chain ("a: b: c" → "c").
func lastSegment(chain string) string {
	chain = textx.FirstLine(chain)
	if i := strings.LastIndex(chain, ": "); i >= 0 && i+2 < len(chain) {
		return chain[i+2:]
	}
	return chain
}

// clip collapses s to one line of single spaces, at most SummaryMax runes.
func clip(s string) string {
	return textx.Clip(strings.Join(strings.Fields(s), " "), SummaryMax)
}
