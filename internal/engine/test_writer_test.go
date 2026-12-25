package engine

import (
	"fmt"
	"slices"
	"testing"
)

// loggedTB is a test that records its log's lines.
type loggedTB struct {
	testing.TB
	lines []string
}

func (l *loggedTB) Helper()         {}
func (l *loggedTB) Log(args ...any) { l.lines = append(l.lines, fmt.Sprint(args...)) }

// Work that outlives a test's cleanup fails that test alone: once the
// cleanup gave up on it, its log lines are dropped, since a line logged
// after the test ended would panic and end the whole test binary. Another
// test's lines are still logged.
func TestAWriterDropsTheLinesOfATestWhoseCleanupGaveUp(t *testing.T) {
	t.Parallel()
	leaked, other := &loggedTB{TB: t}, &loggedTB{TB: t}
	write := func(l *loggedTB, line string) {
		t.Helper()
		if n, err := (testWriter{l}).Write([]byte(line + "\n")); err != nil || n != len(line)+1 {
			t.Fatalf("Write(%q) = %d, %v; want the line taken", line, n, err)
		}
	}
	write(leaked, "while the test runs")
	dropTestLogs(leaked)
	t.Cleanup(func() {
		droppedLogs.Lock()
		delete(droppedLogs.tests, leaked)
		droppedLogs.Unlock()
	})
	write(leaked, "after the cleanup gave up")
	write(other, "another test")
	if !slices.Equal(leaked.lines, []string{"while the test runs"}) || !slices.Equal(other.lines, []string{"another test"}) {
		t.Fatalf("logged %q and %q, want the late line alone dropped", leaked.lines, other.lines)
	}
}
