package waits

import "time"

// Check is one check at a PR's head as the merge judge reads it: its name
// (a check run's or a status's context), its state (passed, failed,
// pending or skipped, as magnum's registry keeps them) and when it ended,
// else started.
type Check struct {
	Name, State string
	At          time.Time
}

// The states of a Check that the merge counts.
const (
	CheckPassed  = "passed"
	CheckSkipped = "skipped"
)

// OwedChecks are the checks of required that have not passed among checks
// (the head's), in required's order: absent, failed or still running. A
// skipped check passes, as GitHub counts a skipped required job. Where a
// name has several runs, the latest (At) decides.
func OwedChecks(required []string, checks []Check) []string {
	var owed []string
	for _, name := range required {
		c, ok := latestCheck(name, checks)
		if !ok || c.State != CheckPassed && c.State != CheckSkipped {
			owed = append(owed, name)
		}
	}
	return owed
}

// latestCheck is the latest run of the check name among checks.
func latestCheck(name string, checks []Check) (Check, bool) {
	var best Check
	found := false
	for _, c := range checks {
		if c.Name == name && (!found || c.At.After(best.At)) {
			best, found = c, true
		}
	}
	return best, found
}
