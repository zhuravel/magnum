package cli

import (
	"encoding/json"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
)

// statusMemoryHold reads the daemon's memory hold (engine.KVMemoryHold;
// DECISIONS "Lasting memory pressure holds new automatic review rounds"),
// false when none holds or the row does not parse.
func statusMemoryHold(kv statusKV) (engine.MemoryHold, bool) {
	raw, ok := kv.get(engine.KVMemoryHold)
	var h engine.MemoryHold
	if !ok || json.Unmarshal([]byte(raw), &h) != nil || h.Since.IsZero() {
		return engine.MemoryHold{}, false
	}
	return h, true
}

// statusMemoryHoldPause is the hold as a line that needs you: since when it
// holds, the largest process groups and what to do.
func statusMemoryHoldPause(h engine.MemoryHold, now time.Time) statusPause {
	reason := "memory pressure: " + h.Line(now)
	if l := h.LargestText(); l != "" {
		reason += "; " + l
	}
	return statusPause{Scope: "needs you", Reason: reason,
		Fix: "stop what you do not need among the largest process groups (`kill -- -<pgid>`); " +
			"new automatic rounds resume after two normal samples in a row, and `magnum review <ref>` runs one now"}
}
