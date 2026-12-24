package cli

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// Your own open PRs on the board carry their merge line beside the look's
// verdict: the long local form and the board's word, from the registry's
// facts at the refresh (no call to GitHub). A PR magnum reviews now says
// so; one magnum has not reviewed is not known yet; and once magnum's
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
	want(by, 20, "looking", "merge: not known yet · nobody works on it · magnum has not reviewed abcdef0, magnum has not read the checks of abcdef0, magnum has not read GitHub's review decision yet")
	want(by, 24, "review", "merge: not yet · magnum reviews abcdef0 now")
	if o := by[23].Open; o != nil {
		t.Errorf("alice's #23 carries %+v", o)
	}

	by = rowsAt(time.Now().Add(-time.Hour)) // magnum's daemon stopped an hour ago
	for _, n := range []int{20, 24} {
		want(by, n, "looking", "merge: not known yet · magnum's facts of this PR are not current")
	}
}
