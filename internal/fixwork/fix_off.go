package fixwork

// A PR's opt-out of the fix job (`magnum fix --off`, the screens' F): who
// made it, and when it ends by itself (DECISIONS "A switch-off by an agent
// session is no decision of yours"). Yours, made on a screen or at a
// terminal, stays until --on. An agent session's (Session: a caller with an
// agent's environment, or with no terminal) is a pause: it ends with the
// first review somebody else submits after it, at the latest
// FixOffSessionSpan after it was made. Both daemons read it by the rules
// here.

import (
	"cmp"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// FixOff is a PR's opt-out of the fix job: when it was made (Since), by what
// (By: the command and where it was asked, "magnum fix --off (screen)"), and
// the agent session that made it, by its name ("" = no session's).
type FixOff struct {
	Since   time.Time `json:"since"`
	By      string    `json:"by"`
	Session string    `json:"session,omitempty"`
}

// The surfaces a person switches fixes off on (NewFixOff's surface). Any
// other one ("cli", which every caller sent before magnum told a session
// from a person) names nobody.
const (
	OffOnScreen   = "screen"
	OffAtTerminal = "terminal"
)

// fixOffBy is the command of an opt-out (FixOff.By).
const fixOffBy = "magnum fix --off"

// FixOffSessionSpan is the longest an agent session's opt-out stands: the
// time a push and its re-review take, not the days a PR can wait.
const FixOffSessionSpan = time.Hour

// sessionNameMax bounds a session's name in an opt-out, in characters.
const sessionNameMax = 80

// NewFixOff is the opt-out made at at, asked on surface ("" = not said) by
// the agent session session ("" = a person).
func NewFixOff(at time.Time, surface, session string) FixOff {
	by := fixOffBy
	if surface != "" {
		by += " (" + surface + ")"
	}
	return FixOff{Since: at.UTC(), By: by, Session: SessionName(session)}
}

// SessionName is an agent session's name as an opt-out keeps it: its secrets
// masked (a tab's title may hold a command), one line, without control
// characters or quotes, cut to sessionNameMax.
func SessionName(name string) string {
	name = strings.Map(func(r rune) rune {
		switch {
		case r == '"' || unicode.Is(unicode.Cf, r):
			return -1
		case unicode.IsSpace(r) || unicode.IsControl(r):
			return ' '
		}
		return r
	}, scrub.Secrets(name))
	return textx.Clip(strings.Join(strings.Fields(name), " "), sessionNameMax)
}

// Who says who made the opt-out, as the subject of a sentence: you, where
// (the screen, a terminal), the agent session by its name, or somebody for
// one whose record does not say (nil included).
func (o *FixOff) Who() string {
	switch {
	case o == nil:
	case o.Session != "":
		return `the agent session "` + o.Session + `"`
	case o.By == fixOffBy+" ("+OffOnScreen+")":
		return "you (on the screen)"
	case o.By == fixOffBy+" ("+OffAtTerminal+")":
		return "you (at a terminal)"
	}
	return "somebody (the record does not say who)"
}

// Until is when a session's opt-out ends at the latest; zero for one that
// stays until --on.
func (o *FixOff) Until() time.Time {
	if o == nil || o.Session == "" {
		return time.Time{}
	}
	return o.Since.Add(FixOffSessionSpan)
}

// Ends says how a session's opt-out ends by itself, clock its Until as the
// reader shows a time: "the switch-off ends by itself at 02:36, or with the
// next review of somebody else"; "" for one that stays.
func (o *FixOff) Ends(clock func(time.Time) string) string {
	if o.Until().IsZero() {
		return ""
	}
	return "the switch-off ends by itself at " + clock(o.Until()) + ", or with the next review of somebody else"
}

// Over reports whether a session's opt-out has ended by itself at now, and
// why: somebody other than own submitted a review after it and within its
// time, the first of them named (reviews are the PR's latest per reviewer as
// magnum's poll read them; a comment in a new thread is a review too), or
// its time is up. One that stays never is.
func (o *FixOff) Over(now time.Time, reviews []store.LatestReview, own func(login string) bool) (why string, over bool) {
	end := o.Until()
	if end.IsZero() {
		return "", false
	}
	var first *store.LatestReview
	for i, r := range reviews {
		if r.SubmittedAt == nil || !r.SubmittedAt.After(o.Since) || r.SubmittedAt.After(end) || own(r.Login) {
			continue
		}
		if first == nil || r.SubmittedAt.Before(*first.SubmittedAt) {
			first = &reviews[i]
		}
	}
	if first != nil {
		return cmp.Or(first.Login, "a reviewer") + " reviewed the PR after it", true // "" is a ghost's account
	}
	if !now.Before(end) {
		return fmt.Sprintf("it was older than %s", textx.Count(int(FixOffSessionSpan/time.Hour), "hour", "hours")), true
	}
	return "", false
}

// EndsLoop reports whether the opt-out o (nil: none) ends a fix loop that
// started at started at its next cycle boundary: it does when it was made
// after the loop started. An opt-out from before (a `magnum fix` you asked
// for on a PR that was off) leaves the loop its cycles, and an --on clears
// it. Both daemons' loops read their PR's opt-out at the boundary with this
// rule.
func (o *FixOff) EndsLoop(started time.Time) bool {
	return o != nil && o.Since.After(started)
}
