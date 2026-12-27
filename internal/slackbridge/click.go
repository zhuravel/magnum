package slackbridge

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

// interaction is what a click or a sent form says, of Slack's payload.
type interaction struct {
	Type      string `json:"type"`
	AppID     string `json:"api_app_id"`
	TriggerID string `json:"trigger_id"`
	Team      struct {
		ID string `json:"id"`
	} `json:"team"`
	User struct {
		ID     string `json:"id"`
		TeamID string `json:"team_id"`
	} `json:"user"`
	Container struct {
		TS      string `json:"message_ts"`
		Channel string `json:"channel_id"`
	} `json:"container"`
	Actions []struct {
		ID       string `json:"action_id"`
		Block    string `json:"block_id"`
		Value    string `json:"value"`
		Selected struct {
			Value string `json:"value"`
		} `json:"selected_option"`
	} `json:"actions"`
	View struct {
		Callback string `json:"callback_id"`
		Meta     string `json:"private_metadata"`
		State    struct {
			Values map[string]map[string]struct {
				Value string `json:"value"`
			} `json:"values"`
		} `json:"state"`
	} `json:"view"`
}

// formMeta binds a form to the message and the offer it was opened from.
type formMeta struct {
	Offer   string `json:"offer"`
	Channel string `json:"channel"`
	TS      string `json:"ts"`
}

const (
	wordsStranger = "Only the person this magnum belongs to can answer here. Nothing was done."
	wordsForeign  = "magnum does not know this message any more. Nothing was done."
	wordsNoForm   = "The form did not open. Press the button again."
	// wordsNoAnswer never says that nothing happened: serve may have taken the click and not said so in time.
	wordsNoAnswer = "magnum does not answer. Nothing was done, or its result is not known. Look in magnum."
	wordsEmpty    = "Write an answer first."
	wordsTooLong  = "The answer is too long."
)

// interact works on one interaction before its acknowledgement: payload goes back with it, after runs behind it.
func (b *Bridge) interact(ctx context.Context, app string, f frame) (payload any, after func(context.Context)) {
	var p interaction
	if json.Unmarshal(f.Payload, &p) != nil || p.AppID != app || !buttonwire.IsSlackID(p.User.ID) {
		b.o.Log.Warn("an interaction that is not this app's was left out")
		return nil, nil
	}
	if p.Type != "block_actions" && p.Type != "view_submission" {
		return nil, nil
	}
	if p.Team.ID != b.o.Config.Team || p.User.ID != b.o.Config.User || (p.User.TeamID != "" && p.User.TeamID != b.o.Config.Team) {
		b.o.Log.Warn("somebody else pressed a button; nothing was done", "user", p.User.ID)
		return nil, b.note(p.User.ID, wordsStranger)
	}
	if p.Type == "view_submission" {
		return b.sent(ctx, &p, f)
	}
	return nil, b.clicked(ctx, &p, f)
}

// note shows words to one person only.
func (b *Bridge) note(user, words string) func(context.Context) {
	return func(ctx context.Context) {
		body := block{"channel": b.o.Config.Channel, "user": user, "text": words}
		if _, err := b.call(ctx, "chat.postEphemeral", b.o.Bot, body); err != nil {
			b.o.Log.Warn("a note was not shown", "error", err)
		}
	}
}

// target is what a click or a form is for, as it stood when it came.
type target struct {
	r        *record
	key      string
	revision int64
	offer    buttonwire.Offer
	tell     *untold // the message, when serve does not know it yet
	take     buttonwire.Take
}

// aim finds the message a click is on and prepares its take; false: magnum-slack keeps no such message.
func (b *Bridge) aim(channel, ts, blockID, offer, envelope string) (target, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if channel != b.o.Config.Channel || !buttonwire.IsTS(ts) || !buttonwire.IsOfferID(offer) {
		return target{}, false
	}
	r, m := b.st.find(ts, blockID)
	if r == nil {
		return target{}, false
	}
	t := target{
		r: r, key: r.Wait.Key, revision: r.Wait.Revision,
		take: buttonwire.Take{Offer: offer, Team: b.o.Config.Team, User: b.o.Config.User, Envelope: envelope, Channel: channel, TS: ts},
	}
	for _, o := range r.Wait.Offers {
		if o.ID != offer {
			continue
		}
		t.offer = o
		if m.Revision != r.Wait.Revision { // the edit took, and its answer was lost: the message shows this offer
			m.Revision, m.Asked, m.Buttons, m.Told = r.Wait.Revision, r.Wait.AskedRevision, true, false
		}
	}
	if !m.Told {
		u := b.untoldLocked(r, m)
		t.tell = &u
	}
	return t, true
}

func (b *Bridge) clicked(ctx context.Context, p *interaction, f frame) func(context.Context) {
	if len(p.Actions) != 1 {
		return nil
	}
	a := p.Actions[0]
	offer := a.Value
	if offer == "" {
		offer = a.Selected.Value
	}
	t, ok := b.aim(p.Container.Channel, p.Container.TS, a.Block, offer, f.EnvelopeID)
	if !ok {
		return b.note(p.User.ID, wordsForeign)
	}
	if strings.HasPrefix(a.ID, actionOwn) {
		return b.openForm(t, p.TriggerID)
	}
	if !strings.HasPrefix(a.ID, actionTake) {
		return nil
	}
	res, ok := b.pass(ctx, t)
	return func(context.Context) { b.settle(t, res, ok) }
}

