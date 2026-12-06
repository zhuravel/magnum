package rexterm_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/terminal"
	"github.com/zhuravel/magnum/internal/terminal/rexterm"
)

// on is an adapter on the fake's endpoint ep, a bound one too.
func (f *fakeRex) on(ep terminal.Endpoint) *rexterm.Backend { return rexterm.NewWithRunner(f.run, ep) }

// bind is Bind of the fake's session labeled label, which the test needs to
// work.
func (f *fakeRex) bind(t *testing.T, label string) terminal.Endpoint {
	t.Helper()
	ep, err := f.backend(label).Bind(t.Context())
	if err != nil {
		t.Fatalf("Bind of %s: %v", label, err)
	}
	return ep
}

// creates are the session.create calls of the runs so far, each its payload.
func (f *fakeRex) creates(t *testing.T) []map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, r := range f.runs {
		if !slices.Contains(r.args, rexterm.BatchScript) {
			continue
		}
		var in struct {
			Calls []struct {
				Method  string         `json:"method"`
				Payload map[string]any `json:"payload"`
			} `json:"calls"`
		}
		if err := json.Unmarshal([]byte(r.stdin), &in); err != nil {
			t.Fatal(err)
		}
		for _, c := range in.Calls {
			if c.Method == "session.create" {
				out = append(out, c.Payload)
			}
		}
	}
	return out
}

