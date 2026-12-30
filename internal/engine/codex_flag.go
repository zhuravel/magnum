package engine

// The Codex flag (DECISIONS "A Codex safety warning ends the round and
// flags the PR"): Codex flagged a PR's review as a possible cybersecurity
// risk (pipeline.OutcomeRefused; Codex may block an account it takes for a
// cyber abuser, though all magnum does is review the team's own code), so
// magnum never reviews that PR again: no automatic round on any head, no
// retry, no continue, no reply round or delta check, and no forced round
// either (`magnum review` and the board's review keys refuse with the
// reason). That holds for a PR without a fallback judge: with one its
// rounds go on without the refused kind (judge_fallback.go). The flag is
// the PR's store.KVPRCodexFlag record (the refused head, role, run and
// time), set by the refused round (onRefused, one toast when nobody else
// reviews the PR) or by `magnum codex-flag set` for a PR found before, and
// lifted only by `magnum codex-flag clear`, which asks y/N naming the account
// risk. The engine's classify reads it like a filter (the PR is ineligible
// with the flag's reason, also after a push or a review request), and
// dispatch holds whatever still waits (holdFlagged).
//
// The flag fails closed (DECISIONS "A Codex flag fails closed"): a record
// that cannot be parsed is a flag, a registry that cannot be read holds the
// PR this time, and a refused round whose write failed keeps the flag in
// memory (unwritten) and writes it again every tick. Each tick a flagged PR
// that `magnum open` did not pin gives back what it holds (DECISIONS "A
// Codex-flagged PR gives back its slot and its agents", releaseFlagged):
// its idle agents are parked and its pool slot released.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// ReqCodexFlag flags a PR or clears its flag (CodexFlagPayload).
const ReqCodexFlag = "codex-flag"

// EvPRMuted is the event a mute records, its reason in the data's
// "reason" (requestMute); the board's card shows the latest one's next to
// the flag.
const EvPRMuted = "pr.muted"

