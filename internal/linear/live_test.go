package linear

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/jira"
)

// The answers the client's classes rest on, against Linear itself: the key
// is taken (viewer), an issue it can see reads as a ticket, and a key of the
// same team that has no issue is ClassNotFound (the "Entity not found" error,
// whatever HTTP status it comes with). Read only (three POSTs of queries),
// and only with MAGNUM_LIVE_LINEAR=1 and the path of a file holding a
// personal API key and an issue's key in MAGNUM_LIVE_LINEAR_TOKEN_FILE and
// MAGNUM_LIVE_LINEAR_KEY (the key file's path, never the API key itself);
// the gate never sets them.
func TestLiveLinearAnswersAsTheClientReadsThem(t *testing.T) {
	if os.Getenv("MAGNUM_LIVE_LINEAR") != "1" {
		t.Skip("set MAGNUM_LIVE_LINEAR=1 and MAGNUM_LIVE_LINEAR_TOKEN_FILE and _KEY to read a real issue")
	}
	key := os.Getenv("MAGNUM_LIVE_LINEAR_KEY")
	c := &Client{Runner: &execx.Real{}, TokenFile: os.Getenv("MAGNUM_LIVE_LINEAR_TOKEN_FILE")}
	if err := c.Viewer(t.Context()); err != nil {
		t.Fatalf("viewer: %v", err)
	}
	tk, err := c.Ticket(t.Context(), key)
	if err != nil {
		t.Fatalf("%s: %v", key, err)
	}
	if tk.Key == "" || tk.Summary == "" || !strings.HasPrefix(tk.URL, "https://linear.app/") || tk.Type != "" {
		t.Errorf("%s reads as key %q, title of %d bytes, URL %q, type %q", key, tk.Key, len(tk.Summary), tk.URL, tk.Type)
	}
	team, _, _ := strings.Cut(key, "-")
	_, err = c.Ticket(t.Context(), team+"-999999999")
	if je, ok := errors.AsType[*jira.Error](err); !ok || je.Class != jira.ClassNotFound {
		t.Errorf("a key with no issue: %v, want class %s", err, jira.ClassNotFound)
	}
}
