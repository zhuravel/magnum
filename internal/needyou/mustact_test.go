package needyou

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// What only you can end comes first: the pauses, then the PRs in
// needs_attention (an item with a Cause), the oldest first within each, one
// of no known start last in its own part; everything else follows in the
// order it had, however long it has waited.
func TestMergePutsWhatOnlyYouCanEndFirst(t *testing.T) {
	pr := func(n string, ago time.Duration, cause string) Item {
		it := Item{Key: "example/shop#" + n, Kind: KindPR, Line: "example/shop#" + n + " x", Wait: "x", Cause: cause}
		if ago > 0 {
			it.Since = t0.Add(-ago)
		}
		return it
	}
	got := Merge([]Item{{Key: "13", Kind: KindTask, Since: t0.Add(-90 * time.Hour)}}, []Item{
		pr("1", 80*time.Hour, ""),
		pr("2", time.Hour, "failed"),
		pr("3", 0, "blocked"),
		pr("4", 2*time.Hour, "agent_busy"),
		Pause("codex", CauseLogin, t0.Add(-time.Minute), t0),
		Pause("claude", CauseLogin, t0.Add(-time.Hour), t0),
	})
	want := []string{"review:pause:claude", "review:pause:codex", "review:example/shop#4", "review:example/shop#2", "review:example/shop#3",
		"factory:13", "review:example/shop#1"}
	if !slices.Equal(keys(got), want) {
		t.Fatalf("Merge = %v\nwant    %v", keys(got), want)
	}
}

// A wait that nothing else of its PR says (Item.Stays: changes asked for while
// the fixes are off) stands beside the factory's staging QA of the PR, in one
// item. The merge dropped it, and the review stood still in silence.
func TestMergeJoinsAWaitThatStays(t *testing.T) {
	changes := Item{Key: "example/shop#7", Kind: KindPR, Line: "example/shop#7 rev-ann asked for changes, fixes are off",
		Wait: "rev-ann asked for changes, fixes are off", Repo: "example/shop", PR: 7, Stays: true}
	qa := Item{Key: "example/shop#7 QA on void", Kind: KindPR, Line: "example/shop#7 QA on void", Wait: "QA on void", Repo: "example/shop", PR: 7}
	got := Merge([]Item{qa}, []Item{changes})
	if want := []string{"QA on void (qa)", changes.Wait + " (review)"}; len(got) != 1 || !slices.Equal(got[0].Waits, want) {
		t.Errorf("beside a staging QA: %+v, want one item of %q", got, want)
	}
	call := Item{Key: "example/shop#7", Kind: KindPR, Line: "example/shop#7 your call", Wait: "your call", Repo: "example/shop", PR: 7}
	got = Merge([]Item{call}, []Item{changes}) // a key of its own: a nudge that said the call says the changes too
	if len(got) != 1 || got[0].Key != "example/shop#7" || !slices.Equal(got[0].Keys, []string{"example/shop#7", "example/shop#7 changes"}) {
		t.Errorf("beside a fixer's call: %+v", got)
	}
	if got = Merge(nil, []Item{changes}); !got[0].Named("Example/shop#7 changes") || !got[0].Named("example/shop#7") || got[0].Named("example/shop#7 qa") {
		t.Errorf("once the call ended, %+v is not named by its key beside the call", got[0])
	}
	if call.Named("example/shop#7 changes") {
		t.Error("the call is named by the key of the changes request that ended")
	}
	blocked := AttentionWait("blocked")
	got = Merge([]Item{qa}, []Item{changes, {Key: "example/shop#7", Kind: KindPR, Wait: blocked, Repo: "example/shop", PR: 7, Cause: "blocked"}})
	if len(got) != 1 || !slices.Equal(got[0].Waits, []string{blocked + " (review)", "QA on void (qa)", changes.Wait + " (review)"}) {
		t.Errorf("beside an attention too: %+v", got)
	}
	if got = Merge(nil, []Item{changes, {Key: "example/shop#7", Kind: KindPR, Wait: "your move", Repo: "example/shop", PR: 7}}); len(got) != 1 || got[0].Waits != nil || got[0].Wait != changes.Wait {
		t.Errorf("alone: %+v", got)
	}
}

