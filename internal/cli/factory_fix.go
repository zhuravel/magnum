package cli

// `magnum factory fix`: the switch day's checks of the factory's fixes
// against magnum's (DECISIONS "The switch day's tools"; plan section 8).
// --compare (step 3) sets the factory's open verdict of each own PR magnum
// fixes beside magnum's; --imported (step 7) sets magnum's records of each
// PR the factory fixes beside what the import took of them; both only read:
// magnum's registry read only and the factory's with mode=ro, never
// migrated, so they run beside both daemons. --fault confirm <pr> (M4)
// asks the factory daemon to fake GitHub's silence at the settle's
// confirmation of a push on a PR of the sandbox watch alone.

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
)

const factoryFixUsage = "fix --compare [--json] | --imported [--json] | --fault confirm <owner/name#N> [--yes]"

// factoryFixFlags are the flags of `magnum factory fix`.
type factoryFixFlags struct {
	compare, imported bool
	fault             string
	json, yes         bool
}

// check is the one check f asks for, "" for none or more than one.
func (f factoryFixFlags) check() string {
	var on []string
	for _, c := range []struct {
		name string
		on   bool
	}{{"--compare", f.compare}, {"--imported", f.imported}, {"--fault", f.fault != ""}} {
		if c.on {
			on = append(on, c.name)
		}
	}
	if len(on) != 1 {
		return ""
	}
	return on[0]
}

func newFactoryFixCmd(c *Context) *cobra.Command {
	var f factoryFixFlags
	cmd := newCommand("", factoryFixUsage, "the switch day's checks of the factory's fixes against magnum's",
		"The switch day's checks before the factory fixes your PRs in magnum's place (README, Fixing your own PRs). "+
			"--compare: for each of your own open PRs on an \"open\" watch that magnum fixes, the factory's look decides its "+
			"verdict on magnum's rows as the factory's import would read them (your opt-out, the ledger, the CI records, the "+
			"optional calls), at the time of magnum's verdict, and sets it beside magnum's (pr.<id>.open): the verdict, its "+
			"words, the head, its end, the open count, the needs (kind, link and reason), the approval and the commits after "+
			"it, the reason to be off and the optional calls. It prints each difference with both values; a difference that "+
			"magnum's own start explains (its wait for a slot, its re-read of the PR, its refusal of a PR it hands over), or "+
			"magnum's ledger (a refusal of its very look, a count of commits it lacks), is named and does not count. A PR the "+
			"factory fixes, one returning to magnum, one magnum has no verdict of or a stale one, and one whose loop magnum "+
			"runs or holds in line are listed apart; one whose records the import would refuse is listed apart as a failure. "+
			"It exits 1 on any unexplained difference or failure, 0 otherwise; --json prints the same as JSON. It reads magnum's "+
			"registry read only and never migrates it, reads no GitHub, runs no git and writes nothing, so it runs beside both daemons. "+
			"--imported: for each PR the factory fixes, magnum's records of it (fix_off, fix_seen, ci_fix, ci_dispatch, ci_rerun, "+
			"fix_calls, optional_calls, fix_held), which the import only reads, against what the factory's import took of each "+
			"for the PR's handover, as the import wrote it down: it prints per kind how many PRs magnum has the record of and how "+
			"many the import took it of (\"fix_seen: magnum 12, imported 12\"), each PR that differs, and the records the factory's "+
			"own look moved since its import (named, not counted). A PR the factory worked since its import is listed apart; one "+
			"not imported for its handover yet, or whose import kept no record of what it took, fails. It exits 1 on any "+
			"difference or failure, 0 otherwise; --json prints the same. It opens magnum's registry read only and the factory's "+
			"with mode=ro, never migrating either, and writes nothing. "+
			"--fault confirm <owner/name#N> (the switch day's M4, the late settle on the sandbox): on a PR of a watch marked "+
			"[[watch]] sandbox = true alone, the factory's settle fails its read of the PR's head as GitHub's HTTP 502 at each "+
			"confirmation of the PR's next push, for the 30 minutes the settle tries, so the fix fails unconfirmed and keeps its "+
			"push; the late settle, whose read is never faulted, confirms it once GitHub shows it, and the fault disarms. The "+
			"command checks the sandbox mark in your config and asks y/N on a terminal (--yes skips it; off a terminal it needs "+
			"--yes), then sends the request to the factory daemon, which checks again with its own config and refuses a PR "+
			"outside a sandbox watch, one it does not fix and a second arm, and answers as every fix request while [factory] fix is "+
			"off. The fault is armed in the PR work's folder, so it outlives a factory restart. Each read it fails writes a "+
			"fix.fault event, and every event it causes says it is the fault, no GitHub blip.",
		func(pos []string) int { return runFactoryFixCmd(c, f, pos) })
	cmd.Flags().BoolVar(&f.compare, "compare", false, "set the factory's verdict of each own PR magnum fixes beside magnum's")
	cmd.Flags().BoolVar(&f.imported, "imported", false, "set magnum's records of each PR the factory fixes beside what its import took")
	cmd.Flags().StringVar(&f.fault, "fault", "", "arm a fault on a sandbox's PR: confirm (the settle's confirmation of a push)")
	cmd.Flags().BoolVar(&f.json, "json", false, "print JSON (--compare, --imported)")
	cmd.Flags().BoolVar(&f.yes, "yes", false, "arm the fault without the y/N question (--fault)")
	return cmd
}

