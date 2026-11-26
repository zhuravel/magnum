package factory

import (
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/prstatus"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// askedAgainAt is when the screen tests ask a reviewer for a review again
// after their changes request.
var askedAgainAt = screenNow.Add(-40 * time.Minute)

// changesBy is a review gate GitHub returned whole whose latest opinions
// ask for changes, one per login.
func changesBy(logins ...string) *store.ReviewGate {
	g := &store.ReviewGate{Decision: "CHANGES_REQUESTED", Complete: true}
	for _, l := range logins {
		g.Opinions = append(g.Opinions, store.LatestReview{Login: l, State: "CHANGES_REQUESTED", CommitSHA: prHead})
	}
	return g
}

// cutShort is g as a gate GitHub cut short (more than 100 opinions).
func cutShort(g *store.ReviewGate) *store.ReviewGate {
	g.Complete = false
	return g
}

// cleanPaths are the two ways a PR clean on magnum's side reaches GitHub's
// review gate on its row, with the words of magnum's side: magnum's row
// (reviewed at the head, no verdict), and the look's idle verdict, idle
// since three hours.
var cleanPaths = map[string]struct {
	clean func(*PRState)
	what  string
}{
	"by magnum's row": {func(v *PRState) { reviewedAt(v, [4]int{}, store.VerdictClean) }, "no findings at a1b2c3d"},
	"by the look's verdict": {func(v *PRState) {
		v.HasOpen, v.Open = true, verdict(engine.OpenIdle, "nothing open at a1b2c3d · no approval yet")
		v.Open.Since = screenNow.Add(-3 * time.Hour)
	}, "nothing open at a1b2c3d"},
}

// A changes request whose reviewer you asked for a review again waits on
// that reviewer, not on you: GitHub drops a reviewer from the PR's
// requested reviewers when they review, so one listed there after their
// changes request was asked after it. The row says so ("rev-ann asked for
// changes · asked again 40m ago", short "asked rev-ann again"; the age only
// when the PR's timeline names the ask) in WAITS ON OTHERS with no move,
// waiting since that ask, by magnum's row and by the look's idle verdict
// alike. Only a gate read whole whose every changes request was asked
// again does: one not asked again needs you and is the only one named;
// none asked again, or a gate GitHub cut short, keeps the words of before.
// Logins match as accounts do: in any case, while an App and the user of
// its name are two reviewers. Before, every changes request put the row in
// NEEDS YOU ("you: … · rev-ann asked for changes", "answer them") while the
// PR waited on rev-ann.
func TestAChangesRequestWhoseReviewerWasAskedAgainWaitsOnThem(t *testing.T) {
	for name, c := range map[string]struct {
		gate        *store.ReviewGate
		asked       []ReviewAsk
		group       tui.FactoryGroup
		next, short string
		move        string
		since       time.Time // zero: not checked
	}{
		"one changes request, its reviewer asked again": {changesBy("rev-ann"), []ReviewAsk{{Who: "rev-ann", At: askedAgainAt}},
			tui.GroupWaits, "rev-ann asked for changes · asked again 40m ago", "asked rev-ann again", "", askedAgainAt},
		"asked again, the timeline does not name when": {changesBy("rev-ann"), []ReviewAsk{{Who: "rev-ann"}},
			tui.GroupWaits, "rev-ann asked for changes · asked again", "asked rev-ann again", "", time.Time{}},
		"two changes requests, both asked again": {changesBy("rev-ann", "alice"),
			[]ReviewAsk{{Who: "alice", At: askedAgainAt.Add(-time.Hour)}, {Who: "rev-ann", At: askedAgainAt}},
			tui.GroupWaits, "rev-ann and alice asked for changes · asked again 40m ago", "asked rev-ann and alice again", "", askedAgainAt},
		"two changes requests, one asked again": {changesBy("rev-ann", "alice"), []ReviewAsk{{Who: "rev-ann", At: askedAgainAt}},
			tui.GroupNeedsYou, "alice asked for changes", "alice asked for changes", "answer alice", time.Time{}},
		"a changes request, another reviewer asked": {changesBy("rev-ann"), []ReviewAsk{{Who: "alice", At: askedAgainAt}},
			tui.GroupNeedsYou, "rev-ann asked for changes", "rev-ann asked for changes", "answer rev-ann", time.Time{}},
		"a gate GitHub cut short": {cutShort(changesBy("rev-ann")), []ReviewAsk{{Who: "rev-ann", At: askedAgainAt}},
			tui.GroupNeedsYou, "rev-ann asked for changes", "rev-ann asked for changes", "answer rev-ann", time.Time{}},
		"the login's case differs": {changesBy("Rev-Ann"), []ReviewAsk{{Who: "rev-ann", At: askedAgainAt}},
			tui.GroupWaits, "Rev-Ann asked for changes · asked again 40m ago", "asked Rev-Ann again", "", askedAgainAt},
		"an App's changes request, the user of its name asked": {changesBy("rev-ann[bot]"), []ReviewAsk{{Who: "rev-ann", At: askedAgainAt}},
			tui.GroupNeedsYou, "rev-ann[bot] asked for changes", "rev-ann[bot] asked for changes", "answer rev-ann[bot]", time.Time{}},
	} {
		for path, p := range cleanPaths {
			t.Run(name+", "+path, func(t *testing.T) {
				r := newScreenRig(t)
				r.withMagnum()
				r.publishedTask("PR-12390", 4590)
				r.pr(4590, func(v *PRState) {
					p.clean(v)
					v.Gate, v.Asked = c.gate, c.asked
				})
				row := rowOf(t, r.data(time.Time{}), "PR-12390")
				who := tui.WaitsOnYou
				if c.group == tui.GroupWaits {
					who = waitReviewers
				}
				want := tui.WaitsOn{Who: who, What: p.what + " · " + c.next, Short: c.short, OnYou: who == tui.WaitsOnYou}
				switch {
				case row.Group != c.group || len(row.WaitsOn) != 1 || row.WaitsOn[0] != want:
					t.Errorf("group %d, %+v; want group %d, %+v", row.Group, row.WaitsOn, c.group, want)
				case row.Move != c.move:
					t.Errorf("move %q, want %q", row.Move, c.move)
				case !c.since.IsZero() && !row.Since.Equal(c.since):
					t.Errorf("waited since %s, want %s (the newest ask)", row.Since.Format(time.TimeOnly), c.since.Format(time.TimeOnly))
				}
			})
		}
	}
}

// Your own PR whose changes request you answered and whose reviewer you
// asked again sits in WAITS ON OTHERS as a task's PR does, with no move,
// waiting since the ask; one whose reviewer you did not ask again stays in
// NEEDS YOU. Before, both were in NEEDS YOU, "answer them".
func TestYourPRWhoseReviewerWasAskedAgainWaitsOnThem(t *testing.T) {
	for path, p := range cleanPaths {
		t.Run(path, func(t *testing.T) {
			r := newScreenRig(t)
			r.withMagnum()
			r.own(81, 4591, func(v *PRState) {
				p.clean(v)
				v.Gate, v.Asked = changesBy("rev-ann"), []ReviewAsk{{Who: "rev-ann", At: askedAgainAt}}
			})
			r.own(82, 4592, func(v *PRState) {
				p.clean(v)
				v.Gate = changesBy("rev-ann")
			})
			d := r.data(time.Time{})
			want := tui.WaitsOn{Who: waitReviewers, What: p.what + " · rev-ann asked for changes · asked again 40m ago", Short: "asked rev-ann again"}
			if row := rowOf(t, d, "#4591"); row.Group != tui.GroupWaits || row.WaitsOn[0] != want || row.Move != "" || !row.Since.Equal(askedAgainAt) {
				t.Errorf("your PR asked again: group %d, %+v, move %q, since %s; want WAITS ON OTHERS with %+v since %s",
					row.Group, row.WaitsOn, row.Move, row.Since.Format(time.TimeOnly), want, askedAgainAt.Format(time.TimeOnly))
			}
			if row := rowOf(t, d, "#4592"); row.Group != tui.GroupNeedsYou || row.Move != "answer rev-ann" {
				t.Errorf("your PR not asked again: group %d, move %q; want NEEDS YOU, answer rev-ann", row.Group, row.Move)
			}
		})
	}
}

// The PR's status file, which magnum's status comment on GitHub reads,
// says a PR whose reviewer you asked again waits on its reviewers, as its
// row does; one not asked again waits on you. Before, both said you.
func TestTheStatusFileSaysAPRAskedAgainWaitsOnItsReviewers(t *testing.T) {
	published := registry.Task{ID: 1, State: registry.TaskPublished, PRNumber: 4590}
	c := prClock{now: screenNow, poll: 30 * time.Second, settle: 20 * time.Minute}
	for path, p := range cleanPaths {
		for _, k := range []struct {
			asked []ReviewAsk
			want  prstatus.Who
		}{
			{[]ReviewAsk{{Who: "rev-ann", At: askedAgainAt}}, prstatus.WhoReviewers},
			{nil, prstatus.WhoYou},
		} {
			st := PRState{Ref: PRRef{Repo: "example/talkable", Number: 4590}, Found: true, DaemonUp: true, Watched: true, OpenWatch: true,
				GHState: store.GHOpen, Head: prHead, State: store.PRReviewed}
			p.clean(&st)
			st.Gate, st.Asked = changesBy("rev-ann"), k.asked
			if got := nowOf(published, st, c); got != (prstatus.Now{Who: k.want, Stage: prstatus.StagePublished}) {
				t.Errorf("%s, asked %+v: %+v, want %s", path, k.asked, got, k.want)
			}
		}
	}
}

// A PR that waits on the reviewer you asked again is no news for you: the
// digest counts no row of it new for you, and no row of it is in NEEDS YOU,
// which the screen's title counts. Before, it was "1 new for you".
func TestAPRAskedAgainIsNoNewsForYou(t *testing.T) {
	r := newScreenRig(t)
	r.withMagnum()
	r.publishedTask("PR-12392", 4593)
	r.pr(4593, func(v *PRState) {
		cleanPaths["by the look's verdict"].clean(v)
		v.Open.Since = screenNow.Add(-2 * time.Hour) // after you were last seen
		v.Gate, v.Asked = changesBy("rev-ann"), []ReviewAsk{{Who: "rev-ann", At: askedAgainAt}}
	})
	r.at(time.Hour)
	r.published(r.task("PR-12393", "bug", "Pushed while away", registry.TaskActive, "publish", "", ""), 4594)
	r.pr(4594, func(v *PRState) { v.HasOpen, v.Open = true, verdict(engine.OpenWaits, "magnum reviews a1b2c3d") })
	d := r.data(screenNow.Add(-3 * time.Hour))
	if d.Digest == nil || d.Digest.Chip != "away 3h: 1 done" {
		t.Errorf("the digest %+v, want nothing new for you", d.Digest)
	}
	for _, row := range d.Rows {
		if row.Group == tui.GroupNeedsYou {
			t.Errorf("%s needs you: %+v", row.Key, row.WaitsOn)
		}
	}
}
