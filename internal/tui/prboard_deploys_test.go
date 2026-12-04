package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/waits"
)

// deployRow is #31 of stagingRows with a deploy to bart running at its
// push and one to void that failed in its CI an hour ago.
func deployRow() PRBoardRow {
	r := stagingRows()[0]
	r.StagingDeploys = []StagingDeploy{
		{Effect: "bart-31-20261005t100000-abcd", Env: "bart", Step: "push", Phase: "begin", State: "running", Live: true,
			Text: "push of 6b6b6b6 to staging-bart", At: ago(3 * time.Minute)},
		{Effect: "void-31-20261005t090000-abcd", Env: "void", Step: "watch", Phase: "fail", State: "failed",
			Why: "ci.yml failed on the merge", RunURL: "https://github.com/talkable/talkable/actions/runs/70", At: ago(time.Hour)},
	}
	return r
}

// The card's STAGINGS block says, under each env, the deploys magnum runs
// or ran there in the last day: the effect, its state, the step and phase
// of its last event and how long ago, that event's words or why it ended,
// and the CI run's page.
func TestTheCardShowsEachStagingDeploysStepAndLastEvent(t *testing.T) {
	m := iconBoard(t, IconsUnicode, 160, 90, deployRow())
	m, _ = send(t, m, keyMsg("enter"))
	v := viewOf(m)
	mustContain(t, v,
		"deploy bart-31-20261005t100000-abcd: running · push begin · 3m ago",
		"push of 6b6b6b6 to staging-bart",
		"deploy void-31-20261005t090000-abcd: failed · watch fail · 1h ago",
		"ci.yml failed on the merge",
		"https://github.com/talkable/talkable/actions/runs/70")
	if i, j := strings.Index(v, "◐ bart"), strings.Index(v, "deploy bart-31"); i < 0 || j < i {
		t.Errorf("bart's deploy is not under bart:\n%s", v)
	}
}

// StagingDeploySummary is the card's words of a deploy, for `magnum
// staging`; a deploy's words reach the screen cleaned.
func TestStagingDeploySummaryIsTheCardsWords(t *testing.T) {
	d := deployRow().StagingDeploys[0]
	if got := StagingDeploySummary(d, boardNow); got != "running · push begin · 3m ago" {
		t.Errorf("summary %q", got)
	}
	r := deployRow()
	r.StagingDeploys[0].Text, r.StagingDeploys[1].RunURL = "push \x1b[31mof", "javascript:alert(1)"
	got := sanitizeRow(r).StagingDeploys
	if got[0].Text != "push of" || got[1].RunURL != "" {
		t.Errorf("sanitized %+v", got)
	}
}

// A deploy the library ended done without a deployment that holds its
// merge (its Why starts "pushed, not confirmed", the poll App reading no
// deployments) is not drawn as a success: yellow, in its own words, never
// "done" in green, which only a confirmed deploy is.
func TestAnUnconfirmedStagingDeployIsNotDrawnAsASuccess(t *testing.T) {
	pal := newPRBPalette(defaultStyles)
	p := p0(pal)
	unconfirmed := StagingDeploy{Effect: "bart-31-20261005t100000-abcd", Env: "bart", Step: "confirm", Phase: "ok", State: "done", Unconfirmed: true,
		Why: "pushed, not confirmed: deployments not readable (Deployments: read on the poll App)", At: ago(2 * time.Minute)}
	if got := p.stagingDeployStyle(unconfirmed).GetForeground(); got != pal.yellow.GetForeground() {
		t.Errorf("an unconfirmed done is drawn %v, want yellow", got)
	}
	if got := StagingDeploySummary(unconfirmed, boardNow); got != "not confirmed · confirm ok · 2m ago" {
		t.Errorf("summary %q", got)
	}
	confirmed := unconfirmed
	confirmed.Unconfirmed, confirmed.Why = false, ""
	if got := p.stagingDeployStyle(confirmed).GetForeground(); got != pal.green.GetForeground() {
		t.Errorf("a confirmed done is drawn %v, want green", got)
	}
	r := stagingRows()[0]
	r.StagingDeploys = []StagingDeploy{unconfirmed}
	m := iconBoard(t, IconsUnicode, 160, 90, r)
	m, _ = send(t, m, keyMsg("enter"))
	mustContain(t, viewOf(m), "deploy bart-31-20261005t100000-abcd: not confirmed · confirm ok · 2m ago", "deployments not readable")
}

