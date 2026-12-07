package app

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/terminal"
)

// bootOnly is a mount table with the boot volume alone: every link on the
// test's own disk is followed.
func bootOnly() ([]stall.Mount, error) { return []stall.Mount{{Dir: "/", Boot: true}}, nil }

// The program macOS asks you to allow for magnum's pane server is the app
// its binary is in, as the config finds the binary (bridge T1, F1): Rex for
// Mac's server bundle ([rex] binary, else the CLI rexterm.FindCLI finds),
// and Herdr Core's app that hc links into ([herdr_core] binary, else hc on
// PATH). A binary in no app is its own name, and one that is not there is
// named as the config names it. herdr-core's words hedge (the T1 review's
// P3-8): macOS may charge its core to the app that started it.
func TestThePaneServerIsTheAppItsBinaryIsIn(t *testing.T) {
	dir := t.TempDir()
	exe := func(p string) string {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	rex := exe(filepath.Join(dir, "Rex Server.app", "Contents", "MacOS", "rex"))
	core := exe(filepath.Join(dir, "Herdr Core.app", "Contents", "MacOS", "herdr-core"))
	plain := exe(filepath.Join(dir, "bin", "rex"))
	hc := filepath.Join(dir, "bin", "hc")
	if err := os.Symlink(core, hc); err != nil {
		t.Fatal(err)
	}
	det := stall.Detector{Mounts: bootOnly, Lstat: os.Lstat, Readlink: os.Readlink}
	cfg := config.Defaults()
	for _, c := range []struct {
		backend, rex, hc, want string
	}{
		{terminal.BackendRex, rex, "", "Rex Server"},
		{terminal.BackendRex, plain, "", "rex"},
		{terminal.BackendRex, filepath.Join(dir, "none", "rex"), "", "rex"},
		{terminal.BackendHerdrCore, "", hc, "Herdr Core, or the app that started its core,"},
		{terminal.BackendHerdrCore, "", filepath.Join(dir, "none", "hc"), "hc, or the app that started its core,"},
	} {
		cfg.Rex.Binary, cfg.HerdrCore.Binary = c.rex, c.hc
		if got := paneServer(cfg, c.backend, det, dir); got != c.want {
			t.Errorf("paneServer(%s, rex %q, hc %q) = %q, want %q", c.backend, c.rex, c.hc, got, c.want)
		}
	}
}

// HeldVolume, the agents' question for a launch that timed out, names the
// volume other than the boot volume a pane's folder is on, from the mount
// table and never by looking at the volume, and the program to allow; a
// folder on the boot volume, and a machine with no such grants, name none.
func TestHeldVolumeNamesTheVolumeAndTheProgram(t *testing.T) {
	mounts := func() ([]stall.Mount, error) {
		return []stall.Mount{{Dir: "/", Boot: true}, {Dir: "/Volumes/Work"}}, nil
	}
	lstat := func(p string) (fs.FileInfo, error) {
		if strings.HasPrefix(p, "/Volumes/Work") {
			t.Fatalf("looked at %s, on the volume", p)
		}
		return os.Lstat("/") // a folder of the boot volume
	}
	det := stall.Detector{Mounts: mounts, Lstat: lstat, Readlink: os.Readlink}
	cfg := config.Defaults()
	cfg.Rex.Binary = filepath.Join(t.TempDir(), "rex")
	held := heldVolume(cfg, det, "")
	vol, program, ok := held(terminal.BackendRex, "/Volumes/Work/review/talkable.review1")
	if !ok || vol != "/Volumes/Work" || program != "rex" {
		t.Fatalf("held = %q, %q, %v; want /Volumes/Work and rex", vol, program, ok)
	}
	if _, _, ok := held(terminal.BackendRex, "/Users/alice/Projects/talkable.review1"); ok {
		t.Fatal("a folder on the boot volume is held")
	}
	linux := stall.Detector{Mounts: func() ([]stall.Mount, error) { return nil, stall.ErrUnsupported }, Lstat: lstat, Readlink: os.Readlink}
	if _, _, ok := heldVolume(cfg, linux, "")(terminal.BackendHerdrCore, "/Volumes/Work/x"); ok {
		t.Fatal("a machine with no volume grants names one")
	}
}
