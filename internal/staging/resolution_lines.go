package staging

import (
	"errors"
	"slices"
	"strings"
)

// The lines of a resolution: which lines of a resolved merge's file are the
// resolution's own (in neither parent), where they sit in a later version
// of the file, and that version without them. Lines keep their "\n"; the
// last line of a file may lack one. The diffs are Myers' (the shortest edit
// script), after the lines both sides share at the start and the end.

// maxEdits bounds the edits a line diff may need between two files, past
// their shared start and end: a resolved file's sides differ in a few
// hunks, and a diff past it is "too large to tell" (errTooLarge), which
// never cleans anything.
const maxEdits = 2000

// hunkContext is how many lines of the merge's file a hunk keeps on each
// side of its own lines.
const hunkContext = 3

// errTooLarge is matchOf's error past maxEdits.
var errTooLarge = errors.New("the file's versions differ too much to tell the resolution's own lines")

// hunk is a run of a resolution's own lines: lines of the merge's file in
// neither parent, the merge's lines around them, and whether they took the
// place of a parent's lines.
type hunk struct {
	// Line is the 1-based line of the merge's file the run starts at.
	Line   int      `json:"line"`
	Before []string `json:"before,omitempty"`
	Lines  []string `json:"lines"`
	After  []string `json:"after,omitempty"`
	// Replaced: a parent lost lines where the run sits (a line of the
	// parent's that the merge does not hold lies between the merge's lines
	// right before and right after the run, as that parent holds them): the
	// run may stand in for them, so taking it out alone is no cleanup.
	Replaced bool `json:"replaced,omitempty"`
}

// splitLines splits data after each "\n"; the last line has none when data
// does not end in one.
func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// joinLines is splitLines' inverse.
func joinLines(lines []string) []byte { return []byte(strings.Join(lines, "")) }

// matchOf is, for each line of b, the line of a that a shortest edit script
// from a to b keeps it as (-1: b adds it); errTooLarge past maxEdits.
func matchOf(a, b []string) ([]int, error) {
	out := make([]int, len(b))
	for i := range out {
		out[i] = -1
	}
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		out[pre] = pre
		pre++
	}
	suf := 0
	for suf < len(a)-pre && suf < len(b)-pre && a[len(a)-1-suf] == b[len(b)-1-suf] {
		out[len(b)-1-suf] = len(a) - 1 - suf
		suf++
	}
	pairs, err := myers(a[pre:len(a)-suf], b[pre:len(b)-suf])
	if err != nil {
		return nil, err
	}
	for _, p := range pairs {
		out[pre+p[1]] = pre + p[0]
	}
	return out, nil
}

// myers is the pairs (index in a, index in b) a shortest edit script from
// a to b keeps, in order; errTooLarge when it needs over maxEdits edits.
// Each round d keeps the furthest x of every diagonal k in [-d, d], so the
// memory is the square of the edits, never of the files.
func myers(a, b []string) ([][2]int, error) {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return nil, nil
	}
	var trace [][]int // trace[d][k+d]: the furthest x on diagonal k after d edits
	at := func(d, k int) int { return trace[d][k+d] }
	for d := 0; d <= min(n+m, maxEdits); d++ {
		cur := make([]int, 2*d+1)
		for k := -d; k <= d; k += 2 {
			x := 0
			switch {
			case d == 0:
			case k == -d || k != d && at(d-1, k-1) < at(d-1, k+1):
				x = at(d-1, k+1) // a line of b added
			default:
				x = at(d-1, k-1) + 1 // a line of a removed
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x++
				y++
			}
			cur[k+d] = x
			if x >= n && y >= m {
				trace = append(trace, cur)
				return backtrack(trace, n, m), nil
			}
		}
		trace = append(trace, cur)
	}
	return nil, errTooLarge
}

// backtrack walks myers' trace back from (n, m), the kept pairs in order.
func backtrack(trace [][]int, n, m int) [][2]int {
	var out [][2]int
	x, y := n, m
	for d := range slices.Backward(trace) {
		k := x - y
		px, py := 0, 0
		if d > 0 {
			prev := func(k int) int { return trace[d-1][k+d-1] }
			pk := k - 1
			if k == -d || k != d && prev(k-1) < prev(k+1) {
				pk = k + 1
			}
			px = prev(pk)
			py = px - pk
		}
		for x > px && y > py {
			x--
			y--
			out = append(out, [2]int{x, y})
		}
		if d > 0 {
			x, y = px, py
		}
	}
	slices.Reverse(out)
	return out
}

