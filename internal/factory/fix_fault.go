package factory

// The switch day's fault (DECISIONS "The switch day's tools"; plan section
// 8, M4: the late settle on the sandbox). `magnum factory fix --fault
// confirm <pr>` arms, on a PR of a watch marked as the sandbox ([[watch]]
// sandbox) alone, a fault of the settle's confirmation of the PR's next
// push: while it is armed, confirmTurnPush's read of the PR's head fails
// as GitHub's HTTP 502 (a transient read, fixwork.TransientRead) at each
// read, through fixConfirmCap, so the fix fails unconfirmed and keeps its
// push, and the late settle, whose read of GitHub is never faulted (D5),
// confirms it once GitHub shows it. The fault then disarms.
//
// The fault is armed in the PR work's folder (fault.json), so it outlives
// a factory restart (M4 restarts the factory during the confirmation). The
// CLI checks the sandbox mark in its config; the daemon checks it again in
// its own, at the request (refusing a PR outside a sandbox watch, one the
// factory does not fix, another fault's name, a second arm while one is
// armed, and with [factory] fix off, as every fix request is answered) and
// at each read (a watch no longer marked so gets GitHub's read, and the
// fault disarms). Each firing writes a fix.fault event, and every event
// the fault causes says "fault: … no GitHub blip" in its words, its data
// too (the turn's record names it, Fault; the attention raised in magnum's
// registry carries the failure's words), so no reader takes it for one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// ReqFixFault arms a fault of the fix lane on a sandbox's PR
	// (FixFaultPayload). Not one of FixKinds: no PRWorker call serves it.
	ReqFixFault = "fix_fault"
	// FaultConfirm is the one fault: the settle's confirmation of a push.
	FaultConfirm = "confirm"
	// fixFaultFile is the armed fault in a PR work's folder (fixFault).
	fixFaultFile = "fault.json"
	// faultWords is how every event the fault causes names it.
	faultWords = "fault: the confirm fault you armed (`magnum factory fix --fault confirm`), no GitHub blip"
)

// FixFaultPayload is a ReqFixFault: arm Fault on the PR's settle; Surface
// is where you asked (the CLI).
type FixFaultPayload struct {
	PRRef
	Fault   string
	Surface string `json:",omitempty"`
}

// fixFault is fault.json: the fault armed, when and from where, and how
// often it fired.
type fixFault struct {
	Fault   string    `json:"fault"`
	Armed   time.Time `json:"armed"`
	Surface string    `json:"surface,omitempty"`
	Fired   int       `json:"fired,omitempty"`
}

// errConfirmFault is the fault's failure of a read: GitHub's HTTP 502 with
// no GraphQL error, which fixwork.TransientRead takes as GitHub failing to
// answer.
var errConfirmFault = &github.APIError{Status: 502, Message: "the confirm fault (magnum factory fix --fault confirm), no GitHub blip"}

// faultPath is fault.json of PR ref.
func (e *Engine) faultPath(ref PRRef) string {
	return filepath.Join(e.d.Layout.FactoryPRWork(ref.Repo, ref.Number), fixFaultFile)
}

// faultOf is the fault armed on PR ref (ok false: none, or a file that
// does not read, which arms nothing).
func (e *Engine) faultOf(ref PRRef) (fixFault, bool) {
	b, err := os.ReadFile(e.faultPath(ref))
	if err != nil {
		return fixFault{}, false
	}
	var f fixFault
	if json.Unmarshal(b, &f) != nil || f.Fault != FaultConfirm {
		return fixFault{}, false
	}
	return f, true
}

// writeFault records f as PR ref's armed fault.
func (e *Engine) writeFault(ref PRRef, f fixFault) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	path := e.faultPath(ref)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, b, 0o600)
}

