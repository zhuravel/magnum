package slackbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

// take is one click or one sent form on its way. It is on disk before Slack gets its acknowledgement and stays
// there until its outcome is written: a restart of either program loses none.
type take struct {
	Take buttonwire.Take `json:"take"` // its Text is deleted once serve has it
	Key  string          `json:"key"`  // of the card that was clicked
	// Shown is the revision that the clicked message showed; -1: unknown. The card is still the click's own while it
	// asks that same revision.
	Shown int64            `json:"shown"`
	Group buttonwire.Group `json:"group"`
	Label string           `json:"label"`
	// Maybe: one sending of it had no answer, so serve may have it.
	Maybe bool `json:"maybe,omitempty"`
	// Receipt is serve's: from then on the take is not sent again but followed.
	Receipt string `json:"receipt,omitempty"`

	// first is where the handler of a form waits for the first word on it; nil: nobody does.
	first chan buttonwire.Result
}

const (
	wordsNotKept = "magnum-slack cannot write its state. Nothing was done."
	wordsFull    = "Too many clicks wait for magnum. Nothing was done."
	wordsWaits   = "magnum does not answer yet. It gets this as soon as it does, for 30 minutes."
	wordsGaveUp  = "magnum did not answer for 30 minutes. Nothing was done."
	wordsNewer   = "Asked again in a newer message."
	// wordsGaveUpMaybe: serve may have taken the click and not said so.
	wordsGaveUpMaybe = "magnum did not answer for 30 minutes. Nothing was done, or its result is not known. Look in magnum."
)

// answers: the take ends the question, if serve takes it.
func (t *take) answers() bool { return t.Group != buttonwire.GroupRemind }

// pending says whether an answer to the card of r, other than but, has no outcome yet.
func (s *state) pending(r *record, but *take) bool {
	return slices.ContainsFunc(s.Takes, func(t *take) bool {
		return t != but && t.answers() && t.Key == r.Wait.Key && t.Shown == r.Wait.Revision
	})
}

func (s *state) drop(t *take) {
	s.Takes = slices.DeleteFunc(s.Takes, func(o *take) bool { return o == t })
}

// keep writes t down. Words say why it was not, and then nothing is done with it. again: it is on its way from an
// earlier run.
func (b *Bridge) keep(t *take) (words string, again bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.ContainsFunc(b.st.Takes, func(o *take) bool { return o.Take.Envelope == t.Take.Envelope }) {
		return "", true
	}
	if len(b.st.Takes) >= maxTakes {
		return wordsFull, false
	}
	b.st.Takes = append(b.st.Takes, t)
	if !b.saveLocked() {
		b.st.drop(t)
		return wordsNotKept, false
	}
	return "", false
}

// drive brings t to its end: it sends it, with the same envelope, until serve gives a receipt or an outcome, and
// follows the receipt then. The end of ctx leaves it for the next run.
func (b *Bridge) drive(ctx context.Context, t *take) {
	for fails := 0; ctx.Err() == nil; {
		res, err := b.advance(ctx, t)
		if ctx.Err() != nil && err != nil {
			return
		}
		wait := b.o.Timing.Follow
		if err != nil {
			b.unanswered(t, err, fails == 0)
			wait = min(b.backoff(fails), b.o.Timing.List)
			fails++
		} else {
			fails = 0
			if b.outcome(t, res) {
				return
			}
		}
		pause(ctx, wait, nil)
	}
}

