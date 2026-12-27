package factory

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/registry/registrytest"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/services"
	"github.com/zhuravel/magnum/internal/tui"
)

type spooledNeed struct {
	KeyID            string   `json:"key_id"`
	Key              string   `json:"key"`
	Title            string   `json:"title"`
	Wait             string   `json:"wait"`
	Question         string   `json:"question"`
	QuestionID       int64    `json:"question_id"`
	QuestionRevision int      `json:"question_revision"`
	Questions        int      `json:"questions"`
	Options          []string `json:"options"`
	Recommended      *int     `json:"recommended"`
	URL              string   `json:"url"`
	Command          string   `json:"command"`
}

type spooledNeeds struct {
	WrittenAt time.Time     `json:"written_at"`
	Count     int           `json:"count"`
	Items     []spooledNeed `json:"items"`
}

// needsFile is the spool's needs-factory.json once its writes ended, held
// to the contract.
func (h *harness) needsFile() spooledNeeds {
	h.t.Helper()
	h.deps.Alerts.WaitNeeds()
	b, err := os.ReadFile(filepath.Join(h.deps.Alerts.Dir, alertspool.NeedsName(alertspool.Factory)))
	if err != nil {
		h.t.Fatal(err)
	}
	if err := alertspool.CheckNeeds(b); err != nil {
		h.t.Fatalf("%v:\n%s", err, b)
	}
	var n spooledNeeds
	if err := json.Unmarshal(b, &n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// The page of a task that waits on your questions needs no terminal to say
// which task asks what: the spool's file has its key, its whole title, the
// first question that waits for you with its options, how many wait, the
// ticket and the command of its card. A question asked of someone else is
// not yours. The file goes empty with the wait.
func TestTheSpoolSaysWhichTaskAsksWhat(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "alerts")
	h := newHarness(t, withSpool(dir), func(d *Deps) { d.Config.Board.Trackers = []string{"https://jira.example.com/browse/PR-{num}"} })
	h.tick()
	if n := h.needsFile(); n.Count != 0 || len(n.Items) != 0 {
		t.Fatalf("nothing waits: %+v", n)
	}
	task := h.gateTask("PR-12374", "feature", whoQuestion, whenQuestion, offQuestion)
	h.tick()
	h.tick()
	h.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 1, Answers: map[int]string{0: "ask:rev-ann"}})
	h.tick()
	n := h.needsFile()
	if n.Count != 1 || len(n.Items) != 1 {
		t.Fatalf("the file %+v, want the task", n)
	}
	qs, err := openQuestionsOf(h.ctx, h.reg, h.reload(task.ID))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(qs, func(q registry.Question) bool { return q.Text == whenQuestion.Text })
	it := n.Items[0]
	if it.Key != "PR-12374" || it.Title == "" || it.Wait != "questions" || it.Question != whenQuestion.Text || it.Questions != 2 ||
		it.QuestionID != qs[i].ID || it.QuestionRevision != qs[i].Revision || len(it.Options) != 2 || it.Options[0] != whenQuestion.Options[0].Label ||
		it.Recommended == nil || *it.Recommended != 0 {
		t.Fatalf("the item %+v", it)
	}
	if it.URL != "https://jira.example.com/browse/PR-12374" || it.KeyID != "1" || it.Command != "magnum factory --goto 1" {
		t.Fatalf("the item's way in: %+v", it)
	}
	if it.KeyID != func() string { rec, _, _ := ReadNeeds(h.layout); return rec.Items[0].Key }() {
		t.Fatal("key_id is not the key of `magnum needs --json`")
	}
	h.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 1, Answers: map[int]string{1: whenQuestion.Options[0].Label, 2: offQuestion.Options[0].Label}})
	h.tick()
	h.tick()
	if n := h.needsFile(); slices.ContainsFunc(n.Items, func(it spooledNeed) bool { return it.Question != "" }) {
		t.Fatalf("answered, and the file still asks: %+v", n)
	}
}

