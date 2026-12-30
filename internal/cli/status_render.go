package cli

// The render half of `magnum status`: the human view of a statusReport and
// of one PR's or slot's detail card. JSON output (--json) keeps the raw
// values; everything printed here that came from outside magnum (PR titles,
// errors, pause details, pane lines) goes through statusSafe first.

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

// statusSafe makes untrusted text (PR titles, errors, pause details, pane
// lines, branch names) safe for one terminal line: control characters,
// including ESC, CR and newlines, become spaces (actClean). limit > 0 also
// cuts the text to that many runes.
func statusSafe(s string, limit int) string {
	s = actClean(s)
	if limit > 0 {
		s = textx.Clip(s, limit)
	}
	return s
}

// statusRender prints the human view.
func statusRender(w io.Writer, r statusReport) {
	statusRenderDaemons(w, r) // status_daemons.go: one line per daemon, a pause or a drain on it
	for _, s := range r.Servers {
		renderServer(w, s) // panes_status.go
	}
	statusRenderHeader(w, r)
	statusRenderSlots(w, r)
	statusRenderManual(w, r)
	statusRenderQueue(w, r)
	for _, warn := range r.Warnings {
		fmt.Fprintf(w, "warning: %s\n", statusSafe(warn, 0))
	}
	if r.Detail != nil {
		fmt.Fprintln(w)
		statusRenderDetail(w, *r.Detail, r.GeneratedAt)
	}
}

// statusRenderHeader prints the daemon, activity, GitHub, rounds, disk,
// memory and pauses lines.
func statusRenderHeader(w io.Writer, r statusReport) {
	now := r.GeneratedAt
	dm := r.Daemon
	daemon := "not running"
	if dm.Running {
		daemon = fmt.Sprintf("running (pid %d", dm.PID)
		if dm.StartedAt != nil {
			daemon += ", up " + tui.HumanDuration(now.Sub(*dm.StartedAt))
		}
		daemon += ")"
	}
	if dm.Systemd != "" { // supervisor.go: a systemd unit off macOS
		daemon += ", systemd " + statusSafe(dm.SystemdUnit+" "+dm.Systemd, 0)
	} else {
		daemon += ", launchd " + statusSafe(dm.Launchd, 0)
	}
	if s := dm.ShellPATH; dm.Running && s != nil {
		daemon += ", " + statusSafe(shellPATHText(*s, now), 0) // daemon_path_retry.go
	}
	fmt.Fprintf(w, "daemon:   %s\n", daemon)
	if h := dm.Hooks; dm.Running && h != nil {
		fmt.Fprintf(w, "hooks:    %s\n", statusHooksText(*h))
	}
	if line := statusHookAgreementText(dm.HookAgreement); line != "" {
		fmt.Fprintf(w, "shadow:   %s\n", line)
	}
	statusShadowRender(w, dm.Shadow)
	statusDeliveriesRender(w, dm.Deliveries) // status_deliveries.go
	if dm.Skew != "" {
		fmt.Fprintf(w, "build:    %s\n", statusSafe(dm.Skew, 0))
	}
	if line := statusPromptsText(dm); line != "" {
		fmt.Fprintf(w, "prompts:  %s\n", statusSafe(line, 0))
	}
	if c := dm.Config; c != nil {
		fmt.Fprintf(w, "config:   %s\n", statusSafe(statusConfigText(*c, now), 0))
	}
	poll := "never"
	if dm.LastPoll != nil {
		poll = inspAgo(now, dm.LastPoll)
	}
	tick := "never"
	if dm.LastTick != nil {
		tick = inspAgo(now, dm.LastTick)
	}
	for _, f := range screenPollsFailing(dm.PollsFailing) {
		poll += ", " + statusSafe(f.Text(now), 0)
	}
	fmt.Fprintf(w, "activity: last poll %s, last tick %s", poll, tick)
	if dm.LastReconcile != nil {
		fmt.Fprintf(w, ", last reconcile %s", inspAgo(now, dm.LastReconcile))
	}
	fmt.Fprintln(w)
	statusRenderGitHub(w, r.GitHub, now)
	if r.Webhooks != nil {
		fmt.Fprintf(w, "webhooks: %s\n", statusWebhooksText(*r.Webhooks, now))
	}
	if r.Codex != nil {
		fmt.Fprintf(w, "codex:    %s\n", statusCodexText(*r.Codex, now))
	}
	if r.Retro != nil {
		fmt.Fprintf(w, "retro:    %s\n", statusRetroText(*r.Retro, now))
	}
	if r.Learn != nil {
		fmt.Fprintf(w, "learn:    %s\n", statusLearnText(*r.Learn, now))
	}
	if r.Notes != nil {
		fmt.Fprintf(w, "notes:    %s\n", statusSafe(r.Notes.Line, 0))
	}
	if a := r.AutoApproved; a != nil {
		fmt.Fprintf(w, "approvals: auto-approved: %d today, %d standing\n", a.Today, a.Standing)
	}
	statusRenderIncidents(w, r.Incidents) // incidents.go
	for _, m := range r.Machine {
		fmt.Fprintf(w, "machine:  %s\n", statusMachineText(m, now))
	}
	fmt.Fprintf(w, "rounds:   %s\n", statusRoundsText(r))
	if len(r.CLIs) > 0 {
		fmt.Fprintf(w, "clis:     %s\n", statusCLIsText(r.CLIs, now))
	}
	for _, n := range r.ToolNotes {
		fmt.Fprintf(w, "tools:    %s\n", statusSafe(n, 0))
	}
	fmt.Fprintf(w, "disk:     %s\n", statusDiskText(r.Disk))
	if r.Memory != nil {
		fmt.Fprintf(w, "memory:   %s\n", statusMemoryText(*r.Memory, now))
	}
	statusRenderRunaways(w, r.RunawayGuard, r.Runaways, now) // status_runaway.go
	for i, pin := range r.Pins {
		label := "          "
		if i == 0 {
			label = "pinned:   "
		}
		fmt.Fprintf(w, "%s%s\n", label, statusPinText(pin, now))
	}
	if len(r.Pauses) == 0 {
		fmt.Fprintf(w, "pauses:   none\n")
		return
	}
	fmt.Fprintf(w, "pauses:\n")
	for _, p := range r.Pauses {
		fmt.Fprintln(w, "  "+statusSafe(p.Scope, 0)+": "+statusPauseText(p, now))
		for _, n := range p.Notes {
			fmt.Fprintf(w, "    %s\n", statusSafe(n, 0))
		}
		if p.Fix != "" {
			fmt.Fprintf(w, "    fix: %s\n", statusSafe(p.Fix, 0))
		}
	}
}

