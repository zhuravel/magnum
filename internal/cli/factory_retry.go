package cli

// `magnum factory retry`: your retry of a factory task that waits on you,
// through the factory daemon's requests table as the screen sends it. The
// task goes on at its stage, whose own checks run again; the daemon refuses
// a task that does not wait on you. With --staging, your word on a staging
// env's QA of a published task's PR, or of your own PR that no task carries
// (named by owner/name#N or its URL in place of a task). With
// --same-reason, your retry of the task and of every other task of its
// repository that waits on you for the same reason.

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
)

const factoryRetryUsage = "retry <task | owner/name#N> [--accept-qa | --accept-declined] [--staging <env> [--accept-qa | --skip]] " +
	"[--same-reason] [--surface cli|liaison]"

func newFactoryRetryCmd(c *Context) *cobra.Command {
	var acceptQA, acceptDeclined, skip, sameReason bool
	var stagingEnv string
	var where whereFlags
	cmd := newCommand("", factoryRetryUsage, "let a factory task that waits on you go on at its stage",
		"Let a factory task that waits on you (NEEDS YOU) go on at its stage, as the screen's retry does: <task> is "+
			"the task's id or its Jira key, and the command waits for the daemon's answer as `start` does. The "+
			"stage's own checks run again (a file you fixed, the local review's fresh loop after it stopped for you, "+
			"what a check kept for you, the publish's checks before any step). "+
			fmt.Sprintf("A retry at the cap of fix turns (a writer whose change the factory's checks refuse after %d fix turns "+
				"in the stage; the watchdog's nudges, resumes and the prompts of your answers spend none) runs the checks again; "+
				"for checks that still fail, the writer gets %d more fix turns, then the task waits on you again (\"does not "+
				"pass after %d more fix turns since your retry at the cap\"), and each retry at the cap gives %d again. The "+
				"agent's loop guard starts over at your retry too, so it lets those turns out rather than stop them as a loop "+
				"without progress. When your retry cannot be recorded, its answer says so: the task goes on, and the writer "+
				"gets no more fix turns. ", factory.StageFixTurns, factory.RetryFixTurns, factory.RetryFixTurns,
				factory.RetryFixTurns)+
			"A prompt whose delivery is unknown is still sent to nobody (`magnum factory let-go` lets one go, once you "+
			"looked at its pane), and a task Codex never works on stays so. When the task waits on a precheck failure and "+
			"nothing changed since (the branch's head, the precheck commands, their environment), the answer says so, and "+
			"the task still goes on. A task that "+
			"does not wait on you is refused, and so is one whose questions wait for your answers (`magnum factory answer`). "+
			"--accept-qa also accepts what QA's newest run left you at the task's head. The QA defects that block which the writer "+
			"declined with its risk, when QA's fix loop stopped for you on them: the next QA run at the task's head lets exactly "+
			"those pass, the PR body names them as accepted by you, and a new head blocks them again; only you can accept a defect "+
			"QA finds, never the writer. After a QA run that did not walk again the page of a defect the writer fixed or declined, "+
			"or did not find a decline again at the head it was made at, it lets that fix go unchecked, or accepts that decline, "+
			"at the task's head alone: the PR body names it as accepted by you, and a run at a new head walks the page again. After "+
			"a walk that reached its pages, found nothing that blocks there and could not reach a state, it accepts the states as "+
			"ones QA could not check: the task goes on at once, no walk more, with them flagged on the card and in the PR body as "+
			"accepted by you. A plain retry walks QA again: it hands a decline you did not accept to the writer once more, within "+
			"its fix turns, and a second walk that misses only states of the acceptance checks the first missed goes on with them "+
			"flagged, while one that misses a state of no acceptance check waits on you again. It sends the task's head as it "+
			"reads it, and the daemon refuses the accept, naming both, when QA's newest run is at another head. --accept-declined accepts every "+
			"finding the writer declined in the loop of a local review that stopped for you at its round limit or by your end, "+
			"at the head that stop's round reviewed, and each finding of the stop's round at the place (file and line window) of "+
			"one of them, the same complaint under that round's title, never a P0, a P1 or a product question; its answer names "+
			"every one (review-accepted.json keeps every accept at its head; answers.md names them for the later rounds). It "+
			"sends the task's head as it reads it, and the daemon refuses the accept, naming both, at a stop at another head. The stop "+
			"decides again at once, with no round, and with nothing else unsafe (no P0 or P1, a verdict that does not block, no "+
			"product question open) the stage passes to the ready card, which, like the PR body, names each place once as declined "+
			"by the writer, accepted by you, and whose w never sends it; any other reason keeps the task with you, its line naming "+
			"it, and your accept stays at that head (a decline at another head stops again). It refuses a task that does not wait "+
			"on you at such a stop (the cap's stop takes a plain retry: the fresh loop after it counts none of its declines), a "+
			"stop whose loop has no decline, a reply or a declined id that cannot be read, and what you accepted at that head "+
			"already. "+
			"--staging <env> is your word on "+
			"the staging QA of a published task's PR on that env instead (an env with qa, url and sign_in set): it walks the env "+
			"again once the PR's head is settled and live there, with --accept-qa accepts the bugs its newest walk found at its "+
			"head (a new head blocks them again), and with --skip ends the env skipped, which lets an env after it go on. "+
			"In place of a task, owner/name#N (or the PR's URL) names your own PR that no task carries, whose staging QA the "+
			"factory walks too: it takes --staging alone, as above, and the daemon refuses an env QA never walked there, and a "+
			"PR a live task carries (the task's key takes the word). "+
			"--same-reason retries the task and every other task of its repository that waits on you for the same "+
			"reason (the words of the factory's move of it to you, as its why says them), oldest first, one retry "+
			"each, as many retries of one task each do: it names them, then prints each answer, and the daemon "+
			"refuses each one alone as above. A task that does not wait on you, or waits on you for a reason this "+
			"build does not declare (an older build's), is refused before any retry is sent; the flag takes no "+
			"accept, no --staging and no PR. "+
			"--surface liaison says the factory's "+
			"liaison runs the retry for you, on your word in its chat (the default, cli, is you by hand); the factory "+
			"records it so, as for answer and decide.",
		func(pos []string) int {
			return runFactoryRetryCmd(c, acceptQA, acceptDeclined, skip, sameReason, stagingEnv, where, pos)
		})
	cmd.Flags().BoolVar(&acceptQA, "accept-qa", false, "accept what QA left you at the task's head: the writer's declines, its fixes or declines QA did not walk again, or the states QA could not reach")
	cmd.Flags().BoolVar(&acceptDeclined, "accept-declined", false, "accept every finding the writer declined in the loop the local review's stop at the round limit or by your end ended, at its head")
	cmd.Flags().StringVar(&stagingEnv, "staging", "", "a staging env of the task's published PR, or of your own PR: walk its staging QA again (with --accept-qa: accept its bugs at the head; with --skip: skip it)")
	cmd.Flags().BoolVar(&sameReason, "same-reason", false, "retry every task of the task's repository that waits on you for the same reason as it")
	cmd.Flags().BoolVar(&skip, "skip", false, "with --staging: end the env's staging QA skipped")
	cmd.Flags().StringVar(&where.surface, "surface", cliSurface, "where you give this word: "+cliSurface+" (by hand) or "+runtime.SurfaceLiaison+
		" (the factory's liaison, which runs it for you)")
	return cmd
}

