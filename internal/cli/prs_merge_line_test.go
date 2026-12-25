package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// Your own open PRs on the board carry their merge line beside the look's
// verdict: the long local form and the board's word, from the registry's
// facts at the refresh (no call to GitHub). A PR magnum reviews now says
// so; one whose checks magnum has not read is not known yet; and once magnum's
// daemon stopped ticking, every line says its facts are not current, never
// what the registry last held. Another's PR carries none.
func TestTheBoardsOwnRowsCarryTheMergeLine(t *testing.T) {
	f := newInspFixture(t)
	st := prsSeedOwn(t, f)
	defer st.Close()
	ctx := context.Background()
	_, running := inspSeedPR(t, st, "talkable/talkable", 24, store.PRReviewing, func(u *store.PRUpdate) { u.Set("author_login", "zhuravel") })
	later := time.Now().Add(time.Minute)
	for _, n := range []int{20, 23, 24} {
		pr, err := st.PRByRepoNumber(ctx, running.RepoID, n)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(engine.OpenVerdict{Verdict: engine.OpenWaits, Why: "settling until 21:13", Head: pr.HeadSHA, At: later})
		if err := st.SetKV(ctx, engine.KVPROpen(pr.ID), string(b)); err != nil {
			t.Fatal(err)
		}
	}
	a, err := inspOpenApp(f.Ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	rowsAt := func(tick time.Time) map[int]tui.PRBoardRow {
		t.Helper()
		if err := st.SetKV(ctx, store.KVDaemonLastTick, store.FormatTime(tick)); err != nil {
			t.Fatal(err)
		}
		rows, err := prsRows(ctx, st, a.Config, prsOptions{View: tui.ViewAll, Sort: tui.SortUpdated, Desc: true}, prsSelfLogins(a.Config), f.Ctx.Layout)
		if err != nil {
			t.Fatal(err)
		}
		by := map[int]tui.PRBoardRow{}
		for _, r := range rows {
			by[r.Number] = r
		}
		return by
	}
	want := func(by map[int]tui.PRBoardRow, n int, word, line string) {
		t.Helper()
		if o := by[n].Open; o == nil || o.Short != word || o.Line != line {
			t.Errorf("#%d's merge line %+v, want %q: %q", n, o, word, line)
		}
	}
	by := rowsAt(time.Now())
	want(by, 20, "looking", "merge: not known yet · nobody works on it · magnum has not read the checks of abcdef0, magnum has not read GitHub's review decision yet")
	want(by, 24, "review", "merge: not yet · magnum reviews abcdef0 now")
	if o := by[23].Open; o != nil {
		t.Errorf("alice's #23 carries %+v", o)
	}

	by = rowsAt(time.Now().Add(-time.Hour)) // magnum's daemon stopped an hour ago
	for _, n := range []int{20, 24} {
		want(by, n, "looking", "merge: not known yet · magnum's facts of this PR are not current")
	}
}

// The board's merge line keeps what the status comment's says of a head
// whose file list says nothing of its migrations: in a repository with
// staging envs, a PR with no list yet is "not known yet" on the board too
// (magnum cannot tell whether a staging deploy comes first), and one whose
// list is cut at its limit and names no migration is your call, never the
// "yes" the row's own staging fields would give (they say nothing for such
// a list). A whole
// list of the head without a migration clears it. Mutant: the board's
// staging fields override the line's unlisted file list.
func TestTheBoardsMergeLineKeepsAnUnreadFileList(t *testing.T) {
	h := newActHarness(t)
	stagingConfig(h.d.Cfg)
	pr := h.seedPR("talkable/talkable", 5, store.PRReviewed)
	mine := func(files *store.PRFiles) {
		t.Helper()
		if _, err := h.st.UpsertPRFromGitHub(h.ctx, store.GitHubPR{RepoID: pr.RepoID, NodeID: pr.NodeID, Number: pr.Number, URL: pr.URL,
			HeadSHA: pr.HeadSHA, AuthorLogin: new("zhuravel"), GHState: store.GHOpen, ReviewGate: &store.ReviewGate{Decision: "APPROVED"}, CIState: new("SUCCESS"),
			Files: files}); err != nil {
			t.Fatal(err)
		}
	}
	mine(nil)
	h.setStagingRecord(pr.ID, engine.StagingRecord{Head: pr.HeadSHA, Envs: []engine.StagingEnv{{Env: "void", State: "none"},
		{Env: "bart", State: "outdated", InTip: "0ld0000"}}})
	now := time.Now()
	if err := h.st.SetKV(h.ctx, store.KVDaemonLastTick, store.FormatTime(now)); err != nil {
		t.Fatal(err)
	}
	h.setOpenVerdict(pr, engine.OpenVerdict{Verdict: engine.OpenIdle, Why: "nothing open at abc1234 · approved, merge is yours", Head: pr.HeadSHA, At: now})
	line := func() string {
		t.Helper()
		rows, err := prsOptions{}.source(prsSource(h.st, h.d.Cfg, store.BoardFilter{}, []string{"zhuravel"}, h.d.Layout))(h.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Number == 5 && r.Open != nil {
				return r.Open.Line
			}
		}
		t.Fatal("your #5 carries no merge line")
		return ""
	}
	const asks = "magnum cannot tell whether the PR needs a staging deploy first"
	if got := line(); !strings.HasPrefix(got, "merge: not known yet · ") || !strings.Contains(got, asks) {
		t.Errorf("no file list yet: %q, want not known yet with %q", got, asks)
	}
	mine(&store.PRFiles{HeadSHA: pr.HeadSHA, Paths: []string{"app/models/metric.rb"}, Truncated: true})
	const part = "magnum read only a part of the list of its files"
	if got := line(); !strings.HasPrefix(got, "merge: your call · ") || !strings.Contains(got, part) {
		t.Errorf("a list cut at its limit: %q, want your call with %q", got, part)
	}
	mine(&store.PRFiles{HeadSHA: pr.HeadSHA, Paths: []string{"app/models/metric.rb"}})
	if got := line(); strings.Contains(got, "staging") {
		t.Errorf("a whole list without a migration: %q, want no word of a staging", got)
	}
}
