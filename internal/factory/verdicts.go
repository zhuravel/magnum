package factory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The verdicts on the optional findings nobody works on (DECISIONS "An
// optional finding nobody works on is judged"). The notes' pass
// (seen_notes.go) asks one short model call for a PR's unanswered P3s and
// simplifications: fix, or not fixed with a reason, or unsure. The call has
// no tools and no session: it gets the findings and the code as data, runs
// off the loop in a folder of the daemon's own, and its answer is checked
// here (readVerdicts): a "not fixed" whose quoted line is not in the code it
// was given counts as unsure. Nobody posts an unsure one, nor one whose call
// failed: the look's idle words name those findings as open and not judged.
//
// A finding judged "fix" is the look's work (polishItems) once a PR: the
// first fixer's turn on it spends that one start (Polished), whatever
// becomes of it, so a chain of findings in the fixes' own code ends there.

// The verdicts of the model's answer.
const (
	verdictFix      = "fix"
	verdictNotFixed = "not_fixed"
	verdictUnsure   = "unsure"
)

const (
	// verdictsAtOnce bounds the calls that run at once, over all PRs.
	verdictsAtOnce = openReadsPerTick
	// verdictQuickTries is how many failed calls at a head are tried again
	// after seenNoteRetry; later ones wait verdictSlowRetry.
	verdictQuickTries = 3
	verdictSlowRetry  = time.Hour
	// The bounds of what the call is given.
	verdictFilesMax   = 8
	verdictFileBytes  = 60 << 10
	verdictDiffBytes  = 40 << 10
	verdictCodeBytes  = 240 << 10
	verdictBodyRunes  = 8000
	verdictLinesNear  = 150
	verdictTextRunes  = 400
	verdictQuoteRunes = 6
)

// findingVerdict is what the model said of the finding whose thread starts
// with comment Thread, at Head.
type findingVerdict struct {
	Thread  int64  `json:"thread"`
	Head    string `json:"head"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
	Risk    string `json:"risk,omitempty"`
}

// unjudged are the findings of Head no verdict could be had for, by their
// links.
type unjudged struct {
	Head string   `json:"head"`
	URLs []string `json:"urls,omitempty"`
}

// polishAsk are the findings of magnum's review Review at Head that were
// judged worth a fix, by their threads: the look's work (polishItems).
type polishAsk struct {
	Review  int64   `json:"review"`
	Head    string  `json:"head"`
	Threads []int64 `json:"threads"`
}

// verdictFinding is a finding the model is asked about.
type verdictFinding struct {
	ID   int64
	URL  string
	Path string
	Line int
	Body string
}

// verdictFile is a file of the code the model is given: Text with its line
// numbers, Raw without.
type verdictFile struct{ Path, Text, Raw string }

// verdictCode is what git gives of the PR for the findings.
type verdictCode struct {
	Files []verdictFile
	Diff  string
}

// verdictPromptData is the prompt's data.
type verdictPromptData struct {
	Findings []verdictFinding
	Files    []verdictFile
	Diff     string
}

// verdictState is the calls off the loop: the PR works one runs for, and
// each ended call's answer until the pass takes it.
type verdictState struct {
	mu      sync.Mutex
	running map[int64]bool
	done    map[int64]verdictAnswer
}

type verdictAnswer struct {
	head     string
	asked    []verdictFinding
	verdicts []findingVerdict
	err      error
}

// judging reports whether a call for PR work id runs.
func (e *Engine) judging(id int64) bool {
	e.verdicts.mu.Lock()
	defer e.verdicts.mu.Unlock()
	return e.verdicts.running[id]
}

// takeVerdicts takes the answer of PR work w's ended call into rec, when it
// is of head: its verdicts, or its failure and when the next try is due. A
// finding with no verdict joins the unjudged.
func (e *Engine) takeVerdicts(ctx context.Context, w registry.PRWork, rec *seenNotesRecord, head string) {
	e.verdicts.mu.Lock()
	a, ok := e.verdicts.done[w.ID]
	delete(e.verdicts.done, w.ID)
	e.verdicts.mu.Unlock()
	if !ok || a.head != head {
		return
	}
	rec.Unjudged = unjudged{Head: head}
	if a.err != nil {
		rec.JudgeFails++
		wait := seenNoteRetry
		if rec.JudgeFails >= verdictQuickTries {
			wait = verdictSlowRetry
		}
		rec.JudgeNext = e.now().Add(wait)
		for _, f := range a.asked {
			rec.Unjudged.URLs = append(rec.Unjudged.URLs, f.URL)
		}
		e.event(ctx, w.TaskID, "fix.verdicts_failed", registry.PhaseInfo, fmt.Sprintf("%s: %s could not be judged (%s): nothing is posted, "+
			"the next try is at %s", workKey(w), textx.Count(len(a.asked), "optional finding", "optional findings"),
			textx.Clip(oneLine(execx.Redact(a.err.Error())), 300), rec.JudgeNext.Local().Format("15:04")))
		return
	}
	rec.JudgeFails, rec.JudgeNext = 0, time.Time{}
	counts := map[string]int{}
	rec.Verdicts = slices.DeleteFunc(rec.Verdicts, func(v findingVerdict) bool { return v.Head != head })
	for _, v := range a.verdicts {
		counts[v.Verdict]++
		rec.Verdicts = append(rec.Verdicts, v)
	}
	rec.Unjudged.URLs = unsureURLs(rec.Verdicts, a.asked)
	e.event(ctx, w.TaskID, "fix.verdicts", registry.PhaseInfo, fmt.Sprintf("%s: %s judged: %d to fix, %d not worth a fix, %d unsure", workKey(w),
		textx.Count(len(a.asked), "optional finding", "optional findings"), counts[verdictFix], counts[verdictNotFixed], counts[verdictUnsure]))
}

// unsureURLs are the links of the findings of asked whose verdict is unsure.
func unsureURLs(verdicts []findingVerdict, asked []verdictFinding) []string {
	var out []string
	for _, f := range asked {
		if slices.ContainsFunc(verdicts, func(v findingVerdict) bool { return v.Thread == f.ID && v.Verdict == verdictUnsure }) {
			out = append(out, f.URL)
		}
	}
	return out
}

// judge starts, off the loop, the call that judges asked, findings of PR
// work w at head on base; the pass after it takes the answer
// (takeVerdicts). started is false when none can start now: no command,
// its CLI paused, or enough calls at work.
func (e *Engine) judge(w registry.PRWork, head, base string, asked []verdictFinding) (started bool) {
	c := e.cfg.Factory.FindingVerdict
	if e.run == nil || len(c.Command) == 0 || len(asked) == 0 || e.d.Runtime != nil && e.d.Runtime.Paused(filepath.Base(c.Command[0])) != nil {
		return false
	}
	e.verdicts.mu.Lock()
	defer e.verdicts.mu.Unlock()
	if e.verdicts.running[w.ID] || len(e.verdicts.running) >= verdictsAtOnce {
		return false
	}
	if e.verdicts.running == nil {
		e.verdicts.running, e.verdicts.done = map[int64]bool{}, map[int64]verdictAnswer{}
	}
	e.verdicts.running[w.ID] = true
	e.goBackground("the verdicts on optional findings", func(ctx context.Context) {
		a := verdictAnswer{head: head, asked: asked, err: errors.New("the call did not end")} // a panic
		defer func() {
			e.verdicts.mu.Lock()
			delete(e.verdicts.running, w.ID)
			e.verdicts.done[w.ID] = a
			e.verdicts.mu.Unlock()
			e.Kick()
		}()
		a.verdicts, a.err = e.askVerdicts(ctx, c, w, head, base, asked)
	})
	return true
}

// askVerdicts reads the code of asked at head, renders the prompt and runs
// the command c names with it on stdin.
func (e *Engine) askVerdicts(ctx context.Context, c config.FactoryFindingVerdict, w registry.PRWork, head, base string, asked []verdictFinding) ([]findingVerdict, error) {
	rctx, cancel := context.WithTimeout(ctx, e.lookFetchBound())
	defer cancel()
	code, err := e.verdictCode(rctx, w, head, base, asked)
	if err != nil {
		return nil, fmt.Errorf("the code could not be read: %w", err)
	}
	p, err := e.cfg.ResolvePrompt(c.Prompt)
	if err != nil {
		return nil, err
	}
	prompt, err := agents.RenderPrompt(p, verdictPromptData{Findings: asked, Files: code.Files, Diff: code.Diff})
	if err != nil {
		return nil, err
	}
	// a folder of the daemon's own, never the PR's checkout: a model's CLI reads the settings and instruction files of its folder
	dir := filepath.Join(e.d.Layout.State(), "verdicts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	res, err := e.run.Run(ctx, execx.Cmd{Name: c.Command[0], Args: slices.Clone(c.Command[1:]), Dir: dir, Stdin: []byte(prompt), Unset: unsetEnv(e.cfg),
		Timeout: c.Timeout.Duration, NoTTY: true, Label: "verdicts"})
	if err != nil {
		return nil, fmt.Errorf("the command failed: %w", err)
	}
	return readVerdicts(string(res.Stdout), head, asked, code)
}

// readVerdicts reads the verdicts on asked from the command's output out:
// its JSON object, one entry per finding. A finding it leaves out, a verdict
// it does not know, and one whose words cannot be posted (postable) or whose
// quote is not in code are unsure.
func readVerdicts(out, head string, asked []verdictFinding, code verdictCode) ([]findingVerdict, error) {
	var ans struct {
		Findings []struct {
			ID                           int64
			Verdict, Reason, Risk, Quote string
		}
	}
	i, j := strings.Index(out, "{"), strings.LastIndex(out, "}")
	if i < 0 || j < i || json.Unmarshal([]byte(out[i:j+1]), &ans) != nil || ans.Findings == nil {
		return nil, errors.New(`the command's output is no JSON object with a "findings" list`)
	}
	var verdicts []findingVerdict
	for _, f := range asked {
		v := findingVerdict{Thread: f.ID, Head: head, Verdict: verdictUnsure}
		for _, a := range ans.Findings {
			if a.ID != f.ID {
				continue
			}
			reason, ok := postable(a.Reason)
			risk, okRisk := postable(a.Risk)
			switch {
			case !ok:
			case a.Verdict == verdictFix:
				v.Verdict, v.Reason = verdictFix, reason
			case a.Verdict == verdictNotFixed && okRisk && code.holds(a.Quote):
				v.Verdict, v.Reason, v.Risk = verdictNotFixed, reason, risk
			}
			break
		}
		verdicts = append(verdicts, v)
	}
	return verdicts, nil
}

