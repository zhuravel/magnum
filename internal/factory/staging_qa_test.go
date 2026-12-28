package factory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

// stagingSignIn is the rig's sign-in command, an absolute program and its
// argument.
var stagingSignIn = []string{"/opt/qa/sign-in", "void"}

// stagingQARig is the staging rig with staging QA on void and on bastion
// (after void), none on bart: the task's PR settled at prHead (CI green,
// magnum's review clean there, no fix loop), live on void and bastion since
// an hour ago, an acceptance check A1, a sign-in that answers exit (0: signed
// in) and a hand of the QA fix that records each hand (handErr refuses it).
type stagingQARig struct {
	*followRig
	stg  *fakeStaging
	reqs *fakeMagnumRequests

	mu      sync.Mutex
	signIns [][]string // each sign-in's argv and its extra env
	exit    int
	hands   []stagingHand
	handErr error
}

// stagingHand is one hand of a QA fix the rig recorded.
type stagingHand struct {
	env, head, bugs string
	run             int
}

func newStagingQARig(t *testing.T) *stagingQARig {
	t.Helper()
	reqs := &fakeMagnumRequests{}
	f := &fakeStaging{}
	fr := newFollowRig(t, func(d *Deps) { d.Staging, d.MagnumRequests = f, reqs })
	f.now = fr.clock.Now
	r := &stagingQARig{followRig: fr, stg: f, reqs: reqs}
	r.cfg.Factory.Repos = append(r.cfg.Factory.Repos, config.FactoryRepo{Repo: followRef.Repo, Base: "master", Staging: []config.FactoryStaging{
		{Name: "void", Branch: "staging-void", QA: "t:qa", URL: "https://void.example.com", SignIn: stagingSignIn},
		{Name: "bart", Branch: "staging-bart"},
		{Name: "bastion", Branch: "staging-bastion", QA: "t:qa", After: "void", URL: "https://bastion.example.com",
			SignIn: []string{"/opt/qa/sign-in", "bastion"}},
	}})
	r.e.signInRun = r.signInRun
	r.e.stagingQAFix = r.hand
	r.settled(prHead)
	r.live("void", prHead, r.clock.Now().Add(-time.Hour))
	r.live("bart", prHead, r.clock.Now().Add(-time.Hour))
	r.live("bastion", prHead, r.clock.Now().Add(-time.Hour))
	r.taskFile(r.task.ID, acceptanceFile, qaAcceptance)
	return r
}

// bugsOf reads a hand's qa-bugs.json.
func (r *stagingQARig) bugsOf(h stagingHand) stagingBugs {
	r.t.Helper()
	b, err := os.ReadFile(h.bugs)
	if err != nil {
		r.t.Fatal(err)
	}
	var bs stagingBugs
	if err := json.Unmarshal(b, &bs); err != nil {
		r.t.Fatalf("qa-bugs.json %q: %v", b, err)
	}
	return bs
}

func (r *stagingQARig) signInRun(_ context.Context, argv, extra, _ []string, out string) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.signIns = append(r.signIns, append(slices.Clone(argv), extra...))
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return 0, err
	}
	return r.exit, os.WriteFile(out, []byte("signed in\n"), 0o600)
}

func (r *stagingQARig) hand(_ context.Context, _ int64, _ PRRef, env, head string, run int, bugs string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.handErr != nil {
		return "", r.handErr
	}
	r.hands = append(r.hands, stagingHand{env: env, head: head, run: run, bugs: bugs})
	return "queued", nil
}

func (r *stagingQARig) handList() []stagingHand {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.hands)
}

// settled makes magnum's registry hold the task's PR open and settled at
// head: CI green, reviewed clean there, no fix loop, its files listed.
func (r *stagingQARig) settled(head string) {
	r.magnum.setPR(followRef, r.prAt(head))
}

// prAt is the task's PR settled at head, live at head on every env of
// the rig as the review daemon's record tells it (the screen's cells).
func (r *stagingQARig) prAt(head string) *PRState {
	var live []engine.StagingEnv
	for _, s := range r.cfg.Stagings(followRef.Repo) {
		live = append(live, engine.StagingEnv{Env: s.Name, State: string(staging.StateLatest), InTip: head, Live: true})
	}
	return &PRState{Found: true, DaemonUp: true, Watched: true, OpenWatch: true, GHState: store.GHOpen, Head: head, ReviewedSHA: head,
		CI: &tui.CIInfo{State: "passed"}, Review: &store.ReviewSummary{SHA: head, Event: "APPROVE"},
		Files: []string{"app/views/settings/security.html.erb"}, Stagings: live}
}

// live makes env's status the PR's head live there, deployed at at.
func (r *stagingQARig) live(env, head string, at time.Time) {
	r.stg.set(env, staging.EnvStatus{State: staging.StateLatest, InTip: head, DeployedTip: "d-" + env + "-" + at.Format("150405"),
		DeployedAt: at, PushedAt: at.Add(-10 * time.Minute)})
}

// step is a tick, then the end of the work it began off the loop.
func (r *stagingQARig) step() {
	r.t.Helper()
	r.tick()
	r.e.waitBackground()
}

// record is the task's staging-qa.json.
func (r *stagingQARig) record() stagingQARecord {
	return readStagingQA(r.layout.FactoryTaskDir(r.task.ID))
}

// env is env's entry of the record (the zero entry for none).
func (r *stagingQARig) env(name string) stagingQAEnv {
	if e := r.record().find(name); e != nil {
		return *e
	}
	return stagingQAEnv{}
}

// toWalk steps until env's walker is asked and walks.
func (r *stagingQARig) toWalk(env string) stagingQARun {
	r.t.Helper()
	for range 6 {
		r.step()
		rec := r.env(env)
		if run := rec.inFlight(); run != nil && !run.Asked.IsZero() {
			return *run
		}
	}
	r.t.Fatalf("%s's walker never walks: %+v", env, r.env(env))
	return stagingQARun{}
}

// stagingPage is one page a test's walker saves: its path on the env, the
// probe's status, its console's lines and the check it shows.
type stagingPage struct {
	url     string
	status  int
	console []string
	text    string
	expects int // the page's expected_status
}

