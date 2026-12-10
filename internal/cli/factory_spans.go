package cli

// `magnum factory spans`: what held one of your PRs' fix work in the
// factory, and for how long (DECISIONS "A PR's fix work keeps its spans"):
// the spans of its pr_work row, read only, each lasting until the next of
// its kind.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/textx"
)

const factorySpansUsage = "spans <owner/name#N | URL> [--json]"

func newFactorySpansCmd(c *Context) *cobra.Command {
	var asJSON bool
	cmd := newCommand("", factorySpansUsage, "what held a PR's fix work in the factory, and for how long",
		"Print what held one of your PRs' fix work in the factory, and for how long, oldest first: each move of its "+
			"phase (queued, fixing, local_review, pushing, reviewing, held, idle) and each verdict of the factory's look "+
			"that said something new (fixing, waits, needs_you, idle, unknown, off), with when it began, who the work then "+
			"waited on (factory, fixer, local review, magnum, you, github; none for idle and for a verdict that waits, "+
			"whose why names what), how long it lasted (until the next span of its kind; \"lasts\" for the newest) and the "+
			"look's why. It reads the factory's registry read only (a registry of another build's schema is refused: "+
			"restart the factory daemon on this build first) and writes nothing; --json prints the spans as JSON. Spans "+
			"start with the build that records them: older work has none.",
		func(pos []string) int { return runFactorySpansCmd(c, asJSON, pos) })
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the spans as JSON")
	return cmd
}

// factorySpan is one span as --json prints it.
type factorySpan struct {
	Kind  string    `json:"kind"`
	State string    `json:"state"`
	Who   string    `json:"who,omitempty"`
	Why   string    `json:"why,omitempty"`
	Head  string    `json:"head,omitempty"`
	At    time.Time `json:"at"`
	Until time.Time `json:"until,omitzero"`
}

func runFactorySpansCmd(c *Context, asJSON bool, pos []string) int {
	const name = "factory spans"
	if len(pos) != 1 {
		return inspUsage(c, name, "which PR? owner/name#N or its URL", factorySpansUsage)
	}
	owner, repo, n, err := github.ParseRef(pos[0], "")
	if err != nil {
		return inspUsage(c, name, err.Error(), factorySpansUsage)
	}
	ref := fmt.Sprintf("%s/%s#%d", owner, repo, n)
	reg, err := registry.OpenReadOnly(c.Layout.FactoryDB())
	if err != nil {
		return cmdFail(c, name, err)
	}
	defer reg.Close()
	ctx, stop := daemonSys.signals()
	defer stop()
	w, err := reg.PRWorkOf(ctx, owner+"/"+repo, n)
	if errors.Is(err, registry.ErrNotFound) {
		return cmdFail(c, name, fmt.Errorf("the factory has no fix work of %s", ref))
	}
	if err != nil {
		return cmdFail(c, name, err)
	}
	spans, err := reg.PRWorkSpans(ctx, w.ID)
	if err != nil {
		return cmdFail(c, name, err)
	}
	if asJSON {
		out := make([]factorySpan, 0, len(spans))
		for _, s := range spans {
			out = append(out, factorySpan{Kind: s.Kind, State: s.State, Who: s.Who, Why: s.Why, Head: s.Head, At: s.At, Until: s.Until})
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return cmdFail(c, name, err)
		}
		fmt.Fprintln(c.Stdout, string(b))
		return 0
	}
	fmt.Fprintf(c.Stdout, "%s: %s, oldest first\n", ref, textx.Count(len(spans), "span", "spans"))
	lasted := make([]string, len(spans))
	width := 0
	for i, s := range spans {
		lasted[i] = "lasts"
		if !s.Until.IsZero() {
			lasted[i] = textx.DurationWords(s.Until.Sub(s.At))
		}
		width = max(width, len(lasted[i]))
	}
	for i, s := range spans {
		fmt.Fprintln(c.Stdout, strings.TrimRight(fmt.Sprintf("  %s  %-5s  %-12s  %-12s  %-*s  %s", s.At.Local().Format("Jan 2 15:04"), s.Kind,
			s.State, s.Who, width, lasted[i], s.Why), " "))
	}
	return 0
}
