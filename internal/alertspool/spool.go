// Package alertspool writes magnum's alert spool, contract v1: fixed-shape
// JSON records of the daemons' changes of state that need you (a kind
// paused, a stalled loop, a machine stop, an approval posted as you), and
// each daemon's heartbeat, into one directory a watcher of the server reads
// and posts from. magnum never holds the watcher's webhook and never posts:
// it only writes these files. A record carries no free text (no pane line,
// PR title, error string or repository name): enums, a tool's name,
// numbers in fixed ranges and times. One file beside the records does hold
// text, needs-<daemon>.json (needs.go, PutNeeds): what waits on you, with
// titles and questions, so that a page can say which task asks what. Its
// text comes from tickets, PRs and agents, so it is untrusted, plain and
// unescaped: each reader escapes it for where it shows it, and a watcher
// that does not read it loses nothing of the records. prs-<daemon>.json
// (prs.go, WriteAbout) says in the same way which PR a record names and
// why it was written. The package's one
// read (Unresumed) is a daemon's own pauses that no resume followed, for
// the factory, whose pauses a restart drops. It imports the standard library and fsx alone.
package alertspool

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
)

// Version is the contract's version, every record's and heartbeat's "v". A
// new field is additive within it; a breaking change bumps it.
const Version = 1

// MaxRecordBytes is the most a record file holds; the watcher's probe reads
// no more.
const MaxRecordBytes = 1024

// The spool's pruning: at each write, records older than KeepFor (by the
// time in their names) go, and of the rest only the newest KeepMax of both
// daemons stay.
const (
	KeepFor = 7 * 24 * time.Hour
	KeepMax = 1000
)

// Daemon is a record's writer.
type Daemon string

// The daemons.
const (
	Review  Daemon = "review"
	Factory Daemon = "factory"
)

// Kind is what a record says.
type Kind string

// The kinds of contract v1.
const (
	KindPaused      Kind = "kind_paused"       // an agent kind paused (tool, reason, until)
	KindResumed     Kind = "kind_resumed"      // its pause or hold ended (tool, reason)
	CodexBudget     Kind = "codex_budget"      // Codex's budget crossed a cap (reason soft or hard, pct, cap, until)
	KindHeld        Kind = "kind_held"         // new sessions of a kind wait for you (tool, reason, until)
	DaemonStalled   Kind = "daemon_stalled"    // the daemon's loop stopped ticking
	DaemonRecovered Kind = "daemon_recovered"  // and ticks again
	PanesDown       Kind = "panes_down"        // the pane server stopped answering
	PanesUp         Kind = "panes_up"          // and answers again
	InfraPaused     Kind = "infra_paused"      // work pauses for the machine's infrastructure (until)
	ServiceDown     Kind = "service_down"      // a service the work needs is down (tool: the service)
	IdentityFailed  Kind = "identity_failed"   // a GitHub identity's check or token failed
	GitHubLow       Kind = "github_low"        // an identity's GitHub budget is below its floor (pct, until)
	MemoryCritical  Kind = "memory_critical"   // the machine's memory reads critical
	DiskLow         Kind = "disk_low"          // a volume's free space is below its floor
	FactoryNeedsYou Kind = "factory_needs_you" // the number of the factory's waits on you changed (count)
	SelfApproved    Kind = "self_approved"     // magnum approved a PR as your own account (pr)
	RoundOverdue    Kind = "round_overdue"     // a PR's review round is due and has not started past its bound (pr, count: whole hours since it was due)
	ReviewNeedsYou  Kind = "review_needs_you"  // the number of the review daemon's waits on you changed (count)
	PhoneFailed     Kind = "phone_failed"      // the phone channel takes no message (reason refused, timed_out or program_missing)
	PhoneRecovered  Kind = "phone_recovered"   // and takes one again
)

// Kinds are the kinds of contract v1, in its order.
func Kinds() []Kind {
	return []Kind{KindPaused, KindResumed, CodexBudget, KindHeld, DaemonStalled, DaemonRecovered, PanesDown, PanesUp,
		InfraPaused, ServiceDown, IdentityFailed, GitHubLow, MemoryCritical, DiskLow, FactoryNeedsYou, SelfApproved, RoundOverdue,
		ReviewNeedsYou, PhoneFailed, PhoneRecovered}
}

// Reason is why a kind paused or a cap was crossed.
type Reason string

