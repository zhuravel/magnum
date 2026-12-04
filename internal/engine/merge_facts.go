package engine

// The facts of a PR's merge that GitHub's merge state alone does not tell
// (the desk's rules 9 and 10): GitHub reads BLOCKED on every approved PR of
// a repository whose rules an admin merges past, so "merge is yours" rests
// on what magnum reads beside it. The poll records two of them, off the
// tick, on a goroutine of their own per repository (mergeWG): the rules
// GitHub applies to the repository's base branch (KVRepoRules), read
// through the poll identity at most once an hour, and, for a PR that is
// approved, green on every check those rules require at its head and
// marked BLOCKED by GitHub (no conflict), whether the operator can merge
// past the block (KVPRMergePast), read through the operator's gh identity
// (config.OperatorIdentity: never an App, which cannot see a person's
// power) once per head and again after an hour. A read that fails is
// recorded as failed, never guessed. The screens read both records and
// judge (waits.JudgeMerge); nothing here decides a merge.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/waits"
)

// mergeRulesEvery is how often a repository's branch rules are read, and
// mergePastEvery how often the operator's power to merge a PR past its
// block is read again at one head; mergeReadTimeout bounds one pass of
// the reads.
const (
	mergeRulesEvery  = time.Hour
	mergePastEvery   = time.Hour
	mergeReadTimeout = 2 * time.Minute
)

// KVRepoRules holds RepoRules of repository full (owner/name), written by
// the poll.
func KVRepoRules(full string) string { return "repo." + strings.ToLower(full) + ".rules" }

// RepoRules is what the poll last read of the rules GitHub applies to a
// repository's base branch (github.BranchRules): the branch, when they were
// last read (ReadAt, zero before the first read that worked) and when a
// read was last tried (TriedAt), the rules of the last read that worked,
// and why the last try failed (Err, "" when it worked). A failed try keeps
// the rules and the time of the read before it.
type RepoRules struct {
	Branch  string             `json:"branch"`
	ReadAt  time.Time          `json:"read_at,omitzero"`
	TriedAt time.Time          `json:"tried_at,omitzero"`
	Rules   github.BranchRules `json:"rules"`
	Err     string             `json:"err,omitempty"`
}

// ParseRepoRules reads a KVRepoRules value; false for one that does not
// parse.
func ParseRepoRules(raw string) (RepoRules, bool) {
	var r RepoRules
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return RepoRules{}, false
	}
	return r, true
}

// KVPRMergePast holds MergePast of the PR of id, written by the poll and
// swept with the PR once it is no longer open (sweepMergePasts).
func KVPRMergePast(prID int64) string { return fmt.Sprintf("pr.%d.merge_past", prID) }

// kvMergePasts matches every KVPRMergePast key.
const kvMergePasts = "pr.*.merge_past"

// MergePast is what the poll last read of the operator's power to merge a
// PR past GitHub's block (github.Client.CanMergeAsAdmin, as the operator's
// gh identity): the head it was read at, whether they can, when, and why
// the read failed (Err; Can is then false: a failed read says nothing).
type MergePast struct {
	Head string    `json:"head"`
	Can  bool      `json:"can"`
	At   time.Time `json:"at"`
	Err  string    `json:"err,omitempty"`
}

// ParseMergePast reads a KVPRMergePast value; false for one that does not
// parse.
func ParseMergePast(raw string) (MergePast, bool) {
	var p MergePast
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return MergePast{}, false
	}
	return p, true
}

// branchRulesReader is the poll client's read of a branch's rules
// (*github.Client's BranchRules).
type branchRulesReader interface {
	BranchRules(ctx context.Context, owner, repo, branch string) (github.BranchRules, error)
}

// mergePastReader is the operator's client's read of their power to merge
// a PR past its block (*github.Client's CanMergeAsAdmin).
type mergePastReader interface {
	CanMergeAsAdmin(ctx context.Context, owner, repo string, number int) (bool, error)
}

var (
	_ branchRulesReader = (*github.Client)(nil)
	_ mergePastReader   = (*github.Client)(nil)
)

