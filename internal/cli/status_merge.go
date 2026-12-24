package cli

// The merge line on `magnum status <pr>`: the answer to "can I merge?" of
// your own open PR (waits.MergeLineOf), the line its status comment leads
// with on GitHub and the board's card says, here in the local form ("you",
// the call's question named) right after the card's url. It comes from the
// same facts (engine.MergeLineFacts: magnum's registry and the factory's
// fix loops as the report read them), with no call to GitHub. Under it the
// look's own word and reason, as the board's card has them.

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// statusMerge is the card's answer to "can I merge?": MergeLine, the PR's
// merge line in its long local form ("merge: not yet · waits for you:
// decide \"...\" · 5 optional left"; waits.MergeLine.Local, what `magnum tui
// --json` has as open.merge_line), and Look, the look's own word and reason
// under it ("waits: CI still runs at a1b2c3d"; tui.PROpen.LookLine). Both
// are "" on a PR that is not yours, on one GitHub no longer has open, and
// Look for a look with nothing to add.
type statusMerge struct {
	MergeLine string `json:"merge_line,omitempty"`
	Look      string `json:"look,omitempty"`
}

// statusMergeOf is the merge line of pr (of repository repo, "owner/name")
// for its card at now: none unless the PR is yours (its author is one of
// config.SelfLogins, as the status comment's line and the board's are) and
// GitHub has it open. The facts are the status comment's
// (engine.MergeLineFacts), the factory's loops and clock those the report
// r read (r.fixOwners: one read of its registry) with the pause asked of it
// (engine.FactoryPaused), and, as on the board,
// facts of a magnum daemon that stopped ticking (its last tick over four
// polls old) are not current: the line then says "not known yet", never
// what the registry last held.
func statusMergeOf(ctx context.Context, d statusDeps, r statusReport, pr store.PR, repo string, now time.Time) statusMerge {
	if d.Store == nil || d.Config == nil || repo == "" || pr.GHState != store.GHOpen {
		return statusMerge{}
	}
	if a := store.Deref(pr.AuthorLogin); a == "" || !d.Config.SelfMatch()(a) {
		return statusMerge{}
	}
	owners := r.fixOwners
	loops := func() (engine.MergeFactory, error) {
		return engine.MergeFactory{Loops: owners.loops, Looks: owners.look.looks(now), Paused: engine.FactoryPaused(d.Layout, now)}, owners.err
	}
	var tick time.Time
	if r.Daemon.LastTick != nil {
		tick = *r.Daemon.LastTick
	}
	mc := magnumClock(d.Config, tick)
	f := engine.MergeLineFacts(ctx, d.Store, d.Config, loops, repo, pr, now)
	f.Fresh = f.Fresh && mc.looks(now)
	return statusMerge{MergeLine: waits.MergeLineOf(f).Local, Look: statusLook(ctx, d.Store, owners, mc, pr, repo, now)}
}

// statusLook is the look's line of your PR pr under its merge line
// (tui.PROpen.LookLine), from the verdict of who fixes it (owners): the
// factory's for a PR it fixes, stale by the factory's clock, magnum's
// (engine.KVPROpen) for every other, stale by magnum's (mc). "" when there
// is no verdict that reads.
func statusLook(ctx context.Context, st *store.Store, owners fixOwners, mc daemonClock, pr store.PR, repo string, now time.Time) string {
	var v engine.OpenVerdict
	clock := mc
	if loop, factory, _ := owners.of(pr.ID, repo, pr.Number); factory {
		if loop.Verdict == nil {
			return ""
		}
		v, clock = *loop.Verdict, owners.look
	} else {
		raw, ok, err := st.GetKV(ctx, engine.KVPROpen(pr.ID))
		if err != nil || !ok {
			return ""
		}
		if v, ok = engine.ParseOpenVerdict(raw); !ok {
			return ""
		}
	}
	line, _ := tui.PROpen{Verdict: v.Verdict, Why: v.Why, Stale: v.Stale(pr.HeadSHA, pr.UpdatedAt, clock.at, now, clock.poll)}.LookLine()
	return line
}

// statusRenderMerge prints m after the card's url: the merge line under
// the label "merge:" (its own "merge: " is the label) and the look's line
// under it. The call's question in the line is the fixer's text: cleaned
// as every untrusted text of the card is (statusSafe).
func statusRenderMerge(w io.Writer, m statusMerge) {
	if m.MergeLine == "" {
		return
	}
	fmt.Fprintf(w, "  merge:     %s\n", statusSafe(strings.TrimPrefix(m.MergeLine, "merge: "), 0))
	if m.Look != "" {
		fmt.Fprintf(w, "             %s\n", statusSafe(m.Look, 0))
	}
}
