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
	wordsOldForm  = "This button is not of the question that waits now. Nothing was done: use the newest message."
	wordsNoForm   = "The form did not open. Press the button again."
	wordsEmpty    = "Write an answer first."
	wordsTooLong  = "The answer is too long."
)

// reaction is what an interaction gets: payload goes back with its acknowledgement, and after runs behind it.
type reaction struct {
	payload any
	after   func(context.Context)
}

// maxSeen bounds the envelopes a run remembers: Slack may send one again within minutes.
const maxSeen = 1000

// interact works on one interaction before its acknowledgement. Every one is acknowledged, a refused one too, and
// an envelope that comes again, because its acknowledgement was lost, gets the first answer again and nothing else.
//
// Known limit: that memory ends with the run. When the acknowledgement of a refused click is lost and
// magnum-slack restarts before Slack sends it again, the click can be taken after its user was told that nothing
// was done. serve takes any other one only once, by its envelope.
func (b *Bridge) interact(ctx, run context.Context, app string, f frame) reaction {
	b.mu.Lock()
	payload, again := b.seen[f.EnvelopeID]
	b.mu.Unlock()
	if again {
		return reaction{payload: payload}
	}
	re := b.work(ctx, run, app, f)
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.seen) >= maxSeen {
		clear(b.seen)
	}
	b.seen[f.EnvelopeID] = re.payload
	return re
}

// work is interact for an envelope that is new to this run. ctx has the time that is left for it; run is the run's,
// for what goes on after it.
func (b *Bridge) work(ctx, run context.Context, app string, f frame) reaction {
	var p interaction
	if json.Unmarshal(f.Payload, &p) != nil || p.AppID != app || !buttonwire.IsSlackID(p.User.ID) {
		b.o.Log.Warn("an interaction that is not this app's was left out")
		return reaction{}
	}
	var offer string
	switch p.Type {
	case "block_actions":
		offer = p.offer()
	case "view_submission":
		var meta formMeta
		_ = json.Unmarshal([]byte(p.View.Meta), &meta)
		offer = meta.Offer
	default:
		return reaction{}
	}
	end := func(outcome string) { b.audit(f.EnvelopeID, p.Team.ID, p.User.ID, offer, outcome) }
	if p.Team.ID != b.o.Config.Team || p.User.ID != b.o.Config.User || (p.User.TeamID != "" && p.User.TeamID != b.o.Config.Team) {
		end("stranger")
		b.note(p.User.ID, wordsStranger)
		return reaction{}
	}
	if p.Type == "view_submission" {
		return b.sent(ctx, run, &p, f, end)
	}
	if len(p.Actions) != 1 {
		end("not one action")
		return reaction{}
	}
	a := p.Actions[0]
	t, w, open := b.aim(p.Container.Channel, p.Container.TS, a.Block, offer, f.EnvelopeID)
	if t == nil {
		end("unknown message")
		b.note(p.User.ID, wordsForeign)
		return reaction{}
	}
	if strings.HasPrefix(a.ID, actionOwn) {
		if !open || t.Group != buttonwire.GroupOwnWords {
			end("old button")
			b.note(p.User.ID, wordsOldForm)
			return reaction{}
		}
		end("form")
		return reaction{after: b.openForm(t, w, p.TriggerID)}
	}
	if !strings.HasPrefix(a.ID, actionTake) {
		end("unknown action")
		return reaction{}
	}
	if words, again := b.keep(t); words != "" {
		end("not kept")
		b.note(p.User.ID, words)
	} else if !again {
		b.takes.Go(func() { b.drive(run, t) })
	}
	return reaction{}
}

// offer is the clicked button's or the chosen menu entry's.
func (p *interaction) offer() string {
	if len(p.Actions) == 0 {
		return ""
	}
	if v := p.Actions[0].Value; v != "" {
		return v
	}
	return p.Actions[0].Selected.Value
}

