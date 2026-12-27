package engine

// The one replacement of an agent stuck on a lost login (DECISIONS "A
// session stuck on a lost login is replaced once, on proof"). Such an agent
// stays blocked after the login is back: no key and no prompt moves it, and
// no login made elsewhere reaches its process. Each is one incident, by its
// session and the time its turn failed, kept in kv (loginIncident) so that a
// daemon's restart neither forgets nor repeats what was tried:
//   - while its kind is paused for the login, the pause holds the PR;
//   - then, once the login is proven to be back (loginProved) and nothing
//     speaks against it (loginLook), its process gets one SIGTERM, no key is
//     typed, and the next prompt resumes its conversation in a new process;
//   - an attempt that failed is not repeated, and an incident nothing may be
//     tried for within loginNeedsAfter of the login's return ends the same
//     way: the PR needs you, with the plain cause.
// The incident owns the hold of its PR's rounds (loginGate) and ends with
// its session: replaced, or ended by a person, by the PR's close or by the
// pane's own end. Then a PR it raised goes back in line.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// loginNeedsAfter is how long after the login is back an incident may wait
// for what its replacement lacks before its PR needs you.
const loginNeedsAfter = 20 * time.Minute

// The events of an incident, on its PR. All carry the same data: incident
// (its id), session, role, kind, run, cause (loginCause), failed_at and at.
// login.repaired and login.needs_person come at most once an incident, so a
// count of each by incident says how many magnum ended and how many a person
// had to.
const (
	eventLoginIncident     = "login.incident"      // info: an agent sits on its login error
	eventLoginRepairBegin  = "login.repair_begin"  // info: its one replacement starts
	eventLoginRepairNone   = "login.repair_none"   // info: it changed right before, so nothing was done
	eventLoginRepairFailed = "login.repair_failed" // warn: the replacement failed; no second one comes
	eventLoginRepaired     = "login.repaired"      // info: it was replaced
	eventLoginNeedsPerson  = "login.needs_person"  // warn: magnum will not or could not replace it
)

// loginCause is why an incident needs a person, or waits: a hold of
// agents.LoginStuck, or one of these.
type loginCause = agents.LoginHold

const (
	causeUnproven    loginCause = "login_unproven"       // nothing proves that the login works again
	causePerson                 = agents.LoginHoldPerson // a person typed in the PR's panes since the prompt whose turn failed
	causeActive      loginCause = "person_active"        // a person typed in them within human_cooldown
	causePinned      loginCause = "pinned"               // the PR or its slot is pinned or held
	causeFailed      loginCause = "replace_failed"       // the one attempt failed
	causeInterrupted loginCause = "interrupted"          // the daemon stopped during the one attempt
	causeUnread      loginCause = "unread"               // a fact the replacement needs could not be read
	causeChanged     loginCause = "changed"              // it changed right before each try, until loginNeedsAfter passed
)

// loginCauseWords are the causes as a PR's attention says them.
var loginCauseWords = map[loginCause]string{
	agents.LoginHoldNotLoggedOut: "its pane does not say for sure that it waits for its login",
	agents.LoginHoldRunning:      "a run of it has not ended",
	agents.LoginHoldNoProof:      "its own record does not say that its last turn ended on the login",
	agents.LoginHoldDialog:       "its screen shows a dialog",
	agents.LoginHoldDraft:        "its composer holds text",
	agents.LoginHoldUnreadable:   "its composer cannot be read",
	agents.LoginHoldNoProcess:    "its process cannot be told for sure",
	agents.LoginHoldConversation: "nothing proves that its pane still runs its conversation",
	causeUnproven:                "nothing proves that the login works again",
	causeActive:                  "someone types in the PR's panes",
	causePinned:                  "the PR or its slot is pinned",
	causePerson:                  "someone typed in the PR's panes since",
	causeFailed:                  "the one try to end it failed",
	causeInterrupted:             "the daemon stopped during the one try to end it",
	causeUnread:                  "what the replacement needs to know could not be read",
	causeChanged:                 "it changed each time magnum was about to end it",
}

