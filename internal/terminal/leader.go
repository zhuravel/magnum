package terminal

import "context"

// LeaderKeyer is a Backend that presses keys in a pane only while a given
// process leads the pane's foreground, as it looks on the pane's machine
// right before the keys (optional): herdr-core's adapter, whose Process is
// the core's sample of the foreground, taken about twice a second, so it
// can still name a program that has just ended. KeysToLeader presses keys
// as Keys does when leader (a pid over 0) leads the pane's foreground now;
// otherwise it presses nothing and fails with ErrNotReady. A key outside
// what the backend presses is refused before any look (ErrInvalidInput). A
// change within the few milliseconds between its look and the keys stays
// possible. magnum's early park and quit press their keys this way, for
// the process they proved runs the session's own conversation.
type LeaderKeyer interface {
	KeysToLeader(ctx context.Context, pane string, leader int, keys ...Key) error
}
