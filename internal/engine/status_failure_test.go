package engine

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// A checkout that failed for good may be the PR's own fault. Its status
// comment says what failed and whose it is, and never that the PR is not at
// fault when it is, or may be.
func TestTheStatusCommentSaysWhoseAFailedCheckoutIs(t *testing.T) {
	storetest.Parallel(t)
	const again = " The operator was told. A new push starts a new review."
	const unclear = " of `c1`, so it did not review it. Magnum cannot tell whether this PR or its own server is the cause." + again
	const change = "Magnum could not build the front-end code of `c1`, in two separate checkouts. One of them works with the base branch, so a change in this PR is the likely cause."
	inCheckout := func(err func(sl store.Slot) error) func(string, store.Slot) error {
		return func(step string, sl store.Slot) error {
			if step != "checkout" {
				return nil
			}
			return err(sl)
		}
	}
	for _, tc := range []struct {
		name   string
		public bool
		err    func(step string, sl store.Slot) error
		want   string
	}{
		{"the PR's change breaks the build", false, inCheckout(webpackFails), change + " The error:\n\n```\n" + buildFails + "\n```\n\nPush a fix, and a new review starts."},
		{"in a public repository", true, inCheckout(webpackFails), change + " Push a fix, and a new review starts."},
		{"the build fails without the PR too", false, func(_ string, sl store.Slot) error { return webpackFails(sl) }, "Magnum could not build the front-end code" + unclear},
		{"a full disk, which the build may have filled", false, inCheckout(func(sl store.Slot) error {
			return webpackPrints(sl, "Error: ENOSPC: no space left on device, write")
		}), "Magnum could not build the front-end code" + unclear},
		{"a hook that fetches first", false, inCheckout(func(sl store.Slot) error {
			return fmt.Errorf("slots: %s: git fetch --tags && ./build: %w", sl.Name, &execx.ExitError{Code: 1, Stderr: "build: bad syntax"})
		}), "Magnum could not set up the code" + unclear},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pooled(t, 3, statusOn, func(h *harness) { h.gh.private = map[string]bool{"talkable/talkable": !tc.public} })
			h.sl.mu.Lock()
			h.sl.setup = func(step string, sl store.Slot) (string, error) { return stepDeps, tc.err(step, sl) }
			h.sl.mu.Unlock()
			h.linedUp(2)
			h.goesOn(6)
			h.wantState(2, store.PRNeedsAttention)
			h.advance(2 * time.Minute)
			h.tick()
			if got := h.statusComment(2).body; !strings.HasSuffix(got, " UTC)\n"+tc.want) {
				t.Errorf("the comment:\n%s\nwant it to end:\n%s", got, tc.want)
			}
		})
	}
}

// Where magnum reviews only when you ask, a push starts no review, and the
// comment does not promise one. A PR closed and reopened at the same commit
// keeps its diagnosis.
func TestTheStatusCommentOfAFailedCheckoutKeepsItsWord(t *testing.T) {
	storetest.Parallel(t)
	parked := func(t *testing.T, in func(step string, sl store.Slot) bool) *harness {
		t.Helper()
		h := pooled(t, 3, statusOn, func(h *harness) { h.gh.private = map[string]bool{"talkable/talkable": true} })
		buildBreaks(h, in)
		h.linedUp(2)
		h.goesOn(6)
		h.wantState(2, store.PRNeedsAttention)
		return h
	}
	inCheckout := func(step string, _ store.Slot) bool { return step == "checkout" }
	everywhere := func(string, store.Slot) bool { return true }
	ends := func(t *testing.T, h *harness, want string) {
		t.Helper()
		h.advance(2 * time.Minute)
		h.tick()
		if got := h.statusComment(2).body; !strings.HasSuffix(got, want) {
			t.Errorf("the comment:\n%s\nwant it to end:\n%s", got, want)
		}
	}
	t.Run("a push starts no review", func(t *testing.T) {
		h := parked(t, inCheckout)
		manualTalkable(h)
		ends(t, h, buildFails+"\n```\n\nIt needs a fix. The operator was told, and starts the next review.")
	})
	t.Run("nor for an unclear cause", func(t *testing.T) {
		h := parked(t, everywhere)
		manualTalkable(h)
		ends(t, h, "is the cause. The operator was told, and starts the next review.")
	})
	t.Run("a dry run that passed", func(t *testing.T) {
		h := parked(t, inCheckout)
		buildBreaks(h, func(string, store.Slot) bool { return false })
		h.rd.mu.Lock()
		h.rd.script = func(pipeline.RoundInput) (pipeline.RoundResult, error) {
			return pipeline.RoundResult{Outcome: pipeline.OutcomeDryRun}, nil
		}
		h.rd.mu.Unlock()
		h.enqueue(ReqReview, ReviewPayload{PRTarget: PRTarget{Ref: "2"}, DryRun: true})
		for range 3 {
			h.advance(time.Minute)
			h.tick()
		}
		h.wantState(2, store.PRNeedsAttention)
		if n := len(h.rd.all()); n != 1 {
			t.Fatalf("%d rounds, want the dry run", n)
		}
		ends(t, h, "Magnum failed to finish the review of `c1`. The operator was told. A new push starts a new review.")
	})
	t.Run("public since", func(t *testing.T) {
		h := parked(t, inCheckout)
		ends(t, h, buildFails+"\n```\n\nPush a fix, and a new review starts.")
		h.gh.mu.Lock()
		h.gh.private["talkable/talkable"] = false
		h.gh.mu.Unlock()
		ends(t, h, "is the likely cause. Push a fix, and a new review starts.")
	})
	t.Run("reopened", func(t *testing.T) {
		h := parked(t, inCheckout)
		h.open(prSpec{n: 1, head: "base1"})
		h.gh.mu.Lock()
		h.gh.closed[2] = "CLOSED"
		h.gh.mu.Unlock()
		for range 3 {
			h.advance(30 * time.Second)
			h.tick()
		}
		h.wantState(2, store.PRClosed)
		h.gh.mu.Lock()
		delete(h.gh.closed, 2)
		h.gh.mu.Unlock()
		h.open(prSpec{n: 1, head: "base1"}, prSpec{n: 2, head: "c1"})
		h.advance(2 * time.Minute)
		h.tick()
		h.wantState(2, store.PRNeedsAttention)
		ends(t, h, buildFails+"\n```\n\nPush a fix, and a new review starts.")
	})
}

