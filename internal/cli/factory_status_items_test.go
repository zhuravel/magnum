package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// `magnum factory status` names, for each PR the factory fixes whose look's
// verdict is fixing or needs you, the items its fixers work and the ones a
// loop's final cycle left you, in the verdict's words (DECISIONS "The
// factory resolves people's reviews"), in its words and its JSON; a PR
// whose verdict is idle is not named.
func TestFactoryStatusNamesWhatTheFixersWorkAndWhatIsLeftToYou(t *testing.T) {
	dt, _ := factoryInstallTest(t)
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250})
	reg, _ := fixLoopIn(t, dt, registry.PRWorkFixing)
	if _, err := reg.EnsurePRWork(t.Context(), "example/shop", 8); err != nil {
		t.Fatal(err)
	}
	verdict := func(number int, v fixwork.OpenVerdict) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		dir := dt.ctx.Layout.FactoryPRWork("example/shop", number)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "open.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	verdict(7, fixwork.OpenVerdict{Verdict: fixwork.OpenFixing, Why: "fixing, cycle 1 of 3", Head: strings.Repeat("a", 40), At: time.Now(), Open: 7,
		Needs: []fixwork.OpenNeed{{Kind: "review", Reason: fixwork.ReasonRemark, URL: "https://github.com/example/shop/pull/7#pullrequestreview-9001"}}})
	verdict(8, fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at aaaaaaa", Head: strings.Repeat("a", 40), At: time.Now()})
	if code := dt.run("factory", "status"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	actContains(t, dt.stdout.String(), "fix example/shop#7: fixing: fixing, cycle 1 of 3; 6 items for its fixer, 1 left to you")
	if strings.Contains(dt.stdout.String(), "fix example/shop#8") {
		t.Fatalf("the status names an idle PR: %s", dt.stdout)
	}
	dt.stdout.Reset()
	if code := dt.run("factory", "status", "--json"); code != 0 {
		t.Fatalf("--json: exit %d, stderr %s", code, dt.stderr)
	}
	var got struct {
		Fixes []string `json:"fixes"`
	}
	if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, dt.stdout)
	}
	if len(got.Fixes) != 1 || got.Fixes[0] != "example/shop#7: fixing: fixing, cycle 1 of 3; 6 items for its fixer, 1 left to you" {
		t.Fatalf("the JSON's fixes %q, want the one PR's", got.Fixes)
	}
}
