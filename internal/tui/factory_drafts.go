package tui

// The question card's answers not sent yet outlive the screen
// (FactoryOptions.Drafts): after each message that changed them the screen
// saves its batches, and a new screen opens with what was saved, which
// rebind then binds to the questions it reads, as it binds a batch whose
// card changed revision.

import (
	"encoding/json"
	"time"

	tea "charm.land/bubbletea/v2"
)

// FactoryDraft is a task's answers not sent yet, as the factory screen
// keeps them across its restarts: for the questions of revision Rev, by the
// question's text, each answer (the option picked, -1 for typed words, and
// what it sends) and each needless flag (its reason's key).
type FactoryDraft struct {
	Rev      int                           `json:"rev"`
	Answers  map[string]FactoryDraftAnswer `json:"answers,omitempty"`
	Needless map[string]string             `json:"needless,omitempty"`
}

// FactoryDraftAnswer is one answer of a FactoryDraft, and when it was given.
type FactoryDraftAnswer struct {
	Option int       `json:"option"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
}

// FactoryDrafts keeps the factory screen's answers not sent yet, by task:
// Load gives what the last screen saved (none on a first run), Save
// replaces it all (an empty map: nothing waits to be sent).
type FactoryDrafts interface {
	Load() (map[int64]FactoryDraft, error)
	Save(map[int64]FactoryDraft) error
}

// loadDrafts takes the batches the last screen saved (opts.Drafts); a load
// that fails starts with none.
func (m *factoryModel) loadDrafts() {
	if m.opts.Drafts == nil {
		return
	}
	saved, err := m.opts.Drafts.Load()
	if err != nil {
		return
	}
	for id, d := range saved {
		b := &factoryBatch{rev: d.Rev, answers: map[string]factoryAnswer{}, needless: map[string]string{}}
		for q, a := range d.Answers {
			b.answers[q] = factoryAnswer{option: a.Option, text: a.Text, at: a.At}
		}
		for q, why := range d.Needless {
			b.needless[q] = why
		}
		m.batches[id] = b
	}
	m.draftsSaved = draftsJSON(m.drafts(false))
}

// drafts are the batches as FactoryDrafts keeps them, without an empty one;
// live keeps only the tasks whose question card the factory shows now (a
// batch of questions answered elsewhere is dropped).
func (m factoryModel) drafts(live bool) map[int64]FactoryDraft {
	out := map[int64]FactoryDraft{}
	for id, b := range m.batches {
		if len(b.answers) == 0 && len(b.needless) == 0 || live && m.data.Cards[id].Question == nil {
			continue
		}
		d := FactoryDraft{Rev: b.rev}
		if len(b.answers) > 0 {
			d.Answers = map[string]FactoryDraftAnswer{}
			for q, a := range b.answers {
				d.Answers[q] = FactoryDraftAnswer{Option: a.option, Text: a.text, At: a.at}
			}
		}
		if len(b.needless) > 0 {
			d.Needless = map[string]string{}
			for q, why := range b.needless {
				d.Needless[q] = why
			}
		}
		out[id] = d
	}
	return out
}

// draftsJSON is d as JSON, the fingerprint saveDrafts compares (maps encode
// in key order).
func draftsJSON(d map[int64]FactoryDraft) string {
	b, err := json.Marshal(d)
	if err != nil {
		return ""
	}
	return string(b)
}

// saveDrafts saves the batches (opts.Drafts) when they changed since the
// last save or load, once the factory was read (before, which cards stand
// is unknown); a save that fails is said in the footer, and the next change
// tries again.
func (m *factoryModel) saveDrafts() tea.Cmd {
	if m.opts.Drafts == nil || !m.haveData {
		return nil
	}
	d := m.drafts(true)
	now := draftsJSON(d)
	if now == m.draftsSaved {
		return nil
	}
	m.draftsSaved = now
	if err := m.opts.Drafts.Save(d); err != nil {
		return m.note("your answers not sent yet are not kept for the next screen: " + errLine(err))
	}
	return nil
}
