package alertspool

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var at = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func testSpool(t *testing.T) (*Spool, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "alerts")
	return New(dir, Review), dir
}

// records lists the record files of dir, oldest first.
func records(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if _, ok := parseName(e.Name()); ok {
			out = append(out, e.Name())
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		na, _ := parseName(a)
		nb, _ := parseName(b)
		return cmp.Compare(na, nb)
	})
	return out
}

// Every kind and every reason of contract v1 is accepted, and each record
// lands as <unixnano>-<daemon>-<kind>.json.
func TestEveryKindAndReasonOfTheContractIsAccepted(t *testing.T) {
	s, dir := testSpool(t)
	for i, k := range Kinds() {
		if err := s.Write(Record{At: at.Add(time.Duration(i) * time.Second), Kind: k}); err != nil {
			t.Errorf("kind %s refused: %v", k, err)
		}
	}
	for i, r := range Reasons() {
		if err := s.Write(Record{At: at.Add(time.Hour + time.Duration(i)*time.Second), Kind: KindPaused, Tool: "codex", Reason: r}); err != nil {
			t.Errorf("reason %s refused: %v", r, err)
		}
	}
	got := records(t, dir)
	if want := len(Kinds()) + len(Reasons()); len(got) != want {
		t.Fatalf("%d records written, want %d: %v", len(got), want, got)
	}
	if want := fmt.Sprintf("%d-review-%s.json", at.UnixNano(), Kinds()[0]); got[0] != want {
		t.Errorf("first record named %s, want %s", got[0], want)
	}
	if len(Kinds()) != 20 || len(Reasons()) != 10 {
		t.Errorf("contract v1 has 18 kinds and 7 reasons, the package %d and %d", len(Kinds()), len(Reasons()))
	}
}

// A record that breaks the contract is refused and nothing is written: no
// record, not even the spool's directory.
func TestARecordThatBreaksTheContractWritesNothing(t *testing.T) {
	for name, r := range map[string]Record{
		"unknown kind":     {At: at, Kind: "kind_exploded"},
		"no kind":          {At: at},
		"unknown reason":   {At: at, Kind: KindPaused, Tool: "codex", Reason: "model_limit"},
		"over-long tool":   {At: at, Kind: KindPaused, Tool: strings.Repeat("a", 33)},
		"tool with spaces": {At: at, Kind: KindPaused, Tool: "codex limit"},
		"upper-case tool":  {At: at, Kind: KindPaused, Tool: "Codex"},
		"NaN pct":          {At: at, Kind: CodexBudget, Pct: new(math.NaN())},
		"pct over 100":     {At: at, Kind: CodexBudget, Pct: new(100.5)},
		"negative pct":     {At: at, Kind: CodexBudget, Pct: new(-1.0)},
		"infinite cap":     {At: at, Kind: CodexBudget, Cap: new(math.Inf(1))},
		"count over 10000": {At: at, Kind: FactoryNeedsYou, Count: new(10001)},
		"negative count":   {At: at, Kind: FactoryNeedsYou, Count: new(-1)},
		"pr zero":          {At: at, Kind: SelfApproved, PR: new(0)},
		"pr too large":     {At: at, Kind: SelfApproved, PR: new(10_000_000)},
		"until years away": {At: at, Kind: KindPaused, Tool: "codex", Until: at.AddDate(2, 0, 0)},
		"until before 2000": {At: at, Kind: KindPaused, Tool: "codex",
			Until: time.Date(1999, 12, 31, 0, 0, 0, 0, time.UTC)},
		"at before 2000": {At: time.Date(1970, 1, 1, 0, 0, 1, 0, time.UTC), Kind: KindPaused},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := testSpool(t)
			if err := s.Write(r); err == nil {
				t.Fatal("written")
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("the spool's directory exists after a refused record (%v)", err)
			}
		})
	}
}

