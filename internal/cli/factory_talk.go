package cli

// `magnum factory talk`: your talk with a factory task's liaison, the agent
// that is the task's front door, or with a PR's call liaison, the agent that
// explains the calls the PR's fixer left you and posts your decision on your
// word, through the factory daemon's requests table as the screen sends its
// requests. The daemon starts the liaison (or finds it) and prompts it; the
// command then steps into its pane as the screen's o steps into a task's
// agent: herdr focuses the liaison on the factory's session, and the
// terminal on that session comes to the front.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/app"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/reveal"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/terminal"
)

const factoryTalkUsage = "talk <task|owner/name#N|PR url> | --needs-me"

// factoryTalkWait is how long the command waits for the daemon's answer to a
// talk: it starts an agent and prompts it, which takes longer than the other
// requests (factoryStartWait). A talk that has not answered by then goes on
// in the daemon; the command says so and steps into nothing.
const factoryTalkWait = 3 * time.Minute

func newFactoryTalkCmd(c *Context) *cobra.Command {
	var needsMe bool
	cmd := newCommand("", factoryTalkUsage, "talk with a factory task's liaison, or about the calls a PR's fixer left you",
		"Start the liaison of a factory task, or find it, and step into its pane: <task> is the task's id or its "+
			"Jira key, and the command waits for the daemon's answer as `start` does, longer, since the daemon "+
			"starts an agent. The liaison is one Claude agent per task, in a herdr workspace of its own in the "+
			"factory's session, working in the task's folder, never in its copy. It reads the task's files, asks "+
			"you the task's questions and explains them, and acts on your word through `magnum factory answer`, "+
			"`decide` and `retry`. Talking again finds the same liaison and its conversation, resumed if it was "+
			"parked. When you typed into its pane a moment before, its first prompt waits and the next talk sends "+
			"it. Then herdr focuses its pane and the terminal on the factory's session comes to the front. A task "+
			"that is done, stopped or failed is talked about too: its liaison explains why it ended and what it left, "+
			"and records nothing. Each talk first writes the task's newest events into its folder as timeline.md, "+
			"for the liaison to say what happened.\n\n"+
			"Given a PR (owner/name#N or its link), it talks about the decision calls the PR's fixer left you, as T "+
			"on the factory screen's call card does: the call liaison is one Claude agent per PR, in a folder of its "+
			"own, never the PR's copy, where the daemon writes the calls, the fixer's report, the calls' threads and "+
			"the PR's diff as files. It explains the calls and answers your questions, and posts a decision only on "+
			"your yes in its pane, with `magnum fix <pr> --decide`, the call card's own post: a hook refuses every "+
			"other command, reads outside its folder, and a post unless you picked \"Post it\" in its last question, "+
			"which showed each reply. A PR with no open call, or that closed or merged, is "+
			"refused. The factory parks it once the PR's calls are all answered, the PR closes or merges, or it "+
			"idled for its role's timeout.\n\n"+
			"With --needs-me it talks about the task that waits on you longest, as the running factory daemon last listed "+
			"what waits on you (needs.json, the list of `magnum factory status --json`'s needs_you): it says which task it "+
			"took, then talks as `talk <task>` does. The herdr plugin's \"Magnum: talk about the task that waits on me\" runs it.",
		func(pos []string) int {
			if needsMe {
				return runFactoryTalkNeedsMe(c, pos)
			}
			return runFactoryTalkCmd(c, pos)
		})
	cmd.Flags().BoolVar(&needsMe, "needs-me", false, "talk about the task that waits on you longest")
	return cmd
}

// runFactoryTalkNeedsMe is `factory talk --needs-me`: the talk about the
// task that waits on you longest (neediestTask), named on stdout first.
func runFactoryTalkNeedsMe(c *Context, pos []string) int {
	if len(pos) != 0 {
		return inspUsage(c, "factory talk", "--needs-me picks the task itself: name none", factoryTalkUsage)
	}
	item, err := neediestTask(c)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory talk: %v\n", err)
		return 1
	}
	fmt.Fprintf(c.Stdout, "waits on you longest: %s\n", cmp.Or(item.Words, item.Line))
	return runFactoryTalkCmd(c, []string{strconv.FormatInt(item.Task, 10)})
}

