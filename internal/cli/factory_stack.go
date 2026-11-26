package cli

// `magnum factory stack <task> --on <task>`: stack a factory task on another
// of its repository, so its PR opens on that task's branch, or undo its
// stack (--off), through the factory daemon's requests table as the task
// card's s sends it. It asks y/N on a terminal first, naming both tasks and
// what happens; --dry-run says it and sends nothing.

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
)

const factoryStackUsage = "stack <task> (--on <task> | --off) [--dry-run]"

func newFactoryStackCmd(c *Context) *cobra.Command {
	var dry, off bool
	var on string
	cmd := newCommand("", factoryStackUsage, "stack a factory task on another of its repository, or undo its stack",
		"Stack a factory task (B, its id or its Jira key) on another task of its repository (A, --on), as the task card's s does: "+
			"for two tasks that change the same files, whose merge conflicts. B's base becomes A's settled head, the head of A's "+
			"newest ready card or, once A is published, its PR's head on GitHub (never A's branch tip): B's writer turns, its "+
			"local review's diff, the proof's base run, the precheck, QA's change list, the ready card and the publish all read "+
			"it. At its next pass B merges it (a clean merge is the factory's own commit, whose checks run with no writer turn; "+
			"a conflict goes to B's writer, naming A, the files and both plans), and a later move of A's settled head reaches B "+
			"the same way. B's push waits for A's PR, and, when B's branch holds a newer commit of the base than A's settled head, "+
			"for A to merge the base first (the stack's answer warns of it); B's PR opens on A's branch with \"Stacked on #<A>; review that first.\" "+
			"in its body. Refused, with the reason: another repository, A dropped or merged, A with no ready card and no PR, B "+
			"published, a cycle, and a chain (a stack is one task deep). A marked never for Codex marks B too, before any merge. "+
			"--off undoes B's stack before its publish, once a turn of B's writer to merge A's head ended (that merge decides what "+
			"B keeps): before a merge nothing is left of it; after one, B keeps A's merged "+
			"changes, its PR would carry both, and the factory reverts nothing. The command says what happens and asks y/N on a "+
			"terminal (only y sends the request, and it waits for the daemon's answer as `retry` does; off a terminal it asks "+
			"nothing and sends nothing); --dry-run says it and sends nothing.",
		func(pos []string) int { return runFactoryStackCmd(c, dry, off, on, pos) })
	cmd.Flags().StringVar(&on, "on", "", "the task to stack it on (its id or its Jira key)")
	cmd.Flags().BoolVar(&off, "off", false, "undo its stack")
	cmd.Flags().BoolVar(&dry, "dry-run", false, "say what happens; send nothing")
	return cmd
}

func runFactoryStackCmd(c *Context, dry, off bool, on string, pos []string) int {
	const name = "factory stack"
	switch {
	case len(pos) != 1:
		return inspUsage(c, name, "which task? its id or its Jira key", factoryStackUsage)
	case off == (on != ""):
		return inspUsage(c, name, "--on <task> or --off, one of them", factoryStackUsage)
	}
	if !fsx.Exists(c.Layout.FactoryDB()) {
		fmt.Fprintln(c.Stderr, "magnum factory stack: the factory has no task yet (`magnum factory start` makes one)")
		return 1
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum %s: %v\n", name, err)
		return 1
	}
	defer reg.Close()
	ctx, stop := daemonSys.signals()
	defer stop()
	fail := func(err error) int {
		fmt.Fprintf(c.Stderr, "magnum %s: %v\n", name, err)
		return 1
	}
	b, err := factoryTaskOf(ctx, reg, pos[0])
	if err != nil {
		return fail(err)
	}
	var a registry.Task
	var plan string
	if off {
		plan, err = factory.UnstackPlan(c.Layout, b, false)
	} else if a, err = factoryTaskOf(ctx, reg, on); err == nil {
		plan, err = factory.StackPlan(ctx, reg, c.Layout, b, a)
	}
	if err != nil {
		return fail(err)
	}
	if dry {
		fmt.Fprintf(c.Stdout, "dry-run: %s\n", plan)
		return 0
	}
	if !inspCanAsk(c) {
		fmt.Fprintf(c.Stderr, "magnum %s: it asks y/N on a terminal: run it there (--dry-run says what it does)\n", name)
		return 1
	}
	if !inspConfirm(ctx, c, plan) {
		fmt.Fprintln(c.Stderr, "nothing is stacked")
		if ctx.Err() != nil {
			return 130
		}
		return 1
	}
	return sendFactoryRequest(ctx, c, reg, name, factory.ReqStack, factory.StackPayload{TaskID: b.ID, On: a.ID, Off: off, Surface: cliSurface},
		"it stacks the task")
}
