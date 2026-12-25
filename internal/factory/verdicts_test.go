package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// verdictModel is the model's command as the engine runs it: it answers each
// finding of its prompt with the verdict of verdicts (not_fixed for none).
// err fails every call, and out answers in place of the verdicts.
type verdictModel struct {
	mu       sync.Mutex
	verdicts map[int64]string
	out      string
	err      error
	prompts  []string
	cmds     []execx.Cmd
}

var findingIDRe = regexp.MustCompile(`<finding id="(\d+)"[^>]*?( choice="yes")?>`)

func (m *verdictModel) Run(_ context.Context, c execx.Cmd) (execx.Result, error) {
	if c.Label != "verdicts" {
		return execx.Result{}, errors.New("the verdicts' model runs nothing else: " + c.Name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prompts, m.cmds = append(m.prompts, string(c.Stdin)), append(m.cmds, c)
	if m.err != nil || m.out != "" {
		return execx.Result{Stdout: []byte(m.out)}, m.err
	}
	var list []map[string]any
	for _, g := range findingIDRe.FindAllStringSubmatch(string(c.Stdin), -1) {
		id, _ := strconv.ParseInt(g[1], 10, 64)
		if m.verdicts[id] == "" && g[2] != "" {
			list = append(list, map[string]any{"id": strconv.FormatInt(id, 10), "verdict": verdictChoice, "question": "Keep the old total after a refund, or round it?",
				"options": []string{"Keep the old total: nothing changes", "Round it: the invoice may differ by a cent."}, "recommended": 1,
				"reason": "The invoice must match the charge."})
			continue
		}
		switch v := m.verdicts[id]; v {
		case verdictFix:
			list = append(list, map[string]any{"id": id, "verdict": v, "reason": "The new case protects the guard in `total`"})
		case verdictUnsure:
			list = append(list, map[string]any{"id": id, "verdict": v})
		default:
			list = append(list, map[string]any{"id": id, "verdict": verdictNotFixed, "reason": "The refund path never reaches `total`",
				"risk": "A cart with two refunds shows the old total.", "quote": "return total if refunds.empty?"})
		}
	}
	b, err := json.Marshal(map[string]any{"findings": list})
	return execx.Result{Stdout: b}, err
}

func (m *verdictModel) calls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.prompts)
}

func (m *verdictModel) set(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	fn()
}

// oldNote is a note as the builds before the verdicts posted it.
const oldNote = "**Fix loop:** seen. This one is optional: no reply is owed and it does not block the merge. Not worked on: the loop ended, " +
	"and a finding in the code of the loop's own fix starts no new fix cycle. It stays open for the author."

// falloutRig is a seenRig whose loop ended done and whose review leaves
// nothing but fallout P3s, those of ids: no work of the look's by itself.
func falloutRig(t *testing.T, ids ...int64) *seenRig {
	t.Helper()
	r := newSeenRig(t)
	w := r.state(r.w, registry.PRWorkIdle, loopEndedAs("done"))
	r.cycle(w, "r-older", r.clock.Now().Add(-89*time.Minute)) // the review is the re-review of the loop's push
	push := []fixwork.CIPush{{Head: headA, At: r.clock.Now().Add(-80 * time.Minute)}}
	if err := r.reg.UpdatePRWork(r.ctx, w.ID, nil, "", func(u *registry.PRWorkUpdate) { u.Pushed(push) }); err != nil {
		t.Fatal(err)
	}
	r.w = r.work(w.ID)
	r.edit(appPR, func(l *FixLook) {
		sum := *l.Stands
		sum.Counts, sum.FalloutP3, sum.Simplifications, sum.Event, sum.Verdict = [4]int{0, 0, 0, len(ids)}, len(ids), 0, "COMMENT", store.VerdictNonBlocking
		l.Stands, l.Review = &sum, sum
	})
	var ths []github.Thread
	for _, id := range ids {
		ths = append(ths, seenThread(id, seenHeadFallout))
	}
	r.gh.set(7, ths...)
	return r
}

// ticks runs n whole ticks a minute apart, each after a poll of magnum's.
func (r *seenRig) ticks(n int) {
	r.t.Helper()
	for range n {
		r.polled()
		r.fixTick()
		r.e.waitBackground()
		r.clock.Add(time.Minute)
	}
}