// verdictOf writes run's pages (each its shot, its probe with the run's
// nonce, its console log) and its verdict, rows and summary as given, in
// the run's folder.
func (r *stagingQARig) verdictOf(run stagingQARun, rows []QARow, summary string, pages ...stagingPage) {
	r.t.Helper()
	runPath := filepath.Join(r.layout.FactoryTaskDir(r.task.ID), filepath.FromSlash(run.Dir))
	v := QAVerdict{Version: QAVerdictVersion, Head: run.Head, Rows: rows, Summary: summary, Defects: []QADefect{}}
	for i, pg := range pages {
		n := fmt.Sprintf("%02d", i+1)
		shot, probe, console := "pages/"+n+".png", "pages/"+n+".json", "console/"+n+".log"
		p, err := json.Marshal(QAProbe{Nonce: run.Nonce, URL: pg.url, Title: "Security", Text: cmp.Or(pg.text, "Passkeys added Nov 4"),
			HTML: "<main>passkeys</main>", Status: pg.status})
		if err != nil {
			r.t.Fatal(err)
		}
		for rel, body := range map[string]string{shot: pngMagic + "the page", probe: string(p), console: strings.Join(pg.console, "\n")} {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(runPath, rel)), 0o700); err != nil {
				r.t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runPath, rel), []byte(body), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}
		v.Pages = append(v.Pages, QAPage{ID: "P" + fmt.Sprint(i+1), Path: "/settings/security", State: "signed_in", Side: "after", Shot: shot,
			Probe: probe, Console: console, Status: pg.status, Checks: []string{"A1"},
			ExpectedStatus: pg.expects})
	}
	b, err := json.Marshal(v)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runPath, qaVerdictFile), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// voidPage is a page of void's that shows the check, with status 200.
var voidPage = stagingPage{url: "https://void.example.com/settings/security", status: 200}

// passRow and failRow are A1's rows.
var (
	passRow = QARow{Check: "A1", Result: QARowPass, Page: "P1", Why: "the date shows as a date"}
	failRow = QARow{Check: "A1", Result: QARowFail, Page: "P1", Why: "the date shows as a raw timestamp"}
)

// The walk starts only on a live, settled head: each condition that does
// not hold starts no browser, no sign-in and no walker, and the env's wait
// names it; with all of them, the factory's browser starts for the env and
// signs in, outside any pane.
func TestStagingQAStartsOnlyOnALiveSettledHead(t *testing.T) {
	short := textx.ShortSHA(prHead)
	for name, tc := range map[string]struct {
		edit func(r *stagingQARig)
		want string
	}{
		"CI runs":         {func(r *stagingQARig) { r.prEdit(func(p *PRState) { p.CI = &tui.CIInfo{State: "pending"} }) }, "CI runs at " + short},
		"CI failed":       {func(r *stagingQARig) { r.prEdit(func(p *PRState) { p.CI = &tui.CIInfo{State: "failed"} }) }, "CI failed at " + short},
		"CI not read":     {func(r *stagingQARig) { r.prEdit(func(p *PRState) { p.CI = nil }) }, "CI at " + short + " is not read yet"},
		"not reviewed":    {func(r *stagingQARig) { r.prEdit(func(p *PRState) { p.Review.SHA = "f00" + p.Review.SHA[3:] }) }, "magnum has not reviewed " + short + " yet"},
		"review leaves":   {func(r *stagingQARig) { r.prEdit(func(p *PRState) { p.Review.Counts = [4]int{0, 1, 0, 0} }) }, "magnum's review leaves 1 finding open"},
		"a fix loop":      {func(r *stagingQARig) { r.prEdit(func(p *PRState) { p.Fixing = true }) }, "a fix loop works on the PR"},
		"not on void":     {func(r *stagingQARig) { r.stg.set("void", staging.EnvStatus{State: staging.StateNone}) }, "is not on void: E deploys it to void for QA"},
		"pushed, waiting": {func(r *stagingQARig) { r.pushed("void", r.clock.Now().Add(-6*24*time.Hour)) }, "void has recorded no deployment since"},
		"runner lost": {func(r *stagingQARig) {
			r.stg.set("void", staging.EnvStatus{State: staging.StatePushed, Detail: staging.DetailCIRunnerLost, InTip: prHead})
		}, "void's CI runner was lost on the deploy of " + short + " (a spot interruption)"},
		"unknown": {func(r *stagingQARig) {
			r.stg.set("void", staging.EnvStatus{State: staging.StateUnknown, Why: "no refresh yet"})
		}, "void's staging status is unknown: no refresh yet"},
		"not settled": {func(r *stagingQARig) { r.live("void", prHead, r.clock.Now().Add(-time.Minute)) }, "QA on void starts at "},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagingQARig(t)
			tc.edit(r)
			r.step()
			r.step()
			if got := r.env("void"); got.State != StagingQAWaiting || !strings.Contains(got.Why, tc.want) {
				t.Fatalf("void: %s %q, want waiting with %q", got.State, got.Why, tc.want)
			}
			if b := r.copies.startedBrowsers; len(b) != 0 || len(r.signIns) != 0 || len(r.rt.askCalls()) != 0 {
				t.Fatalf("a walk started: browsers %v, sign-ins %v, asks %+v", b, r.signIns, r.rt.askCalls())
			}
		})
	}
	r := newStagingQARig(t)
	r.step()
	if got := r.env("void"); got.State != StagingQAWalking || len(got.Runs) != 1 {
		t.Fatalf("void on a live settled head: %+v, want a walk", got)
	}
	if b := r.copies.startedBrowsers; len(b) != 1 || b[0] != fmt.Sprintf("staging-%d-void", r.task.ID) {
		t.Fatalf("browsers %v, want the factory's own for the task's void", b)
	}
	if len(r.signIns) != 1 || !slices.Equal(r.signIns[0][:2], stagingSignIn) || !slices.Contains(r.signIns[0], "MAGNUM_STAGING_CDP=http://127.0.0.1:9333") ||
		!slices.Contains(r.signIns[0], "MAGNUM_STAGING_URL=https://void.example.com") {
		t.Fatalf("sign-ins %v, want the env's command with the browser and the URL", r.signIns)
	}
	if got := r.env("bastion"); got.State != StagingQAWaiting || !strings.Contains(got.Why, "waits for QA on void") {
		t.Fatalf("bastion: %+v, want it after void", got)
	}
}

// prEdit edits the task's PR as magnum's registry holds it.
func (r *stagingQARig) prEdit(edit func(p *PRState)) {
	p := r.prAt(prHead)
	edit(p)
	r.magnum.setPR(followRef, p)
}

// pushed makes env's status the PR's head pushed, with no deployment of it
// yet, the env's newest deployment at deployed.
func (r *stagingQARig) pushed(env string, deployed time.Time) {
	r.stg.set(env, staging.EnvStatus{State: staging.StatePushed, Detail: staging.DetailNotConfirmed, InTip: prHead, DeployedTip: "d-old",
		DeployedAt: deployed, PushedAt: r.clock.Now().Add(-20 * time.Minute)})
}