// loginIncident is one agent stuck on a lost login: what it is, when its
// turn failed (zero while unproven), when magnum found it and saw its login
// back, when the one replacement was tried, how it failed ("" not), and
// when a person was asked.
type loginIncident struct {
	Session  int64      `json:"session"`
	PR       int64      `json:"pr"`
	Role     string     `json:"role"`
	Kind     string     `json:"kind"`
	Run      string     `json:"run,omitempty"`
	FailedAt time.Time  `json:"failed_at,omitzero"`
	FoundAt  time.Time  `json:"found_at"`
	BackAt   time.Time  `json:"back_at,omitzero"`
	TriedAt  time.Time  `json:"tried_at,omitzero"`
	Failed   loginCause `json:"failed,omitempty"`
	NeedsAt  time.Time  `json:"needs_at,omitzero"`
}

// id names the incident: its session and the time its turn failed, or, with
// no proof of that, when it was found.
func (in loginIncident) id() string {
	return fmt.Sprintf("%d@%s", in.Session, store.FormatTime(cmp.Or(in.FailedAt, in.FoundAt)))
}

// kvLoginIncident is session id's incident (loginIncident, JSON).
func kvLoginIncident(id int64) string { return fmt.Sprintf("login.incident.%d", id) }

// kvLoginLost is when a login check of kind last failed (health): one that
// passes later found the login changed since. kvLoginProved is when
// loginProved's own check last passed on a login that changed,
// kvLoginChecked when it last asked.
func kvLoginLost(kind string) string    { return kind + ".login_lost_at" }
func kvLoginProved(kind string) string  { return kind + ".login_proved_at" }
func kvLoginChecked(kind string) string { return kind + ".login_checked_at" }

// saveLogin writes the incident; an attempt goes on only once it is written.
func (e *Engine) saveLogin(ctx context.Context, in loginIncident) error {
	return writeKVJSON(ctx, e, kvLoginIncident(in.Session), "login incident", in)
}

// loginIncidentOf is session id's incident.
func (e *Engine) loginIncidentOf(ctx context.Context, id int64) (in loginIncident, ok bool) {
	raw, ok := e.getKV(ctx, kvLoginIncident(id))
	return in, ok && json.Unmarshal([]byte(raw), &in) == nil
}

// loginIncidents are the incidents, by session id.
func (e *Engine) loginIncidents(ctx context.Context) []loginIncident {
	keys, err := e.st.KVKeys(ctx, "login.incident.*")
	if err != nil {
		e.warnUnlessStopped(ctx, err, "the agents stuck on a lost login")
		return nil
	}
	var out []loginIncident
	for _, k := range keys {
		var id int64
		if _, err := fmt.Sscanf(k, "login.incident.%d", &id); err != nil {
			continue
		}
		if in, ok := e.loginIncidentOf(ctx, id); ok {
			out = append(out, in)
		}
	}
	slices.SortFunc(out, func(a, b loginIncident) int { return cmp.Compare(a.Session, b.Session) })
	return out
}

// loginStuckRole is the role of the PR's agent whose incident needs a
// person ("" none).
func (e *Engine) loginStuckRole(ctx context.Context, prID int64) string {
	for _, in := range e.loginIncidents(ctx) {
		if in.PR == prID && !in.NeedsAt.IsZero() {
			return in.Role
		}
	}
	return ""
}

// loginEvent records an event of the incident.
func (e *Engine) loginEvent(ctx context.Context, level, kind string, in loginIncident, cause loginCause, msg string) {
	data := map[string]any{"incident": in.id(), "session": in.Session, "role": in.Role, "kind": in.Kind, "run": in.Run,
		"cause": string(cause), "at": store.FormatTime(e.now())}
	if !in.FailedAt.IsZero() {
		data["failed_at"] = store.FormatTime(in.FailedAt)
	}
	subject := ""
	if pr, err := e.st.PRByID(ctx, in.PR); err == nil {
		subject = e.prLabelSubject(ctx, pr)
	}
	e.event(ctx, level, subject, kind, in.Role+" "+msg, data)
}

