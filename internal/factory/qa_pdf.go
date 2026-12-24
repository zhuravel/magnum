package factory

// The PDF report of a staging QA walk: after the walk, one page listing each
// acceptance check (its id and its text), its result (PASS, FAIL or BLOCKED),
// the walker's note and its screenshot, written as report.html and
// report.pdf in the walk's run folder and copied to the folder [factory]
// qa_reports_dir names. A failure here never fails a walk: every function
// returns its error and the caller logs it and goes on.
//
// The factory prints the page with a Chrome of its own (PrintPDF), a
// one-shot headless Chrome with a throwaway profile that prints the local
// file and exits, and not with Page.printToPDF over the walk's running
// Chrome: the repository has no WebSocket client for the DevTools protocol
// (and takes no new dependency for one), and the walk's browser holds the
// signed-in staging session and is stopped when the walk ends, so printing
// a local file in a fresh profile also keeps that session out of the report.
//
// The page is data only: the check's text, the walker's notes and every
// other word the report shows are escaped (html/template), and each shot is
// embedded as a data: URI (no link, so the print loads nothing and no path
// of the run's folder reaches the page), read through the run folder's
// os.Root, only a PNG, only up to qaShotMax each and qaEmbedMax in all.

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fsx"
)

// The report's files in a run's folder, the cap of one print, and the
// limits of the shots a report embeds: one shot (a larger one, or a PNG
// that would take the report past qaEmbedMax, shows a note instead).
const (
	qaReportHTML = "report.html"
	qaReportPDF  = "report.pdf"
	qaPrintCap   = 60 * time.Second
	qaShotMax    = 8 << 20
	qaEmbedMax   = 48 << 20
)

// qaReportCopyMax is how many names of one day a copy tries: the report's
// own, then -2 to -99.
const qaReportCopyMax = 99

// qaReport is what one walk's report shows: the task (Key, Title), the PR
// (Repo, PR), the env and the URL the walk ran on, the head it walked, the
// run's number and times, its outcome and why, and a row per acceptance
// check.
type qaReport struct {
	Key, Title, Repo string
	PR               int
	Env, URL, Head   string
	Run              int
	Started, Ended   time.Time
	Outcome, Why     string
	Rows             []qaReportRow
}

// qaReportRow is one acceptance check's row: its id, its text, its result
// (QARowPass, QARowFail or QARowBlocked) and the cause of a blocked one, the
// walker's note, the page that shows it, and its shot, relative to the run's
// folder ("" for none).
type qaReportRow struct {
	ID, Check, Result, Cause, Note, Page, Shot string
}

// qaReportRows are the rows of verdict v's report, one per verdict row, in
// its order: the check's text is the acceptance check's point, else what
// must hold (Then), when its id is in checks, else ""; the page is the
// row's page with its path (no query), and the shot the page's.
func qaReportRows(v QAVerdict, checks []AcceptanceCheck) []qaReportRow {
	text := make(map[string]string, len(checks))
	for _, c := range checks {
		if _, dup := text[c.ID]; dup {
			continue
		}
		t := strings.TrimSpace(c.Point)
		if t == "" {
			t = strings.TrimSpace(c.Then)
		}
		text[c.ID] = t
	}
	pages := make(map[string]QAPage, len(v.Pages))
	for _, p := range v.Pages {
		if _, dup := pages[p.ID]; !dup {
			pages[p.ID] = p
		}
	}
	rows := make([]qaReportRow, 0, len(v.Rows))
	for _, r := range v.Rows {
		row := qaReportRow{ID: r.Check, Check: text[r.Check], Result: r.Result, Cause: r.Cause, Note: r.Why, Page: r.Page}
		if p, ok := pages[r.Page]; ok && r.Page != "" {
			row.Page = strings.TrimSpace(r.Page + " " + pathOnly(p.Path))
			row.Shot = p.Shot
		}
		rows = append(rows, row)
	}
	return rows
}

// pathOnly is a page's path without its query and fragment.
func pathOnly(p string) string {
	p, _, _ = strings.Cut(p, "?")
	p, _, _ = strings.Cut(p, "#")
	return p
}

// qaRowView is a row as the template shows it: its CSS class (one of a
// fixed set, never the walker's word), its shot as a data: URI (a URL value
// the factory built from the PNG's own bytes) or, with none, why there is
// no screenshot.
type qaRowView struct {
	qaReportRow
	Class  string
	Img    template.URL
	NoShot string
}

// qaReportView is the report as the template shows it.
type qaReportView struct {
	qaReport
	ShortHead, Started, Ended, Took string
	Total, Pass, Fail, Blocked      int
	Rows                            []qaRowView
}

