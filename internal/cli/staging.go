package cli

// `magnum staging [<pr>] [--json]`: where open PRs stand on their
// repository's staging envs ([[factory.repo.staging]]), as the review
// daemon last told it (engine.KVPRStaging, which it writes from
// internal/staging's Status): the same facts as the board's STAGE column
// and the card's STAGINGS block. It reads the registry only: no git, no
// GitHub, no mirror; --show alone reads a stale resolution's cleanup and
// its record beside the mirror under [staging] mirror_dir, no git either.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

const stagingUsage = "staging [<pr>] [--json] [--deploy <env,env|all> [--dry-run] [--yes]] [--cancel <effect>] [--clean <effect> [--yes]] " +
	"[--show <effect> [--json]]"

// stagingOpts are `magnum staging`'s flags: deployOn says --deploy was
// given (deploy its value: the envs); clean is the cleanup --clean gives
// the word to, show the one --show prints the lines of.
type stagingOpts struct {
	json, dryRun, yes           bool
	deployOn                    bool
	deploy, cancel, clean, show string
}

func newStagingCmd(c *Context) *cobra.Command {
	var o stagingOpts
	var cmd *cobra.Command
	cmd = newCommand(groupInspect, stagingUsage, "where open PRs stand on their repository's staging envs; deploy your PR to them",
		"Print where a PR stands on each staging env of its repository (its [[factory.repo]]'s [[factory.repo.staging]] "+
			"entries, in their order): live (the env's newest deployment holds the PR's head), pushed (CI running, CI "+
			"failed on the PR's changes or not, waiting for Jenkins, or no deployment confirms it), an older head (how "+
			"many commits behind), not there, or unknown and why; when it was deployed or pushed, and the CI run's page; "+
			"under it each deploy magnum runs or ran in the last day there, its step and its last event. "+
			"Without a PR, every open PR of the repositories with staging envs that is on any of them or deploying. The review daemon "+
			"tells it from a treeless mirror and GitHub's deployments at most once a minute; this command reads only "+
			"what it stored, so a stopped daemon's statuses read unknown once they are stale. --json prints the PR as "+
			"an object, or the list (as [] when none).\n\n"+
			"--deploy void,bastion (or all) deploys your own PR to those envs, on your word: the review daemon merges its head "+
			"into each staging-<env> branch as the fixer App's bot (a two-parent merge, never a force-push, never production, "+
			"master or main) and follows the env's CI and deployment. A terminal asks y/N first, from the daemon's plan (a "+
			"dry run that merges in its mirror and pushes nothing): the envs that take the merge, the head, the bot, the "+
			"migrations Jenkins then runs on each env's shared database, each env whose merge conflicts, the envs left out "+
			"and why (the head there already), and a warning while the default branch's CI runs. A merge that conflicts "+
			"goes to the review daemon's resolver, at most 2 tries: an agent resolves it in a review slot and runs the "+
			"resolved files' specs, and the bot commits the merge, which the deploy checks again before it pushes; a "+
			"conflict it cannot resolve fails the deploy, nothing pushed. y sends the deploy bound "+
			"to that head; a head that moved since, or a merge that now adds what the question did not name, is refused. "+
			"--dry-run prints the plan alone, --yes asks nothing, and without a terminal to ask on (a pipe, a script, an "+
			"agent's shell) a deploy needs --yes, as --json does; a review agent's pane is refused. --cancel <effect> "+
			"stops a deploy (an effect `magnum staging <pr>` lists): it never pushes after, and "+
			"a push before stands.\n\n"+
			"Without a PR it also lists, per repository, magnum's cleanups of stale resolutions of the last day: a "+
			"resolver's merge whose own lines (in neither parent) stayed on a staging branch after both PRs landed in "+
			"the default branch, which magnum takes out with one commit by the bot ([staging] stale_cleanup = \"push\", "+
			"the default), waits for your word on (\"ask\": --clean <effect> gives it, asking y/N first unless --yes), or "+
			"only reports (\"off\"), and what it leaves to you: the paths and where the lines sit in the merge. "+
			"--show <effect> prints those lines, the resolution's own (the repository's code, each line quoted and "+
			"clipped), from the cleanup's record beside the mirror; no event, log line, toast or list carries them. With "+
			"--json it prints the cleanup as an object, the lines in repository_code fields alone.",
		func(pos []string) int {
			o.deployOn = cmd.Flags().Changed("deploy")
			return runStaging(c, o, pos)
		})
	fs := cmd.Flags()
	fs.BoolVar(&o.json, "json", false, "print the PR (an object) or the PRs on a staging (a list) as JSON; with --deploy, the daemon's answer")
	fs.StringVar(&o.deploy, "deploy", "", "deploy your PR to these staging `envs` (void,bastion or all), asking y/N first")
	fs.BoolVar(&o.dryRun, "dry-run", false, "with --deploy: print the daemon's plan per env; nothing is deployed")
	fs.BoolVar(&o.yes, "yes", false, "with --deploy: do not ask for confirmation (a deploy without a terminal needs it)")
	fs.StringVar(&o.cancel, "cancel", "", "stop the staging deploy `effect` (its id, as `magnum staging <pr>` lists it)")
	fs.StringVar(&o.clean, "clean", "", "push the stale resolution's cleanup `effect` that waits for your word (stale_cleanup = \"ask\"), asking y/N first")
	fs.StringVar(&o.show, "show", "", "print the resolution's own lines (the repository's code) of the stale resolution's cleanup `effect`")
	cmd.ValidArgsFunction = completeFirst(c.completePRs)
	return cmd
}

