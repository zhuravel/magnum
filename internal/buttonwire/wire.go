// Package buttonwire is the protocol between `magnum buttons serve`, which knows what waits on you and
// carries out an answer, and magnum-slack, which shows a wait in Slack and passes a click on: the messages,
// their limits, and the strict reader and writer both ends use. It imports only the standard library.
//
// The transport is a Unix stream socket that serve listens on. Each side first writes one Hello line, then
// magnum-slack writes Request lines and serve answers each with one Reply line, in order. A line is one JSON
// object that ends in a newline and has at most MaxLine bytes. A reader ignores a field it does not know and
// refuses an enum value it does not know, a count or a text over its limit, and a line that is too long: after
// a refusal the connection is over. Every text is plain text: magnum-slack alone knows what Slack makes of it.
package buttonwire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"time"
	"unicode/utf8"
)

// Version is the protocol's version. Another one in a Hello means that the two programs do no work together.
const Version = 1

// The limits of a message. Counts are entries, the others characters (not bytes), except MaxLine.
const (
	MaxLine     = 256 << 10
	MaxWaits    = 50
	MaxEnded    = 200
	MaxOpen     = MaxWaits + MaxEnded
	MaxOptions  = 20
	MaxOffers   = 30
	MaxKey      = 200
	MaxTitle    = 300
	MaxLink     = 2000
	MaxKind     = 100
	MaxQuestion = 3000
	MaxContext  = 2000
	MaxLabel    = 200
	MaxMeans    = 1000
	MaxWords    = 1000
	// MaxText bounds a free answer: the most a Slack text input takes.
	MaxText = 3000
	maxID   = 200
)

var (
	// ErrVersion says that the other side speaks another version of the protocol.
	ErrVersion = errors.New("the other side speaks another version of the protocol")
	// ErrTooLong says that a line is longer than MaxLine.
	ErrTooLong = fmt.Errorf("a line is longer than %d bytes", MaxLine)
	// ErrInvalid says that a message breaks a rule of the protocol. The error that wraps it names the field, never its value.
	ErrInvalid = errors.New("not a valid message")
)

// Hello is the first line each side writes.
type Hello struct {
	V       int    `json:"v"`
	Program string `json:"program"`
	Commit  string `json:"commit"`
}

// RequestType names what magnum-slack asks for.
type RequestType string

// The requests: the waits, a click, where a message stands, and what became of a click that still ran.
const (
	RequestList   RequestType = "list"
	RequestTake   RequestType = "take"
	RequestPosted RequestType = "posted"
	RequestResult RequestType = "result"
)

// Request is one line from magnum-slack. Open is set for a list alone, Take for a take alone, Posted for a posted
// alone and Receipt for a result alone.
type Request struct {
	Type RequestType `json:"type"`
	// Open names each card that magnum-slack still shows with buttons, or whose last edit Slack has not taken.
	// Serve names in Ended only waits that are in it, whatever their age. One that a reply has no room for comes
	// in a later one: magnum-slack names it again until its card is closed.
	Open    []Card  `json:"open,omitempty"`
	Take    *Take   `json:"take,omitempty"`
	Posted  *Posted `json:"posted,omitempty"`
	Receipt string  `json:"receipt,omitempty"`
}

// Card is the message of a wait as magnum-slack holds it: the wait's key, and the newest revision it knows of it.
type Card struct {
	Key      string `json:"key"`
	Revision int64  `json:"revision"`
}

// Take is one click, or one form sent. Envelope is Slack's id of the delivery: the same one again gets the
// first outcome again. Text is the answer of an OwnWords offer and empty for any other.
type Take struct {
	Offer    string `json:"offer"`
	Team     string `json:"team"`
	User     string `json:"user"`
	Envelope string `json:"envelope"`
	Channel  string `json:"channel"`
	TS       string `json:"ts"`
	Text     string `json:"text,omitempty"`
	// At is when magnum-slack got the click, by its own clock: serve can hear of it up to half an hour later. A take
	// without it counts from its arrival.
	At time.Time `json:"at,omitzero"`
}

// Posted says which message shows a wait's revision, and with it its offers. It is sent before a take of
// that message's offers. A wait can have more than one message: after a crash between the post and its record
// a second one is posted, and the first is named here when somebody clicks on it.
type Posted struct {
	Key      string `json:"key"`
	Revision int64  `json:"revision"`
	Channel  string `json:"channel"`
	TS       string `json:"ts"`
}

// ReplyType names serve's answer: Waits to a list, Result to a take and to a result, OK to a posted, and
// Error to any of them.
type ReplyType string

