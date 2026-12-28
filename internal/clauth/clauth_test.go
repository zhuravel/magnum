package clauth

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
)

var now = time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

// profile is one account of `clauth status --json`, with a fresh reading of a week's window used by used percent.
func profile(name, harness string, used float64, more string) string {
	return fmt.Sprintf(`{"name":%q,"harness":%q,"auth_status":"ok","stale":false,"fetch_status":"Fresh","fetched_at":"2026-12-28T09:59:00Z",
		"windows":[{"label":"5h","utilization_pct":1.5,"resets_at":"2026-12-28T12:00:00Z"},{"label":"7d","utilization_pct":%g,"resets_at":"2026-12-30T10:00:00Z"}],
		"email":"nobody@example.com"%s}`, name, harness, used, more)
}

func statusOf(t *testing.T, profiles ...string) Status {
	t.Helper()
	s, err := parse([]byte(`{"schema":2,"profiles":[` + strings.Join(profiles, ",") + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAChoiceHasTheAccountsWithRoomTheLeastUsedFirst(t *testing.T) {
	c := statusOf(t,
		profile("work", "claude", 99, `,"active":true`),
		profile("spare", "claude", 20, ""), profile("other", "claude", 2.4, ""), profile("a-same", "claude", 20, ""),
		profile("off", "claude", 0, `,"disabled":true`), profile("chat", "codex", 0, ""),
	).Choice("claude", now)
	want := Choice{Active: "work", Usable: []Account{{"other", "7d", 2.4}, {"a-same", "7d", 20}, {"spare", "7d", 20}}}
	if !reflect.DeepEqual(c, want) {
		t.Errorf("the choice is %+v, want %+v", c, want)
	}
}

// Nothing that is not known to have room gets a button, and each is counted for what it is.
func TestAnAccountWithoutAProvenRoomIsOnlyCounted(t *testing.T) {
	used := func(windows string, more string) string {
		return `{"name":"spare","harness":"claude","auth_status":"ok","fetch_status":"Fresh","fetched_at":"2026-12-28T09:59:00Z","windows":[` + windows + `]` + more + `}`
	}
	free := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		profile string
		want    Choice
	}{
		"stale":            {profile("spare", "claude", 2, `,"stale":true`), Choice{Unknown: 1}},
		"a bad login":      {strings.Replace(profile("spare", "claude", 2, ""), `"ok"`, `"expired"`, 1), Choice{Unknown: 1}},
		"never read":       {strings.Replace(profile("spare", "claude", 2, ""), `"2026-12-28T09:59:00Z"`, `null`, 1), Choice{Unknown: 1}},
		"cached long ago":  {strings.NewReplacer("Fresh", "Cached", "09:59:00", "09:54:59").Replace(profile("spare", "claude", 2, "")), Choice{Unknown: 1}},
		"cached just now":  {strings.NewReplacer("Fresh", "Cached", "09:59:00", "09:55:00").Replace(profile("spare", "claude", 2, "")), Choice{Usable: []Account{{"spare", "7d", 2}}}},
		"a refused key":    {strings.Replace(profile("spare", "claude", 2, ""), "Fresh", "AuthExpired", 1), Choice{Unknown: 1}},
		"no window":        {used("", ""), Choice{Unknown: 1}},
		"at 95":            {used(`{"label":"5h","utilization_pct":95,"resets_at":"2026-12-29T00:00:00Z"},{"label":"7d","utilization_pct":3}`, ""), Choice{UsedUp: 1, FreeAt: free}},
		"no reset":         {used(`{"label":"7d","utilization_pct":100}`, ""), Choice{UsedUp: 1}},
		"two windows":      {used(`{"label":"5h","utilization_pct":100,"resets_at":"2026-12-28T12:00:00Z"},{"label":"7d","utilization_pct":100,"resets_at":"2026-12-29T00:00:00Z"}`, ""), Choice{UsedUp: 1, FreeAt: free}},
		"no credit":        {used(`{"label":"7d","utilization_pct":1}`, `,"credit_capped":true`), Choice{UsedUp: 1}},
		"stale and full":   {used(`{"label":"7d","utilization_pct":96,"resets_at":"2026-12-29T00:00:00Z"}`, `,"stale":true`), Choice{UsedUp: 1, FreeAt: free}},
		"a reset since":    {used(`{"label":"7d","utilization_pct":96,"resets_at":"2026-12-28T09:00:00Z"}`, `,"stale":true`), Choice{Unknown: 1}},
		"a name to refuse": {profile("alice@example.com", "claude", 2, ""), Choice{Unnamed: 1}},
	} {
		if got := statusOf(t, c.profile).Choice("claude", now); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

func TestANameThatLooksLikeAnOptionOrNamesTwoAccountsIsNeverShownOrPassedOn(t *testing.T) {
	for _, name := range []string{"work", "Work_2", "a.b-c", ".x", strings.Repeat("a", 40)} {
		if !Name(name) {
			t.Errorf("%q is refused", name)
		}
	}
	run := &execx.Fake{}
	for _, name := range []string{"", "-h", "--all", "a b", "a\n", "alice@example.com", "é", "a/b", "$(x)", strings.Repeat("a", 41)} {
		if Name(name) {
			t.Errorf("%q is taken", name)
		}
		if err := (CLI{run}).Switch(t.Context(), name); err == nil {
			t.Errorf("a switch to %q is no error", name)
		}
	}
	if len(run.Calls) != 0 {
		t.Errorf("clauth ran: %+v", run.Calls)
	}

	// clauth finds a name without its case, and a Claude account before a Codex one.
	c := statusOf(t, profile("spare", "codex", 2, ""), profile("Spare", "claude", 2, ""), profile("alice@example.com", "codex", 99, `,"active":true`)).Choice("codex", now)
	if len(c.Usable) != 0 || c.Unnamed != 1 {
		t.Errorf("a name of two accounts gives %+v", c)
	}
	if c.Active == "" || Name(c.Active) || strings.Contains(c.Active, "alice") || Words(c.Active) != "another account" {
		t.Errorf("the active account that is not shown is %q (%s)", c.Active, Words(c.Active))
	}
	if Words("work") != "“work”" {
		t.Errorf("an account is named %s", Words("work"))
	}
}

func TestASwitchPassesOneNameAndSaysNoToEveryQuestion(t *testing.T) {
	run := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"clauth", "switch", "spare"}}}}
	if err := (CLI{run}).Switch(t.Context(), "spare"); err != nil {
		t.Fatal(err)
	}
	if len(run.Calls) != 1 || !reflect.DeepEqual(run.Calls[0].Args, []string{"switch", "spare"}) || !run.Calls[0].Mutates {
		t.Fatalf("clauth ran as %+v", run.Calls)
	}
	in := string(run.Calls[0].Stdin)
	if !strings.HasPrefix(in, "n\nn\n") || strings.Trim(in, "n\n") != "" || strings.Contains(in, "\n\n") {
		t.Errorf("the answers are %q", in)
	}
}

func TestNoErrorHoldsWhatClauthPrinted(t *testing.T) {
	failed := execx.Result{Code: 3, Stderr: []byte("no profile alice@example.com")}
	cli := CLI{&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"clauth"}, Result: failed}}}}
	_, err := cli.Status(t.Context())
	for _, err := range []error{err, cli.Switch(t.Context(), "spare")} {
		if err == nil || strings.Contains(err.Error(), "alice") || !strings.Contains(err.Error(), "exit status 3") {
			t.Errorf("the error is %v", err)
		}
	}
	for text, words := range map[string]string{`{"schema":3,"profiles":[]}`: "schema 3", `{"profiles":[]}`: "schema 0", `alice@example.com`: "not the JSON",
		`{"schema":2,"profiles":"alice@example.com"}`: "not the JSON"} {
		cli := CLI{&execx.Fake{Rules: []execx.Rule{{Prefix: []string{"clauth", "status", "--json", "--all"}, Result: execx.Result{Stdout: []byte(text)}}}}}
		if _, err := cli.Status(context.Background()); err == nil || !strings.Contains(err.Error(), words) || strings.Contains(err.Error(), "alice") {
			t.Errorf("%s gives %v", text, err)
		}
	}
}
