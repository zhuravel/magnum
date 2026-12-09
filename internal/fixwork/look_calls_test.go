package fixwork

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The fixtures of the look's calls: magnum's thread 5000 on PR #2, whose P2
// finding the fixer left you as the author's call (in the live trial's
// shape, words of the test's own), and the raise that names it.
const (
	callThread = 5000
	callURL    = prPage + "#discussion_r5000"
	callEntry  = "5000 P2 app/jobs/import.rb:12: not fixed. The author's call: " + fixerChoice
)

// callAt is when the fixer's run that left the call ended.
var callAt = time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)

// raisedLedger is a ledger whose raise names callThread, with calls.
func raisedLedger(calls ...LookCall) Ledger {
	msg := attention.LookRaiseText(1, []string{callURL})
	return Ledger{Raised: []string{"rthread:5000"}, RaisedMsg: msg, LookCalls: calls,
		Read: LedgerRead{Mine: []MagnumThread{{RootID: callThread, URL: callURL, ReviewID: 101, LatestID: callThread}}}}
}

// The call of a raised thread is the newest report made at or before the
// raise whose "## Needs you" names the thread, dated by its run's end, else
// by its file's time, and kept only as an author's call with options; the
// words are cleaned and cut.
func TestALookCallComesFromTheNewestReportThatNamesTheThread(t *testing.T) {
	raised := callAt.Add(time.Hour)
	older := CallReport{Path: "/r/old.md", NeedsYou: []string{"5000 P2 app/jobs/import.rb:12: not fixed. The author's call: (a) keep, or (b) move?"},
		Ended: callAt.Add(-time.Hour)}
	call := CallReport{Path: "/r/call.md", NeedsYou: []string{"4999 description: not fixed. the title", callEntry}, Ended: callAt}
	other := CallReport{Path: "/r/other.md", NeedsYou: []string{"5001 P2 app/a.rb:1: not fixed. The author's call: (a) x, or (b) y?"},
		Ended: callAt.Add(10 * time.Minute)}
	want := LookCall{Thread: callThread, URL: callURL, Report: "/r/call.md", At: callAt, Dated: LookCallRunEnd, Entry: callEntry,
		Options: EntryOptions(callEntry)}
	if got, ok := LookCallOf(callThread, callURL, []CallReport{call, older, other}, raised); !ok || !reflect.DeepEqual(got, want) {
		t.Errorf("the call = %+v, %v; want the newest report's %+v", got, ok, want)
	}
	for _, tc := range []struct {
		name    string
		reports []CallReport
		want    LookCall
		ok      bool
	}{
		{"its file's time without a run's end", []CallReport{{Path: "/r/call.md", NeedsYou: []string{callEntry}, Written: callAt}},
			LookCall{Thread: callThread, URL: callURL, Report: "/r/call.md", At: callAt, Dated: LookCallFileTime, Entry: callEntry,
				Options: EntryOptions(callEntry)}, true},
		{"a report made after the raise", []CallReport{older, {Path: "/r/late.md", NeedsYou: []string{callEntry}, Ended: raised.Add(time.Minute)}},
			LookCall{Thread: callThread, URL: callURL, Report: "/r/old.md", At: older.Ended, Dated: LookCallRunEnd, Entry: older.NeedsYou[0],
				Options: EntryOptions(older.NeedsYou[0])}, true},
		{"a newer report that names it with no options", []CallReport{call, {Path: "/r/new.md", Ended: callAt.Add(time.Minute),
			NeedsYou: []string{"5000 P2 app/jobs/import.rb:12: not fixed. declined: (a) costs a query and (b) adds none"}}}, LookCall{}, false},
		{"an author's call with no options", []CallReport{{Path: "/r/call.md", Ended: callAt,
			NeedsYou: []string{"5000 P2 app/jobs/import.rb:12: not fixed. The author's call: keep the import, or move it?"}}}, LookCall{}, false},
		{"a fix the fixer did not answer", []CallReport{{Path: "/r/call.md", Ended: callAt,
			NeedsYou: []string{"5000 P2 app/jobs/import.rb:12: fixed in 1a2b3c4. The author's call: (a) x, or (b) y?"}}}, LookCall{}, false},
		{"no report names it", []CallReport{other}, LookCall{}, false},
		{"no time", []CallReport{{Path: "/r/call.md", NeedsYou: []string{callEntry}}}, LookCall{}, false},
	} {
		if got, ok := LookCallOf(callThread, callURL, tc.reports, raised); ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v, %v; want %+v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	// The words after the options' sentence are cut; the options are whole.
	inline := "5000 P2 app/jobs/import.rb:12: not fixed. The author's call: (a)\x1b[31m keep the import, or (b) move it? "
	dirty := CallReport{Path: "/r/call.md", Ended: callAt, NeedsYou: []string{inline + strings.Repeat("z", 2100)}}
	if got, ok := LookCallOf(callThread, callURL, []CallReport{dirty}, raised); !ok || strings.Contains(got.Entry, "\x1b") ||
		len([]rune(got.Entry)) != lookCallMax || !strings.HasSuffix(got.Entry, "…") {
		t.Errorf("the dirty call = %q, %v; want its words cleaned and cut at %d runes", got.Entry, ok, lookCallMax)
	}
	// A last option past callOptionMax runes is no whole option: the call
	// offers none, and the look records none (EntryOptions).
	long := CallReport{Path: "/r/call.md", Ended: callAt, NeedsYou: []string{callEntry + " " + strings.Repeat("z", 2100)}}
	if got, ok := LookCallOf(callThread, callURL, []CallReport{long}, raised); ok {
		t.Errorf("a call whose last option runs past the bound = %q, want none", got.Entry)
	}
}

// An author's call whose entry names no options the parse can read is a
// look call when its report's block for the thread holds its bounds: the
// block stands on its own (CallDetailFor), and the call keeps it as its
// detail with no options of its entry's. A declined finding's block, and
// an author's call without a block, record none.
func TestALookCallWithoutOptionsStandsOnItsBlock(t *testing.T) {
	raised := callAt.Add(time.Hour)
	words := "5000 P2 app/jobs/import.rb:12: not fixed. The author's call: option one keeps the import. Option two moves it."
	declined := "5000 P2 app/jobs/import.rb:12: not fixed. it needs a migration"
	details := map[string]CallDetail{"5000": detailWant()}
	r := CallReport{Path: "/r/call.md", Ended: callAt, NeedsYou: []string{words}, Details: details}
	got, ok := LookCallOf(callThread, callURL, []CallReport{r}, raised)
	if !ok || got.Detail == nil || !reflect.DeepEqual(*got.Detail, detailWant()) || got.Options != nil || got.Offers() != nil {
		t.Errorf("an author's call without options, its block whole: %+v, %v; want it with its block and no options", got, ok)
	}
	for name, r := range map[string]CallReport{
		"a declined finding with a block": {Path: "/r/call.md", Ended: callAt, NeedsYou: []string{declined}, Details: details},
		"no block":                        {Path: "/r/call.md", Ended: callAt, NeedsYou: []string{words}},
	} {
		if got, ok := LookCallOf(callThread, callURL, []CallReport{r}, raised); ok {
			t.Errorf("%s: %+v, want none", name, got)
		}
	}
}

// A look call whose entry runs past its cut keeps its options whole: they
// are read from the whole entry, before the cut, and kept beside it
// (LookCall.Options), so the look records the call (the review of
// 05fdddab, P2-2: an entry of 2429 runes in the live shape, each of its
// three options whole and under callOptionMax).
func TestALookCallWhoseEntryPassesItsCutKeepsItsOptionsWhole(t *testing.T) {
	a := "(a) Keep the nightly import as the one source. " + strings.Repeat("It runs at two and holds the lock. ", 25)
	b := "(b) Move the import into the hourly job. " + strings.Repeat("The nightly one goes. ", 30)
	c := "(c) Run both imports for a week. " + strings.Repeat("Then drop one of them. ", 30)
	entry := "5000 P2 app/jobs/import.rb:12: not fixed. The author's call: which import to keep? " + a + b + c
	r := CallReport{Path: "/r/call.md", Ended: callAt, NeedsYou: []string{entry}}
	got, ok := LookCallOf(callThread, callURL, []CallReport{r}, callAt.Add(time.Hour))
	want := EntryOptions(entry)
	if !ok || len(want) != 3 || !slices.Equal(got.Options, want) || !slices.Equal(got.Offers(), want) {
		t.Fatalf("the call = %+v, %v; want it recorded with its three options whole: %q", got, ok, want)
	}
	if n := len([]rune(entry)); n <= lookCallMax || len([]rune(got.Entry)) != lookCallMax {
		t.Errorf("the entry of %d runes is kept as %d, want it cut at %d", n, len([]rune(got.Entry)), lookCallMax)
	}
}

// A look call offers the options it keeps (LookCall.Offers). One recorded
// before they were kept offers its entry's, but none when its entry ends
// in the mark its record's cut leaves: that cut may have reached its last
// option, and only there is "…" a cut of magnum's (the review of
// 05fdddab, P3-1).
func TestALookCallOffersTheOptionsItKeeps(t *testing.T) {
	old := LookCall{Thread: callThread, Entry: callEntry}
	if got := old.Offers(); len(got) != 2 || !slices.Equal(got, EntryOptions(callEntry)) {
		t.Errorf("a call recorded before its options were kept offers %q, want its entry's two", got)
	}
	cut := LookCall{Thread: callThread, Entry: textx.Clip(callEntry, len([]rune(callEntry))-10)}
	if !strings.Contains(cut.Entry, "(b) Move") || !strings.HasSuffix(cut.Entry, "…") {
		t.Fatalf("the cut entry %q, want it cut inside option (b)", cut.Entry)
	}
	if got := cut.Offers(); got != nil {
		t.Errorf("a call recorded before its options were kept, its entry cut, offers %q, want none", got)
	}
	kept := LookCall{Thread: callThread, Entry: cut.Entry, Options: []string{"(a) keep it as is…", "(b) move it"}}
	if got := kept.Offers(); !slices.Equal(got, kept.Options) {
		t.Errorf("a call that keeps its options offers %q, want them", got)
	}
}

// ReadCallReport reads a run's own report alone: one another run rewrote
// (one report per head) gives none.
func TestReadCallReportReadsTheRunsOwnReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "claude-fix.md")
	text := agents.ReportMarker("run-fix-1") + "\n## Pushed\nnothing\n## Replied\n0 threads\n## Needs you\n- " + callEntry + "\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	written := callAt.Add(time.Minute)
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
	read := func(run string) (CallReport, bool) {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		return ReadCallReport(f, path, run, callAt)
	}
	got, ok := read("run-fix-1")
	if !ok || got.Path != path || !slices.Equal(got.NeedsYou, []string{callEntry}) || !got.Ended.Equal(callAt) || !got.Written.Equal(written) {
		t.Errorf("the report = %+v, %v", got, ok)
	}
	if got, ok := read("run-fix-0"); ok {
		t.Errorf("another run's report read as %+v", got)
	}
}

