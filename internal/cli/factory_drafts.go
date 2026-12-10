package cli

// The factory screen's answers not sent yet, kept across its restarts in
// one file beside the factory's registry (tui.FactoryOptions.Drafts).

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/tui"
)

// factoryDraftsFile keeps the drafts in the file at path
// (paths.Layout.FactoryDrafts): JSON by task id, mode 0600, written
// atomically; no file is no drafts.
type factoryDraftsFile struct{ path string }

// Load reads the drafts; none when the file does not exist.
func (f factoryDraftsFile) Load() (map[int64]tui.FactoryDraft, error) {
	b, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[int64]tui.FactoryDraft{}, nil
	}
	if err != nil {
		return nil, err
	}
	var d map[int64]tui.FactoryDraft
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(f.path), err)
	}
	return d, nil
}

// Save writes d in place of what the file held; an empty d removes it.
func (f factoryDraftsFile) Save(d map[int64]tui.FactoryDraft) error {
	if len(d) == 0 {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(f.path, append(b, '\n'), 0o600)
}
