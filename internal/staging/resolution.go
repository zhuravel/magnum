package staging

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/textx"
)

// The resolution records: a resolver's merge on a staging branch may hold
// lines in neither parent (an "evil merge": a guard the resolver wrote), and
// such a line lives only in that merge commit. Once both PRs landed in the
// default branch with another combination and the default branch was
// merged into the env, the env still holds the line, which nothing else
// ever takes out. So each resolved merge a deploy pushes (and each one the
// backfill finds, backfill.go) is recorded beside the deploys' journals
// (<mirror_dir>/<owner>/<repo>.deploys/resolutions/<env>-<merge>.json, kept
// with the mirror they are about, read without git), and Tend checks the
// records: a record is stale (SS1) when its merge is on the env, every PR
// in it (the deployed one and the other PRs live on the env that touched
// its paths at the deploy) is merged into the default branch, the env's tip
// holds the commits those merges put there, the tip still holds the
// resolution's own lines and the default branch's file does not. A stale
// record's cleanup (cleanup.go) takes those lines out, as an effect of the
// deploy's journal, pushed by magnum itself when [staging] stale_cleanup is
// "push" (the default), on the operator's word for "ask", never for "off",
// which reports it. Whatever the record cannot settle that way goes to the
// operator with the exact lines: the record holds them, and only
// ReadCleanup (`magnum staging --show <effect>`) hands them out. They are
// the repository's code, so no event, Why, log line or toast quotes them:
// those name the paths, the lines' numbers in the merge and their count.

// The modes of [staging] stale_cleanup (Deps.StaleCleanup).
const (
	CleanupPush = "push"
	CleanupAsk  = "ask"
	CleanupOff  = "off"
)

// The states of a PR (PRState.State).
const (
	PROpen   = "open"
	PRMerged = "merged"
	PRClosed = "closed"
)

// PRState is a PR's state as Deps.PRStates answers it: open, merged or
// closed, its head, and once merged the commit its merge put on the base
// branch (the merge, squash or last rebased commit).
type PRState struct {
	State       string
	Head        string
	MergeCommit string
}

// The bounds of the records.
const (
	resolutionVersion = 1
	// resolutionsDir is the records' directory in the deploys dir.
	resolutionsDir = "resolutions"
	// maxRecord bounds a record file a read takes.
	maxRecord = 4 << 20
	// maxOthers is how many open PRs live on an env a record looks at for
	// the other PRs; more, and the other PRs are not known.
	maxOthers = 50
	// maxReportRuns is how many runs of the resolution's own lines a
	// report names by their lines in the merge; the rest are counted. A
	// report never quotes the lines (staleFile.words).
	maxReportRuns = 10
	// maxRebuilds is how many times a cleanup builds again after the tip
	// moved; one more move gives up until the next check.
	maxRebuilds = 1
	// keepClosed is how long a closed record stays after its last check
	// (the backfill's state file keeps an env from being read again).
	keepClosed = 90 * 24 * time.Hour
)

// The states of a record.
const (
	recOpen     = "open"      // checked again when what it depends on changes
	recCleaning = "cleaning"  // its cleanup effect runs or waits for the operator
	recNeedsYou = "needs you" // reported: the operator's
	recClosed   = "closed"    // nothing left to do
)