// CodexFlagPayload is a `magnum codex-flag set|clear` request: flag the PR
// (Reason: why, from the operator) or clear its flag. By says who asks
// ("magnum codex-flag", "the factory"). Kind, Role, Run and Head name the
// refusal a flag the factory asks for comes from (DECISIONS "The factory
// never runs Codex on a PR magnum flagged"): the refused agent's kind (""
// is Codex), its role and run, and the head it worked on, which the flag
// records in place of the PR's head; the CLI sends none of them.
type CodexFlagPayload struct {
	PRTarget
	Clear  bool   `json:"clear,omitempty"`
	Reason string `json:"reason,omitempty"`
	By     string `json:"by,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Role   string `json:"role,omitempty"`
	Run    string `json:"run,omitempty"`
	Head   string `json:"head,omitempty"`
}

// CodexFlag is why magnum never reviews a PR again: the agent kind whose
// provider flagged it, the role and run it refused (none when set by hand),
// the PR's head then, the refusal's line or the operator's reason, when and
// by whom ("round 3", "magnum codex-flag").
type CodexFlag struct {
	Kind   string    `json:"kind"`
	Role   string    `json:"role,omitempty"`
	Run    string    `json:"run,omitempty"`
	Head   string    `json:"head,omitempty"`
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
	By     string    `json:"by,omitempty"`
	// Fallback is the judge role the PR's rounds run with since the flag,
	// without the flagged kind's roles ([pipeline] judge_fallback;
	// judge_fallback.go); "" = the PR is never reviewed again.
	Fallback string `json:"fallback,omitempty"`
	// LinkCause is the cause the factory's stack links found for the PR's
	// flag (linkWhy's words), which a flag set by hand in the place of the
	// links' keeps (requestCodexFlag): a flag that carries one ends the
	// PR's Codex round in flight at the next tick, whoever wrote it last
	// (stopsRounds, stopLinkedRounds). "" for none, and on the links' own
	// flag, whose Detail is its cause.
	LinkCause string `json:"link_cause,omitempty"`
	// unread: the registry could not say whether the PR is flagged (the
	// read failed). It counts as flagged, but holdFlagged leaves the PR's
	// state alone: the next tick reads again. links says, for the read of
	// the factory's stack links that failed (codex_links.go), what cannot
	// be read; "" for the PR's own flag row.
	unread bool
	links  string
}

// ParseCodexFlag reads a store.KVPRCodexFlag value. A value it cannot read
// is a flag still (UnreadableCodexFlag): magnum never reviews a PR on a
// flag it failed to read.
func ParseCodexFlag(s string) CodexFlag {
	var f CodexFlag
	if json.Unmarshal([]byte(s), &f) != nil {
		return UnreadableCodexFlag("its record is no flag")
	}
	return f
}

// UnreadableCodexFlag is the flag of a PR whose flag record could not be
// read (why): it counts as flagged.
func UnreadableCodexFlag(why string) CodexFlag {
	return CodexFlag{Kind: config.KindCodex, Detail: "the flag could not be read (" + why + "), so it counts"}
}

// Who names the provider that flagged the PR: "Codex".
func (f CodexFlag) Who() string { return agents.KindName(cmp.Or(f.Kind, config.KindCodex)) }

// stopsRounds reports whether the flag ends the PR's round in flight that
// runs a role of its kind at the next tick (stopLinkedRounds): every flag
// but one set by hand alone, which lets the round finish (`magnum abort`
// stops it). A hand flag that carries a cause of the links (LinkCause)
// stops it, as the links' flag it took the place of did.
func (f CodexFlag) stopsRounds() bool { return f.By != cliFlagBy || f.LinkCause != "" }

// Short is the flag in one cell: "Codex flagged · never reviewed again",
// or "Codex flagged · judge claude-judge" for a PR that goes on with a
// fallback judge.
func (f CodexFlag) Short() string {
	if f.Fallback != "" {
		return f.Who() + " flagged · judge " + f.Fallback
	}
	return f.Who() + " flagged · never reviewed again"
}

// SkipReason is the flagged PR's skip_reason.
func (f CodexFlag) SkipReason() string {
	switch {
	case f.unread && f.links != "":
		return "whether a PR or task the factory's stacks link it to is flagged for " + f.Who() + " cannot be read (" + f.links +
			"): no " + f.Who() + " role starts on it until it can be"
	case f.unread:
		return "its " + f.Who() + " flag could not be read: not reviewed until it can be"
	case f.By == linkFlagBy: // codex_links.go: Codex flagged a PR or task its code may hold, not it
		return "it is flagged for " + f.Who() + " through the factory's stack links: never reviewed again"
	}
	return f.Who() + " flagged it as a possible cybersecurity risk: never reviewed again"
}

// Sentence is the flag in full, for the card, `magnum status` and the
// refusals: when and where it was flagged, what happens and, for a PR that
// is never reviewed again, how to lift it (ref names the PR on the command
// line). A screen asks Held first: a PR with a fallback judge says none of it.
func (f CodexFlag) Sentence(ref string) string {
	if f.unread && f.links != "" {
		return "whether a PR or task the factory's stacks link " + ref + " to is flagged for " + f.Who() + " cannot be read (" + f.links +
			"): magnum starts no " + f.Who() + " role on it until it can"
	}
	s := f.Who() + " flagged this PR as a possible cybersecurity risk"
	if f.By == linkFlagBy { // codex_links.go: its words (Detail) name the linked PR or task Codex flagged
		s = "This PR is flagged for " + f.Who() + " through the factory's stack links"
	}
	if !f.At.IsZero() {
		s += " on " + f.At.Local().Format("Jan 2 15:04")
	}
	var where []string
	if f.Role != "" {
		where = append(where, f.Role)
	}
	if f.Run != "" {
		where = append(where, "run "+f.Run)
	}
	if f.Head != "" {
		where = append(where, "head "+textx.ShortSHA(f.Head))
	}
	if f.Role == "" && f.By != "" && f.By != linkFlagBy {
		where = append(where, "set by "+f.By)
	}
	if len(where) > 0 {
		s += " (" + strings.Join(where, ", ") + ")"
	}
	if f.Detail != "" {
		s += ": " + textx.Clip(f.Detail, 160)
	}
	if f.Fallback != "" {
		return s + ". magnum reviews it without " + f.Who() + " from now on, with " + f.Fallback + " as judge"
	}
	return s + ". magnum never reviews it again, not even `magnum review`: review it by hand; `magnum codex-flag clear " + ref +
		"` lifts the flag (" + f.Who() + " may block an account it flags)"
}

