package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// fixCheckTest is a daemon group test whose config watches example under
// autofix "open" with your login zhuravel, magnum's daemon running (its
// pidfile names this process, its last tick and the watch's poll now) on a
// registry at the newest schema (st).
func fixCheckTest(t *testing.T) (*daemonGroupTest, *store.Store) {
	t.Helper()
	storetest.Serial(t)
	dt := newDaemonGroupTest(t)
	cfg := *dt.ctx.preset
	cfg.Identities = []config.Identity{{Name: "zhuravel", Kind: "gh", Login: "zhuravel"}}
	cfg.Watches = []config.Watch{{Owner: "example", Include: []string{"*"}, Identity: "zhuravel", Autofix: config.AutofixOpen}}
	dt.ctx.preset = &cfg
	l := dt.ctx.Layout
	if err := l.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	st := storetest.OpenFile(t, l.DB())
	if err := os.MkdirAll(filepath.Dir(l.Pid()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.Pid(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dt, st
}

// fixCheckKV stores value (JSON for a struct) under key in st.
func fixCheckKV(t *testing.T, st *store.Store, key string, value any) {
	t.Helper()
	s, ok := value.(string)
	if !ok {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		s = string(b)
	}
	if err := st.SetKV(t.Context(), key, s); err != nil {
		t.Fatal(err)
	}
}

// `magnum factory fix` takes exactly one check: none, or two, is refused
// with its usage, and an argument --compare does not take too.
func TestFactoryFixTakesExactlyOneCheck(t *testing.T) {
	dt, _ := fixCheckTest(t)
	for _, args := range [][]string{{"fix"}, {"fix", "--json"}, {"fix", "--compare", "example/shop#7"}, {"fix", "--compare", "--imported"},
		{"fix", "--imported", "example/shop#7"}} {
		dt.stdout.Reset()
		dt.stderr.Reset()
		if code := dt.run("factory", args...); code != 2 || !strings.Contains(dt.stderr.String(), "usage: magnum factory fix") {
			t.Errorf("%q: exit %d, stderr %q; want its usage, exit 2", args, code, dt.stderr)
		}
	}
}

// --compare prints each difference of the factory's verdict from magnum's
// with both values and exits 1; --json gives the same, and exits 1 too.
// Here magnum's row says nothing is open on your PR where its attention is
// asked for.
func TestTheCompareNamesEachDifferenceAndExitsOne(t *testing.T) {
	dt, st := fixCheckTest(t)
	ctx := t.Context()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	head := strings.Repeat("ab", 20)
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_7", Number: 7, URL: "https://github.com/example/shop/pull/7",
		HeadSHA: head, GHState: store.GHOpen, InitialState: store.PRQueued, Identity: "zhuravel", AuthorLogin: new("zhuravel")})
	if err != nil {
		t.Fatal(err)
	}
	moved := time.Now().Add(-3 * time.Hour)
	if err := st.TransitionPR(ctx, up.PR.ID, nil, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("reviewed_sha", head)
		u.Set("head_changed_at", moved)
		u.Set("activity_at", moved)
	}); err != nil {
		t.Fatal(err)
	}
	fixCheckKV(t, st, engine.KVPRAttention(up.PR.ID), "blocked")
	pr, err := st.PRByID(ctx, up.PR.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	fixCheckKV(t, st, "pr."+strconv.FormatInt(pr.ID, 10)+".fix_seen", fixwork.Ledger{Since: moved, Read: fixwork.LedgerRead{
		Print: head + "||" + moved.UTC().Format(time.RFC3339Nano) + "|0", At: now.Add(-time.Minute), Head: head}})
	fixCheckKV(t, st, engine.KVPROpen(pr.ID), fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at ababab", Head: head, At: now})
	fixCheckKV(t, st, store.KVDaemonLastTick, store.FormatTime(now))
	fixCheckKV(t, st, store.KVWatchPoll("example"), engine.WatchPoll{LastOK: now}.Value())

	if code := dt.run("factory", "fix", "--compare"); code != 1 {
		t.Fatalf("exit %d, want 1 on a difference; stdout:\n%s\nstderr: %s", code, dt.stdout, dt.stderr)
	}
	out := dt.stdout.String()
	for _, want := range []string{"example/shop#7: DIFFERS", `verdict: magnum "idle", the factory "needs_you"`,
		`why: magnum "nothing open at ababab", the factory "needs your attention (blocked)"`, "unexplained: the switch stops here"} {
		if !strings.Contains(out, want) {
			t.Errorf("stdout lacks %q:\n%s", want, out)
		}
	}
	dt.stdout.Reset()
	if code := dt.run("factory", "fix", "--compare", "--json"); code != 1 {
		t.Fatalf("--json: exit %d, want 1", code)
	}
	var got factory.FixCompare
	if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil {
		t.Fatalf("--json: %v:\n%s", err, dt.stdout)
	}
	if len(got.PRs) != 1 || got.PRs[0].PR != "example/shop#7" || got.Unexplained == 0 || got.PRs[0].Factory.Verdict != fixwork.OpenNeedsYou {
		t.Fatalf("--json: %+v, want #7's differences", got)
	}
}

// --imported prints the counts per kind, and a PR the factory fixes whose
// handover was not imported yet (no factory registry on the Mac yet)
// fails it: exit 1. With no PR handed over, everything matches: exit 0.
func TestFactoryFixImportedPrintsTheCountsAndStopsOnAPRNotImported(t *testing.T) {
	dt, st := fixCheckTest(t)
	if code := dt.run("factory", "fix", "--imported"); code != 0 || !strings.Contains(dt.stdout.String(), "fix_seen: magnum 0, imported 0") ||
		!strings.Contains(dt.stdout.String(), "the imported records match magnum's") {
		t.Fatalf("no PR handed over: exit %d, stdout:\n%s\nstderr: %s", code, dt.stdout, dt.stderr)
	}
	ctx := t.Context()
	repo, err := st.UpsertRepo(ctx, store.Repo{NodeID: "R_shop", Owner: "example", Name: "shop", Mode: store.RepoModePerPR})
	if err != nil {
		t.Fatal(err)
	}
	up, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_7", Number: 7, URL: "https://github.com/example/shop/pull/7",
		HeadSHA: strings.Repeat("ab", 20), GHState: store.GHOpen, InitialState: store.PRQueued, Identity: "zhuravel", AuthorLogin: new("zhuravel")})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := fixwork.FixOwner{Owner: fixwork.OwnerFactory, At: time.Now().Add(-time.Minute), By: "magnum fix --handover"}.Value()
	if err != nil {
		t.Fatal(err)
	}
	fixCheckKV(t, st, fixwork.KVPRFixOwner(up.PR.ID), owner)
	dt.stdout.Reset()
	if code := dt.run("factory", "fix", "--imported"); code != 1 || !strings.Contains(dt.stdout.String(), "example/shop#7: FAILS: not imported for its handover") {
		t.Fatalf("a PR not imported yet: exit %d, stdout:\n%s", code, dt.stdout)
	}
	dt.stdout.Reset()
	if code := dt.run("factory", "fix", "--imported", "--json"); code != 1 {
		t.Fatalf("--json: exit %d, want 1", code)
	}
	var got factory.ImportCheck
	if err := json.Unmarshal(dt.stdout.Bytes(), &got); err != nil || got.Differences != 1 || len(got.Apart) != 1 || !got.Apart[0].Fails {
		t.Fatalf("--json: %+v, %v; want #7 failing", got, err)
	}
}
