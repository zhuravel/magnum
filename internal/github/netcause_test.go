package github

import "testing"

func TestConnectionCause(t *testing.T) {
	const (
		ghUnreachable   = "gh api user: gh api user --jq .login --hostname github.com exited 1: error connecting to api.github.com\ncheck your internet connection or https://githubstatus.com"
		mintUnreachable = "identity talkable-app: mint installation token: POST /app/installations/2/access_tokens: gh api POST /app/installations/2/access_tokens: gh exited 1: error connecting to api.github.com"
	)
	for _, tc := range []struct{ err, want string }{
		{ghUnreachable, "GitHub unreachable"},
		{mintUnreachable, "GitHub unreachable"},
		{`GET /app: Get "https://api.github.com/app": dial tcp: lookup api.github.com: no such host`, "DNS lookup failed"},
		{`Get "https://api.github.com/app": dial tcp 140.82.112.6:443: i/o timeout`, "network timeout"},
		{`Post "https://api.github.com/app/installations/2/access_tokens": net/http: TLS handshake timeout`, "TLS failure"},
		{`Get "https://api.github.com/app": tls: handshake failure`, "TLS failure"},
		{`Get "https://api.github.com/app": EOF`, "connection closed"},
		{`read tcp 10.0.0.2:5678->140.82.112.6:443: read: connection reset by peer`, "connection reset"},
		{`Get "https://api.github.com/app": dial tcp 140.82.112.6:443: connect: connection refused`, "connection refused"},
		{`Get "https://api.github.com/app": net/http: request canceled (Client.Timeout exceeded while awaiting headers)`, "network timeout"},
		{"gh api GET /app: gh timed out: context deadline exceeded", "network timeout"},
		{"gh api user --jq .login --hostname github.com: context deadline exceeded", "network timeout"},
		{"POST /app/installations/2/access_tokens: 502 Bad Gateway", "GitHub server error"},
		{"GET /app: 503 Service Unavailable", "GitHub server error"},
		{"gh api repos/talkable/talkable exited 1: gh: Server Error (HTTP 500)", "GitHub server error"},
		{"gh: HTTP 504: Gateway Timeout (https://api.github.com/user)", "GitHub server error"},
		{"git fetch exited 128: fatal: unable to access 'https://github.com/talkable/talkable.git/': Failed to connect to github.com:443 after 17412 ms: Could not connect to server", "server unreachable"},
		// GraphQL's 10 s limit answers an empty body; gh reports it 11-12 s
		// later, and so does a decode of the empty answer.
		{"github radar talkable page 1: gh api graphql --input - exited 1: unexpected end of JSON input", "GitHub server error"},
		{"github auto-approve talkable/talkable#7: decode response: unexpected end of JSON input", "GitHub server error"},
		{"gh api graphql exited 1: gh: Client Closed Request (HTTP 499)", "GitHub server error"},
		{"GET /app/installations/2: 429 Too Many Requests", "rate limited"},
		{"gh: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (HTTP 403)", "rate limited"},
		{"GET /installation/repositories: 403 API rate limit exceeded for installation ID 2.", "rate limited"},

		// The key broker's words (identity.BrokerError): unavailable and
		// internal pass, as its rate limit does; a refusal is a verdict.
		{"identity kb: mint installation token: key broker mint of kb: key broker unavailable (unavailable): stopping", "key broker unavailable"},
		{"key broker hello: key broker unavailable (internal)", "key broker unavailable"},
		{"key broker mint of kb: key broker unavailable (GitHub gave no usable answer, status 0)", "key broker unavailable"},
		{"key broker mint of kb: refused for the key broker's rate limit, retry after 30s", "rate limited"},
		{"key broker mint of kb: refused by the key broker's policy (422: not granted): above the policy", ""},
		{"key broker app of kb: the key broker holds no usable key for the App (the operator loads it: sudo magnum-keys set)", ""},

		{"GitHub rejected the App JWT: GET /app: 401 Bad credentials", ""},
		{"GET /app: 403 Forbidden", ""},
		{"installation 502 not found for app talkable-reviewer", ""},
		{"GET /app/installations/2: 404 Not Found", ""},
		{"gh api graphql: HTTP 404: Not Found", ""},
		{"gh api user is alice, identity zhuravel expects zhuravel", ""},
		{"identity talkable-app has login \"talkable[bot]\" but the App posts as \"other[bot]\"", ""},
		{"permission pull_requests: read (need write)", ""},
		{"private key: no PEM block", ""},
		// A bad App private key is the identity's, not a TLS blip.
		{"identity talkable-app: parse private key from private_key_file /keys/app.pem (PKCS#1): x509: failed to parse private key (use ParsePKCS8PrivateKey instead for this key format)", ""},
		{"parse private key from $MAGNUM_APP_KEY (PRIVATE KEY): x509: malformed private key", ""},
		{`Get "https://api.github.com/app": tls: failed to verify certificate: x509: certificate signed by unknown authority`, "TLS failure"},
		{`Get "https://api.github.com/app": x509: certificate has expired or is not yet valid: current time 2026-10-07T10:00:00Z is after 2026-10-06T23:59:59Z`, "TLS failure"},
		{`Get "https://api.github.com/app": x509: certificate is valid for proxy.example.com, not api.github.com`, "TLS failure"},
		{"gh token for github.com: gh auth token printed no token", ""},
		{"gh api repos/talkable/eof-tools with GH_CONFIG_DIR=/state/gh/app: 404 Not Found", ""},
		{"", ""},
	} {
		if got := ConnectionCause(tc.err); got != tc.want {
			t.Errorf("ConnectionCause(%q) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// NetworkCause reads only the network's own failures, as git and ssh print
// them, in any case; GitHub's server errors and rate limits are not among
// them.
func TestNetworkCauseNamesOnlyTheNetworksFailures(t *testing.T) {
	for _, tc := range []struct{ msg, want string }{
		{"fatal: unable to access 'https://github.com/x/y.git/': Could not resolve host: github.com", "DNS lookup failed"},
		{"ssh: connect to host github.com port 22: Operation timed out", "network timeout"},
		{"ssh: connect to host github.com port 22: Connection refused", "connection refused"},
		{"fatal: unable to access: SSL certificate problem: unable to get local issuer certificate", "TLS failure"},
		// curl's connect failure (CURLE_COULDNT_CONNECT), as git over HTTPS
		// prints it after its 75 s connect timeout; git prints curl's bare
		// error text when curl gives no detail, and older curls spell it
		// "Couldn't". One that names the socket's own error keeps its cause.
		{"fatal: unable to access 'https://github.com/talkable/talkable.git/': Failed to connect to github.com:443 after 75014 ms: Could not connect to server", "server unreachable"},
		{"fatal: unable to access 'https://github.com/talkable/talkable.git/': Failed to connect to github.com port 443 after 75004 ms: Couldn't connect to server", "server unreachable"},
		{"fatal: unable to access 'https://github.com/talkable/talkable.git/': Could not connect to server", "server unreachable"},
		{"fatal: unable to access 'https://github.com/talkable/talkable.git/': Failed to connect to github.com port 443 after 75004 ms: Operation timed out", "network timeout"},
		{"fatal: unable to access 'https://github.com/talkable/talkable.git/': Failed to connect to github.com port 443: Connection refused", "connection refused"},
		{"curl: (7) Failed to connect to example.com port 443 after 3 ms: Couldn't connect to server", "server unreachable"},
		// Only curl's shape, a host and its port: a setup step's own words
		// about its database are the PR's, which may have broken its config.
		{"slots: deps review1: bin/setup: exit 1: Failed to connect to the database talkable_test", ""},
		{"error connecting to api.github.com", ""},
		{"gh: HTTP 502: Bad Gateway", ""},
		{"fatal: couldn't find remote ref refs/pull/7/head", ""},
		{"", ""},
	} {
		if got := NetworkCause(tc.msg); got != tc.want {
			t.Errorf("NetworkCause(%q) = %q, want %q", tc.msg, got, tc.want)
		}
	}
}
