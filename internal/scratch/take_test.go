package scratch

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// phases are the phases of steps, in order.
func phases(steps []Step) []string {
	out := make([]string, 0, len(steps))
	for _, st := range steps {
		out = append(out, st.Phase)
	}
	return out
}

// A session that takes a folder (Ensure, as StartAgent does) while the
// sweep is removing that folder keeps what it writes there: the sweep runs
// off the daemons' loops, beside their session starts. Whichever comes
// first, the folder is the session's once its Ensure returned: an Ensure
// before the removal's last check wins (the sweep keeps the folder and ends
// its begun step as kept), and one after it waits for the removal and makes
// the folder again. Neither order needs a wait of the test's: the first
// Ensure runs from the removal's begin step and ends before the step does,
// the second from the seam after the removal's mark and is seen waiting.
func TestASweepLeavesAFolderASessionTakesDuringItsRemoval(t *testing.T) {
	setup := func(t *testing.T) (*Space, string, time.Time) {
		t.Helper()
		vol, s := tempVolume(t, Review)
		now := time.Now()
		orphan := ensured(t, s, vol, "fixer")
		s.release(orphan) // left by a crash: no owner, not held
		write(t, filepath.Join(orphan, "old"), "x")
		age(t, orphan, now, 3*time.Hour)
		return s, orphan, now
	}
	t.Run("the session first", func(t *testing.T) {
		s, orphan, now := setup(t)
		var steps []Step
		record := func(st Step) {
			steps = append(steps, st)
			if st.Phase != PhaseBegin || st.Path != orphan {
				return
			}
			// A fresh session of the same role and checkout starts now.
			if err := s.Ensure(orphan); err != nil {
				t.Error(err)
				return
			}
			write(t, filepath.Join(orphan, "new-pane"), "y")
		}
		if err := s.Sweep([]string{filepath.Dir(orphan)}, nil, now, record); err != nil {
			t.Fatal(err)
		}
		if !exists(filepath.Join(orphan, "new-pane")) || !exists(filepath.Join(orphan, "old")) {
			t.Fatalf("the sweep removed %s after a session took it: new-pane there %v, old there %v", orphan,
				exists(filepath.Join(orphan, "new-pane")), exists(filepath.Join(orphan, "old")))
		}
		if got := phases(steps); !slices.Equal(got, []string{PhaseBegin, PhaseKept}) || !errors.Is(steps[1].Err, errTaken) {
			t.Fatalf("steps %v (%+v), want the begin and one end, kept because a session took the folder", got, steps)
		}
		if !s.Held(orphan) {
			t.Fatal("the session's folder is not held after its Ensure")
		}
	})
	t.Run("the removal first", func(t *testing.T) {
		s, orphan, now := setup(t)
		waiting, ensured := make(chan struct{}), make(chan error, 1)
		s.waiting = func(dir string) {
			if dir == orphan {
				close(waiting)
			}
		}
		s.marked = func(dir string) {
			if dir != orphan {
				return
			}
			go func() { // a fresh session of the same role and checkout starts now
				err := s.Ensure(orphan)
				if err == nil {
					err = os.WriteFile(filepath.Join(orphan, "new-pane"), []byte("y"), 0o600)
				}
				ensured <- err
			}()
			select {
			case <-waiting:
			case err := <-ensured:
				ensured <- err
				t.Error("the session's Ensure did not wait for the removal under way")
			}
		}
		var steps []Step
		if err := s.Sweep([]string{filepath.Dir(orphan)}, nil, now, func(st Step) { steps = append(steps, st) }); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-ensured:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the session's Ensure did not end once the removal ended")
		}
		if !exists(filepath.Join(orphan, "new-pane")) || exists(filepath.Join(orphan, "old")) {
			t.Fatalf("new-pane there %v, old there %v: want the old folder removed and the session's made again",
				exists(filepath.Join(orphan, "new-pane")), exists(filepath.Join(orphan, "old")))
		}
		if got := phases(steps); !slices.Equal(got, []string{PhaseBegin, PhaseOK}) {
			t.Fatalf("steps %v, want the removal's begin and its end", got)
		}
		if !s.Held(orphan) {
			t.Fatal("the session's folder is not held after its Ensure")
		}
	})
}

