package scratch

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MinAge is how old a folder no live session owns must be before a sweep
// removes it (Sweep): one a pane is being made for is younger.
const MinAge = time.Hour

// The phases of one removal (Step.Phase): its begin, its end (ok), its
// failure, and a path refused before anything was removed.
const (
	PhaseBegin   = "begin"
	PhaseOK      = "ok"
	PhaseFail    = "fail"
	PhaseRefused = "refused"
)

// What a removal does (Step.What).
const (
	WhatEmpty  = "empty"  // a live pane's folder emptied, its directories kept (Empty)
	WhatRemove = "remove" // a folder no live session owns removed whole (Remove)
	WhatSweep  = "sweep"  // an orphan folder a sweep removed (Sweep)
	WhatReport = "report" // an agent's folder in a round's report folder (RemoveReportFolder)
)

// Step is one phase of one removal, for the caller's begin/ok/fail events:
// the path and its size before the removal, never its contents.
type Step struct {
	Phase, What, Path string
	Bytes             int64
	Err               error
}

// Steps receives a removal's steps (nil = none).
type Steps func(Step)

func (f Steps) send(st Step) {
	if f != nil {
		f(st)
	}
}

// claudeDepth is how deep Claude Code's tree under CLAUDE_CODE_TMPDIR goes
// in directories a live session holds: claude-<uid>/<cwd slug>/<session>/
// <scratchpad or tasks>. Empty keeps them and removes what is in them.
const claudeDepth = 4

// claudePrefix starts the name of Claude Code's tree in a scratch folder
// (claude-<uid> as under /tmp; "claude" alone counts too).
const claudePrefix = "claude-"

// Empty empties dir, the folder of a live pane whose agent is not at work:
// it removes everything in it except the directories a live process may
// hold, the folder itself and Claude Code's per-session tree
// (claude-<uid>/<cwd slug>/<session>/<scratchpad or tasks>, or claude/...),
// whose files and deeper folders go. A folder that is not there, or holds
// nothing to remove, records no step. A root or a folder that is a symlink is refused
// (a PhaseRefused step, ErrRefused).
func (s *Space) Empty(dir string, steps Steps) error {
	r, id, err := s.open(dir, WhatEmpty, steps)
	if err != nil || r == nil {
		return err
	}
	defer r.Close()
	fi, err := r.Lstat(id)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !fi.IsDir():
		err := fmt.Errorf("%w: %s is not a directory", ErrRefused, dir)
		steps.send(Step{Phase: PhaseRefused, What: WhatEmpty, Path: dir, Err: err})
		return err
	}
	plan, err := emptyPlan(r, id)
	if err != nil || len(plan) == 0 {
		return err
	}
	var bytes int64
	for _, p := range plan {
		bytes += sizeOf(r, p)
	}
	steps.send(Step{Phase: PhaseBegin, What: WhatEmpty, Path: dir, Bytes: bytes})
	var errs []error
	for _, p := range plan {
		if err := r.RemoveAll(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		steps.send(Step{Phase: PhaseFail, What: WhatEmpty, Path: dir, Bytes: bytes, Err: err})
		return err
	}
	steps.send(Step{Phase: PhaseOK, What: WhatEmpty, Path: dir, Bytes: bytes})
	return nil
}

