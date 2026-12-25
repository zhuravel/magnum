package learn

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/store"
)

// Files of a pull request's retro directory.
const (
	CandidatesFile = "candidates.json" // what Build kept, for the classifier
	OutputFile     = "retro.json"      // the classifier's answer (ParseOutput)
	FilesDir       = "files"           // the commented files: files/<sha12>/<path>
	// FactoryDir holds the copies of the factory task's plan, ticket and
	// answers (plan.md, ticket.md, answers.md) on a pull request the
	// factory published, for a factory-origin candidate's stage.
	FactoryDir = "factory"
)

// Limits of the classifier's answer.
const (
	TitleMax   = 80  // runes
	MatchMax   = 3   // patterns per miss
	PatternMax = 120 // bytes per pattern
)

// ClassSummary is the classifier's class of a review summary that adds no
// point of its own to its inline comments (Candidate.Inline): no miss class
// of the registry, since such a comment gets no row (Settle).
const ClassSummary = "summary"

// Why a comment is no issue (Item.Because) when no line handles its point.
const (
	BecauseWrong    = "wrong"    // the comment is wrong
	BecauseQuestion = "question" // it asks, and names no defect
)

// Candidates is the candidates file.
type Candidates struct {
	PR           string      `json:"pr"`            // the pull request's URL
	ReviewedSHAs []string    `json:"reviewed_shas"` // what magnum reviewed, oldest first
	FilesDir     string      `json:"files_dir"`     // relative to the file's directory
	Candidates   []Candidate `json:"candidates"`
	// Rejected are the findings the judge rejected (Result.Rejected).
	Rejected []Rejected `json:"rejected,omitempty"`
	// Threads are magnum's own findings that someone answered
	// (Result.Threads), with the replies' text: data for the classifier,
	// pruned with the run.
	Threads []OwnThread `json:"threads,omitempty"`
}

// FilePath is where the copy of path at sha lives under a retro
// directory's files: files/<sha12>/<path>, slash-separated.
func FilePath(sha, p string) string { return path.Join(FilesDir, short(sha), p) }

// Item is the classifier's verdict on one candidate.
type Item struct {
	ID       string   `json:"id"`
	Class    string   `json:"class"`
	Severity string   `json:"severity,omitempty"`
	Title    string   `json:"title,omitempty"`
	Lesson   string   `json:"lesson,omitempty"`
	Scope    string   `json:"scope,omitempty"`
	Lines    []int    `json:"lines,omitempty"`
	Match    []string `json:"match,omitempty"`
	// Rejected is the id of the rejected finding (Candidates.Rejected) that
	// reports the comment's problem, by meaning; "" when none does. Any
	// class may name one.
	Rejected string `json:"rejected,omitempty"`
	// Posted is the id of the finding magnum had posted (Candidate.Posted)
	// that reports a review summary's point; "" when none does.
	Posted string `json:"posted,omitempty"`
	// Because says why a not_issue is none: BecauseWrong, BecauseQuestion,
	// or the "<path>:<line>" of the code that already handles the point.
	Because string `json:"because,omitempty"`
	// Stage is where a factory-origin candidate went wrong
	// (store.MissStages): kept only on such a candidate of class miss,
	// style or outside, and only when it is one of them.
	Stage string `json:"stage,omitempty"`
}

// Output is the classifier's answer file: an item per candidate and a
// thread item per own thread.
type Output struct {
	Items   []Item       `json:"items"`
	Threads []ThreadItem `json:"threads,omitempty"`
}

// ParseOutput reads the classifier's answer for cands, the rejected
// findings it was given and the own threads: one item per candidate, no
// other id, a known class, and a rejected finding it names one of
// rejected's; a miss also has a severity (P0 to P3), a title of at most
// TitleMax runes, a lesson, a scope (repo or general), lines [from, to]
// with 1 <= from <= to and one to MatchMax patterns of at most PatternMax
// bytes that compile as case-insensitive Go regular expressions. Only a
// miss keeps those fields: the other classes keep their id, class,
// rejected and posted finding. A posted finding an item names must be one
// of its candidate's; class summary is only for a review summary with
// an inline comment that is not short or a reply (sumsUp); a not_issue says why (checkBecause). A factory-origin candidate (Candidate.Origin) of class
// miss, style or outside also keeps its stage when it is plan, code or
// review (itemStage); any other stage is dropped, never an error. Likewise one thread item per own thread, no other id
// and a known outcome; a declined or argued one also has a verdict, and a
// wrong, over_ranked or missing_context verdict a lesson, a scope and
// patterns as a miss has (checkThread), except on a thread only magnum's
// fixer answered (OwnThread.Fixer), which keeps none. The error names ids
// and fields, never the classifier's text, so it can go back into a prompt.
func ParseOutput(data []byte, cands []Candidate, rejected []Rejected, threads []OwnThread) (map[string]Item, map[string]ThreadItem, error) {
	items, answers, errs, terrs := parseOutput(data, cands, rejected, threads)
	if errs = append(errs, terrs...); len(errs) > 0 {
		return nil, nil, errors.Join(errs...)
	}
	return items, answers, nil
}

