package eval

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A run in other panes (`eval run --panes`, Run.Panes) is a trial of that
// backend: it is never a baseline, never a full replay a run in other panes
// takes its reports from, and the daemon's skill gate reads none of it
// (WithoutTrials), so a trial changes nothing the daemon decides.
func TestARunInOtherPanesIsATrialNoBaselineTakes(t *testing.T) {
	c := Case{Name: "geo", Head: sha}
	scored := &Score{Found: 1, Total: 2}
	runs := []Run{
		{ID: "1-herdr", Inputs: "aaa", ReviewerInputs: "rrr", Cases: []CaseRun{{Case: "geo", Head: sha, Score: scored, Outcome: "dry_run", ReportDir: "/r/1"}}},
		{ID: "2-trial", Inputs: "aaa", ReviewerInputs: "rrr", Panes: "herdr-core",
			Cases: []CaseRun{{Case: "geo", Head: sha, Score: scored, Outcome: "dry_run", ReportDir: "/r/2"}}},
		{ID: "3-trial-judge", Inputs: "aaa", ReviewerInputs: "rrr", Panes: "herdr-core",
			Cases: []CaseRun{{Case: "geo", Head: sha, Score: scored, JudgeOnly: true, ReportsRun: "1-herdr"}}},
	}
	if got := Baselines(runs, "aaa", c); len(got) != 1 || got[0].Run != "1-herdr" {
		t.Fatalf("Baselines = %+v, want the run in the configured panes alone", got)
	}
	if got := JudgeBaselines(runs, "aaa", c, "1-herdr"); len(got) != 1 || got[0].Run != "1-herdr" {
		t.Fatalf("JudgeBaselines = %+v, want the run in the configured panes alone", got)
	}
	if got := WithoutTrials(runs); len(got) != 1 || got[0].ID != "1-herdr" || len(runs) != 3 {
		t.Fatalf("WithoutTrials = %+v (runs now %d), want 1-herdr and runs unchanged", got, len(runs))
	}
	if r, _, ok := FullReplayFor(runs, "geo", sha, &Run{ReviewerInputs: "rrr"}); !ok || r.ID != "1-herdr" {
		t.Fatalf("a full replay for a run in the configured panes: %s %v, want 1-herdr", r.ID, ok)
	}
	if r, _, ok := FullReplayFor(runs, "geo", sha, &Run{ReviewerInputs: "rrr", Panes: "herdr-core"}); !ok || r.ID != "2-trial" {
		t.Fatalf("a full replay for a trial of herdr-core: %s %v, want 2-trial", r.ID, ok)
	}
	if _, _, ok := FullReplayFor(runs, "geo", sha, &Run{ReviewerInputs: "rrr", Panes: "rex"}); ok {
		t.Fatal("a trial of rex took another backend's reports")
	}
	if got := runs[1].ReviewedOtherwise(Run{ReviewerInputs: "rrr"}); !strings.Contains(got, "herdr-core") {
		t.Errorf("a trial against the configured panes: %q, want the backend named", got)
	}
	if got := runs[0].ReviewedOtherwise(Run{ReviewerInputs: "rrr", Panes: "rex"}); !strings.Contains(got, "configured panes") {
		t.Errorf("the configured panes against a trial: %q", got)
	}
}

// A trial's inputs name its backend, so that they match no replay's in the
// configured panes; unknown inputs stay unknown, and the configured panes
// keep their inputs.
func TestATrialsInputsNameItsBackend(t *testing.T) {
	for _, c := range []struct{ inputs, panes, want string }{
		{"0123456789ab", "herdr-core", "0123456789ab+herdr-core"},
		{"0123456789ab", "rex", "0123456789ab+rex"},
		{"0123456789ab", "", "0123456789ab"},
		{"", "rex", ""},
	} {
		if got := TrialInputs(c.inputs, c.panes); got != c.want {
			t.Errorf("TrialInputs(%q, %q) = %q, want %q", c.inputs, c.panes, got, c.want)
		}
	}
}

