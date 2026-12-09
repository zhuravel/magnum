package engine

// The quit before a checkout moves (parkReloading) of an idle agent that
// does not go. From 2026-12-02 to 2026-12-09 51 round setups failed on
// "quit <role> before the checkout moves", each charged, and every run of
// three left its PR needing attention (six PRs in five days) while the
// agent sat idle: the early quit's look refused before its first key (a
// composer that was not bare, a pane off herdr with no hook of the agent
// naming its conversation, a pane that no longer showed it), the agent
// stayed in its pane after the keys, and a wait that ran out read as
// herdr-core unavailable. None of those is the round's fault, and none
// stops on its own on the next tick.
//
// So a quit that does not take is a wait, not a failure (the error wraps
// agents.ErrBusy, which the setup retries after busyRetry, uncharged), and
// it goes on the hard way (Agents.QuitOrForce: ctrl+c, the exit keys, the
// pane closed) once that is safe, never while someone sent a prompt in the
// PR's panes within human_cooldown (human_active_at: a prompt magnum did
// not send; typing alone sets nothing):
//   - an agent still in its pane after the keys: at once, in the same call
//     (the plain quit already sent its keys and waited: the next tick would
//     only repeat them);
//   - a look that sent no key because nothing proves the pane runs the
//     session's conversation, the agent at rest with no dialog and a bare
//     composer (agents.QuitLookError, LookUnproven): after
//     reloadQuitHardAfter over two tries at least;
//   - a composer that is not bare (LookComposer): only once it showed the
//     same text (the refusal's digest) for max(human_cooldown, 3m), and that
//     text is saved to the PR's report folder (drafts/<role>-<time>.txt)
//     before it is cleared (DECISIONS "A quit before a checkout clears a
//     composer only once its text stayed").
//
// QuitOrForce holds the session's turn from the plain quit through the
// hard one and looks again right before the hard quit's first key: the
// session's agent of its kind must lead the pane, at rest, with no dialog
// and a bare composer or the text allowed. Its refusal waits as a quit
// nothing forces, but text that changed since restarts the composer's wait.
//
// A look that found the agent not at rest (at work, blocked, a status
// unknown), no agent of the session's kind leading its pane, a screen it
// cannot read or a dialog on it, and any other refusal, is never forced:
// it waits. The pane backend not answering (herdr.ErrUnavailable, a call's
// timeout) waits uncharged for reloadQuitOutageFor; any other wait for
// reloadQuitWaitFor from the quit's first failure. After that each try is
// charged in plain words of what holds the checkout and what to do, so a
// cause that lasts still ends in needs_attention after the PR's attempts.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/notify"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	// reloadQuitHardAfter is how long a look's refusal holds a session
	// (over two tries at least) before the hard quit may take it.
	reloadQuitHardAfter = 3 * time.Minute
	// reloadQuitOutageFor is how long the pane backend not answering holds
	// the checkout uncharged.
	reloadQuitOutageFor = 10 * time.Minute
	// reloadQuitWaitFor is how long, from its first failure, a quit holds
	// the checkout uncharged.
	reloadQuitWaitFor = 45 * time.Minute
)

// The classes of a quit that did not take (reloadWait.Class).
const (
	reloadRefused = "refused" // a look that sent no key, which the hard quit may take
	reloadHeld    = "held"    // a refusal nothing forces, or the hard quit did not take either
	reloadOutage  = "outage"  // the pane backend did not answer
)

// kvPRReloadQuit is the PR's wait for a session parkReloading could not
// quit (reloadWait, JSON). A quit that takes, a round's start, `magnum
// abort` and the PR leaving the round states delete it.
func kvPRReloadQuit(prID int64) string { return fmt.Sprintf("pr.%d.reload_quit", prID) }

// reloadWait is the PR's wait for session Session's quit: since when it
// failed (Begun), its class and since when and how many tries it has been
// in it, for a composer that was not bare the digest of the text it showed
// and since when it showed that text, and the file a hard quit saved a
// composer's text to (Draft), which the wait's words name from then on, and
// the digest of that text (DraftOf), whose next hard quit gets that file
// (ForceTerms.Draft) and saves no other copy.
type reloadWait struct {
	Session       int64     `json:"session"`
	Begun         time.Time `json:"begun"`
	Class         string    `json:"class"`
	Since         time.Time `json:"since"`
	Tries         int       `json:"tries"`
	Composer      string    `json:"composer,omitempty"`
	ComposerSince time.Time `json:"composer_since,omitzero"`
	Draft         string    `json:"draft,omitempty"`
	DraftOf       string    `json:"draft_of,omitempty"`
}

