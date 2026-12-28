package alertspool

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/needyou"
)

// goldenNeeds are the needs of the fixtures testdata/v1/needs-*.json.
var goldenNeeds = map[Daemon]Needs{
	Factory: {At: at.Add(time.Second), Count: 2, Items: []Need{
		{KeyID: "13", Kind: NeedTask, Wait: "questions", Key: "EX-12", Title: "Credit expiry reminder email", Task: 13, Repo: "example/shop",
			Since: at, Question: "Does a friend get the reminder too, when the credit is < $5 & has no owner?", QuestionID: 41, QuestionRevision: 2,
			Questions: 4, Options: []string{"Advocates only", "Advocates and friends"}, Recommended: new(0),
			URL: "https://jira.example.com/browse/EX-12", Command: OpenCommand(ScreenFactory, "13")},
		{KeyID: "example/shop#7", Kind: NeedPR, Wait: "your call", Key: "example/shop#7", Title: "Fix the totals", Repo: "example/shop", PR: 7,
			Since: at.Add(-time.Hour), Question: "magnum's P2 at app/totals.rb:12: keep the old rounding?", QuestionID: 4322458360,
			QuestionRevision: 4256250628, Questions: 1, Options: []string{"(a) keep it", "(b) round per line"},
			URL: "https://github.com/example/shop/pull/7", Command: OpenCommand(ScreenFactory, "example/shop#7")},
	}},
	Review: {At: at.Add(time.Second), Count: 2, Items: []Need{
		{KeyID: "pause:claude", Kind: NeedPause, Key: "claude", Title: "its login expired: log in to it", Since: at, Command: "magnum needs"},
		{KeyID: "example/shop#9", Kind: NeedPR, Wait: "approve", Key: "example/shop#9", Title: "Add a switch to the settings", Author: "alice", Repo: "example/shop",
			PR: 9, Since: at, URL: "https://github.com/example/shop/pull/9", Command: OpenCommand(ScreenBoard, "example/shop#9")},
	}},
}

func put(s *Spool, log *slog.Logger, n Needs, record time.Time) {
	s.PutNeeds(log, record, func() Needs { return n })
}

func readNeeds(t *testing.T, dir string, d Daemon) (data []byte, w needsWire) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, NeedsName(d)))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckNeeds(data); err != nil {
		t.Fatalf("%v:\n%s", err, data)
	}
	if err := json.Unmarshal(data, &w); err != nil {
		t.Fatal(err)
	}
	return data, w
}

// The writer's output for goldenNeeds equals the fixtures byte for byte: the
// watcher's tests copy these files.
func TestTheGoldenNeedsAreTheWritersOutput(t *testing.T) {
	for d, n := range goldenNeeds {
		s := New(filepath.Join(t.TempDir(), "alerts"), d)
		log, out := testLog()
		put(s, log, n, at)
		s.WaitNeeds()
		got, _ := readNeeds(t, s.Dir, d)
		want, err := os.ReadFile(filepath.Join("testdata/v1", NeedsName(d)))
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s: writer\n%sfixture (%v)\n%s", d, got, err, want)
		}
		if out.Len() > 0 {
			t.Errorf("%s: logged %s", d, out)
		}
	}
}

// Text of a ticket or an agent reaches the file on one line, without a
// character that hides or turns the text around it, cut on a word to its
// limit, and plain: the reader escapes it.
func TestTheTextOfANeedIsCleanedAndCappedAndNotEscaped(t *testing.T) {
	s, dir := testSpool(t)
	long := strings.Repeat("word ", 200)
	log, _ := testLog()
	put(s, log, Needs{At: at, Count: 1, Items: []Need{{KeyID: "13", Kind: NeedTask, Key: "EX-12",
		Title:    "a\x1b[31m \u202egnp\u2066.exe\u200b\u00ad\ufeff b\r\n\tc <!channel> & *d*",
		Question: long, Options: []string{long, "b\x00\u2028b"}, Recommended: new(1), Command: OpenCommand(ScreenFactory, "13")}}}, at)
	s.WaitNeeds()
	_, w := readNeeds(t, dir, Review)
	it := w.Items[0]
	if it.Title != "a[31m gnp.exe b c <!channel> & *d*" {
		t.Errorf("title %q", it.Title)
	}
	if n := utf8.RuneCountInString(it.Question); n > maxQuestion || !strings.HasSuffix(it.Question, "word…") {
		t.Errorf("question of %d characters: %q", n, it.Question)
	}
	if len(it.Options) != 2 || it.Options[1] != "b b" || utf8.RuneCountInString(it.Options[0]) > maxOption || *it.Recommended != 1 {
		t.Errorf("options %q", it.Options)
	}
}

