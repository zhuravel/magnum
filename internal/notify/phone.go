package notify

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// A must-act alert (a login only you can make, a PR in needs_attention, a
// daemon that stopped) goes to the phone marked and checked: the program
// says whether its server took the message, each try has a result, and a
// refused one is tried again. An ordinary urgent toast's push stays the
// plain call, whose end proves nothing.

// PhoneResult is how one try of a must-act alert ended.
type PhoneResult string

// How a try ended.
const (
	PhoneAccepted PhoneResult = "accepted"        // the server took it (exit 0)
	PhoneRefused  PhoneResult = "refused"         // the program said no (any other exit)
	PhoneTimedOut PhoneResult = "timed_out"       // it did not end within alertTimeout
	PhoneMissing  PhoneResult = "program_missing" // it is not there or does not start
	PhoneCut      PhoneResult = ""                // the shutdown cut it short: no result
)

const (
	// alertTimeout bounds one try: the program waits up to about 40 s for
	// its server's word.
	alertTimeout = time.Minute
	// nudgeAlive is how old nudge.json's last pass may be while the nudge
	// job counts as at work (a pass runs every 30 s; a slow one takes
	// minutes).
	nudgeAlive = 5 * time.Minute
	// stallGrace is how long a daemon that stands still waits for the nudge
	// job's message about it (nudge.Watch rings within about two minutes).
	stallGrace = 3 * time.Minute
	// stallRetry is the wait before a stall's message whose tries all failed
	// is tried again.
	stallRetry = 15 * time.Minute
)

// phoneRetries are the waits before the second and the third try of an
// alert the daemon sends itself (AlertTries).
var phoneRetries = []time.Duration{5 * time.Second, 20 * time.Second}

// phoneArgs are the arguments [herdr] urgent_push's program gets, the one
// place that knows their form: a must-act alert is marked (--error) and
// checked (--strict: exit 0 only once the server took it). "--" keeps a
// message that starts with a dash from being read as a flag.
func phoneArgs(mustAct bool, title, body string) []string {
	args := []string{"notify"}
	if mustAct {
		args = append(args, "--error", "--strict")
	}
	return append(args, "--source", pushSource, "--title", title, "--", cmp.Or(body, title))
}

// phoneCmd is a run of the program prog for title and body.
func phoneCmd(prog string, mustAct bool, title, body string) execx.Cmd {
	c := execx.Cmd{Name: prog, Args: phoneArgs(mustAct, title, body), Mutates: true, Timeout: pushTimeout, Label: "urgent push"}
	if mustAct {
		c.Timeout = alertTimeout
	}
	return c
}

// HasPhone reports whether UrgentPush names a program to run.
func (n *Notifier) HasPhone() bool { return n.Enabled && n.UrgentPush != "" && n.Runner != nil }

// Alert sends one try of a must-act alert to the phone and says how it
// ended. It blocks up to alertTimeout, so it never runs on a daemon's loop.
// title and words must be fixed words, names, numbers and times.
func (n *Notifier) Alert(ctx context.Context, title, words string) PhoneResult {
	if ctx.Err() != nil {
		return PhoneCut
	}
	prog, err := exec.LookPath(n.UrgentPush)
	if err != nil {
		return PhoneMissing
	}
	title = cmp.Or(cleanText(title, false, MaxTitleRunes), defaultTitle)
	_, err = n.Runner.Run(ctx, phoneCmd(prog, true, title, cleanText(words, true, MaxBodyRunes)))
	_, exited := errors.AsType[*execx.ExitError](err)
	switch {
	case err == nil:
		return PhoneAccepted
	case ctx.Err() != nil:
		return PhoneCut
	case errors.Is(err, context.DeadlineExceeded):
		return PhoneTimedOut
	case exited:
		return PhoneRefused
	}
	return PhoneMissing
}

// AlertTries sends a must-act alert until the server takes it, at most three
// tries, and tells note each one's number, its result and whether it was the
// last of three that failed. A shutdown ends it with nothing told. gaveUp
// says that all three failed.
func (n *Notifier) AlertTries(ctx context.Context, title, words string, note func(try int, r PhoneResult, gaveUp bool)) (gaveUp bool) {
	for try := 1; ; try++ {
		r := n.Alert(ctx, title, words)
		if r == PhoneCut {
			return false
		}
		last := try > len(phoneRetries)
		note(try, r, last && r != PhoneAccepted)
		if r == PhoneAccepted || last || n.sleep(ctx, phoneRetries[try-1]) != nil {
			return last && r != PhoneAccepted
		}
	}
}

// StallAlert tells the phone of the daemon's own loop that stands still,
// which only a goroutine beside that loop can. While the nudge job says it
// watches the daemons (NudgeWatches) it waits stallGrace for the job's
// message first. told reports that the phone heard of it, or that there is
// no more to tell; nothing is sent then. Tries that all failed go again
// every stallRetry until one is accepted, told says so or ctx ends.
func (n *Notifier) StallAlert(ctx context.Context, title, words string, told func() bool, note func(try int, r PhoneResult, gaveUp bool)) {
	if !n.HasPhone() || n.NudgeWatches(time.Now()) && n.sleep(ctx, stallGrace) != nil {
		return
	}
	for !told() {
		if !n.AlertTries(ctx, title, words, note) || n.sleep(ctx, stallRetry) != nil {
			return
		}
	}
}

// ToastMustAct is ToastUrgent for a must-act alert: the banner alone, whose
// body can hold an error's or a screen's line. The caller sends the phone's
// message, in fixed words (Alert).
func (n *Notifier) ToastMustAct(ctx context.Context, key, title, body string, window time.Duration) (bool, error) {
	return n.toast(ctx, urgent, key, title, body, window, func() error { return errNoPush })
}

// nudgeClaim is what nudge.json says the nudge job does: its last pass, and
// whether that pass read the review daemon's list and sends what only you
// can end to the phone, and whether it could look at both daemons.
type nudgeClaim struct {
	At      time.Time `json:"at"`
	Phone   bool      `json:"phone"`
	Watches bool      `json:"watches"`
}

// claim is the nudge job's claim at now: none without a record of a pass in
// the last nudgeAlive.
func (n *Notifier) claim(now time.Time) (c nudgeClaim) {
	if n.NudgeState == "" {
		return c
	}
	b, err := os.ReadFile(n.NudgeState)
	if err != nil || json.Unmarshal(b, &c) != nil || now.Sub(c.At).Abs() > nudgeAlive {
		return nudgeClaim{}
	}
	return c
}

// NudgeSends reports whether the nudge job says it is at work and sends what
// only you can end to the phone. It is no proof: a daemon that leaves an
// alert to the job sends it itself when no message is recorded soon.
func (n *Notifier) NudgeSends(now time.Time) bool { return n.claim(now).Phone }

// NudgeWatches reports whether the nudge job says it is at work and watches
// the daemons for the phone.
func (n *Notifier) NudgeWatches(now time.Time) bool { return n.claim(now).Watches }