// A bind finds the one session of its label and binds the endpoint to its
// full id, whatever other sessions the server has: the endpoint's backend,
// name and socket stay as given, nothing is made, and the session is found
// by session.list in one rex process, which names no session.
func TestABindFindsTheOneSessionOfItsLabel(t *testing.T) {
	f := newFakeRex(false)
	ctx := t.Context()
	f.addSession("alice's own")
	if _, _, err := f.backend("magnum-reviews").Open(ctx, terminal.GroupSpec{Label: "talkable-5"}); err != nil {
		t.Fatal(err)
	}
	f.addSession("magnum-factory")
	own := f.sessions[1].id
	f.reset()
	ep, err := f.backend("magnum-reviews").Bind(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := terminal.Endpoint{Backend: rexterm.BackendRex, Name: "magnum-reviews", Socket: fakeSocket, Scope: own}
	if ep != want {
		t.Fatalf("Bind = %+v, want %+v", ep, want)
	}
	if got := f.commands(); !slices.Equal(got, []string{"do -e <batch> --args - --json"}) {
		t.Fatalf("Bind ran %q, want one batch in no session", got)
	}
	if got := batchCallsOf(t, f.runs[0].stdin); got != "session.list {}" {
		t.Fatalf("Bind asked %s, want session.list alone", got)
	}
	if len(f.sessions) != 3 || len(f.creates(t)) > 0 {
		t.Fatalf("Bind of a session that exists made one: %d sessions", len(f.sessions))
	}
}

// batchCallsOf is batchCalls of a batch that names no session: each call's
// method and payload.
func batchCallsOf(t *testing.T, stdin string) string {
	t.Helper()
	var in struct {
		Calls []struct {
			Method  string         `json:"method"`
			Payload map[string]any `json:"payload"`
		} `json:"calls"`
	}
	if err := json.Unmarshal([]byte(stdin), &in); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range in.Calls {
		p, err := json.Marshal(c.Payload)
		if err != nil {
			t.Fatal(err)
		}
		if c.Payload == nil {
			p = []byte("{}")
		}
		out = append(out, c.Method+" "+string(p))
	}
	return strings.Join(out, " | ")
}

// A bind of a label no session has makes the session, labeled so and with
// no window (Rex makes a session with none when it is given none, probed),
// with an idempotency key of its own, and binds to its id; a second bind
// finds that session and makes nothing. Open on the bound endpoint then
// makes its first group in it.
func TestABindWithNoSessionMakesItOnceWithAKey(t *testing.T) {
	f := newFakeRex(false)
	ctx := t.Context()
	f.addSession("alice's own")
	ep := f.bind(t, "magnum-reviews")
	if len(f.sessions) != 2 || f.sessions[1].label != "magnum-reviews" || ep.Scope != f.sessions[1].id || len(f.sessions[1].windows) > 0 {
		t.Fatalf("Bind with no session of the label = %+v; sessions %+v; want the session made with no window and bound", ep, f.sessions)
	}
	creates := f.creates(t)
	if len(creates) != 1 {
		t.Fatalf("Bind made %d session.create calls, want 1", len(creates))
	}
	key, _ := creates[0]["idempotency_key"].(string)
	if creates[0]["label"] != "magnum-reviews" || key == "" || len(key) > 128 || creates[0]["initial_windows"] != nil {
		t.Fatalf("session.create's payload = %v; want the label, a key of 128 bytes at most and no window", creates[0])
	}
	f.reset()
	again := f.bind(t, "magnum-reviews")
	if again != ep || len(f.sessions) != 2 || len(f.creates(t)) > 0 {
		t.Fatalf("the second Bind = %+v (made %d), want %+v found", again, len(f.creates(t)), ep)
	}
	g, root, err := f.on(ep).Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	if err != nil || len(f.sessions) != 2 || len(f.sessions[1].windows) != 1 || f.sessions[1].windows[0].id != g.ID || root.Group != g.ID {
		t.Fatalf("Open on the bound endpoint = %+v, %v; sessions %+v", g, err, f.sessions)
	}
}

// Each bind that makes a session makes it with a key of its own: a key Rex
// already answered would give the earlier answer, the id of a session that
// may be gone by now.
func TestEachBindMakesItsSessionWithANewKey(t *testing.T) {
	f := newFakeRex(false)
	first := f.bind(t, "magnum-reviews")
	f.destroy(first.Scope)
	second := f.bind(t, "magnum-reviews")
	creates := f.creates(t)
	if len(creates) != 2 || creates[0]["idempotency_key"] == creates[1]["idempotency_key"] {
		t.Fatalf("two Binds that made a session asked %v, want two keys", creates)
	}
	if second.Scope == first.Scope || f.sessionOf(second.Scope) == nil {
		t.Fatalf("Bind after the session was destroyed = %+v, want the session it made (the first was %s)", second, first.Scope)
	}
}

// A session.create whose outcome is uncertain (rex was killed after it ran,
// or its own timeout ended it) is tried once more with the same key: Rex
// answers a repeated key with the earlier answer, so the server holds one
// session of the label, the one the endpoint is bound to.
func TestARetriedCreateWithTheSameKeyMakesNoSecondSession(t *testing.T) {
	for name, lost := range map[string]func() ([]byte, []byte, int, error){
		"rex killed": func() ([]byte, []byte, int, error) { return nil, nil, -1, errors.New("signal: killed") },
		"rex timed out": func() ([]byte, []byte, int, error) {
			return nil, []byte("Error: reading API control: context deadline exceeded\n"), 1, nil
		},
		"the answer is no JSON": func() ([]byte, []byte, int, error) {
			return []byte("{\"session_id\": \"session:01a2"), nil, 0, nil
		},
	} {
		f := newFakeRex(false)
		tries := 0
		b := rexterm.NewWithRunner(func(ctx context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
			out, stderr, code, err := f.run(ctx, stdin, args)
			if strings.Contains(string(stdin), "session.create") {
				if tries++; tries == 1 {
					return lost() // the server made the session; its answer never came
				}
			}
			return out, stderr, code, err
		}, terminal.Endpoint{Name: "magnum-reviews", Socket: fakeSocket})
		ep, err := b.Bind(t.Context())
		if err != nil {
			t.Fatalf("%s: Bind = %v, want the session the first try made", name, err)
		}
		creates := f.creates(t)
		if tries != 2 || len(creates) != 2 || creates[0]["idempotency_key"] != creates[1]["idempotency_key"] {
			t.Fatalf("%s: %d tries asked %v, want two with one key", name, tries, creates)
		}
		if len(f.sessions) != 1 || ep.Scope != f.sessions[0].id {
			t.Fatalf("%s: Bind = %+v with sessions %+v, want the one session bound", name, ep, f.sessions)
		}
	}
}

// A session.create that never reached the server, or that Rex refused (a
// 4xx answer: it checks a call before it acts), made nothing: it is not
// tried again, and Bind fails with Rex's words.
func TestACreateThatMadeNothingIsNotTriedAgain(t *testing.T) {
	f := newFakeRex(false)
	f.refuseCreate = "the server already has 64 sessions, as many as it allows (status=409 code=conflict)"
	_, err := f.backend("magnum-reviews").Bind(t.Context())
	if err == nil || !strings.Contains(err.Error(), "as many as it allows") || len(f.creates(t)) != 1 {
		t.Fatalf("Bind whose create Rex refused = %v after %d creates; want Rex's refusal after one", err, len(f.creates(t)))
	}
	f = newFakeRex(false)
	tries := 0
	b := rexterm.NewWithRunner(func(ctx context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
		if strings.Contains(string(stdin), "session.create") {
			tries++
			return nil, nil, -1, rexterm.NotStarted(errors.New("fork/exec rex: resource temporarily unavailable"))
		}
		return f.run(ctx, stdin, args)
	}, terminal.Endpoint{Name: "magnum-reviews", Socket: fakeSocket})
	if _, err := b.Bind(t.Context()); err == nil || tries != 1 || len(f.sessions) > 0 {
		t.Fatalf("Bind whose rex never started = %v after %d tries, %d sessions; want its error after one", err, tries, len(f.sessions))
	}
}

// Two sessions of the label are a refusal, never a guess: Bind names the
// label, the socket and both ids, says to rename all but one, is
// ErrUnavailable (never ErrNoServer nor ErrGone), and makes nothing. The
// label matches in any case, as Rex's -s finds a session by it: a session
// whose label differs only in case is the label's (a second one beside it
// would leave every lookup by the label ambiguous, Rex's exit 3), so with
// one of each case Bind refuses the pair, and one alone in another case is
// the one bound, with nothing made.
func TestTwoSessionsOfTheLabelAreRefused(t *testing.T) {
	f := newFakeRex(false)
	a, b := f.addSession("magnum-reviews"), f.addSession("magnum-reviews")
	f.reset()
	_, err := f.backend("magnum-reviews").Bind(t.Context())
	if !errors.Is(err, terminal.ErrUnavailable) || errors.Is(err, terminal.ErrNoServer) || errors.Is(err, terminal.ErrGone) {
		t.Fatalf("Bind with two sessions of the label = %v, want ErrUnavailable alone", err)
	}
	for _, want := range []string{`"magnum-reviews"`, fakeSocket, a, b, "rename all but one"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %q", err, want)
		}
	}
	if len(f.sessions) != 2 || len(f.creates(t)) > 0 {
		t.Fatalf("Bind with two sessions of the label made one: %d sessions", len(f.sessions))
	}
	f = newFakeRex(false)
	caps, own := f.addSession("MAGNUM-REVIEWS"), f.addSession("magnum-reviews")
	f.reset()
	_, err = f.backend("magnum-reviews").Bind(t.Context())
	if !errors.Is(err, terminal.ErrUnavailable) || !strings.Contains(err.Error(), caps) || !strings.Contains(err.Error(), own) ||
		!strings.Contains(err.Error(), `labeled "magnum-reviews" in any case`) || len(f.sessions) != 2 || len(f.creates(t)) > 0 {
		t.Fatalf("Bind beside a session of the label in capitals = %v, %d sessions; want both refused by their ids, nothing made", err, len(f.sessions))
	}
	f = newFakeRex(false)
	other := f.addSession("Magnum-Reviews")
	f.reset()
	if ep := f.bind(t, "magnum-reviews"); ep.Scope != other || len(f.sessions) != 1 || len(f.creates(t)) > 0 {
		t.Fatalf("Bind with a session of the label in other case alone = %+v, sessions %+v; want that one bound, nothing made", ep, f.sessions)
	}
}