func runFactoryFixCmd(c *Context, f factoryFixFlags, pos []string) int {
	const name = "factory fix"
	check := f.check()
	switch {
	case check == "":
		return inspUsage(c, name, "which check? exactly one of --compare, --imported or --fault confirm <pr>", factoryFixUsage)
	case check == "--fault":
		return runFactoryFault(c, f, pos)
	case len(pos) > 0:
		return inspUsage(c, name, check+" takes no argument", factoryFixUsage)
	case f.yes:
		return inspUsage(c, name, "--yes goes with --fault", factoryFixUsage)
	}
	if err := c.LoadConfig(); err != nil {
		return cmdFail(c, name, err)
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	var got any
	var bad int
	switch check {
	case "--compare":
		cmp, err := factory.CompareFixes(ctx, c.Layout, c.Config)
		if err != nil {
			return cmdFail(c, name, err)
		}
		got, bad = cmp, cmp.Unexplained
		if !f.json {
			printFixCompare(c.Stdout, cmp)
		}
	case "--imported":
		imp, err := factory.CheckImports(ctx, c.Layout, c.Config)
		if err != nil {
			return cmdFail(c, name, err)
		}
		got, bad = imp, imp.Differences
		if !f.json {
			printImportCheck(c.Stdout, imp)
		}
	}
	if f.json {
		if err := writeJSON(c.Stdout, got); err != nil {
			return cmdFail(c, name, err)
		}
	}
	if bad > 0 {
		return 1
	}
	return 0
}

// runFactoryFault is `magnum factory fix --fault confirm <pr>`: the fault's
// name and the PR, the sandbox mark in your config (the daemon checks it
// again in its own), the y/N on a terminal (--yes skips it; off one it
// needs --yes), then the factory's request, whose answer it prints.
func runFactoryFault(c *Context, f factoryFixFlags, pos []string) int {
	const name = "factory fix"
	switch {
	case f.fault != factory.FaultConfirm:
		return inspUsage(c, name, fmt.Sprintf("no fault %q: --fault %s alone", f.fault, factory.FaultConfirm), factoryFixUsage)
	case len(pos) != 1:
		return inspUsage(c, name, "--fault confirm takes one PR: owner/name#N or its URL", factoryFixUsage)
	case f.json:
		return inspUsage(c, name, "--json goes with --compare or --imported", factoryFixUsage)
	}
	owner, repo, number, err := github.ParseRef(pos[0], "")
	if err != nil {
		return inspUsage(c, name, err.Error(), factoryFixUsage)
	}
	ref := factory.PRRef{Repo: owner + "/" + repo, Number: number}
	label := fmt.Sprintf("%s#%d", ref.Repo, ref.Number)
	if err := c.LoadConfig(); err != nil {
		return cmdFail(c, name, err)
	}
	if !c.Config.SandboxFor(ref.Repo) {
		return cmdFail(c, name, fmt.Errorf("%s: its watch is not marked as a sandbox ([[watch]] sandbox = true): a fault fakes GitHub's answers, "+
			"so it runs on the switch day's trial watch alone; nothing was sent", label))
	}
	if !fsx.Exists(c.Layout.FactoryDB()) {
		return cmdFail(c, name, fmt.Errorf("the factory has no registry yet: no factory daemon fixes %s", label))
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	if !f.yes {
		if !inspCanAsk(c) {
			return cmdFail(c, name, fmt.Errorf("it asks y/N on a terminal: run it there, or pass --yes; nothing was sent"))
		}
		question := fmt.Sprintf("Arm the confirm fault on %s? The factory's settle fails its read of the PR's head as GitHub's HTTP 502 at "+
			"the confirmation of the PR's next push, for 30 minutes, then the late settle confirms it", label)
		if !inspConfirm(ctx, c, question) {
			fmt.Fprintln(c.Stderr, "nothing was armed")
			if ctx.Err() != nil {
				return 130
			}
			return 1
		}
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		return cmdFail(c, name, err)
	}
	defer reg.Close()
	return sendFactoryRequest(ctx, c, reg, name, factory.ReqFixFault, factory.FixFaultPayload{PRRef: ref, Fault: f.fault, Surface: cliSurface},
		"it arms the fault")
}

// printImportCheck prints the check of the imports: the counts per kind,
// each PR that differs (both digests: magnum's record and the one the
// import took, or none) and its records the factory moved since, the PRs
// apart, and the count that stops the day.
func printImportCheck(w io.Writer, got factory.ImportCheck) {
	for _, k := range got.Kinds {
		fmt.Fprintf(w, "%s: magnum %d, imported %d\n", k.Kind, k.Magnum, k.Imported)
	}
	side := func(digest string) string {
		if digest == "" {
			return "none"
		}
		return "record " + digest
	}
	for _, p := range got.PRs {
		for _, d := range p.Diffs {
			fmt.Fprintf(w, "%s: %s DIFFERS: magnum %s, the import took %s\n", p.PR, d.Kind, side(d.Magnum), side(d.Imported))
		}
		if len(p.Moved) > 0 {
			fmt.Fprintf(w, "%s: moved since its import by the factory's own look (named, not counted): %s\n", p.PR, strings.Join(p.Moved, ", "))
		}
	}
	for _, a := range got.Apart {
		mark := "apart"
		if a.Fails {
			mark = "FAILS"
		}
		fmt.Fprintf(w, "%s: %s: %s\n", a.PR, mark, statusSafe(a.Why, 300))
	}
	if got.Differences > 0 {
		fmt.Fprintf(w, "%d differences: the switch stops here (plan section 8, step 7)\n", got.Differences)
		return
	}
	fmt.Fprintln(w, "the imported records match magnum's")
}

// printFixCompare prints the compare's answer: each PR alike or with its
// differences (both values, an explained one with why), the PRs listed
// apart, and the count that stops the day.
func printFixCompare(w io.Writer, got factory.FixCompare) {
	fmt.Fprintf(w, "%d of your PRs compared, %d listed apart\n", len(got.PRs), len(got.Apart))
	for _, p := range got.PRs {
		unexplained := 0
		for _, d := range p.Diffs {
			if d.Explained == "" {
				unexplained++
			}
		}
		switch {
		case len(p.Diffs) == 0:
			fmt.Fprintf(w, "%s: alike (%s: %s)\n", p.PR, p.Factory.Verdict, statusSafe(p.Factory.Why, 200))
			continue
		case unexplained == 0:
			fmt.Fprintf(w, "%s: alike but for what is named\n", p.PR)
		default:
			fmt.Fprintf(w, "%s: DIFFERS\n", p.PR)
		}
		for _, d := range p.Diffs {
			fmt.Fprintf(w, "  %s: magnum %q, the factory %q\n", d.Field, statusSafe(d.Magnum, 300), statusSafe(d.Factory, 300))
			if d.Explained != "" {
				fmt.Fprintf(w, "    named, not counted: %s\n", d.Explained)
			}
		}
	}
	for _, a := range got.Apart {
		mark := "apart"
		if a.Fails {
			mark = "FAILS"
		}
		fmt.Fprintf(w, "%s: %s: %s\n", a.PR, mark, statusSafe(a.Why, 300))
	}
	if got.Unexplained > 0 {
		fmt.Fprintf(w, "%d unexplained: the switch stops here (plan section 8, step 3)\n", got.Unexplained)
		return
	}
	fmt.Fprintln(w, "no unexplained difference")
}
