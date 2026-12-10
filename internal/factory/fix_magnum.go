package factory

// What the fix lane reads of magnum's registry (DECISIONS "The factory's fix
// lane up to the fixer's turn"), read only and never migrated, as every read
// of it (magnum.go): who fixes a PR (its owner row, read afresh at each
// start, never from a poll's cache: the fixer side fails closed), the PRs
// magnum handed over (the import's list), the records the import reads
// once per flip with internal/fixwork's types, and the PR as the fixer's
// pane needs it.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/pipeline"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/waits"
)

// MagnumFixes is magnum's registry as the fix lane reads it: FixOwner, the
// PR's owner row (ok false: none, so magnum fixes the PR; an error: a read
// that failed or a row that does not parse, which refuses a start),
// FactoryOwned, the PRs whose row names the factory, with their flips,
// FixImport, the records of magnum's fix loop the import takes once per
// flip, FixPR, the PR as the fixer's start reads it, FixReReview, the
// re-review of a fixer's push, GitHubLow, magnum's record of an
// identity's run of low GitHub budget (engine.KVGitHubLow; ok false: none,
// or no registry), which holds the fix lane's reads of GitHub as the
// identity (fix_threads.go), MagnumAnswer, magnum's answer to another
// request the lane wrote (an attention's raise), by its id, FixCI, the PR's
// CI as the CI fix reads it, FixLook and LookPass, what the factory's
// look reads of each PR it covers and once per tick (fix_open.go), and
// FixReports, the reports of magnum's fix runs on a PR, which the look
// reads for the calls its raise names (fix_look_calls.go).
type MagnumFixes interface {
	FixOwner(ctx context.Context, ref PRRef) (fixwork.FixOwner, bool, error)
	FactoryOwned(ctx context.Context) ([]FixOwned, error)
	FixImport(ctx context.Context, ref PRRef) (FixImport, error)
	FixPR(ctx context.Context, ref PRRef) (FixPR, error)
	FixReReview(ctx context.Context, ref PRRef, fix fixwork.FixRef, request int64, since time.Time) (FixReReview, error)
	GitHubLow(ctx context.Context, identity string) (engine.GitHubLow, bool, error)
	MagnumAnswer(ctx context.Context, id int64) (MagnumAnswer, error)
	FixCI(ctx context.Context, ref PRRef, configured []string) (FixCIPR, error)
	FixLook(ctx context.Context, ref PRRef) (FixLook, error)
	LookPass(ctx context.Context, owners []string, since time.Time) (LookPass, error)
	FixReports(ctx context.Context, ref PRRef) ([]fixwork.CallReport, error)
}

// FixCIPR is one of your PRs as magnum's registry keeps its CI, for the
// factory's CI fix (MagnumFixes.FixCI, fix_ci.go): whether magnum has it
// (Found), its repository and its row (its head, base, stored checks and
// reviewed head), its repository's required checks (store.Store's
// RequiredChecks of the [[repo]] list configured, else GitHub's), the list
// GitHub enforces on the default branch, the PR's files at the head (Files;
// Listed: the poll listed them) and magnum's last posted review
// (HasReview, Review). NoRegistry says magnum's registry file does not
// exist, so nothing was read (Found is false then too): no answer about the
// PR, never a PR row that is gone (the held merge's checks keep the merge
// for it: fix_held_merge.go).
type FixCIPR struct {
	Found      bool
	NoRegistry bool
	Repo       store.Repo
	PR         store.PR
	Required   store.RequiredChecks
	GitHub     store.GitHubRequiredChecks
	Files      store.PRFiles
	Listed     bool
	HasReview  bool
	Review     store.ReviewSummary
}

// MagnumAnswer is magnum's answer to a request the fix lane wrote
// (MagnumFixes.MagnumAnswer): its state (store.RequestPending, Done or
// Failed) and magnum's words, or Gone when the id is no longer in magnum's
// table (or there is no registry).
type MagnumAnswer struct {
	State, Answer string
	Gone          bool
}

