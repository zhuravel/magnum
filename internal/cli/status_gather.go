package cli

// The gather half of `magnum status`: statusGather reads the registry, kv,
// inventory and herdr into a statusReport, one focused function per section.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/inventory"
	"github.com/zhuravel/magnum/internal/launchd"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/systemd"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/usage"
)

var (
	statusQueued  = []string{store.PRQueued, store.PRRereviewPending}
	statusClosing = []string{store.PRClosed, store.PRReleasing}
	statusAttn    = []string{store.PRNeedsAttention, store.PRPaused}
)

// statusGather reads the registry, kv, inventory and herdr into one report.
// Only a store failure is an error; other sources become warnings.
func statusGather(ctx context.Context, d statusDeps, o statusOptions) (statusReport, error) {
	now := time.Now()
	if d.Now != nil {
		now = d.Now()
	}
	r := statusReport{GeneratedAt: now, Pauses: []statusPause{}, Queue: []statusPRLine{}, Closing: []statusPRLine{},
		Attention: []statusAttention{}, Drift: []inventory.Finding{}, Slots: []inventory.SlotView{}, Rounds: statusRounds{PRs: []string{}}}
	kv := statusKV{ctx: ctx, st: d.Store}

	statusGatherDaemon(ctx, d, kv, &r)
	if o.Shadow { // `magnum status` and --json alone: it reads the eval runs' files, and no screen shows it
		r.Daemon.Shadow = statusShadowOf(ctx, d, r.GeneratedAt)
	}
	if o.Deliveries { // `magnum status` and --json alone: no screen shows them
		r.Daemon.Deliveries = statusDeliveriesOf(ctx, d.Store, now)
	}
	statusGatherConfig(ctx, d, &r)  // after the daemon: it needs the daemon's pid and launchd's
	statusGatherGitHub(kv, now, &r) // before the pauses: the budget pause comes first
	statusGatherWebhooks(ctx, d, &r)
	statusGatherUsage(d, kv, &r)
	statusGatherWithoutCodex(ctx, d, &r)
	statusGatherRetro(ctx, d, kv, &r)
	statusGatherLearn(ctx, d, kv, &r)
	statusGatherNotes(ctx, d, &r)
	statusGatherAutoApproved(ctx, d, &r)
	if o.Incidents { // `magnum status` and --json alone: no screen shows them
		statusGatherIncidents(ctx, d, &r) // incidents.go
	}
	statusGatherMachine(ctx, d, &r)
	statusGatherPauses(d, kv, &r)
	statusGatherDisk(d, &r)
	statusGatherMemory(ctx, d, kv, &r)
	statusGatherRunaways(d, &r) // status_runaway.go
	if err := statusGatherPRs(ctx, d, now, &r); err != nil {
		return r, err
	}
	statusGatherAgents(ctx, d, &r)
	statusGatherCLIs(d, kv, &r)
	statusGatherToolNotes(ctx, d, &r)
	if err := statusGatherInventory(ctx, d, o, &r); err != nil {
		return r, err
	}
	statusGatherPins(ctx, d, &r)
	statusGatherControls(ctx, d, &r) // status_daemons.go: each daemon's line, the review's from the daemon block
	statusPanesOfDaemons(ctx, d, &r) // panes_where.go: where each daemon's panes are, and a move of the factory's
	if d.Servers != nil {
		r.Servers = d.Servers(ctx) // panes_status.go
	}
	if o.Ref != "" {
		det, err := statusGatherDetail(ctx, d, r, o.Ref, now)
		if err != nil {
			return r, err
		}
		r.Detail = det
	}
	return r, nil
}

// statusKV reads kv rows for status; a missing, unreadable or malformed row
// is simply absent.
type statusKV struct {
	ctx context.Context
	st  *store.Store
}

func (kv statusKV) get(key string) (string, bool) {
	v, ok, err := kv.st.GetKV(kv.ctx, key)
	if err != nil || !ok {
		return "", false
	}
	return v, true
}

func (kv statusKV) getTime(key string) *time.Time {
	v, ok := kv.get(key)
	if !ok || v == "" {
		return nil
	}
	t, err := store.ParseTime(v)
	if err != nil {
		return nil
	}
	return &t
}

func (kv statusKV) getInt(key string) *int {
	v, ok := kv.get(key)
	if !ok {
		return nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return nil
	}
	return &n
}

// statusGatherDaemon fills the daemon block: pidfile, launchd and the
// daemon's own heartbeat rows.
func statusGatherDaemon(ctx context.Context, d statusDeps, kv statusKV, r *statusReport) {
	if d.DaemonPID != nil {
		if pid, err := d.DaemonPID(); err == nil {
			r.Daemon.PID, r.Daemon.Running = pid, pid > 0
		} else {
			r.Warnings = append(r.Warnings, "daemon pidfile: "+err.Error())
		}
	}
	if d.Systemd != nil {
		statusGatherUnit(ctx, d, r)
	} else {
		r.Daemon.Launchd = "unknown"
		if d.Launchd != nil {
			if info, err := d.Launchd(ctx); err == nil {
				r.Daemon.Launchd, r.Daemon.LaunchdPID = string(info.State), info.PID
			} else {
				r.Warnings = append(r.Warnings, "launchctl: "+err.Error())
			}
		}
	}
	r.Daemon.StartedAt = kv.getTime(store.KVDaemonStartedAt)
	r.Daemon.LastTick = kv.getTime(store.KVDaemonLastTick)
	r.Daemon.TickEnded = kv.getTime(store.KVDaemonTickEnded)
	r.Daemon.LastPoll = kv.getTime(store.KVDaemonLastPoll)
	r.Daemon.LastReconcile = kv.getTime(store.KVDaemonLastReconcile)
	r.Daemon.PollsFailing = statusPollsFailing(d, kv, r.GeneratedAt)
	if v, ok := kv.get(store.KVHerdrUp); ok {
		up := v == "1"
		r.Daemon.HerdrUp = &up
	}
	if v, ok := kv.get(engine.KVDaemonDraining); ok {
		if dr, ok := engine.ParseDrain(v); ok {
			since := dr.Since
			r.Daemon.DrainingSince, r.Daemon.DrainerPID = &since, dr.PID
		}
	}
	if b, ok := engine.ReadDaemonBuild(ctx, d.Store); ok {
		r.Daemon.Build = &b
		if r.Daemon.Running {
			modTime := d.ModTime
			if modTime == nil {
				modTime = engine.FileModTime
			}
			r.Daemon.Skew = engine.SkewNote(b, d.Version, modTime)
		}
	}
	if s, ok := engine.ReadShellPATH(ctx, d.Store); ok {
		r.Daemon.ShellPATH = &s
	}
	if h, ok := engine.ReadDaemonHooks(ctx, d.Store); ok {
		r.Daemon.Hooks = &h
	}
	if a, err := agents.ReadHookAgreement(ctx, d.Store, r.GeneratedAt); err == nil {
		r.Daemon.HookAgreement = a
	}
	r.Daemon.PromptsLoadedAt = kv.getTime(engine.KVPromptsLoadedAt)
	if n := kv.getInt(engine.KVPromptsChanged); n != nil && *n > 0 {
		r.Daemon.PromptsChanged = *n
		if v, _ := kv.get(engine.KVPromptsChangedFiles); v != "" {
			r.Daemon.PromptsChangedFiles = strings.Split(v, ",")
		}
	}
}

// statusGatherUnit fills the daemon block's systemd unit off macOS
// (statusDeps.Systemd): its name, state and main process, "unknown" with a
// warning when systemctl cannot tell.
func statusGatherUnit(ctx context.Context, d statusDeps, r *statusReport) {
	u, err := d.Systemd(ctx)
	r.Daemon.SystemdUnit = u.Name
	if err != nil {
		r.Daemon.Systemd = "unknown"
		r.Warnings = append(r.Warnings, "systemctl: "+err.Error())
		return
	}
	r.Daemon.Systemd, r.Daemon.SystemdPID = u.State(), u.MainPID
}

