package factory

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// Every row home puts in NEEDS YOU has its item in what waits on you
// (tui.HomeNeeds, which the red line of both screens counts), and no other
// row has one: over the waits of your own PRs that the screen's builders
// give (a verdict that needs you; an idle one whose merge is yours, whose
// CI failed, whose reviewers asked for changes, that nobody was asked to
// review or that waits on the reviewers asked; an attention, a stalemate,
// either with a fix in line or a loop at work; a stale verdict, a mute, a
// mute of a PR in needs_attention, which stays in NEEDS YOU, an attention
// whose fixer left you items, the factory's fixer's on a PR it fixes, a
// judge's block, failed reviews, a verdict of threads magnum stopped
// arguing in, of one thread, an attention whose fixer's report names a
// decision call and no item) and of tasks (questions, a ready card, a task
// at work, a published task whose PR waits on your merge, on a staging
// deploy before it or on its reviewers). Each item's short wait is the
// row's own short words: never magnum's side, never the fixer's count of
// more items, and the deploy before the merge stays; an attention or a
// stalemate in magnum's words says what is yours ("needs attention: judge
// blocked", "the thread is yours"), whatever class the row has (a fixer's
// call gives it ClassFixerCalls), never "magnum: fix", which reads as if
// magnum fixes it. Your own PR's item names the lane its wait is of: "fix" for
// what the factory's fix lane left you, else "review". Before, the line
// counted the factory daemon's list and the board's rows alone, so an own
// PR whose merge was yours sat in NEEDS YOU while the line said nothing
// waited; and an item took what followed the first " · " of the row's
// words, which read "nothing open at a1b2c3d · approved, merge is yours"
// for a PR to deploy first and "2 more" for a fixer's two items.
func TestEveryHomeRowInNeedsYouHasAnItem(t *testing.T) {
	r := stagedRig(t)
	idle := func(why string) func(*PRState) {
		return func(v *PRState) {
			v.HasOpen, v.Open = true, verdict(engine.OpenIdle, "nothing open at a1b2c3d · "+why)
		}
	}
	approved := func(v *PRState) {
		idle("approved, merge is yours")(v)
		v.Approved, v.Gate = true, &store.ReviewGate{Decision: "APPROVED"}
	}
	attn := func(v *PRState) {
		v.State, v.Attention, v.AttentionMsg = store.PRNeedsAttention, "fix", "fix: 2 findings need you"
		v.AttentionSince = screenNow.Add(-26 * time.Hour)
	}
	cases := []func(*PRState){
		func(v *PRState) {
			v.HasOpen, v.Open = true, verdict(engine.OpenNeedsYou, "1 item needs you: 1 thread of a person")
		},
		approved,
		func(v *PRState) { approved(v); v.CI = &tui.CIInfo{State: "failed", Total: 2, Failed: 1} },
		func(v *PRState) {
			idle("changes asked")(v)
			v.Gate = &store.ReviewGate{Decision: "CHANGES_REQUESTED", Complete: true,
				Opinions: []store.LatestReview{{Login: "rev-ann", State: "CHANGES_REQUESTED", CommitSHA: prHead}}}
		},
		func(v *PRState) {
			idle("no reviewer asked")(v)
			v.Gate = &store.ReviewGate{Decision: "REVIEW_REQUIRED"}
		},
		func(v *PRState) {
			idle("asked rev-ann")(v)
			v.Gate = &store.ReviewGate{Decision: "REVIEW_REQUIRED"}
			v.Asked = []ReviewAsk{{Who: "rev-ann", At: screenNow.Add(-time.Hour)}}
		},
		func(v *PRState) { v.OpenWatch = false; attn(v) },
		func(v *PRState) { v.OpenWatch = false; attn(v); v.FixHeld = "after the restart" },
		func(v *PRState) {
			v.OpenWatch = false
			attn(v)
			v.Fixing, v.Fix = true, engine.FixState{Cycle: 1, Cap: 3, Phase: "fixing", Head: prHead}
		},
		func(v *PRState) {
			v.OpenWatch, v.ReviewedSHA, v.Stalemate, v.StalemateSince = false, prHead, true, screenNow.Add(-5*time.Hour)
		},
		func(v *PRState) {
			v.OpenWatch, v.ReviewedSHA, v.Stalemate, v.FixHeld = false, prHead, true, "after the restart"
		},
		func(v *PRState) { v.OpenWatch, v.Muted = false, true; attn(v) },
		func(v *PRState) {
			v.OpenWatch = false
			attn(v)
			v.FixReport = "/reports/claude-fix.md"
			v.FixNeeds = []string{"2101 P1 app/a.rb:42: pick a rounding mode", "2102 P2 app/b.rb:7: name the constant"}
		},
		func(v *PRState) {
			v.HasOpen, v.Stale, v.Open = true, true, verdict(engine.OpenNeedsYou, "1 item needs you")
		},
		func(v *PRState) { v.OpenWatch, v.Muted = false, true },
		func(v *PRState) { v.OpenWatch, v.ReviewedSHA, v.ReviewEvent = false, prHead, "COMMENTED" },
		func(v *PRState) {
			attn(v)
			v.OpenWatch, v.Attention, v.AttentionMsg = false, "blocked", "judge blocked: the slot's database is gone"
		},
		func(v *PRState) {
			attn(v)
			v.OpenWatch, v.Attention, v.AttentionMsg = false, "failed", "review failed 3× on a1b2c3d: setup failed"
		},
		func(v *PRState) {
			v.HasOpen, v.Open = true, verdict(engine.OpenNeedsYou, "magnum stopped arguing in 2 threads")
			v.Open.Needs = []fixwork.OpenNeed{{Reason: fixwork.ReasonThread}}
		},
		func(v *PRState) { // the factory fixes it, and its fixer left you an item
			v.OpenWatch = false
			attn(v)
			v.owned, v.FixReport, v.FixNeeds = true, "/reports/fx-fixer.md", []string{"2103 P1 app/c.rb:9: keep the old column?"}
		},
		func(v *PRState) { // its fixer's report names a decision call and no item: the row's class is the call's
			v.OpenWatch = false
			attn(v)
			v.FixReport = "/reports/claude-fix.md"
			v.Calls = []FixerCall{{Thread: 4322458360, Place: "app/models/merger.rb:287", Priority: "P2", Title: "Colliding records"}}
		},
		func(v *PRState) {
			v.HasOpen, v.Open = true, verdict(engine.OpenNeedsYou, "magnum stopped arguing in 1 thread")
			v.Open.Needs = []fixwork.OpenNeed{{Reason: fixwork.ReasonThread}}
		},
	}
	for i, edit := range cases {
		r.own(int64(100+i), 4800+i, edit)
	}
	r.task("PR-12345", "bug", "Credit expiry reminder email", registry.TaskNeedsYou, "plan", "you", "3 questions before coding")
	r.task("PR-12346", "bug", "Coupon CSV export", registry.TaskActive, "coding", "agents", "fx-writer codes")
	r.publishedTask("PR-12347", 4900)
	r.pr(4900, approved)
	r.publishedTask("PR-12348", 4901)
	r.pr(4901, func(v *PRState) { idle("asked rev-ann")(v); v.Gate = &store.ReviewGate{Decision: "REVIEW_REQUIRED"} })
	deploy := r.publishedTask("PR-12349", 4902)
	r.changes(deploy.ID, "app/models/metric.rb", theMigration)
	r.stagingRecord(4902, "none", "outdated", "none")
	r.pr(4902, approvedIdle)
	d := r.data(time.Time{})

	items := tui.HomeNeeds(d.Rows)
	listed := map[string]needyou.Item{}
	for _, it := range items {
		listed[it.Key] = it
	}
	needs := 0
	for _, row := range d.Rows {
		key := strconv.FormatInt(row.ID, 10)
		if row.ID < 0 {
			key = row.PR.Ref
		}
		it, ok := listed[key]
		switch inNeeds := row.Group == tui.GroupNeedsYou; {
		case inNeeds && !ok:
			t.Errorf("%s (%s) is in NEEDS YOU (%+v) and not in the list %v", row.Key, key, row.WaitsOn, items)
		case !inNeeds && ok:
			t.Errorf("%s (%s) is in %v and in the list: %+v", row.Key, key, row.Group, it)
		case inNeeds:
			needs++
			if it.Since.IsZero() || it.Wait == "" || it.Topic == "" || strings.HasPrefix(it.Wait, "nothing open") ||
				strings.HasSuffix(it.Wait, " more") || strings.HasPrefix(it.Wait, "magnum: ") || strings.HasPrefix(it.Wait, "magnum stopped") {
				t.Errorf("%s's item %+v: want its wait (what is yours, not magnum's side), its start and its topic", row.Key, it)
			}
		}
	}
	for key, want := range map[string]string{strconv.FormatInt(deploy.ID, 10): "deploy to a staging before the merge",
		"example/talkable#4812": "P1 app/a.rb:42: pick a rounding", "example/talkable#4806": "needs attention: fix",
		"example/talkable#4809": "the thread is yours", "example/talkable#4816": "needs attention: judge blocked",
		"example/talkable#4817": "needs attention: review failed 3× on a1b2c3d", "example/talkable#4818": "the threads are yours",
		"example/talkable#4819": "P1 app/c.rb:9: keep the old", "example/talkable#4820": "needs attention: fix",
		"example/talkable#4821": "the thread is yours"} {
		if it := listed[key]; !strings.HasPrefix(it.Wait, want) {
			t.Errorf("%s waits as %q, want %q first", key, it.Wait, want)
		}
	}
	for _, it := range needyou.Merge(nil, items) { // home's rows of your own PRs, as the review side of the list
		want := "review"
		if it.Key == "example/talkable#4819" {
			want = "fix" // the factory's fix lane left it to you
		}
		if it.Kind == needyou.KindPR && it.Lane() != want {
			t.Errorf("%s's lane %q, want %q", it.Key, it.Lane(), want)
		}
	}
	if needs < 18 || len(items) != needs {
		t.Errorf("%d rows in NEEDS YOU, %d items: want every wait above that is yours", needs, len(items))
	}
}

