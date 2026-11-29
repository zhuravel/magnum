package factoryread

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/zhuravel/magnum/internal/paths"
)

// A factory that never ran on this machine has no registry: ReadLinks says
// so (ErrNoRegistry, which magnum's rounds read as no links), and creates
// nothing; a file that is no database is an error of its own.
func TestReadLinksOfAFactoryThatNeverRanIsErrNoRegistry(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	if _, err := ReadLinks(t.Context(), l); !errors.Is(err, ErrNoRegistry) {
		t.Fatalf("ReadLinks with no factory.db = %v, want ErrNoRegistry", err)
	}
	if _, err := os.Stat(l.FactoryDB()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ReadLinks made a factory.db: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(l.FactoryDB()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.FactoryDB(), []byte("not a database, and long enough to have a header of sixteen bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLinks(t.Context(), l); err == nil || errors.Is(err, ErrNoRegistry) {
		t.Fatalf("ReadLinks of a file that is no database = %v, want an error of its own", err)
	}
}