// neediestTask is the first task of what waits on you, oldest first, as
// the running factory daemon last listed it (factory.ReadNeeds): a PR or a
// blocker before it is passed over, since its liaison is a task's. No
// daemon running, a list another daemon wrote, and a list with no task in
// it are errors that say so.
func neediestTask(c *Context) (factory.NeedItem, error) {
	pid, err := factoryDaemonPID(context.Background(), c, daemonSys.runner(false, nil))
	if err != nil || pid <= 0 {
		return factory.NeedItem{}, errors.New("no factory daemon runs: nothing lists what waits on you (`magnum factory install` loads it)")
	}
	rec, ok, err := factory.ReadNeeds(c.Layout)
	if err != nil {
		return factory.NeedItem{}, err
	}
	if ok && rec.PID == pid {
		for _, it := range rec.Items {
			if it.Kind == factory.NeedTask && it.Task > 0 {
				return it, nil
			}
		}
	}
	return factory.NeedItem{}, errors.New("no task waits on you (`magnum factory status` lists the tasks)")
}

// liaisonOf is whose liaison a talk is about: a task's (task), or the call
// liaison of a PR (repo, number).
type liaisonOf struct {
	task   int64
	repo   string
	number int
}

// isCall reports whether l is a PR's call liaison.
func (l liaisonOf) isCall() bool { return l.repo != "" }

// who names l in the command's words: "the liaison", "the call liaison".
func (l liaisonOf) who() string {
	if l.isCall() {
		return "the call liaison"
	}
	return "the liaison"
}

// talkPRRef reads a PR of `factory talk`: owner/name#N or its link, never a
// bare number (a task's id) or a Jira key; ok false for none.
func talkPRRef(s string) (repo string, number int, ok bool) {
	owner, name, n, err := github.ParseRef(s, "")
	if err != nil {
		return "", 0, false
	}
	return owner + "/" + name, n, true
}

func runFactoryTalkCmd(c *Context, pos []string) int {
	if len(pos) != 1 {
		return inspUsage(c, "factory talk", "which task? its id or its Jira key; or which PR? owner/name#N", factoryTalkUsage)
	}
	if repo, number, ok := talkPRRef(pos[0]); ok {
		return runFactoryTalkPR(c, repo, number)
	}
	if !fsx.Exists(c.Layout.FactoryDB()) {
		fmt.Fprintln(c.Stderr, "magnum factory talk: the factory has no task yet (`magnum factory start` makes one)")
		return 1
	}
	if !loadDaemonGroupConfig(c, "factory talk") { // the factory's herdr session and your terminal
		return 1
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory talk: %v\n", err)
		return 1
	}
	defer reg.Close()
	ctx, stop := daemonSys.signals()
	defer stop()
	t, err := factoryTaskOf(ctx, reg, pos[0])
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory talk: %v\n", err)
		return 1
	}
	code, q := sendFactoryRequestFor(ctx, c, reg, "factory talk", factory.ReqTalk, factory.TalkPayload{TaskID: t.ID, Surface: "cli"},
		"it starts the task's liaison", factoryTalkWait)
	if code == 0 && q.State == registry.RequestDone {
		stepIntoLiaison(ctx, c, liaisonOf{task: t.ID})
	}
	return code
}

// runFactoryTalkPR is `factory talk <owner/name#N>`: the talk about the
// calls of PR number of repo (TalkPayload.PR), then the step into its call
// liaison's pane.
func runFactoryTalkPR(c *Context, repo string, number int) int {
	if !fsx.Exists(c.Layout.FactoryDB()) {
		fmt.Fprintln(c.Stderr, "magnum factory talk: the factory daemon never ran (`magnum factory install` loads it)")
		return 1
	}
	if !loadDaemonGroupConfig(c, "factory talk") { // the factory's herdr session and your terminal
		return 1
	}
	reg, err := openFactoryRegistry(c.Layout)
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory talk: %v\n", err)
		return 1
	}
	defer reg.Close()
	ctx, stop := daemonSys.signals()
	defer stop()
	ref := fmt.Sprintf("%s#%d", repo, number)
	code, q := sendFactoryRequestFor(ctx, c, reg, "factory talk", factory.ReqTalk, factory.TalkPayload{PR: ref, Surface: "cli"},
		"it starts the PR's call liaison", factoryTalkWait)
	if code == 0 && q.State == registry.RequestDone {
		stepIntoLiaison(ctx, c, liaisonOf{repo: repo, number: number})
	}
	return code
}

