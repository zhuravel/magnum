package buttonwire

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

const offer = "AAAAAAAAAAAAAAAAAAAAAA"

func goodWait() Wait {
	return Wait{
		Key: "factory/task/7", Revision: 3, Title: "EX-7", Link: "https://example.com/EX-7", Kind: "a question", AskedRevision: 2,
		Question: "Which one?", Since: time.Unix(1700000000, 0).UTC(),
		Options:  []Option{{Label: "Keep", Means: "nothing changes", Recommended: true}, {Label: "Drop", OnlyInMagnum: true}},
		Offers:   []Offer{{ID: offer, Label: "Keep", Style: StylePrimary, Group: GroupOption, Number: 1}},
		Reminded: 1700000100,
	}
}

func goodTake() Take {
	return Take{Offer: offer, Team: "T0EXAMPLE", User: "U0EXAMPLE", Envelope: "env-1", Channel: "C0EXAMPLE", TS: "1700000000.000100", At: time.Unix(1700000001, 0).UTC()}
}

// raw gives a connection whose other side wrote s after its hello.
func raw(s string) *Conn {
	c, err := Handshake(struct {
		io.Reader
		io.Writer
	}{strings.NewReader(`{"v":1,"program":"x","commit":"abc"}` + "\n" + s), io.Discard}, Hello{Program: "test"})
	if err != nil {
		panic(err)
	}
	return c
}

