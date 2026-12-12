package eval

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/textx"
)

const runFile = "run.json"

// CaseRun is one case of a replay: what became of the review round and, when it left a result,
// the score.
type CaseRun struct {
	Case       string    `json:"case"`
	Kind       string    `json:"kind,omitempty"` // the case's kind (Case.Kind): "" posted, KindLocal
	PR         string    `json:"pr"`
	Head       string    `json:"head"`
	Outcome    string    `json:"outcome"` // dry_run, error, needs_attention, usage_limit, skipped, ...
	Error      string    `json:"error,omitempty"`
	ResultFile string    `json:"result_file,omitempty"` // absolute path of the judge result
	ReportDir  string    `json:"report_dir,omitempty"`
	Started    time.Time `json:"started,omitzero"`
	Finished   time.Time `json:"finished,omitzero"`
	Score      *Score    `json:"score,omitempty"` // nil when there was no result to score
	// Notes is what notes the judge read (HashNotes): file -> SHA-256, "" for a notes file there
	// was none of; nil when the run withheld them (Run.NoNotes) or did not record them.
	Notes map[string]string `json:"notes,omitempty"`
	// CodexBefore and CodexAfter are the Codex budget used (percent, in Codex's whole points) as
	// the gauge read when the case started and when it ended; nil when it could not be read. The
	// gauge counts every Codex session of the account, live rounds included.
	CodexBefore *float64 `json:"codex_before,omitempty"`
	CodexAfter  *float64 `json:"codex_after,omitempty"`
	// JudgeOnly: the judge alone reviewed, on the reviewers' reports of the case in run ReportsRun,
	// the newest full replay of it at the same head (FullReplayFor; `magnum eval run --judge-only`).
	JudgeOnly  bool   `json:"judge_only,omitempty"`
	ReportsRun string `json:"reports_run,omitempty"`
	// Findings are what a local case was scored on: its round's findings as the factory acts on
	// them (evalrun.LocalResult's, a question marked), then the review's body; Rescore scores them
	// again. A posted case's are re-read from ResultFile, so they are not kept.
	Findings []Finding `json:"findings,omitempty"`
	// Inputs are what a local case's replay read (evalrun.LocalReviewInputs: its round's reviewer
	// reads the factory's local reviewer prompt, which the run's Inputs leave out), or a posted
	// case's replayed without Codex (NoCodexJudge: the hash of the roles it ran, marked so no replay
	// with Codex matches it); "" for another posted case, whose inputs are the run's, and for a
	// local replay from before they were recorded (CaseInputs).
	Inputs string `json:"inputs,omitempty"`
	// NoCodexJudge is the judge of a posted case's replay that ran without Codex, its PR flagged
	// (a Codex flag in magnum's registry, or an earlier refused replay of it): the roles magnum's
	// rounds of a flagged PR run, this judge in the judge's place (evalrun.RunCase); "" for a case
	// replayed with the watch's roles.
	NoCodexJudge string `json:"no_codex_judge,omitempty"`
	// Shadow is the case's shadow tally in a trial of another backend (Run.Panes): how often its
	// agents' hooks, pane status and transcript agreed (Shadow); nil in the configured panes.
	Shadow []Shadow `json:"shadow,omitempty"`
}

// outcomeDryRun is a replay's outcome when the judge wrote its planned review (pipeline.OutcomeDryRun).
const outcomeDryRun = "dry_run"

// FullReplayFor finds the replay a judge-only replay of case caseName at head takes its reviewers'
// reports from: the newest run whose case of that name reviewed head with every role (not JudgeOnly),
// ended a scored dry run and, unless like is nil, whose reviewers read what the judge-only replay's
// would, like's (ReviewedOtherwise: the same reviewer inputs and notes setting). A nil like takes any
// such run, so a refusal can name the newest. runs are oldest first (ListRuns); ok is false when none
// did.
func FullReplayFor(runs []Run, caseName, head string, like *Run) (Run, CaseRun, bool) {
	for _, r := range slices.Backward(runs) {
		if like != nil && r.ReviewedOtherwise(*like) != "" {
			continue
		}
		for _, cr := range r.Cases {
			if cr.Case == caseName && cr.Head == head && cr.Score != nil && !cr.JudgeOnly && cr.Outcome == outcomeDryRun {
				return r, cr, true
			}
		}
	}
	return Run{}, CaseRun{}, false
}

