package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// `magnum factory stack <B> --on <A>` names both tasks and what happens and
// asks y/N on a terminal: only y sends the request, with both tasks;
// --dry-run says it and sends nothing; a stack the factory refuses (A with
// no ready card) is refused before any question; --on and --off take one
// of them.
func TestFactoryStackAsksYNThenSendsTheRequest(t *testing.T) {
	storetest.Serial(t)
	var got factory.StackPayload
	sent := 0
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		sent++
		if q.Kind != factory.ReqStack {
			t.Errorf("request kind %q", q.Kind)
		}
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "PR-12581 is stacked on PR-12580"
	})
	a := finishTask(t, dt, "PR-12580", registry.TaskNeedsYou, "ready", false)
	b := finishTask(t, dt, "PR-12581", registry.TaskActive, "coding", false)
	finishTask(t, dt, "PR-12582", registry.TaskActive, "coding", false)
	dir := dt.ctx.Layout.FactoryTaskDir(a.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	card, _ := json.Marshal(factory.ReadyCardFile{Revision: 1, Head: strings.Repeat("ab", 20)})
	if err := os.WriteFile(filepath.Join(dir, "ready-card.json"), card, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(input string, tty bool, args ...string) int {
		dt.stdout.Reset()
		dt.stderr.Reset()
		finishTerminal(t, tty, input)
		return dt.run("factory", append([]string{"stack"}, args...)...)
	}
	const ask = "Stack PR-12581 on PR-12580: PR-12581's base becomes PR-12580's reviewed head abababababab"
	if code := run("", false, "PR-12581", "--on", "PR-12580", "--dry-run"); code != 0 || sent != 0 ||
		!strings.Contains(dt.stdout.String(), "dry-run: "+ask) {
		t.Fatalf("--dry-run: exit %d, %d sent, stdout %q, stderr %q", code, sent, dt.stdout, dt.stderr)
	}
	if code := run("n\n", true, "PR-12581", "--on", "PR-12580"); code != 1 || sent != 0 || !strings.Contains(dt.stderr.String(), ask) {
		t.Fatalf("n: exit %d, %d sent, stderr %q", code, sent, dt.stderr)
	}
	if code := run("y\n", true, "PR-12581", "--on", "PR-12580"); code != 0 || sent != 1 ||
		got != (factory.StackPayload{TaskID: b.ID, On: a.ID, Surface: "cli"}) || !strings.Contains(dt.stdout.String(), "PR-12581 is stacked on PR-12580") {
		t.Fatalf("y: exit %d, %d sent, payload %+v, stdout %q, stderr %q", code, sent, got, dt.stdout, dt.stderr)
	}
	if code := run("y\n", true, "PR-12581", "--on", "PR-12582"); code != 1 || sent != 1 ||
		!strings.Contains(dt.stderr.String(), "PR-12582 has no ready card yet: stack on it once its local review passed") {
		t.Fatalf("on a task with no card: exit %d, %d sent, stderr %q", code, sent, dt.stderr)
	}
	for _, bad := range [][]string{{"PR-12581"}, {"PR-12581", "--on", "PR-12580", "--off"}, {}} {
		if code := run("y\n", true, bad...); code == 0 || sent != 1 {
			t.Errorf("stack %q went through", bad)
		}
	}
}