func runStaging(c *Context, o stagingOpts, pos []string) int {
	switch {
	case len(pos) > 1:
		return actUsage(c, "staging", "one PR at a time", stagingUsage)
	case o.cancel != "" && len(pos) == 1:
		return actUsage(c, "staging", "--cancel names an effect, not a PR", stagingUsage)
	case o.cancel != "" && (o.deployOn || o.dryRun || o.yes):
		return actUsage(c, "staging", "--cancel goes without --deploy, --dry-run and --yes", stagingUsage)
	case o.clean != "" && (len(pos) == 1 || o.deployOn || o.dryRun || o.cancel != ""):
		return actUsage(c, "staging", "--clean names a cleanup's effect, alone (--yes aside)", stagingUsage)
	case o.show != "" && (len(pos) == 1 || o.deployOn || o.dryRun || o.yes || o.cancel != "" || o.clean != ""):
		return actUsage(c, "staging", "--show names a cleanup's effect, alone (--json aside)", stagingUsage)
	case o.deployOn && len(pos) == 0:
		return actUsage(c, "staging", "--deploy needs a PR", stagingUsage)
	case !o.deployOn && (o.dryRun || o.yes && o.clean == ""):
		return actUsage(c, "staging", "--dry-run and --yes go with --deploy (--yes with --clean too)", stagingUsage)
	case o.deployOn && len(stagingEnvsOf(o.deploy)) == 0:
		return actUsage(c, "staging", "--deploy names the envs: void,bart or all", stagingUsage)
	}
	if o.deployOn || o.cancel != "" || o.clean != "" {
		if code, refused := refuseInAgentPane(c, "staging"); refused {
			return code
		}
	}
	d, err := actNewDeps(c, actFull)
	if err != nil {
		return cmdFail(c, "staging", err)
	}
	defer d.Close()
	ctx, stop := signalContext()
	defer stop()
	switch {
	case o.show != "":
		return stagingShowMain(c, d, o.show, o)
	case o.cancel != "":
		return stagingCancelMain(ctx, c, d, o.cancel, o)
	case o.clean != "":
		return stagingCleanMain(ctx, c, d, o.clean, o)
	case o.deployOn:
		return stagingDeployMain(ctx, c, d, pos[0], o)
	}
	return stagingMain(ctx, c, d, pos, o)
}