// tendLogins opens an incident for every session the tick found blocked on
// its login error, ends those whose session is gone, and takes the step due
// for each other one (tendLogin).
func (e *Engine) tendLogins(ctx context.Context, ts tickState) {
	if e.d.Agents == nil || e.d.DryRun || !ts.herdrUp {
		return
	}
	stuck := map[int64]store.Session{}
	for _, ss := range ts.loggedOut {
		for _, s := range ss {
			stuck[s.ID] = s
			if _, ok := e.loginIncidentOf(ctx, s.ID); !ok {
				e.openLogin(ctx, s, agents.LoginEnd{})
			}
		}
	}
	for _, in := range e.loginIncidents(ctx) {
		if s, ok := stuck[in.Session]; ok {
			e.tendLogin(ctx, in, s)
		} else {
			e.endLogin(ctx, in)
		}
	}
}

// openLogin records a new incident of session s, whose failed turn is end
// (zero: not proven).
func (e *Engine) openLogin(ctx context.Context, s store.Session, end agents.LoginEnd) loginIncident {
	in := loginIncident{Session: s.ID, PR: s.PRID, Role: s.Role, Kind: e.sessionKind(s), Run: end.Run, FailedAt: end.At, FoundAt: e.now()}
	if err := e.saveLogin(ctx, in); err != nil {
		e.warnUnlessStopped(ctx, err, "an agent stuck on a lost login", "session", s.ID)
		return in
	}
	e.loginEvent(ctx, "info", eventLoginIncident, in, "", "sits on its login error; its PR's reviews wait for the login")
	return in
}

// endLogin ends an incident whose session no longer sits on its login error:
// a PR it raised goes back in line, and the record goes with the session.
// One that still reads as blocked (its pane could not be read this tick), or
// that lives on, keeps its record, so no try is ever repeated.
func (e *Engine) endLogin(ctx context.Context, in loginIncident) {
	if e.roundActive(in.PR) {
		return
	}
	s, err := e.st.SessionByID(ctx, in.Session)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return
	}
	live := err == nil && isLive(s)
	if live && herdr.Status(deref(s.AgentStatus)) == herdr.StatusBlocked {
		return
	}
	if !e.reserveSlotWork(in.PR, loginHeld) {
		return // its replacement runs: that says how it ended
	}
	defer e.endEviction(in.PR)
	if in, _ = e.loginIncidentOf(ctx, in.Session); in.Session == 0 {
		return
	}
	if !in.TriedAt.IsZero() && in.Failed == "" { // the daemon stopped during the try
		if live {
			in.Failed = causeInterrupted
			e.keepLogin(ctx, in)
		} else {
			e.loginEvent(ctx, "info", eventLoginRepaired, in, "", "was replaced: its next prompt resumes it in a new process")
		}
	}
	if !e.freeLoginPR(ctx, in) {
		return // the next tick tries again
	}
	if !live {
		e.delKV(ctx, kvLoginIncident(in.Session))
	}
}

// freeLoginPR puts the PR back in line when an incident raised it
// (loginRaised); false when that failed and is worth another try.
func (e *Engine) freeLoginPR(ctx context.Context, in loginIncident) bool {
	pr, err := e.st.PRByID(ctx, in.PR)
	if err != nil {
		return errors.Is(err, store.ErrNotFound)
	}
	if !e.loginRaised(ctx, pr) {
		return true
	}
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		return false
	}
	w := e.cfg.WatchFor(repo.FullName())
	if w == nil {
		return true
	}
	_, err = e.requeueParked(ctx, pr, *w, e.now(), pr.Attempts)
	return err == nil
}

// loginRaised reports whether a login incident raised pr (needLoginPerson):
// agent_busy with no episode of busy_stale.go.
func (e *Engine) loginRaised(ctx context.Context, pr store.PR) bool {
	kind, _ := e.getKV(ctx, KVPRAttention(pr.ID))
	_, stale := e.staleRecOf(ctx, pr.ID)
	return pr.State == store.PRNeedsAttention && kind == attention.KindAgentBusy && !stale
}

