package tui

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/zhuravel/magnum/internal/textx"
)

// SpendInfo is what a PR's reviews cost over a window: the agent time (the
// sum of its runs' durations, to now for a run still going) and how many
// rounds those runs belong to.
type SpendInfo struct {
	Window    time.Duration // how far back it counts (7 days)
	AgentTime time.Duration
	Rounds    int
}

// RoundWhy says which roles a PR's last round ran and why: its kind (a
// continue runs the judge alone), the roles asked for it (`magnum review
// --role`, --simplify), the roles that ran again because their code changed
// (rerun_min_lines), and triage's decision.
type RoundWhy struct {
	Kind      string // initial, rereview, continue, recovery, nudge
	PostMerge bool   // a post-merge review
	// DeltaCheck: a re-review of DeltaLines changed code lines by the judge
	// alone (a delta check).
	DeltaCheck bool
	DeltaLines int
	// LocalCheck: the re-review of a factory fix by the judge alone on the
	// factory's local round of it (a local check, the engine's
	// local_check.go), which the card calls LocalCheckPhrase, never a
	// re-review.
	LocalCheck bool
	// FullPass: a scheduled full pass ([pipeline] full_pass_every), a
	// recovery of every role in fresh sessions over the whole PR;
	// BeforeApproval: the one that follows a review that held its approval
	// ([pipeline] approve_after_full_pass).
	FullPass       bool
	BeforeApproval bool
	// AuditPass: a scheduled audit pass ([pipeline] audit_every), a
	// recovery in fresh sessions whose judge first probes what no round
	// probed.
	AuditPass bool
	// Replies: a reply round, whose judge re-decides this many replies on
	// the head it reviewed.
	Replies   int
	Roles     []string // the roles it ran, in the order the round named them
	Requested []string // the roles asked for this round
	Reruns    []RoleRerun
	// Triaged: triage decided this round's roles; Skipped are the roles it
	// dropped and Reason its words (the model read the PR: PR content,
	// cleaned like any). EveryRole is why triage kept every role ("the diff
	// could not be read"); all empty when triage did not run.
	Triaged   bool
	Skipped   []string
	Reason    string
	EveryRole string
	// Rotated are the roles the round started in a fresh session because
	// their sessions served their max_session_rounds.
	Rotated []RoleRotation
	// At is when the round started (its engine.round_start event).
	At time.Time
}

// RoleRerun is a role that ran again because Lines code lines changed
// since its last run.
type RoleRerun struct {
	Role  string
	Lines int
}

// RoleRotation is a role whose session served Rounds review rounds, its
// max_session_rounds, so the round started it in a fresh session.
type RoleRotation struct {
	Role   string
	Rounds int
}

// RoundProgress is a round in flight: when it started (the PR's
// last_round_started_at) and its roles, the ones with a run in the order
// their runs were created, then the ones the round named that have none
// yet, the judge last and its own pass right before it.
type RoundProgress struct {
	StartedAt time.Time
	Roles     []RoleProgress
}

// RoleProgress is one role of a round in flight. Started is when its run
// was prompted (zero: not started yet) and Ended when it ended (zero while
// it works); Working: its run is submitted or working; Failed: it failed or
// was abandoned. Label is the short name the state cell gives it while it
// works (the shortest of its name and aliases, see the cli's stageLabel);
// the judge is "judge" whatever its names.
type RoleProgress struct {
	Role, Label string
	Judge       bool
	// OwnPass: the judge's own pass, its runs of kind own_pass, listed as an
	// entry of its own before the judge's.
	OwnPass         bool
	Started, Ended  time.Time
	Working, Failed bool
}

// stageLabel is what the state cell calls r while it works.
func (r RoleProgress) stageLabel() string {
	switch {
	case r.Judge:
		return "judge"
	case r.Label != "":
		return r.Label
	}
	return r.Role
}

