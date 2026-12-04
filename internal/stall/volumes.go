package stall

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// ErrUnsupported is the mount table's answer on a system without macOS's
// grants of access to removable volumes: no volume is named there.
var ErrUnsupported = errors.New("stall: no removable volume grants on this system")

// maxLinks bounds the links one path's walk follows.
const maxLinks = 40

// volumesDir is where macOS mounts the volumes other than the boot volume.
const volumesDir = "/Volumes"

// Mount is a mounted file system as the kernel lists it: where it is
// mounted, and whether it is the boot volume (its root, or a volume of the
// boot volume's group under /System/Volumes).
type Mount struct {
	Dir  string
	Boot bool
}

// Detector names the volumes other than the boot volume that paths are on.
// It reads the kernel's mount table (Mounts) and walks each path from the
// root, following the links it finds on the boot volume (Lstat, Readlink);
// it stops at the first folder another volume is mounted on, so it never
// looks at anything on that volume. A folder under /Volumes that nothing is
// mounted on and that is missing is a volume that is not mounted now (the
// drive is unplugged): it is named all the same. With no mount table, a
// path under /Volumes names its volume by the path alone.
type Detector struct {
	Mounts   func() ([]Mount, error)
	Lstat    func(path string) (fs.FileInfo, error)
	Readlink func(path string) (string, error)
}

// System is the Detector of this machine: the kernel's mount table
// (getfsstat without waiting for any file system, on macOS; ErrUnsupported
// elsewhere), os.Lstat and os.Readlink.
func System() Detector {
	return Detector{Mounts: systemMounts, Lstat: os.Lstat, Readlink: os.Readlink}
}

// Volumes are the mount points of the volumes other than the boot volume
// that paths are on, sorted, each once; a path that is empty or relative is
// none. A path may hold a placeholder such as {n}: only its folders before
// the volume's matter.
func (d Detector) Volumes(paths []string) []string {
	mounts, err := d.Mounts()
	if errors.Is(err, ErrUnsupported) {
		return nil
	}
	var at map[string]Mount
	if err == nil {
		at = make(map[string]Mount, len(mounts))
		for _, m := range mounts {
			at[filepath.Clean(m.Dir)] = m
		}
	}
	var out []string
	for _, p := range paths {
		if p == "" || !filepath.IsAbs(p) {
			continue
		}
		v := byPath(filepath.Clean(p))
		if at != nil {
			v = d.volumeOf(filepath.Clean(p), at)
		}
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out
}

// volumeOf walks p from the root: a folder another volume is mounted on
// ends the walk with that volume, a link on the boot volume starts it again
// from the link's target, and a folder that is missing ends it with the
// volume p names under /Volumes ("" for none). A path whose every folder is
// on the boot volume is none.
func (d Detector) volumeOf(p string, at map[string]Mount) string {
	for range maxLinks {
		next, done, v := d.walk(p, at)
		if done {
			return v
		}
		p = next
	}
	return ""
}

// walk is one pass of volumeOf over p: done with the volume found (""
// for none), or the path to walk again after a link.
func (d Detector) walk(p string, at map[string]Mount) (next string, done bool, volume string) {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	cur := "/"
	for i, part := range parts {
		if part == "" {
			continue
		}
		here := filepath.Join(cur, part)
		if m, ok := at[here]; ok && !m.Boot {
			return "", true, here // never looked at: it is the volume
		}
		fi, err := d.Lstat(here)
		if err != nil {
			return "", true, byPath(p)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			to, err := d.Readlink(here)
			if err != nil {
				return "", true, byPath(p)
			}
			if !filepath.IsAbs(to) {
				to = filepath.Join(cur, to)
			}
			return filepath.Join(append([]string{to}, parts[i+1:]...)...), false, ""
		}
		cur = here
	}
	return "", true, ""
}

// byPath is the volume p names by its path alone: /Volumes/<name> for a
// path under it, "" for any other.
func byPath(p string) string {
	rest, ok := strings.CutPrefix(p, volumesDir+"/")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	if name == "" || name == "." || name == ".." {
		return ""
	}
	return filepath.Join(volumesDir, name)
}

// bootDir reports whether a mount point is the boot volume's: its root, or
// a volume of its group (Data, VM, Preboot, …) under /System/Volumes.
func bootDir(dir string) bool {
	return dir == "/" || strings.HasPrefix(dir, "/System/Volumes/")
}
