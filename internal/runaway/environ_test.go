package runaway

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// procargs is a kern.procargs2 buffer as the kernel lays it out.
func procargs(argc int, path string, args, env []string) []byte {
	b := binary.NativeEndian.AppendUint32(nil, uint32(argc))
	b = append(b, path...)
	b = append(b, 0, 0, 0, 0)
	for _, s := range append(append([]string{}, args...), env...) {
		b = append(append(b, s...), 0)
	}
	return b
}

func TestTheMarkerIsReadFromTheArgumentArea(t *testing.T) {
	mark := "MAGNUM_SCRATCH=" + folderA
	node := []string{"node", "-e", "1"}
	for name, tc := range map[string]struct {
		buf  []byte
		want Env
		err  error
	}{
		"among others":            {procargs(3, "/bin/node", node, []string{"A=1", mark, "B=2"}), Env{Folder: folderA}, nil},
		"at the end":              {procargs(3, "/bin/node", node, []string{"A=1", mark}), Env{Folder: folderA}, nil},
		"with the pull request":   {procargs(3, "/bin/node", node, []string{mark, "MAGNUM_PR_URL=https://github.com/talkable/talkable/pull/12"}), Env{folderA, "talkable/talkable#12"}, nil},
		"a URL of something else": {procargs(3, "/bin/node", node, []string{mark, "MAGNUM_PR_URL=https://github.com/talkable/talkable/pull/12?x=secret"}), Env{Folder: folderA}, nil},
		"a value that holds =":    {procargs(3, "/bin/node", node, []string{"A=MAGNUM_SCRATCH=" + folderB, "MAGNUM_SCRATCH=/V=x/.ms/r/abcdefgh"}), Env{Folder: "/V=x/.ms/r/abcdefgh"}, nil},
		"named twice alike":       {procargs(3, "/bin/node", node, []string{mark, mark}), Env{Folder: folderA}, nil},
		"named twice apart":       {procargs(3, "/bin/node", node, []string{mark, "MAGNUM_SCRATCH=" + folderB}), Env{}, errMarkers},
		"no marker":               {procargs(3, "/bin/node", node, []string{"A=1", "XMAGNUM_SCRATCH=" + folderA, "MAGNUM_SCRATCH"}), Env{}, nil},
		"an argument only":        {procargs(3, "/usr/bin/env", []string{"env", mark, "x"}, []string{"A=1"}), Env{}, nil},
		"no environment":          {procargs(2, "/bin/sleep", []string{"sleep", "6"}, nil), Env{}, ErrHidden},
		"cut in the marker":       {[]byte(strings.TrimSuffix(string(procargs(3, "/bin/node", node, []string{"A=1", mark})), "\x00")), Env{}, nil},
		"cut in the only string":  {[]byte(strings.TrimSuffix(string(procargs(3, "/bin/node", node, []string{"A=1"})), "\x00")), Env{}, nil},
		"cut in the arguments":    {procargs(9, "/bin/node", node, []string{"A=1"}), Env{}, errArgs},
		"cut in the path":         {append(binary.NativeEndian.AppendUint32(nil, 1), "/bin/no"...), Env{}, errArgs},
		"a negative count":        {procargs(-1, "/bin/node", node, []string{mark}), Env{}, errArgs},
		"three bytes":             {[]byte{1, 0, 0}, Env{}, errArgs},
		"empty":                   {nil, Env{}, errArgs},
	} {
		if got, err := parseProcargs(tc.buf); got != tc.want || !errors.Is(err, tc.err) || (tc.err == nil && err != nil) {
			t.Errorf("%s: %+v, %v; want %+v, %v", name, got, err, tc.want, tc.err)
		}
	}
}

// No buffer, however broken, makes the parser panic.
func FuzzTheArgumentAreaParser(f *testing.F) {
	f.Add(procargs(2, "/bin/node", []string{"node", "x"}, []string{"MAGNUM_SCRATCH=" + folderA}))
	f.Fuzz(func(_ *testing.T, b []byte) { _, _ = parseProcargs(b) })
}

func TestOnlyAScratchFoldersShapeIsAMarker(t *testing.T) {
	for dir, want := range map[string]bool{
		folderA: true, folderB: true,
		"": false, "/": false, "/Volumes/Work/.ms/r": false, "/Volumes/Work/.ms/x/abcdefgh": false, "/Volumes/Work/ms/r/abcdefgh": false,
		"/Volumes/Work/.ms/r/abcdefg": false, "/Volumes/Work/.ms/r/ABCDEFGH": false, "/Volumes/Work/.ms/r/abcdefgh/": false,
		"/Volumes/Work/.ms/r/abcdefgh/x": false, "/Volumes/Work/.ms/r/../r/abcdefgh": false, ".ms/r/abcdefgh": false,
	} {
		if got := isFolder(dir); got != want {
			t.Errorf("isFolder(%q) = %v, want %v", dir, got, want)
		}
	}
}

// Linux's reader on a made-up /proc: a name that holds parentheses and
// spaces, a stopped process, a zombie, a pid that ended (no stat file).
func TestLinuxReadsTheTableAndTheMarkerFromProc(t *testing.T) {
	root := t.TempDir()
	put := func(pid, name, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, pid), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, pid, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rest := " 5000 0 -1 4194304 1 0 0 0 1 1 0 0 20 0 1 0 777 1 1\n" // session … starttime (field 22) …
	put("5001", "stat", "5001 (a) b (c)) S 1 5000"+rest)
	put("5001", "environ", "A=1\x00MAGNUM_SCRATCH="+folderA+"\x00")
	put("5002", "stat", "5002 (node) T 5001 5000"+rest)
	put("5002", "environ", "")
	put("5003", "stat", "5003 (node) Z 5001 6000"+rest)
	put("self", "stat", "not a pid")
	if err := os.Mkdir(filepath.Join(root, "5004"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := procfs{root: root}
	table, err := r.Table()
	if err != nil || len(table) != 3 {
		t.Fatalf("table %+v, %v; want 3 processes", table, err)
	}
	g, err := r.Group(5000)
	if err != nil || len(g) != 2 {
		t.Fatalf("group %+v, %v; want 2 members", g, err)
	}
	for _, p := range table {
		want := map[int]Proc{
			5001: {PID: 5001, PPID: 1, PGID: 5000, UID: os.Getuid(), Start: 777, Name: "a) b (c)"},
			5002: {PID: 5002, PPID: 5001, PGID: 5000, UID: os.Getuid(), Start: 777, Stopped: true, Name: "node"},
			5003: {PID: 5003, PPID: 5001, PGID: 6000, UID: os.Getuid(), Start: 777, Zombie: true, Name: "node"},
		}[p.PID]
		if p != want {
			t.Errorf("process %+v, want %+v", p, want)
		}
	}
	if e, err := r.Env(5001); err != nil || e.Folder != folderA {
		t.Errorf("Env = %+v, %v", e, err)
	}
	if _, err := r.Env(5002); !errors.Is(err, errEmpty) || errors.Is(err, ErrHidden) {
		t.Errorf("an empty environment on Linux, which hides none: %v, want errEmpty", err)
	}
	if _, err := r.Env(5003); err == nil {
		t.Error("an environment that cannot be read gave no error")
	}
}
