package cli

// What a replay records besides its score, so that runs can be compared and
// reused: the inputs it reviewed with (evalrun.Inputs: the judge skill, the
// roles' prompts, the role config, the stakes lines and the simplification
// caps, as one hash, and evalrun.ReviewerInputs, the reviewers' part of it; a
// candidate's, evalrun.WithCandidate, when it replays one). The notes its judge read and the Codex points it used are
// recorded per case (internal/evalrun). `magnum eval baseline` lists the
// stored replays a new run with the same inputs would repeat; it reads, it
// never replays.

import (
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/eval"
	"github.com/zhuravel/magnum/internal/evalrun"
)

const evalBaselineUsage = "[--corpus FILE] [--case NAME]..."

func newEvalBaselineCmd(c *Context) *cobra.Command {
	var corpus string
	var cases []string
	cmd := newCommand("", "baseline "+evalBaselineUsage, "the stored replays a run of these cases would repeat",
		"For each case of the corpus (or each --case), list the stored runs that replayed it at the head the corpus "+
			"pins, from a clean checkout, with the inputs this binary and config give a review now (the judge skill, "+
			"the roles' prompts, the role config, the stakes lines and the simplification caps; run.json's inputs), "+
			"newest first. A new replay of such a case repeats one of them unless magnum's code changed since its "+
			"commit (eval-at.sh compares the Go files). A local case matches on its round's own inputs, with the "+
			"factory's local reviewer prompt in the posted one's place, and a case whose PR is flagged and replays without Codex "+
			"on its replay's own inputs (the roles magnum's rounds of a flagged PR run). It only reads: no replay starts.\n\n"+
			"Output, tab-separated: `inputs <hash>`, `local-inputs <hash>` when a case is local, then per case one `reuse <case> <run> <commit> <found>/<total>` "+
			"line per stored run, or `run <case>` when there is none.",
		func(pos []string) int {
			if len(pos) > 0 {
				return inspUsage(c, "eval baseline", "no arguments expected", evalBaselineUsage)
			}
			return runEvalBaseline(c, corpus, cases)
		})
	fs := cmd.Flags()
	fs.StringVar(&corpus, "corpus", "", evalCorpusFlagUsage)
	fs.StringArrayVar(&cases, "case", nil, "only this case (repeatable)")
	return cmd
}

func runEvalBaseline(c *Context, corpusFlag string, names []string) int {
	if err := c.LoadConfig(); err != nil {
		return cmdFail(c, "eval baseline", fmt.Errorf("%w (fix config.toml; `magnum config` validates it)", err))
	}
	corpus, err := eval.LoadCorpora(evalCorpusPath(c, corpusFlag))
	if err != nil {
		return cmdFail(c, "eval baseline", err)
	}
	cases, err := corpus.Select(names)
	if err != nil {
		return cmdFail(c, "eval baseline", err)
	}
	runs, err := eval.ListRuns(evalRunsRoot(c.Layout))
	if err != nil {
		return cmdFail(c, "eval baseline", err)
	}
	inputs, local := evalrun.Inputs(c.Config), evalrun.LocalReviewInputs(c.Config)
	fmt.Fprintf(c.Stdout, "inputs\t%s\n", inputs)
	if slices.ContainsFunc(cases, eval.Case.Local) {
		fmt.Fprintf(c.Stdout, "local-inputs\t%s\n", local)
	}
	ctx, stop := signalContext()
	defer stop()
	deps := evalrun.Deps{Layout: c.Layout, Config: c.Config}
	for _, ec := range cases {
		in := local // its round reads the factory's local reviewer prompt
		if !ec.Local() {
			in = evalrun.ReplayInputs(ctx, deps, ec) // a flagged PR's case replays without Codex, under inputs of its own
		}
		found := eval.Baselines(runs, in, ec)
		if len(found) == 0 {
			fmt.Fprintf(c.Stdout, "run\t%s\n", ec.Name)
			continue
		}
		for _, b := range found {
			commit := b.Commit
			if commit == "" {
				commit = "-"
			}
			fmt.Fprintf(c.Stdout, "reuse\t%s\t%s\t%s\t%d/%d\n", ec.Name, b.Run, commit, b.Case.Score.Found, b.Case.Score.Total)
		}
	}
	return 0
}
