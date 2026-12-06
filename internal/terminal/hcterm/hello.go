package hcterm

// The core as a whole, for magnum's doctor and its bring-up of a session:
// the handshake's answer (Hello), what the adapter needs of a core (Methods,
// Features, MinVersion), the record `hc server start|restart|status --json`
// prints (ParseServerStatus). The hc CLI starts a core when none runs
// (status too), so a look at a session that must start nothing is Hello,
// over the socket.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/zhuravel/magnum/internal/terminal"
)

// Hello is the core's answer to the handshake in the adapter's protocol
// generation.
type Hello struct {
	// Generation is the protocol generation the core speaks: always the
	// adapter's (1) in a Hello without an error.
	Generation int
	// Version is the core's hc version, "0.1.23".
	Version string
	// CoreID is the core's id: random, kept through a restart, new only when
	// the session's state is wiped. CoreName is the machine's name.
	CoreID, CoreName string
	// Methods and Features are what the core says it has, in its order.
	Methods, Features []string
}

// helloResult is the part of hello's answer the adapter reads (hc 0.1.23,
// probed): {"core":{"id","name"},"features":[...],"generation":1,
// "methods":[...],"version":"0.1.23", ...}.
type helloResult struct {
	Generation int    `json:"generation"`
	Version    string `json:"version"`
	Core       struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"core"`
	Methods  []string `json:"methods"`
	Features []string `json:"features"`
}

// Hello is the handshake with the core at the endpoint's socket, on a
// connection of its own, and nothing after it: it asks nothing of the core
// and starts none. It is bounded as every call's hello is (helloWait, else
// callTimeout, or ctx's deadline when sooner), and fails in the classes of
// the other calls: no core is ErrUnavailable and ErrNoServer, a core of
// another protocol generation ErrUnsupported. Its errors name it ("hc
// hello: ...").
func (b *Backend) Hello(ctx context.Context) (Hello, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, _, h, done, err := b.greet(ctx, "hello", "hello")
	if err != nil {
		return Hello{}, err
	}
	done()
	return Hello{Generation: h.Generation, Version: h.Version, CoreID: h.Core.ID, CoreName: h.Core.Name,
		Methods: slices.Clone(h.Methods), Features: slices.Clone(h.Features)}, nil
}

// Methods are the core's methods the adapter calls, sorted: a core that
// lacks one cannot run magnum's panes. A test reads the package's code and
// fails when it calls a method this leaves out.
func Methods() []string {
	return []string{"hello", "terminal.get", "terminal.keys", "terminal.kill", "terminal.label", "terminal.list",
		"terminal.read", "terminal.rm", "terminal.run", "terminal.send"}
}

// Features are the hello's features the adapter needs: status, each
// terminal's program status (state, status_ms, turn), which an agent's
// state is read from.
func Features() []string { return []string{"status"} }

// MinVersion is the oldest hc whose answers the adapter's shapes are: the
// version it was built and probed against.
const MinVersion = "0.1.23"

// ServerStatus is the core's record as `hc server start`, `restart` and
// `status` print it with --json.
type ServerStatus struct {
	// CoreID and CoreName are the core's id and the machine's name, as Hello
	// says them; Version its hc version.
	CoreID, CoreName, Version string
	// PID is the core's process; Live its live terminals.
	PID, Live int
}

// errNoCorePID is a server record that names no core's process: `hc server
// stop`'s {"stopped":...}, or a record with a null or zero pid.
var errNoCorePID = errors.New("the answer names no core's pid")

// ParseServerStatus reads the core's record from what `hc server
// start|restart|status --json` printed (hc 0.1.23, probed): {"core":{"id",
// "name"},"live":0,"pid":12478,"version":"0.1.23", ...}. Output that is not
// one JSON object, or names no pid, is an error.
func ParseServerStatus(out []byte) (ServerStatus, error) {
	var raw struct {
		Core struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"core"`
		PID     *int   `json:"pid"`
		Live    int    `json:"live"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out), &raw); err != nil {
		return ServerStatus{}, fmt.Errorf("hc server: the answer is not the core's record: %w", err)
	}
	if raw.PID == nil || *raw.PID <= 0 {
		return ServerStatus{}, fmt.Errorf("hc server: %w", errNoCorePID)
	}
	return ServerStatus{CoreID: raw.Core.ID, CoreName: raw.Core.Name, Version: raw.Version, PID: *raw.PID, Live: raw.Live}, nil
}

// Bind binds the endpoint to the core that answers at its socket
// (terminal.Binder): the endpoint as given, its Instance the hello's core.id,
// whatever Instance it had, as List's View.Instance reads it. A core keeps its
// id through a restart and gets a new one only when its state is wiped, which
// numbers its addresses from t1 again, so an endpoint bound to the old id no
// longer matches (terminal.Endpoint.Same), and a backend of it makes and
// reads nothing in the new state (newState: every call is ErrGone) while
// Bind and Hello still read the new id. The space needs no making: it is a
// label on the terminals the adapter starts. Bind is the hello alone (Hello):
// it asks nothing else of the core and starts none, and no core at the
// socket is ErrNoServer (and ErrUnavailable). A core that names no id is
// ErrUnsupported: an endpoint bound to no id would match any core.
func (b *Backend) Bind(ctx context.Context) (terminal.Endpoint, error) {
	h, err := b.Hello(ctx)
	if err != nil {
		return terminal.Endpoint{}, err
	}
	if h.CoreID == "" {
		return terminal.Endpoint{}, fmt.Errorf("hc hello: %w: the core (hc %s) names no id to bind %s to",
			terminal.ErrUnsupported, h.Version, b.ep.Where())
	}
	ep := b.ep
	ep.Instance = h.CoreID
	return ep, nil
}
