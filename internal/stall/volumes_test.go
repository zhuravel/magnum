package stall

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeFS is a boot volume's links and folders as the detector reads them:
// links maps a path to its target, dirs lists the folders there; any other
// path is missing. With caseless, a path names them in any case, as on a
// Mac's boot volume (APFS ignores case by default). A look at a path under
// forbidden fails the test: the detector must never touch the volume it
// names.
type fakeFS struct {
	t         *testing.T
	links     map[string]string
	dirs      []string
	caseless  bool
	forbidden []string
	looked    []string
}

// same reports whether a and b name one path on f.
func (f *fakeFS) same(a, b string) bool { return a == b || f.caseless && strings.EqualFold(a, b) }

func (f *fakeFS) touch(path string) {
	f.t.Helper()
	f.looked = append(f.looked, path)
	for _, v := range f.forbidden { // in any case: a Mac's volumes ignore it
		if p, low := strings.ToLower(path), strings.ToLower(v); p == low || strings.HasPrefix(p, low+"/") {
			f.t.Fatalf("looked at %s, on the volume %s", path, v)
		}
	}
}

func (f *fakeFS) lstat(path string) (fs.FileInfo, error) {
	f.touch(path)
	for from := range f.links {
		if f.same(from, path) {
			return fakeInfo{mode: fs.ModeSymlink}, nil
		}
	}
	if path == "/" || slices.ContainsFunc(f.dirs, func(d string) bool { return f.same(d, path) }) {
		return fakeInfo{mode: fs.ModeDir}, nil
	}
	return nil, fs.ErrNotExist
}

func (f *fakeFS) readlink(path string) (string, error) {
	f.touch(path)
	if to, ok := f.links[path]; ok {
		return to, nil
	}
	return "", fs.ErrInvalid
}

type fakeInfo struct{ mode fs.FileMode }

func (i fakeInfo) Name() string       { return "x" }
func (i fakeInfo) Size() int64        { return 0 }
func (i fakeInfo) Mode() fs.FileMode  { return i.mode }
func (i fakeInfo) ModTime() time.Time { return time.Time{} }
func (i fakeInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fakeInfo) Sys() any           { return nil }

// macMounts is a Mac's mount table with an external drive at /Volumes/Work.
func macMounts() ([]Mount, error) {
	return []Mount{
		{Dir: "/", Boot: true},
		{Dir: "/dev"},
		{Dir: "/System/Volumes/VM", Boot: true},
		{Dir: "/System/Volumes/Data", Boot: true},
		{Dir: "/Volumes/Work"},
	}, nil
}

func detector(f *fakeFS, mounts func() ([]Mount, error)) Detector {
	return Detector{Mounts: mounts, Lstat: f.lstat, Readlink: f.readlink}
}

func TestAPathOnAnotherVolumeIsNamedWithoutTouchingIt(t *testing.T) {
	f := &fakeFS{t: t, dirs: []string{"/Volumes"}, forbidden: []string{"/Volumes/Work"}}
	got := detector(f, macMounts).Volumes([]string{"/Volumes/Work/review/talkable.review1", "/Volumes/Work/factory/shop1"})
	if !slices.Equal(got, []string{"/Volumes/Work"}) {
		t.Fatalf("volumes = %v, want [/Volumes/Work]", got)
	}
}

// A path that spells the mount point in another case (a Mac's volumes
// ignore case) is on that volume all the same, named as the mount table
// spells it, and its mount point is never looked at: the walk finds
// /volumes on the boot volume, then knows /volumes/work for the mount.
func TestAPathInAnotherCaseIsNamedWithoutTouchingTheVolume(t *testing.T) {
	f := &fakeFS{t: t, dirs: []string{"/Volumes"}, caseless: true, forbidden: []string{"/Volumes/Work"}}
	got := detector(f, macMounts).Volumes([]string{"/volumes/work/review/talkable.review1"})
	if !slices.Equal(got, []string{"/Volumes/Work"}) {
		t.Fatalf("volumes = %v, want [/Volumes/Work]", got)
	}
}