// A bound endpoint's session must still be on the server: Bind gives the
// endpoint back as it is, whatever the session's label is now, and a
// session that is gone is ErrGone, named by its id and the label it was
// bound for, with nothing made, also when another session has that label
// now.
func TestABindOfABoundEndpointChecksItsSession(t *testing.T) {
	f := newFakeRex(false)
	ep := f.bind(t, "magnum-reviews")
	f.setSessionLabel(ep.Scope, "renamed by alice")
	f.addSession("magnum-reviews")
	f.reset()
	again, err := f.on(ep).Bind(t.Context())
	if err != nil || again != ep {
		t.Fatalf("Bind of a bound endpoint whose session was renamed = %+v, %v; want %+v", again, err, ep)
	}
	f.destroy(ep.Scope)
	_, err = f.on(ep).Bind(t.Context())
	if !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUnavailable) {
		t.Fatalf("Bind of a bound endpoint whose session is gone = %v, want ErrGone", err)
	}
	if want := "the Rex session " + ep.Scope + ", bound for label magnum-reviews, is gone"; !strings.Contains(err.Error(), want) {
		t.Fatalf("the error %q does not say %q", err, want)
	}
	if len(f.sessions) != 1 || len(f.creates(t)) > 0 {
		t.Fatalf("Bind of a gone session made one: sessions %+v", f.sessions)
	}
}

