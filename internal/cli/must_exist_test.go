package cli

import (
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/zhuravel/magnum/internal/paths"
)

// A read that finds a registry and opens it a moment later must make none when it was moved away between the two.
func TestTheOpensOfAReadMakeNoRegistry(t *testing.T) {
	root := t.TempDir()
	l := paths.Layout{DataDir: root, StateDir: root}
	if st := openMagnumQuery(l); st != nil {
		t.Error("magnum's registry opened")
	}
	if _, err := openFactoryRead(l); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the factory's registry: %v, want fs.ErrNotExist", err)
	}
	if _, err := openFactoryAgentsStore(l); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the factory's agents store: %v, want fs.ErrNotExist", err)
	}
	if st, err := openFactoryAgents(l); st != nil || err != nil {
		t.Errorf("the factory's agents: %v, %v, want none", st, err)
	}
	if made, err := os.ReadDir(root); err != nil || len(made) != 0 {
		t.Errorf("the reads made %v, %v", made, err)
	}
}
