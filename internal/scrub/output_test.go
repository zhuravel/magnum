package scrub

import "testing"

// npm's settings name a registry before the key, and an empty one must not
// hide the next from the mask. A cookie's value has no shape of a secret.
func TestOutputMasksWhatToolsPrint(t *testing.T) {
	for in, want := range map[string]string{
		"//a.example/:_auth=aHVudGVyMg==":                                    "//a.example/:_auth=<redacted>",
		"//a.example/:_authToken = hunter2\nnext":                            "//a.example/:_authToken = <redacted>\nnext",
		"//a.example/:_authToken=\n//b.example/:_authToken=hunter":           "//a.example/:_authToken=\n//b.example/:_authToken=<redacted>",
		"the author_auth said so":                                            "the author_auth said so",
		"Set-Cookie: sessionid=abc; Path=/\nnext":                            "Set-Cookie: <redacted>\nnext",
		`{"cookie": "sessionid=abc"}`:                                        `{"cookie": <redacted>`,
		"\"Set-Cookie\": [\n  \"sessionid=ab12-cd34\",\n  \"b=1\"\n],\nnext": "\"Set-Cookie\": <redacted>,\nnext",
		"rawHeaders: [ 'Set-Cookie', 'sessionid=abc' ]":                      "rawHeaders: [ 'Set-Cookie', <redacted>",
		"rawHeaders: [\"Authorization\", \"Basic YXBpOmFt\"] a.html":         "rawHeaders: [\"Authorization\", <redacted>",
		"app/authorization.rb:3: no basic words":                             "app/authorization.rb:3: no basic words",
		"the cookies are gone":                                               "the cookies are gone",
	} {
		if got := Output(in); got != want {
			t.Errorf("Output(%q) = %q, want %q", in, got, want)
		}
	}
}
