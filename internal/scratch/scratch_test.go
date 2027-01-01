package scratch

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeVolumes is a device lookup that puts each of vols (absolute paths, the
// tops of fake volumes) on a device of its own and everything else on the
// device of home's disk; a path is resolved as a string, so it need not
// exist.
func fakeVolumes(vols ...string) func(string) (uint64, error) {
	return func(path string) (uint64, error) {
		for i, v := range vols {
			if path == v || strings.HasPrefix(path, v+string(filepath.Separator)) {
				return uint64(i + 2), nil
			}
		}
		return 1, nil
	}
}

// space is a Space named name whose home is home and whose fake volumes are
// vols.
func space(name, home string, vols ...string) *Space {
	return New(name, home).WithDevice(fakeVolumes(vols...))
}

func TestAPaneOnAWorkVolumeGetsAShortFolderAtTheVolumesTop(t *testing.T) {
	s := space(Review, "/Users/alice", "/Volumes/Work")
	dir, err := s.Dir("/Volumes/Work/magnum/pools/shop/review7", "claude-review")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir, "/Volumes/Work/.ms/r/") {
		t.Fatalf("dir = %s, want it at the volume's top, /Volumes/Work/.ms/r/<id>", dir)
	}
	if len(dir) > MaxPath {
		t.Fatalf("dir %s is %d characters, more than %d", dir, len(dir), MaxPath)
	}
	again, _ := s.Dir("/Volumes/Work/magnum/pools/shop/review7", "claude-review")
	if again != dir {
		t.Fatalf("the same pane's folder moved: %s, then %s", dir, again)
	}
	other, _ := s.Dir("/Volumes/Work/magnum/pools/shop/review7", "codex-review")
	if other == dir {
		t.Fatalf("two roles share %s", dir)
	}
}

func TestAPaneOnTheHomeDiskGetsItsFolderInTheHomeFolder(t *testing.T) {
	s := space(Review, "/Users/alice", "/Volumes/Work")
	dir, err := s.Dir("/Users/alice/Projects/shop.review1", "claude-review")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir, "/Users/alice/.ms/r/") {
		t.Fatalf("dir = %s, want /Users/alice/.ms/r/<id>", dir)
	}
	top, home, err := s.VolumeTop("/Users/alice/Projects/shop.review1")
	if err != nil || !home || top != "/Users/alice" {
		t.Fatalf("VolumeTop = %s, %v, %v; want the home folder", top, home, err)
	}
}

func TestEachDaemonHasARootOfItsOwn(t *testing.T) {
	r := space(Review, "/Users/alice", "/Volumes/Work")
	f := space(Factory, "/Users/alice", "/Volumes/Work")
	rd, _ := r.Dir("/Volumes/Work/copies/shop-1", "claude-fix")
	fd, _ := f.Dir("/Volumes/Work/copies/shop-1", "claude-fix")
	if filepath.Dir(rd) != "/Volumes/Work/.ms/r" || filepath.Dir(fd) != "/Volumes/Work/.ms/f" {
		t.Fatalf("roots %s and %s, want .ms/r and .ms/f", filepath.Dir(rd), filepath.Dir(fd))
	}
	if r.Owns(fd) || f.Owns(rd) {
		t.Fatal("a daemon owns the other's folder")
	}
}

func TestAPanesEnvNamesItsFolderAndClaudeCodesTempDir(t *testing.T) {
	codex := Env("/Volumes/Work/.ms/r/abcdefgh", false)
	if codex[EnvTMPDIR] != "/Volumes/Work/.ms/r/abcdefgh" || codex[EnvDir] != codex[EnvTMPDIR] {
		t.Fatalf("codex env = %v", codex)
	}
	if _, ok := codex[EnvClaude]; ok {
		t.Fatalf("a codex pane gets %s: %v", EnvClaude, codex)
	}
	claude := Env("/Volumes/Work/.ms/r/abcdefgh", true)
	if claude[EnvClaude] != "/Volumes/Work/.ms/r/abcdefgh" || claude[EnvTMPDIR] != claude[EnvClaude] {
		t.Fatalf("claude env = %v", claude)
	}
}

