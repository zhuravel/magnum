package alertspool

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func readPRsFile(t *testing.T, dir string, d Daemon) (data []byte, w prsWire) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, PRsName(d)))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPRs(data); err != nil {
		t.Fatalf("%v:\n%s", err, data)
	}
	if err := json.Unmarshal(data, &w); err != nil {
		t.Fatal(err)
	}
	return data, w
}

func about(t *testing.T, s *Spool, r Record, p PRText) {
	t.Helper()
	log, _ := testLog()
	if err := s.WriteAbout(log, r, p); err != nil {
		t.Fatal(err)
	}
}

// The writer's output for two records equals the fixture byte for byte (the
// watcher's tests copy it), newest first, each item under the number its
// record's file name starts with, and the file is 0644.
func TestTheGoldenPRsAreTheWritersOutput(t *testing.T) {
	s, dir := testSpool(t)
	about(t, s, Record{At: at, Kind: RoundOverdue, PR: new(7), Count: new(2)}, PRText{Repo: "example/shop", Title: "Fix the totals <b> & more",
		Author: "helper[bot]", URL: "https://github.com/example/shop/pull/7", Why: "Re-review due 2h ago and not started: an agent of the PR is working or blocked."})
	about(t, s, Record{At: at.Add(time.Second), Kind: SelfApproved, PR: new(83)}, PRText{Repo: "example/shop", Title: "Add a switch to the settings",
		Author: "alice", URL: "https://github.com/example/shop/pull/83", Why: "Magnum's review found nothing that must be fixed (the approval is of 1a2b3c4), and no check that counts failed or still ran."})
	got, w := readPRsFile(t, dir, Review)
	want, err := os.ReadFile("testdata/v1/prs-review.json")
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("writer\n%sfixture (%v)\n%s", got, err, want)
	}
	names := records(t, dir)
	for i, it := range w.Items {
		if name := names[len(names)-1-i]; name != it.Record+"-review-"+string(it.Kind)+".json" {
			t.Errorf("item %d is of record %s, the file is %s", i, it.Record, name)
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, PRsName(Review))); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v (%v), want 0644", fi, err)
	}
}

