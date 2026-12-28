package engine

// A repository an identity cannot see. On 2026-12-28 the daemon moved to a
// machine where the operator's login had one token per owner, and the
// approvals posted before the move were followed as the identity of the old
// machine, whose token sees none of the private repositories: 5,200 reads
// failed in 90 minutes, one approval stood that a later round should have
// withdrawn, and only the log said so. The meter now keeps, per identity,
// the repositories GitHub's GraphQL answers "could not resolve" for:
// `magnum status` names them while the reads go on, and after
// githubUnseenCalls of them the operator hears once.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
)

// githubUnseenFor is how long after the last failed read a repository
// counts as unseen, and githubUnseenCalls how many failed reads the
// operator hears of: one or two are a repository that was just deleted or
// renamed.
const (
	githubUnseenFor   = time.Hour
	githubUnseenCalls = 5
)

// GitHubUnseen is a repository GitHub does not show to an identity
// (GitHubCost.Unseen): the first and the last read that failed for it, how
// many did, and what the last one was for (GitHubOpWords says it).
type GitHubUnseen struct {
	Repo  string    `json:"repo"`
	Since time.Time `json:"since"`
	Last  time.Time `json:"last"`
	Calls int       `json:"calls"`
	Op    string    `json:"op"`
	// Told: the operator heard of it (noteGitHubUnseen).
	Told bool `json:"told,omitempty"`
}

// Live reports whether u's reads still failed within githubUnseenFor
// before now.
func (u GitHubUnseen) Live(now time.Time) bool { return now.Sub(u.Last) < githubUnseenFor }

// Text is u of identity in words.
func (u GitHubUnseen) Text(identity string) string {
	return fmt.Sprintf("%s cannot see %s on GitHub: %d reads failed since %s, the last for %s at %s", identity, u.Repo, u.Calls,
		u.Since.Local().Format("Jan 2 15:04"), GitHubOpWords(u.Op), u.Last.Local().Format("15:04"))
}

// unseen counts one read of repo for op at now that GitHub did not resolve.
func (c *GitHubCost) unseen(repo, op string, now time.Time) {
	i := slices.IndexFunc(c.Unseen, func(u GitHubUnseen) bool { return strings.EqualFold(u.Repo, repo) })
	if i < 0 {
		c.Unseen = append(c.Unseen, GitHubUnseen{Repo: repo, Since: now})
		i = len(c.Unseen) - 1
		c.Unseen[i].Last = now
	}
	u := &c.Unseen[i]
	if !u.Live(now) { // a new run after an hour of silence
		*u = GitHubUnseen{Repo: repo, Since: now}
	}
	u.Last, u.Op = now, op
	u.Calls++
}

// noteGitHubUnseen says once per identity and repository that GitHub does
// not show the repository to the identity: a github.repository_unseen
// event, an urgent toast and an identity_failed record of the alert spool.
// It says so again only after an hour without such a read.
func (e *Engine) noteGitHubUnseen(ctx context.Context) {
	now := e.now()
	type notice struct {
		identity string
		u        GitHubUnseen
	}
	var notices []notice
	m := &e.ghMeter
	m.mu.Lock()
	for _, id := range slices.Sorted(maps.Keys(m.ids)) {
		us := m.ids[id].Unseen
		for i := range us {
			if u := &us[i]; !u.Told && u.Calls >= githubUnseenCalls && u.Live(now) {
				u.Told = true
				m.dirty[id] = true
				notices = append(notices, notice{id, *u})
			}
		}
	}
	m.mu.Unlock()
	if len(notices) == 0 {
		return
	}
	e.flushGitHubCost(ctx, true)
	for _, n := range notices {
		msg := n.u.Text(n.identity)
		e.event(ctx, "warn", "github:"+n.identity, "github.repository_unseen", msg, map[string]any{"identity": n.identity, "repo": n.u.Repo,
			"op": n.u.Op, "calls": n.u.Calls, "since": n.u.Since})
		e.spool(alertspool.Record{Kind: alertspool.IdentityFailed}) // alerts.go
		e.urgent("github-unseen:"+n.identity+":"+n.u.Repo, "Magnum: "+n.identity+" cannot see "+n.u.Repo,
			msg+". Its token has no right to the repository, or the repository is gone: that work does not happen.", githubUnseenFor)
	}
}
