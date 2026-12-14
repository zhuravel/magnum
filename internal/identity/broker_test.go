package identity

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
)

// fakeBroker is a key broker on a Unix socket in a short temporary
// directory (macOS caps a socket path at 104 bytes): it reads one request
// line per connection, records it and writes what answer returns for it.
type fakeBroker struct {
	t      *testing.T
	socket string
	clock  *fakeClock

	mu       sync.Mutex
	conns    int              // connections accepted
	requests []map[string]any // the requests read, in order
	lines    []string         // the raw request lines, newline included
	instance string           // the instance every answer names
	answer   func(req map[string]any) string
	minted   int
}

const (
	testInstanceA = "5f0c2b9e8d7a41c3b6e2f0a1d9c8b7a6"
	testInstanceB = "0123456789abcdef0123456789abcdef"
)

func newFakeBroker(t *testing.T, clock *fakeClock) *fakeBroker {
	t.Helper()
	dir, err := os.MkdirTemp("", "kb") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeBroker{t: t, socket: filepath.Join(dir, "keys.sock"), clock: clock, instance: testInstanceA}
	f.answer = f.ok
	ln, err := net.Listen("unix", f.socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeBroker) serve(conn net.Conn) {
	defer conn.Close()
	f.mu.Lock()
	f.conns++
	f.mu.Unlock()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return
	}
	var req map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSuffix(line, "\n")), &req); err != nil {
		_, _ = conn.Write([]byte(`{"error":"bad_request","why":"not json"}` + "\n"))
		return
	}
	f.mu.Lock()
	f.requests, f.lines = append(f.requests, req), append(f.lines, line)
	answer := f.answer
	f.mu.Unlock()
	if a := answer(req); a != closeWithoutAnswer {
		_, _ = conn.Write([]byte(a + "\n"))
	}
}

// closeWithoutAnswer is an answer that closes the connection without a line.
const closeWithoutAnswer = "<close>"

// ok answers every op as the broker does when all goes well.
func (f *fakeBroker) ok(req map[string]any) string {
	f.mu.Lock()
	inst := f.instance
	f.mu.Unlock()
	switch req["op"] {
	case "hello":
		return fmt.Sprintf(`{"instance":%q,"ok":true}`, inst)
	case "mint":
		f.mu.Lock()
		f.minted++
		n := f.minted
		f.mu.Unlock()
		exp := f.clock.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05Z")
		return fmt.Sprintf(`{"expires_at":%q,"instance":%q,"ok":true,"permissions":{"contents":"read","metadata":"read","pull_requests":"write"},`+
			`"repositories":["example-repo"],"repository_selection":"selected","token":"ghs_testbroker%04dxxxxxxxxxxxxxx"}`, exp, inst, n)
	case "app":
		return fmt.Sprintf(`{"app":{"client_id":"Iv1.kb","id":7,"name":"KB","owner":{"login":"example","type":"Organization"},`+
			`"permissions":{"contents":"read","metadata":"read","pull_requests":"write","actions":"read","checks":"read","statuses":"read"},"slug":"kb-app"},`+
			`"instance":%q,"issuer_matches":true,"ok":true,"policy":{"app":"kb-app","installation_id":8,"permissions":{"contents":"read","pull_requests":"write"},`+
			`"repositories":["example-repo"]}}`, inst)
	case "installation":
		return fmt.Sprintf(`{"installation":{"account":{"login":"example","type":"Organization"},"app_id":7,"app_slug":"kb-app","id":8,`+
			`"permissions":{"contents":"read","metadata":"read","pull_requests":"write","actions":"read","checks":"read","statuses":"read"},`+
			`"repository_selection":"selected","suspended_at":null},"instance":%q,"ok":true}`, inst)
	}
	return `{"error":"bad_request","why":"unknown op"}`
}

func (f *fakeBroker) setAnswer(a func(req map[string]any) string) {
	f.mu.Lock()
	f.answer = a
	f.mu.Unlock()
}

func (f *fakeBroker) setInstance(inst string) {
	f.mu.Lock()
	f.instance = inst
	f.mu.Unlock()
}

func (f *fakeBroker) connCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns
}

// ops are the ops of the requests read, in order.
func (f *fakeBroker) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.requests {
		out = append(out, fmt.Sprint(r["op"]))
	}
	return out
}

func (f *fakeBroker) lastRequest() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		return nil
	}
	return f.requests[len(f.requests)-1]
}