func (f CodexFlag) marshal() (string, error) {
	b, err := json.Marshal(f)
	return string(b), err
}

// codexFlag is the PR's flag, when it has one: its own (codexOwnFlag), else
// the one the factory's stack links give it, written as its own at once
// (linkedFlag, codex_links.go, from the tick's read of the links). A
// registry that cannot be read counts as a flag (unread), and so do links
// that cannot be read, so nothing starts on a PR whose flag magnum could
// not read.
func (e *Engine) codexFlag(ctx context.Context, prID int64) (CodexFlag, bool) {
	if f, ok := e.codexOwnFlag(ctx, prID); ok {
		return f, true
	}
	return e.linkedFlag(ctx, prID, false)
}

// codexFlagNow is codexFlag with the factory's links read again now, for a
// start of a role: a round's setup and its fresh-judge restart, the fix
// start, the staging resolver and the forced review.
func (e *Engine) codexFlagNow(ctx context.Context, prID int64) (CodexFlag, bool) {
	if f, ok := e.codexOwnFlag(ctx, prID); ok {
		return f, true
	}
	return e.linkedFlag(ctx, prID, true)
}

// codexOwnFlag is the PR's own flag, when it has one: one a refused round
// could not write yet (unwritten), else its record, whatever it holds
// (ParseCodexFlag). A registry that cannot be read counts as a flag
// (unread).
func (e *Engine) codexOwnFlag(ctx context.Context, prID int64) (CodexFlag, bool) {
	if f, ok := e.unwrittenFlag(prID); ok {
		return f, true
	}
	v, ok, err := e.st.GetKV(ctx, store.KVPRCodexFlag(prID))
	switch {
	case err != nil:
		e.warnUnlessStopped(ctx, err, "read a Codex flag", "pr", prID)
		f := UnreadableCodexFlag(err.Error())
		f.unread = true
		return f, true
	case !ok:
		return CodexFlag{}, false
	}
	return ParseCodexFlag(v), true
}

// setCodexFlag records f as the PR's flag.
func (e *Engine) setCodexFlag(ctx context.Context, prID int64, f CodexFlag) error {
	v, err := f.marshal()
	if err != nil {
		return err
	}
	return e.st.SetKV(ctx, store.KVPRCodexFlag(prID), v)
}

// unwrittenFlag is the flag a refused round could not write for the PR.
func (e *Engine) unwrittenFlag(prID int64) (CodexFlag, bool) {
	e.flagMu.Lock()
	defer e.flagMu.Unlock()
	f, ok := e.unwritten[prID]
	return f, ok
}

// keepUnwritten keeps f, which could not be written, as the PR's flag
// until writeUnwritten writes it (or the flag is cleared).
func (e *Engine) keepUnwritten(prID int64, f CodexFlag) {
	e.flagMu.Lock()
	defer e.flagMu.Unlock()
	if e.unwritten == nil {
		e.unwritten = map[int64]CodexFlag{}
	}
	e.unwritten[prID] = f
}

// dropUnwritten forgets the PR's unwritten flag (written, or cleared).
func (e *Engine) dropUnwritten(prID int64) {
	e.flagMu.Lock()
	defer e.flagMu.Unlock()
	delete(e.unwritten, prID)
}

// writeUnwritten writes the flags refused rounds could not write, each
// tick until the write takes; a PR flagged since keeps its flag (the first
// one stands).
func (e *Engine) writeUnwritten(ctx context.Context) {
	e.flagMu.Lock()
	ids := slices.Sorted(maps.Keys(e.unwritten))
	e.flagMu.Unlock()
	for _, id := range ids {
		f, ok := e.unwrittenFlag(id)
		if !ok {
			continue
		}
		if _, has, err := e.st.GetKV(ctx, store.KVPRCodexFlag(id)); err == nil && has {
			e.dropUnwritten(id)
			continue
		}
		if err := e.setCodexFlag(ctx, id, f); err != nil {
			e.warnUnlessStopped(ctx, err, "write a Codex flag again", "pr", id)
			continue
		}
		e.dropUnwritten(id)
		e.log.Info("wrote the Codex flag a refused round could not write", "pr", id)
	}
}