// The look keeps its calls in step with its raise: a call recorded is kept
// as it is (find is not asked), a raised key without one is found only on
// a look that raised or read GitHub (find set), with the thread's link from
// the read, a key no longer raised drops its call, and the raise's lift
// (not up) removes them all.
func TestTheLooksCallsFollowItsRaise(t *testing.T) {
	recorded := LookCall{Thread: callThread, URL: callURL, Report: "/r/call.md", At: callAt, Dated: LookCallRunEnd, Entry: callEntry}
	asked := 0
	find := func(root int64, url string) (LookCall, bool) {
		asked++
		if root != callThread || url != callURL {
			t.Errorf("find(%d, %q), want the raised thread with its link", root, url)
		}
		return recorded, true
	}
	l := raisedLedger(recorded)
	l.SyncLookCalls(true, find)
	if asked != 0 || !reflect.DeepEqual(l.LookCalls, []LookCall{recorded}) {
		t.Errorf("a recorded call: %+v after %d finds, want it kept as recorded", l.LookCalls, asked)
	}
	l = raisedLedger()
	l.SyncLookCalls(true, nil)
	if len(l.LookCalls) != 0 {
		t.Errorf("a look that neither raised nor read found %+v", l.LookCalls)
	}
	l.SyncLookCalls(true, find)
	if asked != 1 || !reflect.DeepEqual(l.LookCalls, []LookCall{recorded}) {
		t.Errorf("a look that read: %+v after %d finds, want the call found", l.LookCalls, asked)
	}
	l.Raised = []string{"thread:4100@4100", "conflict:a1a1a1a1a1a1"}
	l.SyncLookCalls(true, find)
	if len(l.LookCalls) != 0 || asked != 1 {
		t.Errorf("no raised finding: %+v after %d finds, want none", l.LookCalls, asked)
	}
	l = raisedLedger(recorded)
	l.SyncLookCalls(false, find)
	if l.LookCalls != nil {
		t.Errorf("the lift kept %+v", l.LookCalls)
	}
}

