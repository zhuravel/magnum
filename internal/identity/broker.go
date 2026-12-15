package identity

// The key broker's client (key_broker on an App [[identity]]). On a server
// the key broker holds the Apps' private keys: no process of the runtime
// account can read one. magnum asks it, over a Unix socket, for an App's
// installation tokens (op mint), for the App as GET /app shows it (op app,
// which PostsAs and the check read) and for its installation (op
// installation), with one JSON line per connection each way. The broker's
// protocol document is the contract; this client keeps its rules:
//
//  1. The place first: before it connects, the client reads its own
//     /proc/self/cgroup and asks only from a cgroup the broker allows (the
//     two daemons' system units and an SSH login's session scope). A process
//     in a pane fails at once with "runs in a pane: the key broker refuses
//     it" and never connects: every refusal pages the operator. What runs in
//     a pane reads the App's gh config dir instead (App.Env, EnsureConfigDir)
//     and its login from the config (App.PostsAs).
//  2. Never Workflows, administration, secrets or an organization
//     permission (config refuses them in token_permissions; DaemonPushEnv
//     with workflows answers ErrBrokerWorkflows without a connection).
//  3. Never a connection without a full request line: the request is
//     checked and encoded before the dial.
//  4. A hello about once a minute (EnsureConfigDir, on the daemons' ticks):
//     a new instance means the broker restarted and revoked every token it
//     minted, so every App on it drops its cached tokens (Generation).
//  5. A refusal for the rate cap holds every op of that identity until its
//     retry_after has passed; a refusal that pages (policy, peer,
//     bad_request, widened) or no_key is not sent again for an hour, or
//     until the broker restarts.
//  6. Tokens are revoked by the App itself when done (DELETE
//     /installation/token), as before.

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/systemd"
)

const (
	// brokerLineMax is the most bytes of a request line, without its newline.
	brokerLineMax = 16384
	// brokerWriteTimeout bounds the write of a request line, which ctx
	// cannot cut (exchange): one line of at most 16 KiB to a local socket.
	brokerWriteTimeout = 5 * time.Second
	// brokerDialTimeout bounds the dial, which ctx cannot cut either
	// (exchange): a Unix socket's connect answers at once, a full backlog
	// with an error.
	brokerDialTimeout = 5 * time.Second
	// brokerAnswerMax caps the read of an answer: every answer fits in it.
	brokerAnswerMax = 64 << 10
	// brokerTimeout is how long one request may take: a mint signs a JWT
	// (10 s) and makes up to two calls to GitHub (20 s per network wait).
	brokerTimeout = 60 * time.Second
	// brokerHelloEvery is how often Hello asks the broker (rule 4).
	brokerHelloEvery = time.Minute
	// brokerRefusedHold is how long a refusal that pages, or no_key, is
	// answered from memory instead of being asked again (rule 5).
	brokerRefusedHold = time.Hour
)

// ErrBrokerPlace is the error of an ask from a process the key broker
// refuses by its cgroup (a pane, a terminal, root): the client never
// connects from there (BrokerPlaceError says where it runs).
var ErrBrokerPlace = errors.New("the key broker refuses this process")

// BrokerWorkflowsWords are the words of DaemonPushEnv's refusal of
// Workflows for an App whose tokens the key broker mints.
const BrokerWorkflowsWords = "the key broker never mints Workflows: push the merge by hand"

// ErrBrokerWorkflows is DaemonPushEnv's error, without a connection, for a
// push with Workflows as an App on the key broker, which never mints the
// permission. It is ErrWorkflowsNotGranted too, so the holds of an App
// that lacks Workflows apply; its words say what to do instead.
var ErrBrokerWorkflows = fmt.Errorf("%s (%w)", BrokerWorkflowsWords, ErrWorkflowsNotGranted)

// BrokerPlaceError is ErrBrokerPlace with where the process runs: its
// cgroup (the 0:: line of /proc/self/cgroup), or why that could not be
// read.
type BrokerPlaceError struct {
	Cgroup string
	Err    error    // the read of /proc/self/cgroup that failed; nil when it was read
	Units  []string // the daemons' units the broker allows, beside an SSH login's scope
}

