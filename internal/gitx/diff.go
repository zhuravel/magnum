package gitx

// The reads of a round's pre-pass (internal/pipeline/prepass.go): a PR's
// diff with its line counts, its lines and its hunks, whole-word uses of a
// name in a revision's tree, the files of a revision's directories and a
// file as a revision has it. Each reads the object store only, never the
// work tree, whose files a role may have changed. And the factory's: the
// files a head changes, each with how (ChangedFiles), whatever its size.

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// checkRange checks the two revisions of a base...head diff: each a
// revision, neither a range.
func checkRange(base, head string) error {
	for _, rev := range []string{base, head} {
		if err := checkRev("revision", rev); err != nil {
			return err
		}
		if strings.Contains(rev, "..") {
			return fmt.Errorf("gitx: revision %q must not be a range", rev)
		}
	}
	return nil
}

// rangeErr is err of a base...head diff: ErrNoMergeBase when git found no
// merge base, else err.
func rangeErr(err error, base, head string) error {
	var ee *execx.ExitError
	if errors.As(err, &ee) && strings.Contains(ee.Stderr, "no merge base") {
		return fmt.Errorf("gitx: diff %s...%s: %w", base, head, ErrNoMergeBase)
	}
	return err
}

// checkCommit checks rev names a commit: a revision, no range and no
// "<rev>:<path>".
func checkCommit(rev string) error {
	if err := checkRev("revision", rev); err != nil {
		return err
	}
	if strings.Contains(rev, "..") || strings.Contains(rev, ":") {
		return fmt.Errorf("gitx: revision %q must name a commit", rev)
	}
	return nil
}

// FileStat is one file of DiffStat: the lines its diff adds and removes.
type FileStat struct {
	Path           string
	Added, Removed int // both 0 for a binary file
}

// DiffStat counts the lines of each file head changed relative to its merge
// base with base (git diff --numstat base...head; a rename as a deletion
// plus an addition, no external diff or textconv), in git's order; nil when
// head changes nothing.
func (c *Client) DiffStat(ctx context.Context, dir, base, head string) ([]FileStat, error) {
	if err := checkRange(base, head); err != nil {
		return nil, err
	}
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("diff --numstat %s...%s", base, head)},
		"diff", "--numstat", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", base+"..."+head, "--")
	if err != nil {
		return nil, rangeErr(err, base, head)
	}
	// Each file is "<added> TAB <removed> TAB <path>" NUL; "-" counts a
	// binary file's lines.
	var out []FileStat
	for rec := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if rec == "" {
			continue
		}
		f := strings.SplitN(rec, "\t", 3)
		if len(f) != 3 || f[2] == "" {
			return nil, fmt.Errorf("gitx: diff --numstat %s...%s: unexpected record", base, head)
		}
		s := FileStat{Path: f[2]}
		if f[0] != "-" || f[1] != "-" {
			a, errA := strconv.Atoi(f[0])
			r, errR := strconv.Atoi(f[1])
			if errA != nil || errR != nil {
				return nil, fmt.Errorf("gitx: diff --numstat %s...%s: unexpected counts", base, head)
			}
			s.Added, s.Removed = a, r
		}
		out = append(out, s)
	}
	return out, nil
}

// FileChange is one file of ChangedFiles: its path and its status letter
// ('A' added, 'D' deleted, 'M' modified, 'T' its type changed).
type FileChange struct {
	Path   string
	Status byte
}

// ChangedFiles lists the files head changed relative to its merge base with
// base, each with its status (git diff --name-status base...head; a rename
// as a deletion plus an addition), in git's order; nil when head changes
// nothing. Unlike DiffLines it reads no patch, so a change of any size fits.
func (c *Client) ChangedFiles(ctx context.Context, dir, base, head string) ([]FileChange, error) {
	if err := checkRange(base, head); err != nil {
		return nil, err
	}
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("diff --name-status %s...%s", base, head)},
		"diff", "--name-status", "-z", "--no-renames", "--no-ext-diff", base+"..."+head, "--")
	if err != nil {
		return nil, rangeErr(err, base, head)
	}
	if res.Truncated {
		return nil, fmt.Errorf("gitx: diff --name-status %s...%s: more than %d bytes", base, head, execx.MaxOutput)
	}
	// Each file is "<status>" NUL "<path>" NUL.
	fields := strings.Split(strings.TrimSuffix(string(res.Stdout), "\x00"), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return nil, nil
	}
	if len(fields)%2 != 0 {
		return nil, fmt.Errorf("gitx: diff --name-status %s...%s: unexpected output", base, head)
	}
	out := make([]FileChange, 0, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		if fields[i] == "" || fields[i+1] == "" {
			return nil, fmt.Errorf("gitx: diff --name-status %s...%s: unexpected record", base, head)
		}
		out = append(out, FileChange{Path: fields[i+1], Status: fields[i][0]})
	}
	return out, nil
}