// in.Calls takes a look call while its key is raised; a reader shows it as
// a call while the look's raise is the PR's attention.
func TestALookCallCountsWhileItsKeyIsRaised(t *testing.T) {
	recorded := LookCall{Thread: callThread, URL: callURL, Report: "/r/call.md", At: callAt, Dated: LookCallRunEnd, Entry: callEntry}
	l := raisedLedger(recorded)
	if got := l.LookCallTimes(); len(got) != 1 || !got[callThread].Equal(callAt) {
		t.Errorf("the times = %v, want the call at its time", got)
	}
	msg := l.RaisedMsg
	pr := store.PR{State: store.PRNeedsAttention, LastError: &msg}
	if got := l.RaisedCalls(pr, attention.KindFix); !reflect.DeepEqual(got, []LookCall{recorded}) {
		t.Errorf("the calls shown = %+v, want the recorded one", got)
	}
	other := "fix: 1 finding needs your call: /r/call.md"
	if got := l.RaisedCalls(store.PR{State: store.PRNeedsAttention, LastError: &other}, attention.KindFix); got != nil {
		t.Errorf("under another attention the calls shown = %+v, want none", got)
	}
	l.Raised = nil
	if got := l.LookCallTimes(); got != nil {
		t.Errorf("with the key no longer raised, the times = %v", got)
	}
}
