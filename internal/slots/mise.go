package slots

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
)

// The two spellings of the per-checkout local mise file, both read by mise.
// magnum renders a checkout's under the name the main clone's file has
// (MiseLocalName), MiseLocal when the main clone has none.
const (
	MiseLocal       = "mise.local.toml"
	MiseLocalDotted = ".mise.local.toml"
)

// ErrMiseLocal means the main clone's local mise file cannot be rendered
// safely.
var ErrMiseLocal = errors.New("slots: cannot render the main clone's mise.local.toml or .mise.local.toml")

// miseMarker is the first line of every rendered file.
const miseMarker = "# magnum: rendered from the main clone's local mise file (secret keys stripped, slot env set); rewritten on every render"

// renderedMarkers are the first lines that mark a file magnum rendered:
// miseMarker and the one builds that rendered only .mise.local.toml wrote.
var renderedMarkers = []string{
	miseMarker,
	"# magnum: rendered from the main clone's .mise.local.toml (secret keys stripped, slot env set); rewritten on every render",
}

// MiseLocalName is the name of the main clone's local mise file: the
// spelling that exists there, MiseLocalDotted when both do (mise loads it
// after MiseLocal, so its values win: "`.mise.local.toml` overrides
// `mise.local.toml`", https://mise.jdx.dev/configuration.html), MiseLocal
// when neither does.
func MiseLocalName(mainClone string) string {
	if _, err := os.Stat(filepath.Join(mainClone, MiseLocalDotted)); !errors.Is(err, fs.ErrNotExist) {
		return MiseLocalDotted
	}
	return MiseLocal
}

// otherMiseLocal is the other spelling of name.
func otherMiseLocal(name string) string {
	if name == MiseLocalDotted {
		return MiseLocal
	}
	return MiseLocalDotted
}

// RenderMiseLocal renders a checkout's local mise file (MiseLocal or
// MiseLocalDotted) from the main clone's file src. src is parsed as TOML:
// its `env` value must be absent or a table, however it is spelled ([env],
// [env.KEY] sub-tables, dotted keys, a root-level `env = { … }` inline
// table); every key in strip and every key in set is deleted from that table
// whatever its value (a string, an inline table, a sub-table such as
// { value = "…" }), then each key of set is set to its string value. Each
// key of tools (a pool's mise_tools) is set to its string version in the
// `tools` table, which is created when src has none, over whatever src gave
// that tool (a version, a list, a { version = "…" } table); src's other
// tools stay. With no tools the `tools` value of src is left as it is,
// whatever it is. The whole tree is encoded back after miseMarker with
// sorted keys, so the output is deterministic and rendering it again with
// the same arguments yields the same bytes. Comments of src are dropped,
// commented-out secrets with them, and so is the order of its keys. A src
// that does not parse, whose `env` is not a table ([[env]], a string), or
// whose `tools` is not a table while tools is set, is ErrMiseLocal. An empty
// src renders the marker and an [env] table with set (and a [tools] table
// with tools).
func RenderMiseLocal(src []byte, strip []string, set, tools map[string]string) ([]byte, error) {
	tree := map[string]any{}
	if _, err := toml.Decode(string(src), &tree); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMiseLocal, err)
	}
	env, err := subTable(tree, "env")
	if err != nil {
		return nil, err
	}
	for _, k := range strip {
		delete(env, k)
	}
	for k, v := range set {
		env[k] = v
	}
	if len(tools) > 0 {
		t, err := subTable(tree, "tools")
		if err != nil {
			return nil, err
		}
		for k, v := range tools {
			t[k] = v
		}
	}
	keepLocalTimes(tree)

	var b bytes.Buffer
	b.WriteString(miseMarker + "\n")
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	if err := enc.Encode(tree); err != nil {
		return nil, fmt.Errorf("%w: encode: %w", ErrMiseLocal, err)
	}
	return b.Bytes(), nil
}

// errLocalEnv quotes nothing of the files.
var errLocalEnv = errors.New("slots: a local mise file cannot be read, or sets a value that it does not hold")

