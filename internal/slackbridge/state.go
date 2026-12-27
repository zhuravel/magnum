package slackbridge

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/fsx"
)

const (
	stateFile    = "messages.json"
	stateVersion = 1
	maxState     = 32 << 20
	// keepClosed is how long a closed message is remembered, as long as its offers could live: a click on it
	// from an old screen still gets serve's answer.
	keepClosed = 7 * 24 * time.Hour
	maxClosed  = 200
	// maxTakes bounds the clicks that wait for serve or for their outcome.
	maxTakes = 100
)

// phase is where a wait's message stands.
type phase string

const (
	phaseOpen    phase = "open"    // it takes clicks
	phaseWorking phase = "working" // an answer is on its way or runs in serve
	phaseClosed  phase = "closed"  // answered or ended: no buttons
)

// record is one wait's message as it must look; the messages below are brought to it.
type record struct {
	Wait  buttonwire.Wait `json:"wait"`
	Phase phase           `json:"phase"`
	// Gen grows with each change: Slack keeps a menu's choice while its block id stays, so each look has its own.
	Gen int `json:"gen"`
	// Note is the outcome or a remark, in serve's words or magnum-slack's own.
	Note string `json:"note,omitempty"`
	// Who, Chose and At say who chose what and when. Won: magnum did it, so no other click changes it.
	Who   string    `json:"who,omitempty"`
	Chose string    `json:"chose,omitempty"`
	At    time.Time `json:"at,omitzero"`
	Won   bool      `json:"won,omitempty"`
	// Quiet: a later reminder was chosen, so the reminders' buttons are gone.
	Quiet    bool      `json:"quiet,omitempty"`
	ClosedAt time.Time `json:"closed_at,omitzero"`
	Messages []message `json:"messages,omitempty"`
}

// message is one Slack message of a record. It is written down before it is posted, by an id that its
// buttons' block ids hold: one without a TS may be in the channel, and a click on it gives its TS.
type message struct {
	ID       string    `json:"id"`
	TS       string    `json:"ts,omitempty"`
	Gen      int       `json:"gen"`             // the look it shows
	Revision int64     `json:"revision"`        // the revision it shows
	Asked    int64     `json:"asked"`           // the question's revision in magnum that it shows
	Buttons  bool      `json:"buttons"`         // it shows buttons
	Reminded int64     `json:"reminded"`        // the wait's last reminder when it was posted
	Maybe    bool      `json:"maybe,omitempty"` // no TS, and a post of it may have worked
	Told     bool      `json:"told"`            // serve knows that it shows that revision
	Gone     bool      `json:"gone,omitempty"`
	PostedAt time.Time `json:"posted_at,omitzero"`
}

// home is whose messages the state holds: another bot, app or channel cannot edit them or take their clicks.
type home struct {
	Team    string `json:"team"`
	Channel string `json:"channel"`
	Bot     string `json:"bot"`
	App     string `json:"app"`
}

type state struct {
	V       int       `json:"v"`
	Home    home      `json:"home"`
	Records []*record `json:"records"`
	Takes   []*take   `json:"takes,omitempty"`
}

func loadState(dir string) (*state, error) {
	s := new(state)
	// The save at the end is a first look at whether the directory can be written.
	b, err := fsx.ReadRegular(filepath.Join(dir, stateFile), maxState)
	if errors.Is(err, fs.ErrNotExist) {
		s = &state{V: stateVersion, Records: []*record{}}
		err = s.save(dir)
		return s, err
	}
	if err != nil {
		return nil, err
	}
	// Records is in every state that was saved: another program's JSON is none.
	if json.Unmarshal(b, s) != nil || s.Records == nil {
		return nil, fmt.Errorf("%s is broken; without it every wait would be posted again: move it away to start anew", stateFile)
	}
	if s.V != stateVersion || slices.Contains(s.Records, nil) || slices.Contains(s.Takes, nil) {
		return nil, fmt.Errorf("%s is of another version", stateFile)
	}
	for _, r := range s.Records {
		for i := range r.Messages {
			r.Messages[i].Maybe = r.Messages[i].TS == "" // the process ended before Slack's answer
		}
	}
	for _, t := range s.Takes {
		t.Maybe = true // the process may have ended between serve's answer and its record
	}
	err = s.save(dir)
	return s, err
}