// A record over 1 KiB is refused with nothing written; the largest record
// the contract allows stays well under it.
func TestARecordOverOneKiBIsRefused(t *testing.T) {
	s, dir := testSpool(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.put(at, "1-review-kind_paused.json", bytes.Repeat([]byte("x"), MaxRecordBytes+1)); err == nil {
		t.Fatal("a record over 1 KiB was written")
	}
	if got := records(t, dir); len(got) != 0 {
		t.Errorf("records after a refused write: %v", got)
	}
	largest := Record{At: at, Kind: FactoryNeedsYou, Tool: strings.Repeat("a", 32), Reason: ReasonLoginRequired,
		Until: at.Add(time.Hour), Pct: new(99.999999999999), Cap: new(99.999999999999), Count: new(10000), PR: new(9999999)}
	data, err := largest.encode(Factory)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > MaxRecordBytes/2 {
		t.Errorf("the largest valid record takes %d bytes", len(data))
	}
}

// Records and the heartbeat are 0644 whatever the umask, so the probe of
// another user reads them, and the directory a write creates is 0755.
func TestFilesAre0644AndTheDirectory0755(t *testing.T) {
	s, dir := testSpool(t)
	if err := s.Write(Record{At: at, Kind: PanesDown}); err != nil {
		t.Fatal(err)
	}
	if err := s.Beat(at, 7); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("directory: %v %v", fi.Mode(), err)
	}
	for _, name := range append(records(t, dir), "heartbeat-review.json") {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o644 {
			t.Errorf("%s: %v %v", name, fi.Mode(), err)
		}
	}
}

