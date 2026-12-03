package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// The board's read of magnum's own deploy that waits rather than runs, and
// of a deploy before the merge it cannot ask yet, on your approved PRs of
// example/repo (watched: the board reads the deploy records of a watched
// repository alone), each changing a migration: a retry after a failed
// try is deploying, and retrying (its verdict says "retrying", the env's
// line when and which try), unless a deploy of the head runs or magnum's
// plan is on its way on another env; a wait for the default branch's CI
// is deploying. A record of an older head asks no deploy before the merge
// (it may hold the head), and the card's line says why: magnum cannot
// read the stagings yet, the head having moved since the last read.
func TestTheBoardSaysWhatMagnumsOwnDeployWaitsForAndWhatItCannotRead(t *testing.T) {
	h := newActHarness(t)
	h.d.Cfg.Watches = append(h.d.Cfg.Watches, config.Watch{Owner: "example", Include: []string{"repo"}, Identity: "zhuravel"})
	h.d.Cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/repo", Staging: []config.FactoryStaging{
		{Name: "staging-a", Branch: "staging-a"}, {Name: "staging-b", Branch: "staging-b"}}}}
	const migration = "db/migrate/20261120090000_add_owner_to_widgets.rb"
	retry := waits.RetryWords(1, 4, "14:20", "its plan failed: exit 1")
	now := time.Now()
	if err := h.st.SetKV(h.ctx, store.KVDaemonLastTick, store.FormatTime(now)); err != nil {
		t.Fatal(err)
	}
	marks := map[int][2]string{5: {engine.StagingAutoRetry, ""}, 6: {engine.StagingAutoMasterCI, ""}, 7: {"", ""},
		8: {engine.StagingAutoRetry, engine.StagingAutoDeploys}, 9: {engine.StagingAutoRetry, ""}}
	for n, m := range marks {
		pr := h.seedPR("example/repo", n, store.PRReviewed)
		h.setFiles(pr, "zhuravel", &store.ReviewGate{Decision: "APPROVED"}, false, "app/models/widget.rb", migration)
		h.setOpenVerdict(pr, engine.OpenVerdict{Verdict: engine.OpenIdle, Why: "nothing open at abc1234 · approved, merge is yours", Head: pr.HeadSHA, At: now})
		head := pr.HeadSHA
		if n == 7 {
			head = "0ld0000def5678" // the record is of an older head
		}
		why := map[string]string{engine.StagingAutoRetry: retry, engine.StagingAutoMasterCI: "ci.yml runs on master at e4e4e4e"}[m[0]]
		h.setStagingRecord(pr.ID, engine.StagingRecord{Head: head, Envs: []engine.StagingEnv{
			{Env: "staging-a", State: "none", Auto: m[0], AutoWhy: why}, {Env: "staging-b", State: "none", Auto: m[1]}}})
		if n == 9 { // a deploy of the head runs on staging-b
			h.setDeployRecord(engine.StagingDeployRecord{Effect: "staging-b-9-20261120t100000-abcd", Repo: "example/repo", Number: 9, Head: pr.HeadSHA,
				Env: "staging-b", Step: "merge", Phase: "begin", State: "running", Seq: 3, At: now.Add(-time.Minute).UTC().Truncate(time.Second)})
		}
	}
	out, err := prsOptions{}.source(prsSource(h.st, h.d.Cfg, store.BoardFilter{}, []string{"zhuravel"}, h.d.Layout))(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[int]tui.PRBoardRow{}
	for _, r := range out {
		rows[r.Number] = r
	}
	for n, want := range map[int]struct{ deploying, retrying bool }{5: {true, true}, 6: {true, false}, 7: {false, false}, 8: {true, false}, 9: {true, false}} {
		r := rows[n]
		if r.Deploying != want.deploying || r.Retrying != want.retrying || r.DeployFirst != "" || r.DeployNeedsYou() {
			t.Errorf("#%d: deploying %v, retrying %v, deploy first %q, needs you %v; want deploying %v, retrying %v, no deploy first",
				n, r.Deploying, r.Retrying, r.DeployFirst, r.DeployNeedsYou(), want.deploying, want.retrying)
		}
		unread := ""
		if n == 7 {
			unread = "it changes " + migration + "; magnum cannot read the stagings yet (the head moved since the last read), " +
				"so it cannot tell whether the migration ran on one"
		}
		if r.StagingUnread != unread {
			t.Errorf("#%d: the card's line %q, want %q", n, r.StagingUnread, unread)
		}
		if js := prsJSONOf(r); js.Retrying != want.retrying || js.StagingUnread != unread {
			t.Errorf("#%d --json: retrying %v, staging_unread %q", n, js.Retrying, js.StagingUnread)
		}
	}
	if got, want := tui.StagingAutoWords(rows[5].Stagings[0]), retry; got != want {
		t.Errorf("#5's env says %q, want %q", got, want)
	}
}

// The board's envs keep when each was last read well (the record's
// ReadAt), and `magnum staging` draws a stale read's age from it at its
// own clock, as the cards do; a record of an older build without the time
// keeps the tick's words.
func TestAStaleReadsAgeIsDrawnFromTheReadTime(t *testing.T) {
	now := time.Now()
	at := now.Add(-40 * time.Minute)
	infos := stagingInfosOf([]engine.StagingEnv{{Env: "staging-a", State: "unknown", Why: waits.StaleWords(10 * time.Minute), ReadAt: at},
		{Env: "staging-b", State: "unknown", Why: waits.StaleWords(10 * time.Minute)}})
	if !infos[0].ReadAt.Equal(at) || !infos[1].ReadAt.IsZero() {
		t.Fatalf("the read times %v, %v; want %v and none", infos[0].ReadAt, infos[1].ReadAt, at)
	}
	if js := prsJSONStagingOf(infos[0]); !js.ReadAt.Equal(at) {
		t.Errorf("--json's read_at %v, want %v", js.ReadAt, at)
	}
	h := newActHarness(t)
	var b strings.Builder
	stagingPrint(&b, h.d, stagingPR{full: "example/repo", number: 5, head: strings.Repeat("ab", 20), stagings: infos}, now)
	if out := b.String(); !strings.Contains(out, waits.StaleWords(40*time.Minute)) || strings.Count(out, waits.StaleWords(10*time.Minute)) != 1 {
		t.Errorf("magnum staging prints:\n%s\nwant the age from the read time, and the old record's words", out)
	}
}