// FileLines is one file of DiffLines.
type FileLines struct {
	Path string
	// Status is 'A' for a file head adds, 'D' for one it deletes, 'M' for
	// any other change (its content, mode or type).
	Status byte
	// Removed and Added are the lines the diff removes and adds, in order,
	// without their "-" or "+"; none for a binary file or a submodule.
	Removed, Added []string
	// Hunks are where each hunk's lines are in head's file, in order; none
	// for a binary file or a submodule.
	Hunks []Hunk
}

// Hunk is the head's side of a hunk without context lines (the "+<start>,
// <count>" of its header): the Count lines from line Start (1-based). A
// hunk that only removes lines has Count 0 and sits after line Start (0:
// at the top of the file).
type Hunk struct {
	Start, Count int
}

// DiffLines is the diff head made relative to its merge base with base,
// file by file in git's order, with its hunks' places in head's files and
// without context lines (git diff -U0
// base...head; a rename as a deletion plus an addition; none of the user's
// settings that change it: an external diff, textconv, path prefixes,
// quoted non-ASCII names), leaving out the paths skip names (relative to
// the top, taken literally). nil when nothing is left.
func (c *Client) DiffLines(ctx context.Context, dir, base, head string, skip ...string) ([]FileLines, error) {
	if err := checkRange(base, head); err != nil {
		return nil, err
	}
	args := []string{"-c", "core.quotePath=false", "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--unified=0",
		"--no-renames", "--src-prefix=a/", "--dst-prefix=b/", base + "..." + head, "--"}
	for _, p := range skip {
		if p != "" {
			args = append(args, ":(top,literal,exclude)"+p)
		}
	}
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("diff -U0 %s...%s", base, head)}, args...)
	if err != nil {
		return nil, rangeErr(err, base, head)
	}
	if res.Truncated {
		return nil, fmt.Errorf("gitx: diff %s...%s: more than %d bytes", base, head, execx.MaxOutput)
	}
	files, err := parseDiffLines(string(res.Stdout))
	if err != nil {
		return nil, fmt.Errorf("gitx: diff %s...%s: %w", base, head, err)
	}
	return files, nil
}

