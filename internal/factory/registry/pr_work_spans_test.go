package registry_test

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
)

// Each move of a PR's fix work from one phase to another is a span, in the
// update's own transaction: the phase it entered, who it then waits on,
// the head, and when; PRWorkSpans reads them oldest first, each with when
// it ended (the next span of its kind: zero while it lasts). An update that
// keeps the phase, and a compare-and-set the row refuses, write none.
func TestEachPhaseChangeOfAPRsFixWorkIsASpan(t *testing.T) {
	t.Parallel()
	r, clk := openAt(t)
	ctx := t.Context()
	w, _ := r.EnsurePRWork(ctx, "example/app", 7)
	if err := r.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkIdle}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) {
		u.Set("cycle", 1)
		u.Set("head", "aaa111")
	}); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Minute)
	if err := r.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkQueued}, registry.PRWorkFixing, nil); err != nil {
		t.Fatal(err)
	}
	clk.Add(time.Minute)
	if err := r.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing}, registry.PRWorkFixing, func(u *registry.PRWorkUpdate) { u.Set("cap", 3) }); err != nil {
		t.Fatal(err)
	}
	if err := r.UpdatePRWork(ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Set("head", "bbb222") }); err != nil {
		t.Fatal(err)
	}
	if err := r.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkQueued}, registry.PRWorkHeld, nil); err == nil {
		t.Fatal("a refused compare-and-set moved the phase")
	}
	clk.Add(15 * time.Minute)
	if err := r.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkFixing}, registry.PRWorkHeld, nil); err != nil {
		t.Fatal(err)
	}
	spans, err := r.PRWorkSpans(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []registry.PRWorkSpan{
		{WorkID: w.ID, Kind: registry.SpanPhase, State: registry.PRWorkQueued, Who: "factory", Head: "aaa111", At: t0, Until: t0.Add(time.Minute)},
		{WorkID: w.ID, Kind: registry.SpanPhase, State: registry.PRWorkFixing, Who: "fixer", Head: "aaa111", At: t0.Add(time.Minute),
			Until: t0.Add(17 * time.Minute)},
		{WorkID: w.ID, Kind: registry.SpanPhase, State: registry.PRWorkHeld, Who: "you", Head: "bbb222", At: t0.Add(17 * time.Minute)},
	}
	if len(spans) != len(want) {
		t.Fatalf("spans %+v, want %d", spans, len(want))
	}
	for i, s := range spans {
		s.ID = 0
		if s != want[i] {
			t.Errorf("span %d = %+v, want %+v", i, s, want[i])
		}
	}
}

// The look's verdict is a span when it says something new: a verdict or a
// why it did not say last (who from the verdict), never the same words
// again however often the look writes them; its spans end at the look's
// next one, apart from the phases'.
func TestALookVerdictIsASpanWhenItsWordsChange(t *testing.T) {
	t.Parallel()
	r, clk := openAt(t)
	ctx := t.Context()
	w, _ := r.EnsurePRWork(ctx, "example/app", 7)
	note := func(verdict, why string) {
		t.Helper()
		if err := r.NotePRWorkLook(ctx, w.ID, fixwork.OpenVerdict{Verdict: verdict, Why: why, Head: "aaa111111111", At: clk.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.NotePRWorkLook(ctx, w.ID, fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "a verdict with no time"}); err == nil {
		t.Fatal("a verdict with no time was taken: its span would read as 2,000 years long")
	}
	note(fixwork.OpenNeedsYou, "the loop's call F1 needs you")
	clk.Add(time.Minute)
	note(fixwork.OpenNeedsYou, "the loop's call F1 needs you")
	if err := r.UpdatePRWork(ctx, w.ID, []string{registry.PRWorkIdle}, registry.PRWorkQueued, func(u *registry.PRWorkUpdate) { u.Set("cycle", 1) }); err != nil {
		t.Fatal(err)
	}
	clk.Add(32 * time.Minute)
	note(fixwork.OpenNeedsYou, "the loop's call F1 and a person's change request need you")
	clk.Add(time.Minute)
	note(fixwork.OpenFixing, "a fix loop starts")
	spans, err := r.PRWorkSpans(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	var looks []registry.PRWorkSpan
	for _, s := range spans {
		if s.Kind == registry.SpanLook {
			s.ID = 0
			looks = append(looks, s)
		}
	}
	want := []registry.PRWorkSpan{
		{WorkID: w.ID, Kind: registry.SpanLook, State: fixwork.OpenNeedsYou, Who: "you", Why: "the loop's call F1 needs you", Head: "aaa111111111",
			At: t0, Until: t0.Add(33 * time.Minute)},
		{WorkID: w.ID, Kind: registry.SpanLook, State: fixwork.OpenNeedsYou, Who: "you",
			Why: "the loop's call F1 and a person's change request need you", Head: "aaa111111111", At: t0.Add(33 * time.Minute),
			Until: t0.Add(34 * time.Minute)},
		{WorkID: w.ID, Kind: registry.SpanLook, State: fixwork.OpenFixing, Who: "fixer", Why: "a fix loop starts", Head: "aaa111111111",
			At: t0.Add(34 * time.Minute)},
	}
	if len(looks) != len(want) {
		t.Fatalf("the look's spans %+v, want %d", looks, len(want))
	}
	for i, s := range looks {
		if s != want[i] {
			t.Errorf("look span %d = %+v, want %+v", i, s, want[i])
		}
	}
}