// tempVolume is a fake volume in a temporary directory and a Space of name on
// it, with the home folder elsewhere.
func tempVolume(t *testing.T, name string) (vol string, s *Space) {
	t.Helper()
	base := t.TempDir()
	vol = filepath.Join(base, "vol")
	if err := os.Mkdir(vol, 0o700); err != nil {
		t.Fatal(err)
	}
	return vol, space(name, filepath.Join(base, "home"), vol)
}

// write writes data to path, making its directories.
func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ensured is a folder of s for role in a checkout on vol, made.
func ensured(t *testing.T, s *Space, vol, role string) string {
	t.Helper()
	dir, err := s.Dir(filepath.Join(vol, "slot"), role)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestEmptyingALivePanesFolderKeepsTheDirectoriesItsProcessHolds(t *testing.T) {
	vol, s := tempVolume(t, Review)
	dir := ensured(t, s, vol, "claude-review")
	session := filepath.Join(dir, "claude-501", "-Volumes-Work-slot", "0b4e7c1a-session")
	write(t, filepath.Join(session, "scratchpad", "own-head", "package.json"), "{}")
	write(t, filepath.Join(session, "scratchpad", "notes.txt"), "x")
	write(t, filepath.Join(session, "tasks", "b1.output"), "out")
	write(t, filepath.Join(dir, "own-build", "bundle.js"), "x")
	write(t, filepath.Join(dir, "spring-501", "sock"), "x")
	plain := filepath.Join(dir, "claude", "-Volumes-Work-slot", "1c2d3e4f-session", "scratchpad")
	write(t, filepath.Join(plain, "x"), "y") // a tree named claude alone
	var steps []Step
	if err := s.Empty(dir, s.Gen(dir), func(st Step) { steps = append(steps, st) }); err != nil {
		t.Fatal(err)
	}
	for _, kept := range []string{dir, filepath.Join(session, "scratchpad"), filepath.Join(session, "tasks"), plain} {
		entries, err := os.ReadDir(kept)
		if err != nil {
			t.Fatalf("%s is gone: %v", kept, err)
		}
		if kept != dir && len(entries) != 0 {
			t.Fatalf("%s still holds %v", kept, entries)
		}
	}
	for _, gone := range []string{filepath.Join(dir, "own-build"), filepath.Join(dir, "spring-501")} {
		if exists(gone) {
			t.Fatalf("%s is still there", gone)
		}
	}
	if len(steps) != 2 || steps[0].Phase != PhaseBegin || steps[1].Phase != PhaseOK || steps[1].What != WhatEmpty || steps[1].Bytes != 9 {
		t.Fatalf("steps = %+v, want begin and ok of 9 bytes", steps)
	}
	steps = nil
	if err := s.Empty(dir, s.Gen(dir), func(st Step) { steps = append(steps, st) }); err != nil || len(steps) != 0 {
		t.Fatalf("a second empty: %v, steps %+v; want none", err, steps)
	}
}

func TestRemovingARetiredPanesFolderTakesItWhole(t *testing.T) {
	vol, s := tempVolume(t, Review)
	dir := ensured(t, s, vol, "claude-review")
	write(t, filepath.Join(dir, "claude-501", "x", "y", "scratchpad", "a"), "a")
	if !s.Held(dir) {
		t.Fatal("an ensured folder is not held")
	}
	if err := s.Remove(dir, s.Gen(dir), nil); err != nil {
		t.Fatal(err)
	}
	if exists(dir) || s.Held(dir) {
		t.Fatalf("%s is still there (held %v)", dir, s.Held(dir))
	}
	if !exists(filepath.Dir(dir)) {
		t.Fatal("the root went with the folder")
	}
	if err := s.Remove(dir, s.Gen(dir), nil); err != nil {
		t.Fatalf("a second remove: %v", err)
	}
}

func TestASymlinkInARootIsRemovedAsALinkAndItsTargetStays(t *testing.T) {
	vol, s := tempVolume(t, Review)
	dir := ensured(t, s, vol, "claude-review")
	outside := filepath.Join(t.TempDir(), "keep")
	write(t, filepath.Join(outside, "precious"), "keep me")
	if err := os.Symlink(outside, filepath.Join(dir, "own-head")); err != nil {
		t.Fatal(err)
	}
	if err := s.Empty(dir, s.Gen(dir), nil); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "own-head")) || !exists(filepath.Join(outside, "precious")) {
		t.Fatalf("link there %v, target there %v; want the link gone and the target kept",
			exists(filepath.Join(dir, "own-head")), exists(filepath.Join(outside, "precious")))
	}
	link := filepath.Join(filepath.Dir(dir), "zzzzzzzz")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(link, s.Gen(link), nil); err != nil {
		t.Fatal(err)
	}
	if exists(link) || !exists(filepath.Join(outside, "precious")) {
		t.Fatal("a folder that is a symlink: its target was removed, or the link kept")
	}
}

