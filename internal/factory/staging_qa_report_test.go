package factory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory/registry"
)

// noPDFEvents are the task's staging_qa events that say a walk's report has
// no PDF.
func (r *stagingQARig) noPDFEvents() []registry.Event {
	var out []registry.Event
	for _, ev := range r.events(r.task.ID, "staging_qa") {
		if strings.Contains(ev.Text, "no PDF of its report") {
			out = append(out, ev)
		}
	}
	return out
}

// A print that failed wrote one warning to the log, no event and nothing on
// the card: the walk's page (report.html) was in its run's folder all along,
// and nothing said so. Now the task gets one info event with the run, the
// cause in a line and the page's path; the warning stays, and the walk's
// outcome stands.
func TestAWalkWhosePrintFailsSaysOnceWhereItsHTMLIs(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	cut := "%PDF-1.4\n1 0 obj\n<<>>\nendobj\n" + strings.Repeat("x", 200)
	r.e.printPDF = pdfPrinter{Bin: "/opt/chrome", Run: hungChrome(cut), Cap: time.Minute}.printFile
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{passRow}, "walked", voidPage)
	r.step()
	for range 2 { // the ticks after say nothing more
		r.clock.Add(time.Minute)
		r.step()
	}
	if got := r.env("void"); got.State != StagingQAPassed {
		t.Fatalf("void: %s %q, want the walk's pass to stand", got.State, got.Why)
	}
	page := filepath.Join(r.layout.FactoryTaskDir(r.task.ID), filepath.FromSlash(run.Dir), qaReportHTML)
	if _, err := os.Stat(page); err != nil {
		t.Fatalf("the walk's page: %v", err)
	}
	want := fmt.Sprintf("QA on void, run 1: no PDF of its report (Chrome failed: exit status 2); its page is %s", page)
	evs := r.noPDFEvents()
	if len(evs) != 1 || evs[0].Text != want || evs[0].Phase != registry.PhaseInfo {
		t.Fatalf("events %+v, want one info event:\n%s", evs, want)
	}
	if n := strings.Count(r.log.String(), `level=WARN msg="staging QA: the walk's report"`); n != 1 {
		t.Fatalf("%d warnings of the failed print, want the log's one to stay:\n%s", n, r.log.String())
	}
}

// The case of 2026-12-24: Chrome wrote the whole PDF of run 1's report and
// its own shutdown watchdog then ended it with exit status 2, so the factory
// removed the PDF and copied nothing. The walk now ends with its PDF in its
// run's folder and its copy in [factory] qa_reports_dir, and says nothing of
// a failed print.
func TestAWalkWhoseChromeExitsHungAfterAWholePDFCopiesItsReport(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL = "" // bastion off: void alone walks
	reports := filepath.Join(t.TempDir(), "QA-reports")
	r.cfg.Factory.QAReportsDir = reports
	r.e.printPDF = pdfPrinter{Bin: "/opt/chrome", Run: hungChrome(wholePDF), Cap: time.Minute}.printFile
	run := r.toWalk("void")
	if run.N != 1 {
		t.Fatalf("the walk is run %d, want run 1", run.N)
	}
	r.verdictOf(run, []QARow{passRow}, "walked", voidPage)
	r.step()
	if got := r.env("void"); got.State != StagingQAPassed {
		t.Fatalf("void: %s %q, want passed", got.State, got.Why)
	}
	runPath := filepath.Join(r.layout.FactoryTaskDir(r.task.ID), filepath.FromSlash(run.Dir))
	if b, err := os.ReadFile(filepath.Join(runPath, qaReportPDF)); err != nil || string(b) != wholePDF {
		t.Fatalf("the run's PDF: %q %v, want the one Chrome wrote", b, err)
	}
	copied := filepath.Join(reports, r.task.JiraKey+"-QA-void-"+r.clock.Now().Local().Format("2006-01-02")+".pdf")
	if b, err := os.ReadFile(copied); err != nil || string(b) != wholePDF {
		t.Fatalf("the copy %s: %q %v, want the PDF Chrome wrote", copied, b, err)
	}
	if evs := r.noPDFEvents(); len(evs) != 0 {
		t.Fatalf("events %+v of a print that made its PDF", evs)
	}
	if strings.Contains(r.log.String(), `level=WARN msg="staging QA: the walk's report"`) {
		t.Fatalf("a warning of a print that made its PDF:\n%s", r.log.String())
	}
}
