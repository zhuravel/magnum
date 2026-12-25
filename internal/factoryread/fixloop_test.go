package factoryread

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/sqlitetest"
	"github.com/zhuravel/magnum/internal/store"
)

// loopRow is a pr_work row of PR number of example/shop (repo, when set) in
// phase at cycle of cap 3, with your opt-out off ("" for none).
func loopRow(repo string, number int, phase string, cycle int, off string) string {
	return `INSERT INTO pr_work (repo, number, phase, phase_at, head, cycle, cap, fix_off, created_at, updated_at) VALUES ('` + repo + `', ` +
		strconv.Itoa(number) + `, '` + phase + `', '2026-11-16T09:00:00Z', 'c3c3c3c3c3', ` + strconv.Itoa(cycle) + `, 3, '` + off +
		`', '2026-11-16T08:00:00Z', '2026-11-16T09:00:00Z')`
}

// loopsLayout is a layout whose factory registry holds the rows the
// statements insert, written by a connection that stays open for the test,
// as the factory daemon's does (fixtureAt).
func loopsLayout(t *testing.T, stmts ...string) paths.Layout {
	t.Helper()
	l := paths.Layout{Home: t.TempDir()}
	fixtureAt(t, l.FactoryDB(), stmts...)
	return l
}

// writeWork writes name in the PR work's folder of PR number of repo in
// layout l: v as JSON, or v itself when it is a string.
func writeWork(t *testing.T, l paths.Layout, repo string, number int, name string, v any) string {
	t.Helper()
	dir := l.FactoryPRWork(repo, number)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, ok := v.(string)
	if !ok {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		b = string(raw)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The board, `magnum status` and the factory screen read the factory's fix
// loop of each PR it fixes from its registry and the PR work's folder, in
// one opening of the registry and one query for every PR asked
// (ReadFixLoops): the phase, cycle, cap and head of pr_work, your opt-out
// (fix_off), the loop's record (loop.json: who started it and when, the
// last report, the calls its fixer left, its end and the attention it
// raised, which the factory raised) and the merge it holds for your y
// (held-merge.json, with held-merge.diff beside it). The repository matches
// in any case; a PR of another repository with the same number, and a PR
// it has no row of, read nothing; a PR not asked for has none of its files
// read.
func TestReadFixLoopsReadsEachPRsLoopInOnePass(t *testing.T) {
	off := `{"since":"2026-11-16T08:30:00Z","by":"magnum fix --off"}`
	l := loopsLayout(t,
		loopRow("example/shop", 1, "fixing", 1, ""), loopRow("example/shop", 2, "local_review", 1, ""),
		loopRow("example/shop", 3, "pushing", 2, ""), loopRow("example/shop", 4, "reviewing", 2, ""),
		loopRow("example/shop", 5, "queued", 2, ""), loopRow("example/shop", 6, "queued", 1, ""),
		loopRow("example/shop", 7, "held", 3, ""), loopRow("example/shop", 8, "idle", 0, off),
		loopRow("example/other", 1, "held", 1, ""), loopRow("example/shop", 20, "fixing", 1, ""))
	started := time.Date(2026, 11, 16, 8, 40, 0, 0, time.UTC)
	report := "/state/reviews/factory-fix/fix/1/c3c3c3c3c3/fx-fixer.md"
	writeWork(t, l, "example/shop", 1, "loop.json", map[string]any{"work": 1, "started_at": started, "by": "magnum fix", "runs": 4,
		"report": report, "needs_you": []string{"2101 P2 app/a.rb:3: not fixed. keep it?"}, "answered": []string{"2101"},
		"carried": []fixwork.FixCarry{{Report: "/r/1.md", NeedsYou: []string{"2100 P1 app/b.rb:1: not fixed."}}}, "others_unread": "not read (HTTP 502)",
		"counts": map[string]int{"by_hand": 1}, "spans": []map[string]any{{"from": started}},
		"local_defaults": []fixwork.LocalDefault{{ID: "F1", Priority: "P2", Place: "app/a.rb:19", Report: report, At: started}}})
	why := "fix: 3 fix cycles, 2 findings left: " + report
	attentionAt := started.Add(time.Hour)
	writeWork(t, l, "example/shop", 7, "loop.json", map[string]any{"work": 7, "started_at": started, "by": "autofix", "ended": "capped",
		"attention": map[string]any{"why": why, "cause": "capped", "request": 41, "at": attentionAt, "answered": attentionAt.Add(time.Minute),
			"refused": "magnum's own attention stands"}})
	held := fixwork.HeldMerge{Repo: "example/shop", Number: 7, Merge: strings.Repeat("d3", 20), Head: strings.Repeat("ab", 20), Base: "master",
		Tip: strings.Repeat("c0", 20), Workflows: []string{".github/workflows/ci.yml"}, Diff: "/elsewhere/held-merge.diff", Attention: "merge ready"}
	writeWork(t, l, "example/shop", 7, "held-merge.json", held)
	diff := writeWork(t, l, "example/shop", 7, fixwork.HeldMergeFile, "Held merge d3d3d3d…\n")
	writeWork(t, l, "example/shop", 20, "loop.json", "{ not read") // never asked: never read

	var prs []PR
	for n := 1; n <= 9; n++ {
		prs = append(prs, PR{Repo: "Example/Shop", Number: n})
	}
	loops, err := ReadFixLoops(context.Background(), l, prs)
	if err != nil {
		t.Fatal(err)
	}
	if loops.Len() != 8 {
		t.Errorf("ReadFixLoops read %d loops, want the 8 rows of example/shop asked for", loops.Len())
	}
	for _, tc := range []struct {
		n                     int
		phase                 string
		cycle                 int
		busy, running, queued bool
		doing, short          string
	}{
		{1, "fixing", 1, true, true, false, "", "fixing 1/3 · fx-fixer"},
		{2, "local_review", 1, true, true, false, "local review", "fixing 1/3 · local review"},
		{3, "pushing", 2, true, true, false, "pushing", "fixing 2/3 · pushing"},
		{4, "reviewing", 2, false, true, false, "", ""},
		{5, "queued", 2, false, true, false, "waits in line", ""},
		{6, "queued", 1, false, false, true, "", ""},
		{7, "held", 3, false, false, false, "", ""},
		{8, "idle", 0, false, false, false, "", ""},
	} {
		got, ok := loops.Of("example/SHOP", tc.n)
		if !ok {
			t.Errorf("#%d: no loop", tc.n)
			continue
		}
		if got.Work == 0 || got.Phase != tc.phase || got.Cycle != tc.cycle || got.Cap != 3 || got.Busy() != tc.busy || got.Running() != tc.running ||
			got.Queued() != tc.queued || got.Doing() != tc.doing || got.Short("fx-fixer") != tc.short || got.PhaseAt.IsZero() {
			t.Errorf("#%d: %+v (busy %v, running %v, queued %v, doing %q, short %q); want phase %s, cycle %d, busy %v, running %v, queued %v, "+
				"doing %q, short %q", tc.n, got, got.Busy(), got.Running(), got.Queued(), got.Doing(), got.Short("fx-fixer"), tc.phase, tc.cycle,
				tc.busy, tc.running, tc.queued, tc.doing, tc.short)
		}
	}
	if got, _ := loops.Of("example/shop", 2); got.Short("") != "fixing 1/3 · local review" {
		t.Errorf("a local round's cell names it whatever the role: %q", got.Short(""))
	}
	if got, _ := loops.Of("example/shop", 1); got.Short("") != "fixing 1/3" {
		t.Errorf("a fixer with no role named: %q, want fixing 1/3", got.Short(""))
	}
	one, _ := loops.Of("example/shop", 1)
	if one.Head != "c3c3c3c3c3" || !one.StartedAt.Equal(started) || one.By != "magnum fix" || one.Report != report ||
		!slices.Equal(one.NeedsYou, []string{"2101 P2 app/a.rb:3: not fixed. keep it?"}) || !slices.Equal(one.Answered, []string{"2101"}) ||
		len(one.Carried) != 1 || one.OthersUnread != "not read (HTTP 502)" || one.Off != nil || one.Attention != nil || one.Unread != "" ||
		len(one.LocalDefaults) != 1 || one.LocalDefaults[0].ID != "F1" || one.LocalDefaults[0].Report != report {
		t.Errorf("#1's loop: %+v", one)
	}
	if st := one.State("fx-fixer"); st.Cycle != 1 || st.Cap != 3 || st.Phase != "fixing" || st.Role != "fx-fixer" || st.Report != report ||
		st.By != "magnum fix" || !st.StartedAt.Equal(started) || len(st.NeedsYou) != 1 || len(st.Carried) != 1 || st.OthersUnread == "" {
		t.Errorf("#1's loop as magnum's row: %+v", st)
	}
	seven, _ := loops.Of("example/shop", 7)
	if a := seven.Attention; seven.Ended != "capped" || a == nil || a.Why != why || a.Cause != "capped" || !a.At.Equal(attentionAt) ||
		a.Answered.IsZero() || a.Refused != "magnum's own attention stands" || !a.Lifted.IsZero() {
		t.Errorf("#7's end: %q, attention %+v", seven.Ended, seven.Attention)
	}
	if seven.HeldMerge == nil || seven.HeldMerge.Merge != held.Merge || seven.HeldDiff != diff {
		t.Errorf("#7's held merge: %+v, diff %q; want the record and %s (never the path the record names)", seven.HeldMerge, seven.HeldDiff, diff)
	}
	if eight, _ := loops.Of("example/shop", 8); eight.Off == nil || eight.Off.By != "magnum fix --off" || eight.Off.Since.IsZero() {
		t.Errorf("#8's opt-out: %+v", eight.Off)
	}
	if _, ok := loops.Of("example/shop", 9); ok {
		t.Error("#9 has no row, and reads a loop")
	}
	if _, ok := loops.Of("example/other", 1); ok {
		t.Error("example/other#1 was not asked for, and reads a loop")
	}
}

// A screen that asks for loops in several passes of one refresh (the
// factory screen's frame: its tasks' PRs, then yours) reads every row in
// one opening of the registry (ReadEveryFixLoop), and the PR work's folder
// of a loop only once it is asked for: a loop never asked for has no file
// of its folder read, and one asked twice is read once.
func TestEveryFixLoopReadsAFolderOnlyWhenItsLoopIsAskedFor(t *testing.T) {
	l := loopsLayout(t, loopRow("example/shop", 1, "fixing", 1, ""), loopRow("example/shop", 2, "fixing", 1, ""),
		loopRow("example/other", 3, "held", 1, ""))
	writeWork(t, l, "example/shop", 1, "loop.json", map[string]any{"work": 1, "by": "magnum fix"})
	writeWork(t, l, "example/shop", 2, "loop.json", "{ not read")
	loops, err := ReadEveryFixLoop(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	if loops.Len() != 3 {
		t.Fatalf("every row: %d, want 3", loops.Len())
	}
	if one, ok := loops.Of("example/shop", 1); !ok || one.By != "magnum fix" {
		t.Errorf("#1: %+v, %v", one, ok)
	}
	if loops.read[PR{"example/shop", 2}.key()] || loops.read[PR{"example/other", 3}.key()] {
		t.Errorf("folders read before their loops were asked for: %v", loops.read)
	}
	writeWork(t, l, "example/shop", 1, "loop.json", map[string]any{"work": 1, "by": "autofix"})
	if one, _ := loops.Of("example/shop", 1); one.By != "magnum fix" {
		t.Errorf("#1 asked again read its folder again: %+v", one)
	}
	if two, _ := loops.Of("example/shop", 2); two.Unread == "" {
		t.Errorf("#2, asked: %+v; want its record's words", two)
	}
}

// The cycle at work says what it did to its fixer's conversation and that
// its settle confirms the push while GitHub does not answer, from its
// turn's record (turn.json, of the loop's cycle alone: an earlier cycle's
// says nothing), in magnum's words ("fixing 1/3 · confirming b2b2b2b"); and
// a fix the factory holds in line says when it starts in its verdict's
// words (open.json: "a fix is queued: it starts …"), else "at the
// factory's next tick", the verdict's own words when it names no hold.
func TestAFixLoopReadsItsTurnAndWhenItsQueuedFixStarts(t *testing.T) {
	l := loopsLayout(t, loopRow("example/shop", 1, "pushing", 1, ""), loopRow("example/shop", 2, "fixing", 2, ""),
		loopRow("example/shop", 3, "queued", 1, ""), loopRow("example/shop", 4, "queued", 1, ""), loopRow("example/shop", 5, "queued", 1, ""))
	since := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	writeWork(t, l, "example/shop", 1, "turn.json", map[string]any{"work": 1, "cycle": 1, "run": "r-1", "context": "compacted 82% → 31%",
		"confirm": fixwork.FixConfirm{Head: strings.Repeat("b2", 20), Since: since}})
	writeWork(t, l, "example/shop", 2, "turn.json", map[string]any{"work": 2, "cycle": 1, "context": "compacted 82% → 31%",
		"confirm": fixwork.FixConfirm{Head: strings.Repeat("b2", 20), Since: since}})
	when := "when one of 2 fix loops is free (2 of [factory] fix_max_active = 2 are at work)"
	writeWork(t, l, "example/shop", 3, "open.json", fixwork.OpenVerdict{Verdict: fixwork.OpenWaits, Why: fixwork.QueuedFixWords + when, Head: "c3c3c3c3c3", At: since})
	writeWork(t, l, "example/shop", 4, "open.json", fixwork.OpenVerdict{Verdict: fixwork.OpenIdle, Why: "nothing open at c3c3c3c", Head: "c3c3c3c3c3", At: since})
	loops, err := ReadFixLoops(context.Background(), l, []PR{{"example/shop", 1}, {"example/shop", 2}, {"example/shop", 3}, {"example/shop", 4},
		{"example/shop", 5}})
	if err != nil {
		t.Fatal(err)
	}
	one, _ := loops.Of("example/shop", 1)
	if one.Context != "compacted 82% → 31%" || one.Confirm == nil || one.Short("fx-fixer") != "fixing 1/3 · confirming b2b2b2b" {
		t.Errorf("#1: context %q, confirm %+v, cell %q", one.Context, one.Confirm, one.Short("fx-fixer"))
	}
	if st := one.State("fx-fixer"); st.Context != one.Context || st.Confirm == nil ||
		st.Confirming() != "confirming the push of b2b2b2b (GitHub does not answer)" {
		t.Errorf("#1 as magnum's row: %+v", st)
	}
	if two, _ := loops.Of("example/shop", 2); two.Context != "" || two.Confirm != nil || two.Short("fx-fixer") != "fixing 2/3 · fx-fixer" {
		t.Errorf("#2, its turn record of cycle 1 at cycle 2: %+v", two)
	}
	for n, want := range map[int]string{1: "", 3: when, 4: fixwork.QueuedFixNextTick, 5: fixwork.QueuedFixNextTick} {
		if got, _ := loops.Of("example/shop", n); got.Starts() != want {
			t.Errorf("#%d starts %q, want %q", n, got.Starts(), want)
		}
	}
}

// An attention the factory kept itself at a loop's end, on an ineligible
// PR of a manual repository whose row in magnum's registry takes none of
// the factory's (the factory's fix_manual.go: keptHead), reads with the
// head it was kept at (FixAttention.Kept), which the board, the factory
// screen and `magnum fix --done` go by; one raised on magnum's row keeps
// none. Mutant: the record's kept not read.
func TestAFixLoopReadsTheHeadItsKeptAttentionWasKeptAt(t *testing.T) {
	l := loopsLayout(t, loopRow("example/shop", 7, "held", 1, ""), loopRow("example/shop", 8, "held", 1, ""))
	at := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	why := "fix: the fixer of the loop on example/shop#7 failed (its run ended with no report): `magnum fix example/shop#7` starts a new loop"
	writeWork(t, l, "example/shop", 7, "loop.json", map[string]any{"work": 7, "ended": "failed",
		"attention": map[string]any{"why": why, "cause": "failed", "at": at, "kept": "c3c3c3c3c3"}})
	writeWork(t, l, "example/shop", 8, "loop.json", map[string]any{"work": 8, "ended": "failed",
		"attention": map[string]any{"why": why, "cause": "failed", "at": at, "request": 41}})
	loops, err := ReadFixLoops(context.Background(), l, []PR{{"example/shop", 7}, {"example/shop", 8}})
	if err != nil {
		t.Fatal(err)
	}
	if seven, _ := loops.Of("example/shop", 7); seven.Attention == nil || seven.Attention.Kept != "c3c3c3c3c3" || seven.Attention.Why != why {
		t.Errorf("#7's attention %+v, want it kept at c3c3c3c3c3", seven.Attention)
	}
	if eight, _ := loops.Of("example/shop", 8); eight.Attention == nil || eight.Attention.Kept != "" {
		t.Errorf("#8's attention %+v, want one raised on magnum's row: kept nowhere", eight.Attention)
	}
}

// The backoff after a loop's failed starts reads from the PR work's ledger
// with the run of its class (FixLoop.Look.StartFail), which the factory
// screen puts in NEEDS YOU once it waits on you; a ledger without one reads
// none. Your stop's hold reads beside it (FixLoop.Look.Stopped), which the
// wait names in place of a next try. Mutant: the ledger's start_fail, or
// its stopped, not read.
func TestAFixLoopReadsTheBackoffOfItsFailedStarts(t *testing.T) {
	ledger := `{"start_fail":{"head":"c3c3c3c3c3","fails":4,"cause":"its copy's databases could not be reset","at":"2026-11-16T09:00:00Z",` +
		`"next":"2026-11-16T09:40:00Z","run":3,"since":"2026-11-16T08:20:00Z","line":"claim factory4: reset_db failed"},` +
		`"stopped":{"head":"c3c3c3c3c3","at":"2026-11-16T09:10:00Z"}}`
	l := loopsLayout(t, loopRow("example/shop", 7, "idle", 0, ""), loopRow("example/shop", 8, "idle", 0, ""),
		`UPDATE pr_work SET ledger_json = '`+strings.ReplaceAll(ledger, "'", "''")+`' WHERE number = 7`)
	loops, err := ReadFixLoops(context.Background(), l, []PR{{"example/shop", 7}, {"example/shop", 8}})
	if err != nil {
		t.Fatal(err)
	}
	seven, _ := loops.Of("example/shop", 7)
	if f := seven.Look.StartFail; f == nil || f.Run != 3 || f.Fails != 4 || f.Cause != "its copy's databases could not be reset" ||
		f.Line != "claim factory4: reset_db failed" || !f.OnYou("c3c3c3c3c3") {
		t.Errorf("#7's backoff %+v, want the run of 3 that waits on you", f)
	}
	if s := seven.Look.Stopped; !s.Holds("c3c3c3c3c3", time.Time{}) {
		t.Errorf("#7's stop %+v, want your stop's hold of its head", s)
	}
	if eight, _ := loops.Of("example/shop", 8); eight.Look.StartFail != nil {
		t.Errorf("#8's backoff %+v, want none", eight.Look.StartFail)
	}
}

// The commits the factory kept of a PR's fix checkout read from the PR
// work's ledger (FixLoop.Look.Kept), which the PR's card names with the git
// command that takes them; a ledger without one reads none. Mutant: the
// ledger's kept not read.
func TestAFixLoopReadsTheCommitsTheFactoryKept(t *testing.T) {
	sha := strings.Repeat("c3", 20)
	ledger := `{"kept":[{"ref":"refs/magnum/factory-kept/7/` + sha + `","sha":"` + sha + `","commits":1,"clone":"/srv/clones/shop",` +
		`"at":"2026-11-16T09:10:00Z"}]}`
	l := loopsLayout(t, loopRow("example/shop", 7, "idle", 0, ""), loopRow("example/shop", 8, "idle", 0, ""),
		`UPDATE pr_work SET ledger_json = '`+ledger+`' WHERE number = 7`)
	loops, err := ReadFixLoops(context.Background(), l, []PR{{"example/shop", 7}, {"example/shop", 8}})
	if err != nil {
		t.Fatal(err)
	}
	seven, _ := loops.Of("example/shop", 7)
	want := fixwork.KeptCommit{Ref: "refs/magnum/factory-kept/7/" + sha, SHA: sha, Commits: 1, Clone: "/srv/clones/shop",
		At: time.Date(2026, 11, 16, 9, 10, 0, 0, time.UTC)}
	if len(seven.Look.Kept) != 1 || seven.Look.Kept[0] != want {
		t.Errorf("#7's kept commits %+v, want %+v", seven.Look.Kept, want)
	}
	if eight, _ := loops.Of("example/shop", 8); len(eight.Look.Kept) != 0 {
		t.Errorf("#8's kept commits %+v, want none", eight.Look.Kept)
	}
}

// What autofix = "own" last decided on a review of magnum's reads from the
// PR work's folder (FixLoop.Autofix, autofix.json): the review it queued a
// loop on, with when, and the one it refuses for good with its reason, which the merge
// line reads so that it names no fixer in line for that review. A PR with no
// record, and one whose record is no JSON, read none: an unread decision
// decides nothing. Mutant: the record not read.
func TestAFixLoopReadsWhatAutofixOwnDecided(t *testing.T) {
	l := loopsLayout(t, loopRow("example/shop", 7, "idle", 0, ""), loopRow("example/shop", 8, "idle", 0, ""),
		loopRow("example/shop", 9, "idle", 0, ""), loopRow("example/shop", 10, "queued", 1, ""))
	writeWork(t, l, "example/shop", 7, AutofixFile, `{"review":"r-1","refused":"r-2","why":"own_push","at":"2026-11-16T09:10:00Z"}`)
	writeWork(t, l, "example/shop", 9, AutofixFile, "{ not json")
	writeWork(t, l, "example/shop", 10, AutofixFile, `{"review":"r-3","at":"2026-11-16T09:10:00Z"}`)
	loops, err := ReadFixLoops(context.Background(), l, []PR{{"example/shop", 7}, {"example/shop", 8}, {"example/shop", 9}, {"example/shop", 10}})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 16, 9, 10, 0, 0, time.UTC)
	seven, _ := loops.Of("example/shop", 7)
	if want := (Autofix{Review: "r-1", At: at, Refused: "r-2", Why: AutofixOwnPush}); seven.Autofix != want {
		t.Errorf("#7's autofix decision %+v, want %+v", seven.Autofix, want)
	}
	for _, n := range []int{8, 9} {
		if got, _ := loops.Of("example/shop", n); got.Autofix != (Autofix{}) || got.Unread != "" {
			t.Errorf("#%d: autofix decision %+v, unread %q; want none", n, got.Autofix, got.Unread)
		}
	}
	if ten, _ := loops.Of("example/shop", 10); ten.Autofix != (Autofix{Review: "r-3", At: at}) {
		t.Errorf("#10, a review it queued a loop on: %+v, want the review and no refusal", ten.Autofix)
	}
	if AutofixOwnPush != "own_push" || AutofixNoFixer != "no_fixer" || AutofixFile != "autofix.json" {
		t.Error("the record's words and name are the factory's on disk: a rename orphans every record written before it")
	}
}

// A kept attention stands while its loop is held for you with it and it is
// not lifted (FixLoop.KeptAttention), in the words magnum would store
// (fixwork.AttentionMessage), which `magnum fix --done` and d send as the
// one you saw; one raised on magnum's row, one lifted and one of a loop no
// longer held stand for none.
func TestAKeptAttentionStandsWhileItsLoopIsHeldForYouAndNotLifted(t *testing.T) {
	why := "the fixer of the loop on example/shop#7 failed (its run ended with no report)"
	kept := FixLoop{Phase: "held", Attention: &FixAttention{Why: why, Cause: "failed", Kept: "c3c3c3c3c3"}}
	if got, want := kept.KeptAttention(), fixwork.AttentionMessage(why); got != want || !strings.HasPrefix(got, "fix: ") {
		t.Errorf("a kept attention of a held loop: %q, want %q", got, want)
	}
	raised := kept
	raised.Attention = &FixAttention{Why: why, Cause: "failed"}
	lifted := kept
	lifted.Attention = &FixAttention{Why: why, Cause: "failed", Kept: "c3c3c3c3c3", Lifted: time.Now()}
	queued := kept
	queued.Phase = "queued"
	for name, l := range map[string]FixLoop{"raised on magnum's row": raised, "lifted": lifted, "a fix in line": queued, "none": {Phase: "held"}} {
		if got := l.KeptAttention(); got != "" {
			t.Errorf("%s: %q, want none", name, got)
		}
	}
}

// What of a PR's loop does not read is said in words beside what does: a
// loop record that is no JSON keeps the phase, the cycle and the opt-out of
// the registry's row (Unread names the record), a held merge whose record
// does not parse holds nothing, and a held-merge.diff that is a link or is
// missing names no diff (e would follow it out of the folder). An opt-out
// whose value does not parse is still one, as magnum reads its own.
func TestAFixLoopThatDoesNotReadSaysSo(t *testing.T) {
	l := loopsLayout(t, loopRow("example/shop", 1, "fixing", 1, "{"), loopRow("example/shop", 2, "held", 1, ""),
		loopRow("example/shop", 3, "held", 1, ""), loopRow("example/shop", 4, "held", 1, ""))
	writeWork(t, l, "example/shop", 1, "loop.json", "{ not json")
	held := fixwork.HeldMerge{Repo: "example/shop", Number: 2, Merge: strings.Repeat("d3", 20), Head: strings.Repeat("ab", 20), Base: "master",
		Tip: strings.Repeat("c0", 20)}
	writeWork(t, l, "example/shop", 2, "held-merge.json", "{ not json")
	writeWork(t, l, "example/shop", 2, fixwork.HeldMergeFile, "x\n")
	writeWork(t, l, "example/shop", 3, "held-merge.json", held)
	outside := filepath.Join(t.TempDir(), "held-merge.diff")
	if err := os.WriteFile(outside, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(l.FactoryPRWork("example/shop", 3), fixwork.HeldMergeFile)); err != nil {
		t.Fatal(err)
	}
	writeWork(t, l, "example/shop", 4, "held-merge.json", held) // no diff
	loops, err := ReadFixLoops(context.Background(), l, []PR{{"example/shop", 1}, {"example/shop", 2}, {"example/shop", 3}, {"example/shop", 4}})
	if err != nil {
		t.Fatal(err)
	}
	one, _ := loops.Of("example/shop", 1)
	if one.Phase != "fixing" || one.Cycle != 1 || one.Off == nil || !strings.Contains(one.Unread, "loop.json") || one.Report != "" {
		t.Errorf("#1, its loop record no JSON: %+v; want the row's facts and words that its record does not read", one)
	}
	for _, n := range []int{2, 3, 4} {
		if got, _ := loops.Of("example/shop", n); got.HeldDiff != "" || got.Unread != "" {
			t.Errorf("#%d: held diff %q, unread %q; want none", n, got.HeldDiff, got.Unread)
		}
	}
	if three, _ := loops.Of("example/shop", 3); three.HeldMerge == nil {
		t.Error("#3: its held merge's record reads, and no held merge is named")
	}
}

// The factory's registry is opened read only, never created and never
// migrated: a registry that does not exist reads no loop and stays absent,
// one older than the PR work table (schema 8) reads none and keeps every
// byte and its schema, and the reads of a live registry change neither its
// file nor its WAL nor the PR work's files. A file that is no registry is
// an error, which the caller says in words.
func TestReadFixLoopsWritesNothingAndNeverMigrates(t *testing.T) {
	ctx := context.Background()
	missing := paths.Layout{Home: t.TempDir()}
	if got, err := ReadFixLoops(ctx, missing, []PR{{"example/shop", 1}}); err != nil || got.Len() != 0 {
		t.Errorf("no registry: %+v, %v; want none", got, err)
	}
	if _, err := os.Stat(missing.FactoryDB()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the read created the registry: %v", err)
	}

	l := loopsLayout(t, loopRow("example/shop", 1, "fixing", 1, ""))
	loop := writeWork(t, l, "example/shop", 1, "loop.json", map[string]any{"work": 1, "by": "magnum fix"})
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return b
	}
	db, wal, rec := read(l.FactoryDB()), read(l.FactoryDB()+"-wal"), read(loop)
	if len(wal) == 0 {
		t.Fatal("the fixture has no WAL: the test proves nothing")
	}
	for range 3 {
		got, err := ReadFixLoops(ctx, l, []PR{{"example/shop", 1}})
		if err != nil || got.Len() != 1 {
			t.Fatalf("ReadFixLoops = %+v, %v", got, err)
		}
		if one, _ := got.Of("example/shop", 1); one.By != "magnum fix" {
			t.Fatalf("the loop's record was not read: %+v", one)
		}
		if every, err := ReadEveryFixLoop(ctx, l); err != nil || every.Len() != 1 {
			t.Fatalf("ReadEveryFixLoop = %+v, %v", every, err)
		}
	}
	if !bytes.Equal(read(l.FactoryDB()), db) || !bytes.Equal(read(l.FactoryDB()+"-wal"), wal) || !bytes.Equal(read(loop), rec) {
		t.Error("the reads changed the registry, its WAL or the loop's record")
	}

	old := paths.Layout{Home: t.TempDir()}
	olderRegistry(t, old.FactoryDB(), 8)
	before := read(old.FactoryDB())
	if got, err := ReadFixLoops(ctx, old, []PR{{"example/shop", 1}}); err != nil || got.Len() != 0 {
		t.Errorf("a registry at schema 8: %+v, %v; want none", got, err)
	}
	if !bytes.Equal(read(old.FactoryDB()), before) {
		t.Error("the read changed the older registry")
	}
	if v := userVersion(t, old.FactoryDB()); v != 8 {
		t.Errorf("the older registry is at schema %d after the read, want 8", v)
	}

	bad := paths.Layout{Home: t.TempDir()}
	if err := os.MkdirAll(filepath.Dir(bad.FactoryDB()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad.FactoryDB(), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadFixLoops(ctx, bad, []PR{{"example/shop", 1}}); err == nil {
		t.Errorf("a file that is no registry: %+v, want an error", got)
	} else if w := Unreadable(err); !strings.HasPrefix(w, "the factory fixes this PR, and its fix loop cannot be read (") {
		t.Errorf("Unreadable = %q", w)
	}
	if got, err := ReadFixLoops(ctx, l, nil); err != nil || got.Len() != 0 {
		t.Errorf("no PR asked: %+v, %v; want none", got, err)
	}
}

// A factory of another build than the CLI's (between `make build` and
// `magnum factory install`) may lack a column the reader names: the reader
// asks only for the columns its registry has, and a PR's loop then has that
// field empty, never an error that would blank every PR the factory fixes.
func TestAFixLoopRegistryWithoutAColumnLeavesThatFieldEmpty(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	if err := os.MkdirAll(filepath.Dir(l.FactoryDB()), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", l.FactoryDB()+"?"+sqlitetest.FastFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE pr_work (id INTEGER PRIMARY KEY, repo TEXT NOT NULL, number INTEGER NOT NULL, phase TEXT NOT NULL, cycle INTEGER NOT NULL,
			cap INTEGER NOT NULL)`,
		`INSERT INTO pr_work (repo, number, phase, cycle, cap) VALUES ('example/shop', 1, 'fixing', 2, 3)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	loops, err := ReadFixLoops(context.Background(), l, []PR{{"example/shop", 1}})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := loops.Of("example/shop", 1)
	if !ok || got.Phase != "fixing" || got.Cycle != 2 || got.Cap != 3 || got.Head != "" || got.Off != nil || !got.PhaseAt.IsZero() ||
		got.Short("fx-fixer") != "fixing 2/3 · fx-fixer" {
		t.Errorf("a registry without fix_off, head and phase_at: %+v, %v; want the loop with those empty", got, ok)
	}
}

// userVersion is the schema version of the registry at path.
func userVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// olderRegistry writes at path a factory registry at schema n.
func olderRegistry(t *testing.T, path string, n int) {
	t.Helper()
	ms, err := store.LoadMigrations(os.DirFS(filepath.Join("..", "factory", "registry")), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path+"?"+sqlitetest.FastFile)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, _, err := store.ApplyMigrations(context.Background(), db, ms[:n], nil); err != nil {
		t.Fatal(err)
	}
}
