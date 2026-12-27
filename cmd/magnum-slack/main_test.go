package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/slackbridge"
)

// token builds a token-shaped string, so that no file holds one.
func token(kind string) string {
	return strings.Join([]string{kind, "1", "for", "the", "tests", "0123456789"}, "-")
}

type fixture struct {
	dir string
	env map[string]string
	d   deps
}

func write(t *testing.T, path, s string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
}

func setup(t *testing.T, slack http.HandlerFunc) *fixture {
	t.Helper()
	srv := httptest.NewServer(slack)
	t.Cleanup(srv.Close)
	f := &fixture{dir: t.TempDir(), env: map[string]string{}}
	f.d = deps{api: srv.URL + "/api/", owner: os.Getuid(), peer: func(int, string) (slackbridge.PeerCheck, error) { return nil, nil }}
	creds := filepath.Join(f.dir, "creds")
	for _, d := range []string{creds, filepath.Join(f.dir, "state"), filepath.Join(f.dir, "health")} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.env["CREDENTIALS_DIRECTORY"] = creds
	write(t, filepath.Join(creds, slackbridge.BotCredential), token("xoxb"), 0o600)
	write(t, filepath.Join(creds, slackbridge.AppCredential), token("xapp"), 0o600)
	raw, err := json.Marshal(slackbridge.Config{
		Socket: filepath.Join(f.dir, "s"), ServeUID: 990, ServeCgroup: "/system.slice/magnum-buttons.service", Team: "T0EXAMPLE", User: "U0EXAMPLE", Channel: "C0EXAMPLE",
		StateDir: filepath.Join(f.dir, "state"), HealthFile: filepath.Join(f.dir, "health", "health.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	write(t, f.config(), string(raw), 0o600)
	return f
}

func (f *fixture) config() string { return filepath.Join(f.dir, "config.json") }

func (f *fixture) run(t *testing.T, ctx context.Context, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(ctx, args, func(k string) string { return f.env[k] }, &out, &errOut, f.d)
	for _, s := range []string{token("xoxb"), token("xapp")} {
		if strings.Contains(out.String()+errOut.String(), s) {
			t.Error("a token was printed")
		}
	}
	return code, out.String(), errOut.String()
}

func auth(ok bool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-OAuth-Scopes", "chat:write")
		if !ok {
			_, _ = w.Write([]byte(`{"ok":false,"error":"token_revoked"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"url":"https://hidden.slack.com/","team":"Hidden Team","team_id":"T0EXAMPLE","user_id":"U0BOT"}`))
	}
}

func TestWhoamiPrintsOneLineAndNeedsTheBotTokenAlone(t *testing.T) {
	t.Parallel()
	f := setup(t, auth(true))
	for _, p := range []string{f.config(), filepath.Join(f.env["CREDENTIALS_DIRECTORY"], slackbridge.AppCredential)} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := f.run(t, t.Context(), "whoami", "--json")
	want := `{"v":1,"team_id":"T0EXAMPLE","bot_user_id":"U0BOT","scopes":["chat:write"]}` + "\n"
	if code != 0 || out != want || errOut != "" {
		t.Fatalf("exit %d, %q, %q", code, out, errOut)
	}
}

func TestWhoamiOfARefusedTokenPrintsSlacksCodeAlone(t *testing.T) {
	t.Parallel()
	code, out, errOut := setup(t, auth(false)).run(t, t.Context(), "whoami", "--json")
	if code != exitRefused || out != "" || errOut != "token_revoked\n" {
		t.Fatalf("exit %d, %q, %q", code, out, errOut)
	}
}

func TestEachReasonNotToStartHasItsStatus(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		want   int
		change func(t *testing.T, f *fixture)
		args   []string
	}{
		"no command":        {exitUsage, nil, []string{}},
		"another command":   {exitUsage, nil, []string{"set-token"}},
		"an extra argument": {exitUsage, nil, []string{"run", "-config", "x", "y"}},
		"whoami in words":   {exitUsage, nil, []string{"whoami"}},
		"hello, no channel": {exitUsage, nil, []string{"hello", "--json"}},
		"hello in words":    {exitUsage, nil, []string{"hello", "--channel", "magnum"}},
		"hello, a bad name": {exitUsage, nil, []string{"hello", "--channel", "@alice", "--json"}},
		"no config":         {exitOff, func(_ *testing.T, f *fixture) { _ = os.Remove(f.config()) }, nil},
		"no credentials":    {exitOff, func(_ *testing.T, f *fixture) { delete(f.env, "CREDENTIALS_DIRECTORY") }, nil},
		"no app token": {exitOff, func(_ *testing.T, f *fixture) {
			_ = os.Remove(filepath.Join(f.env["CREDENTIALS_DIRECTORY"], slackbridge.AppCredential))
		}, nil},
		"a broken config": {exitConfig, func(t *testing.T, f *fixture) { t.Helper(); write(t, f.config(), "{}", 0o600) }, nil},
		"no health folder": {exitHealth, func(_ *testing.T, f *fixture) {
			_ = os.RemoveAll(filepath.Join(f.dir, "health"))
		}, nil},
		"no state folder": {exitState, func(_ *testing.T, f *fixture) { _ = os.RemoveAll(filepath.Join(f.dir, "state")) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := setup(t, auth(true))
			if c.change != nil {
				c.change(t, f)
			}
			args := c.args
			if args == nil {
				args = []string{"run", "-config", f.config()}
			}
			code, out, errOut := f.run(t, t.Context(), args...)
			if code != c.want || out != "" || errOut == "" {
				t.Errorf("exit %d, want %d: %q %q", code, c.want, out, errOut)
			}
		})
	}
}

func TestTheSignalEndsARunCleanly(t *testing.T) {
	t.Parallel()
	f := setup(t, auth(true))
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if code, _, errOut := f.run(t, ctx, "run", "-config", f.config()); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
}

func TestVersionNamesTheCommit(t *testing.T) {
	t.Parallel()
	for _, arg := range []string{"--version", "version"} {
		code, out, _ := setup(t, auth(true)).run(t, t.Context(), arg)
		if code != 0 || !strings.HasPrefix(out, "magnum-slack ") || !strings.Contains(out, "commit ") {
			t.Errorf("%s: exit %d, %q", arg, code, out)
		}
	}
}

func TestHelloPrintsTheChannelsIDAndNeedsTheBotTokenAlone(t *testing.T) {
	t.Parallel()
	f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"channel":"C0EXAMPLE","ts":"1700000000.000100"}`))
	})
	for _, p := range []string{f.config(), filepath.Join(f.env["CREDENTIALS_DIRECTORY"], slackbridge.AppCredential)} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	code, out, errOut := f.run(t, t.Context(), "hello", "--channel", "#magnum-page", "--json")
	if code != 0 || out != `{"v":1,"channel_id":"C0EXAMPLE","ts":"1700000000.000100"}`+"\n" || errOut != "" {
		t.Fatalf("exit %d, %q, %q", code, out, errOut)
	}
}

func TestHelloSaysWhatToDoAboutAChannelItCannotReach(t *testing.T) {
	t.Parallel()
	for code, c := range map[string]struct {
		exit  int
		words string
	}{
		"channel_not_found": {exitChannel, "the channel's id"},
		"not_in_channel":    {exitChannel, "invite the app"},
		"token_revoked":     {exitRefused, "token_revoked"},
		"internal_error":    {exitFailed, "look in the channel"}, // a part of the call may have worked
	} {
		f := setup(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"ok":false,"error":"` + code + `"}`))
		})
		exit, out, errOut := f.run(t, t.Context(), "hello", "--channel", "magnum", "--json")
		if exit != c.exit || out != "" || !strings.Contains(errOut, c.words) {
			t.Errorf("%s: exit %d, %q, %q", code, exit, out, errOut)
		}
	}
}
