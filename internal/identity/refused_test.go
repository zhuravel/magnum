package identity

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Only an answer that a later try does not change by itself refuses an
// identity; an outage of GitHub's, or of the key broker, does not.
func TestRefusedTellsARefusalFromAnOutage(t *testing.T) {
	t.Parallel()
	api := func(status int, msg string) error {
		return &apiError{Method: "POST", Path: "/app/installations/8/access_tokens", Status: status, Message: msg}
	}
	cases := map[string]struct {
		err  error
		want bool
	}{
		"401":                    {api(401, "Bad credentials"), true},
		"403":                    {api(403, "This installation has been suspended"), true},
		"404":                    {api(404, "Not Found"), true},
		"422":                    {api(422, "The permissions requested are not granted to this installation."), true},
		"a 403 of a rate limit":  {api(403, "You have exceeded a secondary rate limit."), false},
		"429":                    {api(429, "Too Many Requests"), false},
		"502":                    {api(502, "Server Error"), false},
		"no answer":              {errors.New("dial tcp 192.0.2.1:443: connect: operation timed out"), false},
		"a wait that ran out":    {fmt.Errorf("wait for token: %w", context.DeadlineExceeded), false},
		"a key that is no key":   {keyError{errors.New("$KEY is empty")}, true},
		"the placeholder key":    {keyError{placeholderKeyError{env: "KEY"}}, true},
		"broker: no key":         {&BrokerError{Op: "mint", Word: "no_key"}, true},
		"broker: policy":         {&BrokerError{Op: "mint", Word: "policy", Status: 422}, true},
		"broker: down":           {&BrokerError{Op: "mint", Word: "unavailable"}, false},
		"broker: its rate limit": {&BrokerError{Op: "mint", Word: "rate", RetryAfter: time.Minute}, false},
		"broker: GitHub's 401":   {&BrokerError{Op: "mint", Word: "github", Status: 401}, true},
		"broker: GitHub's 403":   {&BrokerError{Op: "mint", Word: "github", Status: 403, RetryAfter: time.Minute}, false},
		"broker: GitHub's 502":   {&BrokerError{Op: "mint", Word: "github", Status: 502}, false},
	}
	for name, tc := range cases {
		if got := Refused(fmt.Errorf("identity fixer-app: mint installation token: %w", tc.err)); got != tc.want {
			t.Errorf("%s: Refused = %v, want %v", name, got, tc.want)
		}
	}
	if !errors.Is(keyError{placeholderKeyError{env: "KEY"}}, ErrPlaceholderKey) {
		t.Error("a key error hides its cause")
	}
}