// FixReReview is magnum's side of the forced re-review the fix lane asked
// of a fixer's push (a review request with its FixRef): the request
// (Request, 0 when none is found; Gone when the id the lane knows is no
// longer in magnum's table), its state (store.RequestPending, Done or
// Failed) and magnum's answer, and the end of the round that took it (End,
// nil while none came), read only from magnum's fix.factory_round event
// that names the same FixRef.
type FixReReview struct {
	Request int64
	Gone    bool
	State   string
	Answer  string
	End     *FixRoundEnd
}

// FixRoundEnd is the end of the round that re-reviewed the factory's fix,
// as magnum's fix.factory_round says it: its outcome (posted, stopped,
// closed, error, ...), the round, the head it reviewed, its review's link,
// who stopped it (By, for a stop) and when magnum wrote it.
type FixRoundEnd struct {
	Outcome   string
	Round     int
	TargetSHA string
	ReviewURL string
	By        string
	At        time.Time
}

// fixReReviewSlack is how much earlier than the lane's own record of a
// re-review magnum's rows are read from: both daemons' clocks are the
// Mac's, and the margin covers a write whose time came just before.
const fixReReviewSlack = time.Minute

// magnum's registry is the fix lane's: the factory daemon wires Deps.Fixes
// from NewMagnum's value by this interface, so a method it loses fails the
// build rather than leaving the lane unwired.
var _ MagnumFixes = (*magnumRegistry)(nil)

// FixOwned is a PR magnum handed to the factory: the PR and its owner row.
type FixOwned struct {
	Ref   PRRef
	Owner fixwork.FixOwner
}

// FixImport are the records of magnum's fix loop on a PR that the factory
// imports once per flip (plan section 3), each in fixwork's type and nil or
// zero when magnum has none: your opt-out (fix_off), the open ledger
// (fix_seen), the CI fixes (ci_fix), the look's starts and re-runs of the
// PR's CI (ci_dispatch, ci_rerun), when the fixer made each call you were
// asked to decide (fix_calls: a thread's first comment id, as magnum keys
// it, and the time) and the optional calls (optional_calls), and a held fix
// left at the switch (fix_held), which becomes a queued fix.
type FixImport struct {
	Off        *fixwork.FixOff
	Ledger     *fixwork.Ledger
	CIFix      *fixwork.CIFixRecord
	CIDispatch *fixwork.CIStart
	CIRerun    *fixwork.CIRerun
	Calls      map[string]time.Time
	Optional   []fixwork.OptionalCall
	Held       *fixwork.HeldFix
}

// FixPR is one of your PRs as magnum's registry says it, for the fixer's
// start: whether magnum has it (Found) and GitHub has it open (State,
// GitHub's word as magnum keeps it: OPEN, CLOSED, MERGED), its URL, its
// head and branches, its repository's default branch, and magnum's last
// posted review (HasReview: its summary, with the reviewed head and its
// URL), which the fixer fixes. AuthorType is the author's __typename
// (github.Account), and Former the identities magnum reviewed the PR as
// before its identity (engine.KVPRFormerIdentities), whose logins' replies
// in magnum's threads are magnum's own.
type FixPR struct {
	Found, Open                 bool
	State                       string
	URL, Head, HeadRef, BaseRef string
	DefaultBranch, Author       string
	AuthorType                  string
	Identity                    string
	Former                      []string
	HasReview                   bool
	Review                      store.ReviewSummary
}

// The keys of magnum's fix records on PR prID (engine's kvPR*, as magnum
// writes them; KVPRFixOwner is fixwork's).
func fixRecordKey(prID int64, record string) string {
	return "pr." + strconv.FormatInt(prID, 10) + "." + record
}

// magnumCallTimes is magnum's record of when the fixer made each call PR
// prID's fix attention asks you to decide (fix_calls, read as the import
// reads it: a thread's first comment id, then the time); none when there
// is none or it does not read, for a reader that says no time then (the
// factory screen's call card).
func magnumCallTimes(ctx context.Context, st *store.Store, prID int64) map[string]time.Time {
	raw, ok, err := st.GetKV(ctx, fixRecordKey(prID, "fix_calls"))
	if err != nil || !ok {
		return nil
	}
	var times map[string]time.Time
	if json.Unmarshal([]byte(raw), &times) != nil {
		return nil
	}
	return times
}

