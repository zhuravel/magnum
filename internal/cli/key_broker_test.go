package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/identity"
	"github.com/zhuravel/magnum/internal/store"
)

// helloBroker is a key broker on a Unix socket in a short temporary
// directory (macOS caps a socket path at 104 bytes) that answers every
// request with answer; it counts the requests by op.
func helloBroker(t *testing.T, answer string) (socket string, ops func() []string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "kb") //nolint:usetesting // t.TempDir's path is too long for a Unix socket's
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket = filepath.Join(dir, "keys.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan string, 16)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadString('\n')
			var req struct {
				Op string `json:"op"`
			}
			_ = json.Unmarshal([]byte(line), &req)
			got <- req.Op
			_, _ = conn.Write([]byte(answer + "\n"))
			_ = conn.Close()
		}
	}()
	return socket, func() []string {
		var out []string
		for {
			select {
			case op := <-got:
				out = append(out, op)
			default:
				return out
			}
		}
	}
}

// withDoctorKeyBroker makes doctor's key broker clients sit in cgroup cg.
func withDoctorKeyBroker(t *testing.T, cg string) {
	t.Helper()
	old := doctorKeyBroker
	doctorKeyBroker = func(socket string, units ...string) *identity.Broker {
		return identity.NewBroker(socket, identity.WithBrokerCgroup(func() ([]byte, error) { return []byte("0::" + cg + "\n"), nil }, 1001),
			identity.WithBrokerUnits(units...))
	}
	t.Cleanup(func() { doctorKeyBroker = old })
}

func brokerConfig(socket string) *config.Config {
	cfg := config.Defaults()
	cfg.Identities = []config.Identity{{Name: "kb", Kind: "app", Login: "kb-app[bot]", AppID: 7, ClientID: "Iv1.kb", InstallationID: 8,
		KeyBroker: socket, TokenRepositories: []string{"example-repo"}, TokenPermissions: map[string]string{"contents": "read"}}}
	return cfg
}

// Doctor asks each key broker the App identities name for its hello (which
// counts toward no rate cap and pages no one) and says whether it answers;
// from a pane it asks nothing and says to run it from an SSH login.
func TestDoctorChecksThatTheKeyBrokerAnswers(t *testing.T) {
	socket, ops := helloBroker(t, `{"instance":"5f0c2b9e8d7a41c3b6e2f0a1d9c8b7a6","ok":true}`)
	withDoctorKeyBroker(t, "/user.slice/user-1001.slice/session-3.scope")
	m := doctorByName(doctorIdentities(context.Background(), doctorDeps{Config: brokerConfig(socket)}))
	if c := m["key broker "+socket]; c.Status != doctorPass || !strings.Contains(c.Detail, "answers (instance 5f0c2b9e)") {
		t.Errorf("key broker = %+v", c)
	}
	if got := ops(); len(got) != 1 || got[0] != "hello" {
		t.Errorf("ops = %v, want one hello", got)
	}

	withDoctorKeyBroker(t, "/user.slice/user-1001.slice/user@1001.service/app.slice/hc-serve-1.service")
	m = doctorByName(doctorIdentities(context.Background(), doctorDeps{Config: brokerConfig(socket)}))
	if c := m["key broker "+socket]; c.Status != doctorSkip || !strings.Contains(c.Detail, "runs in a pane") {
		t.Errorf("key broker from a pane = %+v", c)
	}
	if got := ops(); len(got) != 0 {
		t.Errorf("a pane asked %v, want nothing", got)
	}

	gone := filepath.Join(filepath.Dir(socket), "none.sock")
	withDoctorKeyBroker(t, "/user.slice/user-1001.slice/session-3.scope")
	m = doctorByName(doctorIdentities(context.Background(), doctorDeps{Config: brokerConfig(gone)}))
	if c := m["key broker "+gone]; c.Status != doctorFail || !strings.Contains(c.Detail, "key broker unavailable") || !strings.Contains(c.Fix, "magnum-keys status") {
		t.Errorf("an absent key broker = %+v", c)
	}
}

// `magnum identities check` from a pane checks nothing of an App on the
// key broker (its Check answers ErrBrokerPlace): it records no verdict
// over the daemon's, counts no failure and says why.
func TestIdentitiesCheckFromAPaneRecordsNoVerdict(t *testing.T) {
	f := newInspFixture(t)
	st := f.store()
	ctx := context.Background()
	if err := st.SetKV(ctx, store.KVIdentityCheck("kb"), "pass"); err != nil {
		t.Fatal(err)
	}
	place := errors.New("identity kb check: " + (&identity.BrokerPlaceError{Cgroup: "/user.slice/user-1001.slice/user@1001.service/x"}).Error())
	src := &fakeIdentity{name: "kb", kind: "app", login: "kb-app[bot]",
		rep: identity.Report{Lines: []string{"INFO key broker check not run here: runs in a pane"}},
		err: errorsJoinPlace(place)}
	if code := identitiesCheck(ctx, f.Ctx, st, []identity.Source{src}, "", false); code != 0 {
		t.Fatalf("code %d, want 0: nothing failed\n%s", code, f.Out.String())
	}
	if v, _, _ := st.GetKV(ctx, store.KVIdentityCheck("kb")); v != "pass" {
		t.Errorf("verdict = %q, want the daemon's pass kept", v)
	}
	if out := f.Out.String(); !strings.Contains(out, "INFO key broker check not run here") || strings.Contains(out, "identities failed") ||
		!strings.Contains(out, "1 of 1 identities not checked here") {
		t.Errorf("out:\n%s", out)
	}
}

// errorsJoinPlace is err that is also identity.ErrBrokerPlace.
func errorsJoinPlace(err error) error { return errors.Join(err, identity.ErrBrokerPlace) }

// Doctor asks the key broker from the daemons' units the config names
// ([daemon] and [factory] systemd_unit), as the daemons' own clients do:
// doctor run by the review daemon's unit of another name still asks.
func TestDoctorsKeyBrokerAllowsTheConfiguredUnits(t *testing.T) {
	socket, ops := helloBroker(t, `{"instance":"5f0c2b9e8d7a41c3b6e2f0a1d9c8b7a6","ok":true}`)
	withDoctorKeyBroker(t, "/user.slice/user-1001.slice/example-review.service")
	cfg := brokerConfig(socket)
	cfg.Daemon.SystemdUnit = "example-review.service"
	m := doctorByName(doctorIdentities(context.Background(), doctorDeps{Config: cfg}))
	if c := m["key broker "+socket]; c.Status != doctorPass {
		t.Errorf("key broker from the configured unit = %+v", c)
	}
	if got := ops(); len(got) != 1 {
		t.Errorf("ops = %v, want one hello", got)
	}
}
