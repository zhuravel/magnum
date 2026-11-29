// Package stacklink is the factory's stacks as the files and the registry
// rows that keep them, and the one walk of the links they hold (DECISIONS
// "magnum's rounds go by the factory's stack links at once"): stack.json
// in a stacked task's folder (Stack), held.json in each task's folder (Held:
// the links to the tasks it was stacked with, never removed), the stack
// requests the factory took and its stack records (History), and Walk, Refs
// and Linked over a Source. The factory reads them from its own registry,
// the review side (internal/factoryread) from the same registry opened read
// only: both walk with this code, so what keeps Codex off a stacked task's
// work in the factory and what flags its PR in magnum's rounds never drift.
// It is a leaf on the standard library, so the review side reads it without
// the factory's engine, which imports magnum's.
package stacklink

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"time"
)

// The files of a stack in a task's folder: the stack itself, in the
// stacked task's (B's), and the links each task holds to the tasks it was
// stacked with.
const (
	StackFile = "stack.json"
	HeldFile  = "held.json"
)

// The factory registry's rows that keep the stacks: the requests of kind
// RequestKind (a Request each), and the stack records, effects of kind
// EffectKind keyed by LinkKey.
const (
	RequestKind = "stack"
	EffectKind  = "stack_link"
)

// Request is a stack request: stack task TaskID on task On, or, with Off,
// undo TaskID's stack. Surface is where you asked, for the record.
type Request struct {
	TaskID  int64
	On      int64 `json:",omitempty"`
	Off     bool  `json:",omitempty"`
	Surface string
}

// Stack is stack.json: the task stacked on task On (Key its key as
// stacked, Branch its branch), its base now (Base: On's settled head, a
// commit), the settled head its branch holds (Merged, "" before one), when
// it was stacked and when its base last moved, its end once On merged
// (Ended: the stack no longer sets the base), and its newest base check
// (Gap). Every base it named is linked in held.json as it is named, so
// stack.json keeps the base it sets now alone.
type Stack struct {
	On      int64     `json:"on"`
	Key     string    `json:"key"`
	Branch  string    `json:"branch"`
	Base    string    `json:"base"`
	Merged  string    `json:"merged,omitempty"`
	Stacked time.Time `json:"stacked"`
	Moved   time.Time `json:"moved,omitzero"`
	Ended   *StackEnd `json:"ended,omitempty"`
	Gap     *StackGap `json:"gap,omitempty"`
}

// StackEnd is the end of a stack once its lower task merged: when, the
// base an unpublished task merges then, and for a published one who
// retargeted its PR (Retarget: "github", or "factory as <login>"), what
// its merge of the base became (Merge: the queued loop's answer, or why
// none), when it was last tried, and whether nothing is left of it (Done);
// after GitHub's own retarget, the step that takes the stack line out of
// its body (Line: what it did, "" before; LineTries its failures in a row,
// LineNext its next try after them).
type StackEnd struct {
	At        time.Time `json:"at"`
	Retarget  string    `json:"retarget,omitempty"`
	Merge     string    `json:"merge,omitempty"`
	Tried     time.Time `json:"tried,omitzero"`
	Done      bool      `json:"done,omitempty"`
	Line      string    `json:"line,omitempty"`
	LineTries int       `json:"line_tries,omitempty"`
	LineNext  time.Time `json:"line_next,omitzero"`
}

// Settled reports whether a published task's stack end left nothing to do:
// its merge of the base done, and after GitHub's own retarget the stack
// line's step too.
func (end *StackEnd) Settled() bool {
	return end != nil && end.Done && (end.Retarget != "github" || end.Line != "")
}

// StackGap is stack.json's base check: B's head (Head) and A's settled
// head (Base) it read, the newest commit of the repository's base B's
// branch holds that A's settled head lacks (Lacks, "" for none), when, and
// for a published A the answer of the queue of its merge of the base
// (Asked, "" before one).
type StackGap struct {
	Head  string    `json:"head"`
	Base  string    `json:"base"`
	Lacks string    `json:"lacks,omitempty"`
	At    time.Time `json:"at"`
	Asked string    `json:"asked,omitempty"`
}

// BaseName is the stack's base in words: "PR-1's head abc1234abc12".
func (rec Stack) BaseName() string { return rec.Key + "'s head " + rec.Base[:min(len(rec.Base), 12)] }