// mentionRe is an @ GitHub would read as a mention.
var mentionRe = regexp.MustCompile("(^|[^A-Za-z0-9_`])@([A-Za-z0-9])")

// postable is s as a sentence a note may hold: one line, its secrets
// scrubbed, no mention, ending in a full stop. ok is false for none, one too
// long, a marker, a link, or words on the loop in place of the finding.
func postable(s string) (string, bool) {
	s = strings.Join(strings.Fields(scrub.Secrets(s)), " ")
	low := strings.ToLower(s)
	if s == "" || len([]rune(s)) > verdictTextRunes || strings.Contains(s, "<!--") || strings.Contains(s, "://") ||
		strings.Contains(low, "fix loop") || strings.Contains(low, "fix cycle") {
		return "", false
	}
	s = mentionRe.ReplaceAllString(s, "$1@\u200b$2")
	if !strings.ContainsAny(s[len(s)-1:], ".!?") {
		s += "."
	}
	return s, true
}

// holds reports whether quote is a line, or a part of one, of the code.
func (c verdictCode) holds(quote string) bool {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	q := flat(quote)
	if len([]rune(q)) < verdictQuoteRunes {
		return false
	}
	return slices.ContainsFunc(c.Files, func(f verdictFile) bool {
		return slices.ContainsFunc(strings.Split(f.Raw, "\n"), func(line string) bool { return strings.Contains(flat(line), q) })
	})
}

