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
// last of three that failed. A shutdown ends it with nothing told.
func (n *Notifier) AlertTries(ctx context.Context, title, words string, note func(try int, r PhoneResult, gaveUp bool)) {
	for try := 1; ; try++ {
		r := n.Alert(ctx, title, words)
		if r == PhoneCut {
			return
		}
		last := try > len(phoneRetries)
		note(try, r, last && r != PhoneAccepted)
		if r == PhoneAccepted || last || n.sleep(ctx, phoneRetries[try-1]) != nil {
			return
		}
	}
}

// ToastMustAct is ToastUrgent for a must-act alert: the phone gets words,
// checked and tried again (AlertTries), never title's banner body, and
// nothing while the nudge job is at work (NudgeSends), which sends the same
// alert itself and repeats it.
func (n *Notifier) ToastMustAct(ctx context.Context, key, title, body, words string, window time.Duration,
	note func(try int, r PhoneResult, gaveUp bool)) (bool, error) {
	return n.toast(ctx, urgent, key, title, body, window, func() {
		if n.HasPhone() && !n.NudgeSends(time.Now()) {
			n.AlertTries(ctx, title, words, note)
		}
	})
}

// NudgeSends reports whether the nudge job is at work and sends what only
// you can end to the phone: nudge.json (NudgeState) says so of a pass in the
// last nudgeAlive.
func (n *Notifier) NudgeSends(now time.Time) bool {
	if n.NudgeState == "" {
		return false
	}
	b, err := os.ReadFile(n.NudgeState)
	if err != nil {
		return false
	}
	var rec struct {
		At    time.Time `json:"at"`
		Phone bool      `json:"phone"`
	}
	if json.Unmarshal(b, &rec) != nil {
		return false
	}
	return rec.Phone && now.Sub(rec.At).Abs() <= nudgeAlive
}
