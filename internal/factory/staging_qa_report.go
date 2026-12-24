package factory

// The PDF report of each judged staging walk (qa_pdf.go): once the factory
// judged a walk's verdict (checkWalk), its report is written off the loop,
// report.html and report.pdf in the run's folder, printed by the factory's
// own headless Chrome, and copied into [factory] qa_reports_dir when the
// key is set, as <KEY>-QA-<env>-<YYYY-MM-DD>.pdf (copyQAReport). A report
// that cannot be written, printed or copied is logged, and the walk's
// outcome stands: the report never fails a walk. A print that fails after
// the page was written says so once in a staging_qa event that names the
// page (noPDF): the log's warning alone left the walk looking as if it had
// no report at all.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/textx"
)

// reportWalk writes the PDF report of run, which ended judged from its
// verdict v, off the loop on the daemon's background group: its rows are
// the verdict's, with the acceptance checks' words (the run's checks file,
// checksDir), its key the issue's (else PR-<number>, or task-<id> for a
// task of a free prompt).
func (e *Engine) reportWalk(q *qaSubject, env config.FactoryStaging, run stagingQARun, v QAVerdict) {
	printer := e.printPDF
	if printer == nil {
		c, ok := e.d.Copies.(*copySet)
		if !ok {
			return // no browser to print with (a test's fakes without the seam)
		}
		printer = c.PrintPDF
	}
	runDir := filepath.Join(e.qaDir(q), filepath.FromSlash(run.Dir))
	checks := readAcceptanceChecks(e.checksDir(q, run))
	key := cmp.Or(q.jira, "task-"+strconv.FormatInt(q.t.ID, 10))
	if q.taskless() {
		key = cmp.Or(q.jira, "PR-"+strconv.Itoa(q.pr.Number))
	}
	r := qaReport{Key: key, Title: q.title(), Repo: q.pr.Repo, PR: q.pr.Number, Env: env.Name, URL: env.URL, Head: run.Head, Run: run.N,
		Started: run.Started, Ended: run.Ended, Outcome: run.Outcome, Why: run.Why, Rows: qaReportRows(v, checks)}
	dir, copyTo := e.cfg.Factory.QAReportsPath(e.home())
	label, subject := q.key(), *q
	e.bg.Go(func() {
		pdf, err := writeQAReportFile(e.bgCtx, runDir, r, printer)
		if err != nil {
			e.log.Warn("staging QA: the walk's report", "subject", label, "env", env.Name, "run", run.N,
				"err", textx.FirstLine(execx.Redact(err.Error())))
			e.noPDF(&subject, env.Name, run.N, runDir, err)
			return
		}
		if !copyTo {
			return
		}
		at, err := copyQAReport(pdf, dir, key, env.Name, e.now())
		if err != nil {
			e.log.Warn("staging QA: copy the walk's report", "subject", label, "env", env.Name, "run", run.N,
				"err", textx.FirstLine(execx.Redact(err.Error())))
			return
		}
		e.log.Info("staging QA: the walk's report", "subject", label, "env", env.Name, "run", run.N, "copy", at)
	})
}

// noPDF says, in one staging_qa info event of subject q, that run n of its
// walk of env has no PDF of its report for err, and where the report's page
// is: report.html in the run's folder runDir, which the factory wrote before
// the print. With no page there (the report did not render, or could not be
// written) nothing is said: the log's warning is all there is. The event is
// written though the daemon stops: a print its stop cut left no PDF either.
func (e *Engine) noPDF(q *qaSubject, env string, n int, runDir string, err error) {
	page := filepath.Join(runDir, qaReportHTML)
	if fi, statErr := os.Stat(page); statErr != nil || !fi.Mode().IsRegular() {
		return
	}
	e.qaEvent(context.WithoutCancel(e.bgCtx), q, registry.PhaseInfo,
		fmt.Sprintf("QA on %s, run %d: no PDF of its report (%s); its page is %s", env, n, printCause(err), page))
}

// printCause is the cause of a failed print err in a line for an event:
// masked, without the "print the QA report:" the printer and its caller each
// put first and without the tail of Chrome's output (the log's warning keeps
// that), at most 200 runes.
func printCause(err error) string {
	const lead = "print the QA report: "
	s := textx.FirstLine(execx.Redact(err.Error()))
	for strings.HasPrefix(s, lead) {
		s = s[len(lead):]
	}
	s, _, _ = strings.Cut(s, "; its output: ")
	return textx.Clip(s, 200)
}

// home is the daemon's home folder, where a qa_reports_dir of ~/ starts:
// HOME as the daemon reads it (getenv), else the user's, "" when neither
// is known.
func (e *Engine) home() string {
	getenv := e.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if h := getenv("HOME"); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return h
}

// readAcceptanceChecks are the acceptance checks of acceptance.json in
// dir, none when it is not there or does not read (the report then shows
// the rows with their ids alone).
func readAcceptanceChecks(dir string) []AcceptanceCheck {
	b, err := os.ReadFile(filepath.Join(dir, acceptanceFile))
	if err != nil {
		return nil
	}
	var a AcceptanceFile
	if json.Unmarshal(b, &a) != nil {
		return nil
	}
	return a.Checks
}