func (e *BrokerPlaceError) Error() string {
	switch {
	case e.Err != nil:
		return fmt.Sprintf("cannot read this process's cgroup (%v): the key broker refuses a process it cannot place", e.Err)
	case strings.Contains(e.Cgroup, "/user@"):
		return fmt.Sprintf("runs in a pane: the key broker refuses it (cgroup %s)", e.Cgroup)
	}
	return fmt.Sprintf("runs outside magnum's daemon units (%s) and SSH logins: the key broker refuses it (cgroup %s)",
		strings.Join(e.Units, ", "), e.Cgroup)
}

// Is makes a BrokerPlaceError ErrBrokerPlace.
func (e *BrokerPlaceError) Is(target error) bool { return target == ErrBrokerPlace }

// BrokerError is a refusal of the key broker, or a failure to get its
// answer: Word is the broker's error word (policy, peer, rate, bad_request,
// widened, github, no_key, unavailable, internal); Status is GitHub's
// status (or 422 for policy) where the answer names one; RetryAfter what it
// asks to wait; Why its reason for people (never matched, never a token).
// Local is a refusal the client answered from memory, without a
// connection (a hold of rule 5).
type BrokerError struct {
	Op, Identity string
	Word         string
	Status       int
	RetryAfter   time.Duration
	Why          string
	Local        bool
}

func (e *BrokerError) Error() string {
	what := "key broker " + e.Op
	if e.Identity != "" {
		what += " of " + e.Identity
	}
	var b strings.Builder
	b.WriteString(what + ": ")
	switch e.Word {
	case "unavailable", "internal":
		// The engine's connection classifier reads "key broker unavailable"
		// as a passing failure (github.ConnectionCause): retried, not a verdict.
		b.WriteString("key broker unavailable (" + e.Word + ")")
	case "rate":
		fmt.Fprintf(&b, "refused for the key broker's rate limit, retry after %s", e.RetryAfter)
	case "github":
		b.WriteString(e.githubWords())
	case "policy":
		b.WriteString("refused by the key broker's policy (422: not granted)")
	case "no_key":
		b.WriteString("the key broker holds no usable key for the App (the operator loads it: sudo magnum-keys set)")
	case "peer":
		b.WriteString("refused: the key broker allows only magnum's daemon units and SSH logins")
	case "widened":
		b.WriteString("GitHub's token was wider than asked, and the key broker revoked it: the App's or the installation's setup changed")
	case "bad_request":
		b.WriteString("refused as a bad request (a bug in magnum's client)")
	default:
		b.WriteString("refused (" + e.Word + ")")
	}
	if e.Why != "" {
		b.WriteString(": " + e.Why)
	}
	if e.Local {
		b.WriteString(" (not asked again yet)")
	}
	return b.String()
}

// githubWords is a github refusal in words the engine's classifier reads
// as GitHub's: 5xx and 0 a passing failure, 429 or a retry_after its rate
// limit, the rest a real answer.
func (e *BrokerError) githubWords() string {
	switch {
	case e.Status == 429 || (e.Status == 403 && e.RetryAfter > 0):
		return fmt.Sprintf("GitHub's rate limit (%d), retry after %s", e.Status, e.RetryAfter)
	case e.Status == 0 || e.Status/100 == 5:
		return fmt.Sprintf("key broker unavailable (GitHub gave no usable answer, status %d)", e.Status)
	case e.Status == 422:
		return "GitHub did not grant it (422)"
	}
	return fmt.Sprintf("GitHub answered %d", e.Status)
}

// NotGranted reports whether the refusal means "not granted": any answer
// with status 422, whatever its word (the broker's policy, GitHub's own).
func (e *BrokerError) NotGranted() bool { return e.Status == 422 }

// brokerNotGranted reports whether err is a key broker's "not granted".
func brokerNotGranted(err error) bool {
	var be *BrokerError
	return errors.As(err, &be) && be.NotGranted()
}

// BrokerPolicy is an identity's policy in the key broker, as its app
// answer names it: the App's credential name, the installation, and the
// ceilings of every mint (repositories and permissions).
type BrokerPolicy struct {
	App            string            `json:"app"`
	InstallationID int64             `json:"installation_id"`
	Repositories   []string          `json:"repositories"`
	Permissions    map[string]string `json:"permissions"`
}