// ReviewedOtherwise says how r's reviewers read other inputs than like's would ("" = they read the
// same): other reviewer inputs (ReviewerInputs; a run that recorded none, from before they were
// recorded, counts as other), or the notes given where like withholds them or withheld where like
// gives them (NoNotes: the reviewers' prompts point at the notes too), or other panes (Panes: a
// trial of a backend takes the reports of a trial of the same backend alone, and a run in the
// configured panes never a trial's). The notes' content is not compared: it moves with every
// curation, and a judge-only replay measures a judge change on the same reports, not on the notes
// the reviewers read then.
func (r Run) ReviewedOtherwise(like Run) string {
	switch {
	case r.Panes != like.Panes:
		return "its reviewers ran in " + panesLabel(r.Panes)
	case r.ReviewerInputs == "":
		return "it recorded no reviewer inputs"
	case r.ReviewerInputs != like.ReviewerInputs:
		return "its reviewers read other prompts or stakes lines, or ran with another role config"
	case r.NoNotes && !like.NoNotes:
		return "its reviewers were given no notes (--no-notes)"
	case !r.NoNotes && like.NoNotes:
		return "its reviewers were given the notes"
	}
	return ""
}

// Points is how far the Codex gauge moved while the case ran; ok is false when either reading is
// missing or the window reset in between (the gauge fell).
func (c CaseRun) Points() (float64, bool) {
	if c.CodexBefore == nil || c.CodexAfter == nil || *c.CodexAfter < *c.CodexBefore {
		return 0, false
	}
	return *c.CodexAfter - *c.CodexBefore, true
}

// Run is one replay of a corpus.
type Run struct {
	ID       string            `json:"id"`               // sortable, e.g. 20261004-153000
	Label    string            `json:"label"`            // free text
	Commit   string            `json:"commit"`           // magnum's git HEAD (short) when the run started, "" unknown
	Dirty    bool              `json:"dirty"`            // magnum's checkout had uncommitted changes
	Models   map[string]string `json:"models,omitempty"` // role name -> model, "" = the kind's default
	Corpus   string            `json:"corpus"`           // corpus path
	Started  time.Time         `json:"started,omitzero"`
	Finished time.Time         `json:"finished,omitzero"`
	Cases    []CaseRun         `json:"cases"`
	// Inputs identifies what the review read besides the PR and the notes: a hash of the judge
	// skill, the roles' prompts, the role config, the stakes lines and the simplification caps
	// (max_simplifications; "" in runs before it was recorded). Baselines matches on it.
	Inputs string `json:"inputs,omitempty"`
	// ReviewerInputs is the part of Inputs the reviewer roles read: their prompts, role config and
	// the stakes lines, the judges' and the simplification caps left out ("" in runs before it was
	// recorded). A judge-only replay takes the reports of a full replay whose reviewers read what
	// its own would (FullReplayFor).
	ReviewerInputs string `json:"reviewer_inputs,omitempty"`
	NoNotes        bool   `json:"no_notes,omitempty"` // no role was given the notes (--no-notes)
	// Candidate is the directory whose prompts and judge skill the run replayed (--candidate,
	// evalrun.WithCandidate); "" = the configured ones.
	Candidate string `json:"candidate,omitempty"`
	// CorpusAlone is set when the run read Corpus alone (--corpus FILE), without the learned corpus
	// the daemon writes; `eval score` reads it alone again. Runs before it was recorded read both.
	CorpusAlone bool `json:"corpus_alone,omitempty"`
	// Panes is the backend whose scratch destination the run's panes ran in (`magnum eval run
	// --panes`: "herdr-core", "rex"), a trial of that backend; "" = the configured review panes, as
	// every run before it. A trial is no baseline (Baselines, JudgeBaselines), its full replays give
	// their reports only to a trial of the same backend (ReviewedOtherwise), and the daemon's skill
	// gate reads none (WithoutTrials).
	Panes string `json:"panes,omitempty"`
}

// Totals sums the scored cases of a run.
type Totals struct {
	Cases           int // all cases of the run
	Scored          int // cases that have a score
	Found           int
	Total           int
	Noise           int
	Simplifications int
	SeverityOK      int
	Recall          float64 // Found/Total, 0 when Total is 0
	Absent          int     // absent defects of the scored cases (Score.Absent)
	AbsentHits      int     // the ones a finding reported (Score.AbsentHits): false positives
}