// parseDiffLines reads a patch without context lines (git diff -U0
// --no-renames, prefixes a/ and b/). Before a file's first hunk its lines
// are headers; in its hunks every line starts with "-", "+", "\" (no newline
// at the end) or "@@" until the next "diff --git" header, so a removed "--
// note" (shown as "--- note") is content, never a header.
func parseDiffLines(patch string) ([]FileLines, error) {
	var out []FileLines
	var cur *FileLines
	inHunk := false
	for line := range strings.SplitSeq(strings.TrimSuffix(patch, "\n"), "\n") {
		if rest, ok := strings.CutPrefix(line, "diff --git "); ok {
			path, err := diffHeaderPath(rest)
			if err != nil {
				return nil, err
			}
			out = append(out, FileLines{Path: path, Status: 'M'})
			cur, inHunk = &out[len(out)-1], false
			continue
		}
		if cur == nil {
			if line == "" {
				continue
			}
			return nil, errors.New("unexpected output before the first file")
		}
		switch {
		case strings.HasPrefix(line, "@@"):
			h, err := hunkHeader(line)
			if err != nil {
				return nil, err
			}
			cur.Hunks = append(cur.Hunks, h)
			inHunk = true
		case !inHunk:
			if strings.HasPrefix(line, "new file mode ") {
				cur.Status = 'A'
			} else if strings.HasPrefix(line, "deleted file mode ") {
				cur.Status = 'D'
			}
		case strings.HasPrefix(line, "-"):
			cur.Removed = append(cur.Removed, line[1:])
		case strings.HasPrefix(line, "+"):
			cur.Added = append(cur.Added, line[1:])
		case strings.HasPrefix(line, `\`):
		default:
			return nil, errors.New("unexpected line in a hunk")
		}
	}
	return out, nil
}

// hunkHeader reads the head's side of a hunk header, "@@ -<a>[,<b>]
// +<start>[,<count>] @@[ <section>]" (a count of 1 is left out).
func hunkHeader(line string) (Hunk, error) {
	f := strings.Fields(line)
	if len(f) < 4 || f[0] != "@@" || f[3] != "@@" {
		return Hunk{}, errors.New("unexpected hunk header")
	}
	return hunkSide(f[2], "+")
}

// hunkSide reads one side of a hunk header, "<sign><start>[,<count>]".
func hunkSide(side, sign string) (Hunk, error) {
	start, count, hasCount := strings.Cut(strings.TrimPrefix(side, sign), ",")
	h := Hunk{Count: 1}
	var err error
	if h.Start, err = strconv.Atoi(start); err != nil || !strings.HasPrefix(side, sign) || h.Start < 0 {
		return Hunk{}, errors.New("unexpected hunk header")
	}
	if hasCount {
		if h.Count, err = strconv.Atoi(count); err != nil || h.Count < 0 {
			return Hunk{}, errors.New("unexpected hunk header")
		}
	}
	return h, nil
}

// diffHeaderPath is the path of a "diff --git a/<path> b/<path>" header
// without renames, rest being what follows "diff --git ": both names are
// the same path, each quoted C-style when it holds a quote, a backslash or
// a control character (core.quotePath=false).
func diffHeaderPath(rest string) (string, error) {
	if strings.HasPrefix(rest, `"`) {
		end := 1
		for end < len(rest) && rest[end] != '"' {
			if rest[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(rest) {
			return "", errors.New("unterminated quoted name")
		}
		name, err := strconv.Unquote(rest[:end+1])
		if err != nil {
			return "", fmt.Errorf("quoted name: %w", err)
		}
		if p, ok := strings.CutPrefix(name, "a/"); ok && p != "" {
			return p, nil
		}
		return "", errors.New("unexpected file header")
	}
	n := (len(rest) - len("a/ b/")) / 2
	if n <= 0 || rest[:2] != "a/" || rest[2+n:] != " b/"+rest[2:2+n] {
		return "", errors.New("unexpected file header")
	}
	return rest[2 : 2+n], nil
}

// Use is a file that names a word, and the first line that does (WordUses).
type Use struct {
	Path string
	Line int
}

// WordUses lists the files of rev that name word as a whole word, each
// with its first line that does, in git's order: one `git grep -w -F` on
// rev's tree, which reads the object store only (an uncommitted edit of the
// work tree never counts), binary files left out. word is taken literally,
// one line; nil when no file names it. rev must name a commit.
func (c *Client) WordUses(ctx context.Context, dir, rev, word string) ([]Use, error) {
	if err := checkCommit(rev); err != nil {
		return nil, err
	}
	if word == "" || strings.ContainsAny(word, "\n\x00") {
		return nil, errors.New("gitx: grep: a word must be one non-empty line")
	}
	res, err := c.git(ctx, dir, call{label: "grep -w " + rev, noExit: 1},
		"grep", "--no-recurse-submodules", "--no-color", "--line-number", "--no-column", "-I", "-o", "-z", "-w", "-F",
		"--max-count=1", "-e", word, rev, "--")
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return nil, nil // no file names it
		}
		return nil, err
	}
	if res.Truncated {
		return nil, fmt.Errorf("gitx: grep -w %s: more than %d bytes of matches", rev, execx.MaxOutput)
	}
	// Each match is "<rev>:<file> NUL <line> NUL <word> LF" (-n -o -z): -o
	// prints a line's every match, so a file can come more than once.
	var out []Use
	prefix := rev + ":"
	for rest := string(res.Stdout); rest != ""; {
		name, after, ok := strings.Cut(rest, "\x00")
		num, after, ok2 := strings.Cut(after, "\x00")
		_, tail, ok3 := strings.Cut(after, "\n")
		file, ok4 := strings.CutPrefix(name, prefix)
		n, err := strconv.Atoi(num)
		if !ok || !ok2 || !ok3 || !ok4 || file == "" || err != nil {
			return nil, fmt.Errorf("gitx: grep -w %s: unexpected output", rev)
		}
		if len(out) == 0 || out[len(out)-1].Path != file {
			out = append(out, Use{Path: file, Line: n})
		}
		rest = tail
	}
	return out, nil
}

// DirFiles lists the files directly in each of dirs (relative to the top,
// "." for the top itself) at rev, never a directory, a submodule or a file
// of a subdirectory: one `git ls-tree` of rev's tree, each file as its path
// from the top, in git's order. nil when there are none or dirs is empty.
// rev must name a commit.
func (c *Client) DirFiles(ctx context.Context, dir, rev string, dirs ...string) ([]string, error) {
	if err := checkCommit(rev); err != nil {
		return nil, err
	}
	if len(dirs) == 0 {
		return nil, nil
	}
	args := []string{"ls-tree", "-z", "--full-tree", rev, "--"}
	want := map[string]bool{}
	for _, d := range dirs {
		d = path.Clean(d)
		want[d] = true
		args = append(args, d+"/")
	}
	res, err := c.git(ctx, dir, call{label: "ls-tree " + rev}, args...)
	if err != nil {
		return nil, err
	}
	// Each entry is "<mode> SP <type> SP <oid> TAB <path>" NUL. With the
	// top among dirs, ls-tree also lists the entries of a directory it
	// walks into for another of them: only those of dirs count.
	var out []string
	for rec := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if rec == "" {
			continue
		}
		meta, file, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || file == "" {
			return nil, fmt.Errorf("gitx: ls-tree %s: unexpected entry", rev)
		}
		if f[1] == "blob" && want[path.Dir(file)] {
			out = append(out, file)
		}
	}
	return out, nil
}

// ErrFileTooLarge is FileAt's error for a file past execx.MaxOutput.
var ErrFileTooLarge = errors.New("gitx: file too large")

// FileAt is the content of file (a clean path from the top) as rev has it:
// `git cat-file blob <rev>:<file>`, the object store's bytes without
// textconv or filters, never the work tree's. A file past execx.MaxOutput
// is ErrFileTooLarge; a path rev lacks fails. rev must name a commit.
func (c *Client) FileAt(ctx context.Context, dir, rev, file string) (string, error) {
	if err := checkCommit(rev); err != nil {
		return "", err
	}
	if err := checkTopPath("cat-file", file); err != nil {
		return "", err
	}
	res, err := c.git(ctx, dir, call{label: "cat-file blob " + rev}, "cat-file", "blob", rev+":"+file)
	if err != nil {
		return "", err
	}
	if res.Truncated {
		return "", fmt.Errorf("gitx: cat-file blob %s: %w", rev, ErrFileTooLarge)
	}
	return string(res.Stdout), nil
}

// checkTopPath refuses a file that is no clean path from the top on one
// line, for command what.
func checkTopPath(what, file string) error {
	if file == "" || path.Clean(file) != file || path.IsAbs(file) || file == ".." || strings.HasPrefix(file, "../") ||
		strings.ContainsAny(file, "\n\x00") {
		return errors.New("gitx: " + what + ": the file must be a clean path from the top, one line")
	}
	return nil
}

// HasFile reports whether rev has file (a clean path from the top) as a
// file, the existence probe FileAt is not: `git ls-tree --full-tree <rev> --
// <file>` lists the path's entry, and a path rev lacks (one on disk only,
// one nowhere, a directory's) lists none, a plain no that logs nothing,
// where `cat-file blob` fails and warns. A revision dir lacks is an error.
// rev must name a commit.
func (c *Client) HasFile(ctx context.Context, dir, rev, file string) (bool, error) {
	if err := checkCommit(rev); err != nil {
		return false, err
	}
	if err := checkTopPath("ls-tree", file); err != nil {
		return false, err
	}
	res, err := c.git(ctx, dir, call{label: "ls-tree " + rev}, "ls-tree", "-z", "--full-tree", rev, "--", file)
	if err != nil {
		return false, err
	}
	// One entry, "<mode> SP <type> SP <oid> TAB <path>" NUL, for a path rev
	// has; none for one it lacks.
	for rec := range strings.SplitSeq(string(res.Stdout), "\x00") {
		meta, name, ok := strings.Cut(rec, "\t")
		if f := strings.Fields(meta); ok && name == file && len(f) == 3 && f[1] == "blob" {
			return true, nil
		}
	}
	return false, nil
}

// RemergeDiff is how merge, a merge commit, resolved its conflicts in
// paths (each taken literally from the top): `git show --remerge-diff` of
// it, the diff from git's own merge of its parents, conflict markers and
// all, to the merge as it was committed, with no commit header, no
// external diff, textconv or color, and every file as text (--text: no
// "Binary files … differ" for a NUL, a -diff attribute or the clone's
// core.bigFileThreshold); an output past execx.MaxOutput is an error, never
// a part of it. "" when the merge resolved no conflict
// there and changed nothing there that git's own merge would not have.
// git's merge here runs dir's merge drivers (a merge attribute and its
// merge.<name>.driver), so in a clone an agent's pane writes, run it in
// Isolated, where none of the clone's apply. The magnum daemon shows it
// to the operator before the y that pushes a merge it holds
// (engine.HeldMerge).
func (c *Client) RemergeDiff(ctx context.Context, dir, merge string, paths ...string) (string, error) {
	if err := checkRev("revision", merge); err != nil {
		return "", err
	}
	specs, err := literal(paths)
	if err != nil {
		return "", fmt.Errorf("gitx: show --remerge-diff: %w", err)
	}
	res, err := c.git(ctx, dir, call{label: "show --remerge-diff " + merge},
		append([]string{"show", "--remerge-diff", "--text", "--no-color", "--no-ext-diff", "--no-textconv", "--format=", merge + "^{commit}", "--"}, specs...)...)
	if err != nil {
		return "", err
	}
	if res.Truncated {
		return "", fmt.Errorf("gitx: show --remerge-diff %s: more than %d bytes", merge, execx.MaxOutput)
	}
	return string(res.Stdout), nil
}

// RemergeFiles are the files in which merge, a merge commit of two
// parents, differs from git's own merge of them, each once, in git's
// order: the files `git show --remerge-diff --name-only` lists, the
// conflicts the merge resolved and the changes it made that git's merge
// would not have, with no rename detection (a file moved names both of its
// paths). None for a merge that is git's own. A commit of another number
// of parents is refused, since --remerge-diff would list its own changes,
// and so is an output past execx.MaxOutput. git's merge here runs dir's
// merge drivers, as RemergeDiff's does: in a clone an agent's pane writes,
// run it in Isolated. The factory checks a merge of the base with it
// (factory.BaseMerge).
func (c *Client) RemergeFiles(ctx context.Context, dir, merge string) ([]string, error) {
	parents, err := c.Parents(ctx, dir, merge)
	if err != nil {
		return nil, err
	}
	if len(parents) != 2 {
		return nil, fmt.Errorf("gitx: show --remerge-diff %s: a commit of %d parents, not a merge of two", merge, len(parents))
	}
	res, err := c.git(ctx, dir, call{label: "show --remerge-diff --name-only " + merge},
		"show", "--remerge-diff", "--name-only", "-z", "--no-renames", "--no-color", "--no-ext-diff", "--format=", merge+"^{commit}", "--")
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, fmt.Errorf("gitx: show --remerge-diff %s: more than %d bytes", merge, execx.MaxOutput)
	}
	var out []string
	for p := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// PathsDiff is the diff from a to b in paths (each taken literally from
// the top): `git diff a b -- paths`, with no external diff, textconv or
// color, every file as text (--text); an output past execx.MaxOutput is an
// error, never a part of it;
// "" when the two commits do not differ there.
func (c *Client) PathsDiff(ctx context.Context, dir, a, b string, paths ...string) (string, error) {
	if err := checkRange(a, b); err != nil {
		return "", err
	}
	specs, err := literal(paths)
	if err != nil {
		return "", fmt.Errorf("gitx: diff: %w", err)
	}
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("diff %s %s", a, b)},
		append([]string{"diff", "--text", "--no-color", "--no-ext-diff", "--no-textconv", a, b, "--"}, specs...)...)
	if err != nil {
		return "", err
	}
	if res.Truncated {
		return "", fmt.Errorf("gitx: diff %s %s: more than %d bytes", a, b, execx.MaxOutput)
	}
	return string(res.Stdout), nil
}

