package terminal

import (
	"errors"
	"testing"
)

func TestARoutedIDCarriesItsDestinationsPrefix(t *testing.T) {
	for _, c := range []struct{ backend, want string }{
		{BackendRex, "rex:"},
		{BackendHerdrCore, "hc:"},
		{BackendHerdr, "herdr:"},
		{"tmux", ""},
		{"", ""},
	} {
		if got := RoutePrefix(c.backend); got != c.want {
			t.Errorf("RoutePrefix(%q) = %q, want %q", c.backend, got, c.want)
		}
	}
	if got := Routed(BackendRex, "block:01a24a7c-2498-795e-87b1-bc883d259fa3"); got != "rex:block:01a24a7c-2498-795e-87b1-bc883d259fa3" {
		t.Errorf("a Rex id routed = %q", got)
	}
	if got := Routed(BackendHerdrCore, "t7"); got != "hc:t7" {
		t.Errorf("a herdr-core id routed = %q", got)
	}
	if got := Routed("", "w3"); got != "w3" {
		t.Errorf("an id of the daemon's own binding = %q, want it as its backend gave it", got)
	}
	if got := Routed(BackendRex, ""); got != "" {
		t.Errorf("no id routed = %q, want none", got)
	}
}

func TestAnIDWithoutAPrefixIsTheDaemonsOwnBindingsAndAnUnknownPrefixIsRefused(t *testing.T) {
	for _, c := range []struct {
		id, backend, rest string
	}{
		{"w3", "", "w3"},         // herdr's, as every row from before the router
		{"w1:p1", "", "w1:p1"},   // herdr's pane, its workspace's id before the colon
		{"w1H:t1", "", "w1H:t1"}, // herdr's tab
		{"herdr:w1:p2", BackendHerdr, "w1:p2"},
		{"p3-2", "", "p3-2"},       // a pane id with no colon
		{"t7", "", "t7"},           // herdr-core's address as the daemon's binding gave it
		{"mg-abcd", "", "mg-abcd"}, // herdr-core's group
		{"block:01a24a7c-2498-795e-87b1-bc883d259fa3", "", "block:01a24a7c-2498-795e-87b1-bc883d259fa3"}, // Rex's own, its kind in it
		{"window:01a24a7c-2498-795e-87b1-bc883d259fa3", "", "window:01a24a7c-2498-795e-87b1-bc883d259fa3"},
		{"rex:block:01a24a7c-2498-795e-87b1-bc883d259fa3", BackendRex, "block:01a24a7c-2498-795e-87b1-bc883d259fa3"},
		{"hc:t7", BackendHerdrCore, "t7"},
		{"herdr:w3", BackendHerdr, "w3"},
		{"", "", ""},
	} {
		backend, rest, err := Route(c.id)
		if err != nil || backend != c.backend || rest != c.rest {
			t.Errorf("Route(%q) = %q, %q, %v; want %q, %q", c.id, backend, rest, err, c.backend, c.rest)
		}
	}
	for _, id := range []string{"yours:p1", "review:w2", "tmux:%3", "Rex:block:x", "hc:", "rex:", "herdr:", "w:p1", "w-1:p1"} {
		if backend, rest, err := Route(id); !errors.Is(err, ErrRoute) {
			t.Errorf("Route(%q) = %q, %q, %v; want ErrRoute, never the daemon's binding", id, backend, rest, err)
		}
	}
}
