// Package gitx holds every git operation magnum needs: fetching PR heads into
// refs/magnum/pr/N, detached switches and placeholder resets in review slots,
// worktree management, dirty/unpushed guards and the diff queries behind
// "did this PR touch db/".
//
// All commands go through an execx.Runner (never os/exec), run as
// `git -C <dir> ...`, and are marked Mutates when they change repository state
// so --dry-run only prints them. Inputs that end up as git arguments (refs,
// branch names, worktree paths) are validated so a hostile branch name can
// never be parsed as an option. The variables that redirect git to another
// repository (GIT_DIR and friends, see ScrubbedEnv) are removed from the
// environment of every command, and none runs the clone's hooks (see Env).
package gitx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/execx"
)

// remote is the only remote magnum talks to.
const remote = "origin"

// Timeouts for the operations that can legitimately run long on a big repo.
// worktreeTimeout is the switches', resets', diffs' and removes' in a
// worktree; worktreeAddTimeout is `git worktree add`'s alone: it checks the
// whole tree out, and one of a watched repository with 600 MB of images
// took about 4 minutes on a busy machine, while several at once ran past 5
// and each left its path in the way (ClearInterruptedAdd). The adds of a
// clone run one at a time (lockAdds), so 20 minutes is five times that one
// add; the caller's context (a round's, which an abort or a shutdown
// cancels) ends it sooner.
const (
	fetchTimeout       = 5 * time.Minute
	worktreeTimeout    = 5 * time.Minute
	worktreeAddTimeout = 20 * time.Minute
	cloneTimeout       = 30 * time.Minute
)

var (
	// ErrNoSuchRef is returned when a ref or revision does not resolve.
	ErrNoSuchRef = errors.New("gitx: no such ref")
	// ErrNoMergeBase is returned when two revisions share no history.
	ErrNoMergeBase = errors.New("gitx: no merge base")
)

// PRRef is the local ref a PR head is fetched into.
func PRRef(number int) string { return fmt.Sprintf("refs/magnum/pr/%d", number) }

// Client runs git through an execx.Runner. It is safe for concurrent use;
// fetches into the same clone are serialized because concurrent fetches of the
// same ref (two PRs sharing a base branch) fail with "cannot lock ref". The
// lock only covers this process; a fetch that still loses the race to another
// process (the CLI next to the daemon) is retried once.
type Client struct {
	run execx.Runner

	// HTTPSFetch makes fetches from a clone whose origin is a github.com SSH
	// URL go over HTTPS with gh as the credential helper (see fetchArgs).
	// The app turns it on; the zero value keeps fetching from origin.
	HTTPSFetch bool
	// FetchAs, when set, is who a network command of the client (a fetch,
	// a clone, an ls-remote of origin) reaches github.com/<owner>/<repo>
	// as ([github] fetch_as_poll): env, an identity's gh config dir
	// (identity.Source.Env), goes over the command, which then reaches the
	// repository's HTTPS URL with gh as git's only credential helper,
	// whatever form origin has. ok false (no identity reads the
	// repository) leaves the command as it was; err fails it before git
	// runs. nil: fetches go as before.
	FetchAs func(ctx context.Context, owner, repo string) (env map[string]string, ok bool, err error)

	mu       sync.Mutex
	fetching map[string]chan struct{} // per clone, a 1-slot semaphore
	origins  map[string]originEntry   // FindClone's origin cache, by .git path
}

// scrubbedEnv lists the variables that point git at a repository, work tree,
// index, object store or ref namespace other than the one -C names. An
// inherited GIT_DIR would make `git -C <slot> switch --discard-changes` move
// another repository's HEAD.
var scrubbedEnv = []string{
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_INDEX_FILE",
	"GIT_OBJECT_DIRECTORY",
	"GIT_COMMON_DIR",
	"GIT_NAMESPACE",
}

// ScrubbedEnv returns the environment variables gitx removes from every git
// command it runs. Code that runs git outside gitx should put the same list
// in execx.Cmd.Unset.
func ScrubbedEnv() []string { return slices.Clone(scrubbedEnv) }

// New returns a Client that executes commands with r.
func New(r execx.Runner) *Client {
	return &Client{run: r, fetching: make(map[string]chan struct{}), origins: make(map[string]originEntry)}
}

// call describes how one git invocation is run.
type call struct {
	label   string // short human name; also the error context
	mutates bool
	timeout time.Duration
	probe   bool // a non-zero exit is an expected answer, logged at Debug
	// noExit is the one exit code that answers no (1: `config --get` has no
	// such key, `symbolic-ref -q` no symbolic ref), logged at Debug; any other
	// failure warns. 0 = none.
	noExit int
	// env is the caller's environment over the command (a commit's author,
	// a push's gh config dir), never over a key of gitx's own (gitEnv).
	env map[string]string
	// stdin is written to git (cat-file --batch's object names).
	stdin []byte
	// stdout, when set, gets what git writes on stdout as it writes it,
	// and the result keeps none of it (its stderr is kept as always):
	// output the caller bounds itself (DiffHeadWrite's patch).
	stdout io.Writer
}

// git runs `git -C dir args...`. Errors are wrapped with the label and keep the
// underlying *execx.ExitError reachable through errors.As.
func (c *Client) git(ctx context.Context, dir string, k call, args ...string) (execx.Result, error) {
	if err := checkDir(dir); err != nil {
		return execx.Result{}, fmt.Errorf("gitx: %s: %w", k.label, err)
	}
	res, err := c.run.Run(ctx, gitCommand(dir, k, args))
	if err != nil {
		return res, fmt.Errorf("gitx: %s: %w", k.label, err)
	}
	return res, nil
}

// gitCommand is the command git runs as: `git -C dir args...` with gitx's
// environment, or `git --git-dir=<it> -c core.commitGraph=false args...`
// for a dir that names a bare repository of gitx's own (gitDirPrefix,
// Isolated's).
func gitCommand(dir string, k call, args []string) execx.Cmd {
	env := gitEnv(k.mutates)
	for key, v := range k.env {
		if _, own := env[key]; !own {
			env[key] = v
		}
	}
	where := []string{"-C", dir}
	if gitDir, bare := strings.CutPrefix(dir, gitDirPrefix); bare {
		where, dir = []string{"--git-dir=" + gitDir, "-c", noCommitGraph}, gitDir
	}
	cmd := execx.Cmd{
		Name:    "git",
		Args:    append(where, args...),
		Stdin:   k.stdin,
		Env:     env,
		Unset:   ScrubbedEnv(),
		Timeout: k.timeout,
		Mutates: k.mutates,
		Label:   "git " + k.label,
		Probe:   k.probe,
	}
	if k.noExit != 0 {
		cmd.Expected = func(r execx.Result) bool { return r.Code == k.noExit }
	}
	if k.stdout != nil {
		// stderr stays out of the stream; the capture keeps stdout's last
		// byte alone, not a copy of up to execx.MaxOutput.
		cmd.Stream, cmd.StreamErr, cmd.KeepTail = k.stdout, io.Discard, 1
	}
	// -C is resolved against the process cwd, so only an absolute dir may also
	// become Dir (a relative one would be applied twice).
	if filepath.IsAbs(dir) {
		cmd.Dir = dir
	}
	return cmd
}

