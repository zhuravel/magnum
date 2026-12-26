package slots

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRubyPin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		files  map[string]string
		want   RubyPinned
		pinned bool
	}{
		{"none", nil, RubyPinned{}, false},
		{"ruby-version", map[string]string{".ruby-version": "3.3.4\n"}, RubyPinned{".ruby-version", "3.3.4"}, true},
		{"ruby-version prefixed", map[string]string{".ruby-version": "ruby-3.3.4\n"}, RubyPinned{".ruby-version", "3.3.4"}, true},
		{"ruby-version minor", map[string]string{".ruby-version": "3.3"}, RubyPinned{".ruby-version", "3.3"}, true},
		{"ruby-version garbage", map[string]string{".ruby-version": "$(curl evil)\n"}, RubyPinned{".ruby-version", ""}, true},
		{"mise string", map[string]string{".mise.toml": "[tools]\nruby = \"3.3.5\"\nnode = \"22\"\n"}, RubyPinned{".mise.toml", "3.3.5"}, true},
		{"mise list", map[string]string{".mise.toml": "[tools]\nruby = [\"3.4.1\", \"3.3\"]\n"}, RubyPinned{".mise.toml", "3.4.1"}, true},
		{"mise table", map[string]string{".mise.toml": "[tools]\nruby = { version = \"3.3.6\" }\n"}, RubyPinned{".mise.toml", "3.3.6"}, true},
		{"mise latest", map[string]string{".mise.toml": "[tools]\nruby = \"latest\"\n"}, RubyPinned{".mise.toml", ""}, true},
		{"mise wins over ruby-version", map[string]string{".mise.toml": "[tools]\nruby = \"3.4.1\"\n", ".ruby-version": "3.3.4"}, RubyPinned{".mise.toml", "3.4.1"}, true},
		{"mise without ruby", map[string]string{".mise.toml": "[tools]\nnode = \"22\"\n", ".ruby-version": "3.3.4"}, RubyPinned{".ruby-version", "3.3.4"}, true},
		{"mise broken", map[string]string{".mise.toml": "[tools\n", ".ruby-version": "3.3.4"}, RubyPinned{".ruby-version", "3.3.4"}, true},
		{"undotted mise", map[string]string{"mise.toml": "[tools]\nruby = \"3.4.2\"\n"}, RubyPinned{"mise.toml", "3.4.2"}, true},
		{"undotted mise wins over ruby-version", map[string]string{"mise.toml": "[tools]\nruby = \"3.4.2\"\n", ".ruby-version": "3.3.4"}, RubyPinned{"mise.toml", "3.4.2"}, true},
		{"undotted mise without ruby", map[string]string{"mise.toml": "[tools]\nnode = \"22\"\n", ".ruby-version": "3.3.4"}, RubyPinned{".ruby-version", "3.3.4"}, true},
		{"dotted mise wins over undotted", map[string]string{".mise.toml": "[tools]\nruby = \"3.4.1\"\n", "mise.toml": "[tools]\nruby = \"3.3.6\"\n"}, RubyPinned{".mise.toml", "3.4.1"}, true},
		{"dotted mise without ruby", map[string]string{".mise.toml": "[tools]\nnode = \"22\"\n", "mise.toml": "[tools]\nruby = \"3.3.6\"\n", ".ruby-version": "3.3.4"}, RubyPinned{"mise.toml", "3.3.6"}, true},
		// A local file overrides every shared one (a pool's mise_tools over an old commit's pin), and its dotted
		// spelling its undotted one.
		{"local mise wins over mise.toml", map[string]string{"mise.local.toml": "[tools]\nruby = \"4\"\n", "mise.toml": "[tools]\nruby = \"4.0.7\"\n"}, RubyPinned{"mise.local.toml", "4"}, true},
		{"local mise wins over dotted mise", map[string]string{"mise.local.toml": "[tools]\nruby = \"4\"\n", ".mise.toml": "[tools]\nruby = \"4.0.7\"\n"}, RubyPinned{"mise.local.toml", "4"}, true},
		{"dotted local mise wins over undotted", map[string]string{".mise.local.toml": "[tools]\nruby = \"4.1\"\n", "mise.local.toml": "[tools]\nruby = \"4\"\n"}, RubyPinned{".mise.local.toml", "4.1"}, true},
		{"local mise without ruby", map[string]string{"mise.local.toml": "[env]\nFAKE_AWS = \"1\"\n[tools]\nnode = \"22\"\n", "mise.toml": "[tools]\nruby = \"4.0.7\"\n"}, RubyPinned{"mise.toml", "4.0.7"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range tc.files {
				writeFile(t, filepath.Join(dir, name), text)
			}
			got, ok := RubyPin(dir)
			if ok != tc.pinned || got != tc.want {
				t.Errorf("RubyPin = %+v, %v; want %+v, %v", got, ok, tc.want, tc.pinned)
			}
		})
	}
}

// The pin files belong to the PR: a symlink pointing out of the checkout
// is not followed.
func TestRubyPinDoesNotFollowSymlinksOutOfTheCheckout(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("3.3.4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(checkout, ".ruby-version")); err != nil {
		t.Fatal(err)
	}
	if got, ok := RubyPin(checkout); ok {
		t.Errorf("RubyPin followed a symlink out of the checkout: %+v", got)
	}
}
