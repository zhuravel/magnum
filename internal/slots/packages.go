package slots

// The JavaScript packages installed in a checkout, which an agent's copy of it
// can damage (DECISIONS "A slot whose packages an agent's copy damaged
// installs them fresh"): on 2026-12-31 a reviewer linked its copy's
// node_modules to the slot's and ran `pnpm exec` in the copy. pnpm installs
// before an exec, so it wrote the copy's paths into the slot's folder, and
// the copy went with the round: 1327 links led nowhere, `pnpm install` found
// its lockfile unchanged and repaired nothing, and every build of the slot
// failed. Folders of installed packages hold nothing of anybody's, so the
// repair is to remove them and to install again.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// eventPackagesRenewed is a slot whose installed packages were removed and
// installed again: info when the setup then passed (incidents counts it as
// repaired), warn when it still failed.
const eventPackagesRenewed = "slot.packages_renewed"

// modules is the folder the JavaScript package managers install into.
const modules = "node_modules"

// postCheckout runs the pool's post_checkout commands in sl, as what and into
// logName. Packages that link out of the checkout go before it, and when a
// command after an install fails, such as a build, the installed packages go
// and the commands run once more: the fault may be theirs, and an installer
// that finds its lockfile unchanged looks at none of them. mise is the
// environment of mise itself (runScriptsOn).
func (m *Manager) postCheckout(ctx context.Context, sl store.Slot, pool config.Pool, mise map[string]string, what, logName string, timeout time.Duration) error {
	run := func() (int, error) {
		return m.runScriptsAt(ctx, sl, mise, pool.SlotEnv(sl.Name), pool.PostCheckout, what, logName, timeout)
	}
	folders, why := strayPackages(sl.Path, pool)
	if len(folders) == 0 {
		at, err := run()
		exit, failed := errors.AsType[*execx.ExitError](err)
		if !failed || exit.Code <= 0 {
			return err
		}
		// An install that failed itself (the registry, a lockfile) finds no more
		// in an empty folder, and one behind a condition may not run again.
		folders = packageFolders(slices.DeleteFunc(slices.Clone(pool.PostCheckout[:at+1]), func(line string) bool { return strings.Contains(line, "||") }))
		if len(folders) == 0 || endsInInstall(pool.PostCheckout[at]) {
			return err
		}
		why = fmt.Sprintf("`%s` failed on them (%s)", textx.Clip(pool.PostCheckout[at], 120), trialCause(err))
	}
	if err := m.removePackages(ctx, sl, folders); err != nil {
		return err
	}
	_, err := run()
	m.renewed(ctx, sl, why, err)
	return err
}

// renewed notes that sl's packages were installed again, for why, and how the
// commands ended then.
func (m *Manager) renewed(ctx context.Context, sl store.Slot, why string, err error) {
	level, end := "info", "and it is set up"
	switch {
	case ctx.Err() != nil:
		return // a stop cut it, and the next checkout runs the commands again
	case err != nil:
		level, end = "warn", "and it still fails: "+trialCause(err)
	}
	m.event(ctx, "slot:"+sl.Name, level, eventPackagesRenewed, fmt.Sprintf("the packages of %s were installed again, %s: %s", sl.Name, end, why))
}

// removePackages removes the folders of installed packages of sl, which are
// relative to its checkout, one that is a link as a link. What is no install
// of the checkout's own stays: a folder with files of the repository, one
// beside no package.json (no command installs there), one outside the
// checkout and one that is mounted there.
func (m *Manager) removePackages(ctx context.Context, sl store.Slot, folders []string) error {
	root, err := os.OpenRoot(sl.Path)
	if err != nil {
		return fmt.Errorf("slots: the packages of %s: %w", sl.Name, err)
	}
	defer root.Close()
	for _, f := range folders {
		in, ok := packageFolder(sl.Path, path.Dir(f))
		if !ok {
			continue
		}
		f = path.Join(in, modules)
		if _, err := root.Lstat(f); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		own, err := m.git.TreeFiles(ctx, sl.Path, "HEAD", f)
		if err != nil {
			return fmt.Errorf("slots: the packages of %s: %w", sl.Name, err)
		}
		if len(own) > 0 {
			continue
		}
		// A link or an empty folder goes here. Linux refuses a mount point as
		// busy, where RemoveAll would empty what is mounted first.
		if err := root.Remove(f); err == nil || errors.Is(err, syscall.EBUSY) {
			continue
		}
		if err := root.RemoveAll(f); err != nil {
			return fmt.Errorf("slots: remove the packages of %s: %w", sl.Name, err)
		}
	}
	return nil
}

// packageFolder is dir, relative to checkout, without the links on its way:
// git names the files there by that path. It is false for a folder outside
// the checkout and for one without a package.json, where nothing installs.
func packageFolder(checkout, dir string) (string, bool) {
	at, err := filepath.EvalSymlinks(filepath.Join(checkout, dir))
	if err != nil {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(at, "package.json")); err != nil {
		return "", false
	}
	rel, err := filepath.Rel(fsx.Canon(checkout), at)
	return rel, err == nil && filepath.IsLocal(rel)
}