// magnumFixPR is PR ref's row in st, with its repository; ok false when magnum
// has neither.
func magnumFixPR(ctx context.Context, st *store.Store, ref PRRef) (store.Repo, store.PR, bool, error) {
	repo, err := st.RepoByFullName(ctx, ref.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return store.Repo{}, store.PR{}, false, nil
	} else if err != nil {
		return store.Repo{}, store.PR{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	pr, err := st.PRByRepoNumber(ctx, repo.ID, ref.Number)
	if errors.Is(err, store.ErrNotFound) {
		return repo, store.PR{}, false, nil
	} else if err != nil {
		return store.Repo{}, store.PR{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	outside, err := st.HeadChecksOf(ctx, pr.ID) // the required checks magnum read at the head outside the rollup
	if err != nil {
		return store.Repo{}, store.PR{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	return repo, pr.WithHeadChecks(outside), true, nil
}

// FixOwner reads PR ref's owner row in magnum's registry, now: false for no
// row, no PR and no registry (magnum fixes the PR, or nobody does), an
// error for a read that failed and a row that does not parse.
func (m *magnumRegistry) FixOwner(ctx context.Context, ref PRRef) (fixwork.FixOwner, bool, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return fixwork.FixOwner{}, false, err
	}
	defer st.Close()
	_, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return fixwork.FixOwner{}, false, err
	}
	raw, ok, err := st.GetKV(ctx, fixwork.KVPRFixOwner(pr.ID))
	if err != nil {
		return fixwork.FixOwner{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	if !ok {
		return fixwork.FixOwner{}, false, nil
	}
	o, err := fixwork.ParseFixOwner(raw)
	if err != nil {
		return fixwork.FixOwner{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	return o, true, nil
}

// FactoryOwned lists the PRs whose owner row in magnum's registry names the
// factory, oldest PR first; a row that does not parse, or names a PR
// magnum no longer has, is left out (its start reads it afresh and
// refuses). No registry lists none.
func (m *magnumRegistry) FactoryOwned(ctx context.Context) ([]FixOwned, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return nil, err
	}
	defer st.Close()
	vals, err := st.KVValues(ctx, "pr.*.fix_owner")
	if err != nil {
		return nil, fmt.Errorf("magnum's registry: %w", err)
	}
	var out []FixOwned
	repos := map[int64]store.Repo{}
	for key, raw := range vals {
		var id int64
		if _, err := fmt.Sscanf(key, "pr.%d.", &id); err != nil || fixwork.KVPRFixOwner(id) != key {
			continue
		}
		o, err := fixwork.ParseFixOwner(raw)
		if err != nil || !o.Factory() {
			continue
		}
		pr, err := st.PRByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, fmt.Errorf("magnum's registry: %w", err)
		}
		repo, ok := repos[pr.RepoID]
		if !ok {
			if repo, err = st.RepoByID(ctx, pr.RepoID); err != nil {
				return nil, fmt.Errorf("magnum's registry: %w", err)
			}
			repos[pr.RepoID] = repo
		}
		out = append(out, FixOwned{Ref: PRRef{Repo: repo.FullName(), Number: pr.Number}, Owner: o})
	}
	slices.SortFunc(out, func(a, b FixOwned) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Ref.Repo), strings.ToLower(b.Ref.Repo)), cmp.Compare(a.Ref.Number, b.Ref.Number))
	})
	return out, nil
}

// FixImport reads the records of magnum's fix loop on PR ref that the
// import takes, each with fixwork's type. A record that does not decode is
// an error naming it, never a record left out: an import that took some
// would answer your items twice or forget your opt-out. No PR and no
// registry have none.
func (m *magnumRegistry) FixImport(ctx context.Context, ref PRRef) (FixImport, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return FixImport{}, err
	}
	defer st.Close()
	_, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return FixImport{}, err
	}
	return importOf(ctx, st, pr, ref)
}