// statusPinText is a pinned line's value: the slot and, in parentheses, the
// PR, what GitHub says of it and for how long the pin has held: "review16
// (talkable#11999, closed 5h ago, pinned 5d)", or, for the hold `magnum
// open` set, until when it holds: "review8 (talkable#12048, open, held by
// open until 03:21)". A pin the events no longer remember has no age; a slot
// without a PR says so.
func statusPinText(p statusPin, now time.Time) string {
	name := p.Slot
	if name == "" {
		name = "no slot"
	}
	var parts []string
	if p.Repo == "" {
		parts = append(parts, "no PR")
	} else {
		parts = append(parts, inspPRLabel(p.Repo, p.Number), statusPinState(p, now))
	}
	switch {
	case p.HeldUntil != nil:
		parts = append(parts, "held by open until "+inspClock(now, *p.HeldUntil))
	case p.PinnedAt != nil:
		parts = append(parts, "pinned "+tui.HumanDuration(now.Sub(*p.PinnedAt)))
	}
	return statusSafe(name+" ("+strings.Join(parts, ", ")+")", 0)
}

// statusPinState is GitHub's state of a pinned PR: "open", or "closed 5h
// ago" / "merged 5h ago" (the time left out when unknown).
func statusPinState(p statusPin, now time.Time) string {
	state := strings.ToLower(p.GHState)
	switch {
	case state == "":
		return "state unknown"
	case p.ClosedAt != nil && state != "open":
		return state + " " + inspAgo(now, p.ClosedAt)
	}
	return state
}

// statusMachineText is a machine line's value: "6 rounds of talkable:
// `bundle exec rspec`: no test database for the worktree (2 with another
// error), last 09:24" (the repository without its owner; the command and
// the newest error are the judge's text, cleaned and cut).
func statusMachineText(m statusMachine, now time.Time) string {
	name := m.Repo
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	s := textx.Count(m.Rounds, "round", "rounds") + " of " + statusSafe(name, 40)
	if cmd := strings.TrimSpace(statusSafe(m.Cmd, 60)); cmd != "" {
		s += ": `" + cmd + "`"
	}
	if msg := strings.TrimSpace(statusSafe(m.Error, 160)); msg != "" {
		s += ": " + msg
	}
	return s + engine.MachineOthers(m.Others) + ", last " + inspClock(now, m.Last)
}

// statusPromptsText is the prompts line's value while a running daemon's
// prompt snapshot is behind the files on disk: when it was taken, how many
// files changed since and which; "" otherwise (the line is left out).
func statusPromptsText(dm statusDaemon) string {
	if !dm.Running || dm.PromptsChanged <= 0 || dm.PromptsLoadedAt == nil {
		return ""
	}
	s := engine.PromptsLine(*dm.PromptsLoadedAt, dm.PromptsChanged)
	if s == "" {
		return ""
	}
	if len(dm.PromptsChangedFiles) > 0 {
		s += " (" + strings.Join(dm.PromptsChangedFiles, ", ") + ")"
	}
	return s + "; they take effect at the next restart"
}

// statusConfigText is the config line's value: the user config changed
// since the daemon started (modified 10:14, or removed), and how the change
// applies: not at all while the daemon refused this very file (it does not
// load: fix it, never restart onto it), the daemon's idle restart a save
// asked for when launchd (off macOS, its systemd unit) runs the daemon, else
// a restart by hand.
func statusConfigText(c statusConfig, now time.Time) string {
	when := "removed"
	if c.ModTime != nil {
		when = "modified " + inspClock(now, *c.ModTime)
	}
	s := inspTilde(c.Path) + " changed since the daemon started (" + when + "); "
	switch {
	case c.Refused != nil:
		return s + "the daemon will not restart on it: it does not load with the build on disk; fix it (`magnum config` shows why)"
	case c.Restart != nil && c.Supervised == nil:
		return s + "the daemon restarts on it when idle (if " + cmp.Or(c.Supervisor, "launchd") + " runs it)"
	case c.Restart != nil && *c.Supervised:
		return s + "the daemon restarts on it when nothing is in flight"
	}
	return s + "applies after a restart: `magnum daemon-restart --when-idle`"
}

// statusGitHubTop is how many ops a GitHub line names; the rest are "…".
const statusGitHubTop = 3

// statusRenderGitHub prints the GitHub line: one line per identity the
// daemon meters, each indented under the first, or the radar's rate budget
// (statusGitHubText) while no record exists.
func statusRenderGitHub(w io.Writer, g statusGitHub, now time.Time) {
	if len(g.Identities) == 0 {
		fmt.Fprintf(w, "github:   %s\n", statusGitHubText(g, now))
		return
	}
	for i, id := range g.Identities {
		label := "          "
		if i == 0 {
			label = "github:   "
		}
		fmt.Fprintf(w, "%s%s\n", label, statusGitHubIdentityText(id, now))
	}
	for _, id := range g.Identities {
		for _, u := range id.Unseen {
			fmt.Fprintf(w, "access:   %s\n", statusSafe(u.Text(id.Identity), 0))
		}
	}
}

// statusGitHubIdentityText is one identity's line: the budget the last call
// told, a run below the floor, what the calls since the window's start
// cost, the costliest ops first, and what the rate-limit windows that have
// not reset spent outside magnum's calls (statusGitHubOutsideText):
//
//	zhuravel 4692/5000, resets 15:00 · since 14:00 1,470 points: round setup 620, settle 300, radar 180, … · 4,412 points outside magnum since 14:30
//
// A budget whose window has ended is not shown as left (no call has updated
// it since). Times are local, as the other lines write them.
func statusGitHubIdentityText(id statusGitHubIdentity, now time.Time) string {
	return statusGitHubSpendText(id, now) + statusGitHubOutsideText(id.Windows, now)
}

// statusGitHubOutsideMin is the least spend outside magnum's calls, summed
// over an identity's windows that have not reset, its github line names.
const statusGitHubOutsideMin = 100

// statusGitHubOutsideText is the github line's end for windows: " · 4,412
// points outside magnum since 14:30", the outside spend summed over those
// that have not reset and since the earliest one's start (an hour before
// its reset: GitHub's windows last an hour), or "" below
// statusGitHubOutsideMin.
func statusGitHubOutsideText(windows []statusGitHubRateWindow, now time.Time) string {
	outside := 0
	var since time.Time
	for _, w := range windows {
		if !w.ResetAt.After(now) {
			continue
		}
		outside += w.Outside
		if start := w.ResetAt.Add(-time.Hour); since.IsZero() || start.Before(since) {
			since = start
		}
	}
	if outside < statusGitHubOutsideMin {
		return ""
	}
	return " · " + textx.Thousands(outside) + " points outside magnum since " + since.Local().Format("15:04")
}