// BrokerApp is the key broker's app answer: the App as GET /app shows it,
// whether the policy's client id or app id names it, and the identity's
// policy.
type BrokerApp struct {
	App           appInfo
	IssuerMatches bool
	Policy        BrokerPolicy
}

// brokerToken is a token the key broker minted, with GitHub's expiry.
type brokerToken struct {
	Token     string
	ExpiresAt time.Time
}

// Broker is the client of the key broker at one socket. Every App identity
// that names the socket shares one (SharedBroker), so the hello, the
// broker's instance and the holds are the socket's, not each App's.
type Broker struct {
	socket string
	dial   func(ctx context.Context, socket string) (net.Conn, error)
	cgroup func() ([]byte, error)
	uid    int
	now    func() time.Time
	units  []string // the daemons' system units whose cgroups the broker allows (WithBrokerUnits)

	mu        sync.Mutex
	instance  string               // the broker's instance as last answered ("" = none yet)
	past      []string             // the instances before it, newest last: a late token of one is stale
	gen       uint64               // counts the instances seen after the first: the broker's restarts
	lastHello time.Time            // when Hello last asked
	holds     map[string]time.Time // identity -> no op before (rate)
	refused   map[string]refusal   // request key -> a refusal answered from memory until its time
}

// refusal is a refusal Broker answers from memory until until.
type refusal struct {
	err   BrokerError
	until time.Time
}

// BrokerOption customizes a Broker (tests).
type BrokerOption func(*Broker)

// WithBrokerCgroup reads the process's cgroup file with read (instead of
// /proc/self/cgroup) and takes uid as the runtime account's.
func WithBrokerCgroup(read func() ([]byte, error), uid int) BrokerOption {
	return func(b *Broker) { b.cgroup, b.uid = read, uid }
}

// WithBrokerUnits names the daemons' system units the broker allows
// beside an SSH login's session scope ([daemon] and [factory]
// systemd_unit: BrokerUnits); none given, or only empty names, keep the
// defaults (systemd.DefaultReviewUnit, systemd.DefaultFactoryUnit).
func WithBrokerUnits(units ...string) BrokerOption {
	return func(b *Broker) {
		if named := slices.DeleteFunc(slices.Clone(units), func(u string) bool { return u == "" }); len(named) > 0 {
			b.units = named
		}
	}
}

// BrokerUnits are the daemons' system units of cfg ([daemon] and [factory]
// systemd_unit, their defaults where unset or cfg is nil), whose cgroups
// the key broker allows.
func BrokerUnits(cfg *config.Config) []string {
	if cfg == nil {
		return slices.Clone(defaultBrokerUnits)
	}
	return []string{cmp.Or(cfg.Daemon.SystemdUnit, systemd.DefaultReviewUnit), cmp.Or(cfg.Factory.SystemdUnit, systemd.DefaultFactoryUnit)}
}

// defaultBrokerUnits are the daemons' units when nothing names them.
var defaultBrokerUnits = []string{systemd.DefaultReviewUnit, systemd.DefaultFactoryUnit}

// WithBrokerClock sets the clock of the broker's holds and hellos.
func WithBrokerClock(now func() time.Time) BrokerOption { return func(b *Broker) { b.now = now } }

// NewBroker returns the client of the key broker at socket.
func NewBroker(socket string, opts ...BrokerOption) *Broker {
	b := &Broker{
		socket: socket,
		dial: func(ctx context.Context, socket string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		cgroup: func() ([]byte, error) { return os.ReadFile("/proc/self/cgroup") },
		uid:    os.Getuid(),
		now:    time.Now,
		units:  slices.Clone(defaultBrokerUnits),
	}
	for _, o := range opts {
		o(b)
	}
	return b
}

var (
	sharedMu      sync.Mutex
	sharedBrokers = map[string]*Broker{}
)

// SharedBroker is the process's one client of the key broker at socket
// that allows the daemons' units (WithBrokerUnits: none given, the
// defaults), which every App identity naming it shares.
func SharedBroker(socket string, units ...string) *Broker {
	b := NewBroker(socket, WithBrokerUnits(units...))
	key := strings.Join(append([]string{socket}, b.units...), "\x00") // the defaults named or not: one client
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if old := sharedBrokers[key]; old != nil {
		return old
	}
	sharedBrokers[key] = b
	return b
}

// Socket is the broker's socket path.
func (b *Broker) Socket() string { return b.socket }

// Units are the daemons' system units whose cgroups the broker allows
// (WithBrokerUnits).
func (b *Broker) Units() []string { return slices.Clone(b.units) }

// instanceOf is the broker's instance as last answered ("" = none yet).
func (b *Broker) instanceOf() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.instance
}

