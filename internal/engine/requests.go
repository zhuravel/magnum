package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/cleanup"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/usage"
)

// Request kinds (requests.kind) the daemon consumes.
const (
	ReqReview  = "review"
	ReqRelease = "release"
	ReqPin     = "pin"
	ReqUnpin   = "unpin"
	ReqMute    = "mute"
	ReqUnmute  = "unmute"
	ReqCleanup = "cleanup"
	ReqKick    = "kick"
	ReqPause   = "pause"
	ReqResume  = "resume"
	// ReqOpen restores a parked PR for a human (magnum open): see
	// OpenPayload.
	ReqOpen = "open"
	// ReqPostHeld and ReqTalkHeld are the board's P and T on a PR with a
	// held review (held_review.go): post it (PostHeldPayload), or have its
	// judge edit it with you (TalkHeldPayload).
	ReqPostHeld = "post_held"
	ReqTalkHeld = "talk_held"
	// ReqProvision, ReqRepair and ReqAdopt are `magnum slots provision |
	// repair | adopt` handed to the running daemon (heavy worker).
	ReqProvision = "provision"
	ReqRepair    = "repair"
	ReqAdopt     = "adopt"
	// ReqIdentityVerdict records a `magnum identities check` verdict
	// (IdentityVerdictPayload) as the daemon records its own checks.
	ReqIdentityVerdict = "identity_verdict"
	// ReqRetro starts a retro now (RetroPayload, retro.go).
	ReqRetro = "retro"
	// ReqLearnPropose starts a skill edit now (LearnProposePayload,
	// learn_edit.go); ReqLearnLand lands a held proposal and ReqLearnReject
	// rejects a held or gating one, stopping its gate first
	// (LearnDecisionPayload), as `magnum learn --review` asks.
	ReqLearnPropose = "learn_propose"
	ReqLearnLand    = "learn_land"
	ReqLearnReject  = "learn_reject"
	// ReqLearnRevert proposes a revert of a landed version
	// (LearnRevertPayload, learn_revert.go), as `magnum learn --revert`
	// asks.
	ReqLearnRevert = "learn_revert"
	// ReqRestartSessions parks the live sessions of an agent kind so that
	// their next prompt resumes them in new processes
	// (RestartSessionsPayload, session_restart.go), as `magnum
	// restart-sessions` asks.
	ReqRestartSessions = "restart_sessions"
)

// LearnProposePayload is a `magnum learn --propose` request.
type LearnProposePayload struct{}

// LearnDecisionPayload is the operator's answer to a held skill proposal
// (`magnum learn --review`): land it (ReqLearnLand) or reject it
// (ReqLearnReject, a gating one's only answer) with Reason, which the next
// edit reads.
type LearnDecisionPayload struct {
	ID     int64  `json:"id"`
	Reason string `json:"reason,omitempty"`
}

// maxRequestsPerTick bounds the requests one tick handles.
const maxRequestsPerTick = 50