// hooksOff is the configuration every git command of magnum's runs with.
// core.hooksPath=/dev/null, so git runs none of the clone's hooks. A PR's
// setup script (bundle install, npm install through the pool's scripts) can
// point core.hooksPath into the work tree (husky's .husky/_, lefthook) or
// write .git/hooks, and every later checkout, fetch or ref update would run
// that code outside the sandbox. Magnum relies on no hook; Git LFS content
// comes through its smudge filter, which is not a hook. The setting goes in
// the environment (GIT_CONFIG_COUNT and its pairs, which git ranks with
// `git -c`), so every command line stays as it is, and the git processes
// git starts (a submodule's, Git LFS's) inherit it.
var hooksOff = map[string]string{
	"GIT_CONFIG_COUNT":   "1",
	"GIT_CONFIG_KEY_0":   "core.hooksPath",
	"GIT_CONFIG_VALUE_0": "/dev/null",
}

// noCommitGraph is the setting of every command in Isolated's repository:
// git reads a commit's tree and parents from the commit object there,
// never from a commit-graph. git never checks a commit-graph's checksum,
// loads the clone's (objects/info/commit-graph and commit-graphs/) through
// the repository's alternates, and an agent's pane can write it: a forged
// one gave a merge another tree than the one a push of it sends. Every
// other gitx command keeps the graph, which keeps ancestry checks and
// counts on a long history fast; a forged graph there needs a fixer that
// means harm, which the hold does not guard against.
const noCommitGraph = "core.commitGraph=false"

// realObjects makes git read every object as it is: no replacement of
// refs/replace/ (GIT_NO_REPLACE_OBJECTS) and no parent of info/grafts
// (GIT_GRAFT_FILE at a path that can never exist, under /dev/null: git
// 2.56 still reads the graft file, whatever GIT_NO_REPLACE_OBJECTS says,
// and on a file that exists, even an empty one, it writes its deprecation
// advice to stderr on every walk of commits). Both live in the clone's git
// directory, which an agent's pane can write, while git push sends the
// real objects: what magnum reads of a commit (a diff the operator is
// shown, the workflow files a push may carry, a merge's parents) is what
// a push of it sends.
var realObjects = map[string]string{
	"GIT_NO_REPLACE_OBJECTS": "1",
	"GIT_GRAFT_FILE":         "/dev/null/magnum-no-grafts",
}

// Env returns the environment gitx sets on its git commands: no credential
// prompt, the clone's hooks off (core.hooksPath=/dev/null), the objects as
// they are (no replacement, no graft) and, for a
// command that does not mutate, no optional locks. Code that runs git
// outside gitx should put it in execx.Cmd.Env, with ScrubbedEnv in Unset.
func Env(mutates bool) map[string]string { return gitEnv(mutates) }

// gitEnv never lets git prompt for credentials (the daemon has no tty),
// turns the clone's hooks off (hooksOff), reads the objects as they are
// (realObjects) and keeps read-only commands from taking the index lock,
// which would otherwise race with a human running git in the same
// worktree.
func gitEnv(mutates bool) map[string]string {
	env := maps.Clone(hooksOff)
	maps.Copy(env, realObjects)
	env["GIT_TERMINAL_PROMPT"] = "0"
	if !mutates {
		env["GIT_OPTIONAL_LOCKS"] = "0"
	}
	return env
}

// exitCode returns the process exit code carried by err, if any.
func exitCode(err error) (int, bool) {
	if ee, ok := errors.AsType[*execx.ExitError](err); ok {
		return ee.Code, true
	}
	return 0, false
}

func checkDir(dir string) error {
	if dir == "" {
		return errors.New("empty directory")
	}
	return nil
}

// checkRev rejects anything that git could mistake for an option or that is
// not a single word. It accepts the usual revision syntax (HEAD~1, x^{commit}).
func checkRev(what, s string) error {
	if s == "" {
		return fmt.Errorf("gitx: empty %s", what)
	}
	if strings.HasPrefix(s, "-") {
		return fmt.Errorf("gitx: %s %q looks like an option", what, s)
	}
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("gitx: %s %q contains whitespace or control characters", what, s)
	}
	return nil
}

// checkBranch is checkRev plus the characters a branch name may not contain.
func checkBranch(what, s string) error {
	if err := checkRev(what, s); err != nil {
		return err
	}
	if strings.ContainsAny(s, ":?*[\\^~") || strings.Contains(s, "..") || strings.Contains(s, "@{") {
		return fmt.Errorf("gitx: %s %q is not a valid branch name", what, s)
	}
	return nil
}

// shellSafeRefChars are the characters ShellSafeRef lets through.
var shellSafeRefChars = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

// ShellSafeRef reports whether ref is a branch name magnum lets reach a
// command line an agent runs (the judge prompts' `git diff origin/<base>…`
// when the merge base is unknown): only letters, digits, '.', '_', '/' and
// '-', no "..", no leading '-'. Git allows '$', '|', '&' and parentheses in
// branch names, and anyone who can push may name a base branch.
func ShellSafeRef(ref string) bool {
	return shellSafeRefChars.MatchString(ref) && !strings.Contains(ref, "..") && !strings.HasPrefix(ref, "-")
}

func isOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

// lockFetch serializes fetches per clone and honors ctx while waiting.
func (c *Client) lockFetch(ctx context.Context, clone string) (unlock func(), err error) {
	key := filepath.Clean(clone)
	c.mu.Lock()
	sem, ok := c.fetching[key]
	if !ok {
		sem = make(chan struct{}, 1)
		c.fetching[key] = sem
	}
	c.mu.Unlock()
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("gitx: waiting for fetch lock on %s: %w", clone, ctx.Err())
	}
}

// LockFetch takes clone's fetch lock, the one c's own fetches of it take,
// waiting while one of them runs and honoring ctx, and returns its
// release. A part of the same process that writes into the clone with git
// of its own (the staging backfill's fetch into the review pool's main
// clone) takes it, so it and the slots' fetches never write packs or run
// gc there at once.
func (c *Client) LockFetch(ctx context.Context, clone string) (unlock func(), err error) {
	return c.lockFetch(ctx, clone)
}

// lockRetryDelay is the pause before the one retry of a fetch that lost a ref
// lock to another process. A variable so tests can shorten it.
var lockRetryDelay = 500 * time.Millisecond