// The wait for the settle shows when the walk starts: the deployment's
// time and the env's settle (15 minutes by default); past it, it walks.
func TestStagingQAWaitsForTheSettle(t *testing.T) {
	r := newStagingQARig(t)
	r.live("void", prHead, r.clock.Now().Add(-5*time.Minute))
	r.step()
	want := fmt.Sprintf("QA on void starts at %s, once its deployment of %s settles (15m)", clock(r.clock.Now().Add(10*time.Minute)), textx.ShortSHA(prHead))
	if got := r.env("void"); got.State != StagingQAWaiting || got.Why != want {
		t.Fatalf("void: %s %q, want %q", got.State, got.Why, want)
	}
	r.clock.Add(10 * time.Minute)
	r.step()
	if got := r.env("void"); got.State != StagingQAWalking {
		t.Fatalf("void past its settle: %+v, want a walk", got)
	}
}

// A head that is not the env's (an older head of the PR is there, or none)
// is never walked: the move is E, which deploys it, and the factory writes
// no deploy request of its own.
func TestStagingQANeverWalksAnOutdatedHead(t *testing.T) {
	r := newStagingQARig(t)
	r.stg.set("void", staging.EnvStatus{State: staging.StateOutdated, InTip: "0ld" + prHead[3:], Behind: 1})
	for range 3 {
		r.step()
	}
	got := r.env("void")
	if got.State != StagingQAWaiting || got.Move != "E deploys it" || !strings.Contains(got.Why, "an older head of the PR is on void") {
		t.Fatalf("void: %+v, want waiting with the move E", got)
	}
	if len(r.copies.startedBrowsers) != 0 || len(r.rt.askCalls()) != 0 {
		t.Fatalf("an outdated head was walked")
	}
	lines := stagingQALines(r.cfg, r.task.Repo, r.record())
	if len(lines) == 0 || !strings.Contains(lines[0], "E deploys it") {
		t.Fatalf("the card's lines %q, want void's naming E", lines)
	}
}

// The factory writes no staging deploy request in slice 1: across a walk
// whose bugs go to the fixer, and a head that is not on the env, nothing is
// asked of magnum's daemon.
func TestTheFactoryWritesNoStagingDeployInSlice1(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.step()
	r.step()
	if len(r.handList()) != 1 {
		t.Fatalf("hands %+v, want the bugs handed", r.handList())
	}
	r.stg.set("void", staging.EnvStatus{State: staging.StateNone})
	r.settled("b0b" + prHead[3:])
	r.step()
	r.reqs.mu.Lock()
	defer r.reqs.mu.Unlock()
	for _, q := range r.reqs.reqs {
		if q.kind == engine.ReqStagingDeploy {
			t.Fatalf("the factory asked magnum for a staging deploy: %+v", q)
		}
	}
}

// The walker launches denied Keychain's security and Linux's secret-tool
// (bare and by their paths), every MCP tool and Claude in Chrome, and, for
// the walk, the env's sign-in command by its path and its name, its file and
// the sign-in's output; it runs on Claude, with the env's URL, the head and
// the browser's DevTools address in its prompt, never the sign-in command.
func TestTheStagingWalkerCannotRunSecurity(t *testing.T) {
	r := newStagingQARig(t)
	r.toWalk("void")
	asks := r.rt.askCalls()
	if len(asks) != 1 || asks[0].role != config.FactoryStagingWalkerRole {
		t.Fatalf("asks %+v, want the staging walker", asks)
	}
	i := slices.IndexFunc(asks[0].args, func(a string) bool { return strings.HasPrefix(a, "--disallowedTools=") })
	if i < 0 || !slices.Contains(asks[0].args, "--no-chrome") {
		t.Fatalf("args %v, want --no-chrome and denied tools", asks[0].args)
	}
	denied := strings.Split(strings.TrimPrefix(asks[0].args[i], "--disallowedTools="), ",")
	out := r.e.signInDir()
	for _, want := range []string{"mcp__*", "Bash(security:*)", "Bash(/usr/bin/security:*)", "Bash(secret-tool:*)", "Bash(/usr/bin/secret-tool:*)",
		"Bash(osascript:*)", "Bash(/opt/qa/sign-in:*)", "Bash(sign-in:*)", "Read(//opt/qa/sign-in)", "Edit(//opt/qa/sign-in)", "Read(/" + out + "/**)"} {
		if !slices.Contains(denied, want) {
			t.Errorf("the walker's denied tools %v lack %s", denied, want)
		}
	}
	if role, ok := r.cfg.FactoryRole(config.FactoryStagingWalkerRole); !ok || role.AgentKind() != config.KindClaude {
		t.Errorf("the staging walker is %+v, want a Claude role", role)
	}
	p := asks[0].prompt
	for _, want := range []string{"https://void.example.com", prHead, "--cdp http://127.0.0.1:9333", "magnum-qa-pr-12360", "you are signed in already"} {
		if !strings.Contains(p, want) {
			t.Errorf("the walker's prompt lacks %q", want)
		}
	}
	for _, leak := range []string{"/opt/qa/sign-in", out} {
		if strings.Contains(p, leak) {
			t.Errorf("the walker's prompt names %q", leak)
		}
	}
}