// The reasons of contract v1.
const (
	ReasonLoginRequired Reason = "login_required"
	ReasonUsageLimit    Reason = "usage_limit"
	ReasonOverloaded    Reason = "overloaded"
	ReasonBudgetCap     Reason = "budget_cap"
	ReasonHooksReview   Reason = "hooks_review"
	ReasonSoft          Reason = "soft"
	ReasonHard          Reason = "hard"
	// How the last message to a phone channel that fails ended
	// (PhoneFailed): its program or server said no (a pairing that was
	// revoked, say), it gave no answer in time, or its program is not there.
	ReasonRefused        Reason = "refused"
	ReasonTimedOut       Reason = "timed_out"
	ReasonProgramMissing Reason = "program_missing"
)

// Reasons are the reasons of contract v1, in its order.
func Reasons() []Reason {
	return []Reason{ReasonLoginRequired, ReasonUsageLimit, ReasonOverloaded, ReasonBudgetCap, ReasonHooksReview,
		ReasonSoft, ReasonHard, ReasonRefused, ReasonTimedOut, ReasonProgramMissing}
}

// ReasonOf is s as a reason of the contract, or "" (null) for a reason it
// does not name (a pause for a model's limit, say).
func ReasonOf(s string) Reason {
	if r := Reason(s); slices.Contains(Reasons(), r) {
		return r
	}
	return ""
}

// ToolOf is name as a record's tool, lowercased ("MySQL" is "mysql"), or
// "" (null) when it is no such name.
func ToolOf(name string) string {
	if s := strings.ToLower(name); toolRE.MatchString(s) {
		return s
	}
	return ""
}

// Record is one record. A zero field is null in the file: a nil number, an
// empty string, a zero time.
type Record struct {
	At     time.Time // when the state changed; zero = the write's time
	Kind   Kind
	Tool   string    // an agent kind's name, or the service of ServiceDown: [a-z0-9_-]{1,32}
	Reason Reason    // one of Reasons
	Until  time.Time // when the state ends by itself, within 400 days of At
	Pct    *float64  // a percentage used, 0..100
	Cap    *float64  // the cap crossed, 0..100
	Count  *int      // 0..10000
	PR     *int      // a PR's number, 1..9999999
}

// timeWindow is how far from a record's time its until may be: the
// watcher drops a time further than 400 days from its own clock.
const timeWindow = 400 * 24 * time.Hour

var toolRE = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// errRecord wraps every refusal of a record.
var errRecord = errors.New("alert record breaks contract v1")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errRecord, fmt.Sprintf(format, args...))
}

// validTime reports whether t prints as the contract's RFC 3339: a year
// from 2000 to 9999.
func validTime(t time.Time) bool {
	y := t.UTC().Year()
	return y >= 2000 && y <= 9999
}

func checkNumber(name string, v *float64) error {
	if v != nil && (math.IsNaN(*v) || math.IsInf(*v, 0) || *v < 0 || *v > 100) {
		return refuse("%s out of 0..100", name)
	}
	return nil
}

func checkInt(name string, v *int, lo, hi int) error {
	if v != nil && (*v < lo || *v > hi) {
		return refuse("%s out of %d..%d", name, lo, hi)
	}
	return nil
}

// check refuses a record the contract does not allow.
func (r Record) check() error {
	switch {
	case !slices.Contains(Kinds(), r.Kind):
		return refuse("unknown kind %q", r.Kind)
	case r.Tool != "" && !toolRE.MatchString(r.Tool):
		return refuse("tool is not [a-z0-9_-]{1,32}")
	case r.Reason != "" && !slices.Contains(Reasons(), r.Reason):
		return refuse("unknown reason %q", r.Reason)
	case !validTime(r.At):
		return refuse("time out of range")
	case !r.Until.IsZero() && (!validTime(r.Until) || r.Until.Sub(r.At).Abs() > timeWindow):
		return refuse("until out of range")
	}
	return errors.Join(checkNumber("pct", r.Pct), checkNumber("cap", r.Cap),
		checkInt("count", r.Count, 0, 10000), checkInt("pr", r.PR, 1, 9999999))
}

// wire is a record as its file holds it: every field present, null when
// unset.
type wire struct {
	V      int      `json:"v"`
	At     string   `json:"at"`
	Daemon Daemon   `json:"daemon"`
	Kind   Kind     `json:"kind"`
	Tool   *string  `json:"tool"`
	Reason *Reason  `json:"reason"`
	Until  *string  `json:"until"`
	Pct    *float64 `json:"pct"`
	Cap    *float64 `json:"cap"`
	Count  *int     `json:"count"`
	PR     *int     `json:"pr"`
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func orNull[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}
	return &v
}