// cgroupOf is a /proc/self/cgroup of one cgroup v2 line.
func cgroupOf(path string) func() ([]byte, error) {
	return func() ([]byte, error) { return []byte("0::" + path + "\n"), nil }
}

const (
	reviewUnitCgroup = "/user.slice/user-1001.slice/magnum-review.service"
	paneCgroup       = "/user.slice/user-1001.slice/user@1001.service/app.slice/hc-serve-4.service"
)

// brokerIdentity is an App identity on the key broker, narrowed as it
// must be.
func brokerIdentity(socket string) config.Identity {
	return config.Identity{Name: "kb", Kind: "app", Login: "kb-app[bot]", AppID: 7, ClientID: "Iv1.kb", InstallationID: 8,
		KeyBroker: socket, TokenRepositories: []string{"example-repo"},
		TokenPermissions: map[string]string{"contents": "read", "pull_requests": "write"}}
}

// newBrokerApp is an App on the fake broker, in cgroup cg, whose REST calls
// (revokes, installation reads) go to the fake GitHub, which signs no JWT
// for it: the App names no key.
func newBrokerApp(t *testing.T, kb *fakeBroker, cg string) (*App, *fakeGitHub, *Broker) {
	t.Helper()
	gh := newFakeGitHub(t, kb.clock)
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(cg), 1001), WithBrokerClock(kb.clock.Now))
	a := NewApp(brokerIdentity(kb.socket), newLayout(t), gh.server.Client(), func(string) string { return "" }, kb.clock.Now,
		WithBaseURL(gh.server.URL), WithBroker(b))
	return a, gh, b
}

// The App on the key broker mints its tokens there, narrowed to its
// token_repositories and token_permissions in one JSON line, with no JWT
// and no call to GitHub; the token lands in its gh config dir. Before, an
// App could only sign its own JWT with a key the process held.
func TestABrokerAppMintsThroughTheBrokerNarrowed(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	a, gh, _ := newBrokerApp(t, kb, reviewUnitCgroup)
	dir, err := a.EnsureConfigDir(t.Context())
	if err != nil {
		t.Fatalf("EnsureConfigDir = %v", err)
	}
	if got := kb.ops(); !slices.Equal(got, []string{"hello", "mint"}) {
		t.Fatalf("ops = %v, want hello then mint", got)
	}
	req := kb.lastRequest()
	if req["identity"] != "kb" || fmt.Sprint(req["repositories"]) != "[example-repo]" ||
		fmt.Sprint(req["permissions"]) != "map[contents:read pull_requests:write]" {
		t.Errorf("mint request = %v", req)
	}
	if gh.attemptCount() != 0 {
		t.Errorf("GitHub saw %d mints, want none: the broker mints", gh.attemptCount())
	}
	hosts, err := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if err != nil || !strings.Contains(string(hosts), "ghs_testbroker0001") {
		t.Errorf("hosts.yml = %q, %v; want the broker's token", hosts, err)
	}
	kb.mu.Lock()
	line := kb.lines[len(kb.lines)-1]
	kb.mu.Unlock()
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "}\n") {
		t.Errorf("request line = %q, want one JSON object ended by one newline", line)
	}
}

// A process the key broker refuses by its cgroup (a pane: a path under the
// user manager) never connects, since every refusal pages the operator:
// a mint fails at once and says it runs in a pane. Neither does a process
// whose cgroup cannot be read (a Mac), nor one in another unit.
func TestTheBrokerClientNeverConnectsFromAPane(t *testing.T) {
	for name, tc := range map[string]struct {
		cgroup func() ([]byte, error)
		want   string
	}{
		"a pane":           {cgroupOf(paneCgroup), "runs in a pane: the key broker refuses it"},
		"another unit":     {cgroupOf("/system.slice/cron.service"), "runs outside magnum's daemon units (magnum-review.service, magnum-factory.service) and SSH logins"},
		"no cgroup file":   {func() ([]byte, error) { return nil, os.ErrNotExist }, "cannot read this process's cgroup"},
		"cgroup v1 only":   {func() ([]byte, error) { return []byte("1:name=systemd:/x\n"), nil }, "cannot read this process's cgroup"},
		"another account":  {cgroupOf("/user.slice/user-1002.slice/magnum-review.service"), "runs outside"},
		"a bare scope '*'": {cgroupOf("/user.slice/user-1001.slice/session-.scope"), "runs outside"},
	} {
		t.Run(name, func(t *testing.T) {
			kb := newFakeBroker(t, newClock())
			b := NewBroker(kb.socket, WithBrokerCgroup(tc.cgroup, 1001), WithBrokerClock(kb.clock.Now))
			_, err := b.Mint(t.Context(), "kb", []string{"example-repo"}, map[string]string{"contents": "read"})
			if !errors.Is(err, ErrBrokerPlace) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Mint = %v, want ErrBrokerPlace saying %q", err, tc.want)
			}
			if _, err := b.Hello(t.Context(), true); !errors.Is(err, ErrBrokerPlace) {
				t.Errorf("Hello = %v, want ErrBrokerPlace", err)
			}
			if n := kb.connCount(); n != 0 {
				t.Errorf("the broker saw %d connections, want none", n)
			}
		})
	}
}