// SalvageOutput is ParseOutput for an answer the classifier will not
// correct any more: an item that is invalid or missing costs only itself.
// It returns the valid items and the ids of the candidates without one, in
// cands' order, which stay unclassified. It is ParseOutput's error when the
// answer names no candidate, has no valid item for any of several, or has
// an invalid thread item.
func SalvageOutput(data []byte, cands []Candidate, rejected []Rejected, threads []OwnThread) (map[string]Item, map[string]ThreadItem, []string, error) {
	items, answers, errs, terrs := parseOutput(data, cands, rejected, threads)
	missing := 0
	var left []string
	for _, c := range cands {
		if _, ok := items[c.ID]; !ok {
			left = append(left, c.ID)
		}
	}
	for _, err := range errs {
		if errors.Is(err, errNoItem) {
			missing++
		}
	}
	if len(terrs) > 0 || items == nil || (len(cands) > 0 && missing == len(cands)) || (len(cands) > 1 && len(items) == 0) {
		return nil, nil, nil, errors.Join(append(errs, terrs...)...)
	}
	return items, answers, left, nil
}

// errNoItem is a candidate the answer has no item for.
var errNoItem = errors.New("no item for")

// parseOutput reads an answer: the valid items and thread items, what is
// wrong with the items and with the thread items. No items at all (nil) is
// an answer that cannot be read.
func parseOutput(data []byte, cands []Candidate, rejected []Rejected, threads []OwnThread) (map[string]Item, map[string]ThreadItem, []error, []error) {
	var out struct { // Output, each item apart: a wrong type in one is that item's error
		Items   []json.RawMessage `json:"items"`
		Threads []ThreadItem      `json:"threads"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&out); err != nil {
		return nil, nil, []error{fmt.Errorf("not a JSON object with an \"items\" list: %s", jsonProblem(err))}, nil
	}
	want := map[string]Candidate{}
	for _, c := range cands {
		want[c.ID] = c
	}
	items := map[string]Item{}
	seen := map[string]bool{}
	var errs []error
	for i, raw := range out.Items {
		var it Item
		terr := json.Unmarshal(raw, &it) // a wrong type leaves the other fields read
		id := strings.TrimSpace(it.ID)
		c, known := want[id]
		switch {
		case !known:
			errs = append(errs, fmt.Errorf("item %d: its id is no candidate's", i+1))
			continue
		case seen[id]:
			errs = append(errs, fmt.Errorf("item %d: a second item for %s", i+1, id))
			continue
		}
		seen[id] = true
		if terr != nil {
			errs = append(errs, fmt.Errorf("item %s: %s", id, jsonProblem(terr)))
			continue
		}
		it.ID = id
		it.Rejected = strings.TrimSpace(it.Rejected)
		if it.Rejected != "" && !slices.ContainsFunc(rejected, func(r Rejected) bool { return r.ID == it.Rejected }) {
			errs = append(errs, fmt.Errorf("item %s: rejected names no rejected finding of the candidates file", id))
			continue
		}
		it.Posted = strings.TrimSpace(it.Posted)
		if it.Posted != "" && !slices.ContainsFunc(c.Posted, func(p Posted) bool { return p.ID == it.Posted }) {
			errs = append(errs, fmt.Errorf("item %s: posted names no posted finding of its candidate", id))
			continue
		}
		if it.Class == ClassSummary && !sumsUp(c) {
			errs = append(errs, fmt.Errorf("item %s: class summary is only for a review summary with an inline comment that is not short or a reply", id))
			continue
		}
		v, err := checkItem(it)
		if err != nil {
			errs = append(errs, fmt.Errorf("item %s: %w", id, err))
			continue
		}
		v.Stage = itemStage(it, c.Origin == OriginFactory)
		items[id] = v
	}
	for _, c := range cands {
		if !seen[c.ID] {
			errs = append(errs, fmt.Errorf("%w %s", errNoItem, c.ID))
		}
	}
	answers, terrs := parseThreads(out.Threads, threads)
	return items, answers, errs, terrs
}

// sumsUp reports whether c is a review summary with an inline comment that
// speaks for itself: a short one gets no row, and a reply never had one.
func sumsUp(c Candidate) bool {
	return slices.ContainsFunc(c.Inline, func(ic InlineComment) bool { return ic.Found != FoundShort && ic.Found != FoundReply })
}

// parseThreads checks an answer's thread items against the own threads:
// one each and no other id, each valid (checkThread; a thread only the
// fixer answered keeps no lesson).
func parseThreads(got []ThreadItem, threads []OwnThread) (map[string]ThreadItem, []error) {
	want := map[string]bool{}
	fixer := map[string]bool{}
	for _, t := range threads {
		want[t.ID], fixer[t.ID] = true, t.Fixer
	}
	out := map[string]ThreadItem{}
	seen := map[string]bool{}
	var errs []error
	for i, it := range got {
		id := strings.TrimSpace(it.ID)
		switch {
		case !want[id]:
			errs = append(errs, fmt.Errorf("thread %d: its id is no own thread's", i+1))
			continue
		case seen[id]:
			errs = append(errs, fmt.Errorf("thread %d: a second thread item for %s", i+1, id))
			continue
		}
		seen[id] = true
		it.ID = id
		v, err := checkThread(it, fixer[id])
		if err != nil {
			errs = append(errs, fmt.Errorf("thread %s: %w", id, err))
			continue
		}
		out[id] = v
	}
	for _, t := range threads {
		if !seen[t.ID] {
			errs = append(errs, fmt.Errorf("no thread item for %s", t.ID))
		}
	}
	return out, errs
}

// itemStage is the stage kept of item it: one of store.MissStages, any case
// and spacing aside, on a factory-origin candidate of class miss, style or
// outside; "" otherwise (none given, an unknown value, a candidate not of
// the factory, a not_issue, a summary), never guessed and never an error.
func itemStage(it Item, factory bool) string {
	stage := strings.ToLower(strings.TrimSpace(it.Stage))
	if !factory || it.Class == store.MissNotIssue || it.Class == ClassSummary || !slices.Contains(store.MissStages, stage) {
		return ""
	}
	return stage
}

// checkItem validates one item and returns what is kept of it.
func checkItem(it Item) (Item, error) {
	switch it.Class {
	case store.MissNotIssue:
		because, err := checkBecause(it.Because)
		return Item{ID: it.ID, Class: it.Class, Rejected: it.Rejected, Posted: it.Posted, Because: because}, err
	case store.MissStyle, store.MissOutside, ClassSummary:
		return Item{ID: it.ID, Class: it.Class, Rejected: it.Rejected, Posted: it.Posted}, nil
	case store.MissMiss:
	default:
		return Item{}, fmt.Errorf("class must be miss, not_issue, style, outside or summary")
	}
	it.Because = ""
	var errs []error
	switch it.Severity {
	case "P0", "P1", "P2", "P3":
	default:
		errs = append(errs, errors.New("a miss needs a severity P0, P1, P2 or P3"))
	}
	it.Title = strings.TrimSpace(it.Title)
	if it.Title == "" || utf8.RuneCountInString(it.Title) > TitleMax {
		errs = append(errs, fmt.Errorf("a miss needs a title of 1 to %d characters", TitleMax))
	}
	it.Lesson = strings.TrimSpace(it.Lesson)
	if it.Lesson == "" {
		errs = append(errs, errors.New("a miss needs a lesson"))
	}
	if it.Scope != store.MissScopeRepo && it.Scope != store.MissScopeGeneral {
		errs = append(errs, errors.New("a miss needs a scope, repo or general"))
	}
	if len(it.Lines) != 2 || it.Lines[0] < 1 || it.Lines[0] > it.Lines[1] {
		errs = append(errs, errors.New("a miss needs lines [from, to] with 1 <= from <= to"))
	}
	errs = append(errs, checkMatch(it.Match, "a miss")...)
	if len(errs) > 0 {
		return Item{}, errors.Join(errs...)
	}
	return it, nil
}

var (
	// handledRe is a place in a file, "<path>:<line>" or a range of lines
	// ("a.rb:12-14", "a.rb:L12"), with any words after it.
	handledRe = regexp.MustCompile(`^([^\s:]+):[Ll]?([1-9]\d*)(?:-[Ll]?([1-9]\d*))?\b`)
	// noIssueRe is a reason without a place, with any words after it.
	noIssueRe = regexp.MustCompile(`(?i)^(` + BecauseWrong + `|` + BecauseQuestion + `)\b`)
)

// checkBecause is why a comment is no issue: BecauseWrong, BecauseQuestion
// or the "<path>:<line>" of the code that handles its point. "The code
// already handles it" without the line is refused: that claim, unchecked,
// has hidden a real miss. Case, backticks and words after the reason do not
// matter and are not kept.
func checkBecause(because string) (string, error) {
	because = strings.TrimSpace(strings.ReplaceAll(because, "`", ""))
	if m := noIssueRe.FindStringSubmatch(because); m != nil {
		return strings.ToLower(m[1]), nil
	}
	if m := handledRe.FindStringSubmatch(because); m != nil {
		at := m[1] + ":" + m[2]
		if m[3] != "" {
			at += "-" + m[3]
		}
		return at, nil
	}
	return "", fmt.Errorf("a not_issue needs because: %s, %s, or the <path>:<line> of the code that handles it (without such a line it is no not_issue)",
		BecauseWrong, BecauseQuestion)
}

// checkMatch checks the patterns of what (a miss, a verdict): one to
// MatchMax, each of 1 to PatternMax bytes that compiles as a
// case-insensitive Go regular expression.
func checkMatch(match []string, what string) []error {
	var errs []error
	if n := len(match); n < 1 || n > MatchMax {
		errs = append(errs, fmt.Errorf("%s needs 1 to %d match patterns", what, MatchMax))
	}
	for j, m := range match {
		if len(m) == 0 || len(m) > PatternMax {
			errs = append(errs, fmt.Errorf("match %d must be 1 to %d characters", j+1, PatternMax))
		} else if _, err := regexp.Compile("(?i)" + m); err != nil {
			errs = append(errs, fmt.Errorf("match %d does not compile as a Go regular expression", j+1))
		}
	}
	return errs
}

// jsonProblem is a decode error without the input's text.
func jsonProblem(err error) string {
	var se *json.SyntaxError
	var te *json.UnmarshalTypeError
	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("syntax error at byte %d", se.Offset)
	case errors.As(err, &te):
		return fmt.Sprintf("%s has the wrong type", te.Field)
	}
	return "unreadable"
}

