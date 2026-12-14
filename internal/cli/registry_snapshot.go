package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
)

// runRegistrySnapshot copies the install's three registries into a new
// folder laid out as a data dir: `magnum registry snapshot <dir>`.
func runRegistrySnapshot(c *Context, pos []string) int {
	const cmd = "registry snapshot"
	if len(pos) != 1 || pos[0] == "" {
		return inspUsage(c, cmd, "name one folder", snapshotUsage)
	}
	if c.layoutErr != nil {
		return cmdFail(c, cmd, c.layoutErr)
	}
	dir, err := filepath.Abs(pos[0])
	if err != nil {
		return cmdFail(c, cmd, err)
	}
	if err := emptyNewDir(dir); err != nil {
		return cmdFail(c, cmd, err)
	}
	ctx := context.Background()
	l := c.Layout
	copied := 0
	for _, f := range []struct{ name, src string }{
		{"magnum.db", l.DB()}, {filepath.Join("factory", "agents.db"), l.FactoryAgentsDB()}, {filepath.Join("factory", "factory.db"), l.FactoryDB()},
	} {
		if !fsx.Exists(f.src) {
			fmt.Fprintf(c.Stdout, "%s: none at %s, skipped\n", f.name, f.src)
			continue
		}
		dst := filepath.Join(dir, f.name)
		size, version, err := snapshotRegistry(ctx, f.src, dst)
		if err != nil {
			return cmdFail(c, cmd, fmt.Errorf("%s: %w", f.name, err))
		}
		copied++
		fmt.Fprintf(c.Stdout, "%s: %d bytes, schema %d\n", f.name, size, version)
	}
	if copied == 0 {
		return cmdFail(c, cmd, fmt.Errorf("no registry in %s", l.Data()))
	}
	fmt.Fprintf(c.Stdout, "snapshot in %s\n", dir)
	return 0
}

// emptyNewDir makes dir and its factory folder (0700), refusing a dir that
// holds anything already.
func emptyNewDir(dir string) error {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case len(entries) > 0:
		return fmt.Errorf("%s is not empty", dir)
	}
	if err := os.MkdirAll(filepath.Join(dir, "factory"), 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700) //nolint:gosec // G302: a folder, which its owner must be able to open and list
}

// snapshotRegistry copies the registry at src to dst (a new file, 0600)
// with VACUUM INTO over a read-only connection (one read transaction: a
// consistent copy, which a writer in WAL mode never waits for), then checks
// the copy whole and reads its schema version.
func snapshotRegistry(ctx context.Context, src, dst string) (size int64, version int, err error) {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, 0, err
	}
	if err := f.Close(); err != nil {
		return 0, 0, err
	}
	if err := store.CopyInto(ctx, src, dst); err != nil {
		return 0, 0, err
	}
	if err := os.Chmod(dst, 0o600); err != nil {
		return 0, 0, err
	}
	out, err := store.OpenReadOnly(dst)
	if err != nil {
		return 0, 0, err
	}
	defer out.Close()
	if err := store.IntegrityCheck(ctx, out); err != nil {
		return 0, 0, fmt.Errorf("the copy: %w", err)
	}
	if version, err = store.UserVersion(ctx, out); err != nil {
		return 0, 0, err
	}
	st, err := os.Stat(dst)
	if err != nil {
		return 0, 0, err
	}
	return st.Size(), version, nil
}
