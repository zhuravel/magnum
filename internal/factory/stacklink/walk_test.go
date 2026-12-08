package stacklink

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeSource is a Source over maps and a folder per task under root.
type fakeSource struct {
	root    string
	hist    History
	histErr error
	tasks   map[int64]Task
	prs     map[int64][]PR
}

func (s *fakeSource) History(context.Context) (History, error) { return s.hist, s.histErr }
func (s *fakeSource) Dir(id int64) string                      { return filepath.Join(s.root, fmt.Sprint(id)) }
func (s *fakeSource) Task(_ context.Context, id int64) (Task, bool, error) {
	t, ok := s.tasks[id]
	return t, ok, nil
}
func (s *fakeSource) TaskPRs(_ context.Context, id int64) ([]PR, error) { return s.prs[id], nil }
func (s *fakeSource) PRTasks(_ context.Context, pr PR) ([]Task, error) {
	var out []Task
	for id, prs := range s.prs {
		if slices.ContainsFunc(prs, pr.Same) {
			out = append(out, s.tasks[id])
		}
	}
	return out, nil
}

// file writes name in task id's folder.
func (s *fakeSource) file(t *testing.T, id int64, name, text string) {
	t.Helper()
	dir := s.Dir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fiveTasks is a source of tasks 1 to 6: 2 stacked on 1 (stack.json), 1
// and 3 linked both ways in their held.json (a cycle with 2's link to 1),
// 4 linked to 3 by the history alone, and 5 with no link; 6 is gone from
// the registry but named by 4's held.json.
func fiveTasks(t *testing.T) *fakeSource {
	t.Helper()
	s := &fakeSource{root: t.TempDir(), tasks: map[int64]Task{}, prs: map[int64][]PR{}}
	for id := int64(1); id <= 5; id++ {
		s.tasks[id] = Task{ID: id, Key: Key(id, fmt.Sprintf("PR-%d", 12900+id)), Repo: "example/shop"}
	}
	s.file(t, 2, StackFile, `{"on": 1, "key": "PR-12901", "base": "a1"}`)
	s.file(t, 1, HeldFile, `[{"on": 3, "key": "PR-12903", "head": "c1"}, {"on": 2, "key": "PR-12902", "head": "", "above": true}]`)
	s.file(t, 3, HeldFile, `[{"on": 1, "key": "PR-12901", "head": "a1", "above": true}]`)
	s.file(t, 4, HeldFile, `[{"on": 6, "key": "", "head": ""}]`)
	s.hist = NewHistory([][]byte{[]byte(`{"TaskID": 4, "On": 3}`), []byte(`{"TaskID": 5, "Off": true}`), []byte(`{nope`)}, []string{"other"})
	return s
}

// The walk reaches every task the links reach, both ways and however many
// links away, each once, through a cycle, by stack.json, held.json and
// the history alike; an unstack names no pair.
func TestTheWalkReachesEveryLinkedTaskOnceBothWays(t *testing.T) {
	s := fiveTasks(t)
	for start, want := range map[int64][]int64{2: {1, 3, 4, 6}, 6: nil, 4: {6, 3, 1, 2}, 5: nil, 3: {1, 4, 2, 6}} {
		got, err := Walk(t.Context(), s, s.tasks[start])
		if err != nil {
			t.Fatalf("walk from %d: %v", start, err)
		}
		if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("walk from %d = %v, want %v", start, got, want)
		}
	}
}

// A held.json that cannot be read anywhere on the way fails the whole
// walk, naming its task, never a shorter list; so does the history.
func TestAWalkFailsAtASourceItCannotRead(t *testing.T) {
	s := fiveTasks(t)
	s.file(t, 3, HeldFile, `[{"on": `)
	_, err := Walk(t.Context(), s, s.tasks[2])
	h, ok := errors.AsType[HeldUnreadError](err)
	if !ok || h.Key != "PR-12903" || !strings.Contains(err.Error(), "PR-12903's held.json cannot be read (held.json does not parse") {
		t.Fatalf("walk = %v, want PR-12903's held.json named", err)
	}
	if _, _, err := Refs(t.Context(), s, s.tasks[2]); err == nil {
		t.Fatal("Refs took a walk that failed")
	}
	if _, err := Linked(t.Context(), &fakeSource{root: s.root, hist: s.hist, tasks: s.tasks, prs: map[int64][]PR{2: {{"example/shop", 8}}}},
		PR{"Example/Shop", 8}); err == nil {
		t.Fatal("Linked took a walk that failed")
	}
	s.file(t, 3, HeldFile, `[]`)
	s.histErr = errors.New("the registry is locked")
	if _, err := Walk(t.Context(), s, s.tasks[2]); err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("walk = %v, want the history's failure", err)
	}
}