// readMergeFacts starts, after the poll of repo (whose base branch is
// branch) under watch w through gh, the reads of its merge facts that are
// due, on a goroutine of its own unless one runs for the repository: the
// rules, then the operator's power for each PR that needs it. Nothing runs
// in a dry run, without a base branch, or with a client that cannot read
// the rules.
func (e *Engine) readMergeFacts(ctx context.Context, w config.Watch, gh GitHub, repo store.Repo, branch string, now time.Time) {
	rr, ok := gh.(branchRulesReader)
	if e.d.DryRun || !ok || branch == "" || ctx.Err() != nil {
		return
	}
	k := strings.ToLower(repo.FullName())
	e.mergeMu.Lock()
	if e.mergeBusy[k] {
		e.mergeMu.Unlock()
		return
	}
	e.mergeBusy[k] = true
	e.mergeMu.Unlock()
	op, past := e.operatorReader(w)
	e.mergeWG.Go(func() {
		defer func() {
			e.mergeMu.Lock()
			delete(e.mergeBusy, k)
			e.mergeMu.Unlock()
		}()
		e.safely(ctx, "merge facts", "repo:"+repo.FullName(), func() {
			rctx, cancel := context.WithTimeout(ctx, mergeReadTimeout)
			defer cancel()
			rules, read := e.keepRepoRules(rctx, rr, repo, branch, now)
			if past != nil && read {
				e.keepMergePasts(rctx, past, op, repo, rules, now)
			}
		}, nil)
	})
}

// operatorReader is the operator's gh identity of watch w and its client's
// read of their power to merge past a block; "" and nil when the config
// declares no gh identity, or its client cannot read it.
func (e *Engine) operatorReader(w config.Watch) (string, mergePastReader) {
	id := e.cfg.OperatorIdentity(w)
	if id == nil || e.d.GitHub == nil {
		return "", nil
	}
	r, ok := e.d.GitHub(id.Name).(mergePastReader)
	if !ok {
		return "", nil
	}
	return id.Name, r
}

// keepRepoRules reads repo's rules of branch through rr when its record is
// of another branch or was tried mergeRulesEvery ago, records the read, and
// returns the record; read is false when no rules of branch were ever read.
// A failure is logged once while its cause stays.
func (e *Engine) keepRepoRules(ctx context.Context, rr branchRulesReader, repo store.Repo, branch string, now time.Time) (RepoRules, bool) {
	full := repo.FullName()
	key := KVRepoRules(full)
	raw, found := e.getKV(ctx, key)
	cur, parsed := ParseRepoRules(raw)
	same := found && parsed && cur.Branch == branch
	if same && now.Sub(cur.TriedAt) < mergeRulesEvery {
		return cur, !cur.ReadAt.IsZero()
	}
	got, err := rr.BranchRules(ctx, repo.Owner, repo.Name, branch)
	if err != nil && isStop(ctx, err) {
		return cur, same && !cur.ReadAt.IsZero()
	}
	next := RepoRules{Branch: branch, TriedAt: now, ReadAt: now, Rules: got}
	if err != nil {
		next.ReadAt, next.Rules = time.Time{}, github.BranchRules{}
		if same { // the last rules GitHub gave stand, with their time
			next.ReadAt, next.Rules = cur.ReadAt, cur.Rules
		}
		next.Err = textx.FirstLine(execx.Redact(err.Error()))
	}
	if e.mergeLogChanged(full, next.Err) && next.Err != "" {
		e.log.Warn("merge facts: the branch rules cannot be read; a blocked merge says so", "repo", full, "branch", branch, "err", next.Err)
	}
	if err := writeKVJSON(ctx, e, key, "the branch rules", next); err != nil {
		e.warnUnlessStopped(ctx, err, "merge facts: record the branch rules", "repo", full)
	}
	return next, !next.ReadAt.IsZero()
}

// mergeLogChanged records msg as the last failure of repository full's
// rules read ("" for a read that worked) and reports whether it differs
// from the one before (under mergeMu: the reads run off the tick).
func (e *Engine) mergeLogChanged(full, msg string) bool {
	k := strings.ToLower(full)
	e.mergeMu.Lock()
	defer e.mergeMu.Unlock()
	prev := e.mergeLogged[k]
	if msg == "" {
		delete(e.mergeLogged, k)
	} else {
		e.mergeLogged[k] = msg
	}
	return prev != msg
}

