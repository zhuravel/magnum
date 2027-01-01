package slots

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	installJS  = "pnpm install --frozen-lockfile"
	installExt = "[ ! -f ext/pnpm-lock.yaml ] || pnpm -C ext install --frozen-lockfile"
	buildJS    = "pnpm exec webpack --mode development"
)

// fakePnpm makes h's pool one that installs JavaScript packages and builds
// with them. An install writes a package where none is, as pnpm does, and
// looks at none that is there; the build fails as long as broken says so.
func (h *harness) fakePnpm(broken func(dir string) bool) {
	h.pool.PostCheckout = append(slices.Clone(h.pool.PostCheckout), installJS, installExt, buildJS)
	h.onScript = func(script, dir string) {
		if script != installJS {
			return
		}
		writeFile(h.t, filepath.Join(dir, "package.json"), "{}\n") // the installs run where one is
		if _, err := os.Lstat(filepath.Join(dir, modules)); err == nil {
			return
		}
		writeFile(h.t, filepath.Join(dir, modules, ".pnpm", "left@1", modules, "left", "index.js"), "left\n")
		h.link(filepath.Join("left@1", modules, "left"), filepath.Join(dir, modules, ".pnpm", modules, "left"))
		h.link(filepath.Join(".pnpm", "left@1", modules, "left"), filepath.Join(dir, modules, "left"))
	}
	h.fails = func(script, dir string) string {
		if script == buildJS && broken != nil && broken(dir) {
			return "Error: [BABEL]: Cannot find module '@babel/helper-plugin-utils'"
		}
		return ""
	}
}

// link makes the symlink at path, its folder too.
func (h *harness) link(target, path string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Error(err)
	}
	_ = os.Remove(path)
	if err := os.Symlink(target, path); err != nil {
		h.t.Error(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// renewals are the events of slot name's packages installed again.
func (h *harness) renewals(name string) []store.Event {
	h.t.Helper()
	evs, err := h.st.EventsBySubject(h.ctx, "slot:"+name, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.DeleteFunc(evs, func(e store.Event) bool { return e.Kind != eventPackagesRenewed })
}

// On 2026-12-31 a reviewer linked its copy's node_modules to the slot's, and
// pnpm in the copy rewrote the slot's links to the copy's, which went with
// the round. The next checkout sees them, unchanged lockfiles or not, and
// installs on an empty folder, which an install on the damaged one is not.
func TestACheckoutInstallsPackagesAnAgentsCopyDamagedAgain(t *testing.T) {
	for name, target := range map[string]string{
		"a copy in a scratch folder": "/home/example/work/.ms/r/7rj6drhq/simplify4/copy/node_modules/.pnpm/left@1/node_modules/left",
		"a copy elsewhere, gone":     "/nonexistent/copy/node_modules/.pnpm/left@1/node_modules/left",
		"a relative link to a copy":  "../../../../../../.ms/f/7rj6drhq/copy/node_modules/.pnpm/left@1/node_modules/left",
	} {
		for _, at := range []string{"node_modules/.pnpm/node_modules/left", "node_modules/.pnpm/node_modules/@scope/left", "node_modules/left",
			"node_modules/.pnpm/left@1/node_modules/right"} { // the last is what a package itself needs
			t.Run(name+" at "+at, func(t *testing.T) {
				h := newHarness(t)
				h.fakePnpm(nil)
				sl, pr := h.claimedCheckout(8, h.shaPR8)
				h.link(target, filepath.Join(sl.Path, at))
				h.clearScripts()
				if err := h.m.Checkout(h.ctx, sl, pr, h.pool, h.shaPR8); err != nil {
					t.Fatalf("Checkout: %v", err)
				}
				if n := len(h.scriptCalls(installJS)); n != 1 {
					t.Fatalf("%d installs, want 1", n)
				}
				if _, got := strayPackages(sl.Path, h.pool); got != "" || !exists(filepath.Join(sl.Path, "node_modules/left/index.js")) {
					t.Fatalf("still damaged: %q", got)
				}
				evs := h.renewals(sl.Name)
				if len(evs) != 1 || evs[0].Level != "info" || !strings.Contains(evs[0].Message, "1 package led out of the checkout, such as "+at+" → ") {
					t.Fatalf("events = %+v", evs)
				}
				h.clearScripts()
				if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, h.shaPR8); err != nil {
					t.Fatal(err)
				}
				if n := len(h.scriptCalls(installJS)); n != 0 {
					t.Fatalf("sound packages were installed %d times more", n)
				}
			})
		}
	}
}

// node_modules that is itself a link into a copy goes as a link: what it
// leads to stays.
func TestALinkedPackageFolderIsRemovedAsALink(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(nil)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	dir := filepath.Join(sl.Path, modules)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(h.root, ".ms", "r", "7rj6drhq", "copy", modules)
	writeFile(t, filepath.Join(theirs, "left", "index.js"), "theirs\n")
	h.link(theirs, dir)
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, h.shaPR8); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		t.Fatalf("node_modules = %v, %v; want a folder of its own", fi, err)
	}
	if got := readFile(t, filepath.Join(theirs, "left", "index.js")); got != "theirs\n" {
		t.Fatalf("the linked folder's file = %q", got)
	}
}

