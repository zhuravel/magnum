package cli

// `magnum factory override`: your override of an answer the factory gave a
// task's question from your past answers ([factory] past_answers), through
// the factory daemon's requests table as the screen's o sends it. Without
// an answer it lists the task's answers given from your past answers.

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/tui"
)

const factoryOverrideUsage = "override <task> [<revision>.]<question> [--option <n> | --text <file>] [--surface cli|liaison]"

// factoryOverrideFlags are the flags of `magnum factory override`.
type factoryOverrideFlags struct {
	option int
	text   string
	where  whereFlags
}

func newFactoryOverrideCmd(c *Context) *cobra.Command {
	var f factoryOverrideFlags
	cmd := newCommand("", factoryOverrideUsage, "override an answer the factory gave from your past answers",
		"Override an answer the factory gave one of a task's questions from your past answers ([factory] past_answers), "+
			"as the screen's o does: <task> is the task's id or its Jira key, and <question> is the question's number "+
			"(from 1) in its revision, which `<revision>.<question>` names (`2.1`), the newest revision that holds such "+
			"an answer at that number without one. Without --option or --text it lists the task's answers from your "+
			"past answers, with their numbers and where each came from. --option <n> takes the question's option n "+
			"(from 1), --text <file> your own words (- for stdin); the answer it has is refused. The answer becomes "+
			"yours, the answer of yours it cited is barred from later answers, and the task follows your answer as it "+
			"follows another answer to a question coding went on: before coding the judge's amend follows it; in "+
			"coding the judge amends the report, then the writer follows it; past coding the task goes back to "+
			"coding; once its PR is out it is recorded only, and the PR does not change by itself. --surface liaison "+
			"says the factory's liaison runs it for you, as for answer.",
		func(pos []string) int { return runFactoryOverrideCmd(c, f, pos) })
	cmd.Flags().IntVar(&f.option, "option", 0, "the number of the option that answers the question (from 1)")
	cmd.Flags().StringVar(&f.text, "text", "", "the file whose text answers the question in your own words (- for stdin)")
	cmd.Flags().StringVar(&f.where.surface, "surface", cliSurface, "where you give this word: "+cliSurface+" (by hand) or liaison "+
		"(the factory's liaison, which runs it for you)")
	return cmd
}

func runFactoryOverrideCmd(c *Context, f factoryOverrideFlags, pos []string) int {
	switch {
	case len(pos) == 0 || len(pos) > 2:
		return inspUsage(c, "factory override", "which task, and which question?", factoryOverrideUsage)
	case f.option != 0 && f.text != "":
		return inspUsage(c, "factory override", "--option or --text, not both", factoryOverrideUsage)
	case f.option < 0:
		return inspUsage(c, "factory override", "--option counts from 1", factoryOverrideUsage)
	case len(pos) == 1 && (f.option != 0 || f.text != ""):
		return inspUsage(c, "factory override", "which question? its number, or <revision>.<question>", factoryOverrideUsage)
	case len(pos) == 2 && f.option == 0 && f.text == "":
		return inspUsage(c, "factory override", "with what? --option <n> or --text <file>", factoryOverrideUsage)
	}
	surface, _, err := f.where.resolve()
	if err != nil {
		return inspUsage(c, "factory override", err.Error(), factoryOverrideUsage)
	}
	if !fsx.Exists(c.Layout.FactoryDB()) {
		fmt.Fprintln(c.Stderr, "magnum factory override: the factory has no task yet (`magnum factory start` makes one)")
		return 1
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory override: %v\n", err)
		return 1
	}
	defer reg.Close()
	ctx, stop := daemonSys.signals()
	defer stop()
	t, err := factoryTaskOf(ctx, reg, pos[0])
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory override: %v\n", err)
		return 1
	}
	all, err := reg.Questions(ctx, t.ID)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory override: %v\n", err)
		return 1
	}
	if len(pos) == 1 {
		return printPastAnswers(c, t, all)
	}
	q, err := pastQuestionOf(t, all, pos[1])
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory override: %v\n", err)
		return 1
	}
	answer, err := overrideAnswer(q, f)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory override: %v\n", err)
		return 1
	}
	p := factory.OverridePayload{TaskID: t.ID, Revision: q.Revision, Question: q.Index, Answer: answer, Surface: surface}
	return sendFactoryRequest(ctx, c, reg, "factory override", factory.ReqOverride, p, "it takes your override")
}

// pastQuestionOf is the question of task t (all its questions) that place
// names: "<revision>.<question>", or "<question>" in the newest revision
// that holds an answer from your past answers at that number; it must be
// one such answer.
func pastQuestionOf(t registry.Task, all []registry.Question, place string) (registry.Question, error) {
	revText, numText, dotted := strings.Cut(place, ".")
	if !dotted {
		revText, numText = "", place
	}
	n, err := strconv.Atoi(numText)
	rev := 0
	if err == nil && dotted {
		rev, err = strconv.Atoi(revText)
	}
	if err != nil || n < 1 || (dotted && rev < 1) {
		return registry.Question{}, fmt.Errorf("%q: a question is its number from 1, or <revision>.<question> (`2.1`)", place)
	}
	var found registry.Question
	for _, q := range all {
		if q.Index == n-1 && (q.Revision == rev || (rev == 0 && q.FromPast())) {
			found = q
		}
	}
	switch {
	case found.ID == 0:
		return found, fmt.Errorf("%s has no question %s (`magnum factory override %d` lists its answers from your past answers)", factory.TaskKey(t), place, t.ID)
	case !found.FromPast():
		return found, fmt.Errorf("question %d of revision %d of %s was not answered from your past answers", n, found.Revision, factory.TaskKey(t))
	}
	return found, nil
}

// overrideAnswer is the answer f gives question q: its option --option, or
// the text of --text's file.
func overrideAnswer(q registry.Question, f factoryOverrideFlags) (string, error) {
	if f.option > 0 {
		if f.option > len(q.Options) {
			return "", fmt.Errorf("question %d of revision %d has %d options, not %d", q.Index+1, q.Revision, len(q.Options), f.option)
		}
		return q.Options[f.option-1].Label, nil
	}
	b, err := readArgFile(f.text)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		return "", fmt.Errorf("%s is empty: the override needs your answer", f.text)
	}
	return text, nil
}

// printPastAnswers lists the answers of task t's questions (all) the factory
// gave from your past answers that stand: each by its place, its answer and
// its options, numbered as --option takes them.
func printPastAnswers(c *Context, t registry.Task, all []registry.Question) int {
	n := 0
	for _, q := range all {
		if !q.FromPast() {
			continue
		}
		n++
		fmt.Fprintf(c.Stdout, "%d.%d %s\n   answered from your past answers: %s\n", q.Revision, q.Index+1, q.Text, q.Answer)
		for i, o := range q.Options {
			fmt.Fprintf(c.Stdout, "   %d. %s\n", i+1, o.Label)
		}
	}
	if n == 0 {
		fmt.Fprintf(c.Stdout, "%s has no answer from your past answers to override\n", factory.TaskKey(t))
	}
	return 0
}

// Override sends your override of the answer the factory gave question idx
// (from 0) of revision rev of task taskID from your past answers, as `magnum
// factory override` does: the screen asked y/N first.
func (a *factoryActions) Override(ctx context.Context, taskID int64, rev, idx int, answer string) (tui.ActionResult, error) {
	return a.send(ctx, factory.ReqOverride, factory.OverridePayload{TaskID: taskID, Revision: rev, Question: idx, Answer: answer,
		Surface: screenSurface})
}
