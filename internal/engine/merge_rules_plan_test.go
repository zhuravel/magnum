package engine

import (
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// rulesGH is a GitHub client whose every call gh fails with status and the
// REST error message, as it fails the rules endpoint of a branch; calls
// counts them.
func rulesGH(status, message string, calls *atomic.Int32) *github.Client {
	return &github.Client{Run: &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"gh", "api"}, Fn: func(c execx.Cmd) (execx.Result, error) {
		calls.Add(1)
		stderr := "gh: " + message + " (HTTP " + status + ")\n"
		body := `{"message":"` + message + `","documentation_url":"https://docs.github.com/rest","status":"` + status + `"}`
		return execx.Result{Stdout: []byte(body), Stderr: []byte(stderr), Code: 1}, &execx.ExitError{Cmd: c, Code: 1, Stderr: stderr}
	}}}}}
}

// The rules of a private repository on a plan without rulesets answer 403
// "Upgrade to GitHub Pro or make this repository public to enable this
// feature.", which the poll took for a failed read and tried again every 5
// minutes (two repositories: 1,624 warnings and about 20 REST calls an hour).
// It is an answer: the record says the rules were read and hold nothing,
// nothing is logged, and the next read comes mergeRulesEvery later. A 403 for
// a missing permission stays a failed read, tried again mergeRetryEvery later.
func TestNoRulesetsIsNotReadAgainEveryFiveMinutes(t *testing.T) {
	var logs syncBuffer
	h := newHarness(t, func(h *harness) {
		h.d.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	repo := store.Repo{Owner: "example", Name: "app"}
	t0 := h.clock.Now()

	var calls atomic.Int32
	gh := rulesGH("403", "Upgrade to GitHub Pro or make this repository public to enable this feature.", &calls)
	r, ok := h.e.keepRepoRules(h.ctx, h.ctx, gh, repo, "main", t0)
	if !ok || r.Err != "" || !r.ReadAt.Equal(t0) || !r.TriedAt.Equal(t0) || r.Rules != (github.BranchRules{}) {
		t.Fatalf("record = %+v %v, want the rules read at %s, with no rule and no error", r, ok, t0)
	}
	for _, after := range []time.Duration{mergeRetryEvery, 2 * mergeRetryEvery, mergeRulesEvery - time.Second} {
		if r, ok := h.e.keepRepoRules(h.ctx, h.ctx, gh, repo, "main", t0.Add(after)); !ok || !r.ReadAt.Equal(t0) {
			t.Fatalf("%s later: record = %+v %v, want the read of %s", after, r, ok, t0)
		}
		if n := calls.Load(); n != 1 {
			t.Fatalf("%s later: %d reads, want the first one alone until %s passed", after, n, mergeRulesEvery)
		}
	}
	if r, ok := h.e.keepRepoRules(h.ctx, h.ctx, gh, repo, "main", t0.Add(mergeRulesEvery)); !ok || !r.ReadAt.Equal(t0.Add(mergeRulesEvery)) || calls.Load() != 2 {
		t.Fatalf("%s later: record = %+v %v after %d reads, want a second read", mergeRulesEvery, r, ok, calls.Load())
	}
	if strings.Contains(logs.String(), "the branch rules cannot be read") {
		t.Fatalf("a plan without rulesets was logged as a failed read:\n%s", logs.String())
	}

	// A token without the permission: GitHub did not say which rules apply.
	var denied atomic.Int32
	other := store.Repo{Owner: "example", Name: "widget"}
	gh = rulesGH("403", "Resource not accessible by personal access token", &denied)
	if r, ok := h.e.keepRepoRules(h.ctx, h.ctx, gh, other, "main", t0); ok || r.Err == "" || !r.ReadAt.IsZero() {
		t.Fatalf("a missing permission: record = %+v %v, want a failed read", r, ok)
	}
	h.e.keepRepoRules(h.ctx, h.ctx, gh, other, "main", t0.Add(mergeRetryEvery-time.Second))
	h.e.keepRepoRules(h.ctx, h.ctx, gh, other, "main", t0.Add(mergeRetryEvery))
	if n := denied.Load(); n != 2 {
		t.Fatalf("a missing permission: %d reads, want one more %s after the failure", n, mergeRetryEvery)
	}
	if n := strings.Count(logs.String(), "the branch rules cannot be read"); n != 1 {
		t.Fatalf("a missing permission was logged %d times, want once:\n%s", n, logs.String())
	}
}