// saved is the words that name w's draft ("" none).
func (w reloadWait) saved() string {
	if w.Draft == "" {
		return ""
	}
	return "; what its composer held is saved in " + w.Draft
}

// draftOf is the file w's hard quit saved the composer's text of digest to
// ("" none, or a file of another text).
func (w reloadWait) draftOf(digest string) string {
	if digest == "" || w.DraftOf != digest {
		return ""
	}
	return w.Draft
}

// composerStayed reports whether w's composer showed the same text for
// max(cooldown, reloadQuitHardAfter) by now: text the hard quit may clear.
func composerStayed(w reloadWait, now time.Time, cooldown time.Duration) bool {
	return w.Composer != "" && !w.ComposerSince.IsZero() && now.Sub(w.ComposerSince) >= max(cooldown, reloadQuitHardAfter)
}

// note counts a try of class at now, a new class starting its streak.
func (w *reloadWait) note(class string, now time.Time) {
	if w.Class != class {
		w.Class, w.Since, w.Tries = class, now, 0
	}
	w.Tries++
}

// composer notes what a look's refusal said of the composer: digest when
// it held text (ok), the time that text was first seen kept while it stays.
func (w *reloadWait) composer(digest string, ok bool, now time.Time) {
	switch {
	case !ok:
		w.Composer, w.ComposerSince = "", time.Time{}
	case digest == "" || digest != w.Composer || w.ComposerSince.IsZero():
		w.Composer, w.ComposerSince = digest, now
	}
}

// reloadWaitOf is the PR's wait for session id's quit, a new one begun at
// now when there is none or it is another session's.
func (e *Engine) reloadWaitOf(ctx context.Context, prID, id int64, now time.Time) reloadWait {
	var w reloadWait
	if v, ok := e.getKV(ctx, kvPRReloadQuit(prID)); ok && json.Unmarshal([]byte(v), &w) == nil && w.Session == id {
		return w
	}
	return reloadWait{Session: id, Begun: now}
}

func (e *Engine) saveReloadWait(ctx context.Context, prID int64, w reloadWait) {
	if b, err := json.Marshal(w); err == nil {
		e.setKV(ctx, kvPRReloadQuit(prID), string(b))
	}
}

// agentStayed reports whether a quit's keys went and its agent stayed:
// its pane was no idle shell after them (agents' quitBusy).
func agentStayed(err error) bool { return errors.Is(err, agents.ErrBusy) && herdr.IsTimeout(err) }

// backendDown reports whether a quit failed because the pane backend did
// not answer, with nothing refused on the agent's side.
func backendDown(err error) bool {
	return !errors.Is(err, agents.ErrBusy) && (errors.Is(err, herdr.ErrUnavailable) || herdr.IsTimeout(err))
}

// The plain words of what to do about a session that holds the checkout
// (reloadWaits).
const (
	reloadTodoQuit     = "quit it in its pane"
	reloadTodoComposer = "clear its composer or quit it in its pane"
	reloadTodoDialog   = "answer its dialog or quit it in its pane"
	reloadTodoPane     = "see what runs in its pane and quit it there"
)

// kindReloadDraft counts the toasts of a composer's text a hard quit saved.
var kindReloadDraft = notify.Kind{One: "draft saved before a quit", Many: "drafts saved before a quit"}

// reloadDecision is what quitReloading decided of a plain quit's failure
// (decideReload): wait, the setup's answer, when the hard quit does not
// come; else why it comes, on terms, and w, the PR's wait it goes on from.
type reloadDecision struct {
	w     reloadWait
	now   time.Time
	wait  error
	why   string
	terms agents.ForceTerms
}

// quitReloading quits session s out of the checkout's way (parkReloading):
// Agents.QuitOrForce, whose hard quit goes on where the rules above allow
// it (decideReload, asked under the session's turn). nil when the session
// quit; an error wrapping agents.ErrBusy while it waits uncharged; any
// other error is charged.
func (e *Engine) quitReloading(ctx context.Context, job *roundJob, s store.Session) error {
	var d reloadDecision
	out, err := e.d.Agents.QuitOrForce(ctx, s, func(err error) (agents.ForceTerms, bool) {
		d = e.decideReload(ctx, job, s, err)
		return d.terms, d.wait == nil
	})
	switch {
	case d.now.IsZero(): // the plain quit took, or failed before a decision
		return err
	case d.wait != nil:
		return d.wait
	}
	return e.forcedReloading(ctx, job, s, d, out, err)
}

