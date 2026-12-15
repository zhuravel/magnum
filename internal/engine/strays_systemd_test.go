package engine

import (
	"context"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// Off macOS a stray's parent is a reaper of orphans: pid 1 (systemd) or the
// user's systemd manager, a subreaper, which takes the orphans of the user
// units that run the agents' panes. A group under either in a removed
// scratch folder is stopped, and its event names that supervisor, never
// launchd; a group whose parent is alive is not asked about nor stopped,
// and a reaper is never a stray itself.
func TestOffMacOSAStrayUnderTheUsersSystemdManagerIsStopped(t *testing.T) {
	storetest.Serial(t) // swaps the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	f := newFakeProcs(t)
	const manager = 4242
	h := strayHarness(t, f, func(h *harness) { h.d.MachineProcs.Reapers = func() []int { return []int{1, manager} } })
	gone := f.dir(t, "AAAA1111", false, "own-head")
	f.add("/", proc(1, 0, 1, "systemd", 0.01))
	f.add(gone, proc(manager, 1, manager, "systemd", 0.01)) // the user's manager: never a stray, wherever it runs
	f.add(gone, proc(812, manager, 812, "node", 0.5), proc(813, manager, 812, "vitest", 4.5), proc(814, manager, 812, "vitest", 4.5))
	f.add(gone, proc(870, 1, 870, "vitest", 4))
	f.add("/home/alice/project", proc(5000, manager, 5000, "node", 0.2))
	f.add(gone, proc(880, 5000, 880, "vitest", 4.5)) // its parent 5000 is alive

	h.e.sweepStrays(h.ctx)

	if got, want := f.sent(), []string{"TERM -812", "TERM -870"}; !slices.Equal(got, want) {
		t.Fatalf("signals = %q, want %q", got, want)
	}
	if got := f.asked(); len(got) != 1 || !slices.Equal(got[0], []int{812, 813, 814, 870, 5000}) {
		t.Fatalf("the working directories asked = %v, want only the processes under a reaper, never the reaper", got)
	}
	evs := strayEvents(h)
	if len(evs) != 2 {
		t.Fatalf("%d stray events, want 2: %v", len(evs), evs)
	}
	for i, want := range []string{
		"stopped 3 stray processes under systemd --user (vitest ×2, node, 9.5 GB, process group 812) in " + gone + " (removed): TERM",
		"stopped 1 stray process under systemd (vitest, 4.0 GB, process group 870) in " + gone + " (removed): TERM",
	} {
		if msg, _ := evs[i]["message"].(string); msg != want {
			t.Errorf("event %d = %q\nwant %q", i, msg, want)
		}
	}
	for _, ev := range evs {
		if strings.Contains(ev["message"].(string), "launchd") {
			t.Errorf("an event off macOS names launchd: %v", ev["message"])
		}
	}
}

// Off macOS the warnings name the reapers there, never launchd.
func TestOffMacOSACwdLookupThatFailsNamesTheReapersOfLinux(t *testing.T) {
	storetest.Serial(t) // swaps the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	var logs syncBuffer
	f := newFakeProcs(t)
	h := strayHarness(t, f, func(h *harness) {
		h.d.Logger = newTeeLogger(t, &logs)
		h.d.MachineProcs.Reapers = func() []int { return []int{1} } // never this machine's /proc
	})
	f.add(f.dir(t, "GGGG7777", false), proc(860, 1, 860, "vitest", 4.5))
	f.cwdErr = fs.ErrPermission

	h.e.sweepStrays(h.ctx)

	if n := logLines(&logs, "WARN", "stray sweep: cannot read the working directories of the processes under pid 1 or the user's systemd manager"); n != 1 {
		t.Fatalf("%d warnings naming Linux's reapers, want 1:\n%s", n, logs.String())
	}
	if strings.Contains(logs.String(), "launchd") {
		t.Fatalf("a warning off macOS names launchd:\n%s", logs.String())
	}
}

// The daemon's own reads: on Linux the working directories come from
// /proc's cwd links (no lsof runs) and the reapers are pid 1 and the user's
// systemd manager, read from the same /proc of the machine's file system;
// on macOS lsof reads them and launchd (pid 1) is the one reaper.
func TestTheSweepsReadsFollowTheSystem(t *testing.T) {
	root := fstest.MapFS{
		"proc/1/comm":      {Data: []byte("systemd\n")},
		"proc/1/status":    {Data: []byte("Name:\tsystemd\nUid:\t0\t0\t0\t0\n")},
		"proc/1/cmdline":   {Data: []byte("/sbin/init\x00")},
		"proc/812/comm":    {Data: []byte("systemd\n")},
		"proc/812/status":  {Data: []byte("Name:\tsystemd\nPPid:\t1\nUid:\t1001\t1001\t1001\t1001\n")},
		"proc/812/cmdline": {Data: []byte("/usr/lib/systemd/systemd\x00--user\x00")},
		"proc/900/cwd":     {Data: []byte("/home/alice/.ms/r/abcdefgh (deleted)"), Mode: fs.ModeSymlink | 0o777},
	}
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"lsof"}, Result: execx.Result{Stdout: []byte("p900\nfcwd\nn/Users/alice/.ms/r/abcdefgh\n")}}}}

	linux := systemProcsOn("linux", root, 1001, run, nil, nil, nil)
	cwds, err := linux.Cwds(context.Background(), []int{900})
	if err != nil || !maps.Equal(cwds, map[int]string{900: "/home/alice/.ms/r/abcdefgh"}) {
		t.Fatalf("Linux cwds = %v, %v; want /proc's link without its deleted mark", cwds, err)
	}
	if n := len(run.CallsWithPrefix("lsof")); n != 0 {
		t.Fatalf("lsof ran %d times on Linux", n)
	}
	if got := linux.Reapers(); !slices.Equal(got, []int{1, 812}) {
		t.Fatalf("Linux reapers = %v, want pid 1 and the user's manager", got)
	}

	mac := systemProcsOn("darwin", root, 1001, run, nil, nil, nil)
	cwds, err = mac.Cwds(context.Background(), []int{900})
	if err != nil || !maps.Equal(cwds, map[int]string{900: "/Users/alice/.ms/r/abcdefgh"}) {
		t.Fatalf("macOS cwds = %v, %v; want lsof's", cwds, err)
	}
	if got := mac.Reapers(); !slices.Equal(got, []int{1}) {
		t.Fatalf("macOS reapers = %v, want launchd alone", got)
	}
}
