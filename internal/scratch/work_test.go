package scratch

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// worklog records a Work's calls and a removal's steps in one order:
// "work <what>", "<phase>", "end".
type worklog struct {
	calls []string
	hold  func(what, path string) bool // nil: hold none back
}

func (l *worklog) work(what, path string) (func(), bool) {
	l.calls = append(l.calls, "work "+what)
	if l.hold != nil && l.hold(what, path) {
		return nil, false
	}
	return func() { l.calls = append(l.calls, "end") }, true
}

func (l *worklog) steps(st Step) { l.calls = append(l.calls, st.Phase) }

// Each removal is the daemon's work from before its size is read to after
// its last step: the sweep's, a retire's, a round end's emptying and a
// report folder's alike, kept or done.
func TestEachRemovalIsTheDaemonsWorkFromItsBeginToItsEnd(t *testing.T) {
	vol, s := tempVolume(t, Review)
	now := time.Now()
	var l worklog
	s.SetWork(l.work)
	orphan := ensured(t, s, vol, "orphan")
	s.release(orphan)
	write(t, filepath.Join(orphan, "f"), "x")
	age(t, orphan, now, 3*time.Hour)
	if err := s.Sweep([]string{filepath.Dir(orphan)}, nil, now, l.steps); err != nil {
		t.Fatal(err)
	}
	live := ensured(t, s, vol, "live")
	write(t, filepath.Join(live, "own-build", "a.js"), "x")
	if err := s.Empty(live, s.Gen(live), l.steps); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(live, s.Gen(live), l.steps); err != nil {
		t.Fatal(err)
	}
	report := t.TempDir()
	sparse(t, filepath.Join(report, "own-head", "big.bin"), ReportFloor+1)
	folders, _, err := AgentFolders(report, nil)
	if err != nil || len(folders) != 1 {
		t.Fatalf("folders %v, %v", folders, err)
	}
	if err := RemoveReportFolder(report, folders[0], l.work, l.steps); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"work " + WhatSweep, PhaseBegin, PhaseOK, "end",
		"work " + WhatEmpty, PhaseBegin, PhaseOK, "end",
		"work " + WhatRemove, PhaseBegin, PhaseOK, "end",
		"work " + WhatReport, PhaseBegin, PhaseOK, "end",
	}
	if !slices.Equal(l.calls, want) {
		t.Fatalf("calls %v, want %v", l.calls, want)
	}
	l.calls = nil
	gen := s.Gen(live)
	if err := s.Ensure(live); err != nil { // a session takes the folder after the owners were read
		t.Fatal(err)
	}
	write(t, filepath.Join(live, "x"), "x")
	if err := s.Remove(live, gen, l.steps); err != nil {
		t.Fatal(err)
	}
	if want := []string{"work " + WhatRemove, PhaseBegin, PhaseKept, "end"}; !slices.Equal(l.calls, want) {
		t.Fatalf("a kept removal's calls %v, want %v", l.calls, want)
	}
}

// A removal the daemon's Work holds back (a drain) begins nothing: the sweep
// ends there with ErrHeld, its other folders and roots left for its next
// pass, and a report folder's agent's folder stays.
func TestARemovalTheDaemonHoldsBackBeginsNothing(t *testing.T) {
	vol, s := tempVolume(t, Review)
	now := time.Now()
	var orphans []string
	for _, role := range []string{"a", "b", "c"} {
		d := ensured(t, s, vol, role)
		s.release(d)
		write(t, filepath.Join(d, "f"), "x")
		age(t, d, now, 3*time.Hour)
		orphans = append(orphans, d)
	}
	l := worklog{}
	held := false
	l.hold = func(string, string) bool { return held }
	s.SetWork(l.work)
	var removed []string
	steps := func(st Step) {
		l.steps(st)
		if st.Phase == PhaseOK {
			removed = append(removed, st.Path)
			held = true // a drain begins during the first removal
		}
	}
	err := s.Sweep([]string{filepath.Dir(orphans[0])}, nil, now, steps)
	if !errors.Is(err, ErrHeld) {
		t.Fatalf("the sweep: %v, want ErrHeld", err)
	}
	if len(removed) != 1 {
		t.Fatalf("removed %v, want only the removal under way when the drain began", removed)
	}
	left := 0
	for _, d := range orphans {
		if exists(d) {
			left++
		}
	}
	if left != 2 {
		t.Fatalf("%d of the orphans left, want 2", left)
	}
	if want := []string{"work " + WhatSweep, PhaseBegin, PhaseOK, "end", "work " + WhatSweep}; !slices.Equal(l.calls, want) {
		t.Fatalf("calls %v, want the first removal and one held back, no step of it", l.calls)
	}
	report := t.TempDir()
	sparse(t, filepath.Join(report, "own-head", "big.bin"), ReportFloor+1)
	folders, _, _ := AgentFolders(report, nil)
	if err := RemoveReportFolder(report, folders[0], l.work, l.steps); !errors.Is(err, ErrHeld) {
		t.Fatalf("a report folder's removal: %v, want ErrHeld", err)
	}
	if _, err := os.Stat(filepath.Join(report, "own-head", "big.bin")); err != nil {
		t.Fatalf("a held back removal removed the report folder's agent's folder: %v", err)
	}
}
