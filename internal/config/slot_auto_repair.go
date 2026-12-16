package config

import (
	"fmt"
	"time"
)

// DefaultSlotAutoRepairEvery is [daemon] slot_auto_repair_every's default:
// the daemon repairs the same broken pool slot by itself at most once in
// this long (engine slot_auto_repair.go). A repair takes minutes; a cause
// that a repair cannot clear is then tried four times a day, not at every
// tick.
const DefaultSlotAutoRepairEvery = 6 * time.Hour

// validateSlotAutoRepair checks [daemon] slot_auto_repair_every: 0 (off) or
// positive.
func (d Daemon) validateSlotAutoRepair() []error {
	if v := d.SlotAutoRepairEvery.Duration; v < 0 {
		return []error{fmt.Errorf("daemon.slot_auto_repair_every must be 0 (off) or positive, got %s", shortDuration(v))}
	}
	return nil
}