// fetch runs `git fetch --no-tags origin <refspec>` in mainClone under the
// per-clone lock. A "cannot lock ref" failure means another process (the CLI
// next to the daemon) is updating the same ref, which the in-process lock
// cannot prevent; it is retried once after lockRetryDelay.
func (c *Client) fetch(ctx context.Context, mainClone, label, refspec string) error {
	unlock, err := c.lockFetch(ctx, mainClone)
	if err != nil {
		return err
	}
	defer unlock()
	args, env, err := c.fetchArgs(ctx, mainClone, refspec)
	if err != nil {
		return fmt.Errorf("gitx: %s: %w", label, err)
	}
	k := call{label: label, mutates: true, timeout: fetchTimeout, env: env}
	_, err = c.git(ctx, mainClone, k, args...)
	var ee *execx.ExitError
	if !errors.As(err, &ee) || !strings.Contains(ee.Stderr, "cannot lock ref") {
		return err
	}
	select {
	case <-time.After(lockRetryDelay):
	case <-ctx.Done():
		return fmt.Errorf("gitx: %s: waiting to retry: %w", label, errors.Join(ctx.Err(), err))
	}
	_, err = c.git(ctx, mainClone, k, args...)
	return err
}

// fetchArgs is the fetch command line for mainClone. A clone whose origin is a
// github.com SSH URL is fetched over HTTPS with gh as the only credential
// helper instead: magnum's fetches must not depend on the user's SSH agent
// being unlocked (a locked agent serves no keys and every fetch failed with
// "Permission denied (publickey)"), while gh's token is always available. The
// refspecs name their destinations, so fetching from the URL updates the same
// refs as fetching from origin. Any other origin is fetched as is. With
// FetchAs, a github.com origin is fetched as the identity it names
// (networkRemote), env its gh config dir.
func (c *Client) fetchArgs(ctx context.Context, mainClone, refspec string) (args []string, env map[string]string, err error) {
	opts, target, env, err := c.networkRemote(ctx, mainClone)
	if err != nil {
		return nil, nil, err
	}
	return append(opts, "fetch", "--no-tags", target, refspec), env, nil
}

// EvalRefPrefix holds the refs magnum eval fetches pinned commits into, apart
// from refs/magnum/pr/* (the daemon's PR heads), which it never touches.
const EvalRefPrefix = "refs/magnum/eval/"

// FetchCommit makes sha (a full commit id) present in mainClone for a magnum
// eval replay, or for a post-merge round whose clone lacks the PR's merge
// commit. A commit already there costs one rev-parse. Otherwise it
// fetches the commit by id into refs/magnum/eval/<sha>, and when the server
// refuses that, PR number's head into refs/magnum/eval/pr-<number> (the
// commit is there unless the PR was force-pushed past it). It never writes
// refs/magnum/pr/*, so the daemon's checkouts are unaffected.
func (c *Client) FetchCommit(ctx context.Context, mainClone, sha string, number int) error {
	if !isOID(sha) {
		return fmt.Errorf("gitx: fetch commit: %q is not a full commit id", sha)
	}
	if _, err := c.RevParse(ctx, mainClone, sha); err == nil {
		return nil
	}
	byID := c.fetch(ctx, mainClone, "fetch commit "+sha[:12], "+"+sha+":"+EvalRefPrefix+sha)
	if byID == nil {
		return nil
	}
	if number <= 0 {
		return byID
	}
	ref := fmt.Sprintf("%spr-%d", EvalRefPrefix, number)
	if err := c.fetch(ctx, mainClone, fmt.Sprintf("fetch PR %d for %s", number, sha[:12]), fmt.Sprintf("+refs/pull/%d/head:%s", number, ref)); err != nil {
		return errors.Join(byID, err)
	}
	if _, err := c.RevParse(ctx, mainClone, sha); err != nil {
		return fmt.Errorf("gitx: commit %s is neither fetchable by id nor in PR %d's history (force-pushed away?): %w", sha[:12], number, err)
	}
	return nil
}

// FetchPR fetches the PR head (refs/pull/N/head) into refs/magnum/pr/N of
// mainClone, forcing the update so a force-pushed PR moves the ref, and returns
// the commit sha it now points to. Under --dry-run the fetch is only planned,
// so the final lookup returns whatever refs/magnum/pr/N already holds (the sha
// of an earlier real fetch, possibly stale) or fails with ErrNoSuchRef.
func (c *Client) FetchPR(ctx context.Context, mainClone string, number int) (string, error) {
	return c.fetchPR(ctx, mainClone, number, PRRef(number))
}

// prRefs holds the review's PR heads (PRRef), which FetchPRInto never
// fetches into.
const prRefs = "refs/magnum/pr/"

// FetchPRInto is FetchPR into ref, a ref of the caller's own under
// refs/magnum/ but outside refs/magnum/pr/, which is the review's: the
// factory's fix checkouts fetch a PR's head into a ref of their own, so the
// review's ref of the same PR in a shared main clone neither moves under a
// review's checkout nor goes with a fix checkout's release.
func (c *Client) FetchPRInto(ctx context.Context, mainClone string, number int, ref string) (string, error) {
	if err := checkBranch("ref", ref); err != nil {
		return "", err
	}
	if !strings.HasPrefix(ref, magnumRefs) || strings.HasPrefix(ref, prRefs) || strings.HasSuffix(ref, "/") {
		return "", fmt.Errorf("gitx: fetch PR %d into %q: only a ref under %s outside %s", number, ref, magnumRefs, prRefs)
	}
	return c.fetchPR(ctx, mainClone, number, ref)
}

// fetchPR fetches PR number's head into ref of mainClone (FetchPR,
// FetchPRInto).
func (c *Client) fetchPR(ctx context.Context, mainClone string, number int, ref string) (string, error) {
	if number <= 0 {
		return "", fmt.Errorf("gitx: invalid PR number %d", number)
	}
	if err := checkDir(mainClone); err != nil {
		return "", fmt.Errorf("gitx: fetch PR %d: %w", number, err)
	}
	label := fmt.Sprintf("fetch PR %d", number)
	if err := c.fetch(ctx, mainClone, label, fmt.Sprintf("+refs/pull/%d/head:%s", number, ref)); err != nil {
		return "", err
	}
	sha, err := c.RevParse(ctx, mainClone, ref)
	if err != nil {
		return "", fmt.Errorf("gitx: fetch PR %d: %w", number, err)
	}
	return sha, nil
}

// FetchBranch updates refs/remotes/origin/<base> in mainClone from the remote.
func (c *Client) FetchBranch(ctx context.Context, mainClone, base string) error {
	if err := checkBranch("base branch", base); err != nil {
		return err
	}
	if err := checkDir(mainClone); err != nil {
		return fmt.Errorf("gitx: fetch %s: %w", base, err)
	}
	return c.fetch(ctx, mainClone, "fetch "+base, fmt.Sprintf("+refs/heads/%s:refs/remotes/%s/%s", base, remote, base))
}

