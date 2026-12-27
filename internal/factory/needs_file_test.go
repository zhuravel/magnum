package factory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/fixwork"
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

// A PR its fix lane holds for you names the first call its fixers left you.
func TestTheSpoolNamesTheFirstCallOfAHeldPR(t *testing.T) {
	r := newFixAlertRig(t)
	r.deps.Alerts = alertspool.New(filepath.Join(t.TempDir(), "alerts"), alertspool.Factory)
	r.e.d.Alerts = r.deps.Alerts
	t.Cleanup(r.deps.Alerts.WaitNeeds)
	r.fixes.setCI(func(c *FixCIPR) { c.PR.ReviewedSHA = new(headB) })
	w := r.shop()
	l := r.e.loopOf(w)
	l.NeedsYou = []string{authorsEntry, declinedEntry}
	l.Details = map[string]fixwork.CallDetail{authorsThread: authorsDetail(t)}
	if err := r.e.writeLoop(w, l); err != nil {
		t.Fatal(err)
	}
	r.e.raiseAgain(r.ctx, w, shopCall)
	r.tick()
	n := r.needsFile()
	if len(n.Items) != 1 {
		t.Fatalf("the file %+v, want the PR", n)
	}
	d, it := authorsDetail(t), n.Items[0]
	if it.Key != "example/shop#7" || it.Question == "" || it.Questions != 2 || it.QuestionID != 4322458360 || it.QuestionRevision != 0 ||
		len(it.Options) != len(d.Options) || it.Options[0] != d.Options[0].Title ||
		it.URL != shopURL || it.Command != "magnum factory --goto 'example/shop#7'" {
		t.Fatalf("the item %+v", it)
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