// encode is the record's file: one line of compact JSON.
func (r Record) encode(d Daemon) ([]byte, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	if d != Review && d != Factory {
		return nil, refuse("unknown daemon %q", d)
	}
	w := wire{V: Version, At: stamp(r.At), Daemon: d, Kind: r.Kind, Tool: orNull(r.Tool), Reason: orNull(r.Reason),
		Pct: r.Pct, Cap: r.Cap, Count: r.Count, PR: r.PR}
	if !r.Until.IsZero() {
		w.Until = new(stamp(r.Until))
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, refuse("%v", err)
	}
	return append(b, '\n'), nil
}

// heartbeat is a daemon's heartbeat file.
func heartbeat(d Daemon, at time.Time, tick uint64) []byte {
	b, _ := json.Marshal(struct {
		V      int    `json:"v"`
		At     string `json:"at"`
		Daemon Daemon `json:"daemon"`
		Tick   uint64 `json:"tick"`
	}{Version, stamp(at), d, tick})
	return append(b, '\n')
}

// Spool writes one daemon's records and heartbeat into Dir. A nil Spool is
// off: it writes nothing and creates no directory. It is safe for
// concurrent use.
type Spool struct {
	Dir    string
	Daemon Daemon
	// ReplaceNeeds writes the file of PutNeeds in the place of its rename
	// in Dir, for a test of a disk that fails or hangs; nil in a daemon.
	ReplaceNeeds func(data []byte) error

	needs needsFile // PutNeeds, under a lock of its own (needs.go)

	mu        sync.Mutex
	last      int64   // the newest record's name time, so two records never share a name
	pruning   Failing // the prunes' warnings, which every writer of the spool shares (WriteLogged)
	prFailing Failing // the warnings of the file of the PRs the records name (WriteAbout)
}

// New is the spool of daemon in dir, nil (off) when dir is empty.
func New(dir string, daemon Daemon) *Spool {
	if dir == "" {
		return nil
	}
	return &Spool{Dir: dir, Daemon: daemon}
}

// On reports whether s writes.
func (s *Spool) On() bool { return s != nil && s.Dir != "" }

// Write checks r against the contract and writes it as
// <unixnano>-<daemon>-<kind>.json, mode 0644, by a rename inside the
// directory (a symlink at the name is replaced, never followed), creating
// the directory 0755 when it is missing; then it prunes (KeepFor,
// KeepMax). A record the contract refuses writes nothing. A prune that
// fails after the record is in place is ErrNotPruned.
func (s *Spool) Write(r Record) error { return s.write(r, nil) }

// write is Write; about, when set, runs right before the record is written,
// with the number its name starts with (WriteAbout).
func (s *Spool) write(r Record, about func(n int64, r Record)) error {
	if !s.On() {
		return nil
	}
	if r.At.IsZero() {
		r.At = time.Now()
	}
	data, err := r.encode(s.Daemon)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := max(r.At.UnixNano(), s.last+1)
	s.last = n
	if about != nil {
		about(n, r)
	}
	return s.put(r.At, strconv.FormatInt(n, 10)+"-"+string(s.Daemon)+"-"+string(r.Kind)+".json", data)
}

// Beat replaces heartbeat-<daemon>.json with the tick that just ended: its
// number and at, when it ended.
func (s *Spool) Beat(at time.Time, tick uint64) error {
	if !s.On() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.open()
	if err != nil {
		return err
	}
	defer root.Close()
	// A heartbeat a crash loses only reads as an old one: no disk flush.
	return fsx.ReplaceFileIn(root, "heartbeat-"+string(s.Daemon)+".json", heartbeat(s.Daemon, at, tick), 0o644)
}

// open is the spool's directory as a root, created 0755 when missing.
func (s *Spool) open() (*os.Root, error) {
	if _, err := os.Stat(s.Dir); errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(s.Dir, 0o755); err != nil { //nolint:gosec // G301: the watcher's probe, another user, lists it
			return nil, err
		}
		if err := os.Chmod(s.Dir, 0o755); err != nil { //nolint:gosec // G302: the same, whatever the umask
			return nil, err
		}
	}
	return os.OpenRoot(s.Dir)
}