// Totals adds up the scores of the run. Cases without a score count in Cases only.
func (r Run) Totals() Totals {
	t := Totals{Cases: len(r.Cases)}
	for _, c := range r.Cases {
		if c.Score == nil {
			continue
		}
		t.Scored++
		t.Found += c.Score.Found
		t.Total += c.Score.Total
		t.Noise += c.Score.Noise
		t.Simplifications += c.Score.Simplifications
		t.SeverityOK += c.Score.SeverityOK()
		t.Absent += c.Score.Absent
		t.AbsentHits += len(c.Score.AbsentHits)
	}
	if t.Total > 0 {
		t.Recall = float64(t.Found) / float64(t.Total)
	}
	return t
}

// SaveRun writes dir/run.json atomically (a temporary file in dir, then a rename), mode 0600; dir is
// created with mode 0700.
func SaveRun(dir string, r Run) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("eval: save run %s: %w", r.ID, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("eval: save run %s: %w", r.ID, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("eval: save run %s: %w", r.ID, err)
	}
	defer root.Close()
	if err := fsx.WriteFileAtomicIn(root, runFile, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("eval: save run %s: %w", r.ID, err)
	}
	return nil
}

// LoadRun reads dir/run.json.
func LoadRun(dir string) (Run, error) {
	data, err := os.ReadFile(filepath.Join(dir, runFile))
	if err != nil {
		return Run{}, fmt.Errorf("eval: load run: %w", err)
	}
	var r Run
	if err := json.Unmarshal(data, &r); err != nil {
		return Run{}, fmt.Errorf("eval: load run %s: %w", dir, err)
	}
	if r.ID == "" {
		r.ID = filepath.Base(dir)
	}
	return r, nil
}

// ListRuns loads every root/*/run.json, oldest ID first. A directory without a readable run.json is
// skipped; a missing root has no runs.
func ListRuns(root string) ([]Run, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("eval: list runs: %w", err)
	}
	var runs []Run
	for _, e := range entries {
		if r, err := LoadRun(filepath.Join(root, e.Name())); err == nil {
			runs = append(runs, r)
		}
	}
	slices.SortStableFunc(runs, func(a, b Run) int { return cmp.Compare(a.ID, b.ID) })
	return runs, nil
}

// RunsSince is ListRuns of the runs whose id (RunIDFormat, in local time, as `magnum eval run`
// names a run) says they started at or after since: an older run's file, and a directory whose name
// is no run id, are not read. A missing root has no runs.
func RunsSince(root string, since time.Time) ([]Run, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("eval: list runs: %w", err)
	}
	var runs []Run
	for _, e := range entries {
		name := e.Name()
		if len(name) < len(RunIDFormat) {
			continue
		}
		at, err := time.ParseInLocation(RunIDFormat, name[:len(RunIDFormat)], time.Local)
		if err != nil || at.Before(since) {
			continue
		}
		if r, err := LoadRun(filepath.Join(root, name)); err == nil {
			runs = append(runs, r)
		}
	}
	slices.SortStableFunc(runs, func(a, b Run) int { return cmp.Compare(a.ID, b.ID) })
	return runs, nil
}

// rescoreError starts the Error a rescore sets; a rescore that succeeds clears one.
const rescoreError = "rescore: "