// decideReload is what quitReloading does about session s's plain quit
// that failed with err: a wait (recorded, or charged), or the hard quit,
// whose terms let it clear a composer's text only of the digest that
// stayed, saved first to the PR's drafts folder.
func (e *Engine) decideReload(ctx context.Context, job *roundJob, s store.Session, err error) reloadDecision {
	now := e.now()
	d := reloadDecision{now: now, w: e.reloadWaitOf(ctx, job.pr.ID, s.ID, now),
		terms: agents.ForceTerms{DraftDir: e.d.Layout.PRDrafts(job.repo.Owner, job.repo.Name, job.pr.Number)}}
	switch {
	case agentStayed(err):
		if why := e.personActive(ctx, job, now); why != "" {
			d.w.note(reloadHeld, now)
			d.w.composer("", false, now)
			d.wait = e.reloadWaits(ctx, job, s, d.w, now, why, reloadTodoQuit, err)
			return d
		}
		if composerStayed(d.w, now, e.cfg.Daemon.HumanCooldown.Duration) {
			d.terms.Composer, d.terms.Draft = d.w.Composer, d.w.draftOf(d.w.Composer) // the text that stayed, from an earlier look's refusal
		}
		d.why = "it was still its pane's foreground after its quit's keys"
		return d
	case backendDown(err):
		d.wait = e.reloadBackendDown(ctx, job, s, &d.w, now, err)
		return d
	case !errors.Is(err, agents.ErrBusy):
		d.wait = fmt.Errorf("quit %s before the checkout moves: %s", s.Role, err.Error()) // charged, as any other failure: its text alone
		return d
	}
	look, isLook := errors.AsType[*agents.QuitLookError](err)
	if why, todo := reloadUnforced(look, isLook); why != "" {
		d.w.note(reloadHeld, now)
		d.w.composer("", false, now)
		d.wait = e.reloadWaits(ctx, job, s, d.w, now, why, todo, err)
		return d
	}
	d.w.note(reloadRefused, now)
	d.w.composer(look.Digest, look.Cause == agents.LookComposer, now)
	if why := e.reloadHardRefused(ctx, job, d.w, now); why != "" {
		todo := reloadTodoQuit
		if look.Cause == agents.LookComposer {
			todo = reloadTodoComposer
		}
		d.wait = e.reloadWaits(ctx, job, s, d.w, now, why, todo, err)
		return d
	}
	d.terms.Composer, d.terms.Draft = d.w.Composer, d.w.draftOf(d.w.Composer)
	d.why = fmt.Sprintf("its look before the keys refused them for %s (%s)", humanDuration(now.Sub(d.w.Since)), err)
	return d
}

// reloadUnforced is why a quit's refusal (ErrBusy; look, when isLook, the
// look's) is one the hard quit never takes, in plain words, and what to do
// about it; "" when the hard quit may take it once that is safe
// (reloadHardRefused: a look that found nothing proves the conversation,
// or text in the composer): an agent not at rest or a dialog on its screen
// is at work or asks something, a pane that shows no agent of the
// session's kind may run a person's program, a screen that cannot be read
// shows nothing safe, and a refusal that is no look's proves nothing of its
// pane.
func reloadUnforced(look *agents.QuitLookError, isLook bool) (why, todo string) {
	switch {
	case !isLook:
		return "its quit was refused, and nothing shows the hard quit is safe, so magnum tries again", reloadTodoQuit
	case look.Cause == agents.LookNotIdle:
		return "its agent is not at rest (at work, blocked or of unknown status), so magnum waits for it and never forces it", reloadTodoQuit
	case look.Cause == agents.LookDialog:
		return "its screen shows a dialog, which magnum leaves for you to answer", reloadTodoDialog
	case look.Cause == agents.LookNoAgent:
		return "its pane does not show its agent (another program may run there, maybe yours), so magnum sends it no key", reloadTodoPane
	case look.Cause == agents.LookUnreadable:
		return "its screen cannot be read, so magnum cannot tell whether the hard quit is safe", reloadTodoQuit
	}
	return "", ""
}