// put writes data as name and prunes the records the write's time at puts
// past KeepFor and KeepMax. It is called with s.mu held.
func (s *Spool) put(at time.Time, name string, data []byte) error {
	if len(data) > MaxRecordBytes {
		return refuse("%d bytes, over %d", len(data), MaxRecordBytes)
	}
	root, err := s.open()
	if err != nil {
		return err
	}
	defer root.Close()
	if err := fsx.WriteFileAtomicIn(root, name, data, 0o644); err != nil {
		return err
	}
	if err := prune(root, at); err != nil {
		return fmt.Errorf("%w: %w", ErrNotPruned, err)
	}
	return nil
}

var nameRE = regexp.MustCompile(`^([0-9]{1,20})-(review|factory)-([a-z_]{1,32})\.json$`)

// parseName is the time in a record's file name, false for any other file.
func parseName(name string) (int64, bool) {
	m := nameRE.FindStringSubmatch(name)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	return n, err == nil
}

// prune removes the records of both daemons older than KeepFor at at and
// those past the newest KeepMax, but never the newest count of what waits
// on you of each daemon: it says what waits now, however old it is. A file
// the other daemon removed first is no error.
func prune(root *os.Root, at time.Time) error {
	d, err := root.Open(".")
	if err != nil {
		return err
	}
	names, err := d.Readdirnames(-1)
	_ = d.Close()
	if err != nil {
		return err
	}
	type rec struct {
		name string
		n    int64
	}
	var recs []rec
	for _, name := range names {
		if n, ok := parseName(name); ok {
			recs = append(recs, rec{name, n})
		}
	}
	slices.SortFunc(recs, func(a, b rec) int { return cmp.Compare(b.n, a.n) }) // newest first
	oldest := at.Add(-KeepFor).UnixNano()
	var errs []error
	counts := []string{"-" + string(Factory) + "-" + string(FactoryNeedsYou) + ".json", "-" + string(Review) + "-" + string(ReviewNeedsYou) + ".json"}
	for i, r := range recs {
		count := slices.IndexFunc(counts, func(end string) bool { return strings.HasSuffix(r.name, end) })
		if count >= 0 { // the first is the newest
			counts = slices.Delete(counts, count, count+1)
		}
		if count >= 0 || i < KeepMax && r.n >= oldest {
			continue
		}
		if err := root.Remove(r.name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// The bounds of Unresumed's read: the most file names it lists, and the
// most of its daemon's pause and resume records it reads, the newest.
const (
	listMax = 4 * KeepMax
	scanMax = 200
)

// Unresumed is the newest kind_paused record of each tool that s's daemon
// wrote with no later kind_resumed of the same tool: a pause that a
// restart dropped from the daemon's memory, which the watcher still pages
// for. It reads through an os.Root and never makes the directory: the
// names of at most listMax files, then the newest scanMax of the daemon's
// kind_paused and kind_resumed files, each a regular file of at most
// MaxRecordBytes (fsx.ReadRegularIn: a FIFO is never waited on). A file
// the contract refuses is skipped. An unset spool, or no directory, has
// none.
func (s *Spool) Unresumed() ([]Record, error) {
	if !s.On() {
		return nil, nil
	}
	root, err := os.OpenRoot(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	names, err := pauseFiles(root, s.Daemon)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var open []Record
	for _, name := range names[:min(len(names), scanMax)] {
		data, err := fsx.ReadRegularIn(root, name, MaxRecordBytes)
		if err != nil {
			continue
		}
		r, d, err := parse(data)
		if err != nil || d != s.Daemon || (r.Kind != KindPaused && r.Kind != KindResumed) || r.Tool == "" || seen[r.Tool] {
			continue
		}
		seen[r.Tool] = true
		if r.Kind == KindPaused {
			open = append(open, r)
		}
	}
	return open, nil
}

// pauseFiles are the names of daemon's kind_paused and kind_resumed files
// in root, newest first, among the first listMax names the directory
// lists.
func pauseFiles(root *os.Root, daemon Daemon) ([]string, error) {
	d, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	names, err := d.Readdirnames(listMax)
	_ = d.Close()
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	type file struct {
		name string
		n    int64
	}
	var files []file
	for _, name := range names {
		m := nameRE.FindStringSubmatch(name)
		if m == nil || Daemon(m[2]) != daemon || (Kind(m[3]) != KindPaused && Kind(m[3]) != KindResumed) {
			continue
		}
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			files = append(files, file{name, n})
		}
	}
	slices.SortFunc(files, func(a, b file) int { return cmp.Compare(b.n, a.n) }) // newest first
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.name
	}
	return out, nil
}