// An ended deploy's last event says why it ended, as its Why does: the
// card and `magnum staging` say it once. A deploy whose event came less
// than a minute ago says "just now", never "now ago".
func TestAStagingDeploysWordsAreSaidOnce(t *testing.T) {
	d := StagingDeploy{Effect: "void-31-20261005t090000-abcd", Env: "void", Step: "watch", Phase: "fail", State: "failed",
		Why: "ci.yml failed on the merge", Text: "ci.yml failed on the merge", At: ago(20 * time.Second)}
	if got := StagingDeployWords(d); len(got) != 1 || got[0] != "ci.yml failed on the merge" {
		t.Errorf("words %q", got)
	}
	if got := StagingDeploySummary(d, boardNow); got != "failed · watch fail · just now" {
		t.Errorf("summary %q", got)
	}
	r := stagingRows()[0]
	r.StagingDeploys = []StagingDeploy{d}
	m := iconBoard(t, IconsUnicode, 160, 90, r)
	m, _ = send(t, m, keyMsg("enter"))
	if v := viewOf(m); strings.Count(v, "ci.yml failed on the merge") != 1 {
		t.Errorf("the card says it %d times:\n%s", strings.Count(v, "ci.yml failed on the merge"), v)
	}
	d.Text = "ci.yml failed"
	if got := StagingDeployWords(d); len(got) != 2 {
		t.Errorf("words %q, want the event's and why", got)
	}
}

// While the resolver merges a deploy's conflict, the card says under the
// deploy what it does now, naming the agent's pane the operator can open;
// its words reach the screen cleaned.
func TestTheCardSaysWhatTheResolverDoesForAConflictedDeploy(t *testing.T) {
	r := deployRow()
	r.StagingDeploys[0].Step, r.StagingDeploys[0].Text = "merge", "conflict in 1 path: the resolver works on it (try 1)"
	r.StagingDeploys[0].Resolver = `try 1: the agent resolves 1 conflicted path in slot review1: pane w3:p1 of the herdr workspace "staging merge"`
	m := iconBoard(t, IconsUnicode, 160, 90, r)
	m, _ = send(t, m, keyMsg("enter"))
	mustContain(t, viewOf(m), "resolver try 1: the agent resolves 1 conflicted path in slot review1: pane w3:p1")
	if words := StagingDeployWords(r.StagingDeploys[0]); len(words) != 2 || !strings.HasPrefix(words[1], "resolver try 1: ") {
		t.Errorf("the deploy's words %q", words)
	}
	r.StagingDeploys[0].Resolver = "try 1: pane \x1b[31mw3:p1"
	if got := sanitizeRow(r).StagingDeploys[0].Resolver; got != "try 1: pane w3:p1" {
		t.Errorf("sanitized resolver words %q", got)
	}
}

// foldRow is #31 of stagingRows with two deploys to bastion of its head: a
// first that failed at its merge, then a second that is done.
func foldRow() PRBoardRow {
	r := stagingRows()[0]
	r.StagingDeploys = []StagingDeploy{
		{Effect: "bastion-31-20261005t110000-bbbb", Env: "bastion", Head: r.HeadSHA, Step: "confirm", Phase: "ok", State: "done", At: ago(time.Hour)},
		{Effect: "bastion-31-20261005t100000-aaaa", Env: "bastion", Head: r.HeadSHA, Step: "merge", Phase: "fail", State: "failed",
			Why: "conflict: the resolver did not start: no pane to run it in", RunURL: "https://github.com/talkable/talkable/actions/runs/71", At: ago(2 * time.Hour)},
	}
	return r
}