// personActive is, in plain words, that someone sent a prompt in the PR's
// panes within human_cooldown (human_active_at, as the store reads now),
// when they did ("" when no one did): the hard quit then waits. Typing
// alone sets nothing: a composer's text is the composer rule's
// (reloadHardRefused).
func (e *Engine) personActive(ctx context.Context, job *roundJob, now time.Time) string {
	pr, err := e.st.PRByID(ctx, job.pr.ID)
	if err == nil && !now.Before(e.cfg.Daemon.CooldownUntil(pr.HumanActiveAt)) {
		return ""
	}
	return fmt.Sprintf("someone sent a prompt in this PR's panes within human_cooldown (%s), so magnum does not force it to quit",
		humanDuration(e.cfg.Daemon.HumanCooldown.Duration))
}

// reloadHardRefused is why the hard quit may not take the session of wait
// w at now yet, in plain words ("" when it may): its refusal is too young,
// someone sent a prompt in the PR's panes within human_cooldown, or its
// composer holds text that is not known to have stayed for
// max(human_cooldown, reloadQuitHardAfter).
func (e *Engine) reloadHardRefused(ctx context.Context, job *roundJob, w reloadWait, now time.Time) string {
	switch stay := max(e.cfg.Daemon.HumanCooldown.Duration, reloadQuitHardAfter); {
	case w.ComposerSince.IsZero():
	case w.Composer == "":
		return "its composer is not empty, and its screen shows no composer magnum can compare from one try to the next, so magnum does not clear it"
	case !composerStayed(w, now, e.cfg.Daemon.HumanCooldown.Duration):
		return fmt.Sprintf("its composer holds text, the same since %s; magnum saves and clears it (the hard quit) only once it stayed %s",
			w.ComposerSince.Local().Format("15:04"), humanDuration(stay))
	}
	if w.Tries < 2 || now.Sub(w.Since) < reloadQuitHardAfter {
		return fmt.Sprintf("its look before the keys sent none; magnum tries again, and quits it the hard way once that lasted %s",
			humanDuration(reloadQuitHardAfter))
	}
	return e.personActive(ctx, job, now)
}

// forcedReloading answers the hard quit of session s that decision d let
// go on: err is its result, out what QuitOrForce did, and out.Draft the
// file its composer's text was saved to ("" none), which the wait's words
// name from then on (reloadWait.Draft) and a toast names, whatever err is,
// once: the text is in that file from then on, a later try of the same
// text reuses it, and a try whose draft the wait names already shows none. A session out of the
// way before the hard quit (out.Forced false, no error: retired since, its
// agent quit) ends the wait with no event, as no hard quit ran. The wait
// ends when the hard quit takes, and an event says so; a backend that does
// not answer waits as an outage; the look right before its first key, or
// again before its second ctrl+c or its exit keys (out.Forced: its ctrl+c
// went), refusing the composer's text (text that changed since d, or text
// d did not allow) goes on with the composer's wait, a new text starting
// it again; any other refusal of those looks waits as a quit nothing
// forces; a hard quit that could not start (ErrBusy, out.Forced false: its
// session's row could not be read again, or another process group led the
// pane at its first ctrl+c) waits to try again, its streak kept as d left
// it; any other refusal (ErrBusy: a dialog at its exit keys, a pane it may
// not close) waits as a quit nothing forces; any other failure is charged.
func (e *Engine) forcedReloading(ctx context.Context, job *roundJob, s store.Session, d reloadDecision, out agents.ForceOutcome, err error) error {
	w, now := d.w, d.now
	if out.Draft != "" {
		if out.Draft != w.Draft { // a draft the wait names already was toasted when it was saved
			e.toastDraft(job, s, out.Draft)
		}
		w.Draft, w.DraftOf = out.Draft, d.terms.Composer // the text the look let through: of the digest it allowed
	}
	switch look, isLook := errors.AsType[*agents.QuitLookError](err); {
	case err == nil && !out.Forced:
		e.delKV(ctx, kvPRReloadQuit(job.pr.ID)) // out of the way already: no hard quit to report
		return nil
	case err == nil:
		e.delKV(ctx, kvPRReloadQuit(job.pr.ID))
		e.event(ctx, "info", prSubject(job.repo, job.pr.Number), "round.project_reload_quit_hard",
			fmt.Sprintf("%s quit the hard way before the checkout moves: %s%s", s.Role, d.why, w.saved()),
			map[string]any{"role": s.Role, "draft": out.Draft})
		return nil
	case backendDown(err):
		return e.reloadBackendDown(ctx, job, s, &w, now, err)
	case !errors.Is(err, agents.ErrBusy):
		return fmt.Errorf("quit %s the hard way before the checkout moves: %s%s", s.Role, err.Error(), w.saved())
	case isLook && look.Cause == agents.LookComposer:
		w.note(reloadRefused, now)
		w.composer(look.Digest, true, now)
		why := cmp.Or(e.reloadHardRefused(ctx, job, w, now), "its composer holds text the hard quit was not allowed to clear")
		return e.reloadWaits(ctx, job, s, w, now, hardLookWords(out)+why, reloadTodoComposer, err)
	case isLook:
		w.note(reloadHeld, now)
		w.composer("", false, now)
		why, todo := reloadUnforced(look, true)
		return e.reloadWaits(ctx, job, s, w, now, hardLookWords(out)+cmp.Or(why, look.What), cmp.Or(todo, reloadTodoQuit), err)
	case !out.Forced:
		return e.reloadWaits(ctx, job, s, w, now, "magnum could not start its hard quit and sent no key, so it tries again", reloadTodoQuit, err)
	}
	w.note(reloadHeld, now)
	w.composer("", false, now)
	return e.reloadWaits(ctx, job, s, w, now, "it did not quit the hard way either (ctrl+c, its exit keys, then its pane closed)",
		reloadTodoQuit, err)
}