// The walker's pane carries its browser as the local walker's does, in its
// env (AGENT_BROWSER_CDP, the run's own session of the tool), so a command
// that leaves the prompt's --cdp out still reaches the signed-in browser;
// and the staging walker's shims come first on its PATH, again before each
// Bash command (CLAUDE_ENV_FILE): its security and secret-tool exit 1 with
// one line of words and print nothing of the real tool's, and its open and
// osascript open and run nothing.
func TestTheStagingWalkersPaneCarriesItsBrowserAndTheShims(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	asks := r.rt.askCalls()
	if len(asks) != 1 {
		t.Fatalf("asks %+v", asks)
	}
	env, shims := asks[0].env, r.e.stagingShims()
	session := stagingBrowserSession(strconv.FormatInt(r.task.ID, 10), "void", run.N)
	if env[qaEnvCDP] != "http://127.0.0.1:9333" || env[qaEnvSession] != session || env["BROWSER"] != "true" {
		t.Fatalf("the walker's env %v, want its browser attached (session %s)", env, session)
	}
	if !strings.Contains(asks[0].prompt, "--session "+session+" --cdp http://127.0.0.1:9333") {
		t.Errorf("the prompt's flags name another session than the env's %s", session)
	}
	if !strings.HasPrefix(env["PATH"], shims+":") {
		t.Fatalf("the walker's PATH %q, want the shims %s first", env["PATH"], shims)
	}
	if b, err := os.ReadFile(env[qaEnvClaudeEnv]); err != nil || !strings.Contains(string(b), "export PATH='"+shims+"':") {
		t.Fatalf("CLAUDE_ENV_FILE %s: %q, %v; want it to put the shims first", env[qaEnvClaudeEnv], b, err)
	}
	for _, name := range []string{"security", "secret-tool"} {
		var stdout, stderr strings.Builder
		cmd := exec.Command(filepath.Join(shims, name), "find-generic-password", "-w", "-s", "qa")
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() == 0 || stdout.Len() != 0 ||
			strings.Count(stderr.String(), "\n") != 1 || !strings.Contains(stderr.String(), "refused `"+name+"`") {
			t.Errorf("the %s shim: %v, stdout %q, stderr %q; want exit 1, one line of words, no output", name, err, stdout.String(), stderr.String())
		}
	}
	for _, name := range []string{"open", "osascript"} {
		if fi, err := os.Stat(filepath.Join(shims, name)); err != nil || fi.Mode().Perm()&0o100 == 0 {
			t.Errorf("the %s shim: %v, %v", name, fi, err)
		}
	}
	if strings.HasPrefix(shims, r.layout.FactoryShims()+string(filepath.Separator)) == false {
		t.Errorf("the shims %s are not the factory's", shims)
	}
	if _, err := os.Stat(filepath.Join(r.layout.FactoryShims(), "security")); !os.IsNotExist(err) {
		t.Errorf("the copies' servers' shims hold a security shim: %v", err)
	}
}

// The sign-in's output goes the moment the sign-in exits 0, before the
// walker is asked, so it never lives while a walker runs; the walk then
// goes on as before. A failed sign-in's output stays, outside the walker's
// reach (no walker is asked), until its walk's record is written, and then
// goes.
func TestTheSignInOutputIsGoneOnceTheWalkerIsAsked(t *testing.T) {
	r := newStagingQARig(t)
	out := r.e.signInOut(r.task.ID, "void")
	var atAsk []error
	r.rt.onAsk = func(registry.Task, config.Role, string) {
		_, err := os.Stat(out)
		atAsk = append(atAsk, err)
	}
	r.step() // the browser starts and the sign-in runs, off the loop
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("the sign-in's output after it ran, before the loop read its exit: %v", err)
	}
	run := r.toWalk("void")
	if len(atAsk) != 1 || !os.IsNotExist(atAsk[0]) {
		t.Fatalf("the sign-in's output as the walker is asked: %v, want it gone", atAsk)
	}
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step()
	if got := r.env("void"); got.State != StagingQAPassed {
		t.Fatalf("the walk after its sign-in's output went: %s %q, want passed", got.State, got.Why)
	}
	f := newStagingQARig(t)
	f.exit = 1
	out = f.e.signInOut(f.task.ID, "void")
	f.step()
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("a failed sign-in's output before its walk's record: %v", err)
	}
	f.step()
	if got := f.env("void"); got.State != StagingQAYou || len(got.Runs) != 1 || got.Runs[0].Outcome != walkUnavailable {
		t.Fatalf("a failed sign-in: %+v", got)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("a failed sign-in's output stays after its walk's record: %v", err)
	}
	if len(f.rt.askCalls()) != 0 {
		t.Errorf("a failed sign-in asked the walker: %+v", f.rt.askCalls())
	}
}

