package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
)

// The ends RunALocalCheck's judge gives the local check: a review with a
// finding, a clean review that approves, and nothing posted.
const (
	LocalCheckFindings = "findings"
	LocalCheckClean    = "clean"
	LocalCheckNothing  = "nothing"
)

// LocalCheckEnd is what RunALocalCheck leaves for the factory's read of the
// local check's end (local_check_factory_test.go, in package engine_test,
// which may import the factory): a layout whose registry (DB) is a copy of
// magnum's after the round, the factory's fix the round re-reviewed, its
// request and when the factory asked it.
type LocalCheckEnd struct {
	Layout  paths.Layout
	Fix     fixwork.FixRef
	Request int64
	Since   time.Time
}

// RunALocalCheck runs the factory's re-review of its push b2 of the
// operator's PR #2 (talkable/talkable), whose local round found b2 clean
// with this daemon's judge prompt and skill, inside [daemon] quiet_hours
// quiet ("" = none), its judge ending with end. It fails t unless the round
// is the local check: the judge alone in a re-review, given the local
// round's verdict and reviewers' reports, with no rerun and no restart on a
// push, labelled as one in its start, and named, marked so, in the
// fix.factory_round that ends the factory's re-review.
func RunALocalCheck(t *testing.T, end, quiet string) LocalCheckEnd {
	t.Helper()
	r := newLocalRig(t, func(h *harness) { h.rd.judgeLogin = "talkable[bot]" })
	localEnds(r, end)
	r.pushed("b2")
	r.cfg.Daemon.QuietHours = quiet // from the factory's push on: the first review ran outside them
	c := r.cycle("b2", "b2", registry.ExitClean, skillSum(localSkill), true)
	since := r.clock.Now()
	req, in := r.ask(localFix("b2"), r.localRound(c))
	r.wantJudgeAlone(in, c)
	ev, data := r.localStart()
	if !strings.HasPrefix(ev.Message, localCheckWords) || data["local_check"] != true || data["local_round"] != float64(c.ID) {
		t.Errorf("round start %q %s: want the local check of cycle %d", ev.Message, ev.Data, c.ID)
	}
	fe, ok := r.fixEvent("fix.factory_round")
	if !ok {
		t.Fatal("no fix.factory_round for the local check")
	}
	var got struct {
		FixRef     fixwork.FixRef     `json:"fix_ref"`
		LocalRound fixwork.LocalRound `json:"local_round"`
		LocalCheck bool               `json:"local_check"`
	}
	if err := json.Unmarshal(fe.Data, &got); err != nil || got.FixRef != localFix("b2") || got.LocalRound.Cycle != c.ID || !got.LocalCheck {
		t.Errorf("fix.factory_round %s (%v): want the local check of the fix", fe.Data, err)
	}
	if n := r.unreadLines(); n != 0 {
		t.Errorf("%d unread lines for a round that reads", n)
	}
	l := paths.Layout{Home: t.TempDir()}
	if err := l.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.DB().ExecContext(r.ctx, "VACUUM INTO ?", l.DB()); err != nil {
		t.Fatal(err)
	}
	return LocalCheckEnd{Layout: l, Fix: localFix("b2"), Request: req.ID, Since: since}
}

// RunALocalCheckWithTheFactorysHashes runs the factory's re-review of its
// push b2 of the operator's PR #2, whose local round found b2 clean, with
// this daemon's judge skill skill and the hashes the factory computes for
// that round (hashes, given this daemon's config: its judge prompt's, as
// the request carries it, and its judge skill's, as the round's review
// cycle records it): B1 of T5a's brief. It reports whether the round ran as
// the local check, and else why not.
func RunALocalCheckWithTheFactorysHashes(t *testing.T, skill []byte, hashes func(cfg *config.Config) (prompt, skill string)) (bool, string) {
	t.Helper()
	r := newLocalRig(t)
	r.writeSkill(string(skill))
	r.pushed("b2")
	prompt, sum := hashes(r.cfg)
	c := r.cycle("b2", "b2", registry.ExitClean, sum, true)
	_, in := r.ask(localFix("b2"), &fixwork.LocalRound{Cycle: c.ID, SHA: "b2", PromptHash: prompt})
	if in.FactoryRound == nil {
		return false, "the round read no local round"
	}
	return in.FactoryRound.Check, in.FactoryRound.Why
}

// localEnds makes r's re-reviews end as end says: a posted review with a
// P2 or a clean one, the judge's run recorded with its result as the
// pipeline leaves it, or nothing posted (needs attention).
func localEnds(r *localRig, end string) {
	r.rd.mu.Lock()
	defer r.rd.mu.Unlock()
	h := r.harness
	r.rd.script = func(in pipeline.RoundInput) (pipeline.RoundResult, error) {
		if in.FactoryRound == nil && end != "" { // the first review
			return h.rd.posted(h.ctx, in, 0)
		}
		event, findings, verdict := "COMMENTED", map[string]int{"P2": 1}, store.VerdictNonBlocking
		switch end {
		case LocalCheckNothing:
			return pipeline.RoundResult{Outcome: pipeline.OutcomeNeedsAttention, TargetSHA: in.TargetSHA, Error: "the judge posted nothing"}, nil
		case LocalCheckClean:
			event, findings, verdict = "APPROVED", map[string]int{}, store.VerdictClean
		}
		res, err := h.rd.posted(h.ctx, in, 1)
		if err != nil {
			return res, err
		}
		res.Event, res.Findings, res.TargetSHA = event, findings, in.TargetSHA
		res.ReviewURL = fmt.Sprintf("https://github.com/talkable/talkable/pull/2#pullrequestreview-%d", res.ReviewID)
		result, err := json.Marshal(map[string]any{"event": event, "verdict": verdict, "findings": findings})
		if err == nil {
			err = h.st.UpdateRun(h.ctx, res.JudgeRunID, func(u *store.RunUpdate) {
				u.Set("outcome", pipeline.OutcomePosted)
				u.Set("review_event", event)
				u.Set("review_url", res.ReviewURL)
				u.Set("result_json", string(result))
			})
		}
		if err != nil {
			return failRound(h.t, err)
		}
		return res, nil
	}
}
