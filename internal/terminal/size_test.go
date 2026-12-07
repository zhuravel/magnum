package terminal

import (
	"strings"
	"testing"
)

// A pane size reads as COLSxROWS ([rex] size, [herdr_core] size), from
// 80x24 to 1000x500 (bridge T2, the T1 review's P3-5: 65535x65535, about 4.3
// G cells a pane, could bring down magnum's Rex server with every review
// pane in it, and no dialog fits in 1x1); "" is the backend's own size, the
// zero Size. Anything else is refused, and the error names the range.
func TestParseSizeReadsColumnsByRows(t *testing.T) {
	for _, c := range []struct {
		in   string
		want Size
	}{
		{"200x50", Size{Cols: 200, Rows: 50}},
		{"80x24", Size{Cols: 80, Rows: 24}},
		{"1000x500", Size{Cols: 1000, Rows: 500}},
		{"80x500", Size{Cols: 80, Rows: 500}},
		{"1000x24", Size{Cols: 1000, Rows: 24}},
		{"", Size{}},
	} {
		got, err := ParseSize(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseSize(%q) = %+v, %v; want %+v", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"79x24", "80x23", "1001x500", "1000x501", "1x1", "65535x65535", "200", "x", "200x", "x50", "0x50",
		"200x0", "65536x50", "200x65536", "200x50x1", "200 x 50", " 200x50", "200x50 ", "-1x50", "+200x50", "200X50", "2e2x50",
		"200x5O", "0200x050"} {
		got, err := ParseSize(in)
		if err == nil {
			t.Errorf("ParseSize(%q) = %+v, want an error", in, got)
			continue
		}
		if !strings.Contains(err.Error(), "from 80x24 to 1000x500") {
			t.Errorf("ParseSize(%q): %v, want the error to name the range from 80x24 to 1000x500", in, err)
		}
	}
	if s := (Size{Cols: 200, Rows: 50}).String(); s != "200x50" {
		t.Errorf("String() = %q, want 200x50", s)
	}
	if s := (Size{}).String(); s != "" {
		t.Errorf("the zero Size's String() = %q, want \"\"", s)
	}
	if (Size{}).Set() || !(Size{Cols: 1, Rows: 1}).Set() {
		t.Error("Set: the zero Size is unset, any other set")
	}
}