// Only the folder with the damage goes: a command that installs another one
// may skip it on this commit.
func TestOnlyTheDamagedFolderIsInstalledAgain(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(nil)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	writeFile(t, filepath.Join(sl.Path, "ext", "package.json"), "{}\n")
	writeFile(t, filepath.Join(sl.Path, "ext", modules, "kept"), "x")
	h.link("/nonexistent/copy/node_modules/left", filepath.Join(sl.Path, modules, "left"))
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, h.shaPR8); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if !exists(filepath.Join(sl.Path, modules, "left", "index.js")) || !exists(filepath.Join(sl.Path, "ext", modules, "kept")) {
		t.Fatal("the damage is still there, or the sound folder is gone")
	}
}

// Links that are no damage keep the packages: into the package manager's
// store, to a sibling a repository links although it is not there, and
// within the checkout.
func TestSoundLinksOfPackagesInstallNothing(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(nil)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	stored := filepath.Join(h.root, "store", "links", "right", modules, "right")
	writeFile(t, filepath.Join(stored, "index.js"), "right\n")
	h.link(stored, filepath.Join(sl.Path, modules, "right"))
	h.link("../../sibling", filepath.Join(sl.Path, modules, "sibling"))
	h.link("../packages/own", filepath.Join(sl.Path, modules, "@scope", "own"))
	h.clearScripts()
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, h.shaPR8); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if got := h.scriptCalls(""); len(got) != 0 || len(h.renewals(sl.Name)) != 0 {
		t.Fatalf("scripts = %v, events = %v", got, h.renewals(sl.Name))
	}
}

// Packages can be damaged in a way no look at their links shows. A build that
// fails after the install runs once more on fresh packages, in the same
// checkout: an install on the old ones repairs nothing.
func TestABuildThatFailsRunsOnceMoreOnFreshPackages(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(func(dir string) bool { return exists(filepath.Join(dir, modules, "damaged")) })
	h.pool.PostCheckout[slices.Index(h.pool.PostCheckout, installExt)] = "pnpm -C ext install"
	h.pool.PostCheckoutPaths = []string{"app/packs/"}
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	writeFile(t, filepath.Join(sl.Path, modules, "damaged"), "x")
	writeFile(t, filepath.Join(sl.Path, "ext", "package.json"), "{}\n")
	writeFile(t, filepath.Join(sl.Path, "ext", modules, "kept"), "x")
	head := pushPR(t, h.ownOrigin(t), 8, h.shaPR8, "app/packs/application.js", "import './a'\n")
	h.clearScripts()
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, head); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	var ran []string
	for _, c := range h.scriptCalls("") {
		ran = append(ran, c.Script)
	}
	if want := slices.Concat(h.pool.PostCheckout, h.pool.PostCheckout); !slices.Equal(ran, want) {
		t.Fatalf("ran %q, want %q", ran, want)
	}
	if exists(filepath.Join(sl.Path, "ext", modules, "kept")) {
		t.Error("the second folder of packages was not installed fresh")
	}
	evs := h.renewals(sl.Name)
	if len(evs) != 1 || evs[0].Level != "info" || !strings.Contains(evs[0].Message, buildJS) || !strings.Contains(evs[0].Message, "@babel/helper-plugin-utils") {
		t.Fatalf("events = %+v", evs)
	}
}

