package config

import (
	"fmt"
	"time"
)

// DefaultRoundOverdueAfter is [daemon] round_overdue_after's default: a
// PR's round due this long, outside quiet_hours, and not started raises the
// round alarm (engine round_overdue.go).
const DefaultRoundOverdueAfter = 2 * time.Hour

// roundOverdueAfterMin is the shortest round_overdue_after: a shorter
// bound would alarm on the minutes a busy agent or a slot's setup take.
const roundOverdueAfterMin = 30 * time.Minute

// validateRoundOverdue checks [daemon] round_overdue_after: 0 (off) or at
// least roundOverdueAfterMin.
func (d Daemon) validateRoundOverdue() []error {
	if v := d.RoundOverdueAfter.Duration; v != 0 && v < roundOverdueAfterMin {
		return []error{fmt.Errorf("daemon.round_overdue_after must be 0 (off) or at least %s, got %s",
			shortDuration(roundOverdueAfterMin), shortDuration(v))}
	}
	return nil
}
