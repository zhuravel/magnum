package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// The live shape on the board: your own approved PR #5 added two
// migrations, every env took its older commit A (outdated, one commit
// behind), and the push after A changed only a controller and its spec, so
// the review daemon's record says each env ran the head's migrations there
// (Ran 2). The rule is satisfied: no deploy-before-merge line, the PR does
// not need you for it (its verdict's own word, "none", and no
// deploy-first in the printed state), and each env's words on the card say
// what it holds and that both migrations ran there, in place of the bare
// commit and count. A record whose Ran is 0 (the head edited, added or
// removed a migration, or the comparison could not be read) keeps today's
// line and needs you. Before, the line came back after every push.
func TestTheBoardAsksNoDeployOfAPRWhoseMigrationsRanAtAnOlderCommit(t *testing.T) {
	h := newActHarness(t)
	h.d.Cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/repo", Staging: []config.FactoryStaging{
		{Name: "void", Branch: "staging-void"}, {Name: "bart", Branch: "staging-bart"}, {Name: "bastion", Branch: "staging-bastion"}}}}
	const first, second = "db/migrate/20261120090000_add_owner_to_widgets.rb", "db/migrate/20261120090001_add_widgets_index.rb"
	const held = "5e6f7a8a0c0ffee0000000000000000000000000"
	ran := h.seedPR("example/repo", 5, store.PRReviewed)
	edited := h.seedPR("example/repo", 6, store.PRReviewed)
	approved := &store.ReviewGate{Decision: "APPROVED"}
	now := time.Now()
	if err := h.st.SetKV(h.ctx, store.KVDaemonLastTick, store.FormatTime(now)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pr store.PR
		n  int
	}{{ran, 2}, {edited, 0}} {
		pr, n := c.pr, c.n
		h.setFiles(pr, "zhuravel", approved, false, "app/controllers/widgets_controller.rb", first, second)
		var envs []engine.StagingEnv
		for _, env := range []string{"void", "bart", "bastion"} {
			envs = append(envs, engine.StagingEnv{Env: env, State: "outdated", InTip: held, Behind: 1, Ran: n})
		}
		h.setStagingRecord(pr.ID, engine.StagingRecord{Head: pr.HeadSHA, Envs: envs})
		h.setOpenVerdict(pr, engine.OpenVerdict{Verdict: engine.OpenIdle, Why: "nothing open at abc1234 · approved, merge is yours", Head: pr.HeadSHA, At: now})
	}
	out, err := prsOptions{}.source(prsSource(h.st, h.d.Cfg, store.BoardFilter{}, []string{"zhuravel"}, h.d.Layout))(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows := map[int]tui.PRBoardRow{}
	for _, r := range out {
		rows[r.Number] = r
	}
	r := rows[5]
	if r.DeployFirst != "" || r.DeployNeedsYou() || r.Open == nil || !r.Open.Merge {
		t.Errorf("#5, its migrations ran on every env: deploy first %q, needs you %v, verdict %+v; want no line, the merge yours",
			r.DeployFirst, r.DeployNeedsYou(), r.Open)
	}
	if s := prsStateCell(r, now); strings.Contains(s, "deploy-first") {
		t.Errorf("#5's printed state %q says deploy-first", s)
	}
	const words = "holds 5e6f7a8, one commit behind; both migrations ran here"
	for _, s := range r.Stagings {
		if s.Ran != words {
			t.Errorf("#5 on %s: ran %q, want %q", s.Env, s.Ran, words)
		}
		if got := tui.StagingSummary(s, now); !strings.HasPrefix(got, "an older head · "+words) {
			t.Errorf("#5 on %s reads %q, want staging's words after its state", s.Env, got)
		}
	}
	if js := prsJSONOf(r); len(js.Stagings) != 3 || js.Stagings[0].Ran != words || js.DeployBeforeMerge != "" {
		t.Errorf("#5's tui --json: stagings %+v, deploy_before_merge %q; want each env's ran words and no line", js.Stagings, js.DeployBeforeMerge)
	}
	e := rows[6]
	if want := "deploy to a staging before the merge (it changes " + first + " and 1 more migration)"; e.DeployFirst != want || !e.DeployNeedsYou() {
		t.Errorf("#6, its migrations changed since: deploy first %q, needs you %v; want %q and needs you", e.DeployFirst, e.DeployNeedsYou(), want)
	}
	for _, s := range e.Stagings {
		if s.Ran != "" {
			t.Errorf("#6 on %s: ran %q, want none", s.Env, s.Ran)
		}
	}
}
