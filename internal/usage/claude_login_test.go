package usage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const claudeJSON = `{"numStartups":12,"projects":{"/x":{"allowedTools":[]}},"oauthAccount":{"accountUuid":"acct-uuid-one",` +
	`"emailAddress":"alice@example.com","organizationUuid":"org-uuid-one","displayName":"alice"},"userID":"u-1"}`

const claudeCreds = `{"claudeAiOauth":{"accessToken":"sk-ant-oat-secret","refreshToken":"sk-ant-ort-secret","expiresAt":1}}`

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestClaudeLoginIsTheAccountsFingerprintOnly: the login is a fingerprint
// of .claude.json's account and organization ids, never a token or the
// email: a token refresh (a new .credentials.json) keeps it, another account
// or organization changes it.
func TestClaudeLoginIsTheAccountsFingerprintOnly(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".claude.json"), claudeJSON)
	writeFile(t, filepath.Join(home, ".claude", ".credentials.json"), claudeCreds)
	one, err := ClaudeLoginIn("", home)
	if err != nil {
		t.Fatal(err)
	}
	if one.Fingerprint != fingerprint("acct-uuid-one/org-uuid-one") || !one.ChangedAt.IsZero() {
		t.Fatalf("login = %+v, want the ids' fingerprint and no change time (no symlink)", one)
	}
	for _, secret := range []string{"secret", "alice", "acct", "org"} {
		if strings.Contains(one.Fingerprint, secret) {
			t.Fatalf("fingerprint %q holds %q", one.Fingerprint, secret)
		}
	}
	writeFile(t, filepath.Join(home, ".claude", ".credentials.json"), strings.ReplaceAll(claudeCreds, "secret", "new"))
	if same, err := ClaudeLoginIn("", home); err != nil || same.Fingerprint != one.Fingerprint {
		t.Fatalf("after a token refresh: %+v, %v; want the same fingerprint", same, err)
	}
	writeFile(t, filepath.Join(home, ".claude.json"), strings.Replace(claudeJSON, "acct-uuid-one", "acct-uuid-two", 1))
	if two, err := ClaudeLoginIn("", home); err != nil || two.Fingerprint == one.Fingerprint {
		t.Fatalf("another account: %+v, %v", two, err)
	}
	writeFile(t, filepath.Join(home, ".claude.json"), strings.Replace(claudeJSON, "org-uuid-one", "org-uuid-two", 1))
	if org, err := ClaudeLoginIn("", home); err != nil || org.Fingerprint == one.Fingerprint {
		t.Fatalf("another organization: %+v, %v", org, err)
	}
}

// TestClaudeLoginChangedAtIsTheCredentialsSymlinksSwitch: clauth makes
// .credentials.json a symlink to a profile's file; the link's own change is
// the switch's time. CLAUDE_CONFIG_DIR holds both files.
func TestClaudeLoginChangedAtIsTheCredentialsSymlinksSwitch(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".claude.json"), claudeJSON)
	profile := filepath.Join(t.TempDir(), "credentials.json")
	writeFile(t, profile, claudeCreds)
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(profile, old, old); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Minute)
	if err := os.Symlink(profile, filepath.Join(dir, ".credentials.json")); err != nil {
		t.Fatal(err)
	}
	l, err := ClaudeLoginIn(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if l.ChangedAt.Before(before) {
		t.Fatalf("changed at %v: want the link's own time, after %v, not the profile file's", l.ChangedAt, before)
	}
}

// TestNoClaudeJSONOrNoAccountIsNoLogin: no .claude.json, one whose account
// clauth emptied at a switch, and one without oauthAccount are no login; a
// file that is not JSON is an error that quotes none of it.
func TestNoClaudeJSONOrNoAccountIsNoLogin(t *testing.T) {
	home := t.TempDir()
	if _, err := ClaudeLoginIn("", home); !errors.Is(err, ErrNoClaudeLogin) {
		t.Fatalf("no file: %v", err)
	}
	for _, body := range []string{`{"numStartups":3}`, `{"oauthAccount":null}`, `{"oauthAccount":{"accountUuid":""}}`} {
		writeFile(t, filepath.Join(home, ".claude.json"), body)
		if _, err := ClaudeLoginIn("", home); !errors.Is(err, ErrNoClaudeLogin) {
			t.Errorf("%s: %v", body, err)
		}
	}
	writeFile(t, filepath.Join(home, ".claude.json"), `{"oauthAccount":{"accountUuid":"secret-uuid"`)
	_, err := ClaudeLoginIn("", home)
	if err == nil || errors.Is(err, ErrNoClaudeLogin) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("a torn file: %v", err)
	}
}
