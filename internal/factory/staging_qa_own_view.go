package factory

// Staging QA as the surfaces show it beyond the walk (staging_qa.go,
// staging_qa_own.go):
//
//   - your own PR's row and card on the factory screen show its QA as a
//     published task's do (withStagingQA in its staging cells,
//     stagingQALines on its card), from its record in the PR's work folder,
//     read once per frame and only in a repository with an env whose QA is
//     on (ownQARead);
//   - what of your own PR's QA waits on you (ownQAOnYou: an env that needs
//     you, or bugs the fix lane refused with a refusal only you clear, as
//     while magnum fixes the PR) puts its row in NEEDS YOU (ownQAWait) and
//     lists it in what waits on you (ownQANeeds, needs.go: needs.json and
//     the toast's count), one item per PR and env, so the screen and
//     needs.json say the same. Its PR counts while magnum's registry does
//     not read it merged, closed or a draft, and no task carries it
//     (carriesPR: the task's QA is the task's, whose waits stay as they
//     are);
//   - a task's PR's status file carries each env's QA at the PR's head
//     (withStagingQAStatus, statusQAOf: prstatus.StagingQA), which
//     magnum's status comment renders.

import (
	"context"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/prstatus"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// ownQAWhyRunes bound the env's why on the row of your own PR whose QA waits
// on you (its blocker's long form, its why's first line); the card's
// STAGING QA line says it whole.
const ownQAWhyRunes = 200

// qaOnYou is one env whose staging QA of a PR waits on you: its name, its
// short wait ("QA on void needs you"), the env's why, your move and its
// short form ("" for the row's own), and since when.
type qaOnYou struct {
	env, wait, why  string
	move, moveShort string
	since           time.Time
}

// ownQAOnYou are the envs of your own PR ref's repository whose QA is on
// (cfg) and whose staging QA (record f) waits on you, in the config's
// order: one that needs you (StagingQAYou: your retry of the env is the
// move), or whose bugs the fix lane refused with a refusal only you clear
// (Refused, qaRefusedOnYou: its move the one that clears it,
// refusedMove). A refusal that clears by itself is no wait of yours: the
// next tick hands the bugs again.
func ownQAOnYou(cfg *config.Config, ref PRRef, f stagingQARecord) []qaOnYou {
	repo, ok := cfg.FactoryRepo(ref.Repo)
	if !ok || len(f.Envs) == 0 {
		return nil
	}
	key := prLabel(ref)
	var out []qaOnYou
	for _, env := range stagingQAOn(repo) {
		rec := f.find(env.Name)
		switch {
		case rec == nil:
		case rec.State == StagingQAYou:
			out = append(out, qaOnYou{env: env.Name, wait: "QA on " + env.Name + " needs you", why: rec.Why, since: rec.Since,
				move: "magnum factory retry " + key + " --staging " + env.Name, moveShort: "retry QA"})
		case rec.State == StagingQABugs && qaRefusedOnYou(rec.Refused):
			move, short := refusedMove(rec.Refused, key)
			out = append(out, qaOnYou{env: env.Name, wait: "QA bugs on " + env.Name + " not handed", why: rec.Why, since: rec.Since,
				move: move, moveShort: short})
		}
	}
	return out
}

// qaRefusedOnYou reports whether class, an env's Refused, is a refusal of
// its QA fix that only you clear (fixRefusal's classes), not a wait.
func qaRefusedOnYou(class string) bool { return class != "" && class != fixRefusedWait }

// refusedMove is the move that clears a refusal of class of your own PR
// key's QA fix, and its short form: the handover of a PR magnum still
// fixes, your fixes switched on again; "" for the rest (the row's own move:
// the PR's page), whose words say what to change.
func refusedMove(class, key string) (move, short string) {
	switch class {
	case fixRefusedHandover:
		return "magnum fix --handover " + key, "hand over"
	case fixRefusedFixOff:
		return "magnum fix --on " + key, "fixes on"
	}
	return "", ""
}

// ownQARead is your own PR ref's QA record for the screen: one read of its
// file, and only in a repository with an env whose QA is on; the empty
// record otherwise, and for a PR the factory never walked.
func ownQARead(cfg *config.Config, l paths.Layout, ref PRRef) stagingQARecord {
	repo, ok := cfg.FactoryRepo(ref.Repo)
	if !ok || len(stagingQAOn(repo)) == 0 {
		return stagingQARecord{}
	}
	return readStagingQA(l.FactoryPRWork(ref.Repo, ref.Number))
}

// ownQAWait is your own PR's wait w once its staging QA waits on you (on,
// ownQAOnYou): the first env's, in NEEDS YOU, with QA as its blocker and
// that env's move as its move, whatever magnum's look leaves alone (QA is
// the factory's, not magnum's review). A wait that puts the PR in NEEDS
// YOU already keeps its words: its card's STAGING QA says QA's.
func ownQAWait(w prWait, on []qaOnYou) prWait {
	if len(on) == 0 || w.group == tui.GroupNeedsYou {
		return w
	}
	q := on[0]
	why := textx.Clip(oneLine(q.why), ownQAWhyRunes)
	w.class, w.cause = waits.ClassStagingQA, q.wait+": "+why
	w.group, w.mark = tui.GroupNeedsYou, tui.MarkNeedsYou
	w.on = tui.WaitsOn{Who: waitsYou, What: q.wait, Long: q.wait + ": " + why, OnYou: true}
	w.move, w.moveShort = q.move, q.moveShort
	w.since, w.began, w.beganWhat = q.since, time.Time{}, ""
	w.help, w.card, w.muted = "", "", ""
	w.calls, w.deploy = nil, false // magnum's calls and deploy first are its own waits', which this is not
	return w
}

// ownQANeeds are what of your own PRs' staging QA waits on you (the file's
// doc), one item per PR and env: keyed by the PR's key and the env
// ("example/shop#7 QA on void"), a PR's kind, its line the key and its
// short wait, its words the env's why after "you: QA on <env>: ", scrubbed,
// since the env's state began. Your PRs are the factory's PR works, each
// read only in a repository with an env whose QA is on (one file); a PR a
// task carries (carriedPRs of tasks, as the screen leaves its row out), or
// that magnum's registry reads merged, closed or a draft, has none; one
// whose PR cannot be read counts.
func (e *Engine) ownQANeeds(ctx context.Context, tasks []registry.Task) []NeedItem {
	if !e.anyQAOn() {
		return nil
	}
	works, err := e.reg.PRWorkIn(ctx, registry.PRWorkIdle, registry.PRWorkQueued, registry.PRWorkFixing, registry.PRWorkLocalReview,
		registry.PRWorkPushing, registry.PRWorkReviewing, registry.PRWorkHeld)
	if err != nil {
		e.log.Warn("what waits on you: read the PR works for their staging QA", "err", err)
		return nil
	}
	carried := carriedPRs(tasks)
	var out []NeedItem
	for _, w := range works {
		ref := PRRef{Repo: w.Repo, Number: w.Number}
		if carried[prKey(ref)] {
			continue
		}
		on := ownQAOnYou(e.cfg, ref, ownQARead(e.cfg, e.d.Layout, ref))
		if len(on) == 0 || !e.ownQAOpen(ctx, w) {
			continue
		}
		key := prLabel(ref)
		for _, q := range on {
			words := scrub.Text(key + ": " + waitsYou + ": QA on " + q.env + ": " + q.why)
			out = append(out, NeedItem{Key: key + " QA on " + q.env, Kind: NeedPR, Line: key + " " + q.wait, Wait: q.wait, Words: words,
				Repo: ref.Repo, PR: ref.Number, Since: q.since.UTC()})
		}
	}
	return out
}

// ownQAOpen reports whether your own PR of work w can still be acted on
// for its QA: magnum's registry reads it open and not a draft, or cannot
// say (a read that fails counts, as the fix lane's alerts do).
func (e *Engine) ownQAOpen(ctx context.Context, w registry.PRWork) bool {
	pr, open, known := e.fixAlertPR(ctx, w)
	return !known || open && !pr.IsDraft
}

// withStagingQAStatus fills each env's QA of a task's PR status file
// (stagings, prStagings' rows of ts's envs in their order) from the task's
// QA record (staging-qa.json in its folder dir, read once, and only when
// repository repoName has an env whose QA is on: cfg) at the PR's head:
// statusQAOf of each env whose QA is on, none for another.
func withStagingQAStatus(stagings []prstatus.Staging, ts taskStaging, cfg *config.Config, repoName, dir, head string) {
	repo, ok := cfg.FactoryRepo(repoName)
	on := stagingQAOn(repo)
	if !ok || len(on) == 0 {
		return
	}
	f := readStagingQA(dir)
	for i, s := range ts.envs {
		if i >= len(stagings) {
			return
		}
		if slices.ContainsFunc(on, func(env config.FactoryStaging) bool { return env.Name == s.Env.Name }) {
			stagings[i].QA = statusQAOf(f.find(s.Env.Name), head)
		}
	}
}

// statusQAOf is env rec's staging QA at the PR's head in the status file's
// words (nil for no entry, or a state of a later build): its state there
// (another head's waits, a skip holds at any head), and the counts of the
// newest walk that ended at the head uncut (lastAt), a role's and a rule's
// blocked rows among the blocked; counts that do not add up to its checks
// leave the checks uncounted, so the file stays one the contract takes.
func statusQAOf(rec *stagingQAEnv, head string) *prstatus.StagingQA {
	if rec == nil {
		return nil
	}
	state := rec.State
	switch {
	case rec.Skipped: // your skip holds at any head
		state = StagingQASkipped
	case head != "" && rec.Head != head: // QA has not looked at this head yet
		state = StagingQAWaiting
	}
	words := map[string]prstatus.QAState{StagingQAWaiting: prstatus.QAWaiting, StagingQAWalking: prstatus.QAWalking,
		StagingQAPassed: prstatus.QAPassed, StagingQABugs: prstatus.QAFailed, StagingQAYou: prstatus.QABlocked,
		StagingQAAccepted: prstatus.QAAccepted, StagingQASkipped: prstatus.QASkipped}
	w, ok := words[state]
	if !ok {
		return nil
	}
	q := &prstatus.StagingQA{State: w}
	if last, _ := rec.lastAt(head); last != nil {
		q.Checks, q.Pass, q.Fail, q.Blocked, q.Bugs = max(last.Checks, 0), max(last.Pass, 0), max(last.Fail, 0),
			max(last.Blocked, 0)+max(last.Role, 0)+max(last.Rule, 0), max(last.Bugs, 0)
		if q.Checks > 0 && q.Pass+q.Fail+q.Blocked > q.Checks {
			q.Checks = 0
		}
	}
	return q
}
