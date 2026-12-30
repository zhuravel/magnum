package slots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
)

// A tool report names the versions the pool wants, adopted and failed on,
// each slot's rendered one and the installed ones with their time, and
// nothing of a slot's environment; what cannot be read is said.
func TestAToolReportNamesVersionsAndNoEnvironment(t *testing.T) {
	dir := t.TempDir()
	slot, main, ruby := filepath.Join(dir, "review1"), filepath.Join(dir, "main"), filepath.Join(dir, "ruby-4.0.1")
	for _, d := range []string{slot, main, ruby} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC)
	if err := os.Chtimes(ruby, at, at); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(slot, MiseLocal), []byte(miseMarker+"\n[env]\nSECRET_SETTING = \"hunter2\"\n[tools]\nruby = \"4.1.0\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := config.Pool{Repo: "talkable/talkable", MiseTools: map[string]string{"ruby": "4", "node": "24"}}
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"mise"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		if c.Args[len(c.Args)-1] == "node" {
			return execx.Result{}, errors.New("mise: broken")
		}
		return execx.Result{Stdout: fmt.Appendf(nil, `[{"version":"4.0.1","installed":true,"install_path":%q},{"version":"4.1.0","installed":false}]`, ruby)}, nil
	}}}}
	kv := map[string]string{KVPoolTool(pool.Repo, "ruby"): `{"version":"4.0.1"}`, KVPoolToolTrial(pool.Repo, "ruby"): `{"version":"4.1.0","cause":"no header"}`}
	src := ToolSource{Run: run, Get: func(_ context.Context, k string) (string, bool, error) { v, ok := kv[k]; return v, ok, nil }}
	got := src.Report(t.Context(), pool, []store.Slot{{Name: "review1", Path: slot, MainClone: main}, {Name: "review2", Path: filepath.Join(dir, "gone"), MainClone: main}})
	r := got["ruby"]
	if r.Selector != "4" || r.Adopted == nil || r.Adopted.Version != "4.0.1" || r.Failed == nil || r.Failed.Cause != "no header" ||
		len(r.Slots) != 1 || r.Slots["review1"] != "4.1.0" || len(r.Installed) != 1 || !r.Installed[0].At.Equal(at) || len(r.Unknown) != 0 {
		t.Errorf("ruby %+v", r)
	}
	if n := got["node"]; len(n.Unknown) != 1 || n.Unknown[0] != "the installed versions" {
		t.Errorf("node %+v, want what could not be read", n)
	}
	kv[KVPoolToolTrial(pool.Repo, "ruby")] = `{"version":"4.1.0","cause":"no header","machine":"plan9/mips"}`
	if r := src.Report(t.Context(), pool, nil)["ruby"]; r.Failed != nil {
		t.Errorf("a failure of another machine is reported as this one's: %+v", r.Failed)
	}
	if b, _ := json.Marshal(got); strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "SECRET") {
		t.Errorf("the report holds the slot's environment: %s", b)
	}
}
