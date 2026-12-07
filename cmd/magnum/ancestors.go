package main

import (
	"bytes"
	"errors"
	"slices"
	"strconv"

	"github.com/zhuravel/magnum/internal/agenthooks"
)

// ancestors are the pids of the process start and its ancestors, start
// first, as parent reads each one's parent: up to, never including, pid 1,
// at most agenthooks.MaxAncestors. A parent that cannot be read ends the
// list with what it holds, and so does a pid seen twice (the table changed
// under the walk); a start of 1 or under (a hook its agent left orphaned)
// gives none. hook-event starts at its own parent, so the list names the
// hook script's shell, the agent that ran the hook and the shell that ran
// the agent (agenthooks.Event.Ancestors): one sysctl a level on macOS, one
// read of /proc on Linux.
func ancestors(start int, parent func(pid int) (int, error)) []int {
	var out []int
	for pid := start; pid > 1 && len(out) < agenthooks.MaxAncestors && !slices.Contains(out, pid); {
		out = append(out, pid)
		next, err := parent(pid)
		if err != nil {
			break
		}
		pid = next
	}
	return out
}

// statParent is the parent pid a Linux /proc/<pid>/stat line names: the
// second field after the process's name, which is in parentheses and may
// hold spaces and parentheses of its own (so the line is read from its
// last closing parenthesis).
func statParent(stat []byte) (int, error) {
	_, rest, ok := bytes.CutLast(stat, []byte(")"))
	if !ok {
		return 0, errors.New("a stat line with no process name")
	}
	f := bytes.Fields(rest)
	if len(f) < 2 {
		return 0, errors.New("a stat line with no parent")
	}
	return strconv.Atoi(string(f[1]))
}
