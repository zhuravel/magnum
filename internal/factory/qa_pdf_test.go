package factory

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/store/storetest"
)

// writeTestFile writes body to path, its folders made.
func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// pngURI is the data: URI a report embeds for a shot with body.
func pngURI(body string) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(body))
}

// A report has a row for each row of the verdict, in its order: the check's
// text is the acceptance check's point, else its Then, and "" for an id the
// acceptance file does not have; the page is the row's page with its path
// (the query dropped) and the shot the page's.
func TestAQAReportRowsTakeTheChecksTextAndThePagesShot(t *testing.T) {
	v := QAVerdict{
		Pages: []QAPage{{ID: "P1", Path: "/campaigns/1?token=abc#top", Shot: "shots/p1.png"}, {ID: "P2", Path: "/settings", Shot: ""}},
		Rows: []QARow{
			{Check: "A2", Result: QARowFail, Page: "P1", Why: "the button is gone"},
			{Check: "A1", Result: QARowPass, Page: "P2", Why: "shown"},
			{Check: "A9", Result: QARowBlocked, Cause: QACauseHarn, Page: "P7", Why: "signed out"},
			{Check: "A3", Result: QARowBlocked, Cause: QACauseApp, Why: "no page"},
		},
	}
	checks := []AcceptanceCheck{{ID: "A1", Point: "The settings page lists the plan", Then: "ignored"},
		{ID: "A2", Then: "The campaign has a Save button"}, {ID: "A1", Point: "a repeated id never wins"}}
	got := qaReportRows(v, checks)
	want := []qaReportRow{
		{ID: "A2", Check: "The campaign has a Save button", Result: QARowFail, Note: "the button is gone", Page: "P1 /campaigns/1", Shot: "shots/p1.png"},
		{ID: "A1", Check: "The settings page lists the plan", Result: QARowPass, Note: "shown", Page: "P2 /settings"},
		{ID: "A9", Result: QARowBlocked, Cause: QACauseHarn, Note: "signed out", Page: "P7"},
		{ID: "A3", Result: QARowBlocked, Cause: QACauseApp, Note: "no page"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows\n got %+v\nwant %+v", got, want)
	}
	if rows := qaReportRows(QAVerdict{}, checks); rows == nil || len(rows) != 0 {
		t.Errorf("rows of a verdict with none = %#v, want an empty list", rows)
	}
}

// Everything a report shows besides its own words is data: the walker's
// notes, the check's text, the title and the ids are escaped, so none of
// them opens a tag or leaves an attribute. The page shows the counts, the
// short head and a class by result.
func TestAQAReportEscapesTheWalkersWords(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "p1.png"), pngMagic+"page")
	r := qaReport{
		Key: "PROJ-<b>1", Title: `Fix "the" <script>alert(1)</script> flow`, Repo: "example/app", PR: 12, Env: "stag<i>ing",
		URL: "https://staging.example.test/?a=1&b=<2>", Head: "0123456789abcdef0123456789abcdef01234567", Run: 2,
		Started: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC), Ended: time.Date(2026, 12, 9, 10, 4, 30, 0, time.UTC),
		Outcome: "defects", Why: "one <check> failed",
		Rows: []qaReportRow{
			{ID: `A1" onerror="x`, Check: "<script>alert(2)</script>", Result: QARowPass, Note: "<img src=x onerror=alert(3)>", Shot: "p1.png"},
			{ID: "A2", Check: "Plain", Result: QARowFail, Note: "line one\nline two"},
			{ID: "A3", Check: "Third", Result: QARowBlocked, Cause: QACauseHarn, Page: "P1 </td>", Note: "no sign-in"},
			{ID: "A4", Check: "Fourth", Result: "PASS<script>"},
		},
	}
	page, err := renderQAReport(dir, r)
	if err != nil {
		t.Fatal(err)
	}
	out := string(page)
	for _, raw := range []string{"<script", "<b>", "<i>", "<img src=x", `onerror="x`, "<check>", "</td>", "<2>"} {
		if strings.Contains(out, raw) {
			t.Errorf("the report holds %q unescaped", raw)
		}
	}
	for _, want := range []string{"&lt;script&gt;alert(2)&lt;/script&gt;", "&lt;img src=x onerror=alert(3)&gt;", "PROJ-&lt;b&gt;1",
		"example/app#12", "0123456789ab<", "4 checks: 1 PASS, 1 FAIL, 1 BLOCKED", `class="row pass"`, `class="row fail"`,
		`class="row blocked"`, `class="row other"`, "Cause: harness", "(4m30s)", "line one\nline two", "@page { size: A4;"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks %q", want)
		}
	}
	if strings.Contains(out, "0123456789abc") {
		t.Error("the head is not cut to its short form")
	}
}

