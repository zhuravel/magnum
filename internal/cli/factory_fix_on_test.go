package cli

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The factory daemon wires the fix lane (the reviewer's P3-2 on T4a.1):
// magnum's registry as the lane reads it (Deps.Fixes; without it the lane
// answers that there is no fix lane) and the refresh of the fixer's
// identity (Deps.RefreshIdentity; without it the fixer's App token runs out
// after its hour while the turn runs on). A refresh of an App identity whose
// token ends within 15 minutes rewrites its gh config dir, where the fixer's
// pane reads the token: the first refresh writes the first token, which
// ends in 10 minutes, and the next one writes a new token.
func TestTheFactoryDaemonWiresTheFixLane(t *testing.T) {
	home := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "fixer-app.pem")
	if err := os.WriteFile(keyFile, commentKey(), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "fixer-app", Kind: "app", Login: "fixer-app[bot]", AppID: 7, InstallationID: 8,
		ClientID: "Iv1.fix", PrivateKeyFile: keyFile}}
	c := &Context{Version: "test", Layout: paths.Layout{Home: home}, Config: cfg, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	storetest.Seed(t, c.Layout.FactoryAgentsDB())
	registrytest.Seed(t, c.Layout.FactoryDB())
	d, err := buildFactoryDaemon(c, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not build: %v", err)
	}
	defer d.Close()
	if d.deps.Fixes == nil {
		t.Fatal("the factory daemon's engine has no magnum registry for the fix lane (Deps.Fixes)")
	}
	if d.deps.RefreshIdentity == nil {
		t.Fatal("the factory daemon's engine refreshes no fixer's identity (Deps.RefreshIdentity)")
	}
	// T4a.2: the fix lane's requests to magnum (the re-review of the fixer's
	// push, its abort, the PR's attention) go through magnum's writer, which
	// refuses a registry that is not there rather than make one.
	if d.deps.MagnumRequests == nil {
		t.Fatal("the factory daemon's engine writes magnum no request (Deps.MagnumRequests)")
	}
	if _, err := d.deps.MagnumRequests.EnqueueRequest(context.Background(), "review", nil); err == nil ||
		!strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a request to a magnum that never ran here = %v, want it refused", err)
	}
	if _, err := os.Stat(c.Layout.DB()); err == nil {
		t.Fatal("the writer made magnum's registry")
	}
	// T4a.3a: the fix lane reads a PR's threads as the poll identity, a
	// client of its own per identity, never as your gh login.
	if d.deps.Threads == nil {
		t.Fatal("the factory daemon's engine reads no PR's threads (Deps.Threads)")
	}
	if rd, ok := d.deps.Threads.Reader("fixer-app"); !ok || rd == nil {
		t.Fatal("no thread reader of a declared identity")
	}
	if _, ok := d.deps.Threads.Reader("nobody"); ok {
		t.Fatal("a thread reader of an identity the config does not declare")
	}
	// T4a.3a2: the decide posts your replies with a client of its own per
	// identity, the thread reads' (factory.ThreadClients).
	if d.deps.Replies == nil {
		t.Fatal("the factory daemon's engine posts no reply of yours (Deps.Replies)")
	}
	// T4c.1 (P3-1 of its review, T4c.2's item 0): the merge of a PR's parent
	// and the held merge run only with their git, the PR's details and the
	// fixer App's pushes wired; without them every merge of the parent is
	// skipped without a word, and the rigs wire their own.
	if d.deps.MergeGit == nil || d.deps.Details == nil || d.deps.Pushes == nil {
		t.Fatalf("the factory daemon's engine merges no parent: MergeGit %v, Details %v, Pushes %v", d.deps.MergeGit != nil,
			d.deps.Details != nil, d.deps.Pushes != nil)
	}
	if rp, ok := d.deps.Replies.Replier("fixer-app"); !ok || rp == nil {
		t.Fatal("no replier of a declared identity")
	}

	var mu sync.Mutex
	tokens := []struct {
		token string
		ends  time.Duration
	}{{"ghs_first", 10 * time.Minute}, {"ghs_second", time.Hour}}
	mints := 0
	d.ids.run = &execx.Fake{Rules: []execx.Rule{{Prefix: commentMint, Fn: func(execx.Cmd) (execx.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		tok := tokens[min(mints, len(tokens)-1)]
		mints++
		return execx.Result{Stdout: []byte("HTTP/2.0 201 Created\nContent-Type: application/json\r\n\r\n" +
			`{"token":"` + tok.token + `","expires_at":"` + time.Now().Add(tok.ends).UTC().Format(time.RFC3339) + `"}`)}, nil
	}}}}
	hosts := filepath.Join(c.Layout.GhConfigDir("fixer-app"), "hosts.yml")
	holds := func(token string) bool {
		b, err := os.ReadFile(hosts)
		return err == nil && strings.Contains(string(b), token)
	}
	if err := d.deps.RefreshIdentity(context.Background(), "fixer-app"); err != nil {
		t.Fatalf("the first refresh: %v", err)
	}
	if !holds("ghs_first") {
		t.Fatalf("the gh config dir after the first refresh does not hold its token (%s)", hosts)
	}
	if err := d.deps.RefreshIdentity(context.Background(), "fixer-app"); err != nil {
		t.Fatalf("the refresh within 15 minutes of the token's end: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); !holds("ghs_second"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			mu.Lock()
			n := mints
			mu.Unlock()
			t.Fatalf("a refresh within 15 minutes of the token's end did not rewrite the gh config dir with a new token (%d mints)", n)
		}
	}
}

