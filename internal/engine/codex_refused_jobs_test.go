package engine

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// The T6 review's P3-6: the engine's senders outside a round (the fix
// loop, the whiteboard) that meet Codex's refusal, at a Codex agent's start
// (the read of the PR's Codex sessions, codex_refused.go) or at its prompt
// (a text the agents manager typed nothing of), flag the PR as a refused
// round does: never by Codex again.

// fixerRefusal is the error a Codex fixer's or writer's prompt meets when
// its session holds a refusal (agents.RefusedError: nothing typed).
func fixerRefusal(role string) error {
	return fmt.Errorf("agents: submit r-1: %w", &agents.RefusedError{Session: 1, Role: role, End: nestedRefusal})
}

// wantFlaggedBy checks that PR #2 is flagged for the refusal of role's
// session, by by at head, naming the helper, with its event and one toast.
func wantFlaggedBy(t *testing.T, h *harness, role, by, head string) {
	t.Helper()
	wantPRFlaggedBy(t, h, 2, role, by, head)
}

// wantPRFlaggedBy is wantFlaggedBy for PR #n.
func wantPRFlaggedBy(t *testing.T, h *harness, n int, role, by, head string) {
	t.Helper()
	f, ok := h.flagOf(n)
	if !ok || f.Kind != config.KindCodex || f.Role != role || f.By != by || f.Head != head || !strings.Contains(f.Detail, nestedRefusal.Helper) {
		t.Fatalf("flag = %+v, %v; want %s's session's refusal at %s, naming its helper, set by %s", f, ok, role, head, by)
	}
	if !h.hasEvent(fmt.Sprintf("pr:talkable/talkable#%d", n), "pr.codex_flagged") {
		t.Error("no pr.codex_flagged event")
	}
	h.wantToasts(flagToast, 1)
}

// A fix whose fixer runs on Codex: its start that finds a refusal in the
// PR's judge's session, or its prompt into a session that holds one, ends
// the loop and flags the PR, by the fix loop, at the fixer's head.
func TestAFixThatMeetsACodexRefusalFlagsThePR(t *testing.T) {
	storetest.Parallel(t)
	for _, prompt := range []bool{false, true} {
		t.Run(map[bool]string{false: "its start", true: "its prompt"}[prompt], func(t *testing.T) {
			h, hgit := fixHarness(t, realSleep, codexFixRole, noFallback)
			fixablePR(h, "zhuravel", map[string]int{"P2": 1})
			role := store.RoleJudge
			if prompt {
				role = h.fixRole().Name
				h.ag.mu.Lock()
				h.ag.submitErr = fixerRefusal(role)
				h.ag.mu.Unlock()
			} else {
				h.refuseSession(2, store.RoleJudge, nestedRefusal)
			}
			fixer(h, hgit, "", func(run store.Run) string { return fixReport(run.ID, "nothing", fixReplied, "none") })
			h.fix(FixPayload{})
			h.handle()
			h.settle()
			wantFlaggedBy(t, h, role, "the fix loop", fixHead)
			if _, ok := h.fixStateOf(2); ok {
				t.Error("the fix loop outlived the refusal")
			}
		})
	}
}

// A whiteboard whose writer runs on Codex: its start that finds a refusal
// in the PR's judge's session, or its prompt into a session that holds
// one, ends the job and flags the PR, by the whiteboard, at the head.
func TestAWhiteboardThatMeetsACodexRefusalFlagsThePR(t *testing.T) {
	storetest.Parallel(t)
	for _, prompt := range []bool{false, true} {
		t.Run(map[bool]string{false: "its start", true: "its prompt"}[prompt], func(t *testing.T) {
			w := wbHarness(t, false, codexWhiteboard, noFallback)
			wbWriter(w.harness, wbDone(wbSession))
			w.wbReviewed()
			role := store.RoleJudge
			if prompt {
				role = "claude-whiteboard"
				w.ag.mu.Lock()
				w.ag.submitErr = fixerRefusal(role)
				w.ag.mu.Unlock()
			} else {
				w.refuseSession(2, store.RoleJudge, nestedRefusal)
			}
			id := w.wbRequest()
			w.wbAnswered(id)
			w.settle()
			wantFlaggedBy(t, w.harness, role, "the whiteboard", fixHead)
			if _, ok := w.wbRecord(); ok {
				t.Error("a whiteboard was recorded after the refusal")
			}
		})
	}
}

