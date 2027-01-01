package attention

import (
	"encoding/json"
	"regexp"
)

// What a failed setup was about, for a text in fixed words (the data "what"
// of the event that raises the attention): a command's own output never goes
// into one.
const (
	WhatBuild    = "build"    // the front-end build
	WhatGems     = "gems"     // the Ruby gems
	WhatPackages = "packages" // the JavaScript packages
	WhatCode     = "code"     // the PR's code itself, or a step that is none of the above
)

// BlameChange says that a setup failed by the PR's own change, as far as
// magnum can tell ("blame" of the same data).
const BlameChange = "change"

// Failure is what the event that raises the attention says of a failed
// round in words of closed sets, "" for what it does not say: a card shows it
// to a person in fixed words.
type Failure struct {
	Stage string `json:"stage"` // StageFetch and the others
	What  string `json:"what"`
	Blame string `json:"blame"`
}

// FailureOf reads the event's data.
func FailureOf(data []byte) Failure {
	var f Failure
	if json.Unmarshal(data, &f) != nil {
		return Failure{}
	}
	return f
}

// SetUp is what magnum could not do with the PR's code, such as "build the
// front-end code"; "" when it did not fail at the setup, or never by the PR.
func (f Failure) SetUp() string {
	what := f.What
	if what == "" && f.Stage == StageDependencies { // the event of a build that did not say what
		what = WhatCode
	}
	return map[string]string{WhatCode: "set up the code", WhatBuild: "build the front-end code", WhatGems: "install the Ruby gems",
		WhatPackages: "install the JavaScript packages"}[what]
}

var (
	inARowRe   = regexp.MustCompile(`&&|;|\n`)
	buildRe    = regexp.MustCompile(`\b(?:webpack|vite|esbuild|rollup|assets:precompile|(?:pnpm|yarn|npm|bun)\b[^&|;>]*\bbuild)\b`)
	gemsRe     = regexp.MustCompile(`\bbundle (?:check|install)\b`)
	packagesRe = regexp.MustCompile(`\b(?:pnpm|yarn|npm|bun)\b.*\b(?:install|ci|i)\b`)
)

// What names what the failed step of r was about, "" when r.Step, a command
// of the pool's config, is none of them, or several commands in a row that are
// not all about one: any of them may have failed.
func (r Reason) What() string {
	what := ""
	for i, part := range inARowRe.Split(r.Step, -1) {
		w := whatOf(part)
		if i > 0 && w != what {
			return ""
		}
		what = w
	}
	return what
}

// whatOf is What of one command, "" when it reads as an install and a build.
func whatOf(command string) string {
	switch {
	case buildRe.MatchString(command) && (packagesRe.MatchString(command) || gemsRe.MatchString(command)):
		return ""
	case buildRe.MatchString(command):
		return WhatBuild
	case gemsRe.MatchString(command):
		return WhatGems
	case packagesRe.MatchString(command):
		return WhatPackages
	}
	return ""
}
