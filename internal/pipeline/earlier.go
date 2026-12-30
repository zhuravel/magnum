package pipeline

// What a refused round left (DECISIONS "The fallback judge gets what a
// refused round finished"): a refusal ends the round before its judge posts
// (refused.go), and the PR's next round runs without the refused kind's
// roles, so a report such a role had finished reached no judge: 67 of
// codex-review's since 2026-12-01, 61 of them with findings. The engine now
// hands them to the next round (RoundInput.Earlier): the finished reports as
// candidates to decide, beside this round's, and a copy of the files the
// refused judge wrote in its scratch folder as unproven hints. A judge of
// another kind reads them; the refused kind never sees the PR again.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
)

// EarlierFilesDir is the folder of a refused round's report directory that
// holds what its judge left (EarlierWork.Files), and EarlierOwnPass the name
// of its judge's finished own pass there, by the judge role's name: the next
// round's own pass takes agents.OwnFindingsFile.
const EarlierFilesDir = "refused-files"

// EarlierOwnPass is the file of judge role's finished own pass of a refused
// round, beside the round's other reports.
func EarlierOwnPass(role string) string { return "judge-own." + role + ".md" }

// EarlierWork is what an earlier round of the PR left that a refusal ended
// before its judge posted, and that no judge has decided since.
type EarlierWork struct {
	Round   int             // that round
	RunID   string          // the refused run, which names it
	Reports []agents.Report // its finished reports, each with Earlier, the head it read
	Files   string          // the folder with what its judge left; "" = none
}

// EarlierReportFile is where the report a refused round left at path is now:
// there, or set aside by a later round on the same head that did not run its
// role (setAsideStale). "" = neither holds a report: a regular file itself,
// never what a link names.
func EarlierReportFile(path string) string {
	for _, p := range []string{path, path + staleSuffix} {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			return p
		}
	}
	return ""
}

// earlierReports are the reports of RoundInput.Earlier the judge gets: those
// of the roles this round did not run, whose file is still there. A role it
// ran has its own report, or is missing like any other: on the same head its
// new report took the old one's name.
func (rd *round) earlierReports(ctx context.Context) []agents.Report {
	w := rd.in.Earlier
	if w == nil {
		return nil
	}
	var out []agents.Report
	for _, r := range w.Reports {
		rd.mu.Lock()
		_, ran := rd.res.Reports[agents.Role(r.Role)]
		rd.mu.Unlock()
		if ran {
			continue
		}
		path := EarlierReportFile(r.Path)
		if path == "" {
			rd.warn(ctx, "%s's report of round %d, which no judge decided, cannot be read: the judge goes without it (%s)", r.Role, w.Round, filepath.Base(r.Path))
			continue
		}
		r.Path = path
		out = append(out, r)
	}
	return out
}

// addEarlier puts what a refused round left into jd (earlierReports,
// EarlierWork.Files).
func (rd *round) addEarlier(ctx context.Context, jd *agents.JudgeData) {
	w := rd.in.Earlier
	if w == nil {
		return
	}
	jd.Reports = append(jd.Reports, rd.earlierReports(ctx)...)
	if fi, err := os.Lstat(w.Files); w.Files != "" && err == nil && fi.IsDir() {
		jd.EarlierFiles = w.Files
	}
}

// noteEarlier records whether text, the judge's prompt rendered from jd,
// names all that a refused round left (RoundResult.Earlier): a prompt file of
// the user's own may leave it out, and what the judge was not told of waits
// for the next one. A judge that looks for an earlier run's review first
// (unverified.go) may find one from before this prompt: it settles nothing.
func (rd *round) noteEarlier(jd agents.JudgeData, text string) {
	paths := []string{}
	for _, r := range jd.Reports {
		if r.Earlier != "" {
			paths = append(paths, r.Path)
		}
	}
	if jd.EarlierFiles != "" {
		paths = append(paths, jd.EarlierFiles)
	}
	missing := slices.ContainsFunc(paths, func(p string) bool { return !strings.Contains(text, p) })
	rd.mu.Lock()
	rd.res.Earlier = len(paths) > 0 && !missing && rd.unverified == ""
	rd.mu.Unlock()
}
