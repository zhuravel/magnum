package runtime

import (
	"slices"
	"sync"
	"testing"

	"github.com/zhuravel/magnum/internal/store"
)

// A role without an identity of its own acts as you. On a server, where
// gh's default login is empty, its pane gets the gh config dir of its
// repository owner's gh identity (Deps.OperatorEnv) with the GitHub tokens
// blank, over a GH_CONFIG_DIR the copy's env names; the liaison's pane
// too. Without such an identity the pane env is the copy's, as before.
func TestARoleWithoutAnIdentityActsAsTheOwnersGhIdentity(t *testing.T) {
	g := newRig(t)
	var mu sync.Mutex
	var asked []string
	g.operatorEnv = func(repo string) map[string]string {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, repo)
		return map[string]string{"GH_CONFIG_DIR": "/gh/talkable", "GH_HOST": "github.com", "GH_TOKEN": "", "GITHUB_TOKEN": ""}
	}
	g.copyEnv = map[string]string{"RAILS_ENV": "development", "GH_CONFIG_DIR": "/elsewhere"}
	g.restart()
	asOwner := func(who string, env map[string]string) {
		t.Helper()
		if env["GH_CONFIG_DIR"] != "/gh/talkable" || env["GH_HOST"] != "github.com" {
			t.Errorf("%s pane env %v, want the owner's gh config dir and GH_HOST", who, env)
		}
		for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
			if v, ok := env[k]; !ok || v != "" {
				t.Errorf("%s pane env %s = %q (set %v), want it blank", who, k, v, ok)
			}
		}
	}

	g.launch("fx-repro", "fx-history")
	for _, role := range []string{"fx-repro", "fx-history"} {
		asOwner(role, g.session(role).Env)
	}
	asOwner("herdr's", g.h.creates[0].Env)
	g.talk()
	asOwner("the liaison's", g.liaisonSession().Env)
	mu.Lock()
	if !slices.Contains(asked, "talkable/talkable") {
		t.Errorf("OperatorEnv was asked for %q, want the task's repository", asked)
	}
	mu.Unlock()

	for name, op := range map[string]func(string) map[string]string{
		"no OperatorEnv":       nil,
		"no gh identity's dir": func(string) map[string]string { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			g.operatorEnv = op
			g.copyEnv = map[string]string{"RAILS_ENV": "development", "GH_CONFIG_DIR": "/elsewhere"}
			g.restart()
			g.launch("fx-repro")
			g.talk()
			for who, s := range map[string]store.Session{"fx-repro": g.session("fx-repro"), "the liaison": g.liaisonSession()} {
				if _, ok := s.Env["GH_TOKEN"]; ok {
					t.Errorf("%s pane env %v sets GH_TOKEN, want the env as before", who, s.Env)
				}
			}
			if dir := g.session("fx-repro").Env["GH_CONFIG_DIR"]; dir != "/elsewhere" {
				t.Errorf("fx-repro's GH_CONFIG_DIR = %q, want the copy's, as before", dir)
			}
		})
	}
}