// Why ScrubLesson dropped a lesson (the reason of a lesson_rejected event).
const (
	LessonIssueRef  = "issue_ref"  // a pull request or issue number (#123)
	LessonURL       = "url"        // a link
	LessonLogin     = "login"      // a login of the pull request, with or without "@"
	LessonNamesRepo = "names_repo" // the repository's owner or name, in a general lesson
)

var (
	refRe = regexp.MustCompile(`#\d+`)
	urlRe = regexp.MustCompile(`(?i)\b(?:https?://|www\.)`)
)

// ScrubLesson returns lesson when it teaches without retelling the pull
// request, else "" and why (Lesson*): a pull request or issue reference
// (#123), a URL, one of people (the author's and the reviewers' logins),
// with or without "@", or an @mention of one of own (magnum's logins, whose
// bare name is often the organization's); a "[bot]" suffix is ignored, and
// "@" before anything else is code (@property, @Transactional). A lesson of
// scope general may not name the repository's owner or name either (repo),
// backticks or not, since general lessons can reach the public judge
// skill; a repo lesson goes to that repository's own notes and may. Words
// match whole and case-insensitively.
func ScrubLesson(lesson, scope string, people, own, repo []string) (string, string) {
	low := strings.ToLower(lesson)
	has := func(words []string, prefix string) bool {
		for _, w := range words {
			w = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(w), "[bot]"))
			if w != "" && containsWord(low, prefix+w) {
				return true
			}
		}
		return false
	}
	switch {
	case refRe.MatchString(lesson):
		return "", LessonIssueRef
	case urlRe.MatchString(lesson):
		return "", LessonURL
	case has(people, ""), has(own, "@"):
		return "", LessonLogin
	case scope != store.MissScopeRepo && has(repo, ""):
		return "", LessonNamesRepo
	}
	return lesson, ""
}

// containsWord reports whether s holds w with no letter or digit right
// before or after it.
func containsWord(s, w string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], w)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(w)
		before, _ := utf8.DecodeLastRuneInString(s[:start])
		after, _ := utf8.DecodeRuneInString(s[end:])
		if !wordRune(before) && !wordRune(after) {
			return true
		}
		i = start + 1
	}
}

func wordRune(r rune) bool { return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r)) }

// WriteFileAtomic writes data to name inside root: a temporary file next to
// it, then a rename, so a reader never sees half a file. name comes from
// GitHub (a commented path), and root confines it to the retro directory.
func WriteFileAtomic(root *os.Root, name string, data []byte) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return fsx.WriteFileAtomicIn(root, name, data, 0o600)
}
