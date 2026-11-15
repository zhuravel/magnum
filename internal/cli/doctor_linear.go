package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/linear"
)

// doctorLinear checks [linear]: off is a SKIP; on, the key file
// (jira.ReadTokenFor: it exists, only its owner can open it, it holds one
// key). A problem warns: the factory refuses a Linear key's start with the
// cause, and a round goes on without the ticket. Only MAGNUM_LIVE_LINEAR=1
// asks Linear whether it takes the key (linear.Client.Viewer, viewer { id }):
// doctor makes no network call otherwise, and the gate never sets it.
func doctorLinear(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "linear"
	l := d.Config.Linear
	if !l.On() {
		return []doctorCheck{doctorSkipped(name, "Linear issues are off ([linear] token_file is not set)")}
	}
	if _, err := jira.ReadTokenFor(linear.Setting, l.TokenFile); err != nil {
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("%v: the factory and the rounds read no Linear issue", err),
			fmt.Sprintf("write a personal Linear API key (Settings, Security & access) alone into %s, then chmod 600 %s", l.TokenFile, l.TokenFile))}
	}
	const reads = "the factory and the rounds read Linear issues"
	if d.Getenv == nil || d.Getenv("MAGNUM_LIVE_LINEAR") != "1" {
		return []doctorCheck{doctorOK(name, reads+"; the key file is private (MAGNUM_LIVE_LINEAR=1 also asks Linear whether it takes the key)")}
	}
	c := &linear.Client{Runner: d.Run, TokenFile: l.TokenFile}
	if err := c.Viewer(ctx); err != nil {
		fix := "check the key in " + l.TokenFile
		if je, ok := errors.AsType[*jira.Error](err); ok && je.Class == jira.ClassUnauthorized {
			fix = "create a new personal API key in Linear (Settings, Security & access) and write it into " + l.TokenFile
		}
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("%s, but %v", reads, err), fix)}
	}
	return []doctorCheck{doctorOK(name, reads+"; Linear takes the key")}
}