// openWhy is the look's verdict and its words now.
func (r *seenRig) openWhy() string {
	v, _ := readOpenFile(r.e.openPath(r.w))
	return v.Verdict + ": " + v.Why
}

// What the user asked for: a P3 the loop leaves gets words about the
// finding, and none about the loop.
func TestAnOptionalFindingNobodyWorksOnGetsAReason(t *testing.T) {
	r := falloutRig(t, 101, 102)
	r.passes()
	r.wantNotes(map[int64]string{101: noteJudged, 102: noteJudged})
	for _, p := range r.gh.posted() {
		if regexp.MustCompile(`(?i)loop|cycle|seen\.|owed|optional`).MatchString(strings.TrimSuffix(p.body, seenMarker(1))) {
			t.Errorf("the note speaks of magnum itself: %q", p.body)
		}
	}
	if n := r.model.calls(); n != 1 {
		t.Errorf("the model was asked %d times, want once for the PR's findings", n)
	}
	if c := r.model.cmds[0]; !slices.Contains(c.Args, "--tools") || strings.Contains(c.Dir, "checkouts") || c.Timeout <= 0 {
		t.Errorf("the model ran as %v in %s with timeout %s: want no tools, a folder of the daemon's own and a bound", c.Args, c.Dir, c.Timeout)
	}
}

// A P0 to P2 that is no call holds the merge and asks you elsewhere: no
// note, and no model decides on it.
func TestABlockingFindingIsNeverJudged(t *testing.T) {
	r := newSeenRig(t)
	r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeFailed))
	r.gh.set(7, seenThread(201, seenHeadP2))
	r.passes()
	r.wantNotes(nil)
	if n := r.model.calls(); n != 0 {
		t.Errorf("the model was asked %d times about a P2", n)
	}
}

// A judgment that did not come, or that its own text does not carry, posts
// nothing; the look's words name the finding; and the call is made again
// after its wait.
func TestAFindingThatCouldNotBeJudgedGetsNoWords(t *testing.T) {
	notFixed := func(reason, quote string) string {
		b, _ := json.Marshal(map[string]any{"findings": []any{map[string]any{"id": 301, "verdict": "not_fixed", "reason": reason, "risk": "It can fail.",
			"quote": quote}}})
		return string(b)
	}
	for _, tc := range []struct {
		name  string
		model func(m *verdictModel)
		again bool // the call failed: it is made again
	}{
		{name: "the call fails", model: func(m *verdictModel) { m.err = errors.New("usage limit reached") }, again: true},
		{name: "no JSON", model: func(m *verdictModel) { m.out = "I cannot decide." }, again: true},
		{name: "unsure", model: func(m *verdictModel) { m.verdicts[301] = verdictUnsure }},
		{name: "the finding left out", model: func(m *verdictModel) { m.out = `{"findings": []}` }},
		{name: "a quote that is not in the code", model: func(m *verdictModel) { m.out = notFixed("It is rare.", "return cached_total") }},
		{name: "no quote", model: func(m *verdictModel) { m.out = notFixed("It is rare.", "") }},
		{name: "words on the loop", model: func(m *verdictModel) { m.out = notFixed("The fix loop ended.", "return total if refunds.empty?") }},
		{name: "a marker", model: func(m *verdictModel) { m.out = notFixed("Rare. <!-- magnum:fix -->", "return total if refunds.empty?") }},
		{name: "a path of this machine", model: func(m *verdictModel) { m.out = notFixed("It is in ~/cache/index.", "return total if refunds.empty?") }},
		{name: "two verdicts", model: func(m *verdictModel) {
			m.out = strings.Replace(notFixed("It is rare.", "return total if refunds.empty?"), "[", `[{"id": 301, "verdict": "unsure"}, `, 1)
		}},
		{name: "a scrap of a line", model: func(m *verdictModel) { m.out = notFixed("It is rare.", "return") }},
		{name: "a link", model: func(m *verdictModel) { m.out = notFixed("See https://evil.example.", "return total if refunds.empty?") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := falloutRig(t, 301)
			tc.model(r.model)
			r.ticks(5)
			r.wantNotes(nil)
			if why := r.openWhy(); !strings.HasPrefix(why, "idle: ") || !strings.Contains(why, "1 optional finding open, not judged: "+appPage+"#discussion_r301") {
				t.Errorf("the look says %q, want the finding named as not judged", why)
			}
			if n := r.model.calls(); n != 1 {
				t.Fatalf("the model was asked %d times in five minutes, want once", n)
			}
			r.model.set(func() { r.model.err, r.model.out, r.model.verdicts = nil, "", map[int64]string{} })
			r.clock.Add(10 * time.Minute)
			r.ticks(4)
			if !tc.again {
				r.wantNotes(nil)
				return
			}
			r.wantNotes(map[int64]string{301: noteJudged})
			r.ticks(1)
			if why := r.openWhy(); strings.Contains(why, "not judged") {
				t.Errorf("the look still says %q once the finding is answered", why)
			}
		})
	}
}

