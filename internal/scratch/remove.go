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
// failure, its end with the folder kept (a removal of a folder of the space's
// that began and then found it taken: an Ensure since its owners were read,
// or another removal of it; Err says which), and a path refused before
// anything was removed. Every begin has one end: ok, fail or kept.
const (
	PhaseBegin   = "begin"
	PhaseOK      = "ok"
	PhaseFail    = "fail"
	PhaseKept    = "kept"
	PhaseRefused = "refused"
)

// What a removal does (Step.What).
const (
	WhatEmpty  = "empty"  // a live pane's folder emptied, its directories kept (Empty)
	WhatRemove = "remove" // a folder no live session owns removed whole (Remove)
	WhatSweep  = "sweep"  // an orphan folder a sweep removed (Sweep)
	WhatReport = "report" // an agent's folder in a round's report folder (RemoveReportFolder)
)

// Step is one phase of one removal, for the caller's begin/ok/fail/kept
// events: the path and its size before the removal, never its contents; Err
// is the failure, the refusal, or why the folder was kept.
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
// whose files and deeper folders go. gen is dir's generation (Gen) from
// before the caller read the owners that made it decide: once begun, a
// folder an Ensure took since, or that another removal marks, is kept (a
// PhaseKept step), and an Ensure of dir during the emptying waits for it to
// end. A folder that is not there, or holds nothing to remove, records no
// step. A root or a folder that is a symlink is refused (a PhaseRefused
// step, ErrRefused).
func (s *Space) Empty(dir string, gen uint64, steps Steps) error {
	r, id, err := s.open(dir, WhatEmpty, steps)
	if err != nil || r == nil {
		return err
	}
	defer r.Close()
	dir = filepath.Clean(dir)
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
	end, ok := s.begin(WhatEmpty, dir)
	if !ok {
		return ErrHeld
	}
	defer end()
	var bytes int64
	for _, p := range plan {
		bytes += sizeOf(r, p)
	}
	steps.send(Step{Phase: PhaseBegin, What: WhatEmpty, Path: dir, Bytes: bytes})
	done, why := s.claim(dir, s.unmoved(dir, gen))
	if done == nil {
		steps.send(Step{Phase: PhaseKept, What: WhatEmpty, Path: dir, Bytes: bytes, Err: why})
		return nil
	}
	if s.marked != nil {
		s.marked(dir)
	}
	var errs []error
	for _, p := range plan {
		if err := r.RemoveAll(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	done(false)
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
// retired (no live process holds it), and lets it go (Held). gen is dir's
// generation (Gen) from before the caller read the owners that made it
// decide: once begun, a folder an Ensure took since (a fresh session of the
// role in the same checkout), or that another removal marks, is kept and
// still held (a PhaseKept step), and an Ensure of dir during the removal
// waits for it to end and then makes dir again. A folder that is not there
// records no step and is let go unless an Ensure took it since; a symlink
// is removed as a link.
func (s *Space) Remove(dir string, gen uint64, steps Steps) error {
	r, id, err := s.open(dir, WhatRemove, steps)
	if err != nil || r == nil {
		return err
	}
	defer r.Close()
	dir = filepath.Clean(dir)
	if _, err := r.Lstat(id); errors.Is(err, fs.ErrNotExist) {
		s.releaseAt(dir, gen)
		return nil
	} else if err != nil {
		return err
	}
	return s.removeWhole(r, id, dir, WhatRemove, steps, s.unmoved(dir, gen), true)
}

// removeWhole is one removal of name of r, dir (a folder of the space's or
// another entry of a root), whole: the daemon's Work first (ErrHeld when it
// holds the removal back), its size and its begin, then its last check and
// its mark (claim, with stays the caller's guard), and either its end as
// kept, or the removal outside mu, the mark cleared (release: dir let go,
// once removed) and its end or failure; the Work's end comes last.
func (s *Space) removeWhole(r *os.Root, name, dir, what string, steps Steps, stays func() error, release bool) error {
	end, ok := s.begin(what, dir)
	if !ok {
		return ErrHeld
	}
	defer end()
	bytes := sizeOf(r, name)
	steps.send(Step{Phase: PhaseBegin, What: what, Path: dir, Bytes: bytes})
	done, why := s.claim(dir, stays)
	if done == nil {
		steps.send(Step{Phase: PhaseKept, What: what, Path: dir, Bytes: bytes, Err: why})
		return nil
	}
	if s.marked != nil {
		s.marked(dir)
	}
	err := r.RemoveAll(name)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	done(release && err == nil)
	if err != nil {
		steps.send(Step{Phase: PhaseFail, What: what, Path: dir, Bytes: bytes, Err: err})
		return err
	}
	steps.send(Step{Phase: PhaseOK, What: what, Path: dir, Bytes: bytes})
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
// and its end or failure, as work w counts it (ErrHeld when w holds it
// back): a report folder's agent's folder, which no Ensure takes.
func removeOne(r *os.Root, name, path, what string, w Work, steps Steps) error {
	end, ok := beginWork(w, what, path)
	if !ok {
		return ErrHeld
	}
	defer end()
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
// a link). Its last check, once the removal began, is made with the folder
// marked (claim): one an Ensure took since the first check is kept (a
// PhaseKept step), and an Ensure during the removal waits for it. A removal
// the daemon's Work holds back (a drain) ends the sweep there: it begins no
// removal more and returns ErrHeld among its errors. A root that is not
// there is skipped.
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
		err = s.sweepRoot(r, root, keep, now, steps)
		r.Close()
		errs = append(errs, err)
		if errors.Is(err, ErrHeld) {
			break
		}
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
		err = s.removeWhole(r, e.Name(), path, WhatSweep, steps, s.notHeld(path), false)
		errs = append(errs, err)
		if errors.Is(err, ErrHeld) {
			break
		}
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