// loginHeld is what dispatch shows of a PR whose agent is being replaced.
const loginHeld = "its agent stuck on a lost login is replaced"

// tendLogin takes the step due for the incident of session s, which the tick
// found blocked on its login error. Nothing happens while its kind is paused
// for the login, the pause's hold, or while a round or a job holds the PR.
func (e *Engine) tendLogin(ctx context.Context, in loginIncident, s store.Session) {
	if e.roundActive(in.PR) {
		return
	}
	if e.LoginPaused(ctx, in.Kind) {
		if !in.BackAt.IsZero() { // lost again: the wait for what is missing starts over
			in.BackAt = time.Time{}
			e.keepLogin(ctx, in)
		}
		return
	}
	pr, err := e.st.PRByID(ctx, in.PR)
	if err != nil {
		return
	}
	end, cause := e.loginLook(ctx, pr, s)
	switch {
	case end.At.IsZero() || end.At.Equal(in.FailedAt):
	case in.FailedAt.IsZero():
		in.FailedAt, in.Run = end.At, end.Run
		e.keepLogin(ctx, in)
	default: // a later turn of the same session failed: another incident
		in = e.openLogin(ctx, s, end)
	}
	if in.BackAt.IsZero() {
		in.BackAt = e.now()
		e.keepLogin(ctx, in)
	}
	switch {
	case in.Failed != "":
		e.needLoginPerson(ctx, in, pr, in.Failed)
	case !in.TriedAt.IsZero():
		// The try's job holds the reservation from before it is recorded
		// until its result is: with none held, a daemon stopped in between.
		if !e.reserveSlotWork(in.PR, loginHeld) {
			return
		}
		cur, ok := e.loginIncidentOf(ctx, in.Session)
		if ok && !cur.TriedAt.IsZero() && cur.Failed == "" {
			cur.Failed = causeInterrupted
			e.keepLogin(ctx, cur)
		}
		e.endEviction(in.PR)
	case cause == "":
		if !e.reserveSlotWork(in.PR, loginHeld) {
			return
		}
		if !e.enqueueHeavy(fmt.Sprintf("login_repair:%d", in.Session), e.loginRepairJob(in.Session, in.PR)) {
			e.endEviction(in.PR)
		}
	case cause == causeActive && in.NeedsAt.IsZero():
		// The only cause that asks nobody: a person is at work there, and
		// their cooldown ends by itself. A pin or a held slot asks as every
		// other one does: nothing else says that a paused round waits for it.
	case e.now().Sub(in.BackAt) >= loginNeedsAfter:
		e.needLoginPerson(ctx, in, pr, cause)
	}
}

// keepLogin is saveLogin where a failed write only repeats the step.
func (e *Engine) keepLogin(ctx context.Context, in loginIncident) {
	if err := e.saveLogin(ctx, in); err != nil {
		e.warnUnlessStopped(ctx, err, "an agent stuck on a lost login", "session", in.Session)
	}
}

// loginLook reads everything the replacement of session s of pr rests on:
// cause is "" only when all of it holds, and end is what proves the failed
// turn (zero without a proof).
func (e *Engine) loginLook(ctx context.Context, pr store.PR, s store.Session) (end agents.LoginEnd, cause loginCause) {
	if cause = e.loginKept(ctx, pr.ID, time.Time{}); cause != "" {
		return end, cause
	}
	end, hold, err := e.d.Agents.LoginStuck(ctx, s)
	switch {
	case err != nil:
		e.warnUnlessStopped(ctx, err, "an agent stuck on a lost login: its proof", "session", s.ID)
		return agents.LoginEnd{}, causeUnread
	case hold != "":
		return agents.LoginEnd{}, hold
	}
	if cause = e.loginKept(ctx, pr.ID, end.Prompted); cause != "" {
		return end, cause
	}
	if !e.loginProved(ctx, e.sessionKind(s), end.At) {
		return end, causeUnproven
	}
	return end, ""
}

