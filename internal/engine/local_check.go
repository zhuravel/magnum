package engine

// The re-review of a factory fix on its local round (DECISIONS "Magnum's
// re-review of a factory fix builds on its local round"; T5b of the fix
// loop's move). The factory's fixer runs a local review round before it
// pushes, and its request for magnum's forced re-review of the push names
// that round (fixwork.LocalRound: the cycle's id in the factory's registry
// and the head it reviewed). On an own PR, dispatch reads the round by its
// id (Deps.FactoryCycleOf) where it sets the forced round's kind
// (planLocalCheck):
//
//   - the local check, by default: when the round ended clean
//     (registry.ExitClean) at the pushed head, which it left as it found
//     it, and its judge prompt (with the shared blocks, config.Prompt.Hash)
//     and judge skill (the registry's skill_hash) hash as this daemon's
//     judge's, loaded at its start (config.Config.SkillSum), the judge alone
//     runs, as a delta check does: in its own session at its rereview
//     effort, no triage, no rerun and no restart on a push; it reads the
//     local round's verdict and reviewers' reports, the commits since its
//     last review and the threads, and the delta check's approval rules
//     hold it (the approval hold, the approval's gates);
//   - every other round (not clean, another head, another prompt or skill,
//     a round the registry no longer holds, a due full pass, a head the
//     checkout finds the round did not review, a fresh judge without a
//     review to build on) is the prior round of a full re-review;
//   - a registry or a round that cannot be read gets a full re-review
//     without the round's file, with one log line: the review side fails
//     open.
//
// Either way the round writes what the factory kept of its local round for
// the judge (local-round.json in the report directory, its reports copied
// beside it: pipeline.RoundInput.FactoryRound), and it stays the factory's
// re-review: the round's end names its FixRef (fix.factory_round), which
// the factory reads as it reads any end of its re-review.

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factoryread"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/textx"
)

// localCheckWords names a local check where a round's kind is said (a dry
// run's plan, the round's start).
const localCheckWords = "local check (the judge alone on the factory's local round)"

// factoryRound is the factory's local round a forced re-review of the
// factory's push was asked with (roundJob.factoryRound), as dispatch read
// it: the request's round, the registry's cycle of it, whether the registry
// no longer holds it (gone), why it cannot be read (unread: the round then
// runs as a plain re-review) and why the round runs in full rather than as
// the local check (why, "" for the local check).
type factoryRound struct {
	req    fixwork.LocalRound
	cycle  factoryread.ReviewCycle
	gone   bool
	unread string
	why    string
}

// runInFull makes job, whose factory round fr is, a full re-review for why:
// the local round stays its prior round. A nil fr, or one already in full,
// changes nothing.
func (fr *factoryRound) runInFull(job *roundJob, why string) {
	if fr == nil || !job.localCheck {
		return
	}
	job.localCheck, fr.why = false, why
}

// factoryCycleReader is Deps.FactoryCycleOf over the factory's registry at
// path (factoryread.CycleOf, read only).
func factoryCycleReader(path string) func(ctx context.Context, id int64) (factoryread.ReviewCycle, error) {
	return func(ctx context.Context, id int64) (factoryread.ReviewCycle, error) {
		return factoryread.CycleOf(ctx, path, id)
	}
}

// planLocalCheck reads, for job, a re-review dispatch plans, the factory's
// local round its request named (job.factoryRound) and decides whether it
// runs as the local check (job.localCheck): only for an own PR's forced
// re-review of the factory's push that names a round, never a post-merge
// review. A request without a round, a PR that is not your own, and no
// reader (Deps.FactoryCycleOf) leave the round as it is today.
func (e *Engine) planLocalCheck(ctx context.Context, job *roundJob) {
	r := job.fixRef
	if r == nil || r.LocalRound == nil || !job.pr.Forced || job.postMerge || !e.ownPR(job.pr) || e.d.FactoryCycleOf == nil {
		return
	}
	fr := &factoryRound{req: *r.LocalRound}
	job.factoryRound = fr
	if fr.req.Cycle <= 0 {
		fr.unread = "the request names no cycle of the factory's registry"
		return
	}
	c, err := e.d.FactoryCycleOf(ctx, fr.req.Cycle)
	switch {
	case errors.Is(err, factoryread.ErrNoCycle):
		fr.gone, fr.why = true, "the factory's registry no longer holds the round"
		return
	case err != nil:
		fr.unread = err.Error()
		return
	}
	fr.cycle, fr.why = c, e.localCheckWhy(ctx, job, c, fr.req, r.FixRef)
	job.localCheck = fr.why == ""
}