// flagTick is the Codex flag's part of the tick: the flags refused rounds
// could not write are written again (writeUnwritten), and the flagged PRs
// give back their agents and slots (releaseFlagged, park.go).
func (e *Engine) flagTick(ctx context.Context, ts tickState) {
	e.writeUnwritten(ctx)
	e.stopLinkedRounds(ctx) // codex_links.go: a round in flight with a role of a kind its PR's flag names now
	e.releaseFlagged(ctx, ts)
}

// codexFlagRefusal is why a round asked for (magnum review, the board's
// review keys) does not start on a flagged PR ("" = it is not flagged).
func (e *Engine) codexFlagRefusal(ctx context.Context, label string, pr store.PR) string {
	f, ok := e.codexFlagNow(ctx, pr.ID) // the links read now: a review asked for starts its roles
	if !ok {
		return ""
	}
	held, ok := f.Held(e.cfg)
	if !ok {
		return "" // the PR goes on with its fallback judge (judge_fallback.go)
	}
	return label + ": " + held.Sentence(label)
}

// flaggedRole is why role, a fix role's agent on PR prID (label: the PR on
// the command line), does not start: the PR's flag names the role's kind
// (a flag magnum could not read counts, as Codex's: codexFlag), so that
// kind never works on the PR again; nil when the role may start. The fix
// job's start (prepareFix, fixStart) and the staging resolution's agent
// (resolveRole) ask it, the factory's stack links read now (codexFlagNow):
// a review round drops such roles instead (judge_fallback.go). While the
// links cannot be read, a role of Codex's kind does not start, naming what
// cannot be read.
func (e *Engine) flaggedRole(ctx context.Context, label string, prID int64, role config.Role) error {
	f, ok := e.codexFlagNow(ctx, prID)
	if !ok || role.AgentKind() != cmp.Or(f.Kind, config.KindCodex) {
		return nil
	}
	if f.unread && f.links != "" {
		return fmt.Errorf("%s: %s runs on %s, and %s", label, role.Name, f.Who(), f.SkipReason())
	}
	lift := ""
	if held, ok := f.Held(e.cfg); ok {
		f, lift = held, "; `magnum codex-flag clear "+label+"` lifts the flag"
	}
	err := fmt.Errorf("%s: %s runs on %s, and the PR is flagged (%s): %s never works on it again%s",
		label, role.Name, f.Who(), f.Short(), f.Who(), lift)
	if f.unread { // a flag that may read at the next look
		return err
	}
	return noFixerError{err}
}

// flagKeepsParked reports whether the PR's flag keeps it parked when what
// parked it is over (a restart, a login that is back): it does unless a
// fallback judge reviews the PR, which is then retried as any PR is. It
// writes nothing.
func (e *Engine) flagKeepsParked(ctx context.Context, prID int64) bool {
	f, flagged := e.codexFlag(ctx, prID)
	if !flagged {
		return false
	}
	_, fallback := e.fallbackRole(f)
	return !fallback
}

// flagHolds takes a flagged candidate out of dispatch (holdFlagged) and
// reports whether it was flagged (or its flag could not be read). A PR
// whose flag names a fallback judge is not held: its rounds go on without
// the flagged kind (judge_fallback.go).
func (e *Engine) flagHolds(ctx context.Context, pr store.PR) bool {
	f, ok := e.codexFlag(ctx, pr.ID)
	if !ok {
		return false
	}
	if _, ok := e.fallbackRole(f); ok {
		return false
	}
	if f.unread && f.links != "" { // the factory's links cannot be read: the PR waits, saying what for (codex_links.go)
		e.noteGate(ctx, pr.ID, otherGate(f.SkipReason()))
	}
	e.holdFlagged(ctx, pr, f)
	return true
}

