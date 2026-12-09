package fixwork

// What the factory asks of magnum through magnum's requests table (DECISIONS
// "The fix loop moves into the factory"): the factory writes it through a
// narrow writer of its own and never migrates magnum's registry, so both
// daemons share these payloads here. Magnum's daemon decodes each with
// unknown fields refused, so a field added here is never removed, and an
// older build answers a kind it does not know as unknown: the factory reads
// that answer, and starts nothing on a magnum that cannot follow it.
//
// The factory's requests, by kind: a forced re-review of the head its fixer
// pushed is magnum's review request (engine.ReqReview) with FixRef, and
// LocalRound when a local round ran at that head; the abort of that forced
// round is magnum's abort request (engine.ReqAbort) with the same FixRef in
// its payload (engine.TargetPayload.FixRef), which stops only a round of
// that fix, in flight or paused mid-turn, or takes back its re-review still
// in line, and refuses any other round (an abort without FixRef is the
// operator's, which stops any round on the PR); the PR's attention is
// ReqFixAttention. The end of the round that re-reviewed the fix, or of the
// stop that ended it, is the fix.factory_round event, which names the
// FixRef.

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/textx"
)

// ReqFixAttention raises or lifts a PR's attention for the factory
// (AttentionPayload): silently, with no toast, since the factory alerts
// you itself.
const ReqFixAttention = "fix_attention"

// FixRef is the factory's fix that a forced re-review is for: the PR work
// record (Work, the factory's id of it), its cycle and the head its fixer
// pushed. Magnum keeps it with the round's request and passes it on to the
// round's end, where the factory reads which round reviewed its push; it
// takes the place ForcedAt takes for magnum's own loop.
type FixRef struct {
	Work  int64  `json:"work"`
	Cycle int    `json:"cycle"`
	Head  string `json:"head"`
}

// LocalRound is the factory's local review round of a fix that the forced
// re-review of its push builds on (DECISIONS "Magnum's re-review of a
// factory fix builds on its local round"): Cycle, the round's id in the
// factory's registry (review_cycles.id), by which magnum reads it, never by
// task; SHA, the head it reviewed; and PromptHash, the hash of its judge's
// prompt and the judge prompts' shared blocks as it ran
// (config.Prompt.Hash), which the registry keeps nowhere. Magnum's daemon
// runs the judge alone on that round (the local check) only when the
// registry says it ended clean at SHA, SHA is the pushed head and the head
// magnum checks out, and the prompt hash and the registry's skill hash are
// its own; any other round is the prior round of a full re-review. SkillHash
// and File are kept from the first shape and not read: the registry's
// skill hash is the one compared, and the round's reports are read from
// the round's own folder.
type LocalRound struct {
	Cycle      int64  `json:"cycle,omitempty"`
	SHA        string `json:"sha"`
	PromptHash string `json:"prompt_hash,omitempty"`
	SkillHash  string `json:"skill_hash,omitempty"`
	File       string `json:"file,omitempty"`
}

// AttentionPayload is a ReqFixAttention request on the PR Number of Repo
// ("owner/name"): Raise moves it from reviewed to needs attention with Why
// as its message (the factory's words: never PR text), and Lift (Raise
// false) puts it back to reviewed while its attention is still the one the
// factory raised with Why. Cause is the factory's short word for it
// ("needs_you", "capped", "failed"), which the event names. Magnum takes it
// only for a PR the factory fixes (OwnerFactory). At is when the factory
// asked.
type AttentionPayload struct {
	Repo   string    `json:"repo"`
	Number int       `json:"number"`
	Raise  bool      `json:"raise,omitempty"`
	Cause  string    `json:"cause"`
	Why    string    `json:"why"`
	At     time.Time `json:"at,omitzero"`
}

// AttentionLifted is in magnum's answer to a lift it made of the
// factory's attention ("example/shop#7: the attention is lifted: PR
// reviewed"); a lift whose PR's attention is another one is answered
// "nothing to lift", done as well. The factory's look forgets its raise
// only on these words (fix_open_needs.go).
const AttentionLifted = "the attention is lifted"

// RaiseNeedsReviewed is in magnum's refusal of a raise of the factory's
// attention on a PR whose row is not reviewed ("example/shop#7 is
// claiming: the factory raises the attention of a reviewed PR alone"), or
// that needs you for an attention of magnum's own: the factory asks again
// once magnum's row of the PR reads reviewed (fix_loop.go's tendAttention),
// and only on these words.
const RaiseNeedsReviewed = "the factory raises the attention of a reviewed PR"

// RaiseWaitsReviewed reports whether refused, magnum's words of a raise it
// refused, says the raise needs a reviewed row (RaiseNeedsReviewed).
func RaiseWaitsReviewed(refused string) bool { return strings.Contains(refused, RaiseNeedsReviewed) }

// attentionWhyRunes is how many runes of a ReqFixAttention's Why magnum
// keeps in the PR's message.
const attentionWhyRunes = 500

// AttentionMessage is the message magnum stores as the PR's attention (its
// last_error, which `magnum status` shows and magnum's own `fix --done`
// sends as what you saw) for a ReqFixAttention's why: the why on one line
// (its whitespace collapsed), redacted (execx.Redact), clipped to 500
// runes, and after "fix: " unless it starts so; "" for a why with no words,
// which magnum refuses. Magnum's daemon stores it (a raise) and compares it
// (a lift) in these words, and the factory compares what you saw with them
// (the review of T4a.2, its P2-1).
func AttentionMessage(why string) string {
	msg := textx.Clip(keptLine(why), attentionWhyRunes)
	if msg == "" || strings.HasPrefix(msg, attention.KindFix+": ") {
		return msg
	}
	return attention.KindFix + ": " + msg
}

// AttentionKept reports whether magnum keeps why whole as the PR's message
// (AttentionMessage clips none of it): the factory's look names the calls
// of a loop held for you after its items only as far as magnum keeps them
// (attention.LookRaiseBeside).
func AttentionKept(why string) bool {
	return utf8.RuneCountInString(keptLine(why)) <= attentionWhyRunes
}

// keptLine is why as magnum keeps it before the clip: on one line (its
// whitespace collapsed) and redacted (execx.Redact).
func keptLine(why string) string {
	return strings.TrimSpace(execx.Redact(strings.Join(strings.Fields(why), " ")))
}
