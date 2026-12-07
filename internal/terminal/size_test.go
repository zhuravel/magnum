package terminal

import "testing"

// A pane size reads as COLSxROWS ([rex] size, [herdr_core] size), each from
// 1 to 65535, which both Rex and herdr-core take; "" is the backend's own
// size, the zero Size. Anything else is refused, and says what it wants.
func TestParseSizeReadsColumnsByRows(t *testing.T) {
	for _, c := range []struct {
		in   string
		want Size
	}{
		{"200x50", Size{Cols: 200, Rows: 50}},
		{"80x24", Size{Cols: 80, Rows: 24}},
		{"1x1", Size{Cols: 1, Rows: 1}},
		{"65535x65535", Size{Cols: 65535, Rows: 65535}},
		{"", Size{}},
	} {
		got, err := ParseSize(c.in)
		if err != nil || got != c.want {
			t.Errorf("ParseSize(%q) = %+v, %v; want %+v", c.in, got, err, c.want)
		}
	}
	for _, in := range []string{"200", "x", "200x", "x50", "0x50", "200x0", "65536x50", "200x65536", "200x50x1", "200 x 50",
		" 200x50", "200x50 ", "-1x50", "+200x50", "200X50", "2e2x50", "200x5O", "0200x050"} {
		if got, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) = %+v, want an error", in, got)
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