// A shot is embedded only as the PNG it is, from a regular file inside the
// run's folder and at most 8 MiB: a path out of the folder (or a file there
// by a link), a file that is no PNG, a missing one or a larger one shows
// that there is no screenshot instead, and a row with no shot says so.
func TestAQAReportEmbedsOnlyPNGShotsInsideTheRunFolder(t *testing.T) {
	outer := t.TempDir()
	dir := filepath.Join(outer, "run-1")
	writeTestFile(t, filepath.Join(outer, "secret.png"), pngMagic+"outside the folder")
	writeTestFile(t, filepath.Join(dir, "shots", "ok.png"), pngMagic+"the page")
	writeTestFile(t, filepath.Join(dir, "shots", "text.png"), "just words")
	writeTestFile(t, filepath.Join(dir, "shots", "big.png"), pngMagic+strings.Repeat("x", qaShotMax))
	if err := os.Symlink(filepath.Join(outer, "secret.png"), filepath.Join(dir, "shots", "link.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("ok.png", filepath.Join(dir, "shots", "inside-link.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "shots", "dir.png"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := qaReport{Rows: []qaReportRow{
		{ID: "A1", Result: QARowPass, Shot: "shots/ok.png"},
		{ID: "A2", Result: QARowPass, Shot: "../secret.png"},
		{ID: "A3", Result: QARowPass, Shot: filepath.Join(outer, "secret.png")},
		{ID: "A4", Result: QARowPass, Shot: "shots/link.png"},
		{ID: "A5", Result: QARowPass, Shot: "shots/inside-link.png"},
		{ID: "A6", Result: QARowPass, Shot: "shots/text.png"},
		{ID: "A7", Result: QARowPass, Shot: "shots/big.png"},
		{ID: "A8", Result: QARowPass, Shot: "shots/missing.png"},
		{ID: "A9", Result: QARowPass, Shot: "shots/dir.png"},
		{ID: "A10", Result: QARowPass},
	}}
	page, err := renderQAReport(dir, r)
	if err != nil {
		t.Fatal(err)
	}
	out := string(page)
	if n := strings.Count(out, "data:image/png;base64,"); n != 1 || !strings.Contains(out, pngURI(pngMagic+"the page")) {
		t.Errorf("%d shots embedded, want the one PNG of ok.png", n)
	}
	if strings.Contains(out, base64.StdEncoding.EncodeToString([]byte("outside the folder"))) {
		t.Error("a file outside the run's folder was read")
	}
	for _, want := range []string{"no screenshot (its path leaves the run&#39;s folder)", "no screenshot (the file is not a regular file)",
		"no screenshot (the file is not a PNG)", "no screenshot (the file is larger than 8 MiB)", "no screenshot (the file is missing)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the report lacks %q", want)
		}
	}
	if n := strings.Count(out, "no screenshot"); n != 9 {
		t.Errorf("%d rows say no screenshot, want 9 of the 10", n)
	}
}

// The page stops embedding shots past 48 MiB in all: a later row shows that
// the limit is reached, and the page itself stays within it.
func TestAQAReportStopsEmbeddingPastItsSizeLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "big.png"), pngMagic+strings.Repeat("x", 6<<20))
	var rows []qaReportRow
	for i := range 8 {
		rows = append(rows, qaReportRow{ID: "A" + strconv.Itoa(i+1), Result: QARowPass, Shot: "big.png"})
	}
	page, err := renderQAReport(dir, qaReport{Rows: rows})
	if err != nil {
		t.Fatal(err)
	}
	out := string(page)
	embedded, refused := strings.Count(out, "data:image/png;base64,"), strings.Count(out, "the report&#39;s size limit is reached")
	if embedded == 0 || refused == 0 || embedded+refused != 8 {
		t.Fatalf("%d shots embedded and %d refused, want some of each over the 8 rows", embedded, refused)
	}
	if len(page) > qaEmbedMax+(1<<20) {
		t.Errorf("the page is %d bytes, want at most the 48 MiB of shots and a page's own markup", len(page))
	}
}

