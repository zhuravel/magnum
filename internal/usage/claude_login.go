package usage

// Claude Code's login. Its credentials (the macOS Keychain item, or
// .credentials.json on Linux, which clauth also keeps on macOS as a symlink
// to a profile's file) hold tokens alone, which Claude Code rotates at each
// refresh, and no account: a fingerprint of them would change every few
// hours with the same account. The account is in .claude.json's
// oauthAccount (accountUuid and organizationUuid), on both systems, so
// ClaudeLogin tells logins apart by a fingerprint of those two ids and never
// reads a token. clauth's switch empties oauthAccount, and the next Claude
// Code process that starts fills it with the new account's: until then the
// file names no account (ErrNoClaudeLogin), which changes nothing.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// ErrNoClaudeLogin means .claude.json is absent or names no account.
var ErrNoClaudeLogin = errors.New("usage: no Claude account in .claude.json")

// maxClaudeJSONBytes bounds the read of .claude.json, which keeps every
// project's settings (half a MB is common).
const maxClaudeJSONBytes = 64 << 20

// claudeFile is all of .claude.json that is decoded: the account's ids.
type claudeFile struct {
	OAuthAccount *struct {
		AccountUUID      string `json:"accountUuid"`
		OrganizationUUID string `json:"organizationUuid"`
	} `json:"oauthAccount"`
}

// ClaudeLogin is ClaudeLoginIn of the daemon's $CLAUDE_CONFIG_DIR and home.
func ClaudeLogin() (Login, error) {
	return ClaudeLoginIn(os.Getenv("CLAUDE_CONFIG_DIR"), "")
}

// ClaudeLoginIn reads the account of Claude Code's login: configDir is
// $CLAUDE_CONFIG_DIR, whose .claude.json and .credentials.json it reads, or
// "" for Claude Code's defaults under home (~/.claude.json and
// ~/.claude/.credentials.json; home "" = the user's). The fingerprint is the
// first 12 hex digits of the sha256 of accountUuid and organizationUuid.
// ChangedAt is when .credentials.json last changed as a symlink (clauth's
// switch repoints it), else zero: the file itself and .claude.json change
// at every refresh and every start. It returns ErrNoClaudeLogin for no
// .claude.json and one without an account; a file that is not JSON is an
// error that quotes nothing of it.
func ClaudeLoginIn(configDir, home string) (Login, error) {
	conf, creds := filepath.Join(configDir, ".claude.json"), filepath.Join(configDir, ".credentials.json")
	if configDir == "" {
		if home == "" {
			h, err := os.UserHomeDir()
			if err != nil {
				return Login{}, fmt.Errorf("usage: home: %w", err)
			}
			home = h
		}
		conf, creds = filepath.Join(home, ".claude.json"), filepath.Join(home, ".claude", ".credentials.json")
	}
	f, err := os.Open(conf)
	if errors.Is(err, fs.ErrNotExist) {
		return Login{}, ErrNoClaudeLogin
	}
	if err != nil {
		return Login{}, fmt.Errorf("usage: open %s: %w", conf, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxClaudeJSONBytes))
	if err != nil {
		return Login{}, fmt.Errorf("usage: read %s: %w", conf, err)
	}
	var c claudeFile
	if json.Unmarshal(b, &c) != nil {
		return Login{}, fmt.Errorf("usage: %s is not the JSON Claude Code writes", conf) // the decoder's error may quote the file
	}
	if c.OAuthAccount == nil || c.OAuthAccount.AccountUUID == "" {
		return Login{}, ErrNoClaudeLogin
	}
	l := Login{Fingerprint: fingerprint(c.OAuthAccount.AccountUUID + "/" + cmp.Or(c.OAuthAccount.OrganizationUUID, "-"))}
	if st, err := os.Lstat(creds); err == nil && st.Mode()&fs.ModeSymlink != 0 {
		l.ChangedAt = st.ModTime()
	}
	return l, nil
}