// loginKept is why a person keeps the agents of PR prID, read now: a pin, a
// held slot and, for the turn whose prompt was submitted at prompted (zero:
// not asked), someone in the PR's panes since then, or within
// human_cooldown. A person's own turn there can have failed on the login
// too, so the prompt counts and not the failure. A fact that cannot be read
// keeps them as well ("" nothing does).
func (e *Engine) loginKept(ctx context.Context, prID int64, prompted time.Time) loginCause {
	pr, err := e.st.PRByID(ctx, prID)
	if err != nil {
		return causeUnread
	}
	slot, has, err := e.slotOf(ctx, prID)
	switch {
	case err != nil:
		return causeUnread
	case e.pinnedPR(ctx, pr) || has && (slot.Pinned || slot.HoldReason != nil):
		return causePinned
	}
	h := pr.HumanActiveAt
	switch {
	case h == nil || prompted.IsZero():
		return ""
	case e.now().Before(e.cfg.Daemon.CooldownUntil(h)):
		return causeActive
	case !h.Before(prompted):
		return causePerson
	}
	return ""
}

// loginProved reports whether the login of kind works again after failed,
// when one of its turns lost it. A turn of the kind that began after it and
// brought its result proves it. Else the login must have changed since: a
// login check failed after it (kvLoginLost), or its file or its account
// changed after it. A check asked here, at most once each loginRecheck,
// must then pass; alone it proves nothing, since it passes with a login its
// service no longer takes (LoginStamp).
func (e *Engine) loginProved(ctx context.Context, kind string, failed time.Time) bool {
	if at, ok := e.kvTime(ctx, kvLoginProved(kind)); ok && at.After(failed) || e.loginUsed(ctx, kind, failed) {
		return true
	}
	stamp, stamped := loginStampTime(e.d.Agents.LoginStamp(kind))
	changed := stamped && stamp.After(failed)
	keys := []string{kvLoginLost(kind)}
	if cli, watched := e.loginOf(kind); watched {
		keys = append(keys, cli.at)
	}
	for _, k := range keys {
		at, ok := e.kvTime(ctx, k)
		changed = changed || ok && at.After(failed)
	}
	now := e.now()
	if at, ok := e.kvTime(ctx, kvLoginChecked(kind)); !changed || ok && now.Sub(at) < loginRecheck {
		return false
	}
	e.setKV(ctx, kvLoginChecked(kind), store.FormatTime(now))
	if err := e.d.Agents.Preflight(ctx, kind); err != nil {
		return false
	}
	e.setKV(ctx, kvLoginProved(kind), store.FormatTime(now))
	return true
}

// loginUsed reports whether a turn of an agent of kind, prompted after
// failed, brought its result.
func (e *Engine) loginUsed(ctx context.Context, kind string, failed time.Time) bool {
	runs, err := e.st.RunsOfRoundsSince(ctx, failed)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "an agent stuck on a lost login: the turns since")
		return false
	}
	return slices.ContainsFunc(runs, func(r store.RoundRun) bool {
		if r.State != store.RunVerified || r.SessionID == nil || r.SubmittedAt == nil || !r.SubmittedAt.After(failed) {
			return false
		}
		s, err := e.st.SessionByID(ctx, *r.SessionID)
		return err == nil && e.sessionKind(s) == kind
	})
}