func TestARootThatIsASymlinkIsRefused(t *testing.T) {
	vol, s := tempVolume(t, Review)
	elsewhere := filepath.Join(t.TempDir(), "r")
	write(t, filepath.Join(elsewhere, "abcdefgh", "precious"), "keep me")
	if err := os.MkdirAll(filepath.Join(vol, Top), 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(vol, Top, Review)
	if err := os.Symlink(elsewhere, root); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "abcdefgh")
	var steps []Step
	record := func(st Step) { steps = append(steps, st) }
	for name, run := range map[string]func() error{
		"empty":  func() error { return s.Empty(dir, s.Gen(dir), record) },
		"remove": func() error { return s.Remove(dir, s.Gen(dir), record) },
		"sweep":  func() error { return s.Sweep([]string{root}, nil, time.Now().Add(48*time.Hour), record) },
		"ensure": func() error { return s.Ensure(dir) },
	} {
		if err := run(); !errors.Is(err, ErrRefused) {
			t.Fatalf("%s: %v, want ErrRefused", name, err)
		}
	}
	if !exists(filepath.Join(elsewhere, "abcdefgh", "precious")) {
		t.Fatal("the symlinked root's target lost its file")
	}
	if len(steps) != 3 || slices.ContainsFunc(steps, func(st Step) bool { return st.Phase != PhaseRefused }) {
		t.Fatalf("steps = %+v, want three refusals", steps)
	}
}

func TestAPathOutsideTheSpacesRootsIsRefused(t *testing.T) {
	_, s := tempVolume(t, Review)
	outside := filepath.Join(t.TempDir(), "private", "tmp", "claude-501", "-Users-alice-x", "abcdefgh")
	write(t, filepath.Join(outside, "scratchpad", "big"), "x")
	if err := s.Remove(outside, s.Gen(outside), nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("remove: %v, want ErrRefused", err)
	}
	if err := s.Empty(outside, s.Gen(outside), nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("empty: %v, want ErrRefused", err)
	}
	if got := s.Roots([]string{outside, filepath.Join(outside, "..")}); len(got) != 0 {
		t.Fatalf("Roots = %v, want none outside .ms/r", got)
	}
	if !exists(filepath.Join(outside, "scratchpad", "big")) {
		t.Fatal("a folder outside the roots lost its file")
	}
}

// A folder of a root is a folder of the space only when its name is an id
// (8 characters of lower-case base32): anything else a root holds, a folder
// someone put there by hand, is never emptied, removed or handed out.
func TestAFolderWhoseNameIsNoIDIsNoFolderOfTheSpace(t *testing.T) {
	vol, s := tempVolume(t, Review)
	dir := ensured(t, s, vol, "claude-review")
	root := filepath.Dir(dir)
	for _, name := range []string{"Projects", "abcdefg", "abcdefghi", "ABCDEFGH", "abcdefg1", "abcd-fgh"} {
		other := filepath.Join(root, name)
		write(t, filepath.Join(other, "keep"), "keep me")
		if s.Owns(other) {
			t.Errorf("the space owns %s", other)
		}
		for what, run := range map[string]func() error{
			"remove": func() error { return s.Remove(other, s.Gen(other), nil) },
			"empty":  func() error { return s.Empty(other, s.Gen(other), nil) },
			"ensure": func() error { return s.Ensure(other) },
		} {
			if err := run(); !errors.Is(err, ErrRefused) {
				t.Errorf("%s of %s: %v, want ErrRefused", what, name, err)
			}
		}
		if !exists(filepath.Join(other, "keep")) {
			t.Fatalf("%s lost its file", other)
		}
	}
	if !s.Owns(dir) {
		t.Fatalf("the space does not own its own folder %s", dir)
	}
}