// localCheckWhy is why the local round c, which the request names as req,
// does not let the factory's re-review of fix run as the local check, ""
// when it does: it ended clean, at the head the request names, which it
// left as it found it and which the factory pushed, and its judge prompt
// and skill hash as this daemon's judge's (judgeHashes).
func (e *Engine) localCheckWhy(ctx context.Context, job *roundJob, c factoryread.ReviewCycle, req fixwork.LocalRound, fix fixwork.FixRef) string {
	switch {
	case c.Ended.IsZero():
		return "the local round had not ended"
	case !c.Clean():
		return "the local round was not clean (" + cycleExitWords(c.Exit) + ")"
	case c.HeadBefore != req.SHA:
		return fmt.Sprintf("the local round reviewed %s, not %s, which the request names", textx.ShortSHA(c.HeadBefore), textx.ShortSHA(req.SHA))
	case c.HeadAfter != c.HeadBefore:
		return fmt.Sprintf("the local round left %s, not the head it reviewed", textx.ShortSHA(c.HeadAfter))
	case req.SHA != fix.Head:
		return fmt.Sprintf("the local round reviewed %s, and the factory pushed %s", textx.ShortSHA(req.SHA), textx.ShortSHA(fix.Head))
	}
	prompt, skill, err := e.judgeHashes(ctx, job)
	switch {
	case err != nil:
		return "this daemon's judge prompt and skill cannot be hashed (" + err.Error() + ")"
	case req.PromptHash == "":
		return "the request names no hash of the local round's judge prompt"
	case req.PromptHash != prompt:
		return fmt.Sprintf("the local round's judge prompt (%s) is not this daemon's (%s)", textx.Clip(req.PromptHash, 16), prompt)
	case c.SkillHash != skill:
		return fmt.Sprintf("the local round's judge skill (%s) is not this daemon's (%s)", shortSum(c.SkillHash), shortSum(skill))
	}
	return ""
}

// cycleExitWords names a local round's exit: the loop's exit, or that the
// loop went on after it.
func cycleExitWords(exit string) string {
	if exit == "" {
		return "the local review went on after it"
	}
	return "it ended " + exit
}

// judgeHashes are the hashes of the judge job's round runs, as this daemon
// loaded it at its start (the prompt snapshot): its prompt with the judge
// prompts' shared blocks (config.Prompt.Hash, the factory's hash of a
// role's prompt) and the SHA-256 of its skill (config.Config.SkillSum, as
// the factory hashes its local round's judge skill).
func (e *Engine) judgeHashes(ctx context.Context, job *roundJob) (prompt, skill string, err error) {
	judges := judgeAlone(e.rolesForPR(ctx, &job.watch, job.pr.ID))
	if len(judges) == 0 {
		return "", "", errors.New("the PR's watch has no judge")
	}
	j := judges[0]
	p, err := e.cfg.ResolvePrompt(j.Prompt)
	if err != nil {
		return "", "", err
	}
	if skill, err = e.cfg.SkillSum(config.SkillPath(j.Skill, e.d.Layout)); err != nil {
		return "", "", err
	}
	return p.Hash(), skill, nil
}