// openForm opens "Answer in my words". Slack's trigger is good for 3 seconds, so it goes once.
func (b *Bridge) openForm(t target, trigger string) func(context.Context) {
	meta, err := json.Marshal(formMeta{t.take.Offer, t.take.Channel, t.take.TS})
	if err != nil {
		return b.note(t.take.User, wordsNoForm)
	}
	b.mu.Lock()
	view := form(&t.r.Wait, string(meta))
	b.mu.Unlock()
	return func(ctx context.Context) {
		if _, err := b.call(ctx, "views.open", b.o.Bot, block{"trigger_id": trigger, "view": view}); err != nil {
			b.o.Log.Warn("the form did not open", "error", err)
			b.note(t.take.User, wordsNoForm)(ctx)
		}
	}
}

// sent works on a form. What keeps it from an outcome is shown in the form, which keeps the text.
func (b *Bridge) sent(ctx context.Context, p *interaction, f frame) (any, func(context.Context)) {
	var meta formMeta
	if p.View.Callback != formCallback || json.Unmarshal([]byte(p.View.Meta), &meta) != nil {
		return nil, nil
	}
	stay := func(words string) (any, func(context.Context)) {
		if !f.Accepts {
			return nil, b.note(p.User.ID, words)
		}
		return block{"response_action": "errors", "errors": block{formBlock: cut(clean(words), maxErrorMsg)}}, nil
	}
	text := strings.TrimSpace(p.View.State.Values[formBlock][formAction].Value)
	if text == "" || !utf8.ValidString(text) {
		return stay(wordsEmpty)
	}
	if utf8.RuneCountInString(text) > buttonwire.MaxText {
		return stay(wordsTooLong)
	}
	t, ok := b.aim(meta.Channel, meta.TS, "", meta.Offer, f.EnvelopeID)
	if !ok {
		return stay(wordsForeign)
	}
	t.take.Text, t.offer.Label, t.offer.Group = text, text, buttonwire.GroupOwnWords
	res, ok := b.pass(ctx, t)
	if !ok {
		return stay(wordsNoAnswer)
	}
	if res.State == buttonwire.StateRefused {
		return stay(res.Words)
	}
	return nil, func(context.Context) { b.settle(t, res, true) }
}

func cut(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}

// pass sends the take to serve, which writes it down before it answers. False: no answer came in time.
func (b *Bridge) pass(ctx context.Context, t target) (buttonwire.Result, bool) {
	if t.tell != nil {
		if err := b.tellOne(ctx, *t.tell); err != nil {
			b.o.Log.Warn("a click got no answer from magnum", "error", err)
			return buttonwire.Result{}, false
		}
	}
	rep, err := b.ask(ctx, buttonwire.Request{Type: buttonwire.RequestTake, Take: &t.take})
	if err != nil {
		b.o.Log.Warn("a click got no answer from magnum", "error", err)
		return buttonwire.Result{}, false
	}
	b.o.Log.Info("a click", "key", t.key, "envelope", t.take.Envelope, "state", rep.Result.State)
	return *rep.Result, true
}

// settle writes the outcome of a click into its record.
func (b *Bridge) settle(t target, res buttonwire.Result, answered bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !answered {
		res = buttonwire.Result{State: buttonwire.StateRefused, Words: wordsNoAnswer}
	}
	t.r.settle(t.revision, t.offer, res, time.Now())
	b.saveLocked()
	wake(b.wakeSlack)
	wake(b.wakeServe)
}

// settle brings the record to the outcome of a click on its revision's offer.
func (r *record) settle(revision int64, offer buttonwire.Offer, res buttonwire.Result, now time.Time) {
	label := offer.Label
	if label == "" {
		label = "an older button"
	}
	if r.Won {
		return // a click that serve took is shown; a second one or a delivery of the same one changes nothing
	}
	if r.Wait.Revision != revision { // the next question is there already: it stays open, with a word on the last
		if r.Phase == phaseOpen {
			r.change(phaseOpen, "“"+label+"”: "+res.Words, now)
		}
		return
	}
	switch res.State {
	case buttonwire.StateDone, buttonwire.StateRunning:
		if offer.Group == buttonwire.GroupRemind && res.State == buttonwire.StateDone && r.Phase == phaseOpen {
			r.Reminded = true
			r.change(phaseOpen, res.Words, now)
			return
		}
		r.Won, r.Chose, r.At = true, label, now
		if res.State == buttonwire.StateRunning {
			r.Receipt, r.ClosedAt = res.Receipt, time.Time{}
			r.change(phaseWorking, res.Words, now)
			return
		}
		r.change(phaseClosed, res.Words, now)
	case buttonwire.StateRefused:
		if r.Phase == phaseOpen {
			r.change(phaseOpen, res.Words, now)
		}
	default:
		if r.Phase == phaseOpen {
			r.change(phaseClosed, res.Words, now)
		}
	}
}

// ended brings a record whose click runs to what serve says of it now; false: nothing changed.
func (r *record) ended(res buttonwire.Result, now time.Time) bool {
	switch res.State {
	case buttonwire.StateRunning:
		if res.Words == r.Note {
			return false
		}
		r.change(phaseWorking, res.Words, now)
	case buttonwire.StateRefused: // nothing was done, and the offers still stand
		r.Won, r.Chose, r.At, r.Receipt = false, "", time.Time{}, ""
		r.change(phaseOpen, res.Words, now)
	default:
		r.Receipt = ""
		r.change(phaseClosed, res.Words, now)
	}
	return true
}