// The file holds the first MaxNeeds items and at most MaxNeedsBytes: the
// last items go first, and count keeps the whole number.
func TestTheFileOfNeedsIsBounded(t *testing.T) {
	s, dir := testSpool(t)
	log, _ := testLog()
	const all = MaxNeeds + 5
	n := Needs{At: at, Count: all}
	for i := range all {
		n.Items = append(n.Items, Need{KeyID: strconv.Itoa(i), Kind: NeedTask, Key: "EX-" + strconv.Itoa(i), Title: "Fix the totals", Command: "magnum factory"})
	}
	put(s, log, n, at)
	s.WaitNeeds()
	if _, w := readNeeds(t, dir, Review); w.Count != all || len(w.Items) != MaxNeeds || w.Items[0].KeyID != "0" || w.Items[MaxNeeds-1].KeyID != strconv.Itoa(MaxNeeds-1) {
		t.Fatalf("count %d, %d items: want the first %d of %d", w.Count, len(w.Items), MaxNeeds, all)
	}
	wide := strings.Repeat("\U0001F600", 400) // four bytes each
	n.Items = nil
	for i := range all {
		n.Items = append(n.Items, Need{KeyID: strconv.Itoa(i), Kind: NeedTask, Key: wide, Title: wide, Question: wide,
			Options: []string{wide, wide, wide, wide, wide, wide, wide, wide}, Command: "magnum factory"})
	}
	put(s, log, n, at)
	s.WaitNeeds()
	data, w := readNeeds(t, dir, Review)
	if len(data) > MaxNeedsBytes || w.Count != all || len(w.Items) == 0 || len(w.Items) >= MaxNeeds || len(w.Items[0].Options) != MaxOptions {
		t.Fatalf("%d bytes, count %d, %d items", len(data), w.Count, len(w.Items))
	}
	for i, it := range w.Items {
		if it.KeyID != strconv.Itoa(i) {
			t.Fatalf("item %d is %s: only the last ones go", i, it.KeyID)
		}
	}
}

// A value the contract has no room for is left out, not written and not a
// reason to lose the item.
func TestAValueTheContractDoesNotTakeIsLeftOut(t *testing.T) {
	s, dir := testSpool(t)
	log, _ := testLog()
	put(s, log, Needs{At: at, Count: 1, Items: []Need{{KeyID: "13", Kind: NeedTask, Repo: "not a repo", PR: -1, URL: "javascript:alert(1)",
		Question: "Which?", Options: []string{"a", "\u200b"}, Recommended: new(0), Command: "magnum factory"}}}, at)
	s.WaitNeeds()
	_, w := readNeeds(t, dir, Review)
	if it := w.Items[0]; it.Key != "13" || it.Repo != "" || it.PR != 0 || it.URL != "" || it.Options != nil || it.Recommended != nil || it.Questions != 1 {
		t.Fatalf("item %+v", it)
	}
}