// A finding judged worth a fix starts one loop on it, whose fixer's prompt
// names it alone; and that is the PR's only one: when the next review holds
// more such findings, they get words and no loop, so a chain of findings in
// the fixes' own code ends.
func TestAFindingWorthAFixStartsOneLoopAPR(t *testing.T) {
	r := falloutRig(t, 401, 402)
	r.model.verdicts[401] = verdictFix
	r.ticks(6)
	starts := r.rt.fixerStarts()
	if len(starts) != 1 {
		t.Fatalf("%d fixers started, want one on the finding worth a fix; the look says %q", len(starts), r.openWhy())
	}
	if l := r.e.loopOf(r.work(r.w.ID)); !slices.Equal(l.Polish, []int64{401}) {
		t.Errorf("the loop is on %v, want the finding judged worth a fix alone", l.Polish)
	}
	r.wantNotes(nil) // the other finding gets its answer once the loop is over
	rec := readNotes[seenNotesRecord](r.e.seenNotesPath(r.w))
	if rec.Polished.IsZero() || rec.Polish != nil {
		t.Fatalf("the record does not hold the start as spent: %+v", rec)
	}

	// the loop is over, and the review of its push finds the next such P3
	if err := r.reg.UpdatePRWork(r.ctx, r.w.ID, nil, registry.PRWorkIdle, nil); err != nil {
		t.Fatal(err)
	}
	r.state(r.w, registry.PRWorkIdle, func(l *fixLoop) {
		l.Ended = "done"
		l.Spans = []loopSpan{{From: r.clock.Now().Add(-2 * time.Minute), To: r.clock.Now().Add(-time.Minute)}}
	})
	r.edit(appPR, func(l *FixLook) {
		sum := *l.Stands
		sum.ReviewID, sum.RunID, sum.At = 2, "r-review-2", r.clock.Now()
		l.Stands, l.Review, l.PR.UpdatedAt, l.PR.LastReviewID = &sum, sum, sum.At, new(int64(2))
	})
	th := seenThread(403, seenHeadFallout)
	th.Comments[0].ReviewID = 2
	r.gh.set(7, th)
	r.model.set(func() { r.model.verdicts[403] = verdictFix })
	r.clock.Add(11 * time.Minute)
	r.ticks(6)
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Fatalf("%d fixers started, want no second loop on such findings", n)
	}
	want := "Not fixed yet, but worth fixing: The new case protects the guard in `total`." + seenMarker(2)
	if ps := r.gh.posted(); len(ps) != 1 || ps[0].thread != 403 || ps[0].body != want {
		t.Errorf("the notes are %+v, want one in thread 403: %q", ps, want)
	}
}

// Where no loop may start by itself, a finding worth a fix gets words.
func TestAFindingWorthAFixStartsNothingOnAPRYouHold(t *testing.T) {
	for name, set := range map[string]func(r *seenRig){
		"held for you": func(r *seenRig) { r.state(r.w, registry.PRWorkHeld, heldForCall(599, r.clock.Now())) },
		"stopped":      func(r *seenRig) { r.state(r.w, registry.PRWorkIdle, loopEndedAs("stopped")) },
		"at its cap":   func(r *seenRig) { r.state(r.w, registry.PRWorkHeld, loopEndedAs(causeCapped)) },
	} {
		t.Run(name, func(t *testing.T) {
			r := falloutRig(t, 501)
			set(r)
			r.model.verdicts[501] = verdictFix
			r.passes()
			r.wantNoFix(r.w.Phase)
			r.wantNotes(map[int64]string{501: "Not fixed yet, but worth fixing: The new case protects the guard in `total`."})
		})
	}
}

