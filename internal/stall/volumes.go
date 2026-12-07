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
		at = table(mounts)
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

// table is mounts by each one's folder: by its spelling, and by its folded
// case.
func table(mounts []Mount) map[string]Mount {
	at := make(map[string]Mount, 2*len(mounts))
	for _, m := range mounts {
		m.Dir = filepath.Clean(m.Dir)
		at[m.Dir] = m
		if k := foldKey(m.Dir); at[k].Dir == "" {
			at[k] = m
		}
	}
	return at
}

// Mounted reports whether volume, a mount point as Volumes names it, is
// mounted now: the mount table lists it, in any case. Nothing is looked at.
// Without a table to read (none, or a system without the grants) every
// volume counts as mounted, since nothing tells them apart.
func (d Detector) Mounted(volume string) bool {
	mounts, err := d.Mounts()
	if err != nil {
		return true
	}
	_, ok := mountAt(table(mounts), filepath.Clean(volume))
	return ok
}

// appBundle is what macOS's settings call a program in an app bundle: the
// bundle's name (".../Rex Server.app/Contents/MacOS/rex" is "Rex Server").
const appBundle = ".app/Contents/MacOS/"

// Program is the program macOS names in its Privacy & Security settings
// for the binary bin (a pane server's, which runs it): the app bundle bin
// is in, its links on the boot volume followed (hc links into Herdr
// Core.app; Rex's CLI is in Rex Server.app), else the binary's own name. A
// link onto another volume is never followed, nor is any link without a
// mount table to tell the boot volume by (none to read, or Linux's).
func (d Detector) Program(bin string) string {
	p := filepath.Clean(bin)
	if filepath.IsAbs(p) {
		if mounts, err := d.Mounts(); err == nil {
			at := table(mounts)
			for range maxLinks {
				next, done, _ := d.walk(p, at)
				if done {
					break
				}
				p = next
			}
		}
	}
	if i := strings.Index(p, appBundle); i >= 0 {
		return filepath.Base(p[:i])
	}
	return filepath.Base(p)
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
		if m, ok := mountAt(at, here); ok && !m.Boot {
			return "", true, m.Dir // never looked at: it is the volume, as the table spells it
		}
		fi, err := d.Lstat(here)
		if err != nil {
			return "", true, spelled(byPath(p), at)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			to, err := d.Readlink(here)
			if err != nil {
				return "", true, spelled(byPath(p), at)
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

// spelled is the volume v as the mount table spells it when it is mounted
// (v in another case), else v.
func spelled(v string, at map[string]Mount) string {
	if m, ok := mountAt(at, v); ok && v != "" {
		return m.Dir
	}
	return v
}

// mountAt is the mount at the folder dir: by its spelling, else in any
// case, since a Mac's volumes ignore case (/volumes/work is /Volumes/Work).
func mountAt(at map[string]Mount, dir string) (Mount, bool) {
	if m, ok := at[dir]; ok {
		return m, true
	}
	m, ok := at[foldKey(dir)]
	return m, ok
}

// foldKey is the key of a mount point in any case: a NUL never ends a path
// on a Mac, so it never meets a spelling.
func foldKey(dir string) string { return "\x00" + strings.ToLower(dir) }

// byPath is the volume p names by its path alone: /Volumes/<name> for a
// path under it (in any case), "" for any other.
func byPath(p string) string {
	if len(p) <= len(volumesDir) || !strings.EqualFold(p[:len(volumesDir)+1], volumesDir+"/") {
		return ""
	}
	rest := p[len(volumesDir)+1:]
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
