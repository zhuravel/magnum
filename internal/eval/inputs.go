package eval

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// HashNotes is the SHA-256 (hex) of each notes file a replay gives the judge: the repository's
// notes file, keyed by its base name ("" when there is none), and every regular file under its
// harness directory dir, keyed by the directory's base name and the path below it ("web/qa.sh").
// Two runs whose maps differ for a case gave its judge other notes (WriteText says so).
func HashNotes(file, dir string) (map[string]string, error) {
	out := map[string]string{filepath.Base(file): ""}
	switch b, err := os.ReadFile(file); {
	case err == nil:
		out[filepath.Base(file)] = hashHex(b)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("eval: hash notes: %w", err)
	}
	err := filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		switch {
		case err != nil && errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			return err
		case !de.Type().IsRegular():
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(filepath.Join(filepath.Base(dir), rel))] = hashHex(b)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("eval: hash notes: %w", err)
	}
	return out, nil
}

func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// notesDiff says how the notes the judge of each case of r read differ from what the same case of
// prev read, one line per case that differs ("geo (web.md changed, web/qa.sh new)"). A case only
// one run has, or whose notes a run did not record (runs before HashNotes), is not compared; a run
// that withheld the notes (--no-notes) differs from one whose judge read any.
func notesDiff(r, prev Run) []string {
	var out []string
	for _, c := range r.Cases {
		i := slices.IndexFunc(prev.Cases, func(p CaseRun) bool { return p.Case == c.Case })
		if i < 0 {
			continue
		}
		cur, curOK := caseNotes(r, c)
		old, oldOK := caseNotes(prev, prev.Cases[i])
		if !curOK || !oldOK {
			continue
		}
		var what []string
		switch {
		case r.NoNotes && prev.NoNotes:
		case r.NoNotes || prev.NoNotes:
			if len(nonEmpty(cur))+len(nonEmpty(old)) > 0 {
				what = append(what, "withheld in "+cmpID(r, prev))
			}
		default:
			for _, name := range slices.Sorted(maps.Keys(union(cur, old))) {
				a, b := old[name], cur[name]
				switch {
				case a == b:
				case a == "":
					what = append(what, name+" new")
				case b == "":
					what = append(what, name+" gone")
				default:
					what = append(what, name+" changed")
				}
			}
		}
		if len(what) > 0 {
			out = append(out, fmt.Sprintf("%s (%s)", c.Case, strings.Join(what, ", ")))
		}
	}
	return out
}

// caseNotes is what notes c of r read: none when r withheld them; ok is false when r did not record them.
func caseNotes(r Run, c CaseRun) (map[string]string, bool) {
	if r.NoNotes {
		return nil, true
	}
	return c.Notes, c.Notes != nil
}

// cmpID names the run of the two that withheld the notes.
func cmpID(r, prev Run) string {
	if r.NoNotes {
		return r.ID
	}
	return prev.ID
}

func nonEmpty(m map[string]string) map[string]string {
	return maps.Collect(func(yield func(string, string) bool) {
		for k, v := range m {
			if v != "" && !yield(k, v) {
				return
			}
		}
	})
}

func union(a, b map[string]string) map[string]string {
	out := maps.Clone(a)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, b)
	return out
}

// CaseInputs are the inputs replay cr of run r read, which Baselines, JudgeBaselines and NewestReplay
// match on: the case's own (CaseRun.Inputs, a local case's round or a posted case's replay without
// Codex), else the run's (Run.Inputs). A
// local case's replay that recorded none ran before its round's reviewer read the factory's local
// reviewer prompt: it read the posted one, as no local round does, so its inputs are "", which no
// inputs match.
func CaseInputs(r Run, cr CaseRun) string {
	switch {
	case cr.Inputs != "":
		return cr.Inputs
	case cr.Kind == KindLocal:
		return ""
	}
	return r.Inputs
}

// Baseline is a stored replay of a case that a run with the same inputs need not repeat.
type Baseline struct {
	Run    string    // the stored run's ID
	Commit string    // magnum's commit that ran it
	Case   CaseRun   // the case as that run recorded it
	At     time.Time // when the run replayed the case (ReplayedAt)
}

