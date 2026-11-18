package gitx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// carryFixture is a clone where the fixer's held commit (held) and someone
// else's push (theirs, other, binary) start from one base: f.txt has 20
// numbered lines, other.txt one, image.bin three bytes.
type carryFixture struct {
	*fixture
	dir, base string
}

func newCarryFixture(t *testing.T) carryFixture {
	t.Helper()
	fx := newFixture(t)
	dir := fx.clone
	var lines strings.Builder
	for i := range 20 {
		lines.WriteString("line " + string(rune('a'+i)) + "\n")
	}
	fx.write(dir, "f.txt", lines.String())
	fx.write(dir, "other.txt", "other\n")
	fx.write(dir, "image.bin", "\x00\x01\x02")
	fx.git(dir, "add", ".")
	fx.git(dir, "commit", "--quiet", "-m", "the base")
	return carryFixture{fixture: fx, dir: dir, base: fx.git(dir, "rev-parse", "HEAD")}
}

// on commits, on a detached HEAD at from, the files as given and returns
// the commit.
func (f carryFixture) on(from string, files map[string]string) string {
	f.t.Helper()
	f.git(f.dir, "switch", "--quiet", "--detach", from)
	for rel, content := range files {
		f.write(f.dir, rel, content)
	}
	f.git(f.dir, "add", ".")
	f.git(f.dir, "commit", "--quiet", "-m", "a change")
	return f.git(f.dir, "rev-parse", "HEAD")
}

// line rewrites line n (1-based) of f.txt at commit rev to text.
func (f carryFixture) line(rev string, n int, text string) string {
	f.t.Helper()
	lines := strings.Split(f.git(f.dir, "show", rev+":f.txt"), "\n")
	lines[n-1] = text
	return strings.Join(lines, "\n") + "\n"
}

