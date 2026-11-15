package linear

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/jira"
)

const testKey = "lin_api_0123456789abcdefTESTKEY"

// answering is Linear behind a fake curl: it answers status with body, and
// records the commands curl was run with.
func answering(t *testing.T, status, body string) (*Client, *execx.Fake) {
	t.Helper()
	return withRule(t, execx.Rule{Prefix: []string{"curl"}, Result: execx.Result{Stdout: []byte(body + "\n" + status)}})
}

func withRule(t *testing.T, rule execx.Rule) (*Client, *execx.Fake) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "linear.key")
	if err := os.WriteFile(file, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &execx.Fake{Rules: []execx.Rule{rule}}
	return &Client{Runner: fake, TokenFile: file}, fake
}

// issueAnswer is what the issue query answers for ENG-123, cut down: the
// fields a ticket keeps, and fields it never keeps (an assignee, comments).
const issueAnswer = `{"data":{"issue":{
  "identifier": "ENG-123",
  "url": "https://linear.app/example/issue/ENG-123/let-referrers-pick-a-payout-method",
  "title": "Let referrers pick a payout method",
  "description": "Referrers choose PayPal or a gift card.\n\nThe default stays a gift card.",
  "state": {"name": "In Progress"},
  "priorityLabel": "High",
  "labels": {"nodes": [{"name": "Feature"}, {"name": "payouts"}]},
  "parent": {"identifier": "ENG-100", "title": "Payouts"},
  "creator": {"displayName": "Rev Ann", "email": "rev-ann@example.com"},
  "assignee": {"displayName": "Alice Example"},
  "comments": {"nodes": [{"body": "Ship it after the release"}]}
}}}`