// LocalEnv is every value that the local mise files of mainClone, and the
// ones magnum rendered from it into checkouts, put into the environment. It
// is an error when a value cannot be told from them: a file that does not
// parse, a template, an env file, an encrypted value.
func LocalEnv(mainClone string, checkouts []string) (vals [][2]string, err error) {
	var files [][]byte
	var errs []error
	for _, name := range []string{MiseLocal, MiseLocalDotted} { // mise reads both, and a rename leaves an old rendered one
		b, err := os.ReadFile(filepath.Join(mainClone, name))
		files, errs = append(files, b), append(errs, err)
		for _, dir := range checkouts {
			b, err := readRendered(dir, name)
			files, errs = append(files, b), append(errs, err)
		}
	}
	unread := slices.ContainsFunc(errs, func(err error) bool { return err != nil && !errors.Is(err, fs.ErrNotExist) })
	for _, b := range files {
		tree := map[string]any{}
		_, terr := toml.Decode(string(b), &tree)
		env, eerr := subTable(tree, "env")
		unread = unread || terr != nil || eerr != nil || tree["env_file"] != nil || tree["dotenv"] != nil // values of another file
		for k, v := range env {
			t, table := v.(map[string]any)
			if table {
				v = t["value"]
			}
			s := fmt.Sprint(v)
			switch {
			case k == "_" && t["file"] == nil && t["source"] == nil: // directives with no value
			case v == nil || strings.Contains(s, "{{"):
				unread = true
			default:
				vals = append(vals, [2]string{k, s})
			}
		}
	}
	if unread {
		return vals, errLocalEnv
	}
	return vals, nil
}

// subTable is the table under key in tree, a new empty one put there when
// tree has none; any other value under key is ErrMiseLocal.
func subTable(tree map[string]any, key string) (map[string]any, error) {
	v, ok := tree[key]
	if !ok {
		t := map[string]any{}
		tree[key] = t
		return t, nil
	}
	t, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: %s is a %T, not a table", ErrMiseLocal, key, v)
	}
	return t, nil
}

// localTOMLTime is a TOML local date, time or date-time encoded with its
// wall clock: toml.Encoder converts those to UTC first, shifting them by the
// machine's UTC offset on every render.
type localTOMLTime struct {
	t      time.Time
	layout string
}

func (l localTOMLTime) MarshalTOML() ([]byte, error) { return []byte(l.t.Format(l.layout)), nil }

// localTOMLLayouts maps the zones toml.Decode gives local dates, times and
// date-times to their TOML layouts.
var localTOMLLayouts = map[string]string{
	"datetime-local": "2006-01-02T15:04:05.999999999",
	"date-local":     "2006-01-02",
	"time-local":     "15:04:05.999999999",
}

// keepLocalTimes replaces, in place, every local date, time or date-time in
// a decoded TOML value with a localTOMLTime and returns v.
func keepLocalTimes(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			v[k] = keepLocalTimes(e)
		}
	case []map[string]any:
		for _, e := range v {
			keepLocalTimes(e)
		}
	case []any:
		for i, e := range v {
			v[i] = keepLocalTimes(e)
		}
	case time.Time:
		if layout, ok := localTOMLLayouts[v.Location().String()]; ok {
			return localTOMLTime{t: v, layout: layout}
		}
	}
	return v
}

// renderMise renders the slot's local mise file with the pool's mise_tools
// at the versions the pool adopted (ToolSource.Versions), which it returns,
// and copies the pool's other copy_files (renderMiseFile, copyOwnFiles).
// Every write stays inside the checkout (WriteCheckoutFile).
func (m *Manager) renderMise(ctx context.Context, sl store.Slot, pool config.Pool) (tools map[string]string, err error) {
	if tools, err = m.tools().Versions(ctx, pool); err != nil {
		return nil, err
	}
	if err := m.renderMiseFile(ctx, sl, pool, tools); err != nil {
		return nil, err
	}
	return tools, m.copyOwnFiles(ctx, sl, pool)
}

// renderHead is renderMise for pr's checkout at sha: own are the versions it
// rendered, which differ from the pool's tools where pr itself changes a pin
// (ToolSource.HeadVersions), and an event says so.
func (m *Manager) renderHead(ctx context.Context, sl store.Slot, pr store.PR, pool config.Pool, sha string) (tools, own map[string]string, err error) {
	if tools, err = m.renderMise(ctx, sl, pool); err != nil {
		return nil, nil, err
	}
	base, err := m.pinBase(ctx, pr, pool)
	if err != nil {
		return nil, nil, err
	}
	own, notes, err := m.tools().HeadVersions(ctx, pool, base, sha, tools)
	if err != nil {
		return nil, nil, err
	}
	for _, note := range notes {
		m.event(ctx, "slot:"+sl.Name, "info", "slot.tool_pin", fmt.Sprintf("PR #%d: %s", pr.Number, note))
	}
	if maps.Equal(own, tools) {
		return tools, own, nil
	}
	return tools, own, m.renderMiseFile(ctx, sl, pool, own)
}