// Two removals of one folder can meet: the sweep at a daemon's start takes
// an old folder no owner keeps while a retire of a lost session that owned
// it removes it (Remove). While one removal marks the folder, the other
// removes nothing and ends its begun step as kept ("another removal of the
// folder runs"): a second mark would replace the first, and an Ensure that
// waits on the first would wake while the second removal runs and make the
// folder that removal then removes. The second removal runs from the
// first's seam after its mark, so no wait of the test's orders them.
func TestASecondRemovalOfAFolderEndsAsKeptWhileTheFirstRuns(t *testing.T) {
	type removal func(s *Space, dir string, now time.Time, steps Steps) error
	sweep := func(s *Space, dir string, now time.Time, steps Steps) error {
		return s.Sweep([]string{filepath.Dir(dir)}, nil, now, steps)
	}
	retire := func(s *Space, dir string, _ time.Time, steps Steps) error { return s.Remove(dir, s.Gen(dir), steps) }
	for _, tc := range []struct {
		name                  string
		first, second         removal
		firstWhat, secondWhat string
	}{
		{"a retire during the sweep's removal", sweep, retire, WhatSweep, WhatRemove},
		{"the sweep during a retire's removal", retire, sweep, WhatRemove, WhatSweep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vol, s := tempVolume(t, Review)
			now := time.Now()
			orphan := ensured(t, s, vol, "fixer")
			s.release(orphan) // its session lost in a crash: not held
			write(t, filepath.Join(orphan, "old"), "x")
			age(t, orphan, now, 3*time.Hour)
			var second []Step
			secondRan := false
			s.marked = func(dir string) {
				if dir != orphan || secondRan {
					return
				}
				secondRan = true
				if err := tc.second(s, orphan, now, func(st Step) { second = append(second, st) }); err != nil {
					t.Error(err)
				}
				if !exists(filepath.Join(orphan, "old")) {
					t.Errorf("the %s removed %s while the %s's removal marked it", tc.secondWhat, orphan, tc.firstWhat)
				}
			}
			var first []Step
			if err := tc.first(s, orphan, now, func(st Step) { first = append(first, st) }); err != nil {
				t.Fatal(err)
			}
			if !secondRan {
				t.Fatalf("the %s's removal never marked %s", tc.firstWhat, orphan)
			}
			if got := phases(second); !slices.Equal(got, []string{PhaseBegin, PhaseKept}) || second[1].What != tc.secondWhat ||
				!errors.Is(second[1].Err, errRemoving) {
				t.Fatalf("the %s's steps %v (%+v), want its begin and its end as kept: another removal of the folder runs",
					tc.secondWhat, got, second)
			}
			if got := phases(first); !slices.Equal(got, []string{PhaseBegin, PhaseOK}) || first[1].What != tc.firstWhat ||
				exists(orphan) {
				t.Fatalf("the %s's steps %v, folder there %v; want the first removal done", tc.firstWhat, got, exists(orphan))
			}
		})
	}
}

// The wait is per folder: while a removal of one folder runs, an Ensure of
// another folder of the space never waits for it.
func TestAnEnsureOfAnotherFolderNeverWaitsForARemoval(t *testing.T) {
	vol, s := tempVolume(t, Review)
	now := time.Now()
	orphan := ensured(t, s, vol, "fixer")
	s.release(orphan)
	age(t, orphan, now, 3*time.Hour)
	other, err := s.Dir(filepath.Join(vol, "slot"), "claude-review")
	if err != nil {
		t.Fatal(err)
	}
	s.marked = func(dir string) {
		if dir != orphan {
			return
		}
		done := make(chan error, 1)
		go func() { done <- s.Ensure(other) }()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("an Ensure of another folder waited for the removal of " + orphan)
		}
	}
	if err := s.Sweep([]string{filepath.Dir(orphan)}, nil, now, nil); err != nil {
		t.Fatal(err)
	}
	if !exists(other) || exists(orphan) {
		t.Fatalf("the other folder there %v, the orphan there %v; want only the other", exists(other), exists(orphan))
	}
}