// The cgroups the key broker allows: the review and factory daemons'
// system units and an SSH login's session scope, in the runtime account's
// slice.
func TestTheBrokerClientAsksFromTheDaemonsUnitsAndSSHLogins(t *testing.T) {
	for _, cg := range []string{reviewUnitCgroup, "/user.slice/user-1001.slice/magnum-factory.service", "/user.slice/user-1001.slice/session-12.scope"} {
		b := NewBroker("/nonexistent", WithBrokerCgroup(cgroupOf(cg), 1001))
		if err := b.Place(); err != nil {
			t.Errorf("Place in %s = %v, want nil", cg, err)
		}
	}
}

// In a pane, an App on the key broker mints nothing: Env and
// EnsureConfigDir give the gh config dir the daemon keeps fresh, and
// PostsAs the login of the config; with no token written there yet, Env
// says why. Pane commands thus read the App's token as an agent's gh does.
func TestAPaneReadsTheAppsGhDirInsteadOfMinting(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	a, _, _ := newBrokerApp(t, kb, paneCgroup)
	if _, err := a.Env(t.Context()); !errors.Is(err, ErrBrokerPlace) || !strings.Contains(err.Error(), "the daemon writes the App's token") {
		t.Errorf("Env with no dir written = %v, want the place refusal and the dir", err)
	}
	if err := os.MkdirAll(a.ConfigDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.ConfigDir(), "hosts.yml"), renderHostsYML("kb", "ghs_thedaemonswrittentoken", "kb-app[bot]"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := a.Env(t.Context())
	if err != nil || env["GH_CONFIG_DIR"] != a.ConfigDir() || env["GH_TOKEN"] != "" {
		t.Errorf("Env = %v, %v; want the App's dir, no token in the env", env, err)
	}
	if got, err := a.PostsAs(t.Context()); err != nil || got != "kb-app[bot]" {
		t.Errorf("PostsAs = %q, %v; want the config's login", got, err)
	}
	if n := kb.connCount(); n != 0 {
		t.Errorf("the broker saw %d connections from a pane, want none", n)
	}
}

// PostsAs of an App on the key broker reads the App's slug with the
// broker's app op.
func TestPostsAsReadsTheBrokersApp(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	a, _, _ := newBrokerApp(t, kb, reviewUnitCgroup)
	if got, err := a.PostsAs(t.Context()); err != nil || got != "kb-app[bot]" {
		t.Errorf("PostsAs = %q, %v; want kb-app[bot]", got, err)
	}
	if got := kb.ops(); !slices.Equal(got, []string{"hello", "app"}) {
		t.Errorf("ops = %v, want hello (the first ask learns the instance) and app", got)
	}
}

// policyRefusal answers every mint with the broker's policy refusal.
func policyRefusal(f *fakeBroker) func(map[string]any) string {
	return func(req map[string]any) string {
		if req["op"] == "mint" {
			return `{"error":"policy","status":422,"why":"permission actions:write is above the policy of kb"}`
		}
		return f.ok(req)
	}
}

// A refusal of the key broker maps to the errors magnum's holds already
// know: a policy refusal (or GitHub's 422) of an Actions token is
// ErrActionsNotGranted, and a push with Workflows is ErrWorkflowsNotGranted
// without a connection, in words that say to push the merge by hand.
func TestABrokerRefusalMapsToTheErrorsTheHoldsKnow(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	a, _, _ := newBrokerApp(t, kb, reviewUnitCgroup)

	_, _, err := a.DaemonPushEnv(t.Context(), true)
	if !errors.Is(err, ErrWorkflowsNotGranted) || !errors.Is(err, ErrBrokerWorkflows) || !strings.Contains(err.Error(), BrokerWorkflowsWords) {
		t.Errorf("DaemonPushEnv(workflows) = %v, want ErrBrokerWorkflows", err)
	}
	if n := kb.connCount(); n != 0 {
		t.Errorf("a Workflows push connected %d times, want none", n)
	}

	kb.setAnswer(policyRefusal(kb))
	_, _, err = a.ActionsEnv(t.Context())
	if !errors.Is(err, ErrActionsNotGranted) {
		t.Errorf("ActionsEnv under a policy refusal = %v, want ErrActionsNotGranted", err)
	}

	kb.setAnswer(func(req map[string]any) string {
		return `{"error":"github","status":422,"why":"GitHub answered 422"}`
	})
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(kb.clock.Now))
	a2 := NewApp(brokerIdentity(kb.socket), newLayout(t), nil, nil, kb.clock.Now, WithBroker(b))
	if _, _, err := a2.ActionsEnv(t.Context()); !errors.Is(err, ErrActionsNotGranted) {
		t.Errorf("ActionsEnv under GitHub's 422 = %v, want ErrActionsNotGranted", err)
	}
}