// A bound backend names its session by its full id alone, in every rex it
// runs: a person who renamed the session and another session that took its
// label since change nothing of where its calls go.
func TestABoundBackendReachesItsSessionByIDAfterARename(t *testing.T) {
	f := newFakeRex(false)
	ctx := t.Context()
	ep := f.bind(t, "magnum-reviews")
	b := f.on(ep)
	g, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := b.Split(ctx, root.ID, terminal.PaneSpec{Place: terminal.Below})
	if err != nil {
		t.Fatal(err)
	}
	f.setSessionLabel(ep.Scope, "renamed by alice")
	_, decoy, err := f.backend("magnum-reviews").Open(ctx, terminal.GroupSpec{Label: "decoy"}) // a new session takes the label
	if err != nil || len(f.sessions) != 2 {
		t.Fatalf("the decoy's Open = %v, sessions %+v", err, f.sessions)
	}
	f.setForeground(root.ID, agentProc) // Send prompts a program, never the shell
	f.print(root.ID, "row-1\nrow-2")
	f.reset()
	v, err := b.List(ctx)
	if err != nil || len(v.Groups) != 1 || v.Groups[0].ID != g.ID || len(v.Panes) != 2 {
		t.Fatalf("List of the renamed session = %+v, %v; want its group and two panes", v, err)
	}
	g2, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-6"})
	if err != nil || f.sessionOf(ep.Scope) == nil || len(f.sessionOf(ep.Scope).windows) != 2 || len(f.sessions[1].windows) != 1 {
		t.Fatalf("Open in the renamed session = %+v, %v; sessions %+v", g2, err, f.sessions)
	}
	for name, err := range map[string]error{
		"Get":         func() error { _, err := b.Get(ctx, root.ID); return err }(),
		"Read":        func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{}); return err }(),
		"Read lines":  func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{Lines: 2}); return err }(),
		"Read screen": func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{Source: terminal.Visible}); return err }(),
		"Run":         b.Run(ctx, root.ID, "echo hello"),
		"Keys":        b.Keys(ctx, root.ID, terminal.KeyCtrlC, "y"),
		"Send":        b.Send(ctx, root.ID, "hello\nfrom alice"),
		"Label":       b.Label(ctx, p.ID, "judge"),
		"Process":     func() error { _, err := b.Process(ctx, p.ID); return err }(),
		"Focus":       b.Focus(ctx, p.ID),
		"ClosePane":   b.ClosePane(ctx, p.ID),
		"CloseGroup":  b.CloseGroup(ctx, g2.ID),
	} {
		if err != nil {
			t.Errorf("%s in the renamed session: %v", name, err)
		}
	}
	for _, c := range f.commands() {
		if !strings.Contains(c, " -s "+ep.Scope+" ") {
			t.Errorf("a bound backend ran %q, not in its session by its id", c)
		}
	}
	if got := f.typedInto(root.ID); len(got) < 3 || len(f.typedInto(decoy.ID)) > 0 {
		t.Errorf("typed %q into the bound pane and %q into the decoy", got, f.typedInto(decoy.ID))
	}
}