// stagingJSON is one PR of `magnum staging --json`: its ref, the head its
// stagings are told for, and its state per env in the config's order.
type stagingJSON struct {
	Ref      string                 `json:"ref"` // owner/name#N
	Head     string                 `json:"head"`
	Stagings []prsJSONStaging       `json:"stagings"`
	Deploys  []prsJSONStagingDeploy `json:"deploys"` // the staging deploys magnum runs, or ran in the last day
}

// stagingPR is a PR as the command prints it.
type stagingPR struct {
	full     string
	number   int
	head     string
	stagings []tui.StagingInfo
	deploys  []tui.StagingDeploy
}

func stagingMain(ctx context.Context, c *Context, d *actDeps, pos []string, o stagingOpts) int {
	now := d.now()
	lastTick := daemonLastTick(ctx, d.Store)
	deploys := stagingDeployValues(ctx, d.Store, d.Cfg)
	if len(pos) == 1 {
		p, err := stagingOfRef(ctx, d, pos[0], lastTick, now)
		if err != nil {
			return cmdFail(c, "staging", err)
		}
		p.deploys = stagingDeploysOf(deploys, p.full, p.number)
		if o.json {
			return stagingWriteJSON(c, stagingJSONOf(p))
		}
		stagingPrint(c.Stdout, d, p, now)
		return 0
	}
	repos := engine.StagingRepos(d.Cfg)
	var on []stagingPR
	for _, repo := range repos {
		prs, err := stagingOpenPRs(ctx, d.Store, repo)
		if err != nil {
			return cmdFail(c, "staging", err)
		}
		envs := engine.StagingEnvs(d.Cfg, repo)
		for _, pr := range prs {
			p := stagingPR{full: repo, number: pr.Number, head: pr.HeadSHA, stagings: stagingShown(ctx, d.Store, envs, pr, lastTick, now),
				deploys: stagingDeploysOf(deploys, repo, pr.Number)}
			if slices.ContainsFunc(p.stagings, onStaging) || slices.ContainsFunc(p.deploys, func(d tui.StagingDeploy) bool { return d.Live }) {
				on = append(on, p)
			}
		}
	}
	if o.json {
		out := make([]stagingJSON, 0, len(on))
		for _, p := range on {
			out = append(out, stagingJSONOf(p))
		}
		return stagingWriteJSON(c, out)
	}
	switch {
	case len(repos) == 0:
		fmt.Fprintln(c.Stdout, "no watched repository has staging envs ([[factory.repo.staging]] in config.toml): nothing to tell")
	case len(on) == 0:
		line := "no open PR is on a staging"
		if why := engine.StagingStale(lastTick, now); why != "" {
			line += ", as far as magnum can tell: " + strings.TrimPrefix(why, "stale: ") + " (`magnum status` says whether it runs)"
		}
		fmt.Fprintln(c.Stdout, line)
	}
	for i, p := range on {
		if i > 0 {
			fmt.Fprintln(c.Stdout)
		}
		stagingPrint(c.Stdout, d, p, now)
	}
	for _, repo := range repos {
		stagingPrintCleanups(c.Stdout, repo, engine.StagingCleanupsOf(deploys, repo), now)
	}
	return 0
}