// emptyPlan lists what Empty removes in folder id of r, relative to r.
func emptyPlan(r *os.Root, id string) ([]string, error) {
	var plan []string
	var walk func(p string, depth int) error
	walk = func(p string, depth int) error {
		entries, err := readDir(r, p)
		if err != nil {
			return err
		}
		for _, e := range entries {
			child := filepath.Join(p, e.Name())
			keep := e.IsDir() && depth+1 <= claudeDepth && (depth > 0 || e.Name() == "claude" || strings.HasPrefix(e.Name(), claudePrefix))
			if !keep {
				plan = append(plan, child)
				continue
			}
			if err := walk(child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return plan, walk(id, 0)
}

// readDir lists directory p of r without following a symlink: a DirEntry of
// a symlink is no directory.
func readDir(r *os.Root, p string) ([]fs.DirEntry, error) {
	return fs.ReadDir(r.FS(), filepath.ToSlash(p))
}

// Remove removes dir whole, the folder of a pane whose session magnum
// retired (no live process holds it), and lets it go (Held). A folder that
// is not there records no step; a symlink is removed as a link.
func (s *Space) Remove(dir string, steps Steps) error {
	r, id, err := s.open(dir, WhatRemove, steps)
	if err != nil || r == nil {
		return err
	}
	defer r.Close()
	if _, err := r.Lstat(id); errors.Is(err, fs.ErrNotExist) {
		s.release(dir)
		return nil
	} else if err != nil {
		return err
	}
	if err := removeOne(r, id, dir, WhatRemove, steps); err != nil {
		return err
	}
	s.release(dir)
	return nil
}

// open is the root of dir, a folder of this space's, opened once checked,
// and dir's id; nil without an error when the root is not there (nothing to
// remove). A dir that is no folder of the space's, or a root checkRoot
// refuses, records a PhaseRefused step.
func (s *Space) open(dir, what string, steps Steps) (*os.Root, string, error) {
	root, id, ok := s.Split(dir)
	if !ok {
		err := fmt.Errorf("%w: %s is no folder of %s/%s", ErrRefused, dir, Top, s.Name())
		steps.send(Step{Phase: PhaseRefused, What: what, Path: dir, Err: err})
		return nil, "", err
	}
	r, err := s.openRoot(root)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, "", nil
	case errors.Is(err, ErrRefused):
		steps.send(Step{Phase: PhaseRefused, What: what, Path: dir, Err: err})
		return nil, "", err
	case err != nil:
		return nil, "", err
	}
	return r, id, nil
}

// removeOne removes name of r (path, for the steps), whole, with its begin
// and its end or failure.
func removeOne(r *os.Root, name, path, what string, steps Steps) error {
	bytes := sizeOf(r, name)
	steps.send(Step{Phase: PhaseBegin, What: what, Path: path, Bytes: bytes})
	if err := r.RemoveAll(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		steps.send(Step{Phase: PhaseFail, What: what, Path: path, Bytes: bytes, Err: err})
		return err
	}
	steps.send(Step{Phase: PhaseOK, What: what, Path: path, Bytes: bytes})
	return nil
}

// Sweep removes, in each of roots (the space's: a root checkRoot refuses
// records a PhaseRefused step and is skipped), every entry keep does not
// keep, this process does not hold (Ensure) and that is at least MinAge old
// at now (its own modification time: a symlink's is the link's, removed as
// a link). A root that is not there is skipped.
func (s *Space) Sweep(roots []string, keep func(dir string) bool, now time.Time, steps Steps) error {
	if s == nil {
		return nil
	}
	var errs []error
	for _, root := range roots {
		root = filepath.Clean(root)
		r, err := s.openRoot(root)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case errors.Is(err, ErrRefused):
			steps.send(Step{Phase: PhaseRefused, What: WhatSweep, Path: root, Err: err})
			errs = append(errs, err)
			continue
		case err != nil:
			errs = append(errs, err)
			continue
		}
		errs = append(errs, s.sweepRoot(r, root, keep, now, steps))
		r.Close()
	}
	return errors.Join(errs...)
}

// sweepRoot is Sweep's pass over one opened root.
func (s *Space) sweepRoot(r *os.Root, root string, keep func(string) bool, now time.Time, steps Steps) error {
	entries, err := readDir(r, ".")
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		path := filepath.Join(root, e.Name())
		if (keep != nil && keep(path)) || s.Held(path) {
			continue
		}
		fi, err := r.Lstat(e.Name())
		if err != nil || now.Sub(fi.ModTime()) < MinAge {
			continue
		}
		errs = append(errs, removeOne(r, e.Name(), path, WhatSweep, steps))
	}
	return errors.Join(errs...)
}

// sizeOf is the bytes of the regular files at or under name of r, never
// following a symlink; what cannot be read counts nothing.
func sizeOf(r *os.Root, name string) int64 {
	var total int64
	_ = fs.WalkDir(r.FS(), filepath.ToSlash(name), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // a part that cannot be read counts nothing; the walk goes on
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total
}

// Size is the bytes of the regular files under dir, never following a
// symlink below it (doctor's sizes of the roots and the report folders); 0
// for a dir that is not there.
func Size(dir string) int64 {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return 0
	}
	defer r.Close()
	return sizeOf(r, ".")
}

// Human renders a byte count for an event's message as the screens do
// (tui.HumanBytes, which this leaf cannot import): "0", "812K", "34M",
// "1.3G".
func Human(n int64) string {
	const k = 1024
	switch {
	case n <= 0:
		return "0"
	case n < k*k:
		return fmt.Sprintf("%dK", (n+k-1)/k)
	case n < k*k*k:
		return fmt.Sprintf("%dM", (n+k*k-1)/(k*k))
	}
	return fmt.Sprintf("%.1fG", float64(n)/float64(k*k*k))
}