// importOf reads the records of magnum's fix loop on pr (ref) in st that
// the import takes (FixImport), in an opening of the registry its caller
// holds.
func importOf(ctx context.Context, st *store.Store, pr store.PR, ref PRRef) (FixImport, error) {
	var out FixImport
	for _, r := range []struct {
		record string
		into   func(raw string) error
	}{
		{"fix_off", func(raw string) error {
			o, ok := fixwork.ParseFixOff(raw)
			if !ok {
				return errors.New("no opt-out")
			}
			out.Off = &o
			return nil
		}},
		{"fix_seen", func(raw string) error { out.Ledger = &fixwork.Ledger{}; return json.Unmarshal([]byte(raw), out.Ledger) }},
		{"ci_fix", func(raw string) error {
			out.CIFix = &fixwork.CIFixRecord{}
			return json.Unmarshal([]byte(raw), out.CIFix)
		}},
		{"ci_dispatch", func(raw string) error {
			out.CIDispatch = &fixwork.CIStart{}
			return json.Unmarshal([]byte(raw), out.CIDispatch)
		}},
		{"ci_rerun", func(raw string) error {
			out.CIRerun = &fixwork.CIRerun{}
			return json.Unmarshal([]byte(raw), out.CIRerun)
		}},
		{"fix_calls", func(raw string) error { return json.Unmarshal([]byte(raw), &out.Calls) }},
		{"optional_calls", func(raw string) error { return json.Unmarshal([]byte(raw), &out.Optional) }},
		{"fix_held", func(raw string) error {
			out.Held = &fixwork.HeldFix{}
			if err := json.Unmarshal([]byte(raw), out.Held); err != nil {
				return err
			}
			if out.Held.At.IsZero() {
				return errors.New("no time")
			}
			return nil
		}},
	} {
		raw, ok, err := st.GetKV(ctx, fixRecordKey(pr.ID, r.record))
		if err != nil {
			return FixImport{}, fmt.Errorf("magnum's registry: %w", err)
		}
		if !ok {
			continue
		}
		if err := r.into(raw); err != nil {
			return FixImport{}, fmt.Errorf("magnum's %s record of %s#%d does not read: %w", r.record, ref.Repo, ref.Number, err)
		}
	}
	return out, nil
}

// FixReReview reads magnum's side of the re-review of fix the fix lane
// asked on PR ref (FixReReview): the request by its id, or, with request
// 0, the review request since since that carries fix (a restart that cut
// the lane's record of the id finds it so, and asks no second one), and
// the fix.factory_round event since since that names fix. No registry has
// neither.
func (m *magnumRegistry) FixReReview(ctx context.Context, ref PRRef, fix fixwork.FixRef, request int64, since time.Time) (FixReReview, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return FixReReview{}, err
	}
	defer st.Close()
	since = since.Add(-fixReReviewSlack)
	var out FixReReview
	if request > 0 {
		r, err := st.RequestByID(ctx, request)
		switch {
		case errors.Is(err, store.ErrNotFound):
			out.Request, out.Gone = request, true
		case err != nil:
			return FixReReview{}, fmt.Errorf("magnum's registry: %w", err)
		default:
			out.Request, out.State, out.Answer = r.ID, r.State, store.Deref(r.Result)
		}
	} else {
		reqs, err := st.RequestsSince(ctx, engine.ReqReview, since)
		if err != nil {
			return FixReReview{}, fmt.Errorf("magnum's registry: %w", err)
		}
		for _, r := range reqs {
			var p struct {
				FixRef *fixwork.FixRef `json:"fix_ref"`
			}
			if json.Unmarshal(r.Payload, &p) == nil && p.FixRef != nil && *p.FixRef == fix {
				out.Request, out.State, out.Answer = r.ID, r.State, store.Deref(r.Result)
			}
		}
	}
	repo, err := st.RepoByFullName(ctx, ref.Repo)
	if errors.Is(err, store.ErrNotFound) {
		return out, nil
	} else if err != nil {
		return FixReReview{}, fmt.Errorf("magnum's registry: %w", err)
	}
	evs, err := st.EventsOfKindsSince(ctx, since, fixFactoryRound)
	if err != nil {
		return FixReReview{}, fmt.Errorf("magnum's registry: %w", err)
	}
	subject := engine.PRSubject(repo, ref.Number)
	for _, ev := range evs {
		if store.Deref(ev.Subject) != subject {
			continue
		}
		var d struct {
			FixRef    *fixwork.FixRef `json:"fix_ref"`
			Round     int             `json:"round"`
			Outcome   string          `json:"outcome"`
			TargetSHA string          `json:"target_sha"`
			ReviewURL string          `json:"review_url"`
			By        string          `json:"by"`
		}
		if json.Unmarshal(ev.Data, &d) != nil || d.FixRef == nil || *d.FixRef != fix {
			continue
		}
		out.End = &FixRoundEnd{Outcome: d.Outcome, Round: d.Round, TargetSHA: d.TargetSHA, ReviewURL: d.ReviewURL, By: d.By, At: ev.At}
		break // one end per fix: magnum writes it once
	}
	return out, nil
}