// flagHeldStates are the states holdFlagged takes a flagged PR out of.
var flagHeldStates = []string{store.PRQueued, store.PRRereviewPending, store.PRPaused, store.PRNeedsAttention, store.PRBaseline}

// holdFlagged takes a flagged PR out of line: one that waits for a round
// (queued or rereview_pending, forced or not), paused mid-turn, needing
// attention or never reviewed becomes ineligible with the flag's reason (a
// merged PR's post-merge round: closed again), and its forced mark and what
// a request asked for this round go. A reviewed PR keeps its review, an
// ineligible one its reason (a mute, a filter), and a round in flight
// finishes. A flag the registry could not read moves nothing: dispatch
// passes the PR over this tick, the next one reads again. It reports
// whether it moved the PR.
func (e *Engine) holdFlagged(ctx context.Context, pr store.PR, f CodexFlag) bool {
	if f.unread || !slices.Contains(flagHeldStates, pr.State) {
		return false
	}
	to := store.PRIneligible
	if postMerge(pr) {
		to = store.PRClosed
	}
	err := e.st.TransitionPR(ctx, pr.ID, []string{pr.State}, to, func(u *store.PRUpdate) {
		if to == store.PRClosed {
			u.Set("release_after", e.releaseAfter())
		} else {
			u.Set("skip_reason", f.SkipReason())
		}
		u.Set("forced", false)
		u.Set("next_attempt_at", nil)
		u.Set("next_eligible_at", nil)
	})
	if err != nil {
		e.log.Info("hold a flagged PR", "pr", pr.ID, "err", err)
		return false
	}
	e.delKV(ctx, store.KVPRDryRun(pr.ID), store.KVPRFresh(pr.ID), kvPRFreshParkBusy(pr.ID), kvPRReloadQuit(pr.ID), kvPRRedecide(pr.ID), store.KVPRGate(pr.ID),
		kvPRGateReason(pr.ID), KVPRWait(pr.ID), kvPRFallbackDue(pr.ID))
	e.clearRequested(ctx, pr.ID)
	repo, _ := e.st.RepoByID(ctx, pr.RepoID)
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.codex_flag_held", fmt.Sprintf("%s → %s: %s", pr.State, to, f.SkipReason()),
		map[string]any{"from": pr.State, "to": to})
	return true
}

