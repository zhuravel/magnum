// Package linear reads the Linear issue a key names, as internal/jira reads
// a Jira ticket: the factory's start of a key of a Linear tracker and a
// review round's ticket.md (DECISIONS "Magnum reads Linear issues"). One
// GraphQL query, POST https://api.linear.app/graphql, with curl through
// execx, as internal/jira reads Jira (the operator's outbound firewall
// blocks Go's own HTTP client in a rebuilt, unsigned binary).
//
// The personal API key goes to curl on stdin, as the `Authorization: <key>`
// header of the config curl reads with --config - (Linear takes a personal
// key without "Bearer"), never in argv, an environment, a log, an event or
// an error; --disable, the first argument, keeps a ~/.curlrc out. The key is
// read from a file only its owner can open (jira.ReadTokenFor). The issue's
// key goes into the query as a GraphQL variable, never into its text, after
// jira.IsKey checked its shape.
//
// An issue reads as a jira.Ticket (Markdown names no tracker): its key, URL,
// title, state, priority, labels, parent, description and creator, never a
// comment, an assignee, an attachment or an email. A failure is a
// *jira.Error of Jira's classes (jira.NewError), so the factory's waits and
// refusals and a round's round.ticket read it unchanged: its message names
// the class and the status, never the answer's body. The answer's GraphQL
// error code decides the class first, whatever the HTTP status: Linear's
// errors come in an errors array with a 200 or a 4xx alike.
package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/jira"
)

// Endpoint is Linear's GraphQL API.
const Endpoint = "https://api.linear.app/graphql"

// MaxTime is curl's bound on one request (its --max-time), as Jira's; the
// command itself gets 5 seconds more.
const MaxTime = jira.MaxTime

// Setting is the config key that names the key file, which its token file
// errors begin with.
const Setting = "linear.token_file"

// noPriority is Linear's priorityLabel of an issue with no priority, which a
// ticket leaves out.
const noPriority = "No priority"

// The GraphQL error codes and types (extensions.code, extensions.type) that
// decide a class. Linear's docs: a rate limit is RATELIMITED (HTTP 429 by
// linear.app/developers/rate-limiting); its SDK reads the types
// "ratelimited", "authentication error" and "forbidden". An issue that does
// not exist, or one the key may not see, fails the query with an error whose
// message begins "Entity not found".
const (
	codeRateLimited = "RATELIMITED"
	codeAuth        = "AUTHENTICATION_ERROR"
	codeForbidden   = "FORBIDDEN"
	typeRateLimited = "ratelimited"
	typeAuth        = "authentication error"
	typeForbidden   = "forbidden"
	entityNotFound  = "entity not found"
)

// issueQuery reads an issue by its key ($id: "ENG-123"): the fields a ticket
// keeps (labels: the first 50, Linear's default page).
const issueQuery = `query Issue($id: String!) { issue(id: $id) { identifier url title description state { name } ` +
	`priorityLabel labels { nodes { name } } parent { identifier title } creator { displayName } } }`

// viewerQuery asks whose key it is, keeping only the id: doctor's live check.
const viewerQuery = `query Viewer { viewer { id } }`

// Client reads issues from Linear with a personal API key.
type Client struct {
	Runner execx.Runner
	// TokenFile holds the personal API key alone on one line, in a file only
	// its owner can open (jira.ReadTokenFor).
	TokenFile string

	tokenWarned atomic.Bool
}

// WarnTokenFile reports whether a key file problem is to be a warning: true
// the first time it is asked, false after, as jira.Client.WarnTokenFile.
func (c *Client) WarnTokenFile() bool { return c.tokenWarned.CompareAndSwap(false, true) }

// request is the POST body: the query and its variables.
type request struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables,omitempty"`
}

// answer is a GraphQL answer: its data and its errors.
type answer struct {
	Data   json.RawMessage `json:"data"`
	Errors []gqlError      `json:"errors"`
}

// gqlError is one GraphQL error, as far as a class reads it.
type gqlError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code string `json:"code"`
		Type string `json:"type"`
	} `json:"extensions"`
}

// issueData is the data of the issue query.
type issueData struct {
	Issue *struct {
		Identifier  string  `json:"identifier"`
		URL         string  `json:"url"`
		Title       string  `json:"title"`
		Description *string `json:"description"`
		State       *struct {
			Name string `json:"name"`
		} `json:"state"`
		PriorityLabel string `json:"priorityLabel"`
		Labels        *struct {
			Nodes []struct {
				Name string `json:"name"`
			} `json:"nodes"`
		} `json:"labels"`
		Parent *struct {
			Identifier string `json:"identifier"`
			Title      string `json:"title"`
		} `json:"parent"`
		Creator *struct {
			DisplayName string `json:"displayName"`
		} `json:"creator"`
	} `json:"issue"`
}