// A fixer whose session holds Codex's refusal is told nothing more: a
// compaction before cycle 2 (agents.Compact) or the ask to rewrite a report
// that does not fit (agents.Retell) that meets the refusal ends the loop
// and flags the PR, by the fix loop, with no fresh session started.
func TestAFixerWhoseSessionHoldsARefusalIsToldNothingMore(t *testing.T) {
	storetest.Parallel(t)
	t.Run("its compaction", func(t *testing.T) {
		// The fixer's kind keeps Claude's context pattern, which only Claude's
		// kind has by default: the fake's Compact meets the refusal whatever
		// the kind, and the call site maps the error.
		h, git := fixHarness(t, realSleep, noFallback)
		role := h.fixRole().Name
		fixerContext(h, 82, true, 31)
		h.ag.mu.Lock()
		h.ag.compactErr = fixerRefusal(role)
		h.ag.mu.Unlock()
		pr := loopToReReview(t, h, git, findings(map[string]int{"P2": 1}, "COMMENTED"), fixPushed2, fixPushed3)
		reqPoll(h, prSpec{n: 2, head: fixPushed, author: "zhuravel"}) // the re-review, then cycle 2's compaction
		h.settle()
		wantFlaggedBy(t, h, role, "the fix loop", fixPushed)
		if n := h.ag.count(fmt.Sprintf("start:%d:%s:", pr.ID, role)); n != 1 || h.ag.count("quit:") != 0 {
			t.Errorf("%d starts of %s and %d quits after the refusal, want the first start alone: %v", n, role, h.ag.count("quit:"), h.ag.all())
		}
		if _, ok := h.fixStateOf(2); ok {
			t.Error("the fix loop outlived the refusal")
		}
	})
	t.Run("its report's rewrite", func(t *testing.T) {
		h, git := fixHarness(t, realSleep, codexFixRole, noFallback)
		role := h.fixRole().Name
		fixablePR(h, "zhuravel", map[string]int{"P2": 1})
		fixer(h, git, "", strayFixReport)
		h.ag.mu.Lock()
		h.ag.retellErr = fixerRefusal(role)
		h.ag.mu.Unlock()
		h.fix(FixPayload{})
		h.handle()
		h.settle()
		wantFlaggedBy(t, h, role, "the fix loop", fixHead)
		if _, ok := h.fixStateOf(2); ok {
			t.Error("the fix loop outlived the refusal")
		}
	})
}

// A staging resolver whose agent runs on Codex: its start that finds a
// refusal in the PR's judge's session, or its nudge into its own session
// that holds one, fails the job and flags the PR, by the staging resolver,
// at the PR's head. The start's refusal prompts nothing.
func TestAStagingResolverThatMeetsACodexRefusalFlagsThePR(t *testing.T) {
	storetest.Parallel(t)
	for _, nudge := range []bool{false, true} {
		t.Run(map[bool]string{false: "its start", true: "its nudge"}[nudge], func(t *testing.T) {
			f := newResolveFixture(t, codexFixRole, noFallback)
			f.reviewed()
			role := store.RoleJudge
			if nudge {
				role = f.h.fixRole().Name
				f.agent.mu.Lock()
				f.agent.promptErr = func(n int) error {
					if n == 2 {
						return fixerRefusal(role)
					}
					return nil
				}
				f.agent.mu.Unlock()
			} else {
				f.h.refuseSession(2, store.RoleJudge, nestedRefusal)
			}
			res := f.await(f.start(1))
			if res.State != staging.ResolveFailed {
				t.Fatalf("Result = %+v, want failed", res)
			}
			wantFlaggedBy(t, f.h, role, "the staging resolver", f.head)
			if prompts, _, _, _ := f.agent.counts(); !nudge && prompts != 0 {
				t.Errorf("%d prompts after the start's refusal, want none", prompts)
			}
		})
	}
}

// The retro's classifier that meets Codex's refusal stops the retro and
// flags the PR it classified, by the retro, at its reviewed commit.
func TestARetroWhoseClassifierMeetsACodexRefusalFlagsThePR(t *testing.T) {
	fc := &fakeClassifier{answer: func(ClassifyJob) (ClassifyResult, error) {
		return ClassifyResult{}, fmt.Errorf("%w: %w", ErrClassifierDown, fixerRefusal("claude-retro"))
	}}
	h := newHarness(t, withClassifier(fc), noFallback)
	retroPR(h, 7, 24*time.Hour)
	seedRetroGitHub(h, 7)
	h.requestRetro(RetroPayload{})
	h.settle()
	wantPRFlaggedBy(t, h, 7, "claude-retro", "the retro", retroShaA)
	if sum := h.retroLast(); sum.Stopped == "" {
		t.Errorf("summary = %+v, want the retro stopped", sum)
	}
}

// The pane classifier's refusal is of the PR whose text its session was
// given last: a refusal the first text of PR 8's job meets is PR 7's.
func TestAPaneClassifiersRefusalIsOfThePRItsSessionSawLast(t *testing.T) {
	p := newPaneHarness(t)
	run := RetroRun{ID: "r", Dir: filepath.Join(p.layout.Learn(), "retro", "r")}
	seven, eight := p.job(run, 7), p.job(run, 8)
	p.ag.reply = func(int, string) bool { validAnswer(t, seven); return true }
	cl := p.classifier(run)
	if _, err := cl.Classify(p.ctx, seven); err != nil {
		t.Fatalf("Classify(7) = %v", err)
	}
	p.ag.submitErr = fixerRefusal("claude-retro")
	_, err := cl.Classify(p.ctx, eight)
	rr, ok := errors.AsType[*retroRefusal](err)
	if !errors.Is(err, ErrClassifierDown) || !ok || rr.job.PR.Number != 7 {
		t.Fatalf("Classify(8) = %v, want ErrClassifierDown naming PR 7's job", err)
	}
	_ = cl.Close(p.ctx)
}