// A bound backend whose session is gone makes nothing and reaches no other
// session, though another one has its label now: Open is ErrGone with
// nothing made and words that say the bound session is gone, List has no
// groups (as for a session that does not exist), and a call on its panes is
// ErrGone, never tried again by the label.
func TestABoundBackendWhoseSessionIsGoneMakesNothing(t *testing.T) {
	f := newFakeRex(false)
	ctx := t.Context()
	ep := f.bind(t, "magnum-reviews")
	b := f.on(ep)
	_, root, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"})
	if err != nil {
		t.Fatal(err)
	}
	f.destroy(ep.Scope)
	_, decoy, err := f.backend("magnum-reviews").Open(ctx, terminal.GroupSpec{Label: "decoy"})
	if err != nil {
		t.Fatal(err)
	}
	f.setForeground(decoy.ID, agentProc)
	f.reset()
	_, _, err = b.Open(ctx, terminal.GroupSpec{Label: "talkable-6"})
	if !errors.Is(err, terminal.ErrGone) || !strings.Contains(err.Error(), ep.Scope) || !strings.Contains(err.Error(), "is gone") {
		t.Fatalf("Open in a bound session that is gone = %v, want ErrGone naming it", err)
	}
	if len(f.sessions) != 1 || len(f.sessions[0].windows) != 1 || len(f.creates(t)) > 0 {
		t.Fatalf("Open in a bound session that is gone made something: sessions %+v", f.sessions)
	}
	if v, err := b.List(ctx); err != nil || len(v.Groups)+len(v.Panes) > 0 {
		t.Fatalf("List of a bound session that is gone = %+v, %v; want no groups", v, err)
	}
	for name, err := range map[string]error{
		"Get":        func() error { _, err := b.Get(ctx, root.ID); return err }(),
		"Read":       func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{}); return err }(),
		"Read tail":  func() error { _, err := b.Read(ctx, root.ID, terminal.ReadSpec{Lines: 3}); return err }(),
		"Run":        b.Run(ctx, root.ID, "echo hello"),
		"Keys":       b.Keys(ctx, root.ID, "y"),
		"Send":       b.Send(ctx, root.ID, "hello"),
		"Decoy Run":  b.Run(ctx, decoy.ID, "echo hello"),
		"Decoy Send": b.Send(ctx, decoy.ID, "hello"),
	} {
		if !errors.Is(err, terminal.ErrGone) || errors.Is(err, terminal.ErrUncertain) {
			t.Errorf("%s in a bound session that is gone = %v, want ErrGone and certain", name, err)
		}
	}
	for _, c := range f.commands() {
		if !strings.Contains(c, " -s "+ep.Scope+" ") {
			t.Errorf("a bound backend ran %q, not in its session by its id", c)
		}
	}
	if got := f.typedInto(decoy.ID); len(got) > 0 {
		t.Errorf("typed %q into the session that took the label", got)
	}
}