// heldCallRig is the fix-alert rig with a spool, whose shop PR its fix lane
// holds for you, its calls (two) read from a magnum registry of its own.
func heldCallRig(t *testing.T) (*fixAlertRig, *tui.QuestionCard) {
	t.Helper()
	l, st := magnumLayout(t)
	reg := registrytest.OpenFile(t, l.FactoryDB(), registry.Options{})
	pr, report := factoryCallsPR(t, l, st, reg, 7, nil, authorsEntry, declinedEntry)
	writeCallReport(t, report, bothMagnums, authorsEntry, declinedEntry)
	card := callsData(t, l).Cards[-pr.ID].Question
	if card == nil || len(card.Questions) != 2 || card.Revision == 0 {
		t.Fatalf("the card %+v", card)
	}
	r := newFixAlertRig(t)
	r.deps.Alerts = alertspool.New(filepath.Join(t.TempDir(), "alerts"), alertspool.Factory)
	r.e.d.Alerts, r.e.d.Magnum = r.deps.Alerts, NewMagnum(l, selfConfig())
	t.Cleanup(r.deps.Alerts.WaitNeeds)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.ReviewedSHA = new(headB) })
	w := r.shop()
	lp := r.e.loopOf(w)
	lp.NeedsYou = []string{authorsEntry, declinedEntry}
	if err := r.e.writeLoop(w, lp); err != nil {
		t.Fatal(err)
	}
	r.e.raiseAgain(r.ctx, w, shopCall)
	return r, card
}

// A PR its fix lane holds for you names the first call its fixers left you,
// as its call card does, and the card's revision, which binds an answer to
// the PR's head and the calls' choices.
func TestTheSpoolNamesTheFirstCallOfAHeldPR(t *testing.T) {
	r, card := heldCallRig(t)
	r.tick()
	n := r.needsFile()
	if n.Count != 1 || len(n.Items) != 1 {
		t.Fatalf("the file %+v, want the PR", n)
	}
	it, q := n.Items[0], card.Questions[0]
	if it.Key != "example/shop#7" || it.Question != q.Text+": "+authorsWords || it.Questions != 2 || it.QuestionID != q.Thread ||
		it.QuestionRevision != card.Revision || len(it.Options) != len(sketchOptions)-2 || it.Options[0] != sketchOptions[0].Label ||
		it.URL != shopURL || it.Command != "magnum factory --goto 'example/shop#7'" {
		t.Fatalf("the item %+v", it)
	}
}

// A task and its PR's fix call are one wait, under the task's key, as
// `magnum needs --json` prints them, and the count's record says one.
func TestATaskAndItsPRsCallAreOneItemOfTheSpool(t *testing.T) {
	r, card := heldCallRig(t)
	task := registry.Task{ID: 13, JiraKey: "PR-12374", Title: "Fix the totals", Repo: shopPR.Repo, PRNumber: shopPR.Number}
	items := []NeedItem{{Key: "example/shop#7", Kind: NeedPR, Line: "example/shop#7 your call", Wait: "your call", Repo: shopPR.Repo, PR: shopPR.Number},
		{Key: "13", Kind: NeedTask, Line: "PR-12374 questions", Wait: "questions", Task: 13, Repo: shopPR.Repo, PR: shopPR.Number}}
	r.e.spoolWaits(r.ctx, []registry.Task{task}, items)
	n := r.needsFile()
	if want := needyou.Merge(items, nil); len(want) != 1 || n.Count != 1 || len(n.Items) != 1 || n.Items[0].KeyID != want[0].Key || n.Items[0].KeyID != "13" {
		t.Fatalf("%+v", n)
	}
	if it := n.Items[0]; it.Key != "PR-12374" || it.QuestionRevision != card.Revision || it.Command != "magnum factory --goto 13" {
		t.Fatalf("the item %+v", it)
	}
	if recs := spooled(t, r.deps.Alerts.Dir); *recs[len(recs)-1].Count != 1 {
		t.Fatalf("records %+v", recs)
	}
}

// A published task whose PR has a fixer call is one wait of the task, as
// `magnum needs` joins the call with the task's row of home.
func TestAPublishedTasksCallIsTheTasks(t *testing.T) {
	r, card := heldCallRig(t)
	task := registry.Task{ID: 13, JiraKey: "PR-12374", Title: "Fix the totals", State: registry.TaskPublished, Repo: shopPR.Repo, PRNumber: shopPR.Number}
	r.e.spoolWaits(r.ctx, []registry.Task{task}, []NeedItem{{Key: "example/shop#7", Kind: NeedPR, Line: "example/shop#7 your call",
		Wait: "your call", Repo: shopPR.Repo, PR: shopPR.Number}})
	if n := r.needsFile(); len(n.Items) != 1 || n.Items[0].KeyID != "13" || n.Items[0].Key != "PR-12374" || n.Items[0].QuestionRevision != card.Revision {
		t.Fatalf("%+v", n)
	}
}

