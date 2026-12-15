package config

import (
	"fmt"
	"strings"
	"testing"
)

// trustCase is one AutoApproveTrustsAuthor question and its answer.
type trustCase struct {
	repo, login string
	want        bool
}

// wantTrusts checks AutoApproveTrustsAuthor's answers on cfg.
func wantTrusts(t *testing.T, cfg *Config, cases []trustCase) {
	t.Helper()
	for _, c := range cases {
		if got := cfg.AutoApproveTrustsAuthor(c.repo, c.login); got != c.want {
			t.Errorf("AutoApproveTrustsAuthor(%q, %q) = %v, want %v", c.repo, c.login, got, c.want)
		}
	}
}

// Without auto_approve_trusted_authors on the watch or the repository nobody
// is trusted, a blank login neither: the files gate of auto-approval holds
// every author's PR to it, as before the key. A nil configuration trusts
// nobody.
func TestWithoutAutoApproveTrustedAuthorsNobodyIsTrusted(t *testing.T) {
	cfg := autoApproveEverywhere()
	cfg.Repos = []Repo{{Repo: "acme/app", AutoApproveTrustedAuthors: []string{}}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	wantTrusts(t, cfg, []trustCase{{"acme/app", "alice", false}, {"acme/web-site", "bob-rev", false}, {"acme/app", "", false}})
	var none *Config
	if none.AutoApproveTrustsAuthor("acme/app", "alice") {
		t.Error("a nil configuration trusts an author")
	}
}

// AutoApproveTrustsAuthor matches a PR's author against the watch's list and
// its repository's [[repo]] addition the way auto_approve_skip_authors
// matches: any case, with or without "[bot]". The repository's list adds to
// the watch's for that repository alone; a blank login matches nothing, and
// a repository no watch covers trusts nobody.
func TestAutoApproveTrustsAuthorMatchesTheListedLogins(t *testing.T) {
	cfg := autoApproveEverywhere()
	cfg.Watches[0].AutoApproveTrustedAuthors = []string{"Alice", "helper[bot]"}
	cfg.Repos = []Repo{{Repo: "acme/app", AutoApproveTrustedAuthors: []string{"rev-ann"}}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	wantTrusts(t, cfg, []trustCase{
		{"acme/app", "alice", true}, {"acme/web-site", "ALICE", true}, {"Acme/App", "alice[bot]", true},
		{"acme/app", "helper", true}, {"acme/web-site", "Helper[bot]", true},
		{"acme/app", "rev-ann", true}, {"ACME/app", "Rev-Ann", true}, {"acme/web-site", "rev-ann", false},
		{"acme/app", "bob-rev", false}, {"acme/app", "", false}, {"other/app", "alice", false},
	})
}

// The trust lifts the files gate alone and never an author list: a login
// auto_approve_skip_authors names (on the watch or the repository), one an
// auto_approve_authors that applies leaves out, and one that gets the
// strict review (outside a team_authors that applies) is not trusted, so
// magnum never approves such a PR on its own whatever it changes. The
// trusted list refuses nobody either: AutoApproveRefusesAuthor answers as
// without it.
func TestTheAuthorListsWinOverAutoApproveTrustedAuthors(t *testing.T) {
	cfg := autoApproveEverywhere()
	cfg.Watches[0].AutoApproveTrustedAuthors = []string{"alice", "rev-ann", "bob-rev", "carol"}
	cfg.Watches[0].AutoApproveSkipAuthors = []string{"alice"}
	cfg.Repos = []Repo{
		{Repo: "acme/app", AutoApproveSkipAuthors: []string{"REV-ANN"}},
		{Repo: "acme/web-site", AutoApproveAuthors: []string{"rev-ann", "carol"}, TeamAuthors: []string{"rev-ann"}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	wantTrusts(t, cfg, []trustCase{
		{"acme/app", "alice", false}, {"acme/web-api", "alice", false}, // the watch's skip list
		{"acme/app", "rev-ann", false}, {"acme/web-api", "rev-ann", true}, // the repository's skip list, there alone
		{"acme/web-site", "bob-rev", false}, {"acme/app", "bob-rev", true}, // outside the repository's allowlist
		{"acme/web-site", "carol", false}, {"acme/web-api", "carol", true}, // outside the repository's team: the strict review
		{"acme/web-site", "rev-ann", true},
	})
	before := map[string]bool{}
	for _, login := range []string{"alice", "rev-ann", "bob-rev", "carol", "bob"} {
		for _, repo := range []string{"acme/app", "acme/web-site", "acme/web-api"} {
			before[repo+"|"+login] = cfg.AutoApproveRefusesAuthor(repo, login)
		}
	}
	cfg.Watches[0].AutoApproveTrustedAuthors = nil
	for key, refused := range before {
		repo, login, _ := strings.Cut(key, "|")
		if got := cfg.AutoApproveRefusesAuthor(repo, login); got != refused {
			t.Errorf("AutoApproveRefusesAuthor(%q, %q) = %v with the trusted list, %v without it", repo, login, refused, got)
		}
	}
}

// auto_approve_trusted_authors lists GitHub logins on a [[watch]] and a
// [[repo]] block, validated as auto_approve_skip_authors is: an empty entry
// or one with whitespace in it is refused, naming the block; logins that
// differ only in case or "[bot]" are one login, not an error
// (TestAnAppPrefixedLoginIsRefused refuses an App's URL form).
func TestAutoApproveTrustedAuthorsRefusesAnEmptyOrSpacedLogin(t *testing.T) {
	for _, bad := range []string{"", " ", "al ice", " alice", "alice\t"} {
		cfg := autoApproveEverywhere()
		cfg.Watches[0].AutoApproveTrustedAuthors = []string{"alice", bad}
		wantError(t, cfg.Validate(), fmt.Sprintf("watch acme: auto_approve_trusted_authors entry %q must be a GitHub login", bad))

		cfg = autoApproveEverywhere()
		cfg.Repos = []Repo{{Repo: "acme/app", AutoApproveTrustedAuthors: []string{bad}}}
		wantError(t, cfg.Validate(), fmt.Sprintf("repo acme/app: auto_approve_trusted_authors entry %q must be a GitHub login", bad))
	}
	cfg := autoApproveEverywhere()
	cfg.Watches[0].AutoApproveTrustedAuthors = []string{"alice", "Alice", "alice[bot]", "rev-ann"}
	cfg.Repos = []Repo{{Repo: "acme/app", AutoApproveTrustedAuthors: []string{"bob-rev", "BOB-REV"}}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("logins that differ in case or [bot]: %v", err)
	}
}

// auto_approve_trusted_authors is not a per-PR worktree key: a [[repo]]
// block for a repository with a [[pool]] may set it, and it decides there.
func TestAPooledRepositoryMaySetAutoApproveTrustedAuthors(t *testing.T) {
	cfg := validPipelineConfig()
	cfg.Watches = []Watch{{Owner: "example", Include: []string{"*"}, Identity: "z", PollIdentity: "z", AutoApprove: []string{"*"}, AutoApproveAs: "z"}}
	cfg.Pools = []Pool{{Repo: "example/big", MainClone: "/p/big", SlotName: "r{n}", SlotPath: "/p/big.r{n}", Max: 1}}
	cfg.Repos = []Repo{{Repo: "example/big", AutoApproveTrustedAuthors: []string{"alice"}}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a [[repo]] for a pooled repository with auto_approve_trusted_authors: %v", err)
	}
	wantTrusts(t, cfg, []trustCase{{"example/big", "alice", true}, {"example/big", "bob-rev", false}})
}

// The lists load from the user's config.toml, on a [[watch]] and a [[repo]].
func TestAutoApproveTrustedAuthorsLoads(t *testing.T) {
	cfg := mustLoad(t, map[string]string{"config.toml": minimalConfig + `auto_approve = ["*"]
auto_approve_as = "z"
auto_approve_trusted_authors = ["alice"]
[[repo]]
repo = "acme/app"
auto_approve_trusted_authors = ["rev-ann"]
`})
	if got := cfg.Watches[0].AutoApproveTrustedAuthors; len(got) != 1 || got[0] != "alice" {
		t.Fatalf("watch auto_approve_trusted_authors = %q", got)
	}
	wantTrusts(t, cfg, []trustCase{
		{"acme/app", "rev-ann", true}, {"acme/app", "alice", true}, {"acme/web", "alice", true}, {"acme/web", "rev-ann", false},
	})
}
