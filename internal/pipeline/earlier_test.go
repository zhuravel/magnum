package pipeline

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
)

// refusedLeft writes what refused round 1 left on another head and returns
// it: the reports of claude-review and of a role no later round runs, one
// whose file is gone, and the refused judge's files.
func refusedLeft(t *testing.T, e *env) *EarlierWork {
	t.Helper()
	dir := e.layout.ReviewDir("talkable", "talkable", 11920, "0011223344556677")
	files := filepath.Join(dir, EarlierFilesDir)
	if err := os.MkdirAll(files, 0o700); err != nil {
		t.Fatal(err)
	}
	w := &EarlierWork{Round: 1, RunID: "r-refused", Files: files}
	for _, role := range []string{string(agents.RoleClaude), "gone-review", "other-review"} {
		path := filepath.Join(dir, role+".md")
		if role != "gone-review" {
			if err := os.WriteFile(path, []byte("[P2] "+role+" finding\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		w.Reports = append(w.Reports, agents.Report{Role: role, Path: path, Status: ReportOK, Earlier: "0011223"})
	}
	return w
}

// earlierRoles are the roles of the reports of jd an earlier round finished.
func earlierRoles(jd agents.JudgeData) []string {
	var out []string
	for _, r := range jd.Reports {
		if r.Earlier != "" {
			out = append(out, r.Role)
		}
	}
	return out
}

// The judge gets the reports a refused round finished beside this round's
// own: not those of a role that has a report of this round, nor one whose
// file is gone. Its own review stays free to approve: the round misses no
// report.
func TestTheJudgeGetsTheReportsOfARefusedRound(t *testing.T) {
	e := newEnv(t)
	fa := captureJudge(e)
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(602, "COMMENTED", "COMMENT").behavior(t)}
	in := e.input(KindInitial)
	in.Earlier = refusedLeft(t, e)
	res, err := e.r.RunRound(e.ctx, in)
	if err != nil || res.Outcome != OutcomePosted || !res.Earlier {
		t.Fatalf("RunRound = %+v, %v, want a posted review that decided the earlier work", res, err)
	}
	jd := fa.data(t)
	if got := earlierRoles(jd); !slices.Equal(got, []string{"other-review"}) {
		t.Errorf("earlier reports of %v, want other-review's alone", got)
	}
	if jd.EarlierFiles != in.Earlier.Files {
		t.Errorf("EarlierFiles = %q, want %q", jd.EarlierFiles, in.Earlier.Files)
	}
	if n := len(res.Reports); n == 0 || res.Reports["other-review"].Status != "" {
		t.Errorf("the round's own reports = %v", res.Reports)
	}
	if evs := e.eventsOf("round.warning"); len(evs) > 1 {
		t.Errorf("warnings = %v", evs)
	}
}

// A role whose turn failed this round is missing, as in any round: on the
// same head the path of its earlier report holds whatever that turn wrote.
func TestAnEarlierReportOfARoleThisRoundRanIsNotGiven(t *testing.T) {
	e := newEnv(t)
	fa := captureJudge(e)
	e.ag.behaviors[agents.RoleClaude] = []behavior{endSilently(), endSilently(), endSilently()}
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(602, "COMMENTED", "COMMENT").behavior(t)}
	in := e.input(KindInitial)
	in.Earlier = refusedLeft(t, e)
	in.Earlier.Files = filepath.Join(t.TempDir(), "gone")
	if res, err := e.r.RunRound(e.ctx, in); err != nil || res.Outcome != OutcomePosted || !res.Earlier {
		t.Fatalf("RunRound = %+v, %v", res, err)
	}
	jd := fa.data(t)
	if got := earlierRoles(jd); !slices.Equal(got, []string{"other-review"}) {
		t.Errorf("earlier reports of %v", got)
	}
	if !slices.ContainsFunc(jd.Reports, func(r agents.Report) bool { return r.Role == string(agents.RoleClaude) && r.Missing }) {
		t.Errorf("claude-review is not missing in %+v", jd.Reports)
	}
	if jd.EarlierFiles != "" {
		t.Errorf("EarlierFiles = %q for a folder that is gone", jd.EarlierFiles)
	}
}

// Without earlier work a round's result claims none was decided.
func TestARoundWithoutEarlierWorkDecidesNone(t *testing.T) {
	e := newEnv(t)
	e.ag.behaviors[agents.RoleJudge] = []behavior{e.judgePosts(602, "COMMENTED", "COMMENT").behavior(t)}
	if res, err := e.r.RunRound(e.ctx, e.input(KindInitial)); err != nil || res.Earlier {
		t.Fatalf("RunRound = %+v, %v", res, err)
	}
}

// A prompt of the user's own that does not name the reports told the judge
// nothing of them: the review it posts decided none.
func TestAPromptThatLeavesTheEarlierReportsOutDecidesNone(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{{"reports: /r/a.md and the files in /r/refused-files", true}, {"reports: /r/a.md", false}, {"review the PR", false}} {
		rd := &round{}
		rd.noteEarlier(agents.JudgeData{Reports: []agents.Report{{Path: "/r/this-round.md"}, {Path: "/r/a.md", Earlier: "0011223"}}, EarlierFiles: "/r/refused-files"}, tc.text)
		if rd.res.Earlier != tc.want {
			t.Errorf("prompt %q: Earlier = %v, want %v", tc.text, rd.res.Earlier, tc.want)
		}
	}
	rd := &round{unverified: "r-old"} // the review it finds may be from before this prompt
	if rd.noteEarlier(agents.JudgeData{Reports: []agents.Report{{Path: "/r/a.md", Earlier: "0011223"}}}, "/r/a.md"); rd.res.Earlier {
		t.Error("an earlier run's review decided reports its judge never got")
	}
	rd = &round{}
	if rd.noteEarlier(agents.JudgeData{Reports: []agents.Report{{Path: "/r/this-round.md"}}}, "/r/this-round.md"); rd.res.Earlier {
		t.Error("a round without earlier work decided some")
	}
}

// On the refused head a round sets aside the reports of its roles, also of
// one it then skips (claude-simplify runs once): that report is given from
// where it went. A link in a report's place is no report.
func TestAReportSetAsideOnTheSameHeadIsStillGiven(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "claude-simplify.md")
	if got := EarlierReportFile(path); got != "" {
		t.Errorf("no report: %q", got)
	}
	if err := os.WriteFile(path+staleSuffix, []byte("finding\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := EarlierReportFile(path); got != path+staleSuffix {
		t.Errorf("a report set aside: %q", got)
	}
	if err := os.Symlink(path+staleSuffix, path); err != nil {
		t.Fatal(err)
	}
	if got := EarlierReportFile(path); got != path+staleSuffix {
		t.Errorf("a link in the report's place: %q", got)
	}
}
