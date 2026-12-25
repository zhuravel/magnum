package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum factory status` names the flag on a flagged PR's work only when
// no fallback judge takes its reviews over (factory.CodexFlagLines), in its
// words and its JSON; a PR without a flag is not named.
func TestFactoryStatusNamesTheCodexFlagOfAPRsWork(t *testing.T) {
	for fallback, named := range map[string]bool{"claude-judge": false, "": true} {
		t.Run("fallback "+strconv.Quote(fallback), func(t *testing.T) { factoryStatusFlag(t, fallback, named) })
	}
}

func factoryStatusFlag(t *testing.T, fallback string, named bool) {
	t.Helper()
	dt, _ := factoryInstallTest(t)
	cfg := *dt.ctx.preset
	cfg.Pipeline.JudgeFallback = fallback
	dt.ctx.preset = &cfg
	writeFactoryWork(t, dt.ctx.Layout, factory.WorkRecord{PID: 250})
	reg, id := fixLoopIn(t, dt, registry.PRWorkHeld)
	if _, _, err := reg.MarkCodex(t.Context(), id, fixwork.CodexMark{Kind: "codex", Role: "codex-judge", Run: "r-local-1",
		Head: strings.Repeat("b", 40), At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.EnsurePRWork(t.Context(), "example/shop", 8); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "status"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	const line = "example/shop#7: Codex flagged by the factory · no judge of another kind"
	if strings.Contains(dt.stdout.String(), "codex flag "+line) != named || strings.Contains(dt.stdout.String(), "flagged") != named {
		t.Fatalf("the status names the flag: want %v: %s", named, dt.stdout)
	}
	if strings.Contains(dt.stdout.String(), "example/shop#8: Codex") {
		t.Fatalf("the status names a flag on a PR without one: %s", dt.stdout)
	}
	dt.stdout.Reset()
	if code := dt.run("factory", "status", "--json"); code != 0 {
		t.Fatalf("--json: exit %d, stderr %s", code, dt.stderr)
	}
	var got struct {
		CodexFlags []string `json:"codex_flags"`
	}
	if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, dt.stdout)
	}
	want := []string{line}
	if !named {
		want = nil
	}
	if !slices.Equal(got.CodexFlags, want) {
		t.Fatalf("the JSON's codex_flags %q, want %q", got.CodexFlags, want)
	}
}

// The factory daemon's builder wires the reader of magnum's Codex flags
// (Deps.Magnum's CodexFlags, read only): it reads a PR's flag from
// magnum's registry, a record that does not parse as a flag still, and a
// PR magnum does not know as none (CF2 of the codexflag brief: a nil
// reader would read no flag at all).
func TestTheFactoryDaemonReadsMagnumsCodexFlags(t *testing.T) {
	home := t.TempDir()
	c := &Context{Version: "test", Layout: paths.Layout{Home: home}, Config: config.Defaults(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	if err := c.Layout.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	storetest.Seed(t, c.Layout.FactoryAgentsDB())
	registrytest.Seed(t, c.Layout.FactoryDB())
	st := storetest.OpenFile(t, c.Layout.DB())
	ctx := context.Background()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, n := range []int{7, 8} {
		up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_" + string(rune('0'+n)), Number: n,
			URL: "https://github.com/example/shop/pull/7", HeadSHA: strings.Repeat("ab", 20), GHState: store.GHOpen, InitialState: store.PRIneligible,
			Identity: "zhuravel"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, up.PR.ID)
	}
	b, _ := json.Marshal(engine.CodexFlag{Kind: "codex", Role: "codex-judge", Run: "r-3", At: time.Now(), By: "round 3", Fallback: "claude-judge"})
	if err := st.SetKV(ctx, store.KVPRCodexFlag(ids[0]), string(b)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, store.KVPRCodexFlag(ids[1]), "{not json"); err != nil {
		t.Fatal(err)
	}
	d, err := buildFactoryDaemon(c, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not build: %v", err)
	}
	defer d.Close()
	if d.deps.Magnum == nil {
		t.Fatal("the factory daemon's engine has no reader of magnum's registry (Deps.Magnum): it would read no Codex flag")
	}
	refs := []factory.PRRef{{Repo: "example/shop", Number: 7}, {Repo: "example/shop", Number: 8}, {Repo: "example/shop", Number: 9}}
	flags, err := d.deps.Magnum.CodexFlags(ctx, refs)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := flags[refs[0]]; !ok || f.Role != "codex-judge" || f.Short() != "Codex flagged · judge claude-judge" {
		t.Fatalf("the flag of #7 = %+v, %v", f, ok)
	}
	if f, ok := flags[refs[1]]; !ok || f.Kind != "codex" {
		t.Fatalf("the unparsable flag of #8 = %+v, %v, want a flag still", f, ok)
	}
	if _, ok := flags[refs[2]]; ok || len(flags) != 2 {
		t.Fatalf("flags %+v, want none for a PR magnum does not know", flags)
	}
}
