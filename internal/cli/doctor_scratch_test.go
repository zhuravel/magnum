package cli

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
)

// scratchDoctor is doctor's deps for a pool whose slots are at slotPath and
// a watch whose clone_root is cloneRoot, over a machine that is all fake: the
// home folder is home and is on one disk, every path under a volume of vols
// is on a disk of its own (the Device seam), the folders that are there are
// those of the returned file system (the Stat seam; it holds the reports
// folder to begin with), and du sizes the reports folder at 2 MB. Nothing
// the fixture names is read from the machine the test runs on, so a folder
// that happens to be there (a scratch root on the machine's work volume)
// changes no answer. The tests build their paths under t.TempDir() for the
// same reason: a path of a real volume or a real home would be the machine's.
func scratchDoctor(t *testing.T, home, slotPath, cloneRoot string, vols ...string) (doctorDeps, fstest.MapFS) {
	t.Helper()
	layout := paths.Layout{Home: t.TempDir()}
	cfg := &config.Config{
		Pools:   []config.Pool{{Repo: "example/shop", SlotName: "review{n}", SlotPath: slotPath, Max: 2}},
		Watches: []config.Watch{{Owner: "example", Include: []string{"*"}, CloneRoot: cloneRoot}},
		Roles:   []config.Role{{Name: "claude-review"}, {Name: "codex-judge"}},
	}
	run := &execx.Fake{Rules: []execx.Rule{daemonRuleOK([]string{"du", "-sk", layout.Reviews()}, "2048\t"+layout.Reviews()+"\n")}}
	device := func(p string) (uint64, error) {
		for i, v := range vols {
			if p == v || strings.HasPrefix(p, v+"/") {
				return uint64(i + 2), nil
			}
		}
		return 1, nil
	}
	files := fstest.MapFS{}
	scratchHere(files, layout.Reviews())
	stat := func(p string) (fs.FileInfo, error) { return fs.Stat(files, strings.TrimPrefix(p, "/")) }
	return doctorDeps{Config: cfg, Layout: layout, Run: run, UserHome: home, Device: device, Stat: stat}, files
}

// scratchHere puts the folder dir into the fake file system.
func scratchHere(files fstest.MapFS, dir string) {
	files[strings.TrimPrefix(dir, "/")] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
}

// scratchSized makes du size dir at kb kilobytes.
func scratchSized(d doctorDeps, dir string, kb int) {
	run := d.Run.(*execx.Fake)
	run.Rules = append(run.Rules, daemonRuleOK([]string{"du", "-sk", dir}, strconv.Itoa(kb)+"\t"+dir+"\n"))
}

func TestDoctorWarnsWhenAScratchRootIsOnTheHomeDiskWhileAnotherCheckoutIsOnTheWorkVolume(t *testing.T) {
	home, work := t.TempDir(), filepath.Join(t.TempDir(), "Work")
	d, _ := scratchDoctor(t, home, work+"/pools/shop.review{n}", home+"/Projects", work)
	cs := doctorByName(doctorScratch(context.Background(), d))
	disk := cs["scratch disk"]
	if disk.Status != doctorWarn || !strings.Contains(disk.Detail, inspTilde(home+"/Projects")+" is on the home folder's disk") ||
		!strings.Contains(disk.Detail, work) || !strings.Contains(disk.Fix, "clone_root") {
		t.Fatalf("scratch disk = %+v", disk)
	}
	if size := cs["scratch size"]; size.Status != doctorPass || !strings.Contains(size.Detail, "the reports folder "+inspTilde(d.Layout.Reviews())+" 2M") {
		t.Fatalf("scratch size = %+v", size)
	}

	d, _ = scratchDoctor(t, home, work+"/pools/shop.review{n}", work+"/Projects", work)
	cs = doctorByName(doctorScratch(context.Background(), d))
	if disk := cs["scratch disk"]; disk.Status != doctorPass || disk.Detail != "the agents' scratch goes to "+inspTilde(filepath.Join(work, ".ms", "r")) {
		t.Fatalf("every checkout on the work volume: scratch disk = %+v", disk)
	}

	d, _ = scratchDoctor(t, home, home+"/pools/shop.review{n}", home+"/Projects")
	if disk := doctorByName(doctorScratch(context.Background(), d))["scratch disk"]; disk.Status != doctorPass ||
		disk.Detail != "the agents' scratch goes to "+inspTilde(filepath.Join(home, ".ms", "r")) {
		t.Fatalf("no work volume: scratch disk = %+v", disk)
	}
}