// RefsUnder lists the refs under prefix, a path under refs/magnum/ (one
// more part at least) that ends in /: `git for-each-ref`, sorted. Any other
// prefix is refused, so no caller lists a branch or a tag through it.
func (c *Client) RefsUnder(ctx context.Context, dir, prefix string) ([]string, error) {
	dirPart, ok := strings.CutSuffix(prefix, "/")
	if !ok || !strings.HasPrefix(prefix, magnumRefs) || len(prefix) <= len(magnumRefs) {
		return nil, fmt.Errorf("gitx: refs under %q: the prefix must be a path under %s ending in /", prefix, magnumRefs)
	}
	if err := checkBranch("prefix", dirPart); err != nil {
		return nil, err
	}
	res, err := c.git(ctx, dir, call{label: "for-each-ref " + prefix}, "for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return nil, err
	}
	var out []string
	for line := range strings.SplitSeq(res.Out(), "\n") {
		if ref := strings.TrimSpace(line); strings.HasPrefix(ref, prefix) {
			out = append(out, ref)
		}
	}
	slices.Sort(out)
	return out, nil
}

// FileCommit is a commit of FileHistory with what it changes in the file.
type FileCommit struct {
	SHA   string
	Merge bool      // it has more than one parent
	At    time.Time // when it was committed
	// Status is 'M' for a commit that changes the file, 'A' for one that
	// adds it, 'D' for one that deletes it (or renames it) and 0 for one
	// that leaves it as it was.
	Status byte
	// Changes are its hunks against its first parent, without context
	// lines, in the file's order; none for a binary file or a mode change.
	Changes []LineChange
}