// resolution is a resolved merge's record: the repository, the env, the
// merge and its parents, the PR it deployed, the paths whose resolution
// holds lines of its own, the other PRs live on the env that touched those
// paths when it was made, and the last check's state.
type resolution struct {
	V     int    `json:"v"`
	Repo  string `json:"repo"`
	Env   Env    `json:"env"`
	Merge string `json:"merge"`
	Tip   string `json:"tip"`  // the merge's first parent
	Head  string `json:"head"` // its second parent: the PR's head
	// PR is the PR it deployed (0: not known, a backfilled merge whose PR
	// was not found), HeadRef its head branch, Effect the deploy's effect
	// ("" for a backfilled merge).
	PR         int      `json:"pr"`
	HeadRef    string   `json:"head_ref,omitempty"`
	Effect     EffectID `json:"effect,omitempty"`
	Backfilled bool     `json:"backfilled,omitempty"`
	// Paths are the resolved paths that hold lines of the resolution's own.
	Paths []resolvedPath `json:"paths,omitempty"`
	// Others are the open PRs live on the env when it was recorded whose
	// changes touch a resolved path; OthersUnknown says why they could not
	// be told ("" = they were), which bars the automatic push.
	Others        []int     `json:"others,omitempty"`
	OthersUnknown string    `json:"others_unknown,omitempty"`
	At            time.Time `json:"at"`
	// The checks: the state, its words, what the last check saw (Checked:
	// the env's tip and the PRs' states), the report last given (Reported:
	// its words) and the cleanup effect it started.
	State     string    `json:"state"`
	Why       string    `json:"why,omitempty"`
	Checked   string    `json:"checked,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
	Reported  string    `json:"reported,omitempty"`
	Cleanup   EffectID  `json:"cleanup,omitempty"`
}

// resolvedPath is a resolved path: the merge's blob and its parents' (""
// for absent) and the runs of the resolution's own lines; Unread says why
// they could not be told (the files too far apart), which no cleanup takes.
type resolvedPath struct {
	Path   string `json:"path"`
	Merge  string `json:"merge,omitempty"`
	Ours   string `json:"ours,omitempty"`
	Theirs string `json:"theirs,omitempty"`
	Hunks  []hunk `json:"hunks,omitempty"`
	Unread string `json:"unread,omitempty"`
}

// prs are the record's PRs: the deployed one (0 when not known), then the
// others.
func (r *resolution) prs() []int { return append([]int{r.PR}, r.Others...) }

// paths are the record's resolved paths.
func (r *resolution) paths() []string {
	out := make([]string, len(r.Paths))
	for i, p := range r.Paths {
		out[i] = p.Path
	}
	return out
}

// prList names the record's PRs: "#5 and #4", "#5" ("the deployed PR" when
// not known).
func (r *resolution) prList() string {
	var names []string
	for _, n := range r.prs() {
		if n > 0 {
			names = append(names, "#"+strconv.Itoa(n))
		}
	}
	if len(names) == 0 {
		return "the deployed PR (not known)"
	}
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// sha7 is a sha cut to 7 characters, as the cleanup's words name it.
func sha7(sha string) string { return sha[:min(7, len(sha))] }

// recordName is the record file of env's merge.
func recordName(env, merge string) string { return env + "-" + merge + ".json" }

// openRecords opens the records' directory of the deploys dir root,
// creating it when create.
func openRecords(root *os.Root, create bool) (*os.Root, error) {
	if create {
		if err := root.Mkdir(resolutionsDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return root.OpenRoot(resolutionsDir)
}

// readRecord reads the record name in rr.
func readRecord(rr *os.Root, name string) (*resolution, error) {
	data, err := fsx.ReadRegularIn(rr, name, maxRecord)
	if err != nil {
		return nil, err
	}
	var r resolution
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("record %s: %w", name, err)
	}
	if r.V != resolutionVersion || recordName(r.Env.Name, r.Merge) != name {
		return nil, fmt.Errorf("record %s: of another build", name)
	}
	return &r, nil
}

// writeRecord writes r atomically.
func writeRecord(rr *os.Root, r *resolution) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomicIn(rr, recordName(r.Env.Name, r.Merge), data, 0o600)
}

// readRecords reads every record in rr, by env then merge; a file it cannot
// read is passed over.
func readRecords(rr *os.Root) []*resolution {
	entries, err := fs.ReadDir(rr.FS(), ".")
	if err != nil {
		return nil
	}
	var out []*resolution
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), backfillSuffix) {
			continue
		}
		if r, err := readRecord(rr, e.Name()); err == nil {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b *resolution) int {
		return cmp.Or(strings.Compare(a.Env.Name, b.Env.Name), strings.Compare(a.Merge, b.Merge))
	})
	return out
}

// cleanDeps is the repository's mirror dir and the cleanup's git: a
// deploy's (deployDeps), which the factory's client lacks.
func (c *Client) cleanDeps(repo string) (string, cleanGit, error) {
	dir, g, err := c.deployDeps(repo)
	if err != nil {
		return "", nil, err
	}
	cg, ok := g.(cleanGit)
	if !ok {
		return "", nil, errNotDeployable
	}
	return dir, cg, nil
}

// fileReader reads a file at a commit: in the mirror (blobAt) or in the
// backfill's full clone (cloneBlob).
type fileReader func(rev, path string) (blob, error)

// recordOf reads a resolved merge's record from its files at each of paths
// (the conflicted ones): the merge's, the tip's (its first parent) and the
// head's (its second), through read; the paths whose resolution holds no
// line of its own are left out. A path whose files cannot be told apart
// (errTooLarge) is kept, Unread saying so.
func recordOf(read fileReader, repo string, env Env, merge, tip, head string, paths []string) (*resolution, error) {
	r := &resolution{V: resolutionVersion, Repo: repo, Env: env, Merge: merge, Tip: tip, Head: head, State: recOpen}
	for _, p := range paths {
		m, err := read(merge, p)
		if err != nil {
			return nil, fmt.Errorf("%s at the merge: %w", safePath(p), err)
		}
		ours, err := read(tip, p)
		if err != nil {
			return nil, fmt.Errorf("%s at the tip: %w", safePath(p), err)
		}
		theirs, err := read(head, p)
		if err != nil {
			return nil, fmt.Errorf("%s at the head: %w", safePath(p), err)
		}
		if m.Absent {
			continue // removed: no line of its own
		}
		rp := resolvedPath{Path: p, Merge: m.OID, Ours: ours.OID, Theirs: theirs.OID}
		hunks, err := ownHunks(m.Data, ours.Data, theirs.Data)
		switch {
		case errors.Is(err, errTooLarge):
			rp.Unread = err.Error()
		case err != nil:
			return nil, err
		case len(hunks) == 0:
			continue
		}
		rp.Hunks = hunks
		r.Paths = append(r.Paths, rp)
	}
	if len(r.Paths) == 0 {
		r.State, r.Why = recClosed, "the resolution holds no line of its own"
	}
	return r, nil
}

// othersOf are the open PRs but deployed live on env (latest, pushed or an
// older head, from the last Refresh's state) whose changes touch one of
// paths (their changed paths: the state's, else read in the mirror, the
// caller holding its flock); why says why they cannot be told, which one
// whose state on env is unknown and whose changes touch a path makes so.
func (c *Client) othersOf(ctx context.Context, dir string, env map[string]string, repo string, e Env, deployed int, paths []string) ([]int, string) {
	st := c.get(repo)
	now := c.d.Now()
	switch {
	case st == nil:
		return nil, "no staging read of " + repo + " yet"
	case st.Err != "":
		return nil, "the staging read failed: " + oneLine(st.Err)
	}
	var maybe []int // live, or whose state on e cannot be told
	unknown := map[int]string{}
	for _, n := range slices.Sorted(maps.Keys(st.PRs)) {
		p := st.PRs[n]
		if n == deployed {
			continue
		}
		s := st.status(PR{Repo: repo, Number: n, Head: p.Head, Base: p.Base}, e, now, cached{st})
		switch s.State {
		case StateLatest, StatePushed, StateOutdated:
			maybe = append(maybe, n)
		case StateUnknown:
			maybe, unknown[n] = append(maybe, n), oneLine(s.Why)
		}
	}
	if len(maybe) > maxOthers {
		return nil, fmt.Sprintf("%d open PRs are or may be live on %s, over %d", len(maybe), e.Name, maxOthers)
	}
	var others []int
	for _, n := range maybe {
		p := st.PRs[n]
		files, why := c.changedPaths(ctx, dir, env, st, p)
		switch {
		case why != "":
			return nil, fmt.Sprintf("PR #%d's changed paths: %s", n, why)
		case !slices.ContainsFunc(files, func(f string) bool { return slices.Contains(paths, f) }):
		case unknown[n] != "":
			return nil, fmt.Sprintf("PR #%d touches a resolved path, and its state on %s cannot be told: %s", n, e.Name, unknown[n])
		default:
			others = append(others, n)
		}
	}
	return others, ""
}

// changedPaths is p's changed paths, base...head: the state's, else read in
// the mirror; why says why not.
func (c *Client) changedPaths(ctx context.Context, dir string, env map[string]string, st *state, p *prData) ([]string, string) {
	if e := st.Paths[pathsKey(p.Base, p.Head)]; e != nil && e.Err == "" {
		return e.Paths, ""
	}
	if !validBranch(p.Base) {
		return nil, "the base is no branch name"
	}
	files, err := c.d.Git.ChangedPaths(ctx, dir, env, "refs/heads/"+p.Base, p.Head)
	if err != nil {
		return nil, gitReason(err)
	}
	return files, ""
}

// recordPushed records each resolved merge a deploy of repo pushed that has
// no record yet: from its journal (the env, the merge, its tip and head,
// the conflicted paths) and the files the hand-off and merge-tree left in
// the mirror, the other PRs from the last Refresh. The record's file is its
// own mark: a merge is recorded once.
func (c *Client) recordPushed(ctx context.Context, repo, dir string, root, rr *os.Root, g cleanGit) error {
	var errs []error
	for _, j := range readJournals(root) {
		if j.Kind != "" || j.PushedAt.IsZero() || j.Conflicted == 0 || !isOID(j.Merge) || !strings.EqualFold(j.Repo, repo) ||
			!envNameRe.MatchString(j.Env.Name) {
			continue
		}
		if _, err := rr.Lstat(recordName(j.Env.Name, j.Merge)); err == nil {
			continue
		}
		env, err := c.gitEnv(repo)
		if err != nil {
			return err
		}
		var rec *resolution
		err = c.tendMirror(ctx, dir, func() error {
			read := func(rev, path string) (blob, error) { return g.blobAt(ctx, dir, env, rev, path) }
			var err error
			if rec, err = recordOf(read, j.Repo, j.Env, j.Merge, j.Tip, j.PR.Head, j.Conflicts); err != nil || rec.State == recClosed {
				return err
			}
			rec.Others, rec.OthersUnknown = c.othersOf(ctx, dir, env, repo, j.Env, j.PR.Number, rec.paths())
			return nil
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("the record of %s's merge %s: %w", j.ID, short(j.Merge), err))
			continue
		}
		rec.PR, rec.HeadRef, rec.Effect, rec.At = j.PR.Number, j.PR.HeadRef, j.ID, c.d.Now()
		if j.Conflicted > len(j.Conflicts) {
			rec.OthersUnknown = cmp.Or(rec.OthersUnknown, fmt.Sprintf("the deploy kept %d of its %d conflicted paths", len(j.Conflicts), j.Conflicted))
		}
		if err := writeRecord(rr, rec); err != nil {
			errs = append(errs, err)
			continue
		}
		c.d.Log.Info("staging: a resolved merge recorded", "repo", repo, "env", j.Env.Name, "merge", short(j.Merge),
			"paths", len(rec.Paths), "others", rec.Others, "state", rec.State)
	}
	return errors.Join(errs...)
}

// The acts of a check (verdict.act).
const (
	actKeep   = iota // nothing to do yet: why says what it waits for
	actClose         // nothing left to do
	actReport        // the operator's: why, and where the lines sit
	actClean         // stale: clean the paths, report the others
)

// verdict is what a check of a record found.
type verdict struct {
	act int
	why string
	// unread: kept for want of a read of staging after the record (no
	// Refresh since, or the mirror's branch behind the merge), which a
	// later read settles whatever else changes.
	unread bool
	clean  []cleanFile
	// needs are the stale paths the cleanup cannot take, each with why and
	// where its lines sit, never the lines (the report's words,
	// staleFile.words); all are every stale path's words.
	needs, all []string
	// paths are the stale paths.
	paths []string
}

// cleanFile is a path a cleanup changes: its mode, the tip's blob, the new
// one and how it was found (Master: the default branch's own file; else
// the tip's file without the resolution's own lines, Lines of them, from
// the record's hunks Hunks, by their index).
type cleanFile struct {
	Path   string `json:"path"`
	Mode   string `json:"mode"`
	Old    string `json:"old"`
	New    string `json:"new"`
	Master bool   `json:"master,omitempty"`
	Lines  int    `json:"lines"`
	Hunks  []int  `json:"hunks"`
}

// judge checks rec on env's tip and the default branch's tip base: SS1 on
// the PRs' states (states) and the env's statuses (st), then the files
// (read lazily in the mirror, the caller holding its flock).
func (c *Client) judge(ctx context.Context, g cleanGit, dir string, env map[string]string, rec *resolution, tip, base string,
	states map[int]PRState, st *state) (verdict, error) {
	e := rec.Env
	if !isOID(tip) {
		return verdict{act: actKeep, why: "the remote has no " + e.Branch}, nil
	}
	if st == nil || !st.At.After(rec.At) {
		// The env's tip and statuses must be read after the record: the
		// mirror's branch is the last fetch's, which a deploy's own push
		// does not move.
		return verdict{act: actKeep, unread: true, why: "it waits for a staging read after the record"}, nil
	}
	on, err := g.isAncestor(ctx, dir, rec.Merge, tip)
	if err != nil {
		return verdict{}, err
	}
	if !on {
		behind, err := g.isAncestor(ctx, dir, tip, rec.Merge)
		switch {
		case err != nil:
			return verdict{}, err
		case behind:
			return verdict{act: actKeep, unread: true, why: "the mirror's " + e.Branch + " is behind the merge: it waits for the next fetch"}, nil
		}
		return verdict{act: actClose, why: "the merge " + sha7(rec.Merge) + " is no longer in " + e.Branch + "'s history (a reset or a rebuild): nothing to clean"}, nil
	}
	var live, waits, reports []string
	for _, n := range rec.prs() {
		if n <= 0 {
			reports = append(reports, "the PR it deployed is not known (a merge from before magnum kept records)")
			continue
		}
		s, ok := states[n]
		if !ok {
			waits = append(waits, fmt.Sprintf("#%d's state cannot be read", n))
			continue
		}
		switch s.State {
		case PROpen:
			switch statusOf(st, rec.Repo, n, e, c.d.Now()) {
			case StateLatest, StatePushed, StateOutdated:
				live = append(live, fmt.Sprintf("#%d is open and live on %s", n, e.Name))
			case StateNone:
				reports = append(reports, fmt.Sprintf("#%d is open but no longer live on %s while the resolution's lines stay", n, e.Name))
			default:
				waits = append(waits, fmt.Sprintf("whether #%d is on %s cannot be told", n, e.Name))
			}
		case PRClosed:
			reports = append(reports, fmt.Sprintf("#%d was closed without a merge", n))
		case PRMerged:
			if !isOID(s.MergeCommit) {
				waits = append(waits, fmt.Sprintf("#%d's merge commit is not known yet", n))
				continue
			}
			in, err := g.isAncestor(ctx, dir, s.MergeCommit, tip)
			switch {
			case err != nil:
				waits = append(waits, fmt.Sprintf("#%d's merge commit %s is not in the mirror yet", n, sha7(s.MergeCommit)))
			case !in:
				waits = append(waits, fmt.Sprintf("the default branch's merge of #%d (%s) is not on %s yet", n, sha7(s.MergeCommit), e.Name))
			}
		default:
			waits = append(waits, fmt.Sprintf("#%d's state %q is none magnum knows", n, oneLine(s.State)))
		}
	}
	if rec.OthersUnknown != "" {
		reports = append(reports, "the other PRs live on "+e.Name+" at the deploy are not known ("+rec.OthersUnknown+")")
	}
	switch {
	case len(live) > 0:
		return verdict{act: actKeep, why: "still right: " + strings.Join(live, ", ")}, nil
	case len(waits) > 0:
		return verdict{act: actKeep, why: "not stale yet: " + waits[0]}, nil
	case !isOID(base):
		return verdict{act: actKeep, why: "the default branch is not in the mirror"}, nil
	}
	files, err := c.staleFiles(ctx, g, dir, env, rec, tip, base)
	if err != nil {
		return verdict{}, err
	}
	if len(files) == 0 {
		return verdict{act: actClose, why: "the resolution's own lines are gone from " + e.Branch + ", or the default branch holds them: nothing to clean"}, nil
	}
	v := verdict{act: actClean}
	for _, f := range files {
		v.all, v.paths = append(v.all, f.words("")), append(v.paths, f.path.Path)
	}
	if len(reports) > 0 {
		v.act, v.why, v.needs = actReport, strings.Join(reports, "; ")+": magnum never cleans it by itself", v.all
		return v, nil
	}
	for _, f := range files {
		cp, why := f.cleanup(rec)
		if why != "" {
			v.needs = append(v.needs, f.words(why))
			continue
		}
		v.clean = append(v.clean, cp)
	}
	if len(v.clean) == 0 {
		v.act, v.why = actReport, "the cleanup cannot take the resolution's own lines out by itself"
	}
	return v, nil
}

// statusOf is open PR n's state on e from st: unknown without a read of it.
func statusOf(st *state, repo string, n int, e Env, now time.Time) State {
	if st == nil || st.PRs[n] == nil {
		return StateUnknown
	}
	p := st.PRs[n]
	return st.status(PR{Repo: repo, Number: n, Head: p.Head, Base: p.Base}, e, now, cached{st}).State
}

// staleFile is a resolved path whose resolution's own lines the env's tip
// still holds and the default branch's file does not: the tip's file and
// the default branch's, the runs found (at, n, own; hunks their index in
// the record's path) and whether a run is astray or replaced a parent's
// lines.
type staleFile struct {
	path            resolvedPath
	tip, master     blob
	at, n, hunks    []int
	own             [][]string
	astray, replace bool
}

// staleFiles are rec's paths that are stale on tip, the files read lazily in
// the mirror at tip and base.
func (c *Client) staleFiles(ctx context.Context, g cleanGit, dir string, env map[string]string, rec *resolution, tip, base string) ([]staleFile, error) {
	var out []staleFile
	for _, p := range rec.Paths {
		t, err := g.blobAt(ctx, dir, env, tip, p.Path)
		if err != nil {
			return nil, fmt.Errorf("%s at %s: %w", safePath(p.Path), short(tip), err)
		}
		m, err := g.blobAt(ctx, dir, env, base, p.Path)
		if err != nil {
			return nil, fmt.Errorf("%s at %s: %w", safePath(p.Path), short(base), err)
		}
		f := staleFile{path: p, tip: t, master: m}
		if p.Unread != "" && !t.Absent {
			f.astray = true
			out = append(out, f)
			continue
		}
		tipLines, masterLines := splitLines(t.Data), splitLines(m.Data)
		for k, h := range p.Hunks {
			if holds(masterLines, h) {
				continue // the default branch holds them: not the resolution's alone
			}
			switch i, how := locate(tipLines, h); how {
			case hunkFound:
				f.at, f.n, f.own, f.hunks = append(f.at, i), append(f.n, len(h.Lines)), append(f.own, h.Lines), append(f.hunks, k)
				f.replace = f.replace || h.Replaced
			case hunkAstray:
				f.astray = true
			}
		}
		if len(f.at) > 0 || f.astray {
			out = append(out, f)
		}
	}
	return out, nil
}

// cleanup is f's cleanup (SS2): the tip's file without the resolution's own
// lines, pushed only when it is the default branch's own file (a) or, for a
// record of a deploy (never a backfilled one), when its diff against the
// tip's only deletes those lines (b); why says why the path needs the
// operator instead.
func (f staleFile) cleanup(rec *resolution) (cleanFile, string) {
	p := f.path.Path
	switch {
	case isMigration(p):
		return cleanFile{}, "a migration: magnum never cleans one by itself"
	case isWorkflow(p):
		return cleanFile{}, "a workflow file: magnum never cleans one by itself"
	case f.path.Unread != "":
		return cleanFile{}, oneLine(f.path.Unread)
	case f.astray:
		return cleanFile{}, "the removal does not apply: the lines are not there as the resolution wrote them"
	case f.replace:
		return cleanFile{}, "the resolution's lines took the place of a parent's lines: taking them out alone is no cleanup"
	case !slices.Contains(blobModes, f.tip.Mode) || f.tip.Mode == "120000":
		return cleanFile{}, "the file on staging is not a regular file"
	}
	lines, ok := withoutRuns(splitLines(f.tip.Data), f.at, f.n)
	if !ok {
		return cleanFile{}, "the resolution's runs overlap in the file on staging"
	}
	data := joinLines(lines)
	count := 0
	for _, n := range f.n {
		count += n
	}
	cp := cleanFile{Path: p, Mode: f.tip.Mode, Old: f.tip.OID, Lines: count, Hunks: slices.Clone(f.hunks)}
	switch {
	case !f.master.Absent && bytes.Equal(data, f.master.Data):
		cp.New, cp.Master = f.master.OID, true
		return cp, ""
	case rec.Backfilled:
		return cleanFile{}, "the file on staging without the resolution's lines is not the default branch's, and a merge from before magnum kept records is cleaned only to that"
	case !onlyDeletes(splitLines(f.tip.Data), lines, f.own):
		return cleanFile{}, "the cleanup would change more than the resolution's own lines"
	}
	cp.New = blobID(data, f.tip.OID)
	return cp, ""
}

// words are f's report: its path, why it needs the operator, and how many
// of the resolution's own lines the record holds and where they sit in the
// merge's file. Never the lines: they are the repository's code, and the
// report's words go into events, the daemon's log, the registry and
// toasts; only `magnum staging --show <effect>` prints them (ReadCleanup).
func (f staleFile) words(why string) string {
	var b strings.Builder
	b.WriteString(safePath(f.path.Path))
	if why != "" {
		b.WriteString(" (" + why + ")")
	}
	if n, at := linesAt(f.path.Hunks); n > 0 {
		fmt.Fprintf(&b, ": %s of the resolution's own, %s of the merge", textx.Count(n, "line", "lines"), at)
	}
	return b.String()
}

// linesAt counts hunks' lines and names where they sit in the merge's file:
// "line 3", "lines 3-4 and 9", at most maxReportRuns runs named, the rest
// counted.
func linesAt(hunks []hunk) (int, string) {
	n := 0
	var runs []string
	for _, h := range hunks {
		if len(h.Lines) == 0 {
			continue
		}
		n += len(h.Lines)
		run := strconv.Itoa(h.Line)
		if len(h.Lines) > 1 {
			run += "-" + strconv.Itoa(h.Line+len(h.Lines)-1)
		}
		runs = append(runs, run)
	}
	if n == 0 {
		return 0, ""
	}
	if len(runs) > maxReportRuns {
		runs = append(runs[:maxReportRuns], fmt.Sprintf("%d more runs", len(runs)-maxReportRuns))
	}
	word := textx.Plural(n, "line ", "lines ")
	if len(runs) == 1 {
		return n, word + runs[0]
	}
	return n, word + strings.Join(runs[:len(runs)-1], ", ") + " and " + runs[len(runs)-1]
}

// showHint names the command that prints effect id's lines.
func showHint(id EffectID) string {
	return "`magnum staging --show " + string(id) + "` shows the lines"
}

// checkKey is what a check of rec depends on: the env's tip, and each PR's
// state, head, merge commit and, open, its state on the env.
func checkKey(rec *resolution, tip string, states map[int]PRState, st *state, now time.Time) string {
	parts := []string{"tip " + tip}
	for _, n := range rec.prs() {
		s := states[n]
		part := fmt.Sprintf("#%d %s %s %s", n, s.State, s.Head, s.MergeCommit)
		if s.State == PROpen {
			part += " " + string(statusOf(st, rec.Repo, n, rec.Env, now))
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// staleWords is what a plan of env says of its stale resolutions (EnvPlan's
// Stale): each record that a cleanup takes or that needs the operator, and
// whether the cleanup runs first or waits for the operator; "" for none. It
// reads the records and the journals, no git.
func staleWords(root *os.Root, e Env) string {
	rr, err := openRecords(root, false)
	if err != nil {
		return ""
	}
	defer rr.Close()
	journals := readJournals(root)
	var out []string
	for _, rec := range readRecords(rr) {
		if rec.Env != e {
			continue
		}
		what := e.Branch + " holds a stale resolution of " + sha7(rec.Merge) + " (" + listed(rec.paths()) + ")"
		var j *journal
		if i := slices.IndexFunc(journals, func(j *journal) bool { return j.ID == rec.Cleanup }); i >= 0 {
			j = journals[i]
		}
		switch {
		case rec.State == recCleaning && j != nil && j.live():
			out = append(out, what+": magnum's cleanup "+string(j.ID)+" runs first")
		case rec.State == recCleaning && j != nil && j.Await:
			out = append(out, what+": its cleanup "+string(j.ID)+" waits for your word (`magnum staging --clean "+string(j.ID)+"`)")
		case rec.State == recNeedsYou:
			out = append(out, what+": it waits for you ("+oneLine(rec.Why)+")")
		}
	}
	return strings.Join(out, "; ")
}
