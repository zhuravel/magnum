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
	"cmp"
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
// block is read again at one head; mergeRetryEvery is how soon a read
// that failed (a pass that ran out of time too) is tried again, well within
// the judge's bounds (waits.RulesBound, waits.MergePastBound), so one
// failure never lets a good read run out; mergeReadTimeout bounds one pass
// of the reads (a variable for the tests of a pass that runs out of time).
const (
	mergeRulesEvery = time.Hour
	mergePastEvery  = time.Hour
	mergeRetryEvery = 5 * time.Minute
)

var mergeReadTimeout = 2 * time.Minute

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
// gh identity): the head it was read at, whether they can and when, as the
// last read at that head that worked said (At zero, Can false: none
// worked), when a read was last tried (TriedAt) and why that try failed
// (Err, "" when it worked). A failed try never replaces a good answer for
// the same head: it is kept beside the failure, with its time.
type MergePast struct {
	Head    string    `json:"head"`
	Can     bool      `json:"can"`
	At      time.Time `json:"at,omitzero"`
	TriedAt time.Time `json:"tried_at,omitzero"`
	Err     string    `json:"err,omitempty"`
}

// mergeDue reports whether a read last tried at tried, failing with err
// ("" when it worked), is due again at now: after every when it worked,
// after mergeRetryEvery when it failed.
func mergeDue(tried time.Time, err string, every time.Duration, now time.Time) bool {
	if err != "" {
		every = mergeRetryEvery
	}
	return now.Sub(tried) >= every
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
			// rctx bounds the pass's GitHub calls; ctx is the daemon's, whose
			// end alone is a stop: the pass running out of time is a failed read
			rctx, cancel := context.WithTimeout(ctx, mergeReadTimeout)
			defer cancel()
			rules, read := e.keepRepoRules(ctx, rctx, rr, repo, branch, now)
			if past != nil && read {
				e.keepMergePasts(ctx, rctx, past, op, repo, rules, now)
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

// keepRepoRules reads repo's rules of branch through rr, within read (the
// pass's time limit), when its record is of another branch or is due
// (mergeDue: tried mergeRulesEvery ago, or mergeRetryEvery after a
// failure, a read that ran out of time too), records the read, and returns
// the record; ok is false when no rules of branch were ever read. Only ctx
// ending (the daemon stopping) leaves no record. A failure is logged once
// while its cause stays. A repository whose plan has no rulesets is no
// failure: github.Client.BranchRules reads GitHub's 403 for it as no rules,
// so the record says read and the next read comes mergeRulesEvery later (it
// was tried again every mergeRetryEvery for good).
func (e *Engine) keepRepoRules(ctx, read context.Context, rr branchRulesReader, repo store.Repo, branch string, now time.Time) (RepoRules, bool) {
	full := repo.FullName()
	key := KVRepoRules(full)
	raw, found := e.getKV(ctx, key)
	cur, parsed := ParseRepoRules(raw)
	same := found && parsed && cur.Branch == branch
	if same && !mergeDue(cur.TriedAt, cur.Err, mergeRulesEvery, now) {
		return cur, !cur.ReadAt.IsZero()
	}
	got, err := rr.BranchRules(read, repo.Owner, repo.Name, branch)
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
	if e.mergeLogChanged(strings.ToLower(full), next.Err) && next.Err != "" {
		e.log.Warn("merge facts: the branch rules cannot be read; a blocked merge says so", "repo", full, "branch", branch, "err", next.Err)
	}
	if err := writeKVJSON(ctx, e, key, "the branch rules", next); err != nil {
		e.warnUnlessStopped(ctx, err, "merge facts: record the branch rules", "repo", full)
	}
	return next, !next.ReadAt.IsZero()
}

// mergeLogChanged records msg as the last failure of the read k names ("" for
// a read that worked): a repository's rules read by its lower-case name, a
// PR's merge-past read by its record's key (KVPRMergePast). It reports
// whether msg differs from the one before (under mergeMu: the reads run off
// the tick).
func (e *Engine) mergeLogChanged(k, msg string) bool {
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
// due (mergeDue: tried mergePastEvery ago, or mergeRetryEvery after a
// failure), within read (the pass's time limit), and records each read. A
// failed read keeps a good answer of the same head (Can and At) and
// records only when it was tried and why it failed: a failure never
// replaces what magnum knows of that head. A failure is logged once while
// its cause stays (mergeLogChanged). A low GitHub budget of op reads
// none this time; only ctx ending (the daemon stopping) leaves no record.
func (e *Engine) keepMergePasts(ctx, read context.Context, past mergePastReader, op string, repo store.Repo, rules RepoRules, now time.Time) {
	if _, low := e.githubLow(op); low {
		return
	}
	prs, err := e.st.ListPRs(ctx, store.PRFilter{RepoID: repo.ID, GHOpen: true})
	if err != nil {
		e.warnUnlessStopped(ctx, err, "merge facts: read the open PRs", "repo", repo.FullName())
		return
	}
	for _, pr := range prs {
		if ctx.Err() != nil || !e.mergePastWanted(ctx, pr, repo.FullName(), rules) {
			continue
		}
		key := KVPRMergePast(pr.ID)
		raw, found := e.getKV(ctx, key)
		cur, ok := ParseMergePast(raw)
		same := found && ok && cur.Head == pr.HeadSHA
		if same && !mergeDue(cmp.Or(cur.TriedAt, cur.At), cur.Err, mergePastEvery, now) {
			continue
		}
		can, err := past.CanMergeAsAdmin(read, repo.Owner, repo.Name, pr.Number)
		if err != nil && isStop(ctx, err) {
			return
		}
		rec := MergePast{Head: pr.HeadSHA, Can: can, At: now, TriedAt: now}
		if err != nil {
			rec = MergePast{Head: pr.HeadSHA, TriedAt: now, Err: textx.FirstLine(execx.Redact(err.Error()))}
			if same && !cur.At.IsZero() {
				rec.Can, rec.At = cur.Can, cur.At
			}
		}
		if e.mergeLogChanged(key, rec.Err) && rec.Err != "" { // once per cause, as the rules read: a failure is tried every 5 minutes
			e.log.Info("merge facts: whether you can merge past GitHub's block cannot be read", "subject", prSubject(repo, pr.Number), "err", rec.Err)
		}
		if err := writeKVJSON(ctx, e, key, "the merge past the block", rec); err != nil {
			e.warnUnlessStopped(ctx, err, "merge facts: record the merge past the block", "subject", prSubject(repo, pr.Number))
		}
	}
}

// withMergeUnread is always, the PRs whose Details the poll reads whatever
// moved, with each of the radar's PRs prs whose merge state GitHub was
// still computing at the last read (mergeUnread, on its row in byNode) and
// that the merge judge may leave to you once it is computed: your own
// (ownPR, the judge judges only those), no draft, and approved. The poll
// reads a PR's Details again only when something on it moves, and nothing
// need move once GitHub computed its merge state, so without this such a PR read
// "GitHub is still computing whether it can merge" until it changed, and
// got no merge-past read (the review of e920f9bc, P3-A). At most one read
// per such PR per mergeUnknownEvery, in the poll's one Details call: after
// the later of the PR's last stored Details read (details_at, which the
// registry moves only with a change) and the poll's last ask for it
// (Engine.mergeUnreadAt); an ask older than an hour is forgotten, which
// costs at most one read.
func (e *Engine) withMergeUnread(always map[int]bool, prs []github.PRRadar, byNode map[string]store.PR, now time.Time) map[int]bool {
	if e.mergeUnreadAt == nil {
		e.mergeUnreadAt = map[int64]time.Time{}
	}
	maps.DeleteFunc(e.mergeUnreadAt, func(_ int64, at time.Time) bool { return now.Sub(at) > time.Hour })
	out, cloned := always, false
	for _, p := range prs {
		cur, ok := byNode[p.NodeID]
		if !ok {
			continue
		}
		if !mergeUnread(cur, p.HeadRefOid) || !e.ownPR(cur) {
			delete(e.mergeUnreadAt, cur.ID)
			continue
		}
		if last := later(deref(cur.DetailsAt), e.mergeUnreadAt[cur.ID]); now.Sub(last) < mergeUnknownEvery {
			continue
		}
		e.mergeUnreadAt[cur.ID] = now
		if !cloned {
			out, cloned = maps.Clone(always), true
			if out == nil {
				out = map[int]bool{}
			}
		}
		out[p.Number] = true
	}
	return out
}

// mergeUnknownEvery is how soon after the read that found GitHub's merge
// state UNKNOWN the poll reads the PR's Details again (withMergeUnread).
const mergeUnknownEvery = 5 * time.Minute

// mergeUnread reports whether pr, at head on GitHub, had its merge state
// read UNKNOWN at that head, while it is no draft and GitHub's review
// decision approves it or its base requires no review: the judge says a
// draft and a review GitHub still wants before the merge state, and a read
// of the merge state changes neither. It also says a required check owed
// at the head and an approval a last-push rule wants before it (the review
// of 378e6cf0, P3-1). Such a PR is still asked again, at one Details entry
// per mergeUnknownEvery while GitHub keeps UNKNOWN, and its row keeps
// saying the check or the approval: a cost alone, and rare, as a check
// that failed comes with a computed state most of the time.
func mergeUnread(pr store.PR, head string) bool {
	if pr.CI == nil || pr.CI.Merge != "UNKNOWN" || head == "" || pr.CI.SHA != head || pr.HeadSHA != head || pr.IsDraft {
		return false
	}
	return pr.ReviewGate == nil || pr.ReviewGate.Decision == "APPROVED" || pr.ReviewGate.Decision == ""
}

// mergePastWanted reports whether pr needs the read of the operator's
// power to merge past GitHub's block: it is the operator's own (ownPR: the
// merge judge judges only those, the factory's PRs among them; a
// colleague's merge is theirs), its review decision is APPROVED,
// GitHub marks its merge BLOCKED at its head (a conflict reads DIRTY), the
// rules of its base branch were read, and every required check passed at
// the head as magnum's CI wait reads them (mergeCI).
func (e *Engine) mergePastWanted(ctx context.Context, pr store.PR, full string, rules RepoRules) bool {
	if !e.ownPR(pr) || pr.ReviewGate == nil || pr.ReviewGate.Decision != "APPROVED" || pr.CI == nil || pr.CI.SHA != pr.HeadSHA ||
		pr.CI.Merge != "BLOCKED" || rules.ReadAt.IsZero() || deref(pr.BaseRef) != rules.Branch {
		return false
	}
	ci, err := mergeCI(ctx, e.st, e.cfg, full, pr)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "merge facts: the required checks at the head", "pr", pr.ID)
		return false
	}
	return len(ci.Owed) == 0
}

// mergeCI is what magnum's CI wait reads of pr's required checks at its
// head (fixwork.HeadCI over the registry's list, store.Store.RequiredChecks:
// cfg's required_checks for repository full, else GitHub's for the default
// branch, from its rulesets or else its classic branch protection; without
// the checks ignore_checks names), with the checks read outside the rollup
// (store.WithHeadChecks), for the merge judge: the checks owed (failed,
// running, or with no run GitHub requires) and, with none owed, when the
// last of them passed.
func mergeCI(ctx context.Context, st *store.Store, cfg *config.Config, full string, pr store.PR) (waits.RequiredCI, error) {
	var configured, ignore []string
	dispatch := false
	if cfg != nil {
		configured, ignore, dispatch = cfg.RequiredChecks(full), cfg.IgnoreChecks(full), cfg.CIDispatch(full) != ""
	}
	outside, err := st.HeadChecksOf(ctx, pr.ID)
	if err != nil {
		return waits.RequiredCI{}, err
	}
	pr.CI = store.WithHeadChecks(pr.CI, pr.HeadSHA, outside)
	required, err := st.RequiredChecks(ctx, full, configured)
	if err != nil {
		return waits.RequiredCI{}, err
	}
	g, _, err := st.GitHubRequiredChecks(ctx, full)
	if err != nil {
		return waits.RequiredCI{}, err
	}
	ci := fixwork.HeadCI(pr, required, g, ignore, dispatch)
	var out waits.RequiredCI
	switch names := fixwork.CIEntries(ci.FailedRuns); {
	case len(names) > 0:
		out.Owed = names
	case ci.Failed != "":
		out.Owed = []string{ci.Failed}
	}
	out.Owed = fixwork.WithMissing(out.Owed, ci.Missing)
	entries := fixwork.SeenRequired(pr, fixwork.WithMissing(slices.Clone(required.Checks), enforcedChecks(pr, g)), ignore)
	seen := pr.IgnoringChecks(ignore)
	if ci.Pending {
		running := runningEntries(seen, entries)
		if len(running) == 0 { // GitHub's rollup runs: no required entry names the run
			running = []string{"CI"}
		}
		out.Owed = fixwork.WithMissing(out.Owed, running)
	}
	if len(out.Owed) == 0 {
		out.PassedAt = passedAt(seen, entries)
	}
	return out, nil
}

// enforcedChecks are the checks g, GitHub's list for its branch, requires
// of pr: g's names when g is known and pr's base is g's branch; none
// otherwise.
func enforcedChecks(pr store.PR, g store.GitHubRequiredChecks) []string {
	if !g.Known || g.Branch == "" || deref(pr.BaseRef) != g.Branch {
		return nil
	}
	return g.Checks
}

// runningEntries are the entries of required whose runs on pr's stored head
// checks still run, in required's order.
func runningEntries(pr store.PR, required []string) []string {
	if pr.CI == nil || pr.CI.SHA != pr.HeadSHA {
		return nil
	}
	var out []string
	for _, entry := range required {
		if slices.ContainsFunc(store.RequiredRuns(pr.CI.Checks, entry), func(c store.CheckResult) bool { return c.State == store.CheckPending }) {
			out = append(out, entry)
		}
	}
	return out
}

// passedAt is when the last of pr's required checks passed at its head:
// the latest end among the runs that count for required (store.RequiredRuns)
// or, with no entry, among every check of the head (none still running).
// Zero before the head's checks were read, and with no run to count.
func passedAt(pr store.PR, required []string) time.Time {
	if pr.CI == nil || pr.CI.SHA != pr.HeadSHA {
		return time.Time{}
	}
	runs := pr.CI.Checks
	if len(required) > 0 {
		runs = nil
		for _, entry := range required {
			runs = append(runs, store.RequiredRuns(pr.CI.Checks, entry)...)
		}
	}
	var at time.Time
	for _, c := range runs {
		if c.State == store.CheckPending {
			return time.Time{}
		}
		if c.At.After(at) {
			at = c.At
		}
	}
	return at
}

// ReadMergeFacts are the facts of pr's merge (of repository full) that
// magnum's registry st holds, for the merge judge (waits.JudgeMerge): the
// review decision, the head and the draft (fixwork.MergeOf), GitHub's merge
// state as the last read of the PR's checks kept it and the head it was
// read at (the judge takes another head's as unknown), the approvals GitHub's
// review decision counts (mergeApprovals), the required checks at the head as magnum's CI wait reads
// them (mergeCI), the rules of its base branch as the poll recorded them
// (none before a read that worked; none for a base other than the branch
// whose rules the poll reads, which OtherBase names) and when the poll's
// last try to read them failed (RulesFailedAt), whether you can
// merge past the block, and whether cfg declares no gh identity for its
// watch to read that with. A registry that fails is an error, beside the
// facts pr itself tells (its merge state and approvals), which still judge:
// a block GitHub reads stays a block nothing tells you can pass.
func ReadMergeFacts(ctx context.Context, st *store.Store, cfg *config.Config, full string, pr store.PR) (waits.MergeFacts, error) {
	var f waits.MergeFacts
	if pr.CI != nil {
		f.MergeState, f.MergeStateHead = pr.CI.Merge, pr.CI.SHA
	}
	f.Approvals = mergeApprovals(pr)
	if cfg != nil {
		if w := cfg.WatchFor(full); w != nil {
			f.NoOperator = cfg.OperatorIdentity(*w) == nil
		}
	}
	f = fixwork.MergeOf(f, pr)
	ci, err := mergeCI(ctx, st, cfg, full, pr)
	if err != nil {
		return f, err
	}
	f.CI = ci
	raw, found, err := st.GetKV(ctx, KVRepoRules(full))
	if err != nil {
		return f, err
	}
	if r, ok := ParseRepoRules(raw); found && ok {
		switch base := deref(pr.BaseRef); {
		case base != "" && r.Branch != "" && base != r.Branch:
			f.OtherBase = base // magnum reads the rules of the default branch alone
		case base == r.Branch && !r.ReadAt.IsZero():
			f.Rules = &waits.RulesFacts{Approvals: r.Rules.Approvals, LastPushApproval: r.Rules.LastPushApproval}
			f.RulesReadAt = r.ReadAt
		}
		if base := deref(pr.BaseRef); base == r.Branch && r.Err != "" {
			f.RulesFailedAt = r.TriedAt
		}
	}
	if raw, found, err = st.GetKV(ctx, KVPRMergePast(pr.ID)); err != nil {
		return f, err
	}
	if p, ok := ParseMergePast(raw); found && ok {
		f.MergePast = &waits.MergePastFacts{Head: p.Head, Can: p.Can, At: p.At, TriedAt: p.TriedAt, Err: p.Err}
	}
	return f, nil
}

// mergeApprovals are pr's approvals the merge judge counts: each reviewer's
// latest approval or changes request among those with write access, which
// GitHub's review decision counts (the gate's Opinions, GitHub's
// latestOpinionatedReviews), so a later comment never hides an approval as
// it does in latestReviews; the approvals of latestReviews only for a PR
// read before the gate was (no ReviewGate). An approval of a gate read
// before 2026-12-04, which carries no time, takes its time from
// latestReviews (approvedAt).
func mergeApprovals(pr store.PR) []waits.Approval {
	reviews := pr.LatestReviews
	if pr.ReviewGate != nil {
		reviews = pr.ReviewGate.Opinions
	}
	var out []waits.Approval
	for _, r := range reviews {
		if r.State != "APPROVED" {
			continue
		}
		at := deref(r.SubmittedAt)
		if at.IsZero() {
			at = approvedAt(pr.LatestReviews, r)
		}
		out = append(out, waits.Approval{Login: r.Login, Commit: r.CommitSHA, At: at})
	}
	return out
}

// approvedAt is when latest, GitHub's latest reviews of a PR, says r's
// author approved r's commit: the time of an approval of a review gate an
// earlier build read, whose opinions carry none (the review of e920f9bc,
// P3-B), which the Details read again only once the PR moves. Zero when
// latest holds no approval of that login and commit (a later review, a
// comment too, took its place there): never another review's time.
func approvedAt(latest []store.LatestReview, r store.LatestReview) time.Time {
	for _, l := range latest {
		if l.State == "APPROVED" && l.CommitSHA == r.CommitSHA && github.SameAccount(l.Login, r.Login) {
			return deref(l.SubmittedAt)
		}
	}
	return time.Time{}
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
			e.mergeLogChanged(k, "") // its last failure logged goes with it
		default:
			e.warnUnlessStopped(ctx, err, "merge facts: read a PR of a merge-past record", "pr", id)
		}
	}
}