// What failed is said of a checkout alone, and never for a reason that no
// PR's code can cause.
func TestWhatFailedIsOfTheCheckout(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{errors.New("gitx: fetch PR 2 for c1: git: exit status 128"), ""},
		{fmt.Errorf("slots: %w", agents.ErrBusy), ""},
		{fmt.Errorf("slots: %w", agents.ErrHumanActive), ""},
		{fmt.Errorf("slots: %w", slots.ErrLowDisk), ""},
		{fmt.Errorf("slots: %w", store.ErrConflict), ""},
		{errors.New("slots: review1: git fetch --tags && ./build: exit status 1"), attention.WhatCode},
		{errors.New("write: no space left on device"), attention.WhatCode},
	} {
		if got := whatFailed(&roundJob{checkoutErr: tc.err}, attention.Reason{}); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.err, got, tc.want)
		}
	}
}

// A failure no event tells of is nobody's: the comment clears neither side.
func TestTheWordsOfAFailureNothingIsKnownOf(t *testing.T) {
	const again = " The operator was told. A new push starts a new review."
	for _, tc := range []struct {
		name string
		f    attention.Failure
		want string
	}{
		{"no event", attention.Failure{}, "Magnum failed to finish the review of `c1`." + again},
		{"an older build's event", attention.Failure{Stage: attention.StageDependencies},
			"Magnum could not set up the code of `c1`, so it did not review it. Magnum cannot tell whether this PR or its own server is the cause." + again},
		{"the code could not be fetched", attention.Failure{Stage: attention.StageFetch},
			"Magnum failed to finish the review of `c1`. The fault is on its side, not in your PR." + again},
		{"the folder of the slot reads like an agent's", attention.Failure{Stage: attention.StageAgents, What: attention.WhatCode},
			"Magnum could not set up the code of `c1`, so it did not review it. Magnum cannot tell whether this PR or its own server is the cause." + again},
	} {
		if got := (statusFailure{Failure: tc.f}).words("`c1`", false); got != tc.want {
			t.Errorf("%s: %s", tc.name, got)
		}
	}
}

// The comment shows the line that names the error and the last ones, and no
// output can end its code block, also once a folder's name is out of it. In a
// repository that is public, or not known to be private, it shows none.
func TestTheErrorInAStatusComment(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{privateRepos: map[int64]bool{1: true, 2: false}}
	fails := func(repo int64, out string) *roundJob {
		return &roundJob{repo: store.Repo{ID: repo}, slot: store.Slot{Name: "review1", Path: "/srv/shop.review1"},
			checkoutErr: fmt.Errorf("slots: %w", &execx.ExitError{Code: 1, Stderr: out})}
	}
	for _, tc := range []struct{ name, out, want string }{
		{"its first and last lines", "built\nError: no left\n2\n3\n\n4\n5\n6\n7\n8\n9\n", "Error: no left\n2\n3\n4\n…\n6\n7\n8\n9"},
		{"a long line", "Error: " + strings.Repeat("x", 300), "Error: " + strings.Repeat("x", 192) + "…"},
		{"a code block's end", "Error: a\n``` <!-- magnum:status -->\n/srv/shop.review1/``` @alice\n``/srv/shop.review1/` b\n<!/srv/shop.review1/-- c",
			"Error: a\n''' <! -- magnum:status -->\n''' @alice\n''' b\n<! -- c"},
		{"secrets, addresses and folders", "Error: in /srv/shop.review1/app, cwd /srv/shop.review1, " + home + "/.cache DB_PASSWORD=hunter2\nann@example.com db1.example.internal\nCookie: a=b",
			"Error: in app, cwd ., ~/.cache DB_PASSWORD=<redacted>\n<email> <host>\nCookie: <redacted>"},
	} {
		if got := e.failedLines(fails(1, tc.out)); got != tc.want {
			t.Errorf("%s:\n%s\nwant:\n%s", tc.name, got, tc.want)
		}
	}
	for _, repo := range []int64{2, 3} {
		if got := e.failedLines(fails(repo, "Error: no left")); got != "" {
			t.Errorf("repository %d, not known to be private: %q", repo, got)
		}
	}
	if got := e.failedLines(&roundJob{repo: store.Repo{ID: 1}, checkoutErr: errors.New("no command")}); got != "" {
		t.Errorf("an error of no command: %q", got)
	}
}