// RevParse resolves ref to a full commit sha (tags are peeled). A ref that does
// not exist yields an error wrapping ErrNoSuchRef.
func (c *Client) RevParse(ctx context.Context, dir, ref string) (string, error) {
	if err := checkRev("ref", ref); err != nil {
		return "", err
	}
	res, err := c.git(ctx, dir, call{label: "rev-parse " + ref, probe: true}, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return "", fmt.Errorf("gitx: rev-parse %s: %w", ref, ErrNoSuchRef)
		}
		return "", err
	}
	sha := res.Out()
	if !isOID(sha) {
		return "", fmt.Errorf("gitx: rev-parse %s: unexpected output %q", ref, sha)
	}
	return sha, nil
}

// SwitchDetach detaches dir's HEAD at ref, discarding tracked changes
// (untracked files stay). Callers verify the result with RevParse.
func (c *Client) SwitchDetach(ctx context.Context, dir, ref string) error {
	if err := checkRev("ref", ref); err != nil {
		return err
	}
	_, err := c.git(ctx, dir, call{label: "switch --detach " + ref, mutates: true, timeout: worktreeTimeout},
		"switch", "--quiet", "--discard-changes", "--detach", ref)
	return err
}

// SwitchDetachKeepUntracked detaches dir's HEAD at ref as SwitchDetach does,
// discarding tracked changes, but never writes over a file git does not
// track: an untracked one in its way, or in a directory it would remove,
// makes git refuse even with --discard-changes, and --no-overwrite-ignore
// makes it refuse an ignored one too (git's default, which SwitchDetach
// keeps for the slots, writes over it). Nothing moves then. The factory's
// base runs detach a copy, whose files are yours, with it.
func (c *Client) SwitchDetachKeepUntracked(ctx context.Context, dir, ref string) error {
	if err := checkRev("ref", ref); err != nil {
		return err
	}
	_, err := c.git(ctx, dir, call{label: "switch --detach " + ref, mutates: true, timeout: worktreeTimeout},
		"switch", "--quiet", "--discard-changes", "--no-overwrite-ignore", "--detach", ref)
	return err
}

// ResetPlaceholder points the slot's placeholder branch at origin/<base>
// without upstream tracking, discarding tracked changes. It is idempotent.
// `switch -C --no-track` only stops git from creating tracking; a branch that
// already tracks something keeps it, so an existing upstream is unset
// afterwards (placeholders must not follow, or push to, a remote branch).
func (c *Client) ResetPlaceholder(ctx context.Context, dir, branch, base string) error {
	if err := checkBranch("placeholder branch", branch); err != nil {
		return err
	}
	if err := checkBranch("base branch", base); err != nil {
		return err
	}
	_, err := c.git(ctx, dir, call{label: fmt.Sprintf("reset %s to %s/%s", branch, remote, base), mutates: true, timeout: worktreeTimeout},
		"switch", "--quiet", "--discard-changes", "--no-track", "-C", branch, remote+"/"+base)
	if err != nil {
		return err
	}
	// `git branch --unset-upstream` fails on a branch without upstream, so ask
	// first; exit code 1 of `config --get` means the key is not set, and an
	// empty value names no upstream either.
	res, err := c.git(ctx, dir, call{label: "config branch." + branch + ".merge", noExit: 1}, "config", "--get", "branch."+branch+".merge")
	if err != nil {
		if code, isExit := exitCode(err); isExit && code == 1 {
			return nil
		}
		return err
	}
	if res.Out() == "" {
		return nil
	}
	_, err = c.git(ctx, dir, call{label: "branch --unset-upstream " + branch, mutates: true}, "branch", "--unset-upstream", branch)
	return err
}

// BranchDelete deletes a local branch (force = -D, otherwise -d). A branch that
// does not exist counts as deleted; git's refusal to delete an existing branch
// (checked out, unmerged) is returned.
func (c *Client) BranchDelete(ctx context.Context, mainClone, branch string, force bool) error {
	if err := checkBranch("branch", branch); err != nil {
		return err
	}
	flag := "-d"
	if force {
		flag = "-D"
	}
	_, err := c.git(ctx, mainClone, call{label: "branch " + flag + " " + branch, mutates: true}, "branch", flag, branch)
	if err == nil {
		return nil
	}
	if _, lookup := c.RevParse(ctx, mainClone, "refs/heads/"+branch); errors.Is(lookup, ErrNoSuchRef) {
		return nil
	}
	return err
}

// magnumRefs is the only namespace UpdateRefDelete may touch.
const magnumRefs = "refs/magnum/"

// KeepCommit points ref, under refs/magnum/ but never the review's
// refs/magnum/pr/, at commit sha in the repository of dir (a worktree's
// refs are its main clone's), so git keeps the commit and Unpushed counts
// it as kept. Pointing it at the same sha again changes nothing.
func (c *Client) KeepCommit(ctx context.Context, dir, ref, sha string) error {
	if err := checkBranch("ref", ref); err != nil {
		return err
	}
	if err := checkRev("commit", sha); err != nil {
		return err
	}
	if !strings.HasPrefix(ref, magnumRefs) || strings.HasPrefix(strings.ToLower(ref), prRefs) || strings.HasSuffix(ref, "/") {
		return fmt.Errorf("gitx: keep %s as %q: only a ref under %s outside %s", sha, ref, magnumRefs, prRefs)
	}
	_, err := c.git(ctx, dir, call{label: "update-ref " + ref, mutates: true}, "update-ref", ref, sha)
	return err
}

// UpdateRefDelete deletes a ref under refs/magnum/ (for example PRRef(n)). It
// is idempotent: a missing ref is not an error. Other namespaces are refused so
// a bug can never delete a real branch or tag. A symbolic ref is never
// followed: one pointing outside refs/magnum/ is refused, and the delete runs
// with --no-deref so git removes the ref itself, not its target.
func (c *Client) UpdateRefDelete(ctx context.Context, mainClone, ref string) error {
	if err := checkBranch("ref", ref); err != nil {
		return err
	}
	if !strings.HasPrefix(ref, magnumRefs) || strings.HasSuffix(ref, "/") {
		return fmt.Errorf("gitx: refusing to delete %q: only refs/magnum/* may be deleted", ref)
	}
	// symbolic-ref -q exits 1 for a missing or non-symbolic ref and prints
	// the target of a symbolic one.
	res, err := c.git(ctx, mainClone, call{label: "symbolic-ref " + ref, noExit: 1}, "symbolic-ref", "-q", ref)
	if err == nil {
		if target := res.Out(); target != "" && !strings.HasPrefix(target, magnumRefs) {
			return fmt.Errorf("gitx: refusing to delete %q: it is a symbolic ref to %q outside refs/magnum/", ref, target)
		}
	} else if code, isExit := exitCode(err); !isExit || code != 1 {
		return err
	}
	_, err = c.git(ctx, mainClone, call{label: "update-ref -d " + ref, mutates: true}, "update-ref", "-d", "--no-deref", ref)
	return err
}