// statusGitHubSpendText is the github line of one identity without what
// was spent outside magnum (statusGitHubIdentityText).
func statusGitHubSpendText(id statusGitHubIdentity, now time.Time) string {
	clock := func(t time.Time) string { return t.Local().Format("15:04") }
	s := statusSafe(id.Identity, 40)
	switch {
	case id.Remaining == nil:
		s += " budget unknown"
	case id.ResetAt != nil && !now.Before(*id.ResetAt):
		s += " reset at " + clock(*id.ResetAt) + " (no call since)"
	default:
		s += " " + strconv.Itoa(*id.Remaining)
		if id.Limit != nil {
			s += "/" + strconv.Itoa(*id.Limit)
		}
		if id.ResetAt != nil {
			s += ", resets " + clock(*id.ResetAt)
		}
	}
	if low := id.Low; low != nil {
		s += fmt.Sprintf(" · below the floor of %d: new work waits until %s", low.Floor, clock(low.Until))
	}
	since := clock(id.WindowStart)
	if id.WindowCalls == 0 && id.WindowPoints == 0 {
		return s + " · no calls since " + since
	}
	s += " · since " + since + " " + textx.Thousands(id.WindowPoints) + " " + textx.Plural(id.WindowPoints, "point", "points")
	if id.WindowRESTCalls > 0 {
		s += ", " + textx.Count(id.WindowRESTCalls, "REST call", "REST calls")
	}
	var ops []string
	for _, op := range id.WindowOps[:min(len(id.WindowOps), statusGitHubTop)] {
		cost := textx.Thousands(op.Points)
		if op.Points == 0 && op.RESTCalls > 0 {
			cost = textx.Thousands(op.RESTCalls) + " REST" // REST calls spend no points
		}
		ops = append(ops, statusSafe(op.Words, 40)+" "+cost)
	}
	if len(ops) == 0 {
		return s
	}
	s += ": " + strings.Join(ops, ", ")
	if len(id.WindowOps) > statusGitHubTop {
		s += ", …"
	}
	return s
}

// statusGitHubText is the GitHub line's value: the rate budget left.
func statusGitHubText(g statusGitHub, now time.Time) string {
	if g.Remaining == nil {
		return "rate budget unknown (no poll yet)"
	}
	budget := strconv.Itoa(*g.Remaining)
	if g.Limit != nil {
		budget += "/" + strconv.Itoa(*g.Limit)
	}
	if g.ResetAt != nil {
		budget += ", resets " + inspAgo(now, g.ResetAt)
	}
	return budget + " points left"
}

// statusCodexText is the codex line's value: the budget used, its window
// and reset, what the [usage] caps do at that level, and the pace since the
// reset (and in the last 24h, when known) with when it reaches the caps.
func statusCodexText(u statusCodexUsage, now time.Time) string {
	s := fmt.Sprintf("%d%% used", u.Percent)
	switch u.WindowMinutes {
	case 0:
	case 7 * 24 * 60:
		s += " of the weekly limit"
	default:
		s += " of the " + tui.HumanDuration(time.Duration(u.WindowMinutes)*time.Minute) + " limit"
	}
	if u.Plan != "" {
		s += " (" + statusSafe(u.Plan, 20) + ")"
	}
	if u.ResetsAt != nil {
		s += ", resets " + inspClock(now, *u.ResetsAt) + " (" + inspAgo(now, u.ResetsAt) + ")"
	}
	pct := float64(u.Percent)
	switch {
	case u.OverruledAt != nil:
		s += "; lifted by magnum resume " + inspClock(now, *u.OverruledAt) + ": the caps wait for Codex's next reading"
	case u.Hard > 0 && pct >= u.Hard && u.HardFallback:
		s += fmt.Sprintf("; at the hard cap %g%%: rounds run without Codex, the judge_fallback judging", u.Hard)
	case u.Hard > 0 && pct >= u.Hard:
		s += fmt.Sprintf("; at the hard cap %g%%: rounds that need Codex pause", u.Hard)
	case u.Soft > 0 && pct >= u.Soft:
		s += fmt.Sprintf("; at the soft cap %g%%: full re-reviews wait", u.Soft)
	case u.Soft > 0 || u.Hard > 0:
		s += fmt.Sprintf("; caps %g%%/%g%%", u.Soft, u.Hard)
	}
	if u.Pace > 0 && (u.Hard <= 0 || pct < u.Hard) {
		s += fmt.Sprintf("; pace %.1fx since the reset", u.Pace)
		if u.Pace24h != nil {
			s += fmt.Sprintf(", %.1fx in the last 24h", *u.Pace24h)
		}
		var reach []string
		if u.SoftAt != nil {
			reach = append(reach, fmt.Sprintf("%g%% %s", u.Soft, inspClock(now, *u.SoftAt)))
		}
		if u.HardAt != nil {
			reach = append(reach, fmt.Sprintf("%g%% %s", u.Hard, inspClock(now, *u.HardAt)))
		}
		switch {
		case len(reach) > 0:
			s += ": " + strings.Join(reach, ", ")
		case u.Soft > 0 || u.Hard > 0:
			s += ": within the window"
		}
	}
	return s + statusWithoutCodexText(u.WithoutCodex, now)
}

// statusWithoutCodexShown is how many of the rounds that ran without Codex
// the codex line names; the JSON has them all.
const statusWithoutCodexShown = 5

// statusWithoutCodexText names the rounds that ran without Codex at the
// hard cap since the reset, newest first: "; 2 rounds ran without Codex
// since the reset: talkable/talkable#5 11:00, talkable/talkable#2 10:00"
// ("" for none).
func statusWithoutCodexText(rounds []statusWithoutCodex, now time.Time) string {
	if len(rounds) == 0 {
		return ""
	}
	what := "1 round ran"
	if len(rounds) > 1 {
		what = strconv.Itoa(len(rounds)) + " rounds ran"
	}
	var names []string
	for _, r := range rounds[:min(len(rounds), statusWithoutCodexShown)] {
		names = append(names, statusSafe(r.PR, 80)+" "+inspClock(now, r.At))
	}
	if more := len(rounds) - len(names); more > 0 {
		names = append(names, fmt.Sprintf("%d more", more))
	}
	return "; " + what + " without Codex since the reset: " + strings.Join(names, ", ")
}

