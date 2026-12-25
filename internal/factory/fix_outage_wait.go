package factory

// A fixer's turn that an outage holds (runtime.WaitError.Outage: its
// identity's GitHub env cannot be made now, as the request of its App's
// token got no answer, or the pane server does not answer for its pane)
// waits, as for any hold of the runtime's: each tick tries again and the
// turn goes on in the same conversation. No other part of the factory
// bounds such a wait or says that it lasts, so it is said once, whatever
// the words of each try's cause, and after releaseAlertAfter one alert
// names the cause (DECISIONS "A failed token request makes a fixer's turn
// wait"). Since when it waits is in the loop's record, so a restart counts
// on, and so does the drain before one; a turn that went out, and a wait for
// another hold (the Mac's memory, a pause), end the wait, and the next one
// counts anew.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
)

// outageLead starts, after "needs you: ", the alert of a turn that an
// outage holds, which the delivery reads its kind by (readFixAlert).
const outageLead = "an outage holds its fixer's turn: "

// outageNote leads the cause fixNote says an outage once by, before the
// wait's Who.
const outageNote = "outage: "

// outageWait is a loop's wait for an outage's end: since when, and whether
// it alerted.
type outageWait struct {
	Since   time.Time `json:"since"`
	Alerted bool      `json:"alerted,omitempty"`
}

// turnWaits says what a step of PR work w's fixer waits for (err: the
// runtime's *WaitError, or its drain; what: the step, as "the fixer's next
// turn waits"), once while cause and err's words stay the same; an outage is
// said by its Who alone, and alerts once it lasts (waitOutage).
func (e *Engine) turnWaits(ctx context.Context, w registry.PRWork, cause, what string, err error) {
	if wait, ok := errors.AsType[*runtime.WaitError](err); ok && wait.Outage() {
		e.fixNote(ctx, w, outageNote+wait.Who, what+": "+wait.Error()+"; each tick tries again")
		e.waitOutage(ctx, w, wait)
		return
	}
	if ctx.Err() == nil && drainWaitWords(err, what) == "" { // a restart in an outage does not end it
		e.outageOver(w)
	}
	e.fixNote(ctx, w, cause+": "+err.Error(), what+": "+err.Error())
}

// waitOutage records that an outage (wait) holds PR work w's loop, and
// alerts you once one has for releaseAlertAfter: the record says so first.
func (e *Engine) waitOutage(ctx context.Context, w registry.PRWork, wait *runtime.WaitError) {
	l, ok, err := e.readLoop(w)
	if err != nil || !ok {
		return
	}
	now := e.now().UTC()
	alert := false
	switch {
	case l.Outage == nil:
		l.Outage = &outageWait{Since: now}
	case l.Outage.Alerted || now.Sub(l.Outage.Since) < releaseAlertAfter:
		return
	default:
		alert, l.Outage.Alerted = true, true
	}
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record the outage a loop waits out; the next tick tries again", "work", w.ID, "err", err)
		return
	}
	if !alert {
		return
	}
	do := "look at the factory's pane session"
	if wait.Who == runtime.WaitIdentity {
		do = "check this machine's network and GitHub's status"
	}
	e.alert(ctx, w.TaskID, fmt.Sprintf("%s%s%sit has waited %s: %s; %s: the fix goes on by itself once that works, or stop it with "+
		"`magnum fix --stop %s`", workKey(w), fixNeedsYouWords, outageLead, shortAge(now.Sub(l.Outage.Since)), wait.Error(), do, workKey(w)))
}

// outageOver ends the wait of PR work w's loop for an outage's end, if any.
func (e *Engine) outageOver(w registry.PRWork) {
	l, ok, err := e.readLoop(w)
	if err != nil || !ok || l.Outage == nil {
		return
	}
	l.Outage = nil
	if err := e.writeLoop(w, l); err != nil {
		e.log.Warn("fix lane: record the end of an outage a loop waited out", "work", w.ID, "err", err)
	}
}

// outageSaid reports whether PR work w's loop said last that an outage
// holds its fixer's turn.
func (e *Engine) outageSaid(w registry.PRWork) bool {
	return strings.HasPrefix(e.fixNotes[w.ID], outageNote)
}

// outageStands reports whether the outage that alert ev named still holds
// PR work w's loop. A record that cannot be read says it does.
func (e *Engine) outageStands(w registry.PRWork, ev registry.Event) bool {
	l, _, err := e.readLoop(w)
	if err != nil {
		return true
	}
	return registry.PRWorkBusy(w.Phase) && l.Outage != nil && l.Outage.Alerted && !l.Outage.Since.After(ev.At)
}