// save writes the state. It refuses what loadState would refuse: a click that a restart could not read back is not
// written down.
func (s *state) save(dir string) error {
	for _, r := range s.Records {
		if r.Phase == phaseClosed && !r.wantsEdit() && !s.pending(r, nil) { // settled: a late click needs no more of it
			r.Wait = buttonwire.Wait{Key: r.Wait.Key, Revision: r.Wait.Revision, Title: r.Wait.Title}
		}
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if len(b) > maxState {
		return fmt.Errorf("%s would have more than %d bytes", stateFile, maxState)
	}
	return fsx.WriteFileAtomic(filepath.Join(dir, stateFile), b, 0o600)
}

// move brings the state to another home: what waits is posted there anew, and the messages of the old one are
// forgotten. It says whether anything changed.
func (s *state) move(h home) bool {
	if s.Home == h {
		return false
	}
	if s.Home != (home{}) {
		s.Records = slices.DeleteFunc(s.Records, func(r *record) bool { return r.Phase == phaseClosed })
		for _, r := range s.Records {
			r.Messages = nil
		}
	}
	s.Home = h
	return true
}

// change gives the record its next look.
func (r *record) change(p phase, note string, now time.Time) {
	r.Phase, r.Note = p, note
	r.Gen++
	if p == phaseClosed && r.ClosedAt.IsZero() {
		r.ClosedAt = now
	}
}

// posted returns the message that stands in the channel, the newest one, or nil.
func (r *record) posted() *message {
	for i := range slices.Backward(r.Messages) {
		if m := &r.Messages[i]; m.TS != "" && !m.Gone {
			return m
		}
	}
	return nil
}

// deleted: every message somebody could see was deleted.
func (r *record) deleted() bool {
	gone := func(m message) bool { return m.Gone }
	return slices.ContainsFunc(r.Messages, gone) && r.posted() == nil
}

// buttons: its message, as it must look now, has some.
func (r *record) buttons() bool { return r.Phase == phaseOpen && len(r.Wait.Offers) > 0 }

// wantsPost: it is open, and no message of it is known to stand in the channel.
func (r *record) wantsPost() bool { return r.Phase == phaseOpen && r.posted() == nil && !r.deleted() }

func (r *record) wantsEdit() bool {
	return slices.ContainsFunc(r.Messages, func(m message) bool { return m.TS != "" && !m.Gone && m.Gen != r.Gen })
}

// message returns the message with this id and ts, or nil.
func (r *record) message(id, ts string) *message {
	if i := slices.IndexFunc(r.Messages, func(m message) bool { return m.ID == id && m.TS == ts }); i >= 0 {
		return &r.Messages[i]
	}
	return nil
}

// draft returns the message to post. One that had no answer from Slack goes again under its own id as long as it
// has the same look, so a click on any copy is known; another look is another message, since the first may stand.
func (r *record) draft() *message {
	i := slices.IndexFunc(r.Messages, func(m message) bool { return m.TS == "" && m.Gen == r.Gen })
	if i < 0 {
		i = len(r.Messages)
		r.Messages = append(r.Messages, message{ID: newID(), Gen: r.Gen, Revision: r.Wait.Revision, Asked: r.Wait.AskedRevision,
			Buttons: r.buttons(), Reminded: r.Wait.Reminded})
	}
	return &r.Messages[i]
}

// unposted says that Slack surely did not take the last post of the message; one that may stand is kept.
func (r *record) unposted(id string) {
	r.Messages = slices.DeleteFunc(r.Messages, func(m message) bool { return m.ID == id && m.TS == "" && !m.Maybe })
}

// reminded: a reminder of w came due after the record's newest message was posted.
func (r *record) reminded(w *buttonwire.Wait) bool {
	n := len(r.Messages)
	return n > 0 && w.Reminded > r.Messages[n-1].Reminded
}

// replace gives an open or working card that Slack lets nobody edit any more a new message; the old one stays as it is.
func (s *state) replace(r *record, now time.Time) {
	if r.Phase != phaseClosed && r.posted() == nil {
		next := *r
		next.Messages = nil
		s.Records = append(s.Records, &next)
		r.change(phaseClosed, "", now)
	}
}

// newest returns the last record of key, or nil.
func (s *state) newest(key string) *record {
	for _, r := range slices.Backward(s.Records) {
		if r.Wait.Key == key {
			return r
		}
	}
	return nil
}

// at returns the record that shows revision of key, or nil.
func (s *state) at(key string, revision int64) *record {
	for _, r := range slices.Backward(s.Records) {
		if r.Wait.Key == key && r.Wait.Revision == revision {
			return r
		}
	}
	return nil
}

// find returns the record and the message of a click: the message by its ts, or, for a copy whose ts was never
// learned, by the id in the clicked block's id. Such a copy is written down, to be edited as the others.
func (s *state) find(ts, block string) (*record, *message) {
	for _, r := range s.Records {
		for i := range r.Messages {
			if r.Messages[i].TS == ts {
				return r, &r.Messages[i]
			}
		}
	}
	id, _, _ := strings.Cut(block, ".")
	for _, r := range s.Records {
		i := slices.IndexFunc(r.Messages, func(m message) bool { return id != "" && m.ID == id })
		if i < 0 {
			continue
		}
		if r.Messages[i].TS != "" {
			r.Messages = append([]message{r.Messages[i]}, r.Messages...) // the newest one stays the last
			i = 0
		}
		m := &r.Messages[i]
		m.TS, m.Gen, m.Told, m.Gone = ts, -1, false, false
		return r, m
	}
	return nil, nil
}

// open lists the cards that serve must name an end for: those that take an answer or have one on its way, then
// those whose last edit Slack has not taken.
func (s *state) open() []buttonwire.Card {
	var out, edits []buttonwire.Card
	for _, r := range s.Records {
		c := buttonwire.Card{Key: r.Wait.Key, Revision: r.Wait.Revision}
		if r.Phase != phaseClosed {
			out = append(out, c)
		} else if r.wantsEdit() {
			edits = append(edits, c)
		}
	}
	out = append(out, edits...)
	return out[:min(len(out), buttonwire.MaxOpen)]
}

// take brings the records to what serve listed and says whether anything changed.
func (s *state) take(l buttonwire.List, now time.Time) bool {
	changed := false
	for _, e := range l.Ended {
		for _, r := range s.Records {
			if r.Wait.Key == e.Key && r.Wait.Revision <= e.Revision && r.Phase == phaseOpen { // an answer on its way ends by its own result
				r.change(phaseClosed, e.Words, now)
				changed = true
			}
		}
	}
	for _, w := range l.Waits {
		r := s.newest(w.Key)
		switch {
		case r != nil && w.Revision <= r.Wait.Revision:
			continue
		case r != nil && r.Phase == phaseOpen && !r.reminded(&w) && !r.deleted(): // a post without its answer yet is edited once it has one
			r.Wait, r.Quiet = w, false
			r.change(phaseOpen, "", now)
		default:
			if r != nil && r.Phase == phaseOpen {
				r.change(phaseClosed, "Asked again in a newer message.", now)
			}
			s.Records = append(s.Records, &record{Wait: w, Phase: phaseOpen, Gen: 1})
		}
		changed = true
	}
	return s.prune(now) || changed
}

// prune forgets the closed records that are old, and those that never had a message. One whose last edit Slack
// has not taken, or with a click that has no outcome, stays.
func (s *state) prune(now time.Time) bool {
	before, closed := len(s.Records), 0
	for _, r := range s.Records {
		if r.Phase == phaseClosed {
			closed++
		}
	}
	s.Records = slices.DeleteFunc(s.Records, func(r *record) bool {
		if r.Phase != phaseClosed || r.wantsEdit() || s.pending(r, nil) {
			return false
		}
		old := len(r.Messages) == 0 || now.Sub(r.ClosedAt) > keepClosed || closed > maxClosed
		if old {
			closed--
		}
		return old
	})
	return len(s.Records) != before
}

func newID() string { return strings.ToLower(rand.Text()[:20]) }
