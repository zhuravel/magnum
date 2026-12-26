package callguard

import (
	"encoding/json"
	"maps"
)

// HookTimeout is how long Claude waits for a guard's answer (the hook's
// timeout, in seconds), long enough for a slow disk: a check that does not
// answer within it refuses the tool call (the hook's onFailure "block",
// Claude Code 2.1.295 or later).
const HookTimeout = 30

// Hook is one command hook of a guard's settings: the event, the tools it
// matches ("" for an event without tools) and its shell line. Soft: one that
// only tells magnum something, whose failure blocks nothing.
type Hook struct {
	Event, Matcher, Command string
	Soft                    bool
}

// Settings is a Claude settings file (--settings) that holds hooks, each of
// which, but a Soft one, blocks when it fails or times out, and besides them the keys of
// more.
func Settings(more map[string]any, hooks ...Hook) ([]byte, error) {
	type hook struct {
		Type      string `json:"type"`
		Command   string `json:"command"`
		Timeout   int    `json:"timeout"`
		OnFailure string `json:"onFailure,omitempty"`
	}
	type matcher struct {
		Matcher string `json:"matcher,omitempty"`
		Hooks   []hook `json:"hooks"`
	}
	events := map[string][]matcher{}
	for _, h := range hooks {
		k := hook{Type: "command", Command: h.Command, Timeout: HookTimeout, OnFailure: "block"}
		if h.Soft {
			k.OnFailure = ""
		}
		events[h.Event] = append(events[h.Event], matcher{Matcher: h.Matcher, Hooks: []hook{k}})
	}
	settings := map[string]any{"hooks": events}
	maps.Copy(settings, more)
	b, err := json.MarshalIndent(settings, "", "  ")
	return append(b, '\n'), err
}