// LineChange is a hunk without context lines: Old's lines of the file
// before became New's after it.
type LineChange struct {
	Old, New Hunk
}

// FileHistory lists the commits of to's first-parent chain after from,
// oldest first, each with what it changes in the file at path (relative to
// the top, taken literally) against its first parent, so a merge is one
// commit with all it brought into the file: one `git log` of the object
// store. ok is false when from is not on that chain (a force push, a
// rebase, or a branch merged the other way round): what lies between them
// is unknown. The user's settings change nothing of it.
func (c *Client) FileHistory(ctx context.Context, dir, from, to, path string) (commits []FileCommit, ok bool, err error) {
	if err := checkRange(from, to); err != nil {
		return nil, false, err
	}
	if path == "" {
		return nil, false, errors.New("gitx: a file's history needs a path")
	}
	// --full-history --sparse lists every commit of the chain, those that
	// leave the file as it was too, so the oldest one's parent is seen.
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("log of a file %s..%s", from, to)},
		"-c", "log.follow=false", "log", "--first-parent", "--full-history", "--sparse", "--reverse", "--diff-merges=first-parent",
		"--format=commit %H %ct %P", "--no-show-signature", "--unified=0", "--inter-hunk-context=0", "--no-renames", "--no-color",
		"--no-ext-diff", "--no-textconv", "--src-prefix=a/", "--dst-prefix=b/", "^"+from, to, "--", ":(top,literal)"+path)
	if err != nil {
		return nil, false, err
	}
	if res.Truncated {
		return nil, false, fmt.Errorf("gitx: log of a file %s..%s: more than %d bytes", from, to, execx.MaxOutput)
	}
	commits, oldest, err := parseFileHistory(string(res.Stdout))
	if err != nil {
		return nil, false, fmt.Errorf("gitx: log of a file %s..%s: %w", from, to, err)
	}
	return commits, len(commits) == 0 || oldest == from, nil
}