// A trial's report names its panes in the header, sums its cases' shadow
// tally into one line, and its comparison names the other run's panes when
// they differ; a run in the configured panes reads as before.
func TestATrialsReportNamesItsPanesAndItsShadow(t *testing.T) {
	r := sampleRun()
	r.Panes = "herdr-core"
	r.Cases[0].Shadow = []Shadow{
		{Kind: "claude", Pair: "hooks/pane", Agreed: 90, Differed: 10},
		{Kind: "claude", Pair: "pane/transcript", Agreed: 9, Differed: 1},
	}
	r.Cases[1].Shadow = []Shadow{
		{Kind: "codex", Pair: "hooks/pane", Agreed: 1, Differed: 1},
		{Kind: "claude", Pair: "hooks/pane", Agreed: 92, Differed: 8},
		{Kind: "claude", Pair: "hooks/transcript", Agreed: 19, Differed: 1},
		{Kind: "claude", Pair: "pane/transcript", Agreed: 10},
	}
	prev := Run{ID: "20261003-101500", Cases: []CaseRun{{Score: &Score{Found: 3, Total: 5, Noise: 5}}}}
	got := text(r, &prev)
	for _, want := range []string{
		"run 20261004-153000  \"sol judge\"  magnum 6824a5e (dirty)  panes herdr-core\n",
		"\nshadow (herdr-core): claude hooks/pane 91% of 200, turn ends hooks/transcript 95% of 20, pane/transcript 95% of 20; codex hooks/pane 50% of 2\n",
		"\nvs 20261003-101500 (in the configured panes): recall 60% → 80%",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("WriteText lacks %q:\n%s", want, got)
		}
	}
	var md strings.Builder
	WriteMarkdown(&md, r)
	for _, want := range []string{
		"- Panes: herdr-core (`magnum eval run --panes herdr-core`, a scratch destination of their own)\n",
		"- Shadow: claude hooks/pane 91% of 200, turn ends hooks/transcript 95% of 20, pane/transcript 95% of 20; codex hooks/pane 50% of 2\n",
	} {
		if !strings.Contains(md.String(), want) {
			t.Errorf("WriteMarkdown lacks %q:\n%s", want, md.String())
		}
	}
	plain := sampleRun()
	plainPrev := prev
	plainPrev.Panes = "rex"
	if got := text(plain, &plainPrev); strings.Contains(got, "shadow") || strings.Contains(got, "  panes") ||
		!strings.Contains(got, "vs 20261003-101500 (in rex's eval panes): recall") {
		t.Errorf("a run in the configured panes against a trial of rex:\n%s", got)
	}
	md.Reset()
	WriteMarkdown(&md, plain)
	if strings.Contains(md.String(), "Panes") || strings.Contains(md.String(), "Shadow") {
		t.Errorf("a run in the configured panes names panes or a shadow:\n%s", md.String())
	}
}

// RunsSince loads the runs whose id says they started at or after a time
// (an id is local time), oldest first, and skips the older ones and what is
// no run, so `magnum status` reads the last day's trials alone.
func TestRunsSinceSkipsTheOlderRuns(t *testing.T) {
	root := t.TempDir()
	since := time.Date(2026, 12, 5, 9, 0, 0, 0, time.Local)
	for _, at := range []time.Time{since.Add(-time.Second), since, since.Add(2 * time.Hour), since.Add(2 * time.Hour)} {
		id, dir, err := NewRunDir(root, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := SaveRun(dir, Run{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if err := SaveRun(filepath.Join(root, "stray"), Run{ID: "stray"}); err != nil {
		t.Fatal(err)
	}
	runs, err := RunsSince(root, since)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range runs {
		ids = append(ids, r.ID)
	}
	if want := []string{"20261205-090000", "20261205-110000", "20261205-110000-2"}; !slices.Equal(ids, want) {
		t.Fatalf("RunsSince = %v, want %v", ids, want)
	}
	if runs, err := RunsSince(filepath.Join(root, "none"), since); err != nil || len(runs) != 0 {
		t.Fatalf("a missing root: %v, %v", runs, err)
	}
}

// AddShadow sums counts per kind and pair, kinds and pairs in order, a
// pair without a reading left out; ShadowText puts the turn ends' pairs
// (those against the transcript) after the passes'.
func TestAddShadowSumsPerKindAndPair(t *testing.T) {
	got := AddShadow(
		[]Shadow{{Kind: "codex", Pair: "pane/transcript", Agreed: 1}, {Kind: "claude", Pair: "hooks/pane", Agreed: 3, Differed: 1}},
		[]Shadow{{Kind: "claude", Pair: "hooks/pane", Agreed: 1}, {Kind: "claude", Pair: "hooks/transcript"}, {Kind: "codex", Pair: "hooks/pane", Differed: 2}},
	)
	want := []Shadow{
		{Kind: "claude", Pair: "hooks/pane", Agreed: 4, Differed: 1},
		{Kind: "codex", Pair: "hooks/pane", Differed: 2},
		{Kind: "codex", Pair: "pane/transcript", Agreed: 1},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("AddShadow = %+v, want %+v", got, want)
	}
	if s := ShadowText(got); s != "claude hooks/pane 80% of 5; codex hooks/pane 0% of 2, turn ends pane/transcript 100% of 1" {
		t.Fatalf("ShadowText = %q", s)
	}
	if s := ShadowText([]Shadow{{Kind: "codex", Pair: "pane/transcript", Agreed: 2, Differed: 1}}); s != "codex turn ends pane/transcript 66% of 3" {
		t.Fatalf("turn ends alone: %q", s)
	}
	if s := ShadowText(nil); s != "" {
		t.Fatalf("no reading: %q", s)
	}
}