// MergeBase returns the best common ancestor of a and b, or ErrNoMergeBase.
// It is a question: a non-zero exit (1: no common ancestor; 128: a revision
// the checkout has not fetched yet, as a restart check asks about a head
// the poller saw before the checkout did) is an answer the caller reads from
// the error, so the command runs as a probe and a failure logs at Debug.
func (c *Client) MergeBase(ctx context.Context, dir, a, b string) (string, error) {
	if err := checkRev("revision", a); err != nil {
		return "", err
	}
	if err := checkRev("revision", b); err != nil {
		return "", err
	}
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("merge-base %s %s", a, b), probe: true}, "merge-base", a, b)
	if err != nil {
		if code, ok := exitCode(err); ok && code == 1 {
			return "", fmt.Errorf("gitx: merge-base %s %s: %w", a, b, ErrNoMergeBase)
		}
		return "", err
	}
	sha := res.Out()
	if !isOID(sha) {
		return "", fmt.Errorf("gitx: merge-base %s %s: unexpected output %q", a, b, sha)
	}
	return sha, nil
}

// IsAncestor reports whether ancestor is in rev's history (`git merge-base
// --is-ancestor`; a commit is its own ancestor). Its exit 1 is the answer
// no, logged at Debug; any other failure, a revision dir lacks among them
// (exit 128), is an error, never a no.
func (c *Client) IsAncestor(ctx context.Context, dir, ancestor, rev string) (bool, error) {
	if err := checkRev("revision", ancestor); err != nil {
		return false, err
	}
	if err := checkRev("revision", rev); err != nil {
		return false, err
	}
	_, err := c.git(ctx, dir, call{label: fmt.Sprintf("merge-base --is-ancestor %s %s", ancestor, rev), noExit: 1},
		"merge-base", "--is-ancestor", ancestor, rev)
	if code, isExit := exitCode(err); isExit && code == 1 {
		return false, nil
	}
	return err == nil, err
}

// FileDiff returns the unified diff of one file from base to head (git diff
// base head -- path; path is relative to the repository's top and taken
// literally) as GitHub shows a pull request's patch: three lines of
// context, hunks never merged across a gap, and none of the user's settings
// that change the hunks (an external diff, textconv, a context size). ""
// when the file did not change; a binary file has a header and no hunks.
func (c *Client) FileDiff(ctx context.Context, dir, base, head, path string) (string, error) {
	for _, rev := range []string{base, head} {
		if err := checkRev("revision", rev); err != nil {
			return "", err
		}
	}
	if path == "" {
		return "", errors.New("gitx: diff needs a path")
	}
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("diff %s %s", base, head)},
		"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--unified=3", "--inter-hunk-context=0",
		base, head, "--", ":(top,literal)"+path)
	if err != nil {
		return "", err
	}
	return string(res.Stdout), nil
}

// ChangedPaths lists the files head changed relative to its merge base with
// base (git diff base...head), optionally limited to pathspecs such as "db/".
// Renames are reported as a deletion plus an addition so a move out of a
// watched directory still shows up. The result is nil when nothing matches.
func (c *Client) ChangedPaths(ctx context.Context, dir, base, head string, pathspecs ...string) ([]string, error) {
	return c.diffNames(ctx, dir, base, head, nil, pathspecs)
}

// CommitPaths lists the paths that the commits of head not reachable from
// base change, each against its first parent, sorted and once each: a
// merge commit's are what it brings from its other parents, which
// ChangedPaths misses when base has them too (a merge of base itself).
// GitHub checks each pushed commit so when it refuses an App's push of
// workflow files. One `git log --diff-merges=first-parent base..head`, with
// every commit walked (--full-history --sparse): a pathspec otherwise
// prunes a merge that keeps the paths of a later parent.
func (c *Client) CommitPaths(ctx context.Context, dir, base, head string, pathspecs ...string) ([]string, error) {
	if err := checkRange(base, head); err != nil {
		return nil, err
	}
	args := append([]string{"log", "--no-show-signature", "--no-color", "--format=", "--name-only", "-z", "--no-renames",
		"--full-history", "--sparse", "--diff-merges=first-parent", base + ".." + head, "--"}, pathspecs...)
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("log --name-only %s..%s", base, head)}, args...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for p := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if p = strings.TrimLeft(p, "\n"); p != "" {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}

// ModifiedPaths is ChangedPaths without the files head adds: the paths that
// exist at the merge base and that head modifies, deletes or changes the
// type of (a rename counts as the deletion of its old path), whose history
// the base holds.
func (c *Client) ModifiedPaths(ctx context.Context, dir, base, head string) ([]string, error) {
	return c.diffNames(ctx, dir, base, head, []string{"--diff-filter=a"}, nil)
}

// ChangedUnder is ChangedPaths limited to the files paths name, each
// relative to the repository's top in any ASCII case (pathspecs: a directory or
// a file taken literally, or "**/<name>" in any directory): what head
// changes there since its merge base with base, whatever base did since.
// One git diff; nil when head leaves them all alone.
func (c *Client) ChangedUnder(ctx context.Context, dir, base, head string, paths ...string) ([]string, error) {
	specs, err := pathspecs(paths)
	if err != nil {
		return nil, err
	}
	return c.diffNames(ctx, dir, base, head, nil, specs)
}