// MagnumAnswer reads magnum's answer to request id (MagnumAnswer): Gone
// for an id magnum's table no longer holds, and with no registry.
func (m *magnumRegistry) MagnumAnswer(ctx context.Context, id int64) (MagnumAnswer, error) {
	st, err := m.open()
	if err != nil {
		return MagnumAnswer{}, err
	}
	if st == nil {
		return MagnumAnswer{Gone: true}, nil
	}
	defer st.Close()
	r, err := st.RequestByID(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return MagnumAnswer{Gone: true}, nil
	case err != nil:
		return MagnumAnswer{}, fmt.Errorf("magnum's registry: %w", err)
	}
	return MagnumAnswer{State: r.State, Answer: store.Deref(r.Result)}, nil
}

// GitHubLow reads magnum's record of identity's run of low GitHub budget
// (engine.KVGitHubLow, which magnum's daemon writes from the rate its
// calls showed, at the tick that found it below [github] budget_floor, and
// removes once it recovered); ok false for none, no registry, or a record
// that does not read (engine.ParseGitHubLow).
func (m *magnumRegistry) GitHubLow(ctx context.Context, identity string) (engine.GitHubLow, bool, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return engine.GitHubLow{}, false, err
	}
	defer st.Close()
	raw, ok, err := st.GetKV(ctx, engine.KVGitHubLow(identity))
	if err != nil {
		return engine.GitHubLow{}, false, fmt.Errorf("magnum's registry: %w", err)
	}
	if !ok {
		return engine.GitHubLow{}, false, nil
	}
	low, ok := engine.ParseGitHubLow(raw)
	return low, ok, nil
}

// fixFactoryRound is magnum's event of the end of a round of the factory's
// fix (engine's fix_factory.go), which names its FixRef.
const fixFactoryRound = "fix.factory_round"

// FixPR reads PR ref as the fixer's start needs it (FixPR); no PR and no
// registry are a PR not found.
func (m *magnumRegistry) FixPR(ctx context.Context, ref PRRef) (FixPR, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return FixPR{}, err
	}
	defer st.Close()
	repo, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return FixPR{}, err
	}
	out := FixPR{Found: true, Open: pr.GHState == store.GHOpen, State: pr.GHState, URL: pr.URL, Head: pr.HeadSHA, HeadRef: store.Deref(pr.HeadRef),
		BaseRef: store.Deref(pr.BaseRef), DefaultBranch: repo.DefaultBranch, Author: store.Deref(pr.AuthorLogin),
		AuthorType: store.Deref(pr.AuthorType), Identity: pr.Identity}
	former, ok, err := st.GetKV(ctx, engine.KVPRFormerIdentities(pr.ID))
	if err != nil {
		return FixPR{}, fmt.Errorf("magnum's registry: %w", err)
	}
	if ok {
		out.Former = engine.FormerIdentities(former)
	}
	sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
	if err != nil {
		return FixPR{}, fmt.Errorf("magnum's registry: %w", err)
	}
	out.Review, out.HasReview = sums[pr.ID]
	return out, nil
}

