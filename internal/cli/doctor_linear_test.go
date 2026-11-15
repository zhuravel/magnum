package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
)

// Doctor checks [linear] without a network call: off is a SKIP; on, the key
// file (it exists, only its owner can open it, it holds a key) passes, or
// warns with the fix, since the factory refuses a Linear key's start and a
// round goes on without the ticket. Only MAGNUM_LIVE_LINEAR=1 asks Linear
// whether it takes the key (viewer { id }), a refusal warning with its
// class, never the answer's body or the key.
func TestDoctorChecksTheLinearKeyFileAndAsksLinearOnlyWhenLive(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "linear.key")
	const apiKey = "lin_api_doctor0123456789"
	if err := os.WriteFile(key, []byte(apiKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(l config.Linear, live, status, body string) (doctorCheck, *execx.Fake) {
		t.Helper()
		fake := &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"curl"}, Result: execx.Result{Stdout: []byte(body + "\n" + status)}}}}
		d := doctorDeps{Config: &config.Config{Linear: l}, Run: fake, Getenv: func(k string) string {
			if k == "MAGNUM_LIVE_LINEAR" {
				return live
			}
			return ""
		}}
		cs := doctorLinear(t.Context(), d)
		if len(cs) != 1 || cs[0].Name != "linear" {
			t.Fatalf("checks = %+v, want one linear check", cs)
		}
		if strings.Contains(cs[0].Detail+cs[0].Fix, apiKey) {
			t.Errorf("the check %+v carries the key", cs[0])
		}
		return cs[0], fake
	}
	on := config.Linear{TokenFile: key}

	c, fake := run(config.Linear{}, "1", "200", "{}")
	if c.Status != doctorSkip || !strings.Contains(c.Detail, "off") || len(fake.Calls) != 0 {
		t.Errorf("off: %+v, curl calls %d", c, len(fake.Calls))
	}
	c, fake = run(on, "", "200", "{}")
	if c.Status != doctorPass || !strings.Contains(c.Detail, "MAGNUM_LIVE_LINEAR=1") || len(fake.Calls) != 0 {
		t.Errorf("on: %+v, curl calls %d: want a pass without a network call", c, len(fake.Calls))
	}
	c, fake = run(on, "1", "200", `{"data":{"viewer":{"id":"u1","name":"Alice Example"}}}`)
	calls := fake.CallsWithPrefix("curl")
	if c.Status != doctorPass || !strings.Contains(c.Detail, "takes") || len(calls) != 1 ||
		!strings.Contains(string(calls[0].Stdin), "viewer { id }") || strings.Contains(c.Detail, "Alice") {
		t.Errorf("live: %+v, curl calls %d", c, len(calls))
	}
	c, _ = run(on, "1", "400", `{"errors":[{"message":"Authentication required, not authenticated","extensions":{"code":"AUTHENTICATION_ERROR"}}]}`)
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "AUTHENTICATION_ERROR") || strings.Contains(c.Detail, "not authenticated") ||
		!strings.Contains(c.Fix, "new personal API key") {
		t.Errorf("live refusal: %+v", c)
	}

	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	c, fake = run(on, "1", "200", "{}")
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "chmod 600") || !strings.Contains(c.Fix, "chmod 600 "+key) || len(fake.Calls) != 0 {
		t.Errorf("open key file: %+v, curl calls %d", c, len(fake.Calls))
	}
	missing := config.Linear{TokenFile: filepath.Join(dir, "missing.key")}
	c, fake = run(missing, "", "200", "{}")
	if c.Status != doctorWarn || !strings.Contains(c.Detail, "does not exist") || !strings.Contains(c.Fix, missing.TokenFile) || len(fake.Calls) != 0 {
		t.Errorf("missing key file: %+v, curl calls %d", c, len(fake.Calls))
	}
}