// Ticket reads the issue key ("ENG-123") from Linear.
func (c *Client) Ticket(ctx context.Context, key string) (jira.Ticket, error) {
	if !jira.IsKey(key) {
		return jira.Ticket{}, fmt.Errorf("%q is not a Linear issue key", key)
	}
	data, err := c.post(ctx, request{Query: issueQuery, Variables: map[string]any{"id": key}}, "linear issue")
	if err != nil {
		return jira.Ticket{}, err
	}
	var d issueData
	if err := json.Unmarshal(data, &d); err != nil || d.Issue == nil {
		return jira.Ticket{}, jira.NewError(jira.ClassMalformed, 0, "Linear's answer is malformed: not an issue")
	}
	is := d.Issue
	t := jira.Ticket{Key: key, URL: issueURL(is.URL), Summary: is.Title}
	if jira.IsKey(is.Identifier) { // an issue moved to another team answers with its new key
		t.Key = is.Identifier
	}
	if is.State != nil {
		t.Status = is.State.Name
	}
	if p := strings.TrimSpace(is.PriorityLabel); !strings.EqualFold(p, noPriority) {
		t.Priority = p
	}
	if is.Labels != nil {
		for _, l := range is.Labels.Nodes {
			t.Labels = append(t.Labels, l.Name)
		}
	}
	if is.Parent != nil {
		t.ParentKey, t.ParentSummary = is.Parent.Identifier, is.Parent.Title
	}
	if is.Description != nil {
		t.Description = *is.Description
	}
	if is.Creator != nil {
		t.Reporter = is.Creator.DisplayName
	}
	return jira.Shape(t), nil
}

// Viewer asks Linear whether it takes the key (viewer { id }), keeping
// nothing of the answer: doctor's live check.
func (c *Client) Viewer(ctx context.Context) error {
	data, err := c.post(ctx, request{Query: viewerQuery}, "linear viewer")
	if err != nil {
		return err
	}
	var d struct {
		Viewer *struct {
			ID string `json:"id"`
		} `json:"viewer"`
	}
	if json.Unmarshal(data, &d) != nil || d.Viewer == nil || d.Viewer.ID == "" {
		return jira.NewError(jira.ClassMalformed, 0, "Linear's answer is malformed: no viewer")
	}
	return nil
}

// issueURL is an issue's URL as a ticket keeps it: an https link on
// linear.app with nothing curl's config, a heading or a line would break
// on; "" for any other.
func issueURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return ""
	}
	if host := strings.ToLower(u.Hostname()); host != "linear.app" && !strings.HasSuffix(host, ".linear.app") {
		return ""
	}
	return raw
}

// post runs one POST of req and returns the data of an answer without
// errors. An answer with any GraphQL error is a failure, a partial one
// included: the one query reads one issue, and a part of it is no ticket.
func (c *Client) post(ctx context.Context, req request, label string) (json.RawMessage, error) {
	key, err := jira.ReadTokenFor(Setting, c.TokenFile)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	conf, err := curlConfig(key, body)
	if err != nil {
		return nil, err
	}
	res, err := c.Runner.Run(ctx, execx.Cmd{
		Name: "curl", Args: []string{"--disable", "--config", "-"}, Stdin: conf,
		Timeout: MaxTime + 5*time.Second, Label: label, Quiet: true,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		exit, isExit := errors.AsType[*execx.ExitError](err)
		switch {
		case errors.Is(err, context.DeadlineExceeded), isExit && exit.Code == 28:
			return nil, jira.NewError(jira.ClassTimeout, 0, fmt.Sprintf("Linear did not answer within %s", MaxTime))
		case isExit:
			return nil, jira.NewError(jira.ClassUnreachable, exit.Code, fmt.Sprintf("Linear unreachable (curl exit %d)", exit.Code))
		}
		return nil, jira.NewError(jira.ClassUnreachable, 0, "Linear unreachable (curl did not run)")
	}
	if res.Truncated {
		return nil, jira.NewError(jira.ClassMalformed, 0, "Linear's answer is malformed: longer than curl's output may be")
	}
	status, out, ok := splitStatus(res.Stdout)
	if !ok {
		return nil, jira.NewError(jira.ClassMalformed, 0, "Linear's answer is malformed: curl wrote no status code after it")
	}
	var ans answer
	parsed := json.Unmarshal(out, &ans) == nil
	if parsed && len(ans.Errors) > 0 {
		return nil, classOf(status, ans.Errors)
	}
	switch {
	case status == http.StatusOK && parsed && len(ans.Data) > 0 && !bytes.Equal(ans.Data, []byte("null")):
		return ans.Data, nil
	case status == http.StatusOK:
		return nil, jira.NewError(jira.ClassMalformed, 0, "Linear's answer is malformed: no data and no error")
	}
	return nil, byStatus(status, "")
}

// classOf is the failure of an answer with GraphQL errors (HTTP status
// status), decided by the first error whose code or type names a class
// (extensions.code first: RATELIMITED, AUTHENTICATION_ERROR, FORBIDDEN;
// then Linear's types), then by an error whose message says no entity was
// found, then by the HTTP status. A rate limit is ClassStatus with code 429,
// which the factory counts as Linear not answering (it waits), whatever
// status the answer came with. The message names the code, never the
// error's text.
func classOf(status int, errs []gqlError) error {
	for _, e := range errs {
		code, typ := e.Extensions.Code, strings.ToLower(e.Extensions.Type)
		switch {
		case code == codeRateLimited || typ == typeRateLimited:
			return jira.NewError(jira.ClassStatus, http.StatusTooManyRequests,
				fmt.Sprintf("Linear asks to wait: rate limited (%s, HTTP %d)", codeRateLimited, status))
		case code == codeAuth || typ == typeAuth:
			return jira.NewError(jira.ClassUnauthorized, status,
				fmt.Sprintf("Linear refused the API key (%s, HTTP %d): check %s", codeAuth, status, Setting))
		case code == codeForbidden || typ == typeForbidden:
			return jira.NewError(jira.ClassForbidden, status, fmt.Sprintf("Linear refused the API key (%s, HTTP %d)", codeForbidden, status))
		}
	}
	for _, e := range errs {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.Message)), entityNotFound) {
			return jira.NewError(jira.ClassNotFound, status,
				fmt.Sprintf("Linear has no such issue, or the API key cannot see it (HTTP %d)", status))
		}
	}
	return byStatus(status, codeWord(errs[0].Extensions.Code))
}