// A build that fails on fresh packages too fails the checkout, after that one
// more run, and leaves no hash that would skip the next.
func TestABuildThatFailsOnFreshPackagesFailsTheCheckout(t *testing.T) {
	h := newHarness(t)
	broken := false
	h.fakePnpm(func(string) bool { return broken })
	h.pool.PostCheckoutPaths = []string{"app/packs/"}
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	head := pushPR(t, h.ownOrigin(t), 8, h.shaPR8, "app/packs/application.js", "import './a'\n")
	broken = true
	h.clearScripts()
	err := h.m.Checkout(h.ctx, sl, pr, h.pool, head)
	if exit, ok := errors.AsType[*execx.ExitError](err); !ok || exit.Code != 1 {
		t.Fatalf("Checkout = %v, want the build's exit", err)
	}
	if n := len(h.scriptCalls(buildJS)); n != 2 {
		t.Fatalf("the build ran %d times, want 2", n)
	}
	if got := h.slot(sl.Name).LockSHA; got != nil {
		t.Fatalf("lock_sha = %s after a failed build", *got)
	}
	if evs := h.renewals(sl.Name); len(evs) != 1 || evs[0].Level != "warn" {
		t.Fatalf("events = %+v", evs)
	}
}

// An install behind a condition may not run again, so a failed build leaves
// its packages.
func TestABuildThatFailsKeepsThePackagesOfAConditionalInstall(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(func(dir string) bool { return exists(filepath.Join(dir, modules, "damaged")) })
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	head := pushPR(t, h.ownOrigin(t), 8, h.shaPR8, "yarn.lock", "v1\n")
	writeFile(t, filepath.Join(sl.Path, "ext", "package.json"), "{}\n")
	kept := filepath.Join(sl.Path, "ext", modules, "left")
	writeFile(t, kept, "x")
	writeFile(t, filepath.Join(sl.Path, modules, "damaged"), "x")
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, head); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if exists(filepath.Join(sl.Path, modules, "damaged")) || !exists(kept) {
		t.Errorf("damaged there: %v, ext's there: %v", exists(filepath.Join(sl.Path, modules, "damaged")), exists(kept))
	}
}

// A command that fails before anything is installed, or an install that fails
// itself, is no reason to remove packages: a registry that is down would
// leave the slot with none.
func TestAFailedInstallKeepsThePackages(t *testing.T) {
	for _, script := range []string{"bundle check >/dev/null || bundle install --jobs 4", installJS, installExt} {
		t.Run(script, func(t *testing.T) {
			h := newHarness(t)
			h.fakePnpm(nil)
			sl, pr := h.claimedCheckout(8, h.shaPR8)
			head := pushPR(t, h.ownOrigin(t), 8, h.shaPR8, "yarn.lock", "v1\n")
			h.failScript[script] = 1
			h.clearScripts()
			if err := h.m.Checkout(h.ctx, sl, pr, h.pool, head); err == nil {
				t.Fatal("the checkout passed")
			}
			if n := len(h.scriptCalls(script)); n != 1 || !exists(filepath.Join(sl.Path, "node_modules/left/index.js")) || len(h.renewals(sl.Name)) != 0 {
				t.Fatalf("ran %d times, packages there: %v, events %v", n, exists(filepath.Join(sl.Path, "node_modules/left/index.js")), h.renewals(sl.Name))
			}
		})
	}
}

// Packages a repository commits are its files: they stay.
func TestCommittedPackagesStay(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(nil)
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	head := pushPR(t, h.ownOrigin(t), 8, h.shaPR8, "ext/node_modules/own/index.js", "own\n")
	h.link("/nonexistent/copy/node_modules/left", filepath.Join(sl.Path, "ext", modules, "left"))
	writeFile(t, filepath.Join(sl.Path, "ext", "package.json"), "{}\n")
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, head); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if got := readFile(t, filepath.Join(sl.Path, "ext/node_modules/own/index.js")); got != "own\n" {
		t.Fatalf("the committed package = %q", got)
	}
	if st := gitT(t, sl.Path, "status", "--porcelain", "--untracked-files=no"); st != "" {
		t.Fatalf("the checkout changed: %s", st)
	}
}

