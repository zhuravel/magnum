package cli

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
)

// The env of the fixer's identity says why it could not be made: a token
// request with no answer, or a server error, passes (a later try may make
// it), a credential GitHub refuses does not and names its answer, and an
// identity that is not declared is neither.
func TestTheFixersIdentityTellsAnOutageFromARefusal(t *testing.T) {
	t.Parallel()
	keyFile := filepath.Join(t.TempDir(), "fixer-app.pem")
	if err := os.WriteFile(keyFile, commentKey(), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "fixer-app", Kind: "app", Login: "fixer-app[bot]", AppID: 7, InstallationID: 8,
		ClientID: "Iv1.fix", PrivateKeyFile: keyFile}}
	answer := func(status, message string) func(execx.Cmd) (execx.Result, error) {
		return func(execx.Cmd) (execx.Result, error) {
			return execx.Result{Stdout: []byte("HTTP/2.0 " + status + "\nContent-Type: application/json\r\n\r\n" + `{"message":"` + message + `"}`)}, nil
		}
	}
	for name, tc := range map[string]struct {
		mint   func(execx.Cmd) (execx.Result, error)
		passes bool
		words  string
	}{
		"no answer": {func(execx.Cmd) (execx.Result, error) {
			return execx.Result{}, errors.New("dial tcp 192.0.2.1:443: connect: operation timed out")
		}, true, "identity fixer-app: its GitHub env cannot be made now: "},
		"502": {answer("502 Bad Gateway", "Server Error"), true, "identity fixer-app: its GitHub env cannot be made now: "},
		"401": {answer("401 Unauthorized", "Bad credentials"), false, "401 Bad credentials"},
		"403": {answer("403 Forbidden", "This installation has been suspended"), false, "403 This installation has been suspended"},
		"404": {answer("404 Not Found", "Not Found"), false, "404 Not Found"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ids := newFixerIdentities(cfg, paths.Layout{Home: t.TempDir()},
				&execx.Fake{Rules: []execx.Rule{{Prefix: commentMint, Fn: tc.mint}}}, slog.New(slog.DiscardHandler))
			env, err := ids.env("fixer-app")
			if env != nil || err == nil || errors.Is(err, agents.ErrIdentityUnavailable) != tc.passes || !strings.Contains(err.Error(), tc.words) {
				t.Errorf("env = %v, %v; want an error with %q that passes: %v", env, err, tc.words, tc.passes)
			}
		})
	}
	ids := newFixerIdentities(cfg, paths.Layout{Home: t.TempDir()}, &execx.Fake{}, slog.New(slog.DiscardHandler))
	if _, err := ids.env("nobody"); !errors.Is(err, agents.ErrNoIdentity) {
		t.Errorf("env of an undeclared identity = %v, want ErrNoIdentity", err)
	}
}