// A retire's or a round end's removal decides from a read of the folders'
// owners (TidyScratch, dropScratch): a fresh session of the role in the same
// checkout that takes the folder after that read (its Ensure moves the
// folder's generation) keeps it, with what it wrote, still held, and the
// removal's begun step ends as kept. With the generation unmoved, the
// removal goes on.
func TestARemovalKeepsAFolderASessionTookSinceItsOwnersWereRead(t *testing.T) {
	for what, remove := range map[string]func(s *Space, dir string, gen uint64, steps Steps) error{
		WhatRemove: (*Space).Remove,
		WhatEmpty:  (*Space).Empty,
	} {
		t.Run(what, func(t *testing.T) {
			vol, s := tempVolume(t, Review)
			dir := ensured(t, s, vol, "claude-review")
			write(t, filepath.Join(dir, "own-head", "a.js"), "x")
			gen := s.Gen(dir) // the caller reads the generation, then the owners
			if err := s.Ensure(dir); err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(dir, "new-pane"), "y")
			var steps []Step
			if err := remove(s, dir, gen, func(st Step) { steps = append(steps, st) }); err != nil {
				t.Fatal(err)
			}
			if !exists(filepath.Join(dir, "new-pane")) || !exists(filepath.Join(dir, "own-head", "a.js")) || !s.Held(dir) {
				t.Fatalf("the %s took a folder a session took since its owners were read (new-pane there %v, held %v)", what,
					exists(filepath.Join(dir, "new-pane")), s.Held(dir))
			}
			if got := phases(steps); !slices.Equal(got, []string{PhaseBegin, PhaseKept}) || steps[1].What != what {
				t.Fatalf("steps %v (%+v), want the %s's begin and its end as kept", got, steps, what)
			}
			steps = nil
			if err := remove(s, dir, s.Gen(dir), func(st Step) { steps = append(steps, st) }); err != nil {
				t.Fatal(err)
			}
			if got := phases(steps); !slices.Equal(got, []string{PhaseBegin, PhaseOK}) || exists(filepath.Join(dir, "new-pane")) {
				t.Fatalf("with its generation unmoved: steps %v, new-pane there %v; want the %s done", got,
					exists(filepath.Join(dir, "new-pane")), what)
			}
		})
	}
}

// An Ensure during a retire's removal of its folder waits for the removal
// and makes the folder again, held: the retire's letting go of the folder
// comes before the Ensure takes it.
func TestAnEnsureDuringARetiresRemovalMakesTheFolderAgainHeld(t *testing.T) {
	vol, s := tempVolume(t, Review)
	dir := ensured(t, s, vol, "claude-review")
	write(t, filepath.Join(dir, "own-head", "a.js"), "x")
	waiting, ensured := make(chan struct{}), make(chan error, 1)
	s.waiting = func(string) { close(waiting) }
	s.marked = func(string) {
		go func() { ensured <- s.Ensure(dir) }()
		select {
		case <-waiting:
		case err := <-ensured:
			ensured <- err
			t.Error("the Ensure did not wait for the removal under way")
		}
	}
	if err := s.Remove(dir, s.Gen(dir), nil); err != nil {
		t.Fatal(err)
	}
	if err := <-ensured; err != nil {
		t.Fatal(err)
	}
	if !exists(dir) || exists(filepath.Join(dir, "own-head")) || !s.Held(dir) {
		t.Fatalf("folder there %v, old content there %v, held %v; want it made again, empty and held", exists(dir),
			exists(filepath.Join(dir, "own-head")), s.Held(dir))
	}
}
