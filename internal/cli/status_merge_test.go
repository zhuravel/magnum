package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

const (
	smHead   = "a1b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8a1b2c3d4"
	smPushed = "b2c3d4e5f6a7b8a1b2c3d4e5f6a7b8a1b2c3d4e5"
	smRepo   = "talkable/talkable"
)

// statusMergePR is one own PR of the merge line's test: your open PR n of
// talkable/talkable at head, in state, as the registry holds it after the
// poll and magnum's review.
type statusMergePR struct {
	n        int
	author   string // "" = zhuravel
	head     string // "" = smHead
	state    string // "" = reviewed
	reviewed string // the head magnum reviewed; "" = head, "-" = none
	result   string // the review's result JSON; "" = two optional findings
	gate     string // GitHub's review decision; "" = APPROVED
	check    string // the head's one check's state; "" = passed
	ghState  string // "" = open
}

// statusMergeSeed writes p to st at now: the PR row with its review gate
// and its checks (one check, Completion, with GitHub's merge state CLEAN
// when it passed and BLOCKED otherwise), magnum's review of the head with
// its stored result, and the branch rules of master.
func statusMergeSeed(t *testing.T, st *store.Store, now time.Time, p statusMergePR) store.PR {
	t.Helper()
	ctx := context.Background()
	repo, err := st.RepoByFullName(ctx, smRepo)
	if err != nil {
		t.Fatal(err)
	}
	head, check, gh := p.head, p.check, p.ghState
	if head == "" {
		head = smHead
	}
	if check == "" {
		check = store.CheckPassed
	}
	if gh == "" {
		gh = store.GHOpen
	}
	gate := &store.ReviewGate{Decision: p.gate, Complete: true}
	if p.gate == "" {
		gate.Decision = "APPROVED"
	}
	ci := &store.CIStatus{SHA: head, State: "SUCCESS", Total: 1, Passed: 1, Complete: true, Merge: "CLEAN",
		Checks: []store.CheckResult{{Name: "Completion", State: check, At: now.Add(-time.Hour)}}}
	switch {
	case check == store.CheckFailed:
		ci.State, ci.Passed, ci.Failed, ci.Merge = "FAILURE", 0, 1, "BLOCKED"
	case gate.Decision != "APPROVED":
		ci.Merge = "BLOCKED"
	}
	title := "Limit the import rate"
	author := p.author
	if author == "" {
		author = "zhuravel"
	}
	res, err := st.UpsertPRFromGitHub(ctx, store.GitHubPR{RepoID: repo.ID, NodeID: "PR_merge_" + strconv.Itoa(p.n), Number: p.n,
		URL: "https://github.com/" + smRepo + "/pull/" + strconv.Itoa(p.n), HeadSHA: head, Title: &title, AuthorLogin: &author,
		GHState: gh, InitialState: store.PRBaseline, Identity: "talkable-app", BaseRef: new("master"), ReviewGate: gate,
		CIState: &ci.State, CI: ci})
	if err != nil {
		t.Fatal(err)
	}
	reviewed, state := p.reviewed, p.state
	if reviewed == "" {
		reviewed = head
	}
	if state == "" {
		state = store.PRReviewed
	}
	reviewID := int64(9000 + p.n)
	if err := st.TransitionPR(ctx, res.PR.ID, nil, state, func(u *store.PRUpdate) {
		if reviewed != "-" {
			u.Set("reviewed_sha", reviewed)
			u.Set("reviewed_at", now.Add(-30*time.Minute))
			u.Set("last_review_id", reviewID)
			u.Set("last_review_event", "COMMENTED")
		}
	}); err != nil {
		t.Fatal(err)
	}
	if reviewed != "-" {
		result := p.result
		if result == "" {
			result = `{"event":"COMMENT","verdict":"non_blocking","findings":{"P3":2}}`
		}
		if _, err := st.CreateRun(ctx, store.Run{PRID: res.PR.ID, Round: 1, Role: store.RoleJudge, Kind: store.RunInitial, TargetSHA: reviewed,
			State: store.RunVerified, Outcome: new("posted"), ReviewID: &reviewID, ReviewEvent: new("COMMENTED"),
			ReviewURL:  new("https://github.com/" + smRepo + "/pull/" + strconv.Itoa(p.n) + "#pullrequestreview-" + strconv.FormatInt(reviewID, 10)),
			ResultJSON: &result, Identity: "talkable-app", ReviewerLogin: "talkable[bot]", PromptText: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	pr, err := st.PRByID(ctx, res.PR.ID)
	if err != nil {
		t.Fatal(err)
	}
	return pr
}

// statusMergeLines are the lines of card from its merge line on: the line
// itself and what follows it up to the state line.
func statusMergeLines(card string) string {
	_, rest, ok := strings.Cut(card, "\n  merge:     ")
	if !ok {
		return ""
	}
	lines, _, _ := strings.Cut(rest, "\n  state:     ")
	return "  merge:     " + lines + "\n"
}

// statusCardTop are the first lines of ref's card, from its title to its
// state: what the merge line stands between.
func statusCardTop(card, ref string) string {
	_, rest, ok := strings.Cut(card, ref+"  ")
	if !ok {
		return card
	}
	lines := strings.SplitN(ref+"  "+rest, "\n", 5)
	return strings.Join(lines[:min(len(lines), 4)], "\n")
}

// `magnum status <pr>` says the merge line of your own PR right after its
// url: the answer to "can I merge?" its status comment leads with on
// GitHub, in the local form (you, not the author; the call's question
// named), from the same facts and with no call to GitHub. The design's ten
// examples read so, each from the registry's rows of that state; --json has
// the line as merge_line. A colleague's PR and a PR GitHub merged have no
// line, and facts of a daemon that stopped ticking are not current, never
// what the registry last held.
func TestStatusOfAPRShowsTheMergeLine(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	put := func(key string, v any) {
		t.Helper()
		s, ok := v.(string)
		if !ok {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			s = string(b)
		}
		if err := st.SetKV(ctx, key, s); err != nil {
			t.Fatal(err)
		}
	}
	put(store.KVDaemonLastTick, store.FormatTime(now.Add(-10*time.Second)))
	put(engine.KVRepoRules(smRepo), engine.RepoRules{Branch: "master", ReadAt: now.Add(-30 * time.Minute), TriedAt: now.Add(-30 * time.Minute),
		Rules: github.BranchRules{Approvals: 1}})
	f := newFixFactory(t, st, d.Layout)

	// 1: the reviewer at work.
	statusMergeSeed(t, st, now, statusMergePR{n: 701, state: store.PRReviewing, reviewed: "-"})
	// 2: the fixer at work.
	fixing := statusMergeSeed(t, st, now, statusMergePR{n: 702, result: `{"event":"COMMENT","verdict":"blocking","findings":{"P1":1,"P2":2,"P3":4}}`})
	put(engine.KVPRFix(fixing.ID), engine.FixState{Cycle: 2, Cap: 5, Phase: engine.FixPhaseFixing, Since: smHead, Head: smHead, By: "autofix",
		StartedAt: now.Add(-10 * time.Minute), Role: "claude-fix"})
	// 3: the re-review of the fixer's push.
	pushed := statusMergeSeed(t, st, now, statusMergePR{n: 703, head: smPushed, state: store.PRReviewing, reviewed: smHead})
	put(engine.KVPRFix(pushed.ID), engine.FixState{Cycle: 2, Cap: 5, Phase: engine.FixPhaseReviewing, Since: smHead, Head: smPushed, By: "autofix",
		StartedAt: now.Add(-10 * time.Minute), Role: "claude-fix"})
	// 4: clean.
	statusMergeSeed(t, st, now, statusMergePR{n: 704})
	// 5: held for your decision, with a reviewer's change request: the factory's loop, which keeps the call's question.
	held := statusMergeSeed(t, st, now, statusMergePR{n: 705, gate: "CHANGES_REQUESTED",
		result: `{"event":"COMMENT","verdict":"non_blocking","findings":{"P2":1,"P3":5}}`})
	f.own(held)
	reports := t.TempDir()
	if err := os.WriteFile(filepath.Join(reports, "review-threads.json"), []byte(`[{"comment_id": 101, "location": "app/a.rb:9"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	const entry = "101 P2 app/a.rb:9: not fixed. The author's call: (a) keep the old rate limit, or (b) use the new one?"
	work := f.work(smRepo, 705, registry.PRWorkHeld, 2, nil)
	f.file(smRepo, 705, "loop.json", map[string]any{"work": work.ID, "by": "autofix", "ended": "needs_you",
		"report": filepath.Join(reports, "fx-fixer.md"),
		"carried": []map[string]any{{"report": filepath.Join(reports, "fx-fixer.md"), "needs_you": []string{entry},
			"details": map[string]any{"101": map[string]any{"question": "Keep the old rate limit, or use the new one?"}}}}})
	// 6: the cap reached, by magnum's own loop.
	capped := statusMergeSeed(t, st, now, statusMergePR{n: 706, state: store.PRNeedsAttention,
		result: `{"event":"COMMENT","verdict":"blocking","findings":{"P2":2,"P3":1}}`})
	if err := st.TransitionPR(ctx, capped.ID, []string{store.PRNeedsAttention}, store.PRNeedsAttention, func(u *store.PRUpdate) {
		u.Set("last_error", "5 fix cycles, 2 findings left: /r/claude-fix.md")
	}); err != nil {
		t.Fatal(err)
	}
	put(engine.KVPRAttention(capped.ID), attention.KindFix)
	// 7: you stopped the loop (the factory's, which records the stop).
	stopped := statusMergeSeed(t, st, now, statusMergePR{n: 707, result: `{"event":"COMMENT","verdict":"blocking","findings":{"P2":1,"P3":3}}`})
	f.own(stopped)
	work = f.work(smRepo, 707, registry.PRWorkIdle, 1, nil)
	f.file(smRepo, 707, "loop.json", map[string]any{"work": work.ID, "by": "autofix", "ended": "stopped"})
	// 8: automatic fixes off.
	off := statusMergeSeed(t, st, now, statusMergePR{n: 708, result: `{"event":"COMMENT","verdict":"blocking","findings":{"P2":2}}`})
	put(engine.KVPRFixOff(off.ID), engine.FixOff{Since: now.Add(-time.Hour), By: "magnum fix --off"})
	// 9: CI red.
	statusMergeSeed(t, st, now, statusMergePR{n: 709, head: smPushed, check: store.CheckFailed})
	// 10: another reviewer.
	statusMergeSeed(t, st, now, statusMergePR{n: 710, gate: "REVIEW_REQUIRED"})

	for _, c := range []struct {
		n    int
		name string
		want string
	}{
		{701, "the reviewer at work", "not yet · magnum reviews a1b2c3d now"},
		{702, "the fixer at work", "not yet · the fixer works on it now (cycle 2 of 5) · 3 problems to fix · 4 optional left"},
		{703, "the re-review of the fixer's push", "not yet · the fixer pushed b2c3d4e and magnum reviews it now (cycle 2 of 5)"},
		{704, "nothing of magnum's left, with no look", "your call · magnum's review has no open problem, CI passed, approved · threads of other reviewers were not checked · 2 optional left"},
		{705, "held for your decision",
			`not yet · waits for you: decide "Keep the old rate limit, or use the new one?" · then a reviewer's change request · 5 optional left`},
		{706, "the cap reached", "not yet · waits for you: the fix loop stopped at its limit of 5 cycles · then 2 problems to fix · 1 optional left"},
		{707, "aborted", "not yet · waits for you: you stopped the fix loop · then 1 problem to fix · 3 optional left"},
		{708, "off", "not yet · waits for you: automatic fixes are off for this PR · then 2 problems to fix · no optional left"},
		{709, "CI red", "not yet · CI failed at b2c3d4e · 2 optional left"},
		{710, "another reviewer", "not yet · waits for a reviewer: GitHub still wants an approval · 2 optional left"},
	} {
		card, js := statusCard(t, d, smRepo+"#"+strconv.Itoa(c.n))
		t.Logf("%d, %s:\n%s", c.n-700, c.name, statusCardTop(card, smRepo+"#"+strconv.Itoa(c.n)))
		url := "  url:       https://github.com/" + smRepo + "/pull/" + strconv.Itoa(c.n) + "\n"
		if want := url + "  merge:     " + c.want + "\n  state:     "; !strings.Contains(card, want) {
			t.Errorf("%s: the card lacks the merge line after its url:\n%swant\n%s\n", c.name, statusMergeLines(card), "  merge:     "+c.want)
		}
		var doc struct {
			Detail struct {
				MergeLine string `json:"merge_line"`
			} `json:"detail"`
		}
		if err := json.Unmarshal([]byte(js), &doc); err != nil || doc.Detail.MergeLine != "merge: "+c.want {
			t.Errorf("%s: --json's merge_line %q (%v), want %q", c.name, doc.Detail.MergeLine, err, "merge: "+c.want)
		}
	}

	statusMergeSeed(t, st, now, statusMergePR{n: 711, author: "alice"})
	statusMergeSeed(t, st, now, statusMergePR{n: 712, ghState: store.GHMerged, state: store.PRClosed})
	for n, name := range map[int]string{711: "a colleague's PR", 712: "a PR GitHub merged"} {
		if card, js := statusCard(t, d, smRepo+"#"+strconv.Itoa(n)); strings.Contains(card, "merge:") || strings.Contains(js, "merge_line") {
			t.Errorf("%s has a merge line:\n%s", name, statusMergeLines(card))
		}
	}

	put(store.KVDaemonLastTick, store.FormatTime(now.Add(-time.Hour))) // magnum's daemon stopped an hour ago
	card, _ := statusCard(t, d, smRepo+"#704")
	if want := "  merge:     not known yet · magnum's facts of this PR are not current\n"; statusMergeLines(card) != want {
		t.Errorf("a daemon that stopped ticking:\n%swant\n%s", statusMergeLines(card), want)
	}
}

// Under the merge line the status card says the look's own word and
// reason, as the board's card does (tui.PROpen.LookLine): why the look
// waits, what the fixer works on, why automatic fixes are off, what needs
// you. An idle look and a stale verdict have no such line; --json has it as
// look.
func TestStatusOfAPRSaysWhyTheLookWaits(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	if err := st.SetKV(ctx, store.KVDaemonLastTick, store.FormatTime(now.Add(-10*time.Second))); err != nil {
		t.Fatal(err)
	}
	pr := statusMergeSeed(t, st, now, statusMergePR{n: 704})
	verdict := func(v engine.OpenVerdict) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(ctx, engine.KVPROpen(pr.ID), string(b)); err != nil {
			t.Fatal(err)
		}
	}
	const merge = "  merge:     your call · magnum's review has no open problem, CI passed, approved · threads of other reviewers were not checked · 2 optional left\n"
	for _, c := range []struct {
		verdict, why, want string
	}{
		{engine.OpenWaits, "CI still runs at a1b2c3d", "             waits: CI still runs at a1b2c3d\n"},
		{engine.OpenFixing, "2 findings of magnum's review to fix", "             fixing: 2 findings of magnum's review to fix\n"},
		{engine.OpenOff, "you turned automatic fixes off for this PR", "             off: you turned automatic fixes off for this PR\n"},
		{engine.OpenNeedsYou, "1 item needs you: 1 thread of a person", "             needs you: 1 item needs you: 1 thread of a person\n"},
		{engine.OpenIdle, "nothing open at a1b2c3d", ""},
	} {
		verdict(engine.OpenVerdict{Verdict: c.verdict, Why: c.why, Head: smHead, At: time.Now().Add(time.Minute)}) // after the row's last write
		card, js := statusCard(t, d, smRepo+"#704")
		if got := statusMergeLines(card); got != merge+c.want {
			t.Errorf("a look that says %s:\n%swant\n%s", c.verdict, got, merge+c.want)
		}
		var doc struct {
			Detail struct {
				Look string `json:"look"`
			} `json:"detail"`
		}
		if err := json.Unmarshal([]byte(js), &doc); err != nil || doc.Detail.Look != strings.TrimSpace(c.want) {
			t.Errorf("a look that says %s: --json's look %q (%v), want %q", c.verdict, doc.Detail.Look, err, strings.TrimSpace(c.want))
		}
	}
	verdict(engine.OpenVerdict{Verdict: engine.OpenWaits, Why: "CI still runs at a1b2c3d", Head: smPushed, At: time.Now().Add(time.Minute)})
	if card, js := statusCard(t, d, smRepo+"#704"); statusMergeLines(card) != merge || strings.Contains(js, `"look"`) {
		t.Errorf("a verdict of another head still gives its reason:\n%s", statusMergeLines(card))
	}
}

// A pause asked of the factory (`magnum pause`, pause.json) reaches the
// merge line of a PR it fixes on both of your screens: a loop the look
// would start starts none until the pause ends, so `magnum status <pr>` and
// the board name no fixer in line and say "automatic fixes are paused"
// instead. With no pause, and after one whose end passed, the fixer waits in
// line, and so does a fix the factory queued already, under a pause too.
// Mutant: the pause not passed to engine.MergeFactory by the card or by the
// board.
func TestThePauseAskedOfTheFactoryReachesTheMergeLine(t *testing.T) {
	_, st, d, now := statusFixture(t)
	ctx := context.Background()
	d.Config.Factory.Fix = config.FactoryFixOn
	d.Config.Pipeline.Autofix = config.AutofixOpen
	f := newFixFactory(t, st, d.Layout)
	pr := statusMergeSeed(t, st, now, statusMergePR{n: 713, result: `{"event":"COMMENT","verdict":"blocking","findings":{"P2":1,"P3":3}}`})
	f.own(pr)
	f.work(smRepo, 713, registry.PRWorkIdle, 1, nil)
	f.file(smRepo, 713, "open.json", fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: "settling: 1 finding waits",
		Head: smHead, At: time.Now().Add(time.Minute), Open: 1})
	// The card reads at the fixture's clock, the board at the wall's: each
	// daemon looked a moment before that.
	lines := func() (card, board, word string) {
		t.Helper()
		lookAt(t, d.Layout, now)
		if err := st.SetKV(ctx, store.KVDaemonLastTick, store.FormatTime(now.Add(-10*time.Second))); err != nil {
			t.Fatal(err)
		}
		out, _ := statusCard(t, d, smRepo+"#713")
		card, _, _ = strings.Cut(statusMergeLines(out), "\n")
		lookAt(t, d.Layout, time.Now())
		if err := st.SetKV(ctx, store.KVDaemonLastTick, store.FormatTime(time.Now())); err != nil {
			t.Fatal(err)
		}
		rows, err := prsRows(ctx, st, d.Config, prsOptions{View: tui.ViewAll, Sort: tui.SortUpdated, Desc: true}, prsSelfLogins(d.Config), d.Layout)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.Number == 713 && r.Open != nil {
				board, word = r.Open.Line, r.Open.Short
			}
		}
		return card, board, word
	}
	const inLine = "not yet · the fixer waits in line · 1 problem to fix · 3 optional left"
	const paused = "not yet · automatic fixes are paused · then 1 problem to fix · 3 optional left"
	pause := func(p factory.Pause) {
		t.Helper()
		if err := factory.WritePause(d.Layout, p.Value()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, want, wantWord string) {
		t.Helper()
		card, board, word := lines()
		if card != "  merge:     "+want {
			t.Errorf("%s: the card says\n%s\nwant\n  merge:     %s", name, card, want)
		}
		if board != "merge: "+want || word != wantWord {
			t.Errorf("%s: the board says %q: %q, want %q: %q", name, word, board, wantWord, "merge: "+want)
		}
	}
	check("no pause", inLine, "fixing 1/3")
	pause(factory.Pause{Generation: 1, Since: now.Add(-time.Hour)})
	check("a pause until `magnum resume`", paused, "paused")
	f.work(smRepo, 713, registry.PRWorkQueued, 1, nil)
	check("a fix queued before the pause", inLine, "fixing 1/3")
	f.work(smRepo, 713, registry.PRWorkIdle, 1, nil)
	if err := factory.RemovePause(d.Layout); err != nil {
		t.Fatal(err)
	}
	pause(factory.Pause{Generation: 2, Since: now.Add(-2 * time.Hour), Until: now.Add(-time.Hour)})
	check("a pause whose end passed", inLine, "fixing 1/3")
}