// What no command of the pool installs into stays too, also when a command
// names it: a folder of the repository reached through a link, one without a
// package.json and one outside the checkout.
func TestPackagesNoCommandInstallsStay(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(func(dir string) bool { return exists(filepath.Join(dir, modules, "damaged")) })
	h.pool.PostCheckout = slices.Insert(slices.Clone(h.pool.PostCheckout), len(h.pool.PostCheckout)-1, "pnpm -C web install", "pnpm -C away install")
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	head := pushPR(t, h.ownOrigin(t), 8, h.shaPR8, "frontend/node_modules/own/index.js", "own\n")
	away := filepath.Join(h.root, "away")
	writeFile(t, filepath.Join(away, "package.json"), "{}\n")
	writeFile(t, filepath.Join(away, modules, "theirs"), "x")
	writeFile(t, filepath.Join(sl.Path, "ext", modules, "left"), "x") // the PR has no ext any more
	h.link("frontend", filepath.Join(sl.Path, "web"))
	h.link(away, filepath.Join(sl.Path, "away"))
	writeFile(t, filepath.Join(sl.Path, "frontend", "package.json"), "{}\n")
	writeFile(t, filepath.Join(sl.Path, modules, "damaged"), "x")
	if err := h.st.UpdateSlotFields(h.ctx, sl.ID, func(u *store.SlotUpdate) { u.Set("lock_sha", nil) }); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Checkout(h.ctx, h.slot(sl.Name), pr, h.pool, head); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if exists(filepath.Join(sl.Path, modules, "damaged")) {
		t.Error("the damaged packages are still there")
	}
	for _, p := range []string{filepath.Join(sl.Path, "frontend", modules, "own", "index.js"), filepath.Join(away, modules, "theirs"), filepath.Join(sl.Path, "ext", modules, "left")} {
		if !exists(p) {
			t.Errorf("%s is gone", p)
		}
	}
}

// A folder of packages that several checkouts share through a link holds
// links that start where it really is.
func TestASharedPackageFolderIsNoDamage(t *testing.T) {
	root := t.TempDir()
	checkout, shared := filepath.Join(root, "work", "slot"), filepath.Join(root, "cache", "app", "deps", modules)
	writeFile(t, filepath.Join(checkout, "package.json"), "{}\n")
	writeFile(t, filepath.Join(root, "cache", "app", "store", modules, "left", "index.js"), "left\n")
	h := &harness{t: t}
	h.link("../../store/node_modules/left", filepath.Join(shared, "left"))
	h.link(shared, filepath.Join(checkout, modules))
	pool := config.Pool{PostCheckout: []string{installJS}}
	if _, got := strayPackages(checkout, pool); got != "" {
		t.Fatalf("sound packages read as damaged: %s", got)
	}
	h.link("../../gone/node_modules/left", filepath.Join(shared, "left"))
	if _, got := strayPackages(checkout, pool); got == "" {
		t.Fatal("a link that leads nowhere reads as sound")
	}
}

// The repair of a slot runs the same commands, so it gets the same cure.
func TestARepairInstallsDamagedPackagesAgain(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(func(dir string) bool { return exists(filepath.Join(dir, modules, "damaged")) })
	sl := h.provisioned(1)
	writeFile(t, filepath.Join(sl.Path, modules, "damaged"), "x")
	if err := h.m.Repair(h.ctx, sl, h.pool); err != nil {
		t.Fatalf("Repair: %v", err)
	}
	if exists(filepath.Join(sl.Path, modules, "damaged")) || h.slot(sl.Name).State != store.SlotFree {
		t.Fatalf("slot = %+v, damaged packages there: %v", h.slot(sl.Name), exists(filepath.Join(sl.Path, modules, "damaged")))
	}
}

// An install and a build in one command are one failure: it may be the build's.
func TestABuildInTheInstallsCommandRunsOnFreshPackagesToo(t *testing.T) {
	h := newHarness(t)
	h.fakePnpm(nil)
	const both = installJS + " && " + buildJS
	fresh := func(dir string) bool { return !exists(filepath.Join(dir, modules, "damaged")) }
	h.fails = func(script, dir string) string {
		if script == both && !fresh(dir) {
			return "Error: [BABEL]: Cannot find module '@babel/helper-plugin-utils'"
		}
		return ""
	}
	h.pool.PostCheckout = []string{both}
	sl, pr := h.claimedCheckout(8, h.shaPR8)
	writeFile(t, filepath.Join(sl.Path, "package.json"), "{}\n")
	writeFile(t, filepath.Join(sl.Path, modules, "damaged"), "x")
	head := pushPR(t, h.ownOrigin(t), 8, h.shaPR8, "yarn.lock", "v1\n")
	if err := h.m.Checkout(h.ctx, sl, pr, h.pool, head); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	if evs := h.renewals(sl.Name); !fresh(sl.Path) || len(evs) != 1 {
		t.Fatalf("damaged packages gone: %v, events %+v", fresh(sl.Path), evs)
	}
}

