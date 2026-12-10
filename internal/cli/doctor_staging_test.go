package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// signInChecks are the answers of a fake sign-in check, by env name, and the
// envs it was asked about, in the order of the asks.
type signInChecks struct {
	mu    sync.Mutex
	asked []string
	exits map[string]int
	lines map[string]string
	errs  map[string]error
}

func (s *signInChecks) check(_ context.Context, _ *config.Config, env config.FactoryStaging) (int, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, env.Name)
	return s.exits[env.Name], s.lines[env.Name], s.errs[env.Name]
}

// signInRepos are two [[factory.repo]]s with staging envs: talkable/app has
// bastion and void with QA on, bart with no QA and stage with a QA but no
// sign_in (QA off, by the config's own rule); example/shop has one env with
// QA on its own sign-in; example/web has none.
func signInRepos() []config.FactoryRepo {
	on := func(name string) config.FactoryStaging {
		return config.FactoryStaging{Name: name, URL: "https://" + name + ".example.com", QA: "qa-" + name, SignIn: []string{"/opt/qa/sign-in-" + name, "--staff"}}
	}
	return []config.FactoryRepo{
		{Repo: "talkable/app", Staging: []config.FactoryStaging{
			on("bastion"), on("void"),
			{Name: "bart", URL: "https://bart.example.com", SignIn: []string{"/opt/qa/sign-in-bart"}},
			{Name: "stage", URL: "https://stage.example.com", QA: "qa-stage"},
		}},
		{Repo: "example/shop", Staging: []config.FactoryStaging{on("preview")}},
		{Repo: "example/web"},
	}
}

func signInCheckNames(cs []doctorCheck) map[string]doctorCheck {
	m := map[string]doctorCheck{}
	for _, c := range cs {
		if strings.HasPrefix(c.Name, "staging sign-in") {
			m[c.Name] = c
		}
	}
	return m
}

// Doctor runs the sign-in program of each staging env whose QA is on once in
// its check mode, so the program itself can say that a Keychain entry is
// missing (the config never says where the secret lives): one check per env
// of each [[factory.repo]], a PASS on exit 0, a FAIL otherwise, naming the
// repository, the env, the exit status and the first line the program
// printed. An env with QA off gets none.
func TestDoctorRunsEachQAOnSignInInItsCheckMode(t *testing.T) {
	storetest.Serial(t) // swaps doctorSignInCheck
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Factory.Repos = signInRepos()
	d.Config = &cfg
	fake := &signInChecks{
		exits: map[string]int{"bastion": 1},
		lines: map[string]string{"bastion": "no keychain entry talkable-qa-bastion-staff"},
	}
	old := doctorSignInCheck
	doctorSignInCheck = fake.check
	t.Cleanup(func() { doctorSignInCheck = old })

	m := signInCheckNames(doctorRun(context.Background(), d))
	if len(m) != 3 {
		t.Fatalf("sign-in checks = %+v, want one each for bastion and void of talkable/app and preview of example/shop", m)
	}
	slices.Sort(fake.asked)
	if want := []string{"bastion", "preview", "void"}; !slices.Equal(fake.asked, want) {
		t.Fatalf("the sign-in check ran for %v, want %v: none for an env with QA off", fake.asked, want)
	}
	bastion := m["staging sign-in talkable/app bastion"]
	if bastion.Status != doctorFail ||
		bastion.Detail != "talkable/app bastion: sign_in --check exited 1: no keychain entry talkable-qa-bastion-staff" ||
		bastion.Fix == "" {
		t.Fatalf("bastion, exit 1 = %+v, want a FAIL naming the repository, the env, the exit status and the line, with a fix", bastion)
	}
	for _, name := range []string{"staging sign-in talkable/app void", "staging sign-in example/shop preview"} {
		if c := m[name]; c.Status != doctorPass || !strings.HasPrefix(c.Detail, strings.TrimPrefix(name, "staging sign-in ")+": sign_in --check exited 0") {
			t.Fatalf("%s, exit 0 = %+v, want a PASS", name, c)
		}
	}
	for _, c := range m {
		if strings.Contains(c.Detail+c.Fix, "/opt/qa/") {
			t.Fatalf("%+v names the sign_in program's path", c)
		}
	}
}

// A sign-in program that does not start or runs past its cap fails the
// check with the words of the error, and a program that exits non-zero with
// nothing printed says so.
func TestDoctorFailsASignInCheckThatDoesNotRun(t *testing.T) {
	storetest.Serial(t)
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Factory.Repos = signInRepos()
	d.Config = &cfg
	fake := &signInChecks{
		exits: map[string]int{"void": 2},
		errs: map[string]error{
			"bastion": errors.New("did not start (no such file or directory)"),
			"preview": errors.New("ran past 10s and was stopped"),
		},
	}
	old := doctorSignInCheck
	doctorSignInCheck = fake.check
	t.Cleanup(func() { doctorSignInCheck = old })

	m := signInCheckNames(doctorRun(context.Background(), d))
	for name, want := range map[string]string{
		"staging sign-in talkable/app bastion": "talkable/app bastion: sign_in --check did not start (no such file or directory)",
		"staging sign-in example/shop preview": "example/shop preview: sign_in --check ran past 10s and was stopped",
		"staging sign-in talkable/app void":    "talkable/app void: sign_in --check exited 2 and printed no line",
	} {
		if c := m[name]; c.Status != doctorFail || c.Detail != want || c.Fix == "" {
			t.Fatalf("%s = %+v, want a FAIL saying %q, with a fix", name, c, want)
		}
	}
}

// With no staging env whose QA is on, doctor says so in one SKIP and runs
// nothing.
func TestDoctorSkipsTheSignInCheckWhenNoEnvHasQAOn(t *testing.T) {
	storetest.Serial(t)
	_, d, _, _ := doctorFixture(t)
	cfg := *d.Config
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "talkable/app", Staging: []config.FactoryStaging{{Name: "bart", URL: "https://bart.example.com"}}}}
	d.Config = &cfg
	fake := &signInChecks{}
	old := doctorSignInCheck
	doctorSignInCheck = fake.check
	t.Cleanup(func() { doctorSignInCheck = old })

	cs := doctorQASignIn(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorSkip || !strings.Contains(cs[0].Detail, "no staging env has QA on") || len(fake.asked) != 0 {
		t.Fatalf("checks = %+v, asked %v; want one SKIP that runs nothing", cs, fake.asked)
	}
}
