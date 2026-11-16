package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/internal/tui"
)

// The board and `magnum status` show a PR's fix loop as the daemon keeps it:
// a fixer at work in the state cell ("fixing 1/3 · claude-fix") and on the
// card's fix line with who started it, when, and the report; a loop waiting
// for its re-review shows the PR's normal state; and a PR switched out of
// autofix carries "fix off" among its flags and says since when and by whom.
func TestBoardRowsAndTheStatusCardCarryTheFixLoop(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	prOf := func(n int) store.PR {
		pr, err := st.PRByRepoNumber(ctx, repo.ID, n)
		if err != nil {
			t.Fatal(err)
		}
		return pr
	}
	setJSON := func(key string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(ctx, key, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	started := now.Add(-30 * time.Minute)
	report := "/state/reviews/talkable/talkable/11920/abcdef012345/claude-fix.md"
	fixing, off, reviewing := prOf(11920), prOf(11930), prOf(11931)
	setJSON(engine.KVPRFix(fixing.ID), engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseFixing, Since: fixing.HeadSHA,
		Head: fixing.HeadSHA, By: "magnum fix", Report: report, StartedAt: started, Role: "claude-fix"})
	setJSON(engine.KVPRFixOff(off.ID), engine.FixOff{Since: started, By: "magnum fix --off"})
	setJSON(engine.KVPRFix(reviewing.ID), engine.FixState{Cycle: 2, Cap: 3, Phase: engine.FixPhaseReviewing, By: "autofix",
		Report: report, StartedAt: started, Role: "claude-fix"})

	rows, err := prsSource(st, d.Config, store.BoardFilter{}, nil, d.Layout)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byNum := map[int]tui.PRBoardRow{}
	for _, r := range rows {
		byNum[r.Number] = r
	}
	if r := byNum[11920]; r.Fixing != "fixing 1/3 · claude-fix" || !r.FixLoop || r.FixOff {
		t.Errorf("the fixing row: Fixing %q, FixLoop %v, FixOff %v", r.Fixing, r.FixLoop, r.FixOff)
	}
	if r := byNum[11930]; r.Fixing != "" || r.FixLoop || !r.FixOff {
		t.Errorf("the fix-off row: Fixing %q, FixLoop %v, FixOff %v", r.Fixing, r.FixLoop, r.FixOff)
	}
	if r := byNum[11931]; r.Fixing != "" || !r.FixLoop {
		t.Errorf("a loop waiting for its re-review: Fixing %q, FixLoop %v", r.Fixing, r.FixLoop)
	}
	if s := prsStateCell(byNum[11920], now); !strings.Contains(s, ",fixing") {
		t.Errorf("STATE of the fixing row = %q", s)
	}
	if s := prsStateCell(byNum[11930], now); !strings.Contains(s, ",fix-off") {
		t.Errorf("STATE of the fix-off row = %q", s)
	}
	for n, want := range map[int]string{11920: `"fixing": "fixing 1/3 · claude-fix"`, 11930: `"fix_off": true`, 11931: `"fix_loop": true`} {
		var js bytes.Buffer
		if err := writeJSON(&js, prsJSONOf(byNum[n])); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(js.String(), want) {
			t.Errorf("tui --json of %d lacks %s:\n%s", n, want, js.String())
		}
	}

	clock := inspClock(now, started)
	for _, tc := range []struct {
		ref, want string
	}{
		{ref: "11920", want: "  fix:       cycle 1 of 3 · claude-fix · started by magnum fix " + clock + " · report " + report + "\n"},
		{ref: "11931", want: "  fix:       cycle 2 of 3 · claude-fix · started by autofix " + clock + " · report " + report + "\n"},
		{ref: "11930", want: "  fix:       off since " + clock + " (magnum fix --off)\n"},
	} {
		r, err := statusGather(ctx, d, statusOptions{Ref: tc.ref})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		statusRender(&out, r)
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("card of %s lacks %q:\n%s", tc.ref, tc.want, out.String())
		}
	}
	r, err := statusGather(ctx, d, statusOptions{Ref: "11950"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	statusRender(&out, r)
	if strings.Contains(out.String(), "cycle") || strings.Contains(out.String(), "off since") {
		t.Errorf("a PR without a loop or the flag:\n%s", out.String())
	}

	r, err = statusGather(ctx, d, statusOptions{Ref: "11920"})
	if err != nil {
		t.Fatal(err)
	}
	var js bytes.Buffer
	if err := writeJSON(&js, r); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js.String(), `"phase": "fixing"`) || !strings.Contains(js.String(), `"role": "claude-fix"`) {
		t.Errorf("JSON lacks the loop:\n%s", js.String())
	}
}

// The board reads the fix loop of a PR the factory fixes from the factory
// (the twin of tui/prboard_fix_test's reader rows, at the row's source):
// the state cell says its fixer at work in magnum's words
// ("fixing 1/3 · fx-fixer"), its local round and its push in its own
// ("fixing 1/3 · local review", "fixing 2/3 · pushing"), a loop waiting for
// magnum's re-review or with its next cycle in line is a loop K aborts (a
// first cycle in line is a held fix, no loop yet, as magnum's), your
// opt-out is the factory's (pr_work.fix_off), f's question names the
// factory's fixer, and e opens the factory's held-merge.diff. Magnum's own
// rows of such a PR (its loop, its opt-out, from before the flip) show
// nothing. A PR magnum fixes, one whose owner row does not parse and one
// going back to magnum read magnum's rows; a PR the factory fixes that it
// has no work of shows no loop. One refresh reads the factory's registry
// once, for the PRs it fixes alone.
func TestTheBoardReadsTheFactorysLoopOfAPRItFixes(t *testing.T) {
	storetest.Serial(t)
	_, st, d, _ := statusFixture(t)
	withFactoryFixer(t, d.Config)
	reads := countLoopReads(t)
	f := newFixFactory(t, st, d.Layout)
	prs := map[int]store.PR{}
	for n := 1; n <= 12; n++ {
		_, prs[n] = inspSeedPR(t, st, trialRepo, n, store.PRReviewed, nil)
	}
	for _, n := range []int{1, 2, 3, 4, 5, 6, 9, 11, 12} {
		f.own(prs[n])
	}
	f.work(trialRepo, 11, registry.PRWorkQueued, 2, nil)
	f.work(trialRepo, 12, registry.PRWorkQueued, 1, nil)
	f.work(trialRepo, 1, registry.PRWorkFixing, 1, nil)
	f.work(trialRepo, 2, registry.PRWorkLocalReview, 1, nil)
	f.work(trialRepo, 3, registry.PRWorkPushing, 2, nil)
	f.work(trialRepo, 4, registry.PRWorkReviewing, 2, nil)
	f.work(trialRepo, 5, registry.PRWorkIdle, 0, func(u *registry.PRWorkUpdate) {
		u.FixOff(&fixwork.FixOff{Since: time.Now(), By: "magnum fix --off"})
	})
	f.work(trialRepo, 6, registry.PRWorkHeld, 1, nil)
	diff := f.held(trialRepo, 6)
	f.fixRow(prs[4], engine.FixPhaseFixing, 1) // magnum's, from before the flip
	f.kv(engine.KVPRFixOff(prs[1].ID), engine.FixOff{Since: time.Now(), By: "magnum fix --off"})
	f.fixRow(prs[7], engine.FixPhaseFixing, 1)
	f.kv(engine.KVPRFixOff(prs[7].ID), engine.FixOff{Since: time.Now(), By: "magnum fix --off"})
	f.kv(fixwork.KVPRFixOwner(prs[8].ID), "{")
	f.fixRow(prs[8], engine.FixPhaseFixing, 2)
	f.ownRow(prs[10], fixwork.FixOwner{Owner: fixwork.OwnerReturning, At: time.Now(), Flipped: time.Now().Add(-time.Hour)})
	f.fixRow(prs[10], engine.FixPhaseReviewing, 1)

	rows, err := prsSource(st, d.Config, store.BoardFilter{}, nil, d.Layout)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byNum := map[int]tui.PRBoardRow{}
	for _, r := range rows {
		if r.Owner+"/"+r.Repo == trialRepo {
			byNum[r.Number] = r
		}
	}
	for _, tc := range []struct {
		n             int
		fixing        string
		loop, off     bool
		fixer, merged string
	}{
		{1, "fixing 1/3 · fx-fixer", true, false, "fixer-app[bot]", ""},
		{2, "fixing 1/3 · local review", true, false, "fixer-app[bot]", ""},
		{3, "fixing 2/3 · pushing", true, false, "fixer-app[bot]", ""},
		{4, "", true, false, "fixer-app[bot]", ""},
		{5, "", false, true, "fixer-app[bot]", ""},
		{6, "", false, false, "fixer-app[bot]", diff},
		{7, "fixing 1/3 · claude-fix", true, true, "zhuravel", ""},
		{8, "fixing 2/3 · claude-fix", true, false, "zhuravel", ""},
		{9, "", false, false, "fixer-app[bot]", ""},
		{10, "", true, false, "zhuravel", ""},
		{11, "", true, false, "fixer-app[bot]", ""},
		{12, "", false, false, "fixer-app[bot]", ""},
	} {
		r := byNum[tc.n]
		if r.Fixing != tc.fixing || r.FixLoop != tc.loop || r.FixOff != tc.off || r.Fixer != tc.fixer || r.HeldMerge != tc.merged || r.FixUnread != "" {
			t.Errorf("#%d: Fixing %q, FixLoop %v, FixOff %v, Fixer %q, HeldMerge %q, FixUnread %q; want %q, %v, %v, %q, %q", tc.n, r.Fixing,
				r.FixLoop, r.FixOff, r.Fixer, r.HeldMerge, r.FixUnread, tc.fixing, tc.loop, tc.off, tc.fixer, tc.merged)
		}
	}
	if len(*reads) != 1 {
		t.Fatalf("one refresh read the factory's fix loops %d times, want once", len(*reads))
	}
	var asked []int
	for _, p := range (*reads)[0] {
		asked = append(asked, p.Number)
	}
	slices.Sort(asked)
	if !slices.Equal(asked, []int{1, 2, 3, 4, 5, 6, 9, 11, 12}) {
		t.Errorf("the read asked for %v, want the PRs the factory fixes alone", asked)
	}
}

// A PR the factory fixes whose factory registry cannot be read says so on
// its board row in the factory's words (factoryread.Unreadable), shown on
// its card and in `magnum tui --json` (fix_unread), and shows no loop, no
// opt-out and no held merge: never magnum's rows of it, which are from
// before the flip. A PR magnum fixes still shows magnum's loop.
func TestTheBoardSaysWhenTheFactorysLoopCannotBeRead(t *testing.T) {
	_, st, d, now := statusFixture(t)
	if err := os.MkdirAll(filepath.Dir(d.Layout.FactoryDB()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(d.Layout.FactoryDB(), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fixFactory{t: t, st: st, l: d.Layout}
	_, owned := inspSeedPR(t, st, trialRepo, 1, store.PRReviewed, nil)
	_, magnums := inspSeedPR(t, st, trialRepo, 2, store.PRReviewed, nil)
	f.own(owned)
	f.fixRow(owned, engine.FixPhaseFixing, 1)
	f.kv(engine.KVPRFixOff(owned.ID), engine.FixOff{Since: now, By: "magnum fix --off"})
	f.fixRow(magnums, engine.FixPhaseFixing, 1)
	rows, err := prsSource(st, d.Config, store.BoardFilter{}, nil, d.Layout)(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var one, two tui.PRBoardRow
	for _, r := range rows {
		switch {
		case r.Owner+"/"+r.Repo != trialRepo:
		case r.Number == 1:
			one = r
		case r.Number == 2:
			two = r
		}
	}
	if one.Fixing != "" || one.FixLoop || one.FixOff || one.HeldMerge != "" ||
		!strings.HasPrefix(one.FixUnread, "the factory fixes this PR, and its fix loop cannot be read (") {
		t.Errorf("the PR the factory fixes: %+v", one)
	}
	if two.Fixing != "fixing 1/3 · claude-fix" || two.FixUnread != "" {
		t.Errorf("the PR magnum fixes: Fixing %q, FixUnread %q", two.Fixing, two.FixUnread)
	}
	var js bytes.Buffer
	if err := writeJSON(&js, prsJSONOf(one)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(js.String(), `"fix_unread": "the factory fixes this PR, and its fix loop cannot be read (`) {
		t.Errorf("tui --json lacks fix_unread:\n%s", js.String())
	}
}

// The card's fix line names what the loop's last cycle did to the fixer's
// conversation, after the role: a compaction with its figures, or a fresh
// session with why, as the loop's row records it; `--json` carries it as
// "context".
func TestTheStatusCardNamesTheFixersCompaction(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	started := now.Add(-30 * time.Minute)
	for _, tc := range []struct {
		n, cycle      int
		context, want string
	}{
		{11920, 2, "compacted 82% → 31%", "  fix:       cycle 2 of 3 · claude-fix · compacted 82% → 31% · started by magnum fix "},
		{11931, 3, "fresh session (82% after /compact)", "  fix:       cycle 3 of 3 · claude-fix · fresh session (82% after /compact) · started by magnum fix "},
	} {
		pr, err := st.PRByRepoNumber(ctx, repo.ID, tc.n)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(engine.FixState{Cycle: tc.cycle, Cap: 3, Phase: engine.FixPhaseReviewing, By: "magnum fix", StartedAt: started,
			Role: "claude-fix", Context: tc.context})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(ctx, engine.KVPRFix(pr.ID), string(b)); err != nil {
			t.Fatal(err)
		}
		r, err := statusGather(ctx, d, statusOptions{Ref: strconv.Itoa(tc.n)})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		statusRender(&out, r)
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("card of %d lacks %q:\n%s", tc.n, tc.want, out.String())
		}
		var js bytes.Buffer
		if err := writeJSON(&js, r); err != nil {
			t.Fatal(err)
		}
		if want, _ := json.Marshal(tc.context); !strings.Contains(js.String(), `"context": `+string(want)) {
			t.Errorf("JSON of %d lacks the context %s:\n%s", tc.n, want, js.String())
		}
	}
}

// A loop whose settle confirms its fixer's push while GitHub does not answer
// is still at work on the board ("fixing 1/3 · confirming b2b2b2b") and says
// so on the card's fix line, and `daemon-restart --drain` does not wait for
// it: a restart fails it as unconfirmed, which the poll settles once GitHub
// shows the push.
func TestALoopThatConfirmsItsPushSaysSoAndHoldsNoDrain(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, 11920)
	if err != nil {
		t.Fatal(err)
	}
	const pushed = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	b, err := json.Marshal(engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseFixing, By: "magnum fix", StartedAt: now.Add(-30 * time.Minute),
		Role: "claude-fix", Confirm: &engine.FixConfirm{Head: pushed, Since: now.Add(-4 * time.Minute)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVPRFix(pr.ID), string(b)); err != nil {
		t.Fatal(err)
	}
	rows, err := prsSource(st, d.Config, store.BoardFilter{}, nil, d.Layout)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(rows, func(r tui.PRBoardRow) bool { return r.Number == 11920 }); i < 0 || rows[i].Fixing != "fixing 1/3 · confirming b2b2b2b" {
		t.Errorf("the board's rows: %+v", rows)
	}
	r, err := statusGather(ctx, d, statusOptions{Ref: "11920"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	statusRender(&out, r)
	if want := "  fix:       cycle 1 of 3 · claude-fix · confirming the push of b2b2b2b (GitHub does not answer) · started by magnum fix "; !strings.Contains(out.String(), want) {
		t.Errorf("card lacks %q:\n%s", want, out.String())
	}

	c, _, _ := bareContext(t)
	c.Layout = d.Layout
	if running, err := c.activeRounds(ctx); err != nil || strings.Contains(running.String(), "fix of") {
		t.Errorf("in flight %q, %v; want no fix a drain waits for", running, err)
	}
}

// A fix loop that ended needing you because its fixer left findings says on
// the card what to do about each, one per line under the fix line with its
// thread's link, and the report last ("details: <path>"); `--json` gives the
// calls as fix.needs_you (thread, url, action). A loop still waiting for the
// re-review of its push names the same calls under its own fix line, read
// from the entries its row keeps, whose words (the fixer's) never reach the
// card or the JSON.
func TestTheStatusCardSaysWhatToDoPerThread(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, "talkable/talkable")
	if err != nil {
		t.Fatal(err)
	}
	prOf := func(n int) store.PR {
		pr, err := st.PRByRepoNumber(ctx, repo.ID, n)
		if err != nil {
			t.Fatal(err)
		}
		return pr
	}
	const report = "/state/reviews/talkable/talkable/11950/abcdef012345/claude-fix.md"
	human, magnums := "https://github.com/talkable/talkable/pull/11950#discussion_r4302616576", "https://github.com/talkable/talkable/pull/11950#discussion_r4302866759"
	calls := []attention.FixCall{
		attention.FixedCall("4302616576", human, "b2b2b2b", false),
		attention.DeclinedCall("4302866759", magnums, "P2", "src/integration.js:1706", "talkable/talkable#11950", true),
	}
	parked := prOf(11950)
	if err := st.TransitionPR(ctx, parked.ID, []string{store.PRNeedsAttention}, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("last_error", "fix: "+attention.FixCallsText(calls, "", report))
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVPRAttention(parked.ID), attention.KindFix); err != nil {
		t.Fatal(err)
	}
	r, err := statusGather(ctx, d, statusOptions{Ref: "11950"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	statusRender(&out, r)
	want := "  fix:       " + calls[0].Action + "\n             " + calls[1].Action + "\n             details: " + report + "\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("card lacks\n%s\n%s", want, out.String())
	}
	var doc struct {
		Detail struct {
			Fix struct {
				NeedsYou []attention.FixCall `json:"needs_you"`
			} `json:"fix"`
		} `json:"detail"`
	}
	var js bytes.Buffer
	if err := writeJSON(&js, r); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(js.Bytes(), &doc); err != nil || !slices.Equal(doc.Detail.Fix.NeedsYou, calls) {
		t.Errorf("fix.needs_you = %+v (%v), want %+v:\n%s", doc.Detail.Fix.NeedsYou, err, calls, js.String())
	}

	reviewing := prOf(11931)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "review-threads.json"), []byte(`[{"id":"PRRT_x","comment_id":4302866759}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	loopReport := filepath.Join(dir, "claude-fix.md")
	b, err := json.Marshal(engine.FixState{Cycle: 1, Cap: 3, Phase: engine.FixPhaseReviewing, By: "magnum fix", Report: loopReport,
		StartedAt: now.Add(-time.Hour), Role: "claude-fix",
		NeedsYou: []string{"4302616576 P2 src/integration.js:135: fixed in b2b2b2b. A human started this thread."}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKV(ctx, engine.KVPRFix(reviewing.ID), string(b)); err != nil {
		t.Fatal(err)
	}
	r, err = statusGather(ctx, d, statusOptions{Ref: "11931"})
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	statusRender(&out, r)
	call := attention.FixedCall("4302616576", "https://github.com/talkable/talkable/pull/11931#discussion_r4302616576", "b2b2b2b", false)
	if want := " · report " + loopReport + "\n             " + call.Action + "\n"; !strings.Contains(out.String(), want) {
		t.Errorf("card of the loop waiting for its re-review lacks\n%s\n%s", want, out.String())
	}
	js.Reset()
	if err := writeJSON(&js, r); err != nil {
		t.Fatal(err)
	}
	doc.Detail.Fix.NeedsYou = nil
	if err := json.Unmarshal(js.Bytes(), &doc); err != nil || !slices.Equal(doc.Detail.Fix.NeedsYou, []attention.FixCall{call}) ||
		!strings.Contains(js.String(), `"phase": "reviewing"`) {
		t.Errorf("JSON of the loop waiting for its re-review:\n%s", js.String())
	}
	if strings.Contains(out.String()+js.String(), "A human started") {
		t.Errorf("the fixer's words reach the card or the JSON:\n%s\n%s", out.String(), js.String())
	}
}