// The factory's start sweeps the sign-ins' outputs a crash left: no walk
// runs then.
func TestTheFactorysStartSweepsTheSignInOutputsACrashLeft(t *testing.T) {
	r := newStagingQARig(t)
	left := r.e.signInOut(41, "void")
	if err := os.MkdirAll(filepath.Dir(left), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(left, []byte("left by a crash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.e.startup(r.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Fatalf("a crash's sign-in output stays after the start: %v", err)
	}
}

// An env whose qa predates url and sign_in has its QA off: the factory's
// start logs it once, the ticks walk nothing on it, and an env with QA on
// walks as before.
func TestTheFactoryLogsStagingQAOffOnceAtItsStart(t *testing.T) {
	r := newStagingQARig(t)
	r.cfg.Factory.Repos[0].Staging[2].URL, r.cfg.Factory.Repos[0].Staging[2].SignIn = "", nil // bastion: qa alone
	const line = "staging QA is off on bastion: set url and sign_in to turn it on"
	if err := r.e.startup(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.toWalk("void")
	r.step()
	if n := strings.Count(r.log.String(), line); n != 1 {
		t.Fatalf("the log names bastion's QA off %d times, want once:\n%s", n, r.log.String())
	}
	if rec := r.record().find("bastion"); rec != nil {
		t.Fatalf("bastion, QA off, has a record: %+v", rec)
	}
}

// The sign-in runs outside any pane, as the env's command with no shell: a
// secret it prints reaches its 0600 output file alone, never an event, the
// log, the walker's prompt or the record; a sign-in that fails shows its
// exit status only, and the walk does not start; one that works hands the
// walker a signed-in browser. The command runs as /bin/sh runs a script on
// a Mac and on Linux alike.
func TestSignInRunsOutsideAPaneAndLogsNoOutput(t *testing.T) {
	const secret = "s3cr3t-hunter2-passw0rd"
	bin := t.TempDir()
	for _, exit := range []string{"3", "0"} {
		script := filepath.Join(bin, "qa-sign-in-"+exit)
		body := "#!/bin/sh\necho \"password: " + secret + "\"\necho \"" + secret + "\" >&2\n[ -n \"$MAGNUM_STAGING_CDP\" ] || exit 9\nexit " + exit + "\n"
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		r := newStagingQARig(t)
		r.cfg.Factory.Repos[0].Staging[0].SignIn = []string{script}
		var wrote []byte // the output file as the real sign-in left it
		var mode os.FileMode
		r.e.signInRun = func(ctx context.Context, argv, extra, unset []string, out string) (int, error) {
			n, err := runSignIn(ctx, argv, extra, unset, out)
			wrote, _ = os.ReadFile(out)
			if fi, err := os.Stat(out); err == nil {
				mode = fi.Mode().Perm()
			}
			return n, err
		}
		for range 3 {
			r.step()
		}
		out := r.e.signInOut(r.task.ID, "void")
		if !strings.Contains(string(wrote), secret) || mode != 0o600 || strings.HasPrefix(out, r.layout.FactoryTasks()) {
			t.Fatalf("exit %s: the output file %s held %q, mode %v; want the command's output, 0600, outside the tasks' folders", exit, out, wrote, mode)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) { // exit 3: its walk ended; exit 0: the walker is asked
			t.Fatalf("exit %s: the output file stays: %v", exit, err)
		}
		evs, err := r.reg.Events(r.ctx, r.task.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs {
			if strings.Contains(ev.Text, secret) || strings.Contains(ev.Text, script) {
				t.Fatalf("exit %s: event %q names the secret or the command", exit, ev.Text)
			}
		}
		rec, _ := os.ReadFile(filepath.Join(r.layout.FactoryTaskDir(r.task.ID), stagingQAFile))
		for _, where := range []string{r.log.String(), string(rec)} {
			if strings.Contains(where, secret) {
				t.Fatalf("exit %s: the secret reached %q", exit, where)
			}
		}
		for _, a := range r.rt.askCalls() {
			if strings.Contains(a.prompt, secret) {
				t.Fatalf("exit %s: the secret reached the walker's prompt", exit)
			}
		}
		got := r.env("void")
		if exit == "3" {
			if got.State != StagingQAYou || !strings.Contains(got.Why, "the sign-in command for void exited with status 3") || len(r.rt.askCalls()) != 0 {
				t.Fatalf("a failed sign-in: %+v, asks %d; want you, its exit status, no walker", got, len(r.rt.askCalls()))
			}
			if alerts := r.events(r.task.ID, "alert"); len(alerts) != 1 || !strings.Contains(alerts[0].Text, "exited with status 3") {
				t.Fatalf("alerts %+v, want one with the exit status", alerts)
			}
			continue
		}
		if len(r.rt.askCalls()) != 1 {
			t.Fatalf("a sign-in that worked: %+v, asks %d; want the walker asked", got, len(r.rt.askCalls()))
		}
	}
}

// Rows decide, with the factory's own checks, whatever the walker's
// summary says: a FAIL row under "everything passed" is a bug, handed to
// the fixer; every row PASS under "it failed" passes.
func TestStagingVerdictCountsRowsNotTheSummary(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "everything passed, all good", voidPage)
	r.step()
	if got := r.env("void"); got.Runs[0].Outcome != walkBugs || got.Runs[0].Fail != 1 {
		t.Fatalf("a FAIL row under a passing summary: %+v", got.Runs[0])
	}
	r.step()
	if h := r.handList(); len(h) != 1 || h[0].env != "void" || h[0].head != prHead || h[0].run != 1 {
		t.Fatalf("hands %+v, want void's bugs at the head", h)
	}
	if bs := r.bugsOf(r.handList()[0]); bs.Env != "void" || bs.Head != prHead || len(bs.Bugs) != 1 || bs.Bugs[0].Class != QACheckFailed ||
		bs.Bugs[0].Check != "A1" || bs.Bugs[0].Path != "/settings/security" || !strings.HasSuffix(bs.Bugs[0].Shot, "/pages/01.png") {
		t.Fatalf("qa-bugs.json %+v", bs)
	}

	p := newStagingQARig(t)
	run = p.toWalk("void")
	p.verdictOf(run, []QARow{passRow}, "it failed, nothing works", voidPage)
	p.step()
	if got := p.env("void"); got.State != StagingQAPassed || got.Why != "passed at "+textx.ShortSHA(prHead)+" · 1/1 checks" {
		t.Fatalf("every row PASS under a failing summary: %s %q", got.State, got.Why)
	}
	if len(p.handList()) != 0 {
		t.Fatalf("a passed walk handed bugs: %+v", p.handList())
	}
}

// A page off the env's own host over https makes the verdict invalid: the
// walker gets one nudge naming the page's host, and a verdict still refused
// after it ends the walk waiting on you, with an alert.
func TestStagingVerdictRefusesAPageOffTheEnvsHost(t *testing.T) {
	for _, off := range []string{"https://shop.example.net/settings/security", "http://void.example.com/settings/security"} {
		r := newStagingQARig(t)
		run := r.toWalk("void")
		r.verdictOf(run, []QARow{passRow}, "", stagingPage{url: off, status: 200})
		r.step()
		again := r.rt.againCalls()
		if len(again) != 1 || !strings.Contains(again[0].prompt, "which is not on void's own host void.example.com over https") {
			t.Fatalf("%s: nudges %+v, want one naming the host", off, again)
		}
		r.step()
		if rec := r.env("void"); len(r.rt.againCalls()) != 1 || rec.inFlight() == nil {
			t.Fatalf("%s: the same verdict nudged again or ended the walk: %+v", off, r.env("void"))
		}
		r.verdictOf(run, []QARow{passRow}, "fixed", stagingPage{url: off, status: 201})
		r.step()
		got := r.env("void")
		if got.State != StagingQAYou || !strings.Contains(got.Why, "refused after its nudge") || len(r.rt.againCalls()) != 1 {
			t.Fatalf("%s: %s %q, nudges %d; want you after one nudge", off, got.State, got.Why, len(r.rt.againCalls()))
		}
		if alerts := r.events(r.task.ID, "alert"); len(alerts) != 1 {
			t.Fatalf("%s: alerts %+v, want one", off, alerts)
		}
	}
}

// A 5xx is a server_error, P1, and it blocks: as a page's status, or as a
// response its console shows; a 4xx or a console line with no 5xx is none.
// A 5xx page is one bug: its server_error stays, its error_page goes.
func TestAServerErrorIsCritical(t *testing.T) {
	page := QAPage{ID: "P1", Path: "/settings"}
	for _, tc := range []struct {
		status  int
		console []string
		want    bool
	}{
		{502, nil, true},
		{200, []string{"[error] Failed to load resource: the server responded with a status of 503 (Service Unavailable)"}, true},
		{200, []string{"[error] Failed to load resource: the server responded with a status of 404 (Not Found)"}, false},
		{404, nil, false},
		{200, []string{"[log] 500 orders loaded"}, false},
	} {
		got := detectServerError(page, QAProbe{Status: tc.status}, tc.console)
		if (len(got) == 1) != tc.want || tc.want && (got[0].Class != QAServerError || got[0].Severity != "P1") {
			t.Errorf("status %d, console %q: %+v, want a server_error %v", tc.status, tc.console, got, tc.want)
		}
	}
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{passRow}, "", stagingPage{url: voidPage.url, status: 500})
	r.step()
	r.step()
	h := r.handList()
	if len(h) != 1 {
		t.Fatalf("hands %+v, want the 5xx handed", h)
	}
	bs := r.bugsOf(h[0])
	if len(bs.Bugs) != 1 || bs.Bugs[0].Class != QAServerError || bs.Bugs[0].Severity != "P1" {
		t.Fatalf("qa-bugs.json %+v, want the 5xx page as one bug, a P1 server_error (no error_page beside it)", bs)
	}
	if got := r.env("void"); !strings.Contains(got.Why, "1 bug") {
		t.Fatalf("void after a 5xx page: %q, want one bug", got.Why)
	}
}

// A 404 that a passed check expects (an address that must be gone) is no
// bug of a walk; one the page does not name as expected is, and so is any
// 5xx.
func TestA404APassedCheckExpectsIsNoBug(t *testing.T) {
	row := QARow{Check: "A1", Result: QARowPass, Page: "P1", Why: "the address answers 404"}
	for name, tc := range map[string]struct {
		status, expects int
		url             string // where the address led
		class           string // the bug's class, "" for a pass
	}{
		"expected and passed":          {404, 404, voidPage.url, ""},
		"not named expected":           {404, 0, voidPage.url, QAErrorPage},
		"a redirect to a missing page": {404, 404, "https://void.example.com/login", QAErrorPage},
		"a 5xx named expected":         {500, 500, voidPage.url, QAServerError},
		"a 5xx where a 404 is":         {500, 404, voidPage.url, QAServerError},
	} {
		t.Run(name, func(t *testing.T) {
			r := newStagingQARig(t)
			run := r.toWalk("void")
			r.verdictOf(run, []QARow{row}, "", stagingPage{url: tc.url, status: tc.status, expects: tc.expects, text: "404 Not here"})
			r.step()
			got := r.env("void")
			if tc.class == "" && got.State != StagingQAPassed {
				t.Fatalf("void %s %q, want passed", got.State, got.Why)
			}
			if tc.class != "" && (!strings.Contains(got.Why, "1 bug") || !strings.Contains(got.Why, tc.class)) {
				t.Fatalf("void %s %q, want one %s", got.State, got.Why, tc.class)
			}
		})
	}
}

// What makes a 404 expected: the page's own address answered it, every
// check the page shows passed, no other row names the page, and nothing
// on it is an exception.
func TestWhatMakesA404Expected(t *testing.T) {
	const host = "https://void.example.com"
	page := QAPage{ID: "P1", Path: "/orders?format=csv", ExpectedStatus: 404, Checks: []string{"A1"}}
	probe := QAProbe{URL: host + "/orders?format=csv", Status: 404, Title: "404", Text: "The page cannot be found"}
	pass := []QARow{{Check: "A1", Result: QARowPass, Page: "P1"}}
	for name, tc := range map[string]struct {
		change func(*QAPage, *QAProbe)
		rows   []QARow
		want   bool
	}{
		"the check passed":      {nil, pass, true},
		"an empty page":         {func(_ *QAPage, p *QAProbe) { p.Title, p.Text = "", "" }, pass, true},
		"the page has no check": {func(pg *QAPage, _ *QAProbe) { pg.Checks = nil }, pass, false},
		"a check with no row":   {func(pg *QAPage, _ *QAProbe) { pg.Checks = []string{"A1", "A2"} }, pass, false},
		"its check failed":      {nil, []QARow{{Check: "A1", Result: QARowFail, Page: "P1"}}, false},
		"another row is blocked on the page": {nil, append(slices.Clone(pass),
			QARow{Check: "A2", Result: QARowBlocked, Cause: QACauseApp, Page: "P1"}), false},
		"a redirect to a missing page": {func(_ *QAPage, p *QAProbe) { p.URL = host + "/login" }, pass, false},
		"a redirect to another query":  {func(_ *QAPage, p *QAProbe) { p.URL = host + "/orders?format=html" }, pass, false},
		"a query the walker left out":  {func(pg *QAPage, _ *QAProbe) { pg.Path = "/orders" }, pass, true},
		"a page the probe cut":         {func(_ *QAPage, p *QAProbe) { p.Truncated = true }, pass, false},
		"an error's words hidden in an attribute": {func(_ *QAPage, p *QAProbe) {
			p.HTML = `<main data-i18n="Unhandled Runtime Error"><pre>Not Found</pre></main>`
		}, pass, true},
		"an exception in its text": {func(_ *QAPage, p *QAProbe) { p.Text = "Unhandled Runtime Error" }, pass, false},
		"a trace in a pre": {func(_ *QAPage, p *QAProbe) {
			p.HTML = `<pre class="t"><span>Traceback</span> (most recent call last)</pre>`
		}, pass, false},
	} {
		pg, p := page, probe
		if tc.change != nil {
			tc.change(&pg, &p)
		}
		if got := expected404(pg, p, tc.rows); got != tc.want {
			t.Errorf("%s: expected %v, want %v", name, got, tc.want)
		}
	}
}

// A deployment of the env during the walk disturbs the run: none of its
// bugs, its 5xx among them, is handed; the env is walked once more after the
// new deployment settles; a second disturbed run waits on you.
func TestADeploymentDuringTheWalkDisturbsTheRun(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{passRow}, "", stagingPage{url: voidPage.url, status: 502})
	r.live("void", prHead, r.clock.Now()) // a coworker's deploy as the walk runs
	r.step()
	got := r.env("void")
	if got.Runs[0].Outcome != walkDisturbed || len(r.handList()) != 0 {
		t.Fatalf("a run a deployment disturbed: %+v, hands %+v; want disturbed, nothing handed", got.Runs[0], r.handList())
	}
	r.step()
	if got := r.env("void"); got.State != StagingQAWaiting || !strings.Contains(got.Why, "QA on void starts at") {
		t.Fatalf("after the disturbed run: %s %q, want the next settle", got.State, got.Why)
	}
	r.clock.Add(16 * time.Minute)
	run = r.toWalk("void")
	if run.N != 2 || run.Again != walkDisturbed {
		t.Fatalf("the walk after a disturbed run: %+v", run)
	}
	r.verdictOf(run, []QARow{passRow}, "", stagingPage{url: voidPage.url, status: 503})
	r.live("void", prHead, r.clock.Now())
	r.step()
	r.step()
	if got := r.env("void"); got.State != StagingQAYou || len(r.handList()) != 0 {
		t.Fatalf("a second disturbed run: %s %q, hands %+v; want you", got.State, got.Why, r.handList())
	}
}

// A walk blocked by its own harness alone walks once more, with its verdict
// as notes; a second one waits on you.
func TestHarnessOnlyBlocksWalkOnceMore(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	harness := QARow{Check: "A1", Result: QARowBlocked, Cause: QACauseHarn, Why: "the session expired"}
	r.verdictOf(run, []QARow{harness}, "", voidPage)
	r.step()
	run2 := r.toWalk("void")
	if run2.N != 2 || run2.Again != walkHarness {
		t.Fatalf("the walk after a harness run: %+v", run2)
	}
	asks := r.rt.askCalls()
	notes := filepath.Join(r.layout.FactoryTaskDir(r.task.ID), filepath.FromSlash(run.Dir), qaVerdictFile)
	if len(asks) != 2 || !strings.Contains(asks[1].prompt, "Its verdict is "+notes) || strings.Contains(asks[0].prompt, "Walk again") {
		t.Fatalf("the second walk's prompt does not name the first's verdict as its notes")
	}
	r.verdictOf(run2, []QARow{harness}, "", voidPage)
	r.step()
	r.step()
	if got := r.env("void"); got.State != StagingQAYou || !strings.Contains(got.Why, "blocked by the walk's own harness") {
		t.Fatalf("a second harness run: %s %q, want you", got.State, got.Why)
	}
}

// App bugs go to a QA-only fix cycle, at most 2 per env: each head the
// fixer pushes is walked again once live; the third time bugs are found the
// env waits on you. A hand refused (a Codex flag) is said with why and
// counts nothing.
func TestAppBugsGoToAQAOnlyFixCycle(t *testing.T) {
	r := newStagingQARig(t)
	r.handErr = refusedFix(fixRefusedKindOff, errors.New("fx-fixer runs on Codex, and example/shop#4530 is flagged: Codex never works on it again"))
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.step()
	r.step()
	if got := r.env("void"); got.State != StagingQABugs || !strings.Contains(got.Why, "the QA fix is not handed: fx-fixer runs on Codex") || len(got.Fixes) != 0 {
		t.Fatalf("a refused hand: %s %q, fixes %d", got.State, got.Why, len(got.Fixes))
	}
	r.mu.Lock()
	r.handErr = nil
	r.mu.Unlock()
	heads := []string{prHead, "b0b" + prHead[3:], "c0c" + prHead[3:]}
	for i, head := range heads {
		if i > 0 { // the fixer's push, live and settled
			r.settled(head)
			r.live("void", head, r.clock.Now().Add(-time.Hour))
			run = r.toWalk("void")
			r.verdictOf(run, []QARow{failRow}, "", voidPage)
		}
		r.step()
		r.step()
	}
	h := r.handList()
	if len(h) != 2 || h[0].head != heads[0] || h[1].head != heads[1] {
		t.Fatalf("hands %+v, want 2, at the first two heads", h)
	}
	got := r.env("void")
	if got.State != StagingQAYou || !strings.Contains(got.Why, "after 2 QA fixes on void") {
		t.Fatalf("the third time: %s %q, want you", got.State, got.Why)
	}
}

// Your accept binds to the head: the bugs at it pass, bastion after void
// goes on, and a new head blocks them again (void waits, its old verdict
// stale, and bastion waits for void again).
func TestAcceptBindsToTheHead(t *testing.T) {
	r := newStagingQARig(t)
	r.handErr = refusedFix(fixRefusedLaneOff, errors.New("the fix lane is off"))
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.step()
	if _, err := r.e.retryTask(r.ctx, RetryPayload{TaskID: r.task.ID, Staging: "void", AcceptQA: true}); err != nil {
		t.Fatal(err)
	}
	r.step()
	if got := r.env("void"); got.State != StagingQAAccepted || got.Accepted != prHead {
		t.Fatalf("void after your accept: %+v", got)
	}
	r.step()
	if got := r.env("bastion"); got.State != StagingQAWalking {
		t.Fatalf("bastion after void's accept: %s %q, want it walking", got.State, got.Why)
	}
	r = newStagingQARig(t)
	r.handErr = refusedFix(fixRefusedLaneOff, errors.New("the fix lane is off"))
	run = r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.step()
	if _, err := r.e.retryTask(r.ctx, RetryPayload{TaskID: r.task.ID, Staging: "void", AcceptQA: true}); err != nil {
		t.Fatal(err)
	}
	next := "b0b" + prHead[3:]
	r.settled(next)
	r.stg.set("void", staging.EnvStatus{State: staging.StateNone})
	r.step()
	got := r.env("void")
	if got.State != StagingQAWaiting || !strings.Contains(got.Why, "stale: bugs at "+textx.ShortSHA(prHead)+" (accepted by you there)") {
		t.Fatalf("void at a new head: %s %q, want its accept stale", got.State, got.Why)
	}
	if b := r.env("bastion"); !strings.Contains(b.Why, "waits for QA on void") {
		t.Fatalf("bastion at a new head: %q, want it after void again", b.Why)
	}
	r.live("void", next, r.clock.Now().Add(-time.Hour)) // the new head live: its bugs block, your old accept covers none
	run = r.toWalk("void")
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.step()
	r.step()
	if got := r.env("void"); got.State != StagingQABugs || got.Head != next {
		t.Fatalf("void's bugs at the new head: %s %q, want them blocking", got.State, got.Why)
	}
}

// Your skip ends the env skipped: it is never walked, and an env after it
// goes on.
func TestSkipEndsTheEnv(t *testing.T) {
	r := newStagingQARig(t)
	r.live("void", prHead, r.clock.Now().Add(-time.Minute)) // not settled: no walk yet
	r.step()
	if _, err := r.e.retryTask(r.ctx, RetryPayload{TaskID: r.task.ID, Staging: "void", Skip: true}); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Hour)
	r.step()
	r.step()
	if got := r.env("void"); got.State != StagingQASkipped || len(got.Runs) != 0 {
		t.Fatalf("void after your skip: %+v", got)
	}
	if got := r.env("bastion"); got.State != StagingQAWalking {
		t.Fatalf("bastion after void's skip: %s %q, want it walking", got.State, got.Why)
	}
	if _, err := r.e.retryTask(r.ctx, RetryPayload{TaskID: r.task.ID, Staging: "bart", Skip: true}); err == nil {
		t.Fatal("a skip of an env without QA went through")
	}
}

