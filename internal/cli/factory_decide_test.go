package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// seedReadyCard makes task PR-12360 in the factory registry of dt, waiting
// at card 2 of its ready stage, and a queued task behind it.
func seedReadyCard(t *testing.T, dt *daemonGroupTest) (registry.Task, factory.ReadyCardFile) {
	t.Helper()
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	ctx := context.Background()
	task, err := reg.CreateTask(ctx, registry.Task{JiraKey: "PR-12360", Kind: "bug", Repo: "talkable/talkable", Title: "Custom activities lose points",
		State: registry.TaskNeedsYou, Stage: "ready", Branch: "zhuravel-PR-12360-activity-points-on-copy", WaitsWho: "you",
		WaitsWhat: "ready to push (card 2): PR-12360 Custom activities lose points"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.CreateTask(ctx, registry.Task{JiraKey: "PR-12388", Kind: "bug", Repo: "talkable/talkable", State: registry.TaskQueued,
		WaitsWho: "copy", WaitsWhat: "all 3 busy"}); err != nil {
		t.Fatal(err)
	}
	card := factory.ReadyCardFile{Revision: 2, Drawn: time.Date(2026, 11, 4, 9, 1, 0, 0, time.UTC), Head: strings.Repeat("c", 40),
		Base: strings.Repeat("b", 40), ReportHash: strings.Repeat("e", 64), DiffHash: strings.Repeat("d", 40), Branch: task.Branch,
		Title: "PR-12360 Custom activities lose points", Copy: "talkable.factory3", Flags: []string{"sensitive: Gemfile.lock"},
		Review: factory.ReviewSummary{Exit: registry.ExitClean, Rounds: 2, Head: strings.Repeat("c", 40)}}
	b, _ := json.Marshal(card)
	dir := dt.ctx.Layout.FactoryTaskDir(task.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ready-card.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	return task, card
}

// `magnum factory decide <task>` prints the ready card and its y/N
// sentence; with a choice and --card, the revision you read, it sends what
// that card showed, and a card drawn since is refused.
func TestFactoryDecideSendsTheCardYouRead(t *testing.T) {
	storetest.Serial(t)
	var got factory.DecidePayload
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		if q.Kind != factory.ReqDecide {
			t.Errorf("request kind %q", q.Kind)
		}
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "PR-12360: pushes it"
	})
	task, card := seedReadyCard(t, dt)

	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out := dt.stdout.String()
	for _, want := range []string{"card 2", card.Title, "sensitive: Gemfile.lock",
		"Push zhuravel-PR-12360-activity-points-on-copy and open the PR? This frees talkable.factory3, and PR-12388 starts. y/N",
		"--card 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("the card lacks %q:\n%s", want, out)
		}
	}

	dt.stdout.Reset()
	read := time.Now()
	if code := dt.run("factory", "decide", "PR-12360", "push", "--card", "2"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if got.TaskID != task.ID || got.Choice != factory.ChoicePush || got.HeadSHA != card.Head || got.ReportHash != card.ReportHash ||
		got.DiffHash != card.DiffHash || got.Surface != "cli" {
		t.Fatalf("payload %+v, want what card 2 showed", got)
	}
	if got.Shown.Before(read) || got.Shown.After(time.Now()) { // the command's read of the card, never its drawing
		t.Fatalf("shown %v, want the time the command read the card (after %v), not its drawing %v", got.Shown, read, card.Drawn)
	}

	// A drop is bound to no card, as the daemon takes it: a stale --card, or
	// none, still drops.
	for _, args := range [][]string{{"drop", "--card", "1"}, {"drop"}} {
		got = factory.DecidePayload{}
		if code := dt.run("factory", append([]string{"decide", "PR-12360"}, args...)...); code != 0 || got.Choice != factory.ChoiceDrop ||
			got.TaskID != task.ID {
			t.Fatalf("decide %q: exit %d, stderr %s, payload %+v, want the drop sent", args, code, dt.stderr, got)
		}
	}

	got = factory.DecidePayload{}
	dt.stderr.Reset()
	if code := dt.run("factory", "decide", "PR-12360", "send_back", "--card", "1", "--reason", "scope", "--note", "keep archived out"); code != 1 ||
		!strings.Contains(dt.stderr.String(), "card 2") || got.TaskID != 0 {
		t.Fatalf("a decision on card 1 while card 2 is drawn: exit %d, stderr %s, payload %+v", code, dt.stderr, got)
	}
	if code := dt.run("factory", "decide", "PR-12360", "send_back", "--card", "2", "--reason", "scope", "--note", "keep archived out"); code != 0 ||
		got.Choice != factory.ChoiceSendBack || got.Reason != "scope" || got.Note != "keep archived out" {
		t.Fatalf("send back: exit %d, stderr %s, payload %+v", code, dt.stderr, got)
	}
	// The reason known takes no note: the factory writes it from the card's
	// known defects.
	got = factory.DecidePayload{}
	if code := dt.run("factory", "decide", "PR-12360", "send_back", "--card", "2", "--reason", factory.ReasonKnown); code != 0 ||
		got.Choice != factory.ChoiceSendBack || got.Reason != factory.ReasonKnown || got.Note != "" {
		t.Fatalf("send back of the known defects: exit %d, stderr %s, payload %+v", code, dt.stderr, got)
	}
	for _, bad := range [][]string{{"push"}, {"merge", "--card", "2"}, {"send_back", "--card", "2", "--note", "x"},
		{"send_back", "--card", "2", "--reason", factory.ReasonKnown, "--note", "my words"}} {
		if code := dt.run("factory", append([]string{"decide", "PR-12360"}, bad...)...); code == 0 {
			t.Errorf("decide %q went through", bad)
		}
	}
}

// The card `magnum factory decide <task>` prints names the factory's
// recommendation and why, as the screen's card does once you read the
// diff, and a decision on that card carries it, so the factory records
// that it was shown and whether you took it.
func TestFactoryDecideSendsTheRecommendationItsCardShowed(t *testing.T) {
	storetest.Serial(t)
	var got factory.DecidePayload
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "done"
	})
	seedReadyCard(t, dt)
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if out, want := dt.stdout.String(), "recommends push: the local review ended clean after 2 rounds and the factory's proof holds at cccccccc"; !strings.Contains(out, want) {
		t.Errorf("the card lacks %q:\n%s", want, out)
	}
	if code := dt.run("factory", "decide", "PR-12360", "send_back", "--card", "2", "--reason", "scope", "--note", "keep archived out"); code != 0 ||
		got.Choice != factory.ChoiceSendBack || got.Recommended != factory.ChoicePush {
		t.Fatalf("send back: exit %d, stderr %s, payload %+v, want the card's recommendation, push", code, dt.stderr, got)
	}
}