// statusRetroText is the retro line's value: when the last retro finished
// and how it went (with the factory-origin misses it stored, when any),
// then what a job will take, each count left out when it is none: the
// skill editor's misses and declined findings, the notes curation's
// misses (a job the config turns off says so, and what runs it on
// request), and the PRs waiting for the settle delay.
func statusRetroText(ro statusRetro, now time.Time) string {
	s := "never"
	if l := ro.Last; l != nil {
		finished := l.Finished
		if finished.IsZero() {
			finished = l.At
		}
		s = inspAgo(now, &finished) + ", "
		switch {
		case l.Stopped != "":
			s += "stopped: " + statusSafe(l.Stopped, 0)
		default:
			s += textx.Count(l.PRs, "PR", "PRs") + ", " + strconv.Itoa(l.Classified) + " classified"
			if l.Failed > 0 {
				s += ", " + strconv.Itoa(l.Failed) + " failed"
			}
			if l.Factory > 0 {
				s += ", " + textx.Count(l.Factory, "factory-origin miss", "factory-origin misses")
			}
		}
	}
	if in := ro.Inputs; in != nil {
		var editor []string
		if in.EditorMisses > 0 {
			editor = append(editor, textx.Count(in.EditorMisses, "miss", "misses"))
		}
		if in.EditorDeclines > 0 {
			editor = append(editor, textx.Count(in.EditorDeclines, "declined finding", "declined findings"))
		}
		if len(editor) > 0 {
			s += " · " + strings.Join(editor, " and ") + " for the skill editor"
			if ro.EditorOff {
				s += " (off: `magnum learn --propose` runs it)"
			}
		}
		if in.NotesMisses > 0 {
			s += " · " + textx.Count(in.NotesMisses, "miss", "misses") + " for the notes curation"
			if ro.CurationOff {
				s += " (off: `magnum notes <repo> --curate` runs it)"
			}
		}
	}
	if ro.Settling != nil && *ro.Settling > 0 {
		s += " · " + textx.Count(*ro.Settling, "PR waits", "PRs wait") + " for the " + ro.Settle + " settle delay"
	}
	return s
}

// statusHeldWhyRunes clips the reason of a held skill proposal on the
// learn line.
const statusHeldWhyRunes = 200

// statusLearnText is the learn line's value: the newest skill proposal and
// what became of it, the proposals the gate holds for review, the passed
// ones waiting to land, the ones waiting for the gate, and a landed version
// the daemon still has to restart on.
func statusLearnText(l statusLearn, now time.Time) string {
	var parts []string
	if p := l.Last; p != nil {
		parts = append(parts, fmt.Sprintf("last proposal %d %s, made %s", p.ID, p.State, inspAgo(now, &p.Created)))
	}
	if l.Held > 0 {
		s := fmt.Sprintf("%d held for review (`magnum learn --review`", l.Held)
		switch {
		case l.HeldExpires == nil:
		case l.HeldExpires.After(now):
			s += ", expires " + inspAgo(now, l.HeldExpires)
		default: // the daemon's scan expires it
			s += ", expired, waiting for the daemon"
		}
		s += ")"
		if l.HeldWhy != "" {
			s += ": " + textx.Clip(textx.FirstLine(l.HeldWhy), statusHeldWhyRunes)
		}
		parts = append(parts, s)
	}
	if l.Passed > 0 {
		parts = append(parts, fmt.Sprintf("%d passed, waiting to land", l.Passed))
	}
	if l.Gating > 0 {
		parts = append(parts, fmt.Sprintf("%d at the gate", l.Gating))
	}
	if m := l.Restart; m != nil {
		if m.Manual {
			parts = append(parts, fmt.Sprintf("restart needed for skill version %d: `magnum daemon-restart --when-idle`", m.Version))
		} else {
			parts = append(parts, fmt.Sprintf("restarts on skill version %d once nothing is in flight", m.Version))
		}
	}
	return strings.Join(parts, " · ")
}

// statusRoundsText is the rounds line's value: rounds in flight and, when
// herdr was asked, the working agents.
func statusRoundsText(r statusReport) string {
	rounds := fmt.Sprintf("%d/%d active", r.Rounds.Active, r.Rounds.Max)
	if len(r.Rounds.PRs) > 0 {
		rounds += " (" + strings.Join(r.Rounds.PRs, ", ") + ")"
	}
	if ag := r.Agents; ag != nil {
		if ag.HerdrUp {
			rounds += fmt.Sprintf("; working agents: codex %d/%d, claude %d", ag.WorkingCodex, ag.MaxCodex, ag.WorkingClaude)
			for _, k := range ag.WorkingOther {
				rounds += fmt.Sprintf(", %s %d", statusSafe(k.Kind, 0), k.Working)
			}
			if ag.YoursError != "" {
				rounds += "; your herdr session unreachable, its agents not counted"
			}
			if ag.Where != "" {
				rounds += "; panes in " + statusSafe(ag.Where, 0)
			}
		} else {
			rounds += "; " + statusHerdrDown(ag)
		}
	}
	return rounds
}

// statusHerdrDown says that the herdr session of magnum's panes does not
// answer, naming it when known.
func statusHerdrDown(ag *statusAgents) string {
	if ag.Where != "" {
		return statusSafe(ag.Where, 0) + " unreachable"
	}
	if ag.Session == "" {
		return "herdr unreachable"
	}
	return "herdr session " + statusSafe(ag.Session, 0) + " unreachable"
}

