package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum heartbeat --dry-run` asks the factory's daemon what the
// heartbeat's next sweep would do and prints its answer; `magnum
// heartbeat` asks for a sweep now. The daemon's refusal is the command's
// error, and an argument is refused.
func TestHeartbeatAsksTheFactoryForASweepOrItsDryRun(t *testing.T) {
	storetest.Serial(t)
	var got []factory.HeartbeatPayload
	refuse := false
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		if q.Kind != factory.ReqHeartbeat {
			t.Errorf("request kind %q", q.Kind)
		}
		var p factory.HeartbeatPayload
		if err := json.Unmarshal(q.Payload, &p); err != nil {
			t.Error(err)
		}
		got = append(got, p)
		if refuse {
			return registry.RequestFailed, "the heartbeat is off ([factory.heartbeat] enabled = false): nothing ran"
		}
		return registry.RequestDone, "dry run: the heartbeat's next sweep finds nothing to do"
	})
	if code := dt.run("heartbeat", "--dry-run"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if len(got) != 1 || got[0] != (factory.HeartbeatPayload{DryRun: true, Surface: "cli"}) ||
		!strings.Contains(dt.stdout.String(), "finds nothing to do") {
		t.Fatalf("payloads %+v, stdout %q", got, dt.stdout)
	}
	refuse = true
	if code := dt.run("heartbeat"); code != 1 || !strings.Contains(dt.stderr.String(), "enabled = false") {
		t.Fatalf("a refused sweep: exit %d, stderr %s", code, dt.stderr)
	}
	if len(got) != 2 || got[1].DryRun {
		t.Errorf("payloads %+v, want a sweep second", got)
	}
	if code := dt.run("heartbeat", "now"); code == 0 {
		t.Error("heartbeat with an argument went through")
	}
}
