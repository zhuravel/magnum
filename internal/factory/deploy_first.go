package factory

// A PR that waits on your merge, changes a migration and is on no staging
// (none holds its head, and none holds an older commit of it whose
// migrations are the head's: staging.EnvStatus.Ran, whose words the card's
// STAGINGS line says) needs a staging deploy first
// (staging.DeployBeforeMerge, which names every migration it changes: the
// first, and how many more): a staging
// deploy is where the migration runs before production (Jenkins migrates
// on it), and the PR template asks for one. Its row and card on home then
// say the deploy first, in staging's words (DeployBeforeMergeWords), and
// their move is E, the staging deploy, offered first
// (tui.FactoryRow.DeployFirst), with the y/N E already asks. A published
// task's changed paths are those of its PR's head: its ready card's when the
// card is of that head, else the paths magnum's poller listed at the head
// (PRState.Files), else the card's (taskDeployFirst); its envs are the
// review daemon's staging record of the PR (PRState.Stagings), the one its
// row's cells draw. Your own PR's are magnum's records of it, read with its
// row (Magnum.OwnPRs): the paths the poller listed at its head and the same
// staging record. The poller keeps a PR's first 100 paths only, so a migration past
// them gives no nudge. Only a wait on the merge changes: CI,
// a reviewer, findings stay the next step. A PR that can never deploy to a
// staging (PRState.NeverDeploys: a fork's, or a head branch master, main
// or staging-*) gets no line, as on the board: E would be refused, and the
// merge words stay. One whose deploy of its head is live (PRState.
// DeployingHead: queued or running, or the review daemon's own deploy of it
// on its way, engine.StagingAutoDeploying; one that stopped for you is not)
// is a wait on others while it runs (deploying): "deploying to a staging (it
// changes ...)", no move; magnum's own deploy that waits for a retry or the
// default branch's CI says so ("retrying a staging deploy (it changes ...)
// · staging-a: magnum's deploy failed once; it tries again at 14:20 (try 2
// of 4)"). An env the review daemon leaves to you
// (PRState.AutoLeft) adds its words after staging's, and E stays the move,
// even while magnum's own deploy of the head runs on another env: that
// env's E and words show at once, as on the board. A PR the rule asks no
// deploy of only because envs magnum cannot read yet may hold its head
// keeps its merge, and its card says why there is no deploy-first line
// (staging.UnreadBeforeMerge). Nothing here runs git.

import (
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/tui"
	"github.com/zhuravel/magnum/internal/waits"
)

// The move of a PR whose staging deploy comes before its merge, long and
// short.
const (
	deployMove      = "E deploys to a staging"
	deployMoveShort = "E deploys it"
)

// deployFirst is w, a wait at the merge step of an approved PR (w.approved:
// whatever the merge judge says, since the desk's rule 8 comes before its
// rules 9 and 10) whose changed files are paths and whose staging status is
// envs, with the staging deploy first when staging.DeployBeforeMerge says
// the PR needs one: a wait on you, whose words lead the blocker's (their
// first clause its short form, the judge's words kept after them) and the
// help line, then why magnum's own deploy left an env to you at the head
// (left, engine.StagingAutoLeftWords; "" for none), and E is the move, with
// what the merge move said after it (the optional calls magnum's fixer left
// you; its short form is E's alone). Any other wait, and a PR that needs no
// deploy, is w; one that needs none only because envs magnum cannot read
// yet may hold its head gets staging's line of it for its card (unread,
// staging.UnreadBeforeMerge).
func deployFirst(w prWait, paths []string, envs []staging.EnvStatus, left string) prWait {
	if !w.approved {
		return w
	}
	migrations, needed := staging.DeployBeforeMerge(paths, envs)
	if !needed {
		w.unread = staging.UnreadBeforeMerge(paths, envs)
		return w
	}
	words := staging.DeployBeforeMergeWords(migrations)
	lead := words
	if left != "" {
		lead += " · " + left
	}
	first := func(s string) string {
		if s == "" {
			return ""
		}
		return lead + " · " + s
	}
	w.group, w.mark, w.on.Who, w.on.OnYou = tui.GroupNeedsYou, tui.MarkNeedsYou, waitsYou, true // a wait on CI or the reviewers too: the deploy is yours first
	w.class, w.cause = waits.ClassDeployFirst, lead
	w.on.What, w.on.Short, w.on.Long, w.help = first(w.on.What), firstClause(words), first(w.on.Long), first(w.help)
	move := deployMove
	if _, rest, ok := strings.Cut(w.move, " · "); ok { // what the merge move said after it: the optional calls
		move += " · " + rest
	}
	w.move, w.moveShort, w.deploy = move, deployMoveShort, true
	return w
}