// OpenCommand names the wait only by a key a shell line carries safely.
func TestOpenCommandQuotesTheKey(t *testing.T) {
	for key, want := range map[string]string{
		"13":                        "magnum factory --goto 13",
		"example/shop#7":            "magnum factory --goto 'example/shop#7'",
		"example/shop#7 QA on bart": "magnum factory --goto 'example/shop#7 QA on bart'",
		"":                          "magnum factory",
		"--help":                    "magnum factory",
		"x'; rm -rf ~; '":           "magnum factory",
		"$(id)":                     "magnum factory",
		"a\nb":                      "magnum factory",
	} {
		if got := OpenCommand(ScreenFactory, key); got != want || !commandRE.MatchString(got) {
			t.Errorf("OpenCommand(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestCheckNeedsRefusesWhatAReaderDrops(t *testing.T) {
	good, err := os.ReadFile("testdata/v1/needs-factory.json")
	if err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string][2]string{
		"version 2":           {`"v":1`, `"v":2`},
		"at for written_at":   {`"written_at"`, `"at"`},
		"count in capitals":   {`"count"`, `"Count"`},
		"key in capitals":     {`"key_id"`, `"KEY_ID"`},
		"long key_id":         {`"key_id":"13"`, `"key_id":"` + strings.Repeat("1", 201) + `"`},
		"key_id not ASCII":    {`"key_id":"13"`, `"key_id":"13é"`},
		"daemon":              {`"factory"`, `"builder"`},
		"string count":        {`"count":2`, `"count":"2"`},
		"more items than say": {`"count":2`, `"count":1`},
		"kind":                {`"kind":"task"`, `"kind":"job"`},
		"extra field":         {`"task":13`, `"task":13,"action_id":"x"`},
		"null":                {`"task":13`, `"task":null`},
		"string task":         {`"task":13`, `"task":"13"`},
		"no key":              {`"key":"EX-12",`, ``},
		"hidden character":    {`Credit expiry`, "Credit \u202eexpiry"},
		"an escaped one":      {`Credit expiry`, `Credit\u0007 expiry`},
		"long title":          {`Credit expiry`, strings.Repeat("Credit expiry ", 20)},
		"recommended none":    {`"recommended":0`, `"recommended":2`},
		"since":               {`"since":"2026`, `"since":"x026`},
		"command":             {`magnum factory --goto 13`, `magnum factory --goto 13; id`},
		"author":              {`"task":13`, `"task":13,"author":"alice <b>"`},
		"url":                 {`https://jira.example.com/`, `http://jira.example.com/`},
		"not an object":       {string(good), `[]`},
		"trailing bytes":      {string(good), string(good) + `{}`},
		"too large":           {string(good), string(good) + strings.Repeat(" ", MaxNeedsBytes)},
	} {
		bad := strings.Replace(string(good), r[0], r[1], 1)
		if bad == string(good) {
			t.Fatalf("%s: changes nothing", name)
		}
		if err := CheckNeeds([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Off with the spool: no file and no goroutine.
func TestAnUnsetSpoolWritesNoNeeds(t *testing.T) {
	log, _ := testLog()
	for _, s := range []*Spool{nil, New("", Review)} {
		put(s, log, goldenNeeds[Review], at)
		s.WaitNeeds()
	}
}

// fakeDisk is a Spool.ReplaceNeeds that takes one write at a time: each
// waits for the test's word.
type fakeDisk struct {
	started chan string
	answer  chan error
}

func newFakeDisk() *fakeDisk {
	return &fakeDisk{started: make(chan string, 1), answer: make(chan error)}
}

func (f *fakeDisk) replace(data []byte) error {
	f.started <- string(data)
	return <-f.answer
}

// While a write hangs, PutNeeds returns at once each time, starts no second
// writer, and the records go on; once the disk answers, the newest state
// alone is written, not each one in between.
func TestAHungWriteOfNeedsHoldsNobodyAndTheNewestStateWins(t *testing.T) {
	s, dir := testSpool(t)
	disk := newFakeDisk()
	s.ReplaceNeeds = disk.replace
	log, _ := testLog()
	putCount := func(count int) { put(s, log, Needs{At: at, Count: count}, at) }
	putCount(1)
	if first := <-disk.started; !strings.Contains(first, `"count":1`) {
		t.Fatalf("first write %s", first)
	}
	for n := 2; n <= 50; n++ {
		putCount(n)
	}
	if err := s.Write(Record{At: at, Kind: ReviewNeedsYou, Count: new(50)}); err != nil || len(records(t, dir)) != 1 {
		t.Fatalf("a record beside a hung write: %v", err)
	}
	if err := s.Beat(at, 7); err != nil {
		t.Fatal(err)
	}
	disk.answer <- nil
	if second := <-disk.started; !strings.Contains(second, `"count":50`) {
		t.Fatalf("second write %s, want the newest state", second)
	}
	disk.answer <- nil
	s.WaitNeeds()
	if len(disk.started) > 0 {
		t.Fatal("a third write")
	}
}

// The same state is written once, however often the daemon hands it over
// with a newer time, and once more when a count record follows it: a reader
// takes a file older than the newest record for stale. A write that failed
// is tried again by the next call, and warned once.
func TestNeedsAreWrittenOnChangeAfterACountRecordAndAfterAFailure(t *testing.T) {
	s, _ := testSpool(t)
	var writes []string
	var fail error
	s.ReplaceNeeds = func(data []byte) error { writes = append(writes, string(data)); return fail }
	log, out := testLog()
	putAt := func(after time.Duration, count int, record time.Time) {
		put(s, log, Needs{At: at.Add(after), Count: count}, record)
		s.WaitNeeds()
	}
	want := func(why string, n int) {
		t.Helper()
		if len(writes) != n {
			t.Fatalf("%s: %d writes, want %d", why, len(writes), n)
		}
	}
	putAt(0, 1, at)
	putAt(time.Minute, 1, at)
	want("the same state again", 1)
	putAt(2*time.Minute, 1, at.Add(2*time.Minute))
	want("after a count record", 2)
	fail = errors.New("no space left")
	putAt(3*time.Minute, 2, at.Add(2*time.Minute))
	putAt(4*time.Minute, 2, at.Add(2*time.Minute))
	want("a failed write", 4)
	if n := strings.Count(out.String(), "not written"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, out)
	}
	fail = nil
	putAt(5*time.Minute, 2, at.Add(2*time.Minute))
	putAt(6*time.Minute, 2, at.Add(2*time.Minute))
	want("the disk works again", 5)
	if !strings.Contains(out.String(), "written again") {
		t.Fatalf("no word of the recovery:\n%s", out)
	}
}

// A link planted at the file's name is replaced, never followed.
func TestALinkAtTheFileOfNeedsIsNotFollowed(t *testing.T) {
	s, dir := testSpool(t)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(outside, []byte("keep"), 0o600),
		os.Symlink(outside, filepath.Join(dir, NeedsName(Review)))); err != nil {
		t.Fatal(err)
	}
	log, _ := testLog()
	put(s, log, goldenNeeds[Review], at)
	s.WaitNeeds()
	fi, err := os.Lstat(filepath.Join(dir, NeedsName(Review)))
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o644 {
		t.Fatalf("the file is %v (%v)", fi, err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatalf("the link's target holds %q", b)
	}
}

// The file takes every kind needyou gives an item, a pause too.
func TestTheFileTakesEveryKindOfWait(t *testing.T) {
	for _, kind := range needyou.Kinds() {
		s, dir := testSpool(t)
		log, _ := testLog()
		put(s, log, Needs{At: at, Count: 1, Items: []Need{{KeyID: "pause:claude", Kind: kind, Command: "magnum needs"}}}, at)
		s.WaitNeeds()
		if _, w := readNeeds(t, dir, Review); len(w.Items) != 1 || w.Items[0].Kind != kind {
			t.Errorf("kind %q: %+v", kind, w)
		}
	}
}

// An item the contract refuses is left out alone: the others stay, and the
// count still says it waits. A key is never cut or cleaned into another one.
func TestAnItemTheContractRefusesIsLeftOutAlone(t *testing.T) {
	for _, bad := range []Need{{KeyID: "13", Kind: "job"}, {KeyID: strings.Repeat("k", 201), Kind: NeedPR}, {KeyID: "factory:h\u00f6st", Kind: NeedFactory},
		{KeyID: "", Kind: NeedPR}, {KeyID: "13\n", Kind: NeedTask}, {KeyID: "13", Kind: NeedTask, Command: "id"}} {
		if bad.Command == "" {
			bad.Command = "magnum factory"
		}
		s, dir := testSpool(t)
		log, out := testLog()
		put(s, log, Needs{At: at, Count: 2, Items: []Need{bad, {KeyID: "14", Kind: NeedTask, Command: "magnum factory"}}}, at)
		s.WaitNeeds()
		if _, w := readNeeds(t, dir, Review); w.Count != 2 || len(w.Items) != 1 || w.Items[0].KeyID != "14" || out.Len() > 0 {
			t.Errorf("%+v: %+v, logged %s", bad, w, out)
		}
	}
}

// No text says where the machine keeps its files or whose account they are
// in; a path of a site stays.
func TestAPathOfTheMachineIsHidden(t *testing.T) {
	for in, want := range map[string]string{
		"/Users/alice/x.log is full":        "(a path) is full",
		"see `/home/alice/a b`, then":       "see `(a path) b`, then",
		"at file:///Volumes/Work/shop.":     "at (a path)",
		"path=/private/tmp/x":               "path=(a path)",
		"/Us\u200bers/alice/x":              "(a path)",
		"https://example.com/home/deals ok": "https://example.com/home/deals ok",
		"app/home/index.rb and /offers":     "app/home/index.rb and /offers",
	} {
		if got := cleanText(in, 100); got != want {
			t.Errorf("%q is %q, want %q", in, got, want)
		}
	}
}

// What a state of the file is read from may hang as its write may: neither
// the caller nor a second reader waits, and the newest state is built once
// the read ends. A build that panics is a failed write.
func TestAHungReadForNeedsHoldsNobody(t *testing.T) {
	s, dir := testSpool(t)
	log, out := testLog()
	release, started := make(chan struct{}), make(chan struct{}, 9)
	s.PutNeeds(log, at, func() Needs { started <- struct{}{}; <-release; return Needs{At: at, Count: 1} })
	<-started
	for n := 2; n < 20; n++ {
		s.PutNeeds(log, at, func() Needs { started <- struct{}{}; return Needs{At: at, Count: n} })
	}
	s.FlushNeeds(time.Millisecond) // a stop does not wait for it either
	close(release)
	s.FlushNeeds(time.Minute)
	if _, w := readNeeds(t, dir, Review); w.Count != 19 || len(started) != 1 {
		t.Fatalf("%+v after %d more builds, want the newest state alone", w, len(started))
	}
	s.PutNeeds(log, at, func() Needs { panic("a title") })
	s.WaitNeeds()
	if !strings.Contains(out.String(), "not written") || strings.Contains(out.String(), "a title") {
		t.Fatalf("logged %s", out)
	}
}
