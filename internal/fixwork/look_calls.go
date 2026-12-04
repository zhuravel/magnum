package fixwork

// The fixer's calls the look raised (DECISIONS "A call the fixer left is a
// call when the look raises it"). A fixer that cannot settle a finding of
// magnum's alone leaves you the choice under its report's "## Needs you"
// ("not fixed. The author's call: … (a) … (b) …") and posts nothing in the
// thread. When its loop's end records no call (an autofix = "open" loop
// that ends with no attention of its own), a later look finds the finding
// still open and raises it (attention.LookRaiseText, its key
// rthread:<id>), and nothing could turn your choice into a fix: in.Calls
// knew only the calls a loop's end recorded, so `magnum fix --decide`
// refused the thread. Now the look records, in its ledger, each raised
// finding whose thread the newest of the PR's fixer reports names as an
// author's call with options (LookCallOf), with when the fixer made it, and
// in.Calls takes those beside the recorded ones (LookCallTimes), which win.
// The report is the only source: a comment in the thread is never a call,
// whoever wrote it. The words are the fixer's, cleaned and cut: a reader
// only shows them, never as instructions.

import (
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// How a look call is dated (LookCall.Dated): by the end of the fix run
// whose report holds it, else by the report file's time.
const (
	LookCallRunEnd   = "run_end"
	LookCallFileTime = "report_file"
)

// lookCallMax bounds a look call's entry (runes, LookCall.Entry): the
// options of an author's call run over a few sentences each.
const lookCallMax = 2000

// reportReadMax bounds the read of a fixer's report for its calls
// (ReadCallReport): a report is a few lines, and a file past this is cut,
// so it does not parse.
const reportReadMax = 1 << 20

// LookCall is a call the fixer left you in one of magnum's threads that
// the look's raise names (Ledger.LookCalls): the thread (its first
// comment's id) and its link, the fixer's report that holds it, when the
// fixer made it (At: the end of the report's run, Dated LookCallRunEnd;
// else the report file's time, LookCallFileTime; never the raise's time,
// nor a loop's hand-off) and the report's "## Needs you" entry (Entry: the
// fixer's words, control characters as spaces, token-shaped text masked,
// cut at lookCallMax runes), whose options the call offers (EntryOptions),
// and the fixer's details of the call (Detail: its report's "## Call
// details" block of the thread, when its options are the entry's,
// DetailFor; nil for none), which the factory screen's call card draws.
type LookCall struct {
	Thread int64       `json:"thread"`
	URL    string      `json:"url,omitempty"`
	Report string      `json:"report"`
	At     time.Time   `json:"at"`
	Dated  string      `json:"dated"`
	Entry  string      `json:"entry"`
	Detail *CallDetail `json:"detail,omitempty"`
}

// CallReport is a fixer's report a look call may come from (LookCallOf):
// its path, its "## Needs you" entries, its details of its author's calls
// (FixReport.Details), when its run ended (zero: not known) and when its
// file was written.
type CallReport struct {
	Path     string
	NeedsYou []string
	Details  map[string]CallDetail
	Ended    time.Time
	Written  time.Time
}

// made is when r's fixer made its calls, and how that is known: its run's
// end, else its file's time.
func (r CallReport) made() (time.Time, string) {
	if !r.Ended.IsZero() {
		return r.Ended.UTC(), LookCallRunEnd
	}
	return r.Written.UTC(), LookCallFileTime
}

// ReadCallReport reads f, the fixer's report of run runID at path, at
// most reportReadMax of it: its "## Needs you" entries, with ended, when
// the run ended (zero: not known), and the file's time. ok is false when
// it does not read, or is not that run's report (one report per head: a
// later run at the head rewrote it).
func ReadCallReport(f fs.File, path, runID string, ended time.Time) (CallReport, bool) {
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return CallReport{}, false
	}
	b, err := io.ReadAll(io.LimitReader(f, reportReadMax))
	if err != nil {
		return CallReport{}, false
	}
	rep, err := ParseFixReport(string(b), runID)
	if err != nil {
		return CallReport{}, false
	}
	return CallReport{Path: path, NeedsYou: rep.NeedsYou, Details: rep.Details, Ended: ended, Written: fi.ModTime()}, true
}