// aim finds the message a click is on and makes its take, with the wait of its card; nil: magnum-slack keeps no such
// message, or the click names no offer. open: the offer is of the question that the card asks now.
func (b *Bridge) aim(channel, ts, blockID, offer, envelope string) (t *take, w buttonwire.Wait, open bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t = &take{
		Take:  buttonwire.Take{Offer: offer, Team: b.o.Config.Team, User: b.o.Config.User, Envelope: envelope, Channel: channel, TS: ts, At: time.Now()},
		Shown: -1, Label: "an older button", Group: buttonwire.GroupOption,
	}
	if channel != b.o.Config.Channel || (buttonwire.Request{Type: buttonwire.RequestTake, Take: &t.Take}).Validate() != nil {
		return nil, w, false
	}
	r, m := b.st.find(ts, blockID)
	if r == nil {
		return nil, w, false
	}
	b.unsaved = true // find may have learned the message's ts
	wake(b.wakeSlack)
	if m.PostedAt.IsZero() {
		m.PostedAt = t.Take.At
	}
	t.Key = r.Wait.Key
	if m.Revision != r.Wait.Revision {
		t.Shown = m.Revision // the offer is of the look before the last one, which serve must know to take it
	}
	for _, o := range r.Wait.Offers {
		if o.ID != offer {
			continue
		}
		open, t.Shown, t.Label, t.Group = r.Phase == phaseOpen, r.Wait.Revision, label(o), o.Group
		if m.Revision != r.Wait.Revision { // the edit took, and its answer was lost: the message shows this offer
			m.Revision, m.Asked, m.Buttons, m.Told = r.Wait.Revision, r.Wait.AskedRevision, true, false
		}
	}
	return t, r.Wait, open
}

// openForm opens "Answer in my words". Slack's trigger is good for 3 seconds, so it goes once.
func (b *Bridge) openForm(t *take, w buttonwire.Wait, trigger string) func(context.Context) {
	meta, err := json.Marshal(formMeta{t.Take.Offer, t.Take.Channel, t.Take.TS})
	return func(ctx context.Context) {
		if err == nil {
			_, err = b.call(ctx, "views.open", b.o.Bot, block{"trigger_id": trigger, "view": form(&w, string(meta))})
		}
		if err != nil {
			b.o.Log.Warn("the form did not open", "envelope", t.Take.Envelope, "error", err)
			b.note(t.Take.User, wordsNoForm)
		}
	}
}

// sent works on a form. A refusal that comes in time is shown in the form, which keeps the text; without one the
// form closes, since the answer is written down.
func (b *Bridge) sent(ctx, run context.Context, p *interaction, f frame, end func(string)) reaction {
	var meta formMeta
	if p.View.Callback != formCallback || json.Unmarshal([]byte(p.View.Meta), &meta) != nil {
		end("unknown form")
		return reaction{}
	}
	stay := func(words string) reaction {
		if !f.Accepts {
			b.note(p.User.ID, words)
			return reaction{}
		}
		return reaction{payload: block{"response_action": "errors", "errors": block{formBlock: cut(clean(words), maxErrorMsg)}}}
	}
	text := strings.TrimSpace(p.View.State.Values[formBlock][formAction].Value)
	if text == "" || !utf8.ValidString(text) {
		end("no text")
		return stay(wordsEmpty)
	}
	if utf8.RuneCountInString(text) > buttonwire.MaxText {
		end("too long")
		return stay(wordsTooLong)
	}
	t, _, _ := b.aim(meta.Channel, meta.TS, "", meta.Offer, f.EnvelopeID)
	if t == nil {
		end("unknown message")
		return stay(wordsForeign)
	}
	first := make(chan buttonwire.Result, 1)
	t.Take.Text, t.Group, t.first = text, buttonwire.GroupOwnWords, first
	words, again := b.keep(t)
	if words != "" {
		end("not kept")
		return stay(words)
	}
	if again {
		return reaction{}
	}
	b.takes.Go(func() { b.drive(run, t) })
	select {
	case <-ctx.Done():
	case res := <-first:
		first <- res
	}
	b.mu.Lock()
	t.first = nil
	b.mu.Unlock()
	select {
	case res := <-first:
		if res.State == buttonwire.StateRefused {
			return stay(res.Words)
		}
	default:
	}
	return reaction{}
}