// An item of a call card that takes no answer is no question.
func TestOnlyACallThatTakesAnAnswerIsAQuestion(t *testing.T) {
	item := tui.CardQuestion{Text: "the PR's description", Item: "body"}
	var n alertspool.Need
	if CallNeed(&tui.QuestionCard{Revision: 5, Questions: []tui.CardQuestion{item, item}}, &n); n.Questions != 0 || n.Question != "" || n.QuestionRevision != 0 {
		t.Fatalf("items alone: %+v", n)
	}
	CallNeed(&tui.QuestionCard{Revision: 5, Questions: []tui.CardQuestion{item, {Text: "keep it?", Thread: 9, Options: []tui.CardOption{{Label: "yes"}}}}}, &n)
	if n.Questions != 1 || n.Question != "keep it?" || n.QuestionID != 9 || n.QuestionRevision != 5 || len(n.Options) != 1 {
		t.Fatalf("%+v", n)
	}
}

// A question that coding went on the recommended answer of stays open for
// you, and the task's item asks it.
func TestAProvisionalQuestionKeepsItsDetails(t *testing.T) {
	h := newHarness(t, withSpool(filepath.Join(t.TempDir(), "alerts")))
	task := h.gateTask("PR-12374", "feature", whenQuestion)
	h.tick()
	h.tick()
	qs, err := openQuestionsOf(h.ctx, h.reg, h.reload(task.ID))
	if err != nil || len(qs) != 1 {
		t.Fatalf("%+v, %v", qs, err)
	}
	if err := writeProvisional(h.layout.FactoryTaskDir(task.ID), map[string]provisional{QuestionKey(qs[0].Text): {Text: qs[0].Text, Revision: qs[0].Revision}}); err != nil {
		t.Fatal(err)
	}
	coding := h.reload(task.ID)
	coding.State, coding.WaitsWho = registry.TaskActive, ""
	var n alertspool.Need
	if h.e.taskQuestion(h.ctx, coding, &n); n.Question != whenQuestion.Text || n.QuestionID != qs[0].ID || n.QuestionRevision != qs[0].Revision || n.Questions != 1 {
		t.Fatalf("%+v", n)
	}
}

// The key of a service that is down has its place in the config, so the
// recovery of another of its kind does not move it.
func TestAServicesKeyKeepsItsPlaceWhenAnotherOfItsKindRecovers(t *testing.T) {
	r := newNeedsRig(t, func(cfg *config.Config) {
		cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", Services: []string{"mysql", "postgres"}},
			{Repo: "example/web", Services: []string{"postgres"}, Env: map[string]string{"PGHOST": "127.0.0.1", "PGPORT": "5433"}}}
	})
	second := serviceHoldKey(services.Service{Kind: services.KindPostgres, Network: "tcp", Addr: "127.0.0.1:5433"})
	r.e.blockers = map[string]string{pgKey: "down", second: "down", mysqlKey: "down"}
	want := map[string]string{pgKey: "factory:infra@postgres (1)", second: "factory:infra@postgres (2)", mysqlKey: "factory:infra@mysql"}
	for _, up := range []string{"", pgKey} {
		delete(r.e.blockers, up)
		got := r.e.blockerKeys()
		for k := range r.e.blockers {
			if got[k] != want[k] {
				t.Fatalf("%q with %q up, want %q", got, up, want)
			}
		}
	}
}

// Who must answer is unknown while asks.json does not read: the task is
// listed without a question.
func TestAnUnreadAsksFileLeavesTheQuestionOut(t *testing.T) {
	h := newHarness(t, withSpool(filepath.Join(t.TempDir(), "alerts")))
	task := h.gateTask("PR-12374", "feature", whoQuestion, whenQuestion)
	h.tick()
	h.tick()
	if n := h.needsFile(); len(n.Items) != 1 || n.Items[0].Question == "" {
		t.Fatalf("before: %+v", n)
	}
	dir := h.layout.FactoryTaskDir(task.ID)
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, asksFile), []byte("{"), 0o600)); err != nil {
		t.Fatal(err)
	}
	h.tick()
	if n := h.needsFile(); len(n.Items) != 1 || n.Items[0].Key != "PR-12374" || n.Items[0].Question != "" || n.Items[0].Questions != 0 {
		t.Fatalf("%+v", n)
	}
}

