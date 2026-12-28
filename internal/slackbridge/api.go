package slackbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/zhuravel/magnum/internal/buttonwire"
)

// SlackAPI is where Slack's Web API answers.
const SlackAPI = "https://slack.com/api/"

// SlackError is Slack's refusal of a call.
type SlackError struct {
	Method string
	// Code is Slack's error code ("invalid_auth"), or "unknown_error" for one of another shape.
	Code string
}

func (e *SlackError) Error() string { return e.Method + ": " + e.Code }

// rateLimited: Slack takes no call of Method for a while.
type rateLimited struct {
	method string
	after  time.Duration
}

func (e *rateLimited) Error() string { return e.method + ": rate limited for " + e.after.String() }

// errUnsent: the request never left, so Slack did nothing for it.
var errUnsent = errors.New("the request was not sent")

// neverPosted says whether a failed post surely made no message: Slack refused it, or never got it. After a fault
// of its own Slack says that a part of the call may have worked.
func neverPosted(err error) bool {
	_, limit := errors.AsType[*rateLimited](err)
	return refused(err) || limit || errors.Is(err, errUnsent)
}

// passing are the codes of a fault on Slack's side, which passes by itself; any other is a refusal.
var passing = map[string]bool{"internal_error": true, "fatal_error": true, "service_unavailable": true, "request_timeout": true, "ratelimited": true, "rate_limited": true}

// refused says whether err is a refusal that only a person can end: a token, a scope, a channel.
func refused(err error) bool {
	e, ok := errors.AsType[*SlackError](err)
	return ok && !passing[e.Code]
}

var errorCode = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

func codeOf(s string) string {
	if errorCode.MatchString(s) {
		return s
	}
	return "unknown_error"
}

// newHTTPClient follows no redirect: a token goes to Slack's API alone.
func newHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:   true,
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     90 * time.Second,
			MaxIdleConns:        10,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type api struct {
	base string
	http *http.Client
}

// answer is what the calls here read of Slack's answers.
type answer struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
	TS    string `json:"ts"`
	// Channel is the id of the channel a message is in, whatever name it was sent to.
	Channel string `json:"channel"`
	Message struct {
		AppID   string `json:"app_id"`
		Profile struct {
			AppID string `json:"app_id"`
		} `json:"bot_profile"`
	} `json:"message"`
	URL    string `json:"url"`
	TeamID string `json:"team_id"`
	UserID string `json:"user_id"`
	scopes string
}

const maxAnswer = 4 << 20

// call makes one call of method. The token goes only into the Authorization header; an error names the method
// and never the URL, the token or what Slack wrote in prose.
func (a api) call(ctx context.Context, method string, token Token, body any) (answer, error) {
	var ans answer
	raw := []byte("{}")
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return ans, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+method, bytes.NewReader(raw))
	if err != nil {
		return ans, fmt.Errorf("%s: %w", method, bare(err))
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+token.s)
	var sent atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaderField: func(string, []string) { sent.Store(true) }}))
	res, err := a.http.Do(req)
	if err != nil && !sent.Load() {
		return ans, fmt.Errorf("%s: %w: %w", method, errUnsent, bare(err))
	}
	if err != nil {
		return ans, fmt.Errorf("%s: %w", method, bare(err))
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusTooManyRequests {
		return ans, &rateLimited{method, retryAfter(res.Header)}
	}
	if res.StatusCode != http.StatusOK {
		return ans, fmt.Errorf("%s: Slack answered HTTP %d", method, res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return ans, fmt.Errorf("%s: %w", method, bare(err))
	}
	if json.Unmarshal(b, &ans) != nil {
		return ans, fmt.Errorf("%s: Slack's answer is not its JSON", method)
	}
	if !ans.OK {
		if code := codeOf(ans.Error); code != "ratelimited" && code != "rate_limited" {
			return ans, &SlackError{method, code}
		}
		return ans, &rateLimited{method, retryAfter(res.Header)}
	}
	ans.scopes = res.Header.Get("X-OAuth-Scopes")
	return ans, nil
}

// bare takes the URL out of an error of net/http or of the WebSocket's handshake: Socket Mode's holds a ticket.
func bare(err error) error {
	if e, ok := errors.AsType[*url.Error](err); ok {
		return e.Err
	}
	return err
}

func retryAfter(h http.Header) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After")))
	if err != nil || n < 1 {
		return 30 * time.Second
	}
	return time.Duration(min(n, math.MaxInt64/int(time.Second))) * time.Second
}

// Who is what `magnum-slack whoami --json` prints of a bot token.
type Who struct {
	V         int      `json:"v"`
	TeamID    string   `json:"team_id"`
	BotUserID string   `json:"bot_user_id"`
	Scopes    []string `json:"scopes"`
}

var idShape, scopeShape = regexp.MustCompile(`^[A-Z0-9]{2,32}$`), regexp.MustCompile(`^[a-z0-9_.:-]{1,64}$`)

// Whoami asks Slack whose token it is (auth.test). A refusal is a *SlackError.
func Whoami(ctx context.Context, base string, bot Token) (Who, error) {
	ans, err := api{base, newHTTPClient(15 * time.Second)}.call(ctx, "auth.test", bot, nil)
	if err != nil {
		return Who{}, err
	}
	who := Who{V: 1, TeamID: ans.TeamID, BotUserID: ans.UserID, Scopes: []string{}}
	if !idShape.MatchString(who.TeamID) || !idShape.MatchString(who.BotUserID) {
		return Who{}, errors.New("auth.test: Slack's answer names no team or no user")
	}
	for s := range strings.SplitSeq(ans.scopes, ",") {
		if s = strings.TrimSpace(s); scopeShape.MatchString(s) {
			who.Scopes = append(who.Scopes, s)
		}
	}
	return who, nil
}

// Greeting is what `magnum-slack hello --json` prints of its message.
type Greeting struct {
	V         int    `json:"v"`
	ChannelID string `json:"channel_id"`
	TS        string `json:"ts"`
}

var (
	// ErrChannelName says that a channel is given neither by a name of Slack's rules nor by an id.
	ErrChannelName = errors.New("the channel is a name (lower-case letters, digits, - and _, at most 80) or an id (C...)")
	// ErrMaybePosted says that the message may be in the channel: a second try could post it twice.
	ErrMaybePosted = errors.New("it is not known whether the message was posted; look in the channel before you run this again")

	channelName = regexp.MustCompile(`^#?[a-z0-9_-]{1,80}$`)
	channelID   = regexp.MustCompile(`^[CG][A-Z0-9]{2,31}$`)
)

// SayHello posts one fixed line to a channel and gives the channel's id from Slack's answer. It calls Slack once,
// whatever comes back. A refusal is a *SlackError.
func SayHello(ctx context.Context, base string, bot Token, channel string) (Greeting, error) {
	if !channelName.MatchString(channel) && !channelID.MatchString(channel) {
		return Greeting{}, ErrChannelName
	}
	body := block{"channel": channel, "text": "Magnum is connected.", "unfurl_links": false, "unfurl_media": false}
	ans, err := api{base, newHTTPClient(15 * time.Second)}.call(ctx, methodPost, bot, body)
	if err != nil {
		if !neverPosted(err) {
			err = fmt.Errorf("%w (%w)", ErrMaybePosted, err)
		}
		return Greeting{}, err
	}
	if !channelID.MatchString(ans.Channel) || !buttonwire.IsTS(ans.TS) {
		return Greeting{}, fmt.Errorf("%w (Slack's answer names no channel or no message)", ErrMaybePosted)
	}
	return Greeting{V: 1, ChannelID: ans.Channel, TS: ans.TS}, nil
}
