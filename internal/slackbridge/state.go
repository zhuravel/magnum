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
	// maxPosts bounds the messages of one wait whose post had no answer from Slack: each may have appeared.
	maxPosts = 5
)

// phase is where a wait's message stands.
type phase string

const (
	phaseOpen    phase = "open"    // it takes clicks
	phaseWorking phase = "working" // a click runs in serve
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
	// Chose and At say what was chosen and when. Won: serve took that choice, so no other click changes it.
	Chose string    `json:"chose,omitempty"`
	At    time.Time `json:"at,omitzero"`
	Won   bool      `json:"won,omitempty"`
	// Receipt is the click's that runs.
	Receipt string `json:"receipt,omitempty"`
	// Reminded: a later reminder was chosen, so the next revision is a new message, which Slack announces.
	Reminded bool      `json:"reminded,omitempty"`
	ClosedAt time.Time `json:"closed_at,omitzero"`
	Messages []message `json:"messages,omitempty"`
}

// message is one Slack message of a record. It is written down before it is posted, by an id that its
// buttons' block ids hold: one without a TS may be in the channel, and a click on it gives its TS.
type message struct {
	ID       string    `json:"id"`
	TS       string    `json:"ts,omitempty"`
	Gen      int       `json:"gen"`      // the look it shows
	Revision int64     `json:"revision"` // the revision it shows
	Asked    int64     `json:"asked"`    // the question's revision in magnum that it shows
	Buttons  bool      `json:"buttons"`  // it shows buttons
	Told     bool      `json:"told"`     // serve knows that it shows that revision
	Gone     bool      `json:"gone,omitempty"`
	PostedAt time.Time `json:"posted_at,omitzero"`
}

type state struct {
	V       int       `json:"v"`
	Records []*record `json:"records"`
}

func loadState(dir string) (*state, error) {
	s := &state{V: stateVersion}
	// The save at the end is a first look at whether the directory can be written.
	b, err := fsx.ReadRegular(filepath.Join(dir, stateFile), maxState)
	if errors.Is(err, fs.ErrNotExist) {
		err = s.save(dir)
		return s, err
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("%s is broken (%w); without it every wait would be posted again: move it away to start anew", stateFile, err)
	}
	if s.V != stateVersion || slices.Contains(s.Records, nil) {
		return nil, fmt.Errorf("%s is of another version", stateFile)
	}
	err = s.save(dir)
	return s, err
}

func (s *state) save(dir string) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(filepath.Join(dir, stateFile), b, 0o600)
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

// wantsPost: it is open, nobody can see it, and it was not posted too often without an answer.
func (r *record) wantsPost() bool {
	return r.Phase == phaseOpen && r.posted() == nil && !r.deleted() && len(r.Messages) < maxPosts
}

func (r *record) wantsEdit() bool {
	return slices.ContainsFunc(r.Messages, func(m message) bool { return m.TS != "" && !m.Gone && m.Gen != r.Gen })
}

// message returns the message with this id, which the record holds.
func (r *record) message(id string) *message {
	i := slices.IndexFunc(r.Messages, func(m message) bool { return m.ID == id })
	return &r.Messages[i]
}

// forget drops a message that Slack never took, unless a click proved it wrong.
func (r *record) forget(id string) {
	r.Messages = slices.DeleteFunc(r.Messages, func(m message) bool { return m.ID == id && m.TS == "" })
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

// find returns the record and the message of a click: the message by its ts, or, when its ts was never
// learned, by the id in the clicked block's id, which then gets its ts.
func (s *state) find(ts, block string) (*record, *message) {
	id, _, _ := strings.Cut(block, ".")
	for _, r := range s.Records {
		for i := range r.Messages {
			m := &r.Messages[i]
			if m.TS == ts {
				return r, m
			}
			if m.TS == "" && id != "" && m.ID == id {
				m.TS = ts
				return r, m
			}
		}
	}
	return nil, nil
}

// take brings the records to what serve listed and says whether anything changed.
func (s *state) take(l buttonwire.List, now time.Time) bool {
	changed := false
	for _, e := range l.Ended {
		for _, r := range s.Records {
			if r.Wait.Key == e.Key && r.Wait.Revision <= e.Revision && r.Phase == phaseOpen { // a click that runs ends by its own result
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
		case r != nil && r.Phase == phaseOpen && !r.Reminded && (r.posted() != nil || len(r.Messages) == 0):
			r.Wait, r.Chose, r.At = w, "", time.Time{}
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

// prune forgets the closed records that are old, and those that never had a message.
func (s *state) prune(now time.Time) bool {
	before, closed := len(s.Records), 0
	for _, r := range s.Records {
		if r.Phase == phaseClosed {
			closed++
		}
	}
	s.Records = slices.DeleteFunc(s.Records, func(r *record) bool {
		if r.Phase != phaseClosed {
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
