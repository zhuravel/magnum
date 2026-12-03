package factory

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// strayReport writes the fixer's report of run with a stray line under
// "## Pushed" (a remark that is no commit), the one defect of its format,
// and returns the place the settle names: line 4, under ## Pushed.
func (r *settleRig) strayReport(run string) string {
	r.t.Helper()
	text := agents.ReportMarker(run) + "\n## Pushed\nnothing\nSpecs passed.\n## Replied\n2 threads (2 fixed, 0 already fixed, 0 not a bug, 0 won't fix)\n" +
		"## Needs you\nnone\n"
	path := r.report(run, nil) // its folder
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return "line 4, under ## Pushed"
}

// A fixer whose report does not fit the skill's format only in its form (a
// stray line) is no failure at once: the settle tells the same fixer, within
// its run, where the report does not fit and to rewrite it, changing
// nothing else; once that turn ends the report reads, and the cycle
// settles as any other. One repair per turn: a rewrite that still does not
// fit fails the run as before, naming the place, never the line. A fixer
// that cannot be told (its session gone) fails at once, as before.
func TestAFixReportThatDoesNotFitIsRewrittenOnceInTheFixersRun(t *testing.T) {
	t.Run("the rewrite reads", func(t *testing.T) {
		r := newSettleRig(t)
		_, run := r.fixerAtWork(r.fixes, shopPR)
		where := r.strayReport(run)
		r.rt.mu.Lock()
		r.rt.fixer.onRetell = func(id string) {
			r.report(id, nil)
			r.rt.endFixer(id, store.RunEnded, "", false)
		}
		r.rt.mu.Unlock()
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		r.fixTick()
		r.rt.mu.Lock()
		retells := append([]string(nil), r.rt.fixer.retells...)
		r.rt.mu.Unlock()
		if len(retells) != 1 || !strings.Contains(retells[0], where) || !strings.Contains(retells[0], "Rewrite that report") ||
			strings.Contains(retells[0], "Specs passed.") {
			t.Fatalf("retells %q, want one that names %q and not the line", retells, where)
		}
		if evs := r.events(0, "fix.report_repair"); len(evs) != 1 || !strings.Contains(evs[0].Text, where) {
			t.Fatalf("fix.report_repair %+v", evs)
		}
		if evs := r.events(0, "fix.failed"); len(evs) != 0 {
			t.Fatalf("fix.failed %+v, want the rewrite settled", evs)
		}
		if evs := r.events(0, "fix.replied"); len(evs) != 1 {
			t.Fatalf("fix.replied %+v, want the cycle settled", evs)
		}
	})
	t.Run("the rewrite does not fit either", func(t *testing.T) {
		r := newSettleRig(t)
		_, run := r.fixerAtWork(r.fixes, shopPR)
		where := r.strayReport(run)
		r.rt.mu.Lock()
		r.rt.fixer.onRetell = func(id string) {
			r.strayReport(id)
			r.rt.endFixer(id, store.RunEnded, "", false)
		}
		r.rt.mu.Unlock()
		r.rt.endFixer(run, store.RunEnded, "", false)
		for range 3 {
			r.fixTick()
		}
		r.rt.mu.Lock()
		n := len(r.rt.fixer.retells)
		r.rt.mu.Unlock()
		if n != 1 {
			t.Fatalf("%d retells, want one repair per turn", n)
		}
		evs := r.events(0, "fix.failed")
		if len(evs) != 1 || !strings.Contains(evs[0].Text, "does not fit the fix skill's format ("+where+")") ||
			strings.Contains(evs[0].Text, "Specs passed.") {
			t.Fatalf("fix.failed %+v, want the place named, not the line", evs)
		}
	})
	t.Run("a fixer whose session is gone", func(t *testing.T) {
		r := newSettleRig(t)
		_, run := r.fixerAtWork(r.fixes, shopPR)
		r.strayReport(run)
		r.rt.mu.Lock()
		r.rt.fixer.retellErr = agents.ErrNoSession
		r.rt.mu.Unlock()
		r.rt.endFixer(run, store.RunEnded, "", false)
		r.fixTick()
		if evs := r.events(0, "fix.report_repair"); len(evs) != 0 {
			t.Fatalf("fix.report_repair %+v, want none", evs)
		}
		if evs := r.events(0, "fix.failed"); len(evs) != 1 || !strings.Contains(evs[0].Text, "does not fit the fix skill's format") {
			t.Fatalf("fix.failed %+v, want the run failed at once", evs)
		}
	})
}

// A pause that comes during the rewrite of a report keeps the rewrite's
// grace, as a time-up line's: once the pause is over the turn goes on in
// its session, and its grace runs pipeline.TimeUpGrace from the resume,
// never from the repair before the pause: no fix.failed within it, and the
// turn fails only once the grace after the resume ran out.
func TestAPauseDuringAReportsRewriteKeepsItsGrace(t *testing.T) {
	r := newSettleRig(t)
	_, run := r.fixerAtWork(r.fixes, shopPR)
	r.strayReport(run)
	r.rt.endFixer(run, store.RunEnded, "", false)
	r.fixTick()
	if evs := r.events(0, "fix.report_repair"); len(evs) != 1 {
		t.Fatalf("fix.report_repair %+v, want the rewrite asked", evs)
	}
	r.clock.Add(time.Minute)
	r.rt.setPaused("claude", &runtime.WaitError{Who: "usage", What: "claude limit until 16:00"})
	r.rt.endFixer(run, store.RunAbandoned, runtime.PausedPrefix+"usage: claude limit until 16:00", false)
	r.tick()
	for range 8 {
		r.clock.Add(15 * time.Minute)
		r.tick()
	}
	r.rt.setPaused("claude", nil)
	r.tick()
	resumed := r.clock.Now()
	r.clock.Set(resumed.Add(pipeline.TimeUpGrace - time.Second))
	r.tick()
	if evs := r.events(0, "fix.failed"); len(evs) != 0 {
		t.Fatalf("the turn failed within the rewrite's grace after the resume: %+v", evs)
	}
	r.clock.Set(resumed.Add(pipeline.TimeUpGrace))
	r.tick()
	if evs := r.eventsWith("fix.failed", "asked to rewrite its report"); len(evs) != 1 {
		t.Fatalf("fix.failed %+v, want the turn failed once the grace after the resume ran out", r.events(0, "fix.failed"))
	}
}