// A run folder that cannot be opened is an error, not a report of no shots.
func TestAQAReportOfAMissingRunFolderIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := renderQAReport(filepath.Join(t.TempDir(), "gone"), qaReport{}); err == nil {
		t.Fatal("renderQAReport of a missing folder succeeded")
	}
}

// A walk with no check still gets a page that says so.
func TestAQAReportWithNoRowsSaysSo(t *testing.T) {
	t.Parallel()
	page, err := renderQAReport(t.TempDir(), qaReport{Key: "PROJ-1"})
	if err != nil {
		t.Fatal(err)
	}
	if out := string(page); !strings.Contains(out, "0 checks: 0 PASS, 0 FAIL, 0 BLOCKED") || !strings.Contains(out, "recorded no acceptance check") {
		t.Errorf("the page of a walk with no rows:\n%s", out)
	}
}

// The page is written private as report.html in the run's folder, the PDF is
// made beside it by the printer it is given, and its path is returned; a
// printer that fails leaves the page and fails the call.
func TestTheReportFileIsWrittenThenPrinted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var gotHTML, gotPDF string
	pdf, err := writeQAReportFile(t.Context(), dir, qaReport{Key: "PROJ-1", Rows: []qaReportRow{{ID: "A1", Result: QARowPass}}},
		func(_ context.Context, htmlPath, pdfPath string) error {
			gotHTML, gotPDF = htmlPath, pdfPath
			return os.WriteFile(pdfPath, []byte("%PDF-1.7"), 0o600)
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "report.pdf"); pdf != want || gotPDF != want || gotHTML != filepath.Join(dir, "report.html") {
		t.Errorf("pdf %q, printed %q to %q; want report.html to report.pdf in %s", pdf, gotHTML, gotPDF, dir)
	}
	fi, err := os.Stat(gotHTML)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("report.html: %v, %v; want a private file", fi, err)
	}
	if b, _ := os.ReadFile(gotHTML); !bytes.Contains(b, []byte("PROJ-1")) {
		t.Errorf("report.html holds %q, want the page", b)
	}

	boom := errors.New("no Chrome")
	if pdf, err := writeQAReportFile(t.Context(), dir, qaReport{}, func(context.Context, string, string) error { return boom }); !errors.Is(err, boom) || pdf != "" {
		t.Errorf("a failing printer: %q, %v; want its error and no path", pdf, err)
	}
}

// The copy is named <KEY>-QA-<env>-<day>.pdf, private, with the PDF's bytes;
// a name taken (a second walk of the day) is never replaced: the next free
// -2, -3 and so on is taken, and 99 names are the limit.
func TestTheReportCopyTakesTheNextFreeName(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "report.pdf")
	writeTestFile(t, src, "%PDF-1.7 report")
	dir := filepath.Join(t.TempDir(), "QA-reports")
	day := time.Date(2026, 12, 9, 12, 0, 0, 0, time.Local)
	var got []string
	for range 3 {
		p, err := copyQAReport(src, dir, "PROJ-123", "staging-void", day)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, filepath.Base(p))
		if b, err := os.ReadFile(p); err != nil || string(b) != "%PDF-1.7 report" {
			t.Errorf("copy %s holds %q, %v", p, b, err)
		}
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("copy %s: %v, %v; want a private file", p, fi, err)
		}
	}
	want := []string{"PROJ-123-QA-staging-void-2026-12-09.pdf", "PROJ-123-QA-staging-void-2026-12-09-2.pdf", "PROJ-123-QA-staging-void-2026-12-09-3.pdf"}
	if !slices.Equal(got, want) {
		t.Errorf("names %v, want %v", got, want)
	}

	full := t.TempDir()
	for i := 1; i <= qaReportCopyMax; i++ {
		name := "PROJ-1-QA-bart-2026-12-09.pdf"
		if i > 1 {
			name = fmt.Sprintf("PROJ-1-QA-bart-2026-12-09-%d.pdf", i)
		}
		writeTestFile(t, filepath.Join(full, name), "mine")
	}
	if p, err := copyQAReport(src, full, "PROJ-1", "bart", day); err == nil {
		t.Errorf("a folder with all the names taken: copy %s, want an error", p)
	}
}

