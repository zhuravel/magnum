package terminal

// The ids of a routed destination (bridge S13). The review daemon drives
// magnum's panes on more than one destination at once: its own binding,
// whose ids the registry records as the backend gave them (so every row
// from before the router stays the binding's), and each destination a
// [[watch]] panes selects apart from it, whose ids carry that
// destination's prefix: "rex:", "hc:", and "herdr:" where the daemon's own
// binding is not herdr. Every server numbers its own ids, so a prefix is
// what keeps one destination's ids from naming another's panes. Route is
// the one parser of a prefix: an id with no prefix is the binding's, and an
// unknown prefix is an error, never herdr's. A guard's prefixes (herdr's
// GuardView: "yours:", "review:") are none of these: Route refuses them.

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrRoute is the error of an id that names no destination the router
// knows: its prefix is none of RoutePrefix's, or it names nothing after
// its prefix.
var ErrRoute = errors.New("terminal id names no known destination")

// routePrefixes are the backends' prefixes, RoutePrefix's.
var routePrefixes = map[string]string{BackendRex: "rex:", BackendHerdrCore: "hc:", BackendHerdr: "herdr:"}

// nativeKinds are the heads that a backend's own ids carry before a colon:
// Rex's full ids (block:, window:, session: and a UUID). Such an id has no
// route prefix: it is the daemon's own binding's, as one of herdr's is
// (herdrHead).
var nativeKinds = []string{"block", "window", "session"}

// herdrHead reports whether head, an id's part before its first colon, is
// a herdr workspace's id ("w1", "w1H"), which herdr's tab and pane ids
// carry ("w1:t1", "w1:p2"): the daemon's own binding's, never a prefix.
func herdrHead(head string) bool {
	rest, ok := strings.CutPrefix(head, "w")
	return ok && rest != "" && strings.IndexFunc(rest, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	}) < 0
}

// RoutePrefix is the prefix of the ids of the destination on backend that a
// router drives beside the daemon's own binding: "rex:", "hc:" or "herdr:";
// "" for a backend no build has.
func RoutePrefix(backend string) string { return routePrefixes[backend] }

// Routed is id of backend's destination as the router gives it: its prefix
// and id. An empty backend is the daemon's own binding, whose ids carry no
// prefix; an empty id stays empty.
func Routed(backend, id string) string {
	if id == "" || backend == "" {
		return id
	}
	return RoutePrefix(backend) + id
}

// Route splits id into the backend of the routed destination its prefix
// names and the id that backend gave: "" and id itself for an id with no
// prefix, the daemon's own binding's (no colon, a herdr workspace's id
// before it, or a full Rex id's kind). An id whose head before its first colon is neither a route
// prefix nor such a kind, or that names nothing after its prefix, is
// ErrRoute.
func Route(id string) (backend, rest string, err error) {
	head, tail, ok := strings.Cut(id, ":")
	if !ok {
		return "", id, nil
	}
	for b, p := range routePrefixes {
		if head+":" != p {
			continue
		}
		if tail == "" {
			return "", "", fmt.Errorf("%q names no %s id after its prefix: %w", id, b, ErrRoute)
		}
		return b, tail, nil
	}
	if slices.Contains(nativeKinds, head) || herdrHead(head) {
		return "", id, nil
	}
	return "", "", fmt.Errorf("%.80q: its prefix %q names no destination of magnum's panes: %w", id, head+":", ErrRoute)
}
