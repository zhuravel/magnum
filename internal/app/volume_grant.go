package app

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// PaneServer is the program macOS names in its Privacy & Security settings
// for the server of magnum's panes on backend, which reads the panes'
// folders as that program: the app its binary is in (stall's Program, links
// followed on the boot volume alone), "Rex Server" for the rex CLI in Rex
// for Mac's server bundle ([rex] binary, else rexterm.FindCLI's) and "Herdr
// Core" for hc's link into its app ([herdr_core] binary, else hc on PATH).
// A binary it cannot find is named as the config names it. herdr-core's
// name comes with coreStarter, so it goes mid-sentence alone ("allow %s
// under …", "hold %s from …").
func PaneServer(cfg *config.Config, backend string) string {
	home, _ := os.UserHomeDir() // none: the CLIs on PATH alone
	return paneServer(cfg, backend, stall.System(), home)
}

func paneServer(cfg *config.Config, backend string, det stall.Detector, home string) string {
	if backend == terminal.BackendRex {
		if cli, err := rexterm.FindCLI(cfg.Rex.Binary, home); err == nil {
			return det.Program(cli)
		}
		return filepath.Base(cmp.Or(cfg.Rex.Binary, "rex"))
	}
	name := cmp.Or(cfg.HerdrCore.Binary, "hc")
	if bin, err := exec.LookPath(name); err == nil {
		return det.Program(bin) + coreStarter
	}
	return filepath.Base(name) + coreStarter
}

// coreStarter hedges the program named for herdr-core (the T1 review's
// P3-8, not probed live): macOS charges a process's reads to the app
// responsible for it, and hc starts its core from a terminal or from
// magnum's daemon, which may make that app the one macOS asks about, unlike
// Rex Server, which launchd runs. Its closing comma ends the aside.
const coreStarter = ", or the app that started its core,"

// HeldVolume is agents.Deps.HeldVolume on this machine: the volume other
// than the boot volume a pane's folder is on, read from the mount table
// and never from the volume (stall.System), and the program to allow for
// the backend's server (PaneServer). None where macOS has no such grants.
func HeldVolume(cfg *config.Config) func(backend, dir string) (volume, program string, ok bool) {
	home, _ := os.UserHomeDir()
	return heldVolume(cfg, stall.System(), home)
}

func heldVolume(cfg *config.Config, det stall.Detector, home string) func(backend, dir string) (string, string, bool) {
	return func(backend, dir string) (string, string, bool) {
		vols := det.Volumes([]string{dir})
		if len(vols) == 0 {
			return "", "", false
		}
		return vols[0], paneServer(cfg, backend, det, home), true
	}
}
