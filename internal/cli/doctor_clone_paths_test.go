package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// clonePathsFixture is a clone_root with a folder widget (a git repository
// whose origin is origin; none when origin is "") and the watches given.
func clonePathsFixture(t *testing.T, origin string, owners ...string) (doctorDeps, string) {
	t.Helper()
	root := t.TempDir()
	clone := filepath.Join(root, "widget")
	if err := os.MkdirAll(filepath.Join(clone, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	for _, o := range owners {
		cfg.Watches = append(cfg.Watches, config.Watch{Owner: o, Include: []string{"widget"}, CloneRoot: root})
	}
	run := &execx.Fake{}
	if origin != "" {
		run.Rules = append(run.Rules, daemonRuleOK([]string{"git", "-C", clone, "remote", "get-url"}, origin+"\n"))
	} else {
		run.Rules = append(run.Rules, daemonRuleExit([]string{"git", "-C", clone, "remote", "get-url"}, 2, "error: No such remote 'origin'\n"))
	}
	return doctorDeps{Config: cfg, Run: run}, clone
}

// Two watches whose clone_root is one folder map their repositories of one
// name to one clone, which never serves two: doctor warns, naming both, the
// path and the clone_root, with the fix; one repository there passes.
func TestDoctorWarnsAboutTwoRepositoriesThatMapToOneClonePath(t *testing.T) {
	d, clone := clonePathsFixture(t, "git@github.com:zhuravel/widget.git", "zhuravel", "example")
	cs := doctorClonePaths(context.Background(), d)
	c := doctorByName(cs)["clone path "+inspTilde(clone)]
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "zhuravel/widget and example/widget map to one clone path, "+inspTilde(clone)) ||
		!strings.Contains(c.Detail, "clone_root "+inspTilde(filepath.Dir(clone))) {
		t.Fatalf("clone path = %+v (all %+v)", c, cs)
	}
	if !strings.Contains(c.Fix, "a clone_root of its own") || !strings.Contains(c.Fix, "exclude one of the repositories") {
		t.Fatalf("fix = %q", c.Fix)
	}
	if len(cs) != 1 {
		t.Fatalf("checks = %+v, want the one WARN", cs)
	}

	d, _ = clonePathsFixture(t, "git@github.com:zhuravel/widget.git", "zhuravel")
	cs = doctorClonePaths(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorPass || cs[0].Name != "clone paths" {
		t.Fatalf("one repository: %+v", cs)
	}
}

// doctor runs the per-PR clone step's own origin check on the folder a round
// of the repository would take, so you see a refusal before a round fails:
// every form of the repository's GitHub URL passes, another repository's and
// a folder with no origin warn in the check's words, with its fix.
func TestDoctorRunsTheCloneStepsOriginCheck(t *testing.T) {
	for _, tc := range []struct {
		origin string
		want   string // "" passes
		fix    string
	}{
		{"https://github.com/zhuravel/widget.git", "", ""},
		{"https://github.com/zhuravel/widget", "", ""},
		{"git@github.com:zhuravel/widget.git", "", ""},
		{"git@github.com:Zhuravel/WIDGET", "", ""},
		{"https://github.com/alice/widget.git", "is the clone of alice/widget, not of zhuravel/widget", "a clone_root of its own"},
		{"", "has no origin, so it is no clone of zhuravel/widget", "remote add origin https://github.com/zhuravel/widget.git"},
	} {
		d, _ := clonePathsFixture(t, tc.origin, "zhuravel")
		cs := doctorClonePaths(context.Background(), d)
		c, warned := doctorByName(cs)["clone origin zhuravel/widget"]
		switch {
		case tc.want == "" && (warned || len(cs) != 1 || cs[0].Status != doctorPass):
			t.Errorf("origin %q: %+v, want a PASS", tc.origin, cs)
		case tc.want != "" && (c.Status != doctorWarn || !strings.Contains(c.Detail, tc.want) || !strings.Contains(c.Fix, tc.fix)):
			t.Errorf("origin %q: %+v, want a WARN saying %q with %q", tc.origin, c, tc.want, tc.fix)
		}
	}
}

// A round fetches a PR's head into the main clone of its worktree. Four
// repositories recorded another folder as their main clone for five weeks
// (an older clone_root's), and nothing said so: doctor warns of a per-PR
// repository whose recorded main clone is not its worktrees' main clone,
// naming both folders, what it costs and the fix. A removed worktree, a
// pool's repository and a recorded clone that is the worktrees' own (in any
// spelling) warn of nothing.
func TestDoctorWarnsOfARecordedCloneThatIsNotTheSlotsMainClone(t *testing.T) {
	ctx := context.Background()
	fixture := func(t *testing.T, recorded func(clone string) string, mains func(clone string) []string) (doctorDeps, string) {
		t.Helper()
		d, clone := clonePathsFixture(t, "git@github.com:zhuravel/widget.git", "zhuravel")
		d.Store = storetest.Open(t, filepath.Join(t.TempDir(), "magnum.db"))
		repo := store.Repo{NodeID: "R_widget", Owner: "zhuravel", Name: "widget", WatchOwner: "zhuravel", Mode: store.RepoModePerPR}
		if r := recorded(clone); r != "" {
			repo.ClonePath = new(r)
		}
		if _, err := d.Store.UpsertRepo(ctx, repo); err != nil {
			t.Fatal(err)
		}
		for i, main := range mains(clone) {
			name := "zhuravel/widget#" + string(rune('7'+i))
			if _, err := d.Store.CreateSlot(ctx, store.Slot{Name: name, RepoFullName: "zhuravel/widget", Kind: store.SlotKindPerPR,
				Path: filepath.Join(main+"__worktrees", "pr-"+string(rune('7'+i))), MainClone: main, State: store.SlotFree}); err != nil {
				t.Fatal(err)
			}
		}
		return d, clone
	}
	one := func(clone string) []string { return []string{clone} }
	elsewhere := filepath.Join(t.TempDir(), "widget") // a repository still, as the folder of an older clone_root is
	if err := os.MkdirAll(filepath.Join(elsewhere, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	const name = "recorded clone zhuravel/widget"

	// The recorded folder is outside clone_root and the worktrees' clone is under it: the daemon heals it.
	d, clone := fixture(t, func(string) string { return elsewhere }, func(clone string) []string { return []string{clone, clone} })
	cs := doctorClonePaths(ctx, d)
	c := doctorByName(cs)[name]
	wantDetail := "the registry records " + inspTilde(elsewhere) + " as the main clone of zhuravel/widget, but its 2 worktrees are of " +
		inspTilde(clone) + ": a PR that holds no worktree is read in the recorded clone, where no round fetches its head"
	wantFix := "nothing to do while the review daemon runs (`magnum status`): its next poll of zhuravel/widget records " + inspTilde(clone) +
		", the clone under clone_root " + inspTilde(filepath.Dir(clone))
	if c.Status != doctorWarn || c.Detail != wantDetail || c.Fix != wantFix {
		t.Fatalf("recorded clone = %+v\nwant a WARN saying %q\nwith the fix %q (all %+v)", c, wantDetail, wantFix, cs)
	}
	if ok := doctorByName(cs)["clone paths"]; ok.Status != doctorPass || len(cs) != 2 {
		t.Fatalf("checks = %+v, want the clone paths' PASS beside the WARN", cs)
	}

	// The worktrees' clone is outside clone_root: the worktrees, or the watch's clone_root, are the fix.
	d, clone = fixture(t, func(clone string) string { return clone }, func(string) []string { return []string{elsewhere} })
	c = doctorByName(doctorClonePaths(ctx, d))[name]
	wantDetail = "the registry records " + inspTilde(clone) + " as the main clone of zhuravel/widget, but its worktree zhuravel/widget#7 is of " +
		inspTilde(elsewhere) + ": a PR that holds no worktree is read in the recorded clone, where no round fetches its head"
	wantFix = "remove the worktrees (`magnum cleanup --slot <name> --remove`): the next rounds make theirs of the clone found under clone_root " +
		inspTilde(filepath.Dir(clone)) + " of watch zhuravel; to keep the worktrees' clone, set that clone_root to " + inspTilde(filepath.Dir(elsewhere)) + " instead"
	if c.Status != doctorWarn || c.Detail != wantDetail || c.Fix != wantFix {
		t.Fatalf("recorded clone = %+v\nwant a WARN saying %q\nwith the fix %q", c, wantDetail, wantFix)
	}

	// Both are under clone_root, and the worktrees are of the clone the rounds find there: the poll keeps a
	// recorded repository under the root, and new worktrees would be of the found clone again, so the
	// recorded folder is the fix.
	secondClone := func(clone string) string {
		second := filepath.Join(filepath.Dir(clone), "zhuravel-widget")
		if err := os.MkdirAll(filepath.Join(second, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		return second
	}
	d, clone = fixture(t, secondClone, one)
	c = doctorByName(doctorClonePaths(ctx, d))[name]
	root := inspTilde(filepath.Dir(clone))
	wantFix = "move " + inspTilde(filepath.Join(filepath.Dir(clone), "zhuravel-widget")) + " out of clone_root " + root +
		", or remove it: the review daemon keeps a recorded repository under that root, and once the folder is gone its next poll of zhuravel/widget records " +
		inspTilde(clone) + ", the clone it finds there"
	if c.Status != doctorWarn || c.Fix != wantFix {
		t.Fatalf("two clones under clone_root, the worktrees of the found one: %+v\nwant a WARN with the fix %q", c, wantFix)
	}

	// The worktrees are of a second clone right in clone_root, which is not the one the poll finds there:
	// the poll records the found one, never theirs, so the worktrees are the fix.
	d, clone = fixture(t, func(string) string { return elsewhere }, func(clone string) []string { return []string{secondClone(clone)} })
	c = doctorByName(doctorClonePaths(ctx, d))[name]
	wantFix = "remove the worktrees (`magnum cleanup --slot <name> --remove`): the next rounds make theirs of the clone found under clone_root " +
		inspTilde(filepath.Dir(clone)) + " of watch zhuravel"
	if c.Status != doctorWarn || c.Fix != wantFix {
		t.Fatalf("worktrees of a clone under clone_root that the poll does not find: %+v\nwant a WARN with the fix %q", c, wantFix)
	}

	// No recorded clone at all, with worktrees of one: the same warning.
	d, clone = fixture(t, func(string) string { return "" }, one)
	c = doctorByName(doctorClonePaths(ctx, d))[name]
	wantDetail = "the registry records no main clone of zhuravel/widget, but its worktree zhuravel/widget#7 is of " + inspTilde(clone) +
		": a PR that holds no worktree has no clone to be read in"
	if c.Status != doctorWarn || c.Detail != wantDetail || !strings.HasPrefix(c.Fix, "nothing to do while the review daemon runs") {
		t.Fatalf("no recorded clone = %+v\nwant a WARN saying %q, which the daemon heals", c, wantDetail)
	}

	// Nothing to warn of.
	for what, quiet := range map[string]func(t *testing.T) doctorDeps{
		"the recorded clone is the worktrees'": func(t *testing.T) doctorDeps {
			t.Helper()
			d, _ := fixture(t, func(clone string) string { return clone + string(filepath.Separator) }, one)
			return d
		},
		"no worktree": func(t *testing.T) doctorDeps {
			t.Helper()
			d, _ := fixture(t, func(string) string { return elsewhere }, func(string) []string { return nil })
			return d
		},
		"a removed worktree": func(t *testing.T) doctorDeps {
			t.Helper()
			d, _ := fixture(t, func(clone string) string { return clone }, func(string) []string { return []string{elsewhere} })
			sl, err := d.Store.SlotByName(ctx, "zhuravel/widget#7")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.Store.DB().ExecContext(ctx, "UPDATE slots SET state = ? WHERE id = ?", store.SlotRemoved, sl.ID); err != nil {
				t.Fatal(err)
			}
			return d
		},
		"a pool's repository": func(t *testing.T) doctorDeps {
			t.Helper()
			d, clone := fixture(t, func(string) string { return elsewhere }, one)
			d.Config.Pools = []config.Pool{{Repo: "zhuravel/widget", MainClone: clone}}
			return d
		},
	} {
		if c, warned := doctorByName(doctorClonePaths(ctx, quiet(t)))[name]; warned {
			t.Errorf("%s: %+v, want no warning", what, c)
		}
	}
}

// The fix line says what the poll does with a recorded clone, so the doctor
// tells a folder under a clone_root as the poll does (the engine's dirUnder):
// as written or with symlinks resolved, in the letter case given. It
// lower-cased both, and took a recorded folder spelled in another case for
// one the poll keeps, which the poll replaces with the clone it finds.
func TestDoctorTellsAFolderUnderTheCloneRootAsThePollDoes(t *testing.T) {
	for _, tc := range []struct {
		dir, root string
		want      bool
	}{
		{"/clones/widget", "/clones", true},
		{"/clones/widget/", "/clones/", true},
		{"/clones/team/widget", "/clones", true},
		{"/clones", "/clones", true},
		{"/Clones/widget", "/clones", false},
		{"/clones/widget", "/CLONES", false},
		{"/clones-old/widget", "/clones", false},
		{"/widget", "/clones", false},
		{"", "/clones", false},
		{"/clones/widget", "", false},
	} {
		if got := doctorUnder(tc.dir, tc.root); got != tc.want {
			t.Errorf("doctorUnder(%q, %q) = %v, want %v", tc.dir, tc.root, got, tc.want)
		}
	}
}