// LacksNow reports whether the stack's base check still says what the
// stacked task's settled base lacks: read at its base, with a commit A's
// head lacks, its stack not ended.
func (rec Stack) LacksNow() (string, bool) {
	if rec.Gap == nil || rec.Gap.Lacks == "" || rec.Gap.Base != rec.Base || rec.Ended != nil {
		return "", false
	}
	return rec.Gap.Lacks, true
}

// ReadStack reads stack.json in dir; ok is false when there is none or it
// does not parse.
func ReadStack(dir string) (Stack, bool) {
	var rec Stack
	b, err := readIn(dir, StackFile)
	return rec, err == nil && json.Unmarshal(b, &rec) == nil && rec.On > 0
}

// readIn reads file name inside dir (an os.Root of it: a link out of the
// task's folder is no file of the task's); a dir that does not exist holds
// no file (fs.ErrNotExist).
func readIn(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(name)
}

// Held is a link to a head of a task the branch was stacked with: its id
// and key, the head ("" when it is unknown: a link read back from the
// stack requests, or a task with no head yet), whether the branch's tip
// was seen holding it (Sure; both kinds mark the task all the same),
// whether the task was stacked on this one (Above; else this one was
// stacked on it), and when it was written.
type Held struct {
	On    int64     `json:"on"`
	Key   string    `json:"key"`
	Head  string    `json:"head"`
	Sure  bool      `json:"sure"`
	Above bool      `json:"above,omitempty"`
	At    time.Time `json:"at"`
}

// ReadHeld reads held.json in dir: none (no error) when there is none; an
// error when it cannot be read or does not parse, which no caller turns
// into an empty list a write would then put in its place.
func ReadHeld(dir string) ([]Held, error) {
	b, err := readIn(dir, HeldFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var held []Held
	if err := json.Unmarshal(b, &held); err != nil {
		return nil, fmt.Errorf("%s does not parse: %w", HeldFile, err)
	}
	return held, nil
}

// LinkKey is the key of the stack record of task b stacked on task a.
func LinkKey(b, a int64) string { return fmt.Sprintf("stack-link:%d:%d", b, a) }

// LinkPair is the pair a stack record's key names: b stacked on a.
func LinkPair(key string) (b, a int64, ok bool) {
	n, err := fmt.Sscanf(key, "stack-link:%d:%d", &b, &a)
	return b, a, err == nil && n == 2 && b > 0 && a > 0
}

// History is every task each task was ever stacked with, by task, as
// links of unknown head, both ways (B's link to A, and A's to B, Above):
// the source a held.json that is gone or cannot be read falls back on.
type History map[int64][]Held

// NewHistory is the History of the stack requests the factory took
// (requests: the payloads of the done requests of kind RequestKind, oldest
// first; an unstack, or one that does not parse, names no pair) and of its
// stack records (keys: the keys of the effects of kind EffectKind, in any
// state, which name the pair even when its request ended failed after the
// stack took).
func NewHistory(requests [][]byte, keys []string) History {
	hist := History{}
	add := func(b, a int64) {
		for _, x := range []struct {
			id int64
			h  Held
		}{{b, Held{On: a}}, {a, Held{On: b, Above: true}}} {
			if !slices.Contains(hist[x.id], x.h) {
				hist[x.id] = append(hist[x.id], x.h)
			}
		}
	}
	for _, payload := range requests {
		var p Request
		if json.Unmarshal(payload, &p) != nil || p.Off || p.On <= 0 || p.TaskID <= 0 {
			continue
		}
		add(p.TaskID, p.On)
	}
	for _, key := range keys {
		if b, a, ok := LinkPair(key); ok {
			add(b, a)
		}
	}
	return hist
}

// Links are task id's links: its held.json in dir, and, for each link the
// history names and held.json does not (it is gone, it lacks that stack,
// or it cannot be read), a link of unknown head read back from it (lost,
// among links too); err is why held.json cannot be read.
func Links(dir string, id int64, hist History) (links, lost []Held, err error) {
	links, err = ReadHeld(dir)
	for _, l := range hist[id] {
		if !slices.ContainsFunc(links, func(h Held) bool { return h.On == l.On && h.Above == l.Above }) {
			lost = append(lost, l)
		}
	}
	return append(links, lost...), lost, err
}

// Key names a task as the factory's screen and waits do: its Jira key,
// else "task <id>".
func Key(id int64, jiraKey string) string {
	if jiraKey != "" {
		return jiraKey
	}
	return "task " + strconv.FormatInt(id, 10)
}
