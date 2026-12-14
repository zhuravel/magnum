package github

// The connection-class failures of a GitHub call or a git remote: the one
// classifier the engine's identity checks and infrastructure pause and the
// pipeline's verification share (a network blip is no verdict on an identity
// and no reason to fail a round that posted its review).

import (
	"regexp"
	"strings"
)

// RateLimited is the cause ConnectionCause names a rate limit by: GitHub's
// own answer, which a retry does not get past before the limit resets.
const RateLimited = "rate limited"

// errPattern is an error text (lower case) and the cause it names.
type errPattern struct{ match, cause string }

// networkPatterns are the infrastructure failures that are the network's
// (DNS, timeouts, refusals, resets, TLS); networkCause reads them, then
// curlConnectRe. The first pattern in the list wins.
var networkPatterns = []errPattern{
	{"could not resolve host", "DNS lookup failed"},
	{"temporary failure in name resolution", "DNS lookup failed"},
	{"nodename nor servname provided", "DNS lookup failed"},
	{"connection timed out", "network timeout"},
	{"operation timed out", "network timeout"},
	{"connection refused", "connection refused"},
	{"connection reset by peer", "connection reset"},
	{"network is unreachable", "network unreachable"},
	{"no route to host", "network unreachable"},
	{"ssl certificate problem", "TLS failure"},
	{"server certificate verification failed", "TLS failure"},
	{"ssl_error", "TLS failure"},
	{"ssl_connect", "TLS failure"},
	{"gnutls_handshake", "TLS failure"},
	{"tls handshake", "TLS failure"},
}

// githubPatterns are the connection-class failures of a GitHub API call that
// networkPatterns do not name: gh's own "error connecting to", Go's dial,
// TLS and timeout errors, GitHub's server errors and rate limits, and the
// key broker's unavailable answers (identity.BrokerError's words). Of
// crypto/x509's errors only a server certificate's are TLS failures: a key
// that does not parse ("x509: failed to parse private key", "x509: malformed
// private key") is the identity's own.
var githubPatterns = []errPattern{
	{"key broker unavailable", "key broker unavailable"}, // identity.BrokerError: the broker, or GitHub behind it, did not answer
	{"error connecting to", "GitHub unreachable"},
	{"no such host", "DNS lookup failed"},
	{"server misbehaving", "DNS lookup failed"},
	{"tls: ", "TLS failure"},
	{"x509: certificate", "TLS failure"},
	{"i/o timeout", "network timeout"},
	{"timed out", "network timeout"},
	{"timeout exceeded", "network timeout"},
	{"deadline exceeded", "network timeout"},
	{"broken pipe", "connection reset"},
	{"network is down", "network unreachable"},
	{"rate limit", RateLimited}, // a secondary one too
	{"too many requests", RateLimited},
	{"internal server error", "GitHub server error"},
	{"bad gateway", "GitHub server error"},
	{"service unavailable", "GitHub server error"},
	{"gateway timeout", "GitHub server error"},
	// GraphQL's 10 s limit answers an empty body, which gh (or a decode)
	// reports as "unexpected end of JSON input" 11-12 s later; 499 is
	// GitHub's own timeout.
	{"unexpected end of json input", "GitHub server error"},
	{"http 499", "GitHub server error"},
}

var (
	// serverErrorRe and rateLimitRe find a status in gh's "(HTTP 502)" or
	// "HTTP 502:" and in the identity package's "POST /path: 502 Bad Gateway".
	serverErrorRe = regexp.MustCompile(`\bhttp 5\d\d\b|\b(?:get|post|put|patch|delete) /\S*: 5\d\d\b`)
	rateLimitRe   = regexp.MustCompile(`\bhttp 429\b|\b(?:get|post|put|patch|delete) /\S*: 429\b`)
	// eofRe is a connection closed mid-answer (`Get "...": EOF`, "unexpected EOF").
	eofRe = regexp.MustCompile(`(?:: |unexpected )eof\b`)
	// curlConnectRe is curl's CURLE_COULDNT_CONNECT as git over HTTPS prints
	// it: "Failed to connect to github.com:443 after 75014 ms: Could not
	// connect to server" ("github.com port 443" and "Couldn't" in older
	// curls), or the bare error text when curl gives no detail. Only curl's
	// shape, a host and its port: "Failed to connect to the database" from a
	// setup step may be the PR's own. networkCause reads it after
	// networkPatterns, so one that names the socket's error ("...port 443:
	// Connection refused") keeps that cause.
	curlConnectRe = regexp.MustCompile(`failed to connect to \S+?(?::\d+| port \d+)|could(?: not|n't) connect to server`)
)

// matchPattern is the cause of the first of patterns that msg (lower case)
// contains ("" = none).
func matchPattern(msg string, patterns []errPattern) string {
	for _, p := range patterns {
		if strings.Contains(msg, p.match) {
			return p.cause
		}
	}
	return ""
}

// NetworkCause names the failure of the network itself that msg reports
// ("" = none): DNS, a timeout, a refused or reset connection, an unreachable
// network or server, TLS. What git, ssh and curl print when a remote cannot
// be reached.
func NetworkCause(msg string) string {
	return networkCause(strings.ToLower(msg))
}

// networkCause is NetworkCause of msg in lower case: networkPatterns, then
// curl's connect failure (curlConnectRe).
func networkCause(msg string) string {
	if cause := matchPattern(msg, networkPatterns); cause != "" {
		return cause
	}
	if curlConnectRe.MatchString(msg) {
		return "server unreachable"
	}
	return ""
}

// ConnectionCause names the connection-class failure msg reports ("" = none:
// a real verdict from GitHub, or about an identity): the network's (DNS, a
// timeout, a refused or reset connection, TLS, a server curl could not
// reach), gh unable to connect, a closed connection, a GitHub server error
// (5xx, 499, an empty answer) or a rate limit (429, secondary or primary).
func ConnectionCause(msg string) string {
	msg = strings.ToLower(msg)
	if cause := networkCause(msg); cause != "" {
		return cause
	}
	if cause := matchPattern(msg, githubPatterns); cause != "" {
		return cause
	}
	switch {
	case serverErrorRe.MatchString(msg):
		return "GitHub server error"
	case rateLimitRe.MatchString(msg):
		return RateLimited
	case eofRe.MatchString(msg):
		return "connection closed"
	}
	return ""
}