// ownHunks are the resolution's own lines in merge, the file a resolved
// merge holds at a path whose parents hold ours and theirs (nil: the
// parent lacks the path): each line of merge that neither parent's shortest
// edit script to merge keeps, in runs, with hunkContext lines of merge on
// each side. A run Replaced lines when either parent lost lines where it
// sits.
func ownHunks(merge, ours, theirs []byte) ([]hunk, error) {
	m := splitLines(merge)
	sides := [][]string{splitLines(ours), splitLines(theirs)}
	matches := make([][]int, len(sides))
	for i, side := range sides {
		mt, err := matchOf(side, m)
		if err != nil {
			return nil, err
		}
		matches[i] = mt
	}
	own := func(i int) bool { return matches[0][i] < 0 && matches[1][i] < 0 }
	var out []hunk
	for i := 0; i < len(m); {
		if !own(i) {
			i++
			continue
		}
		end := i
		for end < len(m) && own(end) {
			end++
		}
		h := hunk{Line: i + 1, Before: slices.Clone(m[max(0, i-hunkContext):i]), Lines: slices.Clone(m[i:end]),
			After: slices.Clone(m[end:min(len(m), end+hunkContext)])}
		for s, side := range sides {
			h.Replaced = h.Replaced || lostLines(matches[s], len(side), i, end)
		}
		out = append(out, h)
		i = end
	}
	return out, nil
}

// lostLines reports whether a parent of n lines, whose lines mt keeps the
// merge's lines as, lost lines where the merge's run [s, e) sits: between
// the parent's lines the merge keeps right before and right after the run.
func lostLines(mt []int, n, s, e int) bool {
	lo, hi := -1, n
	for i := s - 1; i >= 0; i-- {
		if mt[i] >= 0 {
			lo = mt[i]
			break
		}
	}
	for i := e; i < len(mt); i++ {
		if mt[i] >= 0 {
			hi = mt[i]
			break
		}
	}
	return hi-lo-1 > 0
}

// The ways a hunk's lines stand in a later version of the file (locate).
const (
	// hunkFound: its lines are there once, where the cleanup takes them out.
	hunkFound = iota
	// hunkGone: none of its lines is there any more.
	hunkGone
	// hunkAstray: some of its lines are there, but not as the hunk, or the
	// hunk is there more than once and its context does not tell where: its
	// removal does not apply.
	hunkAstray
)

// locate finds h in lines: its lines in a row, where the most of its
// context around them matches when they are there more than once (the
// context must then tell one place); hunkFound with the index of its first
// line, or why not.
func locate(lines []string, h hunk) (int, int) {
	var at []int
	for i := 0; i+len(h.Lines) <= len(lines); i++ {
		if slices.Equal(lines[i:i+len(h.Lines)], h.Lines) {
			at = append(at, i)
		}
	}
	switch {
	case len(at) == 1:
		return at[0], hunkFound
	case len(at) == 0:
		for _, l := range h.Lines {
			if slices.Contains(lines, l) && strings.TrimSpace(l) != "" {
				return -1, hunkAstray
			}
		}
		return -1, hunkGone
	}
	best, bestScore, tie := -1, -1, false
	for _, i := range at {
		score := 0
		for j := 1; j <= len(h.Before) && i-j >= 0 && lines[i-j] == h.Before[len(h.Before)-j]; j++ {
			score++
		}
		end := i + len(h.Lines)
		for j := 0; j < len(h.After) && end+j < len(lines) && lines[end+j] == h.After[j]; j++ {
			score++
		}
		switch {
		case score > bestScore:
			best, bestScore, tie = i, score, false
		case score == bestScore:
			tie = true
		}
	}
	if tie || bestScore <= 0 {
		return -1, hunkAstray
	}
	return best, hunkFound
}

// holds reports whether lines hold h's lines in a row anywhere.
func holds(lines []string, h hunk) bool {
	for i := 0; i+len(h.Lines) <= len(lines); i++ {
		if slices.Equal(lines[i:i+len(h.Lines)], h.Lines) {
			return true
		}
	}
	return false
}

// without is lines with the runs that start at each of at, of each's
// length, taken out; ok false when two runs overlap.
func withoutRuns(lines []string, at, n []int) ([]string, bool) {
	drop := make([]bool, len(lines))
	for i, s := range at {
		for j := s; j < s+n[i]; j++ {
			if drop[j] {
				return nil, false
			}
			drop[j] = true
		}
	}
	out := make([]string, 0, len(lines))
	for i, l := range lines {
		if !drop[i] {
			out = append(out, l)
		}
	}
	return out, true
}

// onlyDeletes reports whether the shortest edit script from old to cleaned
// only deletes lines of old, each one of own: cleaned adds nothing and
// changes no line of old's but those (SS2's shape b, checked by the diff
// itself).
func onlyDeletes(old, cleaned []string, own [][]string) bool {
	mt, err := matchOf(old, cleaned)
	if err != nil {
		return false
	}
	kept := make([]bool, len(old))
	for _, i := range mt {
		if i < 0 {
			return false // a line cleaned adds
		}
		kept[i] = true
	}
	var deleted []string
	for i, k := range kept {
		if !k {
			deleted = append(deleted, old[i])
		}
	}
	var allowed []string
	for _, ls := range own {
		allowed = append(allowed, ls...)
	}
	for _, d := range deleted {
		i := slices.Index(allowed, d)
		if i < 0 {
			return false
		}
		allowed = slices.Delete(allowed, i, i+1)
	}
	return len(deleted) > 0
}