// A reader that sees the record finds its text: the text is there first.
func TestAPRsTextIsWrittenBeforeItsRecord(t *testing.T) {
	s, dir := testSpool(t)
	if err := s.write(Record{At: at, Kind: SelfApproved, PR: new(7)}, func(n int64, r Record) {
		if err := s.putPR(n, r, PRText{Repo: "example/shop"}); err != nil {
			t.Error(err)
		}
		if got := records(t, dir); len(got) != 0 {
			t.Errorf("records before the text: %v", got)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if got := records(t, dir); len(got) != 1 {
		t.Fatalf("records %v", got)
	}
}

// A text that cannot be written, or that names no repository, leaves the
// record as it is, warned once and with none of the text in the log.
func TestARecordGoesOutWithoutATextThatFails(t *testing.T) {
	s, dir := testSpool(t)
	log, out := testLog()
	if err := os.MkdirAll(filepath.Join(dir, PRsName(Review), "x"), 0o755); err != nil { // no rename replaces it
		t.Fatal(err)
	}
	for i, p := range []PRText{{Repo: "example/shop", Title: "hidden words"}, {Repo: "example/shop", Title: "hidden words"}, {Repo: "no repo", Title: "hidden words"}} {
		if err := s.WriteAbout(log, Record{At: at, Kind: SelfApproved, PR: new(7)}, p); err != nil {
			t.Fatal(err)
		}
		if got := records(t, dir); len(got) != i+1 {
			t.Fatalf("records %v, want %d", got, i+1)
		}
	}
	if n := strings.Count(out.String(), "level=WARN"); n != 2 || strings.Contains(out.String(), "hidden words") {
		t.Errorf("logged %s, want a warning per cause and no text", out)
	}
}

// The file keeps the items of a daemon's earlier run, at most MaxPRs and
// MaxPRsBytes of the newest, none of a record the prune removes; a file
// that breaks the contract, or a link, starts anew.
func TestTheFileOfPRsIsBounded(t *testing.T) {
	s, dir := testSpool(t)
	long := PRText{Repo: "example/shop", Title: strings.Repeat("\U0001F600", 200), Why: strings.Repeat("\U0001F600", 300)}
	for i := range MaxPRs + 5 {
		about(t, New(dir, Review), Record{At: at.Add(time.Duration(i) * time.Minute), Kind: SelfApproved, PR: new(i + 1)}, PRText{Repo: "example/shop"})
	}
	if _, w := readPRsFile(t, dir, Review); len(w.Items) != MaxPRs || w.Items[0].PR != MaxPRs+5 {
		t.Fatalf("%d items, the first of #%d", len(w.Items), w.Items[0].PR)
	}
	for i := range MaxPRs {
		about(t, s, Record{At: at.Add(time.Hour + time.Duration(i)*time.Minute), Kind: SelfApproved, PR: new(100 + i)}, long)
	}
	if data, w := readPRsFile(t, dir, Review); len(data) > MaxPRsBytes || len(w.Items) >= MaxPRs || w.Items[0].PR != 100+MaxPRs-1 {
		t.Fatalf("%d bytes, %d items, the first of #%d", len(data), len(w.Items), w.Items[0].PR)
	}
	about(t, s, Record{At: at.Add(KeepFor + 2*time.Hour), Kind: SelfApproved, PR: new(7)}, PRText{Repo: "example/shop"})
	if _, w := readPRsFile(t, dir, Review); len(w.Items) != 1 {
		t.Fatalf("%d items after a week, want the new one", len(w.Items))
	}
	file, target := filepath.Join(dir, PRsName(Review)), filepath.Join(t.TempDir(), "target")
	for name, plant := range map[string]func() error{
		"broken": func() error { return os.WriteFile(file, []byte(`{"v":1`), 0o600) },
		"a link": func() error {
			_ = os.Remove(file)
			if err := os.WriteFile(target, []byte("kept"), 0o600); err != nil {
				return err
			}
			return os.Symlink(target, file)
		},
	} {
		if err := plant(); err != nil {
			t.Fatal(err)
		}
		about(t, s, Record{At: at.Add(KeepFor + 3*time.Hour), Kind: SelfApproved, PR: new(8)}, PRText{Repo: "example/shop"})
		if _, w := readPRsFile(t, dir, Review); len(w.Items) != 1 || w.Items[0].PR != 8 {
			t.Errorf("%s: items %+v, want the new one alone", name, w.Items)
		}
	}
	if b, _ := os.ReadFile(target); string(b) != "kept" {
		t.Errorf("the link's target holds %q", b)
	}
}

// A value the contract does not take is left out of its item, and the text
// is cleaned, its paths hidden, and capped.
func TestAPRsTextIsCleaned(t *testing.T) {
	s, dir := testSpool(t)
	about(t, s, Record{At: at, Kind: SelfApproved, PR: new(7)}, PRText{Repo: "example/shop", Title: "a\u202eb\n/Users/alice/x " + strings.Repeat("word ", 40),
		Author: "alice <!here>", URL: "http://github.com/example/shop/pull/7", Why: "see /Volumes/Disk/x"})
	_, w := readPRsFile(t, dir, Review)
	it := w.Items[0]
	if it.Author != "" || it.URL != "" || it.Why != "see (a path)" || !strings.HasPrefix(it.Title, "ab (a path) word") || !strings.HasSuffix(it.Title, "…") {
		t.Fatalf("%+v", it)
	}
}

func TestCheckPRsRefusesWhatAReaderDrops(t *testing.T) {
	good, err := os.ReadFile("testdata/v1/prs-review.json")
	if err != nil {
		t.Fatal(err)
	}
	n := strconv.FormatInt(at.UnixNano(), 10)
	for name, r := range map[string][2]string{
		"version 2":        {`"v":1`, `"v":2`},
		"daemon":           {`"daemon":"review"`, `"daemon":"builder"`},
		"record a number":  {`"record":"` + n + `"`, `"record":` + n},
		"record no number": {`"record":"` + n + `"`, `"record":"-1"`},
		"record twice":     {`"record":"` + n + `"`, `"record":"` + strconv.FormatInt(at.Add(time.Second).UnixNano(), 10) + `"`},
		"kind":             {`"kind":"self_approved"`, `"kind":"approved"`},
		"no repo":          {`"repo":"example/shop",`, ``},
		"pr zero":          {`"pr":83`, `"pr":0`},
		"author":           {`"author":"alice"`, `"author":"alice b"`},
		"url":              {`https://github.com/example/shop/pull/83`, `javascript:x`},
		"hidden character": {`Add a switch`, "Add\u202e a switch"},
		"extra field":      {`"pr":83`, `"pr":83,"x":1`},
		"null":             {`"author":"alice"`, `"author":null`},
		"trailing bytes":   {string(good), string(good) + `{}`},
		"too large":        {string(good), string(good) + strings.Repeat(" ", MaxPRsBytes)},
	} {
		bad := strings.Replace(string(good), r[0], r[1], 1)
		if bad == string(good) {
			t.Fatalf("%s: changes nothing", name)
		}
		if err := CheckPRs([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Off with the spool: no file and no directory.
func TestAnUnsetSpoolWritesNoPRs(t *testing.T) {
	log, _ := testLog()
	if err := New("", Review).WriteAbout(log, Record{Kind: SelfApproved, PR: new(7)}, PRText{Repo: "example/shop"}); err != nil {
		t.Fatal(err)
	}
}
