package pipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/postreview"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// reviewFile is the text of a review file as the judge writes it for magnum
// post-review: the body and the inline comments.
func reviewFile(t *testing.T, body string, comments ...github.DraftComment) string {
	t.Helper()
	b, err := json.Marshal(postreview.Review{Event: "COMMENT", Body: body, Comments: comments})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// inline is an inline comment of a review file.
func inline(path string, line int, body string) github.DraftComment {
	return github.DraftComment{Path: path, Line: line, Body: body}
}

// entry is a posted provenance entry of a result file; path "" is a finding
// in the review body.
func entry(id, severity, title, path string, line int) map[string]any {
	m := map[string]any{"id": id, "title": title, "severity": severity, "sources": []string{"judge"}, "verdict": "posted"}
	if path != "" {
		m["path"], m["line"] = path, line
	}
	return m
}

// withReview is post's judge that first writes review as its review file
// (agents.PostReviewFile) beside its result file; "" writes none.
func withReview(t *testing.T, post judgePost, review string) behavior {
	t.Helper()
	b := post.behavior(t)
	return func(f *fakeAgents, run store.Run, text string) error {
		if review != "" {
			file := filepath.Join(filepath.Dir(store.Deref(run.ReportPath)), agents.PostReviewFile)
			if err := os.WriteFile(file, []byte(review), 0o600); err != nil {
				return err
			}
		}
		return b(f, run, text)
	}
}

// postedRereview runs a re-review of the env's PR with judge as its judge
// and wants its review posted.
func (e *env) postedRereview(judge behavior) RoundResult {
	e.t.Helper()
	e.ag.behaviors[agents.RoleJudge] = []behavior{judge}
	in := e.input(KindRereview)
	in.Previous = &PreviousReview{ID: 901, Event: "COMMENTED", SHA: prevSHA, SubmittedAt: t0.Add(-time.Hour)}
	res, err := e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomePosted {
		e.t.Fatalf("RunRound = %+v, %v", res, err)
	}
	return res
}

// storedTitles are the titles of the PR's findings in the registry, by
// finding id.
func (e *env) storedTitles() map[string]string {
	e.t.Helper()
	fs, err := e.st.FindingsByPR(e.ctx, e.pr.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range fs {
		out[f.FindingID] = f.Title
	}
	return out
}

// resultTitles are the provenance titles of the result the registry keeps
// on the PR's last posted judge run (runs.result_json), by finding id.
func (e *env) resultTitles() map[string]string {
	e.t.Helper()
	out := map[string]string{}
	for _, r := range e.runs() {
		if r.Role != string(agents.RoleJudge) || store.Deref(r.Outcome) != OutcomePosted || r.ResultJSON == nil {
			continue
		}
		var res struct {
			Provenance []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"provenance"`
		}
		if err := json.Unmarshal([]byte(*r.ResultJSON), &res); err != nil {
			e.t.Fatalf("result of run %s: %v\n%s", r.ID, err, *r.ResultJSON)
		}
		clear(out)
		for _, f := range res.Provenance {
			out[f.ID] = f.Title
		}
	}
	return out
}

// titleMarkWarnings are the round's warnings about the titles' marks.
func titleMarkWarnings(res RoundResult) []string {
	var out []string
	for _, w := range res.Warnings {
		if strings.Contains(w, "title marks") {
			out = append(out, w)
		}
	}
	return out
}

// From 2026-12-21 to 2026-12-24 the judges wrote "(in the fix for <earlier
// title>)" into the bold title of 285 posted comments and left it out of the
// title of the same finding in 189 result files, which is where magnum reads
// it: the rule that a P3 in the fix loop's own fixes starts no cycle counted
// too few in 32 of the 41 rounds that posted only such P3s. A posted round
// takes the mark from the comment at the entry's path and line: the round's
// FalloutP3, the review summary read from the registry's result and the
// stored findings all see it. The mark may stand right after the bold. An
// entry whose comment has none, and one the round rejected on the same line,
// keep their titles.
func TestAFalloutMarkOnlyInThePostedCommentCounts(t *testing.T) {
	const job, export = "app/jobs/sync_job.rb", "lib/export.rb"
	e := newEnv(t)
	p := e.judgePosts(611, "COMMENTED", "COMMENT")
	p.findings = map[string]int{"P0": 0, "P1": 0, "P2": 1, "P3": 2}
	rejected := entry("F4", "P3", "A retry waits for a request it never sent", job, 30)
	rejected["verdict"], rejected["reason_code"] = "rejected", "duplicate"
	p.extra = map[string]any{"verdict": "non_blocking", "provenance": []any{
		entry("F1", "P3", "A retry can wait on its own unsent request", job, 30),
		entry("F2", "P3", "A failed formatter blocks the next retry (optional, no reply needed)", job, 41),
		entry("F3", "P2", "The export skips the tax line", export, 7),
		rejected,
	}}
	review := reviewFile(t, "**Re-review 0011223 → abc1234:**\n\nNo blocking problems.\n",
		inline(job, 30, "**[P3] A retry can wait on its own unsent request (in the fix for An older request replaces a newer link) (optional, no reply needed)**\n\nA wrapper that awaits the link waits on its own request."),
		inline(job, 41, "**[P3] A failed formatter blocks the next retry** (in the fix for Retries pile up) (optional, no reply needed)\n\nThe corrected call joins a request that never left."),
		inline(export, 7, "**[P2] The export skips the tax line**\n\nThe total leaves the tax out."))
	res := e.postedRereview(withReview(t, p, review))
	if res.FalloutP3 != 2 {
		t.Errorf("FalloutP3 = %d, want the 2 P3s whose posted comments carry the mark", res.FalloutP3)
	}
	sums, err := e.st.LastReviewSummaries(e.ctx, []int64{e.pr.ID})
	if err != nil || sums[e.pr.ID].FalloutP3 != 2 || sums[e.pr.ID].WorkFindings() != 1 {
		t.Errorf("summary = %+v, %v; want 2 fallout P3s and 1 finding of work", sums[e.pr.ID], err)
	}
	want := map[string]string{
		"F1": "A retry can wait on its own unsent request (in the fix for An older request replaces a newer link)",
		"F2": "A failed formatter blocks the next retry (in the fix for Retries pile up) (optional, no reply needed)",
		"F3": "The export skips the tax line",
		"F4": "A retry waits for a request it never sent",
	}
	if got := e.storedTitles(); !reflect.DeepEqual(got, want) {
		t.Errorf("stored titles = %q\nwant %q", got, want)
	}
	if got := e.resultTitles(); !reflect.DeepEqual(got, want) {
		t.Errorf("titles of the registry's result = %q\nwant %q", got, want)
	}
	for id, origin := range map[string]string{"F1": store.OriginFallout, "F2": store.OriginFallout, "F3": store.OriginNew, "F4": store.OriginNew} {
		if got := store.FindingOrigin(e.storedTitles()[id]); got != origin {
			t.Errorf("origin of %s = %s, want %s", id, got, origin)
		}
	}
	if ws := titleMarkWarnings(res); len(ws) != 0 {
		t.Errorf("warnings = %q, want none: the review file was read", ws)
	}
}

// "(missed earlier)" was lost the same way in 202 of 391 findings, so
// `magnum stats` showed too few of a re-review's findings as missed by the
// earlier reviews. The stored finding takes it from the posted comment,
// before a P3's "(optional, no reply needed)" as the judge writes it; a
// title that has the mark already stays as it is.
func TestAMissedEarlierMarkOnlyInThePostedCommentIsStored(t *testing.T) {
	const session = "app/models/session.rb"
	e := newEnv(t)
	p := e.judgePosts(612, "COMMENTED", "COMMENT")
	p.findings = map[string]int{"P0": 0, "P1": 0, "P2": 2, "P3": 1}
	p.extra = map[string]any{"provenance": []any{
		entry("F1", "P2", "A stale token survives the logout", session, 12),
		entry("F2", "P3", "A label is misspelt (optional, no reply needed)", session, 40),
		entry("F3", "P2", "The lock is taken twice (missed earlier)", session, 55),
	}}
	review := reviewFile(t, "**Re-review 0011223 → abc1234:**\n\nNeeds changes.\n",
		inline(session, 12, "**[P2] A stale token survives the logout (missed earlier)**\n\nThe token still opens the account."),
		inline(session, 40, "**[P3] A label is misspelt (missed earlier) (optional, no reply needed)**\n\nIt reads Sing in."),
		inline(session, 55, "**[P2] The lock is taken twice (missed earlier)**\n\nThe second take waits for the first."))
	res := e.postedRereview(withReview(t, p, review))
	want := map[string]string{
		"F1": "A stale token survives the logout (missed earlier)",
		"F2": "A label is misspelt (missed earlier) (optional, no reply needed)",
		"F3": "The lock is taken twice (missed earlier)",
	}
	got := e.storedTitles()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stored titles = %q\nwant %q", got, want)
	}
	for id, title := range got {
		if origin := store.FindingOrigin(title); origin != store.OriginMissedEarlier {
			t.Errorf("origin of %s = %s, want %s", id, origin, store.OriginMissedEarlier)
		}
	}
	if got := e.resultTitles(); !reflect.DeepEqual(got, want) {
		t.Errorf("titles of the registry's result = %q\nwant %q", got, want)
	}
	if res.FalloutP3 != 0 {
		t.Errorf("FalloutP3 = %d, want 0: no comment names a fix", res.FalloutP3)
	}
}

// A title is cut at 120 runes, and the mark stands at its end: a third of
// the marked titles are longer than that with their mark. The cut keeps the
// mark. "(missed earlier)" stays whole and the title's own words give way.
// "(in the fix for <earlier title>)" keeps its parentheses and loses the end
// of the earlier title first, down to 40 runes; only then the title's own
// words give way. What follows the mark is dropped. A long title without a
// mark is cut as before.
func TestALongTitleKeepsItsMarkWithinTheBound(t *testing.T) {
	words := strings.TrimSpace(strings.Repeat("word ", 26))      // 129 runes
	own := strings.TrimSpace(strings.Repeat("word ", 20))        // 99 runes
	short := strings.TrimSpace(strings.Repeat("word ", 12))      // 59 runes
	earlier := strings.TrimSpace(strings.Repeat("earlier ", 20)) // 159 runes
	for _, tc := range []struct{ name, title, want, origin string }{
		{"own words longer than the bound, a short fix mark", words + " (in the fix for Send moves)",
			textx.Clip(words, 92) + " (in the fix for Send moves)", store.OriginFallout},
		{"a long earlier title gives way first", "A tap misses Send (in the fix for " + earlier + ") (optional, no reply needed)",
			"A tap misses Send (in the fix for " + textx.Clip(earlier, 85) + ")", store.OriginFallout},
		{"both long: the mark keeps 40 runes", own + " (in the fix for " + earlier + ")",
			textx.Clip(own, 79) + " (in the fix for " + textx.Clip(earlier, 23) + ")", store.OriginFallout},
		{"missed earlier stays whole", words + " (missed earlier) (optional, no reply needed)",
			textx.Clip(words, 103) + " (missed earlier)", store.OriginMissedEarlier},
		{"no mark", words, textx.Clip(words, 120), store.OriginNew},
		{"a marked title within the bound is kept", "A tap misses Send (in the fix for Send moves) (optional, no reply needed)",
			"A tap misses Send (in the fix for Send moves) (optional, no reply needed)", store.OriginFallout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := findingTitle(tc.title)
			if got != tc.want || utf8.RuneCountInString(got) > maxTitleRunes || store.FindingOrigin(got) != tc.origin {
				t.Errorf("findingTitle = %q (%d runes, %s)\nwant %q (%s)", got, utf8.RuneCountInString(got), store.FindingOrigin(got), tc.want, tc.origin)
			}
		})
	}

	// The mark a posted comment adds is held to the same bound: a P3's
	// "(optional, no reply needed)" gives way to it, and so do the last
	// words of a title the bound had cut already.
	const form = "app/views/form.js"
	e := newEnv(t)
	p := e.judgePosts(613, "COMMENTED", "COMMENT")
	p.findings = map[string]int{"P0": 0, "P1": 0, "P2": 1, "P3": 1}
	p.extra = map[string]any{"provenance": []any{
		entry("F1", "P3", short+" (optional, no reply needed)", form, 7),
		entry("F2", "P2", words, form, 9),
	}}
	review := reviewFile(t, "**Re-review 0011223 → abc1234:**\n\nNeeds changes.\n",
		inline(form, 7, "**[P3] "+short+" (in the fix for "+earlier+") (optional, no reply needed)**\n\nText."),
		inline(form, 9, "**[P2] "+words+" (missed earlier)**\n\nText."))
	res := e.postedRereview(withReview(t, p, review))
	want := map[string]string{
		"F1": short + " (in the fix for " + textx.Clip(earlier, 43) + ")",
		"F2": textx.Clip(words, 103) + " (missed earlier)",
	}
	got := e.storedTitles()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stored titles = %q\nwant %q", got, want)
	}
	for id, title := range got {
		if n := utf8.RuneCountInString(title); n > maxTitleRunes {
			t.Errorf("title of %s has %d runes, want at most %d", id, n, maxTitleRunes)
		}
	}
	if store.FindingOrigin(got["F1"]) != store.OriginFallout || store.FindingOrigin(got["F2"]) != store.OriginMissedEarlier || res.FalloutP3 != 1 {
		t.Errorf("origins = %s, %s and FalloutP3 = %d; want fallout, missed earlier and 1", store.FindingOrigin(got["F1"]),
			store.FindingOrigin(got["F2"]), res.FalloutP3)
	}
}

// Two findings on one line have two comments there: each entry takes the
// mark of the comment whose title holds its own, and none when no title or
// more than one does. A finding in the review body has no inline comment:
// it takes the mark that follows its title in the body, and none from a
// line that only names it. The mark is all that is copied: no other word of
// a comment reaches the registry.
func TestTwoCommentsOnOneLineAreMatchedByTheirTitlesAndABodyFindingByItsTitle(t *testing.T) {
	const form, total = "app/views/form.js", "app/models/total.rb"
	e := newEnv(t)
	p := e.judgePosts(614, "COMMENTED", "COMMENT")
	p.findings = map[string]int{"P0": 0, "P1": 0, "P2": 4, "P3": 2}
	p.extra = map[string]any{"provenance": []any{
		entry("F1", "P2", "Send stays enabled", form, 12),
		entry("F2", "P3", "A tap misses Send", form, 12),
		entry("F3", "P2", "The form and its job disagree on the limit", "", 0),
		entry("F4", "P2", "Totals round twice", total, 5),
		entry("F5", "P3", "The docs name the old flag", "", 0),
		entry("F6", "P2", "A rate is read before its lock", total, 0),
	}}
	body := "**Re-review 0011223 → abc1234:**\n\nNeeds changes.\n\n" +
		"3 blocking: Send stays enabled. The form and its job disagree on the limit. A rate is read before its lock.\n\n" +
		"**[P2] The form and its job disagree on the limit (missed earlier)**\n\nThe form allows 10 and the job 5.\n\n" +
		"- **[P2] A rate is read before its lock (in the fix for Totals drift (again)) and more words**\n\n" +
		"2 optional: A tap misses Send. The docs name the old flag.\n"
	review := reviewFile(t, body,
		inline(form, 12, "**[P2] Send stays enabled (missed earlier)**\n\nThe second click sends the form again (in the fix for nothing)."),
		inline(form, 12, "**[P3] A tap misses Send (in the fix for Send moves) (optional, no reply needed)**\n\nA tap near the edge does nothing."),
		inline(total, 5, "**[P2] The sum drifts (missed earlier)**\n\nText."),
		inline(total, 5, "**[P2] A rate is applied twice (missed earlier)**\n\nText."))
	e.postedRereview(withReview(t, p, review))
	want := map[string]string{
		"F1": "Send stays enabled (missed earlier)",
		"F2": "A tap misses Send (in the fix for Send moves)",
		"F3": "The form and its job disagree on the limit (missed earlier)",
		"F4": "Totals round twice",
		"F5": "The docs name the old flag",
		"F6": "A rate is read before its lock (in the fix for Totals drift (again))",
	}
	if got := e.storedTitles(); !reflect.DeepEqual(got, want) {
		t.Errorf("stored titles = %q\nwant %q", got, want)
	}
	if got := e.resultTitles(); !reflect.DeepEqual(got, want) {
		t.Errorf("titles of the registry's result = %q\nwant %q", got, want)
	}
}

// The marks are an addition to a posted review, never a condition of it: a
// review file that is missing, is no JSON, is too large or is no regular
// file leaves every title as the result has it, the round posted, and one
// warning that says so.
func TestAMissingOrBrokenReviewFileChangesNoTitleAndFailsNoRound(t *testing.T) {
	const job = "app/jobs/sync_job.rb"
	for _, tc := range []struct {
		name   string
		review string
		spoil  func(t *testing.T, file string)
	}{
		{name: "missing"},
		{name: "no JSON", review: "**[P3] A retry can wait (in the fix for An older request)**"},
		{name: "no review object", review: `["(in the fix for An older request)"]`},
		{name: "too large", review: `{"body":"` + strings.Repeat("x", reviewFileMax) + `"}`},
		{name: "a directory", spoil: func(t *testing.T, file string) {
			t.Helper()
			if err := os.Mkdir(file, 0o700); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			p := e.judgePosts(615, "COMMENTED", "COMMENT")
			p.findings = map[string]int{"P0": 0, "P1": 0, "P2": 0, "P3": 1}
			p.extra = map[string]any{"provenance": []any{entry("F1", "P3", "A retry can wait on its own unsent request", job, 30)}}
			judge := withReview(t, p, tc.review)
			if tc.spoil != nil {
				post := judge
				judge = func(f *fakeAgents, run store.Run, text string) error {
					tc.spoil(t, filepath.Join(filepath.Dir(store.Deref(run.ReportPath)), agents.PostReviewFile))
					return post(f, run, text)
				}
			}
			res := e.postedRereview(judge)
			if got, want := e.storedTitles(), map[string]string{"F1": "A retry can wait on its own unsent request"}; !reflect.DeepEqual(got, want) {
				t.Errorf("stored titles = %q, want %q", got, want)
			}
			if res.FalloutP3 != 0 || res.Findings["P3"] != 1 {
				t.Errorf("result = %+v, want 1 P3 and no fallout", res)
			}
			if ws := titleMarkWarnings(res); len(ws) != 1 {
				t.Errorf("warnings = %q, want one about the title marks", res.Warnings)
			}
		})
	}

	// A result without a posted entry reads no review file: no warning.
	e := newEnv(t)
	res := e.postedRereview(e.judgePosts(616, "COMMENTED", "COMMENT").behavior(t))
	if ws := titleMarkWarnings(res); len(ws) != 0 {
		t.Errorf("warnings of a result without provenance = %q, want none", ws)
	}
}

// A review GitHub could not verify, one the judge posted after its round
// gave up on its result, and a held one the daemon posted on the operator's
// key are adopted by the next round on the head, which counts and stores
// their findings: those take the marks of the posted review too. The
// result the registry keeps since the first round has the marks as well.
func TestAnAdoptedReviewTakesTheMarksOfItsPostedReview(t *testing.T) {
	const job = "app/jobs/sync_job.rb"
	review := reviewFile(t, "**Re-review 0011223 → abc1234:**\n\nNo blocking problems.\n",
		inline(job, 30, "**[P3] A retry can wait on its own unsent request (in the fix for An older request replaces a newer link) (optional, no reply needed)**\n\nText."))
	provenance := []any{entry("F1", "P3", "A retry can wait on its own unsent request", job, 30)}
	post := func(e *env, id int64) judgePost {
		p := e.judgePosts(id, "COMMENTED", "COMMENT")
		p.findings = map[string]int{"P0": 0, "P1": 0, "P2": 0, "P3": 1}
		p.extra = map[string]any{"provenance": provenance}
		return p
	}
	want := map[string]string{"F1": "A retry can wait on its own unsent request (in the fix for An older request replaces a newer link)"}
	adopted := func(t *testing.T, e *env, in RoundInput, id int64) {
		t.Helper()
		res, err := e.r.RunRound(e.ctx, in)
		if err != nil || res.Outcome != OutcomePosted || res.ReviewID != id {
			t.Fatalf("adopting round: result = %+v, err = %v", res, err)
		}
		if res.FalloutP3 != 1 {
			t.Errorf("FalloutP3 = %d, want 1", res.FalloutP3)
		}
		if got := e.storedTitles(); !reflect.DeepEqual(got, want) {
			t.Errorf("stored titles = %q\nwant %q", got, want)
		}
	}
	stored := func(t *testing.T, e *env) {
		t.Helper()
		if got := e.resultTitles(); !reflect.DeepEqual(got, want) {
			t.Errorf("titles of the registry's result = %q\nwant %q", got, want)
		}
		sums, err := e.st.LastReviewSummaries(e.ctx, []int64{e.pr.ID})
		if err != nil || sums[e.pr.ID].FalloutP3 != 1 {
			t.Errorf("summary = %+v, %v; want 1 fallout P3", sums[e.pr.ID], err)
		}
	}
	t.Run("a review GitHub could not verify", func(t *testing.T) {
		e := newEnv(t)
		e.ag.behaviors[agents.RoleJudge] = []behavior{withReview(t, post(e, 820), review)}
		e.gh.failLists = verifyAttempts
		if res, err := e.r.RunRound(e.ctx, e.nextRound()); err == nil || res.Outcome != OutcomeError || !strings.Contains(res.Error, "verify on GitHub") {
			t.Fatalf("unverified round: result = %+v, err = %v", res, err)
		}
		adopted(t, e, e.nextRound(), 820)
		stored(t, e)
	})
	t.Run("a late review", func(t *testing.T) {
		e := newEnv(t)
		marker := e.gaveUpRound()
		late := post(e, 821)
		late.keepWorking = true
		e.postsLate(marker, late)
		if err := os.WriteFile(filepath.Join(e.reportDir(), agents.PostReviewFile), []byte(review), 0o600); err != nil {
			t.Fatal(err)
		}
		adopted(t, e, e.nextRound(), 821)
	})
	t.Run("a held review the daemon posted", func(t *testing.T) {
		e, in := holdingEnv(t)
		e.ag.behaviors[agents.RoleJudge] = []behavior{func(f *fakeAgents, run store.Run, text string) error {
			id, dir := markerRunID(t, text), filepath.Dir(store.Deref(run.ReportPath))
			if err := os.WriteFile(filepath.Join(dir, agents.PostReviewFile), []byte(review), 0o600); err != nil {
				return err
			}
			req := github.ReviewRequest{CommitID: target, Event: "REQUEST_CHANGES", Body: "**Verdict** split"}
			if _, err := postreview.WriteHeld(dir, postreview.Options{RunID: id, HeadSHA: target}, req); err != nil {
				return err
			}
			if err := writeJudgeJSON(store.Deref(run.ReportPath), map[string]any{"status": "held", "run_id": id, "scope": ScopeSplit,
				"event": "REQUEST_CHANGES", "findings": map[string]int{"P3": 1}, "provenance": provenance}); err != nil {
				return err
			}
			return f.end(run.ID)
		}}
		res, err := e.r.RunRound(e.ctx, in)
		if err != nil || res.Outcome != OutcomeHeld {
			t.Fatalf("held round = %+v, %v", res, err)
		}
		run := e.runOf(agents.RoleJudge, KindInitial)
		if err := e.st.UpdateRun(e.ctx, run.ID, func(u *store.RunUpdate) { u.Set("review_id", int64(822)) }); err != nil {
			t.Fatal(err)
		}
		body := "**Verdict** split\n<!-- magnum:run=" + res.Held.RunID + " head=" + target[:7] + " -->"
		url := "https://github.com/talkable/talkable/pull/11920#pullrequestreview-822"
		e.gh.add(github.Review{DatabaseID: 822, State: "CHANGES_REQUESTED", Body: body, URL: url, SubmittedAt: e.st.Clock(), CommitOid: target,
			AuthorLogin: "talkable", AuthorType: "Bot"},
			github.RESTReview{ID: 822, UserLogin: "talkable[bot]", UserType: "Bot", State: "CHANGES_REQUESTED", Body: body, SubmittedAt: e.st.Clock(),
				CommitID: target, HTMLURL: url})
		in.Round++
		adopted(t, e, in, 822)
		stored(t, e)
	})
}

// The registry says where a finding comes from by its own copy of the marks
// (store.FindingOrigin): the marks the pipeline copies and keeps are the
// ones it reads.
func TestTheTitleMarksAreTheOnesTheRegistryReads(t *testing.T) {
	for mark, origin := range map[string]string{falloutMark: store.OriginFallout, missedMark: store.OriginMissedEarlier, optionalMark: store.OriginNew} {
		if got := store.FindingOrigin("A tap misses Send " + mark); got != origin {
			t.Errorf("origin of a title with %q = %s, want %s", mark, got, origin)
		}
	}
}