// The review daemon runs its engine with [factory] fix = "on" as you set it
// (T7's last commit lifts the refusal; before it, a daemon that started on
// "on" took it as off and warned, the reviewer's P3-2 on T4a.1): no warning,
// and the engine's handover gate (`magnum fix --handover`, which magnum's
// daemon answers by cfg.Factory.Fixes) takes the key, so PRs hand over to
// the factory as the move's earlier branches built.
func TestTheReviewDaemonRunsWithFixOn(t *testing.T) {
	dt := newDaemonGroupTest(t)
	dt.ctx.preset.Factory.Fix = config.FactoryFixOn
	ran, fixes := false, false
	daemonSys.RunEngine = func(_ context.Context, c *Context, _ daemonOptions) (daemonDryRunReport, error) {
		ran, fixes = true, c.Config.Factory.Fixes()
		return daemonDryRunReport{}, nil
	}
	if code := dt.run("daemon"); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, dt.stderr)
	}
	if !ran || !fixes {
		t.Fatalf("the review daemon's engine ran %v with the factory fixing %v, want it run with [factory] fix = \"on\"", ran, fixes)
	}
	if s := dt.stderr.String(); strings.Contains(s, "warning") || strings.Contains(s, "refused") {
		t.Errorf("the daemon warned of fix = \"on\": %s", s)
	}
}

// [factory] fix = "on" is accepted (T7's last commit lifts the refusal, now
// that the CLI's fix commands, `magnum fix --wait` and `magnum open` reach
// the factory's loop): `magnum config`, which daemon-restart, install and
// factory install run with the build that will run, passes with it and
// names no refusal, and the factory daemon builds with the key on and its
// fix lane wired, with no warning of the key in its log.
func TestFixOnLoadsAndTheFactoryDaemonFixes(t *testing.T) {
	storetest.Serial(t)
	f := newInspFixture(t)
	on := config.Defaults()
	on.Factory.Fix = config.FactoryFixOn
	c := &Context{Version: "test", Layout: f.Ctx.Layout, preset: on, Stdout: f.Out, Stderr: f.Err}
	if code := execute(c, []string{"config"}); code != 0 {
		t.Fatalf("magnum config with [factory] fix = \"on\": exit %d, want 0 (stderr %q)", code, f.Err.String())
	}
	if s := f.Err.String(); strings.Contains(s, "refused") || strings.Contains(s, "factory.fix") {
		t.Errorf("magnum config says of fix = \"on\": %q", s)
	}

	home := t.TempDir()
	cfg := config.Defaults()
	cfg.Factory.Fix = config.FactoryFixOn
	dc := &Context{Version: "test", Layout: paths.Layout{Home: home}, Config: cfg, Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	storetest.Seed(t, dc.Layout.FactoryAgentsDB())
	registrytest.Seed(t, dc.Layout.FactoryDB())
	d, err := buildFactoryDaemon(dc, slog.LevelInfo)
	if err != nil {
		t.Fatalf("the factory daemon does not build: %v", err)
	}
	defer d.Close()
	if !dc.Config.Factory.Fixes() || d.deps.Fixes == nil {
		t.Fatalf("the factory daemon fixes %v with its lane's registry %v, want [factory] fix = \"on\" kept and the lane wired",
			dc.Config.Factory.Fixes(), d.deps.Fixes != nil)
	}
	b, err := os.ReadFile(dc.Layout.FactoryLog())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "refused by this build") || strings.Contains(string(b), "factory.fix") {
		t.Errorf("the factory daemon's log names a refusal of the key:\n%s", b)
	}
}