// An issue reads as a ticket: its key, its URL, its title as the summary,
// its state's name as the status, no type, its priority, labels and parent,
// its description, and its creator as the reporter (never in ticket.md).
// ticket.md has the heading of the key and the URL and Jira's sections. An
// issue with no description, no labels, no parent and no priority says
// "(empty)" for the description and has no Priority, Labels or Parent
// section; a long description is cut as Jira's is, with a line saying how
// much was kept.
func TestALinearIssueReadsAsATicket(t *testing.T) {
	c, _ := answering(t, "200", issueAnswer)
	tk, err := c.Ticket(t.Context(), "ENG-123")
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://linear.app/example/issue/ENG-123/let-referrers-pick-a-payout-method"
	if tk.Key != "ENG-123" || tk.URL != url || tk.Summary != "Let referrers pick a payout method" || tk.Status != "In Progress" ||
		tk.Type != "" || tk.Priority != "High" || !slices.Equal(tk.Labels, []string{"Feature", "payouts"}) ||
		tk.ParentKey != "ENG-100" || tk.ParentSummary != "Payouts" || tk.Reporter != "Rev Ann" || len(tk.Fields) != 0 ||
		tk.Description != "Referrers choose PayPal or a gift card.\n\nThe default stays a gift card." || tk.DescriptionBytes != len(tk.Description) {
		t.Errorf("ticket = %+v", tk)
	}
	md := string(tk.Markdown())
	if !strings.HasPrefix(md, "# ENG-123 "+url+"\n") {
		t.Errorf("ticket.md does not open with the key and the URL:\n%s", md)
	}
	for _, want := range []string{
		"\n## Summary\n\nLet referrers pick a payout method\n",
		"\n## Status\n\nIn Progress\n",
		"\n## Priority\n\nHigh\n",
		"\n## Labels\n\nFeature, payouts\n",
		"\n## Parent\n\nENG-100: Payouts\n",
		"\n## Description\n\nReferrers choose PayPal or a gift card.\n\nThe default stays a gift card.\n",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("ticket.md lacks %q:\n%s", want, md)
		}
	}
	for _, gone := range []string{"Issue type", "Rev Ann", "rev-ann", "Alice", "Ship it"} {
		if strings.Contains(md, gone) {
			t.Errorf("ticket.md carries %q:\n%s", gone, md)
		}
	}

	t.Run("an issue with nothing but a title", func(t *testing.T) {
		bare := `{"data":{"issue":{"identifier":"ENG-124","url":"https://linear.app/example/issue/ENG-124/x","title":"Tidy the export",` +
			`"description":null,"state":{"name":"Todo"},"priorityLabel":"No priority","labels":{"nodes":[]},"parent":null,"creator":null}}}`
		c, _ := answering(t, "200", bare)
		tk, err := c.Ticket(t.Context(), "ENG-124")
		if err != nil {
			t.Fatal(err)
		}
		if tk.Priority != "" || len(tk.Labels) != 0 || tk.ParentKey != "" || tk.Description != "" || tk.Reporter != "" {
			t.Errorf("ticket = %+v, want no priority, labels, parent, description or reporter", tk)
		}
		md := string(tk.Markdown())
		if !strings.Contains(md, "\n## Description\n\n(empty)\n") {
			t.Errorf("ticket.md does not say the description is empty:\n%s", md)
		}
		for _, gone := range []string{"## Priority", "## Labels", "## Parent", "No priority"} {
			if strings.Contains(md, gone) {
				t.Errorf("ticket.md has %q:\n%s", gone, md)
			}
		}
	})

	t.Run("a long description", func(t *testing.T) {
		desc := "x" + strings.Repeat("Заявка ", 4000) // 52,000 bytes trimmed, byte 20,000 inside a letter
		body, _ := json.Marshal(map[string]any{"data": map[string]any{"issue": map[string]any{
			"identifier": "ENG-123", "url": url, "title": "Long", "description": desc, "priorityLabel": "Low"}}})
		c, _ := answering(t, "200", string(body))
		tk, err := c.Ticket(t.Context(), "ENG-123")
		if err != nil {
			t.Fatal(err)
		}
		if n := len(tk.Description); n != jira.MaxDescription-1 || !utf8.ValidString(tk.Description) || tk.DescriptionBytes != len(strings.TrimSpace(desc)) {
			t.Errorf("description kept %d of %d bytes (valid UTF-8 %v), want %d", n, tk.DescriptionBytes, utf8.ValidString(tk.Description), jira.MaxDescription-1)
		}
		if md := string(tk.Markdown()); !strings.Contains(md, "(cut: the first 19999 of 52000 bytes)") {
			t.Errorf("ticket.md does not say how much it kept:\n%s", md[max(len(md)-200, 0):])
		}
	})

	t.Run("text on one line, a long name cut, a URL off linear.app left out", func(t *testing.T) {
		body, _ := json.Marshal(map[string]any{"data": map[string]any{"issue": map[string]any{
			"identifier": "ENG-123", "url": "https://evil.example.com/ENG-123", "title": "Two\nlines\u0007",
			"labels":  map[string]any{"nodes": []map[string]string{{"name": " "}, {"name": "Bug\n"}}},
			"parent":  map[string]string{"identifier": "not a key", "title": "Payouts"},
			"creator": map[string]string{"displayName": strings.Repeat("ü", jira.MaxReporter)}}}})
		c, _ := answering(t, "200", string(body))
		tk, err := c.Ticket(t.Context(), "ENG-123")
		if err != nil {
			t.Fatal(err)
		}
		if tk.Summary != "Two lines" || !slices.Equal(tk.Labels, []string{"Bug"}) || tk.ParentKey != "" || tk.URL != "" ||
			len(tk.Reporter) > jira.MaxReporter || !utf8.ValidString(tk.Reporter) {
			t.Errorf("ticket = %+v", tk)
		}
		if md := string(tk.Markdown()); !strings.HasPrefix(md, "# ENG-123\n") {
			t.Errorf("a ticket with no URL opens with %q", strings.SplitN(md, "\n", 2)[0])
		}
	})
}