func TestALinkOnTheBootVolumeIsFollowedToTheVolume(t *testing.T) {
	f := &fakeFS{t: t, dirs: []string{"/Users", "/Users/alice", "/Volumes"},
		links: map[string]string{"/Users/alice/slots": "/Volumes/Work/slots"}, forbidden: []string{"/Volumes/Work"}}
	got := detector(f, macMounts).Volumes([]string{"/Users/alice/slots/review1"})
	if !slices.Equal(got, []string{"/Volumes/Work"}) {
		t.Fatalf("volumes = %v, want [/Volumes/Work]", got)
	}
	rel := &fakeFS{t: t, dirs: []string{"/Users", "/Users/alice", "/Volumes"},
		links: map[string]string{"/Users/alice/slots": "../../Volumes/Work/slots"}, forbidden: []string{"/Volumes/Work"}}
	if got := detector(rel, macMounts).Volumes([]string{"/Users/alice/slots/review1"}); !slices.Equal(got, []string{"/Volumes/Work"}) {
		t.Fatalf("volumes through a relative link = %v, want [/Volumes/Work]", got)
	}
}

func TestPathsOnTheBootVolumeNameNone(t *testing.T) {
	f := &fakeFS{t: t, dirs: []string{"/Users", "/Users/alice", "/Users/alice/Projects", "/Volumes"},
		links: map[string]string{"/Volumes/Macintosh HD": "/"}}
	got := detector(f, macMounts).Volumes([]string{"/Users/alice/Projects/talkable.review{n}", "/Volumes/Macintosh HD/Users/alice/Projects/shop1", ""})
	if len(got) != 0 {
		t.Fatalf("volumes = %v, want none: every path is on the boot volume", got)
	}
}

func TestAVolumeThatIsNotMountedIsNamedByItsPath(t *testing.T) {
	f := &fakeFS{t: t, dirs: []string{"/Volumes"}}
	mounts := func() ([]Mount, error) { return []Mount{{Dir: "/", Boot: true}}, nil }
	if got := detector(f, mounts).Volumes([]string{"/Volumes/Work/review1"}); !slices.Equal(got, []string{"/Volumes/Work"}) {
		t.Fatalf("volumes = %v, want [/Volumes/Work]: an unplugged drive is where the slots live once it is back", got)
	}
}

func TestAnUnreadableMountTableFallsBackToTheVolumesFolder(t *testing.T) {
	f := &fakeFS{t: t}
	mounts := func() ([]Mount, error) { return nil, errors.New("getfsstat: no") }
	got := detector(f, mounts).Volumes([]string{"/Volumes/Work/review1", "/Users/alice/Projects/shop1", "/Volumes/T7/x"})
	if !slices.Equal(got, []string{"/Volumes/T7", "/Volumes/Work"}) {
		t.Fatalf("volumes = %v, want [/Volumes/T7 /Volumes/Work]", got)
	}
	if len(f.looked) != 0 {
		t.Fatalf("looked at %v with no mount table: the fallback reads the paths alone", f.looked)
	}
}

func TestASystemWithoutRemovableVolumeGrantsNamesNone(t *testing.T) {
	f := &fakeFS{t: t}
	mounts := func() ([]Mount, error) { return nil, ErrUnsupported }
	if got := detector(f, mounts).Volumes([]string{"/Volumes/Work/review1"}); len(got) != 0 {
		t.Fatalf("volumes = %v, want none where macOS's grants do not exist", got)
	}
}

func TestALinkLoopEndsTheWalk(t *testing.T) {
	f := &fakeFS{t: t, dirs: []string{"/a"}, links: map[string]string{"/a/x": "/a/y", "/a/y": "/a/x"}}
	if got := detector(f, macMounts).Volumes([]string{"/a/x/slot"}); len(got) != 0 {
		t.Fatalf("volumes = %v, want none for a link loop", got)
	}
}
