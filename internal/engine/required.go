package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
)

// requiredChecksTTL is how long the checks GitHub requires on a repository's
// default branch are reused; requiredChecksRetry is how soon a failed read
// (and a repository's first sync) asks again.
const (
	requiredChecksTTL   = 6 * time.Hour
	requiredChecksRetry = 30 * time.Minute
)

// refreshRequiredChecks re-reads the status checks GitHub requires on
// branch (the repository's default branch) into the registry when the cached
// list is older than requiredChecksTTL or for another branch, on the
// repository's first sync, and after a failure once requiredChecksRetry
// passed. A list read before the apps were kept (no AppsRead) is read
// again at once, where gh reads them (a failed read of it waits
// requiredChecksRetry as any other): until then any app's run of a check a
// rule binds to one would count outside the rollup (ci_view.go). A failed
// read keeps the cached list. The poller calls it for repositories with
// open PRs only; the board reads the list through store.RequiredChecks,
// where [[repo]] required_checks overrides it.
func (e *Engine) refreshRequiredChecks(ctx context.Context, gh GitHub, repo store.Repo, branch string, firstSync bool, now time.Time) {
	full := repo.FullName()
	cur, ok, err := e.st.GitHubRequiredChecks(ctx, full)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "read required checks", "repo", full)
	}
	age := now.Sub(cur.CheckedAt)
	_, marks := gh.(requiredAppsReader) // its lists say their apps: AppsRead
	fresh := ok && cur.Branch == branch && age < requiredChecksTTL && (age < requiredChecksRetry || cur.Error == "" && !firstSync)
	if fresh && (cur.AppsRead || !marks || cur.Error != "" && age < requiredChecksRetry) {
		return
	}
	checks, apps, known, err := requiredChecksOf(ctx, gh, repo, branch)
	next := store.GitHubRequiredChecks{Branch: branch, Checks: checks, Apps: apps, AppsRead: marks, Known: known, FetchedAt: now, CheckedAt: now}
	if err != nil {
		next = cur // the last list GitHub gave stands
		next.Branch, next.CheckedAt, next.Error = branch, now, err.Error()
		if e.changed("required:"+full, err.Error()) {
			e.event(ctx, "warn", "repo:"+full, "poll.required_checks_error", fmt.Sprintf("required checks of %s: %v", branch, err), nil)
		}
	} else {
		e.changed("required:"+full, "")
		if !ok || cur.Known != known || !slices.Equal(cur.Checks, checks) {
			msg := "GitHub does not say which checks " + branch + " requires"
			switch {
			case known && len(checks) == 0:
				msg = branch + " requires no checks"
			case known:
				msg = branch + " requires " + strings.Join(checks, ", ")
			}
			e.event(ctx, "info", "repo:"+full, "repo.required_checks", msg, nil)
		}
	}
	if err := e.st.SetGitHubRequiredChecks(ctx, full, next); err != nil {
		e.warnUnlessStopped(ctx, err, "record required checks", "repo", full)
	}
}

// requiredAppsReader is the engine's GitHub client's read of the checks a
// branch requires with the app each is bound to (*github.Client's
// RequiredChecksOf), in the calls of RequiredChecks.
type requiredAppsReader interface {
	RequiredChecksOf(ctx context.Context, owner, repo, branch string) ([]github.RequiredCheck, bool, error)
}

var _ requiredAppsReader = (*github.Client)(nil)

// requiredChecksOf reads the checks branch of repo requires as gh, and the
// apps GitHub's rules bind them to (nil for none bound, or a client that
// cannot say: any app's run of such a check counts).
func requiredChecksOf(ctx context.Context, gh GitHub, repo store.Repo, branch string) (checks []string, apps map[string]int64, known bool, err error) {
	r, ok := gh.(requiredAppsReader)
	if !ok {
		checks, known, err = gh.RequiredChecks(ctx, repo.Owner, repo.Name, branch)
		return checks, nil, known, err
	}
	req, known, err := r.RequiredChecksOf(ctx, repo.Owner, repo.Name, branch)
	if req != nil {
		checks = []string{}
	}
	for _, c := range req {
		checks = append(checks, c.Context)
		if c.AppID != 0 {
			if apps == nil {
				apps = map[string]int64{}
			}
			apps[c.Context] = c.AppID
		}
	}
	return checks, apps, known, err
}