// While [factory] push_when_recommended is on, the card `magnum factory
// decide <task>` prints says that the factory pushes it by itself at the
// next tick, on its own line and in the push's y/N, for a card the rule
// pushes; with the key off it says nothing of it.
func TestFactoryDecideSaysYourStandingRulePushesTheCard(t *testing.T) {
	storetest.Serial(t)
	dt := newFactoryStartTest(t, 250, func(registry.Request) (string, string) { return registry.RequestDone, "" })
	seedReadyCard(t, dt)
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if out := dt.stdout.String(); strings.Contains(out, "standing rule") {
		t.Errorf("the card with the key off names the rule:\n%s", out)
	}
	cfg := *dt.ctx.preset
	cfg.Factory.PushWhenRecommended = true
	dt.ctx.preset = &cfg
	dt.stdout.Reset()
	// No factory daemon runs: config.toml's key is on, but no tick comes.
	daemonSys.FactoryPID = func(paths.Layout) (int, error) { return 0, nil }
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if out, want := dt.stdout.String(), "rule     your standing rule pushes it when the factory daemon runs with the rule on\n"; !strings.Contains(out, want) ||
		strings.Contains(out, factory.RulePushWords) {
		t.Errorf("the card with no daemon: want %q and no promise of the next tick:\n%s", want, out)
	}
	// A daemon runs with the key on and holds nothing: the next tick pushes it.
	daemonSys.FactoryPID = func(paths.Layout) (int, error) { return os.Getpid(), nil }
	writeRuleRecord(t, dt, factory.RuleRecord{PID: os.Getpid(), PushWhenRecommended: true})
	dt.stdout.Reset()
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out := dt.stdout.String()
	for _, want := range []string{"rule     " + factory.RulePushWords + "\n",
		"Push zhuravel-PR-12360-activity-points-on-copy and open the PR? This frees talkable.factory3, and PR-12388 starts. " +
			"The factory pushes it by itself at the next tick, by your standing rule. y/N"} {
		if !strings.Contains(out, want) {
			t.Errorf("the card lacks %q:\n%s", want, out)
		}
	}

	// The running daemon holds a pause (its holds.json): the card says the
	// rule pushes it once the pause lifts, never at the next tick.
	holds := dt.ctx.Layout.FactoryHolds()
	if err := os.WriteFile(holds, []byte(`[{"Kind": "pause", "Reason": "paused by you (lunch)"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	dt.stdout.Reset()
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if out, want := dt.stdout.String(), "rule     your standing rule pushes it once the pause lifts (paused by you (lunch))\n"; !strings.Contains(out, want) ||
		strings.Contains(out, factory.RulePushWords) {
		t.Errorf("the card under a pause: want %q:\n%s", want, out)
	}
	if err := os.Remove(holds); err != nil {
		t.Fatal(err)
	}

	// A factory daemon runs, started with the key off (its rule.json): the
	// card says what it does, not config.toml, and that the change takes
	// effect at the next install.
	daemonSys.FactoryPID = func(paths.Layout) (int, error) { return os.Getpid(), nil }
	writeRuleRecord(t, dt, factory.RuleRecord{PID: os.Getpid(), PushWhenRecommended: false})
	dt.stdout.Reset()
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out = dt.stdout.String()
	if want := "rule     config.toml sets push_when_recommended = true, the running factory daemon runs with false: the change takes " +
		"effect at the next `magnum factory install`\n"; !strings.Contains(out, want) || strings.Contains(out, factory.RulePushWords) ||
		strings.Contains(out, "by your standing rule. y/N") {
		t.Errorf("the card with the daemon's key off: want %q and no promise of the push:\n%s", want, out)
	}

	// The daemon runs with the key on and refused the rule's push of card 2:
	// the card says that the rule could not push it, why, and that it waits
	// for you, never that the factory pushes it at the next tick.
	writeRuleRecord(t, dt, factory.RuleRecord{PID: os.Getpid(), PushWhenRecommended: true})
	refusal := `{"card": 2, "head": "` + strings.Repeat("c", 40) + `", "why": "the remote branch moved"}`
	if err := os.WriteFile(filepath.Join(dt.ctx.Layout.FactoryTaskDir(1), "rule-refusal.json"), []byte(refusal), 0o600); err != nil {
		t.Fatal(err)
	}
	dt.stdout.Reset()
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out = dt.stdout.String()
	if want := "rule     your standing rule could not push this card (the remote branch moved): it waits for you\n"; !strings.Contains(out, want) ||
		strings.Contains(out, factory.RulePushWords) {
		t.Errorf("the card the rule could not push: want %q:\n%s", want, out)
	}
}

// writeRuleRecord writes rule.json, the key a factory daemon runs with, as
// rec says it.
func writeRuleRecord(t *testing.T, dt *daemonGroupTest, rec factory.RuleRecord) {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dt.ctx.Layout.FactoryRule(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The card `magnum factory decide <task>` prints has its QA line, as the
// screen's does: what the QA run that passed at its head found.
func TestFactoryDecidePrintsTheCardsQALine(t *testing.T) {
	storetest.Serial(t)
	dt := newFactoryStartTest(t, 250, func(registry.Request) (string, string) { return registry.RequestDone, "" })
	task, card := seedReadyCard(t, dt)
	card.QA = &factory.QAResult{Run: 1, Pages: 3, Head: card.Head, Outcome: factory.QAOutcomeClean, Walked: true,
		Accepted: []factory.QADefect{{Class: factory.QAFlow, Severity: "P2"}}}
	b, _ := json.Marshal(card)
	if err := os.WriteFile(filepath.Join(dt.ctx.Layout.FactoryTaskDir(task.ID), "ready-card.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	if out, want := dt.stdout.String(), "qa       passed with 1 defect accepted by you: 3 pages walked at ccccccc, 0 notes\n"; !strings.Contains(out, want) {
		t.Errorf("the card lacks %q:\n%s", want, out)
	}
}

// The card `magnum factory decide <task>` prints of a task stacked on one
// not pushed yet draws the screen's STACK line first among its FLAGS and,
// in place of the push's sentence and its offer, why the push waits: the
// daemon refuses that push (stackPushRefusal), so the card never offers
// it, nor recommends it, and a send back records no recommendation.
func TestFactoryDecidePrintsTheStackAndNoPushOfAStackedTask(t *testing.T) {
	storetest.Serial(t)
	var got factory.DecidePayload
	dt := newFactoryStartTest(t, 250, func(q registry.Request) (string, string) {
		if err := json.Unmarshal(q.Payload, &got); err != nil {
			t.Error(err)
		}
		return registry.RequestDone, "done"
	})
	task, _ := seedReadyCard(t, dt)
	reg, err := registry.Open(dt.ctx.Layout.FactoryDB(), registry.Options{})
	if err != nil {
		t.Fatal(err)
	}
	below, err := reg.CreateTask(context.Background(), registry.Task{JiraKey: "PR-12910", Kind: "bug", Repo: "talkable/talkable",
		State: registry.TaskNeedsYou, Stage: "ready", WaitsWho: "you", WaitsWhat: "ready to push (card 1): PR-12910"})
	reg.Close()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"on": below.ID, "key": "PR-12910", "branch": "zhuravel-PR-12910-points", "base": strings.Repeat("a", 40),
		"stacked": time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)})
	if err := os.WriteFile(filepath.Join(dt.ctx.Layout.FactoryTaskDir(task.ID), "stack.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if code := dt.run("factory", "decide", "PR-12360"); code != 0 {
		t.Fatalf("exit %d, stderr %s", code, dt.stderr)
	}
	out := dt.stdout.String()
	for _, want := range []string{"flags    stacked on PR-12910 (not pushed yet)\n         sensitive: Gemfile.lock\n",
		"push is not offered: waits for PR-12910 to be pushed: it is stacked on it",
		"decide with `magnum factory decide " + strconv.FormatInt(task.ID, 10) + " send_back --card 2"} {
		if !strings.Contains(out, want) {
			t.Errorf("the card lacks %q:\n%s", want, out)
		}
	}
	for _, not := range []string{"push --card", "Push zhuravel-PR-12360", "recommends push"} {
		if strings.Contains(out, not) {
			t.Errorf("the card of a task whose push waits has %q:\n%s", not, out)
		}
	}
	if code := dt.run("factory", "decide", "PR-12360", "send_back", "--card", "2", "--reason", "scope", "--note", "keep archived out"); code != 0 ||
		got.Choice != factory.ChoiceSendBack || got.Recommended != "" {
		t.Fatalf("send back: exit %d, stderr %s, payload %+v, want no recommendation: the card printed none", code, dt.stderr, got)
	}
}