// statusGatherConfig fills the config line: the user config while its bytes
// differ from the ones the running daemon loaded (engine.KVDaemonConfigSum),
// with the saved config's idle restart (engine.KVConfigRestart) and whether
// launchd runs the daemon (its pid is launchd's job's; off macOS, its
// systemd unit's main process). A file that cannot be read is a warning.
func statusGatherConfig(ctx context.Context, d statusDeps, r *statusReport) {
	dm := &r.Daemon
	path := d.Layout.UserConfig
	if !dm.Running || path == "" {
		return
	}
	loaded, ok := engine.ReadDaemonConfigSum(ctx, d.Store)
	if !ok {
		return
	}
	current := ""
	var modTime *time.Time
	switch data, err := os.ReadFile(path); {
	case err == nil:
		sum := sha256.Sum256(data)
		current = hex.EncodeToString(sum[:])
		if fi, err := os.Stat(path); err == nil {
			mt := fi.ModTime()
			modTime = &mt
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		r.Warnings = append(r.Warnings, "config: "+err.Error())
		return
	}
	if current == loaded {
		return
	}
	c := &statusConfig{Path: path, ModTime: modTime}
	if m, ok := engine.ReadConfigRestart(ctx, d.Store); ok {
		c.Restart = &m
	}
	if ref, ok := engine.ReadConfigRestartRefused(ctx, d.Store); ok && ref.SHA256 == current {
		c.Refused = &ref
	}
	switch {
	case dm.Systemd != "": // supervisor.go: a systemd unit runs it when its main process is the daemon's
		c.Supervisor = systemd.Name
		if dm.Systemd != "unknown" {
			c.Supervised = new(dm.SystemdPID > 0 && dm.SystemdPID == dm.PID)
		}
	case dm.Launchd != string(launchd.Unknown):
		c.Supervised = new(dm.LaunchdPID > 0 && dm.LaunchdPID == dm.PID)
	}
	dm.Config = c
}

// statusGatherPanesMove shows a move of magnum's panes to another herdr
// session, which holds every new round: one that waits (engine.PanesMove)
// is a pause saying on what and why, as is one the config asks for while the
// daemon runs that config; a daemon that does not run it yet holds nothing,
// and a warning says how the move starts. Where the panes are is the
// registry's record (store.KVHerdrPanes), read at each gather: a status
// open across a move (`--watch`, the dashboard) shows no pause once they
// moved, and a warning says that its herdr reads, the App's of Binding, are
// the old session's. Where they are compares as bindings.
func statusGatherPanesMove(d statusDeps, kv statusKV, r *statusReport) {
	panes := d.Binding
	if v, ok := kv.get(store.KVHerdrPanes); ok {
		if s, ok := panesRecorded(v); ok {
			if d.Binding.Socket != "" && !s.Same(d.Binding) {
				r.Warnings = append(r.Warnings, fmt.Sprintf("herdr: magnum's panes moved to %s after this status opened: "+
					"it still reads %s for working agents and panes; reopen it", s.Where(), d.Binding.Where()))
			}
			panes = s
		}
	}
	if raw, ok := kv.get(engine.KVHerdrPanesMove); ok {
		var mv engine.PanesMove
		if json.Unmarshal([]byte(raw), &mv) == nil && !mv.Since.IsZero() {
			r.Pauses = append(r.Pauses, statusPause{Scope: "herdr", Since: &mv.Since,
				Reason: "moving magnum's panes from " + terminal.Between(mv.From, mv.To),
				Detail: panesMoveWait(mv) + "; no new round starts until they move",
				Fix:    "the daemon tries again at each moment with nothing in flight: lift what holds it (`magnum logs` shows herdr.panes_move_waits)"})
			return
		}
	}
	if d.Config == nil {
		return
	}
	to := d.Config.ReviewPanes()
	due := panesMoveDue(panes, to)
	switch {
	case due == "":
	case r.Daemon.Running && r.Daemon.Config == nil:
		r.Pauses = append(r.Pauses, statusPause{Scope: "herdr",
			Reason: "moving magnum's panes from " + terminal.Between(panes, to),
			Detail: "no new round starts; once none is in flight the daemon parks every PR's sessions and restarts in " + to.Name,
			Fix:    "wait for the rounds in flight to end"})
	default:
		r.Warnings = append(r.Warnings, "herdr: "+due+": the daemon moves them once it runs this config (`magnum daemon-restart --drain`)")
	}
}

// statusPollsFailing are the configured watch owners (once each, in any
// case) whose radar calls have failed for engine.PollFailingShown or longer
// at now, the oldest failure first; nil when none.
func statusPollsFailing(d statusDeps, kv statusKV, now time.Time) []statusPollFailing {
	if d.Config == nil {
		return nil
	}
	var out []statusPollFailing
	seen := map[string]bool{}
	for _, w := range d.Config.Watches {
		owner := strings.ToLower(w.Owner)
		if seen[owner] {
			continue
		}
		seen[owner] = true
		v, _ := kv.get(store.KVWatchPoll(owner))
		p, ok := engine.ParseWatchPoll(v)
		if !ok || p.Failing(now) < engine.PollFailingShown {
			continue
		}
		f := statusPollFailing{Watch: w.Owner, Since: p.FailingSince, Error: p.Error}
		if !p.LastOK.IsZero() {
			f.LastOK = &p.LastOK
		}
		out = append(out, f)
	}
	slices.SortStableFunc(out, func(a, b statusPollFailing) int { return a.Since.Compare(b.Since) })
	return out
}

// statusGatherUsage fills the Codex budget the daemon last read (nil when
// it never found a Codex rate-limit snapshot), with the last day's pace only
// next to the window's average.
func statusGatherUsage(d statusDeps, kv statusKV, r *statusReport) {
	pct := kv.getInt(engine.KVUsageCodexPercent)
	if pct == nil {
		return
	}
	u := &statusCodexUsage{Percent: *pct, ResetsAt: kv.getTime(engine.KVUsageCodexResetsAt), ReportedAt: kv.getTime(engine.KVUsageCodexAt),
		OverruledAt: kv.getTime(engine.KVUsageCodexOverruledAt)}
	if w := kv.getInt(engine.KVUsageCodexWindow); w != nil {
		u.WindowMinutes = *w
	}
	u.Plan, _ = kv.get(engine.KVUsageCodexPlan)
	if d.Config != nil {
		u.Soft, u.Hard, u.HardFallback = d.Config.Usage.CodexSoft, d.Config.Usage.CodexHard, d.Config.Usage.CodexHardFallback
	}
	if u.ResetsAt != nil {
		if p, ok := usage.PaceOf(float64(u.Percent), u.WindowMinutes, *u.ResetsAt, r.GeneratedAt); ok && p.Used > 0 {
			u.Pace = math.Round(p.Ratio()*100) / 100
			reach := func(pct float64) *time.Time {
				if at, ok := p.Reach(pct); ok {
					return &at
				}
				return nil
			}
			u.SoftAt, u.HardAt = reach(u.Soft), reach(u.Hard)
			if v, ok := kv.get(engine.KVUsageCodexPace24h); ok {
				if recent, err := strconv.ParseFloat(v, 64); err == nil {
					u.Pace24h = &recent
				}
			}
		}
	}
	r.Codex = u
}

// statusGatherRetro fills the retro: the last one's summary and what the
// jobs that learn from it will take now (engine.CountLearnInputs), and
// which of them the config turns off: the skill editor with [learn] editor
// off, the notes curation with [notes] curate empty. A retro nobody asked
// for (no [learn] enabled, none ever ran), an unreadable summary or a
// failed count is absence, not an error.
func statusGatherRetro(ctx context.Context, d statusDeps, kv statusKV, r *statusReport) {
	ro := &statusRetro{Enabled: d.Config != nil && d.Config.Learn.Enabled}
	if v, ok := kv.get(engine.KVRetroLast); ok {
		var last engine.RetroSummary
		if json.Unmarshal([]byte(v), &last) == nil {
			ro.Last = &last
		}
	}
	if !ro.Enabled && ro.Last == nil {
		return
	}
	if in, err := engine.CountLearnInputs(ctx, d.Store, d.Config, d.Layout); err == nil {
		ro.Inputs = &in
		if d.Config != nil {
			ro.EditorOff, ro.CurationOff = !d.Config.Learn.Editor, len(d.Config.Notes.Curate) == 0
		}
	}
	if d.Config != nil && d.Config.Learn.Settle.Duration > 0 {
		lc, now := d.Config.Learn, r.GeneratedAt
		q := store.RetroQuery{Since: now.Add(-lc.Lookback.Duration), Until: now.Add(-lc.Settle.Duration)}
		if n, err := d.Store.RetroSettling(ctx, q); err == nil && n > 0 {
			ro.Settling, ro.Settle = &n, tui.HumanDuration(lc.Settle.Duration)
		}
	}
	r.Retro = ro
}

// statusGatherLearn fills the self-improving loop's line: the newest
// proposal, the proposals waiting by state and a landed version waiting for
// the restart. A registry that cannot be read is a warning.
func statusGatherLearn(ctx context.Context, d statusDeps, kv statusKV, r *statusReport) {
	l := &statusLearn{}
	if v, ok := kv.get(engine.KVLearnRestart); ok {
		var m engine.LearnRestartMark
		if json.Unmarshal([]byte(v), &m) == nil && m.Version != 0 {
			l.Restart = &m
		}
	}
	ps, err := d.Store.LearnProposals(ctx, nil)
	if err != nil {
		r.Warnings = append(r.Warnings, "learn: "+err.Error())
		return
	}
	if len(ps) > 0 {
		l.Last = &statusLearnLast{ID: ps[0].ID, State: ps[0].State, Created: ps[0].CreatedAt}
	}
	for _, p := range ps { // newest first: the last held one seen is the oldest
		switch p.State {
		case store.LearnHeld:
			l.Held++
			expires := engine.LearnProposalExpires(p)
			l.HeldWhy, l.HeldExpires = p.Reason, &expires
		case store.LearnPassed:
			l.Passed++
		case store.LearnGating:
			l.Gating++
		}
	}
	if l.Last != nil || l.Restart != nil {
		r.Learn = l
	}
}

// statusGatherNotes fills the repository notes in sum (notesOverview): left
// out when no repository has notes; a registry that cannot be read is a
// warning.
func statusGatherNotes(ctx context.Context, d statusDeps, r *statusReport) {
	n := config.DefaultNotes()
	if d.Config != nil {
		n = d.Config.Notes
	}
	rows, err := notesOverview(ctx, d.Layout, d.Store, n)
	if err != nil {
		r.Warnings = append(r.Warnings, "notes: "+err.Error())
	}
	if len(rows) > 0 {
		r.Notes = &statusNotes{Line: notesSummaryLine(rows), Repos: rows}
	}
}

// statusGatherAutoApproved counts the approvals magnum posted as the
// operator today and those standing, when a watch auto-approves or there
// are some.
func statusGatherAutoApproved(ctx context.Context, d statusDeps, r *statusReport) {
	t := r.GeneratedAt.Local()
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	today, err := d.Store.CountAutoApprovedSince(ctx, midnight)
	if err != nil {
		r.Warnings = append(r.Warnings, "auto-approvals: "+err.Error())
		return
	}
	standing, err := d.Store.StandingAutoApprovals(ctx)
	if err != nil {
		r.Warnings = append(r.Warnings, "auto-approvals: "+err.Error())
		return
	}
	if today > 0 || len(standing) > 0 || (d.Config != nil && d.Config.AutoApproves()) {
		r.AutoApproved = &statusAutoApproved{Today: today, Standing: len(standing)}
	}
}

// statusGatherWithoutCodex lists the rounds that started without Codex at
// the hard cap (engine.EventRoundWithoutCodex) since the Codex window began
// (the last 7 days when its length or reset is unknown), newest first; only
// while the daemon recorded a reading.
func statusGatherWithoutCodex(ctx context.Context, d statusDeps, r *statusReport) {
	u := r.Codex
	if u == nil {
		return
	}
	since := r.GeneratedAt.Add(-7 * 24 * time.Hour)
	if u.ResetsAt != nil && u.WindowMinutes > 0 {
		since = u.ResetsAt.Add(-time.Duration(u.WindowMinutes) * time.Minute)
	}
	evs, err := d.Store.EventsOfKindsSince(ctx, since, engine.EventRoundWithoutCodex)
	if err != nil {
		r.Warnings = append(r.Warnings, "rounds without Codex: "+err.Error())
		return
	}
	for _, ev := range slices.Backward(evs) {
		if ev.Subject == nil {
			continue
		}
		pr, ok := strings.CutPrefix(*ev.Subject, "pr:")
		if !ok {
			continue
		}
		u.WithoutCodex = append(u.WithoutCodex, statusWithoutCodex{PR: pr, At: ev.At, Message: ev.Message})
	}
	slices.SortStableFunc(u.WithoutCodex, func(a, b statusWithoutCodex) int { return b.At.Compare(a.At) })
}

// statusGatherMachine groups the review machine's failures the judges
// reported (round.environment) in the last engine.MachineWindow by
// repository and command.
func statusGatherMachine(ctx context.Context, d statusDeps, r *statusReport) {
	evs, err := d.Store.EventsOfKindsSince(ctx, r.GeneratedAt.Add(-engine.MachineWindow), engine.MachineEventKind)
	if err != nil {
		r.Warnings = append(r.Warnings, "review machine failures: "+err.Error())
		return
	}
	for _, g := range engine.MachineGroups(evs) {
		r.Machine = append(r.Machine, statusMachine{Repo: g.Repo, Cmd: g.Cmd, Error: g.Error, Rounds: g.Rounds, Others: g.Others, Last: g.Last})
	}
}

// statusGatherGitHub fills the GitHub rate budget and, while polling waits
// for the reset, the "rate budget low" pause; then the daemon's cost record
// of each identity (engine.KVGitHubCost) with its run of low budget
// (engine.KVGitHubLow, written apart from the record and at once, so an
// identity can have a run before its first record) and, for each identity
// in such a run, the pause the floor makes.
func statusGatherGitHub(kv statusKV, now time.Time, r *statusReport) {
	r.GitHub = statusGitHub{Remaining: kv.getInt(store.KVGHRemaining), Limit: kv.getInt(store.KVGHLimit), ResetAt: kv.getTime(store.KVGHReset)}
	if t := kv.getTime(store.KVGHPollPausedUntil); t != nil && t.After(now) {
		r.GitHub.PollPausedUntil = t
		r.Pauses = append(r.Pauses, statusPause{Scope: "github", Reason: "rate budget low", Until: t,
			Detail: "polling waits for the GitHub rate-limit reset"})
	}
	rows, err := kv.st.KVValues(kv.ctx, engine.KVGitHubCost("*"))
	if err != nil {
		return // as any unreadable row: absent
	}
	lowRows, err := kv.st.KVValues(kv.ctx, engine.KVGitHubLow("*"))
	if err != nil {
		lowRows = nil
	}
	costs := map[string]engine.GitHubCost{}
	for key, v := range rows {
		if c, ok := engine.ParseGitHubCost(v); ok && engine.KVGitHubCost(c.Identity) == key {
			costs[c.Identity] = c
		}
	}
	lows := map[string]engine.GitHubLow{}
	for key, v := range lowRows {
		id, _ := strings.CutPrefix(key, engine.KVGitHubLow(""))
		if l, ok := engine.ParseGitHubLow(v); ok && id != "" {
			lows[id] = l
			if _, ok := costs[id]; !ok {
				costs[id] = engine.GitHubCost{Identity: id}
			}
		}
	}
	window := statusGitHubWindow(now)
	for _, id := range slices.Sorted(maps.Keys(costs)) {
		var low *engine.GitHubLow
		if l, ok := lows[id]; ok {
			low = &l
		}
		r.GitHub.Identities = append(r.GitHub.Identities, statusGitHubOf(costs[id], low, window, now))
	}
	for _, id := range r.GitHub.Identities {
		if low := id.Low; low != nil {
			until := low.Until
			r.Pauses = append(r.Pauses, statusPause{Scope: "github:" + id.Identity, Reason: "budget floor", Until: &until,
				Detail: "new rounds, fix jobs, whiteboards, the retro and notes curations wait; running rounds finish"})
		}
	}
}

// statusGitHubWindow is where the window of the cost shown on the GitHub
// line starts: the current clock hour (GitHub's rate limit resets on its own
// schedule, but the meter counts by clock hour), or the hour before while
// the current one began less than half an hour ago, when it alone would
// show almost nothing.
func statusGitHubWindow(now time.Time) time.Time {
	start := now.UTC().Truncate(time.Hour)
	if now.Sub(start) < 30*time.Minute {
		start = start.Add(-time.Hour)
	}
	return start
}

// statusGitHubOf is one cost record as the report holds it, with its run of
// low budget (nil: none): the budget as the last call told it, the cost of
// the hours from window on and the rate-limit windows. A run whose reset
// passed is over (a daemon that stopped during it never cleared it).
func statusGitHubOf(c engine.GitHubCost, low *engine.GitHubLow, window, now time.Time) statusGitHubIdentity {
	id := statusGitHubIdentity{Identity: c.Identity, Low: low, WindowStart: window, WindowOps: []statusGitHubOp{},
		Hours: append([]engine.GitHubHour{}, c.Hours...), Windows: []statusGitHubRateWindow{}}
	for _, w := range c.Windows {
		id.Windows = append(id.Windows, statusGitHubRateWindow{ResetAt: w.ResetAt, Limit: w.Limit, Used: w.Used, Points: w.Points, Outside: w.Outside()})
	}
	if id.Low != nil && !now.Before(id.Low.Until) {
		id.Low = nil
	}
	if rate := c.Rate; rate != nil {
		remaining, limit, resetAt, seenAt := rate.Remaining, rate.Limit, rate.ResetAt, rate.SeenAt
		id.Remaining, id.Limit, id.ResetAt = &remaining, &limit, &resetAt
		if !seenAt.IsZero() {
			id.SeenAt = &seenAt
		}
	}
	id.Unseen = slices.DeleteFunc(slices.Clone(c.Unseen), func(u engine.GitHubUnseen) bool { return !u.Live(now) })
	total, ops := c.Since(window)
	id.WindowPoints, id.WindowCalls, id.WindowRESTCalls = total.Points, total.Calls, total.RESTCalls
	for _, op := range ops {
		id.WindowOps = append(id.WindowOps, statusGitHubOp{Op: op.Op, Words: engine.GitHubOpWords(op.Op),
			Points: op.Points, Calls: op.Calls, RESTCalls: op.RESTCalls})
	}
	return id
}

// statusGatherPauses lists what holds automation back: the daemon pause,
// per-tool pauses, models limited on their own (sessions use a fallback
// model meanwhile), per-watch identity-leak pauses and unhealthy
// identities.
func statusGatherPauses(d statusDeps, kv statusKV, r *statusReport) {
	if v, _ := kv.get(store.KVDaemonPaused); v == "1" {
		reason, _ := kv.get(store.KVDaemonPausedReason)
		if reason == "" {
			reason = "magnum pause"
		}
		r.Pauses = append(r.Pauses, statusPause{Scope: "daemon", Reason: reason, Until: kv.getTime(store.KVDaemonPausedUntil),
			Since: kv.getTime(engine.KVDaemonPausedAt), Held: store.Deref(kv.getInt(engine.KVDaemonPausedHeld)), Fix: "magnum resume"})
	}
	if since := r.Daemon.DrainingSince; since != nil {
		r.Pauses = append(r.Pauses, statusDrainPause(d, r.Daemon, r.GeneratedAt, *since))
	}
	statusGatherPanesMove(d, kv, r)
	statusGatherWatchPanes(kv.ctx, d, r)          // panes_watches.go: a watch's move of its panes that waits or is due
	if raw, ok := kv.get(engine.KVServices); ok { // engine/services.go: a service of the machine the pools need is down
		for _, rec := range engine.ParseServiceRecords(raw) {
			switch {
			case rec.Period.Stands(): // past the grace: only you can start it
				r.Pauses = append(r.Pauses, statusPause{Scope: "needs you", Reason: rec.Line(r.GeneratedAt),
					Fix: "magnum checks it every minute and goes on by itself once it answers"})
			case rec.Period.InGrace(): // its reviews wait, and nothing needs you yet
				r.Pauses = append(r.Pauses, statusPause{Scope: "held", Reason: rec.HeldLine(r.GeneratedAt)})
			}
		}
	}
	if raw, ok := kv.get(engine.KVSharedSetup); ok { // engine/shared_setup.go: one line for all its slots
		for _, rec := range engine.ParseSharedSetups(raw) {
			if rec.Open() {
				r.sharedSetups = append(r.sharedSetups, rec)
				r.Pauses = append(r.Pauses, statusPause{Scope: "needs you", Reason: rec.Line(r.GeneratedAt), Notes: rec.Operator.Lines(),
					Fix: "fix it once for the pool (its tools, config or base branch), not slot by slot; magnum goes on by itself once one slot passes"})
			}
		}
	}
	if until := kv.getTime(engine.KVInfraPausedUntil); until != nil {
		reason, _ := kv.get(engine.KVInfraPausedReason)
		detail, _ := kv.get(engine.KVInfraPausedDetail)
		r.Pauses = append(r.Pauses, statusPause{Scope: "infra", Reason: strings.TrimSpace("infrastructure failure " + reason),
			Detail: detail, Until: until,
			Fix: "no PR is charged; magnum probes `git ls-remote` and resumes by itself (fix SSH: `ssh-add -l`, or the network), or `magnum resume` to retry now"})
	}
	for _, tool := range rolesAllKinds(d.Config) {
		until := kv.getTime(store.KVToolPausedUntil(tool))
		if until == nil {
			continue
		}
		reason, _ := kv.get(store.KVToolPausedReason(tool))
		detail, _ := kv.get(store.KVToolPausedDetail(tool))
		p := statusPause{Scope: tool, Reason: reason, Detail: detail, Until: until}
		switch {
		case reason == string(agents.HealthLoginRequired):
			p.Fix = rolesLoginCommand(tool) + " (magnum re-checks every minute)"
		case reason == engine.BudgetPauseReason && d.Config != nil && d.Config.Usage.CodexHardFallback:
			p.Fix = "rounds run without Codex while it lasts ([usage] codex_hard_fallback): the judge_fallback judges in a Codex judge's place and the Codex reviewers sit out; " +
				"a watch without a judge_fallback waits, and Codex's roles run again once the Codex budget is below [usage] codex_hard; `magnum resume --tool " + tool + "` lifts it when Codex's reading is stale, as after a switch to another Codex account"
		case reason == engine.BudgetPauseReason:
			p.Fix = "rounds that need " + tool + " resume by themselves once the Codex budget is below [usage] codex_hard (raise it, or set it to 0, to go on); `magnum resume --tool " + tool + "` lifts it when Codex's reading is stale, as after a switch to another Codex account"
		case reason == engine.HooksReviewPauseReason:
			p.Until = nil // it ends when the hooks are trusted; the daemon renews the time every minute
			p.Fix = "run `codex` once in a terminal and choose Trust all: new Codex sessions start once every hook has a trust entry " +
				"(magnum re-checks every minute); `magnum resume --tool " + tool + "` starts new Codex sessions anyway until hooks.json changes again; " +
				codexForgetStep + " (a record of magnum's after it rewrote its own hook)"
		default:
			p.Fix = "wait, or `magnum resume --tool " + tool + "` to retry now"
		}
		r.Pauses = append(r.Pauses, p)
	}
	for _, tool := range rolesAllKinds(d.Config) {
		raw, ok := kv.get(engine.KVKindHold(tool))
		var h engine.KindHold
		if !ok || json.Unmarshal([]byte(raw), &h) != nil {
			continue
		}
		p := statusPause{Scope: tool, Reason: "shared launch failure", Detail: h.Line,
			Fix: "rounds that need " + tool + " run their judge_fallback, or wait; the first round after the hold probes " + tool +
				" and a good probe lifts it, one that dies on its line holds it 15m more; `magnum resume --tool " + tool + "` lifts it now"}
		if h.Until.After(r.GeneratedAt) {
			p.Until = &h.Until
		}
		r.Pauses = append(r.Pauses, p)
	}
	for _, tool := range rolesAllKinds(d.Config) {
		for _, l := range agents.ModelLimits(kv.ctx, kv.st, d.Config, tool, r.GeneratedAt) {
			until := l.Until
			r.Pauses = append(r.Pauses, statusPause{Scope: tool, Reason: l.Model + " limited", Until: &until, Using: l.Using})
		}
	}
	if d.Config == nil {
		return
	}
	seen := map[string]bool{}
	for _, w := range d.Config.Watches {
		owner := strings.ToLower(w.Owner)
		if seen[owner] {
			continue
		}
		seen[owner] = true
		if v, ok := kv.get(store.KVWatchPaused(owner)); ok && v != "" {
			r.Pauses = append(r.Pauses, statusPause{Scope: "watch:" + w.Owner, Reason: "identity leak", Detail: v,
				Fix: "check the leaked review on GitHub, then `magnum resume --watch " + w.Owner + "`"})
		}
	}
	for _, id := range d.Config.Identities {
		check, _ := kv.get(store.KVIdentityCheck(id.Name))
		tickErr, _ := kv.get(store.KVIdentityTickError(id.Name))
		if check != "fail" && tickErr == "" {
			continue
		}
		detail, _ := kv.get(store.KVIdentityError(id.Name))
		if detail == "" {
			detail = tickErr
		}
		r.Pauses = append(r.Pauses, statusPause{Scope: "identity:" + id.Name, Reason: "identity unhealthy", Detail: detail,
			Fix: "magnum identities check --name " + id.Name})
	}
}

// statusGatherDisk fills the free space of the pool volume and the lowest
// free-space floor any pool (or the daemon) demands.
func statusGatherDisk(d statusDeps, r *statusReport) {
	r.Disk.Path = d.DiskPath
	if d.Config != nil {
		r.Disk.MinGB = d.Config.Daemon.MinFreeDiskGB
		for _, p := range d.Config.Pools {
			r.Disk.MinGB = max(r.Disk.MinGB, p.MinFreeDiskGB)
		}
	}
	if d.DiskFree != nil && d.DiskPath != "" {
		if free, err := d.DiskFree(d.DiskPath); err == nil {
			r.Disk.FreeBytes = free
		} else {
			r.Disk.Error = err.Error()
		}
	}
}

// statusGatherMemory reads the daemon's newest memory sample
// (engine.KVMachineMemory) and counts magnum's agents from the registry's
// live sessions (engine.LiveAgents), without asking herdr or ps, and the
// memory hold, also a line that needs you; no sample, no memory line.
func statusGatherMemory(ctx context.Context, d statusDeps, kv statusKV, r *statusReport) {
	raw, ok := kv.get(engine.KVMachineMemory)
	var s engine.MemorySample
	if !ok || json.Unmarshal([]byte(raw), &s) != nil || s.SampledAt.IsZero() {
		return
	}
	m := &statusMemory{MemorySample: s}
	if live, err := d.Store.LiveSessions(ctx); err == nil {
		n, working := engine.LiveAgents(live)
		m.AgentsLive, m.AgentsWorking = &n, &working
	} else {
		r.Warnings = append(r.Warnings, "live sessions: "+err.Error())
	}
	if h, ok := statusMemoryHold(kv); ok { // status_memory_hold.go
		m.Hold = &h
		r.Pauses = append(r.Pauses, statusMemoryHoldPause(h, r.GeneratedAt))
	}
	r.Memory = m
}

// statusGatherPRs buckets the registry's PRs into rounds in flight, the
// queue, the closed-pending-release list and the attention list.
func statusGatherPRs(ctx context.Context, d statusDeps, now time.Time, r *statusReport) error {
	st := d.Store
	repos, err := st.ListRepos(ctx)
	if err != nil {
		return err
	}
	repoByID := map[int64]store.Repo{}
	r.repoNames = map[int64]string{}
	for _, rp := range repos {
		repoByID[rp.ID] = rp
		r.repoNames[rp.ID] = rp.FullName()
	}
	prs, err := st.ListPRs(ctx, store.PRFilter{})
	if err != nil {
		return err
	}
	if d.Config != nil {
		r.Rounds.Max = d.Config.Daemon.MaxConcurrentReviews
	}
	for _, pr := range prs {
		if pr.Pinned {
			r.pinnedPRs = append(r.pinnedPRs, pr)
		}
		repo := repoByID[pr.RepoID].FullName()
		line := statusPRLine{Repo: repo, Number: pr.Number, Title: store.Deref(pr.Title), State: pr.State, Next: statusNextShort(ctx, st, pr, now),
			Forced: pr.Forced, ReviewRequested: pr.ReviewRequested, UpdatedAt: pr.GHUpdatedAt, ActivityAt: pr.Activity(),
			url: pr.URL, author: store.Deref(pr.AuthorLogin), rec: &pr}
		switch {
		case slices.Contains(prInFlight, pr.State):
			r.Rounds.Active++
			label := inspPRLabel(repo, pr.Number)
			if _, ok := statusDeltaCheck(ctx, st, pr); ok {
				label += " (delta check)"
			} else if statusLocalCheck(ctx, st, pr) {
				label += " (local check)"
			}
			r.Rounds.PRs = append(r.Rounds.PRs, label)
		case slices.Contains(statusQueued, pr.State):
			r.Queue = append(r.Queue, line)
		case slices.Contains(statusClosing, pr.State):
			r.Closing = append(r.Closing, line)
		case pr.GHState == store.GHOpen && statusFlaggedHeld(ctx, st, d.Config, pr):
			// Codex flagged it and no fallback judge took over: never reviewed again, so it waits for a
			// review by hand (codex_flag.go).
			ref := inspPRLabel(repo, pr.Number)
			f, _, _ := codexHeldOf(ctx, st, d.Config, pr.ID)
			msg := f.Short()
			if f.Detail != "" {
				msg += ": " + errorSummary(f.Detail)
			}
			r.Attention = append(r.Attention, statusAttention{Subject: ref, Message: msg,
				Fix: "review it by hand; `magnum codex-flag clear " + ref + "` lifts the flag (" + f.Who() + " may block an account it flags)"})
		case slices.Contains(statusAttn, pr.State):
			ref := inspPRLabel(repo, pr.Number)
			msg := pr.State
			fix := "fix the cause, then `magnum review " + ref + "`"
			if why, ok := prAttention(ctx, st, pr, ref); ok {
				msg, fix = why.Summary, why.Fix
			} else if e := store.Deref(pr.LastError); e != "" {
				msg += ": " + errorSummary(e)
			}
			if pr.State == store.PRPaused {
				fix = "resumes with a continue prompt when the tool pause ends"
				if gate := pausedGate(ctx, st, pr); gate != "" {
					msg, fix = "paused: "+gate, "the round goes on once that is over"
				}
			}
			r.Attention = append(r.Attention, statusAttention{Subject: inspPRLabel(repo, pr.Number), Message: msg, Fix: fix})
		}
	}
	statusStalemates(ctx, st, prs, repoByID, r)
	statusOverdue(ctx, st, prs, repoByID, now, r)
	statusQueueMarks(ctx, st, r.Queue, now)
	statusSortQueue(r.Queue)
	fixPRs := make([]fixPR, 0, len(prs))
	for _, pr := range prs {
		fixPRs = append(fixPRs, fixPR{id: pr.ID, repo: repoByID[pr.RepoID].FullName(), number: pr.Number})
	}
	r.fixOwners = fixOwnersOf(ctx, st, d.Layout, d.Config, fixPRs) // fix_owners.go: one read of the factory's registry
	loops, offs := statusFixMarks(ctx, st)
	r.fixLoops, r.fixOffs = statusFactoryMarks(r.fixOwners, prs, repoByID, loops, offs)
	r.heldMerges = statusHeldMerges(ctx, st, d.Layout, prs, repoByID, r.fixOwners)
	if cfg, owned := d.Config, r.fixOwners.owned; cfg != nil {
		r.fixer = func(repo string, prID int64) string {
			if owned[prID] {
				_, login := factoryFixer(cfg, repo)
				return login
			}
			return fixerLogin(cfg, repo)
		}
	}
	if d.Config != nil {
		r.Attention = append(r.Attention, statusMergedUnreviewed(prs, repoByID, d.Config.Board.RecentClosed.Duration, now)...)
	}
	return nil
}

// statusStalemates lists as attention rows the open PRs with threads where
// magnum stopped arguing that the operator has not acted on yet
// (engine.KVPRStalemate, which a review they ask for, a verdict or a mute
// clears), as the board's card names them: the card's words
// (tui.StalemateWhat) and the commands behind its keys. One read of every
// PR's flag.
func statusStalemates(ctx context.Context, st *store.Store, prs []store.PR, repoByID map[int64]store.Repo, r *statusReport) {
	flags, err := st.KVValues(ctx, "pr.*.stalemate")
	if err != nil {
		r.Warnings = append(r.Warnings, "stalemates: "+err.Error())
		return
	}
	for _, pr := range prs {
		v, ok := flags[engine.KVPRStalemate(pr.ID)]
		if !ok || pr.GHState == store.GHMerged || pr.GHState == store.GHClosed { // nothing to decide on a PR that is over
			continue
		}
		urls := prsStalemate(v)
		if len(urls) == 0 {
			continue
		}
		ref := inspPRLabel(repoByID[pr.RepoID].FullName(), pr.Number)
		r.Attention = append(r.Attention, statusAttention{Subject: ref, Message: tui.StalemateWhat(urls),
			Fix: "decide it: `magnum review " + ref + "` has the judge re-decide, `magnum approve " + ref + "` or `magnum request-changes " +
				ref + "` posts your verdict (the board's r, A/C)"})
	}
}

// statusOverdue lists as attention rows the waiting PRs whose round alarm
// went off (engine.KVPROverdue, round_overdue.go): their round has been
// due past [daemon] round_overdue_after and has not started. The row says
// it in the alarm's words; a stall that has not gone off yet, or one left on
// a PR that no longer waits (the daemon ends it at its next tick), is not
// listed. One read of every PR's stall.
func statusOverdue(ctx context.Context, st *store.Store, prs []store.PR, repoByID map[int64]store.Repo, now time.Time, r *statusReport) {
	stalls, err := st.KVValues(ctx, "pr.*.overdue")
	if err != nil {
		r.Warnings = append(r.Warnings, "round alarms: "+err.Error())
		return
	}
	for _, pr := range prs {
		o, ok := engine.ParseOverdue(stalls[engine.KVPROverdue(pr.ID)])
		if !ok || o.Alerted.IsZero() || !slices.Contains(statusQueued, pr.State) {
			continue
		}
		ref := inspPRLabel(repoByID[pr.RepoID].FullName(), pr.Number)
		r.Attention = append(r.Attention, statusAttention{Subject: ref, Message: o.Sentence(now),
			Fix: "`magnum status " + ref + "` and `magnum watch " + ref + "` show what holds it; the alarm ends when the round starts"})
	}
}

// statusFlaggedHeld reports whether Codex flagged pr and no fallback judge
// took its rounds over (codexHeldOf), so it waits for a review by hand.
func statusFlaggedHeld(ctx context.Context, st *store.Store, cfg *config.Config, pr store.PR) bool {
	_, _, ok := codexHeldOf(ctx, st, cfg, pr.ID)
	return ok
}

// statusMergedUnreviewed lists the PRs GitHub merged before magnum reviewed
// their last push (PR.MergedUnreviewed) as attention rows, newest merge first:
// "merged unreviewed at 15:04" (the date added when not today). Only a merge
// (merged_at, else closed_at) within the board's recent_closed window of now
// counts; 0 turns the list off, and a PR with neither time is skipped. There
// is no fix to name: the merge is done, the row says what went unreviewed.
func statusMergedUnreviewed(prs []store.PR, repoByID map[int64]store.Repo, window time.Duration, now time.Time) []statusAttention {
	type merged struct {
		at  time.Time
		row statusAttention
	}
	var found []merged
	for _, pr := range prs {
		if !pr.MergedUnreviewed() {
			continue
		}
		at := store.Deref(pr.MergedAt)
		if at.IsZero() {
			at = store.Deref(pr.ClosedAt)
		}
		if window <= 0 || at.IsZero() || now.Sub(at) > window {
			continue
		}
		found = append(found, merged{at, statusAttention{Subject: inspPRLabel(repoByID[pr.RepoID].FullName(), pr.Number),
			Message: "merged unreviewed at " + inspClock(now, at)}})
	}
	slices.SortStableFunc(found, func(a, b merged) int { return b.at.Compare(a.at) })
	rows := make([]statusAttention, len(found))
	for i, m := range found {
		rows[i] = m.row
	}
	return rows
}

// statusGatherAgents counts the working agent panes herdr reports: those of
// the session of magnum's panes and, while they are in another, yours, as
// max_total_working_codex counts them. The panes' session that does not
// answer is recorded as an error, not a failure, naming it; yours that does
// not is noted and counts none, and yours with no server running has none.
func statusGatherAgents(ctx context.Context, d statusDeps, r *statusReport) {
	if d.Herdr == nil {
		return
	}
	ag := &statusAgents{Session: d.Binding.Name}
	if d.Binding.BackendName() != terminal.BackendHerdr {
		ag.Where = d.Binding.Where() // off herdr: the backend's place, which the text names
	}
	if d.Config != nil {
		ag.MaxCodex = d.Config.Daemon.MaxTotalWorkingCodex
	}
	snap, err := d.Herdr.Snapshot(ctx)
	if err != nil {
		ag.Error = err.Error()
		r.Agents = ag
		return
	}
	ag.HerdrUp = true
	working := snap.Agents
	if d.Yours != nil {
		switch ys, err := d.Yours.Snapshot(ctx); {
		case err == nil:
			working = append(slices.Clone(working), ys.Agents...)
		case !herdr.NoServer(err):
			ag.YoursError = err.Error()
		}
	}
	ag.WorkingCodex = agents.CountWorking(working, agents.KindCodex)
	ag.WorkingClaude = agents.CountWorking(working, agents.KindClaude)
	if d.Config != nil {
		for _, k := range rolesKindNames(d.Config) {
			if k != agents.KindCodex && k != agents.KindClaude {
				ag.WorkingOther = append(ag.WorkingOther, statusKindCount{Kind: k, Working: agents.CountWorking(working, k)})
			}
		}
	}
	r.Agents = ag
}

// statusGatherCLIs reads the CLI version the daemon recorded of each agent
// kind the configured roles use, in their order; a kind it never read is
// left out.
func statusGatherCLIs(d statusDeps, kv statusKV, r *statusReport) {
	if d.Config == nil {
		return
	}
	for _, kind := range rolesKindNames(d.Config) {
		raw, ok := kv.get(engine.KVKindVersion(kind))
		var v engine.KindVersion
		if !ok || json.Unmarshal([]byte(raw), &v) != nil || v.Version == "" {
			continue
		}
		r.CLIs = append(r.CLIs, statusCLI{Kind: kind, KindVersion: v})
	}
}

// statusGatherToolNotes reads what each pool's failed tool trials say
// (slots.ToolNotes); a pool whose records cannot be read is left out.
func statusGatherToolNotes(ctx context.Context, d statusDeps, r *statusReport) {
	if d.Config == nil {
		return
	}
	for _, p := range d.Config.Pools {
		if notes, err := slots.ToolNotes(ctx, d.Store, p); err == nil {
			r.ToolNotes = append(r.ToolNotes, notes...)
		}
	}
}

// statusGatherInventory scans the slots, manual worktrees and databases and
// turns broken, held and unsafe-drift findings into attention rows. A scan
// failure fails status.
func statusGatherInventory(ctx context.Context, d statusDeps, o statusOptions, r *statusReport) error {
	if d.Inventory == nil {
		return nil
	}
	inv, err := d.Inventory.Scan(ctx, inventory.Options{Sizes: o.Sizes, External: o.All, GitHubStates: o.All && !o.NoGitHub})
	if err != nil {
		return err
	}
	r.Slots = inv.Slots
	r.External = inv.External
	r.Databases = inv.DatabasesListed
	r.OrphanDBs = len(inv.OrphanDBs)
	r.Drift = inv.Drift
	r.Warnings = append(r.Warnings, inv.Warnings...)
	for _, sv := range inv.Slots {
		switch {
		case sv.Slot.HoldReason != nil:
			r.Attention = append(r.Attention, statusAttention{Subject: "slot " + sv.Slot.Name,
				Message: "held: " + *sv.Slot.HoldReason, Fix: "check the folder, then `magnum unpin " + strconv.Quote(sv.Slot.Name) + "`"})
		case sv.Slot.State == store.SlotBroken && r.setupShared(sv.Slot): // the shared failure's line says it
		case sv.Slot.State == store.SlotBroken:
			msg := "broken"
			if e := store.Deref(sv.Slot.LastError); e != "" {
				msg += ": " + e
			}
			if note := statusAutoRepairNote(ctx, d, r, sv.Slot); note != "" {
				msg += "; " + note
			}
			r.Attention = append(r.Attention, statusAttention{Subject: "slot " + sv.Slot.Name, Message: msg,
				Fix: "magnum slots repair " + sv.Slot.Name})
		}
	}
	for _, f := range inv.Drift {
		if f.Safe {
			continue
		}
		r.Attention = append(r.Attention, statusAttention{Subject: f.Subject, Message: f.Kind + ": " + f.Message})
	}
	return nil
}

// setupShared reports a slot whose latest failure is an open shared one.
func (r *statusReport) setupShared(sl store.Slot) bool {
	return slices.ContainsFunc(r.sharedSetups, func(s *engine.SharedSetup) bool {
		return s.Pool == sl.RepoFullName && s.Has(sl.Name)
	})
}

// statusAutoRepairNote is what broken slot sl's line says of the daemon's
// own repair of it (engine.AutoRepairNote), from the slot's last automatic
// repair and [daemon] slot_auto_repair_every: "" when the daemon does not
// repair it by itself (the key is 0, no daemon runs, sl is pinned or not a
// slot of a configured pool), and when its record cannot be read.
func statusAutoRepairNote(ctx context.Context, d statusDeps, r *statusReport, sl store.Slot) string {
	if d.Config == nil || !r.Daemon.Running || sl.Kind != store.SlotKindPool || sl.Pinned || d.Config.PoolFor(sl.RepoFullName) == nil {
		return ""
	}
	rec, ok, err := engine.ReadSlotAutoRepair(ctx, d.Store, sl.ID)
	if err != nil {
		return ""
	}
	return engine.AutoRepairNote(rec, ok, d.Config.Daemon.SlotAutoRepairEvery.Duration, r.GeneratedAt)
}

// statusGatherPins lists the pins: the slots pinned or holding a pinned PR,
// then the pinned PRs without a slot, each with its PR's GitHub state and
// when the pin was set (engine.PinnedSince; the age is left out when the
// events no longer remember it), or, for the hold `magnum open` set, when
// it ends (statusHeldUntil).
func statusGatherPins(ctx context.Context, d statusDeps, r *statusReport) {
	since, err := engine.PinnedSince(ctx, d.Store)
	if err != nil {
		since = nil
	}
	holds, _ := engine.OpenHolds(ctx, d.Store)
	pin := func(slot string, pr *store.PR) statusPin {
		p := statusPin{Slot: slot}
		subject := "slot:" + slot
		if pr != nil {
			p.Repo, p.Number, p.GHState = r.repoNames[pr.RepoID], pr.Number, pr.GHState
			if p.GHState == store.GHClosed || p.GHState == store.GHMerged {
				if at := cmp.Or(store.Deref(pr.MergedAt), store.Deref(pr.ClosedAt)); !at.IsZero() {
					p.ClosedAt = &at
				}
			}
			subject = fmt.Sprintf("pr:%s#%d", p.Repo, pr.Number)
			if h, ok := holds[pr.ID]; ok {
				p.HeldUntil = statusHeldUntil(d.Config, h, *pr)
			}
		}
		if at, ok := since[subject]; ok {
			p.PinnedAt = &at
		}
		return p
	}
	listed := map[int64]bool{}
	for _, sv := range r.Slots {
		if !sv.Slot.Pinned && (sv.PR == nil || !sv.PR.Pinned) {
			continue
		}
		if sv.PR != nil {
			listed[sv.PR.ID] = true
		}
		r.Pins = append(r.Pins, pin(sv.Slot.Name, sv.PR))
	}
	for _, pr := range r.pinnedPRs {
		if !listed[pr.ID] {
			r.Pins = append(r.Pins, pin("", &pr))
		}
	}
}

// statusHeldUntil is when h, the hold `magnum open` set on pr, ends
// (engine.OpenHold.End); nil when pr is not pinned (the record holds
// nothing: the daemon drops it).
func statusHeldUntil(cfg *config.Config, h engine.OpenHold, pr store.PR) *time.Time {
	if !pr.Pinned {
		return nil
	}
	var d config.Daemon
	if cfg != nil {
		d = cfg.Daemon
	}
	end := h.End(d, pr.HumanActiveAt)
	return &end
}

// statusSortQueue orders the queue like the dispatcher: forced first, then
// review-requested, then oldest GitHub activity.
func statusSortQueue(q []statusPRLine) {
	flag := func(b bool) int {
		if b {
			return 0
		}
		return 1
	}
	updated := func(l statusPRLine) time.Time {
		if l.UpdatedAt == nil {
			return time.Time{}
		}
		return *l.UpdatedAt
	}
	slices.SortStableFunc(q, func(a, b statusPRLine) int {
		if c := flag(a.Forced) - flag(b.Forced); c != 0 {
			return c
		}
		if c := flag(a.ReviewRequested) - flag(b.ReviewRequested); c != 0 {
			return c
		}
		return updated(a).Compare(updated(b))
	})
}

// statusQueueMarks adds to the queue's lines what the board's row says of
// them besides the wait: a snooze that holds at now and the earlier
// findings magnum's latest review left open when it posted none new.
func statusQueueMarks(ctx context.Context, st *store.Store, queue []statusPRLine, now time.Time) {
	ids := make([]int64, 0, len(queue))
	for _, q := range queue {
		if q.rec != nil {
			ids = append(ids, q.rec.ID)
		}
	}
	sums, _ := st.LastReviewSummaries(ctx, ids) // a read error leaves the marks out
	for i := range queue {
		q := &queue[i]
		if q.rec == nil {
			continue
		}
		if z, ok := statusSnooze(ctx, st, q.rec.ID, now); ok {
			q.SnoozedUntil = &z.Until
		}
		if s, ok := sums[q.rec.ID]; ok && s.Counts == [4]int{} {
			q.Open = s.Open
		}
	}
}

// statusFixMarks are the PRs (by id) with a fix loop of magnum's in either
// phase (an engine.KVPRFix row, readable or not) and the PRs switched out of
// magnum's autofix (an engine.KVPRFixOff row): two queries, whatever the
// number of PRs. A registry that cannot say leaves both nil. The PRs the
// factory fixes are marked by its loop instead (statusFactoryMarks).
func statusFixMarks(ctx context.Context, st *store.Store) (loops, offs map[int64]bool) {
	read := func(glob string, key func(int64) string) map[int64]bool {
		keys, err := st.KVKeys(ctx, glob)
		if err != nil {
			return nil
		}
		out := map[int64]bool{}
		for _, k := range keys {
			var id int64
			if _, err := fmt.Sscanf(k, "pr.%d.", &id); err == nil && key(id) == k {
				out[id] = true
			}
		}
		return out
	}
	return read("pr.*.fix", engine.KVPRFix), read("pr.*.fix_off", engine.KVPRFixOff)
}

// statusFactoryMarks are loops and offs (statusFixMarks', magnum's rows)
// with each of prs the factory fixes (owners) marked by the factory's loop
// in their place: a loop it runs (factoryread.FixLoop.Running) and your
// opt-out of its fixes, so the dashboard's K and F act on what the factory
// runs; magnum's rows of such a PR, from before its flip, mark nothing. A
// factory registry that cannot be read marks none of its PRs.
func statusFactoryMarks(owners fixOwners, prs []store.PR, repos map[int64]store.Repo, loops, offs map[int64]bool) (map[int64]bool,
	map[int64]bool) {
	if len(owners.owned) == 0 {
		return loops, offs
	}
	if loops == nil {
		loops = map[int64]bool{}
	}
	if offs == nil {
		offs = map[int64]bool{}
	}
	for _, pr := range prs {
		loop, factory, _ := owners.of(pr.ID, repos[pr.RepoID].FullName(), pr.Number)
		if !factory {
			continue
		}
		delete(loops, pr.ID)
		delete(offs, pr.ID)
		if loop.Running() {
			loops[pr.ID] = true
		}
		if loop.Off != nil {
			offs[pr.ID] = true
		}
	}
	return loops, offs
}

// statusHeldMerges are the held-merge.diff files of prs' merges held for
// your y, by PR id, for the dashboard's e: magnum's (heldMergeIDs,
// heldMergeDiff by the PR's and its repository's rows), and for a PR the
// factory fixes (owners) the factory's alone (factoryread.FixLoop.HeldDiff).
func statusHeldMerges(ctx context.Context, st *store.Store, layout paths.Layout, prs []store.PR, repos map[int64]store.Repo,
	owners fixOwners) map[int64]string {
	held := heldMergeIDs(ctx, st)
	out := map[int64]string{}
	for _, pr := range prs {
		repo, ok := repos[pr.RepoID]
		if !ok {
			continue
		}
		if loop, factory, _ := owners.of(pr.ID, repo.FullName(), pr.Number); factory {
			if loop.HeldDiff != "" {
				out[pr.ID] = loop.HeldDiff
			}
			continue
		}
		if held[pr.ID] {
			if path := heldMergeDiff(layout, repo.Owner, repo.Name, pr.Number); path != "" {
				out[pr.ID] = path
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// statusSnooze is the PR's snooze when it holds at now.
func statusSnooze(ctx context.Context, st *store.Store, prID int64, now time.Time) (engine.Snooze, bool) {
	v, ok, err := st.GetKV(ctx, engine.KVPRSnooze(prID))
	if err != nil || !ok {
		return engine.Snooze{}, false
	}
	z, ok := engine.ParseSnooze(v)
	return z, ok && z.Active(now)
}

// statusFix is magnum's fix loop of the PR and its opt-out of autofix (an
// opt-out whose row cannot be read is still one, with no time or author);
// nil when it has none or the registry cannot say. statusFixBy reads the
// factory's of a PR it fixes instead.
func statusFix(ctx context.Context, st *store.Store, prID int64) (*engine.FixState, *engine.FixOff) {
	var loop *engine.FixState
	var off *engine.FixOff
	if v, ok, err := st.GetKV(ctx, engine.KVPRFix(prID)); err == nil && ok {
		if f, ok := engine.ParseFixState(v); ok {
			loop = &f
		}
	}
	if v, ok, err := st.GetKV(ctx, engine.KVPRFixOff(prID)); err == nil && ok {
		o, _ := engine.ParseFixOff(v)
		off = &o
	}
	return loop, off
}

// statusFixerPanes are the fixers' panes at work as the card reads them
// (fixer_panes.go): magnum's open sessions while its daemon's last tick
// (r's) holds, and the factory's when it has work of a PR of r, while its
// look holds.
func statusFixerPanes(ctx context.Context, d statusDeps, r statusReport, now time.Time) fixerPanes {
	var tick time.Time
	if r.Daemon.LastTick != nil {
		tick = *r.Daemon.LastTick
	}
	return readFixerPanes(ctx, d.Store, d.Layout, r.fixOwners, magnumClock(d.Config, tick), now)
}

// statusFixBy is the card's fix loop of pr (of repository repo) and its
// opt-out, by who fixes it (owners): for a PR the factory fixes, the
// factory's loop while it runs (as magnum's row would have it, with the
// factory's fixer role: factoryread.FixLoop.State) and your opt-out of its
// fixes, marked Factory, and the words when its loop cannot be read
// (Unread), and the calls it carries while it runs (FixCalls: a reversal it
// goes on beside, which raises nothing on magnum's PR row), and the defaults
// its fixers took (Defaults: information with their threads, whether the
// loop runs or ended); for every other
// PR, magnum's rows (statusFix). Either way the
// calls of an attention that ended a loop are the attention's (why), and
// the owner's fixer at work with no loop at work (panes) works on a prompt
// of yours (OnYourPrompt).
func statusFixBy(ctx context.Context, d statusDeps, owners fixOwners, panes fixerPanes, why *attention.Reason, pr store.PR,
	repo string) (*statusFixLoop, *engine.FixOff) {
	loop, factory, unread := owners.of(pr.ID, repo, pr.Number)
	if !factory {
		row, off := statusFix(ctx, d.Store, pr.ID)
		view := statusFixView(row, why, pr, repo)
		if role := magnumFixer(d.Config, repo); (row == nil || row.Phase != engine.FixPhaseFixing) && panes.byMagnum(pr.ID, role) {
			view = onYourPrompt(view, role)
		}
		statusOffRuns(view, off, repo, pr.Number) // status_fix_kept.go: a loop at work runs on to its cycle boundary
		return view, off
	}
	role, _ := factoryFixer(d.Config, repo)
	var row *engine.FixState
	if loop.Running() || loop.Queued() { // a first cycle in line too: an outside push should wait for it
		st := loop.State(role)
		row = &st
	}
	view := statusFixView(row, why, pr, repo)
	if view != nil && row != nil && len(view.NeedsYou) == 0 && len(row.Carried) > 0 && repo != "" {
		// the calls the loop carries while it runs (a reversal it goes on beside), in its words: none is raised on magnum's row
		view.NeedsYou = engine.FixCalls(*row, pr.URL, fmt.Sprintf("%s#%d", repo, pr.Number))
	}
	if view != nil && loop.Running() && len(loop.Holds) > 0 {
		// a thread the running loop holds for you waits for its end, as `magnum fix --decide`'s refusal says until then
		view.NeedsYou = fixwork.WhileHeld(view.NeedsYou, loop.Holds)
	}
	if view == nil && unread != "" {
		view = &statusFixLoop{}
	}
	if view != nil && view.FixState != nil && loop.Queued() {
		view.Starts = loop.Starts()
	}
	if !loop.Busy() && panes.byFactory(loop.Work, role) {
		view = onYourPrompt(view, role)
	}
	if len(loop.Defaults) > 0 && repo != "" { // the defaults its fixers took, as information with their threads
		if view == nil {
			view = &statusFixLoop{}
		}
		view.Defaults = fixwork.DefaultCalls(loop.Defaults, fmt.Sprintf("%s#%d", repo, pr.Number))
	}
	view = statusKept(view, loop.Look.Kept) // status_fix_kept.go: the commits the factory kept of its fix checkout
	if view != nil {
		view.Factory, view.Unread = true, unread
	}
	statusOffRuns(view, loop.Off, repo, pr.Number)
	return view, loop.Off
}

// onYourPrompt is view (a new one for none) with role's pane at work on a
// prompt of yours.
func onYourPrompt(view *statusFixLoop, role string) *statusFixLoop {
	if view == nil {
		view = &statusFixLoop{}
	}
	view.OnYourPrompt = role
	return view
}

// statusFixView is the card's fix loop of pr, whose repository is repo
// (owner/name): the running loop's row with the calls of the findings its
// fixer left when it pushed (engine.FixCalls, while the loop waits for the
// re-review), else, once the loop ended needing you, the calls of the
// attention reason why; nil when there is neither.
func statusFixView(loop *engine.FixState, why *attention.Reason, pr store.PR, repo string) *statusFixLoop {
	switch {
	case loop != nil:
		var calls []attention.FixCall
		if loop.Phase == engine.FixPhaseReviewing && len(loop.NeedsYou) > 0 && repo != "" {
			calls = engine.FixCalls(*loop, pr.URL, fmt.Sprintf("%s#%d", repo, pr.Number))
		}
		return &statusFixLoop{FixState: loop, NeedsYou: calls}
	case why != nil && len(why.NeedsYou) > 0:
		return &statusFixLoop{NeedsYou: why.NeedsYou}
	}
	return nil
}

// statusWait is the daemon's account of why a PR waiting for a round
// (queued, rereview_pending) has none yet (engine.KVPRWait); ok is false
// for other states or when no daemon recorded one.
func statusWait(ctx context.Context, st *store.Store, pr store.PR) (engine.Wait, bool) {
	if st == nil || (pr.State != store.PRQueued && pr.State != store.PRRereviewPending) {
		return engine.Wait{}, false
	}
	v, ok, err := st.GetKV(ctx, engine.KVPRWait(pr.ID))
	if err != nil || !ok {
		return engine.Wait{}, false
	}
	return engine.ParseWait(v)
}

// statusNextShort is the compact "what next" of a queue row: the daemon's
// wait reason ("re-review · quiet → 14:09") when it recorded one, else
// statusNextWithGate.
func statusNextShort(ctx context.Context, st *store.Store, pr store.PR, now time.Time) string {
	if w, ok := statusWait(ctx, st, pr); ok {
		return w.Short(now)
	}
	if why, ok := prAttention(ctx, st, pr, ""); ok {
		return "needs you: " + why.Summary
	}
	return statusNextWithGate(ctx, st, pr, now)
}

// statusDeltaCheck is the delta check a PR's round in flight runs
// (engine.KVPRDeltaCheck); ok is false for a PR not in flight or a round
// that is none.
func statusDeltaCheck(ctx context.Context, st *store.Store, pr store.PR) (engine.DeltaCheckRound, bool) {
	if st == nil || !slices.Contains(prInFlight, pr.State) {
		return engine.DeltaCheckRound{}, false
	}
	v, ok, err := st.GetKV(ctx, engine.KVPRDeltaCheck(pr.ID))
	if err != nil || !ok {
		return engine.DeltaCheckRound{}, false
	}
	return engine.ParseDeltaCheckRound(v)
}

// statusLocalCheckEvents bounds the newest events of a PR in flight that
// statusLocalCheck reads for its round's start: the start, then its setup's
// and its agents' events.
const statusLocalCheckEvents = 200

// statusLocalCheck reports whether pr's round in flight is a local check
// (the judge alone on the factory's local round: engine/local_check.go),
// as the newest start event of its rounds says (local_check, which
// roundWhyOf reads for the board); false for a PR not in flight, and when
// the registry cannot say. A local check that waits is not known here:
// dispatch decides it, at the round's start.
func statusLocalCheck(ctx context.Context, st *store.Store, pr store.PR) bool {
	if st == nil || !slices.Contains(prInFlight, pr.State) {
		return false
	}
	repo, err := st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return false
	}
	evs, err := st.EventsBySubject(ctx, prEventSubject(repo.FullName(), pr.Number), statusLocalCheckEvents)
	if err != nil {
		return false
	}
	for _, ev := range slices.Backward(evs) {
		if ev.Kind == evRoundStart {
			return dataBool(eventData(ev), "local_check")
		}
	}
	return false
}

// statusNextWithGate is statusNext with the daemon's last dispatch gate
// reason (store.KVPRGate) when the PR is waiting for its turn or its paused
// round still waits after the pause (pausedGate), and the
// delta check or the local check a round in flight runs.
func statusNextWithGate(ctx context.Context, st *store.Store, pr store.PR, now time.Time) string {
	if dc, ok := statusDeltaCheck(ctx, st, pr); ok {
		return tui.DeltaCheckPhrase(dc.Lines) + " in progress"
	}
	if statusLocalCheck(ctx, st, pr) {
		return tui.LocalCheckPhrase + " in progress"
	}
	if gate := pausedGate(ctx, st, pr); gate != "" {
		return "paused, waiting: " + gate
	}
	next := statusNext(pr, now)
	if st == nil || !strings.HasSuffix(next, "waiting for a slot") {
		return next
	}
	if v, ok, err := st.GetKV(ctx, store.KVPRGate(pr.ID)); err == nil && ok && v != "" {
		return strings.TrimSuffix(next, "waiting for a slot") + "waiting: " + v
	}
	return next
}

// pausedGate is what holds a paused PR's round once its pause is over, as
// the daemon's last dispatch said ("" while the pause itself holds it: the
// round's start took the record away, and no dispatch looks at it till then).
func pausedGate(ctx context.Context, st *store.Store, pr store.PR) string {
	if st == nil || pr.State != store.PRPaused {
		return ""
	}
	gate, _, _ := st.GetKV(ctx, store.KVPRGate(pr.ID)) // unread: as without one
	return gate
}

// statusNext explains what happens next to a PR.
func statusNext(pr store.PR, now time.Time) string {
	future := func(t *time.Time) bool { return t != nil && t.After(now) }
	switch pr.State {
	case store.PRBaseline:
		return "not reviewed: open before magnum began watching; a push, a review request or `magnum review` starts a review"
	case store.PRIneligible:
		return "skipped: " + store.Deref(pr.SkipReason) + " (`magnum review` forces a round)"
	case store.PRQueued, store.PRRereviewPending:
		var parts []string
		if pr.GHState == store.GHMerged {
			parts = append(parts, "post-merge review")
		}
		if pr.Forced {
			parts = append(parts, "forced")
		}
		switch {
		case future(pr.NextAttemptAt):
			parts = append(parts, fmt.Sprintf("retry %s (attempt %d)", inspAgo(now, pr.NextAttemptAt), pr.Attempts+1))
		case !pr.Forced && future(pr.NextEligibleAt):
			parts = append(parts, "eligible "+inspAgo(now, pr.NextEligibleAt))
		default:
			parts = append(parts, "waiting for a slot")
		}
		return strings.Join(parts, ", ")
	case store.PRClaiming, store.PRReviewing, store.PRVerifying:
		if pr.GHState == store.GHMerged {
			return "post-merge round in progress"
		}
		return "round in progress"
	case store.PRReviewed:
		return "watching for new pushes"
	case store.PRPaused:
		return "waiting for the tool pause to end"
	case store.PRNeedsAttention:
		return "needs you: " + errorSummary(store.Deref(pr.LastError))
	case store.PRClosed:
		if future(pr.ReleaseAfter) {
			return "release " + inspAgo(now, pr.ReleaseAfter)
		}
		return "release on the next tick"
	case store.PRReleasing:
		return "releasing its slot"
	case store.PRReleased:
		return "released"
	}
	return pr.State
}

// statusGatherDetail builds the detail card for ref (a slot name or PR reference).
func statusGatherDetail(ctx context.Context, d statusDeps, r statusReport, ref string, now time.Time) (*statusDetail, error) {
	defRepo := ""
	if d.Config != nil {
		defRepo = d.Config.Daemon.DefaultRepo
	}
	t, err := inspResolveIn(ctx, d.Store, app.RefParser{DefaultRepo: defRepo}, ref)
	if err != nil {
		return nil, err
	}
	det := &statusDetail{Sessions: []statusSession{}, Runs: []store.Run{},
		isJudge: func(role string) bool { return actIsJudge(d.Config, role) }}
	findView := func(match func(inventory.SlotView) bool) *inventory.SlotView {
		for i := range r.Slots {
			if match(r.Slots[i]) {
				v := r.Slots[i]
				return &v
			}
		}
		return nil
	}
	if t.Slot != nil {
		id := t.Slot.ID
		det.Slot = findView(func(v inventory.SlotView) bool { return v.Slot.ID == id })
		if det.Slot == nil {
			det.Slot = &inventory.SlotView{Slot: *t.Slot}
		}
	}
	if t.PR == nil {
		return det, nil
	}
	pr := *t.PR
	det.PR = &pr
	if t.Repo != nil {
		det.Repo = t.Repo.FullName()
		if why, ok := prAttention(ctx, d.Store, pr, inspPRLabel(det.Repo, pr.Number)); ok {
			det.Attention = &why
		}
		if sums, err := d.Store.LastReviewSummaries(ctx, []int64{pr.ID}); err == nil {
			if s, ok := sums[pr.ID]; ok {
				det.Findings = &s
			}
		}
		det.Notes = notesExist(d.Layout, t.Repo.Owner, t.Repo.Name)
		if m, ok, err := engine.ReadEvidenceMap(pipeline.EvidenceMapPath(d.Layout, t.Repo.Owner, t.Repo.Name, pr.Number)); err == nil && ok {
			c := m.Counts()
			det.Evidence = &c
		}
	}
	if z, ok := statusSnooze(ctx, d.Store, pr.ID, now); ok {
		det.Snooze = &z
	}
	if h, ok := engine.OpenHoldOf(ctx, d.Store, pr.ID); ok {
		det.HeldUntil = statusHeldUntil(d.Config, h, pr)
	}
	det.Fix, det.FixOff = statusFixBy(ctx, d, r.fixOwners, statusFixerPanes(ctx, d, r, now), det.Attention, pr, det.Repo)
	det.statusMerge = statusMergeOf(ctx, d, r, pr, det.Repo, now) // status_merge.go: "can I merge?" of your own open PR
	det.Next = statusNextWithGate(ctx, d.Store, pr, now)
	if w, ok := statusWait(ctx, d.Store, pr); ok && t.Repo != nil {
		det.Next = w.Sentence(actRefLabel(defRepo, t.Repo.FullName(), pr.Number), now)
	}
	f, note, held := codexHeldOf(ctx, d.Store, d.Config, pr.ID)
	if refusalTaken(note, store.Deref(pr.LastError)) {
		pr.LastError = nil
	}
	if held && t.Repo != nil && !slices.Contains(prInFlight, pr.State) {
		det.Next = f.Sentence(actRefLabel(defRepo, t.Repo.FullName(), pr.Number))
	}
	if det.Slot == nil {
		det.Slot = findView(func(v inventory.SlotView) bool {
			return (v.Slot.PRID != nil && *v.Slot.PRID == pr.ID) || (v.PR != nil && v.PR.ID == pr.ID)
		})
	}
	if det.Slot == nil {
		if as, err := d.Store.AssignmentsByPR(ctx, pr.ID); err == nil && len(as) > 0 {
			last := as[len(as)-1]
			det.LastFolder = last.Path
		}
	}
	sessions, err := d.Store.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	var snap *herdr.Snapshot
	if d.Herdr != nil && len(sessions) > 0 {
		if s, err := d.Herdr.Snapshot(ctx); err == nil {
			snap = &s
		}
	}
	for _, s := range sessions {
		if s.State == store.SessionClosed && store.Deref(s.SessionID) == "" {
			continue
		}
		ss := statusSession{Session: s, Resume: statusResume(d.Config, s)}
		if snap != nil && s.HerdrPaneID != nil {
			for _, p := range snap.Panes {
				if p.ID == *s.HerdrPaneID {
					ss.Live = string(p.AgentStatus)
				}
			}
		}
		det.Sessions = append(det.Sessions, ss)
	}
	runs, err := d.Store.RunsByPR(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	if runs != nil {
		det.Runs = runs
	}
	if det.LastRound, err = roundTimingsFor(ctx, d.Store, d.Config, pr.ID, det.Runs, now); err != nil {
		return nil, err
	}
	return det, nil
}

// statusResume is the command that resumes a session's conversation by
// hand: its agent kind's CLI with the kind's resume args, every word quoted
// for the shell (actShellQuote) so it can be pasted as is. The folder keeps
// a leading ~ unquoted so the shell still expands it (inspShellQuote).
func statusResume(cfg *config.Config, s store.Session) string {
	argv := actResumeArgv(cfg, s)
	if argv == nil {
		return ""
	}
	words := make([]string, len(argv))
	for i, a := range argv {
		words[i] = actShellQuote(a)
	}
	cmd := strings.Join(words, " ")
	if cwd := store.Deref(s.Cwd); cwd != "" {
		return "cd " + inspShellQuote(inspTilde(cwd)) + " && " + cmd
	}
	return cmd
}

// inspShellQuote quotes a path for copy-paste unless it is plainly safe.
func inspShellQuote(s string) string {
	safe := true
	for _, r := range s {
		if !(r == '/' || r == '.' || r == '-' || r == '_' || r == '~' || r == '#' ||
			(r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	if strings.HasPrefix(s, "~/") {
		return "~/'" + strings.ReplaceAll(s[2:], "'", `'\''`) + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