// LookCallOf is the fixer's open call in magnum's thread root (url its
// link) that reports hold (any order): the newest of them made at or
// before raised (its run's end, else its file's time) whose "## Needs you"
// names the thread decides, and its entry must be an author's call that
// offers options (EntryOptions), with its details when the report has
// them for those options (DetailFor). ok is false when none names the thread,
// or the newest that does offers none: a report that says the fixer fixed
// the finding, or declined it, takes back the options an older one named.
func LookCallOf(root int64, url string, reports []CallReport, raised time.Time) (LookCall, bool) {
	id := strconv.FormatInt(root, 10)
	var call LookCall
	found := false
	for _, r := range reports {
		at, dated := r.made()
		if at.IsZero() || at.After(raised) || found && !at.After(call.At) {
			continue
		}
		i := slices.IndexFunc(r.NeedsYou, func(e string) bool {
			n, ok := ReadNeedsYouEntry(e)
			return ok && n.ID == id && n.Asks()
		})
		if i < 0 {
			continue
		}
		call, found = LookCall{Thread: root, URL: url, Report: r.Path, At: at, Dated: dated, Entry: cleanEntry(r.NeedsYou[i])}, true
		if d, ok := DetailFor(r.Details, id, len(EntryOptions(call.Entry))); ok {
			call.Detail = &d
		}
	}
	if !found || len(EntryOptions(call.Entry)) == 0 {
		return LookCall{}, false
	}
	return call, true
}

// cleanEntry is a fixer's entry as a look call keeps it: control
// characters as spaces, token-shaped text masked (execx.Redact), cut at
// lookCallMax runes.
func cleanEntry(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return textx.Clip(strings.TrimSpace(execx.Redact(s)), lookCallMax)
}

// skippedPrefix starts the key of a finding of magnum's review a fixer
// skipped without a word (MagnumItemsOf): rthread:<the thread's first
// comment's id>.
const skippedPrefix = "rthread:"

// skippedKey is the key of the skipped finding in magnum's thread root.
func skippedKey(root int64) string { return skippedPrefix + strconv.FormatInt(root, 10) }

// SkippedRoot is the thread of key when it is a skipped finding's
// (rthread:<id>); ok false for any other key.
func SkippedRoot(key string) (int64, bool) {
	s, ok := strings.CutPrefix(key, skippedPrefix)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}

// LookCallTimes are the threads of l's look calls whose key the look's
// raise still holds (Raised), with when the fixer made each: the look's
// part of in.Calls (the daemons' fixerCalls), where a loop's own record of
// the thread wins. nil for none.
func (l Ledger) LookCallTimes() map[int64]time.Time {
	var out map[int64]time.Time
	for _, c := range l.LookCalls {
		if c.At.IsZero() || !slices.Contains(l.Raised, skippedKey(c.Thread)) {
			continue
		}
		if out == nil {
			out = map[int64]time.Time{}
		}
		out[c.Thread] = c.At
	}
	return out
}

// RaisedCalls are l's look calls a reader shows as calls (the factory
// screen's card) on pr, whose attention is of kind: while the look's raise
// is pr's attention (RaisedHere), those whose key it still holds.
func (l Ledger) RaisedCalls(pr store.PR, kind string) []LookCall {
	if !l.RaisedHere(pr, kind) || !attention.LookRaise(l.RaisedMsg) {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(l.LookCalls), func(c LookCall) bool { return !slices.Contains(l.Raised, skippedKey(c.Thread)) })
}

// SyncLookCalls keeps l's look calls in step with its raise, at the end of
// the look's step: none while the raise is not up (up false: lifted,
// replaced by another attention, or never made); else one for each raised
// key of a finding the fixer skipped in magnum's thread (rthread:<id>)
// that holds an open call: the one recorded, kept as it is (a later run at
// the head rewrites the report it came from: one report per head), else,
// when find is not nil (the look raised or read GitHub: the record's
// refresh), the one find reads now (LookCallOf over the PR's reports), with
// the thread's link from the look's read (Read.Mine). The calls of keys no
// longer raised go: a whole read prunes the key of a thread answered since
// (a reply of yours, or the fixer's), and the lift drops them all.
func (l *Ledger) SyncLookCalls(up bool, find func(root int64, url string) (LookCall, bool)) {
	if !up {
		l.LookCalls = nil
		return
	}
	var out []LookCall
	for _, k := range l.Raised {
		root, ok := SkippedRoot(k)
		if !ok {
			continue
		}
		if i := slices.IndexFunc(l.LookCalls, func(c LookCall) bool { return c.Thread == root }); i >= 0 {
			out = append(out, l.LookCalls[i])
			continue
		}
		if find == nil {
			continue
		}
		url := ""
		if i := slices.IndexFunc(l.Read.Mine, func(mt MagnumThread) bool { return mt.RootID == root }); i >= 0 {
			url = l.Read.Mine[i].URL
		}
		if c, ok := find(root, url); ok {
			out = append(out, c)
		}
	}
	l.LookCalls = out
}