// stagingPrintCleanups prints repo's cleanups of stale resolutions
// (engine.StagingCleanupsOf: the live ones, and the others of the last
// day): a line per cleanup, its env, state, step and when, then its words.
func stagingPrintCleanups(w io.Writer, repo string, recs []engine.StagingDeployRecord, now time.Time) {
	if len(recs) == 0 {
		return
	}
	fmt.Fprintf(w, "\nstale resolutions on %s's staging branches:\n", repo)
	for _, r := range recs {
		d := tui.StagingDeploy{Effect: r.Effect, Env: r.Env, Step: r.Step, Phase: r.Phase, State: r.State, Why: r.Why, Text: r.Text,
			RunURL: r.RunURL, At: r.At, Live: r.Live(), Unconfirmed: r.Unconfirmed()}
		what := "cleanup"
		switch {
		case r.State == staging.EffectNeedsYou && r.Await:
			what = "cleanup waiting for your word (`magnum staging --clean " + r.Effect + "`)"
		case r.State == staging.EffectNeedsYou:
			what = "report"
		}
		fmt.Fprintf(w, "  %s %s on staging-%s of %s: %s\n", what, r.Effect, r.Env, textx.ShortSHA(r.Cleans), tui.StagingDeploySummary(d, now))
		for _, words := range tui.StagingDeployWords(d) {
			fmt.Fprintf(w, "    %s\n", words)
		}
		if r.RunURL != "" {
			fmt.Fprintf(w, "    run %s\n", r.RunURL)
		}
	}
}

// The bounds of what --show prints on a terminal: each line clipped to
// stagingShowRunes runes, at most stagingShowLines lines (--json has them
// all, unclipped).
const (
	stagingShowRunes = 200
	stagingShowLines = 200
)

// stagingShowJSON is `magnum staging --show <effect> --json`: the cleanup,
// its stale paths and the resolution's own lines there. The lines are the
// repository's code, and repository_code is the one field that holds them.
type stagingShowJSON struct {
	Effect string            `json:"effect"`
	Repo   string            `json:"repo"`
	Env    string            `json:"env"`
	Branch string            `json:"branch"`
	Cleans string            `json:"cleans"`
	PRs    []int             `json:"prs"`
	State  string            `json:"state"`
	Why    string            `json:"why,omitempty"`
	Paths  []stagingShowPath `json:"paths"`
}

// stagingShowPath is a stale path of --show's JSON: whether magnum's
// cleanup takes its lines out (else they are yours) and the lines.
type stagingShowPath struct {
	Path    string            `json:"path"`
	Cleaned bool              `json:"cleaned"`
	Unread  string            `json:"unread,omitempty"`
	Lines   []stagingShowLine `json:"lines"`
}

// stagingShowLine is one of the resolution's own lines: its line in the
// merge's file and the line, the repository's code, as the merge holds it.
type stagingShowLine struct {
	Line           int    `json:"line"`
	RepositoryCode string `json:"repository_code"`
}

// stagingShowMain prints the resolution's own lines of stale resolution's
// cleanup id, read beside the mirror of the repository whose deploys dir
// holds it (staging.ReadCleanup): the one place they leave the record.
// The terminal gets each line quoted (strconv.Quote: no control character
// or escape sequence reaches it) and clipped; --json gets them whole, in
// repository_code alone.
func stagingShowMain(c *Context, d *actDeps, id string, o stagingOpts) int {
	mirror := staging.MirrorDir(d.Cfg.Staging.MirrorDir)
	var away []string
	for _, repo := range engine.StagingRepos(d.Cfg) {
		dir, ok := mirror(repo)
		if !ok {
			if dir != "" {
				away = append(away, repo)
			}
			continue
		}
		cl, err := staging.ReadCleanup(dir, staging.EffectID(id))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return cmdFail(c, "staging", err)
		}
		if o.json {
			return stagingWriteJSON(c, stagingShowJSONOf(cl))
		}
		stagingPrintShow(c.Stdout, cl)
		return 0
	}
	why := "no cleanup effect " + actClean(id) + " beside the staging mirrors under [staging] mirror_dir"
	if len(away) > 0 {
		why += " (the volume of " + strings.Join(away, ", ") + "'s mirror is not mounted)"
	}
	return cmdFail(c, "staging", errors.New(why))
}