// Generation counts the broker's restarts this client has seen: every
// token minted before a change was revoked.
func (b *Broker) Generation() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.gen
}

// cgroups are the cgroups the key broker allows (its
// magnum_keys_allowed_cgroups): the daemons' system units (b.units: the
// review and the factory daemon's) and an SSH login's session scope, in
// the runtime account's slice. A '*' matches one or more characters within
// one part of the path; a unit's name holds none (config's systemd_unit
// check).
func (b *Broker) cgroups() []string {
	slice := "/user.slice/user-" + strconv.Itoa(b.uid) + ".slice/"
	out := make([]string, 0, len(b.units)+1)
	for _, u := range b.units {
		out = append(out, slice+u)
	}
	return append(out, slice+"session-*.scope")
}

// inPane reports whether the broker refuses this process (Place): a pane,
// another unit, or a cgroup it cannot read.
func (b *Broker) inPane() bool { return b.Place() != nil }

// Place reports whether this process may ask the broker (rule 1): nil when
// its cgroup is one the broker allows, else a *BrokerPlaceError.
func (b *Broker) Place() error {
	data, err := b.cgroup()
	if err != nil {
		return &BrokerPlaceError{Err: err}
	}
	cg := ""
	for line := range strings.Lines(string(data)) {
		if rest, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "0::"); ok {
			cg = rest
			break
		}
	}
	if cg == "" {
		return &BrokerPlaceError{Err: errors.New("no cgroup v2 line (0::)")}
	}
	for _, pat := range b.cgroups() {
		if cgroupMatch(pat, cg) {
			return nil
		}
	}
	return &BrokerPlaceError{Cgroup: cg, Units: slices.Clone(b.units)}
}

// cgroupMatch reports whether cgroup path cg matches pattern pat, part by
// part: a '*' matches one or more characters within one part, never a '/'.
func cgroupMatch(pat, cg string) bool {
	pp, cp := strings.Split(pat, "/"), strings.Split(cg, "/")
	if len(pp) != len(cp) {
		return false
	}
	for i := range pp {
		if !strings.Contains(pp[i], "*") {
			if pp[i] != cp[i] {
				return false
			}
			continue
		}
		// One '*' per part, matching at least one character.
		prefix, suffix, _ := strings.Cut(pp[i], "*")
		if len(cp[i]) <= len(prefix)+len(suffix) || !strings.HasPrefix(cp[i], prefix) || !strings.HasSuffix(cp[i], suffix) {
			return false
		}
	}
	return true
}

// Hello asks the broker's hello, unless it asked less than a minute ago
// (force asks anyway), and returns its instance: a changed one bumps
// Generation. It counts toward no rate cap and logs nothing at the broker.
func (b *Broker) Hello(ctx context.Context, force bool) (string, error) {
	b.mu.Lock()
	if !force && !b.lastHello.IsZero() && b.now().Sub(b.lastHello) < brokerHelloEvery {
		inst := b.instance
		b.mu.Unlock()
		return inst, nil
	}
	b.lastHello = b.now()
	b.mu.Unlock()
	var out struct{}
	inst, err := b.do(ctx, brokerRequest{Op: "hello"}, &out)
	return inst, err
}

// Mint asks for an installation token of identity for repos with perms.
func (b *Broker) Mint(ctx context.Context, identity string, repos []string, perms map[string]string) (brokerToken, error) {
	var out struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}
	req := brokerRequest{Op: "mint", Identity: identity, Repositories: repos, Permissions: perms}
	if _, err := b.do(ctx, req, &out); err != nil {
		return brokerToken{}, err
	}
	exp, err := time.Parse("2006-01-02T15:04:05Z", out.ExpiresAt)
	switch {
	case !brokerTokenShape(out.Token):
		return brokerToken{}, &BrokerError{Op: "mint", Identity: identity, Word: "internal", Why: "the answer holds no token of the expected shape"}
	case err != nil || !exp.After(b.now()):
		return brokerToken{}, &BrokerError{Op: "mint", Identity: identity, Word: "internal", Why: "the answer holds no usable expires_at"}
	}
	return brokerToken{Token: out.Token, ExpiresAt: exp}, nil
}

