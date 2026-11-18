package staging

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

// hasMarkers reports whether data holds a line git's conflict markers start.
func hasMarkers(data []byte) bool {
	for _, l := range bytes.Split(data, []byte("\n")) {
		if bytes.HasPrefix(l, []byte("<<<<<<< ")) || bytes.HasPrefix(l, []byte(">>>>>>> ")) || bytes.Equal(l, []byte("=======")) {
			return true
		}
	}
	return false
}

// lines joins its arguments as a file, each line ending in "\n".
func lines(ls ...string) []byte {
	if len(ls) == 0 {
		return nil
	}
	return []byte(strings.Join(ls, "\n") + "\n")
}

// The resolution's own lines are the lines of the merge's file in neither
// parent: a guard the resolver wrote is one, the lines it kept from either
// side are none, and the guard took no parent's line's place. A line both
// parents changed and the resolver combined anew is one too, and it took
// their lines' place (Replaced): taking it out alone is no cleanup.
func TestTheResolutionsOwnLinesAreInNeitherParent(t *testing.T) {
	t.Parallel()
	ours := lines("class Credit", "  def amount(x)", "    log(x)", "    x = x + fee", "    x", "  end", "end")
	theirs := lines("class Credit", "  def amount(x)", "    log(x)", "    x = x * rate", "    x", "  end", "end")
	merge := lines("class Credit", "  def amount(x)", `    raise ArgumentError, "no amount" if x.nil?`, "    log(x)",
		"    x = x * rate", "    x = x + fee", "    x", "  end", "end")
	hs, err := ownHunks(merge, ours, theirs)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 1 || hs[0].Line != 3 || !slices.Equal(hs[0].Lines, []string{"    raise ArgumentError, \"no amount\" if x.nil?\n"}) || hs[0].Replaced {
		t.Fatalf("own hunks: %+v, want the guard alone at line 3, an insertion", hs)
	}
	if !slices.Equal(hs[0].Before, []string{"class Credit\n", "  def amount(x)\n"}) || len(hs[0].After) != hunkContext {
		t.Errorf("the guard's context: %q, %q", hs[0].Before, hs[0].After)
	}

	combined := lines("class Credit", "  def amount(x)", "    log(x)", "    x = x * rate + fee", "    x", "  end", "end")
	hs, err = ownHunks(combined, ours, theirs)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 1 || !hs[0].Replaced || hs[0].Lines[0] != "    x = x * rate + fee\n" {
		t.Errorf("a combined line: %+v, want one hunk that replaced the parents' lines", hs)
	}

	if hs, err := ownHunks(theirs, ours, theirs); err != nil || len(hs) != 0 {
		t.Errorf("a merge that took one side whole: %+v, %v, want no line of its own", hs, err)
	}
}

// The cleanup takes out only the resolution's own lines: the re-merge's
// conflict markers, which remerge-diff's hunks hold, never come back, and
// a line another change added next to them stays. A hunk whose lines are
// there twice is found by its context, and astray when the context cannot
// tell; one whose lines are gone is gone.
func TestTheCleanupTakesOutOnlyTheOwnLines(t *testing.T) {
	t.Parallel()
	h := hunk{Before: []string{"  def amount(x)\n"}, Lines: []string{"    guard\n"}, After: []string{"    log(x)\n"}}
	tip := splitLines(lines("  def amount(x)", "    guard", "    log(x)", "    other", "  def rate(x)", "    guard", "    y"))
	at, how := locate(tip, h)
	if how != hunkFound || at != 1 {
		t.Fatalf("locate: %d, %d, want found at 1 (its context)", at, how)
	}
	out, ok := withoutRuns(tip, []int{at}, []int{1})
	if !ok || string(joinLines(out)) != string(lines("  def amount(x)", "    log(x)", "    other", "  def rate(x)", "    guard", "    y")) {
		t.Fatalf("without the run: %q", joinLines(out))
	}
	if hasMarkers(joinLines(out)) {
		t.Error("conflict markers in the cleanup")
	}
	if !onlyDeletes(tip, out, [][]string{h.Lines}) {
		t.Error("onlyDeletes: false for a deletion of the own line")
	}
	if onlyDeletes(tip, append(slices.Clone(out), "    added\n"), [][]string{h.Lines}) {
		t.Error("onlyDeletes: true for a result that adds a line")
	}
	if onlyDeletes(tip, slices.Delete(slices.Clone(out), 2, 3), [][]string{h.Lines}) {
		t.Error("onlyDeletes: true for a result that deletes another line")
	}

	twice := splitLines(lines("    guard", "    a", "    guard", "    b"))
	if _, how := locate(twice, h); how != hunkAstray {
		t.Errorf("twice without its context: %d, want astray", how)
	}
	if _, how := locate(splitLines(lines("  def amount(x)", "    log(x)")), h); how != hunkGone {
		t.Errorf("gone: %d, want gone", how)
	}
	two := hunk{Lines: []string{"    guard one\n", "    guard two\n"}}
	if _, how := locate(splitLines(lines("    guard one", "    guard 2")), two); how != hunkAstray {
		t.Errorf("half of it there: %d, want astray", how)
	}
}

// The line diff is a shortest edit script: it keeps every shared line of
// two files that differ in a few lines, however long they are, and gives
// up past maxEdits.
func TestMatchOfKeepsTheSharedLines(t *testing.T) {
	t.Parallel()
	var a, b []string
	for i := range 5000 {
		l := "line " + strings.Repeat("x", i%7) + "\n"
		a = append(a, l)
		b = append(b, l)
		if i == 2500 {
			b = append(b, "inserted\n")
		}
	}
	mt, err := matchOf(a, b)
	if err != nil {
		t.Fatal(err)
	}
	kept := 0
	for _, i := range mt {
		if i >= 0 {
			kept++
		}
	}
	if kept != len(a) || mt[2501] != -1 {
		t.Errorf("kept %d of %d, the insertion's match %d", kept, len(a), mt[2501])
	}
	var c, d []string
	for i := range maxEdits + 10 {
		c = append(c, "c"+strings.Repeat("c", i)+"\n")
		d = append(d, "d"+strings.Repeat("d", i)+"\n")
	}
	if _, err := matchOf(c, d); err == nil {
		t.Error("two files apart past maxEdits: no error")
	}
}
