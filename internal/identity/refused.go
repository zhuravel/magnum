package identity

import (
	"errors"
	"net/http"
	"strings"
)

// keyError is an App's private key that cannot be used (missing, no PEM, no
// RSA key), in the words of its cause.
type keyError struct{ error }

func (e keyError) Unwrap() error { return e.error }

// Refused reports whether err, of a Source's Env, is an answer that a later
// try does not change by itself: GitHub refused the credential (the token
// request's HTTP 401, 403, 404, or 422 for a permission it did not grant),
// the key broker refused it, or the App's private key cannot be used. Any
// other error is an outage, which passes: no answer, a server error, a rate
// limit (a 403 that says so too), a wait that ran out.
func Refused(err error) bool {
	if ae, ok := isAPIError(err); ok {
		return refusedStatus(ae.Status, strings.Contains(strings.ToLower(ae.Message), "rate limit"))
	}
	if be, ok := errors.AsType[*BrokerError](err); ok {
		switch be.Word {
		case "policy", "peer", "no_key", "widened", "bad_request":
			return true
		case "github":
			return refusedStatus(be.Status, be.RetryAfter > 0)
		}
		return false
	}
	_, ok := errors.AsType[keyError](err)
	return ok
}

// refusedStatus reports whether GitHub's status of a token request refuses
// the credential; limited says that a 403 is its rate limit.
func refusedStatus(status int, limited bool) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusNotFound, http.StatusUnprocessableEntity:
		return true
	case http.StatusForbidden:
		return !limited
	}
	return false
}
