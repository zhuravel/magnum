package factory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/linear"
	"github.com/zhuravel/magnum/internal/prstatus"
)

// linearSite is Linear behind a fake curl, read by a real linear.Client so
// the errors are internal/linear's own: the issues it knows by key, and
// whether it answers every query with RATELIMITED and HTTP 400 (limited). It
// records the keys of the issue reads.
type linearSite struct {
	mu      sync.Mutex
	issues  map[string]string
	limited bool
	asked   []string
	file    string // the key file
}

// linearIssue is the issue object of the issue query's answer.
func linearIssue(key, title, desc string, labels ...string) string {
	nodes := []map[string]string{}
	for _, l := range labels {
		nodes = append(nodes, map[string]string{"name": l})
	}
	b, _ := json.Marshal(map[string]any{"identifier": key, "url": "https://linear.app/example/issue/" + key + "/" + slug(title),
		"title": title, "description": desc, "state": map[string]string{"name": "Todo"}, "priorityLabel": "High",
		"labels": map[string]any{"nodes": nodes}, "creator": map[string]string{"displayName": "Rev Ann"}})
	return string(b)
}

func (s *linearSite) add(key, title, desc string, labels ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issues[key] = linearIssue(key, title, desc, labels...)
}

func (s *linearSite) setLimited(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limited = on
}

func (s *linearSite) reads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// curl answers the query in curl's config on stdin (data-raw, quoted).
func (s *linearSite) curl(c execx.Cmd) (execx.Result, error) {
	var body string
	for line := range strings.SplitSeq(string(c.Stdin), "\n") {
		if v, ok := strings.CutPrefix(line, "data-raw = "); ok {
			body = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(strings.TrimSuffix(strings.TrimPrefix(v, `"`), `"`))
		}
	}
	var q struct {
		Variables struct {
			ID string `json:"id"`
		} `json:"variables"`
	}
	if err := json.Unmarshal([]byte(body), &q); err != nil {
		return execx.Result{}, fmt.Errorf("the fake Linear cannot read the query %q: %w", body, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, q.Variables.ID)
	if s.limited {
		return execx.Result{Stdout: []byte(`{"errors":[{"message":"Rate limit exceeded","extensions":{"code":"RATELIMITED"}}]}` + "\n400")}, nil
	}
	if issue, ok := s.issues[q.Variables.ID]; ok {
		return execx.Result{Stdout: []byte(`{"data":{"issue":` + issue + "}}\n200")}, nil
	}
	return execx.Result{Stdout: []byte(`{"data":null,"errors":[{"message":"Entity not found: Issue","extensions":{"code":"INPUT_ERROR","type":"invalid input"}}]}` + "\n200")}, nil
}

// linearOn switches [linear] on: a key file of mode 0600, and the factory's
// Linear reader over a fake Linear that knows no issue yet.
func (h *harness) linearOn() *linearSite {
	h.t.Helper()
	s := &linearSite{issues: map[string]string{}, file: filepath.Join(h.t.TempDir(), "linear.key")}
	if err := os.WriteFile(s.file, []byte("lin_api_factory_test_key\n"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	c := &linear.Client{Runner: &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"curl"}, Fn: s.curl}}}, TokenFile: s.file}
	h.cfg.Linear = config.Linear{TokenFile: s.file}
	h.deps.Linear, h.e.d.Linear = c, c
	return s
}

// jiraOff switches [jira] off: no site, no reader.
func (h *harness) jiraOff() {
	h.t.Helper()
	h.cfg.Jira = config.Jira{}
	h.deps.Jira, h.e.d.Jira = nil, nil
}

const (
	exportTitle = "Add a CSV export of referrals"
	exportDesc  = "Merchants download their referrals as CSV.\n\nThe export keeps the referrer's email."
)