// A folder the copy makes is private (0700, its new parents too); one that
// is there keeps its mode.
func TestTheReportCopyMakesItsFolderPrivate(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "report.pdf")
	writeTestFile(t, src, "%PDF-1.7")
	day := time.Date(2026, 12, 9, 12, 0, 0, 0, time.Local)
	base := t.TempDir()

	fresh := filepath.Join(base, "Documents", "QA-reports")
	if _, err := copyQAReport(src, fresh, "PROJ-1", "void", day); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{fresh, filepath.Dir(fresh)} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v, %v; want a private folder", d, fi, err)
		}
	}

	shared := filepath.Join(base, "Shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := copyQAReport(src, shared, "PROJ-1", "void", day); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(shared); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("the existing folder: %v, %v; want its mode kept", fi, err)
	}
}

// No separator reaches the copy's name: a key or an env with a slash, dots
// or spaces stays in the folder, an empty one is named unknown, and the day
// is the local one.
func TestTheReportCopyKeepsSeparatorsOutOfItsName(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "report.pdf")
	writeTestFile(t, src, "%PDF-1.7")
	dir := t.TempDir()
	day := time.Date(2026, 12, 9, 23, 30, 0, 0, time.UTC)
	for _, tc := range []struct{ key, env, want string }{
		{"../../etc/passwd", "a/b\\c", "etc-passwd-QA-a-b-c-"},
		{"PR 12 (x)", "v.1_a", "PR-12--x--QA-v.1_a-"},
		{"", "", "unknown-QA-unknown-"},
		{"..", "..hidden", "unknown-QA-hidden-"},
	} {
		p, err := copyQAReport(src, dir, tc.key, tc.env, day)
		if err != nil {
			t.Errorf("key %q env %q: %v", tc.key, tc.env, err)
			continue
		}
		want := tc.want + day.Local().Format("2006-01-02") + ".pdf"
		if filepath.Dir(p) != dir || filepath.Base(p) != want {
			t.Errorf("key %q env %q: copied to %s, want %s in %s", tc.key, tc.env, p, want, dir)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 4 {
		t.Errorf("the folder holds %d entries (%v), want the 4 copies", len(entries), err)
	}
}

// A relative folder, a missing PDF and a folder that is a file are errors,
// and none leaves a file behind.
func TestTheReportCopyRefusesWhatItCannotCopy(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 9, 12, 0, 0, 0, time.Local)
	src := filepath.Join(t.TempDir(), "report.pdf")
	writeTestFile(t, src, "%PDF-1.7")
	if _, err := copyQAReport(src, "QA-reports", "PROJ-1", "void", day); err == nil || !strings.Contains(err.Error(), "not absolute") {
		t.Errorf("a relative folder: %v, want it refused", err)
	}
	dir := t.TempDir()
	if p, err := copyQAReport(filepath.Join(dir, "gone.pdf"), dir, "PROJ-1", "void", day); err == nil {
		t.Errorf("a missing PDF: copied to %s", p)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("the folder holds %d entries after a copy that failed, want none", len(entries))
	}
	file := filepath.Join(dir, "afile")
	writeTestFile(t, file, "x")
	if p, err := copyQAReport(src, file, "PROJ-1", "void", day); err == nil {
		t.Errorf("a folder that is a file: copied to %s", p)
	}
}

// printRun is what a fake Chrome saw.
type printRun struct {
	bin            string
	args, env      []string
	deadline       time.Time
	profileExisted bool
}

// fakeChrome is a chromeRunner that records its call and writes pdf (nothing
// when write is nil) to the file --print-to-pdf names.
func fakeChrome(seen *printRun, write func(path string) error) chromeRunner {
	return func(ctx context.Context, bin string, args, env []string) ([]byte, error) {
		seen.bin, seen.args, seen.env = bin, args, env
		seen.deadline, _ = ctx.Deadline()
		for _, a := range args {
			if dir, ok := strings.CutPrefix(a, "--user-data-dir="); ok {
				fi, err := os.Stat(dir)
				seen.profileExisted = err == nil && fi.IsDir()
			}
			if path, ok := strings.CutPrefix(a, "--print-to-pdf="); ok && write != nil {
				if err := write(path); err != nil {
					return []byte("write failed"), err
				}
			}
		}
		return nil, nil
	}
}