// deploying is w, a wait at the merge step of an approved PR (w.approved)
// while a staging deploy of the PR's head runs (queued or running), of a
// PR whose changed files are
// paths and whose staging status is envs: a wait on others, not on you,
// "deploying to a staging (it changes <the migrations>)" in the rule's
// count words (staging.MigrationWords), with no move, for magnum's daemon
// runs the deploy. The merge is not yours until a staging ran the
// migration, so the row leaves NEEDS YOU as the board's does, and never
// says "merge is yours" meanwhile; E would only say it is already
// deploying. It still waits so when the push has landed (an env reads
// pushed: CI runs, the migration has not), until the deploy is not live:
// done, the staging holds the head and the merge words come back (the rule
// decides again); stopped for you, the deploy-first line comes back with E.
// A PR that changes no migration, or whose migrations an env already ran
// (latest, or an older commit of the PR whose migrations are the head's:
// staging.EnvStatus.HeadMigrationsRan), keeps w. While no deploy of the
// head runs, magnum's own deploy that waits says what for (autoWait): a
// retry after a failed try reads "retrying a staging deploy", never plain
// deploying.
func deploying(w prWait, st PRState, paths []string, envs []staging.EnvStatus) prWait {
	migrations, _ := staging.DeployBeforeMerge(paths, envs)
	if len(migrations) == 0 || slices.ContainsFunc(envs, func(e staging.EnvStatus) bool {
		return e.State == staging.StateLatest || e.HeadMigrationsRan()
	}) {
		return w
	}
	short, what := "deploying to a staging", ""
	if s, words := autoWait(st); s != "" {
		short, what = s, " · "+words
	}
	d := waitsWait(waits.ClassDeploying, waitMagnum, short+" ("+staging.MigrationWords(migrations)+")"+what, short, "")

	d.since = w.since
	return d
}

// autoWait is what magnum's own deploy of PR st's head waits for while no
// deploy of it runs (engine.StagingAutoWaiting over its record and
// st.DeployingEnvs, as the board reads it): its short words and the env's,
// in internal/waits' words: a retry after a failed try ("retrying a
// staging deploy"; when, and which try: waits.RetryShort of the env's
// AutoWhy, without why the try failed), else the default branch's CI
// ("deploying to a staging", the CI's words after it). "" while a deploy
// runs, and for neither.
func autoWait(st PRState) (short, words string) {
	e, ok := engine.StagingAutoWaiting(st.Stagings, st.DeployingEnvs...)
	switch {
	case !ok:
		return "", ""
	case e.Auto == engine.StagingAutoRetry:
		return "retrying a staging deploy", e.Env + ": " + waits.RetryShort(waits.AutoWords(e.Auto, e.AutoWhy))
	}
	return "deploying to a staging", e.Env + ": " + waits.AutoWords(e.Auto, e.AutoWhy)
}

// deployWait is w, a wait on your merge, as the staging deploy of PR st
// changes it, st's changed files being paths and its staging status envs: a
// PR that can never deploy to a staging (st.NeverDeploys: E would be
// refused) keeps w; while a deploy of its head runs or magnum deploys the
// head by itself (st.DeployingHead) it is a wait on others (deploying),
// unless magnum's own deploy left another env to you (st.AutoLeft): then,
// as otherwise, the deploy comes first where the rule says so (deployFirst,
// saying why magnum's own deploy left an env to you), and E is the move for
// that env. The board leaves its line out the same two times.
func deployWait(w prWait, st PRState, paths []string, envs []staging.EnvStatus) prWait {
	switch {
	case !w.approved || st.NeverDeploys:
		return w
	case st.DeployingHead && st.AutoLeft == "":
		return deploying(w, st, paths, envs)
	}
	return deployFirst(w, paths, envs, st.AutoLeft)
}

// taskDeployFirst is deployWait on published task v's wait w, whose PR
// magnum's registry tells as st: the review daemon's staging record of it
// (st.Stagings, the record its row's cells draw: none in a repository
// without envs, each env unknown without a record of the head that reads)
// and the paths of the PR's head, st.Head, the head the rest of its row and
// card read: the ready card's (ready-card.json, the change you pushed) when
// it was drawn at that head, else the paths magnum's poller listed there
// (st.Files: magnum's fixer may have pushed since), else the card's, the
// only change known; none without either. It reads the card only for a
// wait on the merge in a repository with staging envs, of a PR that can
// deploy to a staging. Envs magnum cannot tell (unknown) leave the
// deploy-first line out, but not the wait on a deploy that magnum's
// records say runs.
func (s *screen) taskDeployFirst(v *taskView, st PRState, w prWait) prWait {
	if !w.approved || st.NeverDeploys || len(st.Stagings) == 0 && !st.DeployingHead {
		return w
	}
	c, err := ReadReadyCard(s.l, v.t.ID)
	var paths []string
	switch {
	case err == nil && c.Head == st.Head, err == nil && st.Files == nil:
		for _, f := range c.Files {
			paths = append(paths, f.Path)
		}
	case st.Files != nil:
		paths = st.Files
	default:
		return w
	}
	return deployWait(w, st, paths, engine.StagingStatusesOf(st.Stagings))
}
