package services

import (
	"cmp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// Grace is how long a service is down before a daemon says so: 2 minutes
	// after the first failed probe of a down period, so with a probe a minute
	// the line comes 2 to 3 minutes after the stop. A clean restart of the
	// database app takes seconds, and the grace hides it.
	Grace = 2 * time.Minute
	// FlapWindow is how long after a service answers again a new down still
	// belongs to the same down period: it says nothing new.
	FlapWindow = 10 * time.Minute
)

// Period is one down period of a service as a daemon says it (Track): since
// the first failed probe of the period, when the daemon said it (past
// Grace), when the service answered again (zero while it is down) and when
// the daemon said that. The review daemon keeps it in its registry's kv, the
// factory in memory beside its hold.
type Period struct {
	Since    time.Time `json:"since"`
	Said     time.Time `json:"said,omitzero"`
	Answered time.Time `json:"answered,omitzero"`
	LiftSaid time.Time `json:"lift_said,omitzero"`
}

// Say is what Track says the daemon says now.
type Say int

const (
	// SayNothing says nothing new.
	SayNothing Say = iota
	// SayDown says the service has been down past Grace: the daemon says
	// it, once per down period, as needing you.
	SayDown
	// SayUp says the service answers again after a period the daemon said:
	// the daemon says so, and how long it was down, once.
	SayUp
)

// Track moves p by s, the service's state, at now, and says what the daemon
// says. A period begins at a failed probe (s.Since); past Grace it is said
// once (SayDown). It ends at the first answer: one that was said says so once
// (SayUp, with Answered), and one that was not (a restart within the grace)
// is forgotten. A new down within FlapWindow of that answer belongs to the
// same period and says nothing new; one after it begins a new period. An
// unknown state changes nothing.
func (p *Period) Track(s State, now time.Time) Say {
	if !s.Known {
		return SayNothing
	}
	switch {
	case p.Since.IsZero():
		if !s.Down {
			return SayNothing
		}
		*p = Period{Since: s.Since}
	case !p.Answered.IsZero(): // it answered: a down within the window is the same period's
		if !s.Down {
			if now.Sub(p.Answered) > FlapWindow {
				*p = Period{}
			}
			return SayNothing
		}
		if s.Since.Sub(p.Answered) <= FlapWindow {
			p.Answered = time.Time{}
			return SayNothing
		}
		*p = Period{Since: s.Since}
	case !s.Down:
		if p.Said.IsZero() {
			*p = Period{} // within the grace: nothing was said, nothing ends
			return SayNothing
		}
		p.Answered = s.At
		if p.LiftSaid.IsZero() {
			p.LiftSaid = now
			return SayUp
		}
		return SayNothing
	}
	if p.Said.IsZero() && now.Sub(p.Since) >= Grace {
		p.Said = now
		return SayDown
	}
	return SayNothing
}

// Stands reports whether the period's line stands: it was said, and the
// service has not answered since.
func (p Period) Stands() bool { return !p.Said.IsZero() && p.Answered.IsZero() }

// InGrace reports whether p is a down period within its grace: the service
// is down and nothing was said yet. The work that needs it holds from the
// first failed probe, and the words say it is held (Held), never that it
// needs you: that comes past the grace (Stands), with the alert.
func (p Period) InGrace() bool { return !p.Since.IsZero() && p.Said.IsZero() }

// Zero reports whether p is no period.
func (p Period) Zero() bool { return p.Since.IsZero() }

// Down is svc down for cause (CauseRefuses, CauseSilent) in words: "MySQL on
// 127.0.0.1:3306 refuses".
func Down(svc Service, cause string) string { return svc.String() + " " + cmp.Or(cause, CauseSilent) }

// Line is the needs-you line of down (Down's words), down since since, at
// now, with what waits for it ("reviews of example/shop", Waits; "" says
// none): "MySQL on 127.0.0.1:3306 refuses since 15:35: start it in your
// database app; reviews of example/shop wait for it".
func Line(down string, since, now time.Time, waits string) string {
	s := down + " since " + textx.Clock(since, now) + ": start it in your database app"
	if waits != "" {
		s += "; " + waits + " wait for it"
	}
	return s
}

// Held is down (Down's words) since since as the words of a hold within its
// grace say it at now: "MySQL on 127.0.0.1:3306 refuses (since 15:35)". The
// work waits; nothing needs you yet.
func Held(down string, since, now time.Time) string {
	return down + " (since " + textx.Clock(since, now) + ")"
}

// AnswersAgain are the words of LiftLine after the service's name, by which
// a reader knows the news.
const AnswersAgain = "answers again after"

// LiftLine says svc answers again after a period that began at since and
// ended at answered: "MySQL on 127.0.0.1:3306 answers again after 12 minutes
// (down since 15:35)".
func LiftLine(svc Service, since, answered, now time.Time) string {
	return svc.String() + " " + AnswersAgain + " " + textx.DurationWords(answered.Sub(since).Round(time.Minute)) +
		" (down since " + textx.Clock(since, now) + ")"
}

// Waits is what waits as the line says it: what ("reviews"), "of" and the
// repositories ("reviews of example/shop and example/web").
func Waits(what string, repos []string) string {
	switch len(repos) {
	case 0:
		return what
	case 1:
		return what + " of " + repos[0]
	}
	return what + " of " + strings.Join(repos[:len(repos)-1], ", ") + " and " + repos[len(repos)-1]
}
