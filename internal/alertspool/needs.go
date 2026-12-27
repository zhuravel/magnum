package alertspool

// needs-<daemon>.json: what waits on you, in words. It stands beside the
// records and is no record: it holds free text (a title, a question, its
// options), since a page that says only "1 task waits on you" sends you to a
// terminal to learn which. So a reader trusts none of its text: it is plain
// text, cleaned (cleanText) and capped here, NOT escaped for Slack or any
// other place, and each reader escapes it (Slack: & < >) for where it shows
// it. The daemon scrubs secrets out of it before it comes here. The records
// keep their guarantee: none of this text is ever in one.
//
// Each daemon replaces its own file (a rename) each time its waits change,
// and with each count record it writes, so a file whose count is not the
// newest record's, or whose time is before it, is stale (a write that
// failed or hangs) and a reader falls back to the record's count.

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/fsx"
)

// The bounds of needs-<daemon>.json. Lengths are in characters (runes); a
// longer text is cut on a word and ends in "…".
const (
	MaxNeedsBytes = 16 << 10 // the file
	MaxNeeds      = 5        // its items; count says how many wait in all
	MaxOptions    = 6        // an item's options

	maxTitle    = 120
	maxQuestion = 300
	maxOption   = 60
	maxWait     = 60
	maxKey      = 100 // key
	maxKeyID    = 200 // key_id
	maxURL      = 300
)

// The kinds of a Need, needyou's.
const (
	NeedTask    = "task"
	NeedPR      = "pr"
	NeedFactory = "factory"
)

// Need is one thing that waits on you. Its zero fields are left out of the
// file, but for the four every item has: KeyID, Kind, Key and Command.
type Need struct {
	// KeyID is the wait's stable key: the "key" of its item in `magnum
	// needs --json` ("13", "example/shop#7"). A new question of the same
	// task keeps it: QuestionID and QuestionRevision tell those apart.
	KeyID string
	Kind  string // NeedTask, NeedPR or NeedFactory
	Wait  string // its short wait: "questions", "your call"
	Key   string // the name you know it by: "PR-12345", "example/shop#7"
	Title string
	Task  int64  // the factory task's id
	Repo  string // owner/name
	PR    int
	Since time.Time // when the wait began

	// Question is the first question that waits for your answer, Questions
	// how many do. QuestionID is the factory's id of a task's question, or
	// the id of the review comment a fixer's call is about;
	// QuestionRevision the revision of a task's questions (a call has none).
	Question         string
	QuestionID       int64
	QuestionRevision int
	Questions        int
	Options          []string // the question's answers, short labels
	Recommended      *int     // the recommended option's index in Options, nil for none

	URL     string // the ticket's or the PR's page
	Command string // opens this item in the terminal it is typed in (OpenCommand)
}

// Needs is the content of needs-<daemon>.json: how many things wait on you
// (Count, the number the count record carries) and the first MaxNeeds of
// them in the daemon's own order (mostly the oldest wait first), as they
// were at At (written_at).
type Needs struct {
	At    time.Time
	Count int
	Items []Need
}

// The screens OpenCommand opens.
const (
	ScreenFactory = "factory" // `magnum factory`, the factory screen
	ScreenBoard   = "tui"     // `magnum tui`, the PR board
)

var (
	needKeyRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:#()@ -]{0,159}$`)
	bareKeyRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:-]*$`)
	commandRE  = regexp.MustCompile(`^magnum (?:needs|(?:factory|tui)(?: --goto (?:[A-Za-z0-9][A-Za-z0-9._/:-]{0,159}|'[A-Za-z0-9][A-Za-z0-9._/:#()@ -]{0,159}'))?)$`)
	needRepoRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}/[A-Za-z0-9._-]{1,100}$`)
	needURLRE  = regexp.MustCompile(`^https://[a-z0-9](?:[a-z0-9.-]{0,200}[a-z0-9])?(?:/[A-Za-z0-9._~/%+-]*)?$`)
)

