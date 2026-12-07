package main

import (
	"os"
	"strconv"
)

// parentOf is pid's parent, from /proc/<pid>/stat (statParent). A pid no
// process has is an error.
func parentOf(pid int) (int, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, err
	}
	return statParent(b)
}
