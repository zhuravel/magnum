package engine

import (
	"os"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// strayFixReport is a fixer's report of run with a stray line under
// "## Pushed" (a remark that is no commit), the one defect of its format,
// which the settle names by its place: line 4, under ## Pushed.
func strayFixReport(run store.Run) string {
	return fixReport(run.ID, "nothing\nSpecs passed.", fixReplied, "none")
}

// strayPlace is where strayFixReport does not fit.
const strayPlace = "line 4, under ## Pushed"

// A fixer whose report does not fit the skill's format only in its form (a
// stray line) is no failure at once: the job tells the same fixer, within
// its run, where the report does not fit and to rewrite it, changing
// nothing else, waits for that turn, and settles the rewrite as any other
// report. One repair per run: a rewrite that still does not fit fails the
// job as before, naming the place, never the line. A fixer that cannot be
// told (its session gone) fails at once, as before.
func TestAFixReportThatDoesNotFitIsRewrittenOnceInTheFixersRun(t *testing.T) {
	storetest.Parallel(t)
	for _, tc := range []struct {
		name    string
		rewrite string // the report the retold turn writes: "" for the stray one again
		gone    bool
	}{
		{name: "the rewrite reads", rewrite: "nothing"},
		{name: "the rewrite does not fit either"},
		{name: "a fixer whose session is gone", gone: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, git := fixHarness(t)
			pr := fixablePR(h, "zhuravel", map[string]int{"P2": 1})
			fixer(h, git, "", strayFixReport)
			h.ag.mu.Lock()
			if tc.gone {
				h.ag.retellErr = agents.ErrNoSession
			}
			h.ag.onRetell = func(run store.Run, text string) {
				if !strings.Contains(text, strayPlace) || strings.Contains(text, "Specs passed.") {
					t.Errorf("the retold text %q, want the place and not the line", text)
				}
				report := strayFixReport(run)
				if tc.rewrite != "" {
					report = fixReport(run.ID, tc.rewrite, fixReplied, "none")
				}
				if err := os.WriteFile(deref(run.ReportPath), []byte(report), 0o600); err != nil {
					t.Error(err)
				}
				if err := h.st.TransitionRun(h.ctx, run.ID, []string{store.RunWorking}, store.RunEnded, func(u *store.RunUpdate) {
					u.Set("ended_at", h.clock.Now())
				}); err != nil {
					t.Error(err)
				}
			}
			h.ag.mu.Unlock()
			id := h.fix(FixPayload{})
			h.handle()
			h.wantDone(id)
			if n := h.ag.count("retell:claude-fix"); n != 1 {
				t.Fatalf("%d retells, want one", n)
			}
			_, repaired := h.fixEvent("fix.report_repair")
			failed, ok := h.fixEvent("fix.failed")
			switch {
			case tc.gone:
				if repaired || !ok || !strings.Contains(failed.Message, "does not fit the fix skill's format ("+strayPlace+")") {
					t.Errorf("repair asked %v, fix.failed %q, %v; want the run failed at once", repaired, failed.Message, ok)
				}
			case tc.rewrite != "":
				if !repaired || ok {
					t.Errorf("repair asked %v, fix.failed %q; want the rewrite settled", repaired, failed.Message)
				}
				if _, ok := h.fixEvent("fix.replied"); !ok {
					t.Error("no fix.replied: the cycle did not settle")
				}
			default:
				if !repaired || !ok || !strings.Contains(failed.Message, "does not fit the fix skill's format ("+strayPlace+")") ||
					strings.Contains(failed.Message, "Specs passed.") {
					t.Errorf("repair asked %v, fix.failed %q, %v; want the place named, not the line", repaired, failed.Message, ok)
				}
			}
			if r := h.fixRuns(pr.ID)[0]; tc.rewrite == "" && r.State != store.RunFailed {
				t.Errorf("fix run %s", r.State)
			}
		})
	}
}