// curl runs with a fixed argv that names no key, and no environment of its
// own: --disable first (no ~/.curlrc), then the config on stdin, which is
// exactly these directives: quiet but for errors, HTTPS only, no URL
// globbing, the time bound, Linear's endpoint, JSON both ways, the personal
// API key as the Authorization header with no Bearer, the POST body as raw
// data, and the status code after the body. The body parses back to the
// query with the issue's key as its $id variable, never in the query's
// text. A key that is not one never reaches curl.
func TestTheLinearKeyGoesToCurlOnStdinOnly(t *testing.T) {
	c, fake := answering(t, "200", issueAnswer)
	if _, err := c.Ticket(t.Context(), "ENG-123"); err != nil {
		t.Fatal(err)
	}
	calls := fake.CallsWithPrefix("curl")
	if len(calls) != 1 {
		t.Fatalf("curl calls = %d, want 1", len(calls))
	}
	cmd := calls[0]
	if want := []string{"--disable", "--config", "-"}; !slices.Equal(cmd.Args, want) {
		t.Errorf("argv = %q, want %q", cmd.Args, want)
	}
	if s := cmd.String(); strings.Contains(s, testKey) || len(cmd.Env) != 0 {
		t.Errorf("the command %q (env %v) carries the key or an environment", s, cmd.Env)
	}
	lines := strings.Split(strings.TrimSuffix(string(cmd.Stdin), "\n"), "\n")
	var data string
	for i, l := range lines {
		if v, ok := strings.CutPrefix(l, "data-raw = "); ok {
			data = v
			lines[i] = "data-raw = <body>"
		}
	}
	want := []string{
		`silent`,
		`show-error`,
		`proto = "=https"`,
		`globoff`,
		`max-time = 20`,
		`url = "https://api.linear.app/graphql"`,
		`header = "Accept: application/json"`,
		`header = "Content-Type: application/json"`,
		`header = "Authorization: ` + testKey + `"`,
		`data-raw = <body>`,
		`write-out = "\n%{http_code}"`,
	}
	if !slices.Equal(lines, want) {
		t.Errorf("curl's config:\n%s\nwant exactly:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if strings.Contains(string(cmd.Stdin), "Bearer") {
		t.Errorf("the key goes with Bearer:\n%s", cmd.Stdin)
	}
	body := unquote(t, data)
	var got struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("the POST body %q: %v", body, err)
	}
	exact, _ := json.Marshal(map[string]any{"query": issueQuery, "variables": map[string]string{"id": "ENG-123"}})
	if body != string(exact) || got.Variables["id"] != "ENG-123" || strings.Contains(got.Query, "ENG-123") ||
		!strings.Contains(got.Query, "issue(id: $id)") {
		t.Errorf("the POST body is %s, want exactly %s: the key as $id, never in the query", body, exact)
	}
	if cmd.Timeout <= MaxTime || !cmd.Quiet || cmd.Mutates {
		t.Errorf("cmd = timeout %s, quiet %v, mutates %v: want a read past curl's own bound, reported by its caller", cmd.Timeout, cmd.Quiet, cmd.Mutates)
	}
	for _, bad := range []string{"", "ENG-", "eng 1", `ENG-1"}`, "ENG-1) { viewer { id } }", "-1", "ENG-1a"} {
		if _, err := c.Ticket(t.Context(), bad); err == nil {
			t.Errorf("key %q: no error", bad)
		}
	}
	if n := len(fake.CallsWithPrefix("curl")); n != 1 {
		t.Errorf("curl ran %d times, want once: a bad key must not reach it", n)
	}
}

