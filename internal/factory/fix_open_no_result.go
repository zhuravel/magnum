package factory

import (
	"context"
	"fmt"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/incidents"
	"github.com/zhuravel/magnum/internal/textx"
)

// lookNoResult asks magnum's forced re-review of the step's head, whose
// review of magnum's was posted but stored no result (the verdict's
// ReReview, fixwork's noResultWait), and records the ask in the ledger
// (Ledger.NoResult: once per head), with a fix.open_no_result event. An
// ask that cannot be written is tried again by the next look.
func (e *Engine) lookNoResult(ctx context.Context, s *lookStep) {
	w, pr := s.c.in.w, s.f.PR
	id, err := e.askMagnum(ctx, engine.ReqReview, engine.ReviewPayload{PRTarget: engine.PRTarget{Repo: w.Repo, Number: w.Number},
		Asker: incidents.ByFactory})
	if err != nil {
		e.fixNote(ctx, w, "no result rereview", "magnum's re-review of "+textx.ShortSHA(pr.HeadSHA)+", whose posted review carries no result, "+
			"cannot be asked yet ("+err.Error()+"): the next look tries again")
		return
	}
	s.l.NoResult = fixwork.NoResultAsk{Head: pr.HeadSHA, Run: s.f.NoResult, At: s.f.Now.UTC()}
	e.event(ctx, w.TaskID, "fix.open_no_result", registry.PhaseInfo, fmt.Sprintf("%s: magnum's review of %s (run %s) carries no result: "+
		"asked magnum's re-review of the head (magnum request %d)", workKey(w), textx.ShortSHA(pr.HeadSHA), s.f.NoResult, id))
}