// pinBase is the commit of pool's main clone that pr's own changes of a pin
// count from: the pool's base for an open pr into it, which every checkout
// fetches. For any other it is the base of pr's last sync: no checkout
// fetches another branch, so the clone's may be old, and the branch of a
// merged pr holds pr itself. A clone without that commit gives the branch as
// it has it, else the pool's base: at worst the slot then runs the version
// that pr's own branch pins, which its code expects.
func (m *Manager) pinBase(ctx context.Context, pr store.PR, pool config.Pool) (string, error) {
	base, ref, merged := "origin/"+pool.Base, store.Deref(pr.BaseRef), pr.GHState == store.GHMerged
	if !merged && (ref == "" || "origin/"+ref == base) {
		return base, nil
	}
	revs := []string{store.Deref(pr.BaseSHA)}
	if !merged {
		revs = append(revs, "origin/"+ref)
	}
	for _, rev := range revs {
		if rev == "" {
			continue
		}
		_, err := m.git.RevParse(ctx, pool.MainClone, rev)
		if err == nil {
			return rev, nil
		}
		if !errors.Is(err, gitx.ErrNoSuchRef) {
			return "", err
		}
	}
	return base, nil
}

// copyOwnFiles copies the pool's copy_files but the local mise file into the
// slot verbatim and adds them to the slot's record of the files magnum
// wrote, which a removal never saves (recordOwnFiles).
func (m *Manager) copyOwnFiles(ctx context.Context, sl store.Slot, pool config.Pool) error {
	if err := copyIntoCheckout(sl.MainClone, sl.Path, pool.CopyFiles); err != nil {
		return err
	}
	m.recordOwnFiles(ctx, sl, copiedFiles(sl.MainClone, pool.CopyFiles), false)
	return nil
}

// renderMiseFile writes the slot's local mise file from the main clone's,
// under its name (MiseLocalName; DefaultStripEnv and the pool's strip_env
// removed, slot env set, tools set in [tools]), and trusts it with mise.
func (m *Manager) renderMiseFile(ctx context.Context, sl store.Slot, pool config.Pool, tools map[string]string) error {
	out, err := slotMiseFile(sl, pool, tools)
	if err != nil {
		return err
	}
	return m.writeTrusted(ctx, sl, MiseLocalName(sl.MainClone), out)
}

// slotMiseFile is the local mise file of sl as renderMiseFile writes it.
func slotMiseFile(sl store.Slot, pool config.Pool, tools map[string]string) ([]byte, error) {
	name := MiseLocalName(sl.MainClone)
	src, err := os.ReadFile(filepath.Join(sl.MainClone, name))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("slots: read main %s: %w", name, err)
	}
	return RenderMiseLocal(src, StripKeys(pool.StripEnv), pool.SlotEnv(sl.Name), tools)
}

// writeTrusted writes out as the slot's local mise file name (writeMiseLocal)
// and trusts it with mise.
func (m *Manager) writeTrusted(ctx context.Context, sl store.Slot, name string, out []byte) error {
	if err := writeMiseLocal(sl.Path, name, out); err != nil {
		return err
	}
	_, err := m.d.Run.Run(ctx, execx.Cmd{
		Name: m.mise, Args: []string{"-C", sl.Path, "trust", filepath.Join(sl.Path, name)}, Dir: sl.Path,
		Mutates: true, Label: "mise trust " + sl.Name,
	})
	if err != nil {
		return fmt.Errorf("slots: mise trust %s: %w", sl.Name, err)
	}
	return nil
}

// writeMiseLocal writes the rendered out to name in checkout (0600,
// WriteCheckoutFile), then removes the other spelling when magnum rendered
// it, so a main clone that renamed its file leaves no rendered file behind.
func writeMiseLocal(checkout, name string, out []byte) error {
	if err := WriteCheckoutFile(checkout, name, out, 0o600); err != nil {
		return err
	}
	return removeRenderedMiseLocal(checkout, otherMiseLocal(name))
}