// stage is what the round is doing: the label of the one role working,
// "reviewers" while several other roles work at once, "judge" while the
// judge (its own pass or its main run) works alone and both joined by "+"
// while the judge's own pass works with them ("claude+judge",
// "reviewers+judge"); "" while none works (the readiness step before the
// reviewers, the time between stages, the verification).
func (g RoundProgress) stage() string {
	var working []RoleProgress
	judge := ""
	for _, r := range g.Roles {
		switch {
		case !r.Working:
		case r.Judge:
			judge = r.stageLabel()
		default:
			working = append(working, r)
		}
	}
	others := ""
	switch len(working) {
	case 0:
	case 1:
		others = working[0].stageLabel()
	default:
		others = "reviewers"
	}
	switch {
	case others != "" && judge != "":
		return others + "+" + judge
	case judge != "":
		return judge
	}
	return others
}

// roundElapsed is how long a round has run in whole minutes ("0m", "17m",
// "1h5m", "2d3h"): HumanDuration of the time cut to the minute, so the text
// changes at most once a minute.
func roundElapsed(d time.Duration) string {
	if d < time.Minute {
		return "0m"
	}
	return HumanDuration(d.Truncate(time.Minute))
}

// progressText is what a round in flight does and for how long at now:
// "simplify · 17m"; the time alone ("17m") when no role works or withStage
// is false.
func progressText(g RoundProgress, now time.Time, withStage bool) string {
	t := roundElapsed(max(now.Sub(g.StartedAt), 0))
	if s := g.stage(); s != "" && withStage {
		return s + " · " + t
	}
	return t
}

// runningRoundWhy is the RoundWhy of the round r runs; nil when no round
// runs (roundProgress) or r's RoundWhy is not that round's yet: the engine
// stamps the round's start (Progress.StartedAt) before it writes the
// round's engine.round_start, so until then RoundWhy is the previous
// round's, or has no start at all. A RoundWhy is the running round's when
// it started at or after the round did (the rule the cli's listNamedRoles
// follows).
func runningRoundWhy(r PRBoardRow) *RoundWhy {
	g, w := roundProgress(r), r.RoundWhy
	if g == nil || w == nil || w.At.IsZero() || w.At.Before(g.StartedAt) {
		return nil
	}
	return w
}

// cleanRoundProgress is g with its text safe to draw.
func cleanRoundProgress(g RoundProgress) RoundProgress {
	g.Roles = slices.Clone(g.Roles)
	for i := range g.Roles {
		g.Roles[i].Role, g.Roles[i].Label = cleanText(g.Roles[i].Role), cleanText(g.Roles[i].Label)
	}
	return g
}

// cleanRoundWhy is w with its text safe to draw.
func cleanRoundWhy(w RoundWhy) RoundWhy {
	w.Kind, w.Reason, w.EveryRole = cleanText(w.Kind), cleanText(w.Reason), cleanText(w.EveryRole)
	w.Roles, w.Requested, w.Skipped = cleanAll(w.Roles), cleanAll(w.Requested), cleanAll(w.Skipped)
	w.Reruns = slices.Clone(w.Reruns)
	for i := range w.Reruns {
		w.Reruns[i].Role = cleanText(w.Reruns[i].Role)
	}
	w.Rotated = slices.Clone(w.Rotated)
	for i := range w.Rotated {
		w.Rotated[i].Role = cleanText(w.Rotated[i].Role)
	}
	return w
}

// spendCell is a PR's agent time on the card's facts table: "9h02m · 15
// rounds"; "" without any.
func spendCell(s *SpendInfo) string {
	if s == nil {
		return ""
	}
	return StageDuration(s.AgentTime) + " · " + textx.Count(s.Rounds, "round", "rounds")
}

// spendLabel names the window of a PR's agent time: "Agent time 7d".
func spendLabel(s *SpendInfo) string {
	switch {
	case s == nil || s.Window <= 0:
		return "Agent time 7d"
	case s.Window%(24*time.Hour) == 0:
		return "Agent time " + strconv.Itoa(int(s.Window/(24*time.Hour))) + "d"
	}
	return "Agent time " + HumanDuration(s.Window)
}

