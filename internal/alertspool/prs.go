package alertspool

// prs-<daemon>.json: which PR a record is about, in words. A record names a
// PR by its number alone, which two repositories can share and which says
// nothing to a person. So the daemon writes the PR's repository, title,
// author, page and why the record was written here, before the record, and a
// reader finds the item by the number in the record's file name. The text
// follows needs-<daemon>.json's rules (needs.go): untrusted, cleaned and
// capped here, scrubbed by the daemon, NOT escaped. A reader that finds no
// item of a record shows what the record says.

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
)

// The bounds of prs-<daemon>.json: the file's bytes and its items.
const (
	MaxPRsBytes = 16 << 10
	MaxPRs      = 20

	maxAuthor = 60
	maxWhy    = 200
)

// authorRE is a GitHub login, an App's with its "[bot]".
var authorRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,54}(?:\[bot\])?$`)

// recordRE is the number a record's file name starts with.
var recordRE = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

// PRText is what prs-<daemon>.json says of the PR a record names: its
// repository (owner/name, required), title, author's login, page, and why
// the record was written, in one sentence. The daemon scrubs its texts.
type PRText struct {
	Repo, Title, Author, URL, Why string
}

// prWire and prsWire are the file: a field with nothing to say is left out,
// never null. The items are the newest first.
type prWire struct {
	Record string `json:"record"`
	Kind   Kind   `json:"kind"`
	Repo   string `json:"repo"`
	PR     int    `json:"pr"`
	Title  string `json:"title,omitempty"`
	Author string `json:"author,omitempty"`
	URL    string `json:"url,omitempty"`
	Why    string `json:"why,omitempty"`
}

type prsWire struct {
	V         int      `json:"v"`
	WrittenAt string   `json:"written_at"`
	Daemon    Daemon   `json:"daemon"`
	Items     []prWire `json:"items"`
}

// PRsName is the name of daemon d's file of the PRs its records name.
func PRsName(d Daemon) string { return "prs-" + string(d) + ".json" }

// WriteAbout is WriteLogged of a record that names a PR, with p, what a
// page says of that PR, in prs-<daemon>.json first: a reader that sees the
// record finds its text. Text that cannot be written, or that the contract
// refuses, never holds the record back; it is logged on log once while it
// keeps failing (Failing).
func (s *Spool) WriteAbout(log *slog.Logger, r Record, p PRText) error {
	return s.writeLogged(log, r, func(n int64, r Record) {
		s.prFailing.Log(log, s.putPR(n, r, p), "alert spool: the file of the PRs its records name not written; the record goes without its text",
			"alert spool: the file of the PRs its records name written again")
	})
}

// putPR puts p, the text of record r of name time n, first in the file. It
// keeps the items the file holds, but for those of records past KeepFor
// (the prune's), those past MaxPRs and those past MaxPRsBytes; a file that
// breaks the contract starts anew. It is called with s.mu held.
func (s *Spool) putPR(n int64, r Record, p PRText) error {
	it := prWire{Record: strconv.FormatInt(n, 10), Kind: r.Kind, Repo: p.Repo, Title: cleanText(p.Title, maxTitle), Why: cleanText(p.Why, maxWhy)}
	if r.PR != nil {
		it.PR = *r.PR
	}
	if authorRE.MatchString(p.Author) {
		it.Author = p.Author
	}
	if len(p.URL) <= maxURL && needURLRE.MatchString(p.URL) {
		it.URL = p.URL
	}
	if err := it.check(); err != nil {
		return err
	}
	root, err := s.open()
	if err != nil {
		return err
	}
	defer root.Close()
	name := PRsName(s.Daemon)
	oldest := r.At.Add(-KeepFor).UnixNano()
	w := prsWire{V: Version, WrittenAt: stamp(r.At), Daemon: s.Daemon, Items: []prWire{it}}
	for _, o := range readPRs(root, name) {
		if at, err := strconv.ParseInt(o.Record, 10, 64); err == nil && at >= oldest && o.Record != it.Record && len(w.Items) < MaxPRs {
			w.Items = append(w.Items, o)
		}
	}
	data, err := w.encode()
	if err != nil {
		return err
	}
	// As the needs file: text a crash loses costs a card its words alone.
	return fsx.ReplaceFileIn(root, name, data, 0o644)
}

// encode is w's file, one line of JSON, its last items dropped while it is
// over MaxPRsBytes.
func (w prsWire) encode() ([]byte, error) {
	for {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false) // plain text: the reader escapes
		if err := enc.Encode(w); err != nil {
			return nil, refuse("%v", err)
		}
		if b.Len() > MaxPRsBytes && len(w.Items) > 1 {
			w.Items = w.Items[:len(w.Items)-1]
			continue
		}
		return b.Bytes(), CheckPRs(b.Bytes())
	}
}

// readPRs is the items of the file name in root, none when it is missing,
// no plain file, unreadable or breaks the contract.
func readPRs(root *os.Root, name string) []prWire {
	data, err := fsx.ReadRegularIn(root, name, MaxPRsBytes)
	if err != nil || CheckPRs(data) != nil {
		return nil
	}
	var w prsWire
	if json.Unmarshal(data, &w) != nil {
		return nil
	}
	return w.Items
}

// CheckPRs validates prs-<daemon>.json's bytes as a reader must: at most
// MaxPRsBytes and MaxPRs items, exactly the contract's fields, each of its
// type, within its length and with no character that hides (cleanText), no
// record twice. It is the golden fixture's test.
func CheckPRs(data []byte) error {
	if len(data) > MaxPRsBytes {
		return refuse("%d bytes, over %d", len(data), MaxPRsBytes)
	}
	m, err := object(data)
	if err != nil {
		return err
	}
	if keys := slices.Sorted(maps.Keys(m)); !slices.Equal(keys, []string{"daemon", "items", "v", "written_at"}) {
		return refuse("prs fields %s", strings.Join(keys, ","))
	}
	var at time.Time
	var d Daemon
	if err := common(map[string]json.RawMessage{"v": m["v"], "at": m["written_at"], "daemon": m["daemon"]}, &at, &d); err != nil {
		return err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(m["items"], &items); err != nil || items == nil || len(items) > MaxPRs {
		return refuse("items is no list of at most %d", MaxPRs)
	}
	seen := map[string]bool{}
	for i, raw := range items {
		it, err := parsePR(raw)
		if err != nil {
			return refuse("item %d: %v", i, err)
		}
		if seen[it.Record] {
			return refuse("item %d: its record has two", i)
		}
		seen[it.Record] = true
	}
	return nil
}

// prFields are the names of an item's fields, with their case.
var prFields = fieldNames(reflect.TypeFor[prWire]())

// parsePR is one item, held to the contract.
func parsePR(raw json.RawMessage) (prWire, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return prWire{}, errors.New("no object")
	}
	for k, v := range m {
		switch {
		case !prFields[k]:
			return prWire{}, refuse("an unknown field")
		case string(v) == "null":
			return prWire{}, refuse("%s is null, not left out", k)
		}
	}
	var w prWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return prWire{}, errors.New("a field of another type")
	}
	return w, w.check()
}

// check holds w's values to the contract.
func (w prWire) check() error {
	n, err := strconv.ParseInt(w.Record, 10, 64)
	switch {
	case err != nil || !recordRE.MatchString(w.Record) || !validTime(time.Unix(0, n)):
		return refuse("record is no record's number")
	case !slices.Contains(Kinds(), w.Kind):
		return refuse("unknown kind")
	case !needRepoRE.MatchString(w.Repo):
		return refuse("repo is none")
	case w.PR < 1 || w.PR > 9999999:
		return refuse("pr out of 1..9999999")
	case w.Author != "" && (len(w.Author) > maxAuthor || !authorRE.MatchString(w.Author)):
		return refuse("author is no login")
	case w.URL != "" && (len(w.URL) > maxURL || !needURLRE.MatchString(w.URL)):
		return refuse("url is none")
	case cleanText(w.Title, maxTitle) != w.Title, cleanText(w.Why, maxWhy) != w.Why:
		return refuse("title or why is too long or not clean")
	}
	return nil
}