// The PDF is printed by a one-shot headless Chrome of the factory's own
// flags (no DevTools, no blank page) with a new profile in the page's
// folder, which is gone after, a header-less print to the PDF's path of the
// page's file: URL, and the cap of 60 s on its context.
func TestPrintPDFRunsAOneShotChromeWithAFreshProfile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	html, pdf := filepath.Join(dir, "my report.html"), filepath.Join(dir, "report.pdf")
	writeTestFile(t, html, "<html></html>")
	var seen printRun
	p := pdfPrinter{Bin: "/opt/chrome", Env: []string{"A=1"}, Cap: qaPrintCap,
		Run: fakeChrome(&seen, func(path string) error { return os.WriteFile(path, []byte("%PDF-1.7\n"), 0o600) })}
	before := time.Now()
	if err := p.printFile(t.Context(), html, pdf); err != nil {
		t.Fatal(err)
	}
	if seen.bin != "/opt/chrome" || !slices.Equal(seen.env, []string{"A=1"}) {
		t.Errorf("ran %q with env %v", seen.bin, seen.env)
	}
	var profile string
	for _, a := range seen.args {
		if d, ok := strings.CutPrefix(a, "--user-data-dir="); ok {
			profile = d
		}
		if strings.HasPrefix(a, "--remote-debugging") || a == "about:blank" {
			t.Errorf("the one-shot Chrome has %s", a)
		}
	}
	if filepath.Dir(profile) != dir || !strings.HasPrefix(filepath.Base(profile), "pdf-profile-") || !seen.profileExisted {
		t.Errorf("profile %q (existed while it ran: %v), want a new pdf-profile-* folder in %s", profile, seen.profileExisted, dir)
	}
	if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the profile is still there after the print: %v", err)
	}
	for _, want := range []string{"--headless=new", "--no-pdf-header-footer", "--print-to-pdf=" + pdf, "--no-first-run", "--disable-extensions"} {
		if !slices.Contains(seen.args, want) {
			t.Errorf("args %v have no %s", seen.args, want)
		}
	}
	if last := seen.args[len(seen.args)-1]; last != "file://"+strings.ReplaceAll(html, " ", "%20") {
		t.Errorf("the last arg is %q, want the file: URL of %s", last, html)
	}
	if d := seen.deadline.Sub(before); d < qaPrintCap-5*time.Second || d > qaPrintCap+5*time.Second {
		t.Errorf("the print's deadline is %s ahead, want the cap of %s", d, qaPrintCap)
	}
}

// A print succeeds only with a PDF: a Chrome that exits well with no file,
// an empty one or one that is no PDF fails, and so does one that fails; a
// PDF an earlier print left is never taken for this one's, and a half PDF
// of a failed print is removed.
func TestPrintPDFNeedsAPDFFromThisRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		write   func(path string) error
		want    string
		pdfLeft bool
	}{
		{"no file", nil, "made no PDF", false},
		{"empty file", func(p string) error { return os.WriteFile(p, nil, 0o600) }, "the file is empty", false},
		{"not a PDF", func(p string) error { return os.WriteFile(p, []byte("<html>error</html>"), 0o600) }, "not a PDF", false},
		{"chrome fails", func(p string) error {
			_ = os.WriteFile(p, []byte("%PDF-half"), 0o600)
			return errors.New("exit status 1")
		},
			"Chrome failed: exit status 1; its output: write failed", false},
		{"a PDF", func(p string) error { return os.WriteFile(p, []byte("%PDF-1.4"), 0o600) }, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			html, pdf := filepath.Join(dir, "report.html"), filepath.Join(dir, "report.pdf")
			writeTestFile(t, html, "<html></html>")
			writeTestFile(t, pdf, "%PDF-1.4 of an earlier print")
			var seen printRun
			err := pdfPrinter{Bin: "/opt/chrome", Run: fakeChrome(&seen, tc.write), Cap: time.Minute}.printFile(t.Context(), html, pdf)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("a PDF: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("error %v, want one with %q", err, tc.want)
			}
			if _, statErr := os.Stat(pdf); (statErr == nil) != tc.pdfLeft {
				t.Errorf("the PDF exists = %v, want %v", statErr == nil, tc.pdfLeft)
			}
		})
	}
}

