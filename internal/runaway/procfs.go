package runaway

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// procfs is the Reader on Linux: the files of root (/proc). It builds
// everywhere, so its tests run on a made-up root on any system.
type procfs struct{ root string }

// Table reads this user's processes.
func (r procfs) Table() ([]Proc, error) {
	uid := os.Getuid()
	return r.list(func(p Proc) bool { return p.UID == uid })
}

// Group reads the members of pgid, of every user.
func (r procfs) Group(pgid int) ([]Proc, error) {
	return r.list(func(p Proc) bool { return p.PGID == pgid })
}

func (r procfs) list(keep func(Proc) bool) ([]Proc, error) {
	dir, err := os.Open(r.root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	var out []Proc
	for _, name := range entries {
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 0 {
			continue
		}
		p, err := r.proc(pid)
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH): // it ended meanwhile
		case err != nil:
			return nil, err
		case keep(p):
			out = append(out, p)
		}
	}
	return out, nil
}

// proc reads /proc/<pid>/stat and its owner. The name is in parentheses and
// may hold any character, so the fields count from the last one.
func (r procfs) proc(pid int) (Proc, error) {
	path := filepath.Join(r.root, strconv.Itoa(pid), "stat")
	fi, err := os.Stat(path)
	if err != nil {
		return Proc{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return Proc{}, fmt.Errorf("no owner for %s", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Proc{}, err
	}
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 0 || end < open {
		return Proc{}, fmt.Errorf("%s does not parse", path)
	}
	// After the name: state, ppid, pgrp, and the start time as the 22nd
	// field of the line, the 20th here.
	f := strings.Fields(string(b[end+1:]))
	if len(f) < 20 {
		return Proc{}, fmt.Errorf("%s does not parse", path)
	}
	ppid, err1 := strconv.Atoi(f[1])
	pgid, err2 := strconv.Atoi(f[2])
	start, err3 := strconv.ParseInt(f[19], 10, 64)
	if err := errors.Join(err1, err2, err3); err != nil {
		return Proc{}, fmt.Errorf("%s does not parse: %w", path, err)
	}
	return Proc{PID: pid, PPID: ppid, PGID: pgid, UID: int(st.Uid), Start: start, Zombie: slices.Contains([]string{"Z", "X", "x"}, f[0]),
		Stopped: f[0] == "T" || f[0] == "t", Name: string(b[open+1 : end])}, nil
}

// Cwd reads the link /proc/<pid>/cwd.
func (r procfs) Cwd(pid int) (string, error) {
	return os.Readlink(filepath.Join(r.root, strconv.Itoa(pid), "cwd"))
}

// Env reads pid's marker from /proc/<pid>/environ, wiped once read.
func (r procfs) Env(pid int) (Env, error) {
	b, err := os.ReadFile(filepath.Join(r.root, strconv.Itoa(pid), "environ"))
	if err != nil {
		return Env{}, err
	}
	defer clear(b)
	e, err := parseEnviron(b)
	if errors.Is(err, ErrHidden) {
		err = errEmpty
	}
	return e, err
}