// App asks for identity's App as GET /app shows it, and its policy.
func (b *Broker) App(ctx context.Context, identity string) (BrokerApp, error) {
	var out struct {
		App           appInfo      `json:"app"`
		IssuerMatches bool         `json:"issuer_matches"`
		Policy        BrokerPolicy `json:"policy"`
	}
	if _, err := b.do(ctx, brokerRequest{Op: "app", Identity: identity}, &out); err != nil {
		return BrokerApp{}, err
	}
	return BrokerApp{App: out.App, IssuerMatches: out.IssuerMatches, Policy: out.Policy}, nil
}

// Installation asks for identity's installation, as GitHub shows it.
func (b *Broker) Installation(ctx context.Context, identity string) (installationInfo, error) {
	var out struct {
		Installation installationInfo `json:"installation"`
	}
	if _, err := b.do(ctx, brokerRequest{Op: "installation", Identity: identity}, &out); err != nil {
		return installationInfo{}, err
	}
	return out.Installation, nil
}

// brokerTokenShape reports whether tok has the shape of a token the broker
// hands out: 20 to 4096 of [A-Za-z0-9_.-] (regexp caps a repeat at 1000).
func brokerTokenShape(tok string) bool {
	if len(tok) < 20 || len(tok) > 4096 {
		return false
	}
	return !strings.ContainsFunc(tok, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '.' && r != '-'
	})
}

// brokerRequest is one request line.
type brokerRequest struct {
	Op           string            `json:"op"`
	Identity     string            `json:"identity,omitempty"`
	Repositories []string          `json:"repositories,omitempty"`
	Permissions  map[string]string `json:"permissions,omitempty"`
}

