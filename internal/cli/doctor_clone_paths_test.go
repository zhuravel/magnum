package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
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