func TestBothSidesReadWhatTheOtherWrote(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	done := make(chan error, 1)
	reply := Reply{Type: ReplyWaits, List: &List{Waits: []Wait{goodWait()}, Ended: []Ended{{Key: "k", Revision: 1, Words: "Ended."}}}}
	take := goodTake()
	go func() {
		done <- func() error {
			c, err := Handshake(readFirst{b}, Hello{Program: "serve", Commit: "s1"})
			if err != nil {
				return err
			}
			r, err := c.ReadRequest()
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(r, Request{Type: RequestTake, Take: &take}) || c.Peer.Program != "slack" {
				return errors.New("serve read another request")
			}
			return c.WriteReply(reply)
		}()
	}()
	c, err := Handshake(a, Hello{Program: "slack", Commit: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.WriteRequest(Request{Type: RequestTake, Take: &take}); err != nil {
		t.Fatal(err)
	}
	got, err := c.ReadReply()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, reply) {
		t.Fatalf("read %+v, want %+v", got, reply)
	}
}

// readFirst delays the hello's write until the other side's arrived: net.Pipe buffers nothing.
type readFirst struct{ net.Conn }

func (r readFirst) Write(p []byte) (int, error) {
	go func() { _, _ = r.Conn.Write(p) }()
	return len(p), nil
}

func TestAnotherVersionEndsTheHandshake(t *testing.T) {
	t.Parallel()
	for _, line := range []string{`{"v":2,"program":"x","commit":"c"}`, `{"program":"x"}`} {
		_, err := Handshake(struct {
			io.Reader
			io.Writer
		}{strings.NewReader(line + "\n"), io.Discard}, Hello{Program: "test"})
		if !errors.Is(err, ErrVersion) {
			t.Errorf("%s: %v, want ErrVersion", line, err)
		}
	}
}

func TestAFieldNobodyKnowsIsIgnored(t *testing.T) {
	t.Parallel()
	r, err := raw(`{"type":"ok","later":{"x":1}}` + "\n").ReadReply()
	if err != nil || r.Type != ReplyOK {
		t.Fatalf("%+v, %v", r, err)
	}
}

func TestTheReaderRefusesALineOverTheLimitAndACutOne(t *testing.T) {
	t.Parallel()
	if _, err := raw(`{"type":"ok","x":"` + strings.Repeat("a", MaxLine) + `"}` + "\n").ReadReply(); !errors.Is(err, ErrTooLong) {
		t.Errorf("a long line: %v", err)
	}
	if _, err := raw(`{"type":"ok"}`).ReadReply(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("a line without its end: %v", err)
	}
	if _, err := raw("").ReadReply(); !errors.Is(err, io.EOF) {
		t.Errorf("the end: %v", err)
	}
	for _, line := range []string{"null", "[]", `"x"`, "{", "{\"type\":\"\xff\"}", ""} {
		if _, err := raw(line + "\n").ReadReply(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v, want ErrInvalid", line, err)
		}
	}
}

func TestAListThatDoesNotFitALineIsNotWritten(t *testing.T) {
	t.Parallel()
	var l List
	for i := range MaxWaits {
		w := goodWait()
		w.Key, w.Question, w.Context = strings.Repeat("k", i+1), strings.Repeat("é", MaxQuestion), strings.Repeat("é", MaxContext)
		l.Waits = append(l.Waits, w)
	}
	if err := raw("").WriteReply(Reply{Type: ReplyWaits, List: &l}); !errors.Is(err, ErrTooLong) {
		t.Fatalf("%v, want ErrTooLong", err)
	}
}

func TestValidateRefusesWhatTheProtocolDoesNotKnow(t *testing.T) {
	t.Parallel()
	wait := func(f func(*Wait)) error {
		w := goodWait()
		f(&w)
		return Reply{Type: ReplyWaits, List: &List{Waits: []Wait{w}}}.Validate()
	}
	take := func(f func(*Take)) error {
		k := goodTake()
		f(&k)
		return Request{Type: RequestTake, Take: &k}.Validate()
	}
	if err := wait(func(*Wait) {}); err != nil {
		t.Fatalf("the good wait: %v", err)
	}
	if err := take(func(*Take) {}); err != nil {
		t.Fatalf("the good take: %v", err)
	}
	for name, err := range map[string]error{
		"group":            wait(func(w *Wait) { w.Offers[0].Group = "merge" }),
		"style":            wait(func(w *Wait) { w.Offers[0].Style = "blue" }),
		"offer id":         wait(func(w *Wait) { w.Offers[0].ID = "short" }),
		"offer id twice":   wait(func(w *Wait) { w.Offers = append(w.Offers, w.Offers[0]) }),
		"no title":         wait(func(w *Wait) { w.Title = "" }),
		"long question":    wait(func(w *Wait) { w.Question = strings.Repeat("q", MaxQuestion+1) }),
		"options":          wait(func(w *Wait) { w.Options = make([]Option, MaxOptions+1) }),
		"http link":        wait(func(w *Wait) { w.Link = "http://example.com/" }),
		"script link":      wait(func(w *Wait) { w.Link = "javascript:alert(1)" }),
		"link with a user": wait(func(w *Wait) { w.Link = "https://a:b@example.com/" }),
		"link with a line": wait(func(w *Wait) { w.Link = "https://example.com/\nx" }),
		"asked revision":   wait(func(w *Wait) { w.AskedRevision = -1 }),
		"two recommended":  wait(func(w *Wait) { w.Options[0].Recommended, w.Options[1].Recommended = true, true }),
		"number":           wait(func(w *Wait) { w.Offers[0].Number = 3 }),
		"minus a number":   wait(func(w *Wait) { w.Offers[0].Number = -1 }),
		"number of a form": wait(func(w *Wait) { w.Offers[0].Group = GroupOwnWords }),
		"reminded":         wait(func(w *Wait) { w.Reminded = -1 }),
		"no since":         wait(func(w *Wait) { w.Since = time.Time{} }),
		"a wait twice":     Reply{Type: ReplyWaits, List: &List{Waits: []Wait{goodWait(), goodWait()}}}.Validate(),
		"too many waits":   Reply{Type: ReplyWaits, List: &List{Waits: make([]Wait, MaxWaits+1)}}.Validate(),
		"state":            Reply{Type: ReplyResult, Result: &Result{State: "maybe", Words: "x"}}.Validate(),
		"no words":         Reply{Type: ReplyResult, Result: &Result{State: StateDone}}.Validate(),
		"running, no id":   Reply{Type: ReplyResult, Result: &Result{State: StateRunning, Words: "x"}}.Validate(),
		"no body":          Reply{Type: ReplyWaits}.Validate(),
		"another body":     Reply{Type: ReplyOK, Error: "x"}.Validate(),
		"reply type":       Reply{Type: "bye"}.Validate(),
		"request type":     Request{Type: "merge"}.Validate(),
		"take without one": Request{Type: RequestTake}.Validate(),
		"list with a take": Request{Type: RequestList, Take: new(Take)}.Validate(),
		"result with open": Request{Type: RequestResult, Receipt: "r", Open: []Card{{Key: "k"}}}.Validate(),
		"open without key": Request{Type: RequestList, Open: []Card{{Revision: 1}}}.Validate(),
		"open revision":    Request{Type: RequestList, Open: []Card{{Key: "k", Revision: -1}}}.Validate(),
		"too many open":    Request{Type: RequestList, Open: make([]Card, MaxOpen+1)}.Validate(),
		"no receipt":       Request{Type: RequestResult}.Validate(),
		"user":             take(func(k *Take) { k.User = "<@U1>" }),
		"ts":               take(func(k *Take) { k.TS = "now" }),
		"envelope":         take(func(k *Take) { k.Envelope = "" }),
		"long text":        take(func(k *Take) { k.Text = strings.Repeat("x", MaxText+1) }),
	} {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}

func TestATakeOfABuildWithoutItsTimeIsValid(t *testing.T) {
	t.Parallel()
	k := goodTake()
	k.At = time.Time{}
	if b, err := json.Marshal(k); err != nil || strings.Contains(string(b), `"at"`) || (Request{Type: RequestTake, Take: &k}).Validate() != nil {
		t.Errorf("%s, %v", b, err)
	}
}

func TestAFullListOfOpenCardsFitsALine(t *testing.T) {
	t.Parallel()
	r := Request{Type: RequestList}
	for i := range MaxOpen {
		r.Open = append(r.Open, Card{Key: strings.Repeat("é", MaxKey-3) + fmt.Sprintf("%03d", i), Revision: 1700000000})
	}
	if err := raw("").WriteRequest(r); err != nil {
		t.Fatal(err)
	}
}

func TestAnErrorNamesNoValue(t *testing.T) {
	t.Parallel()
	_, err := raw(`{"type":"error","error":17,"x":"hidden-words"}` + "\n").ReadReply()
	if err == nil || strings.Contains(err.Error(), "hidden") || strings.Contains(err.Error(), "17") {
		t.Fatalf("%v", err)
	}
}

// The lines the two programs of the first version (a31dcf26e) wrote: they are installed apart, so this build reads them.
func TestTheLinesOfTheFirstVersionAreRead(t *testing.T) {
	t.Parallel()
	list, err := raw(`{"type":"waits","list":{"waits":[{"key":"7","revision":1798400000000,"asked_revision":2,"title":"EX-7: Coupon expiry",` +
		`"link":"https://example.com/EX-7","kind":"question","question":"When?","options":[{"label":"Now","means":"at once","recommended":true},` +
		`{"label":"drop","only_in_magnum":true}],"since":"2026-12-27T09:00:00Z","offers":[{"id":"` + offer + `","label":"Now","style":"primary",` +
		`"group":"option","number":1},{"id":"B` + offer + `","label":"Answer in my words","group":"own_words"},{"id":"C` + offer +
		`","label":"Remind me in 1 hour","group":"remind"}],"reminded":1798400001}],"ended":[{"key":"8","revision":3,"words":"Answered in magnum."}]}}` + "\n").ReadReply()
	if err != nil || len(list.List.Waits) != 1 || len(list.List.Waits[0].Offers) != 3 || len(list.List.Ended) != 1 {
		t.Errorf("serve's list: %+v, %v", list, err)
	}
	take, err := raw(`{"type":"take","take":{"offer":"` + offer + `","team":"T0EXAMPLE","user":"U0EXAMPLE","envelope":"env-1","channel":"C0EXAMPLE",` +
		`"ts":"1700000000.000100","at":"2026-12-27T09:00:00Z"}}` + "\n").ReadRequest()
	if err != nil || take.Take == nil || take.Take.Offer != offer {
		t.Errorf("magnum-slack's click: %+v, %v", take, err)
	}
}
