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

var (
	buildRe    = regexp.MustCompile(`\b(?:webpack|vite|esbuild|rollup|assets:precompile|(?:pnpm|yarn|npm|bun)\b[^&|;>]*\bbuild)\b`)
	gemsRe     = regexp.MustCompile(`\bbundle (?:check|install)\b`)
	packagesRe = regexp.MustCompile(`\b(?:pnpm|yarn|npm|bun)\b.*\b(?:install|ci|i)\b`)
)

// What names what the failed step of r was about, "" when r.Step, a command
// of the pool's config, is none of them, or an install and a build in one.
func (r Reason) What() string {
	switch {
	case buildRe.MatchString(r.Step) && (packagesRe.MatchString(r.Step) || gemsRe.MatchString(r.Step)):
		return ""
	case buildRe.MatchString(r.Step):
		return WhatBuild
	case gemsRe.MatchString(r.Step):
		return WhatGems
	case packagesRe.MatchString(r.Step):
		return WhatPackages
	}
	return ""
}