// settleFactoryRound settles, at the round's setup, the factory round
// dispatch read for job (job.factoryRound), into rs: the file its judge
// reads (rs.factory), with the reports read from the round's own folder,
// the one its cycle names (factoryread.ReviewCycle.Folder: the task's
// directory, or the PR work's for a fix cycle's round), inside it
// (factoryread.RoundFilesOf). A round that cannot be read, its folder's
// files included, runs as a plain re-review without the file, with one log
// line. The local check stands only on the head the round reviewed: a
// checkout that finds another head, or a round of the same head
// (confirmSameHead: the judge re-decides its review there), runs in full
// (round.local_check_dropped), and so does one whose file cannot be
// written for its judge, here before the roles are trimmed to it.
func (e *Engine) settleFactoryRound(ctx context.Context, job *roundJob, rs *roundSetup) {
	fr := job.factoryRound
	if fr.unread != "" {
		e.localRoundUnread(job, fr, fr.unread)
		return
	}
	out := &pipeline.FactoryRound{Cycle: fr.req.Cycle, SHA: fr.req.SHA, Gone: fr.gone}
	if !fr.gone {
		c := fr.cycle
		files, err := factoryread.RoundFilesOf(c.Folder(e.d.Layout), c.N, e.reviewerReports())
		if err != nil {
			e.localRoundUnread(job, fr, err.Error())
			return
		}
		out.Task, out.Work, out.N, out.SHA, out.Exit = c.TaskID, c.WorkID, c.N, c.HeadBefore, c.Exit
		out.Outcome, out.Verdict, out.Counts, out.Missing = files.Outcome, files.Verdict, files.Counts, files.Missing
		for _, r := range files.Reports {
			out.Reports = append(out.Reports, pipeline.FactoryReport{Name: r.Name, Data: r.Data, Judge: r.Judge})
		}
	}
	if job.localCheck {
		drop := ""
		switch {
		case rs.sameHead:
			drop = "the head is the one magnum reviewed last: the judge re-decides its review of it"
		case rs.target != fr.cycle.HeadBefore:
			drop = fmt.Sprintf("the checkout found %s, which the local round did not review", textx.ShortSHA(rs.target))
		default: // the judge alone builds on the file: written now, before the roles are trimmed to it (P3-1 on T5b)
			out.Check = true
			if _, err := pipeline.WriteFactoryRound(e.d.Layout.ReviewDir(job.repo.Owner, job.repo.Name, job.pr.Number, rs.target), *out); err != nil {
				drop = "the factory's local round could not be written for its judge (" + textx.Clip(err.Error(), 300) + ")"
			}
		}
		if drop != "" {
			fr.runInFull(job, drop)
			e.event(ctx, "info", prSubject(job.repo, job.pr.Number), "round.local_check_dropped", "a full re-review instead of the local check: "+drop,
				map[string]any{"local_round": fr.req.Cycle, "local_sha": fr.req.SHA, "target_sha": rs.target})
		}
	}
	out.Check, out.Why = job.localCheck, fr.why
	rs.factory, rs.localCheck = out, job.localCheck
}

// localRoundUnread fails open on the factory round fr of job, which cannot
// be read (why): the round runs as a plain forced re-review, without the
// local round's file, and one log line says so.
func (e *Engine) localRoundUnread(job *roundJob, fr *factoryRound, why string) {
	job.localCheck, job.factoryRound = false, nil
	e.log.Warn("the factory's local round cannot be read: its re-review runs as a plain one, without it", "pr", job.pr.ID,
		"cycle", fr.req.Cycle, "err", why)
}

// reviewerReports are the report files of the configured reviewer roles
// (config.Role.ReportFile; never a judge's, a fixer's or a whiteboard's):
// the reports of a local round its folder may hold.
func (e *Engine) reviewerReports() []string {
	var out []string
	for _, r := range e.cfg.AllRoles() {
		if !r.Judge && !r.Fix && !r.Whiteboard {
			out = append(out, r.ReportFile())
		}
	}
	return out
}

// dropLocalCheck makes the round rs sets up a full re-review for why: the
// local round stays its prior round.
func (rs *roundSetup) dropLocalCheck(why string) {
	if !rs.localCheck {
		return
	}
	rs.localCheck = false
	if rs.factory != nil {
		rs.factory.Check, rs.factory.Why = false, why
	}
}

// noteFactoryRound adds the round's factory round to its start event: what
// (the label) becomes the local check's, and data names the local round's
// cycle, whether the round is the local check, and else why it runs in
// full.
func noteFactoryRound(rs roundSetup, what string, data map[string]any) string {
	fr := rs.factory
	if fr == nil {
		return what
	}
	data["local_round"], data["local_check"] = fr.Cycle, rs.localCheck
	if !rs.localCheck {
		data["local_full"] = fr.Why
		return what
	}
	return localCheckWords
}
