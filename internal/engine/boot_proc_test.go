package engine

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// fakeProc writes a /proc of a Linux boot under a temporary root: the
// kernel's boot id and /proc/stat with its btime line; an empty value
// leaves its file out.
func fakeProc(t *testing.T, bootID string, btime int64) string {
	t.Helper()
	root := t.TempDir()
	if bootID != "" {
		dir := filepath.Join(root, "sys", "kernel", "random")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "boot_id"), []byte(bootID+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if btime != 0 {
		stat := "cpu  1 2 3 4 5 6 7 0 0 0\nintr 12345\nctxt 678\nbtime " + strconv.FormatInt(btime, 10) + "\nprocesses 99\n"
		if err := os.WriteFile(filepath.Join(root, "stat"), []byte(stat), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const linuxBootID = "6f3c2a1e-9b8d-4c7e-a5f4-3e2d1c0b9a87"

// On Linux a boot is the kernel's boot id (unique per boot) and /proc/stat's
// btime, the boot time in seconds.
func TestReadProcBootReadsTheBootIDAndTheBootTime(t *testing.T) {
	root := fakeProc(t, linuxBootID, 1765200000)
	b, err := ReadProcBoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if b.Session != linuxBootID || !b.Time.Equal(time.Unix(1765200000, 0)) {
		t.Fatalf("boot = %+v, want %s at %v", b, linuxBootID, time.Unix(1765200000, 0).UTC())
	}
}

// Either file alone still names the boot; with neither, or with values
// that name no boot, the boot is unknown and the error says why.
func TestReadProcBootNamesTheBootFromEitherFileAlone(t *testing.T) {
	if b, err := ReadProcBoot(fakeProc(t, linuxBootID, 0)); err != nil || b.Session != linuxBootID || !b.Time.IsZero() {
		t.Fatalf("boot id alone: %+v, %v", b, err)
	}
	if b, err := ReadProcBoot(fakeProc(t, "", 1765200000)); err != nil || b.Session != "" || b.Time.IsZero() {
		t.Fatalf("btime alone: %+v, %v", b, err)
	}
	if b, err := ReadProcBoot(t.TempDir()); err == nil || b.Known() {
		t.Fatalf("neither file: %+v, %v; want an unknown boot and an error", b, err)
	}
	if b, err := ReadProcBoot(fakeProc(t, "not a boot id!", 0)); err == nil || b.Known() {
		t.Fatalf("a boot id that is none: %+v, %v; want an unknown boot and an error", b, err)
	}
}

// The system decides the source: macOS's two sysctl reads through the
// runner, /proc anywhere else, where no sysctl runs.
func TestReadSystemBootReadsProcOffMacOSAndSysctlOnIt(t *testing.T) {
	root := fakeProc(t, linuxBootID, 1765200000)
	fake := sysctlBoot(bootOne.Session, bootOne.Time)
	b, err := ReadSystemBoot(context.Background(), fake, "linux", root)
	if err != nil || b.Session != linuxBootID {
		t.Fatalf("linux: %+v, %v", b, err)
	}
	if len(fake.Calls) != 0 {
		t.Fatalf("linux ran %d commands, want none", len(fake.Calls))
	}
	b, err = ReadSystemBoot(context.Background(), fake, "darwin", root)
	if err != nil || b.Session != bootOne.Session {
		t.Fatalf("darwin: %+v, %v", b, err)
	}
	if len(fake.CallsWithPrefix(sysctlPath)) == 0 {
		t.Fatal("darwin read no sysctl")
	}
}

// The drain for a reboot ends at the first start on another Linux boot: a
// new boot id, whatever btime says; a crash restart on the same boot keeps
// it, also when btime moved by a second, as it does on Linux after an NTP
// step.
func TestARebootDrainEndsAtTheFirstStartOnAnotherLinuxBoot(t *testing.T) {
	storetest.Parallel(t)
	began, err := ReadProcBoot(fakeProc(t, linuxBootID, 1765200000))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		bootID string
		btime  int64
		ends   bool
	}{
		{"the same boot, btime a second off", linuxBootID, 1765200001, false},
		{"another boot", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", 1765290000, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := fakeProc(t, c.bootID, c.btime)
			h := newHarness(t, func(h *harness) {
				h.d.Boot = func(context.Context) (BootID, error) { return ReadProcBoot(root) }
				h.d.MemoryRunner = &execx.Fake{} // no sysctl is asked
			})
			d := h.rebootDrain(30, DrainUntilBoot)
			d.Boot = began
			if err := h.st.SetKV(h.ctx, KVDaemonRebootDrain, d.Value()); err != nil {
				t.Fatal(err)
			}
			h.startup()
			if got := !h.e.rebootDraining(h.ctx); got != c.ends {
				t.Fatalf("the start ended the drain: %v, want %v", got, c.ends)
			}
		})
	}
}
