package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// doctorCodexProofWindow is how far back doctorCodexProof counts the
	// delivery records, as `magnum status` does for its deliveries line.
	doctorCodexProofWindow = 24 * time.Hour
	// doctorCodexProofMin is how many of the window's Codex texts must have
	// settled, none of them proven, before doctorCodexProof warns: a few
	// texts whose runs ended at once say nothing of the reader.
	doctorCodexProofMin = 5
)

// doctorCodexProof warns when the rollouts no longer prove what magnum
// types into Codex panes: of the texts of the last 24 hours that only a
// rollout proves (store.CountTranscriptDeliveries: a prompt, a
// continuation or a note to a Codex session, off herdr, whose ack settles
// its records), five or more settled and none by its rollout. It names the
// Codex version the daemon read (engine.KVKindVersion).
//
// From 2026-12-07 on that was every such text: Codex 0.175 to 0.180 records
// a typed turn as an item magnum did not read (agents' rolloutMessageOf
// reads it now), 2,098 of 2,111 records ended abandoned, each session's
// next text waited agents.DeliveryWait and was refused, and nothing said so
// for 17 days. The reader knows the shapes Codex has written so far; the
// check is for the next one.
//
// One record proven is a PASS with the counts, fewer than
// doctorCodexProofMin settled and none proven a SKIP, and with no such
// record of the window (herdr runs the panes, or no Codex role worked)
// there is no check. The factory's Codex texts, in its own agents store,
// are not counted: the same reader proves them.
func doctorCodexProof(ctx context.Context, d doctorDeps) []doctorCheck {
	if d.Store == nil {
		return nil
	}
	const name = "codex proof"
	c, err := d.Store.CountTranscriptDeliveries(ctx, time.Now().Add(-doctorCodexProofWindow), agents.KindCodex)
	if err != nil {
		return []doctorCheck{doctorWarned(name, "the records of the texts typed into Codex panes cannot be read: "+err.Error(), "")}
	}
	settled, proven := deliveriesTotal(c)-c.Pending, c.Proven[store.ProofTranscript]
	const where = "magnum typed into Codex panes in the last 24 hours"
	switch {
	case settled == 0:
		return nil
	case proven > 0:
		return []doctorCheck{doctorOK(name, fmt.Sprintf("the rollouts proved %d of the %s %s", proven, plural(settled, "text"), where))}
	case settled < doctorCodexProofMin:
		return []doctorCheck{doctorSkipped(name, fmt.Sprintf("%s %s settled, none proven by its rollout: too few to judge by (%d or more)",
			plural(settled, "text"), where, doctorCodexProofMin))}
	}
	return []doctorCheck{doctorWarned(name,
		fmt.Sprintf("none of the %s %s was proven by its rollout (%s): magnum may not read the record this Codex writes of a typed turn, "+
			"so each text to a Codex pane stays unproven, and the session's next text waits %s and is then refused as busy",
			plural(settled, "text"), where, doctorCodexVersion(ctx, d.Store), textx.DurationWords(agents.DeliveryWait)),
		"look at the `type` of the lines a rollout of today holds (under the Codex home's sessions folder) for the record of a typed turn, "+
			"and teach magnum's reader that shape (internal/agents: rolloutMessageOf); `magnum status` counts the records on its deliveries line")}
}

// doctorCodexVersion is the Codex CLI's version as the daemon last read it
// (engine.KVKindVersion: "codex-cli 0.180.0"), or that none is recorded.
func doctorCodexVersion(ctx context.Context, st *store.Store) string {
	raw, ok, err := st.GetKV(ctx, engine.KVKindVersion(agents.KindCodex))
	var v engine.KindVersion
	if err != nil || !ok || json.Unmarshal([]byte(raw), &v) != nil || v.Version == "" {
		return "Codex's version not recorded"
	}
	return v.Version
}