// loginRepairJob is the one replacement of session id of the PR, under the
// reservation tendLogin took (and ends it). It looks at everything again,
// writes the try down before it acts, so that no restart repeats it, and
// writes how it failed; a session found changed right before the act was not
// touched, and that try does not count, until loginNeedsAfter passed.
//
// A judge's review needs no look of its own here: a run in flight refuses
// the replacement, every ended judge turn read GitHub for its marker before
// its round ended, and one GitHub did not answer for is adopted by the next
// round on its head (pipeline.findUnverified).
func (e *Engine) loginRepairJob(id, prID int64) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		defer e.endEviction(prID)
		in, ok := e.loginIncidentOf(ctx, id)
		if !ok || !in.TriedAt.IsZero() || e.LoginPaused(ctx, in.Kind) {
			return nil
		}
		pr, err := e.st.PRByID(ctx, prID)
		if err != nil {
			return err
		}
		s, err := e.st.SessionByID(ctx, id)
		if err != nil {
			return err
		}
		end, cause := e.loginLook(ctx, pr, s)
		if cause != "" || !end.At.Equal(in.FailedAt) {
			return nil // the next tick looks again
		}
		in.TriedAt = e.now()
		if err := e.saveLogin(ctx, in); err != nil {
			return err
		}
		e.loginEvent(ctx, "info", eventLoginRepairBegin, in, "", "sits on its login error with the login back: magnum ends its process with one SIGTERM and types nothing")
		err = e.d.Agents.ReplaceLoggedOut(ctx, s, end, func(ctx context.Context) error {
			if cause := e.loginKept(ctx, prID, end.Prompted); cause != "" {
				return fmt.Errorf("its PR is kept: %s", cause)
			}
			return nil
		})
		wctx := context.WithoutCancel(ctx) // what happened outlives a stop
		if errors.Is(err, agents.ErrLoginChanged) {
			e.loginEvent(wctx, "info", eventLoginRepairNone, in, "", "changed right before its replacement: left as it is")
			if e.now().Sub(in.BackAt) >= loginNeedsAfter {
				in.Failed = causeChanged // the next tick asks a person
				return e.saveLogin(wctx, in)
			}
			in.TriedAt = time.Time{}
			return e.saveLogin(wctx, in)
		}
		if err != nil {
			e.log.Warn("replace an agent stuck on a lost login", "session", id, "err", err)
			in.Failed = causeFailed
			e.loginEvent(wctx, "warn", eventLoginRepairFailed, in, causeFailed, "could not be replaced; magnum does not try again")
			return e.saveLogin(wctx, in)
		}
		e.loginEvent(wctx, "info", eventLoginRepaired, in, "", "was replaced: its next prompt resumes it in a new process")
		e.closeRetiredPanes(wctx, pr) // as after any park: its pane, a shell now
		if e.freeLoginPR(wctx, in) {
			e.delKV(wctx, kvLoginIncident(id))
			return nil
		}
		in.Failed = causeInterrupted // the record stays only to put the PR back in line (endLogin)
		return e.saveLogin(wctx, in)
	}
}

// loginWords are why magnum leaves the incident's agent, as the PR's
// attention says it: a pin or a held slot with the command that ends it.
func (e *Engine) loginWords(ctx context.Context, pr store.PR, repo store.Repo, cause loginCause) string {
	if cause != causePinned {
		return loginCauseWords[cause]
	}
	if slot, has, err := e.slotOf(ctx, pr.ID); err == nil && has && slot.HoldReason != nil {
		return slotHeldReason(slot)
	}
	return fmt.Sprintf("%s (`magnum unpin %s#%d`)", loginCauseWords[cause], repo.FullName(), pr.Number)
}

// needLoginPerson says once that the incident needs a person, and moves its
// PR, while it waits for a round (forced or not), to needs_attention with the
// plain cause. When that changes later, the PR says the new one, with no
// second ask. A PR nothing waits for stays as it is until a push.
func (e *Engine) needLoginPerson(ctx context.Context, in loginIncident, pr store.PR, cause loginCause) {
	repo, err := e.st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "an agent stuck on a lost login: the PR's repository", "pr", pr.ID)
		return
	}
	words := e.loginWords(ctx, pr, repo, cause)
	if in.NeedsAt.IsZero() {
		in.NeedsAt = e.now()
		if err := e.saveLogin(ctx, in); err != nil {
			e.warnUnlessStopped(ctx, err, "an agent stuck on a lost login", "session", in.Session)
			return
		}
		e.loginEvent(ctx, "warn", eventLoginNeedsPerson, in, cause, "sits on its login error and needs you: "+words)
	}
	stuck := in.Role + " of the last round is stuck on its old login; magnum leaves it: "
	msg := stuck + words
	if e.loginRaised(ctx, pr) {
		if strings.HasPrefix(deref(pr.LastError), stuck) { // not what another role's incident says
			e.noteLastError(ctx, pr, msg)
		}
		return
	}
	from := []string{store.PRQueued, store.PRRereviewPending, store.PRPaused}
	if !slices.Contains(from, pr.State) || pr.GHState != store.GHOpen || pr.Muted {
		return
	}
	e.needsAttentionKeyed(ctx, &roundJob{pr: pr, repo: repo}, pr, from, attention.KindAgentBusy, msg, nil, "login:"+in.id(), staleToastWindow)
}