// A key of a Linear tracker at the start, with [linear] on, reads the issue
// as a Jira key reads its ticket: the task takes the issue's title, its
// ticket.md is the issue (the key and its URL, its sections), the words
// after the key are guidance, and the first label kind_by_jira_type names
// picks the kind (Bug, though the words say "add"). Nothing goes to Jira.
func TestALinearKeyAtTheStartReadsTheIssue(t *testing.T) {
	r := newIntakeRig(t)
	r.linearRepo()
	lin := r.linearOn()
	lin.add("EX-12", exportTitle, exportDesc, "export", "Bug")
	task := r.mustStart("EX-12 only the referrals tab")
	if task.JiraKey != "EX-12" || task.Repo != "example/site" || task.Title != exportTitle || task.Guidance != "only the referrals tab" ||
		task.Prompt != "" || task.Kind != "bug" || !strings.HasPrefix(task.Branch, "zhuravel-EX-12-add-csv-export") || task.WaitsWho == waitLinear {
		t.Fatalf("task %+v, want EX-12 in example/site titled by the issue, its words the guidance, a bug from its label", task)
	}
	md := r.taskFile(task.ID, ticketFile)
	for _, want := range []string{"# EX-12 https://linear.app/example/issue/EX-12/add-csv-export-referrals\n",
		"\n## Summary\n\n" + exportTitle + "\n", "\n## Status\n\nTodo\n", "\n## Labels\n\nexport, Bug\n",
		"\n## Description\n\n" + exportDesc + "\n"} {
		if !strings.Contains(md, want) {
			t.Errorf("ticket.md lacks %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "Rev Ann") || readReporter(r.layout.FactoryTaskDir(task.ID)) != "" {
		t.Errorf("the issue's creator is in ticket.md, or kept as the reporter the card offers to ask in Jira:\n%s", md)
	}
	if g := r.taskFile(task.ID, "guidance.md"); g != "only the referrals tab\n" {
		t.Errorf("guidance.md = %q", g)
	}
	if evs := r.events(task.ID, "intake"); len(evs) == 0 || !strings.Contains(evs[len(evs)-1].Text, "from the label Bug") {
		t.Errorf("the intake events %+v do not say the kind came from the label", evs)
	}
	if qs, _ := r.reg.Questions(r.ctx, task.ID); len(qs) != 0 {
		t.Errorf("a task of a Linear key asks %+v", qs)
	}
	if n, reads := r.site.curlCalls(), lin.reads(); n != 0 || !slices.Equal(reads, []string{"EX-12"}) {
		t.Errorf("Jira called %d times, Linear read %q; want Jira never, Linear once", n, reads)
	}
}

// A Linear key alone, bare or as its issue's link, starts a task when
// [linear] is on, with [jira] off too: the words after it are guidance, and
// there need be none.
func TestALinearLinkAloneStartsATaskWhenLinearIsOn(t *testing.T) {
	r := newIntakeRig(t)
	r.linearRepo()
	lin := r.linearOn()
	r.jiraOff()
	lin.add("EX-14", "Export fails on Safari", "")
	lin.add("EX-15", "Tidy the export", "", "Bug")
	for text, key := range map[string]string{"https://linear.app/example/issue/EX-14/export-fails-on-safari": "EX-14", "EX-15": "EX-15"} {
		task := r.mustStart(text)
		if task.JiraKey != key || task.Repo != "example/site" || task.Guidance != "" || task.Prompt != "" || task.Title == key {
			t.Fatalf("%q: task %+v, want %s titled by its issue", text, task, key)
		}
		if md := r.taskFile(task.ID, ticketFile); !strings.HasPrefix(md, "# "+key+" https://linear.app/example/issue/"+key+"/") ||
			!strings.Contains(md, "\n## Description\n\n(empty)\n") {
			t.Errorf("%q: ticket.md:\n%s", text, md)
		}
		if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(task.ID), "guidance.md")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q: guidance.md without guidance: %v", text, err)
		}
	}
	if n := r.site.curlCalls(); n != 0 {
		t.Errorf("Jira called %d times", n)
	}
}