// FixCI reads PR ref's CI as the factory's CI fix needs it (FixCIPR), with
// configured, the [[repo]] required_checks list; no PR is a PR not found,
// and so is no registry, which NoRegistry says.
func (m *magnumRegistry) FixCI(ctx context.Context, ref PRRef, configured []string) (FixCIPR, error) {
	st, err := m.open()
	switch {
	case err != nil:
		return FixCIPR{}, err
	case st == nil:
		return FixCIPR{NoRegistry: true}, nil
	}
	defer st.Close()
	repo, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return FixCIPR{}, err
	}
	out := FixCIPR{Found: true, Repo: repo, PR: pr}
	if out.Required, err = st.RequiredChecks(ctx, repo.FullName(), configured); err != nil {
		return FixCIPR{}, fmt.Errorf("magnum's registry: %w", err)
	}
	if out.GitHub, _, err = st.GitHubRequiredChecks(ctx, repo.FullName()); err != nil {
		return FixCIPR{}, fmt.Errorf("magnum's registry: %w", err)
	}
	if out.Files, out.Listed, err = st.PRFilesOf(ctx, pr.ID); err != nil {
		return FixCIPR{}, fmt.Errorf("magnum's registry: %w", err)
	}
	sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
	if err != nil {
		return FixCIPR{}, fmt.Errorf("magnum's registry: %w", err)
	}
	out.Review, out.HasReview = sums[pr.ID]
	return out, nil
}

// FixLook is one of your PRs as magnum's registry says it, for the
// factory's look (fix_open.go; MagnumFixes.FixLook), read in one opening of
// the registry, read only: its owner row (HasOwner false: none, so magnum
// fixes the PR), magnum's row and CI as the CI fix reads them (FixCIPR:
// the PR, its repository, the required checks, the files at the head,
// magnum's last posted review), magnum's last review that stands at the
// head (Stands: its own head's, or an older head's whose verdict the head
// kept, as the engine's openSummary and reviewStood say; nil when magnum
// has not reviewed the head, or it does not stand), the attention's kind
// while the PR needs attention (engine.KVPRAttention; "" for none), the
// links of its stalemate's threads (engine.KVPRStalemate) and the
// identities magnum reviewed the PR as before its own
// (engine.KVPRFormerIdentities), and the facts of its merge as the merge
// judge reads them (engine.ReadMergeFacts).
type FixLook struct {
	FixCIPR
	Owner    fixwork.FixOwner
	HasOwner bool
	Stands   *store.ReviewSummary
	// NoResult is the run of magnum's last review posted at the head when
	// it stored no result and no review stands there (store.PostedNoResult,
	// fixwork.Facts.NoResult); "" otherwise.
	NoResult  string
	Attention string
	Stalemate []string
	Former    []string
	Merge     waits.MergeFacts
}

// fixPR is l as the fixer's start reads a PR (FixPR), for the look's read
// of GitHub (readExternal).
func (l FixLook) fixPR() FixPR {
	pr := l.PR
	return FixPR{Found: l.Found, Open: pr.GHState == store.GHOpen, State: pr.GHState, URL: pr.URL, Head: pr.HeadSHA,
		HeadRef: store.Deref(pr.HeadRef), BaseRef: store.Deref(pr.BaseRef), DefaultBranch: l.Repo.DefaultBranch, Author: store.Deref(pr.AuthorLogin),
		AuthorType: store.Deref(pr.AuthorType), Identity: pr.Identity, Former: l.Former, HasReview: l.HasReview, Review: l.Review}
}