var (
	brokerIdentityRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	brokerRepoRe     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	brokerInstanceRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// check refuses, before any connection (rule 3), a request the broker
// would answer bad_request or policy for by its shape alone: an identity
// outside its pattern, a mint without repositories or permissions, a
// repository name twice or outside its pattern, a permission it never
// mints, a level other than read or write.
func (r brokerRequest) check() error {
	if r.Op == "hello" {
		return nil
	}
	if !brokerIdentityRe.MatchString(r.Identity) {
		return errors.New("the identity's name is not one the key broker takes ([A-Za-z0-9][A-Za-z0-9._-]{0,63})")
	}
	if r.Op != "mint" {
		return nil
	}
	if len(r.Repositories) == 0 || len(r.Permissions) == 0 {
		return errors.New("a mint names no repositories or no permissions (token_repositories, token_permissions)")
	}
	seen := map[string]bool{}
	for _, repo := range r.Repositories {
		if !brokerRepoRe.MatchString(repo) || repo == "." || repo == ".." || seen[strings.ToLower(repo)] {
			return fmt.Errorf("repository %q is not a name the key broker takes, or named twice", repo)
		}
		seen[strings.ToLower(repo)] = true
	}
	for _, k := range slices.Sorted(maps.Keys(r.Permissions)) {
		if config.BrokerNeverMints(k) {
			return fmt.Errorf("the key broker never mints %s", k)
		}
		v := r.Permissions[k]
		if v != "read" && v != "write" {
			return fmt.Errorf("permission %s: %q is not read or write", k, v)
		}
		switch top := config.BrokerMintsAtMost(k); {
		case top == "":
			return fmt.Errorf("the key broker mints no %s (outside its allowlist)", k)
		case top == "read" && v == "write":
			return fmt.Errorf("the key broker mints %s at read at most", k)
		}
	}
	return nil
}

// key is what a refusal of the request is remembered by: its op, identity,
// repositories and permissions.
func (r brokerRequest) key() string {
	perms := make([]string, 0, len(r.Permissions))
	for _, k := range slices.Sorted(maps.Keys(r.Permissions)) {
		perms = append(perms, k+":"+r.Permissions[k])
	}
	repos := slices.Clone(r.Repositories)
	slices.Sort(repos)
	return r.Op + " " + r.Identity + " " + strings.Join(repos, ",") + " " + strings.Join(perms, ",")
}

// brokerAnswer is the part of an answer every op shares.
type brokerAnswer struct {
	OK         bool    `json:"ok"`
	Instance   string  `json:"instance"`
	Error      string  `json:"error"`
	Status     int     `json:"status"`
	RetryAfter float64 `json:"retry_after"`
	Why        string  `json:"why"`
}

// do sends req and decodes a successful answer into out, returning the
// broker's instance. It checks the place, the holds and the request first
// and never connects when one refuses; it records the instance, a rate
// hold and a refusal to answer from memory.
func (b *Broker) do(ctx context.Context, req brokerRequest, out any) (string, error) {
	if err := b.Place(); err != nil {
		return "", err
	}
	if err := req.check(); err != nil {
		return "", &BrokerError{Op: req.Op, Identity: req.Identity, Word: "bad_request", Why: err.Error(), Local: true}
	}
	if err := b.held(req); err != nil {
		return "", err
	}
	if req.Op != "hello" && b.instanceOf() == "" {
		// Learn the instance first: a refusal is then remembered against an
		// instance known before it, and the next one tells a restart.
		_, _ = b.Hello(ctx, true)
	}
	line, err := json.Marshal(req)
	if err != nil || len(line) > brokerLineMax {
		return "", &BrokerError{Op: req.Op, Identity: req.Identity, Word: "bad_request", Why: "the request line is over 16384 bytes", Local: true}
	}
	// A late token of the instance before a restart (a mint in flight
	// across it, so revoked) is asked for once more, of the new instance.
	for try := 0; ; try++ {
		inst, err := b.ask(ctx, req, append(line, '\n'), out)
		if !errors.Is(err, errBrokerStale) {
			return inst, err
		}
		if try > 0 {
			return "", &BrokerError{Op: req.Op, Identity: req.Identity, Word: "unavailable", Why: "the broker answered twice from before its restart"}
		}
	}
}

// errBrokerStale is ask's error for a successful answer, a token above
// all, of an instance from before the current one (observe).
var errBrokerStale = errors.New("a token of the key broker from before its restart")

// ask sends line, req encoded, and decodes the answer into out: its
// instance, a refusal (refuse), or errBrokerStale for a late token of an
// instance before the current one, whose out is left alone. A refusal
// names no instance (the broker's protocol), so it is never stale.
func (b *Broker) ask(ctx context.Context, req brokerRequest, line []byte, out any) (string, error) {
	raw, err := b.exchange(ctx, line)
	if err != nil {
		return "", &BrokerError{Op: req.Op, Identity: req.Identity, Word: "unavailable", Why: execx.Redact(err.Error())}
	}
	var ans brokerAnswer
	if err := json.Unmarshal(raw, &ans); err != nil {
		return "", &BrokerError{Op: req.Op, Identity: req.Identity, Word: "internal", Why: "the answer is not one JSON object"}
	}
	if !ans.OK {
		return "", b.refuse(req, ans)
	}
	if !brokerInstanceRe.MatchString(ans.Instance) {
		return "", &BrokerError{Op: req.Op, Identity: req.Identity, Word: "internal", Why: "the answer names no instance"}
	}
	if b.observe(ans.Instance) {
		return "", errBrokerStale
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return "", &BrokerError{Op: req.Op, Identity: req.Identity, Word: "internal", Why: "the answer has a field of an unexpected shape"}
	}
	return ans.Instance, nil
}

// exchange writes line on a new connection and reads the answer line,
// within brokerTimeout (or ctx's earlier deadline), at most
// brokerAnswerMax bytes. A connection closed without an answer line is
// an error.
func (b *Broker) exchange(ctx context.Context, line []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, brokerTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err // no connection at all for a ctx that already ended
	}
	// The dial and the line go whole, whatever ctx does meanwhile: a
	// connection closed with no bytes, or with part of a line, is a
	// bad_request from an allowed peer, and the broker pages its admin for
	// each one. Go's dialer closes a connection the kernel already queued
	// on the broker when its ctx ends as connect returns, so the dial runs
	// on a ctx of its own. Only the read of the answer ends with ctx.
	dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), brokerDialTimeout)
	conn, err := b.dial(dctx, b.socket)
	dcancel()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(brokerWriteTimeout))
	if _, err := conn.Write(line); err != nil {
		return nil, fmt.Errorf("write the request: %w", err)
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetReadDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.SetReadDeadline(time.Now()) })
	defer stop()
	got, err := bufio.NewReaderSize(io.LimitReader(conn, brokerAnswerMax+1), 4096).ReadBytes('\n')
	switch {
	case len(got) > brokerAnswerMax:
		return nil, errors.New("the answer is over 64 KiB")
	case errors.Is(err, io.EOF):
		return nil, errors.New("the connection closed without an answer line")
	case err != nil:
		return nil, fmt.Errorf("read the answer: %w", err)
	}
	return bytes.TrimSuffix(got, []byte("\n")), nil
}

