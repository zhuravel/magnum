package cli

import (
	"context"
	"fmt"
	"sync"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory"
)

// doctorSignInCheck runs a staging env's sign-in command once in its check
// mode (factory.CheckSignIn); a seam for tests, which run no program.
var doctorSignInCheck = factory.CheckSignIn

// doctorQASignIn checks, for each staging env of each [[factory.repo]] whose
// QA is on (config.FactoryStaging.QAOn), that its sign-in command finds the
// QA account's secret: it runs the command once with --check as its last
// argument (factory.CheckSignIn: no browser, 10 seconds), since magnum's
// config never says where the secret lives (Keychain, a file, secret-tool),
// only the command knows, and it can name what is missing. Exit 0 passes;
// any other exit status, a command that does not start or one that runs past
// its cap fails, with the first line the command printed, if any. An env
// with QA off gets no check; no env with QA on is a SKIP that runs nothing.
// The envs are checked at once, their checks in the order of the config.
func doctorQASignIn(ctx context.Context, d doctorDeps) []doctorCheck {
	type target struct {
		repo string
		env  config.FactoryStaging
	}
	var targets []target
	for _, r := range d.Config.Factory.Repos {
		for _, s := range r.Staging {
			if s.QAOn() {
				targets = append(targets, target{r.Repo, s})
			}
		}
	}
	if len(targets) == 0 {
		return []doctorCheck{doctorSkipped("staging sign-in", "no staging env has QA on (qa, url and sign_in in a [[factory.repo.staging]])")}
	}
	out := make([]doctorCheck, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Go(func() { out[i] = doctorQASignInEnv(ctx, d.Config, t.repo, t.env) })
	}
	wg.Wait()
	return out
}

// doctorQASignInEnv is the sign-in check of repository repo's staging env.
// What it says holds no secret and no path: the command's first line is its
// own words (redacted by factory.CheckSignIn), the exit status a number.
func doctorQASignInEnv(ctx context.Context, cfg *config.Config, repo string, env config.FactoryStaging) doctorCheck {
	name := "staging sign-in " + repo + " " + env.Name
	who := repo + " " + env.Name + ": sign_in --check "
	exit, line, err := doctorSignInCheck(ctx, cfg, env)
	switch {
	case err != nil:
		return doctorFailed(name, who+err.Error(), "make sign_in of the "+env.Name+" env of "+repo+
			" an absolute program that starts and ends --check within 10 s, then run `magnum doctor` again")
	case exit == 0 && line == "":
		return doctorOK(name, who+"exited 0")
	case exit == 0:
		return doctorOK(name, fmt.Sprintf("%sexited 0: %s", who, line))
	case line == "":
		return doctorFailed(name, fmt.Sprintf("%sexited %d and printed no line", who, exit), signInCheckFix(repo, env))
	}
	return doctorFailed(name, fmt.Sprintf("%sexited %d: %s", who, exit, line), signInCheckFix(repo, env))
}

// signInCheckFix is the fix of a sign-in check that exited non-zero.
func signInCheckFix(repo string, env config.FactoryStaging) string {
	return "put the QA account's secret where the sign_in program of the " + env.Name + " env of " + repo +
		" reads it, then run `magnum doctor` again (the program runs with --check as its last argument)"
}