// LookPass is what the factory's look reads of magnum's registry once per
// tick (MagnumFixes.LookPass): each watch's poll record (engine.WatchPoll,
// store.KVWatchPoll; by its owner in lower case, missing for none or one
// that does not read) and the `magnum pause` spans that ended since the
// time asked, oldest first (the daemon.paused and daemon.resumed events, as
// the engine's openPauses reads them: rule 5's late clock counts from the
// end of each). It reads no fix or loop event of magnum's: the imported
// ledger stands for magnum's loops.
type LookPass struct {
	Polls  map[string]engine.WatchPoll
	Pauses []fixwork.Hold
}

// FixLook reads PR ref for the factory's look (FixLook), now: a PR or a
// registry magnum does not have is not found, with no owner row; an owner
// row that does not parse, and any read that fails, is an error (the PR
// gets no look in this tick). A PR whose owner row names no flip to the
// factory (none, magnum's, returning) is read no further than that row, and
// one GitHub has closed no further than its row (P3-3 of T4d.1's review):
// the look covers neither, and pr_work rows are never deleted, so every
// PR ever handed over would cost all of the reads below at each tick.
func (m *magnumRegistry) FixLook(ctx context.Context, ref PRRef) (FixLook, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return FixLook{}, err
	}
	defer st.Close()
	repo, pr, ok, err := magnumFixPR(ctx, st, ref)
	if err != nil || !ok {
		return FixLook{}, err
	}
	return m.lookOf(ctx, st, repo, pr, false)
}

// lookOf reads pr of repo in st for the factory's look (FixLook), in an
// opening of the registry its caller holds: past the owner row only for a
// PR the look covers (the factory's, open on GitHub), or for every PR with
// all (`magnum factory fix --compare` decides the factory's verdict of a
// PR magnum fixes: fix_compare.go).
func (m *magnumRegistry) lookOf(ctx context.Context, st *store.Store, repo store.Repo, pr store.PR, all bool) (FixLook, error) {
	out := FixLook{FixCIPR: FixCIPR{Found: true, Repo: repo, PR: pr}}
	var err error
	fail := func(err error) (FixLook, error) { return FixLook{}, fmt.Errorf("magnum's registry: %w", err) }
	kv := func(key string) (string, bool, error) { return st.GetKV(ctx, key) }
	switch raw, has, err := kv(fixwork.KVPRFixOwner(pr.ID)); {
	case err != nil:
		return fail(err)
	case has:
		if out.Owner, err = fixwork.ParseFixOwner(raw); err != nil {
			return fail(err)
		}
		out.HasOwner = true
	}
	if !all && (!out.HasOwner || !out.Owner.Factory() || pr.GHState != store.GHOpen) {
		return out, nil
	}
	if all { // the compare's list of PRs, not magnumFixPR's row: the required checks magnum read outside the rollup
		h, err := st.HeadChecksOf(ctx, pr.ID)
		if err != nil {
			return fail(err)
		}
		out.PR = pr.WithHeadChecks(h)
	}
	var configured []string
	if m.cfg != nil {
		configured = m.cfg.RequiredChecks(repo.FullName())
	}
	if out.Required, err = st.RequiredChecks(ctx, repo.FullName(), configured); err != nil {
		return fail(err)
	}
	if out.GitHub, _, err = st.GitHubRequiredChecks(ctx, repo.FullName()); err != nil {
		return fail(err)
	}
	if out.Files, out.Listed, err = st.PRFilesOf(ctx, pr.ID); err != nil {
		return fail(err)
	}
	sums, err := st.LastReviewSummaries(ctx, []int64{pr.ID})
	if err != nil {
		return fail(err)
	}
	out.Review, out.HasReview = sums[pr.ID]
	if out.HasReview {
		if out.Stands, err = m.standing(ctx, st, pr, out.Review); err != nil {
			return fail(err)
		}
	}
	if out.Stands == nil {
		if out.NoResult, err = st.PostedNoResult(ctx, pr.ID, pr.HeadSHA); err != nil {
			return fail(err)
		}
	}
	if pr.State == store.PRNeedsAttention {
		if out.Attention, _, err = kv(engine.KVPRAttention(pr.ID)); err != nil {
			return fail(err)
		}
	}
	raw, has, err := kv(engine.KVPRStalemate(pr.ID))
	if err != nil {
		return fail(err)
	}
	if s, ok := engine.ParseStalemate(raw); has && ok {
		for _, t := range s.Threads {
			out.Stalemate = append(out.Stalemate, t.URL)
		}
	}
	if raw, has, err = kv(engine.KVPRFormerIdentities(pr.ID)); err != nil {
		return fail(err)
	} else if has {
		out.Former = engine.FormerIdentities(raw)
	}
	if out.Merge, err = engine.ReadMergeFacts(ctx, st, m.cfg, repo.FullName(), out.PR); err != nil {
		return fail(err)
	}
	return out, nil
}