// faultRequest answers a ReqFixFault (the file's doc): the daemon's own
// checks, then the arm, with fix.fault_armed.
func (e *Engine) faultRequest(ctx context.Context, p FixFaultPayload) (string, error) {
	return prDo(e, p.PRRef, nil, func(PRWorker) (string, error) {
		label := prLabel(p.PRRef)
		switch {
		case p.Fault != FaultConfirm:
			return "", fmt.Errorf("no fault %q: the factory fakes the settle's confirmation of a push alone (--fault %s); nothing was armed", p.Fault,
				FaultConfirm)
		case !e.cfg.SandboxFor(p.Repo):
			return "", fmt.Errorf("%s: its watch is not marked as a sandbox ([[watch]] sandbox = true in the factory daemon's config): a fault fakes "+
				"GitHub's answers, so it runs on the switch day's trial watch alone; nothing was armed", label)
		}
		o, owned, err := e.d.Fixes.FixOwner(ctx, p.PRRef)
		switch {
		case err != nil:
			return "", fmt.Errorf("%s: who fixes it cannot be read (%w); nothing was armed", label, err)
		case !owned || !o.Factory():
			return "", fmt.Errorf("%s: the factory does not fix it (no handover to the factory): nothing was armed", label)
		}
		if f, ok := e.faultOf(p.PRRef); ok {
			return "", fmt.Errorf("%s: the confirm fault is already armed since %s (one at a time; it disarms after the late settle)", label,
				f.Armed.Local().Format("Jan 2 15:04"))
		}
		if err := e.writeFault(p.PRRef, fixFault{Fault: FaultConfirm, Armed: e.now().UTC(), Surface: p.Surface}); err != nil {
			return "", fmt.Errorf("%s: the fault could not be armed (%w)", label, err)
		}
		e.event(ctx, e.faultTask(ctx, p.PRRef), "fix.fault_armed", registry.PhaseInfo, fmt.Sprintf("%s: %s: the confirm fault is armed: the "+
			"settle's confirmation of the PR's next push fails as GitHub's HTTP 502 for %s, then the late settle confirms it", label, faultWords,
			textx.DurationWords(fixConfirmCap)))
		return fmt.Sprintf("armed the confirm fault on %s: the settle's confirmation of its next push fails as GitHub's HTTP 502 at each read for %s "+
			"(fix.fault each time), the fix fails unconfirmed, and the late settle confirms the push; the fault then disarms", label,
			textx.DurationWords(fixConfirmCap)), nil
	})
}

// faultTask is the task of PR ref's work, for the fault's events (0: none,
// or no row).
func (e *Engine) faultTask(ctx context.Context, ref PRRef) int64 {
	if w, err := e.reg.PRWorkOf(ctx, ref.Repo, ref.Number); err == nil {
		return w.TaskID
	}
	return 0
}

// confirmRead is the settle's read of PR work w's head on GitHub for the
// confirmation of turn t's push (confirmTurnPush's alone; the late
// settle's read is never faulted): while the confirm fault is armed on a
// PR of a sandbox watch, it fails as GitHub's HTTP 502 (errConfirmFault),
// with a fix.fault event, and marks the turn as faulted (t.Fault); a fault
// whose watch is no longer a sandbox disarms, and GitHub is read.
func (e *Engine) confirmRead(ctx context.Context, w registry.PRWork, t *fixerTurn, head string) (PRView, error) {
	ref := PRRef{Repo: w.Repo, Number: w.Number}
	if f, ok := e.faultOf(ref); ok {
		if !e.cfg.SandboxFor(w.Repo) {
			e.disarmFault(ctx, w, "its watch is no longer marked as a sandbox")
		} else {
			f.Fired++
			if err := e.writeFault(ref, f); err != nil {
				e.log.Warn("fix lane: count the confirm fault", "work", w.ID, "err", err)
			}
			t.Fault = FaultConfirm
			e.event(ctx, w.TaskID, "fix.fault", registry.PhaseInfo, fmt.Sprintf("%s: %s: it fails the settle's read of the PR's head as GitHub's "+
				"HTTP 502 (read %d of the push of %s)", workKey(w), faultWords, f.Fired, textx.ShortSHA(head)))
			return PRView{}, errConfirmFault
		}
	}
	return e.d.GitHub.ViewPR(ctx, w.Repo, w.Number)
}

// disarmFault removes PR work w's armed fault, saying why
// (fix.fault_disarmed).
func (e *Engine) disarmFault(ctx context.Context, w registry.PRWork, why string) {
	if err := os.Remove(e.faultPath(PRRef{Repo: w.Repo, Number: w.Number})); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			e.log.Warn("fix lane: disarm the confirm fault", "work", w.ID, "err", err)
		}
		return
	}
	e.event(ctx, w.TaskID, "fix.fault_disarmed", registry.PhaseInfo, fmt.Sprintf("%s: %s: it is disarmed: %s", workKey(w), faultWords, why))
}

// faultSaid is the words the events of turn t's settle add when the fault
// caused them ("" for a turn it never fired on).
func faultSaid(t fixerTurn) string {
	if t.Fault == "" {
		return ""
	}
	return "; " + faultWords
}