// byStatus is the failure of an answer by its HTTP status alone, code the
// GraphQL error code it came with ("" for none): 401 unauthorized, 403
// forbidden, 404 not found, 200 with an error malformed (no issue), any
// other ClassStatus.
func byStatus(status int, code string) error {
	with := ""
	if code != "" {
		with = code + ", "
	}
	switch status {
	case http.StatusOK:
		return jira.NewError(jira.ClassMalformed, 0, fmt.Sprintf("Linear's answer is malformed: an error (%sHTTP 200) and no issue", with))
	case http.StatusUnauthorized:
		return jira.NewError(jira.ClassUnauthorized, status, fmt.Sprintf("Linear refused the API key (%sHTTP 401): check %s", with, Setting))
	case http.StatusForbidden:
		return jira.NewError(jira.ClassForbidden, status, fmt.Sprintf("Linear refused the API key (%sHTTP 403)", with))
	case http.StatusNotFound:
		return jira.NewError(jira.ClassNotFound, status, fmt.Sprintf("Linear has no such issue, or the API key cannot see it (%sHTTP 404)", with))
	}
	return jira.NewError(jira.ClassStatus, status, fmt.Sprintf("Linear answered %sHTTP %d", with, status))
}

// codeShape is a GraphQL error code a message may name: upper-case words
// and underscores, bounded. Any other code is left out (it is the answer's).
var codeShape = regexp.MustCompile(`^[A-Z][A-Z_]{0,39}$`)

// codeWord is code when a message may name it, else "".
func codeWord(code string) string {
	if codeShape.MatchString(code) {
		return code
	}
	return ""
}

// curlConfig is what curl reads with --config -: HTTPS only, no URL
// globbing, no redirect followed, the time bound, the endpoint, JSON both
// ways, the key as the Authorization header (no Bearer: a personal key), the
// POST body as given (data-raw: an @ in it reads no file) and the status code
// after the body on a line of its own.
func curlConfig(key string, body []byte) ([]byte, error) {
	auth, err := quote("Authorization: " + key)
	if err != nil {
		return nil, errors.New(Setting + " holds a control character") // ReadTokenFor refuses one first
	}
	data, err := quote(string(body))
	if err != nil {
		return nil, errors.New("the Linear query holds a control character")
	}
	var b bytes.Buffer
	b.WriteString("silent\nshow-error\nproto = \"=https\"\ngloboff\n")
	fmt.Fprintf(&b, "max-time = %s\n", strconv.FormatFloat(MaxTime.Seconds(), 'f', -1, 64))
	b.WriteString("url = \"" + Endpoint + "\"\n")
	b.WriteString("header = \"Accept: application/json\"\n")
	b.WriteString("header = \"Content-Type: application/json\"\n")
	b.WriteString("header = " + auth + "\n")
	b.WriteString("data-raw = " + data + "\n")
	b.WriteString("write-out = \"\\n%{http_code}\"\n")
	return b.Bytes(), nil
}

// quote double-quotes s for curl's config: a backslash and a quote escaped;
// a control character, which curl's config cannot carry, refused.
func quote(s string) (string, error) {
	if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return "", errors.New("holds a control character")
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`, nil
}

// splitStatus cuts curl's output into the body and the status code that
// --write-out put on its last line.
func splitStatus(out []byte) (int, []byte, bool) {
	body, last, ok := bytes.CutLast(out, []byte("\n"))
	if !ok {
		return 0, nil, false
	}
	code, err := strconv.Atoi(string(bytes.TrimSpace(last)))
	if err != nil || code < 100 || code > 599 {
		return 0, nil, false
	}
	return code, body, true
}