// An ended deploy that a later deploy of the same env and head follows is
// one dim line on the card: "an earlier try failed" with its effect, its
// long words and its run page not drawn; the later deploy is drawn in
// full.
func TestAnEarlierFailedDeployFoldsIntoOneDimLineOnTheCard(t *testing.T) {
	m := iconBoard(t, IconsUnicode, 160, 90, foldRow())
	m, _ = send(t, m, keyMsg("enter"))
	v := viewOf(m)
	mustContain(t, v, "deploy bastion-31-20261005t110000-bbbb: done · confirm ok · 1h ago",
		"deploy bastion-31-20261005t100000-aaaa: an earlier try failed")
	mustNotContain(t, v, "the resolver did not start", "failed · merge fail", "actions/runs/71")
	if n := strings.Count(v, "bastion-31-20261005t100000-aaaa"); n != 1 {
		t.Errorf("the folded deploy is named %d times, want once:\n%s", n, v)
	}

	// The fold is dim, as the deploy's words are.
	pal := newPRBPalette(defaultStyles)
	p := p0(pal)
	rows := foldRow().StagingDeploys
	lines := p.stagingDeploysLines(rows, "  ", 120)
	want := "  " + p.st.Dim.Render("deploy bastion-31-20261005t100000-aaaa: an earlier try failed")
	if !slices.Contains(lines, want) {
		t.Errorf("the fold is not one dim line:\n%q\nwant %q", lines, want)
	}
	if len(lines) != 2 {
		t.Errorf("lines %q, want the done deploy's one and the fold's", lines)
	}
}

// A cancelled deploy folds the same way, in its own words.
func TestAnEarlierCancelledDeployFoldsAndSaysSo(t *testing.T) {
	r := foldRow()
	r.StagingDeploys[1].State, r.StagingDeploys[1].Why = "cancelled", "cancelled by the operator"
	m := iconBoard(t, IconsUnicode, 160, 90, r)
	m, _ = send(t, m, keyMsg("enter"))
	v := viewOf(m)
	mustContain(t, v, "deploy bastion-31-20261005t100000-aaaa: an earlier try was cancelled")
	mustNotContain(t, v, "cancelled by the operator")
}

// A failed deploy nothing follows, or that only another head or another env
// follows, or that is not over, is drawn in full, as it was.
func TestAFailedDeployNothingSupersedesIsDrawnInFull(t *testing.T) {
	failed := foldRow().StagingDeploys[1]
	later := foldRow().StagingDeploys[0]
	for name, ds := range map[string][]StagingDeploy{
		"nothing later":  {failed},
		"another head":   {failed, func() StagingDeploy { l := later; l.Head = "ccc3333ddddd4444"; return l }()},
		"another env":    {failed, func() StagingDeploy { l := later; l.Env = "void"; return l }()},
		"an earlier one": {failed, func() StagingDeploy { l := later; l.At = failed.At.Add(-time.Minute); return l }()},
		"no head known": {func() StagingDeploy { f := failed; f.Head = ""; return f }(),
			func() StagingDeploy { l := later; l.Head = ""; return l }()},
	} {
		if got := StagingDeploysFolded(ds); slices.Contains(got, true) {
			t.Errorf("%s: folded %v, want none", name, got)
		}
		r := stagingRows()[0]
		r.StagingDeploys = ds
		m := iconBoard(t, IconsUnicode, 160, 90, r)
		m, _ = send(t, m, keyMsg("enter"))
		mustContain(t, viewOf(m), "deploy bastion-31-20261005t100000-aaaa: failed · merge fail · 2h ago", "the resolver did not start")
		mustNotContain(t, viewOf(m), "an earlier try")
	}
}

// Only an ended deploy folds: a later deploy leaves a live one and one that
// needs you in full, and a done one stands as it was.
func TestOnlyAFailedOrCancelledDeployFolds(t *testing.T) {
	later := foldRow().StagingDeploys[0]
	for _, state := range []string{"queued", "running", "done", "needs you"} {
		d := foldRow().StagingDeploys[1]
		d.State, d.Live = state, state == "queued" || state == "running"
		if got := StagingDeploysFolded([]StagingDeploy{later, d}); got[0] || got[1] {
			t.Errorf("an earlier %s deploy folds: %v", state, got)
		}
	}
	d := foldRow().StagingDeploys[1]
	if got := StagingDeploysFolded([]StagingDeploy{later, d}); got[0] || !got[1] {
		t.Errorf("folded %v, want the failed one only", got)
	}
}