// unquote reads a double-quoted string of curl's config back: \\ and \"
// are a backslash and a quote.
func unquote(t *testing.T, s string) string {
	t.Helper()
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		t.Fatalf("%q is not quoted", s)
	}
	var b strings.Builder
	for i := 1; i < len(s)-1; i++ {
		if s[i] == '\\' && i+1 < len(s)-1 {
			i++
		} else if s[i] == '"' {
			t.Fatalf("an unescaped quote in %q", s)
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// A failure is a *jira.Error of Jira's classes, decided by the answer's
// GraphQL error code first, whatever the HTTP status: RATELIMITED (with 400,
// 200 or 429) is ClassStatus 429, which the factory takes as Linear not
// answering; AUTHENTICATION_ERROR is unauthorized; FORBIDDEN forbidden; an
// error saying no entity was found is not_found. Then the status: 401, 403,
// 404, a 5xx; a timeout, an unreachable host, an answer that is not one. No
// message holds the answer's body or the key; a key file's names the file.
func TestLinearAnswersTakeJirasClasses(t *testing.T) {
	gql := func(code, typ, message string) string {
		b, _ := json.Marshal(map[string]any{"data": nil, "errors": []map[string]any{{"message": message,
			"extensions": map[string]string{"code": code, "type": typ, "userPresentableMessage": "Payouts secret"}}}})
		return string(b)
	}
	for _, tc := range []struct {
		name  string
		rule  execx.Rule
		class string
		code  int
		says  string
	}{
		{"rate limit with 400", answer400(gql("RATELIMITED", "ratelimited", "Rate limit exceeded: Payouts secret")), jira.ClassStatus, 429, "rate limited"},
		{"rate limit with 200", answerWith("200", gql("RATELIMITED", "", "Payouts secret")), jira.ClassStatus, 429, "HTTP 200"},
		{"rate limit with 429", answerWith("429", gql("RATELIMITED", "", "Payouts secret")), jira.ClassStatus, 429, "HTTP 429"},
		{"rate limit by its type", answer400(gql("", "Ratelimited", "Payouts secret")), jira.ClassStatus, 429, "rate limited"},
		{"429 alone", answerWith("429", "Payouts secret"), jira.ClassStatus, 429, "HTTP 429"},
		{"authentication with 400", answer400(gql("AUTHENTICATION_ERROR", "authentication error", "Payouts secret")), jira.ClassUnauthorized, 400, "AUTHENTICATION_ERROR"},
		{"authentication with 200", answerWith("200", gql("AUTHENTICATION_ERROR", "", "Payouts secret")), jira.ClassUnauthorized, 200, "linear.token_file"},
		{"401 alone", answerWith("401", "<html>Payouts secret</html>"), jira.ClassUnauthorized, 401, "HTTP 401"},
		{"forbidden", answer400(gql("FORBIDDEN", "forbidden", "Payouts secret")), jira.ClassForbidden, 400, "FORBIDDEN"},
		{"403 alone", answerWith("403", "Payouts secret"), jira.ClassForbidden, 403, "HTTP 403"},
		{"no such issue with 200", answerWith("200", gql("INPUT_ERROR", "invalid input", "Entity not found: Issue - Payouts secret")), jira.ClassNotFound, 200, "no such issue"},
		{"no such issue with 400", answer400(gql("INPUT_ERROR", "invalid input", "Entity not found: Issue")), jira.ClassNotFound, 400, "no such issue"},
		{"another input error", answer400(gql("INPUT_ERROR", "invalid input", "Argument Validation Error: Payouts secret")), jira.ClassStatus, 400, "INPUT_ERROR, HTTP 400"},
		{"an odd code is left out", answer400(gql("Payouts secret", "", "Payouts secret")), jira.ClassStatus, 400, "HTTP 400"},
		{"500", answerWith("500", gql("INTERNAL_ERROR", "internal error", "Payouts secret")), jira.ClassStatus, 500, "HTTP 500"},
		{"502 alone", answerWith("502", "<html>Payouts secret</html>"), jira.ClassStatus, 502, "HTTP 502"},
		{"timeout", execx.Rule{Result: execx.Result{Code: 28, Stderr: []byte("curl: (28) Operation timed out")}}, jira.ClassTimeout, 0, "20s"},
		{"deadline", execx.Rule{Err: &execx.RunError{Err: context.DeadlineExceeded}}, jira.ClassTimeout, 0, "20s"},
		{"unreachable", execx.Rule{Result: execx.Result{Code: 6, Stderr: []byte("curl: (6) Could not resolve host: api.linear.app")}}, jira.ClassUnreachable, 6, "curl exit 6"},
		{"bad json", answerWith("200", "Payouts secret <b>"), jira.ClassMalformed, 0, "malformed"},
		{"no data", answerWith("200", `{"data":null}`), jira.ClassMalformed, 0, "malformed"},
		{"no issue", answerWith("200", `{"data":{"issue":null}}`), jira.ClassMalformed, 0, "malformed"},
		{"another error with 200", answerWith("200", gql("GRAPHQL_VALIDATION_FAILED", "graphql error", "Payouts secret")), jira.ClassMalformed, 0, "GRAPHQL_VALIDATION_FAILED"},
		{"no status", execx.Rule{Result: execx.Result{Stdout: []byte(issueAnswer)}}, jira.ClassMalformed, 0, "malformed"},
		{"truncated", execx.Rule{Result: execx.Result{Stdout: []byte(issueAnswer + "\n200"), Truncated: true}}, jira.ClassMalformed, 0, "malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.rule.Prefix = []string{"curl"}
			c, _ := withRule(t, tc.rule)
			_, err := c.Ticket(t.Context(), "ENG-123")
			je, ok := errors.AsType[*jira.Error](err)
			if !ok || je.Class != tc.class || je.Code != tc.code {
				t.Fatalf("err = %v (%+v), want class %s, code %d", err, je, tc.class, tc.code)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.says) || !strings.Contains(msg, "Linear") {
				t.Errorf("%q does not say %q, naming Linear", msg, tc.says)
			}
			for _, leak := range []string{"Payouts", "secret", "Entity", "Could not resolve", "timed out", testKey, "ENG-123"} {
				if strings.Contains(msg, leak) {
					t.Errorf("%q carries %q", msg, leak)
				}
			}
		})
	}

	t.Run("the key file", func(t *testing.T) {
		dir := t.TempDir()
		open := filepath.Join(dir, "open.key")
		if err := os.WriteFile(open, []byte(testKey), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(open, 0o644); err != nil {
			t.Fatal(err)
		}
		for file, want := range map[string]string{filepath.Join(dir, "missing.key"): "does not exist", open: "chmod 600", "": "is not set"} {
			c, fake := answering(t, "200", issueAnswer)
			c.TokenFile = file
			_, err := c.Ticket(t.Context(), "ENG-123")
			je, ok := errors.AsType[*jira.Error](err)
			if !ok || je.Class != jira.ClassTokenFile || je.File != file || !strings.Contains(err.Error(), "linear.token_file") ||
				!strings.Contains(err.Error(), want) || strings.Contains(err.Error(), testKey) || strings.HasPrefix(err.Error(), "jira.") {
				t.Errorf("%q: err = %v, want a token_file error of linear.token_file saying %q", file, err, want)
			}
			if want == "does not exist" && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a missing key file does not wrap fs.ErrNotExist: %v", err)
			}
			if n := len(fake.CallsWithPrefix("curl")); n != 0 {
				t.Errorf("%q: curl ran %d times", file, n)
			}
		}
	})
}

func answerWith(status, body string) execx.Rule {
	return execx.Rule{Result: execx.Result{Stdout: []byte(body + "\n" + status)}}
}

func answer400(body string) execx.Rule { return answerWith("400", body) }

// Viewer asks Linear whether it takes the key (doctor's live check, viewer
// { id }) the same way, and keeps nothing of the answer; a refusal is a
// class, as a ticket's is.
func TestViewerChecksTheKey(t *testing.T) {
	c, fake := answering(t, "200", `{"data":{"viewer":{"id":"a1b2","name":"Alice Example"}}}`)
	if err := c.Viewer(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := fake.CallsWithPrefix("curl")
	if len(calls) != 1 || !strings.Contains(string(calls[0].Stdin), `viewer { id }`) ||
		!strings.Contains(string(calls[0].Stdin), `header = "Authorization: `+testKey+`"`) {
		t.Fatalf("curl calls = %+v", calls)
	}
	c, _ = answering(t, "400", `{"errors":[{"message":"Authentication required, not authenticated","extensions":{"code":"AUTHENTICATION_ERROR"}}]}`)
	err := c.Viewer(t.Context())
	if je, ok := errors.AsType[*jira.Error](err); !ok || je.Class != jira.ClassUnauthorized || strings.Contains(err.Error(), "not authenticated") {
		t.Errorf("a refused key: err = %v", err)
	}
}