// loginGate is why pr, some of whose agents sit blocked on their login error
// (sessions), waits: a round would prompt one, be refused and pause the kind
// again each minute. The zero gate when none does, or while the kind's own
// pause holds the round.
func (e *Engine) loginGate(ctx context.Context, sessions []store.Session) gate {
	for _, s := range sessions {
		if !e.LoginPaused(ctx, e.sessionKind(s)) {
			return otherGate(s.Role + " sits on its login error and must restart first")
		}
	}
	return gate{}
}

// requeueMovedLogin puts back in line, once no login pause holds its judge,
// every PR whose round a lost login paused on a head that a push replaced
// since. Its continue would review that old head, and the new one again
// after it: two reviews for one. In line it gets one round, of the head
// there is then, under the ordinary throttle and only while its watch
// accepts it, and the round it lost leaves the day's cap. A round whose
// judge wrote that it posted its review continues, which adopts it.
func (e *Engine) requeueMovedLogin(ctx context.Context) {
	if e.d.DryRun {
		return
	}
	prs, err := e.st.ListPRs(ctx, store.PRFilter{States: []string{store.PRPaused}})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "the rounds a lost login paused")
		return
	}
	for _, pr := range prs {
		if !pausedForLogin(pr) || pr.GHState != store.GHOpen || e.roundActive(pr.ID) {
			continue
		}
		repo, err := e.st.RepoByID(ctx, pr.RepoID)
		if err != nil {
			continue
		}
		w := e.cfg.WatchFor(repo.FullName())
		runs, err := e.st.RunsByPR(ctx, pr.ID)
		if err != nil || w == nil {
			continue
		}
		j := e.latestJudge(runs)
		if !e.judgePrompted(ctx, pr) || j.marker.TargetSHA == pr.HeadSHA { // its judge got no prompt: it starts over on the head there is
			continue
		}
		role, ok := e.cfg.RoleByNameOrAlias(nil, j.prompted.Role)
		if !ok || e.LoginPaused(ctx, role.AgentKind()) {
			continue
		}
		if e.judgePosted(repo, pr, j, role) {
			continue
		}
		why := fmt.Sprintf("the login is back, and a push replaced %s, which its paused round reviewed", textx.ShortSHA(j.marker.TargetSHA))
		err = e.queueWith(ctx, pr, *w, []string{store.PRPaused}, false, e.now(), why, func(u *store.PRUpdate) {
			u.Where("head_sha", pr.HeadSHA)
			u.Set("next_attempt_at", nil)
			u.Set("last_error", nil)
			if deref(pr.RoundsDay) == store.DayKey(e.now()) && pr.RoundsToday > 0 {
				u.Set("rounds_today", pr.RoundsToday-1)
			}
		})
		if err != nil {
			e.log.Info("a round a lost login paused: the PR moved on", "pr", pr.ID, "err", err)
			continue
		}
		e.delKV(ctx, KVPRDeltaCheck(pr.ID), kvPRFullPassRound(pr.ID), kvPRApprovalHoldRound(pr.ID)) // that round's kind ends with it (finish)
	}
}

// judgePosted reports whether j, the judge of pr's paused round in role,
// wrote that it posted its review.
func (e *Engine) judgePosted(repo store.Repo, pr store.PR, j roundJudge, role config.Role) bool {
	path := deref(j.prompted.ReportPath)
	if path == "" {
		path = filepath.Join(e.d.Layout.ReviewDir(repo.Owner, repo.Name, pr.Number, j.marker.TargetSHA), role.ReportFile())
	}
	_, posted := pipeline.LateReview(path, j.marker.ID, j.prompted.ID)
	return posted
}