// PRTarget names a PR in a request: Repo ("owner/name") and Number win;
// otherwise Ref is any form github.ParseRef accepts, resolved against
// daemon.default_repo.
type PRTarget struct {
	Ref    string `json:"ref,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
}

// ReviewPayload is a `magnum review` request: a forced round that bypasses
// eligibility, the throttle and quiet hours. On a PR GitHub merged it is a
// post-merge review (post_merge.go).
type ReviewPayload struct {
	PRTarget
	// Again is ignored: a forced round reviews the head even when it was
	// reviewed already. No CLI sends it any more; it stays so a request an
	// older CLI queued with --again still decodes (decode refuses unknown fields).
	Again bool `json:"again,omitempty"`
	// Asker is incidents.ByFactory when the factory asks without a FixRef
	// (lookNoResult); empty is a person.
	Asker string `json:"asker,omitempty"`
	Fresh bool   `json:"fresh,omitempty"` // park the sessions and start new conversations
	// Full asks for a full pass (`magnum review --full`, fullpass.go): fresh
	// sessions, and every role reviews the whole PR again as a first review
	// does, the judge deciding every earlier thread; on a PR never reviewed
	// it is a first review as any.
	Full bool `json:"full,omitempty"`
	// Simplify asks for the role answering to "simplify" (claude-simplify
	// by default) this round, whatever its runs; kept for older CLIs, the
	// same as Roles ["simplify"].
	Simplify bool `json:"simplify,omitempty"`
	// Roles asks for these roles of the PR's watch (names or aliases) this
	// round, whatever their runs ("first" or "manual"; a "never" role is
	// refused). The daemon stores the resolved names until a review posts.
	Roles []string `json:"roles,omitempty"`
	As    string   `json:"as,omitempty"` // post as this identity from now on
	// DryRun runs the round with pipeline.RoundInput.DryRun: the judge
	// writes its planned review and posts nothing; afterwards the PR returns
	// to the state it had (reviewed_sha does not move).
	DryRun bool `json:"dry_run,omitempty"`
	// Replies asks the judge alone to re-decide the replies on its review
	// now (`magnum review --replies`, the board's r on a PR with replies): a
	// reply round, which answers in the threads unless the verdict changes.
	// It takes a head magnum reviewed and replies it has not re-decided;
	// otherwise the round is an ordinary forced one.
	Replies bool `json:"replies,omitempty"`
	// FixRef is the factory's fix whose push this forced round re-reviews
	// (fixwork.FixRef; nil: no fix's), on a PR the factory fixes: the
	// factory's own request passes the refusal its lease makes, the PR keeps
	// it until the round that takes it ends, and that round's end names it
	// (fix.factory_round, fix_factory.go), as ForcedAt names magnum's own
	// loop's re-review. LocalRound is the factory's local round at that
	// head (fixwork.LocalRound: its cycle's id and SHA), kept and passed on
	// with it, on which the re-review of an own PR builds
	// (local_check.go): the judge alone when that round found the head
	// clean with this daemon's judge prompt and skill, else a full
	// re-review with the round as its prior round.
	FixRef     *fixwork.FixRef     `json:"fix_ref,omitempty"`
	LocalRound *fixwork.LocalRound `json:"local_round,omitempty"`
	// Click and Expect are a click in Slack and what its button was made
	// for (clicks.go): an ordinary forced round of that head, with none of
	// the options above.
	Click
	Expect *ReviewExpect `json:"expect,omitempty"`
}

// ReviewExpect is what a button for a review was made for: the head Head of
// the PR (its registry id), in the attention of kind Attention that is up
// since Since (store.BoardRow.AttentionSince).
type ReviewExpect struct {
	PRID      int64     `json:"pr_id"`
	Head      string    `json:"head"`
	Attention string    `json:"attention"`
	Since     time.Time `json:"since"`
}

// OpenPayload is a `magnum open` request for a PR without a live session:
// the daemon gives it a slot (its own, a free pool slot or a per-PR
// worktree), checks out reviewed_sha (else the head) when the slot holds
// something else, starts or resumes the judge and Role's agent (an
// on-demand role gets its pane), pins the PR and its slot, and completes
// with the pane id of Role. A PR whose session is live, or whose round is
// running, completes at once.
type OpenPayload struct {
	PRTarget
	Role string `json:"role,omitempty"` // a role of the PR's watch, by name or alias; "" = its judge
}

// ProvisionPayload provisions Count pool slots (resuming interrupted ones
// first; Count <= 0 = up to pool.min) of the pool of repository Pool
// ("" = daemon.default_repo, else the only pool).
type ProvisionPayload struct {
	Pool  string `json:"pool,omitempty"`
	Count int    `json:"count,omitempty"`
}

// RepairPayload re-runs provisioning of a free, broken, provisioning or lost
// pool slot.
type RepairPayload struct {
	Slot string `json:"slot"`
}

// AdoptPayload registers the existing checkout at Path as a free slot of the
// pool of repository Pool ("" = the pool whose slot_path matches Path).
type AdoptPayload struct {
	Pool string `json:"pool,omitempty"`
	Path string `json:"path"`
}

// TargetPayload names a PR or a slot (release, pin, unpin, mute, unmute).
type TargetPayload struct {
	PRTarget
	Slot  string `json:"slot,omitempty"`
	Force bool   `json:"force,omitempty"` // release: see cleanup.Options.Force
	// Reason is why the operator mutes the PR (`magnum mute <ref> [reason…]`),
	// kept in the request, its answer and the pr.muted event.
	Reason string `json:"reason,omitempty"`
	// FixRef is, on the factory's abort, the fix whose forced re-review it
	// stops (fixwork.FixRef; nil: the operator's abort, which stops any
	// round): only a round whose request carries that same fix is stopped,
	// or taken back while it waits in line (fix_factory.go).
	FixRef *fixwork.FixRef `json:"fix_ref,omitempty"`
	// Click and Expect are a click in Slack and what its button was made
	// for (clicks.go), on a release alone.
	Click
	Expect *ReleaseExpect `json:"expect,omitempty"`
}

// ReleaseExpect is what a button for a release was made for: a pool slot,
// the PR it holds and this hand-out of it, all by their registry ids.
// Assignment is another one each time the slot is given out, also to the
// same PR.
type ReleaseExpect struct {
	SlotID     int64 `json:"slot_id"`
	PRID       int64 `json:"pr_id"`
	Assignment int64 `json:"assignment"`
}

// CleanupPayload is a cleanup request: Plan (re-checked by Apply) or
// Options (planned again by the daemon). Confirmed is the typed
// confirmation for actions that need it.
type CleanupPayload struct {
	Options   cleanup.Options `json:"options"`
	Plan      *cleanup.Plan   `json:"plan,omitempty"`
	Confirmed bool            `json:"confirmed,omitempty"`
}

// IdentityVerdictPayload is the verdict of `magnum identities check` for the
// configured identity Name; Reason says why a failed check failed.
type IdentityVerdictPayload struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Reason string `json:"reason,omitempty"`
}

// PausePayload pauses (pause) or resumes (resume) automation. For resume,
// Tool (an agent kind such as "codex", "claude", "droid", or "all") lifts
// that kind's pause and Watch a watch owner's identity-leak pause instead of
// the daemon pause.
type PausePayload struct {
	Reason string     `json:"reason,omitempty"`
	Until  *time.Time `json:"until,omitempty"`
	Tool   string     `json:"tool,omitempty"`
	Watch  string     `json:"watch,omitempty"`
}

// handleRequests consumes pending CLI requests, oldest first. Quick ones
// complete in the tick; release, cleanup, provision, repair and adopt run on
// the heavy worker and open and whiteboard in their own goroutines, which
// complete them; a review, fix or open request on a PR a whiteboard job
// holds waits for the job to stop (answerYielding, yieldWhiteboard).
func (e *Engine) handleRequests(ctx context.Context) {
	reqs, err := e.st.PendingRequests(ctx, maxRequestsPerTick)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "requests")
		return
	}
	for _, req := range reqs {
		e.mu.Lock()
		busy := e.inflight[req.ID]
		e.mu.Unlock()
		if busy {
			continue
		}
		e.handleRequest(ctx, req)
	}
}

func (e *Engine) complete(ctx context.Context, id int64, err error, result string) {
	state := store.RequestDone
	if err != nil {
		state = store.RequestFailed
		result = err.Error()
	}
	if cerr := e.st.CompleteRequest(ctx, id, state, result); cerr != nil {
		e.warnUnlessStopped(ctx, cerr, "complete request", "id", id)
	}
	e.event(ctx, "info", fmt.Sprintf("request:%d", id), "request."+state, result, nil)
}

func (e *Engine) handleRequest(ctx context.Context, req store.Request) {
	if err := notFromSlack(req); err != nil { // clicks.go
		e.complete(ctx, req.ID, err, "")
		return
	}
	if e.refuseUnderRebootDrain(ctx, req) { // reboot_drain.go: what would start work a reboot cuts
		return
	}
	switch req.Kind {
	case ReqKick:
		e.complete(ctx, req.ID, nil, "ok")
	case ReqReview: // a whiteboard job yields to it (whiteboard.go)
		answerYielding(e, ctx, req, "magnum review", func(ctx context.Context, p ReviewPayload, _ any) (string, error) {
			return e.requestReview(ctx, p)
		})
	case ReqPin, ReqUnpin:
		answer(e, ctx, req, func(ctx context.Context, p TargetPayload) (string, error) {
			return e.requestPin(ctx, p, req.Kind == ReqPin)
		})
	case ReqMute, ReqUnmute:
		answer(e, ctx, req, func(ctx context.Context, p TargetPayload) (string, error) {
			return e.requestMute(ctx, p, req.Kind == ReqMute)
		})
	case ReqSnooze: // snooze.go
		answer(e, ctx, req, e.requestSnooze)
	case ReqCodexFlag: // codex_flag.go
		answer(e, ctx, req, e.requestCodexFlag)
	case ReqFix: // fix.go; a whiteboard job yields to it
		answerYielding(e, ctx, req, fixBy, func(ctx context.Context, p FixPayload, carry any) (string, error) {
			read, _ := carry.(*externalRead) // the other reviewers' items it read before the yield
			return e.requestFix(ctx, p, read)
		})
	case ReqFixHandover: // fix_handover.go
		answer(e, ctx, req, e.requestHandover)
	case fixwork.ReqFixAttention: // fix_factory.go
		answer(e, ctx, req, e.requestFixAttention)
	case ReqWhiteboard: // whiteboard.go
		if p, ok := payload[WhiteboardPayload](e, ctx, req); ok {
			e.requestWhiteboardAsync(ctx, req.ID, p)
		}
	case ReqApprove, ReqRequestChanges:
		event := map[string]string{ReqApprove: "APPROVE", ReqRequestChanges: "REQUEST_CHANGES"}[req.Kind]
		answer(e, ctx, req, func(ctx context.Context, p VerdictPayload) (string, error) {
			return e.requestVerdict(ctx, p, event)
		})
	case ReqUnapprove: // autoapprove.go
		answer(e, ctx, req, e.requestUnapprove)
	case ReqAbort, ReqIgnore: // abort.go
		if p, ok := payload[TargetPayload](e, ctx, req); ok {
			e.requestAbort(ctx, req.ID, p, req.Kind == ReqIgnore)
		}
	case ReqPause, ReqResume:
		answer(e, ctx, req, func(ctx context.Context, p PausePayload) (string, error) {
			return e.requestPause(ctx, p, req.Kind == ReqPause)
		})
	case ReqStagingDeploy, ReqStagingCancel, ReqStagingCleanup: // staging_request.go: off the tick
		e.requestStaging(ctx, req)
	case ReqRestartSessions: // session_restart.go
		answer(e, ctx, req, e.requestRestartSessions)
	case ReqIdentityVerdict:
		answer(e, ctx, req, e.requestIdentityVerdict)
	case ReqRetro:
		answer(e, ctx, req, e.requestRetro)
		e.noteRetroRunning(ctx) // inflight.go
	case ReqNotesCurate: // notes_curate.go
		answer(e, ctx, req, e.requestCurate)
	case ReqLearnPropose: // learn_edit.go
		answer(e, ctx, req, e.requestEdit)
	case ReqLearnReject:
		answer(e, ctx, req, e.requestLearnReject)
	case ReqLearnLand:
		answer(e, ctx, req, e.requestLearnLand)
	case ReqLearnRevert: // learn_revert.go
		answer(e, ctx, req, e.requestLearnRevert)
	case ReqRelease:
		p, ok := payload[TargetPayload](e, ctx, req)
		if !ok {
			return
		}
		if err := checkClick(p.Click, p.Expect != nil); err != nil {
			e.complete(ctx, req.ID, err, "")
			return
		}
		if p.Surface == SurfaceSlack {
			e.releaseClicked(ctx, req.ID, p) // release_click.go
			return
		}
		opts := cleanup.Options{Force: p.Force}
		if p.Slot != "" {
			opts.Slot = p.Slot
		} else {
			repo, pr, err := e.resolve(ctx, p.PRTarget)
			if err != nil {
				e.complete(ctx, req.ID, err, "")
				return
			}
			opts.PR = &cleanup.PRRef{Repo: repo.FullName(), Number: pr.Number}
		}
		e.cleanupAsync(ctx, req.ID, CleanupPayload{Options: opts})
	case ReqCleanup:
		if p, ok := payload[CleanupPayload](e, ctx, req); ok {
			e.cleanupAsync(ctx, req.ID, p)
		}
	case ReqOpen:
		if p, ok := payload[OpenPayload](e, ctx, req); ok {
			e.requestOpen(ctx, req.ID, p)
		}
	case ReqPostHeld: // held_review.go: off the tick
		if p, ok := payload[PostHeldPayload](e, ctx, req); ok {
			e.requestPostHeld(ctx, req.ID, p)
		}
	case ReqTalkHeld:
		if p, ok := payload[TalkHeldPayload](e, ctx, req); ok {
			e.requestTalkHeld(ctx, req.ID, p)
		}
	case ReqProvision:
		p, ok := payload[ProvisionPayload](e, ctx, req)
		if !ok {
			return
		}
		pool, err := e.poolNamed(p.Pool)
		if err != nil {
			e.complete(ctx, req.ID, err, "")
			return
		}
		e.heavyRequest(req.ID, func(ctx context.Context) (string, error) { return e.provisionSlots(ctx, pool, p.Count) })
	case ReqRepair:
		if p, ok := payload[RepairPayload](e, ctx, req); ok {
			e.heavyRequest(req.ID, func(ctx context.Context) (string, error) { return e.repairSlot(ctx, p.Slot, false) })
		}
	case ReqAdopt:
		if p, ok := payload[AdoptPayload](e, ctx, req); ok {
			e.heavyRequest(req.ID, func(ctx context.Context) (string, error) { return e.adoptSlot(ctx, p) })
		}
	default:
		e.complete(ctx, req.ID, fmt.Errorf("unknown request kind %q", req.Kind), "")
	}
}

// payload decodes req's payload into a T; a bad payload completes the
// request as failed and reports false.
func payload[T any](e *Engine, ctx context.Context, req store.Request) (T, bool) {
	var p T
	if err := decode(req, &p); err != nil {
		e.complete(ctx, req.ID, err, "")
		return p, false
	}
	return p, true
}

// answer completes a quick request with fn's result on its decoded payload.
func answer[T any](e *Engine, ctx context.Context, req store.Request, fn func(context.Context, T) (string, error)) {
	if p, ok := payload[T](e, ctx, req); ok {
		res, err := fn(ctx, p)
		e.complete(ctx, req.ID, err, res)
	}
}

// decode reads req's payload into v. A field v does not know comes from a
// newer CLI: the request fails instead of running without it (a dropped
// dry_run would post), so a payload field, once added, is never removed.
func decode(req store.Request, v any) error {
	if len(req.Payload) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(req.Payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return fmt.Errorf("request %d (%s): this daemon predates %s: restart it (`magnum daemon-restart`), then retry", req.ID, req.Kind, field)
		}
		return fmt.Errorf("request %d (%s): bad payload: %w", req.ID, req.Kind, err)
	}
	return nil
}

// requestIdentityVerdict records a CLI identity check through the path the
// daemon's own checks take (recordIdentityVerdict), with the CLI's
// identity.checked event. A name the daemon's config lacks is refused with
// when it loaded that config: the CLI reads config.toml on disk, which can
// have gained the identity since, and a restart loads it.
func (e *Engine) requestIdentityVerdict(ctx context.Context, p IdentityVerdictPayload) (string, error) {
	if e.cfg.IdentityByName(p.Name) == nil {
		return "", fmt.Errorf("unknown identity %q: %s", p.Name, e.configLoadedWithout(ctx))
	}
	e.recordIdentityVerdict(ctx, p.Name, p.Pass, p.Reason)
	result, level := "identities check: pass", "info"
	if !p.Pass {
		result, level = "identities check: fail: "+p.Reason, "warn"
	}
	e.event(ctx, level, "identity:"+p.Name, "identity.checked", result, nil)
	return result, nil
}

// configLoadedWithout says that this daemon runs a config it loaded at its
// start (store.KVDaemonStartedAt: the daemon reads its config once, then)
// without a name the request asked for, and that a restart loads the file
// on disk.
func (e *Engine) configLoadedWithout(ctx context.Context) string {
	when := "at its start"
	if at, ok := e.kvTime(ctx, store.KVDaemonStartedAt); ok {
		when = "at " + at.Local().Format("Jan 2 15:04")
	}
	return "this daemon loaded its config " + when + " without it; `magnum daemon-restart --drain` loads it"
}

// resolve loads the PR a request names.
func (e *Engine) resolve(ctx context.Context, t PRTarget) (store.Repo, store.PR, error) {
	ref := t.Ref
	if t.Repo != "" && t.Number > 0 {
		ref = fmt.Sprintf("%s#%d", t.Repo, t.Number)
	}
	if ref == "" {
		return store.Repo{}, store.PR{}, errors.New("request names no PR")
	}
	return app.LookupPR(ctx, e.st, app.RefParser{DefaultRepo: e.cfg.Daemon.DefaultRepo}, ref)
}

// requestReview forces a round: forced=1, throttle and backoff cleared, the
// PR queued (or rereview_pending); Candidates then puts it first. A PR
// GitHub merged gets a post-merge review (post_merge.go): it leaves closed
// or released the same way, unless its merged head was reviewed already or
// its checkout is being released; a PR closed without merging is refused.
// A whiteboard job holding the PR is refused with whiteboardHeld once every
// other refusal passed: it yields to the request (answerYielding).
func (e *Engine) requestReview(ctx context.Context, p ReviewPayload) (string, error) {
	if err := checkClick(p.Click, p.Expect != nil); err != nil {
		return "", err
	}
	if p.Surface == SurfaceSlack {
		return e.reviewClicked(ctx, p) // review_click.go
	}
	t, err := e.reviewTarget(ctx, p)
	if err != nil {
		return "", err
	}
	repo, pr, w, requested, merged := t.repo, t.pr, t.w, t.requested, postMerge(t.pr)
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	to, err := e.forceReview(ctx, repo, pr, p, requested, "magnum review")
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	// A forced review should not wait for the periodic identity re-check when
	// the identity it posts as (the one --as names, else the PR's) was marked
	// unhealthy (for example by a judge whose own check hit a transient
	// network error): re-check it now.
	posting := pr.Identity
	if p.As != "" {
		posting = p.As
	}
	if ok, _ := e.identityHealthy(ctx, posting); !ok {
		e.warmIdentities(ctx, false)
	}
	unpinned, slotHeld := e.unpinForReview(ctx, repo, pr) // review_unpin.go
	pos := 0
	if cands, err := e.st.Candidates(ctx, store.CandidateParams{Now: e.now()}); err == nil {
		for i, c := range cands {
			if c.ID == pr.ID {
				pos = i + 1
			}
		}
	}
	res := fmt.Sprintf("queued %s (%s, forced)", label, to)
	if p.DryRun {
		res = fmt.Sprintf("queued %s (%s, forced, dry run: nothing is posted)", label, to)
	}
	if len(requested) > 0 {
		res += " with " + strings.Join(requested, ", ")
	}
	if merged {
		res += ": " + postMergeScope(pr)
	}
	if pos > 0 {
		res += fmt.Sprintf(", position %d", pos)
	}
	res += e.reviewWaits(ctx, w, pr, posting)
	if unpinned != "" {
		res += "; " + unpinned
	}
	if slotHeld != "" {
		res += "; waiting: " + slotHeld
	}
	return res, nil
}

// reviewWaits says, after "queued …", what holds a round of pr that posts
// as identity posting: "; waiting: …", "" for nothing.
func (e *Engine) reviewWaits(ctx context.Context, w *config.Watch, pr store.PR, posting string) string {
	res := ""
	if reason := e.holdReason(ctx); reason != "" { // a forced review passes `magnum pause`
		res += "; waiting: " + reason
	} else if reason := e.kindPauseReason(ctx, agentKinds(e.rolesForPR(ctx, w, pr.ID))); reason != "" { // the roles it runs: without Codex at the hard cap (budget_fallback.go)
		res += "; waiting: " + reason
	}
	if low, ok := e.githubLow(w.PollIdentity, posting); ok { // github_floor.go: a forced round waits for the budget too
		res += "; waiting: " + low.text()
	}
	return res
}

// reviewTarget is what a review request asks a round of: the PR, its
// repository and watch, and the roles asked for.
type reviewTarget struct {
	repo      store.Repo
	pr        store.PR
	w         *config.Watch
	requested []string
}

// reviewTarget resolves the PR of p, or says why a round of it cannot be
// asked for now.
func (e *Engine) reviewTarget(ctx context.Context, p ReviewPayload) (reviewTarget, error) {
	repo, pr, err := e.resolve(ctx, p.PRTarget)
	if err != nil {
		return reviewTarget{}, err
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	if why := e.codexFlagRefusal(ctx, label, pr); why != "" { // codex_flag.go
		return reviewTarget{}, errors.New(why)
	}
	switch st, fixing, err := e.fixState(ctx, pr.ID); { // fix.go: the loop forces its own re-review
	case err != nil:
		return reviewTarget{}, fmt.Errorf("%s: %w", label, err)
	case fixing:
		return reviewTarget{}, fmt.Errorf("%s: %s", label, fixRunningSentence(st))
	}
	if p.FixRef != nil { // fix_factory.go: the factory's re-review of its fixer's push
		if why := e.fixRefRefusal(ctx, pr, label, p); why != "" {
			return reviewTarget{}, errors.New(why)
		}
	} else if why := e.factoryReviewRefusal(ctx, pr, label); why != "" { // fix_lease.go: the factory's push asks for its own re-review
		return reviewTarget{}, errors.New(why)
	}
	w := e.cfg.WatchFor(repo.FullName())
	merged := postMerge(pr)
	switch {
	case w == nil:
		return reviewTarget{}, fmt.Errorf("%s is not watched (no [[watch]] covers it)", repo.FullName())
	case slices.Contains(store.InFlightStates, pr.State) || e.roundActiveBesidesWhiteboard(pr.ID): // a whiteboard job yields, below
		return reviewTarget{}, fmt.Errorf("%s: a round is already in progress (%s)", label, pr.State)
	case merged:
		if why := postMergeRefusal(label, pr); why != "" {
			return reviewTarget{}, errors.New(why)
		}
	case pr.GHState == store.GHClosed:
		return reviewTarget{}, fmt.Errorf("%s was closed without merging (%s, GitHub %s): only open or merged PRs are reviewed", label, pr.State, pr.GHState)
	case slices.Contains(closingStates, pr.State) || pr.GHState != store.GHOpen:
		return reviewTarget{}, fmt.Errorf("%s is not open (%s, GitHub %s): only open or merged PRs are reviewed", label, pr.State, pr.GHState)
	}
	if p.As != "" && e.cfg.IdentityByName(p.As) == nil {
		return reviewTarget{}, fmt.Errorf("unknown identity %q", p.As)
	}
	asked := slices.Clone(p.Roles)
	if p.Simplify {
		asked = append(asked, "simplify")
	}
	requested, err := e.resolveRequested(repo, asked)
	if err != nil {
		return reviewTarget{}, fmt.Errorf("%s: %w", label, err)
	}
	if e.whiteboardHolds(pr.ID) { // every other refusal passed: the job stops for the request (answerYielding)
		return reviewTarget{}, heldByWhiteboard(repo, pr, nil)
	}
	return reviewTarget{repo: repo, pr: pr, w: w, requested: requested}, nil
}

// forceReview forces pr's next round, as requestReview decided it may run:
// forced=1, throttle and backoff cleared, the PR queued (or
// rereview_pending), which Candidates then puts first, with what p asks for
// it (a dry run, fresh sessions, the requested roles, a re-decision of the
// replies, a posting identity). by names who asks in the pr.forced event
// ("magnum review"; "magnum fix" for the fix loop's re-review, which calls it
// directly: the loop's own review is not refused while the loop runs, and,
// being no act of the operator's, leaves the stalemate threads flagged for
// them; approvalBy likewise for the full pass after a held review,
// approval_hold.go). It returns the state the PR moved to.
func (e *Engine) forceReview(ctx context.Context, repo store.Repo, pr store.PR, p ReviewPayload, requested []string, by string) (string, error) {
	// The dry-run marker is settled before the PR is forced: a forced PR
	// must never run in the wrong mode because a kv write failed.
	wroteMarker, err := e.markDryRun(ctx, pr, p.DryRun)
	if err != nil {
		return "", err
	}
	to := claimableState(pr)
	err = e.st.TransitionPR(ctx, pr.ID, []string{pr.State}, to, func(u *store.PRUpdate) {
		forcedNow(u) // review_click.go
		if p.As != "" {
			u.Set("identity", p.As)
		}
	})
	if err != nil {
		if wroteMarker {
			e.delKV(ctx, store.KVPRDryRun(pr.ID))
		}
		return "", err
	}
	e.endReviewClick(ctx, pr.ID, "another review of the PR took its place") // review_click.go: this one is bound to no head
	e.addRequested(ctx, pr.ID, requested...)
	if p.As != "" {
		e.setKV(ctx, KVPRIdentityPinned(pr.ID), p.As) // never migrated to the watch's identity
	}
	switch {
	case p.Full:
		e.setKV(ctx, store.KVPRFresh(pr.ID), store.FreshFullPass)
	case p.Fresh:
		e.setKV(ctx, store.KVPRFresh(pr.ID), "1")
	}
	if p.Replies {
		e.setKV(ctx, kvPRRedecide(pr.ID), "1")
	} else {
		e.delKV(ctx, kvPRRedecide(pr.ID)) // this request is a review, whatever an earlier one asked
	}
	e.keepFixRef(ctx, repo, pr, p, by) // fix_factory.go: the factory's fix this round re-reviews, or none
	if p.FixRef != nil {
		by = factoryFixBy
	}
	// the fix loop's re-review, the factory's and a held review's full pass are no act of the operator's
	if by != fixBy && by != approvalBy && by != factoryFixBy {
		e.seeStalemates(ctx, pr.ID) // the operator acts on the PR: the threads magnum stopped arguing in are seen
	}
	forced := "forced"
	if postMerge(pr) {
		forced = "forced, post-merge"
	}
	e.event(ctx, "info", prSubject(repo, pr.Number), "pr.forced", fmt.Sprintf("%s: %s → %s (%s)", by, pr.State, to, forced), map[string]any{"by": forcedBy(by, p)})
	return to, nil
}

// forcedBy is who asked for a forced review, for pr.forced's data: by names
// the command or the daemon's part, as forceReview takes it.
func forcedBy(by string, p ReviewPayload) string {
	switch {
	case p.FixRef != nil, p.Asker == incidents.ByFactory:
		return incidents.ByFactory
	case by == fixBy, by == approvalBy:
		return incidents.ByDaemon
	}
	return incidents.ByPerson
}

// markDryRun settles the PR's dry-run marker for a review request before the
// PR is forced: a dry run stores the state the PR returns to afterwards (a
// request replayed after a crash, or a second one while the first is
// pending, keeps the state from before the first); a real one removes any
// marker. It reports whether it wrote a new marker. Errors are returned, so
// the request fails instead of running in the wrong mode.
func (e *Engine) markDryRun(ctx context.Context, pr store.PR, dry bool) (bool, error) {
	key := store.KVPRDryRun(pr.ID)
	if !dry {
		if err := e.st.DeleteKV(ctx, key); err != nil {
			return false, fmt.Errorf("clear the dry-run marker: %w", err)
		}
		return false, nil
	}
	_, ok, err := e.st.GetKV(ctx, key)
	if err != nil {
		return false, fmt.Errorf("read the dry-run marker: %w", err)
	}
	if ok && pr.Forced {
		return false, nil
	}
	if err := e.st.SetKV(ctx, key, pr.State); err != nil {
		return false, fmt.Errorf("set the dry-run marker: %w", err)
	}
	return true, nil
}

// resolveRequested resolves requested role names or aliases against the
// roles of the repository's watch; an unknown role, the judge (it always
// runs) and a runs = "never" role are refused.
func (e *Engine) resolveRequested(repo store.Repo, asked []string) ([]string, error) {
	w := e.cfg.WatchFor(repo.FullName())
	var out []string
	for _, s := range asked {
		if strings.TrimSpace(s) == "" {
			continue
		}
		r, ok := e.cfg.RoleByNameOrAlias(w, s)
		switch {
		case !ok:
			return nil, fmt.Errorf("unknown role %q (the roles of %s: %s)", s, repo.FullName(), strings.Join(roleNames(e.cfg.RolesFor(w)), ", "))
		case r.Runs == config.RunsNever:
			return nil, fmt.Errorf("role %s is disabled (runs = \"never\")", r.Name)
		case r.Judge:
			continue // the judge runs every round anyway
		}
		if !slices.Contains(out, r.Name) {
			out = append(out, r.Name)
		}
	}
	return out, nil
}

// requestPin pins or unpins a PR and its slot, or a slot (magnum pin|unpin,
// magnum slots pin|unpin). Either way an open's hold on the PR goes
// (open_hold.go): a pin makes it a lasting pin, which the answer says, and
// an unpin ends it with the pin.
func (e *Engine) requestPin(ctx context.Context, p TargetPayload, pin bool) (string, error) {
	verb := map[bool]string{true: "pinned", false: "unpinned"}[pin]
	var slot store.Slot
	hasSlot, wasPinned, wasHeld := false, false, false
	label, subject := p.Slot, ""
	if p.Slot != "" {
		sl, err := e.st.SlotByName(ctx, p.Slot)
		if err != nil {
			return "", err
		}
		slot, hasSlot = sl, true
		if sl.PRID != nil {
			// The PR's flag first: a slot changed under a PR whose flag
			// stays as it was would hold or free the slot against it.
			if err := e.st.UpdatePR(ctx, *sl.PRID, func(u *store.PRUpdate) { u.Set("pinned", pin) }); err != nil {
				return "", fmt.Errorf("%s %s: write the PR's pinned flag: %w", verb, sl.Name, err)
			}
			wasHeld = e.dropOpenHold(ctx, *sl.PRID)
		}
	} else {
		repo, pr, err := e.resolve(ctx, p.PRTarget)
		if err != nil {
			return "", err
		}
		label, subject = fmt.Sprintf("%s#%d", repo.FullName(), pr.Number), prSubject(repo, pr.Number)
		if err := e.st.UpdatePR(ctx, pr.ID, func(u *store.PRUpdate) { u.Set("pinned", pin) }); err != nil {
			return "", err
		}
		wasHeld = e.dropOpenHold(ctx, pr.ID) && pr.Pinned
		if slot, hasSlot, err = e.slotOf(ctx, pr.ID); err != nil {
			return "", err
		}
		wasPinned = pr.Pinned || slot.Pinned
	}
	answer := ""
	if hasSlot && e.d.Slots != nil {
		var err error
		if pin {
			err = e.d.Slots.Pin(ctx, slot)
		} else {
			err = e.d.Slots.Unpin(ctx, slot)
		}
		if err != nil {
			return "", fmt.Errorf("%s %s: %w", verb, slot.Name, err)
		}
		label += " (slot " + slot.Name + ")"
		// A PR that was not pinned, unpinned to hand back its slot's hold: the
		// answer says which hold, since no pin went.
		if !pin && p.Slot == "" && !wasPinned {
			answer = e.acknowledgedHold(ctx, slot) // review_unpin.go
		}
	}
	if answer == "" {
		answer = verb + " " + label
	}
	if pin && wasHeld {
		answer += ": magnum open's hold is now a lasting pin (`magnum unpin` lets go)"
	}
	e.pinEvent(ctx, subject, slot, p.Slot != "", pin, answer) // review_unpin.go
	return answer, nil
}

// requestMute mutes or unmutes a PR. Muting a PR GitHub no longer lists as
// open (merged or closed) also clears its forced mark, unless a post-merge
// round is due or running: the mark a review request left on a PR that closed
// before its round ran would keep the PR flagged merged unreviewed
// (store.IsMergedUnreviewed counts a muted PR that is forced), and the mute is
// how the user dismisses that flag. The clear is its own compare-and-set on the
// state the decision read, so a post-merge review requested in between keeps
// its mark. An unmute never sets the mark again: the flag comes back with the
// PR unmuted.
//
// A mute takes a PR waiting for an automatic round (queued, rereview_pending,
// not forced) out of the queue at once: it becomes ineligible with the
// filters' reason, as the next restart's reclassification would make it, and
// an unmute decides its eligibility again. The mute's reason (p.Reason) goes
// into the answer and the pr.muted event.
func (e *Engine) requestMute(ctx context.Context, p TargetPayload, mute bool) (string, error) {
	repo, pr, err := e.resolve(ctx, p.PRTarget)
	if err != nil {
		return "", err
	}
	label := fmt.Sprintf("%s#%d", repo.FullName(), pr.Number)
	reason := clipRunes(strings.Join(strings.Fields(p.Reason), " "), muteReasonRunes)
	if mute && reason != "" {
		label += " (" + reason + ")"
	}
	if err := e.st.UpdatePR(ctx, pr.ID, func(u *store.PRUpdate) {
		u.Set("muted", mute)
		if !mute && deref(pr.SkipReason) == SkipIgnored {
			u.Set("skip_reason", nil) // magnum ignore's mark goes with its mute
		}
	}); err != nil {
		return "", err
	}
	// A request declined before is older than the mute, or than the unmute
	// that hands the PR back to its filters: the status comment goes by the
	// PR's state again.
	e.delKV(ctx, kvPRRequestDeclined(pr.ID))
	dismissed := false
	if mute && pr.Forced && pr.GHState != store.GHOpen && !slices.Contains(postMergeRoundStates, pr.State) {
		switch err := e.st.TransitionPR(ctx, pr.ID, []string{pr.State}, "", func(u *store.PRUpdate) {
			u.Set("forced", false)
		}); {
		case err == nil:
			cur, err := e.st.PRByID(ctx, pr.ID)
			dismissed = err == nil && pr.MergedUnreviewed() && !cur.MergedUnreviewed()
		case errors.Is(err, store.ErrConflict):
			e.log.Info("PR moved on while it was muted; its forced mark stays", "pr", pr.ID, "state", pr.State)
		default:
			return "", err
		}
	}
	if !mute && pr.State == store.PRIneligible {
		if w := e.cfg.WatchFor(repo.FullName()); w != nil {
			cur, err := e.st.PRByID(ctx, pr.ID)
			if err == nil {
				res := store.PRUpsert{PR: cur, Changed: true}
				_ = e.onSeenPR(ctx, repo, *w, pr, res, e.now())
			}
		}
	}
	if mute && !pr.Forced && slices.Contains(waitingStates, pr.State) {
		// A round that claimed the PR in between finds it muted at its end.
		if err := e.markIneligible(ctx, pr, waitingStates, skipMuted, false, e.now()); err != nil && !errors.Is(err, store.ErrConflict) {
			return "", err
		}
	}
	if mute {
		msg, data := "muted", map[string]any{}
		if reason != "" {
			msg, data["reason"] = "muted: "+reason, reason
		}
		e.event(ctx, "info", prSubject(repo, pr.Number), EvPRMuted, msg, data)
		e.seeStalemates(ctx, pr.ID) // stalemate.go
		if dismissed {
			return "muted " + label + ": merged-unreviewed flag dismissed", nil
		}
		return "muted " + label, nil
	}
	return "unmuted " + label, nil
}

const (
	// skipMuted is the skip reason of a muted PR: eligibility.Classify's.
	skipMuted = mutedReason
	// muteReasonRunes bounds a mute's reason.
	muteReasonRunes = 200
)

// waitingStates are the states of a PR waiting for a round.
var waitingStates = []string{store.PRQueued, store.PRRereviewPending}

func (e *Engine) requestPause(ctx context.Context, p PausePayload, pause bool) (string, error) {
	if pause {
		if v, _ := e.getKV(ctx, store.KVDaemonPaused); v != "1" { // a pause renewed keeps its start
			e.setKV(ctx, KVDaemonPausedAt, store.FormatTime(e.now()))
		}
		e.setKV(ctx, store.KVDaemonPaused, "1")
		e.setKV(ctx, store.KVDaemonPausedReason, p.Reason)
		if p.Until != nil && !p.Until.IsZero() {
			e.setKV(ctx, store.KVDaemonPausedUntil, store.FormatTime(*p.Until))
		} else {
			e.delKV(ctx, store.KVDaemonPausedUntil)
		}
		e.event(ctx, "info", "", "daemon.paused", strings.TrimSpace("automation paused "+p.Reason), nil)
		return "paused", nil
	}
	switch {
	case p.Watch != "":
		_, paused := e.getKV(ctx, store.KVWatchPaused(p.Watch))
		if !paused && !slices.ContainsFunc(e.cfg.Watches, func(w config.Watch) bool { return strings.EqualFold(w.Owner, p.Watch) }) {
			return "", fmt.Errorf("no [[watch]] for %q and no pause recorded for it", p.Watch)
		}
		e.delKV(ctx, store.KVWatchPaused(p.Watch))
		return "resumed watch " + p.Watch, nil
	case p.Tool == "all":
		var cleared []string
		note := ""
		for _, t := range e.kinds() {
			if n := e.liftToolPause(ctx, t); note == "" {
				note = n
			}
			cleared = append(cleared, e.clearModelLimits(ctx, t)...)
		}
		return "resumed " + strings.Join(e.kinds(), ", ") + note + modelLimitsNote(cleared), nil
	case p.Tool != "":
		if !e.isKind(p.Tool) {
			return "", fmt.Errorf("unknown tool %q (%s or all)", p.Tool, strings.Join(e.kinds(), ", "))
		}
		note := e.liftToolPause(ctx, p.Tool)
		return "resumed " + p.Tool + note + modelLimitsNote(e.clearModelLimits(ctx, p.Tool)), nil
	}
	e.delKV(ctx, store.KVDaemonPaused, store.KVDaemonPausedReason, store.KVDaemonPausedUntil, KVDaemonPausedAt, KVDaemonPausedHeld)
	if _, ok := e.infraPause(ctx); ok {
		// With its backoff, as a probe that passes: kept, it doubled the pause of
		// the next failure, however much later that came.
		e.clearInfraPause(ctx, true)
		e.event(ctx, "info", "", "infra.resumed", "infrastructure pause lifted (magnum resume)", nil)
	}
	e.event(ctx, "info", "", "daemon.resumed", "automation resumed", nil)
	return "resumed" + e.stillPausedNote(ctx), nil
}

// stillPausedNote names, for a plain resume's answer, each agent kind whose
// pause or shared launch failure's hold (heldNote) it leaves, until when and
// the command that lifts it ("; claude is still paused (usage_limit) until
// 14:00: `magnum resume --tool claude` lifts it"); "" when none is paused or
// held.
func (e *Engine) stillPausedNote(ctx context.Context) string {
	var b strings.Builder
	now := e.now()
	for _, kind := range e.kinds() {
		if p, ok := e.toolPause(ctx, kind); ok && now.Before(p.Until) { // kindPause's rule
			fmt.Fprintf(&b, "; %s is still %s: %s", kind, strings.TrimPrefix(pausedWords(kind, p), kind+" "), resumeToolHint(kind))
		}
		b.WriteString(e.heldNote(ctx, kind)) // kind_hold.go
	}
	return b.String()
}

// liftToolPause is clearToolPause for `magnum resume --tool`, which also
// overrules Codex's reading (overruleBudget) for a kind Codex backs: when it
// lifts a budget-cap pause, and with no such pause when the reading is at
// the soft or the hard cap and no overrule is pending (the soft cap pauses
// nothing, yet it holds the full re-reviews whose Codex turns would refresh
// a reading a switch of Codex account made stale). Either is one
// tool.resumed event, and the answer's note says what it means ("" when
// nothing is overruled). Every resume of the kind, a pause or not, is a
// lift (noteLift): a reviewer's failure from before it pauses the kind no
// more at a round's settle; it also lifts a shared launch failure's hold of
// the kind (liftKindHold). For codex it also overrules the hold of new
// Codex sessions by hooks without a trust entry until hooks.json changes
// (overruleHooksHold), which the answer's note says too.
func (e *Engine) liftToolPause(ctx context.Context, tool string) string {
	p, paused := e.toolPause(ctx, tool)
	e.clearToolPause(ctx, tool)
	e.noteLift(ctx, tool)
	e.liftKindHold(ctx, tool, liftRequest, "lifted by magnum resume --tool "+tool) // kind_hold.go
	note := e.overruleOnLift(ctx, tool, p, paused)
	if tool == agents.KindCodex && e.overruleHooksHold(ctx) {
		note += " (" + HooksOverruledNote + ")"
	}
	return note
}

// overruleOnLift is liftToolPause's overrule of Codex's reading: the
// answer's note, "" when nothing is overruled.
func (e *Engine) overruleOnLift(ctx context.Context, tool string, p toolPause, paused bool) string {
	switch {
	case paused && p.Reason == BudgetPauseReason:
		e.overruleBudget(ctx)
		e.event(ctx, "info", "tool:"+tool, "tool.resumed", tool+" pause ("+BudgetPauseReason+") lifted by magnum resume: "+BudgetOverruledNote, nil)
	case slices.Contains(e.budgetKinds(), tool):
		level, snap := e.budgetLevel() // OK below the soft cap, before any reading and under a pending overrule
		if level == usage.OK {
			return ""
		}
		e.overruleBudget(ctx)
		e.event(ctx, "info", "tool:"+tool, "tool.resumed", fmt.Sprintf("%s resumed by magnum resume at the %s cap (Codex budget %.0f%% used): %s",
			tool, level, snap.Used(), BudgetOverruledNote), nil)
	default:
		return ""
	}
	return " (" + BudgetOverruledNote + ")"
}

// BudgetOverruledNote is what a resume of a budget-cap pause means (the
// CLI's offline resume says it too).
const BudgetOverruledNote = "the Codex budget caps wait for Codex's next reading"

// clearModelLimits lifts kind's per-model limits (ClearModelLimits) and
// returns them as "kind/model".
func (e *Engine) clearModelLimits(ctx context.Context, kind string) []string {
	models, err := ClearModelLimits(ctx, e.st, kind)
	if err != nil {
		e.log.Warn("clear model limits", "kind", kind, "err", err)
	}
	out := make([]string, len(models))
	for i, m := range models {
		out[i] = kind + "/" + m
	}
	if len(out) > 0 {
		e.event(ctx, "info", "tool:"+kind, "tool.model_limits_cleared", "model limits cleared: "+strings.Join(out, ", "), nil)
	}
	return out
}

// modelLimitsNote is ` (model limits cleared: codex/x)` for a resume's answer.
func modelLimitsNote(cleared []string) string {
	if len(cleared) == 0 {
		return ""
	}
	return " (model limits cleared: " + strings.Join(cleared, ", ") + ")"
}

// cleanupAsync hands a release/cleanup request to the heavy worker, which
// completes it with the rendered report: failed when an action failed, or
// when every action wanted its slug typed and none was (nothing ran).
func (e *Engine) cleanupAsync(ctx context.Context, id int64, p CleanupPayload) {
	if e.d.Cleanup == nil {
		e.complete(ctx, id, errors.New("cleanup is not available"), "")
		return
	}
	e.heavyRequest(id, func(ctx context.Context) (string, error) {
		plan := p.Plan
		if plan == nil {
			opts := p.Options
			opts.DryRun = opts.DryRun || e.d.DryRun
			pl, err := e.d.Cleanup.Plan(ctx, opts)
			if err != nil {
				return "", err
			}
			plan = &pl
		}
		plan.AskedBy(incidents.ByPerson)
		if e.d.DryRun {
			plan.DryRun = true
		}
		rep, err := e.d.Cleanup.Apply(ctx, *plan, p.Confirmed)
		out := strings.TrimSpace(cleanup.Render(*plan) + "\n" + cleanup.RenderReport(rep))
		if err == nil && rep.NothingConfirmed() { // a request that did nothing is no done (request 520)
			err = cleanup.ErrNothingDropped
		}
		if err != nil {
			return "", fmt.Errorf("%s\n%w", out, err)
		}
		return out, nil
	})
}

// heavyRequest runs fn for request id on the heavy worker and completes the
// request with its result. The request stays in flight (skipped by
// handleRequests) until then; a full queue leaves it pending for the next
// tick. A panic in fn completes the request as failed, so it does not run,
// and panic, again on every tick.
func (e *Engine) heavyRequest(id int64, fn func(ctx context.Context) (string, error)) {
	e.mu.Lock()
	e.inflight[id] = true
	e.mu.Unlock()
	done := func() {
		e.mu.Lock()
		delete(e.inflight, id)
		e.mu.Unlock()
	}
	key := fmt.Sprintf("request:%d", id)
	queued := e.enqueueHeavy(key, func(ctx context.Context) error {
		defer done()
		var res string
		var err error
		if e.safely(ctx, "heavy job "+key, "", func() { res, err = fn(ctx) }, func(ctx context.Context, msg string) {
			e.complete(ctx, id, errors.New("panicked: "+msg), "")
		}) {
			return nil // logged and recorded as engine.panic
		}
		if ctx.Err() != nil {
			return err // shutting down: the request stays pending for the next daemon (steps resume)
		}
		e.complete(ctx, id, err, res)
		return err
	})
	if !queued {
		done()
	}
}