func runFactoryRetryCmd(c *Context, acceptQA, acceptDeclined, skip, sameReason bool, stagingEnv string, where whereFlags, pos []string) int {
	if len(pos) != 1 {
		return inspUsage(c, "factory retry", "which task? its id or its Jira key (or your own PR, owner/name#N, with --staging)", factoryRetryUsage)
	}
	pr, isPR, err := retryPR(pos[0])
	switch {
	case err != nil:
		return inspUsage(c, "factory retry", err.Error(), factoryRetryUsage)
	case sameReason && (isPR || stagingEnv != "" || acceptQA || acceptDeclined):
		return inspUsage(c, "factory retry", "--same-reason retries the tasks that wait on you for one reason: it takes no PR, no --staging and no accept",
			factoryRetryUsage)
	case isPR && stagingEnv == "":
		return inspUsage(c, "factory retry", "a PR takes --staging <env>: your word on its staging QA (a task's retry names the task)", factoryRetryUsage)
	case skip && stagingEnv == "":
		return inspUsage(c, "factory retry", "--skip skips a staging env's QA: name it with --staging", factoryRetryUsage)
	case skip && acceptQA:
		return inspUsage(c, "factory retry", "--staging takes --accept-qa or --skip, not both", factoryRetryUsage)
	case acceptDeclined && stagingEnv != "":
		return inspUsage(c, "factory retry", "--accept-declined accepts the local review's declines: it takes no --staging", factoryRetryUsage)
	case acceptDeclined && acceptQA:
		return inspUsage(c, "factory retry", "--accept-qa accepts what QA left you, --accept-declined the local review's declines: one at a time",
			factoryRetryUsage)
	}
	surface, _, err := where.resolve()
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory retry: %v\n", err)
		return 2
	}
	if !fsx.Exists(c.Layout.FactoryDB()) {
		fmt.Fprintln(c.Stderr, "magnum factory retry: the factory has no task yet (`magnum factory start` makes one)")
		return 1
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory retry: %v\n", err)
		return 1
	}
	defer reg.Close()
	ctx, stop := daemonSys.signals()
	defer stop()
	if isPR { // your own PR that no task carries: the daemon reads its QA record
		p := factory.RetryPayload{Surface: surface, AcceptQA: acceptQA, Staging: stagingEnv, Skip: skip, Repo: pr.Repo, Number: pr.Number}
		return sendFactoryRequest(ctx, c, reg, "factory retry", factory.ReqRetry, p, "it takes your word on the env's staging QA")
	}
	t, err := factoryTaskOf(ctx, reg, pos[0])
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory retry: %v\n", err)
		return 1
	}
	if sameReason {
		return retrySameReason(ctx, c, reg, t, surface)
	}
	then := "it lets the task go on"
	if stagingEnv != "" {
		then = "it takes your word on the env's staging QA"
	}
	p := factory.RetryPayload{TaskID: t.ID, Surface: surface, AcceptQA: acceptQA, AcceptDeclined: acceptDeclined, Staging: stagingEnv, Skip: skip}
	if acceptDeclined || acceptQA && stagingEnv == "" {
		p.Head = t.HeadSHA // the head the task has as you run the command: the daemon refuses the accept at a stop or a QA run at another
	}
	return sendFactoryRequest(ctx, c, reg, "factory retry", factory.ReqRetry, p, then)
}