// The stack files are read inside the task's folder (the GO review of
// 6085fd98, P3-3): a held.json that is a link out of it fails the walk
// (HeldUnreadError, as one that does not parse), and a stack.json that is
// one reads as no stack, though the files they point at would read.
func TestTheStackFilesAreReadInsideTheTaskFolder(t *testing.T) {
	s := fiveTasks(t)
	outside := t.TempDir()
	for name, text := range map[string]string{HeldFile: `[{"on": 5, "key": "PR-12905", "head": ""}]`, StackFile: `{"on": 5, "key": "PR-12905", "base": "e1"}`} {
		if err := os.WriteFile(filepath.Join(outside, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	held := filepath.Join(s.Dir(3), HeldFile)
	if err := os.Remove(held); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, HeldFile), held); err != nil {
		t.Fatal(err)
	}
	_, err := Walk(t.Context(), s, s.tasks[2])
	if _, unread := errors.AsType[HeldUnreadError](err); !unread || !strings.Contains(err.Error(), "PR-12903's held.json") {
		t.Fatalf("walk over a held.json linked out of its folder = %v, want PR-12903's held.json unread", err)
	}
	stack := filepath.Join(s.Dir(2), StackFile)
	if err := os.Remove(stack); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, StackFile), stack); err != nil {
		t.Fatal(err)
	}
	if rec, ok := ReadStack(s.Dir(2)); ok {
		t.Fatalf("a stack.json linked out of its folder reads as %+v, want no stack", rec)
	}
}

// A PR's links: its tasks, the PRs of every task the walk reaches (its own
// left out), and the marked tasks among them, PR or not.
func TestLinkedNamesThePRsAndMarksOfEveryLinkedTask(t *testing.T) {
	s := fiveTasks(t)
	s.prs[1] = []PR{{"example/shop", 7}}
	s.prs[2] = []PR{{"example/shop", 8}}
	t3 := s.tasks[3]
	t3.CodexNever = true
	s.tasks[3] = t3
	t4 := s.tasks[4]
	t4.PRNumber = 9
	s.tasks[4] = t4
	l, err := Linked(t.Context(), s, PR{"Example/Shop", 8})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Tasks) != 1 || l.Tasks[0].ID != 2 || !slices.Equal(l.PRs, []PR{{"example/shop", 7}, {"example/shop", 9}}) ||
		len(l.Marked) != 1 || l.Marked[0].Key != "PR-12903" {
		t.Fatalf("Linked = %+v", l)
	}
	if l, err := Linked(t.Context(), s, PR{"example/shop", 70}); err != nil || len(l.Tasks)+len(l.PRs)+len(l.Marked) != 0 {
		t.Fatalf("a PR the factory did not publish: %+v, %v", l, err)
	}
}

// The work of a task or a PR is every task and PR tied to it, either way
// and however many steps away: a PR's tasks, a task's PRs, and every task
// a stack links one to, each once; a task gone from the registry is walked
// by its id, a PR the factory has no task of is its work alone, and a
// link that cannot be read fails it all, never a shorter work.
func TestTheWorkOfATaskOrAPRIsEveryTaskAndPRTiedToIt(t *testing.T) {
	s := fiveTasks(t)
	s.prs[1] = []PR{{"example/shop", 7}}
	s.prs[2] = []PR{{"example/shop", 8}}
	s.prs[5] = []PR{{"Example/Shop", 8}}
	t4 := s.tasks[4]
	t4.PRNumber = 9
	s.tasks[4] = t4
	sorted := func(ids []int64) []int64 { return slices.Sorted(slices.Values(ids)) }
	for name, start := range map[string]struct {
		tasks []int64
		prs   []PR
	}{"task 5, by the PR it shares with 2": {tasks: []int64{5}}, "PR #8": {prs: []PR{{"example/shop", 8}}}, "task 4": {tasks: []int64{4}}} {
		tasks, prs, err := Work(t.Context(), s, start.tasks, start.prs)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !slices.Equal(sorted(tasks), []int64{1, 2, 3, 4, 5, 6}) || len(prs) != 3 ||
			!slices.ContainsFunc(prs, PR{"example/shop", 7}.Same) || !slices.ContainsFunc(prs, PR{"example/shop", 9}.Same) ||
			!slices.ContainsFunc(prs, PR{"example/shop", 8}.Same) {
			t.Errorf("%s: Work = %v, %v; want tasks 1 to 6 and PRs #7, #8, #9", name, tasks, prs)
		}
	}
	if tasks, prs, err := Work(t.Context(), s, []int64{6}, nil); err != nil || !slices.Equal(tasks, []int64{6}) || len(prs) != 0 {
		t.Fatalf("a task gone from the registry: %v, %v, %v; want it walked by its id", tasks, prs, err)
	}
	if tasks, prs, err := Work(t.Context(), s, nil, []PR{{"example/shop", 70}}); err != nil || len(tasks) != 0 || len(prs) != 1 {
		t.Fatalf("a PR the factory has no task of: %v, %v, %v; want the PR alone", tasks, prs, err)
	}
	s.file(t, 3, HeldFile, `[{"on": `)
	if tasks, prs, err := Work(t.Context(), s, nil, []PR{{"example/shop", 8}}); err == nil {
		t.Fatalf("Work over a held.json that cannot be read = %v, %v; want its error", tasks, prs)
	}
}