// keepMergePasts reads, through past (the operator identity op's client),
// the operator's power to merge each open PR of repo that wants it
// (mergePastWanted) and whose record is of another head or was read
// mergePastEvery ago, and records each read. A low GitHub budget of op
// reads none this time.
func (e *Engine) keepMergePasts(ctx context.Context, past mergePastReader, op string, repo store.Repo, rules RepoRules, now time.Time) {
	if _, low := e.githubLow(op); low {
		return
	}
	prs, err := e.st.ListPRs(ctx, store.PRFilter{RepoID: repo.ID, GHOpen: true})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "merge facts: read the open PRs", "repo", repo.FullName())
		return
	}
	for _, pr := range prs {
		if ctx.Err() != nil || !e.mergePastWanted(ctx, pr, rules) {
			continue
		}
		key := KVPRMergePast(pr.ID)
		raw, found := e.getKV(ctx, key)
		if cur, ok := ParseMergePast(raw); found && ok && cur.Head == pr.HeadSHA && now.Sub(cur.At) < mergePastEvery {
			continue
		}
		can, err := past.CanMergeAsAdmin(ctx, repo.Owner, repo.Name, pr.Number)
		if err != nil && isStop(ctx, err) {
			return
		}
		rec := MergePast{Head: pr.HeadSHA, Can: can && err == nil, At: now}
		if err != nil {
			rec.Err = textx.FirstLine(execx.Redact(err.Error()))
			e.log.Info("merge facts: whether you can merge past GitHub's block cannot be read", "subject", prSubject(repo, pr.Number), "err", rec.Err)
		}
		if err := writeKVJSON(ctx, e, key, "the merge past the block", rec); err != nil {
			e.warnUnlessStopped(ctx, err, "merge facts: record the merge past the block", "subject", prSubject(repo, pr.Number))
		}
	}
}

// mergePastWanted reports whether pr needs the read of the operator's
// power to merge past GitHub's block: its review decision is APPROVED,
// GitHub marks its merge BLOCKED at its head (a conflict reads DIRTY), the
// rules of its base branch were read, and every check they require passed
// at the head (the required checks magnum read outside the rollup count,
// store.WithHeadChecks).
func (e *Engine) mergePastWanted(ctx context.Context, pr store.PR, rules RepoRules) bool {
	if pr.ReviewGate == nil || pr.ReviewGate.Decision != "APPROVED" || pr.CI == nil || pr.CI.SHA != pr.HeadSHA ||
		pr.CI.Merge != "BLOCKED" || rules.ReadAt.IsZero() || deref(pr.BaseRef) != rules.Branch {
		return false
	}
	outside, err := e.st.HeadChecksOf(ctx, pr.ID)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "merge facts: the checks read outside the rollup", "pr", pr.ID)
		return false
	}
	return len(waits.OwedChecks(rules.Rules.RequiredChecks, MergeChecks(store.WithHeadChecks(pr.CI, pr.HeadSHA, outside), pr.HeadSHA))) == 0
}