// A rate refusal holds every op of that identity until its retry_after
// has passed, without a connection; another identity on the broker is not
// held, and the identity asks again once the time is up.
func TestTheBrokerHoldsAnIdentityForItsRateRetryAfter(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(clock.Now))
	kb.setAnswer(func(req map[string]any) string {
		if req["identity"] == "kb" {
			return `{"error":"rate","retry_after":30,"why":"120 requests in the last hour"}`
		}
		return kb.ok(req)
	})
	mint := func(id string) error {
		_, err := b.Mint(t.Context(), id, []string{"example-repo"}, map[string]string{"contents": "read"})
		return err
	}
	var be *BrokerError
	if err := mint("kb"); !errors.As(err, &be) || be.Word != "rate" || be.RetryAfter != 30*time.Second {
		t.Fatalf("first mint = %v, want a rate refusal of 30 s", err)
	}
	conns := kb.connCount()
	if err := mint("kb"); !errors.As(err, &be) || !be.Local || be.Word != "rate" {
		t.Errorf("a mint within retry_after = %v, want the hold, from memory", err)
	}
	if _, err := b.App(t.Context(), "kb"); err == nil {
		t.Error("an app op within retry_after went through, want it held")
	}
	if kb.connCount() != conns {
		t.Errorf("held ops connected (%d, then %d)", conns, kb.connCount())
	}
	if err := mint("other"); err != nil {
		t.Errorf("another identity's mint = %v, want it not held", err)
	}
	clock.Advance(31 * time.Second)
	kb.setAnswer(kb.ok)
	if err := mint("kb"); err != nil {
		t.Errorf("a mint after retry_after = %v, want it asked again", err)
	}
}

// A refusal that pages the operator (policy here) is not sent again for an
// hour: the same request is answered from memory. A broker restart (a new
// instance) forgets it.
func TestARefusalThatPagesIsNotAskedAgainForAnHour(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(clock.Now))
	kb.setAnswer(policyRefusal(kb))
	mint := func() error {
		_, err := b.Mint(t.Context(), "kb", []string{"example-repo"}, map[string]string{"actions": "write"})
		return err
	}
	var be *BrokerError
	if err := mint(); !errors.As(err, &be) || be.Word != "policy" || !be.NotGranted() || be.Local {
		t.Fatalf("first mint = %v, want the policy refusal", err)
	}
	conns := kb.connCount()
	for range 3 {
		if err := mint(); !errors.As(err, &be) || !be.Local || be.Word != "policy" {
			t.Errorf("a repeat = %v, want the refusal from memory", err)
		}
	}
	if kb.connCount() != conns {
		t.Errorf("repeats connected: %d, then %d", conns, kb.connCount())
	}
	clock.Advance(59 * time.Minute)
	_ = mint()
	if kb.connCount() != conns {
		t.Error("a repeat within the hour connected")
	}
	kb.setInstance(testInstanceB)
	if _, err := b.Hello(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	conns = kb.connCount()
	_ = mint()
	if kb.connCount() != conns+1 {
		t.Error("after a broker restart the refused request was not asked again")
	}
}

