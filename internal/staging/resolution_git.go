package staging

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // G505: git's object ids, never a secret's hash
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

// The git of the resolution records and their cleanup beyond the deploy's:
// a file at a commit, the raw change of a tree, in the mirror (a read that
// may fetch the trees and the blob lazily: never the hand-off's); and the
// backfill's, in a full clone of the repository (backfill.go).

// backfillTimeout bounds the backfill's fetch into the full clone and each
// of its reads there (a remerge-diff re-merges).
const backfillTimeout = 10 * time.Minute

// blob is a file at a commit: its mode, id and content; Absent when the
// commit has no such path.
type blob struct {
	Mode, OID string
	Data      []byte
	Absent    bool
}

// rawChange is a path tree b changes against tree a: its modes, blob ids
// and git's status letter.
type rawChange struct {
	OldMode, NewMode, Old, New string
	Status                     byte
	Path                       string
}

// cleanGit is the git of the records and the cleanup (execGit).
type cleanGit interface {
	deployGit
	// blobAt is path at rev (a full sha) in the mirror, its trees and blob
	// fetched lazily when the mirror lacks them (env, the fetch's).
	blobAt(ctx context.Context, dir string, env map[string]string, rev, path string) (blob, error)
	// treeDiffRaw is what rev b changes against rev a, recursively, with
	// modes and ids, without rename detection; no fetch.
	treeDiffRaw(ctx context.Context, dir string, a, b string) ([]rawChange, error)
	// backfillGit's, in a full clone.
	backfillGit
}

var _ cleanGit = (*execGit)(nil)

// catFileBatch asks `cat-file -Z --batch` with the mode for spec
// (<rev>:<path>) in c's repository; the caller's c carries its env.
func (g *execGit) catFileBatch(ctx context.Context, c execGitCmd, spec string) (blob, error) {
	if strings.ContainsRune(spec, 0) {
		return blob{}, fmt.Errorf("path %q refused", spec)
	}
	cmd := c("cat-file", "-Z", "--batch=%(objectmode) %(objecttype) %(objectname) %(objectsize)")
	cmd.Stdin = []byte(spec + "\x00")
	res, err := g.run.Run(ctx, cmd)
	switch {
	case err != nil:
		return blob{}, err
	case res.Truncated:
		return blob{}, errObjectTooLarge
	}
	out := res.Stdout
	head, rest, ok := bytes.Cut(out, []byte{0})
	if !ok {
		return blob{}, errors.New("cat-file's answer has no header")
	}
	if string(head) == spec+" missing" {
		return blob{Absent: true}, nil
	}
	f := strings.Fields(string(head))
	if len(f) != 4 || !isOID(f[2]) {
		return blob{}, errors.New("cat-file's header is no object's")
	}
	if f[1] != "blob" {
		return blob{}, fmt.Errorf("the path is a %s, not a file", f[1])
	}
	size, err := strconv.Atoi(f[3])
	if err != nil || size < 0 || size > len(rest) {
		return blob{}, errors.New("cat-file's answer was cut")
	}
	return blob{Mode: f[0], OID: f[2], Data: rest[:size]}, nil
}

// execGitCmd builds a command of args in one repository.
type execGitCmd func(args ...string) execx.Cmd

func (g *execGit) blobAt(ctx context.Context, dir string, env map[string]string, rev, path string) (blob, error) {
	if err := checkRevs(rev); err != nil {
		return blob{}, err
	}
	return g.catFileBatch(ctx, func(args ...string) execx.Cmd {
		return g.cmd(dir, "file at a commit", readTimeout, false, true, env, args...)
	}, rev+":"+path)
}

func (g *execGit) treeDiffRaw(ctx context.Context, dir string, a, b string) ([]rawChange, error) {
	if err := checkRevs(a, b); err != nil {
		return nil, err
	}
	res, err := g.run.Run(ctx, g.cmd(dir, "raw tree diff", readTimeout, false, false, nil,
		"diff-tree", "-r", "--no-renames", "-z", "--end-of-options", a, b))
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, errors.New("diff-tree's output was cut")
	}
	return parseRaw(res.Stdout)
}