// merge is the merge of held and theirs that IsolatedWrite makes.
func (f carryFixture) merge(held, theirs string) string {
	f.t.Helper()
	ctx := context.Background()
	var merge string
	if err := f.c.IsolatedWrite(ctx, f.dir, func(iso string) error {
		tree, conflicts, err := f.c.MergeTree(ctx, iso, held, theirs)
		if err != nil || len(conflicts) > 0 {
			f.t.Fatalf("MergeTree = %v, %v", conflicts, err)
		}
		merge, err = f.c.CommitTree(ctx, iso, tree, []string{held, theirs}, "Merge", Signature{Name: "fixer", Email: "fixer@example.com"})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return merge
}

// patchID is ChangePatchID's answer, which must not fail.
func (f carryFixture) patchID(base, head string) string {
	f.t.Helper()
	id, err := f.c.ChangePatchID(context.Background(), f.dir, base, head)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// The carry's patch rule (fix_carry.go): the fixer's change on the PR's
// moved head, from that head to the merge, is the same patch as the change
// the local round reviewed when someone else's push touched another file,
// and another when it changed a line within the diff's three lines of
// context (the mutant --unified=0 calls it the same); two changes of one
// binary file to other bytes are two patches (--binary: the diff holds
// the bytes, whatever a git's patch-id makes of "Binary files differ").
func TestChangePatchIDTellsTheSameChangeOnAMovedHead(t *testing.T) {
	f := newCarryFixture(t)
	held := f.on(f.base, map[string]string{"f.txt": f.line(f.base, 10, "line j fixed")})
	reviewed := f.patchID(f.base, held)
	if reviewed == "" {
		t.Fatal("no patch id of the fixer's change")
	}

	other := f.on(f.base, map[string]string{"other.txt": "someone else's\n"})
	if got := f.patchID(other, f.merge(held, other)); got != reviewed {
		t.Errorf("a push of another file: the fixer's change on it has id %s, want the reviewed %s", got, reviewed)
	}
	near := f.on(f.base, map[string]string{"f.txt": f.line(f.base, 12, "line l moved")})
	if got := f.patchID(near, f.merge(held, near)); got == reviewed {
		t.Errorf("a push of a line two below the fixer's: the fixer's change on it has the reviewed id %s, want another", got)
	}

	one := f.on(f.base, map[string]string{"image.bin": "\x00\x01\x03"})
	two := f.on(f.base, map[string]string{"image.bin": "\x00\x01\x04"})
	if a, b := f.patchID(f.base, one), f.patchID(f.base, two); a == "" || a == b {
		t.Errorf("two changes of a binary file have ids %q and %q, want two", a, b)
	}
	if got := f.patchID(one, one); got != "" {
		t.Errorf("no change has id %q, want none", got)
	}
}

// IsolatedWrite's merge is in the clone's objects once it returns, as a
// checkout that switches to it needs, and no merge driver or attribute of
// the clone's ran for it (a merge in the checkout runs the drivers that the
// fixer's pane can write); the clone's objects stay when the repository
// goes.
func TestIsolatedWriteLeavesItsMergeInTheClonesObjects(t *testing.T) {
	f := newCarryFixture(t)
	marker := filepath.Join(t.TempDir(), "driver-ran")
	if err := os.WriteFile(filepath.Join(f.commonDir(f.dir), "info", "attributes"), []byte("f.txt merge=evil\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.git(f.dir, "config", "merge.evil.driver", "touch "+marker+"; false")
	held := f.on(f.base, map[string]string{"f.txt": f.line(f.base, 2, "line b fixed")})
	theirs := f.on(f.base, map[string]string{"f.txt": f.line(f.base, 18, "line r theirs")})
	merge := f.merge(held, theirs)
	if got := f.git(f.dir, "cat-file", "-t", merge); got != "commit" {
		t.Fatalf("the clone has %s as %q, want the merge commit", merge, got)
	}
	if got := f.git(f.dir, "log", "-1", "--format=%P", merge); got != held+" "+theirs {
		t.Errorf("the merge's parents are %q, want the held head and theirs", got)
	}
	f.git(f.dir, "switch", "--quiet", "--detach", merge)
	if got := f.git(f.dir, "show", "HEAD:f.txt"); !strings.Contains(got, "line b fixed") || !strings.Contains(got, "line r theirs") {
		t.Errorf("the checkout at the merge has f.txt %q, want both sides", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the clone's merge driver ran in IsolatedWrite")
	}
	if _, err := os.Stat(filepath.Join(f.commonDir(f.dir), "objects")); err != nil {
		t.Errorf("the clone's objects after the repository went: %v", err)
	}
}

// IsolatedWrite's repository has no refs, and its objects are the clone's:
// a gc or a prune there would take every object only the clone's refs
// reach for unreachable. Its config, as git reads it there, turns every
// automatic gc and maintenance off and keeps unreachable objects from any
// gc's prune, and the clone's objects stay after a `git gc --auto` there.
// Mutant: no config written.
func TestIsolatedWriteTurnsGcAndMaintenanceOff(t *testing.T) {
	f := newCarryFixture(t)
	held := f.on(f.base, map[string]string{"other.txt": "held\n"})
	want := map[string]string{"gc.auto": "0", "gc.pruneExpire": "never", "maintenance.auto": "false"}
	ctx := context.Background()
	if err := f.c.IsolatedWrite(ctx, f.dir, func(iso string) error {
		for key, value := range want {
			res, err := f.r.Run(ctx, gitCommand(iso, call{label: "config"}, []string{"config", "--get", key}))
			if got := strings.TrimSpace(string(res.Stdout)); err != nil || got != value {
				t.Errorf("git config %s in IsolatedWrite's repository = %q, %v; want %q", key, got, err, value)
			}
		}
		_, err := f.r.Run(ctx, gitCommand(iso, call{label: "gc", mutates: true}, []string{"gc", "--auto", "--quiet"}))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := f.git(f.dir, "cat-file", "-t", held); got != "commit" {
		t.Errorf("the clone has %s as %q after a gc in IsolatedWrite's repository, want the commit", held, got)
	}
}