// age sets path's modification time to d before now.
func age(t *testing.T, path string, now time.Time, d time.Duration) {
	t.Helper()
	if err := os.Chtimes(path, now.Add(-d), now.Add(-d)); err != nil {
		t.Fatal(err)
	}
}

func TestTheSweepRemovesOnlyOldFoldersNoLiveSessionOrThisProcessHolds(t *testing.T) {
	vol, s := tempVolume(t, Review)
	now := time.Now()
	orphan := ensured(t, s, vol, "orphan")
	s.release(orphan) // a folder of a daemon before this one
	live := ensured(t, s, vol, "live")
	s.release(live)
	young := ensured(t, s, vol, "young")
	s.release(young)
	held := ensured(t, s, vol, "held")
	for _, d := range []string{orphan, live, young, held} {
		write(t, filepath.Join(d, "f"), "x")
	}
	for _, d := range []string{orphan, live, held} {
		age(t, d, now, 3*time.Hour)
	}
	age(t, young, now, 30*time.Minute)
	root := filepath.Dir(orphan)
	keep := func(dir string) bool { return dir == live }
	var removed []string
	if err := s.Sweep([]string{root}, keep, now, func(st Step) {
		if st.Phase == PhaseOK {
			removed = append(removed, st.Path)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{orphan}) {
		t.Fatalf("removed %v, want only the orphan %s", removed, orphan)
	}
	for _, d := range []string{live, young, held} {
		if !exists(filepath.Join(d, "f")) {
			t.Fatalf("%s lost its file", d)
		}
	}
}

func TestTheReviewDaemonsSweepLeavesTheFactorysFoldersAlone(t *testing.T) {
	vol, r := tempVolume(t, Review)
	f := space(Factory, r.home, vol)
	now := time.Now()
	rd := ensured(t, r, vol, "claude-review")
	fd := ensured(t, f, vol, "fx-writer")
	r.release(rd)
	f.release(fd)
	age(t, rd, now, 3*time.Hour)
	age(t, fd, now, 3*time.Hour)
	roots := r.Roots([]string{rd, fd})
	if !slices.Equal(roots, []string{filepath.Dir(rd)}) {
		t.Fatalf("the review daemon's roots = %v, want only %s", roots, filepath.Dir(rd))
	}
	if err := r.Sweep([]string{filepath.Dir(rd), filepath.Dir(fd)}, nil, now, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("a sweep of the factory's root: %v, want ErrRefused", err)
	}
	if exists(rd) || !exists(fd) {
		t.Fatalf("review's folder there %v, factory's there %v; want only the factory's", exists(rd), exists(fd))
	}
}

// sparse makes a file of size bytes at path without writing them.
func sparse(t *testing.T, path string, size int64) {
	t.Helper()
	write(t, path, "")
	if err := os.Truncate(path, size); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyALargeFolderAnAgentLeftInAReportFolderMayGo(t *testing.T) {
	dir := t.TempDir()
	big := ReportFloor + 1
	sparse(t, filepath.Join(dir, "own-head", "node_modules", "big.bin"), big)
	sparse(t, filepath.Join(dir, "local-round", "codex-review.md"), big) // magnum's own
	sparse(t, filepath.Join(dir, "own-probe", "out.bin"), big)           // the result names it
	write(t, filepath.Join(dir, "own-shots", "page.png"), "png")         // under the floor
	sparse(t, filepath.Join(dir, "claude-review.md"), big)               // a file at the top
	write(t, filepath.Join(dir, "codex-judge.json"), `{"environment_failures":[{"cmd":"node own-probe/check.js"}]}`)
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "own-link")); err != nil {
		t.Fatal(err)
	}
	folders, total, err := AgentFolders(dir, []string{"local-round"})
	if err != nil {
		t.Fatal(err)
	}
	if len(folders) != 1 || folders[0].Name != "own-head" || folders[0].Bytes != big {
		t.Fatalf("folders = %+v, want own-head alone, of %d bytes", folders, big)
	}
	if total < 4*big {
		t.Fatalf("total = %d, want the whole folder (at least %d)", total, 4*big)
	}
	var steps []Step
	if err := RemoveReportFolder(dir, folders[0], nil, func(st Step) { steps = append(steps, st) }); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(dir, "own-head")) {
		t.Fatal("own-head is still there")
	}
	for _, kept := range []string{"local-round", "own-probe", "own-shots", "claude-review.md", "codex-judge.json", "own-link"} {
		if !exists(filepath.Join(dir, kept)) {
			t.Fatalf("%s is gone", kept)
		}
	}
	if len(steps) != 2 || steps[1].Phase != PhaseOK || steps[1].What != WhatReport || steps[1].Path != filepath.Join(dir, "own-head") {
		t.Fatalf("steps = %+v", steps)
	}
	if err := RemoveReportFolder(dir, Folder{Name: "../x"}, nil, nil); !errors.Is(err, ErrRefused) {
		t.Fatalf("a name outside the folder: %v, want ErrRefused", err)
	}
}