// parseFileHistory reads FileHistory's log: a "commit <sha> <time>
// <parents>" line per commit, then its patch of the file, whose lines in a
// hunk start with "-", "+", "\" or "@@" as parseDiffLines says; oldest is
// the first parent of the first commit.
func parseFileHistory(log string) (out []FileCommit, oldest string, err error) {
	for line := range strings.SplitSeq(log, "\n") {
		if rest, ok := strings.CutPrefix(line, "commit "); ok {
			f := strings.Fields(rest)
			if len(f) < 2 || !isOID(f[0]) {
				return nil, "", errors.New("unexpected commit line")
			}
			sec, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil {
				return nil, "", errors.New("unexpected commit time")
			}
			if len(out) == 0 && len(f) > 2 {
				oldest = f[2]
			}
			out = append(out, FileCommit{SHA: f[0], Merge: len(f) > 3, At: time.Unix(sec, 0)})
			continue
		}
		if line == "" {
			continue
		}
		if len(out) == 0 {
			return nil, "", errors.New("unexpected output before the first commit")
		}
		cur := &out[len(out)-1]
		switch {
		case strings.HasPrefix(line, "diff --git "):
			cur.Status = 'M'
		case strings.HasPrefix(line, "new file mode "):
			cur.Status = 'A'
		case strings.HasPrefix(line, "deleted file mode "):
			cur.Status = 'D'
		case strings.HasPrefix(line, "@@"):
			ch, err := lineChange(line)
			if err != nil {
				return nil, "", err
			}
			cur.Changes = append(cur.Changes, ch)
		}
	}
	return out, oldest, nil
}

// lineChange reads both sides of a hunk header.
func lineChange(line string) (LineChange, error) {
	after, err := hunkHeader(line)
	if err != nil {
		return LineChange{}, err
	}
	before, err := hunkSide(strings.Fields(line)[1], "-")
	return LineChange{Old: before, New: after}, err
}