// onRefused ends a round its provider refused (pipeline.OutcomeRefused):
// the PR is flagged for good (the refused head, role, run and time), the
// PR's agents still working are interrupted as an abort does
// (interruptPR; the pipeline cut the turns it ran), a kept approval goes,
// the PR becomes ineligible with the flag's reason and the refusal as its
// last error (a post-merge round's PR: closed again), and one toast says so.
// With a fallback judge the PR goes back in line instead, with no error and
// no toast, and the refusal that newly flags it makes it due at once
// (nextAfterRefusal, judge_fallback.go).
// A flag it cannot write is kept in memory, which holds the PR as the
// record would, and written again every tick (writeUnwritten). The tick it
// asks for (Kick) parks the PR's agents and releases its slot
// (releaseFlagged) once the round let go of the PR.
func (e *Engine) onRefused(ctx context.Context, job *roundJob, pr store.PR, in pipeline.RoundInput, res pipeline.RoundResult, from []string) {
	now := e.now()
	ref := pipeline.Refusal{Detail: res.Error}
	if res.Refusal != nil {
		ref = *res.Refusal
	}
	msg := cmp.Or(res.Error, ref.Sentence())
	by := fmt.Sprintf("round %d", res.Round)
	if res.Round == 0 {
		by = "a round's setup" // codex_refused.go: read before a Codex session started (setupRefused)
	}
	f := CodexFlag{Kind: ref.Kind, Role: ref.Role, Run: ref.RunID, Head: in.TargetSHA, Detail: ref.DetailWhere(), At: now.UTC(),
		By: by, Fallback: e.refusalFallback(&job.watch, ref.Kind)}
	_, flagged := e.codexOwnFlag(ctx, pr.ID)
	next := nextAfterRefusal(job, pr, f, flagged)
	unwritten := e.setCodexFlag(context.WithoutCancel(ctx), pr.ID, f)
	if err := unwritten; err != nil {
		e.keepUnwritten(pr.ID, f)
		e.log.Warn("flag a refused PR: the write failed; the flag holds the PR and is written again every tick", "pr", pr.ID, "err", err)
	}
	if next.atOnce && unwritten == nil { // after the flag, and only with it: judge_fallback.go
		e.markFallbackDue(context.WithoutCancel(ctx), job, now)
	} else {
		e.delKV(ctx, kvPRFallbackDue(pr.ID))
	}
	defer e.Kick()
	subject := prSubject(job.repo, pr.Number)
	if n := e.interruptPR(ctx, pr, &job.watch); n > 0 { // abort.go
		e.log.Info("refused round: agents interrupted", "subject", subject, "agents", n)
	}
	e.keepRefused(context.WithoutCancel(ctx), job, f) // earlier_work.go: its agents stopped, their folders not emptied yet
	e.keptApprovalFailed(ctx, job.repo, pr, f.Who()+" refused its round")
	if next.atOnce {
		e.refundRefused(ctx, job, res.Round)
	}
	to := stateAfterRefusal(job, pr, f, next)
	err := e.st.TransitionPR(ctx, pr.ID, from, to, func(u *store.PRUpdate) {
		var failure any = msg
		switch to {
		case store.PRClosed:
			u.Set("release_after", e.releaseAfter())
		case store.PRIneligible:
			u.Set("skip_reason", f.SkipReason())
		default: // its fallback judge reviews it: nothing failed that a person must know of
			u.Set("skip_reason", nil)
			failure = nil
		}
		u.Set("last_error", failure)
		if !next.asked {
			u.Set("forced", false)
		}
		u.Set("attempts", 0)
		u.Set("next_attempt_at", nil)
		u.Set("next_eligible_at", nil)
	})
	if err != nil && !errors.Is(err, store.ErrConflict) {
		e.log.Warn("refused round: PR state", "pr", pr.ID, "err", err)
	}
	job.goesOn = err == nil && next.atOnce && next.asked
	if !next.asked {
		e.delKV(ctx, store.KVPRDryRun(pr.ID), kvPRRedecide(pr.ID))
		e.clearRequested(ctx, pr.ID)
	}
	if job.hasSlot {
		_ = e.st.TransitionSlot(ctx, job.slot.ID, []string{store.SlotClaimed, store.SlotBusy}, store.SlotHeld, nil)
	}
	e.sayFlagged(ctx, job.repo, pr, f, msg)
}