// hardLookWords is how forcedReloading tells a hard quit whose look
// refused, by what out says went: no key (its look right before the first)
// or its ctrl+c (out.Forced: its look again before its second ctrl+c or
// its exit keys).
func hardLookWords(out agents.ForceOutcome) string {
	if out.Forced {
		return "magnum looked again after the hard quit's ctrl+c and sent no more keys: "
	}
	return "magnum looked again right before the hard quit and sent no key: "
}

// toastDraft tells you that the hard quit of session s saved its
// composer's text to draft before it cleared it: the file's path, never
// the text.
func (e *Engine) toastDraft(job *roundJob, s store.Session, draft string) {
	label := fmt.Sprintf("%s#%d", job.repo.Name, job.pr.Number)
	e.info(notify.Item{Key: "reload-draft:" + draft, Title: "magnum: saved a draft from " + label,
		Body: fmt.Sprintf("%s's composer held text when magnum quit it before the checkout moved: %s", s.Role, draft),
		Line: fmt.Sprintf("draft of %s in %s saved: %s", s.Role, label, draft), Kind: kindReloadDraft})
}

// reloadBackendDown is a quit of session s the pane backend did not answer
// (err): uncharged while it lasts less than reloadQuitOutageFor, and the
// wait less than reloadQuitWaitFor (a backend that comes and goes), charged
// after.
func (e *Engine) reloadBackendDown(ctx context.Context, job *roundJob, s store.Session, w *reloadWait, now time.Time, err error) error {
	w.note(reloadOutage, now)
	e.saveReloadWait(ctx, job.pr.ID, *w)
	switch lasted, waited := now.Sub(w.Since), now.Sub(w.Begun); {
	case lasted >= reloadQuitOutageFor:
		return fmt.Errorf("%s did not quit before the checkout moves: the pane backend has not answered for %s (%s)%s",
			s.Role, humanDuration(lasted), err.Error(), w.saved())
	case waited >= reloadQuitWaitFor:
		return fmt.Errorf("%s has not quit for %s, so the checkout cannot move: the pane backend did not answer its last try (%s)%s",
			s.Role, humanDuration(waited), err.Error(), w.saved())
	}
	return fmt.Errorf("%s waits to quit before the checkout moves: the pane backend did not answer (%s)%s: %w", s.Role, err.Error(), w.saved(), agents.ErrBusy)
}

// reloadWaits records wait w of session s and answers the setup: why (plain
// words) the session holds the checkout, and err, the last refusal;
// uncharged within reloadQuitWaitFor of the wait's first failure, charged
// after it, the words then saying what to do (todo). A draft the wait
// saved is named either way.
func (e *Engine) reloadWaits(ctx context.Context, job *roundJob, s store.Session, w reloadWait, now time.Time, why, todo string, err error) error {
	e.saveReloadWait(ctx, job.pr.ID, w)
	if lasted := now.Sub(w.Begun); lasted >= reloadQuitWaitFor {
		return fmt.Errorf("%s has not quit for %s, so the checkout cannot move: %s; %s (last: %s)%s",
			s.Role, humanDuration(lasted), why, todo, err.Error(), w.saved()) // its text alone: a charged try wraps no ErrBusy
	}
	return fmt.Errorf("%s waits to quit before the checkout moves: %s (%s)%s: %w", s.Role, why, err.Error(), w.saved(), agents.ErrBusy)
}