// parseRaw reads `diff-tree -r -z`'s raw records: ":<old mode> <new mode>
// <old id> <new id> <status>" NUL <path> NUL.
func parseRaw(out []byte) ([]rawChange, error) {
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var changes []rawChange
	for i := 0; i+1 < len(fields); i += 2 {
		meta := strings.Fields(strings.TrimPrefix(fields[i], ":"))
		if len(meta) != 5 || meta[4] == "" {
			return nil, errors.New("diff-tree printed a record it should not")
		}
		changes = append(changes, rawChange{OldMode: meta[0], NewMode: meta[1], Old: meta[2], New: meta[3], Status: meta[4][0], Path: fields[i+1]})
	}
	return changes, nil
}

// blobID is git's id of a blob of data, in the object format whose ids are
// as long as like (a sha of the repository's).
func blobID(data []byte, like string) string {
	header := "blob " + strconv.Itoa(len(data)) + "\x00"
	if len(like) == 64 {
		sum := sha256.Sum256(append([]byte(header), data...))
		return fmt.Sprintf("%x", sum)
	}
	sum := sha1.Sum(append([]byte(header), data...)) //nolint:gosec // G401: git's object id
	return fmt.Sprintf("%x", sum)
}

// backfillGit is the backfill's git in a full clone's git dir (backfill.go):
// a fetch of a staging branch into a ref of magnum's, the bot's merges on
// it, the paths a merge's resolution changed (remerge-diff), a file at a
// commit, and the ref deleted. No hook runs, the clone's own config of its
// remote is never used (the fetch names the URL), and only the fetch writes
// there.
type backfillGit interface {
	// cloneDir is the git dir of the full clone at dir.
	cloneDir(ctx context.Context, dir, mirror string) (string, error)
	cloneFetch(ctx context.Context, gitDir, mirror, repo string, env map[string]string, branch, ref string) error
	cloneMerges(ctx context.Context, gitDir, mirror, ref string, since time.Time, limit int) ([]botMerge, error)
	cloneRemerged(ctx context.Context, gitDir, mirror, merge string) ([]string, error)
	cloneBlob(ctx context.Context, gitDir, mirror, rev, path string) (blob, error)
	cloneDropRef(ctx context.Context, gitDir, mirror, ref string) error
}

// botMerge is a first-parent merge of a staging branch: its sha, its
// parents, its committer and its subject.
type botMerge struct {
	SHA         string
	Parents     []string
	Name, Email string
	Subject     string
	CommittedAt time.Time
}

// backfillRefRe is the one ref the backfill fetches into:
// refs/magnum/staging/<env>.
var backfillRefRe = regexp.MustCompile(`^refs/magnum/staging/[a-z0-9][a-z0-9-]*$`)

// cloneCmd is `git --git-dir=<gitDir> <gitOptions> args...` in the full
// clone, with the mirror's scrubbed environment (no hook, gh the only
// credential helper, never ssh), no lazy fetch and no optional lock unless
// it fetches.
func (g *execGit) cloneCmd(gitDir, mirror, label string, mutates, network bool, env map[string]string, args ...string) execx.Cmd {
	c := g.base(filepath.Dir(gitDir), filepath.Dir(filepath.Dir(mirror)), label, backfillTimeout, mutates, network, env)
	c.Args = slices.Concat([]string{"--git-dir=" + gitDir}, gitOptions, args)
	c.Env["GIT_DIR"] = gitDir
	return c
}

func (g *execGit) cloneDir(ctx context.Context, dir, mirror string) (string, error) {
	switch {
	case dir == "" || !filepath.IsAbs(dir) || strings.HasPrefix(dir, "-") || filepath.Clean(dir) != dir:
		return "", fmt.Errorf("the full clone %q is no clean absolute path", dir)
	}
	for _, gd := range []string{filepath.Join(dir, ".git"), dir} {
		fi, err := os.Stat(gd)
		if err != nil || !fi.IsDir() {
			continue
		}
		if ra, errA := filepath.EvalSymlinks(gd); errA == nil {
			if rb, errB := filepath.EvalSymlinks(mirror); errB == nil && ra == rb {
				return "", errors.New("the full clone is the mirror itself")
			}
		}
		c := g.cloneCmd(gd, mirror, "full clone", false, false, nil, "rev-parse", "--is-shallow-repository")
		c.Probe = true
		res, err := g.run.Run(ctx, c)
		if err != nil {
			continue
		}
		if strings.TrimSpace(res.Out()) != "false" {
			return "", fmt.Errorf("the full clone %s is shallow", dir)
		}
		if f, err := g.run.Run(ctx, g.cloneCmd(gd, mirror, "full clone filter", false, false, nil, "config", "--get", "remote.origin.partialclonefilter")); err == nil && strings.TrimSpace(f.Out()) != "" {
			return "", fmt.Errorf("the full clone %s is a partial clone", dir)
		}
		return gd, nil
	}
	return "", fmt.Errorf("%s is no git repository", dir)
}