// sayFlagged says that PR pr has the new flag f, set for msg (a refused
// round's error, or the refusal a job met: refusedJob): a pr.codex_flagged
// event, and an urgent toast when the PR is never reviewed again. With a
// fallback judge nothing waits on the operator, so there is no toast.
func (e *Engine) sayFlagged(ctx context.Context, repo store.Repo, pr store.PR, f CodexFlag, msg string) {
	subject := prSubject(repo, pr.Number)
	data := map[string]any{"kind": f.Kind, "role": f.Role, "run": f.Run, "head": f.Head, "by": f.By}
	if note := f.JudgeNote(e.cfg); note != "" {
		data["fallback"] = f.Fallback
		e.event(ctx, "info", subject, "pr.codex_flagged", fmt.Sprintf("%s; %s (%s), without %s's roles", msg, note, f.Fallback, f.Who()), data)
		return
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	e.event(ctx, "error", subject, "pr.codex_flagged", msg+"; flagged: never reviewed again", data)
	e.urgent(fmt.Sprintf("codex-flag:%d", pr.ID), fmt.Sprintf("Magnum: %s#%d: %s", repo.Name, pr.Number, f.Short()),
		msg+". Review it by hand; `magnum codex-flag clear "+label+"` lifts the flag ("+f.Who()+" may block an account it flags).", attentionWindow)
}

// cliFlagBy is who a flag set by hand asks as (the CLI's By, and the
// default of a request that names nobody).
const cliFlagBy = "magnum codex-flag"

// ClearStandsWords say what a `magnum codex-flag clear` does to the
// factory's stack links (codex_links.go): the clear stands against what
// they named before it, not after.
const ClearStandsWords = "a flag of a PR, or a mark of a task, the factory's stacks link it to from before this clear no longer flags it, " +
	"and one after it does"

// requestCodexFlag flags a PR by hand (magnum codex-flag set: one found
// before, or warned about elsewhere), or for the factory, whose agent on
// the PR's work was refused (p.Kind, Role, Run and Head: the flag records
// them) or whose task marked never for Codex published the PR (no role or
// run, the published head), or clears its flag (clear: the CLI asked y/N
// naming the account risk). A flagged PR waiting for a round leaves the line (holdFlagged); a
// round in flight finishes on a flag set by hand alone, and the answer says how to stop it,
// or ends at the next tick (inFlightWords). A cleared
// PR is judged by its watch again (a PR the flag held becomes reviewed or
// waits in line, as after any filter change).
func (e *Engine) requestCodexFlag(ctx context.Context, p CodexFlagPayload) (string, error) {
	repo, pr, err := e.resolve(ctx, p.PRTarget)
	if err != nil {
		return "", err
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	subject := prSubject(repo, pr.Number)
	by := cmp.Or(p.By, cliFlagBy)
	now := e.now()
	if p.Clear {
		// The links read now: a flag they give is written, and cleared with
		// the rest; while they cannot be read, nothing is cleared.
		f, ok := e.codexFlagNow(ctx, pr.ID)
		if !ok {
			return label + " is not flagged", nil
		}
		if f.unread && f.links != "" {
			return "", fmt.Errorf("%s: %s; clear it once that reads", label, f.SkipReason())
		}
		// What the clear passes over (codex_links.go), read now, so the answer
		// names it; while it cannot be read, nothing is cleared.
		passed, unread := e.linkedNow(ctx, pr, repo)
		if unread != "" {
			return "", fmt.Errorf("%s: %s; clear it once that reads", label, linksUnread(unread).SkipReason())
		}
		// The clear's time first (codex_links.go): a linked flag or mark from
		// before it no longer flags the PR, so the clear stands.
		if err := e.st.SetKV(ctx, kvPRCodexFlagCleared(pr.ID), store.FormatTime(now)); err != nil {
			return "", err
		}
		if err := e.st.DeleteKV(ctx, store.KVPRCodexFlag(pr.ID)); err != nil {
			return "", err
		}
		e.dropUnwritten(pr.ID)
		e.dropFallbackDue(ctx, pr.ID)
		e.stackLinks.drop(pr.ID)
		e.event(ctx, "warn", subject, "pr.codex_flag_cleared", "the Codex flag was cleared by "+by+": magnum reviews the PR again",
			map[string]any{"by": by})
		if w := e.cfg.WatchFor(repo.FullName()); w != nil && pr.State == store.PRIneligible {
			if cur, err := e.st.PRByID(ctx, pr.ID); err == nil {
				_ = e.onSeenPR(ctx, repo, *w, cur, store.PRUpsert{PR: cur, Changed: true}, now)
			}
		}
		cur, _ := e.st.PRByID(ctx, pr.ID)
		res := fmt.Sprintf("cleared the Codex flag of %s: magnum reviews it again (now %s)", label, cmp.Or(cur.State, pr.State))
		res += gateWords(e.d.Agents.WorkRefusal(ctx, pr.ID))
		if len(passed) > 0 {
			res += "; it passes over what the factory's stacks link it to now: " + andList(passed)
		}
		if e.d.FactoryLinks != nil {
			res += "; " + ClearStandsWords
		}
		return res, nil
	}
	reason := clipRunes(strings.Join(strings.Fields(p.Reason), " "), muteReasonRunes)
	kind := cmp.Or(p.Kind, config.KindCodex)
	f := CodexFlag{Kind: kind, Role: p.Role, Run: p.Run, Head: cmp.Or(p.Head, pr.HeadSHA), Detail: reason, At: now.UTC(), By: by,
		Fallback: e.refusalFallback(e.cfg.WatchFor(repo.FullName()), kind)}
	// Read now (the links too, and a flag they give written at once): a
	// tick's answer from before the links flagged the PR would hide theirs.
	prev, had := e.codexFlagNow(ctx, pr.ID)
	// A flag set by hand takes the place of one the factory's stack links
	// set (codex_links.go): a PR linked to this one passes over a link's
	// flag on it (linkWhy), never over the PR's own, so the hand flag
	// reaches those PRs, even after a clear of theirs. It keeps the links'
	// cause (LinkCause), so their stop of the PR's round in flight stands:
	// a hand step never weakens a Codex stop.
	over := had && !prev.unread && prev.By == linkFlagBy && by == cliFlagBy
	if over {
		f.LinkCause = prev.Detail
	}
	if had && !prev.unread && !over {
		// The first flag stands: this request changes nothing, and says so
		// (the factory's request for a PR its links flagged already).
		return fmt.Sprintf("%s is flagged already (%s, set by %s): the first flag stands", label, prev.Short(), cmp.Or(prev.By, "a round")), nil
	}
	if err := e.setCodexFlag(ctx, pr.ID, f); err != nil {
		return "", err
	}
	e.stackLinks.drop(pr.ID)
	msg := "flagged " + label + " by hand"
	if over {
		msg += ", in place of the flag the factory's stack links set"
	}
	switch {
	case p.Role != "": // the factory's: its agent on the PR's work was refused
		msg = "flagged " + label + " as " + by + " asked (" + p.Role + " refused)"
	case by != cliFlagBy: // the factory's for a task marked never for Codex before it published the PR: no role was refused on it
		msg = "flagged " + label + " as " + by + " asked"
	}
	if reason != "" {
		msg += ": " + reason
	}
	e.event(ctx, "warn", subject, "pr.codex_flagged", msg, map[string]any{"by": by, "kind": f.Kind, "role": f.Role, "run": f.Run, "head": f.Head,
		"fallback": f.Fallback})
	if _, ok := e.fallbackRole(f); ok {
		res := "flagged " + label + ": magnum reviews it without " + f.Who() + " from now on, with " + f.Fallback + " as judge"
		if e.roundActive(pr.ID) || slices.Contains(store.InFlightStates, pr.State) {
			res += "; " + inFlightWords(f, label)
		}
		return res, nil
	}
	res := "flagged " + label + ": magnum never reviews it again, not even `magnum review` (`magnum codex-flag clear " + label + "` lifts it)"
	switch {
	case e.roundActive(pr.ID) || slices.Contains(store.InFlightStates, pr.State):
		res += "; " + inFlightWords(f, label)
	case e.holdFlagged(ctx, pr, f):
		res += "; its waiting round was taken back"
	}
	return res, nil
}

// gateWords say what err, the agents manager's gate read of a PR's work
// right after a clear of its flag (Agents.WorkRefusal), still does to
// Codex on it (the T6 fix-5 review's P3-1): "" when it refuses nothing; a
// refusal in a session the clear does not pass over (one of the work a
// stack links to the PR, which takes its own clear or none) keeps Codex
// off it, and a read that cannot tell starts nothing on Codex until it
// can.
func gateWords(err error) string {
	if err == nil {
		return ""
	}
	if ref, ok := pipeline.RefusalOf(err, ""); ok {
		return ", but the gate still finds a Codex refusal in " + ref.Who() + ": Codex stays off it, and its next Codex start flags it again"
	}
	return ", but whether its work's Codex sessions hold a refusal cannot be read now (" + err.Error() +
		"): no Codex role starts on it until that reads"
}

// inFlightWords say what flag f does to the PR's round in flight (label
// names the PR): one set by hand alone lets it finish, and `magnum abort`
// stops it; any other, and a hand flag that keeps the links' cause, ends it
// at the next tick when it runs a role of the flagged kind, as a link's
// does (stopsRounds, stopLinkedRounds).
func inFlightWords(f CodexFlag, label string) string {
	switch {
	case !f.stopsRounds():
		return "the round in flight finishes, `magnum abort " + label + "` stops it now"
	case f.By == cliFlagBy:
		return "the round in flight ends at the next tick if it runs a " + f.Who() + " role, as the factory's stack links flag the PR too"
	}
	return "the round in flight ends at the next tick if it runs a " + f.Who() + " role"
}
