package store_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A program that only reads or asks must not leave an empty registry where
// the daemon's was moved away.
func TestMustExistMakesNoRegistry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "magnum #1.db")
	for _, readOnly := range []bool{true, false} {
		if _, err := store.OpenWith(path, store.Options{MustExist: true, QueryOnly: readOnly}); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("OpenWith = %v, want fs.ErrNotExist", err)
		}
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the directory is there: %v", err)
	}
	own := storetest.OpenFile(t, path)
	if err := own.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenWith(path, store.Options{MustExist: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetKV(t.Context(), "k", "v"); err != nil {
		t.Fatal(err)
	}
	// The file is open by its own name: no second one beside it.
	files, err := filepath.Glob(filepath.Join(dir, "*.db"))
	if err != nil || len(files) != 1 {
		t.Fatalf("files = %q, %v", files, err)
	}
}