func (g *execGit) cloneFetch(ctx context.Context, gitDir, mirror, repo string, env map[string]string, branch, ref string) error {
	if !stagingBranchRe.MatchString(branch) || !backfillRefRe.MatchString(ref) {
		return fmt.Errorf("the backfill's fetch of %q into %q is refused", branch, ref)
	}
	url := g.url(repo)
	if strings.HasPrefix(url, "-") || strings.ContainsFunc(url, func(r rune) bool { return r <= ' ' }) {
		return fmt.Errorf("malformed URL %q", url)
	}
	_, err := g.run.Run(ctx, g.cloneCmd(gitDir, mirror, "backfill fetch", true, true, env,
		"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", url, "+refs/heads/"+branch+":"+ref))
	return err
}

func (g *execGit) cloneMerges(ctx context.Context, gitDir, mirror, ref string, since time.Time, limit int) ([]botMerge, error) {
	if !backfillRefRe.MatchString(ref) {
		return nil, fmt.Errorf("ref %q refused", ref)
	}
	res, err := g.run.Run(ctx, g.cloneCmd(gitDir, mirror, "backfill merges", false, false, nil,
		"rev-list", "--first-parent", "--merges", "--since="+strconv.FormatInt(since.Unix(), 10), "--max-count="+strconv.Itoa(limit),
		"--no-commit-header", "--format=%H%x1f%P%x1f%cn%x1f%ce%x1f%ct%x1f%s", "--end-of-options", ref))
	if err != nil {
		return nil, err
	}
	var out []botMerge
	for line := range strings.Lines(res.Out()) {
		f := strings.Split(strings.TrimSuffix(line, "\n"), "\x1f")
		if len(f) != 6 || !isOID(f[0]) {
			continue
		}
		ct, _ := strconv.ParseInt(f[4], 10, 64)
		out = append(out, botMerge{SHA: f[0], Parents: strings.Fields(f[1]), Name: f[2], Email: f[3], CommittedAt: time.Unix(ct, 0), Subject: f[5]})
	}
	return out, nil
}

func (g *execGit) cloneRemerged(ctx context.Context, gitDir, mirror, merge string) ([]string, error) {
	if err := checkRevs(merge); err != nil {
		return nil, err
	}
	res, err := g.run.Run(ctx, g.cloneCmd(gitDir, mirror, "backfill remerge-diff", false, false, nil,
		"show", "--remerge-diff", "--format=", "--name-only", "-z", "--no-renames", "--end-of-options", merge))
	if err != nil {
		return nil, err
	}
	if res.Truncated {
		return nil, errors.New("remerge-diff's output was cut")
	}
	var paths []string
	for p := range strings.SplitSeq(string(res.Stdout), "\x00") {
		if p = strings.TrimPrefix(p, "\n"); p != "" && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

func (g *execGit) cloneBlob(ctx context.Context, gitDir, mirror, rev, path string) (blob, error) {
	if err := checkRevs(rev); err != nil {
		return blob{}, err
	}
	return g.catFileBatch(ctx, func(args ...string) execx.Cmd {
		return g.cloneCmd(gitDir, mirror, "backfill file", false, false, nil, args...)
	}, rev+":"+path)
}

func (g *execGit) cloneDropRef(ctx context.Context, gitDir, mirror, ref string) error {
	if !backfillRefRe.MatchString(ref) {
		return fmt.Errorf("ref %q refused", ref)
	}
	_, err := g.run.Run(ctx, g.cloneCmd(gitDir, mirror, "backfill ref", true, false, nil, "update-ref", "-d", ref))
	return err
}