// Magnum's own deploys: under an env, the card says that magnum deploys
// the head there by itself, or why it leaves the env to you; a deploy it
// started says "by magnum" after its state, on the card and in `magnum
// staging`. The words reach the screen cleaned.
func TestTheCardSaysWhatMagnumsOwnDeployDoes(t *testing.T) {
	r := stagingRows()[1]
	r.Stagings[0].Auto = "deploys"
	r.Stagings[1].Auto, r.Stagings[1].AutoWhy = "left", "its merge adds 1 \x1b[31mmigration: db/migrate/20261105_add_coupons.rb"
	r.Stagings[2].Auto, r.Stagings[2].AutoWhy = "waits", "its CI has not passed at its head: 1 check failed"
	r.StagingDeploys = []StagingDeploy{{Effect: "void-32-20261005t100000-abcd", Env: "void", Step: "merge", Phase: "begin", State: "running",
		By: StagingByAuto, Live: true, At: ago(time.Minute)}}
	m := iconBoard(t, IconsUnicode, 160, 90, r)
	m, _ = send(t, m, keyMsg("enter"))
	v := viewOf(m)
	mustContain(t, v,
		"magnum deploys the head here by itself",
		"magnum leaves it to you: its merge adds 1 migration: db/migrate/20261105_add_coupons.rb",
		"magnum's own deploy waits: its CI has not passed at its head: 1 check failed",
		"deploy void-32-20261005t100000-abcd: running · by magnum · merge begin · 1m ago")
	if i, j := strings.Index(v, "bart"), strings.Index(v, "magnum leaves it to you"); i < 0 || j < i {
		t.Errorf("bart's words are not under bart:\n%s", v)
	}
	if got := sanitizeRow(r).Stagings[1].AutoWhy; got != "its merge adds 1 migration: db/migrate/20261105_add_coupons.rb" {
		t.Errorf("sanitized why %q", got)
	}
	cli := r.StagingDeploys[0]
	cli.By = "cli"
	if got := StagingDeploySummary(cli, boardNow); got != "running · merge begin · 1m ago" {
		t.Errorf("summary of yours %q", got)
	}
}

// Each disposition of magnum's own deploy has its words on the card: off,
// held with what holds it, a retry with when and which try (the count said
// once), the first env alone, and the default branch's CI, in the waits
// words the factory's card says (waits.AutoWords): no surface builds its
// own sentence.
func TestEveryDispositionOfMagnumsOwnDeployHasWords(t *testing.T) {
	retry := waits.RetryWords(2, 4, "13:22", "its plan failed")
	for _, c := range []struct{ auto, why, want string }{
		{"off", "magnum's own deploys are off ([staging] auto_deploy = false)", "automatic deploys are off"},
		{"held", "your magnum pause", "magnum's own deploys are held: your magnum pause"},
		{"retry", retry, "magnum's deploy failed twice; it tries again at 13:22 (try 3 of 4): its plan failed"},
		{"first", "staging-a", "magnum deploys a PR to the first env alone, and keeps current only the envs that hold it: it goes to staging-a first"},
		{"master_ci", "master's CI is running at e4e4e4e", "magnum's own deploy waits for the default branch's CI: master's CI is running at e4e4e4e"},
	} {
		if want := waits.AutoWords(c.auto, c.why); c.want != want {
			t.Errorf("%s: the factory says %q, the board's row wants %q", c.auto, want, c.want)
		}
		if got := StagingAutoWords(StagingInfo{Auto: c.auto, AutoWhy: c.why}); got != c.want {
			t.Errorf("%s: %q, want %q", c.auto, got, c.want)
		}
	}
}