// advance asks serve for the next word on t.
func (b *Bridge) advance(ctx context.Context, t *take) (buttonwire.Result, error) {
	b.mu.Lock()
	req := buttonwire.Request{Type: buttonwire.RequestResult, Receipt: t.Receipt}
	var tell *buttonwire.Posted
	if t.Receipt == "" {
		if time.Since(t.Take.At) >= b.o.Timing.GiveUp {
			defer b.mu.Unlock()
			words := wordsGaveUp
			if t.Maybe {
				words = wordsGaveUpMaybe
			}
			return buttonwire.Result{State: buttonwire.StateRefused, Words: words}, nil
		}
		body := t.Take
		req = buttonwire.Request{Type: buttonwire.RequestTake, Take: &body}
		if t.Shown >= 0 {
			tell = &buttonwire.Posted{Key: t.Key, Revision: t.Shown, Channel: t.Take.Channel, TS: t.Take.TS}
		}
	}
	b.mu.Unlock()
	if tell != nil { // serve takes an offer only from the message it was posted in, and may not know it yet
		if _, err := b.ask(ctx, buttonwire.Request{Type: buttonwire.RequestPosted, Posted: tell}); err != nil {
			return buttonwire.Result{}, err
		}
	}
	rep, err := b.ask(ctx, req)
	if err != nil {
		return buttonwire.Result{}, err
	}
	return *rep.Result, nil
}

// unanswered: serve gave no word on t this time.
func (b *Bridge) unanswered(t *take, err error, first bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if first {
		b.o.Log.Warn("a click got no answer from magnum; it is asked again", "envelope", t.Take.Envelope, "error", err)
	}
	changed := false
	if t.Receipt == "" {
		if errors.Is(err, errNoReply) && !t.Maybe {
			t.Maybe, changed = true, true
		}
		b.handLocked(t, buttonwire.Result{State: buttonwire.StateRunning})
		if r := b.st.at(t.Key, t.Shown); r != nil {
			gen := r.Gen
			r.settle(t, buttonwire.Result{State: buttonwire.StateRunning, Words: wordsWaits}, b.st.pending(r, t), time.Now())
			changed = changed || r.Gen != gen
		}
	}
	if changed {
		b.saveLocked()
		wake(b.wakeSlack)
		wake(b.wakeHealth)
	}
}

// handLocked gives the first word on a form to its handler, if it still waits.
func (b *Bridge) handLocked(t *take, res buttonwire.Result) bool {
	if t.first == nil {
		return false
	}
	t.first <- res
	t.first = nil
	return true
}

// outcome writes serve's word on t; true: it was the last one.
func (b *Bridge) outcome(t *take, res buttonwire.Result) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	r := b.st.at(t.Key, t.Shown)
	if res.State == buttonwire.StateRunning {
		b.handLocked(t, res)
		changed := t.Receipt != res.Receipt
		t.Receipt, t.Take.Text = res.Receipt, ""
		if r != nil {
			gen := r.Gen
			r.settle(t, res, b.st.pending(r, t), now)
			changed = changed || r.Gen != gen
		}
		if changed {
			b.saveLocked()
			wake(b.wakeSlack)
			wake(b.wakeHealth)
		}
		return false
	}
	b.st.drop(t)
	b.audit(t.Take.Envelope, t.Take.Team, t.Take.User, t.Take.Offer, string(res.State))
	inForm := b.handLocked(t, res) && res.State == buttonwire.StateRefused // the form stays open with the words
	if !inForm && (r == nil || !r.settle(t, res, b.st.pending(r, t), now) || r.posted() == nil) {
		b.noteLocked(t.Take.User, "“"+t.Label+"”: "+res.Words)
	}
	if r != nil && r.Phase != phaseClosed && !b.st.pending(r, nil) { // the last answer on its way ended, and none closed the card
		if b.st.newest(t.Key) != r {
			if r.Phase == phaseOpen { // the card had the words of a refusal
				b.noteLocked(t.Take.User, "“"+t.Label+"”: "+res.Words)
			}
			r.change(phaseClosed, wordsNewer, now)
		} else if r.Phase == phaseWorking {
			r.change(phaseOpen, "", now)
		}
	}
	b.saveLocked()
	wake(b.wakeSlack)
	wake(b.wakeServe)
	wake(b.wakeHealth)
	return true
}