// stagingShowJSONOf is cl as --show's JSON: its words made safe for a
// terminal, the lines as the record holds them.
func stagingShowJSONOf(cl staging.CleanupLines) stagingShowJSON {
	out := stagingShowJSON{Effect: string(cl.Effect), Repo: cl.Repo, Env: actClean(cl.Env.Name), Branch: actClean(cl.Env.Branch), Cleans: cl.Cleans,
		PRs: slices.Clone(cl.PRs), State: actClean(cl.State), Why: actClean(cl.Why), Paths: []stagingShowPath{}}
	for _, p := range cl.Paths {
		sp := stagingShowPath{Path: actClean(p.Path), Cleaned: p.Cleaned, Unread: actClean(p.Unread), Lines: []stagingShowLine{}}
		for _, l := range p.Lines {
			sp.Lines = append(sp.Lines, stagingShowLine{Line: l.Line, RepositoryCode: l.RepositoryCode})
		}
		out.Paths = append(out.Paths, sp)
	}
	return out
}

// stagingPrintShow prints cl: the cleanup and its words, then each stale
// path, whether magnum's cleanup takes its lines out or leaves them to you,
// and the lines, each with its line in the merge's file, quoted and clipped.
func stagingPrintShow(w io.Writer, cl staging.CleanupLines) {
	prs := make([]string, len(cl.PRs))
	for i, n := range cl.PRs {
		prs[i] = "#" + strconv.Itoa(n)
	}
	fmt.Fprintf(w, "cleanup %s of the stale resolution of %s on %s (PRs %s): %s\n", cl.Effect, textx.ShortSHA(cl.Cleans), actClean(cl.Env.Branch),
		cmp.Or(strings.Join(prs, ", "), "not known"), actClean(cl.State))
	if cl.Why != "" {
		fmt.Fprintf(w, "  %s\n", actClean(cl.Why))
	}
	shown, total := 0, 0
	for _, p := range cl.Paths {
		total += len(p.Lines)
	}
	for _, p := range cl.Paths {
		what := "yours: magnum's cleanup leaves these lines to you"
		if p.Cleaned {
			what = "magnum's cleanup takes these lines out"
		}
		fmt.Fprintf(w, "\n%s (%s)\n", actClean(p.Path), what)
		if p.Unread != "" {
			fmt.Fprintf(w, "  the lines cannot be told: %s\n", actClean(p.Unread))
			continue
		}
		fmt.Fprintf(w, "  the resolution's own lines, the repository's code as the merge %s holds it, each line quoted:\n", textx.ShortSHA(cl.Cleans))
		for _, l := range p.Lines {
			if shown == stagingShowLines {
				fmt.Fprintf(w, "  … and %d more lines (--json has them all)\n", total-shown)
				return
			}
			fmt.Fprintf(w, "  %5d  %s\n", l.Line, stagingQuoteCode(l.RepositoryCode))
			shown++
		}
	}
}

// stagingQuoteCode is a line of the repository's code as a terminal may
// show it: quoted, so a control character or an escape sequence prints as
// its escape and acts on nothing, and clipped to stagingShowRunes runes.
func stagingQuoteCode(s string) string {
	if clipped := textx.Clip(s, stagingShowRunes); clipped != s {
		return strconv.Quote(clipped) + " (clipped)"
	}
	return strconv.Quote(s)
}

// onStaging reports whether an env holds a commit of the PR: live, pushed
// or an older head.
func onStaging(s tui.StagingInfo) bool {
	switch staging.State(s.State) {
	case staging.StateLatest, staging.StatePushed, staging.StateOutdated:
		return true
	}
	return false
}

// stagingOfRef is the PR ref names: refused when its repository has no
// staging envs or it is not open (the daemon tells open PRs only).
func stagingOfRef(ctx context.Context, d *actDeps, ref string, lastTick, now time.Time) (stagingPR, error) {
	t, err := d.resolveRef(ctx, ref)
	if err != nil {
		return stagingPR{}, err
	}
	full := t.full()
	envs := engine.StagingEnvs(d.Cfg, full)
	switch {
	case len(envs) == 0:
		return stagingPR{}, fmt.Errorf("%s has no staging envs: its [[factory.repo]] in config.toml names no [[factory.repo.staging]]", full)
	case t.PR.GHState != store.GHOpen:
		return stagingPR{}, fmt.Errorf("%s is not open: magnum tells the staging status of open PRs only", d.actLabel(full, t.PR.Number))
	}
	return stagingPR{full: full, number: t.PR.Number, head: t.PR.HeadSHA, stagings: stagingShown(ctx, d.Store, envs, t.PR, lastTick, now)}, nil
}

