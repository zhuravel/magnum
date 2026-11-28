package tui

import (
	"strings"
	"testing"
	"time"
)

// A staging cell whose deploy pushed and gave up waiting for a deployment
// of it says so, yellow, "pushed, unconfirmed" (short "pushed?" where the
// cells go short, as at 120 columns), never "deploying" with no end; E's
// chooser lists it as pushed.
func TestAConfirmThatGaveUpReadsPushedUnconfirmed(t *testing.T) {
	for _, c := range []struct {
		w    int
		want string
	}{{200, "pushed, unconfirmed"}, {120, "pushed?"}} {
		h := testStaged(t, c.w, 40)
		h.src.change(func(d *FactoryData) {
			for i, r := range d.Rows {
				if r.Key == "PR-12320" {
					d.Rows[i].Stagings = stagingCells("latest", "unconfirmed", "none")
				}
			}
		})
		h.press("ctrl+r", "G")
		line := h.rowLineOf("PR-12320")
		mustContain(t, line, c.want)
		mustNotContain(t, line, "deploying")
		if styled := lineWith(t, h.m.View().Content, " PR-12320 "); !strings.Contains(styled, h.m.st.Warn.Render(c.want)) {
			t.Errorf("%d: the cell is not yellow: %q", c.w, styled)
		}
	}
	if got := stagingInfosOf(stagingCells("latest", "unconfirmed", "none")); got[1].State != "pushed" || got[1].Detail != "not_confirmed" {
		t.Errorf("the chooser's bart %+v, want pushed, not confirmed", got[1])
	}
}

// The status rule says a request of yours the daemon refused, late or
// not, red with the failure's mark, where a done answer is green with a
// tick.
func TestALateRefusalIsRedOnTheStatusRule(t *testing.T) {
	h := testStaged(t, 200, 40)
	h.src.change(func(d *FactoryData) { d.Flash, d.FlashFailed = "14:05 retry refused: PR-12345 is active", true })
	h.press("ctrl+r")
	rule := lineWith(t, h.m.View().Content, "retry refused")
	if !strings.Contains(rule, h.m.st.Err.Render(h.m.g.fail+" 14:05 retry refused: PR-12345 is active")) {
		t.Errorf("the rule is not red with ✗: %q", rule)
	}
	h.src.change(func(d *FactoryData) { d.Flash, d.FlashFailed = "14:06 started PR-12346 as task 2", false })
	h.press("ctrl+r")
	if rule := lineWith(t, h.m.View().Content, "started PR-12346"); !strings.Contains(rule, h.m.st.OK.Render("✓ 14:06 started PR-12346 as task 2")) {
		t.Errorf("a done answer is not green with ✓: %q", rule)
	}
}

// The status rule says a request of yours the daemon let expire dim, with
// no failure's mark and no tick: nothing ran it, and nobody refused it.
func TestTheStatusRuleSaysAnExpiryDim(t *testing.T) {
	h := testStaged(t, 200, 40)
	h.src.change(func(d *FactoryData) { d.Flash, d.FlashExpired = "14:08 retry expired after 31m: nothing ran it", true })
	h.press("ctrl+r")
	rule := lineWith(t, h.m.View().Content, "retry expired")
	if !strings.Contains(rule, h.m.st.Dim.Render("14:08 retry expired after 31m: nothing ran it")) || strings.Contains(rule, h.m.g.fail) ||
		strings.Contains(rule, "✓") {
		t.Errorf("the rule's expiry is not dim, or carries a failure's or a done's mark: %q", rule)
	}
}

// A staging env that records no deployment while its branch takes pushes
// is flagged once on home, on the title's blocker line, whatever the rows
// (never on each row), with the day of its last deployment, and ! says what
// it means for a deploy there.
func TestAStalledStagingEnvIsFlaggedOnceOnHomeAndInTheLog(t *testing.T) {
	h := testStaged(t, 200, 40)
	since := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	first := factoryNow.Add(-3 * time.Hour)
	h.src.change(func(d *FactoryData) {
		d.StalledEnvs = []StalledEnv{{Repo: "example/talkable", Env: "void", Since: since, FirstPushAt: first, PushedAt: factoryNow.Add(-time.Hour)}}
	})
	h.press("ctrl+r")
	view := h.view()
	flag := "void: no deploy since " + since.In(factoryNow.Location()).Format("Jan 2")
	if n := strings.Count(view, flag); n != 1 {
		t.Fatalf("%q shows %d times, want once:\n%s", flag, n, view)
	}
	mustContain(t, strings.Split(view, "\n")[0], flag)
	h.press("!")
	mustContain(t, h.view(), "void (example/talkable): no GitHub deployment since", "the first at "+first.Format("Jan 2 15:04"),
		"nothing deploys it")

	n := testStaged(t, 100, 40)
	n.src.change(func(d *FactoryData) {
		d.StalledEnvs = []StalledEnv{{Repo: "example/talkable", Env: "void", Since: since, PushedAt: factoryNow.Add(-time.Hour)}}
	})
	n.press("ctrl+r")
	mustContain(t, strings.Split(n.view(), "\n")[0], flag)
}