// ChangedNames lists every file head changes since its merge base with
// base (git diff --name-only base...head, with no pathspec), a rename as a
// deletion plus an addition, for a caller that matches the paths itself:
// git's icase pathspec folds ASCII only, so a literal .agents/skills misses
// a commit's .agents/ſkills/x/SKILL.md, which a case-insensitive filesystem
// (macOS's) writes into .agents/skills/x/. A listing past execx.MaxOutput
// fails (ErrTreeTooLarge): a path it would leave out may be one that
// matters. nil when nothing changed.
func (c *Client) ChangedNames(ctx context.Context, dir, base, head string) ([]string, error) {
	if err := checkRange(base, head); err != nil {
		return nil, err
	}
	label := fmt.Sprintf("diff --name-only %s...%s", base, head)
	res, err := c.git(ctx, dir, call{label: label}, "diff", "--name-only", "-z", "--no-renames", base+"..."+head, "--")
	if err != nil {
		return nil, rangeErr(err, base, head)
	}
	if res.Truncated {
		return nil, fmt.Errorf("gitx: %s: %w", label, ErrTreeTooLarge)
	}
	var paths []string
	for p := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// WorkTreeNames lists every tracked file whose state in dir's work tree
// (or index) differs from base (git diff --name-only base, with no
// pathspec), a rename as a deletion plus an addition, for a caller that
// matches the paths itself (ChangedNames says why); untracked files are
// not listed. A listing past execx.MaxOutput fails (ErrTreeTooLarge). nil
// when they all match base.
func (c *Client) WorkTreeNames(ctx context.Context, dir, base string) ([]string, error) {
	if err := checkRev("revision", base); err != nil {
		return nil, err
	}
	if strings.Contains(base, "..") {
		return nil, fmt.Errorf("gitx: revision %q must not be a range", base)
	}
	label := "diff --name-only " + base
	res, err := c.git(ctx, dir, call{label: label}, "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", base, "--")
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, fmt.Errorf("gitx: %s: %w", label, ErrTreeTooLarge)
	}
	var paths []string
	for p := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// ChangedBetween lists the files whose content differs between the commits
// from and to (git diff --name-only from to: the two trees, whatever the
// history between them), a rename as a deletion plus an addition. Unlike
// ChangedPaths it names a file an earlier head changed and a rewritten
// branch left as the base has it. nil when the trees are the same.
func (c *Client) ChangedBetween(ctx context.Context, dir, from, to string) ([]string, error) {
	if err := checkRange(from, to); err != nil {
		return nil, err
	}
	return c.namesBetween(ctx, dir, from, to, nil)
}

// DifferingPaths is ChangedBetween limited to paths (each relative to the
// repository's top, a directory or a file, taken literally): which of them
// differ between the commits a and b, in content, mode or presence, sorted;
// nil when both have them alike. It compares the two trees alone, so a
// merge that carries the base's files as the base has them shows none of
// them against the base's tip. At least one path, none empty.
func (c *Client) DifferingPaths(ctx context.Context, dir, a, b string, paths ...string) ([]string, error) {
	if err := checkRange(a, b); err != nil {
		return nil, err
	}
	specs, err := literal(paths)
	if err != nil {
		return nil, fmt.Errorf("gitx: diff: %w", err)
	}
	return c.namesBetween(ctx, dir, a, b, specs)
}

// namesBetween is `git diff --name-only from to -- specs`: the paths whose
// content differs between the two trees, a rename as a deletion plus an
// addition.
func (c *Client) namesBetween(ctx context.Context, dir, from, to string, specs []string) ([]string, error) {
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("diff --name-only %s %s", from, to)},
		append([]string{"diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", from, to, "--"}, specs...)...)
	if err != nil {
		return nil, err
	}
	var paths []string
	for p := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// AnyDir is the prefix of a path that names a file in any directory of
// the repository, its top included ("**/CLAUDE.md"; pathspecs), or, with
// AnyDirTree after the name, every file under a directory of that name
// in any directory ("**/.claude/**").
const AnyDir = "**/"

// AnyDirTree follows a name after AnyDir for the files under a directory
// of that name in any directory (pathspecs).
const AnyDirTree = "/**"

// pathspecs are paths as pathspecs from the repository's top, matched in
// any (ASCII) case: on a case-insensitive filesystem, macOS's default, a
// tool opening .claude/settings.json reads a .Claude/settings.json a
// commit added, so a comparison of what a tool loads must count it (on a
// case-sensitive one it over-counts, which only errs on the safe side).
// A path is taken literally (a directory or a file), but one of AnyDir
// followed by a name (no "/"; git's glob wildcards apply) matches every
// file of that name in any directory, the top included (git's glob
// magic: Claude Code loads the CLAUDE.md of each directory it reads files
// in), and one with AnyDirTree after the name every file under a
// directory of that name in any directory (Claude Code loads the skills of
// a .claude/skills/ below the root). At least one path, none empty.
func pathspecs(paths []string) ([]string, error) {
	if len(paths) == 0 || slices.Contains(paths, "") {
		return nil, errors.New("gitx: the comparison needs a path")
	}
	specs := make([]string, len(paths))
	for i, p := range paths {
		name, nested := strings.CutPrefix(p, AnyDir)
		base := strings.TrimSuffix(name, AnyDirTree)
		switch {
		case !nested:
			specs[i] = ":(top,literal,icase)" + p
		case base == "" || strings.Contains(base, "/"):
			return nil, fmt.Errorf("gitx: %q must name a file or a directory (%s) after %s", p, AnyDirTree, AnyDir)
		default:
			specs[i] = ":(top,icase,glob)" + p
		}
	}
	return specs, nil
}

// WorkTreeChanges lists the files paths name (each relative to the
// repository's top in any ASCII case, pathspecs: a directory or a file taken
// literally, or "**/<name>" in any directory) whose state on disk differs
// from base, as a tool reading them sees them: committed and uncommitted
// changes and deletions (git diff base -- paths), and the untracked files
// (git ls-files --others): ignored ones included at or under a literal
// path, not under an AnyDir one (--exclude-standard: a dependency a setup
// installed, node_modules/x/AGENTS.md, is no change of the head's, and
// the walk skips the ignored directories). skip leaves out the untracked
// files it reports (nil skips none), e.g. logs the tool never reads; a
// tracked change counts whatever skip says of its path. Sorted, without
// duplicates; nil when they all match base.
func (c *Client) WorkTreeChanges(ctx context.Context, dir, base string, skip func(untracked string) bool, paths ...string) ([]string, error) {
	if err := checkRev("revision", base); err != nil {
		return nil, err
	}
	if strings.Contains(base, "..") {
		return nil, fmt.Errorf("gitx: revision %q must not be a range", base)
	}
	specs, err := pathspecs(paths)
	if err != nil {
		return nil, err
	}
	diff, err := c.git(ctx, dir, call{label: "diff --name-only " + base},
		append([]string{"diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", base, "--"}, specs...)...)
	if err != nil {
		return nil, err
	}
	var literal, anyDir []string
	for i, p := range paths {
		if strings.HasPrefix(p, AnyDir) {
			anyDir = append(anyDir, specs[i])
		} else {
			literal = append(literal, specs[i])
		}
	}
	var others []string
	for _, q := range []struct {
		opts  []string
		specs []string
	}{{[]string{"--others"}, literal}, {[]string{"--others", "--exclude-standard"}, anyDir}} {
		if len(q.specs) == 0 {
			continue
		}
		res, err := c.git(ctx, dir, call{label: "ls-files " + strings.Join(q.opts, " ")},
			slices.Concat([]string{"ls-files", "-z"}, q.opts, []string{"--"}, q.specs)...)
		if err != nil {
			return nil, err
		}
		others = append(others, strings.Split(string(res.Stdout), "\x00")...)
	}
	var changed []string
	for p := range strings.SplitSeq(string(diff.Stdout), "\x00") {
		if p != "" {
			changed = append(changed, p)
		}
	}
	for _, p := range others {
		if p != "" && (skip == nil || !skip(p)) {
			changed = append(changed, p)
		}
	}
	slices.Sort(changed)
	return slices.Compact(changed), nil
}

