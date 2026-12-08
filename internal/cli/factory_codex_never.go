package cli

// `magnum factory codex-never`: your mark of a factory task never for Codex,
// the counterpart of `magnum codex-flag set` for a task (one with no PR
// included), through the factory daemon's requests table as `let-go` sends
// its request. It is the way out of a read of the task's Codex sessions that
// stays unknown, whose wait names it; nothing lifts the mark.

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
)

const factoryCodexNeverUsage = "codex-never <task> [why...]"

func newFactoryCodexNeverCmd(c *Context) *cobra.Command {
	return newCommand("", factoryCodexNeverUsage, "mark a factory task never for Codex",
		"Mark a factory task never for Codex, as a Codex refusal on it marks it: <task> is the task's id or its Jira "+
			"key, and the words after it say why. Its Codex roles run as their Claude fallbacks from its next pass, a "+
			"local round of it with a Codex role in flight is cancelled and runs again without Codex, the tasks that "+
			"hold its code are marked too, and magnum is asked to flag the PRs it is tied to. Use it when the task "+
			"waits on \"codex refusal\" because its Codex sessions cannot be read for a refusal (the wait names this "+
			"command), or whenever Codex must not work on the task again. Nothing lifts the mark. The command waits "+
			"for the daemon's answer as `retry` does.",
		func(pos []string) int { return runFactoryCodexNeverCmd(c, pos) })
}

func runFactoryCodexNeverCmd(c *Context, pos []string) int {
	if len(pos) == 0 {
		return inspUsage(c, "factory codex-never", "which task? its id or its Jira key", factoryCodexNeverUsage)
	}
	if !fsx.Exists(c.Layout.FactoryDB()) {
		fmt.Fprintln(c.Stderr, "magnum factory codex-never: the factory has no task yet (`magnum factory start` makes one)")
		return 1
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory codex-never: %v\n", err)
		return 1
	}
	defer reg.Close()
	ctx, stop := daemonSys.signals()
	defer stop()
	t, err := factoryTaskOf(ctx, reg, pos[0])
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory codex-never: %v\n", err)
		return 1
	}
	return sendFactoryRequest(ctx, c, reg, "factory codex-never", factory.ReqCodexNever,
		factory.CodexNeverPayload{TaskID: t.ID, Why: strings.Join(pos[1:], " "), Surface: "cli"}, "it marks the task never for Codex")
}