// statusCLIsText is the clis line's value: each agent kind's CLI version,
// with when it changed for engine.CLIChangeRecent after a change.
func statusCLIsText(clis []statusCLI, now time.Time) string {
	parts := make([]string, 0, len(clis))
	for _, c := range clis {
		s := statusSafe(c.Kind, 0) + " " + statusSafe(c.Version, 0)
		if c.ChangedWithin(now, engine.CLIChangeRecent) {
			s += " (changed at " + inspClock(now, c.ChangedAt) + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, ", ")
}

// statusDiskText is the disk line's value: free space and the floor.
func statusDiskText(d statusDisk) string {
	switch {
	case d.Error != "":
		return "unknown: " + statusSafe(d.Error, 0)
	case d.FreeBytes > 0:
		disk := fmt.Sprintf("%s free in %s (min %d GB)", tui.HumanBytes(int64(d.FreeBytes)), statusSafe(inspTilde(d.Path), 0), d.MinGB)
		if d.MinGB > 0 && d.FreeBytes < uint64(d.MinGB)<<30 {
			disk += "  LOW: provisioning refused"
		}
		return disk
	}
	return "unknown"
}

// statusMemoryText is the memory line's value: "pressure warn, swap 49.1 of
// 50.0 GB used, 44 agents live (6 working), sampled 20s ago"; a part the
// daemon could not read says so with the sample's cause ("pressure unknown
// (…)", "swap unknown (…)", or "unknown (…)" for both), and the memory hold
// follows ("; new automatic rounds held since 09:17 (warn or critical since
// 09:07)"). On Linux the level says the PSI it came from and the user slice
// against its memory.high follows the swap.
func statusMemoryText(m statusMemory, now time.Time) string {
	why := func(s string) string {
		if c := statusSafe(m.Cause, 240); c != "" {
			return s + " (" + c + ")"
		}
		return s
	}
	var parts []string
	switch {
	case m.Level == engine.MemoryUnknown && m.Swap == nil:
		parts = append(parts, why("unknown"))
	case m.Level == engine.MemoryUnknown:
		parts = append(parts, why("pressure unknown"), m.SwapText())
	case m.Swap == nil:
		parts = append(parts, "pressure "+engine.PressureName(m.Level), why("swap unknown"))
	default:
		parts = append(parts, "pressure "+engine.PressureName(m.Level), m.SwapText())
	}
	if psi := statusSafe(m.PSIText(), 0); psi != "" {
		parts[0] += " (" + psi + ")"
	}
	if slice := statusSafe(m.SliceText(), 0); slice != "" {
		parts = append(parts, slice)
	}
	if m.AgentsLive != nil && m.AgentsWorking != nil {
		parts = append(parts, fmt.Sprintf("%s live (%d working)", textx.Count(*m.AgentsLive, "agent", "agents"), *m.AgentsWorking))
	}
	s := strings.Join(append(parts, "sampled "+inspAgo(now, &m.SampledAt)), ", ")
	if m.Hold != nil {
		s += "; " + m.Hold.Line(now)
	}
	return s
}

// statusRenderSlots prints the SLOTS table.
func statusRenderSlots(w io.Writer, r statusReport) {
	fmt.Fprintf(w, "\nSLOTS\n")
	if len(r.Slots) == 0 {
		fmt.Fprintf(w, "  none (`magnum slots provision` creates the pool)\n")
	} else {
		tw := inspTable(w)
		fmt.Fprintln(tw, "SLOT\tFOLDER\tPR\tSTATE\tDATABASES\tDISK")
		for _, v := range r.Slots {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", statusSafe(v.Slot.Name, 0), statusSafe(inspTilde(v.Slot.Path), 0), statusSlotPR(v),
				statusSlotState(v), statusSlotDBs(v, r.Databases), statusSlotDisk(v))
		}
		tw.Flush()
	}
	if r.Databases && r.OrphanDBs > 0 {
		fmt.Fprintf(w, "  %d orphan databases (see `magnum cleanup --orphans --dry-run`)\n", r.OrphanDBs)
	}
}

// statusRenderManual prints the manual worktrees table (--all).
func statusRenderManual(w io.Writer, r statusReport) {
	if len(r.External) == 0 {
		return
	}
	fmt.Fprintf(w, "\nMANUAL WORKTREES (read-only)\n")
	tw := inspTable(w)
	fmt.Fprintln(tw, "FOLDER\tBRANCH\tPR\tGITHUB\tDATABASES\tAGENTS\tDISK")
	for _, x := range r.External {
		fmt.Fprintln(tw, strings.Join(statusExternalCells(x), "\t"))
	}
	tw.Flush()
	fmt.Fprintf(w, "  PR numbers with ? are guessed from the branch name and may be a Jira key\n")
}

// statusRenderQueue prints the QUEUE, CLOSED-pending and ATTENTION lists.
func statusRenderQueue(w io.Writer, r statusReport) {
	fmt.Fprintf(w, "\nQUEUE (%d)\n", len(r.Queue))
	for _, q := range r.Queue {
		fmt.Fprintf(w, "  %-18s %-17s %s  %s\n", inspPRLabel(q.Repo, q.Number), statusSafe(q.State, 0), statusSafe(q.Next, 0)+statusQueueMarkText(q, r.GeneratedAt),
			statusSafe(q.Title, 50))
	}
	if len(r.Closing) > 0 {
		fmt.Fprintf(w, "\nCLOSED, pending release (%d)\n", len(r.Closing))
		for _, q := range r.Closing {
			fmt.Fprintf(w, "  %-18s %-17s %s\n", inspPRLabel(q.Repo, q.Number), statusSafe(q.State, 0), statusSafe(q.Next, 0))
		}
	}
	if len(r.Attention) > 0 {
		fmt.Fprintf(w, "\nATTENTION (%d)\n", len(r.Attention))
		for _, a := range r.Attention {
			fmt.Fprintf(w, "  %s: %s\n", statusSafe(a.Subject, 0), statusSafe(a.Message, 140))
			if a.Fix != "" {
				fmt.Fprintf(w, "    fix: %s\n", statusSafe(a.Fix, 0))
			}
		}
	}
}

// statusQueueMarkText is what a queue line adds after its wait, as the
// board's row says it: " · snoozed → 18:00" (unless the wait is the snooze)
// and " · 3 open".
func statusQueueMarkText(q statusPRLine, now time.Time) string {
	var s string
	if q.SnoozedUntil != nil && !strings.Contains(q.Next, "snoozed") {
		s += " · snoozed → " + inspClock(now, *q.SnoozedUntil)
	}
	if q.Open > 0 {
		s += fmt.Sprintf(" · %d open", q.Open)
	}
	return s
}

// statusPauseText is a pause's reason with its start, length and end, the
// review requests it holds, and its detail: "lunch since 21:04 (19h ago),
// for 20h until 17:04 (in 1h) · 6 requests held".
func statusPauseText(p statusPause, now time.Time) string {
	s := statusSafe(p.Reason, 0)
	if p.Since != nil {
		s += " since " + inspClock(now, *p.Since) + " (" + inspAgo(now, p.Since) + ")"
		if p.Until != nil && p.Until.After(*p.Since) {
			s += ", for " + tui.HumanDuration(p.Until.Sub(*p.Since))
		}
	}
	if p.Until != nil {
		if p.Until.After(now) {
			s += " until " + inspClock(now, *p.Until) + " (" + inspAgo(now, p.Until) + ")"
		} else {
			s += " (ends on the next tick)"
		}
	}
	if p.Held > 0 {
		s += " · " + textx.Count(p.Held, "request", "requests") + " held"
	}
	if p.Using != "" {
		s += ", using " + statusSafe(p.Using, 0)
	}
	if p.Detail != "" {
		s += " — " + statusSafe(p.Detail, 100)
	}
	return s
}