// Rescore recomputes the score of every case of r from its saved result file against the current
// defects of the corpus, so a corrected match expression takes effect without running the agents
// again. read loads a file (os.ReadFile when nil). The run it returns is a copy; r is not changed.
//
// A case the corpus no longer has, or that has no result file, keeps its score. A case the corpus
// now pins to another head than the run reviewed keeps its score (the defects name the new head's
// lines), and so does a result that cannot be read or parsed; either sets Error to say so when the
// case has a score or no other error. A rescore that succeeds clears an Error an earlier one set.
// A local case (CaseRun.Kind KindLocal) that was scored is scored again on the findings the run
// kept (CaseRun.Findings), its result file unread; one the corpus now has as another kind of case
// keeps its score and says so.
func Rescore(r Run, c *Corpus, read func(path string) ([]byte, error)) Run {
	if read == nil {
		read = os.ReadFile
	}
	out := r
	out.Cases = slices.Clone(r.Cases)
	out.Models = maps.Clone(r.Models)
	if c == nil {
		return out
	}
	byName := make(map[string]Case, len(c.Cases))
	for _, cs := range c.Cases {
		byName[cs.Name] = cs
	}
	for i := range out.Cases {
		cr := &out.Cases[i]
		cs, ok := byName[cr.Case]
		if !ok || cr.ResultFile == "" {
			continue
		}
		if cr.Head != "" && cs.Head != cr.Head {
			noteRescore(cr, fmt.Sprintf("the corpus pins %s, the run reviewed %s: score kept; run the case again",
				textx.ShortSHA(cs.Head), textx.ShortSHA(cr.Head)))
			continue
		}
		if cs.Kind != cr.Kind {
			noteRescore(cr, "the corpus has it as another kind of case now: score kept; run the case again")
			continue
		}
		var res Result
		var err error
		switch {
		case cr.Kind == KindLocal && cr.Score == nil:
			continue // a local round that was not scored (a role it went without, a refusal) has nothing to score again
		case cr.Kind == KindLocal:
			res = Result{Status: cr.Score.Status, Event: cr.Score.Event, Findings: cr.Findings}
		default:
			var data []byte
			if data, err = read(cr.ResultFile); err == nil {
				res, err = ParseResult(data)
			}
		}
		if err != nil {
			noteRescore(cr, err.Error())
			continue
		}
		sc := ScoreCase(cs, res)
		cr.Score = &sc
		if strings.HasPrefix(cr.Error, rescoreError) {
			cr.Error = ""
		}
	}
	return out
}

// noteRescore says why cr was not rescored, unless it has no score to keep
// and an error of its own (the round's) that says more.
func noteRescore(cr *CaseRun, why string) {
	if cr.Score != nil || cr.Error == "" || strings.HasPrefix(cr.Error, rescoreError) {
		cr.Error = rescoreError + why
	}
}

// codexLine is the Codex points the cases of r used ("codex: +2 points (geo +1, copy +1)"), the
// cases whose points are unknown left out; "" when none is known.
func codexLine(r Run) string {
	var total float64
	var each []string
	for _, c := range r.Cases {
		if p, ok := c.Points(); ok {
			total += p
			each = append(each, fmt.Sprintf("%s %+g", c.Case, p))
		}
	}
	if len(each) == 0 {
		return ""
	}
	return fmt.Sprintf("codex: %+g points (%s)", total, strings.Join(each, ", "))
}

// WriteText writes the human report of r: a table with one row per case and a total, how many
// absent defects were hit (when the run has any), the Codex points the cases used, then, when prev
// is not nil, how the totals moved since it and which cases read other notes than in prev, then one
// line per missed defect, per absent defect hit and per case error.
func WriteText(w io.Writer, r Run, prev *Run) {
	fmt.Fprintln(w, runHeader(r))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CASE\tPR\tFOUND\tSEV\tNOISE\tSIMPL\tOUTCOME")
	for _, c := range r.Cases {
		if c.Score == nil {
			fmt.Fprintf(tw, "%s\t%s\t-\t-\t-\t-\t%s\n", c.Case, c.PR, c.Outcome)
			continue
		}
		s := c.Score
		fmt.Fprintf(tw, "%s\t%s\t%d/%d\t%d/%d\t%d\t%d\t%s\n",
			c.Case, c.PR, s.Found, s.Total, s.SeverityOK(), s.Found, s.Noise, s.Simplifications, c.Outcome)
	}
	t := r.Totals()
	fmt.Fprintf(tw, "total\t\t%s\t%d/%d\t%d\t%d\n", foundWithRecall(t), t.SeverityOK, t.Found, t.Noise, t.Simplifications)
	tw.Flush()
	if t.Absent > 0 {
		fmt.Fprintf(w, "absent defects: %d of %d hit\n", t.AbsentHits, t.Absent)
	}
	if line := codexLine(r); line != "" {
		fmt.Fprintln(w, line)
	}
	if s := ShadowText(runShadow(r)); s != "" {
		fmt.Fprintf(w, "shadow (%s): %s\n", r.Panes, s)
	}
	if prev != nil {
		p := prev.Totals()
		where := ""
		if prev.Panes != r.Panes {
			where = " (in " + panesLabel(prev.Panes) + ")"
		}
		fmt.Fprintf(w, "vs %s%s: recall %d%% → %d%% (%+d pts), noise %d → %d",
			prev.ID, where, percent(p.Recall), percent(t.Recall), percent(t.Recall)-percent(p.Recall), p.Noise, t.Noise)
		if t.Absent > 0 || p.Absent > 0 {
			fmt.Fprintf(w, ", absent hits %d → %d", p.AbsentHits, t.AbsentHits)
		}
		fmt.Fprintln(w)
		for _, d := range notesDiff(r, *prev) {
			fmt.Fprintf(w, "notes differ from %s: %s\n", prev.ID, d)
		}
	}
	for _, c := range r.Cases {
		if c.Score == nil {
			continue
		}
		for _, d := range c.Score.Defects {
			if !d.Found {
				fmt.Fprintf(w, "missed: %s/%s %q\n", c.Case, d.ID, d.Title)
			}
		}
	}
	for _, c := range r.Cases {
		if c.Score == nil {
			continue
		}
		for _, d := range c.Score.AbsentHits {
			fmt.Fprintf(w, "absent hit: %s/%s %q (%s)\n", c.Case, d.ID, d.Title, cmp.Or(d.Severity, "no severity"))
		}
	}
	for _, c := range r.Cases {
		if c.Error != "" {
			fmt.Fprintf(w, "error: %s: %s\n", c.Case, firstLine(c.Error, 100))
		}
	}
}