// Paths that are not absolute, and a page that is not there, are refused
// before any Chrome runs.
func TestPrintPDFRefusesPathsItCannotPrint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	html := filepath.Join(dir, "report.html")
	writeTestFile(t, html, "<html></html>")
	var seen printRun
	p := pdfPrinter{Bin: "/opt/chrome", Run: fakeChrome(&seen, nil), Cap: time.Minute}
	for _, c := range [][2]string{{"report.html", filepath.Join(dir, "r.pdf")}, {html, "r.pdf"}, {filepath.Join(dir, "gone.html"), filepath.Join(dir, "r.pdf")}, {dir, filepath.Join(dir, "r.pdf")}} {
		if err := p.printFile(t.Context(), c[0], c[1]); err == nil {
			t.Errorf("print of %q to %q succeeded", c[0], c[1])
		}
	}
	if seen.bin != "" {
		t.Errorf("Chrome ran for a print that is refused: %q", seen.bin)
	}
}

// A Chrome that does not end is ended at the cap, and the error says so; one
// the caller's context ends reports that context's error, and neither leaves
// a PDF or its profile.
func TestPrintPDFEndsChromeAtItsCapOrWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	hang := func(ctx context.Context, _ string, _, _ []string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	dir := t.TempDir()
	html, pdf := filepath.Join(dir, "report.html"), filepath.Join(dir, "report.pdf")
	writeTestFile(t, html, "<html></html>")

	start := time.Now()
	err := pdfPrinter{Bin: "/opt/chrome", Run: hang, Cap: 50 * time.Millisecond}.printFile(t.Context(), html, pdf)
	if err == nil || !strings.Contains(err.Error(), "did not finish in 50ms") || time.Since(start) > 10*time.Second {
		t.Errorf("a hanging Chrome: %v after %s, want its end at the cap", err, time.Since(start))
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = pdfPrinter{Bin: "/opt/chrome", Run: hang, Cap: time.Minute}.printFile(ctx, html, pdf)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled context: %v, want context canceled", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 || entries[0].Name() != "report.html" {
		t.Errorf("the folder holds %v after the prints, want report.html alone", entries)
	}
}

// A Chrome that writes the PDF and then takes the whole cap to tear down has
// printed it: the PDF counts when it is whole (it ends with %%EOF), and a
// PDF cut short at the cap is no print.
func TestPrintPDFTakesAWholePDFOfAChromeEndedAtTheCap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pdf string
		ok        bool
	}{
		{"whole", "%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\nstartxref\n0\n%%EOF\n", true},
		{"short file", "%PDF", false},
		{"cut", "%PDF-1.4\n1 0 obj\n<<>>\nendobj\n" + strings.Repeat("x", 200), false},
		{"none", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			html, pdf := filepath.Join(dir, "report.html"), filepath.Join(dir, "report.pdf")
			writeTestFile(t, html, "<html></html>")
			slow := func(ctx context.Context, _ string, args, _ []string) ([]byte, error) {
				for _, a := range args {
					if path, ok := strings.CutPrefix(a, "--print-to-pdf="); ok && tc.pdf != "" {
						if err := os.WriteFile(path, []byte(tc.pdf), 0o600); err != nil {
							return nil, err
						}
					}
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			err := pdfPrinter{Bin: "/opt/chrome", Run: slow, Cap: 50 * time.Millisecond}.printFile(t.Context(), html, pdf)
			if tc.ok != (err == nil) {
				t.Fatalf("print = %v, want success %v", err, tc.ok)
			}
			if _, statErr := os.Stat(pdf); (statErr == nil) != tc.ok {
				t.Errorf("the PDF exists = %v, want %v", statErr == nil, tc.ok)
			}
		})
	}
}

// wholePDF is a PDF that ends with its %%EOF trailer, as a finished print's.
const wholePDF = "%PDF-1.4\n1 0 obj\n<<>>\nendobj\ntrailer\n<<>>\nstartxref\n0\n%%EOF\n"

