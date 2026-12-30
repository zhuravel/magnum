package scratch

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// keepRig is a space with one agent's folder in it, and a report folder.
func keepRig(t *testing.T) (sp *Space, dir, reports string, write func(name, text string, at time.Time)) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sp = New(Review, home)
	if dir, err = sp.Dir(filepath.Join(home, "work", "example.review1"), "codex-judge"); err != nil {
		t.Fatal(err)
	}
	if err := sp.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	reports = t.TempDir()
	return sp, dir, reports, func(name, text string, at time.Time) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

func asIs(s string) string { return s }

// Keep takes an agent's own small text files, the newest first, and nothing
// else: no dotfile, no install, no binary, no large file, nothing behind a
// symlink, and of a checkout only what was written after it.
func TestKeepTakesAnAgentsOwnSmallTextFiles(t *testing.T) {
	sp, dir, reports, write := keepRig(t)
	now := time.Now()
	write("ab-review.x1/first_view_spec.rb", "it { }\n", now.Add(-time.Minute))
	write("ab-review.x1/notes.md", "token abc\n", now)
	write("old.txt", "old\n", now.Add(-time.Hour))
	write(".env", "SECRET=1\n", now)
	write("node_modules/a/index.js", "x\n", now)
	write("page.png", "\x89PNG\x00", now)
	write("big.log", strings.Repeat("x", KeepFile+1), now)
	write("tree/.git", "gitdir: /somewhere\n", now.Add(-30*time.Minute))
	write("tree/app/models/order.rb", "class Order; end\n", now.Add(-30*time.Minute+10*time.Second))
	write("tree/spec/probe_spec.rb", "probe\n", now.Add(-10*time.Minute))
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dir, "linked")); err != nil {
		t.Fatal(err)
	}
	kept, err := sp.Keep(dir, reports, "files", time.Time{}, func(s string) string { return strings.ReplaceAll(s, "abc", "<redacted>") })
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ab-review.x1/notes.md", "ab-review.x1/first_view_spec.rb", "tree/spec/probe_spec.rb", "old.txt"}; !slices.Equal(kept.Files, want) {
		t.Fatalf("kept %q, want %q", kept.Files, want)
	}
	b, err := os.ReadFile(filepath.Join(reports, "files", "ab-review.x1", "notes.md"))
	if err != nil || string(b) != "token <redacted>\n" {
		t.Errorf("notes.md = %q, %v", b, err)
	}
	fi, err := os.Stat(filepath.Join(reports, "files", "ab-review.x1", "first_view_spec.rb"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the copy's mode = %v, %v, want 0600", fi.Mode(), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.txt")); err != nil {
		t.Errorf("the agent's own file is gone: %v", err)
	}
}

// The copy stays within its limits, the newest files first.
func TestKeepStaysWithinItsLimits(t *testing.T) {
	sp, dir, reports, write := keepRig(t)
	now := time.Now()
	for i := range KeepFiles + 5 {
		write("n"+string(rune('a'+i/26))+string(rune('a'+i%26))+".txt", "x\n", now.Add(-time.Duration(i)*time.Minute))
	}
	kept, err := sp.Keep(dir, reports, "files", time.Time{}, asIs)
	if err != nil || len(kept.Files) != KeepFiles || kept.Files[0] != "naa.txt" {
		t.Fatalf("kept %d files from %q, %v, want the %d newest", len(kept.Files), kept.Files[0], err, KeepFiles)
	}
	for i := range 12 {
		write("big"+string(rune('a'+i))+".txt", strings.Repeat("y", KeepFile), now.Add(time.Duration(i)*time.Second))
	}
	kept, err = sp.Keep(dir, reports, "again", time.Time{}, asIs)
	if err != nil || kept.Bytes > KeepTotal {
		t.Fatalf("kept %d bytes, %v, want at most %d", kept.Bytes, err, KeepTotal)
	}
}