func TestPackageFolders(t *testing.T) {
	for line, want := range map[string]string{
		"pnpm install --frozen-lockfile":                        "node_modules",
		"pnpm -C browser_extension install --frozen-lockfile":   "browser_extension/node_modules",
		"[ ! -f ext/pnpm-lock.yaml ] || pnpm --dir=ext/ i 2>&1": "ext/node_modules",
		"yarn --cwd web":                         "web/node_modules",
		"yarn":                                   "node_modules",
		"npm --prefix a/b ci && npm ci":          "a/b/node_modules node_modules",
		"CI=1 bun install":                       "node_modules",
		"env CI=1 pnpm install":                  "node_modules",
		"npm install -g left":                    "",
		"npm install --global left":              "",
		"npm install --package-lock-only":        "",
		"yarn --modules-folder=/srv/m install":   "",
		"(cd web && pnpm install)":               "",
		"pnpm install && cd web && pnpm install": "node_modules",
		"pnpm -C ../other install":               "",
		"pnpm -C /srv/app install":               "",
		"pnpm -C":                                "",
		"pnpm exec webpack":                      "",
		"yarn build":                             "",
		"bundle check || bundle install":         "",
		"":                                       "",
	} {
		if got := strings.Join(packageFolders([]string{line}), " "); got != want {
			t.Errorf("packageFolders(%q) = %q, want %q", line, got, want)
		}
	}
	if _, got := strayPackages(t.TempDir(), config.Pool{PostCheckout: []string{installJS}}); got != "" {
		t.Errorf("a checkout without packages: %q", got)
	}
}

// A command's error carries the output that says why it failed: a build tool
// prints that on stdout, and on stderr a notice that read as the cause.
func TestACommandsErrorCarriesTheOutputThatSaysWhy(t *testing.T) {
	const notice, token = "Browserslist: browsers data is 14 months old. Please run:\n", "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	for _, c := range []struct{ name, stdout, stderr, want string }{
		{"the failure on stdout", "Error: Cannot find module 'left' " + token + "\n", notice, "Error: Cannot find module 'left' "},
		{"a registry's token on stdout", "Error: the registry refused npm_" + strings.Repeat("aB3", 12) + "\n", "", "Error: the registry refused <redacted>"},
		{"a registry's credential on stdout", "Error: setup failed\n//registry.example/:_auth=aHVudGVyMjpodW50ZXIy\n//a.example/:_authToken=\n//b.example/:_authToken = hunter2\n", "",
			"Error: setup failed\n//registry.example/:_auth=<redacted>\n//a.example/:_authToken=\n//b.example/:_authToken = <redacted>\n"},
		{"a credential after an empty password", "Error: setup failed\n//a.example/:_password=\n//b.example/:_authToken = hunter2\n", "",
			"Error: setup failed\n//a.example/:_password=\n<redacted> = <redacted>\n"},
		{"what it printed before it failed", "//registry.example/:_auth=aHVudGVyMjpodW50ZXIy\n  Error: Cannot find module 'left'\nat x.js\n", "", "  Error: Cannot find module 'left'\nat x.js\n"},
		{"the failure between much progress", strings.Repeat("progress\n", 9000) + "Error: Cannot find module 'left'\n" + strings.Repeat("progress\n", 9000), "", "Error: Cannot find module 'left'\n"},
		{"nothing on stderr", "a.js\nError: Cannot find module 'left'\n", "", "Error: Cannot find module 'left'\n"},
		{"the failure on stderr", "Error: a retry failed\n", "fatal: no such ref\n", "fatal: no such ref\n"},
		{"an error's class on stderr", "left not found, skipped\n", "TypeError: left is not a function\n", "TypeError: left is not a function\n"},
		{"what a task printed before it failed", "key: hunter2\nrake aborted!\nMysql2::Gone\ndone\n", "", "Mysql2::Gone"},
		{"no failure named", "compiled\n", notice, notice},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			h.fake.Rules = append([]execx.Rule{{Prefix: []string{"build"}, Fn: func(cmd execx.Cmd) (execx.Result, error) {
				return execx.Result{Code: 2, Stdout: []byte(c.stdout), Stderr: []byte(c.stderr)}, &execx.ExitError{Cmd: cmd, Code: 2, Stderr: c.stderr}
			}}}, h.fake.Rules...)
			err := h.m.RunLogged(h.ctx, execx.Cmd{Name: "build", Label: "deps review1: build"}, "slot-review1.log")
			exit, ok := errors.AsType[*execx.ExitError](err)
			if !ok || exit.Code != 2 || !strings.HasPrefix(exit.Stderr, c.want) || strings.Contains(err.Error(), token) {
				t.Fatalf("RunLogged = %v (%+v)", err, exit)
			}
			if !strings.Contains(err.Error(), "slots: deps review1: build: build exited 2: "+strings.TrimSpace(c.want)) {
				t.Fatalf("text = %q", err)
			}
		})
	}
}
