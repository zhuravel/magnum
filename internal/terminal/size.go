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

// minSize and maxSize bound a Size that ParseSize takes: from a terminal's
// classic 80x24, which a dialog fits in, to 1000x500, which no screen
// shows. Rex and herdr-core take any side up to 65535, but a server holds
// every cell of each pane, and 65535x65535 (about 4.3 G cells) could bring
// down magnum's Rex server with every review pane in it.
var (
	minSize = Size{Cols: 80, Rows: 24}
	maxSize = Size{Cols: 1000, Rows: 500}
)

// Set reports whether s is a size, not the backend's own.
func (s Size) Set() bool { return s != Size{} }

// String is s as ParseSize reads it: COLSxROWS, "" for the zero Size.
func (s Size) String() string {
	if !s.Set() {
		return ""
	}
	return strconv.Itoa(s.Cols) + "x" + strconv.Itoa(s.Rows)
}

// ParseSize reads COLSxROWS, each a number in plain digits with no leading
// zero, from minSize to maxSize (200x50); "" is the zero Size, the backend's
// own.
func ParseSize(s string) (Size, error) {
	if s == "" {
		return Size{}, nil
	}
	cols, rows, _ := strings.Cut(s, "x") // no x: no rows
	c, cok := cells(cols, minSize.Cols, maxSize.Cols)
	r, rok := cells(rows, minSize.Rows, maxSize.Rows)
	if !cok || !rok {
		return Size{}, fmt.Errorf("%q must be COLSxROWS from %s to %s (200x50), or empty for the backend's own size", s, minSize, maxSize)
	}
	return Size{Cols: c, Rows: r}, nil
}

// cells reads one side of a size: digits alone, no leading zero, from lo to
// hi.
func cells(s string, lo, hi int) (int, bool) {
	if s == "" || s[0] == '0' || strings.TrimLeft(s, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= lo && n <= hi
}
