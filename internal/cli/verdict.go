package cli

// `magnum approve` and `magnum request-changes`: the reviewer's own verdict
// on the head magnum reviewed, posted by the daemon as the PR's identity
// (engine.requestVerdict). For repositories whose policy lets magnum only
// comment, and for overriding its event. `approve --as` the watch's
// auto_approve_as posts the operator's own approval, which GitHub counts.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

type verdictOpts struct {
	message, as string
	force, json bool
}

// The usage lines (cobra Use) of the verdict commands.
const (
	requestChangesUsage = "request-changes <ref> [-m TEXT] [--force] [--json]"
	approveUsage        = "approve <ref> [-m TEXT] [--as IDENTITY] [--force] [--json]"
)

func newApproveCmd(c *Context) *cobra.Command {
	return newVerdictCmd(c, "approve", engine.ReqApprove, "approve a PR magnum reviewed, as its posting identity or as you",
		"Post an APPROVE review on the head magnum reviewed, as the PR's posting identity, with a body that "+
			"names magnum's review (and -m's words first). For a repository where magnum only comments, or when "+
			"you decide differently from its review. The PR's head must still be the reviewed one (--force posts "+
			"on the reviewed head anyway). Like magnum's own approvals it is withdrawn when real new commits "+
			"land, unless the repository keeps approvals; magnum's later rounds never dismiss it otherwise.\n\n"+
			"GitHub never counts an App's approval toward a branch's required approvals: --as with the watch's "+
			"auto_approve_as (your own gh account) posts your approval instead, the board's A on a row that needs "+
			"you (\"✔ needs you\", \"✔ lift your ✗\"). It is refused where magnum would not approve as you on its "+
			"own (a draft, a muted PR, a head magnum has not reviewed, a review that found something to fix), "+
			"but not for your own changes request or stop, and it is followed like an automatic approval: a later "+
			"review that finds something to fix withdraws it, and `magnum unapprove` (the board's D) does too. "+
			"--as with the PR's posting identity is the approval without it.")
}

func newRequestChangesCmd(c *Context) *cobra.Command {
	return newVerdictCmd(c, "request-changes", engine.ReqRequestChanges, "request changes on a PR magnum reviewed, as its posting identity",
		"Post a REQUEST_CHANGES review on the head magnum reviewed, as the PR's posting identity, with a body "+
			"that names magnum's review and its findings (and -m's words first). It stands until you approve "+
			"or dismiss it: magnum's later rounds never dismiss it as their own stale review. The PR's head must "+
			"still be the reviewed one (--force posts on the reviewed head anyway). An approval magnum posted as "+
			"you (auto_approve_as) that stands on the PR is withdrawn first, since GitHub would count it next to "+
			"the changes request.")
}

func newVerdictCmd(c *Context, name, req, summary, long string) *cobra.Command {
	var o verdictOpts
	usage := requestChangesUsage
	if req == engine.ReqApprove {
		usage = approveUsage
	}
	cmd := newCommand(groupAct, usage, summary, long, func(pos []string) int { return runVerdict(c, name, req, usage, o, pos) })
	fs := cmd.Flags()
	fs.StringVarP(&o.message, "message", "m", "", "your words, put before magnum's line in the review body")
	if req == engine.ReqApprove {
		fs.StringVar(&o.as, "as", "", "the identity to approve as: the watch's auto_approve_as (your own account, whose approval GitHub counts) or the PR's posting identity")
		_ = cmd.RegisterFlagCompletionFunc("as", completeFlag(c.completeLiveIdentities))
	}
	fs.BoolVar(&o.force, "force", false, "post on the reviewed head although the PR moved on since")
	fs.BoolVar(&o.json, "json", false, "print the request outcome as JSON")
	cmd.ValidArgsFunction = completeFirst(c.completePRs)
	return cmd
}

func runVerdict(c *Context, name, req, usage string, o verdictOpts, pos []string) int {
	switch {
	case len(pos) == 0:
		return actUsage(c, name, "which PR?", usage)
	case len(pos) > 1:
		return actUsage(c, name, "one PR at a time", usage)
	}
	if o.as != "" {
		if code, refused := refuseInAgentPane(c, name); refused {
			return code
		}
	}
	d, err := actNewDeps(c, actFull)
	if err != nil {
		return cmdFail(c, name, err)
	}
	defer d.Close()
	ctx, stop := signalContext()
	defer stop()
	return verdictMain(ctx, c, d, name, req, pos[0], o)
}

// agentPaneEnv are variables magnum sets in the panes of a PR's review
// workspace (engine paneEnv), where the review agents run, and in the
// staging resolver's pane (MAGNUM_STAGING_RESOLVE, engine resolvePaneEnv),
// and nowhere else.
var agentPaneEnv = []string{"MAGNUM_REPORT_DIR", "MAGNUM_PR_URL", "MAGNUM_STAGING_RESOLVE"}

