package staging

import (
	"slices"
	"testing"
	"time"
)

func TestAPRThatChangesAMigrationNeedsAStagingDeployBeforeItsMerge(t *testing.T) {
	env := func(name string, s State) EnvStatus {
		return EnvStatus{Env: Env{Name: name, Branch: "staging-" + name}, State: s}
	}
	paths := []string{"app/models/user.rb", "db/migrate/20261109_b.rb", "db/migrate/20261109_a.rb"}
	ran := func(name string, n int) EnvStatus {
		e := env(name, StateOutdated)
		e.InTip, e.Behind, e.Ran = "5e6f7a8", 1, n
		return e
	}
	for _, tc := range []struct {
		name       string
		paths      []string
		envs       []EnvStatus
		migrations []string
		needed     bool
	}{
		{"nowhere on a staging", paths, []EnvStatus{env("void", StateNone), env("bastion", StateNone), env("bart", StateOutdated)}, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, true},
		{"live on one staging", paths, []EnvStatus{env("void", StateNone), env("bastion", StateLatest), env("bart", StateNone)}, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, false},
		{"pushed to one staging, the deploy not confirmed yet", paths, []EnvStatus{env("void", StatePushed), env("bastion", StateNone), env("bart", StateNone)}, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, false},
		{"one staging not read: it may hold the head", paths, []EnvStatus{env("void", StateUnknown), env("bastion", StateNone), env("bart", StateNone)}, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, false},
		{"no staging read", paths, []EnvStatus{env("void", StateUnknown), env("bastion", StateUnknown)}, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, false},
		{"an older commit on one staging whose migrations are the head's: they ran there", paths, []EnvStatus{env("void", StateNone), ran("bastion", 2), env("bart", StateNone)}, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, false},
		{"older commits whose migrations differ from the head's, or cannot be told", paths, []EnvStatus{ran("void", 0), ran("bastion", 0), env("bart", StateNone)}, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, true},
		{"a count on another state counts for nothing", paths, []EnvStatus{func() EnvStatus { e := env("void", StateNone); e.Ran = 2; return e }()}, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, true},
		{"no staging configured", paths, nil, []string{"db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"}, false},
		{"no migration", []string{"app/models/user.rb", "db/schema.rb"}, []EnvStatus{env("void", StateNone)}, nil, false},
		{"an engine's sharded migration", []string{"engines/billing/db/sharded_migrate/20261101_index.rb"}, []EnvStatus{env("void", StateNone)}, []string{"engines/billing/db/sharded_migrate/20261101_index.rb"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			migrations, needed := DeployBeforeMerge(tc.paths, tc.envs)
			if !slices.Equal(migrations, tc.migrations) || (migrations == nil) != (tc.migrations == nil) || needed != tc.needed {
				t.Errorf("DeployBeforeMerge = %q, %v; want %q, %v", migrations, needed, tc.migrations, tc.needed)
			}
		})
	}
}

// The words name the first migration, in byte order, and count the rest:
// the first clause stays the same however many there are (the board stores
// the words, and the factory's short form cuts at the first " ("). No
// migration is no line: "" is what the board and the factory use for it, so
// a caller that forgets its own test of the list shows no nudge.
func TestTheDeployBeforeMergeWordsNameTheFirstMigrationAndCountTheRest(t *testing.T) {
	const a, b, c = "db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb", "engines/billing/db/sharded_migrate/20261101_c.rb"
	for _, tc := range []struct {
		migrations []string
		want       string
	}{
		{[]string{a}, "deploy to a staging before the merge (it changes db/migrate/20261109_a.rb)"},
		{[]string{a, b}, "deploy to a staging before the merge (it changes db/migrate/20261109_a.rb and 1 more migration)"},
		{[]string{a, b, c}, "deploy to a staging before the merge (it changes db/migrate/20261109_a.rb and 2 more migrations)"},
		{nil, ""},
		{[]string{}, ""},
	} {
		if got := DeployBeforeMergeWords(tc.migrations); got != tc.want {
			t.Errorf("DeployBeforeMergeWords(%q) = %q, want %q", tc.migrations, got, tc.want)
		}
	}
}

// The rule lists every migration of the PR in byte order, nil for none,
// whatever order the paths come in.
func TestDeployBeforeMergeListsEveryMigrationInByteOrder(t *testing.T) {
	none := []EnvStatus{{Env: Env{Name: "void"}, State: StateNone}}
	got, needed := DeployBeforeMerge([]string{"db/migrate/2_b.rb", "app/a.rb", "engines/x/db/sharded_migrate/1_c.rb", "db/migrate/1_a.rb", "db/schema.rb"}, none)
	if want := []string{"db/migrate/1_a.rb", "db/migrate/2_b.rb", "engines/x/db/sharded_migrate/1_c.rb"}; !slices.Equal(got, want) || !needed {
		t.Errorf("DeployBeforeMerge = %q, %v; want %q, true", got, needed, want)
	}
	if got, needed := DeployBeforeMerge([]string{"app/a.rb", "db/schema.rb"}, none); got != nil || needed {
		t.Errorf("DeployBeforeMerge with no migration = %q, %v; want nil, false", got, needed)
	}
	if got, needed := DeployBeforeMerge([]string{"db/migrate/1_a.rb", "db/migrate/1_a.rb"}, none); !slices.Equal(got, []string{"db/migrate/1_a.rb"}) || !needed {
		t.Errorf("DeployBeforeMerge with a path twice = %q, %v; want it once", got, needed)
	}
}