// The replies.
const (
	ReplyWaits  ReplyType = "waits"
	ReplyResult ReplyType = "result"
	ReplyOK     ReplyType = "ok"
	ReplyError  ReplyType = "error"
)

// Reply is one line from serve.
type Reply struct {
	Type   ReplyType `json:"type"`
	List   *List     `json:"list,omitempty"`
	Result *Result   `json:"result,omitempty"`
	// Error holds serve's words for a request it could not work on.
	Error string `json:"error,omitempty"`
}

// List is what waits, and what no longer does. A wait that is in neither is left as it is: only an entry of
// Ended closes a message, so a partial read of the waits closes nothing. Ended answers the request's Open.
type List struct {
	Waits []Wait  `json:"waits"`
	Ended []Ended `json:"ended"`
}

// Wait is one thing that waits on you. Revision grows each time the message must change: another question, or
// a reminder that is due. Its offers belong to that revision; magnum-slack shows the ones it read first.
// AskedRevision is magnum's own: the task's question revision that the message asks, or 0 when the wait has no
// question. It does not grow for a reminder, and it is the revision that magnum-slack's health file names.
type Wait struct {
	Key           string    `json:"key"`
	Revision      int64     `json:"revision"`
	AskedRevision int64     `json:"asked_revision"`
	Title         string    `json:"title"`
	Link          string    `json:"link,omitempty"` // https, or none
	Kind          string    `json:"kind"`           // the kind of wait, in words
	Question      string    `json:"question"`
	Context       string    `json:"context,omitempty"`
	Options       []Option  `json:"options,omitempty"`
	Since         time.Time `json:"since"`
	Offers        []Offer   `json:"offers,omitempty"`
	// Reminded is when the last reminder of this wait came due, in unix seconds; 0 when none did. Above the value
	// that magnum-slack posted the wait's message with, it asks for a new message instead of an edit.
	Reminded int64 `json:"reminded,omitempty"`
}

// Option is one answer the question names.
type Option struct {
	Label string `json:"label"`
	Means string `json:"means,omitempty"`
	// Recommended: magnum advises this one; at most one option of a wait has it.
	Recommended bool `json:"recommended,omitempty"`
	// OnlyInMagnum: the option does more than answer, so it has no offer.
	OnlyInMagnum bool `json:"only_in_magnum,omitempty"`
}

// Group says what an offer does.
type Group string

// The groups: an option of the question or the one thing a wait without options offers (a plain button), an answer in
// your own words (a form), and a later reminder. A reader refuses a list with a group it does not know, whole: a new
// kind of button uses one of these.
const (
	GroupOption   Group = "option"
	GroupOwnWords Group = "own_words"
	GroupRemind   Group = "remind"
)

// Style is a button's color.
type Style string

// The styles: Slack's gray, green (the recommended option) and red.
const (
	StyleNone    Style = ""
	StylePrimary Style = "primary"
	StyleDanger  Style = "danger"
)

// Offer is one button. ID is random and secret to the message: whoever sends it in a take, as the user
// serve knows, makes the choice. The label of an option's offer is the option's.
type Offer struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Style Style  `json:"style,omitempty"`
	Group Group  `json:"group"`
	// Number is the option that the offer answers, counted from 1 as the wait's Options list them; 0 for an offer
	// that answers none of them. Two options can have one label, so the label says nothing of it.
	Number int `json:"number,omitempty"`
}

// Ended says that the waits of Key up to Revision are over, in words ("Answered in magnum at 14:05"). Everybody in
// the channel reads them, so they never quote an answer.
type Ended struct {
	Key      string `json:"key"`
	Revision int64  `json:"revision"`
	Words    string `json:"words"`
}

// State is what became of a click.
type State string

// The states. Done: it is carried out. Running: serve wrote it down and works on it; ask again with the
// receipt. Refused: nothing was done and the offer still stands, so a form can be sent again. Stale: the
// offer no longer fits what waits. Used: somebody chose before. Unknown: serve cannot say.
const (
	StateDone    State = "done"
	StateRunning State = "running"
	StateRefused State = "refused"
	StateStale   State = "stale"
	StateUsed    State = "used"
	StateUnknown State = "unknown"
)

// Result is the outcome of a click. Receipt is set at least while it runs. The words of a used one can quote the
// answer that stands, so magnum-slack shows them to the clicker alone; the words of every other state can stand in
// the channel and never quote an answer.
type Result struct {
	State   State  `json:"state"`
	Words   string `json:"words"`
	Receipt string `json:"receipt,omitempty"`
}

func invalid(field string) error { return fmt.Errorf("%w: %s", ErrInvalid, field) }