// A new head makes the verdict stale: void passed at the old head reads
// stale until the new head is walked.
func TestANewHeadMakesTheVerdictStale(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	r.verdictOf(run, []QARow{passRow}, "", voidPage)
	r.step()
	if got := r.env("void"); got.State != StagingQAPassed {
		t.Fatalf("void: %+v, want passed", got)
	}
	r.settled("b0b" + prHead[3:])
	r.stg.set("void", staging.EnvStatus{State: staging.StateNone})
	for range 2 {
		r.step()
	}
	got := r.env("void")
	if got.State != StagingQAWaiting || !strings.HasPrefix(got.Why, "stale: passed at "+textx.ShortSHA(prHead)+"; ") {
		t.Fatalf("void at a new head: %s %q, want its pass stale", got.State, got.Why)
	}
}

// A walk the daemon's stop cut (a drain) is interrupted, counts toward
// nothing, and the next daemon walks it afresh; so is one a crash left, with
// its walker parked and its browser stopped.
func TestStagingQASurvivesARestart(t *testing.T) {
	for _, crash := range []bool{false, true} {
		r := newStagingQARig(t)
		r.toWalk("void")
		if !crash {
			r.e.stopStagingWalks(r.ctx)
		}
		r.restart()
		r.e.signInRun, r.e.stagingQAFix = r.signInRun, r.hand
		r.step()
		got := r.env("void")
		cut := map[bool]string{false: qaCutDrain, true: qaCutCrash}[crash]
		if got.Runs[0].Outcome != walkInterrupted || got.Runs[0].Cut != cut {
			t.Fatalf("crash %v: the cut run %+v, want interrupted by %s", crash, got.Runs[0], cut)
		}
		run := r.toWalk("void")
		if run.N != 2 || run.Again != "" {
			t.Fatalf("crash %v: the walk after the cut: %+v, want a fresh run 2", crash, run)
		}
		if !slices.Contains(r.copies.stoppedBrowsers, fmt.Sprintf("staging-%d-void", r.task.ID)) ||
			!slices.Contains(r.rt.endAskCalls(), fmt.Sprintf("%d/%s", r.task.ID, config.FactoryStagingWalkerRole)) {
			t.Fatalf("crash %v: browsers stopped %v, parks %v", crash, r.copies.stoppedBrowsers, r.rt.endAskCalls())
		}
	}
}