// With [linear] off a Linear key alone is refused as on 11b7af2b, bare or as
// its link, at the start and in the preview, and with words it starts the
// task from your words: its prompt.md, no ticket.md, nothing read.
func TestALinearKeyAloneIsStillRefusedWhenLinearIsOff(t *testing.T) {
	r := newIntakeRig(t)
	r.linearRepo()
	const refusal = "the factory reads no linear.app issue: add what to do after EX-15"
	for _, text := range []string{"EX-15", "https://linear.app/example/issue/EX-15/tidy-the-export"} {
		if _, err := r.start(text); err == nil || err.Error() != refusal {
			t.Errorf("%q: start = %v, want %q", text, err, refusal)
		}
		if f, _ := r.e.preview(r.ctx, text); f.Err != refusal || f.Tracker != "" || f.Jira != nil {
			t.Errorf("%q: preview %+v, want the refusal", text, f)
		}
	}
	if ts := r.tasks(); len(ts) != 0 {
		t.Fatalf("a refused key made %+v", ts)
	}
	task := r.mustStart("EX-15 the export drops a row")
	if task.JiraKey != "EX-15" || task.Prompt != "EX-15 the export drops a row" || task.Title != "EX-15 the export drops a row" {
		t.Fatalf("task %+v, want EX-15 from your words", task)
	}
	if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(task.ID), ticketFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ticket.md of a key never read: %v", err)
	}
	if n := r.site.curlCalls(); n != 0 {
		t.Errorf("Jira called %d times", n)
	}
}

