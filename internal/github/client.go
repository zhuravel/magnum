// Package github is magnum's GitHub access layer. Every call is a `gh api`
// subprocess run through execx.Runner, so the identity is chosen by the
// client's env (GH_CONFIG_DIR per identity), tests script gh with execx.Fake
// and --dry-run turns writes into no-ops.
//
// Reads use GraphQL (`gh api graphql --input -`): the per-owner Radar poll
// (a user or an organization) and the CIStates of its pull requests' heads,
// batched Details, ConfirmStates for PRs that left the OPEN list,
// ReviewsWithMarker for verification, and Reviews and ReviewThreads for the
// whole conversation of one pull request. A Radar page or CIStates call
// GitHub could not answer in time is asked again once at half the size
// (retrySmaller). REST is used
// where only REST carries the data (ReviewREST: the "[bot]"-suffixed author
// login; Compare, CompareFiles and ComparePush: the size, the patches and
// the merge commits of an arbitrary base...head range; FileAt: the raw
// content of a file at a ref, a response that is bytes and not JSON) and
// for writes (DismissReview).
//
// GraphQL partial errors are tolerated only for NOT_FOUND paths, which the
// batched calls report as missing numbers; any other error fails the whole
// call, so a half-read poll never looks like closed pull requests. Failures
// that reached GitHub come back as *APIError, which matches ErrNotFound,
// ErrUnauthorized, ErrForbidden and ErrRateLimited through errors.Is.
//
// Every command carries --hostname github.com, so an inherited GH_HOST can
// never send a call (or an identity's token) to another server. Client.Reauth
// lets the caller refresh an identity's credentials after a 401.
package github

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// Client runs gh as one identity. The zero value is unusable; set Run.
type Client struct {
	// Run executes gh. Required.
	Run execx.Runner
	// Env overlays gh's environment, e.g. GH_CONFIG_DIR for an identity.
	// It wins over the defaults (GH_PROMPT_DISABLED=1, GH_NO_UPDATE_NOTIFIER=1).
	Env map[string]string
	// Dir is gh's working directory ("" = inherit).
	Dir string
	// Reauth, when set, runs once after a call fails with ErrUnauthorized
	// (the identity's token was revoked or expired); the call is then retried
	// once. A 401 means GitHub applied nothing, so retrying a write is safe.
	// If Reauth fails the call returns the unauthorized error together with
	// Reauth's error. It may be called from several goroutines at once.
	Reauth func(ctx context.Context) error
	// Meter, when set, hears of every gh api command the client runs, right
	// after it returned, on the caller's goroutine: a GraphQL call with the
	// rate limit GitHub answered (its cost), a REST call as one request
	// (meter.go). It must return at once and never call GitHub; a Meter that
	// panics fails no call. Set it before the client's first call.
	Meter func(Call)

	// last is the rate-limit reading to keep of every GraphQL call of this
	// client (RateLimit.Tighter; observe).
	mu   sync.Mutex
	last RateLimit
	// now is the clock the readings are judged by (nil: time.Now): one whose
	// window ended is ignored.
	now func() time.Time

	// Radar page sizes; zero means 100. Tests shrink them to match fixtures.
	repoPage, prPage int
}

// WithEnv is a client that runs gh as c does with env laid over c's Env:
// the daemon's client of one batch of Actions calls over a token minted
// for it (GH_TOKEN, which gh answers with before GH_CONFIG_DIR's
// hosts.yml). It keeps c's Run, Dir and Meter (the calls count against the
// identity's budget) and has no Reauth: a 401 of that token is no reason to
// refresh the identity's own. c is not changed.
func (c *Client) WithEnv(env map[string]string) *Client {
	out := &Client{Run: c.Run, Env: maps.Clone(c.Env), Dir: c.Dir, Meter: c.Meter, now: c.now, repoPage: c.repoPage, prPage: c.prPage}
	if out.Env == nil {
		out.Env = map[string]string{}
	}
	maps.Copy(out.Env, env)
	return out
}

// RateLimit is GitHub's GraphQL rateLimit{} block.
type RateLimit struct {
	Limit     int
	Cost      int // points the call(s) cost
	Remaining int
	Used      int
	ResetAt   time.Time
}