// OpenCommand is the command line that opens the wait of key in the
// terminal it is typed in, a plain SSH login's too: the screen on that
// wait's card or row (`magnum factory --goto 13`), quoted for a shell. It is
// not `magnum goto`, which shows a screen in the pane server's own window. A
// key a shell line cannot safely carry opens the screen alone.
func OpenCommand(screen, key string) string {
	switch {
	case !needKeyRE.MatchString(key):
		return "magnum " + screen
	case bareKeyRE.MatchString(key):
		return "magnum " + screen + " --goto " + key
	}
	return "magnum " + screen + " --goto '" + key + "'"
}

// needWire and needsWire are the file: a field with nothing to say is left
// out, never null.
type needWire struct {
	KeyID            string   `json:"key_id"`
	Kind             string   `json:"kind"`
	Wait             string   `json:"wait,omitempty"`
	Key              string   `json:"key"`
	Title            string   `json:"title,omitempty"`
	Task             int64    `json:"task,omitempty"`
	Repo             string   `json:"repo,omitempty"`
	PR               int      `json:"pr,omitempty"`
	Since            string   `json:"since,omitempty"`
	Question         string   `json:"question,omitempty"`
	QuestionID       int64    `json:"question_id,omitempty"`
	QuestionRevision int      `json:"question_revision,omitempty"`
	Questions        int      `json:"questions,omitempty"`
	Options          []string `json:"options,omitempty"`
	Recommended      *int     `json:"recommended,omitempty"`
	URL              string   `json:"url,omitempty"`
	Command          string   `json:"command"`
}

type needsWire struct {
	V         int        `json:"v"`
	WrittenAt string     `json:"written_at"`
	Daemon    Daemon     `json:"daemon"`
	Count     int        `json:"count"`
	Items     []needWire `json:"items"`
}