// A PR in needs_attention that another item of the same PR hides keeps its
// place at the top and says what it needs: home's row of your own PR takes
// its words (and keeps home's long ones), a factory item says it before
// its own wait, and a fixer's call the factory lists already says it itself.
func TestMergeKeepsTheAttentionOfAPRAnotherItemNames(t *testing.T) {
	attention := func(cause string) Item {
		w := AttentionWait(cause)
		return Item{Key: "example/shop#7", Kind: KindPR, Line: "example/shop#7 " + w, Wait: w, Repo: "example/shop", PR: 7, Cause: cause}
	}
	const blocked = "needs you: its judge is blocked"
	home := Item{Key: "example/shop#7", Kind: KindPR, Line: "example/shop#7 needs attention: judge blocked", Wait: "needs attention: judge blocked",
		Words: "example/shop#7: you: magnum: judge blocked", Repo: "example/shop", PR: 7}
	task := Item{Key: "14", Kind: KindTask, Line: "PR-12346 questions", Wait: "questions", Repo: "example/shop", Task: 14, PR: 7}
	call := Item{Key: "example/shop#7", Kind: KindPR, Line: "example/shop#7 your call", Wait: "your call", Repo: "example/shop", PR: 7}
	qa := Item{Key: "example/shop#7 QA on void", Kind: KindPR, Line: "example/shop#7 QA on void", Wait: "QA on void", Repo: "example/shop", PR: 7}

	got := Merge(nil, []Item{home, attention("blocked")})
	if len(got) != 1 || got[0].Line != "example/shop#7 "+blocked || got[0].Wait != blocked || got[0].Words != home.Words || got[0].Cause != "blocked" {
		t.Errorf("home's row of your PR: %+v", got)
	}
	home.Line, home.Wait = "example/shop#7 needs attention: fix", "needs attention: fix"
	if got = Merge(nil, []Item{home, attention("fix")}); len(got) != 1 || got[0].Wait != "needs you: its fixer waits for you" {
		t.Errorf("home's general words of a fixer's calls: %+v", got)
	}
	got = Merge([]Item{task}, []Item{attention("blocked")})
	if len(got) != 1 || got[0].Line != "PR-12346 "+blocked+", questions" || got[0].Cause != "blocked" || got[0].Key != "14" || got[0].Waits != nil {
		t.Errorf("a task's PR: %+v", got)
	}
	got = Merge([]Item{call, qa}, []Item{attention("blocked")})
	if len(got) != 1 || !slices.Equal(got[0].Waits, []string{blocked + " (review)", "your call (fix)", "QA on void (qa)"}) ||
		!slices.Equal(got[0].Keys, []string{"example/shop#7", "example/shop#7", "example/shop#7 QA on void"}) ||
		got[0].Line != "example/shop#7 "+strings.Join(got[0].Waits, ", ") {
		t.Errorf("a PR of several waits: %+v", got)
	}
	got = Merge([]Item{call}, []Item{attention("fix")})
	if len(got) != 1 || got[0].Line != call.Line || got[0].Cause != "fix" {
		t.Errorf("a fixer's call: %+v", got)
	}
}

// A pause's line is what you do, whole, with when it began: a time today, a
// day and a time before that, nothing for a start that is not known. It
// names the kind or the watch as its key does.
func TestAPauseSaysWhatYouDo(t *testing.T) {
	at := time.Date(2026, 12, 10, 20, 29, 38, 0, time.Local)
	for _, c := range []struct {
		it   Item
		key  string
		line string
	}{
		{Pause("claude", CauseLogin, at, at.Add(time.Hour)), "pause:claude", "log in to claude: its login expired at 20:29"},
		{Pause("claude", CauseLogin, at, at.Add(24*time.Hour)), "pause:claude", "log in to claude: its login expired at Dec 10 20:29"},
		{Pause("codex", CauseLogin, time.Time{}, at), "pause:codex", "log in to codex: its login expired"},
		{Pause("codex", CauseHooks, at, at), "pause:codex", "trust the hooks of codex: its new sessions wait since 20:29"},
		{PauseWatch("example", at, at), "pause:watch:example",
			"check that review, then `magnum resume --watch example`: a review went out under the wrong login at 20:29"},
	} {
		if c.it.Key != c.key || c.it.Line != c.line || c.it.Wait != c.line || c.it.Kind != KindPause || c.it.Cause == "" {
			t.Errorf("%+v\nwant %s %q", c.it, c.key, c.line)
		}
		c.it.Daemon = DaemonReview
		if name, wait := c.it.Parts(); name != c.line || wait != "" || c.it.Lane() != "" {
			t.Errorf("parts %q %q, lane %q", name, wait, c.it.Lane())
		}
	}
}