// statusExternalCells are a manual worktree's FOLDER, BRANCH, PR, GITHUB,
// DATABASES, AGENTS and DISK cells.
func statusExternalCells(x inventory.ExternalView) []string {
	branch := x.Branch
	if x.Detached {
		branch = "(detached " + textx.ShortSHA(x.Head) + ")"
	}
	pr := "-"
	if x.PRNumber > 0 {
		pr = "#" + strconv.Itoa(x.PRNumber)
		if !x.PRConfirmed {
			pr += "?"
		}
	}
	gh := statusSafe(x.GHState, 0)
	if gh == "" {
		gh = "-"
	}
	dbs := "-"
	if n := statusCountPresent(x.Databases); n > 0 {
		dbs = fmt.Sprintf("%d %s", n, inspMB(statusSumMB(x.Databases)))
	}
	agentsCell := "-"
	if len(x.Agents) > 0 {
		var names []string
		for _, a := range x.Agents {
			names = append(names, a.Agent+":"+string(a.Status))
		}
		agentsCell = statusSafe(strings.Join(names, ","), 0)
	}
	disk := "-"
	if x.SizeKB != nil {
		disk = tui.HumanBytes(*x.SizeKB * 1024)
	}
	return []string{statusSafe(inspTilde(x.Path), 0), statusSafe(branch, 40), pr, gh, dbs, agentsCell, disk}
}

func statusSlotPR(v inventory.SlotView) string {
	if v.PR == nil {
		return "-"
	}
	return fmt.Sprintf("#%d %s", v.PR.Number, v.PR.State)
}

func statusSlotState(v inventory.SlotView) string {
	s := v.Slot.State
	var flags []string
	if v.Slot.Pinned {
		flags = append(flags, "pinned")
	}
	if v.Slot.HoldReason != nil {
		flags = append(flags, "hold:"+*v.Slot.HoldReason)
	}
	if v.Slot.DirtySchema {
		flags = append(flags, "dirty_schema")
	}
	if !v.Exists {
		flags = append(flags, "missing")
	}
	flags = append(flags, v.Drift...)
	if len(flags) > 0 {
		s += " [" + statusSafe(strings.Join(inspDedupe(flags), ","), 0) + "]"
	}
	return s
}

func statusSlotDBs(v inventory.SlotView, listed bool) string {
	if len(v.Databases) == 0 {
		return "-"
	}
	if !listed {
		return fmt.Sprintf("%d expected (mysql?)", len(v.Databases))
	}
	expected := 0
	for _, db := range v.Databases {
		if db.Expected {
			expected++
		}
	}
	return fmt.Sprintf("%d/%d %s", statusCountPresent(v.Databases), expected, inspMB(statusSumMB(v.Databases)))
}

func statusSlotDisk(v inventory.SlotView) string {
	if v.SizeKB == nil {
		return "-"
	}
	return tui.HumanBytes(*v.SizeKB * 1024)
}

func statusCountPresent(dbs []inventory.DBView) int {
	n := 0
	for _, d := range dbs {
		if d.Present {
			n++
		}
	}
	return n
}

func statusSumMB(dbs []inventory.DBView) float64 {
	var s float64
	for _, d := range dbs {
		if d.Present {
			s += d.SizeMB
		}
	}
	return s
}