// A folder with nothing to keep, or none at all, makes no copy; a path that
// is no folder of the space's is refused; a copy that is there already is
// never written over.
func TestKeepMakesNoFolderForNothing(t *testing.T) {
	sp, dir, reports, write := keepRig(t)
	if kept, err := sp.Keep(dir, reports, "files", time.Time{}, asIs); err != nil || len(kept.Files) != 0 {
		t.Fatalf("an empty folder: %+v, %v", kept, err)
	}
	write("shot.png", "\x00", time.Now())
	if kept, err := sp.Keep(dir, reports, "files", time.Time{}, asIs); err != nil || len(kept.Files) != 0 {
		t.Fatalf("a folder without text: %+v, %v", kept, err)
	}
	if _, err := os.Lstat(filepath.Join(reports, "files")); !os.IsNotExist(err) {
		t.Errorf("a folder was made for nothing: %v", err)
	}
	if _, err := sp.Keep(reports, reports, "files", time.Time{}, asIs); !errors.Is(err, ErrRefused) {
		t.Errorf("a folder outside the space: %v, want ErrRefused", err)
	}
	write("a.txt", "a\n", time.Now())
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(reports, "files")); err != nil {
		t.Fatal(err)
	}
	if _, err := sp.Keep(dir, reports, "files", time.Time{}, asIs); err == nil {
		t.Error("a planted symlink was written through")
	}
	if left, _ := os.ReadDir(elsewhere); len(left) != 0 {
		t.Errorf("wrote %d files behind the symlink", len(left))
	}
}

// An agent owns its folder and can put a link in its place: one to another
// session's folder is not followed.
func TestKeepRefusesAFolderThatIsALink(t *testing.T) {
	sp, dir, reports, write := keepRig(t)
	write("mine.md", "x\n", time.Now())
	other := filepath.Join(filepath.Dir(dir), "other")
	if err := os.Rename(dir, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", dir); err != nil {
		t.Fatal(err)
	}
	if kept, err := sp.Keep(dir, reports, "refused-files", time.Time{}, asIs); !errors.Is(err, ErrRefused) || len(kept.Files) != 0 {
		t.Fatalf("Keep = %+v, %v, want a refusal", kept, err)
	}
}

// A read takes a regular file alone and never waits on a FIFO; a write
// replaces a link instead of what it names.
func TestReportFilesAreReadAndWrittenAsThemselves(t *testing.T) {
	dir := t.TempDir()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte("finding\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("report.md", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.md"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := ReadRegular(r, "report.md", 8); err != nil || string(b) != "finding\n" {
		t.Errorf("ReadRegular = %q, %v", b, err)
	}
	for _, name := range []string{"link.md", "pipe.md"} {
		if _, err := ReadRegular(r, name, 8); !errors.Is(err, ErrNotRegular) {
			t.Errorf("ReadRegular(%s) = %v", name, err)
		}
	}
	if _, err := ReadRegular(r, "report.md", 7); !errors.Is(err, ErrNotRegular) {
		t.Errorf("a file over the limit: %v", err)
	}
	if err := WriteNew(r, "link.md", []byte("new\n")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "report.md")); string(b) != "finding\n" {
		t.Errorf("the file the link named = %q", b)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "link.md")); err != nil || fi.Mode() != 0o600 {
		t.Errorf("the new file = %v, %v", fi.Mode(), err)
	}
}

// A folder a tidy could not empty still holds an earlier round's files, or
// another pull request's: only what this round wrote is copied, a checkout
// from before it included.
func TestKeepLeavesWhatWasThereBeforeTheRound(t *testing.T) {
	sp, dir, reports, write := keepRig(t)
	began := time.Now().Add(-time.Hour)
	write("another-prs.md", "x\n", began.Add(-time.Minute))
	write("tree/.git", "gitdir: /somewhere\n", began.Add(-3*time.Hour))
	write("tree/old_probe.rb", "x\n", began.Add(-time.Hour))
	write("tree/new_probe.rb", "x\n", began.Add(time.Minute))
	write("notes.md", "x\n", began.Add(2*time.Minute))
	kept, err := sp.Keep(dir, reports, "refused-files", began, asIs)
	if err != nil || !slices.Equal(kept.Files, []string{"notes.md", "tree/new_probe.rb"}) {
		t.Fatalf("Keep = %+v, %v", kept, err)
	}
}
