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
// it escalates to the hard quit (Agents.QuitHard: ctrl+c, the exit keys,
// the pane closed) once that is safe, never while someone typed into the
// PR's panes within human_cooldown:
//   - an agent still its pane's foreground after the keys: at once, in the
//     same call (its status said idle, and the plain quit already sent its
//     keys and waited: the next tick would only repeat it);
//   - a look that sent no key because nothing proves the pane runs the
//     session's agent and conversation, or its screen cannot be read
//     (agents.QuitLookError): after reloadQuitHardAfter over two tries at
//     least; for a composer that is not bare, only once it showed the same
//     text (the refusal's digest) for human_cooldown (DECISIONS "A quit
//     before a checkout clears a composer only once its text stayed").
//
// A look that found the agent not at rest (at work, blocked, a status
// unknown) or a dialog on its screen, and any other refusal, is never
// forced: it waits. The pane backend not answering (herdr.ErrUnavailable,
// a call's timeout) waits uncharged for reloadQuitOutageFor; any other wait
// for reloadQuitWaitFor from the quit's first failure. After that each try
// is charged in plain words of what holds the checkout and what to do, so a
// cause that lasts still ends in needs_attention after the PR's attempts.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/herdr"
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
// in it, and, for a composer that was not bare, the digest of the text it
// showed and since when it showed that text.
type reloadWait struct {
	Session       int64     `json:"session"`
	Begun         time.Time `json:"begun"`
	Class         string    `json:"class"`
	Since         time.Time `json:"since"`
	Tries         int       `json:"tries"`
	Composer      string    `json:"composer,omitempty"`
	ComposerSince time.Time `json:"composer_since,omitzero"`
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
)

// quitReloading quits session s out of the checkout's way (parkReloading):
// Quit, and the hard quit where the rules above allow it. nil when the
// session quit; an error wrapping agents.ErrBusy while it waits uncharged;
// any other error is charged.
func (e *Engine) quitReloading(ctx context.Context, job *roundJob, s store.Session) error {
	err := e.d.Agents.Quit(ctx, s)
	if err == nil {
		return nil
	}
	now := e.now()
	w := e.reloadWaitOf(ctx, job.pr.ID, s.ID, now)
	switch {
	case agentStayed(err):
		if why := e.personActive(ctx, job, now); why != "" {
			w.note(reloadHeld, now)
			w.composer("", false, now)
			return e.reloadWaits(ctx, job, s, w, now, why, reloadTodoQuit, err)
		}
		return e.quitReloadingHard(ctx, job, s, &w, now, "it was still its pane's foreground after its quit's keys")
	case backendDown(err):
		return e.reloadBackendDown(ctx, job, s, &w, now, err)
	case !errors.Is(err, agents.ErrBusy):
		return fmt.Errorf("quit %s before the checkout moves: %s", s.Role, err.Error()) // charged, as any other failure: its text alone
	}
	look, isLook := errors.AsType[*agents.QuitLookError](err)
	if why, todo := reloadUnforced(look, isLook); why != "" {
		w.note(reloadHeld, now)
		w.composer("", false, now)
		return e.reloadWaits(ctx, job, s, w, now, why, todo, err)
	}
	w.note(reloadRefused, now)
	w.composer(look.Digest, look.Cause == agents.LookComposer, now)
	if why := e.reloadHardRefused(ctx, job, w, now); why != "" {
		todo := reloadTodoQuit
		if look.Cause == agents.LookComposer {
			todo = reloadTodoComposer
		}
		return e.reloadWaits(ctx, job, s, w, now, why, todo, err)
	}
	return e.quitReloadingHard(ctx, job, s, &w, now, fmt.Sprintf("its look before the keys refused them for %s (%s)",
		humanDuration(now.Sub(w.Since)), err))
}

// reloadUnforced is why a quit's refusal (ErrBusy; look, when isLook, the
// look's) is one the hard quit never takes, in plain words, and what to do
// about it; "" when the hard quit may take it once that is safe
// (reloadHardRefused): an agent not at rest or a dialog on its screen is at
// work or asks something, and a refusal that is no look's proves nothing of
// its pane.
func reloadUnforced(look *agents.QuitLookError, isLook bool) (why, todo string) {
	switch {
	case !isLook:
		return "its quit was refused, and nothing shows the hard quit is safe, so magnum tries again", reloadTodoQuit
	case look.Cause == agents.LookNotIdle:
		return "its agent is not at rest (at work, blocked or of unknown status), so magnum waits for it and never forces it", reloadTodoQuit
	case look.Cause == agents.LookDialog:
		return "its screen shows a dialog, which magnum leaves for you to answer", reloadTodoDialog
	}
	return "", ""
}

