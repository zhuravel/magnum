package attention

import (
	"errors"
	"fmt"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
)

// What a failed step was about is read from the pool's own command, never
// from what the command printed.
func TestWhatAFailedStepWasAbout(t *testing.T) {
	for script, want := range map[string]string{
		"pnpm exec webpack --config config/webpack/development.js --mode development": WhatBuild,
		"yarn build":                  WhatBuild,
		"bin/rails assets:precompile": WhatBuild,
		"bundle check >/dev/null || bundle install -j4":  WhatGems,
		"pnpm install --frozen-lockfile":                 WhatPackages,
		"[ ! -f x/pnpm-lock.yaml ] || pnpm -C x install": WhatPackages,
		"npm ci": WhatPackages,
		"pnpm install --frozen-lockfile && pnpm run build": "", // either may have failed
		"npm ci --prefix tools/webpack":                    "", // a folder's name, or a build too
		"npm ci && ./bin/check-schema":                     "",
		"./bin/check-schema; npm ci":                       "",
		"bundle install && pnpm install":                   "",
		"pnpm install && pnpm -C x install":                WhatPackages,
		"bin/worktree-setup":                               "",
		"go build ./...":                                   "", // no front-end code
		"npm run lint && go build ./...":                   "",
	} {
		err := fmt.Errorf("checkout in review1: slots: deps review1: %s: %w", script, &execx.ExitError{
			Cmd: execx.Cmd{Name: "mise", Args: []string{"-C", "/work/review1", "exec", "--", "env", "/bin/sh", "-c", script}}, Code: 1, Stderr: "webpack: bundle install failed"})
		if got := Explain(KindFailed, "3 attempts on abcdef0: "+err.Error(), "example#1").What(); got != want {
			t.Errorf("%q is about %q, want %q", script, got, want)
		}
	}
	if got := Explain(KindFailed, errors.New("start claude-judge: webpack").Error(), "").What(); got != "" {
		t.Errorf("a launch is about %q", got)
	}
}

func TestAFailureIsReadFromItsEventsData(t *testing.T) {
	for data, want := range map[string]Failure{
		`{"stage":"dependencies","cause":"x","what":"build","blame":"change"}`: {Stage: StageDependencies, What: WhatBuild, Blame: BlameChange},
		`{"stage":"agents","cause":"x","fix":"y"}`:                             {Stage: StageAgents}, // an older build's
		`{"stage":7}`: {}, "": {}, "null": {},
	} {
		if got := FailureOf([]byte(data)); got != want {
			t.Errorf("%s = %+v, want %+v", data, got, want)
		}
	}
}
