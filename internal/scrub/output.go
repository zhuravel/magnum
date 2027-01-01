package scrub

import "regexp"

var (
	// npmAuthRe finds a registry's credential in npm's settings, and headerRe the cookies and the login of a request's
	// headers, also in a list, over its lines too. Neither has a shape Secrets knows.
	npmAuthRe = regexp.MustCompile(`(?i)(_auth(?:token)?["']?[ \t]*[=:][ \t]*)\S+`)
	headerRe  = regexp.MustCompile(`(?i)(\b(?:(?:set-)?cookie|(?:proxy-)?authorization)["']?[ \t]*[=:,]\s*)(?:\[[^\]]*\]?|\S.*)`)
)

// Output is Secrets for what a command printed, which may hold the settings
// of its tools and the headers of a request too. Those go first: Secrets
// takes the next line's key for the value of an empty setting.
func Output(text string) string {
	text = npmAuthRe.ReplaceAllString(text, "$1<redacted>")
	return Secrets(headerRe.ReplaceAllString(text, "$1<redacted>"))
}