// personActive is, in plain words, that someone typed into the PR's panes
// within human_cooldown (as the store reads now), when they did ("" when
// no one did): the hard quit then waits.
func (e *Engine) personActive(ctx context.Context, job *roundJob, now time.Time) string {
	pr, err := e.st.PRByID(ctx, job.pr.ID)
	if err == nil && !now.Before(e.cfg.Daemon.CooldownUntil(pr.HumanActiveAt)) {
		return ""
	}
	return fmt.Sprintf("someone typed into this PR's panes within human_cooldown (%s), so magnum does not force it to quit",
		humanDuration(e.cfg.Daemon.HumanCooldown.Duration))
}

// reloadHardRefused is why the hard quit may not take the session of wait
// w at now yet, in plain words ("" when it may): its refusal is too young,
// someone typed into the PR's panes within human_cooldown, or its composer
// holds text that is not known to have stayed for human_cooldown.
func (e *Engine) reloadHardRefused(ctx context.Context, job *roundJob, w reloadWait, now time.Time) string {
	switch stay := max(e.cfg.Daemon.HumanCooldown.Duration, reloadQuitHardAfter); {
	case w.ComposerSince.IsZero():
	case w.Composer == "":
		return "its composer is not empty, and its screen shows no composer magnum can compare from one try to the next, so magnum does not clear it"
	case now.Sub(w.ComposerSince) < stay:
		return fmt.Sprintf("its composer holds text, the same since %s; magnum clears it (the hard quit) only once it stayed %s with no one typing",
			w.ComposerSince.Local().Format("15:04"), humanDuration(stay))
	}
	if w.Tries < 2 || now.Sub(w.Since) < reloadQuitHardAfter {
		return fmt.Sprintf("its look before the keys sent none; magnum tries again, and quits it the hard way once that lasted %s",
			humanDuration(reloadQuitHardAfter))
	}
	return e.personActive(ctx, job, now)
}

// quitReloadingHard quits session s the hard way (Agents.QuitHard), why
// saying why: the wait ends when it takes; a backend that does not answer
// waits as an outage; a refusal (ErrBusy: a dialog on its screen, a screen
// it cannot read, a pane it may not close) waits as a quit nothing forces;
// any other failure is charged.
func (e *Engine) quitReloadingHard(ctx context.Context, job *roundJob, s store.Session, w *reloadWait, now time.Time, why string) error {
	err := e.d.Agents.QuitHard(ctx, s)
	switch {
	case err == nil:
		e.delKV(ctx, kvPRReloadQuit(job.pr.ID))
		e.event(ctx, "info", prSubject(job.repo, job.pr.Number), "round.project_reload_quit_hard",
			fmt.Sprintf("%s quit the hard way before the checkout moves: %s", s.Role, why), map[string]any{"role": s.Role})
		return nil
	case backendDown(err):
		return e.reloadBackendDown(ctx, job, s, w, now, err)
	case !errors.Is(err, agents.ErrBusy):
		return fmt.Errorf("quit %s the hard way before the checkout moves: %s", s.Role, err.Error())
	}
	w.note(reloadHeld, now)
	w.composer("", false, now)
	return e.reloadWaits(ctx, job, s, *w, now, "it did not quit the hard way either (ctrl+c, its exit keys, then its pane closed)",
		reloadTodoQuit, err)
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
		return fmt.Errorf("%s did not quit before the checkout moves: the pane backend has not answered for %s (%s)",
			s.Role, humanDuration(lasted), err.Error())
	case waited >= reloadQuitWaitFor:
		return fmt.Errorf("%s has not quit for %s, so the checkout cannot move: the pane backend did not answer its last try (%s)",
			s.Role, humanDuration(waited), err.Error())
	}
	return fmt.Errorf("%s waits to quit before the checkout moves: the pane backend did not answer (%s): %w", s.Role, err.Error(), agents.ErrBusy)
}

// reloadWaits records wait w of session s and answers the setup: why (plain
// words) the session holds the checkout, and err, the last refusal;
// uncharged within reloadQuitWaitFor of the wait's first failure, charged
// after it, the words then saying what to do (todo).
func (e *Engine) reloadWaits(ctx context.Context, job *roundJob, s store.Session, w reloadWait, now time.Time, why, todo string, err error) error {
	e.saveReloadWait(ctx, job.pr.ID, w)
	if lasted := now.Sub(w.Begun); lasted >= reloadQuitWaitFor {
		return fmt.Errorf("%s has not quit for %s, so the checkout cannot move: %s; %s (last: %s)",
			s.Role, humanDuration(lasted), why, todo, err.Error()) // its text alone: a charged try wraps no ErrBusy
	}
	return fmt.Errorf("%s waits to quit before the checkout moves: %s (%s): %w", s.Role, why, err.Error(), agents.ErrBusy)
}