// roundKind is what kind of round a RoundWhy is: the engine's kind
// (initial, rereview, recovery, continue, nudge) or what the round does
// instead. The card's phrase (roundKindPhrase) and the row's mark
// (prbPainter.kindMark) both read it (roundKindOf).
type roundKind string

const (
	roundFirst              roundKind = "initial"
	roundRereview           roundKind = "rereview"
	roundRecovery           roundKind = "recovery"
	roundContinue           roundKind = "continue"
	roundNudge              roundKind = "nudge"
	roundReplies            roundKind = "replies"
	roundDelta              roundKind = "delta_check"
	roundLocalCheck         roundKind = "local_check"
	roundFull               roundKind = "full_pass"
	roundFullBeforeApproval roundKind = "full_pass_before_approval"
	roundAudit              roundKind = "audit_pass"
)

// roundKindOf is w's kind: a delta check, then a local check, a full pass
// before approval, a full pass, an audit pass and a reply round win, in
// that order, over the engine's kind. Post-merge composes with any of them.
func roundKindOf(w RoundWhy) roundKind {
	switch {
	case w.DeltaCheck:
		return roundDelta
	case w.LocalCheck:
		return roundLocalCheck
	case w.FullPass && w.BeforeApproval:
		return roundFullBeforeApproval
	case w.FullPass:
		return roundFull
	case w.AuditPass:
		return roundAudit
	case w.Replies > 0:
		return roundReplies
	}
	return roundKind(w.Kind)
}

// roundKindPhrases are the card's words for each kind of round.
var roundKindPhrases = map[roundKind]string{
	roundFirst:              "first review",
	roundRereview:           "re-review",
	roundContinue:           "continue (finishing an interrupted round)",
	roundRecovery:           "recovery (a fresh judge session)",
	roundNudge:              "nudge",
	roundFullBeforeApproval: "full pass (before approval)",
	roundFull:               "full pass",
	roundAudit:              "audit pass",
	roundLocalCheck:         LocalCheckPhrase,
}

// LocalCheckPhrase names a local check (RoundWhy.LocalCheck) in the words
// the engine's round start and dry run call it (local_check.go's
// localCheckWords), on the board's card and in `magnum status`.
const LocalCheckPhrase = "local check (the judge alone on the factory's local round)"

// roundKindPhrase says what kind of round it was (roundKindOf): "re-review",
// "delta check (4 lines)", "reply round (2 replies)", "post-merge full
// pass"; an unknown kind in its own word.
func roundKindPhrase(w RoundWhy) string {
	k := roundKindOf(w)
	phrase := roundKindPhrases[k]
	switch {
	case k == roundDelta:
		phrase = DeltaCheckPhrase(w.DeltaLines)
	case k == roundReplies:
		phrase = "reply round (" + textx.Count(w.Replies, "reply", "replies") + ")"
	case phrase == "":
		phrase = w.Kind
	}
	if phrase != "" && w.PostMerge {
		phrase = "post-merge " + phrase
	}
	return phrase
}

// DeltaCheckPhrase names a delta check of lines changed code lines:
// "delta check (4 lines)".
func DeltaCheckPhrase(lines int) string {
	return "delta check (" + textx.Count(lines, "line", "lines") + ")"
}

