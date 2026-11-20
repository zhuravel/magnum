package scratch

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The bounds of an agent's folder in a round's report folder (AgentFolders):
// ReportFloor is the size under which a folder stays (a probe's script and
// its output, evidence, screenshots: kilobytes), ReportCap the size of a
// report folder past which the round's end warns, naming the agents'
// folders it removes (copies of the repository, builds, installs and caches
// are gigabytes). Neither is a key.
const (
	ReportFloor int64 = 16 << 20
	ReportCap   int64 = 64 << 20
)

// resultLimit is the most of one top-level file AgentFolders reads for the
// paths it names.
const resultLimit = 8 << 20

// Folder is an agent's folder in a round's report folder: its name there,
// its path and its size.
type Folder struct {
	Name, Path string
	Bytes      int64
}

// AgentFolders lists the folders an agent left in report folder dir that may
// go: every directory at dir's top whose name is none of own (the names
// magnum writes there itself), that no top-level JSON file of dir (the
// round's result, its evidence: at most resultLimit each) names as a path
// ("/<name>" or "<name>/"), and whose size is over ReportFloor. total is the
// bytes of the whole report folder. A file or a symlink at dir's top is
// never listed. A dir that is not there lists nothing.
func AgentFolders(dir string, own []string) (folders []Folder, total int64, err error) {
	r, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer r.Close()
	entries, err := readDir(r, ".")
	if err != nil {
		return nil, 0, err
	}
	var results [][]byte
	var cands []Folder
	for _, e := range entries {
		size := sizeOf(r, e.Name())
		total += size
		switch {
		case e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".json"):
			if b, err := readPrefix(r, e.Name()); err == nil {
				results = append(results, b)
			}
		case e.IsDir() && !slices.Contains(own, e.Name()) && size > ReportFloor:
			cands = append(cands, Folder{Name: e.Name(), Path: filepath.Join(dir, e.Name()), Bytes: size})
		}
	}
	for _, f := range cands {
		if !named(results, f.Name) {
			folders = append(folders, f)
		}
	}
	return folders, total, nil
}

// named reports whether any of results names name as a path.
func named(results [][]byte, name string) bool {
	for _, b := range results {
		if bytes.Contains(b, []byte("/"+name)) || bytes.Contains(b, []byte(name+"/")) || bytes.Contains(b, []byte(name+`\/`)) {
			return true
		}
	}
	return false
}

// readPrefix reads at most resultLimit bytes of name in r.
func readPrefix(r *os.Root, name string) ([]byte, error) {
	f, err := r.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, resultLimit))
}

// RemoveReportFolder removes f, one of AgentFolders' of report folder dir,
// through an os.Root on dir (a symlink is removed as a link), with its
// steps, as the daemon's Work w counts it: ErrHeld, nothing removed, when w
// holds it back. A name that is not one entry of dir's top is refused.
func RemoveReportFolder(dir string, f Folder, w Work, steps Steps) error {
	if f.Name == "" || f.Name != filepath.Base(f.Name) || f.Name == "." || f.Name == ".." {
		err := fmt.Errorf("%w: %q is no folder of %s", ErrRefused, f.Name, dir)
		steps.send(Step{Phase: PhaseRefused, What: WhatReport, Path: filepath.Join(dir, f.Name), Err: err})
		return err
	}
	r, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer r.Close()
	if _, err := r.Lstat(f.Name); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return removeOne(r, f.Name, filepath.Join(dir, f.Name), WhatReport, w, steps)
}
