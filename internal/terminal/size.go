package terminal

import (
	"fmt"
	"strconv"
	"strings"
)

// Size is the size a backend starts magnum's new panes at, in cells: Cols
// columns by Rows rows ([rex] size, [herdr_core] size). The zero Size is the
// backend's own: Rex starts a block at 80x24, herdr-core a terminal at its
// configured headless size. A pane no client views keeps its size, so a
// dialog taller than it scrolls (the S13 trial on Rex).
type Size struct {
	Cols, Rows int
}

// maxCells is the most columns or rows a size may have: Rex's and
// herdr-core's limit alike.
const maxCells = 65535

// Set reports whether s is a size, not the backend's own.
func (s Size) Set() bool { return s != Size{} }

// String is s as ParseSize reads it: COLSxROWS, "" for the zero Size.
func (s Size) String() string {
	if !s.Set() {
		return ""
	}
	return strconv.Itoa(s.Cols) + "x" + strconv.Itoa(s.Rows)
}

// ParseSize reads COLSxROWS, each a number from 1 to 65535 in plain digits
// with no leading zero (200x50); "" is the zero Size, the backend's own.
func ParseSize(s string) (Size, error) {
	if s == "" {
		return Size{}, nil
	}
	cols, rows, _ := strings.Cut(s, "x") // no x: no rows
	c, cok := cells(cols)
	r, rok := cells(rows)
	if !cok || !rok {
		return Size{}, fmt.Errorf("%q must be COLSxROWS, each from 1 to %d (200x50), or empty for the backend's own size", s, maxCells)
	}
	return Size{Cols: c, Rows: r}, nil
}

// cells reads one side of a size: digits alone, no leading zero, from 1 to
// maxCells.
func cells(s string) (int, bool) {
	if s == "" || s[0] == '0' || strings.TrimLeft(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n <= maxCells
}