// New takes a Scope only when it is a full Rex session id, "session:" and a
// UUID as Rex prints it: -s also finds a session by its label, its position
// and the end of its id, so any other name could reach another session.
func TestNewRefusesAScopeThatIsNoFullSessionID(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const id = "session:01a24a7c-2498-795e-87b1-bc883d259fa3"
	for _, row := range []struct {
		scope string
		ok    bool
	}{
		{id, true},
		{"", true},
		{"magnum-reviews", false},
		{"2", false},
		{id[len(id)-8:], false},
		{"block:01a24a7c-2498-795e-87b1-bc883d259fa3", false},
		{"session:01A24A7C-2498-795E-87B1-BC883D259FA3", false},
		{id + "\n", false},
		{" " + id, false},
		{"session:00000000-0000-0000-0000-000000000000", false},
	} {
		b, err := rexterm.New(bin, terminal.Endpoint{Name: "magnum-reviews", Socket: "/tmp/rex.sock", Scope: row.scope})
		if (err == nil) != row.ok {
			t.Errorf("New with the scope %q = %v", row.scope, err)
		}
		if err != nil && !errors.Is(err, terminal.ErrInvalidInput) {
			t.Errorf("New with the scope %q = %v, want ErrInvalidInput", row.scope, err)
		}
		if err == nil && b.Endpoint().Scope != row.scope {
			t.Errorf("New with the scope %q: endpoint %+v", row.scope, b.Endpoint())
		}
	}
}

// With no server at the socket Bind is no server, as every call is, and
// asks for no session.
func TestABindWithNoServerIsNoServer(t *testing.T) {
	f := newFakeRex(false)
	f.stop()
	_, err := f.backend("magnum-reviews").Bind(t.Context())
	if !errors.Is(err, terminal.ErrNoServer) || !errors.Is(err, terminal.ErrUnavailable) {
		t.Fatalf("Bind with no server = %v, want ErrNoServer and ErrUnavailable", err)
	}
	if len(f.creates(t)) > 0 {
		t.Fatal("Bind with no server asked for a session")
	}
}

// Bind refuses an id Rex names that is no full session id: an endpoint
// bound to it would be refused by New, or name a session by its label.
func TestABindRefusesAnIDThatIsNoFullSessionID(t *testing.T) {
	f := newFakeRex(false)
	id := f.addSession("magnum-reviews")
	b := rexterm.NewWithRunner(func(ctx context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
		out, stderr, code, err := f.run(ctx, stdin, args)
		return []byte(strings.ReplaceAll(string(out), id, "magnum-reviews")), stderr, code, err
	}, terminal.Endpoint{Name: "magnum-reviews", Socket: fakeSocket})
	if ep, err := b.Bind(t.Context()); err == nil || !strings.Contains(err.Error(), "no full session id") {
		t.Fatalf("Bind to an id that is no full session id = %+v, %v; want a refusal", ep, err)
	}
}

// Bind and Open of one backend take turns: a Bind that lists the sessions
// while the backend's Open is making the session would make a second one.
func TestBindWaitsForTheBackendsOpen(t *testing.T) {
	f := newFakeRex(false)
	ctx := t.Context()
	var b *rexterm.Backend
	listed := make(chan struct{}, 1)
	bound := make(chan error, 1)
	started := false
	b = rexterm.NewWithRunner(func(c context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
		if strings.Contains(string(stdin), `"session.list"`) {
			listed <- struct{}{}
		}
		if strings.Contains(string(stdin), "initial_windows") && !started { // Open found no session and makes it now
			started = true
			go func() { _, err := b.Bind(ctx); bound <- err }()
			select { // a Bind that does not wait lists the sessions now
			case <-listed:
			case <-time.After(200 * time.Millisecond):
			}
		}
		return f.run(c, stdin, args)
	}, terminal.Endpoint{Name: "magnum-reviews", Socket: fakeSocket})
	if _, _, err := b.Open(ctx, terminal.GroupSpec{Label: "talkable-5"}); err != nil {
		t.Fatal(err)
	}
	if err := <-bound; err != nil {
		t.Fatal(err)
	}
	if len(f.sessions) != 1 {
		t.Fatalf("Bind beside the backend's Open made %d sessions of the label, want 1", len(f.sessions))
	}
}