// stepIntoLiaison brings l, a task's liaison or a PR's call liaison, to the
// front: herdr focuses its agent on the factory's session, then the
// terminal on that session comes to the front (revealSession's call). A
// step that fails is said on stderr and the next still runs: the liaison
// talks all the same, and you may find it yourself. Off herdr (the
// factory's panes on Rex or herdr-core) the pane is shown through their
// backend instead, and where it is printed, with the backend's hint above
// it (the command's one show). It looks where the
// factory's agents run (factoryPanesNow): the recorded place while a move
// of them waits.
func stepIntoLiaison(ctx context.Context, c *Context, l liaisonOf) {
	if fb := factoryPanesNow(ctx, c.Config, c.Layout); offHerdr(fb) {
		shown, err := showLiaison(ctx, c, fb, l, func(ctx context.Context, pane string) (app.Shown, error) {
			return daemonSys.showPane(ctx, c.Config, fb, pane)
		})
		if err != nil {
			fmt.Fprintf(c.Stderr, "magnum factory talk: %v\n", err)
			return
		}
		fmt.Fprintln(c.Stdout, withHint(steppedInto(l.who(), shown), shown.Hint))
		return
	}
	session := factoryHerdrNow(ctx, c.Config, c.Layout)
	target, err := liaisonTarget(ctx, c, l)
	if err == nil {
		err = daemonSys.focusAgent(ctx, session.Socket, target)
	}
	if err != nil {
		fmt.Fprintf(c.Stderr, "magnum factory talk: could not focus %s's pane in the %s herdr session: %v\n", l.who(), session.Name, err)
	}
	out, rerr := reveal.Reveal(ctx, daemonSys.runner(false, nil), c.Config.Terminal, daemonSys.Getenv("HERDR_BIN_PATH"),
		reveal.Options{Session: session.Name})
	switch {
	case rerr != nil:
		fmt.Fprintf(c.Stderr, "magnum factory talk: bringing the terminal to the front failed: %v (fix [terminal] in config.toml)\n", rerr)
	case err == nil:
		fmt.Fprintf(c.Stdout, "you're in the pane of %s; %s\n", l.who(), out)
	}
}

// showLiaison is the step into l's pane off herdr, on the factory's panes
// at fb: its pane (liaisonSession) shown by show, which the caller says
// (steppedInto). No pane recorded, and one show cannot find, are the error.
func showLiaison(ctx context.Context, c *Context, fb terminal.Endpoint, l liaisonOf,
	show func(ctx context.Context, pane string) (app.Shown, error)) (app.Shown, error) {
	s, err := liaisonSession(ctx, c, l)
	if err != nil {
		return app.Shown{}, fmt.Errorf("could not find %s's pane in %s: %w", l.who(), fb.Where(), err)
	}
	pane := store.Deref(s.HerdrPaneID)
	if pane == "" {
		return app.Shown{}, fmt.Errorf("could not find %s's pane in %s: its session records no pane", l.who(), fb.Where())
	}
	shown, err := show(ctx, pane)
	if err != nil {
		return app.Shown{}, fmt.Errorf("could not find %s's pane in %s: %w", l.who(), fb.Where(), err)
	}
	return shown, nil
}

// steppedInto is the line of a step into who's pane off herdr: "you're in
// the pane of <who>: <where>" when the backend focused it, else "<who>'s
// pane is at <where>", with the app raised and the note (shownLine).
func steppedInto(who string, s app.Shown) string {
	if s.Focused {
		return "you're in the pane of " + who + ": " + shownLine(s)
	}
	return who + "'s pane is at " + shownLine(s)
}

// liaisonTarget is the agent to focus for l: its live session in the
// factory's agents store (its name, else its pane). No session, or no store
// yet, is an error that says so.
func liaisonTarget(ctx context.Context, c *Context, l liaisonOf) (string, error) {
	s, err := liaisonSession(ctx, c, l)
	if err != nil {
		return "", err
	}
	target := cmp.Or(store.Deref(s.AgentName), store.Deref(s.HerdrPaneID))
	if target == "" {
		return "", errors.New("the session of " + l.who() + " names no agent and no pane")
	}
	return target, nil
}

// liaisonSession is l's live session in the factory's agents store: a
// task's liaison's (runtime.LiaisonSession) or a PR's call liaison's
// (runtime.CallLiaisonSession). No session, or no store yet, is an error
// that says so.
func liaisonSession(ctx context.Context, c *Context, l liaisonOf) (store.Session, error) {
	if !fsx.Exists(c.Layout.FactoryAgentsDB()) {
		return store.Session{}, errors.New("no agent of the factory ran yet")
	}
	st, err := openFactoryAgentsStore(c.Layout)
	if err != nil {
		return store.Session{}, fmt.Errorf("the factory's agents cannot be read: %w", err)
	}
	defer st.Close()
	if l.isCall() {
		s, err := runtime.CallLiaisonSession(ctx, st, l.repo, l.number)
		if errors.Is(err, store.ErrNotFound) {
			return store.Session{}, errors.New("the PR has no call liaison live in the agents store")
		}
		return s, err
	}
	s, err := runtime.LiaisonSession(ctx, st, l.task)
	if errors.Is(err, store.ErrNotFound) {
		return store.Session{}, errors.New("the task has no liaison live in the agents store")
	}
	return s, err
}