// The scratch size row asks the Stat seam, never the machine, which scratch
// roots are there: the same checkouts give the same rows with a root on the
// work volume of the machine the test runs on and without one.
func TestDoctorSizesTheScratchRootsTheStatSeamFindsAndLeavesOutTheRest(t *testing.T) {
	home, work := t.TempDir(), filepath.Join(t.TempDir(), "Work")
	root, homeFactory := filepath.Join(work, ".ms", "r"), filepath.Join(home, ".ms", "f")
	size := func(d doctorDeps) doctorCheck {
		t.Helper()
		return doctorByName(doctorScratch(context.Background(), d))["scratch size"]
	}
	rig := func() (doctorDeps, fstest.MapFS) {
		return scratchDoctor(t, home, work+"/pools/shop.review{n}", work+"/Projects", work)
	}

	d, _ := rig()
	scratchSized(d, root, 4096)
	if c := size(d); c.Status != doctorPass || strings.Contains(c.Detail, root) || !strings.Contains(c.Detail, "the reports folder "+inspTilde(d.Layout.Reviews())+" 2M") {
		t.Errorf("no scratch root there: scratch size = %+v", c)
	}

	d, files := rig()
	scratchHere(files, root)
	scratchSized(d, root, 4096)
	if c := size(d); c.Status != doctorPass || !strings.Contains(c.Detail, inspTilde(root)+" 4M") ||
		!strings.Contains(c.Detail, "the reports folder "+inspTilde(d.Layout.Reviews())+" 2M") {
		t.Errorf("the work volume's root there: scratch size = %+v", c)
	}

	d, files = rig()
	scratchHere(files, homeFactory)
	scratchSized(d, homeFactory, 8192)
	if c := size(d); c.Status != doctorPass || !strings.Contains(c.Detail, inspTilde(homeFactory)+" 8M") || strings.Contains(c.Detail, root) {
		t.Errorf("the home folder's factory root there: scratch size = %+v", c)
	}

	// A root that is there and that du cannot size is a warning that names it.
	d, files = rig()
	scratchHere(files, root)
	if c := size(d); c.Status != doctorWarn || !strings.Contains(c.Detail, "could not size "+inspTilde(root)+": ") {
		t.Errorf("du cannot size the root: scratch size = %+v", c)
	}
}

// Without a Stat seam, doctor reads the disk, as its live rows always did.
func TestDoctorReadsTheDiskForTheScratchRootsWhenThereIsNoStatSeam(t *testing.T) {
	home, work := t.TempDir(), filepath.Join(t.TempDir(), "Work")
	d, _ := scratchDoctor(t, home, work+"/pools/shop.review{n}", work+"/Projects", work)
	d.Stat = nil
	root := filepath.Join(work, ".ms", "r")
	scratchSized(d, root, 4096)
	size := func() (doctorCheck, bool) {
		c, ok := doctorByName(doctorScratch(context.Background(), d))["scratch size"]
		return c, ok
	}
	if c, ok := size(); ok { // no root and no reports folder on the disk: no row
		t.Fatalf("no root on the disk: scratch size = %+v", c)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if c, ok := size(); !ok || c.Status != doctorPass || c.Detail != inspTilde(root)+" 4M" {
		t.Fatalf("a root on the disk: scratch size = %+v", c)
	}
}

func TestDoctorPassesWhenTheLongestScratchFolderFitsTMPDIR(t *testing.T) {
	// A volume whose name is short enough for scratch.MaxPath, which no folder
	// under t.TempDir() is: the row measures strings alone, and the Device and
	// Stat seams keep the machine out of it, whatever the name.
	vol := "/magnum-test-volume"
	d, _ := scratchDoctor(t, t.TempDir(), vol+"/pools/shop.review{n}", vol+"/Projects", vol)
	if p := doctorByName(doctorScratch(context.Background(), d))["scratch path"]; p.Status != doctorPass || !strings.Contains(p.Detail, "is 34 characters") {
		t.Fatalf("scratch path = %+v", p)
	}
}

func TestDoctorWarnsWhenTheLongestScratchFolderIsLongerThanTMPDIR(t *testing.T) {
	vol := filepath.Join(t.TempDir(), "A volume whose name is long enough")
	d, _ := scratchDoctor(t, t.TempDir(), vol+"/pools/shop.review{n}", vol+"/Projects", vol)
	p := doctorByName(doctorScratch(context.Background(), d))["scratch path"]
	if p.Status != doctorWarn || !strings.Contains(p.Detail, "more than macOS's own TMPDIR (49)") {
		t.Fatalf("scratch path = %+v", p)
	}
}
