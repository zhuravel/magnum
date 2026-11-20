package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
)

// scratchDoctor is doctor's deps for a pool whose slots are at slotPath and
// a watch whose clone_root is cloneRoot, with the home folder
// /Users/zhuravel on one disk and every path under a volume of vols on a
// disk of its own; du sizes the reports folder at 2 MB.
func scratchDoctor(t *testing.T, slotPath, cloneRoot string, vols ...string) doctorDeps {
	t.Helper()
	layout := paths.Layout{Home: t.TempDir()}
	if err := layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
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
	return doctorDeps{Config: cfg, Layout: layout, Run: run, UserHome: "/Users/zhuravel", Device: device}
}

func TestDoctorWarnsWhenAScratchRootIsOnTheHomeDiskWhileAnotherCheckoutIsOnTheWorkVolume(t *testing.T) {
	d := scratchDoctor(t, "/Volumes/Work/pools/shop.review{n}", "/Users/zhuravel/Projects", "/Volumes/Work")
	cs := doctorByName(doctorScratch(context.Background(), d))
	disk := cs["scratch disk"]
	if disk.Status != doctorWarn || !strings.Contains(disk.Detail, inspTilde("/Users/zhuravel/Projects")+" is on the home folder's disk") ||
		!strings.Contains(disk.Detail, "/Volumes/Work") || !strings.Contains(disk.Fix, "clone_root") {
		t.Fatalf("scratch disk = %+v", disk)
	}
	if size := cs["scratch size"]; size.Status != doctorPass || !strings.Contains(size.Detail, "the reports folder "+inspTilde(d.Layout.Reviews())+" 2M") {
		t.Fatalf("scratch size = %+v", size)
	}

	d = scratchDoctor(t, "/Volumes/Work/pools/shop.review{n}", "/Volumes/Work/Projects", "/Volumes/Work")
	cs = doctorByName(doctorScratch(context.Background(), d))
	if disk := cs["scratch disk"]; disk.Status != doctorPass || disk.Detail != "the agents' scratch goes to /Volumes/Work/.ms/r" {
		t.Fatalf("every checkout on the work volume: scratch disk = %+v", disk)
	}
	if p := cs["scratch path"]; p.Status != doctorPass || !strings.Contains(p.Detail, "is 28 characters") {
		t.Fatalf("scratch path = %+v", p)
	}

	d = scratchDoctor(t, "/Users/zhuravel/pools/shop.review{n}", "/Users/zhuravel/Projects")
	if disk := doctorByName(doctorScratch(context.Background(), d))["scratch disk"]; disk.Status != doctorPass ||
		disk.Detail != "the agents' scratch goes to "+inspTilde(filepath.Join("/Users/zhuravel", ".ms", "r")) {
		t.Fatalf("no work volume: scratch disk = %+v", disk)
	}
}

func TestDoctorWarnsWhenTheLongestScratchFolderIsLongerThanTMPDIR(t *testing.T) {
	vol := "/Volumes/A volume whose name is long enough"
	d := scratchDoctor(t, vol+"/pools/shop.review{n}", vol+"/Projects", vol)
	p := doctorByName(doctorScratch(context.Background(), d))["scratch path"]
	if p.Status != doctorWarn || !strings.Contains(p.Detail, "more than macOS's own TMPDIR (49)") {
		t.Fatalf("scratch path = %+v", p)
	}
}