// diffNames lists the paths of `git diff --name-only base...head`, opts
// after the fixed options and pathspecs after "--".
func (c *Client) diffNames(ctx context.Context, dir, base, head string, opts, pathspecs []string) ([]string, error) {
	if err := checkRange(base, head); err != nil {
		return nil, err
	}
	args := append([]string{"diff", "--name-only", "-z", "--no-renames"}, opts...)
	args = append(append(args, base+"..."+head, "--"), pathspecs...)
	res, err := c.git(ctx, dir, call{label: fmt.Sprintf("diff --name-only %s...%s", base, head)}, args...)
	if err != nil {
		return nil, rangeErr(err, base, head)
	}
	var paths []string
	for p := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// CommitTime is the committer time of revision rev in the repository at dir
// (git show -s --format=%ct, to the second).
func (c *Client) CommitTime(ctx context.Context, dir, rev string) (time.Time, error) {
	if err := checkRev("revision", rev); err != nil {
		return time.Time{}, err
	}
	res, err := c.git(ctx, dir, call{label: "show " + rev}, "show", "-s", "--no-show-signature", "--format=%ct", rev, "--")
	if err != nil {
		return time.Time{}, err
	}
	secs, err := strconv.ParseInt(strings.TrimSpace(string(res.Stdout)), 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("gitx: the commit time of %s: %w", rev, err)
	}
	return time.Unix(secs, 0), nil
}

// Commit is one commit of a file's log (FileLog).
type Commit struct {
	SHA     string // git's unique abbreviation of the commit id
	Date    string // the committer date, YYYY-MM-DD
	Subject string // the message's subject line ("" when the message is empty)
}

// FileLog returns the last n commits reachable from rev that changed path,
// newest first (git log -n <n> <rev> -- path, with git's default history
// simplification: a merge shows only when it changed the file against
// every parent; path is relative to the repository's top and taken
// literally). A path rev never had has no commits.
func (c *Client) FileLog(ctx context.Context, dir, rev, path string, n int) ([]Commit, error) {
	if err := checkRev("revision", rev); err != nil {
		return nil, err
	}
	if strings.Contains(rev, "..") {
		return nil, fmt.Errorf("gitx: revision %q must not be a range", rev)
	}
	if path == "" || n <= 0 {
		return nil, fmt.Errorf("gitx: log needs a path and a positive count (path %q, n %d)", path, n)
	}
	res, err := c.git(ctx, dir, call{label: "log " + rev},
		"log", "-n", strconv.Itoa(n), "-z", "--no-color", "--no-show-signature", "--format=%h%x00%cs%x00%s",
		rev, "--", ":(top,literal)"+path)
	if err != nil {
		return nil, err
	}
	out := string(res.Stdout)
	if out == "" {
		return nil, nil
	}
	// Each commit is "<sha> NUL <date> NUL <subject>", NUL-terminated (-z).
	f := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(f)%3 != 0 {
		return nil, fmt.Errorf("gitx: log %s: unexpected output of %d fields", rev, len(f))
	}
	commits := make([]Commit, 0, len(f)/3)
	for i := 0; i < len(f); i += 3 {
		commits = append(commits, Commit{SHA: f[i], Date: f[i+1], Subject: f[i+2]})
	}
	return commits, nil
}

// LogAfter returns the last n commits of to that from lacks, newest first
// (git log -n <n> ^from to), as FileLog does for a path: the commits a
// branch made since from.
func (c *Client) LogAfter(ctx context.Context, dir, from, to string, n int) ([]Commit, error) {
	if err := errors.Join(checkRev("from", from), checkRev("to", to)); err != nil {
		return nil, err
	}
	if n <= 0 {
		return nil, fmt.Errorf("gitx: log needs a positive count (n %d)", n)
	}
	res, err := c.git(ctx, dir, call{label: "log " + from + ".." + to},
		"log", "-n", strconv.Itoa(n), "-z", "--no-color", "--no-show-signature", "--format=%h%x00%cs%x00%s", "^"+from, to, "--")
	if err != nil {
		return nil, err
	}
	out := string(res.Stdout)
	if out == "" {
		return nil, nil
	}
	f := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(f)%3 != 0 {
		return nil, fmt.Errorf("gitx: log %s..%s: unexpected output of %d fields", from, to, len(f))
	}
	commits := make([]Commit, 0, len(f)/3)
	for i := 0; i < len(f); i += 3 {
		commits = append(commits, Commit{SHA: f[i], Date: f[i+1], Subject: f[i+2]})
	}
	return commits, nil
}

// BlameLine is the commit that last wrote line (from 1) of path at rev, and
// when it was authored (`git blame --porcelain -L <line>,<line> rev --
// path`; path is relative to dir, the top of a work tree: blame takes no
// pathspec magic). A line the file does not have at rev is an error.
func (c *Client) BlameLine(ctx context.Context, dir, rev, path string, line int) (sha string, at time.Time, err error) {
	if err := checkRev("revision", rev); err != nil {
		return "", time.Time{}, err
	}
	if path == "" || line < 1 {
		return "", time.Time{}, fmt.Errorf("gitx: blame needs a path and a line from 1 (path %q, line %d)", path, line)
	}
	n := strconv.Itoa(line)
	res, err := c.git(ctx, dir, call{label: "blame " + rev + " " + path + ":" + n},
		"blame", "--porcelain", "-L", n+","+n, rev, "--", path)
	if err != nil {
		return "", time.Time{}, err
	}
	lines := strings.Split(res.Out(), "\n")
	if sha, _, _ = strings.Cut(lines[0], " "); !isOID(sha) {
		return "", time.Time{}, fmt.Errorf("gitx: blame %s:%d: unexpected output %.60q", path, line, res.Out())
	}
	for _, l := range lines[1:] {
		if v, ok := strings.CutPrefix(l, "author-time "); ok {
			secs, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return "", time.Time{}, fmt.Errorf("gitx: blame %s:%d: author-time %q", path, line, v)
			}
			return sha, time.Unix(secs, 0).UTC(), nil
		}
	}
	return "", time.Time{}, fmt.Errorf("gitx: blame %s:%d: no author-time", path, line)
}

// Empty tree ids of the two object formats: TreeFiles diffs a commit against
// the empty tree to list its files.
const (
	emptyTreeSHA1   = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	emptyTreeSHA256 = "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
)

// TreeFiles lists the files of rev (a commit) that pathspecs match, with the
// pathspec rules ChangedPaths has ("db/", a glob, pathspec magic), each as
// "<mode> <blob id> <path>", in git's order; nil when none matches. It is
// `git diff-tree` of the empty tree against rev, unabbreviated, so the list
// changes exactly when a matching file's content, mode or name does. A rev
// that does not resolve is ErrNoSuchRef.
func (c *Client) TreeFiles(ctx context.Context, dir, rev string, pathspecs ...string) ([]string, error) {
	sha, err := c.RevParse(ctx, dir, rev)
	if err != nil {
		return nil, err
	}
	empty := emptyTreeSHA1
	if len(sha) == 64 {
		empty = emptyTreeSHA256
	}
	args := append([]string{"diff-tree", "-r", "-z", "--no-renames", "--no-abbrev", empty, sha, "--"}, pathspecs...)
	res, err := c.git(ctx, dir, call{label: "diff-tree " + sha[:7]}, args...)
	if err != nil {
		return nil, err
	}
	// -z raw records: ":<mode> <mode> <oid> <oid> <status>" NUL "<path>" NUL.
	parts := strings.Split(strings.TrimSuffix(string(res.Stdout), "\x00"), "\x00")
	var out []string
	for i := 0; i+1 < len(parts); i += 2 {
		f := strings.Fields(parts[i])
		if len(f) != 5 {
			return nil, fmt.Errorf("gitx: diff-tree %s: unexpected record %q", rev, parts[i])
		}
		out = append(out, f[1]+" "+f[3]+" "+parts[i+1])
	}
	return out, nil
}