// A blocker is fixed words: its own hold a command's output, a path, a host
// or an account, and so may a service's address, which its key leaves out.
func TestABlockerOfTheSpoolIsFixedWords(t *testing.T) {
	h := newHarness(t, withSpool(filepath.Join(t.TempDir(), "alerts")))
	mysql := HoldInfra + "@MySQL on /Users/alice/shop/mysql.sock"
	h.e.blockers[HoldDisk] = "disk: 2% free on /Users/alice/shop"
	h.e.blockers[mysql] = "mysql down on db.example.com"
	h.e.blockers[repoHoldKey("example/shop")] = "infra: /Volumes/Work/x: bundle install failed"
	h.e.spoolWaits(h.ctx, nil, h.e.blockerNeeds())
	n := h.needsFile()
	if n.Count != 3 || len(n.Items) != 3 {
		t.Fatalf("%+v", n)
	}
	for _, it := range n.Items {
		hold := strings.TrimPrefix(it.KeyID, "factory:")
		want, command := needBlockerWords[HoldInfra], "magnum factory --goto factory:infra:example/shop"
		switch {
		case hold == HoldDisk:
			want, command = needBlockerWords[HoldDisk], "magnum factory --goto factory:disk"
		case strings.Contains(hold, "@"):
			want, command = "a service of the machine is down: the work that needs it waits", "magnum factory --goto 'factory:infra@mysql'"
		}
		if strings.Contains(it.KeyID, "alice") || it.Key != "factory" || it.Title != want || it.Wait != "" || it.Command != command {
			t.Errorf("%+v, want %q, %q", it, want, command)
		}
	}
}

// A character that shows nothing never carries a secret past the scrub.
func TestAnInvisibleCharacterHidesNoSecret(t *testing.T) {
	token := "ghp_" + strings.Repeat("a1B2", 9)
	n := alertspool.Need{Title: "use " + token[:9] + "\u200b" + token[9:], Options: []string{token[:20] + "\u2066" + token[20:]}}
	ScrubNeed(&n)
	if strings.Contains(n.Title+n.Options[0], "a1B2") {
		t.Fatalf("%+v", n)
	}
}

// A stop writes the last state of the file, which may still wait for the
// disk.
func TestAStopWritesTheLastStateOfTheSpoolsNeeds(t *testing.T) {
	h := newHarness(t, withSpool(filepath.Join(t.TempDir(), "alerts")))
	release, started := make(chan struct{}), make(chan string, 9)
	h.deps.Alerts.ReplaceNeeds = func(data []byte) error { started <- string(data); <-release; return nil }
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan error, 1)
	go func() { done <- h.e.Run(ctx) }()
	<-started
	cancel()
	h.e.d.Alerts.PutNeeds(h.e.log, h.e.now(), func() alertspool.Needs { return alertspool.Needs{At: h.e.now(), Count: 7} })
	close(release)
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(started) == 0 {
		t.Fatal("the stop did not wait for the last write")
	}
	if last := <-started; !strings.Contains(last, `"count":7`) {
		t.Fatalf("the last write %s", last)
	}
}

// A disk that hangs on the spool's file never holds the factory's loop:
// ticks end, records and heartbeats are written, and one writer alone waits.
func TestAHungWriteOfTheSpoolsNeedsHoldsNoTick(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "alerts")
	h := newHarness(t, withSpool(dir))
	release, started := make(chan struct{}), make(chan string, 9)
	open := sync.OnceFunc(func() { close(release) })
	h.deps.Alerts.ReplaceNeeds = func(data []byte) error { started <- string(data); <-release; return nil }
	t.Cleanup(open)
	h.tick()
	<-started
	h.gateTask("PR-12374", "feature", whenQuestion)
	for range 5 {
		h.tick()
	}
	if got := heartbeat(t, dir); got != h.e.ticks || got != 6 {
		t.Fatalf("heartbeat of tick %d after %d ticks, want 6", got, h.e.ticks)
	}
	if recs := spooled(t, dir); len(recs) != 2 || *recs[1].Count != 1 {
		t.Fatalf("records %+v, want the counts 0 and 1", recs)
	}
	if len(started) != 0 {
		t.Fatal("a second writer beside the hung one")
	}
	open()
	h.deps.Alerts.WaitNeeds()
	var last spooledNeeds
	if err := json.Unmarshal([]byte(<-started), &last); err != nil || last.Count != 1 {
		t.Fatalf("after the disk came back: %+v (%v), want the newest state", last, err)
	}
}

// A factory without a spool folder writes no file of what waits on you.
func TestAFactoryWithoutASpoolWritesNoNeedsFile(t *testing.T) {
	h := newHarness(t)
	h.gateTask("PR-12374", "feature", whenQuestion)
	h.tick()
	if _, err := os.Stat(alertspool.NeedsName(alertspool.Factory)); err == nil {
		t.Fatal("a file in the working directory")
	}
}