// settle brings the card that t's offer came from to serve's word on t. others: another answer to it is on its
// way. False: the card does not say it, so its user is told alone.
func (r *record) settle(t *take, res buttonwire.Result, others bool, now time.Time) bool {
	closed := r.Phase == phaseClosed
	switch res.State {
	case buttonwire.StateRunning:
		p, note := phaseWorking, "“"+t.Label+"”: "+res.Words
		if !t.answers() {
			p = r.Phase
		}
		if !closed && (r.Phase != p || r.Note != note) {
			r.change(p, note, now)
		}
		return true
	case buttonwire.StateDone:
		if !t.answers() {
			if !closed {
				r.Quiet = res.Words
				r.change(r.Phase, res.Words, now)
			}
			return !closed
		}
		if r.Won {
			return false
		}
		r.Won, r.Who, r.Chose, r.At = true, t.Take.User, t.Label, t.Take.At
		r.change(phaseClosed, res.Words, now)
		return true
	case buttonwire.StateRefused, buttonwire.StateUnknown: // the question may still wait: the buttons stay
		if closed || others {
			return false
		}
		r.change(phaseOpen, res.Words, now)
		return true
	case buttonwire.StateUsed: // the words quote the answer that stands, for the clicker alone; the card gets its end from the list
		return false
	default:
		if closed || others {
			return false
		}
		r.change(phaseClosed, res.Words, now)
		return true
	}
}

var visible = regexp.MustCompile(`^[\x21-\x7e]{1,200}$`)

// audit is the one line that each click leaves, with its outcome. It never holds the offer, which is a secret of
// the message, or a text; the hash is the one of serve's journal.
func (b *Bridge) audit(envelope, team, user, offer, outcome string) {
	id := func(ok bool, s string) string {
		if !ok {
			return "unknown"
		}
		return s
	}
	hash := "none"
	if offer != "" {
		sum := sha256.Sum256([]byte(offer))
		hash = hex.EncodeToString(sum[:])
	}
	b.o.Log.Info("a click", "envelope", id(visible.MatchString(envelope), envelope), "team", id(buttonwire.IsSlackID(team), team),
		"user", id(buttonwire.IsSlackID(user), user), "offer", hash, "outcome", outcome)
}

const (
	maxNotices     = 50
	maxNoticeTries = 3
	methodNotice   = "chat.postEphemeral"
)

// notice is a text for one person alone.
type notice struct{ user, words string }

func (b *Bridge) note(user, words string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.noteLocked(user, words)
}

// noteLocked queues words for user. The same words wait once; over the bound they are dropped.
func (b *Bridge) noteLocked(user, words string) {
	n := notice{user, words}
	if slices.Contains(b.notices, n) {
		return
	}
	if len(b.notices) >= maxNotices {
		b.o.Log.Warn("a note was dropped: too many wait")
		return
	}
	b.notices = append(b.notices, n)
	wake(b.wakeNotice)
}

// noticeLoop sends the notices one after another, apart from the clicks, and waits out what Slack asks for.
func (b *Bridge) noticeLoop(ctx context.Context) {
	for tries := 0; ctx.Err() == nil; {
		b.mu.Lock()
		if len(b.notices) == 0 {
			b.mu.Unlock()
			pause(ctx, time.Hour, b.wakeNotice)
			continue
		}
		n := b.notices[0]
		b.mu.Unlock()
		_, err := b.call(ctx, methodNotice, b.o.Bot, block{"channel": b.o.Config.Channel, "user": n.user,
			"text": esc(n.words, maxSection), "blocks": []block{section(n.words)}})
		if e, ok := errors.AsType[*rateLimited](err); ok {
			pause(ctx, e.after, nil)
			continue
		}
		if err != nil && !refused(err) && tries < maxNoticeTries-1 {
			pause(ctx, b.backoff(tries), nil)
			tries++
			continue
		}
		if err != nil {
			b.o.Log.Warn("a note was not shown", "error", err)
		}
		tries = 0
		b.mu.Lock()
		b.notices = b.notices[1:]
		b.mu.Unlock()
	}
}