// hungChrome is a chromeRunner that writes pdf to the file --print-to-pdf
// names and then ends as Chrome does when its own shutdown watchdog on macOS
// ends a slow teardown: exit status 2, the last lines of its output the bytes
// it wrote and the watchdog's word.
func hungChrome(pdf string) chromeRunner {
	return func(_ context.Context, _ string, args, _ []string) ([]byte, error) {
		for _, a := range args {
			if path, ok := strings.CutPrefix(a, "--print-to-pdf="); ok {
				if err := os.WriteFile(path, []byte(pdf), 0o600); err != nil {
					return nil, err
				}
				return fmt.Appendf(nil, "%d bytes written to file %s\nTeardown watchdog expired\n", len(pdf), path), errors.New("exit status 2")
			}
		}
		return nil, errors.New("no --print-to-pdf among the args")
	}
}

// Chrome wrote the whole PDF ("235804 bytes written to file") and its own
// shutdown watchdog on macOS then ended it with exit status 2, well inside
// the print's cap: the factory took only a capped Chrome's whole PDF, and
// removed this one (14 of 31 prints). A whole PDF is the print's whatever
// Chrome's exit status; one cut short is still no print and is removed, and so
// is a whole one of a print the caller's context ended.
func TestPrintPDFTakesAWholePDFOfAChromeThatExitsHung(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pdf string
		ok        bool
	}{
		{"whole", wholePDF, true},
		{"cut", "%PDF-1.4\n1 0 obj\n<<>>\nendobj\n" + strings.Repeat("x", 200), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			html, pdf := filepath.Join(dir, "report.html"), filepath.Join(dir, "report.pdf")
			writeTestFile(t, html, "<html></html>")
			err := pdfPrinter{Bin: "/opt/chrome", Run: hungChrome(tc.pdf), Cap: time.Minute}.printFile(t.Context(), html, pdf)
			if tc.ok != (err == nil) {
				t.Fatalf("print = %v, want success %v", err, tc.ok)
			}
			if !tc.ok && !strings.Contains(err.Error(), "Chrome failed: exit status 2") {
				t.Errorf("the error of a cut PDF is %v, want Chrome's exit status", err)
			}
			if _, statErr := os.Stat(pdf); (statErr == nil) != tc.ok {
				t.Errorf("the PDF exists = %v, want %v", statErr == nil, tc.ok)
			}
		})
	}
	t.Run("the caller's context ended", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		html, pdf := filepath.Join(dir, "report.html"), filepath.Join(dir, "report.pdf")
		writeTestFile(t, html, "<html></html>")
		ctx, cancel := context.WithCancel(t.Context())
		run := hungChrome(wholePDF)
		stopped := func(c context.Context, bin string, args, env []string) ([]byte, error) {
			out, err := run(c, bin, args, env)
			cancel() // the daemon stops as Chrome ends
			return out, err
		}
		err := pdfPrinter{Bin: "/opt/chrome", Run: stopped, Cap: time.Minute}.printFile(ctx, html, pdf)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("print = %v, want the context's error", err)
		}
		if _, statErr := os.Stat(pdf); statErr == nil {
			t.Error("the PDF of a print the caller's context ended stays")
		}
	})
}

// With no Chrome to be found, a print says which key to set and runs nothing.
func TestPrintPDFOfTheCopiesNeedsAChrome(t *testing.T) {
	r := newCopiesRig(t, 1)
	r.browserBins = nil
	dir := t.TempDir()
	html := filepath.Join(dir, "report.html")
	writeTestFile(t, html, "<html></html>")
	err := r.c.PrintPDF(r.ctx, html, filepath.Join(dir, "report.pdf"))
	if err == nil || !strings.Contains(err.Error(), "[factory] browser") {
		t.Fatalf("PrintPDF with no Chrome = %v, want it to name [factory] browser", err)
	}
}