// A symlink planted at the heartbeat's name or a record's name is replaced,
// never followed: the file it points at keeps its bytes.
func TestASymlinkPlantedAtTheTargetIsNotFollowed(t *testing.T) {
	s, dir := testSpool(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf("%d-review-panes_down.json", at.UnixNano())
	for _, name := range []string{"heartbeat-review.json", record} {
		if err := os.Symlink(victim, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Beat(at, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(Record{At: at, Kind: PanesDown}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Errorf("the symlink's target was written: %q", b)
	}
	for _, name := range []string{"heartbeat-review.json", record} {
		if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s is not a regular file: %v %v", name, fi.Mode(), err)
		}
	}
}

// A write prunes the records older than 7 days and keeps the newest 1000
// of both daemons; the heartbeats and other files stay.
func TestPruningKeepsTheNewest1000AndNoneOlderThan7Days(t *testing.T) {
	s, dir := testSpool(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := at.AddDate(0, 0, 30)
	touch := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old := fmt.Sprintf("%d-factory-kind_paused.json", now.Add(-7*24*time.Hour-time.Second).UnixNano())
	touch(old)
	touch("heartbeat-factory.json")
	touch("notes.txt")
	for i := range 1005 {
		daemon := []Daemon{Review, Factory}[i%2]
		touch(fmt.Sprintf("%d-%s-kind_held.json", now.Add(-time.Hour+time.Duration(i)*time.Millisecond).UnixNano(), daemon))
	}
	if err := s.Write(Record{At: now, Kind: PanesUp}); err != nil {
		t.Fatal(err)
	}
	got := records(t, dir)
	if len(got) != 1000 {
		t.Fatalf("%d records kept, want 1000", len(got))
	}
	if slices.Contains(got, old) {
		t.Error("a record older than 7 days was kept")
	}
	if want := fmt.Sprintf("%d-review-panes_up.json", now.UnixNano()); got[len(got)-1] != want {
		t.Errorf("newest record %s, want %s", got[len(got)-1], want)
	}
	if first := fmt.Sprintf("%d-", now.Add(-time.Hour+6*time.Millisecond).UnixNano()); !strings.HasPrefix(got[0], first) {
		t.Errorf("oldest record kept %s, want the 7th of the 1005", got[0])
	}
	for _, name := range []string{"heartbeat-factory.json", "notes.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s pruned: %v", name, err)
		}
	}
}

// Two records of one kind within one nanosecond keep both: the second name
// moves a nanosecond on.
func TestTwoRecordsAtOneInstantKeepBoth(t *testing.T) {
	s, dir := testSpool(t)
	for range 2 {
		if err := s.Write(Record{At: at, Kind: KindPaused, Tool: "codex"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := records(t, dir); len(got) != 2 {
		t.Errorf("records: %v", got)
	}
}

// The heartbeat is replaced at each beat with the tick's number.
func TestBeatReplacesTheHeartbeat(t *testing.T) {
	s, dir := testSpool(t)
	for tick := range uint64(3) {
		if err := s.Beat(at.Add(time.Duration(tick)*time.Minute), tick+1); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "heartbeat-review.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"v":1,"at":"2026-01-02T03:06:05Z","daemon":"review","tick":3}` + "\n"; string(b) != want {
		t.Errorf("heartbeat %s, want %s", b, want)
	}
	if err := CheckHeartbeat(b); err != nil {
		t.Error(err)
	}
}

// An unset spool (no spool_dir) writes nothing and creates no directory.
func TestAnUnsetSpoolWritesNothing(t *testing.T) {
	if s := New("", Review); s != nil {
		t.Fatalf("New with no directory: %+v", s)
	}
	var s *Spool
	if err := s.Write(Record{At: at, Kind: PanesDown}); err != nil {
		t.Error(err)
	}
	if err := s.Beat(at, 1); err != nil {
		t.Error(err)
	}
	if s.On() {
		t.Error("a nil spool is on")
	}
}

// Check refuses what the watcher drops: a missing or unknown field, a
// string where a number goes, another version, a bool for a number.
func TestCheckRefusesWhatTheWatcherDrops(t *testing.T) {
	good := `{"v":1,"at":"2026-01-02T03:04:05Z","daemon":"review","kind":"kind_paused","tool":"codex","reason":null,` +
		`"until":null,"pct":null,"cap":null,"count":null,"pr":null}`
	if err := Check([]byte(good)); err != nil {
		t.Fatalf("good record refused: %v", err)
	}
	for name, bad := range map[string]string{
		"version 2":      strings.Replace(good, `"v":1`, `"v":2`, 1),
		"daemon":         strings.Replace(good, `"review"`, `"builder"`, 1),
		"local at":       strings.Replace(good, `"2026-01-02T03:04:05Z"`, `"2026-01-02 03:04:05"`, 1),
		"string pct":     strings.Replace(good, `"pct":null`, `"pct":"95"`, 1),
		"bool count":     strings.Replace(good, `"count":null`, `"count":true`, 1),
		"float pr":       strings.Replace(good, `"pr":null`, `"pr":12.5`, 1),
		"extra field":    strings.Replace(good, `"pr":null`, `"pr":null,"title":"x"`, 1),
		"missing field":  strings.Replace(good, `,"pr":null`, ``, 1),
		"bad until":      strings.Replace(good, `"until":null`, `"until":"tomorrow"`, 1),
		"not an object":  `[1]`,
		"trailing bytes": good + `{}`,
	} {
		if err := Check([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The newest count of each daemon says what waits now: neither its age nor
// the records after it remove it.
func TestPruningKeepsEachDaemonsNewestCount(t *testing.T) {
	s, dir := testSpool(t)
	now := at.AddDate(0, 0, 30)
	for i, k := range []Kind{ReviewNeedsYou, ReviewNeedsYou, FactoryNeedsYou, FactoryNeedsYou} {
		s.Daemon = Review
		if k == FactoryNeedsYou {
			s.Daemon = Factory
		}
		if err := s.Write(Record{At: at.Add(time.Duration(i) * time.Second), Kind: k, Count: new(i)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 1005 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d-review-kind_held.json", now.Add(-time.Hour).UnixNano()+int64(i))), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Write(Record{At: now, Kind: PanesUp}); err != nil {
		t.Fatal(err)
	}
	var counts []string
	for _, name := range records(t, dir) {
		if strings.HasSuffix(name, "_needs_you.json") {
			counts = append(counts, name)
		}
	}
	want := []string{fmt.Sprintf("%d-review-review_needs_you.json", at.Add(time.Second).UnixNano()),
		fmt.Sprintf("%d-factory-factory_needs_you.json", at.Add(3*time.Second).UnixNano())}
	if !slices.Equal(counts, want) {
		t.Fatalf("%q, want %q", counts, want)
	}
}

// Every golden fixture of testdata/v1 passes the validator, and the
// writer's output for its record equals it byte for byte: the infra's
// watcher tests copy these files as the contract test.
func TestTheGoldenFixturesAreTheWritersOutput(t *testing.T) {
	ents, err := os.ReadDir("testdata/v1")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, e := range ents {
		name := e.Name()
		want, err := os.ReadFile(filepath.Join("testdata/v1", name))
		if err != nil {
			t.Fatal(err)
		}
		seen[name] = true
		if strings.HasPrefix(name, "heartbeat-") {
			if err := CheckHeartbeat(want); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if strings.HasPrefix(name, "needs-") || strings.HasPrefix(name, "prs-") { // needs_test.go, prs_test.go
			continue
		}
		if err := Check(want); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		r, ok := goldens[name]
		if !ok {
			t.Errorf("%s: no record in goldens", name)
			continue
		}
		var w struct {
			Daemon Daemon `json:"daemon"`
		}
		_ = json.Unmarshal(want, &w)
		got, err := r.encode(w.Daemon)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: writer\n%s\nfixture\n%s", name, got, want)
		}
	}
	for _, k := range Kinds() {
		if !seen[string(k)+".json"] {
			t.Errorf("no fixture for kind %s", k)
		}
	}
	for name := range goldens {
		if !seen[name] {
			t.Errorf("golden %s has no fixture", name)
		}
	}
	for _, d := range []Daemon{Review, Factory} {
		name := "heartbeat-" + string(d) + ".json"
		want, err := os.ReadFile(filepath.Join("testdata/v1", name))
		if err != nil {
			t.Errorf("no fixture %s", name)
			continue
		}
		if got := heartbeat(d, at, 42); !bytes.Equal(got, want) {
			t.Errorf("%s: writer %s, fixture %s", name, got, want)
		}
	}
}

// goldens are the records of the fixtures, placeholders only.
var goldens = map[string]Record{
	"kind_paused.json": {At: at, Kind: KindPaused, Tool: "claude", Reason: ReasonUsageLimit,
		Until: time.Date(2026, 1, 2, 8, 0, 0, 0, time.UTC)},
	"kind_resumed.json":      {At: at, Kind: KindResumed, Tool: "claude", Reason: ReasonUsageLimit},
	"codex_budget.json":      {At: at, Kind: CodexBudget, Tool: "codex", Reason: ReasonSoft, Until: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), Pct: new(81.5), Cap: new(80.0)},
	"kind_held.json":         {At: at, Kind: KindHeld, Tool: "codex", Reason: ReasonHooksReview, Until: at.Add(10 * time.Minute)},
	"daemon_stalled.json":    {At: at, Kind: DaemonStalled},
	"daemon_recovered.json":  {At: at, Kind: DaemonRecovered},
	"panes_down.json":        {At: at, Kind: PanesDown},
	"panes_up.json":          {At: at, Kind: PanesUp},
	"infra_paused.json":      {At: at, Kind: InfraPaused, Until: at.Add(5 * time.Minute)},
	"service_down.json":      {At: at, Kind: ServiceDown, Tool: "mysql"},
	"identity_failed.json":   {At: at, Kind: IdentityFailed},
	"github_low.json":        {At: at, Kind: GitHubLow, Until: at.Add(40 * time.Minute), Pct: new(3.0)},
	"memory_critical.json":   {At: at, Kind: MemoryCritical},
	"disk_low.json":          {At: at, Kind: DiskLow},
	"factory_needs_you.json": {At: at, Kind: FactoryNeedsYou, Count: new(2)},
	"self_approved.json":     {At: at, Kind: SelfApproved, PR: new(123)},
	"round_overdue.json":     {At: at, Kind: RoundOverdue, PR: new(123), Count: new(2)},
	"review_needs_you.json":  {At: at, Kind: ReviewNeedsYou, Count: new(2)},
	"phone_failed.json":      {At: at, Kind: PhoneFailed, Reason: ReasonRefused},
	"phone_recovered.json":   {At: at, Kind: PhoneRecovered},
	"kind_paused-budget_cap.json": {At: at, Kind: KindPaused, Tool: "codex", Reason: ReasonBudgetCap,
		Until: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), Pct: new(96.0), Cap: new(95.0)},
}

// ToolOf lowercases a name that fits the tool's pattern and drops one that
// does not.
func TestToolOfKeepsOnlyANameThatFitsThePattern(t *testing.T) {
	for in, want := range map[string]string{"MySQL": "mysql", "codex": "codex", "Redis 8": "", "": "", strings.Repeat("a", 33): ""} {
		if got := ToolOf(in); got != want {
			t.Errorf("ToolOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// Unresumed is the newest kind_paused of each tool that the spool's daemon
// wrote with no later kind_resumed of the same tool: the pauses a restart
// dropped. The other daemon's records, a file the contract refuses, a
// file over 1 KiB and a FIFO are none of them, and a FIFO never blocks the
// read.
func TestUnresumedIsEachToolsNewestPauseWithNoLaterResume(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "alerts")
	factory, review := New(dir, Factory), New(dir, Review)
	for i, r := range []struct {
		s *Spool
		r Record
	}{
		{factory, Record{Kind: KindPaused, Tool: "claude", Reason: ReasonUsageLimit}},
		{factory, Record{Kind: KindPaused, Tool: "codex", Reason: ReasonLoginRequired}},
		{factory, Record{Kind: KindResumed, Tool: "codex", Reason: ReasonLoginRequired}},
		{factory, Record{Kind: KindResumed, Tool: "claude", Reason: ReasonUsageLimit}},
		{factory, Record{Kind: KindPaused, Tool: "claude", Reason: ReasonOverloaded}},
		{factory, Record{Kind: PanesDown}},
		{review, Record{Kind: KindPaused, Tool: "gemini", Reason: ReasonUsageLimit}},
	} {
		r.r.At = at.Add(time.Duration(i) * time.Minute)
		if err := r.s.Write(r.r); err != nil {
			t.Fatal(err)
		}
	}
	later := at.Add(time.Hour).UnixNano()
	for name, data := range map[string]string{
		fmt.Sprintf("%d-factory-kind_paused.json", later):   "not json\n",
		fmt.Sprintf("%d-factory-kind_paused.json", later+1): `{"v":1}` + strings.Repeat(" ", MaxRecordBytes) + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, fmt.Sprintf("%d-factory-kind_resumed.json", later+2)), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := factory.Unresumed()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Tool != "claude" || got[0].Reason != ReasonOverloaded || got[0].Kind != KindPaused {
		t.Fatalf("unresumed %+v, want claude's overload pause alone", got)
	}
	if got, _ := review.Unresumed(); len(got) != 1 || got[0].Tool != "gemini" {
		t.Fatalf("the review daemon's unresumed %+v, want gemini", got)
	}
}

// Unresumed reads at most the newest scanMax of its daemon's pause and
// resume records, and an unset spool or an absent directory has none and
// makes no directory.
func TestUnresumedReadsABoundedNumberAndMakesNoDirectory(t *testing.T) {
	s, dir := testSpool(t)
	if got, err := s.Unresumed(); err != nil || got != nil {
		t.Fatalf("no directory: %+v %v", got, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("Unresumed made the directory: %v", err)
	}
	var unset *Spool
	if got, err := unset.Unresumed(); err != nil || got != nil {
		t.Fatalf("unset spool: %+v %v", got, err)
	}
	if err := s.Write(Record{At: at, Kind: KindPaused, Tool: "claude", Reason: ReasonUsageLimit}); err != nil {
		t.Fatal(err)
	}
	for i := range scanMax {
		if err := s.Write(Record{At: at.Add(time.Duration(i+1) * time.Second), Kind: KindResumed, Tool: "codex"}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Unresumed(); err != nil || len(got) != 0 {
		t.Fatalf("a pause past the newest %d records was read: %+v %v", scanMax, got, err)
	}
}