// firstOf returns the first error, so a check reads as a list.
func firstOf(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// text checks a text's length and that it is UTF-8.
func text(field, s string, least, most int) error {
	if n := utf8.RuneCountInString(s); n < least || n > most || !utf8.ValidString(s) {
		return invalid(field)
	}
	return nil
}

var (
	offerID  = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	slackID  = regexp.MustCompile(`^[A-Z0-9]{2,32}$`)
	slackTS  = regexp.MustCompile(`^[0-9]{1,16}\.[0-9]{1,16}$`)
	visible  = regexp.MustCompile(`^[\x21-\x7e]+$`)
	anyStyle = map[Style]bool{StyleNone: true, StylePrimary: true, StyleDanger: true}
	anyGroup = map[Group]bool{GroupOption: true, GroupOwnWords: true, GroupRemind: true}
	anyState = map[State]bool{StateDone: true, StateRunning: true, StateRefused: true, StateStale: true, StateUsed: true, StateUnknown: true}
)

// IsOfferID says whether s has the shape of an offer's id.
func IsOfferID(s string) bool { return offerID.MatchString(s) }

// IsSlackID says whether s has the shape of a Slack id (a team, a user, a channel, an app).
func IsSlackID(s string) bool { return slackID.MatchString(s) }

// IsTS says whether s has the shape of a Slack message's timestamp, which is its id in its channel.
func IsTS(s string) bool { return slackTS.MatchString(s) }

func match(field string, ok bool) error {
	if !ok {
		return invalid(field)
	}
	return nil
}

func id(field, s string) error {
	return match(field, len(s) <= maxID && visible.MatchString(s))
}

// Validate checks the request against the protocol.
func (r Request) Validate() error {
	bodies := match("a body that does not belong to the type",
		(r.Take != nil) == (r.Type == RequestTake) && (r.Posted != nil) == (r.Type == RequestPosted) && (r.Receipt != "") == (r.Type == RequestResult) &&
			(len(r.Open) == 0 || r.Type == RequestList))
	switch r.Type {
	case RequestList:
		return firstOf(bodies, validOpen(r.Open))
	case RequestTake:
		if bodies != nil {
			return bodies
		}
		return r.Take.validate()
	case RequestPosted:
		if bodies != nil {
			return bodies
		}
		return firstOf(text("posted.key", r.Posted.Key, 1, MaxKey), match("posted.revision", r.Posted.Revision >= 0),
			match("posted.channel", IsSlackID(r.Posted.Channel)), match("posted.ts", IsTS(r.Posted.TS)))
	case RequestResult:
		return firstOf(bodies, id("receipt", r.Receipt))
	}
	return invalid("type")
}

func validOpen(cards []Card) error {
	if len(cards) > MaxOpen {
		return invalid("too many open cards")
	}
	for _, c := range cards {
		if err := firstOf(text("open.key", c.Key, 1, MaxKey), match("open.revision", c.Revision >= 0)); err != nil {
			return err
		}
	}
	return nil
}

func (t Take) validate() error {
	return firstOf(match("take.offer", IsOfferID(t.Offer)), match("take.team", IsSlackID(t.Team)), match("take.user", IsSlackID(t.User)),
		id("take.envelope", t.Envelope), match("take.channel", IsSlackID(t.Channel)), match("take.ts", IsTS(t.TS)), text("take.text", t.Text, 0, MaxText))
}

// Validate checks the reply against the protocol.
func (r Reply) Validate() error {
	if (r.List != nil) != (r.Type == ReplyWaits) || (r.Result != nil) != (r.Type == ReplyResult) || (r.Error != "") != (r.Type == ReplyError) {
		return invalid("a body that does not belong to the type")
	}
	switch r.Type {
	case ReplyWaits:
		return r.List.validate()
	case ReplyResult:
		return r.Result.validate()
	case ReplyError:
		return text("error", r.Error, 1, MaxWords)
	case ReplyOK:
		return nil
	}
	return invalid("type")
}

func (r Result) validate() error {
	if err := firstOf(match("result.state", anyState[r.State]), text("result.words", r.Words, 1, MaxWords)); err != nil {
		return err
	}
	if r.Receipt == "" {
		return match("result.receipt", r.State != StateRunning)
	}
	return id("result.receipt", r.Receipt)
}

func (l List) validate() error {
	if len(l.Waits) > MaxWaits || len(l.Ended) > MaxEnded {
		return invalid("too many waits")
	}
	seen := map[string]bool{}
	for i := range l.Waits {
		w := &l.Waits[i]
		if seen[w.Key] {
			return invalid("a wait named twice")
		}
		seen[w.Key] = true
		if err := w.validate(); err != nil {
			return err
		}
	}
	for _, e := range l.Ended {
		if err := firstOf(text("ended.key", e.Key, 1, MaxKey), match("ended.revision", e.Revision >= 0), text("ended.words", e.Words, 1, MaxWords)); err != nil {
			return err
		}
	}
	return nil
}

func (w *Wait) validate() error {
	if err := firstOf(text("wait.key", w.Key, 1, MaxKey), match("wait.revision", w.Revision >= 0), match("wait.asked_revision", w.AskedRevision >= 0), text("wait.title", w.Title, 1, MaxTitle),
		match("wait.link", isLink(w.Link)), text("wait.kind", w.Kind, 1, MaxKind), text("wait.question", w.Question, 0, MaxQuestion),
		text("wait.context", w.Context, 0, MaxContext), match("wait.since", !w.Since.IsZero()), match("wait.reminded", w.Reminded >= 0),
		match("too many options", len(w.Options) <= MaxOptions), match("too many offers", len(w.Offers) <= MaxOffers)); err != nil {
		return err
	}
	recommended := false
	for _, o := range w.Options {
		if o.Recommended && recommended {
			return invalid("two recommended options")
		}
		recommended = recommended || o.Recommended
		if err := firstOf(text("option.label", o.Label, 1, MaxLabel), text("option.means", o.Means, 0, MaxMeans)); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, o := range w.Offers {
		if err := firstOf(match("offer.id", IsOfferID(o.ID) && !seen[o.ID]), text("offer.label", o.Label, 1, MaxLabel),
			match("offer.style", anyStyle[o.Style]), match("offer.group", anyGroup[o.Group]),
			match("offer.number", o.Number >= 0 && o.Number <= len(w.Options) && (o.Number == 0 || o.Group == GroupOption))); err != nil {
			return err
		}
		seen[o.ID] = true
	}
	return nil
}

func isLink(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && len(s) <= MaxLink && visible.MatchString(s) && u.Scheme == "https" && u.Host != "" && u.User == nil
}

// Conn is one connection after its hellos.
type Conn struct {
	// Peer is the other side's hello.
	Peer Hello
	r    *bufio.Reader
	w    io.Writer
}

// Handshake writes own as the first line and reads the other side's. Another version is ErrVersion. The caller
// sets the deadlines on rw, and has checked who is at the other end first.
func Handshake(rw io.ReadWriter, own Hello) (*Conn, error) {
	c := &Conn{r: bufio.NewReaderSize(rw, MaxLine), w: rw}
	own.V = Version
	if err := c.write(own); err != nil {
		return nil, err
	}
	if err := c.read(&c.Peer); err != nil {
		return nil, err
	}
	if c.Peer.V != Version {
		return nil, ErrVersion
	}
	return c, firstOf(text("hello.program", c.Peer.Program, 1, maxID), text("hello.commit", c.Peer.Commit, 0, maxID))
}

// WriteRequest and ReadRequest move one request; both refuse one that breaks the protocol.
func (c *Conn) WriteRequest(r Request) error { return writeChecked(c, r) }

// ReadRequest reads the next request. io.EOF: the other side is done.
func (c *Conn) ReadRequest() (Request, error) { return readChecked[Request](c) }

// WriteReply writes the answer to the last request read.
func (c *Conn) WriteReply(r Reply) error { return writeChecked(c, r) }

// ReadReply reads the answer to the last request written.
func (c *Conn) ReadReply() (Reply, error) { return readChecked[Reply](c) }

type checked interface{ Validate() error }

func writeChecked(c *Conn, m checked) error {
	if err := m.Validate(); err != nil {
		return err
	}
	return c.write(m)
}

func readChecked[T checked](c *Conn) (T, error) {
	var m T
	if err := c.read(&m); err != nil {
		return m, err
	}
	return m, m.Validate()
}

func (c *Conn) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(line)+1 > MaxLine {
		return ErrTooLong
	}
	_, err = c.w.Write(append(line, '\n'))
	return err
}

func (c *Conn) read(v any) error {
	line, err := c.r.ReadSlice('\n')
	switch {
	case errors.Is(err, bufio.ErrBufferFull):
		return ErrTooLong
	case errors.Is(err, io.EOF) && len(line) > 0:
		return io.ErrUnexpectedEOF
	case err != nil:
		return err
	}
	if !utf8.Valid(line) || !bytes.HasPrefix(line, []byte("{")) {
		return invalid("not a JSON object in UTF-8")
	}
	if err := json.Unmarshal(line, v); err != nil {
		return invalid("not the JSON of this message") // the decoder's error may quote the line
	}
	return nil
}