// WriteMarkdown writes the report of r as markdown (report.md): a summary table, then per case each
// defect as found or missed with its severity, and the findings that matched no defect.
func WriteMarkdown(w io.Writer, r Run) {
	fmt.Fprintf(w, "# Eval run %s\n\n", r.ID)
	if r.Label != "" {
		fmt.Fprintf(w, "- Label: %s\n", r.Label)
	}
	if m := magnumVersion(r); m != "" {
		fmt.Fprintf(w, "- Magnum: %s\n", m)
	}
	if r.Corpus != "" {
		fmt.Fprintf(w, "- Corpus: `%s`\n", r.Corpus)
	}
	if r.Candidate != "" {
		fmt.Fprintf(w, "- Candidate (prompts and skill): `%s`\n", r.Candidate)
	}
	if r.Inputs != "" {
		fmt.Fprintf(w, "- Inputs (skill, prompts, roles): `%s`\n", r.Inputs)
	}
	if r.NoNotes {
		fmt.Fprintf(w, "- Notes: withheld\n")
	}
	if r.Panes != "" {
		fmt.Fprintf(w, "- Panes: %s (`magnum eval run --panes %s`, a scratch destination of their own)\n", r.Panes, r.Panes)
	}
	if s := ShadowText(runShadow(r)); s != "" {
		fmt.Fprintf(w, "- Shadow: %s\n", s)
	}
	if line := codexLine(r); line != "" {
		fmt.Fprintf(w, "- Codex: %s\n", strings.TrimPrefix(line, "codex: "))
	}
	if len(r.Models) > 0 {
		var roles []string
		for _, role := range slices.Sorted(maps.Keys(r.Models)) {
			model := r.Models[role]
			if model == "" {
				model = "default"
			}
			roles = append(roles, role+"="+model)
		}
		fmt.Fprintf(w, "- Models: %s\n", strings.Join(roles, ", "))
	}
	if !r.Started.IsZero() {
		fmt.Fprintf(w, "- Started: %s\n", r.Started.Format(time.RFC3339))
	}
	fmt.Fprintf(w, "\n## Summary\n\n| Case | PR | Found | Severity | Noise | Simplifications | Outcome |\n|---|---|---|---|---|---|---|\n")
	for _, c := range r.Cases {
		if c.Score == nil {
			fmt.Fprintf(w, "| %s | %s | - | - | - | - | %s |\n", c.Case, c.PR, c.Outcome)
			continue
		}
		s := c.Score
		fmt.Fprintf(w, "| %s | %s | %d/%d | %d/%d | %d | %d | %s |\n",
			c.Case, c.PR, s.Found, s.Total, s.SeverityOK(), s.Found, s.Noise, s.Simplifications, c.Outcome)
	}
	t := r.Totals()
	fmt.Fprintf(w, "| **total** | | %s | %d/%d | %d | %d | |\n", foundWithRecall(t), t.SeverityOK, t.Found, t.Noise, t.Simplifications)
	if t.Absent > 0 {
		fmt.Fprintf(w, "\nAbsent defects hit: %d of %d (each a false positive).\n", t.AbsentHits, t.Absent)
	}
	for _, c := range r.Cases {
		fmt.Fprintf(w, "\n## %s\n\n%s", c.Case, c.PR)
		if c.Head != "" {
			fmt.Fprintf(w, " at `%s`", head(c.Head, 12))
		}
		fmt.Fprintf(w, ", outcome %s", c.Outcome)
		if c.JudgeOnly {
			fmt.Fprintf(w, ", the judge alone on the reviewers' reports of run %s", c.ReportsRun)
		}
		if c.NoCodexJudge != "" {
			fmt.Fprintf(w, ", without Codex (its PR is flagged), %s judging", c.NoCodexJudge)
		}
		fmt.Fprintln(w)
		if c.Error != "" {
			fmt.Fprintf(w, "\nError: %s\n", firstLine(c.Error, 100))
		}
		if c.Score == nil {
			fmt.Fprintf(w, "\nNo result to score.\n")
			continue
		}
		fmt.Fprintln(w)
		for _, d := range c.Score.Defects {
			fmt.Fprintf(w, "- %s `%s` %s%s\n", defectVerdict(d), d.ID, d.Title, defectSeverity(d))
		}
		for _, d := range c.Score.AbsentHits {
			fmt.Fprintf(w, "- hit `%s` %s (%s, %s)\n", d.ID, d.Title, cmp.Or(d.Severity, "no severity"), absentRule(d))
		}
		if c.Score.Absent > 0 {
			fmt.Fprintf(w, "\nAbsent defects: %d of %d hit.\n", len(c.Score.AbsentHits), c.Score.Absent)
		}
		if len(c.Score.Unmatched) > 0 {
			fmt.Fprintf(w, "\nUnmatched findings:\n\n")
			for _, f := range c.Score.Unmatched {
				fmt.Fprintf(w, "- `%s` %s\n", findingPlace(f), firstLine(f.Body, 100))
			}
		}
	}
}