// Your own PR's attention and stalemate wait in NEEDS YOU since they went up
// (PRState.AttentionSince, StalemateSince), and the list counts from there
// too. One whose start no record keeps has none: its WAITED cell is empty
// and the list sorts it last, never from magnum's last write of its row
// or the PR's last activity. Before, a colleague's comment, which rewrites
// the row, made a three-day attention read as two minutes.
func TestAnOwnPRsAttentionAndStalemateWaitSinceTheyWentUp(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	raised, flagged, written := screenNow.Add(-72*time.Hour), screenNow.Add(-30*time.Hour), screenNow.Add(-2*time.Minute)
	attn := func(v *PRState) {
		v.OpenWatch, v.UpdatedAt, v.ActivityAt = false, written, written
		v.State, v.Attention, v.AttentionMsg = store.PRNeedsAttention, "fix", "fix: 2 findings need you"
	}
	r.own(101, 4801, func(v *PRState) { attn(v); v.AttentionSince = raised })
	r.own(102, 4802, func(v *PRState) {
		v.OpenWatch, v.UpdatedAt, v.ReviewedSHA, v.Stalemate, v.StalemateSince = false, written, prHead, true, flagged
	})
	r.own(103, 4803, attn)
	d := r.data(time.Time{})
	want := map[string]time.Time{"example/talkable#4801": raised, "example/talkable#4802": flagged, "example/talkable#4803": {}}
	items := tui.HomeNeeds(d.Rows)
	if len(items) != len(want) {
		t.Fatalf("items %+v, want one per PR of %v", items, want)
	}
	for _, it := range items {
		if !it.Since.Equal(want[it.Key]) {
			t.Errorf("%s waits since %v, want %v", it.Key, it.Since, want[it.Key])
		}
	}
	for _, row := range d.Rows {
		if row.PR != nil && !row.ShownWaited().Equal(want[row.PR.Ref]) {
			t.Errorf("%s's WAITED counts from %v, want %v", row.PR.Ref, row.ShownWaited(), want[row.PR.Ref])
		}
	}
}
