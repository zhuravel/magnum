package staging

import (
	"slices"
	"strconv"

	"github.com/zhuravel/magnum/internal/textx"
)

// DeployBeforeMerge reports whether a PR whose changed files are paths must
// go to a staging before its merge: it changes a migration (migrations are
// every such path, in byte order, each once; nil for none, even when
// needed is false), and no environment in envs ran the head's migrations,
// each read. An environment that is latest or pushed holds the head, one
// that is unknown may hold it, and one that holds an older commit of the
// PR whose migrations are the head's ran them when it took that commit
// (EnvStatus.HeadMigrationsRan: a push after it changed no migration), so
// any of them makes needed false: the needs-you line says only what the
// mirror backs. An older commit whose migrations differ from the head's, or
// one the comparison could not tell, satisfies nothing. No environments
// (staging not configured) is never needed. The board and the factory's
// card share this rule and its words (DeployBeforeMergeWords, RanWords).
func DeployBeforeMerge(paths []string, envs []EnvStatus) (migrations []string, needed bool) {
	for _, p := range paths {
		if isMigration(p) {
			migrations = append(migrations, p)
		}
	}
	slices.Sort(migrations)
	migrations = slices.Compact(migrations)
	if len(migrations) == 0 || len(envs) == 0 {
		return migrations, false
	}
	return migrations, !slices.ContainsFunc(envs, func(e EnvStatus) bool {
		return e.State == StateLatest || e.State == StatePushed || e.State == StateUnknown || e.HeadMigrationsRan()
	})
}

// RanWords say that an env holds an older commit of the PR at which the
// head's migrations ran (EnvStatus.Ran: ran of them): the commit it holds
// (inTip), how far behind the head it is (behind; none said for 0), and
// that the migrations ran there: "holds 5e6f7a8, one commit behind; both
// migrations ran here". The board's card and the factory's say them for
// such an env, which satisfies DeployBeforeMerge; "" for ran 0, an env that
// does not satisfy it so.
func RanWords(inTip string, behind, ran int) string {
	if ran <= 0 {
		return ""
	}
	words := "holds an older commit"
	if inTip != "" {
		words = "holds " + textx.ShortSHA(inTip)
	}
	switch {
	case behind == 1:
		words += ", one commit behind"
	case behind > 1:
		words += ", " + textx.Count(behind, "commit", "commits") + " behind"
	}
	switch ran {
	case 1:
		return words + "; its migration ran here"
	case 2:
		return words + "; both migrations ran here"
	}
	return words + "; all " + strconv.Itoa(ran) + " migrations ran here"
}

// DeployBeforeMergeWords is the needs-you line of a PR that DeployBeforeMerge
// says needs a staging deploy before its merge: the first of its migrations
// (byte order) by name, and how many more there are (MigrationWords). The
// first clause, "deploy to a staging before the merge", is the same for any
// count: the board stores the words as they are, and the factory's short
// form is that clause (it cuts at the first " ("). No migration is no line:
// "".
func DeployBeforeMergeWords(migrations []string) string {
	if len(migrations) == 0 {
		return ""
	}
	return "deploy to a staging before the merge (" + MigrationWords(migrations) + ")"
}

// MigrationWords say which migrations a PR changes: the first of migrations
// (byte order) by name, and how many more there are ("it changes
// db/migrate/a.rb", "it changes db/migrate/a.rb and 2 more migrations"); ""
// for none. DeployBeforeMergeWords and any line that names the migrations of
// a PR share them.
func MigrationWords(migrations []string) string {
	if len(migrations) == 0 {
		return ""
	}
	words := "it changes " + migrations[0]
	if more := len(migrations) - 1; more > 0 {
		words += " and " + textx.Count(more, "more migration", "more migrations")
	}
	return words
}