// stagingOpenPRs are repo's open PRs in the registry, by number; none for
// a repository it does not know yet.
func stagingOpenPRs(ctx context.Context, st *store.Store, repo string) ([]store.PR, error) {
	r, err := st.RepoByFullName(ctx, repo)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return st.ListPRs(ctx, store.PRFilter{RepoID: r.ID, GHOpen: true})
}

// stagingShown is pr's staging status per env of envs, as the board reads
// it (boardStagings).
func stagingShown(ctx context.Context, st *store.Store, envs []staging.Env, pr store.PR, lastTick, now time.Time) []tui.StagingInfo {
	rec, ok := readStagingRecord(ctx, st, pr.ID)
	shown := engine.StagingShown(rec, ok, envs, pr.HeadSHA, lastTick, now)
	out := make([]tui.StagingInfo, len(shown))
	for i, s := range shown {
		out[i] = tui.StagingInfo{Env: s.Env, State: s.State, Detail: s.Detail, InTip: s.InTip, Behind: s.Behind,
			PushedAt: s.PushedAt, DeployedAt: s.DeployedAt, RunURL: s.RunURL, Why: s.Why}
	}
	return out
}

func stagingJSONOf(p stagingPR) stagingJSON {
	return stagingJSON{Ref: fmt.Sprintf("%s#%d", p.full, p.number), Head: p.head, Stagings: mapList(p.stagings, prsJSONStagingOf),
		Deploys: mapList(p.deploys, prsJSONStagingDeployOf)}
}

func stagingWriteJSON(c *Context, v any) int {
	if err := writeJSON(c.Stdout, v); err != nil {
		return cmdFail(c, "staging", err)
	}
	return 0
}

// stagingPrint prints p: its label and head, then a line per env (its name
// and the card's words), why it cannot be told and the CI run's page
// under it, then its deploys, a failed or cancelled one that a later deploy
// of the env and head supersedes as the one line the cards fold it to.
func stagingPrint(w io.Writer, d *actDeps, p stagingPR, now time.Time) {
	fmt.Fprintf(w, "%s at %s\n", d.actLabel(p.full, p.number), textx.ShortSHA(p.head))
	nameW := 0
	for _, s := range p.stagings {
		nameW = max(nameW, len(s.Env))
	}
	indent := strings.Repeat(" ", 2+nameW+2)
	folded := tui.StagingDeploysFolded(p.deploys)
	for _, s := range p.stagings {
		fmt.Fprintf(w, "  %-*s  %s\n", nameW, s.Env, tui.StagingSummary(s, now))
		if s.Why != "" {
			fmt.Fprintf(w, "%s%s\n", indent, s.Why)
		}
		if s.RunURL != "" {
			fmt.Fprintf(w, "%srun %s\n", indent, s.RunURL)
		}
		for i, dep := range p.deploys {
			if dep.Env != s.Env {
				continue
			}
			if folded[i] {
				fmt.Fprintf(w, "%s%s\n", indent, tui.StagingFoldedLine(dep))
				continue
			}
			fmt.Fprintf(w, "%sdeploy %s: %s\n", indent, dep.Effect, tui.StagingDeploySummary(dep, now))
			for _, words := range tui.StagingDeployWords(dep) {
				fmt.Fprintf(w, "%s  %s\n", indent, words)
			}
			if dep.RunURL != "" {
				fmt.Fprintf(w, "%s  run %s\n", indent, dep.RunURL)
			}
		}
	}
}