// The broker's restart revokes every token it minted: the next hello sees
// a new instance, and the App drops its cached token and writes a fresh
// one to its gh config dir before a pane reads the revoked one.
func TestABrokerRestartDropsTheAppsTokens(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	a, _, _ := newBrokerApp(t, kb, reviewUnitCgroup)
	dir, err := a.EnsureConfigDir(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Minute) // past the hello's minute; the token has 58 minutes left
	if _, err := a.EnsureConfigDir(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := kb.ops(); !slices.Equal(got, []string{"hello", "mint", "hello"}) {
		t.Fatalf("ops = %v, want no second mint while the instance stays", got)
	}
	kb.setInstance(testInstanceB)
	clock.Advance(2 * time.Minute)
	if _, err := a.EnsureConfigDir(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := kb.ops(); !slices.Equal(got, []string{"hello", "mint", "hello", "hello", "mint"}) {
		t.Fatalf("ops = %v, want a mint after the new instance", got)
	}
	hosts, _ := os.ReadFile(filepath.Join(dir, "hosts.yml"))
	if !strings.Contains(string(hosts), "ghs_testbroker0002") {
		t.Errorf("hosts.yml = %q, want the token minted after the restart", hosts)
	}
}

// Hello is asked about once a minute, however often the daemon's tick
// refreshes the App.
func TestHelloIsAskedAboutOnceAMinute(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	a, _, _ := newBrokerApp(t, kb, reviewUnitCgroup)
	for range 5 {
		if _, err := a.EnsureConfigDir(t.Context()); err != nil {
			t.Fatal(err)
		}
		clock.Advance(10 * time.Second)
	}
	clock.Advance(20 * time.Second)
	if _, err := a.EnsureConfigDir(t.Context()); err != nil {
		t.Fatal(err)
	}
	hellos := 0
	for _, op := range kb.ops() {
		if op == "hello" {
			hellos++
		}
	}
	if hellos != 2 {
		t.Errorf("hellos in 70 s of ticks = %d, want 2 (ops %v)", hellos, kb.ops())
	}
}

// An answer over 64 KiB is refused, and so is a connection that closes
// without an answer line or a socket nobody listens on: the broker is
// unavailable, a passing failure in words the engine retries.
func TestABrokerAnswerItCannotUseIsUnavailable(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(kb.clock.Now))
	for name, answer := range map[string]string{
		"over the cap":   `{"ok":true,"instance":"` + testInstanceA + `","pad":"` + strings.Repeat("x", 70<<10) + `"}`,
		"no answer line": closeWithoutAnswer,
	} {
		t.Run(name, func(t *testing.T) {
			kb.setAnswer(func(map[string]any) string { return answer })
			_, err := b.Hello(t.Context(), true)
			var be *BrokerError
			if !errors.As(err, &be) || be.Word != "unavailable" || !strings.Contains(err.Error(), "key broker unavailable") {
				t.Errorf("Hello = %v, want unavailable", err)
			}
		})
	}
	gone := NewBroker(filepath.Join(filepath.Dir(kb.socket), "none.sock"), WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001))
	if _, err := gone.Hello(t.Context(), true); err == nil || !strings.Contains(err.Error(), "key broker unavailable") {
		t.Errorf("Hello on a missing socket = %v, want unavailable", err)
	}
}

// A request the broker would refuse by its shape alone (an identity name
// outside its pattern, a mint without repositories, a permission it never
// mints, one outside its allowlist or above its level there) never opens a
// connection: a connection without a full, valid
// line pages the operator.
func TestABadRequestNeverConnects(t *testing.T) {
	kb := newFakeBroker(t, newClock())
	b := NewBroker(kb.socket, WithBrokerCgroup(cgroupOf(reviewUnitCgroup), 1001), WithBrokerClock(kb.clock.Now))
	for name, req := range map[string]struct {
		id    string
		repos []string
		perms map[string]string
	}{
		"a name with a space":            {"k b", []string{"example-repo"}, map[string]string{"contents": "read"}},
		"no repositories":                {"kb", nil, map[string]string{"contents": "read"}},
		"workflows":                      {"kb", []string{"example-repo"}, map[string]string{"workflows": "write"}},
		"a repository twice":             {"kb", []string{"Example-Repo", "example-repo"}, map[string]string{"contents": "read"}},
		"admin level":                    {"kb", []string{"example-repo"}, map[string]string{"contents": "admin"}},
		"outside the broker's allowlist": {"kb", []string{"example-repo"}, map[string]string{"packages": "read"}},
		"above its allowlist level":      {"kb", []string{"example-repo"}, map[string]string{"statuses": "write"}},
	} {
		_, err := b.Mint(t.Context(), req.id, req.repos, req.perms)
		var be *BrokerError
		if !errors.As(err, &be) || be.Word != "bad_request" || !be.Local {
			t.Errorf("%s: Mint = %v, want a local bad_request", name, err)
		}
	}
	if n := kb.connCount(); n != 0 {
		t.Errorf("bad requests connected %d times", n)
	}
}