// One walk per env at a time: a second task's PR live and settled on void
// waits for the first task's walk there, naming it.
func TestOneWalkPerEnvAtATime(t *testing.T) {
	r := newStagingQARig(t)
	other := r.h2Task("PR-12361", PRRef{Repo: followRef.Repo, Number: 4531})
	r.toWalk("void")
	r.step()
	o := readStagingQA(r.layout.FactoryTaskDir(other.ID)).find("void")
	if o == nil || o.State != StagingQAWaiting || o.Why != "PR-12360's QA walks void: one walk per environment at a time" {
		t.Fatalf("the second task's void: %+v", o)
	}
}

// h2Task is a second task published as ref in the rig's repository, its PR
// settled at prHead and live on the envs.
func (r *stagingQARig) h2Task(key string, ref PRRef) registry.Task {
	r.t.Helper()
	task := r.harness.task(key, registry.TaskActive, "publish")
	if err := r.reg.LinkPR(r.ctx, registry.PRLink{TaskID: task.ID, Repo: ref.Repo, Number: ref.Number, Branch: "zhuravel-" + key}); err != nil {
		r.t.Fatal(err)
	}
	if err := r.reg.TransitionTask(r.ctx, task.ID, nil, registry.TaskPublished, func(u *registry.TaskUpdate) { u.Set("pr_number", ref.Number) }); err != nil {
		r.t.Fatal(err)
	}
	r.magnum.setPR(ref, r.prAt(prHead))
	r.taskFile(task.ID, acceptanceFile, qaAcceptance)
	return r.reload(task.ID)
}