// While Linear does not answer (a rate limit, RATELIMITED with HTTP 400,
// as with 200 or 429), the preview says Linear does not answer, and a start
// is never refused: the task waits for Linear, in Linear's words, tries
// again on the backoff, and starts with the issue once Linear answers. With
// [jira] off too. Six hours of silence send the task to you, "Linear did
// not answer for 6h".
func TestATaskWaitsWhileLinearDoesNotAnswer(t *testing.T) {
	for _, status := range []string{"400", "200", "429"} {
		c := &linear.Client{Runner: &execx.Fake{Rules: []execx.Rule{{Prefix: []string{"curl"}, Result: execx.Result{
			Stdout: []byte(`{"errors":[{"message":"slow down","extensions":{"code":"RATELIMITED"}}]}` + "\n" + status)}}}}, TokenFile: keyFile(t)}
		if _, err := c.Ticket(t.Context(), "EX-12"); !jiraDown(err) {
			t.Errorf("RATELIMITED with HTTP %s: %v is no silence", status, err)
		}
	}
	for _, jiraOn := range []bool{true, false} {
		t.Run(fmt.Sprintf("jira on %v", jiraOn), func(t *testing.T) {
			r := newIntakeRig(t)
			r.linearRepo()
			lin := r.linearOn()
			if !jiraOn {
				r.jiraOff()
			}
			lin.add("EX-12", exportTitle, exportDesc, "Bug")
			lin.setLimited(true)
			const text = "EX-12 only the referrals tab"
			if f, _ := r.e.preview(r.ctx, text); f.Err != "Linear does not answer: the task waits for it, then starts" || f.Tracker != waitLinear ||
				f.Guidance != "only the referrals tab" || f.Branch != "" {
				t.Errorf("the preview %+v, want Linear's silence on the LINEAR row", f)
			}
			id, err := r.reg.EnqueueRequest(r.ctx, ReqStart, StartPayload{Text: text})
			if err != nil {
				t.Fatal(err)
			}
			r.tick()
			r.e.waitBackground()
			q, err := r.reg.RequestByID(r.ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			ts := r.tasks()
			if len(ts) != 1 || q.State != registry.RequestDone || !strings.Contains(q.Result, "Linear does not answer; it starts when Linear answers") {
				t.Fatalf("the start: %s %q, tasks %+v; want a task that waits for Linear", q.State, q.Result, ts)
			}
			task := ts[0]
			if task.State != registry.TaskWaiting || task.WaitsWho != "Linear" || task.WaitsWhat != "start when Linear answers" || task.Title != "EX-12" ||
				task.Branch != "zhuravel-EX-12" {
				t.Fatalf("task %+v, want it waiting for Linear", task)
			}
			r.clock.Add(time.Minute)
			r.tick()
			lin.setLimited(false)
			r.clock.Add(2 * time.Minute)
			r.tick()
			r.e.waitBackground()
			got := r.reload(task.ID)
			if got.State == registry.TaskWaiting || got.WaitsWho == "Linear" || got.Title != exportTitle || got.Kind != "bug" ||
				!strings.HasPrefix(got.Branch, "zhuravel-EX-12-add-csv") {
				t.Fatalf("after Linear answered the task is %+v", got)
			}
			if md := r.taskFile(task.ID, ticketFile); !strings.Contains(md, exportTitle) {
				t.Errorf("ticket.md:\n%s", md)
			}
			var said []string
			for _, ev := range r.events(task.ID, "intake") {
				said = append(said, ev.Text)
			}
			all := strings.Join(said, "\n")
			for _, want := range []string{"EX-12 waits for Linear (Linear asks to wait: rate limited (RATELIMITED, HTTP 400))",
				"Linear: try 1 failed", "Linear answered: "} {
				if !strings.Contains(all, want) {
					t.Errorf("the events lack %q:\n%s", want, all)
				}
			}
			if strings.Contains(all, "Jira") || r.site.curlCalls() != 0 {
				t.Errorf("Jira called %d times, or named in the events:\n%s", r.site.curlCalls(), all)
			}
		})
	}

	r := newIntakeRig(t)
	r.linearRepo()
	lin := r.linearOn()
	lin.setLimited(true)
	task := r.mustStart("EX-13 the export")
	for range 12 {
		r.clock.Add(31 * time.Minute)
		r.tick()
	}
	if got := r.reload(task.ID); got.State != registry.TaskNeedsYou || got.WaitsWhat != "Linear did not answer for 6h" {
		t.Errorf("after 6 hours of silence the task is %s: %q", got.State, got.WaitsWhat)
	}
}

// keyFile is a Linear key file of mode 0600.
func keyFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "linear.key")
	if err := os.WriteFile(p, []byte("lin_api_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Each tracker has its own budget of tries a tick and its own "does not
// answer": a task that waits for Linear beside one that waits for Jira,
// each tracker silent in turn, and the other's task is still read in the
// same tick, the tracking batch with it.
func TestLinearAndJiraWaitEachOnTheirOwn(t *testing.T) {
	r := newIntakeRig(t)
	r.linearRepo()
	lin := r.linearOn()
	lin.add("EX-12", exportTitle, exportDesc)
	lin.add("EX-13", "Tidy the export", "")
	lin.setLimited(true)
	r.site.setDown(7)
	linearFirst := r.mustStart("EX-12 the referrals tab") // older: tried first in a tick
	jiraNext := r.mustStart("PR-12345 the advocates only")
	jiraFirst := r.mustStart("PR-12346 the refund path")
	linearNext := r.mustStart("EX-13 the export")
	for _, task := range []registry.Task{linearFirst, jiraNext, jiraFirst, linearNext} {
		if task.State != registry.TaskWaiting {
			t.Fatalf("task %+v does not wait", task)
		}
	}
	if _, err := r.reg.CreateTask(r.ctx, registry.Task{JiraKey: "PR-12347", Kind: "bug", Repo: "example/app", Title: "tracked",
		State: registry.TaskNeedsYou, Stage: "investigate"}); err != nil { // a task the tracking batch reads
		t.Fatal(err)
	}

	// Linear does not answer; Jira does, and its task starts in the same tick.
	r.site.setDown(0)
	r.clock.Add(time.Minute)
	r.e.jiraTries[jiraFirst.ID].next = r.clock.Now().Add(time.Hour) // the pair this tick is EX-12 and PR-12345
	r.e.jiraTries[linearNext.ID].next = r.clock.Now().Add(time.Hour)
	before := r.site.statusReads
	r.tick()
	r.e.waitBackground()
	if got := r.reload(linearFirst.ID); got.WaitsWho != "Linear" {
		t.Fatalf("EX-12 %+v, want it still waiting for Linear", got)
	}
	if got := r.reload(jiraNext.ID); got.State == registry.TaskWaiting || got.Title != "Credit expiry reminder email" {
		t.Fatalf("PR-12345 %+v: Linear's silence held the Jira read", got)
	}
	if r.site.statusReads == before {
		t.Error("Linear's silence held the tracking batch")
	}

	// Jira does not answer; Linear does.
	r.site.setDown(7)
	lin.setLimited(false)
	r.e.jiraTries[jiraFirst.ID].next = r.clock.Now()
	r.e.jiraTries[linearNext.ID].next = r.clock.Now()
	r.e.jiraTries[linearFirst.ID].next = r.clock.Now().Add(time.Hour)
	r.tick()
	r.e.waitBackground()
	if got := r.reload(jiraFirst.ID); got.WaitsWho != "Jira" {
		t.Fatalf("PR-12346 %+v, want it still waiting for Jira", got)
	}
	if got := r.reload(linearNext.ID); got.State == registry.TaskWaiting || got.Title != "Tidy the export" {
		t.Fatalf("EX-13 %+v: Jira's silence held the Linear read", got)
	}
}

// A key Linear does not know, or one the API key cannot see ("Entity not
// found"), makes no task and says so, in Linear's words, at the start and in
// the preview (which offers a start from your words only).
func TestAnUnknownLinearKeyMakesNoTask(t *testing.T) {
	r := newIntakeRig(t)
	r.linearRepo()
	lin := r.linearOn()
	_, err := r.start("EX-99 the export")
	if _, ok := errors.AsType[notInTracker](err); !ok || err.Error() != "EX-99 is not in Linear" {
		t.Errorf("start = %v, want EX-99 is not in Linear", err)
	}
	if f, _ := r.e.preview(r.ctx, "EX-99 the export"); f.Err != "EX-99 is not in Linear" || !f.WordsOnly || f.Tracker != waitLinear {
		t.Errorf("preview %+v", f)
	}
	if ts := r.tasks(); len(ts) != 0 {
		t.Errorf("an unknown key made %+v", ts)
	}
	if n, reads := r.site.curlCalls(), lin.reads(); n != 0 || len(reads) != 2 {
		t.Errorf("Jira called %d times, Linear read %q", n, reads)
	}
}

// [linear] on with its key file missing, or open to others, refuses the
// start and the preview with the file's problem and what to do: no task, no
// wait, and no read of Linear.
func TestALinearKeyFileProblemRefusesTheStart(t *testing.T) {
	r := newIntakeRig(t)
	r.linearRepo()
	lin := r.linearOn()
	lin.add("EX-12", exportTitle, exportDesc)
	if err := os.Chmod(lin.file, 0o644); err != nil {
		t.Fatal(err)
	}
	open := "cannot read EX-12 from Linear: linear.token_file " + lin.file + " is open to its group or others (mode 0644): chmod 600 it"
	missing := "the Linear key file is missing: " + lin.file + ": write a personal Linear API key alone into it, chmod 600"
	for _, c := range []struct {
		want string
		fix  func()
	}{
		{open, func() {}},
		{missing, func() {
			if err := os.Remove(lin.file); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		c.fix()
		r.e.jiraReads = nil // the preview's kept read of the key file's last state
		if _, err := r.start("EX-12 the referrals tab"); err == nil || err.Error() != c.want {
			t.Errorf("start = %v, want %q", err, c.want)
		}
		if f, _ := r.e.preview(r.ctx, "EX-12 the referrals tab"); f.Err != c.want || f.Tracker != waitLinear {
			t.Errorf("preview %+v, want %q", f, c.want)
		}
	}
	if ts := r.tasks(); len(ts) != 0 {
		t.Errorf("a key file problem made %+v", ts)
	}
	if reads := lin.reads(); len(reads) != 0 {
		t.Errorf("Linear read %q with a bad key file", reads)
	}
}

// A Linear task is never read from Jira, never tracked, and gets no Jira
// plan and no Jira status in the PR's status file: a task its start read
// from Linear, and one a start before this branch made from your words (its
// JiraKey the Linear key, its prompt your words, no ticket.md), which is
// never read from Linear either, whatever advances it. Beside them a Jira
// task is tracked and planned, so the rig reads Jira.
func TestALinearTaskIsNeverReadFromJiraOrTracked(t *testing.T) {
	r := newShadowRig(t)
	r.cfg.Board.Trackers = []string{"https://linear.app/example/issue/EX-{num}", jiraTestSite + "/browse/PR-{num}"}
	r.cfg.Identities = []config.Identity{{Name: "me", Kind: "gh", Login: "zhuravel"}}
	lin := r.linearOn()
	lin.add("EX-12", exportTitle, exportDesc, "Bug")
	started, err := r.e.start(r.ctx, StartPayload{Text: "EX-12 only the referrals tab"})
	if err != nil || started.JiraKey != "EX-12" || started.Title != exportTitle {
		t.Fatalf("the start: %+v, %v", started, err)
	}
	r.e.waitBackground()
	old, err := r.reg.CreateTask(r.ctx, registry.Task{JiraKey: "EX-13", Prompt: "EX-13 the export drops a row", Kind: "bug", Repo: "example/shop",
		Title: "EX-13 the export drops a row", State: registry.TaskActive})
	if err != nil {
		t.Fatal(err)
	}
	jiraTask := r.task("PR-12360", registry.TaskActive, "")
	r.jira.set("PR-12360", issueAt("PR-12360", "To Do", "new"))
	r.jira.edit(func(f *trackJira) { f.trans["PR-12360"] = toDoWorkflow() })
	r.pass() // old's first stage begins: its key is no answer's link, so nothing reads it
	for _, id := range []int64{started.ID, old.ID, jiraTask.ID} {
		r.publish(id, int(id)+4500)
	}
	for range 3 {
		r.pass()
		r.clock.Add(trackEvery)
	}
	for _, f := range []func() []string{r.jira.reads, func() []string { return r.jira.transAsked }, func() []string { return r.jira.tickets }} {
		if keys := f(); slices.ContainsFunc(keys, func(k string) bool { return strings.HasPrefix(k, "EX-") }) {
			t.Errorf("Jira was asked %q", keys)
		}
	}
	if keys := r.jira.reads(); !slices.Contains(keys, "PR-12360") {
		t.Errorf("Jira reads %q: the Jira task was not tracked, so the rig proves nothing", keys)
	}
	for _, task := range []registry.Task{started, old} {
		if _, ok := r.tracking(task.ID); ok {
			t.Errorf("%s has a tracking row", task.JiraKey)
		}
		if js, err := r.e.jiraStatus(r.ctx, r.reload(task.ID)); err != nil || js != (prstatus.Jira{}) {
			t.Errorf("%s's status file Jira = %+v, %v; want none", task.JiraKey, js, err)
		}
	}
	for _, p := range r.plans() {
		if p.TaskID != jiraTask.ID {
			t.Errorf("a Jira plan of a Linear task: %+v", p)
		}
	}
	if len(r.plans()) == 0 {
		t.Error("the Jira task has no plan, so the rig proves nothing")
	}
	if reads := lin.reads(); !slices.Equal(reads, []string{"EX-12"}) {
		t.Errorf("Linear read %q, want EX-12 once (its start), never the task of your words", reads)
	}
	if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(old.ID), ticketFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the task of your words got a ticket.md: %v", err)
	}
}

// The new-task screen's preview of a Linear key reads the issue (with
// [jira] off too): its row is Linear's (Tracker), with the key, the state,
// the priority, the title and an excerpt; the guidance, the kind from its
// label and the branch from its title. A second preview reads it no more.
func TestTheNewTaskPreviewShowsTheLinearIssue(t *testing.T) {
	r := newIntakeRig(t)
	r.linearRepo()
	lin := r.linearOn()
	r.jiraOff()
	lin.add("EX-12", exportTitle, exportDesc, "Bug")
	for range 2 {
		f, err := r.e.preview(r.ctx, "EX-12 only the referrals tab")
		if err != nil {
			t.Fatal(err)
		}
		if f.Err != "" || f.Tracker != "Linear" || f.NotJira != "" || f.Jira == nil || f.Jira.Key != "EX-12" || f.Jira.Summary != exportTitle ||
			f.Jira.Status != "Todo" || f.Jira.Priority != "High" || f.Jira.Type != "" || !strings.HasPrefix(f.Jira.Excerpt, "Merchants download") {
			t.Fatalf("preview %+v (issue %+v)", f, f.Jira)
		}
		if f.Guidance != "only the referrals tab" || f.Kind != "bug" || f.KindWhy != "from the label Bug" ||
			!strings.HasPrefix(f.Branch, "zhuravel-EX-12-add-csv-export") || f.Repo != "example/site" {
			t.Errorf("preview %+v", f)
		}
	}
	if reads := lin.reads(); len(reads) != 1 {
		t.Errorf("Linear read %q, want once for both previews", reads)
	}
	if n := r.site.curlCalls(); n != 0 {
		t.Errorf("Jira called %d times", n)
	}
}

// A Linear key your answer to "Which Linear issue is this?" links is read
// from Linear with [linear] on, [jira] off: the task waits for Linear in
// Linear's words while it does not answer, then ticket.md is the issue, the
// task takes its title, and the judge amends the report with it. Nothing
// goes to Jira.
func TestALinearKeyYourAnswerLinksIsRead(t *testing.T) {
	var lin *linearSite
	r, task := linkRigOn(t, func(r *intakeRig) {
		r.cfg.Board.Trackers = []string{siteTracker}
		lin = r.linearOn()
		r.jiraOff()
	}, registry.Question{Text: whichLinear("EX-"), RaisedBy: intakeRole, Recommended: 0,
		Options: []registry.Option{{Label: noIssue, Means: "the PR's title carries no issue key"}}})
	lin.add("EX-12", exportTitle, exportDesc, "Bug")
	lin.setLimited(true)
	r.clock.Add(time.Minute)
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 1, Answers: map[int]string{0: "it is EX-12"}})
	got := r.reload(task.ID)
	if got.JiraKey != "EX-12" || got.WaitsWho != "Linear" || got.WaitsWhat != "read EX-12 when Linear answers" {
		t.Fatalf("task %+v, want EX-12 linked and waiting: Linear: read EX-12 when Linear answers", got)
	}
	if evs := r.events(task.ID, "intake"); !slices.ContainsFunc(evs, func(ev registry.Event) bool {
		return strings.Contains(ev.Text, "linked to EX-12") && strings.HasSuffix(ev.Text, "its issue is read from Linear next")
	}) {
		t.Errorf("no link event says Linear reads it next: %+v", evs)
	}
	lin.setLimited(false)
	r.clock.Add(3 * time.Minute)
	r.tick()
	r.e.waitBackground()
	r.tick()
	ticket := filepath.Join(r.layout.FactoryTaskDir(task.ID), ticketFile)
	if b, err := os.ReadFile(ticket); err != nil || !strings.HasPrefix(string(b), "# EX-12 https://linear.app/") {
		t.Fatalf("ticket.md = %q, %v; want EX-12's issue", b, err)
	}
	got = r.reload(task.ID)
	if got.Title != exportTitle || got.WaitsWho == "Linear" {
		t.Errorf("task %+v, want the issue's title and no wait for Linear", got)
	}
	if ps := r.rt.promptsTo("fx-judge"); len(ps) != 1 || !strings.Contains(ps[0].Text, ticket) || !strings.Contains(ps[0].Text, "amend") {
		t.Errorf("the judge's prompts %+v, want one amend that names ticket.md", ps)
	}
	if reads, n := lin.reads(), r.site.curlCalls(); len(reads) != 2 || n != 0 {
		t.Errorf("Linear read %q, Jira called %d times; want two Linear reads (one silent) and no Jira", reads, n)
	}
}

// A waiting task is read by its key's tracker as the config says now,
// whatever its wait says: a Linear key that waited for Jira (its tracker was
// not Linear's when it started) is read from Linear and never sent to Jira,
// and a key of a tracker the factory reads no more needs you.
func TestAWaitingTaskIsReadByItsKeysTrackerNow(t *testing.T) {
	r := newIntakeRig(t)
	r.linearRepo()
	lin := r.linearOn()
	lin.add("EX-12", exportTitle, exportDesc)
	task, err := r.reg.CreateTask(r.ctx, registry.Task{JiraKey: "EX-12", Guidance: "the referrals tab", Kind: "bug", Repo: "example/site",
		Title: "EX-12", State: registry.TaskWaiting, Branch: "zhuravel-EX-12", WaitsWho: waitJira, WaitsWhat: jiraWaitWhat})
	if err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.e.waitBackground()
	if got := r.reload(task.ID); got.State == registry.TaskWaiting || got.Title != exportTitle || r.site.curlCalls() != 0 ||
		!slices.Equal(lin.reads(), []string{"EX-12"}) {
		t.Fatalf("task %+v, Jira called %d times, Linear read %q; want EX-12 read from Linear alone", got, r.site.curlCalls(), lin.reads())
	}

	other, err := r.reg.CreateTask(r.ctx, registry.Task{JiraKey: "EX-13", Guidance: "the export", Kind: "bug", Repo: "example/site",
		Title: "EX-13", State: registry.TaskWaiting, Branch: "zhuravel-EX-13", WaitsWho: waitLinear, WaitsWhat: "start when Linear answers"})
	if err != nil {
		t.Fatal(err)
	}
	r.cfg.Repos[1].Trackers = []string{"https://tracker.example.com/issues/EX-{num}"} // EX- is no Linear tracker's now
	r.tick()
	if got := r.reload(other.ID); got.State != registry.TaskNeedsYou || !strings.Contains(got.WaitsWhat, "EX-13") || r.site.curlCalls() != 0 ||
		len(lin.reads()) != 1 {
		t.Errorf("task %+v, Jira called %d times, Linear read %q; want it to need you with nothing read", got, r.site.curlCalls(), lin.reads())
	}
}

// A linked Linear key that waits for Linear, with [linear] switched off at
// a restart: its wait ends, nothing is read, and the task goes on from your
// words, as a Linear key always did with [linear] off.
func TestALinkedLinearKeysWaitEndsWhenLinearIsSwitchedOff(t *testing.T) {
	var lin *linearSite
	r, task := linkRigOn(t, func(r *intakeRig) {
		r.cfg.Board.Trackers = []string{siteTracker}
		lin = r.linearOn()
	}, registry.Question{Text: whichLinear("EX-"), RaisedBy: intakeRole, Recommended: 0,
		Options: []registry.Option{{Label: noIssue, Means: "the PR's title carries no issue key"}}})
	lin.setLimited(true)
	r.clock.Add(time.Minute)
	r.mustAnswer(AnswerPayload{TaskID: task.ID, Revision: 1, Answers: map[int]string{0: "EX-12"}})
	if got := r.reload(task.ID); got.WaitsWho != "Linear" {
		t.Fatalf("task %+v, want it waiting for Linear", got)
	}
	r.cfg.Linear = config.Linear{}
	r.deps.Linear = nil
	r.restart()
	for _, typ := range []string{config.FactoryStageAgents, config.FactoryStageGate, config.FactoryStageReview, config.FactoryStageDecision,
		config.FactoryStageEffect, config.FactoryStageQA} {
		r.stage(typ, idleStage) // nothing but the link's end changes the wait
	}
	r.clock.Add(3 * time.Minute)
	r.tick()
	r.e.waitBackground()
	got := r.reload(task.ID)
	if got.JiraKey != "EX-12" || got.WaitsWho != "" || got.WaitsWhat != "" || got.Title != task.Title {
		t.Errorf("task %+v, want EX-12 kept, its wait for Linear ended and its title kept", got)
	}
	if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(task.ID), ticketFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ticket.md with [linear] off: %v", err)
	}
	if reads := lin.reads(); len(reads) != 1 {
		t.Errorf("Linear read %q, want the one silent read before [linear] went off", reads)
	}
}