// packageFolders are the folders, relative to the checkout, that commands
// installs JavaScript packages into: the checkout's own, and that of a folder
// a package manager is told to work in. What a line does after a cd is not
// read, and its packages are left alone.
func packageFolders(commands []string) []string {
	var out []string
	for _, line := range commands {
		for _, words := range lineCommands(line) {
			if words[0] == "cd" {
				break
			}
			if dir, ok := installFolder(words); ok && !slices.Contains(out, path.Join(dir, modules)) {
				out = append(out, path.Join(dir, modules))
			}
		}
	}
	return out
}

// endsInInstall reports a line whose last command installs packages, so that
// its failure is most likely the install's.
func endsInInstall(line string) bool {
	all := lineCommands(line)
	if len(all) == 0 {
		return false
	}
	_, ok := installFolder(all[len(all)-1])
	return ok
}

// lineCommands are the words of each command of a shell line, without the
// variables set before one (CI=1 pnpm install, env CI=1 pnpm install).
func lineCommands(line string) [][]string {
	var out [][]string
	for _, c := range shellJoins.Split(shellRedirects.Replace(line), -1) {
		words := strings.Fields(strings.Trim(c, " \t()"))
		for len(words) > 0 && (words[0] == "env" || strings.Contains(words[0], "=")) {
			words = words[1:]
		}
		if len(words) > 0 {
			out = append(out, words)
		}
	}
	return out
}

// installFolder is the folder, relative to the checkout, in which the command
// of words installs packages; false for a command that installs none, or
// outside the checkout's own folders.
func installFolder(words []string) (string, bool) {
	if len(words) == 0 || !slices.Contains([]string{"pnpm", "yarn", "npm", "bun"}, words[0]) {
		return "", false
	}
	dir, verb := ".", ""
	for i := 1; i < len(words); i++ {
		name, value, joined := strings.Cut(words[i], "=")
		switch {
		case slices.Contains([]string{"-C", "--dir", "--cwd", "--prefix"}, name):
			if !joined {
				if i++; i == len(words) {
					return "", false
				}
				value = words[i]
			}
			dir = value
		case slices.Contains([]string{"-g", "--global", "--package-lock-only", "--lockfile-only", "--dry-run", "--modules-folder", "--modules-dir"}, name):
			return "", false
		case strings.HasPrefix(name, "-"):
		case verb == "":
			verb = name
		}
	}
	if verb == "" && words[0] == "yarn" { // yarn alone installs
		verb = "install"
	}
	if !slices.Contains([]string{"install", "i", "ci"}, verb) || !filepath.IsLocal(dir) {
		return "", false
	}
	return path.Clean(dir), true
}

// strayPackages are the folders of packages the pool's commands install that
// hold links which leave the checkout, into an agent's scratch folder, which
// goes with its round, or into another folder's packages that are gone, with a
// text that says so; none when there is no such link. A link to anything else
// outside, such as the package manager's own store or a package a repository
// keeps beside its own, is no damage.
func strayPackages(checkout string, pool config.Pool) (folders []string, why string) {
	root := fsx.Canon(checkout)
	n, example := 0, ""
	look := func(link string) {
		target, err := os.Readlink(link)
		if err != nil {
			return // no link
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(link), target)
		}
		if target = filepath.Clean(target); strings.HasPrefix(target, root+string(filepath.Separator)) {
			return
		}
		if !scratch.Inside(target) {
			if !slices.Contains(strings.Split(target, string(filepath.Separator)), modules) {
				return
			}
			if _, err := os.Stat(target); !errors.Is(err, fs.ErrNotExist) {
				return
			}
		}
		if n++; example == "" {
			rel, _ := filepath.Rel(root, link)
			example = rel + " → " + target
		}
	}
	for _, f := range packageFolders(pool.PostCheckout) {
		in, ok := packageFolder(root, path.Dir(f))
		if !ok {
			continue
		}
		before, dir := n, filepath.Join(root, in, modules)
		look(dir)
		if dir, err := filepath.EvalSymlinks(dir); err == nil { // a relative link starts where the folder really is
			for _, d := range append([]string{dir, filepath.Join(dir, ".pnpm", modules)}, packagesOfPackages(dir)...) {
				for _, p := range packagesIn(d) {
					look(p)
				}
			}
		}
		if n > before {
			folders = append(folders, f)
		}
	}
	if n == 0 {
		return nil, ""
	}
	return folders, fmt.Sprintf("%s led out of the checkout, such as %s", textx.Count(n, "package", "packages"), example)
}

// packagesOfPackages are the folders in which pnpm links each package's own
// dependencies, under the node_modules dir.
func packagesOfPackages(dir string) []string {
	entries, err := os.ReadDir(filepath.Join(dir, ".pnpm"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != modules {
			out = append(out, filepath.Join(dir, ".pnpm", e.Name(), modules))
		}
	}
	return out
}

// packagesIn are the paths of the packages that dir holds, those of a scope
// (@scope/name) among them.
func packagesIn(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if !strings.HasPrefix(e.Name(), "@") || !e.IsDir() {
			out = append(out, p)
			continue
		}
		scoped, _ := os.ReadDir(p)
		for _, s := range scoped {
			out = append(out, filepath.Join(p, s.Name()))
		}
	}
	return out
}