// retryPR reads arg as your own PR (owner/name#N, or its URL on GitHub);
// isPR is false for a task's id or key, which names no PR. A PR reference
// that does not parse (no owner, a bad number) is an error.
func retryPR(arg string) (pr factory.PRRef, isPR bool, err error) {
	if !strings.Contains(arg, "#") && !strings.Contains(arg, "/pull/") {
		return factory.PRRef{}, false, nil
	}
	owner, name, n, err := github.ParseRef(arg, "")
	if err != nil {
		return factory.PRRef{}, true, fmt.Errorf("%s names no PR as owner/name#N or its URL: %w", arg, err)
	}
	return factory.PRRef{Repo: owner + "/" + name, Number: n}, true, nil
}

// retrySameReason sends your retry of task t and of every other task of its
// repository that waits on you for the same reason (waitReason), oldest
// first, one request each, and prints each answer; its exit code is the
// worst of theirs. A task that does not wait on you, or waits on you for no
// reason this build declares, is refused before anything is sent.
func retrySameReason(ctx context.Context, c *Context, reg *registry.Registry, t registry.Task, surface string) int {
	if t.State != registry.TaskNeedsYou {
		fmt.Fprintf(c.Stderr, "magnum factory retry: %s is %s, not waiting on you: there is nothing to retry\n", factory.TaskKey(t), t.State)
		return 1
	}
	reason, err := waitReason(ctx, reg, t)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory retry: %v\n", err)
		return 1
	}
	if reason == "" {
		fmt.Fprintf(c.Stderr, "magnum factory retry: %s waits on you for a reason this build does not declare: "+
			"`magnum factory retry %d` retries it alone\n", factory.TaskKey(t), t.ID)
		return 1
	}
	all, err := reg.Tasks(ctx)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory retry: %v\n", err)
		return 1
	}
	var same []registry.Task
	var keys []string
	for _, o := range all {
		if o.Repo != t.Repo {
			continue
		}
		r, err := waitReason(ctx, reg, o)
		if err != nil {
			fmt.Fprintf(c.Stderr, "magnum factory retry: %v\n", err)
			return 1
		}
		if r == reason {
			same, keys = append(same, o), append(keys, factory.TaskKey(o))
		}
	}
	fmt.Fprintf(c.Stdout, "Retry %s of %s that wait on you because %s: %s\n", plural(len(same), "task"), t.Repo, reason, strings.Join(keys, ", "))
	code := 0
	for _, o := range same {
		p := factory.RetryPayload{TaskID: o.ID, Surface: surface}
		code = max(code, sendFactoryRequest(ctx, c, reg, "factory retry", factory.ReqRetry, p, "it lets the task go on"))
	}
	return code
}

// waitReason is why task t waits on you: the words of the factory's move of
// it to you (factory.OnYouReason of its spans); none for a task that is not
// waiting on you, which takes no retry.
func waitReason(ctx context.Context, reg *registry.Registry, t registry.Task) (string, error) {
	if t.State != registry.TaskNeedsYou {
		return "", nil
	}
	spans, err := reg.Spans(ctx, t.ID)
	if err != nil {
		return "", err
	}
	return factory.OnYouReason(spans), nil
}