// roundWhyLines say which roles the last round ran and why, one fact a line
// (the caller wraps them): the round's kind and roles, what triage decided,
// the roles a change of their code added, the ones asked for and the ones
// it started in a fresh session after their max_session_rounds. A continue,
// a delta check, a local check and a reply round run the judge alone, which
// they say instead of naming it.
func (p *prbPainter) roundWhyLines(w RoundWhy) []string {
	var out []string
	roles := strings.Join(w.Roles, ", ")
	if (w.Kind == "continue" || w.DeltaCheck || w.LocalCheck || w.Replies > 0) && len(w.Roles) <= 1 {
		roles = "judge only"
	}
	switch kind := roundKindPhrase(w); {
	case kind != "" && roles != "":
		out = append(out, p.st.Dim.Render(kind+":")+" "+roles)
	case kind != "":
		out = append(out, p.st.Dim.Render(kind))
	case roles != "":
		out = append(out, p.st.Dim.Render("roles:")+" "+roles)
	}

	reason := ""
	if w.Reason != "" {
		reason = `: "` + w.Reason + `"`
	}
	switch {
	case w.Triaged && len(w.Skipped) > 0:
		out = append(out, p.st.Dim.Render("triage skipped ")+strings.Join(w.Skipped, ", ")+reason)
	case w.Triaged:
		out = append(out, p.st.Dim.Render("triage kept every role")+reason)
	case w.EveryRole != "":
		out = append(out, p.st.Dim.Render("triage ran every role: ")+w.EveryRole)
	}

	// A rerun role is among the round's requested roles too, but nobody asked
	// for it: the change of its code did.
	var added, asked []string
	for _, r := range w.Reruns {
		added = append(added, r.Role+" ("+textx.Count(r.Lines, "line", "lines")+" changed)")
	}
	for _, r := range w.Requested {
		if !slices.ContainsFunc(w.Reruns, func(x RoleRerun) bool { return x.Role == r }) && !slices.Contains(asked, r) {
			asked = append(asked, r)
		}
	}
	if len(added) > 0 {
		out = append(out, p.st.Dim.Render("rerun added ")+strings.Join(added, ", "))
	}
	if len(asked) > 0 {
		out = append(out, p.st.Dim.Render("asked for: ")+strings.Join(asked, ", "))
	}
	if len(w.Rotated) > 0 {
		var fresh []string
		for _, r := range w.Rotated {
			fresh = append(fresh, r.Role+" after "+textx.Count(r.Rounds, "round", "rounds"))
		}
		out = append(out, p.st.Dim.Render("fresh "+textx.Plural(len(fresh), "session", "sessions")+": ")+strings.Join(fresh, ", "))
	}
	return out
}

// progressLines are a round in flight on the card: when it started and how
// long it has run, then its roles one a line, each with when it started and
// ended and how long it took ("claude-review  started 14:02 · ended 14:15 ·
// 13m04s"), a working one the time so far ("running 17m02s"), a failed one
// in red and one without a run "not started yet"; the judge's own pass is
// "<role> own pass" ("codex-judge own pass"). Times are the card's
// StageDuration.
func (p *prbPainter) progressLines(g RoundProgress) []string {
	clock := func(t time.Time) string { return t.Local().Format("15:04") }
	sep := p.st.Dim.Render(" · ")
	out := []string{p.st.Dim.Render("round started ") + clock(g.StartedAt) + sep +
		p.st.Accent.Render("running "+StageDuration(p.now.Sub(g.StartedAt)))}
	nameOf := func(r RoleProgress) string {
		if r.OwnPass {
			return r.Role + " own pass"
		}
		return r.Role
	}
	nameW := 0
	for _, r := range g.Roles {
		nameW = max(nameW, ansi.StringWidth(nameOf(r)))
	}
	for _, r := range g.Roles {
		name := nameOf(r) + spaces(nameW-ansi.StringWidth(nameOf(r))+2)
		if r.Started.IsZero() {
			out = append(out, name+p.st.Dim.Render("not started yet"))
			continue
		}
		parts := []string{p.st.Dim.Render("started ") + clock(r.Started)}
		switch {
		case r.Working:
			parts = append(parts, p.st.Accent.Render("running "+StageDuration(p.now.Sub(r.Started))))
		case !r.Ended.IsZero() && r.Failed:
			parts = append(parts, p.pal.red.Render("failed "+clock(r.Ended)), StageDuration(r.Ended.Sub(r.Started)))
		case !r.Ended.IsZero():
			parts = append(parts, p.st.Dim.Render("ended ")+clock(r.Ended), StageDuration(r.Ended.Sub(r.Started)))
		case r.Failed:
			parts = append(parts, p.pal.red.Render("failed"))
		}
		out = append(out, name+strings.Join(parts, sep))
	}
	return out
}
