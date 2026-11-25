package fixwork

import (
	"encoding/json"
	"time"
)

// CodexMark is the factory's own mark on a PR's fix work (DECISIONS "The
// factory never runs Codex on a PR magnum flagged"): an agent of the PR's
// work whose provider refused it (Kind: "codex" for a Codex cybersecurity
// warning; the refused Role and Run, the Head it worked on, the refusal's
// line in Detail, and when, At), kept in the PR work's row
// (pr_work.codex_mark) until magnum's Codex flag of the PR is read back, so
// no loop, restart or tick runs that kind on the PR meanwhile. Request is
// the id of the factory's request to magnum to flag the PR (the engine's
// codex-flag request; 0 while none was enqueued, which the factory sends
// again), and Refused magnum's answer when it did not flag the PR (said
// once; the mark stays, and the work needs you).
type CodexMark struct {
	Kind    string    `json:"kind"`
	Role    string    `json:"role,omitempty"`
	Run     string    `json:"run,omitempty"`
	Head    string    `json:"head,omitempty"`
	Detail  string    `json:"detail,omitempty"`
	At      time.Time `json:"at"`
	Request int64     `json:"request,omitempty"`
	Refused string    `json:"refused,omitempty"`
}

// ParseCodexMark reads a pr_work.codex_mark value: "" is no mark (nil); a
// value that does not parse is a mark of Codex still, as a Codex flag
// record that cannot be read is a flag: the account's rule fails closed.
func ParseCodexMark(raw string) *CodexMark {
	if raw == "" {
		return nil
	}
	var m CodexMark
	if json.Unmarshal([]byte(raw), &m) != nil {
		return &CodexMark{Kind: "codex", Detail: "the factory's mark could not be read, so it counts"}
	}
	if m.Kind == "" {
		m.Kind = "codex"
	}
	return &m
}