// invisible reports whether r shows nothing or changes how the text around
// it shows: control and format characters (bidi, zero-width), surrogates and
// private-use characters, and the fillers and variation selectors Unicode
// says to ignore.
func invisible(r rune) bool {
	return r == unicode.ReplacementChar || r == '\u2800' ||
		unicode.In(r, unicode.C, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// cleanText is s on one line, its invisible characters gone (a tab or a
// line's end is a space), cut on a word to at most limit runes.
func cleanText(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case invisible(r):
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	cut := string(r[:limit-1])
	if i := strings.LastIndexByte(cut, ' '); i > len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.-") + "…"
}

// wire is n as the file holds it: its texts cleaned and capped, what the
// contract does not take left out.
func (n Need) wire() needWire {
	w := needWire{KeyID: cleanText(n.KeyID, maxKeyID), Kind: n.Kind, Wait: cleanText(n.Wait, maxWait), Key: cleanText(n.Key, maxKey),
		Title: cleanText(n.Title, maxTitle), Task: max(n.Task, 0), Question: cleanText(n.Question, maxQuestion), Command: n.Command}
	if w.Key == "" {
		w.Key = cleanText(n.KeyID, maxKey)
	}
	if needRepoRE.MatchString(n.Repo) {
		w.Repo = n.Repo
	}
	if n.PR >= 1 && n.PR <= 9999999 {
		w.PR = n.PR
	}
	if validTime(n.Since) {
		w.Since = stamp(n.Since)
	}
	if len(n.URL) <= maxURL && needURLRE.MatchString(n.URL) {
		w.URL = n.URL
	}
	if w.Question == "" {
		return w
	}
	w.QuestionID, w.QuestionRevision, w.Questions = max(n.QuestionID, 0), max(n.QuestionRevision, 0), min(max(n.Questions, 1), 10000)
	for _, o := range n.Options {
		o = cleanText(o, maxOption)
		if o == "" { // an index into the options would name another one
			w.Options = nil
			break
		}
		w.Options = append(w.Options, o)
	}
	w.Options = w.Options[:min(len(w.Options), MaxOptions)]
	if n.Recommended != nil && *n.Recommended >= 0 && *n.Recommended < len(w.Options) {
		w.Recommended = new(*n.Recommended)
	}
	return w
}

// encode is the file of n for daemon d: one line of JSON of at most
// MaxNeedsBytes. It takes the first MaxNeeds items, and drops the last ones
// while the file is too large; Count keeps the whole number.
func (n Needs) encode(d Daemon) ([]byte, error) {
	w := needsWire{V: Version, WrittenAt: stamp(n.At), Daemon: d, Count: min(max(n.Count, 0), 10000), Items: []needWire{}}
	for _, it := range n.Items[:min(len(n.Items), MaxNeeds, w.Count)] {
		w.Items = append(w.Items, it.wire())
	}
	for {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false) // plain text: the reader escapes
		if err := enc.Encode(w); err != nil {
			return nil, refuse("%v", err)
		}
		if b.Len() > MaxNeedsBytes && len(w.Items) > 0 {
			w.Items = w.Items[:len(w.Items)-1]
			continue
		}
		return b.Bytes(), CheckNeeds(b.Bytes())
	}
}

// needsFile is the state of needs-<daemon>.json's writer.
type needsFile struct {
	mu      sync.Mutex
	next    *needsWrite // the newest state not written yet
	busy    bool        // a writer runs
	idle    *sync.Cond  // signaled when none does
	written string      // the identity of the state in the file, "" for none
	failing Failing
}

type needsWrite struct{ data, same string }

// PutNeeds has needs-<daemon>.json hold n, and returns at once: a goroutine
// of its own writes, one at a time, so a slow or hung disk never holds the
// daemon's tick. While one writes, only the newest state waits for it. The
// daemon calls it each tick: a state the file holds already, its time aside,
// is not written again unless record, when the daemon wrote its newest count
// record, moved since; and a write that failed is tried again by the next
// call, warned once while it keeps failing (Failing).
func (s *Spool) PutNeeds(log *slog.Logger, n Needs, record time.Time) {
	if !s.On() {
		return
	}
	data, err := n.encode(s.Daemon)
	f := &s.needs
	f.mu.Lock()
	defer f.mu.Unlock()
	if err != nil { // the contract refused it: no text of it in the log
		f.say(log, err)
		return
	}
	timeless := n
	timeless.At = time.Unix(0, 0)
	same, _ := timeless.encode(s.Daemon) // n's own encoding passed
	w := &needsWrite{data: string(data), same: stamp(record) + " " + string(same)}
	if f.busy {
		f.next = w
		return
	}
	if w.same == f.written {
		return
	}
	f.next, f.busy = w, true
	go s.writeNeeds(log)
}

// say logs err, the outcome of a write, once while it stays the same.
func (f *needsFile) say(log *slog.Logger, err error) {
	f.failing.Log(log, err, "alert spool: the file of what waits on you not written; tried again on the next tick",
		"alert spool: the file of what waits on you written again")
}

// writeNeeds writes the newest state until none is left.
func (s *Spool) writeNeeds(log *slog.Logger) {
	f := &s.needs
	for {
		f.mu.Lock()
		w := f.next
		f.next = nil
		if w == nil || w.same == f.written {
			f.busy = false
			if f.idle != nil {
				f.idle.Broadcast()
			}
			f.mu.Unlock()
			return
		}
		f.mu.Unlock()
		err := s.replaceNeeds([]byte(w.data))
		f.say(log, err)
		f.mu.Lock()
		f.written = w.same
		if err != nil {
			f.written = ""
		}
		f.mu.Unlock()
	}
}

// replaceNeeds replaces the file with data by a rename inside the spool. It
// never takes s.mu: a write that hangs must not hold the records' writers.
func (s *Spool) replaceNeeds(data []byte) error {
	if s.ReplaceNeeds != nil {
		return s.ReplaceNeeds(data)
	}
	root, err := s.open()
	if err != nil {
		return err
	}
	defer root.Close()
	// A file a crash loses reads as stale: no disk flush.
	return fsx.ReplaceFileIn(root, NeedsName(s.Daemon), data, 0o644)
}

// NeedsName is the name of daemon d's file of what waits on you.
func NeedsName(d Daemon) string { return "needs-" + string(d) + ".json" }

// WaitNeeds waits until no write of needs-<daemon>.json runs or waits, for
// the tests: a daemon never waits for it.
func (s *Spool) WaitNeeds() {
	if !s.On() {
		return
	}
	f := &s.needs
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.idle == nil {
		f.idle = sync.NewCond(&f.mu)
	}
	for f.busy {
		f.idle.Wait()
	}
}

// CheckNeeds validates needs-<daemon>.json's bytes as a reader must: at most
// MaxNeedsBytes, exactly the contract's fields, each of its type, within its
// length and with no character that hides (cleanText), the command one of
// OpenCommand's, the link https. It is the golden fixtures' test.
func CheckNeeds(data []byte) error {
	if len(data) > MaxNeedsBytes {
		return refuse("%d bytes, over %d", len(data), MaxNeedsBytes)
	}
	m, err := object(data)
	if err != nil {
		return err
	}
	if keys := slices.Sorted(maps.Keys(m)); !slices.Equal(keys, []string{"count", "daemon", "items", "v", "written_at"}) {
		return refuse("needs fields %s", strings.Join(keys, ","))
	}
	var at time.Time
	var d Daemon
	if err := common(map[string]json.RawMessage{"v": m["v"], "at": m["written_at"], "daemon": m["daemon"]}, &at, &d); err != nil {
		return err
	}
	var count *int
	if err := integer(m["count"], &count); err != nil || count == nil || *count < 0 || *count > 10000 {
		return refuse("count is no number of 0..10000")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(m["items"], &items); err != nil || items == nil || len(items) > min(MaxNeeds, *count) {
		return refuse("items is no list of at most %d, or longer than count", MaxNeeds)
	}
	for i, raw := range items {
		if err := checkNeed(raw); err != nil {
			return refuse("item %d: %v", i, err)
		}
	}
	return nil
}

// checkNeed holds one item to the contract.
func checkNeed(raw json.RawMessage) error {
	if bytes.Contains(raw, []byte("null")) {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			return err
		}
		for k, v := range m {
			if string(v) == "null" {
				return refuse("%s is null, not left out", k)
			}
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var w needWire
	if err := dec.Decode(&w); err != nil {
		return err
	}
	for _, f := range []struct {
		name, text string
		limit      int
		required   bool
	}{{"key_id", w.KeyID, maxKeyID, true}, {"key", w.Key, maxKey, true}, {"wait", w.Wait, maxWait, false}, {"title", w.Title, maxTitle, false},
		{"question", w.Question, maxQuestion, false}} {
		if (f.required && f.text == "") || cleanText(f.text, f.limit) != f.text {
			return refuse("%s is missing, too long or not clean", f.name)
		}
	}
	for _, o := range w.Options {
		if o == "" || cleanText(o, maxOption) != o {
			return refuse("an option is empty, too long or not clean")
		}
	}
	return w.checkValues()
}

// checkValues holds w's values that are no free text to the contract.
func (w needWire) checkValues() error {
	if w.Since != "" {
		if _, err := parseStamp(w.Since); err != nil {
			return refuse("since: %v", err)
		}
	}
	bad := func(s string, re *regexp.Regexp) bool { return s != "" && !re.MatchString(s) }
	switch {
	case w.Kind != NeedTask && w.Kind != NeedPR && w.Kind != NeedFactory:
		return refuse("unknown kind")
	case !commandRE.MatchString(w.Command):
		return refuse("command is none that opens a wait")
	case bad(w.Repo, needRepoRE), bad(w.URL, needURLRE), len(w.URL) > maxURL:
		return refuse("repo or url is none")
	case w.Task < 0, w.PR < 0, w.PR > 9999999, w.QuestionID < 0, w.QuestionRevision < 0, w.Questions < 0, w.Questions > 10000:
		return refuse("a number is out of its range")
	case len(w.Options) > MaxOptions, w.Recommended != nil && (*w.Recommended < 0 || *w.Recommended >= len(w.Options)):
		return refuse("too many options, or recommended names none")
	case w.Question == "" && (w.Questions > 0 || w.QuestionID > 0 || w.QuestionRevision > 0 || len(w.Options) > 0):
		return refuse("a question's fields with no question")
	}
	return nil
}