// standing is sum, magnum's last review of pr, when it stands at the head
// (the engine's openSummary): its own head's, or an older head's whose
// verdict the head kept, every judge's run after it (but an own pass) in
// the head's rounds a reply round that answered in its threads (the
// engine's reviewStood); nil when magnum has not reviewed the head.
func (m *magnumRegistry) standing(ctx context.Context, st *store.Store, pr store.PR, sum store.ReviewSummary) (*store.ReviewSummary, error) {
	if store.Deref(pr.ReviewedSHA) != pr.HeadSHA {
		return nil, nil
	}
	if sum.SHA == pr.HeadSHA {
		return &sum, nil
	}
	runs, err := st.RunsAfter(ctx, sum.RunID)
	if err != nil {
		return nil, err
	}
	var judges []config.Role
	if m.cfg != nil {
		judges = m.cfg.Judges()
	}
	last := map[int]store.Run{}
	for _, r := range runs {
		if slices.ContainsFunc(judges, func(j config.Role) bool { return j.Name == r.Role }) && r.Kind != store.RunOwnPass {
			last[r.Round] = r
		}
	}
	for _, r := range last {
		if store.Deref(r.Outcome) != pipeline.OutcomeReplied {
			return nil, nil
		}
	}
	return &sum, nil
}

// LookPass reads what the factory's look reads once per tick (LookPass):
// the poll records of owners' watches, and the `magnum pause` spans that
// ended since since. No registry has none.
func (m *magnumRegistry) LookPass(ctx context.Context, owners []string, since time.Time) (LookPass, error) {
	st, err := m.open()
	if st == nil || err != nil {
		return LookPass{}, err
	}
	defer st.Close()
	return lookPassIn(ctx, st, owners, since)
}

// lookPassIn is LookPass in an opening of the registry its caller holds.
func lookPassIn(ctx context.Context, st *store.Store, owners []string, since time.Time) (LookPass, error) {
	out := LookPass{Polls: map[string]engine.WatchPoll{}}
	for _, o := range owners {
		raw, ok, err := st.GetKV(ctx, store.KVWatchPoll(o))
		if err != nil {
			return LookPass{}, fmt.Errorf("magnum's registry: %w", err)
		}
		if p, read := engine.ParseWatchPoll(raw); ok && read {
			out.Polls[strings.ToLower(o)] = p
		}
	}
	evs, err := st.EventsOfKindsSince(ctx, since, "daemon.paused", "daemon.resumed")
	if err != nil {
		return LookPass{}, fmt.Errorf("magnum's registry: %w", err)
	}
	out.Pauses = pauseSpans(evs)
	return out, nil
}

// pauseSpans are the `magnum pause` spans of evs, daemon.paused and
// daemon.resumed events in the order written (the engine's openPauses): a
// pause renewed while it ran begins at its first event, and a resume with
// no pause before it (one that lifted nothing, or an infrastructure pause
// alone) is no span.
func pauseSpans(evs []store.Event) []fixwork.Hold {
	var holds []fixwork.Hold
	var from time.Time
	for _, ev := range evs {
		switch {
		case ev.Kind == "daemon.paused" && from.IsZero():
			from = ev.At
		case ev.Kind == "daemon.resumed" && !from.IsZero():
			holds = append(holds, fixwork.Hold{From: from, To: ev.At})
			from = time.Time{}
		}
	}
	return holds
}