// The broker's rate cap of 120 an hour: an App on it reuses one Actions
// token for the batches that start within the hold of its mint, keeps it
// past a batch's release, and revokes it once no batch holds it past the
// hold; the next batch then mints a new one.
func TestActionsTokensAreReusedWithinTheHoldOnTheBroker(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	a, gh, _ := newBrokerApp(t, kb, reviewUnitCgroup)
	env1, rel1, err := a.ActionsEnv(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rel1()
	clock.Advance(2 * time.Minute)
	env2, rel2, err := a.ActionsEnv(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if env1["GH_TOKEN"] != env2["GH_TOKEN"] || env1["GH_CONFIG_DIR"] != env2["GH_CONFIG_DIR"] {
		t.Errorf("the second batch got another token or dir, want the first one reused")
	}
	if got := kb.ops(); !slices.Equal(got, []string{"hello", "mint"}) {
		t.Errorf("ops = %v, want one mint for two batches", got)
	}
	if req := kb.lastRequest(); fmt.Sprint(req["permissions"]) != "map[actions:write contents:read pull_requests:write]" {
		t.Errorf("the Actions mint asked %v", req["permissions"])
	}
	clock.Advance(4 * time.Minute) // 6 minutes after the mint, the second batch still holds it
	a.sweepPushes(t.Context())
	if len(gh.revokedTokens()) != 0 {
		t.Errorf("a token a batch holds was revoked")
	}
	rel2()
	if got := gh.revokedTokens(); !slices.Equal(got, []string{env1["GH_TOKEN"]}) {
		t.Errorf("revoked = %v, want the shared token once its last batch let go past the hold", got)
	}
	if _, err := os.Stat(env1["GH_CONFIG_DIR"]); !os.IsNotExist(err) {
		t.Errorf("the batch dir stays: %v", err)
	}
	if _, rel3, err := a.ActionsEnv(t.Context()); err != nil {
		t.Fatal(err)
	} else {
		rel3()
	}
	if got := kb.ops(); !slices.Equal(got, []string{"hello", "mint", "mint"}) {
		t.Errorf("ops = %v, want a new mint after the revoke", got)
	}
}

// An App with its own key keeps one Actions token per batch, as before.
func TestActionsTokensOfAnAppWithItsOwnKeyAreOnePerBatch(t *testing.T) {
	clock := newClock()
	f := newFakeGitHub(t, clock)
	a, _ := newTestApp(t, f, clock)
	_, rel1, err := a.ActionsEnv(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rel1()
	_, rel2, err := a.ActionsEnv(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rel2()
	if f.mintCount() != 2 || len(f.revokedTokens()) != 2 {
		t.Errorf("mints %d, revokes %d; want 2 and 2", f.mintCount(), len(f.revokedTokens()))
	}
}

// A shared Actions token minted before a broker restart is dropped, not
// reused: the broker revoked it.
func TestABrokerRestartDropsTheSharedActionsToken(t *testing.T) {
	clock := newClock()
	kb := newFakeBroker(t, clock)
	a, _, b := newBrokerApp(t, kb, reviewUnitCgroup)
	env1, rel1, err := a.ActionsEnv(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rel1()
	kb.setInstance(testInstanceB)
	if _, err := b.Hello(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	env2, rel2, err := a.ActionsEnv(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rel2()
	if env1["GH_TOKEN"] == env2["GH_TOKEN"] {
		t.Error("a token from before the restart was reused")
	}
	if _, err := os.Stat(env1["GH_CONFIG_DIR"]); !os.IsNotExist(err) {
		t.Errorf("the old batch dir stays: %v", err)
	}
}

// The broker's answers never reach a log line: an error carries the word,
// the status and the broker's reason, never a token.
func TestABrokerErrorCarriesNoToken(t *testing.T) {
	e := &BrokerError{Op: "mint", Identity: "kb", Word: "github", Status: 502, Why: "upstream"}
	if s := e.Error(); strings.Contains(s, "ghs_") || !strings.Contains(s, "key broker unavailable") {
		t.Errorf("Error = %q", s)
	}
}
