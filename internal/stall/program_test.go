package stall

import (
	"errors"
	"testing"
)

// The program macOS asks to allow for a pane server's binary is its app
// bundle's, its links on the boot volume followed: hc links into Herdr
// Core.app, Rex's CLI is in Rex Server.app (bridge T1, F1). A binary in no
// bundle is its own name. A link onto another volume is never followed,
// and with no mount table, or none to read (Linux), nothing is looked at.
func TestTheProgramOfABinaryIsItsAppBundle(t *testing.T) {
	const share = "/Users/alice/.local/share/herdr-core/active"
	const core = share + "/Herdr Core.app/Contents/MacOS/herdr-core"
	const rex = "/Users/alice/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex"
	f := &fakeFS{t: t, dirs: []string{"/Users", "/Users/alice", "/Users/alice/.local", "/Users/alice/.local/bin", "/Volumes",
		"/Users/alice/.local/share", "/Users/alice/.local/share/herdr-core", share, share + "/Herdr Core.app",
		share + "/Herdr Core.app/Contents", share + "/Herdr Core.app/Contents/MacOS", core, "/usr", "/usr/local", "/usr/local/bin"},
		links:     map[string]string{"/Users/alice/.local/bin/hc": core, "/usr/local/bin/tool": "/Volumes/Work/bin/tool"},
		forbidden: []string{"/Volumes/Work"}}
	d := detector(f, macMounts)
	for _, c := range []struct{ bin, want string }{
		{"/Users/alice/.local/bin/hc", "Herdr Core"},
		{rex, "Rex Server"},
		{"/usr/local/bin/rex", "rex"},
		{"/usr/local/bin/tool", "tool"},
		{"/Volumes/Work/apps/Rex Server.app/Contents/MacOS/rex", "Rex Server"},
		{"hc", "hc"},
	} {
		if got := d.Program(c.bin); got != c.want {
			t.Errorf("Program(%q) = %q, want %q", c.bin, got, c.want)
		}
	}
	for _, mounts := range []func() ([]Mount, error){
		func() ([]Mount, error) { return nil, errors.New("getfsstat: no") },
		func() ([]Mount, error) { return nil, ErrUnsupported },
	} {
		none := &fakeFS{t: t}
		if got := detector(none, mounts).Program("/Users/alice/.local/bin/hc"); got != "hc" || len(none.looked) != 0 {
			t.Errorf("Program with no mount table = %q, looked at %v; want hc and nothing looked at", got, none.looked)
		}
	}
}

// The grant's words name the program and where macOS keeps the toggle.
func TestTheGrantWordsNameTheProgramAndTheSetting(t *testing.T) {
	want := "allow Rex Server under System Settings > Privacy & Security > Files and Folders > Removable Volumes"
	if got := Grant("Rex Server"); got != want {
		t.Fatalf("Grant = %q, want %q", got, want)
	}
}

// A volume is mounted when the mount table lists it, in any case; one it
// does not list (a drive unplugged) is not. Nothing is looked at, and with
// no table to read every volume counts as mounted: nothing tells them apart.
func TestAVolumeIsMountedWhenTheMountTableListsIt(t *testing.T) {
	f := &fakeFS{t: t, forbidden: []string{"/Volumes/Work", "/Volumes/Gone"}}
	d := detector(f, macMounts)
	for _, c := range []struct {
		volume string
		want   bool
	}{{"/Volumes/Work", true}, {"/volumes/work", true}, {"/Volumes/Work/", true}, {"/Volumes/Gone", false}, {"/", true}} {
		if got := d.Mounted(c.volume); got != c.want {
			t.Errorf("Mounted(%q) = %v, want %v", c.volume, got, c.want)
		}
	}
	if len(f.looked) != 0 {
		t.Errorf("Mounted looked at %v; want nothing", f.looked)
	}
	for _, mounts := range []func() ([]Mount, error){
		func() ([]Mount, error) { return nil, errors.New("getfsstat: no") },
		func() ([]Mount, error) { return nil, ErrUnsupported },
	} {
		if !detector(f, mounts).Mounted("/Volumes/Gone") {
			t.Error("Mounted with no mount table = false, want true")
		}
	}
}