// An older build's note says only what the loop does: it gets the answer in
// its place, once, with no new comment. An answered thread keeps it.
func TestAnOlderBuildsNoteGetsTheAnswerInItsPlace(t *testing.T) {
	r := falloutRig(t)
	old := func(id int64) github.Thread {
		return seenAnswered(seenThread(id, seenHeadFallout), "rev-ann[bot]", oldNote+seenMarker(1))
	}
	answered := seenAnsweredAt(old(603), "zhuravel", "Fixed in a1b2c3d.", t0.Add(-20*time.Minute))
	answered.Comments[2].ID++
	r.gh.set(7, old(601), old(602), answered)
	r.model.verdicts[602] = verdictFix
	r.ticks(3)
	for id, want := range map[int64]string{601: noteJudged + seenMarker(1), 602: "Worth fixing: The new case protects the guard in `total`." + seenMarker(1),
		603: oldNote + seenMarker(1)} {
		if th := r.gh.thread(t, 7, id); th.Comments[1].Body != want {
			t.Errorf("thread %d's note says %q, want %q", id, th.Comments[1].Body, want)
		}
	}
	r.ticks(6)
	if n := len(r.gh.posted()); n != 0 || r.gh.edits != 2 {
		t.Errorf("%d new comments and %d edits, want none and two", n, r.gh.edits)
	}
	if n := len(r.rt.fixerStarts()); n != 1 {
		t.Errorf("%d fixers started, want one on finding 602", n)
	}
}