// removeRenderedMiseLocal removes name from checkout when it is a regular
// file whose first line is one of renderedMarkers. Anything else (no file,
// a symlink, a file magnum did not render) is left alone. The checkout
// holds PR-controlled files, so the file is read and removed through an
// os.Root on checkout.
func removeRenderedMiseLocal(checkout, name string) (err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("slots: remove stale %s in %s: %w", name, checkout, err)
		}
	}()
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	rendered, err := renderedByMagnum(root, name)
	if err != nil || !rendered {
		return err
	}
	return root.Remove(name)
}

// renderedByMagnum reports whether name in root is a regular file whose
// first line is one of renderedMarkers; a missing file is not.
func renderedByMagnum(root *os.Root, name string) (bool, error) {
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !fi.Mode().IsRegular() {
		return false, err
	}
	f, err := root.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()
	head := make([]byte, 256) // longer than every marker line
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return false, err
	}
	line, _, _ := bytes.Cut(head[:n], []byte("\n"))
	return slices.Contains(renderedMarkers, string(line)), nil
}

// withoutRenderedMiseLocal is the untracked paths of checkout less its local
// mise file when magnum rendered it (renderedByMagnum): magnum's own file,
// untracked when the checkout's .gitignore names only the other spelling,
// is no person's change. A file without the marker still counts. The
// removal's noteDiscard keeps counting it: git worktree remove needs
// --force to delete an untracked file.
func withoutRenderedMiseLocal(checkout string, untracked []string) []string {
	return slices.DeleteFunc(untracked, func(p string) bool {
		if p != MiseLocal && p != MiseLocalDotted {
			return false
		}
		root, err := os.OpenRoot(checkout)
		if err != nil {
			return false
		}
		defer root.Close()
		rendered, err := renderedByMagnum(root, p)
		return err == nil && rendered
	})
}

// copyIntoCheckout copies the copy_files entries files from the main clone
// into checkout, skipping both spellings of the local mise file, which is
// rendered instead: a file as it is (CopyIntoCheckout), a directory's tree
// file by file (copyTreeIntoCheckout).
func copyIntoCheckout(mainClone, checkout string, files []string) error {
	for _, f := range files {
		c := filepath.Clean(f)
		if c == MiseLocal || c == MiseLocalDotted {
			continue
		}
		if fi, err := os.Stat(filepath.Join(mainClone, c)); err == nil && fi.IsDir() {
			if err := copyTreeIntoCheckout(mainClone, checkout, c); err != nil {
				return err
			}
			continue
		}
		if err := CopyIntoCheckout(filepath.Join(mainClone, f), checkout, f); err != nil {
			return err
		}
	}
	return nil
}

// WriteCheckoutFile writes data to rel inside checkout atomically (temp file
// in the same directory, then rename), with permission perm, creating parent
// directories, through an os.Root on checkout: a rel that is absolute or
// escapes (.., or a symlink in a parent pointing outside) is an error and
// nothing is written outside checkout. A symlink at rel itself is replaced,
// not followed.
//
// The checkout holds PR-controlled files (tracked symlinks included), so
// every write magnum makes into one goes through here.
func WriteCheckoutFile(checkout, rel string, data []byte, perm fs.FileMode) (err error) {
	clean := filepath.Clean(rel)
	if !filepath.IsLocal(clean) || clean == "." {
		return fmt.Errorf("slots: write %q in %s: not a path inside the checkout", rel, checkout)
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("slots: write %s in %s: %w", clean, checkout, err)
		}
	}()
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return err
	}
	return fsx.WriteFileAtomicIn(root, clean, data, perm)
}

// CopyIntoCheckout copies src (a file outside the checkout, e.g. in the main
// clone) to rel inside checkout through WriteCheckoutFile, keeping src's
// permission bits; a missing src is skipped (nil).
func CopyIntoCheckout(src, checkout, rel string) error {
	fi, err := os.Stat(src)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("slots: copy %s: %w", src, err)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("slots: copy %s: %w", src, err)
	}
	return WriteCheckoutFile(checkout, rel, b, fi.Mode().Perm())
}