func runHeader(r Run) string {
	h := "run " + r.ID
	if r.Label != "" {
		h += fmt.Sprintf("  %q", r.Label)
	}
	if m := magnumVersion(r); m != "" {
		h += "  " + m
	}
	if r.Candidate != "" {
		h += "  candidate " + r.Candidate
	}
	if slices.ContainsFunc(r.Cases, func(c CaseRun) bool { return c.JudgeOnly }) {
		h += "  judge-only"
	}
	if r.Panes != "" {
		h += "  panes " + r.Panes
	}
	return h
}

// magnumVersion is "magnum 6824a5e (dirty)", or "" when neither the commit nor a dirty tree is known.
func magnumVersion(r Run) string {
	var parts []string
	if r.Commit != "" {
		parts = append(parts, r.Commit)
	}
	if r.Dirty {
		parts = append(parts, "(dirty)")
	}
	if len(parts) == 0 {
		return ""
	}
	return "magnum " + strings.Join(parts, " ")
}

func foundWithRecall(t Totals) string {
	return fmt.Sprintf("%d/%d (%d%%)", t.Found, t.Total, percent(t.Recall))
}

func percent(f float64) int { return int(math.Round(f * 100)) }

func defectVerdict(d DefectResult) string {
	if d.Found {
		return "found"
	}
	return "missed"
}

// defectSeverity describes the severity of a defect for the markdown report; a question defect's
// is a question's ("wanted a P2 question").
func defectSeverity(d DefectResult) string {
	want := d.Want
	if d.Question {
		want = "a " + strings.TrimSpace(d.Want+" question")
	}
	switch {
	case !d.Found && want != "":
		return " (wanted " + want + ")"
	case !d.Found:
		return ""
	}
	got := "no severity"
	if d.Severity != "" {
		got = d.Severity
	}
	if d.Question {
		got = "a " + strings.TrimSpace(d.Severity+" question")
	}
	switch {
	case want == "":
		return " (" + got + ")"
	case d.SeverityOK:
		return " (" + got + ", wanted " + want + ")"
	default:
		return " (" + got + ", below the wanted " + want + ")"
	}
}

// absentRule says what an absent defect that was hit asked for.
func absentRule(d DefectResult) string {
	if d.Want == "" {
		return "must be absent"
	}
	return "must be absent at " + d.Want + " or stronger"
}

func findingPlace(f Finding) string {
	switch {
	case f.Path == "":
		return "(no path)"
	case f.Line <= 0:
		return f.Path
	default:
		return fmt.Sprintf("%s:%d", f.Path, f.Line)
	}
}

// firstLine is the first line of s that is not blank, at most n runes.
func firstLine(s string, n int) string {
	return textx.Clip(textx.FirstLine(s), n)
}