// The kind of a ticket with no type (a Linear issue's) comes from its first
// label kind_by_jira_type names, case aside; a ticket with a type keeps its
// type's kind (or your words), whatever its labels say.
func TestAKindFromALabelIsOnlyForATicketWithNoType(t *testing.T) {
	cfg := config.Defaults().Factory
	for _, c := range []struct {
		name      string
		tk        jira.Ticket
		words     string
		kind, why string
	}{
		{"a Linear label", jira.Ticket{Labels: []string{"export", "bug", "Story"}}, "add an export", "bug", "from the label Bug"}, // the config's spelling, never the label's
		{"no label names a kind", jira.Ticket{Labels: []string{"export"}}, "add an export", "feature", `guessed from "add"`},
		{"a Jira type wins", jira.Ticket{Type: "Story", Labels: []string{"Bug"}}, "", "feature", "from the Jira type Story"},
		{"a Jira type of no kind", jira.Ticket{Type: "Epic", Labels: []string{"Bug"}}, "add an export", "feature", `guessed from "add"`},
	} {
		if kind, why := PickKind(cfg, &c.tk, c.words); kind != c.kind || why != c.why {
			t.Errorf("%s: %s (%s), want %s (%s)", c.name, kind, why, c.kind, c.why)
		}
	}
}