// Tighter reports whether r is the reading to keep over o, the one kept so
// far, at now. A reading whose window has ended (its reset at or before
// now) never is, and any live reading is over one whose window ended (or
// none). Of two live readings the one with less left is, whatever their
// resets say (of equal remaining the later reset): one login can show two
// windows at once. On 2026-10-21 at 11:14Z the radar read 44 points with
// reset 11:28:11Z while a call a second before had read 3,838 with reset
// 11:29:16Z, and GitHub's rate_limit endpoint gave a third reset; a
// comparison of resets kept the 3,838, and GitHub refused the next work.
func (r RateLimit) Tighter(o RateLimit, now time.Time) bool {
	switch {
	case !r.ResetAt.After(now):
		return false
	case !o.ResetAt.After(now):
		return true
	case r.Remaining != o.Remaining:
		return r.Remaining < o.Remaining
	}
	return r.ResetAt.After(o.ResetAt)
}

// clock is the time readings are judged by.
func (c *Client) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// observe keeps r as the client's reading when it is the one to keep.
func (c *Client) observe(r RateLimit) {
	now := c.clock()
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Tighter(c.last, now) {
		c.last = r
	}
}

// Errors matched by *APIError through errors.Is.
var (
	ErrNotFound     = errors.New("github: not found")
	ErrUnauthorized = errors.New("github: unauthorized")
	ErrForbidden    = errors.New("github: forbidden")
	ErrRateLimited  = errors.New("github: rate limited")
)

// ErrAnswerTooLarge is a GraphQL answer longer than the execx.MaxOutput a
// call keeps of gh's stdout: it came back cut, and reading the rest needs a
// smaller question (fewer nodes on a page).
var ErrAnswerTooLarge = fmt.Errorf("github: the answer passed the %d MiB a call keeps", execx.MaxOutput>>20)

// GraphQLError is one entry of a GraphQL response's "errors" array.
type GraphQLError struct {
	Type    string   // NOT_FOUND, FORBIDDEN, RATE_LIMIT, ...; "" for validation errors
	Message string   //
	Path    []string // e.g. ["repository", "p123"]
}