// verdictPathRe is a path a finding's text names.
var verdictPathRe = regexp.MustCompile(`[A-Za-z0-9_.@-]+(?:/[A-Za-z0-9_.@-]+)+`)

// verdictCode reads the code of findings at head from the clone PR work w's
// fix works from (e.codeOf in tests).
func (e *Engine) verdictCode(ctx context.Context, w registry.PRWork, head, base string, findings []verdictFinding) (verdictCode, error) {
	if e.codeOf != nil {
		return e.codeOf(ctx, w, head, findings)
	}
	if e.d.Copies == nil || e.d.Git == nil {
		return verdictCode{}, errNoPushClone
	}
	clone, err := e.d.Copies.FixClone(ctx, w)
	if err != nil || clone == "" {
		return verdictCode{}, errNoPushClone
	}
	return readVerdictCode(ctx, e.d.Git, clone, w.Number, head, base, findings)
}

// readVerdictCode is the code the model judges findings on: each finding's
// file at head and the files its text names, and what the PR changes in the
// findings' files since it left base ("" and an unknown base: no diff). A
// large file is cut to the lines near its findings.
func readVerdictCode(ctx context.Context, git *gitx.Client, clone string, number int, head, base string, findings []verdictFinding) (verdictCode, error) {
	if err := ensureHead(ctx, git, clone, number, head); err != nil {
		return verdictCode{}, err
	}
	var own, paths []string
	add := func(p string) {
		if p = path.Clean(p); p != "." && !path.IsAbs(p) && !strings.HasPrefix(p, "../") && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	for _, f := range findings {
		add(f.Path)
	}
	own = slices.Clone(paths)
	for _, f := range findings {
		for _, p := range verdictPathRe.FindAllString(f.Body, 40) {
			add(strings.TrimRight(p, "."))
		}
	}
	var code verdictCode
	left := verdictCodeBytes
	for _, p := range paths {
		if len(code.Files) >= verdictFilesMax {
			break
		}
		if there, err := git.HasFile(ctx, clone, head, p); err != nil || !there {
			if ctx.Err() != nil {
				return verdictCode{}, ctx.Err()
			}
			continue // a finding's words that are no file, or a file the PR deleted
		}
		raw, err := git.FileAt(ctx, clone, head, p)
		if err != nil || strings.ContainsRune(raw, 0) {
			if ctx.Err() != nil {
				return verdictCode{}, ctx.Err()
			}
			continue
		}
		var near []int
		for _, f := range findings {
			if f.Path == p && f.Line > 0 {
				near = append(near, f.Line)
			}
		}
		if f := numbered(p, raw, near); f.Text != "" && len(f.Text) <= left {
			code.Files, left = append(code.Files, f), left-len(f.Text)
		}
	}
	if len(code.Files) == 0 {
		return verdictCode{}, errors.New("no file of the findings can be read at " + textx.ShortSHA(head))
	}
	if base == "" {
		return code, nil
	}
	from, err := git.MergeBase(ctx, clone, "refs/remotes/origin/"+base, head)
	if err != nil {
		return code, ctx.Err()
	}
	for _, p := range own {
		d, err := git.FileDiff(ctx, clone, from, head, p)
		if err == nil && len(code.Diff)+len(d) <= verdictDiffBytes {
			code.Diff += d
		}
	}
	return code, ctx.Err()
}

// numbered is file p, raw, with its line numbers; one past verdictFileBytes
// is cut to the lines near those of near, and "" with none.
func numbered(p, raw string, near []int) verdictFile {
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	whole := len(raw) <= verdictFileBytes
	var text, kept strings.Builder
	for i, line := range lines {
		n := i + 1
		if !whole && !slices.ContainsFunc(near, func(at int) bool { return n >= at-verdictLinesNear && n <= at+verdictLinesNear }) {
			continue
		}
		fmt.Fprintf(&text, "%d\t%s\n", n, line)
		kept.WriteString(line + "\n")
	}
	return verdictFile{Path: p, Text: text.String(), Raw: kept.String()}
}

// verdictOf is the record's verdict on the thread comment id starts, at head.
func (r seenNotesRecord) verdictOf(id int64, head string) (findingVerdict, bool) {
	i := slices.IndexFunc(r.Verdicts, func(v findingVerdict) bool { return v.Thread == id && v.Head == head })
	if i < 0 {
		return findingVerdict{}, false
	}
	return r.Verdicts[i], true
}

// loopsLeft reports whether the day's cap leaves PR work w a start of the
// look's (autofix_max_loops).
func (e *Engine) loopsLeft(w registry.PRWork) bool {
	return w.Ledger.StartsSince(e.now().Add(-24*time.Hour)) < e.openSettle().MaxLoops
}

// polishItems are the findings of PR work w judged worth a fix, as the
// look's work: while the PR's one start on such findings is not spent, for
// the review sum that stands at head, in the threads of mine nobody
// answered.
func (e *Engine) polishItems(w registry.PRWork, sum *store.ReviewSummary, head string, mine []fixwork.MagnumThread) []fixwork.Item {
	rec := readNotes[seenNotesRecord](e.seenNotesPath(w))
	p := rec.Polish
	if p == nil || !rec.Polished.IsZero() || sum == nil || p.Review != sum.ReviewID || p.Head != head || !e.loopsLeft(w) {
		return nil
	}
	var out []fixwork.Item
	for _, mt := range mine {
		if slices.Contains(p.Threads, mt.RootID) && !mt.Answered {
			out = append(out, fixwork.PolishItem(mt.RootID, mt.URL))
		}
	}
	return out
}

// unjudgedOf are the links of PR work w's findings at head no verdict could
// be had for.
func (e *Engine) unjudgedOf(w registry.PRWork, head string) []string {
	if u := readNotes[seenNotesRecord](e.seenNotesPath(w)).Unjudged; u.Head == head {
		return u.URLs
	}
	return nil
}

// notePolished spends PR work w's one start on findings judged worth a fix:
// its fixer's first turn on them went out.
func (e *Engine) notePolished(w registry.PRWork) {
	rec := readNotes[seenNotesRecord](e.seenNotesPath(w))
	rec.Polished, rec.Polish = e.now(), nil
	e.keepSeenNotes(w, rec)
}

// verdictFindingOf is the finding of root, the first comment of thread t.
func verdictFindingOf(t threadRoot) verdictFinding {
	return verdictFinding{ID: t.root.ID, URL: t.root.URL, Path: t.path, Line: cmp.Or(t.line, t.was), Body: textx.Clip(t.root.Body, verdictBodyRunes)}
}