// ReadMergeFacts are the facts of pr's merge (of repository full) that
// magnum's registry st holds, for the merge judge (waits.JudgeMerge): the
// review decision, the head and the draft (fixwork.MergeOf), GitHub's merge
// state as the last read of the PR's checks kept it (an older head's too:
// a block GitHub kept through a push still blocks), the latest approval of
// each reviewer, the checks at the head with those read outside the rollup,
// the rules of its base branch as the poll recorded them (none for another
// branch, or before a read that worked), whether you can merge past the
// block, and whether cfg declares no gh identity for its watch to read
// that with. A registry that fails is an error, beside the facts pr itself
// tells (its merge state, approvals and checks in the rollup), which still
// judge: a block GitHub reads stays a block nothing tells you can pass.
func ReadMergeFacts(ctx context.Context, st *store.Store, cfg *config.Config, full string, pr store.PR) (waits.MergeFacts, error) {
	var f waits.MergeFacts
	if pr.CI != nil {
		f.MergeState = pr.CI.Merge
	}
	f.Checks = MergeChecks(pr.CI, pr.HeadSHA)
	for _, r := range pr.LatestReviews {
		if r.State == "APPROVED" {
			f.Approvals = append(f.Approvals, waits.Approval{Login: r.Login, Commit: r.CommitSHA, At: deref(r.SubmittedAt)})
		}
	}
	if cfg != nil {
		if w := cfg.WatchFor(full); w != nil {
			f.NoOperator = cfg.OperatorIdentity(*w) == nil
		}
	}
	f = fixwork.MergeOf(f, pr)
	outside, err := st.HeadChecksOf(ctx, pr.ID)
	if err != nil {
		return f, err
	}
	f.Checks = MergeChecks(store.WithHeadChecks(pr.CI, pr.HeadSHA, outside), pr.HeadSHA)
	raw, found, err := st.GetKV(ctx, KVRepoRules(full))
	if err != nil {
		return f, err
	}
	if r, ok := ParseRepoRules(raw); found && ok && r.Branch == deref(pr.BaseRef) && !r.ReadAt.IsZero() {
		f.Rules = &waits.RulesFacts{RequiredChecks: r.Rules.RequiredChecks, Approvals: r.Rules.Approvals, LastPushApproval: r.Rules.LastPushApproval}
		f.RulesReadAt = r.ReadAt
	}
	if raw, found, err = st.GetKV(ctx, KVPRMergePast(pr.ID)); err != nil {
		return f, err
	}
	if p, ok := ParseMergePast(raw); found && ok {
		f.MergePast = &waits.MergePastFacts{Head: p.Head, Can: p.Can, At: p.At, Err: p.Err}
	}
	return f, nil
}

// KindHeadChanged is the kind of the event the poller writes when a PR's
// head moves (onHeadChange), its data the new head (head_sha).
const KindHeadChanged = "pr.head_changed"

// HeadPushes are the heads PR number of repo moved to, oldest first, as
// the poller recorded them (its KindHeadChanged events, which the
// registry's retention prunes: the oldest may be gone), for the onset of a
// wait on a new approval (waits.NewApprovalOnset). An event whose data does
// not name a head is skipped.
func HeadPushes(ctx context.Context, st *store.Store, repo store.Repo, number int) ([]waits.Push, error) {
	evs, err := st.EventsBySubject(ctx, prSubject(repo, number), 0)
	if err != nil {
		return nil, err
	}
	var out []waits.Push
	for _, e := range evs {
		var d struct {
			Head string `json:"head_sha"`
		}
		if e.Kind != KindHeadChanged || json.Unmarshal(e.Data, &d) != nil || d.Head == "" {
			continue
		}
		out = append(out, waits.Push{Head: d.Head, At: e.At})
	}
	return out, nil
}

// MergeChecks are the checks of ci at head as the merge judge reads them
// (waits.Check); none when ci is another commit's or not read.
func MergeChecks(ci *store.CIStatus, head string) []waits.Check {
	if ci == nil || ci.SHA != head {
		return nil
	}
	out := make([]waits.Check, 0, len(ci.Checks))
	for _, c := range ci.Checks {
		out = append(out, waits.Check{Name: c.Name, State: c.State, At: c.At})
	}
	return out
}

// sweepMergePasts drops the merge-past records of the PRs that are no
// longer open (merged, closed, or gone from the registry), with their
// other records.
func (e *Engine) sweepMergePasts(ctx context.Context) {
	recs, err := e.st.KVValues(ctx, kvMergePasts)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "merge facts: read the merge-past records")
		return
	}
	for _, k := range slices.Sorted(maps.Keys(recs)) {
		var id int64
		if _, err := fmt.Sscanf(k, "pr.%d.merge_past", &id); err != nil || KVPRMergePast(id) != k {
			continue
		}
		pr, err := e.st.PRByID(ctx, id)
		switch {
		case err == nil && pr.GHState == store.GHOpen:
		case err == nil || errors.Is(err, store.ErrNotFound):
			e.delKV(ctx, k)
		default:
			e.warnUnlessStopped(ctx, err, "merge facts: read a PR of a merge-past record", "pr", id)
		}
	}
}