// refuseInAgentPane refuses (exit 1) a command that acts for the operator
// (approve --as, unapprove, mute, ignore, pause, fix, whiteboard, settings)
// when it runs in a review agent's pane or the staging resolver's, which
// carry agentPaneEnv: the agent reads the PR, or a staging branch that
// coworkers write, whose text may steer it to approve, unapprove, mute,
// pause or deploy for the operator. It is defense in depth on top of the agents running
// with full permissions, since an agent could unset the variables; the
// commands the roles run (post-review, db-lock, the fixer's fix-reply) are
// never refused. magnum comment refuses these panes and the factory's
// agents' on its own, as a wrong line (exit 2, commentPaneEnv). The other
// commands have no such guard (resume, snooze, star, release, unpin,
// codex-flag and retro among them).
func refuseInAgentPane(c *Context, name string) (code int, refused bool) {
	for _, k := range agentPaneEnv {
		if os.Getenv(k) != "" {
			return cmdFail(c, name, fmt.Errorf("run this from your own terminal: a review agent's shell cannot act for the operator (%s is set)", k)), true
		}
	}
	if name != "fix" && os.Getenv(callPaneEnv) != "" { // fix checks its own (refuseCallPaneFix)
		return cmdFail(c, name, callPaneRefusal()), true
	}
	return 0, false
}

// callPaneEnv is the variable the factory sets in a PR's call liaison's
// pane (factory/runtime's callEnv): the PR, owner/name#N. The commands that
// act for the operator refuse that pane as they refuse agentPaneEnv's, and
// so does magnum comment, but for `magnum fix <its PR> --decide`, the
// liaison's one command and the call card's own post (refuseCallPaneFix).
// Its PreToolUse hook (`magnum factory call-guard`) refuses every other
// command before it runs; this is the fence behind the hook.
const callPaneEnv = "MAGNUM_FACTORY_CALL"

// callPaneRefusal is what a command says in a call liaison's pane.
func callPaneRefusal() error {
	return fmt.Errorf("run this from your own terminal: a PR's call liaison runs `magnum fix <its PR> --decide` alone (%s is set)", callPaneEnv)
}

// refuseCallPaneFix refuses (exit 1), in a PR's call liaison's pane
// (callPaneEnv), every fix but --decide on that PR, with --dry-run at most
// beside it; anywhere else it refuses nothing.
func refuseCallPaneFix(c *Context, o fixOpts, pos []string) (code int, refused bool) {
	key := os.Getenv(callPaneEnv)
	if key == "" {
		return 0, false
	}
	ok := len(o.decide) > 0 && !o.off && !o.on && !o.done && !o.ci && !o.dropPush && !o.wait && !o.drained && !o.merge &&
		!o.drop && o.handover == "" && len(pos) == 1 && samePRRef(pos[0], key)
	if !ok {
		return cmdFail(c, "fix", callPaneRefusal()), true
	}
	return 0, false
}

// samePRRef reports whether refs a and b name one PR (owner/name#N or its
// link, any case).
func samePRRef(a, b string) bool {
	ao, an, anum, err := github.ParseRef(a, "")
	if err != nil {
		return false
	}
	bo, bn, bnum, err := github.ParseRef(b, "")
	return err == nil && anum == bnum && strings.EqualFold(ao, bo) && strings.EqualFold(an, bn)
}

// verdictMain resolves the PR and hands the verdict to the daemon.
func verdictMain(ctx context.Context, c *Context, d *actDeps, name, req, ref string, o verdictOpts) int {
	t, err := targetResolve(ctx, d, ref, "", "")
	if err != nil {
		return cmdFail(c, name, verbFix(name, err))
	}
	if !t.hasPR() {
		return cmdFail(c, name, fmt.Errorf("%s names no PR", ref))
	}
	payload := engine.VerdictPayload{PRTarget: t.prTarget(), Message: o.message, Force: o.force, As: o.as}
	return submitAndReport(ctx, c, d, name, d.actLabel(t.full(), t.PR.Number), req, payload, o.json)
}

// submitAndReport hands a verdict to the daemon, waits briefly for its
// answer and prints it. A verdict posts to GitHub: with no daemon to post it
// now it is refused, never left queued to post whenever a daemon starts.
func submitAndReport(ctx context.Context, c *Context, d *actDeps, name, label, req string, payload any, asJSON bool) int {
	q := d.quick()
	q.NeedDaemon = true
	out, err := d.reqs().send(ctx, req, payload, q)
	if err != nil {
		if errors.Is(err, errNoDaemon) {
			err = fmt.Errorf("%s %s: nothing was queued: %w", name, label, err)
		}
		return cmdFail(c, name, err)
	}
	if asJSON {
		_ = writeJSON(c.Stdout, out.view())
		return out.jsonCode()
	}
	return out.print(c.Stdout, c.Stderr)
}

// prsApproveAs names, on each board row that needs the operator (NeedsMe,
// once prsAutoApprovals cleared the rows approved as them), whom A approves
// it as: the watch's auto_approve_as, with why the daemon would refuse it
// now (engine.OperatorApprovalRefusal on the registry's PR and sums,
// magnum's latest posted rounds). A row whose watch names none keeps nil,
// and A refuses it.
func prsApproveAs(ctx context.Context, st *store.Store, cfg *config.Config, rows []store.BoardRow, sums map[int64]store.ReviewSummary,
	out []tui.PRBoardRow) error {
	for i, r := range rows {
		if out[i].NeedsMe == "" {
			continue
		}
		id := engine.ApproveAsFor(cfg, r.Owner+"/"+r.Name)
		if id == nil {
			continue
		}
		pr, err := st.PRByID(ctx, r.PRID)
		if err != nil {
			return err
		}
		var sum *store.ReviewSummary
		if s, ok := sums[r.PRID]; ok {
			sum = &s
		}
		out[i].ApproveAs = &tui.ApproveAs{Identity: id.Name, Login: cmp.Or(id.Login, id.Name),
			Refusal: engine.OperatorApprovalRefusal(pr, sum, id.Login)}
	}
	return nil
}
