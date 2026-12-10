package tui

import (
	"slices"
	"testing"
)

// D on your PR's row whose factory fix failed to start for its fix copy's
// databases (FactoryPR.RecreateDBs) asks y/N naming that copy's databases,
// and only y asks the factory (FixRecreate); the row's hints and its menu
// offer D there, and its card takes D as home does. On a row without it D
// says why, asks nothing and runs nothing, and the menu has no D.
func TestDRecreatesTheFixCopysDatabasesOnlyWhereTheFixFailedToStartForThem(t *testing.T) {
	h := testYours(t, 140, 40)
	h.src.change(func(d *FactoryData) {
		for i, r := range d.Rows {
			if r.Key == "#4611" {
				pr := *r.PR
				pr.RecreateDBs = true
				d.Rows[i].PR = &pr
			}
		}
	})
	h.press("ctrl+r", "g")
	h.selectRow("#4611")
	mustContain(t, h.view(), "D recreate dbs")
	if items := h.m.menuItems(); !slices.ContainsFunc(items, func(it menuItem) bool { return it.key == "D" && it.ok }) {
		t.Errorf("the menu of a row whose fix failed to start for its databases has no live D: %+v", items)
	}
	h.press("D")
	mustContain(t, h.view(), "Recreate the databases of the fix copy of #4611 (that copy's alone), then retry its fix? y/N")
	h.press("n")
	if h.act.calls() != 0 || len(h.act.recreates) != 0 {
		t.Fatal("n asked the factory")
	}
	h.press("D", "y")
	if !slices.Equal(h.act.recreates, []string{"example/talkable#4611"}) {
		t.Errorf("FixRecreate calls %q, want example/talkable#4611", h.act.recreates)
	}

	h.press("enter", "D")
	mustContain(t, h.view(), "Recreate the databases of the fix copy of #4611 (that copy's alone), then retry its fix? y/N")
	h.press("n", "esc")

	h.press("g")
	h.selectRow("#4602")
	mustNotContain(t, h.view(), "D recreate dbs")
	if items := h.m.menuItems(); slices.ContainsFunc(items, func(it menuItem) bool { return it.key == "D" }) {
		t.Errorf("the menu of a row whose fix starts has a D: %+v", items)
	}
	h.press("D")
	v := h.view()
	mustContain(t, v, "D recreates a fix copy's databases only once the fix of #4602 failed to start 3 times in a row")
	mustNotContain(t, v, "y/N")
	if len(h.act.recreates) != 1 {
		t.Errorf("FixRecreate calls %q, want none on a row whose fix starts", h.act.recreates)
	}
}