// No env without its qa key, its url or its sign_in walks: nothing starts,
// and no record is written.
func TestNoQAWithoutTheEnvsQAKey(t *testing.T) {
	for name, edit := range map[string]func(s *config.FactoryStaging){
		"no qa":      func(s *config.FactoryStaging) { s.QA = "" },
		"no url":     func(s *config.FactoryStaging) { s.URL = "" },
		"no sign_in": func(s *config.FactoryStaging) { s.SignIn = nil },
	} {
		r := newStagingQARig(t)
		for i := range r.cfg.Factory.Repos[0].Staging {
			edit(&r.cfg.Factory.Repos[0].Staging[i])
		}
		for range 3 {
			r.step()
		}
		if len(r.copies.startedBrowsers) != 0 || len(r.signIns) != 0 || len(r.rt.askCalls()) != 0 {
			t.Fatalf("%s: a walk started", name)
		}
		if _, err := os.Stat(filepath.Join(r.layout.FactoryTaskDir(r.task.ID), stagingQAFile)); !os.IsNotExist(err) {
			t.Fatalf("%s: staging QA wrote its record: %v", name, err)
		}
	}
}

// The screen draws each env's QA state in one line: on the PR's row as the
// env's staging cell (walking, passed, bugs with their count, skipped,
// waiting, you), and on the task's card as one line per env with why.
func TestTheScreenShowsEachEnvsQAInOneLine(t *testing.T) {
	r := newStagingQARig(t)
	run := r.toWalk("void")
	row := r.stagingRow(r.screen())
	if got := cellStates(row.Stagings); !slices.Equal(got, []string{"void=qa", "bart=latest", "bastion=qa-wait"}) {
		t.Fatalf("cells while void walks: %v", got)
	}
	r.handErr = refusedFix(fixRefusedLaneOff, errors.New("the fix lane is off"))
	r.verdictOf(run, []QARow{failRow}, "", voidPage)
	r.step()
	r.step()
	row = r.stagingRow(r.screen())
	if i := slices.IndexFunc(row.Stagings, func(c tui.StagingCell) bool { return c.Name == "void" }); i < 0 || row.Stagings[i].State != "qa-fail" ||
		row.Stagings[i].Count != "1" {
		t.Fatalf("void's cell after its bugs: %+v", row.Stagings)
	}
	lines := stagingQALines(r.cfg, r.task.Repo, r.record())
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "void · 1 bug; the QA fix is not handed") || !strings.HasPrefix(lines[1], "bastion · waits for QA on void") {
		t.Fatalf("the card's lines %q", lines)
	}
	for _, l := range lines {
		if strings.Contains(l, "\n") {
			t.Fatalf("a line of two: %q", l)
		}
	}
}