// Baselines lists, newest run first, the stored replays of c that a run with inputs (Run.Inputs:
// the judge skill, the roles' prompts, the role config, the stakes lines and the simplification
// caps; a local case's own, CaseInputs) may reuse instead of replaying c: replays that recorded the
// same inputs in runs from a clean checkout in the configured panes (never a trial of another backend, Run.Panes), whose case of
// c's name reviewed c's head with every role (not a judge-only replay, CaseRun.JudgeOnly) and has a score. Unknown inputs ("")
// reuse nothing. The inputs leave
// magnum's code out, so the caller decides whether the code of Commit reviews as its own does
// (eval-at.sh compares the Go files of the two commits).
func Baselines(runs []Run, inputs string, c Case) []Baseline {
	var out []Baseline
	if inputs == "" {
		return nil
	}
	for _, r := range slices.Backward(runs) {
		if r.Dirty || r.Panes != "" {
			continue
		}
		for _, cr := range r.Cases {
			if cr.Case == c.Name && cr.Head == c.Head && cr.Score != nil && !cr.JudgeOnly && CaseInputs(r, cr) == inputs {
				out = append(out, Baseline{Run: r.ID, Commit: r.Commit, Case: cr, At: ReplayedAt(r, cr)})
				break
			}
		}
	}
	return out
}

// JudgeBaselines lists, newest run first, the stored replays of c whose judge read inputs on the
// reviewer reports of run reports (the full replay a judge-only replay of c takes them from,
// FullReplayFor): that run's own case of c when it recorded inputs, and judge-only replays of c on
// its reports (CaseRun.ReportsRun) that recorded inputs; clean runs with a score only, as for
// Baselines. Comparing a judge-only candidate with one of these, never with another full replay,
// keeps the reviewers' variance between two full replays out of the comparison. A trial of another
// backend (Run.Panes) is none, as for Baselines.
func JudgeBaselines(runs []Run, inputs string, c Case, reports string) []Baseline {
	if inputs == "" || reports == "" {
		return nil
	}
	var out []Baseline
	for _, r := range slices.Backward(runs) {
		if r.Dirty || r.Panes != "" {
			continue
		}
		for _, cr := range r.Cases {
			if cr.Case != c.Name || cr.Head != c.Head || cr.Score == nil || CaseInputs(r, cr) != inputs {
				continue
			}
			if cr.JudgeOnly && cr.ReportsRun == reports || !cr.JudgeOnly && r.ID == reports {
				out = append(out, Baseline{Run: r.ID, Commit: r.Commit, Case: cr, At: ReplayedAt(r, cr)})
				break
			}
		}
	}
	return out
}

// ReplayedAt is when run r replayed its case cr: the case's start, else the run's (zero when neither
// was recorded). A run can outlive many of its cases' replays (the skill gate replays a lost guard's
// base into the base run it made at its first baseline), so its own start dates only its first.
func ReplayedAt(r Run, cr CaseRun) time.Time {
	if !cr.Started.IsZero() {
		return cr.Started
	}
	return r.Started
}

// RunsBefore is runs as they stood at t: each run with only the cases it replayed before t
// (ReplayedAt; an undated replay counts as before), a run left with none dropped. A zero t keeps them
// all. runs is not changed.
func RunsBefore(runs []Run, t time.Time) []Run {
	if t.IsZero() {
		return runs
	}
	var out []Run
	for _, r := range runs {
		r.Cases = slices.DeleteFunc(slices.Clone(r.Cases), func(cr CaseRun) bool { return !ReplayedAt(r, cr).Before(t) })
		if len(r.Cases) > 0 {
			out = append(out, r)
		}
	}
	return out
}

// Replay is a stored replay of a case (NewestReplay): the run that made it, the inputs it read
// (CaseInputs: the run's, a local case's own; "" before they were recorded), when it replayed the case (ReplayedAt) and the case as
// the run recorded it.
type Replay struct {
	Run    string
	Inputs string
	At     time.Time
	Case   CaseRun
}

// NewestReplay is the newest stored replay of c at the head the corpus pins that has a score, a full
// or a judge-only one, from a clean checkout or not, leaving out the replays that read inputs skip
// (CaseInputs; "" leaves none out; the skill gate leaves out its candidate's own): the one replayed last
// (ReplayedAt), in whatever run, two dated alike ordered by their runs (oldest first: ListRuns) and
// within a run by their order. ok is false when there is none.
func NewestReplay(runs []Run, c Case, skip string) (Replay, bool) {
	var out Replay
	ok := false
	for _, r := range runs {
		for _, cr := range r.Cases {
			in := CaseInputs(r, cr)
			if cr.Case != c.Name || cr.Head != c.Head || cr.Score == nil || skip != "" && in == skip {
				continue
			}
			if at := ReplayedAt(r, cr); !ok || !at.Before(out.At) {
				out, ok = Replay{Run: r.ID, Inputs: in, At: at, Case: cr}, true
			}
		}
	}
	return out, ok
}
