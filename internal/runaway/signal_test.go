package runaway

import (
	"errors"
	"syscall"
	"testing"
)

// Every hard refusal of the function that signals, on its own: whatever the
// proof decided, none of these gets a signal.
func TestTheSignalerRefusesWhatMustNeverBeSignalled(t *testing.T) {
	const group = 7000
	for name, tc := range map[string]struct {
		pgid int
		set  func(*signaler)
	}{
		"group 0, the daemon's own":     {0, nil},
		"group 1, every process":        {1, nil},
		"group -1":                      {-1, nil},
		"group -7000":                   {-group, nil},
		"the daemon's pid":              {testSelf, nil},
		"the parent's pid":              {testParent, nil},
		"the daemon's group":            {group, func(s *signaler) { s.pgidOf = pgids(testSelf, group) }},
		"the parent's group":            {group, func(s *signaler) { s.pgidOf = pgids(testParent, group) }},
		"pid 1's group":                 {group, func(s *signaler) { s.pgidOf = pgids(1, group) }},
		"the daemon's group unreadable": {group, func(s *signaler) { s.pgidOf = func(int) (int, error) { return 0, syscall.ESRCH } }},
		"the parent's group unreadable": {group, func(s *signaler) {
			s.pgidOf = func(pid int) (int, error) {
				if pid == testParent {
					return 0, syscall.EPERM
				}
				return pid, nil
			}
		}},
		"a member of another user": {group, func(s *signaler) { s.members = member(Proc{PID: 7001, PGID: group, UID: 0}) }},
		"the daemon is a member":   {group, func(s *signaler) { s.members = member(Proc{PID: testSelf, PGID: group, UID: testUID}) }},
		"the parent is a member":   {group, func(s *signaler) { s.members = member(Proc{PID: testParent, PGID: group, UID: testUID}) }},
		"pid 1 is a member":        {group, func(s *signaler) { s.members = member(Proc{PID: 1, PGID: group, UID: testUID}) }},
		"members unreadable": {group, func(s *signaler) {
			s.members = func(int) ([]Proc, error) { return nil, errDenied }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := testSignaler(t, func(pid int, sig syscall.Signal) error {
				t.Errorf("%s went to %d", signalName(sig), pid)
				return nil
			})
			if tc.set != nil {
				tc.set(&s)
			}
			for _, sig := range []syscall.Signal{syscall.SIGSTOP, syscall.SIGKILL} {
				if err := s.group(tc.pgid, sig); !errors.Is(err, ErrRefused) {
					t.Errorf("%s: %v, want a refusal", signalName(sig), err)
				}
			}
		})
	}
}

// A thaw keeps the refusals by group, and needs no read of the members: a
// frozen group must not stay frozen because a read fails.
func TestAThawNeedsNoReadOfTheMembers(t *testing.T) {
	var got []int
	s := testSignaler(t, func(pid int, _ syscall.Signal) error { got = append(got, pid); return nil })
	s.members = func(int) ([]Proc, error) { return nil, errDenied }
	if err := s.group(7000, syscall.SIGCONT); err != nil || len(got) != 1 || got[0] != -7000 {
		t.Fatalf("CONT: %v, sent to %v; want -7000", err, got)
	}
	for _, pgid := range []int{-1, 0, 1, testSelf, testParent} {
		if err := s.group(pgid, syscall.SIGCONT); !errors.Is(err, ErrRefused) || len(got) != 1 {
			t.Fatalf("CONT to group %d: %v, want a refusal", pgid, err)
		}
	}
}

func testSignaler(t *testing.T, kill func(int, syscall.Signal) error) signaler {
	t.Helper()
	w := newWorld(t)
	return signaler{kill: kill, pgidOf: w.pgidOf, members: member(Proc{PID: 7001, PGID: 7000, UID: testUID}), self: testSelf,
		parent: func() int { return testParent }, uid: testUID}
}

func pgids(pid, pgid int) func(int) (int, error) {
	return func(p int) (int, error) {
		if p == pid {
			return pgid, nil
		}
		return p, nil
	}
}

func member(p Proc) func(int) ([]Proc, error) {
	return func(int) ([]Proc, error) { return []Proc{p}, nil }
}