// A path is in a pane folder of a root this package makes: at the top of
// its volume or in the home folder, of either daemon (Review's space finds
// the Factory's folders too), the folder itself or anything under it, and a
// path that no longer exists. A .ms/r deeper in a volume or the home
// folder, a short or long id and a relative path are no folder.
func TestFolderOfFindsThePaneFolderOfEveryRoot(t *testing.T) {
	s := space(Review, "/Users/alice", "/Volumes/Work")
	for path, want := range map[string]string{
		"/Volumes/Work/.ms/r/abcdefgh/copy/node_modules": "/Volumes/Work/.ms/r/abcdefgh",
		"/Volumes/Work/.ms/r/abcdefgh":                   "/Volumes/Work/.ms/r/abcdefgh",
		"/Volumes/Work/.ms/f/bcdefghi/tmp":               "/Volumes/Work/.ms/f/bcdefghi",
		"/Users/alice/.ms/r/cdefghij/gone/deeper":        "/Users/alice/.ms/r/cdefghij",
		"/Volumes/Work/projects/.ms/r/abcdefgh/x":        "",
		"/Users/alice/Projects/.ms/r/abcdefgh":           "",
		"/Volumes/Work/.ms/r/abcdefg/x":                  "",
		"/Volumes/Work/.ms/r/abcdefghi/x":                "",
		"/Volumes/Work/.ms/x/abcdefgh/x":                 "",
		"/Volumes/Work/projects/shop":                    "",
		"Volumes/Work/.ms/r/abcdefgh":                    "",
		"":                                               "",
	} {
		got, ok := s.FolderOf(path)
		if got != want || ok != (want != "") {
			t.Errorf("FolderOf(%q) = %q, %v; want %q", path, got, ok, want)
		}
	}
	var none *Space
	if _, ok := none.FolderOf("/Volumes/Work/.ms/r/abcdefgh"); ok {
		t.Error("a nil space found a folder")
	}
}

// Inside reads a path's text alone, so it knows a folder that is gone and one
// of another machine's volume.
func TestInsideKnowsAPanesFolderByItsPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/home/example/work/.ms/r/7rj6drhq/simplify4/copy": true,
		"/Volumes/Work/.ms/f/7rj6drhq":                     true,
		"/home/example/work/.ms/r":                         false,
		"/home/example/work/.ms/r/notanid/copy":            false,
		"/home/example/work/.ms/x/7rj6drhq":                false,
		"/home/example/r/7rj6drhq":                         false,
		"":                                                 false,
	} {
		if got := Inside(path); got != want {
			t.Errorf("Inside(%q) = %v", path, got)
		}
	}
}