func inspDedupe(ss []string) []string {
	var out []string
	for _, s := range ss {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// statusRenderFix prints the card's fix line: the PR's fix loop ("cycle 1
// of 3 · claude-fix · started by magnum fix 12:30 · report <path>", with
// what the cycle did to the fixer's conversation after the role when it
// compacted it or started it fresh: "claude-fix · compacted 82% → 31%",
// and that its settle confirms the push while GitHub does not answer:
// "claude-fix · confirming the push of e6c1f37 (GitHub does not answer)"),
// under it the calls of the findings its fixer left to the author when it
// pushed, one per line, and its opt-out of autofix ("off since 12:30, by
// you (on the screen)", a session's with how it ends by itself), the opt-out
// on a line of its own when it has a loop
// too; nothing when it has neither. The calls of a loop that ended are the
// attention's, which its own fix line prints. The factory's loop of a PR it
// fixes reads the same, with its own words after the role for the states
// only it has ("fx-fixer · local review", "· pushing", "· waits in line":
// factoryread.PhaseDoing; a push it confirms says "confirming" as magnum's
// does; a first cycle in line, "· waits in line: it starts when one of 2
// fix loops is free (…)": statusFixLoop.Starts), and a line of its own
// first when it cannot be read, and a line per default its fixers took
// ("default taken at <link>: the fixer took the safer option of your call
// by default; `magnum fix …` picks the other one"). A fixer whose
// pane works with no run of its loop in flight works on your prompt: "claude-fix
// works on your prompt", and, when the PR needs you (waits), "; the attention
// below still waits for you", as the card's why and fix lines go on saying.
// The off line of a loop at work that runs on to its cycle boundary says so
// and names the stop ("…: the loop at work still finishes this cycle and
// pushes; `magnum abort owner/repo#7` stops it now"), and a line per commit
// the factory kept of the PR's fix checkout follows it ("kept: 1 commit on
// no remote as <ref> since 16:28, for at least 14 days and until 14 days
// after the PR closes: `git -C ~/Projects/shop cherry-pick <sha>` takes it"): status_fix_kept.go.
func statusRenderFix(w io.Writer, view *statusFixLoop, off *engine.FixOff, waits bool, now time.Time) {
	label := "  fix:       "
	if view != nil && view.Unread != "" { // the factory's loop: nothing of magnum's in its place
		fmt.Fprintf(w, "%s%s\n", label, statusSafe(view.Unread, 0))
		label = "             "
	}
	if view != nil && view.FixState != nil {
		f := view.FixState
		s := fmt.Sprintf("cycle %d of %d", f.Cycle, f.Cap)
		if f.Role != "" {
			s += " · " + f.Role
		}
		if doing := factoryread.StateDoing(*f); doing != "" && f.Confirm == nil { // the factory's own states
			s += " · " + doing
		}
		if view.Starts != "" { // the factory's first cycle in line
			s += " · waits in line: it starts " + view.Starts
		}
		if f.Context != "" {
			s += " · " + f.Context
		}
		if c := f.Confirming(); c != "" {
			s += " · " + c
		}
		if f.By != "" {
			s += " · started by " + f.By
			if !f.StartedAt.IsZero() {
				s += " " + inspClock(now, f.StartedAt)
			}
		}
		if f.Report != "" {
			s += " · report " + inspTilde(f.Report)
		}
		fmt.Fprintf(w, "%s%s\n", label, statusSafe(s, 0))
		label = "             "
		for _, c := range view.NeedsYou {
			fmt.Fprintf(w, "%s%s\n", label, statusSafe(c.Action, 0))
		}
	}
	if view != nil { // the factory's defaults taken: information, no call of yours
		for _, c := range view.Defaults {
			fmt.Fprintf(w, "%s%s\n", label, statusSafe("default taken at "+c.URL+": "+c.Action, 0))
			label = "             "
		}
	}
	if view != nil && view.OnYourPrompt != "" { // the fixer's pane at work, no loop's run in flight
		s := view.OnYourPrompt + " works on your prompt"
		if waits {
			s += "; the attention below still waits for you"
		}
		fmt.Fprintf(w, "%s%s\n", label, statusSafe(s, 0))
		label = "             "
	}
	if o := off; o != nil {
		s := "off"
		if !o.Since.IsZero() {
			s += " since " + inspClock(now, o.Since)
		}
		s += ", by " + o.Who()
		if ends := o.Ends(func(t time.Time) string { return inspClock(now, t) }); ends != "" {
			s += "; " + ends
		}
		if view != nil && view.OffRuns != "" { // a loop at work runs on to its cycle boundary (status_fix_kept.go)
			s += ": " + view.OffRuns
		}
		fmt.Fprintf(w, "%s%s\n", label, statusSafe(s, 0))
		label = "             "
	}
	if view != nil { // the commits the factory kept of the PR's fix checkout
		for _, k := range view.Kept {
			fmt.Fprintf(w, "%s%s\n", label, statusSafe(statusKeptLine(k, now), 0))
			label = "             "
		}
	}
}

// statusRenderDetail prints one PR's (or slot's) card.
func statusRenderDetail(w io.Writer, d statusDetail, now time.Time) {
	if d.PR == nil {
		if d.Slot != nil {
			fmt.Fprintf(w, "slot %s (%s, %s)\n  folder: %s\n  no PR assigned\n", statusSafe(d.Slot.Slot.Name, 0), d.Slot.Slot.Kind, d.Slot.Slot.State,
				statusSafe(inspTilde(d.Slot.Slot.Path), 0))
			statusRenderDBs(w, d.Slot)
		}
		return
	}
	pr := d.PR
	fmt.Fprintf(w, "%s#%d  %s\n", statusSafe(d.Repo, 0), pr.Number, statusSafe(store.Deref(pr.Title), 0))
	fmt.Fprintf(w, "  url:       %s\n", statusSafe(pr.URL, 0))
	statusRenderMerge(w, d.statusMerge) // status_merge.go: "can I merge?" of your own open PR
	state := fmt.Sprintf("%s (GitHub %s", pr.State, statusSafe(pr.GHState, 0))
	if pr.IsDraft {
		state += ", draft"
	}
	state += ")"
	switch {
	case d.HeldUntil != nil:
		state += ", held by open until " + inspClock(now, *d.HeldUntil)
	case pr.Pinned:
		state += ", pinned"
	}
	if pr.Muted {
		state += ", muted"
	}
	if z := d.Snooze; z != nil {
		state += ", snoozed until " + inspClock(now, z.Until)
		if z.By != "" {
			state += " by " + statusSafe(z.By, 0)
		}
	}
	fmt.Fprintf(w, "  state:     %s\n", state)
	fmt.Fprintf(w, "  next:      %s\n", statusSafe(d.Next, 0))
	statusRenderFix(w, d.Fix, d.FixOff, d.Attention != nil, now)
	if a := d.Attention; a != nil {
		fmt.Fprintf(w, "  why:       %s\n", statusSafe(a.Cause, 0))
		if a.Step != "" {
			fmt.Fprintf(w, "  step:      %s\n", statusSafe(a.Step, 0))
		}
		steps := a.Steps // a fix job's call per finding, then its report
		if len(steps) == 0 {
			steps = []string{a.Fix}
		}
		for i, s := range steps {
			label := "             "
			if i == 0 {
				label = "  fix:       "
			}
			fmt.Fprintf(w, "%s%s\n", label, statusSafe(s, 0))
		}
		for i, l := range a.Tail {
			label := "             "
			if i == 0 {
				label = "  output:    "
			}
			fmt.Fprintf(w, "%s%s\n", label, statusSafe(l, 160))
		}
	} else if e := store.Deref(pr.LastError); e != "" {
		fmt.Fprintf(w, "  error:     %s\n", statusSafe(errorSummary(e), 0))
	}
	author := store.Deref(pr.AuthorLogin)
	if author == "" {
		author = "ghost"
	}
	fmt.Fprintf(w, "  author:    %s; posts as %s\n", statusSafe(author, 0), statusSafe(inspOrDash(pr.Identity), 0))
	head := textx.ShortSHA(pr.HeadSHA)
	if rs := store.Deref(pr.ReviewedSHA); rs != "" {
		head += ", reviewed " + textx.ShortSHA(rs)
		if pr.ReviewedAt != nil {
			head += " " + inspAgo(now, pr.ReviewedAt)
		}
		if ev := store.Deref(pr.LastReviewEvent); ev != "" {
			head += " (" + ev + ")"
		}
	}
	fmt.Fprintf(w, "  head:      %s\n", statusSafe(head, 0))
	if f := d.Findings; f != nil {
		fmt.Fprintf(w, "  findings:  %s\n", statusSafe(findingsSentence(*f), 0))
	}
	if c := d.Evidence; c != nil {
		fmt.Fprintf(w, "  evidence:  %s\n", c.Sentence())
	}
	switch {
	case d.Slot != nil:
		sha := store.Deref(d.Slot.Slot.CheckedOutSHA)
		fmt.Fprintf(w, "  folder:    %s @ %s (slot %s, %s)\n", statusSafe(inspTilde(d.Slot.Slot.Path), 0), inspOrDash(textx.ShortSHA(sha)),
			statusSafe(d.Slot.Slot.Name, 0), d.Slot.Slot.State)
		statusRenderDBs(w, d.Slot)
	case d.LastFolder != "":
		fmt.Fprintf(w, "  folder:    none (last in %s)\n", statusSafe(inspTilde(d.LastFolder), 0))
	default:
		fmt.Fprintf(w, "  folder:    none\n")
	}
	notes := "no"
	if d.Notes {
		notes = "yes"
	}
	fmt.Fprintf(w, "  notes:     %s\n", notes)
	statusRenderSessions(w, d.Sessions)
	statusRenderHistory(w, d.Runs, now, d.isJudge)
	statusRenderTimings(w, d.LastRound)
}

// statusRenderSessions prints the agent sessions table and, under it, each
// session's copy-paste resume command.
func statusRenderSessions(w io.Writer, sessions []statusSession) {
	if len(sessions) == 0 {
		return
	}
	fmt.Fprintf(w, "  sessions:\n")
	tw := inspTable(w)
	for _, s := range sessions {
		status := store.Deref(s.AgentStatus)
		if s.Live != "" {
			status = s.Live
		}
		pane := "-"
		if s.HerdrPaneID != nil {
			pane = "pane " + *s.HerdrPaneID
		}
		fmt.Fprintf(tw, "    %s\t%s\t%s\t%s\t%s\n", statusSafe(actRoleName(s.Role), 0), s.State, statusSafe(inspOrDash(status), 0),
			statusSafe(inspOrDash(store.Deref(s.AgentName)), 0), statusSafe(pane, 0))
	}
	tw.Flush()
	for _, s := range sessions {
		if s.Resume != "" {
			fmt.Fprintf(w, "    %s: %s\n", statusSafe(actRoleName(s.Role), 0), statusSafe(s.Resume, 0))
		}
	}
}

func statusRenderDBs(w io.Writer, v *inventory.SlotView) {
	if v == nil || len(v.Databases) == 0 {
		return
	}
	var parts []string
	for _, db := range v.Databases {
		p := statusSafe(db.Name, 0)
		switch {
		case db.Present:
			p += " " + inspMB(db.SizeMB)
		case db.Expected:
			p += " (missing)"
		}
		parts = append(parts, p)
	}
	fmt.Fprintf(w, "  databases: %s\n", strings.Join(parts, "\n             "))
}

// statusRenderHistory prints one line per round: the judge's verdict plus the
// reviewers' report statuses.
func statusRenderHistory(w io.Writer, runs []store.Run, now time.Time, isJudge func(string) bool) {
	if isJudge == nil {
		isJudge = func(role string) bool { return actIsJudge(nil, role) }
	}
	if len(runs) == 0 {
		fmt.Fprintf(w, "  reviews:   none yet\n")
		return
	}
	type round struct {
		n      int
		judge  []store.Run
		others []store.Run
	}
	var rounds []*round
	byN := map[int]*round{}
	for _, r := range runs {
		rd := byN[r.Round]
		if rd == nil {
			rd = &round{n: r.Round}
			byN[r.Round] = rd
			rounds = append(rounds, rd)
		}
		if isJudge(r.Role) {
			rd.judge = append(rd.judge, r)
		} else {
			rd.others = append(rd.others, r)
		}
	}
	slices.SortFunc(rounds, func(a, b *round) int { return b.n - a.n })
	fmt.Fprintf(w, "  reviews:\n")
	for _, rd := range rounds {
		for _, j := range rd.judge {
			line := fmt.Sprintf("    round %d %-9s %s %-9s", rd.n, j.Kind, textx.ShortSHA(j.TargetSHA), j.State)
			if ev := store.Deref(j.ReviewEvent); ev != "" {
				line += " " + statusSafe(ev, 0)
			} else if oc := store.Deref(j.Outcome); oc != "" {
				line += " " + statusSafe(oc, 0)
			}
			line += "  " + inspAgo(now, &j.CreatedAt)
			if u := store.Deref(j.ReviewURL); u != "" {
				line += "  " + statusSafe(u, 0)
			}
			if e := store.Deref(j.Error); e != "" && j.State == store.RunFailed {
				line += "  (" + statusSafe(e, 80) + ")"
			}
			fmt.Fprintln(w, line)
		}
		if len(rd.others) > 0 {
			var parts []string
			for _, o := range rd.others {
				st := store.Deref(o.Outcome)
				if st == "" {
					st = o.State
				}
				parts = append(parts, statusSafe(actRoleName(o.Role)+" "+st, 0))
			}
			prefix := fmt.Sprintf("    round %d", rd.n)
			if len(rd.judge) > 0 {
				prefix = "     " + strings.Repeat(" ", len(strconv.Itoa(rd.n))+5)
			}
			fmt.Fprintf(w, "%s reviewers: %s\n", prefix, strings.Join(parts, ", "))
		}
	}
}

func inspOrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// findingsSentence is a review summary on one line: the decision (and what
// was posted instead), the findings by priority, the simplifications and the
// earlier findings.
func findingsSentence(f store.ReviewSummary) string {
	decision := map[string]string{store.VerdictBlocking: "request changes", store.VerdictNonBlocking: "comment",
		store.VerdictClean: "approve"}[f.Verdict]
	want := map[string]string{store.VerdictBlocking: "REQUEST_CHANGES", store.VerdictNonBlocking: "COMMENT",
		store.VerdictClean: "APPROVE"}[f.Verdict]
	s := cmp.Or(decision, f.Verdict)
	if f.Event != "" && want != "" && !strings.EqualFold(f.Event, want) {
		s += " (posted as " + strings.ToLower(strings.ReplaceAll(f.Event, "_", " ")) + ")"
	}
	s += fmt.Sprintf(" at %s: P0 %d · P1 %d · P2 %d · P3 %d", textx.ShortSHA(f.SHA), f.Counts[0], f.Counts[1], f.Counts[2], f.Counts[3])
	if f.Simplifications > 0 {
		s += fmt.Sprintf(" · %d simplifications", f.Simplifications)
	}
	if f.Fixed+f.Open+f.Answered > 0 {
		s += fmt.Sprintf("; earlier: %d fixed, %d open, %d answered", f.Fixed, f.Open, f.Answered)
	}
	return s
}

// statusHookAgreementText is the shadow line: how often, per agent kind,
// the agents' own hooks' state agreed with herdr's status at the observe
// passes of the last 24 hours ("claude 93% of 200 readings"), the share cut
// down to a whole percent; "" without a reading.
func statusHookAgreementText(as []agents.HookAgreement) string {
	var parts []string
	for _, a := range as {
		n := a.Agreed + a.Differed
		if n <= 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %d%% of %s", statusSafe(a.Kind, 0), a.Agreed*100/n, textx.Count(n, "reading", "readings")))
	}
	if len(parts) == 0 {
		return ""
	}
	return "the hooks' state agreed with herdr's status at the observe passes of the last 24 h: " + strings.Join(parts, ", ")
}

// statusHooksText is the hooks line: "listening on <socket>: the agents'
// hooks wake their panes", or "off, the daemon polls its agents alone:
// <why>".
func statusHooksText(h engine.DaemonHooks) string {
	if h.Socket != "" {
		return "listening on " + statusSafe(inspTilde(h.Socket), 0) + ": the agents' hooks wake their panes"
	}
	return "off, the daemon polls its agents alone: " + statusSafe(h.Off, 0)
}
