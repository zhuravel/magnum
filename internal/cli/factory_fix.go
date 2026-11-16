package cli

// `magnum factory fix`: the switch day's checks of the factory's fixes
// against magnum's (DECISIONS "The switch day's tools"; plan section 8).
// --compare (step 3) sets the factory's open verdict of each own PR magnum
// fixes beside magnum's. Each mode only reads: magnum's registry read only
// and never migrated, so it runs beside both daemons.

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory"
)

const factoryFixUsage = "fix --compare [--json]"

// factoryFixFlags are the flags of `magnum factory fix`.
type factoryFixFlags struct {
	compare bool
	json    bool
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
			"registry read only and never migrates it, reads no GitHub, runs no git and writes nothing, so it runs beside both daemons.",
		func(pos []string) int { return runFactoryFixCmd(c, f, pos) })
	cmd.Flags().BoolVar(&f.compare, "compare", false, "set the factory's verdict of each own PR magnum fixes beside magnum's")
	cmd.Flags().BoolVar(&f.json, "json", false, "print JSON")
	return cmd
}

func runFactoryFixCmd(c *Context, f factoryFixFlags, pos []string) int {
	const name = "factory fix"
	switch {
	case !f.compare:
		return inspUsage(c, name, "which check? --compare", factoryFixUsage)
	case len(pos) > 0:
		return inspUsage(c, name, "--compare takes no argument", factoryFixUsage)
	}
	if err := c.LoadConfig(); err != nil {
		return cmdFail(c, name, err)
	}
	ctx, stop := daemonSys.signals()
	defer stop()
	got, err := factory.CompareFixes(ctx, c.Layout, c.Config)
	if err != nil {
		return cmdFail(c, name, err)
	}
	if f.json {
		if err := writeJSON(c.Stdout, got); err != nil {
			return cmdFail(c, name, err)
		}
	} else {
		printFixCompare(c.Stdout, got)
	}
	if got.Unexplained > 0 {
		return 1
	}
	return 0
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
