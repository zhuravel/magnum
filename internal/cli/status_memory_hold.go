package cli

import (
	"encoding/json"
	"strings"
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
// holds, what holds the memory (the swap, the top processes, the Docker
// stacks magnum's agents left up, the largest process groups) and what to
// do.
func statusMemoryHoldPause(h engine.MemoryHold, now time.Time) statusPause {
	parts := []string{h.Line(now)}
	for _, p := range []string{h.Why(), h.StacksText(), h.LargestText()} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	fix := "stop what you do not need among the largest process groups (`kill -- -<pgid>`)"
	if len(h.Stacks) > 0 {
		fix += " and end a Docker stack you do not need (`docker compose -p <project> down -v`)"
	}
	return statusPause{Scope: "needs you", Reason: "memory pressure: " + strings.Join(parts, "; "),
		Fix: fix + "; new automatic rounds resume after two normal samples in a row, and `magnum review <ref>` runs one now"}
}