// A PR that changes migrations, whose deploy before the merge the rule does
// not ask only because envs magnum cannot read may hold the head, gets a
// line that says so, and why when one fits (the review's F1: the row said
// "merge is yours" with no word of a migration that ran nowhere). The rule
// itself stays: unknown may hold the head, and NEEDS YOU is not asked. No
// line when an env holds the head or ran its migrations, when the rule asks
// the deploy, and when the PR changes no migration.
func TestAnUnreadStagingSaysWhyTheDeployIsNotAsked(t *testing.T) {
	const a, b = "db/migrate/20261109_a.rb", "db/migrate/20261109_b.rb"
	env := func(name string, s State, why string) EnvStatus {
		return EnvStatus{Env: Env{Name: name, Branch: name}, State: s, Why: why}
	}
	paths := []string{"app/models/user.rb", b, a}
	ran := env("staging-b", StateOutdated, "")
	ran.InTip, ran.Behind, ran.Ran = "5e6f7a8", 1, 2
	for _, tc := range []struct {
		name  string
		paths []string
		envs  []EnvStatus
		want  string
	}{
		{"the head moved since the last read", paths, []EnvStatus{env("staging-a", StateUnknown, HeadMoved), env("staging-b", StateUnknown, HeadMoved)},
			"it changes db/migrate/20261109_a.rb and 1 more migration; magnum cannot read the stagings yet (the head moved since the last read), so it cannot tell whether the migrations ran on one"},
		{"the head not fetched yet", []string{a}, []EnvStatus{env("staging-a", StateUnknown, "PR #7's head a1b2c3d is not fetched yet: the next Refresh fetches it"), env("staging-b", StateNone, "")},
			"it changes db/migrate/20261109_a.rb; magnum cannot read the stagings yet (the head is not fetched yet), so it cannot tell whether the migration ran on one"},
		{"a stale read", []string{a}, []EnvStatus{env("staging-a", StateUnknown, StaleWhy(12*time.Minute))},
			"it changes db/migrate/20261109_a.rb; magnum cannot read the stagings yet (the last read is stale), so it cannot tell whether the migration ran on one"},
		{"a why that names nothing", []string{a}, []EnvStatus{env("staging-a", StateUnknown, "gh api: HTTP 502")},
			"it changes db/migrate/20261109_a.rb; magnum cannot read the stagings yet, so it cannot tell whether the migration ran on one"},
		{"an env holds the head", paths, []EnvStatus{env("staging-a", StateUnknown, HeadMoved), env("staging-b", StateLatest, "")}, ""},
		{"an env pushed", paths, []EnvStatus{env("staging-a", StateUnknown, HeadMoved), env("staging-b", StatePushed, "")}, ""},
		{"an env ran the migrations", paths, []EnvStatus{env("staging-a", StateUnknown, HeadMoved), ran}, ""},
		{"the rule asks the deploy", paths, []EnvStatus{env("staging-a", StateNone, "")}, ""},
		{"no migration", []string{"app/models/user.rb"}, []EnvStatus{env("staging-a", StateUnknown, HeadMoved)}, ""},
		{"no staging", paths, nil, ""},
	} {
		if _, needed := DeployBeforeMerge(tc.paths, tc.envs); needed && tc.want != "" {
			t.Errorf("%s: the rule asks the deploy", tc.name)
		}
		if got := UnreadBeforeMerge(tc.paths, tc.envs); got != tc.want {
			t.Errorf("%s:\n %q\nwant\n %q", tc.name, got, tc.want)
		}
	}
}

// The count words are the rule's own, for any line that names the
// migrations a PR changes: the first in byte order, then how many more.
func TestMigrationWordsNameTheFirstMigrationAndCountTheRest(t *testing.T) {
	for _, tc := range []struct {
		migrations []string
		want       string
	}{
		{[]string{"db/migrate/a.rb"}, "it changes db/migrate/a.rb"},
		{[]string{"db/migrate/a.rb", "db/migrate/b.rb"}, "it changes db/migrate/a.rb and 1 more migration"},
		{[]string{"db/migrate/a.rb", "db/migrate/b.rb", "db/migrate/c.rb"}, "it changes db/migrate/a.rb and 2 more migrations"},
		{nil, ""},
	} {
		if got := MigrationWords(tc.migrations); got != tc.want {
			t.Errorf("MigrationWords(%q) = %q, want %q", tc.migrations, got, tc.want)
		}
	}
}