// UnmarshalJSON accepts GitHub's mixed string/number paths.
func (g *GraphQLError) UnmarshalJSON(b []byte) error {
	var raw struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Path    []any  `json:"path"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	g.Type, g.Message, g.Path = raw.Type, raw.Message, nil
	for _, p := range raw.Path {
		g.Path = append(g.Path, fmt.Sprint(p))
	}
	return nil
}

// APIError is a failure GitHub reported: an HTTP status from gh, a REST error
// body, or GraphQL errors.
type APIError struct {
	Op      string         // what magnum was doing ("details talkable/talkable")
	Status  int            // HTTP status when known, else 0
	Message string         // REST message or gh's stderr line
	Errors  []GraphQLError // GraphQL errors, if any
	// Details are the entries of a REST error body's "errors" array (a
	// string as it is, an object as its field and message), e.g. "Can not
	// approve your own pull request" under the message "Unprocessable
	// Entity".
	Details []string
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("github")
	if e.Op != "" {
		b.WriteString(" " + e.Op)
	}
	if e.Status != 0 {
		fmt.Fprintf(&b, " (HTTP %d)", e.Status)
	}
	msgs := []string{}
	if e.Message != "" {
		msgs = append(msgs, e.Message)
	}
	msgs = append(msgs, e.Details...)
	for _, g := range e.Errors {
		m := g.Message
		if g.Type != "" {
			m = g.Type + ": " + m
		}
		msgs = append(msgs, m)
	}
	if len(msgs) > 0 {
		b.WriteString(": " + strings.Join(msgs, "; "))
	}
	return execx.Redact(b.String())
}

// Is maps the error onto the package sentinels.
func (e *APIError) Is(target error) bool {
	switch target {
	case ErrRateLimited:
		return e.rateLimited()
	case ErrNotFound:
		if e.Status == 404 {
			return true
		}
		return len(e.Errors) > 0 && e.allErrors("NOT_FOUND")
	case ErrUnauthorized:
		return e.Status == 401
	case ErrForbidden:
		return !e.rateLimited() && (e.Status == 403 || e.anyError("FORBIDDEN"))
	}
	return false
}

// rateLimited reports whether GitHub refused the call for its rate limit:
// HTTP 429, a 403 that says so, or a GraphQL error of type RATE_LIMIT, the
// one GitHub sends ("RATE_LIMIT: API rate limit already exceeded for user
// ID ..."), or RATE_LIMITED.
func (e *APIError) rateLimited() bool {
	if e.Status == 429 || e.anyError("RATE_LIMIT") || e.anyError("RATE_LIMITED") {
		return true
	}
	return e.Status == 403 && strings.Contains(strings.ToLower(e.Message), "rate limit")
}

func (e *APIError) anyError(typ string) bool {
	for _, g := range e.Errors {
		if g.Type == typ {
			return true
		}
	}
	return false
}

func (e *APIError) allErrors(typ string) bool {
	for _, g := range e.Errors {
		if g.Type != typ {
			return false
		}
	}
	return true
}

var ghDefaults = map[string]string{"GH_PROMPT_DISABLED": "1", "GH_NO_UPDATE_NOTIFIER": "1"}

// betweenKey carries the function WithBetweenCalls puts into a context.
type betweenKey struct{}

// WithBetweenCalls returns ctx carrying fn, which the client runs before
// every gh command it makes with that context (BetweenCalls), on the
// caller's goroutine: the daemon's poll answers the requests a CLI queued
// meanwhile, so one waits for a single GitHub call, not the whole poll. fn
// gets no context: it must not make its calls with this one.
func WithBetweenCalls(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, betweenKey{}, fn)
}

// BetweenCalls runs the function WithBetweenCalls put into ctx, if any. The
// client calls it before each gh command; a fake GitHub can do the same.
func BetweenCalls(ctx context.Context) {
	if fn, ok := ctx.Value(betweenKey{}).(func()); ok && fn != nil {
		fn()
	}
}

// gh runs one gh command with the client's env and directory, after
// BetweenCalls; expected (nil = none) picks the failed exits that are
// answers (execx.Cmd.Expected).
func (c *Client) gh(ctx context.Context, label string, args []string, stdin []byte, mutates bool, expected func(execx.Result) bool) (execx.Result, error) {
	return c.ghCmd(ctx, execx.Cmd{Args: args, Stdin: stdin, Mutates: mutates, Label: "gh " + label, Expected: expected})
}

// ghCmd runs cmd as gh with the client's env and directory, after
// BetweenCalls: gh's name, the directory and the env are the client's.
func (c *Client) ghCmd(ctx context.Context, cmd execx.Cmd) (execx.Result, error) {
	if c.Run == nil {
		return execx.Result{}, errors.New("github: Client.Run is nil")
	}
	BetweenCalls(ctx)
	env := maps.Clone(ghDefaults)
	maps.Copy(env, c.Env)
	cmd.Name, cmd.Dir, cmd.Env = "gh", c.Dir, env
	return c.Run.Run(ctx, cmd)
}

// rateLimitJSON is the shape of rateLimit{limit cost remaining used resetAt}.
type rateLimitJSON struct {
	Limit     int       `json:"limit"`
	Cost      int       `json:"cost"`
	Remaining int       `json:"remaining"`
	Used      int       `json:"used"`
	ResetAt   time.Time `json:"resetAt"`
}

// rateLimitFields is the selection every query carries.
const rateLimitFields = "rateLimit { limit cost remaining used resetAt }"

// ghHost pins every API command to github.com whatever GH_HOST says.
var ghHost = []string{"--hostname", "github.com"}

// reauthorize runs Reauth after a 401. It reports whether the caller should
// retry; when Reauth itself fails it returns err together with Reauth's error.
func (c *Client) reauthorize(ctx context.Context, err error) (retry bool, out error) {
	if err == nil || c.Reauth == nil || !errors.Is(err, ErrUnauthorized) {
		return false, err
	}
	if rerr := c.Reauth(ctx); rerr != nil {
		return false, fmt.Errorf("%w; reauth: %w", err, rerr)
	}
	return true, nil
}

// graphql runs one query, decodes "data" into out and returns the call's
// rate limit plus the NOT_FOUND errors (their paths are null in data) for the
// caller to map. Any other GraphQL error, or a null data, fails the call.
// After a 401 it calls Reauth and runs the query once more.
func (c *Client) graphql(ctx context.Context, op, query string, vars map[string]any, out any) (RateLimit, []GraphQLError, error) {
	rate, notFound, err := c.graphqlOnce(ctx, op, query, vars, out)
	retry, err := c.reauthorize(ctx, err)
	if retry {
		return c.graphqlOnce(ctx, op, query, vars, out)
	}
	if err != nil {
		return RateLimit{}, nil, err
	}
	return rate, notFound, nil
}

func (c *Client) graphqlOnce(ctx context.Context, op, query string, vars map[string]any, out any) (_ RateLimit, _ []GraphQLError, err error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return RateLimit{}, nil, fmt.Errorf("github %s: encode request: %w", op, err)
	}
	args := append([]string{"api", "graphql"}, ghHost...)
	args = append(args, "--input", "-")
	res, runErr := c.gh(ctx, op, args, body, false, nil)
	var rate RateLimit            // what the meter hears: the answer's rate limit, when it carried one
	var unresolved []GraphQLError // what GitHub did not resolve in an answer it gave
	defer func() {
		heard := err
		if heard == nil && len(unresolved) > 0 {
			heard = &APIError{Op: op, Errors: unresolved}
		}
		c.meter(ctx, op, true, rate, heard)
	}()
	var exitErr *execx.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) {
		return RateLimit{}, nil, fmt.Errorf("github %s: %w", op, runErr)
	}
	if res.Truncated {
		return RateLimit{}, nil, fmt.Errorf("github %s: %w", op, ErrAnswerTooLarge)
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []GraphQLError  `json:"errors"`
	}
	if err := json.Unmarshal(res.Stdout, &env); err != nil {
		if exitErr != nil {
			return RateLimit{}, nil, ghFailure(op, res, exitErr)
		}
		return RateLimit{}, nil, fmt.Errorf("github %s: decode response: %w", op, err)
	}
	if exitErr != nil && len(env.Errors) == 0 {
		// gh failed before GraphQL answered (HTTP 401, 5xx, network).
		return RateLimit{}, nil, ghFailure(op, res, exitErr)
	}
	var notFound []GraphQLError
	fatal := isNull(env.Data)
	for _, e := range env.Errors {
		if e.Type == "NOT_FOUND" {
			notFound = append(notFound, e)
		} else {
			fatal = true
		}
	}
	// A query GitHub ran carries its rate limit beside a partial error too:
	// it cost what it cost.
	var rl struct {
		RateLimit *rateLimitJSON `json:"rateLimit"`
	}
	var rlErr error
	if !isNull(env.Data) {
		if rlErr = json.Unmarshal(env.Data, &rl); rlErr == nil && rl.RateLimit != nil {
			rate = RateLimit(*rl.RateLimit)
		}
	}
	unresolved = notFound
	if fatal {
		return RateLimit{}, nil, &APIError{Op: op, Status: httpStatus(res.Stderr), Errors: env.Errors}
	}
	if rlErr != nil {
		return RateLimit{}, nil, fmt.Errorf("github %s: decode rateLimit: %w", op, rlErr)
	}
	if rl.RateLimit != nil {
		c.observe(rate)
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return rate, nil, fmt.Errorf("github %s: decode data: %w", op, err)
	}
	return rate, notFound, nil
}

// rest runs one REST call; fields become JSON body fields (gh -f, raw strings).
// out may be nil to ignore the response body. After a 401 it calls Reauth and
// repeats the call once.
func (c *Client) rest(ctx context.Context, op, method, path string, fields [][2]string, mutates bool, out any) error {
	err := c.restOnce(ctx, op, method, path, fields, nil, mutates, out, nil)
	retry, err := c.reauthorize(ctx, err)
	if retry {
		return c.restOnce(ctx, op, method, path, fields, nil, mutates, out, nil)
	}
	return err
}

// restProbe is rest for a GET whose 403 (not a rate limit) or 404 is
// GitHub's answer, not a failure (unanswered): gh exits 1 for it as for a
// 500, so its status decides, and only such an answer is logged at Debug.
func (c *Client) restProbe(ctx context.Context, op, path string, out any) error {
	answer := func(res execx.Result) bool { return unanswered(ghFailure(op, res, &execx.ExitError{Code: res.Code})) }
	err := c.restOnce(ctx, op, "GET", path, nil, nil, false, out, answer)
	retry, err := c.reauthorize(ctx, err)
	if retry {
		return c.restOnce(ctx, op, "GET", path, nil, nil, false, out, answer)
	}
	return err
}

// restInput is rest with the request body sent as JSON on gh's stdin (gh
// api --input -), so none of it reaches argv: a write that carries PR text.
// out may be nil. After a 401 it calls Reauth and repeats the call once.
func (c *Client) restInput(ctx context.Context, op, method, path string, body any, mutates bool, out any) error {
	in, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("github %s: encode request: %w", op, err)
	}
	err = c.restOnce(ctx, op, method, path, nil, in, mutates, out, nil)
	retry, err := c.reauthorize(ctx, err)
	if retry {
		return c.restOnce(ctx, op, method, path, nil, in, mutates, out, nil)
	}
	return err
}

// restOnce runs one REST call with fields as gh -f, or with stdin (when
// non-nil) as its JSON body (--input -); expected as in gh.
func (c *Client) restOnce(ctx context.Context, op, method, path string, fields [][2]string, stdin []byte, mutates bool, out any, expected func(execx.Result) bool) error {
	args := []string{"api"}
	if method != "GET" {
		args = append(args, "-X", method)
	}
	args = append(args, path)
	args = append(args, ghHost...)
	for _, f := range fields {
		args = append(args, "-f", f[0]+"="+f[1])
	}
	if stdin != nil {
		args = append(args, "--input", "-")
	}
	res, err := c.gh(ctx, op, args, stdin, mutates, expected)
	err = restFailure(op, res, err)
	c.meter(ctx, op, false, RateLimit{}, err)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if len(bytes.TrimSpace(res.Stdout)) == 0 {
		return fmt.Errorf("github %s: empty response", op)
	}
	if err := json.Unmarshal(res.Stdout, out); err != nil {
		return fmt.Errorf("github %s: decode response: %w", op, err)
	}
	return nil
}

// restRaw runs one REST GET and returns the response body verbatim (it is not
// decoded), asking for media type accept (gh api -H "Accept: ..."), e.g.
// application/vnd.github.raw for a file's content. Errors map as in rest, and
// after a 401 it calls Reauth and repeats the call once. Reads only: it is
// never marked Mutates. A successful call with no output returns an empty,
// non-nil slice.
func (c *Client) restRaw(ctx context.Context, op, path, accept string) ([]byte, error) {
	body, err := c.restRawOnce(ctx, op, path, accept)
	retry, err := c.reauthorize(ctx, err)
	if retry {
		return c.restRawOnce(ctx, op, path, accept)
	}
	return body, err
}

func (c *Client) restRawOnce(ctx context.Context, op, path, accept string) ([]byte, error) {
	args := append([]string{"api", path}, ghHost...)
	args = append(args, "-H", "Accept: "+accept)
	res, err := c.gh(ctx, op, args, nil, false, nil)
	err = restFailure(op, res, err)
	c.meter(ctx, op, false, RateLimit{}, err)
	if err != nil {
		return nil, err
	}
	if res.Stdout == nil {
		return []byte{}, nil
	}
	return res.Stdout, nil
}

// restFailure is the error of a REST command gh ran with the error label
// op: nil for none, an *APIError when GitHub answered (ghFailure), else
// the runner's error wrapped.
func restFailure(op string, res execx.Result, err error) error {
	if err == nil {
		return nil
	}
	if exitErr, ok := errors.AsType[*execx.ExitError](err); ok {
		return ghFailure(op, res, exitErr)
	}
	return fmt.Errorf("github %s: %w", op, err)
}

// httpStatusRe finds the status gh prints for a failed call: "(HTTP 404)"
// after GitHub's message, or a line of its own ("gh: HTTP 502") when the
// answer was not JSON (GitHub's HTML error page).
var httpStatusRe = regexp.MustCompile(`\(HTTP (\d{3})\)|(?m:^(?:gh: )?HTTP (\d{3})[ \t\r]*$)`)

func httpStatus(stderr []byte) int {
	m := httpStatusRe.FindSubmatch(stderr)
	if m == nil {
		return 0
	}
	code := m[1]
	if len(code) == 0 {
		code = m[2]
	}
	n, _ := strconv.Atoi(string(code))
	return n
}

// overloaded reports whether err is GitHub failing to answer a query in
// time: an HTTP 5xx (a query past GitHub's time limit answers 502 or 504),
// a GraphQL error naming a timeout, the HTTP/2 stream GitHub cancelled or
// refused (REFUSED_STREAM), or the empty body GitHub answers a query past
// its 10 s limit with, which gh (or the decode) reports as "unexpected end
// of JSON input" 11 to 13 s later. A smaller query may succeed where this
// one did not; a network failure, a refused or a malformed query would
// fail the same way again.
func overloaded(err error) bool {
	if err == nil {
		return false
	}
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		if apiErr.Status >= 500 {
			return true
		}
		for _, g := range apiErr.Errors {
			m := strings.ToLower(g.Message)
			if strings.Contains(m, "timeout") || strings.Contains(m, "timed out") || strings.Contains(m, "timedout") {
				return true
			}
		}
		return false
	}
	msg := err.Error()
	if exitErr, ok := errors.AsType[*execx.ExitError](err); ok {
		msg += "\n" + exitErr.Stderr // the whole of it: the error's text may cut it
	}
	return strings.Contains(msg, "CANCEL; received from peer") || strings.Contains(msg, "REFUSED_STREAM") ||
		strings.Contains(msg, "unexpected end of JSON input")
}

// minPage is the fewest items a page shrinks to when GitHub could not
// answer a bigger one in time.
const minPage = 10

// retrySmaller runs call with a page of size items; when GitHub could not
// answer it in time (overloaded) it runs it once more with half as many
// (never below minPage, or the size itself when that is smaller) and
// returns that size for the pages after it. The retry's error says the size
// it tried, in what ("repositories a page").
func retrySmaller(size int, what string, call func(size int) error) (int, error) {
	err := call(size)
	if !overloaded(err) {
		return size, err
	}
	size = max(size/2, min(size, minPage))
	if err := call(size); err != nil {
		return size, fmt.Errorf("%w (retried at %d %s)", err, size, what)
	}
	return size, nil
}

// ghFailure turns a non-zero gh exit into an *APIError when GitHub answered
// (status in stderr or a REST error body), else wraps the exit error.
func ghFailure(op string, res execx.Result, exitErr *execx.ExitError) error {
	var body struct {
		Message string            `json:"message"`
		Status  string            `json:"status"`
		Errors  []json.RawMessage `json:"errors"`
	}
	_ = json.Unmarshal(res.Stdout, &body)
	status := httpStatus(res.Stderr)
	if status == 0 {
		status, _ = strconv.Atoi(body.Status)
	}
	if status == 0 && body.Message == "" {
		return fmt.Errorf("github %s: %w", op, exitErr)
	}
	msg := body.Message
	if msg == "" {
		msg = strings.TrimSpace(string(res.Stderr))
		msg = strings.TrimPrefix(msg, "gh: ")
		msg = strings.TrimSpace(httpStatusRe.ReplaceAllString(msg, ""))
	}
	return &APIError{Op: op, Status: status, Message: execx.Redact(msg), Details: restErrorDetails(body.Errors)}
}

// restErrorDetails reads a REST error body's "errors" entries: a string as
// it is, an object as its field and its message (else its code).
func restErrorDetails(raw []json.RawMessage) []string {
	var out []string
	for _, r := range raw {
		var text string
		if json.Unmarshal(r, &text) != nil {
			var o struct {
				Field   string `json:"field"`
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if json.Unmarshal(r, &o) != nil {
				continue
			}
			text = strings.TrimSpace(o.Field + " " + cmp.Or(o.Message, o.Code))
		}
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, execx.Redact(text))
		}
	}
	return out
}

func isNull(raw json.RawMessage) bool {
	s := bytes.TrimSpace(raw)
	return len(s) == 0 || bytes.Equal(s, []byte("null"))
}

var (
	ownerRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	repoRe  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// checkRepo validates names before they reach a REST path or a query.
func checkRepo(owner, repo string) error {
	if !ownerRe.MatchString(owner) {
		return fmt.Errorf("github: invalid owner %q", owner)
	}
	if !repoRe.MatchString(repo) || repo == "." || repo == ".." {
		return fmt.Errorf("github: invalid repository name %q", repo)
	}
	return nil
}