// held is the refusal the broker would answer req with, from memory: a
// rate hold on its identity, a refused peer (any request), or the same
// request refused within brokerRefusedHold. Hello is held only for a
// refused peer.
func (b *Broker) held(req brokerRequest) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if r, ok := b.refused["peer"]; ok && now.Before(r.until) {
		e := r.err
		e.Op, e.Identity, e.Local = req.Op, req.Identity, true
		return &e
	}
	if req.Op == "hello" {
		return nil
	}
	if until, ok := b.holds[req.Identity]; ok && now.Before(until) {
		return &BrokerError{Op: req.Op, Identity: req.Identity, Word: "rate", RetryAfter: until.Sub(now).Round(time.Second), Local: true}
	}
	if r, ok := b.refused[req.key()]; ok && now.Before(r.until) {
		e := r.err
		e.Local = true
		return &e
	}
	return nil
}

// refuse records refusal ans of req (a rate hold, a refusal to answer from
// memory) and returns it as an error.
func (b *Broker) refuse(req brokerRequest, ans brokerAnswer) error {
	e := BrokerError{Op: req.Op, Identity: req.Identity, Word: ans.Error, Status: ans.Status, Why: execx.Redact(ans.Why)}
	if ans.RetryAfter > 0 {
		e.RetryAfter = time.Duration(max(ans.RetryAfter, 1) * float64(time.Second))
	}
	if e.Word == "policy" && e.Status == 0 {
		e.Status = 422
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	switch e.Word {
	case "rate":
		b.hold(req.Identity, now.Add(max(e.RetryAfter, time.Second)))
	case "github":
		if e.RetryAfter > 0 {
			b.hold(req.Identity, now.Add(e.RetryAfter))
		}
	case "peer":
		b.remember("peer", e, now)
	case "policy", "bad_request", "widened", "no_key":
		b.remember(req.key(), e, now)
	}
	return &e
}

// hold keeps every op of identity from the broker until until (b.mu held).
func (b *Broker) hold(identity string, until time.Time) {
	if b.holds == nil {
		b.holds = map[string]time.Time{}
	}
	b.holds[identity] = until
}

// remember answers key's requests with e from memory for brokerRefusedHold
// (b.mu held).
func (b *Broker) remember(key string, e BrokerError, now time.Time) {
	if b.refused == nil {
		b.refused = map[string]refusal{}
	}
	b.refused[key] = refusal{err: e, until: now.Add(brokerRefusedHold)}
}

// observe records the broker's instance: a change after the first means
// it restarted, which revoked its tokens and cleared its rate window, so
// Generation bumps and the holds and remembered refusals go. An instance
// from before the current one is a late token of a mint sent before a
// restart (revoked): stale, and nothing changes. Only successful answers
// name an instance, so only they come here.
func (b *Broker) observe(instance string) (stale bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.instance == instance:
	case b.instance == "":
		b.instance = instance
	case slices.Contains(b.past, instance):
		return true
	default:
		b.past = append(b.past, b.instance)
		if len(b.past) > brokerPastMax {
			b.past = b.past[len(b.past)-brokerPastMax:]
		}
		b.instance = instance
		b.gen++
		b.holds, b.refused = nil, nil
	}
	return false
}

// brokerPastMax is how many instances before the current one the client
// remembers to tell a late token of an old instance from a restart.
const brokerPastMax = 8