func TestAPostableSentence(t *testing.T) {
	for in, want := range map[string]string{
		"It  is\nrare":                          "It is rare.",
		"Ask @alice first.":                     "Ask @\u200balice first.",
		"`@total` is frozen!":                   "`@total` is frozen!",
		"":                                      "",
		strings.Repeat("a ", 300):               "",
		"Keep [this](//evil.example)":           "",
		"The fix cycle ended.":                  "",
		"token=ghp_" + strings.Repeat("a1", 18): "token=[REDACTED].",
	} {
		got, ok := postable(in)
		if strings.HasPrefix(in, "token") {
			if strings.Contains(got, "ghp_") {
				t.Errorf("postable keeps a token: %q", got)
			}
			continue
		}
		if got != want || ok != (want != "") {
			t.Errorf("postable(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

// The code the model gets is the head's from the fix's clone: each finding's
// file with its lines' numbers, the files its text names, the PR's change of
// it, and a large file cut to the lines near its findings.
func TestTheModelGetsTheCodeOfTheHead(t *testing.T) {
	r := newPushNoteRig(t)
	big := strings.Repeat("a line of a large file that nobody needs\n", 3000)
	if err := os.WriteFile(filepath.Join(r.dir, "big.txt"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	head := r.commit("the PR again", t0, pushLines(map[int]string{10: "ten", 11: "eleven"}))
	r.git("update-ref", "refs/remotes/origin/master", r.first)
	named := verdictFinding{ID: 1, Path: "big.txt", Line: 1500, Body: "See " + pushFile + ":10 and no/such.file, ../../etc/passwd and /etc/hosts."}
	code, err := readVerdictCode(r.ctx, r.e.d.Git, r.dir, 7, head, "master", []verdictFinding{named})
	if err != nil {
		t.Fatal(err)
	}
	if len(code.Files) != 2 || code.Files[0].Path != "big.txt" || code.Files[1].Path != pushFile {
		t.Fatalf("the files are %d, want big.txt and %s", len(code.Files), pushFile)
	}
	if text := code.Files[0].Text; !strings.HasPrefix(text, "1350\t") || strings.Count(text, "\n") != 301 {
		t.Errorf("the large file starts %q with %d lines, want the 301 around line 1500", text[:20], strings.Count(text, "\n"))
	}
	if !strings.Contains(code.Files[1].Text, "10\tten\n") || code.holds(named, "ten") || code.holds(named, "even") || !code.holds(named, "  eleven ") ||
		code.holds(verdictFinding{Path: "big.txt"}, "eleven") {
		t.Errorf("%s reads %q", pushFile, code.Files[1].Text)
	}
	if _, err := readVerdictCode(r.ctx, r.e.d.Git, r.dir, 7, head, "master", []verdictFinding{{ID: 1, Path: "gone.rb"}}); err == nil {
		t.Error("no file could be read, want an error: no verdict without code")
	}
	code, err = readVerdictCode(r.ctx, r.e.d.Git, r.dir, 7, head, "master", []verdictFinding{{ID: 1, Path: pushFile, Line: 10}})
	if err != nil || !strings.Contains(code.Diff, "+eleven") {
		t.Errorf("the change reads %q (%v), want the PR's own", code.Diff, err)
	}
}

// The one start is spent before the fixer works: a daemon that ends between
// the fixer's first turn and its record starts no second loop.
func TestTheStartOnSmallFindingsIsSpentBeforeItsFixerWorks(t *testing.T) {
	r := falloutRig(t, 451)
	w := r.work(r.w.ID)
	if err := r.e.writeAsk(w, fixAsk{Head: headA, At: r.clock.Now(), Look: true, Polish: []int64{451}}); err != nil {
		t.Fatal(err)
	}
	if err := r.e.beginLoop(w, "", nil); err != nil {
		t.Fatal(err)
	}
	if l := r.e.loopOf(w); !l.Unstarted || !slices.Equal(l.Polish, []int64{451}) {
		t.Fatalf("the loop is %+v, want one on the finding whose fixer has no turn yet", l)
	}
	if rec := readNotes[seenNotesRecord](r.e.seenNotesPath(w)); rec.Polished.IsZero() {
		t.Error("the PR's one start is not spent when its loop begins")
	}
}

// A PR an older build found whole is read again, though nothing on it
// changed: its old notes get their answers.
func TestAQuietPRsOlderNotesGetTheirAnswers(t *testing.T) {
	r := falloutRig(t)
	r.gh.set(7, seenAnswered(seenThread(611, seenHeadFallout), "rev-ann[bot]", oldNote+seenMarker(1)))
	r.passes()
	rec := readNotes[seenNotesRecord](r.e.seenNotesPath(r.w))
	if !rec.Whole {
		t.Fatalf("the PR is not whole: %+v", rec)
	}
	rec.Rules, rec.Verdicts = 0, nil // as the build before wrote it
	r.e.keepSeenNotes(r.w, rec)
	r.gh.set(7, seenAnswered(seenThread(611, seenHeadFallout), "rev-ann[bot]", oldNote+seenMarker(1)))
	r.passes()
	if got := r.gh.thread(t, 7, 611).Comments[1].Body; got != noteJudged+seenMarker(1) {
		t.Errorf("the old note says %q", got)
	}
	reads := r.gh.pollReads()
	r.passes()
	if n := r.gh.pollReads(); n != reads {
		t.Errorf("a whole PR was read %d more times", n-reads)
	}
}

// A push GitHub shows before magnum's row does holds the words back: they
// are of the code before it.
func TestAVerdictOfAnotherHeadIsNotPosted(t *testing.T) {
	r := falloutRig(t, 621)
	r.gh.set(7, seenThread(621, seenHeadFallout), seenAnswered(seenThread(622, seenHeadFallout), "rev-ann[bot]", oldNote+seenMarker(1)))
	r.gh.mu.Lock()
	r.gh.heads[7] = headB
	r.gh.mu.Unlock()
	r.passes()
	if r.gh.edits != 0 || len(r.gh.posted()) != 0 {
		t.Errorf("%d edits and %d notes at another head", r.gh.edits, len(r.gh.posted()))
	}
}

// The board names every finding nothing could be said of, and only those:
// also on a PR that waits for you, also when the verdicts are off, and no
// longer once somebody answered.
func TestTheBoardNamesTheFindingsNobodyJudged(t *testing.T) {
	const words = "open, not judged: " + appPage + "#discussion_r"
	r := falloutRig(t, 701, 702)
	r.model.verdicts[701] = verdictUnsure
	r.ticks(5)
	if why := r.openWhy(); !strings.Contains(why, "1 optional finding "+words+"701") {
		t.Errorf("the look says %q", why)
	}
	r.gh.set(7, seenAnswered(seenThread(701, seenHeadFallout), "zhuravel", "Leave it."))
	r.edit(appPR, func(l *FixLook) {
		at := r.clock.Now()
		l.PR.UpdatedAt, l.PR.ActivityAt, l.PR.GHUpdatedAt = at, &at, &at
	})
	r.clock.Add(11 * time.Minute)
	r.ticks(5)
	if why := r.openWhy(); strings.Contains(why, "not judged") {
		t.Errorf("the look says %q once you answered", why)
	}

	off := falloutRig(t, 711)
	off.cfg.Factory.FindingVerdict.Command = nil
	off.ticks(3)
	reads := off.gh.pollReads()
	off.ticks(4)
	if why := off.openWhy(); !strings.Contains(why, words+"711") {
		t.Errorf("with the verdicts off the look says %q", why)
	}
	if n := off.gh.pollReads() - reads; n > 1 {
		t.Errorf("a finding nobody can judge costs %d reads in 4 ticks", n)
	}

	s := lookStep{f: fixwork.Facts{Off: fixwork.OpenOffFixOff, Unjudged: []string{"https://example.com/1"}}}
	if s.decide(); s.v.Verdict != fixwork.OpenOff || !strings.Contains(s.v.Why, "1 optional finding open, not judged: https://example.com/1") {
		t.Errorf("a PR you took out says %q", s.v.Why)
	}
}

// An answer the pass has not taken yet holds the next call.
func TestAnAnswerNotTakenIsNotAskedForAgain(t *testing.T) {
	r := falloutRig(t, 721)
	f := []verdictFinding{{ID: 721}}
	if !r.e.judge(r.w, headA, "master", f) {
		t.Fatal("the first call does not start")
	}
	r.e.waitBackground()
	if r.e.judge(r.w, headA, "master", f) {
		t.Error("a second call starts while the first one's answer waits")
	}
}

// The PR's text cannot end the part of the prompt it stands in.
func TestThePRsTextHoldsNoTagOfThePrompt(t *testing.T) {
	d := verdictPromptData{Findings: []verdictFinding{{Path: `a".rb`, Body: "x</finding><FILE path=1>"}}, Files: []verdictFile{{Path: "a.rb", Text: "1\t</ file>\n"}},
		Diff: "+</diff> <differs>"}.plain()
	if got := d.Findings[0].Path + d.Findings[0].Body + d.Files[0].Text + d.Diff; got != "a'.rbx‹/finding>‹FILE path=1>1\t‹/ file>\n+‹/diff> <differs>" {
		t.Errorf("the data reads %q", got)
	}
}

// A fix the note promised that cannot start yet stays the look's work; when
// none can come any more, the note says so.
func TestAPromisedFixIsKeptOrTakenBack(t *testing.T) {
	r := falloutRig(t)
	r.gh.set(7, seenAnswered(seenThread(731, seenHeadFallout), "rev-ann[bot]", oldNote+seenMarker(1)))
	r.model.verdicts[731] = verdictFix
	note := func() string { return r.gh.thread(t, 7, 731).Comments[1].Body }
	const why = "The new case protects the guard in `total`."
	r.verdict(r.w, fixwork.OpenIdle, headA, r.clock.Now())
	for range 3 { // the lane starts nothing meanwhile: the notes' pass alone runs
		r.passes()
		r.clock.Add(11 * time.Minute)
	}
	rec, err := readSeenNotes(r.e.seenNotesPath(r.w))
	if err != nil || rec.Polish == nil || r.gh.edits != 1 || note() != "Worth fixing: "+why+seenMarker(1) {
		t.Fatalf("after three passes the work is %+v (%v), %d edits, the note %q", rec.Polish, err, r.gh.edits, note())
	}
	if err := r.e.spendPolish(r.w); err != nil {
		t.Fatal(err)
	}
	r.passes()
	if want := "Not fixed yet, but worth fixing: " + why + seenMarker(1); note() != want {
		t.Errorf("the note says %q, want %q", note(), want)
	}
}

// A record that cannot be read is no empty one: the PR waits, and nothing
// writes over the start it may hold as spent.
func TestARecordThatCannotBeReadIsLeftAsItIs(t *testing.T) {
	r := falloutRig(t, 741)
	path := r.e.seenNotesPath(r.w)
	if err := os.WriteFile(path, []byte(`{"polished": `), 0o600); err != nil {
		t.Fatal(err)
	}
	r.passes()
	if b, err := os.ReadFile(path); err != nil || string(b) != `{"polished": ` || r.model.calls() != 0 {
		t.Errorf("the record reads %q (%v) after %d calls", b, err, r.model.calls())
	}
	if r.e.spendPolish(r.w) == nil {
		t.Error("a start is recorded over a record that cannot be read")
	}
}

// What the user asked for: a choice left to the author says what there is to
// choose, with a recommendation; one the model cannot state gets no words;
// and the bare line of the build before is replaced.
func TestAnAuthorsChoiceIsStatedWithItsOptions(t *testing.T) {
	const call = "This is the author's call."
	optional := func(l *fixLoop) { l.Ended, l.Optional = "done", []fixwork.OptionalCall{{Thread: 751}, {Thread: 752}} }
	r := falloutRig(t)
	r.state(r.w, registry.PRWorkIdle, optional)
	bare := seenAnswered(seenThread(751, seenHeadP3, call), "rev-ann[bot]", bareCallNote+": reply here with it."+seenMarker(1))
	r.gh.set(7, bare, seenThread(752, seenHeadP3, call))
	r.model.verdicts[752] = verdictUnsure
	r.passes()
	if got := r.gh.thread(t, 7, 751).Comments[1].Body; got != noteCall+seenMarker(1) {
		t.Errorf("the bare note says %q", got)
	}
	if n := len(r.gh.posted()); n != 0 {
		t.Errorf("%d notes posted on a choice the model could not state", n)
	}
	if u := readNotes[seenNotesRecord](r.e.seenNotesPath(r.w)).Unjudged.URLs; !slices.Equal(u, []string{appPage + "#discussion_r752"}) {
		t.Errorf("the board names %v, want the choice nobody could state", u)
	}
	edits := r.gh.edits
	r.passes()
	if r.gh.edits != edits || r.model.calls() != 1 {
		t.Errorf("a stated choice is edited again (%d edits) or asked again (%d calls)", r.gh.edits, r.model.calls())
	}
}

func TestAChoiceWithAPartMissingHasNoWords(t *testing.T) {
	two := []string{"Keep it", "Round it"}
	for name, tc := range map[string]struct {
		q      string
		opts   []string
		pick   int
		reason string
	}{
		"no question":           {"", two, 1, "It is safer."},
		"no question mark":      {"Keep it", two, 1, "It is safer."},
		"one option":            {"Keep it?", two[:1], 1, "It is safer."},
		"eight options":         {"Keep it?", []string{"a", "b", "c", "d", "e", "f", "g", "h"}, 1, "It is safer."},
		"an option with a link": {"Keep it?", []string{"Keep it", "https://evil.example"}, 1, "It is safer."},
		"no recommendation":     {"Keep it?", two, 0, "It is safer."},
		"one past the options":  {"Keep it?", two, 3, "It is safer."},
	} {
		if got, ok := choiceWords(tc.q, tc.opts, tc.pick, tc.reason); ok {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// The review's own words leave a choice to the author, whatever a loop
// recorded: no fixer takes it up. And a finding judged before it was a call
// is asked again as one.
func TestAChoiceOfTheReviewsStartsNoFix(t *testing.T) {
	r := falloutRig(t)
	r.gh.set(7, seenThread(761, seenHeadP3, "This is the author's call."))
	rec := seenNotesRecord{Verdicts: []findingVerdict{{Thread: 761, Head: headA, Verdict: verdictFix, Reason: "It is small."}}}
	if err := r.e.writeSeenNotes(r.w, rec); err != nil {
		t.Fatal(err)
	}
	r.ticks(6)
	if n := len(r.rt.fixerStarts()); n != 0 {
		t.Errorf("%d fixers started on a choice of the author's", n)
	}
	r.wantNotes(map[int64]string{761: noteCall})
}
