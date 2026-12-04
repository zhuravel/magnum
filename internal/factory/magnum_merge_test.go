package factory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// PRStates read the facts of a PR's merge from magnum's records as the
// look does (engine.ReadMergeFacts: GitHub's merge state, the approvals,
// the checks at the head, the branch rules, the merge-past read), and the
// heads the PR's branch moved to (its pr.head_changed events, oldest
// first) only while its merge waits on a new approval: they are the onset
// of that wait, read for no other PR.
func TestPRStatesReadTheMergeFactsAndTheHeadsOfANewApproval(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	head, older, second := strings.Repeat("ab", 20), strings.Repeat("b9", 20), strings.Repeat("c0", 20)
	approved := now.Add(-5 * time.Hour)
	pr := magnumPR(t, st, 7, head, func(g *store.GitHubPR) {
		g.BaseRef = new("master")
		g.CI = &store.CIStatus{SHA: head, Total: 1, Passed: 1, Complete: true, Merge: "BLOCKED",
			Checks: []store.CheckResult{{Name: "Completion", State: store.CheckPassed, At: now.Add(-time.Hour)}}}
		g.ReviewGate = &store.ReviewGate{Decision: "APPROVED", Complete: true,
			Opinions: []store.LatestReview{{Login: "rev-ann", State: "APPROVED", CommitSHA: older, SubmittedAt: &approved}}}
		g.LatestReviews = []store.LatestReview{{Login: "rev-ann", State: "APPROVED", CommitSHA: older, SubmittedAt: &approved}}
	})
	repo, err := st.RepoByID(ctx, pr.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	pushes := []waits.Push{{Head: older, At: now.Add(-6 * time.Hour)}, {Head: second, At: now.Add(-3 * time.Hour)}, {Head: head, At: now.Add(-2 * time.Hour)}}
	for _, p := range pushes {
		data, _ := json.Marshal(map[string]any{"head_sha": p.Head, "state": store.PRReviewed})
		subject := engine.PRSubject(repo, 7)
		if _, err := st.AppendEvent(ctx, store.Event{At: p.At, Level: "info", Subject: &subject, Kind: "pr.head_changed", Message: "new head", Data: data}); err != nil {
			t.Fatal(err)
		}
	}
	rules := engine.RepoRules{Branch: "master", ReadAt: now.Add(-30 * time.Minute), TriedAt: now.Add(-30 * time.Minute),
		Rules: github.BranchRules{Approvals: 1, LastPushApproval: true}}
	setKV(t, st, engine.KVRepoRules("example/shop"), rules)
	ref := PRRef{"example/shop", 7}
	views, err := NewMagnum(l, openWatchConfig()).PRStates(ctx, []PRRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	v := views[ref]
	m := v.Merge
	if m.MergeState != "BLOCKED" || m.Rules == nil || !m.Rules.LastPushApproval || !m.RulesReadAt.Equal(rules.ReadAt) ||
		len(m.Approvals) != 1 || m.Approvals[0].Commit != older || !m.CI.PassedAt.Equal(now.Add(-time.Hour)) {
		t.Errorf("the merge facts %+v, want BLOCKED, the rules, rev-ann's approval of the older commit and Completion's pass", m)
	}
	if got := v.judgeMerge(now); got.Class != waits.NewApproval || got.Login != "rev-ann" {
		t.Errorf("the judge says %+v, want a new approval of rev-ann", got)
	}
	if !slices.EqualFunc(v.Pushes, pushes, func(a, b waits.Push) bool { return a.Head == b.Head && a.At.Equal(b.At) }) {
		t.Errorf("the heads %+v, want the three pushes, oldest first", v.Pushes)
	}

	rules.Rules.LastPushApproval = false // the approval of an older commit stands: no new approval, no heads read
	setKV(t, st, engine.KVRepoRules("example/shop"), rules)
	views, err = NewMagnum(l, openWatchConfig()).PRStates(ctx, []PRRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	if v := views[ref]; v.Pushes != nil || v.judgeMerge(now).Class == waits.NewApproval {
		t.Errorf("no new approval: heads %+v, class %s", v.Pushes, v.judgeMerge(now).Class)
	}
}

// The card's line of a merge GitHub blocks (prview's CI.Blocked) says the
// merge judge's words where magnum's own facts (the required checks, the
// reviews, a draft) explain nothing (the review of df217837, P3-8): "you
// can merge past it" once magnum read it at the head, "magnum cannot read
// which rule" before, never "a rule magnum does not read" beside a row
// that says the merge is yours past the block.
func TestTheCardsBlockLineSaysTheMergeJudgesWords(t *testing.T) {
	l, st := magnumLayout(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	head := strings.Repeat("ab", 20)
	pr := magnumPR(t, st, 7, head, func(g *store.GitHubPR) {
		g.BaseRef = new("master")
		g.CI = &store.CIStatus{SHA: head, Total: 1, Passed: 1, Complete: true, Merge: "BLOCKED",
			Checks: []store.CheckResult{{Name: "Completion", State: store.CheckPassed, At: now.Add(-time.Hour)}}}
		g.ReviewGate = &store.ReviewGate{Decision: "APPROVED", Complete: true}
	})
	setKV(t, st, engine.KVRepoRules("example/shop"), engine.RepoRules{Branch: "master", ReadAt: now.Add(-30 * time.Minute),
		TriedAt: now.Add(-30 * time.Minute), Rules: github.BranchRules{Approvals: 1}})
	ref := PRRef{"example/shop", 7}
	for _, c := range []struct {
		past *engine.MergePast
		want string
	}{
		{nil, waits.BlockedWhy},
		{&engine.MergePast{Head: head, Can: true, At: now.Add(-10 * time.Minute), TriedAt: now.Add(-10 * time.Minute)}, waits.MergePastWhy},
	} {
		if c.past != nil {
			setKV(t, st, engine.KVPRMergePast(pr.ID), *c.past)
		}
		views, err := NewMagnum(l, openWatchConfig()).PRStates(ctx, []PRRef{ref})
		if err != nil {
			t.Fatal(err)
		}
		v := views[ref]
		if v.CI == nil || v.CI.Blocked != c.want {
			t.Errorf("merge past %+v: the card's block line %+v, want %q", c.past, v.CI, c.want)
		}
	}
}