// qaResultClass is the CSS class of a result: the three results, anything
// else "other".
func qaResultClass(result string) string {
	switch result {
	case QARowPass:
		return "pass"
	case QARowFail:
		return "fail"
	case QARowBlocked:
		return "blocked"
	}
	return "other"
}

// qaReportTime is t as the report writes it, in the daemon's local time.
func qaReportTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04 MST")
}

// qaReportTemplate is the report's page: print CSS for A4, a header, then
// one block per check, which a page break never cuts.
var qaReportTemplate = template.Must(template.New("report").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>QA report {{.Key}}</title>
<style>
@page { size: A4; margin: 14mm; }
* { box-sizing: border-box; }
html { -webkit-print-color-adjust: exact; print-color-adjust: exact; }
body { margin: 0; color: #1b1f23; font: 10pt/1.4 -apple-system, "Helvetica Neue", Helvetica, Arial, sans-serif; }
h1 { margin: 0 0 2mm; font-size: 17pt; }
.title { margin: 0 0 4mm; font-size: 11pt; color: #444; }
dl { display: grid; grid-template-columns: 24mm 1fr; gap: 1mm 4mm; margin: 0 0 4mm; }
dt { color: #666; }
dd { margin: 0; overflow-wrap: anywhere; }
.counts { margin: 0 0 5mm; padding: 2mm 3mm; border: 1px solid #ccc; border-radius: 2mm; font-weight: 600; }
.row { margin: 0 0 4mm; padding: 3mm; border: 1px solid #ccc; border-left: 2mm solid #888; border-radius: 2mm; break-inside: avoid; page-break-inside: avoid; }
.row.pass { border-left-color: #1a7f37; }
.row.fail { border-left-color: #cf222e; }
.row.blocked { border-left-color: #9a6700; }
.head { display: flex; gap: 3mm; align-items: baseline; }
.id { font-weight: 700; }
.check { flex: 1; overflow-wrap: anywhere; }
.result { padding: 0 2mm; border-radius: 1mm; color: #fff; font-weight: 700; background: #888; }
.pass .result { background: #1a7f37; }
.fail .result { background: #cf222e; }
.blocked .result { background: #9a6700; }
.meta { margin: 1mm 0 0; color: #666; font-size: 9pt; overflow-wrap: anywhere; }
.note { margin: 2mm 0 0; white-space: pre-wrap; overflow-wrap: anywhere; }
.muted { color: #777; font-style: italic; }
.shot { display: block; max-width: 100%; max-height: 100mm; margin: 3mm auto 0; border: 1px solid #ddd; }
.noshot { margin: 3mm 0 0; color: #777; font-style: italic; }
</style>
</head>
<body>
<h1>QA report{{with .Key}}: {{.}}{{end}}</h1>
{{with .Title}}<p class="title">{{.}}</p>{{end}}
<dl>
{{if .Repo}}<dt>Repository</dt><dd>{{.Repo}}{{if .PR}}#{{.PR}}{{end}}</dd>{{end}}
{{with .Env}}<dt>Environment</dt><dd>{{.}}</dd>{{end}}
{{with .URL}}<dt>URL</dt><dd>{{.}}</dd>{{end}}
{{with .ShortHead}}<dt>Head</dt><dd>{{.}}</dd>{{end}}
{{if .Run}}<dt>Run</dt><dd>{{.Run}}</dd>{{end}}
{{with .Started}}<dt>Started</dt><dd>{{.}}</dd>{{end}}
{{with .Ended}}<dt>Ended</dt><dd>{{.}}{{with $.Took}} ({{.}}){{end}}</dd>{{end}}
{{with .Outcome}}<dt>Outcome</dt><dd>{{.}}{{with $.Why}}: {{.}}{{end}}</dd>{{end}}
</dl>
<p class="counts">{{.Total}} checks: {{.Pass}} PASS, {{.Fail}} FAIL, {{.Blocked}} BLOCKED</p>
{{range .Rows}}
<section class="row {{.Class}}">
<div class="head"><span class="id">{{.ID}}</span><span class="check">{{if .Check}}{{.Check}}{{else}}<span class="muted">(no text for this check)</span>{{end}}</span><span class="result">{{.Result}}</span></div>
{{if or .Cause .Page}}<p class="meta">{{with .Cause}}Cause: {{.}}{{end}}{{if and .Cause .Page}} | {{end}}{{with .Page}}Page: {{.}}{{end}}</p>{{end}}
{{if .Note}}<p class="note">{{.Note}}</p>{{else}}<p class="note muted">no note</p>{{end}}
{{if .Img}}<img class="shot" alt="Screenshot of {{.ID}}" src="{{.Img}}">{{else}}<p class="noshot">no screenshot{{with .NoShot}} ({{.}}){{end}}</p>{{end}}
</section>
{{else}}
<p class="muted">The walk recorded no acceptance check.</p>
{{end}}
</body>
</html>
`))

// renderQAReport is report r's page. The shots are read from runDir, each as
// the PNG it is (an os.Root keeps every path inside the folder, a symbolic
// link or a special file is no shot): a missing, refused or too large one,
// or one past the page's embed limit, shows why it has no screenshot.
func renderQAReport(runDir string, r qaReport) ([]byte, error) {
	root, err := os.OpenRoot(runDir)
	if err != nil {
		return nil, fmt.Errorf("render the QA report: %w", err)
	}
	defer root.Close()
	v := qaReportView{qaReport: r, ShortHead: r.Head, Started: qaReportTime(r.Started), Ended: qaReportTime(r.Ended),
		Rows: make([]qaRowView, 0, len(r.Rows))}
	if len(v.ShortHead) > 12 {
		v.ShortHead = v.ShortHead[:12]
	}
	if !r.Started.IsZero() && r.Ended.After(r.Started) {
		v.Took = r.Ended.Sub(r.Started).Round(time.Second).String()
	}
	shots := &qaShots{root: root, uris: map[string]qaShot{}}
	for _, row := range r.Rows {
		rv := qaRowView{qaReportRow: row, Class: qaResultClass(row.Result)}
		rv.Img, rv.NoShot = shots.embed(row.Shot)
		v.Rows = append(v.Rows, rv)
		v.Total++
		switch row.Result {
		case QARowPass:
			v.Pass++
		case QARowFail:
			v.Fail++
		case QARowBlocked:
			v.Blocked++
		}
	}
	var page bytes.Buffer
	if err := qaReportTemplate.Execute(&page, v); err != nil {
		return nil, fmt.Errorf("render the QA report: %w", err)
	}
	return page.Bytes(), nil
}

// qaShot is a shot read once: its data: URI, or why it is none.
type qaShot struct {
	uri    template.URL
	reason string
}

// qaShots reads the report's shots from a run's folder and counts the bytes
// embedded so far.
type qaShots struct {
	root     *os.Root
	uris     map[string]qaShot
	embedded int
}

// embed is the data: URI of shot rel and, with none, why not. A shot a row
// shares with another is read once and counted at every use, since each use
// is in the page.
func (s *qaShots) embed(rel string) (template.URL, string) {
	if rel == "" {
		return "", ""
	}
	shot, ok := s.uris[rel]
	if !ok {
		shot = s.read(rel)
		s.uris[rel] = shot
	}
	if shot.uri == "" {
		return "", shot.reason
	}
	if s.embedded+len(shot.uri) > qaEmbedMax {
		return "", "the report's size limit is reached"
	}
	s.embedded += len(shot.uri)
	return shot.uri, ""
}

// read reads shot rel: a regular PNG file of at most qaShotMax bytes inside
// the run's folder, never a symbolic link.
func (s *qaShots) read(rel string) qaShot {
	if !filepath.IsLocal(rel) {
		return qaShot{reason: "its path leaves the run's folder"}
	}
	b, err := fsx.ReadRegularIn(s.root, filepath.FromSlash(rel), qaShotMax)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return qaShot{reason: "the file is missing"}
	case errors.Is(err, fsx.ErrTooLarge):
		return qaShot{reason: "the file is larger than " + strconv.Itoa(qaShotMax>>20) + " MiB"}
	case errors.Is(err, fsx.ErrNotRegular):
		return qaShot{reason: "the file is not a regular file"}
	case err != nil:
		return qaShot{reason: "the file cannot be read"}
	case !bytes.HasPrefix(b, []byte(pngSignature)):
		return qaShot{reason: "the file is not a PNG"}
	}
	return qaShot{uri: template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(b))} //nolint:gosec // G203: a data: URI of the PNG bytes alone, base64, no text of the page
}

// pngSignature is the eight bytes every PNG file starts with.
const pngSignature = "\x89PNG\r\n\x1a\n"

// writeQAReportFile writes report r's page as report.html (private) in
// runDir and has printPDF make report.pdf of it there; it returns the PDF's
// path. A page already written stays, whatever printPDF says.
func writeQAReportFile(ctx context.Context, runDir string, r qaReport,
	printPDF func(ctx context.Context, htmlPath, pdfPath string) error) (string, error) {
	page, err := renderQAReport(runDir, r)
	if err != nil {
		return "", err
	}
	htmlPath, pdfPath := filepath.Join(runDir, qaReportHTML), filepath.Join(runDir, qaReportPDF)
	if err := fsx.WriteFileAtomic(htmlPath, page, 0o600); err != nil {
		return "", fmt.Errorf("write the QA report: %w", err)
	}
	if err := printPDF(ctx, htmlPath, pdfPath); err != nil {
		return "", fmt.Errorf("print the QA report: %w", err)
	}
	return pdfPath, nil
}

// qaReportName is the safe part of a name: letters, digits, . _ and -, any
// other character a - (so no separator can appear), no dot or - first; fallback
// when nothing is left.
func qaReportName(s, fallback string) string {
	s = strings.TrimLeft(strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, strings.TrimSpace(s)), ".-")
	if s == "" {
		return fallback
	}
	return s
}

// copyQAReport copies the PDF at pdf into dir (an absolute path) as
// <KEY>-QA-<env>-<YYYY-MM-DD>.pdf, the day in local time, and returns the
// copy's path. The caller passes the Jira key as key, else a name of its
// own such as PR-1234; key and env keep letters, digits, . _ and - alone.
// A missing dir is created private (0700, its missing parents too), an
// existing one is left as it is. The copy is private, made with
// O_EXCL through the folder's os.Root: a name taken (the same key, env and
// day) takes -2, -3 and so on up to -99, and no file is ever replaced.
func copyQAReport(pdf, dir, key, env string, day time.Time) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("copy the QA report: the folder %q is not absolute", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("copy the QA report: %w", err)
	}
	src, err := os.Open(pdf)
	if err != nil {
		return "", fmt.Errorf("copy the QA report: %w", err)
	}
	defer src.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("copy the QA report: %w", err)
	}
	defer root.Close()
	base := qaReportName(key, "unknown") + "-QA-" + qaReportName(env, "unknown") + "-" + day.Local().Format("2006-01-02")
	for i := 1; i <= qaReportCopyMax; i++ {
		name := base + ".pdf"
		if i > 1 {
			name = base + "-" + strconv.Itoa(i) + ".pdf"
		}
		dst, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("copy the QA report: %w", err)
		}
		if err := copyAndClose(dst, src); err != nil {
			_ = root.Remove(name) // no half a report stays
			return "", fmt.Errorf("copy the QA report to %s: %w", filepath.Join(dir, name), err)
		}
		return filepath.Join(dir, name), nil
	}
	return "", fmt.Errorf("copy the QA report: the names %s.pdf to %s-%d.pdf in %s are all taken", base, base, qaReportCopyMax, dir)
}

// copyAndClose copies src to dst, syncs and closes dst.
func copyAndClose(dst *os.File, src io.Reader) error {
	_, err := io.Copy(dst, src)
	if err == nil {
		err = dst.Sync()
	}
	return errors.Join(err, dst.Close())
}

// chromeRunner runs a browser program with args and env to its end and
// returns the tail of its output; the seam the tests replace.
type chromeRunner func(ctx context.Context, bin string, args, env []string) (output []byte, err error)

// pdfPrinter prints a local HTML file with a one-shot Chrome: bin with env,
// run by Run, ended after Cap.
type pdfPrinter struct {
	Bin string
	Env []string
	Run chromeRunner
	Cap time.Duration
}

// PrintPDF prints the local HTML file at htmlPath to the PDF at pdfPath with
// a one-shot headless Chrome (the factory's browser, browserBinary) in a
// throwaway profile in the page's folder, removed after, ended with its
// process group after qaPrintCap or when ctx ends. It succeeds when Chrome
// exits and pdfPath is then a non-empty file that starts with %PDF; the
// PDF an earlier print left there is removed first, so it is never taken for
// this one's. Chrome writes the PDF and then tears down, which takes
// seconds, up to the cap on a busy Mac, and on macOS its own shutdown
// watchdog may end a slow teardown with exit status 2: a Chrome that failed
// or was ended at the cap with a whole PDF written (it ends with %%EOF) has
// printed it all the same, unless ctx itself ended.
func (c *copySet) PrintPDF(ctx context.Context, htmlPath, pdfPath string) error {
	bin, err := c.browserBinary()
	if err != nil {
		return fmt.Errorf("print the QA report: %w", err)
	}
	return pdfPrinter{Bin: bin, Env: c.chromeEnv(), Run: runChrome, Cap: qaPrintCap}.printFile(ctx, htmlPath, pdfPath)
}

// chromeEnv is the daemon's environment less what the copies' commands
// never inherit (unset), as spawnChrome starts the browser with.
func (c *copySet) chromeEnv() []string {
	unset := c.unset()
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains(unset, k)
	})
}

// pdfArgs are the flags of a one-shot Chrome that prints htmlPath to
// pdfPath with its profile at profile: the flags of the walk's browser
// (browserArgs) without its DevTools and its blank page.
func pdfArgs(profile, htmlPath, pdfPath string) []string {
	args := slices.DeleteFunc(browserArgs(profile), func(a string) bool {
		return a == "about:blank" || strings.HasPrefix(a, "--remote-debugging-")
	})
	page := url.URL{Scheme: "file", Path: filepath.ToSlash(htmlPath)}
	return append(args, "--no-pdf-header-footer", "--print-to-pdf="+pdfPath, page.String())
}

// printFile is PrintPDF with its browser, environment, runner and cap given.
func (p pdfPrinter) printFile(ctx context.Context, htmlPath, pdfPath string) error {
	if !filepath.IsAbs(htmlPath) || !filepath.IsAbs(pdfPath) {
		return fmt.Errorf("print the QA report: %q and %q must be absolute paths", htmlPath, pdfPath)
	}
	if fi, err := os.Stat(htmlPath); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("print the QA report: %s is not a file the print can read (%w)", htmlPath, err)
	}
	if err := os.Remove(pdfPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("print the QA report: %w", err)
	}
	profile, err := os.MkdirTemp(filepath.Dir(htmlPath), "pdf-profile-")
	if err != nil {
		return fmt.Errorf("print the QA report: %w", err)
	}
	defer os.RemoveAll(profile)
	pctx, cancel := context.WithTimeout(ctx, p.Cap)
	defer cancel()
	out, err := p.Run(pctx, p.Bin, pdfArgs(profile, htmlPath, pdfPath), p.Env)
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) { // exited well, a helper kept its output open
		if ctx.Err() == nil && checkPDF(pdfPath, true) == nil {
			// Chrome wrote the whole PDF and then did not end well: its own shutdown watchdog ended its teardown (exit
			// status 2 on macOS), or the teardown took the cap (it can, on a busy Mac). The PDF is the print's,
			// whatever the exit status. One cut short is no print, below.
			return nil
		}
		_ = os.Remove(pdfPath)
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("print the QA report: %w", ctx.Err())
		case pctx.Err() != nil:
			return fmt.Errorf("print the QA report: Chrome did not finish in %s and was ended", p.Cap)
		}
		return fmt.Errorf("print the QA report: Chrome failed: %w%s", err, outputTail(out))
	}
	if err := checkPDF(pdfPath, false); err != nil {
		_ = os.Remove(pdfPath) // no file that is no report stays
		return fmt.Errorf("print the QA report: Chrome made no PDF: %w%s", err, outputTail(out))
	}
	return nil
}

// checkPDF is nil when path is a non-empty file that starts with %PDF and,
// with whole, ends with the %%EOF trailer of a finished PDF.
func checkPDF(path string, whole bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, len("%PDF"))
	n, err := io.ReadFull(f, head)
	switch {
	case n == 0 && errors.Is(err, io.EOF):
		return errors.New("the file is empty")
	case string(head[:n]) != "%PDF":
		return errors.New("the file is not a PDF")
	case !whole:
		return nil
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	tail := make([]byte, min(fi.Size(), 64))
	if _, err := f.ReadAt(tail, fi.Size()-int64(len(tail))); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if !bytes.Contains(tail, []byte("%%EOF")) {
		return errors.New("the PDF is cut short")
	}
	return nil
}

// outputTail is the end of a Chrome's output as the tail of an error
// message: redacted, on one line, "" for none.
func outputTail(out []byte) string {
	s := strings.Join(strings.Fields(execx.Redact(string(out))), " ")
	if s == "" {
		return ""
	}
	if len(s) > 400 {
		s = "..." + s[len(s)-400:]
	}
	return "; its output: " + s
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	max int
	buf []byte
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	if len(w.buf) > w.max {
		w.buf = slices.Clone(w.buf[len(w.buf)-w.max:])
	}
	return len(p), nil
}

// runChrome is the chromeRunner the factory prints with: bin runs in a
// process group of its own, which is ended with SIGKILL when ctx ends and
// again whenever the run returns (a Chrome that exited well while a helper
// still held its output, exec's ErrWaitDelay, included), so no helper of
// the Chrome outlives its print or works in its profile once printFile
// removes it.
func runChrome(ctx context.Context, bin string, args, env []string) ([]byte, error) {
	out := &tailWriter{max: 4 << 10}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 3 * time.Second
	err := cmd.Run()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // the group's helpers; a group already gone is ESRCH
	}
	return out.buf, err
}
