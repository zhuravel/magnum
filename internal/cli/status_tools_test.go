package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/slots"
)

// `magnum status` and doctor say which newer tool version does not work in a
// pool and which one its slots stay on, as information: nothing waits on
// you, and doctor's check passes.
func TestStatusAndDoctorNameAToolVersionThatDoesNotWorkYet(t *testing.T) {
	ctx := context.Background()
	_, st, d, _ := statusFixture(t)
	repo := "talkable/talkable"
	d.Config.PoolFor(repo).MiseTools = map[string]string{"ruby": "4"}
	const cause = "post_checkout: fatal error: 'jemalloc/jemalloc.h' file not found"
	set := func(key string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetKV(ctx, key, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	status := func() (statusReport, string) {
		t.Helper()
		r, err := statusGather(ctx, d, statusOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		statusRender(&b, r)
		return r, b.String()
	}
	doctor := func() doctorCheck {
		t.Helper()
		return doctorByName(doctorMiseTools(ctx, doctorDeps{Config: d.Config, Store: st}))["mise_tools "+repo]
	}
	set(slots.KVPoolTool(repo, "ruby"), slots.PoolTool{Version: "4.0.10"})
	if _, out := status(); strings.Contains(out, "tools:") {
		t.Fatalf("a tools line with no failed trial:\n%s", out)
	}
	if c := doctor(); c.Status != doctorPass {
		t.Fatalf("doctor = %+v", c)
	}
	before, _ := status()
	set(slots.KVPoolToolTrial(repo, "ruby"), slots.ToolTrial{Version: "4.1.0", Cause: cause})
	want := "ruby 4.1.0 does not work for " + repo + " yet (" + cause + "): slots stay on 4.0.10"
	r, out := status()
	if !strings.Contains(out, "tools:    "+want+"\n") || len(r.Attention) != len(before.Attention) {
		t.Fatalf("status lacks %q, or asks something of you (%+v):\n%s", want, r.Attention, out)
	}
	if c := doctor(); c.Status != doctorPass || c.Detail != want {
		t.Fatalf("doctor = %+v, want %q", c, want)
	}
	// A pool past the version, and a trial that proved nothing, say nothing.
	set(slots.KVPoolToolTrial(repo, "ruby"), slots.ToolTrial{Version: "4.1.0", Cause: cause, Unproven: true})
	if _, out := status(); strings.Contains(out, "tools:") {
		t.Fatalf("a trial that proved nothing blames the version:\n%s", out)
	}
	set(slots.KVPoolToolTrial(repo, "ruby"), slots.ToolTrial{Version: "4.1.0", Cause: cause})
	set(slots.KVPoolTool(repo, "ruby"), slots.PoolTool{Version: "4.1.1"})
	if _, out := status(); strings.Contains(out, "tools:") {
		t.Fatalf("an old trial is still named:\n%s", out)
	}
}