// A shell script stands in for the Chrome (never a real one): the factory
// runs the browser [factory] browser names, with the daemon's environment
// less the variables a copy's commands never inherit (the GitHub tokens),
// the flags of a print, and a PDF it wrote is the print's.
func TestPrintPDFRunsTheFactorysChromeWithoutTheDaemonsTokens(t *testing.T) {
	storetest.Serial(t)
	t.Setenv("GH_TOKEN", "not-a-real-token")
	t.Setenv("MAGNUM_TEST_KEPT", "kept")
	r := newCopiesRig(t, 1)
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen.txt")
	bin := filepath.Join(dir, "fake-chrome")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do case \"$a\" in --print-to-pdf=*) pdf=${a#--print-to-pdf=};; esac; done\n" +
		"{ echo \"args: $*\"; echo \"token: ${GH_TOKEN+set}\"; echo \"kept: ${MAGNUM_TEST_KEPT-unset}\"; } > " + seen + "\n" +
		"printf '%%PDF-1.4 fake' > \"$pdf\"\n"
	writeTestFile(t, bin, script)
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	r.cfg.Factory.Browser = bin
	r.browserBins = map[string]bool{bin: true}
	html, pdf := filepath.Join(dir, "report.html"), filepath.Join(dir, "report.pdf")
	writeTestFile(t, html, "<html></html>")
	if err := r.c.PrintPDF(r.ctx, html, pdf); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{"--print-to-pdf=" + pdf, "--headless=new", "--no-pdf-header-footer", "token: \n", "kept: kept\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("the fake Chrome saw %q, want %q in it", got, want)
		}
	}
	if b, err := os.ReadFile(pdf); err != nil || !strings.HasPrefix(string(b), "%PDF") {
		t.Errorf("the PDF: %q, %v", b, err)
	}
}

// The Chrome runs in a process group of its own, and the group ends with it
// at the cap: a helper it started does not outlive the print.
func TestPrintPDFEndsTheWholeProcessGroupAtItsCap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidfile := filepath.Join(dir, "helper.pid")
	bin := filepath.Join(dir, "fake-chrome")
	writeTestFile(t, bin, "#!/bin/sh\nsleep 60 &\necho $! > "+pidfile+"\nwait\n")
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	html, pdf := filepath.Join(dir, "report.html"), filepath.Join(dir, "report.pdf")
	writeTestFile(t, html, "<html></html>")
	var b []byte
	var err error
	for _, limit := range []time.Duration{1500 * time.Millisecond, 15 * time.Second} { // a busy machine can take longer to start the script
		err = pdfPrinter{Bin: bin, Env: []string{"PATH=/usr/bin:/bin"}, Run: runChrome, Cap: limit}.printFile(t.Context(), html, pdf)
		if err == nil || !strings.Contains(err.Error(), "did not finish") {
			t.Fatalf("a Chrome that never ends: %v, want it ended at the cap", err)
		}
		if b, err = os.ReadFile(pidfile); err == nil && len(b) > 0 {
			break
		}
	}
	if err != nil {
		t.Fatalf("the helper never started: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("the helper (pid %d) outlived the print", pid)
}

// A Chrome that exits well while a helper of its still holds its output
// (exec's ErrWaitDelay) printed the report, and its whole process group
// ends after it, before its profile is removed: no helper outlives the
// print or works in a removed profile.
func TestPrintPDFEndsTheProcessGroupOfAChromeThatExitedWell(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidfile := filepath.Join(dir, "helper.pid")
	bin := filepath.Join(dir, "fake-chrome")
	writeTestFile(t, bin, "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in --print-to-pdf=*) out=\"${a#--print-to-pdf=}\";; esac; done\n"+
		"printf '%%PDF-1.4\\n%%%%EOF\\n' > \"$out\"\nsleep 60 &\necho $! > "+pidfile+"\nexit 0\n")
	if err := os.Chmod(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	html, pdf := filepath.Join(dir, "report.html"), filepath.Join(dir, "report.pdf")
	writeTestFile(t, html, "<html></html>")
	if err := (pdfPrinter{Bin: bin, Env: []string{"PATH=/usr/bin:/bin"}, Run: runChrome, Cap: 30 * time.Second}).printFile(t.Context(), html, pdf); err != nil {
		t.Fatalf("a Chrome that exited well with its PDF: %v", err)
	}
	b, err := os.ReadFile(pidfile)
	if err != nil {
		t.Fatalf("the helper never started: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if profiles, _ := filepath.Glob(filepath.Join(dir, "pdf-profile-*")); len(profiles) != 0 {
		t.Errorf("profiles %v left after the print", profiles)
	}
	for range 100 {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("the helper (pid %d) outlived a print whose Chrome exited well", pid)
}
