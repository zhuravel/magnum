package engine

// The calls a `magnum fix --decide` planned against (DECISIONS "A call you
// decided stays a call until the fixer's turn reads it"; the factory's
// fix_decided.go). The decide posts your replies, then starts the loop,
// whose read hands the fixer each reply as your decision while the fixer's
// call is still among fixerCalls. A start that did not go at once (a round
// took the PR as the reply went out, a drain that began, the GitHub floor:
// a refusal that says to run `magnum fix` again, or the held fix) read the
// calls later, after a look may have dropped the look's call (its read
// found the thread answered by your reply), and your reply reached the
// fixer as no decision. So the decide records, before its replies go out,
// the calls it planned against (fixerCalls) as the PR's record of when the
// fixer made them (kvPRFixCalls, which startFix writes too, and which a
// handover to the factory imports as its loop's calls), and as its own
// record (kvPRFixDecided), which fixerCalls reads beside the others, each
// of which wins, until a fix run is handed them in its external file
// (writeExternal).

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/zhuravel/magnum/internal/store"
)

// kvPRFixDecided holds the calls a `magnum fix --decide` on the PR planned
// against (JSON: the id of each thread's first comment, then when the fixer
// made the call), from before its replies went out until a fix run is
// handed them (writeExternal).
func kvPRFixDecided(prID int64) string { return fmt.Sprintf("pr.%d.fix_decided", prID) }

// decidedCalls are the calls of PR prID's decide record (kvPRFixDecided);
// none when there is none or it does not read.
func (e *Engine) decidedCalls(ctx context.Context, prID int64) map[int64]time.Time {
	raw, ok := e.getKV(ctx, kvPRFixDecided(prID))
	if !ok {
		return nil
	}
	var byID map[string]time.Time
	if json.Unmarshal([]byte(raw), &byID) != nil {
		return nil
	}
	calls := make(map[int64]time.Time, len(byID))
	for id, at := range byID {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			calls[n] = at
		}
	}
	return calls
}

// recordDecided records the calls a `magnum fix --decide` on pr planned
// against (fixerCalls, an earlier decide's record among them) before its
// replies go out: as the PR's record of when the fixer made them
// (setFixCallTimes) and as the decide's own (kvPRFixDecided). A record
// that cannot be written refuses the decide, with nothing posted.
func (e *Engine) recordDecided(ctx context.Context, pr store.PR) error {
	calls := e.fixerCalls(ctx, pr)
	if len(calls) == 0 {
		return nil
	}
	e.setFixCallTimes(ctx, pr.ID, calls)
	byID := make(map[string]time.Time, len(calls))
	for id, at := range calls {
		byID[strconv.FormatInt(id, 10)] = at.UTC()
	}
	b, err := json.Marshal(byID)
	if err != nil {
		return err
	}
	return e.st.SetKV(ctx, kvPRFixDecided(pr.ID), string(b))
}