var pullURLNumber = regexp.MustCompile(`/pull/(\d+)`)

// BranchPR returns the PR number recorded in `git config branch.<b>.pr` (the
// convention of Bohdan's `pull` helper; a PR URL is accepted too). ok is false
// when the key is not set.
func (c *Client) BranchPR(ctx context.Context, dir, branch string) (number int, ok bool, err error) {
	if err := checkBranch("branch", branch); err != nil {
		return 0, false, err
	}
	res, err := c.git(ctx, dir, call{label: "config branch." + branch + ".pr", noExit: 1}, "config", "--get", "branch."+branch+".pr")
	if err != nil {
		if code, isExit := exitCode(err); isExit && code == 1 {
			return 0, false, nil
		}
		return 0, false, err
	}
	val := res.Out()
	if n, convErr := strconv.Atoi(val); convErr == nil && n > 0 {
		return n, true, nil
	}
	if m := pullURLNumber.FindStringSubmatch(val); m != nil {
		if n, convErr := strconv.Atoi(m[1]); convErr == nil && n > 0 {
			return n, true, nil
		}
	}
	return 0, false, fmt.Errorf("gitx: branch.%s.pr has unparsable value %q", branch, val)
}

// Unpushed counts commits reachable from HEAD that exist on no remote-tracking
// ref and no refs/magnum/* ref, i.e. work a human committed in a slot that a
// reset would orphan. A HEAD sitting on a fetched PR ref counts as zero.
func (c *Client) Unpushed(ctx context.Context, dir string) (int, error) {
	return c.UnpushedRef(ctx, dir, "HEAD")
}

// UnpushedRef is Unpushed for an arbitrary ref (a placeholder branch, a
// detached sha): the commits reachable from ref that exist on no
// remote-tracking ref and no refs/magnum/* ref. Read-only.
func (c *Client) UnpushedRef(ctx context.Context, dir, ref string) (int, error) {
	return c.unpushed(ctx, dir, ref)
}

// UnpushedPast is UnpushedRef with the commits reachable from each of
// known (commit SHAs) counted as pushed too: a head a checkout was switched
// to that a force-push of its PR moved off every ref. Read-only.
func (c *Client) UnpushedPast(ctx context.Context, dir, ref string, known ...string) (int, error) {
	return c.unpushed(ctx, dir, ref, known...)
}

// UnpushedBut counts the commits reachable from ref that are on no
// remote-tracking ref, on no refs/magnum/* ref outside prefix (a path under
// refs/magnum/ of one more part at least, ending in /) and in none of known
// (full commit ids; one the repository lacks is passed over): what the refs
// under prefix alone hold of ref, which UnpushedRef counts as pushed. 0
// says that a remote, another magnum ref or a known commit holds ref. A ref
// the repository lacks is an error. Read-only, and it fetches nothing.
func (c *Client) UnpushedBut(ctx context.Context, dir, ref, prefix string, known ...string) (int, error) {
	if err := checkRev("ref", ref); err != nil {
		return 0, err
	}
	dirPart, ok := strings.CutSuffix(prefix, "/")
	if !ok || !strings.HasPrefix(prefix, magnumRefs) || len(prefix) <= len(magnumRefs) {
		return 0, fmt.Errorf("gitx: unpushed but %q: the prefix must be a path under %s ending in /", prefix, magnumRefs)
	}
	if err := checkBranch("prefix", dirPart); err != nil {
		return 0, err
	}
	for _, k := range known {
		if !isOID(k) { // a name would resolve to whatever ref it names, and --ignore-missing would hide a typo
			return 0, fmt.Errorf("gitx: unpushed but %s: the known commit %q is not a full commit id", prefix, k)
		}
	}
	// --ignore-missing comes after ref, which must be there, and before
	// known; --exclude applies to the --glob after it.
	args := append([]string{"rev-list", "--count", ref, "--ignore-missing", "--not", "--remotes", "--exclude=" + prefix + "*",
		"--glob=" + magnumRefs + "*"}, known...)
	res, err := c.git(ctx, dir, call{label: "rev-list unpushed but " + prefix + " " + ref}, args...)
	if err != nil {
		return 0, err
	}
	n, convErr := strconv.Atoi(res.Out())
	if convErr != nil || n < 0 {
		return 0, fmt.Errorf("gitx: rev-list --count: unexpected output %q", res.Out())
	}
	return n, nil
}

// unpushed counts the commits reachable from ref on no remote-tracking ref,
// no refs/magnum/* ref and none of known.
func (c *Client) unpushed(ctx context.Context, dir, ref string, known ...string) (int, error) {
	if err := checkRev("ref", ref); err != nil {
		return 0, err
	}
	for _, k := range known {
		if err := checkRev("known commit", k); err != nil {
			return 0, err
		}
	}
	args := append([]string{"rev-list", "--count", ref, "--not", "--remotes", "--glob=refs/magnum/*"}, known...)
	res, err := c.git(ctx, dir, call{label: "rev-list unpushed " + ref}, args...)
	if err != nil {
		return 0, err
	}
	n, convErr := strconv.Atoi(res.Out())
	if convErr != nil || n < 0 {
		return 0, fmt.Errorf("gitx: rev-list --count: unexpected output %q", res.Out())
	}
	return n, nil
}

// EnvConfig is the value environ's GIT_CONFIG_COUNT pairs give key, as git
// reads them (the first GIT_CONFIG_COUNT pairs of GIT_CONFIG_KEY_<n> and
// GIT_CONFIG_VALUE_<n>, the last pair of the key winning, the key compared
// without case, as git compares a key without a subsection); ok is false
// when no pair sets it. gitx replaces the pairs with its own (hooksOff), so
// a command that must keep one of the caller's, as `magnum fix-sync` keeps
// a fixer App pane's commit.gpgsign, reads it here and passes it with -c.
func EnvConfig(environ []string, key string) (string, bool) {
	vars := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "GIT_CONFIG_") {
			vars[k] = v
		}
	}
	n, err := strconv.Atoi(vars["GIT_CONFIG_COUNT"])
	if err != nil || n <= 0 {
		return "", false
	}
	value, found := "", false
	for i := range n {
		if k, ok := vars["GIT_CONFIG_KEY_"+strconv.Itoa(i)]; ok && strings.EqualFold(k, key) {
			value, found = vars["GIT_CONFIG_VALUE_"+strconv.Itoa(i)], true
		}
	}
	return value, found
}
