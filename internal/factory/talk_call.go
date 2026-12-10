package factory

// The talk about a PR's calls (ReqTalk with a PR, TalkPayload.PR): you
// want to talk about the decision calls a PR's fixer left you, the factory
// screen's call card (screen_calls.go), with the PR's call liaison
// (prompts/factory-call-liaison.md). The daemon reads the PR's calls from
// magnum's registry as the screen does, refuses a PR whose calls wait on
// nobody (none open, a fixer at work, the PR closed or merged), writes the
// PR's data to the liaison's folder as files (the calls with the reply each
// option posts, the fixer's report, the calls' threads, the PR's diff), and
// hands the prompt, which carries the PR's key, link and head and the
// folder's path alone, to Runtime.TalkCall, off the loop as a task's talk
// runs (talk.go). The tick parks a call liaison once the PR's calls wait on
// nobody, or it idled for its role's timeout (parkCalls,
// Runtime.ParkCalls).

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/factory/runtime"
	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// callTalker is the runtime's part a PR's call liaison needs
// (runtime.Runtime's TalkCall, LiveCalls and ParkCalls), asked of
// Deps.Runtime as turnReader is: a runtime without it runs no call liaison.
type callTalker interface {
	TalkCall(ctx context.Context, c runtime.CallTalk) (string, error)
	LiveCalls(ctx context.Context) ([]runtime.LiveCall, error)
	ParkCalls(ctx context.Context, owed func(runtime.LiveCall) bool) []runtime.LiveCall
}

// prDiffer reads a PR's diff on GitHub (ghClient's PRDiff), asked of
// Deps.GitHub: a GitHub without it leaves the call liaison's folder with no
// diff.
type prDiffer interface {
	PRDiff(ctx context.Context, repo string, number int) (string, error)
}

// The files of a call liaison's folder, which its prompt names.
const (
	callCallsFile   = "calls.json"
	callReportFile  = "report.md"
	callThreadsFile = "threads.json"
	callDiffFile    = "diff.patch"
)

// callFileMax bounds the fixer's report and the PR's diff the folder keeps:
// a longer one is cut there, a line saying so.
const callFileMax = 4 << 20

// callParkEvery is how often the tick asks which call liaisons may park
// (parkCalls): each ask reads magnum's registry.
const callParkEvery = time.Minute

// talkPRRequest begins request q's talk about the calls of the PR p.PR
// names, off the loop as talkRequest begins a task's: one talk at a time a
// PR (a second stays pending until the first ended), none in a drain, and
// the record of the work a restart would cut names it while it runs.
func (e *Engine) talkPRRequest(ctx context.Context, q registry.Request, p TalkPayload) {
	repo, number, err := talkRef(p.PR)
	if err != nil {
		e.complete(ctx, q, err, "")
		return
	}
	key := runtime.CallKey(repo, number)
	if e.drainsHeld() || !e.beginCallTalk(key) {
		return
	}
	if cur, err := e.reg.RequestByID(ctx, q.ID); err == nil && cur.State != registry.RequestPending {
		e.endCallTalk(key)
		return
	}
	endWork := e.beginWork(WorkTalk, 0, "talk with the call liaison of "+key)
	e.bg.Go(func() {
		defer endWork()
		defer e.endCallTalk(key) // after the request is answered: no tick sees it pending without the mark
		e.runTalk(q, p)
	})
}

// talkRef reads TalkPayload.PR: owner/name#N or the PR's link, its
// repository lower-cased, as GitHub's names are case-insensitive and
// magnum's registry reads them so.
func talkRef(ref string) (repo string, number int, err error) {
	owner, name, n, err := github.ParseRef(ref, "")
	if err != nil {
		return "", 0, errors.New("a talk about a PR's calls names the PR as owner/name#N")
	}
	return strings.ToLower(owner + "/" + name), n, nil
}

// beginCallTalk marks a talk about the calls of the PR key names as
// running, false when one already is.
func (e *Engine) beginCallTalk(key string) bool {
	e.talkMu.Lock()
	defer e.talkMu.Unlock()
	if e.talkingCalls[key] {
		return false
	}
	if e.talkingCalls == nil {
		e.talkingCalls = map[string]bool{}
	}
	e.talkingCalls[key] = true
	return true
}

// endCallTalk ends the mark beginCallTalk made.
func (e *Engine) endCallTalk(key string) {
	e.talkMu.Lock()
	defer e.talkMu.Unlock()
	delete(e.talkingCalls, key)
}

// callsWait says whether st's calls wait on you, as the factory screen's
// call card asks them (fixerWait): the PR open in magnum's registry, parked
// on its fixer's attention with a report and calls, no fix at work or held
// in line. why says, in words after the PR's key, why they do not.
func callsWait(st PRState) (why string, ok bool) {
	switch {
	case !st.Found:
		return "is not in magnum's registry: no call of its fixer's to talk about", false
	case st.GHState == store.GHMerged, st.GHState == store.GHClosed:
		return "is " + strings.ToLower(st.GHState) + ": its calls are over", false
	case st.Fixing || st.FixHeld != "":
		return "has its fixer at work, or a fix in line: no call waits on you now", false
	case st.State != store.PRNeedsAttention || st.FixReport == "" || len(st.Calls) == 0:
		return "has no open call of its fixer's: nothing to talk about", false
	}
	return "", true
}

// talkPR is your talk about the calls of the PR p.PR names: its call
// liaison started or found, with its folder written (writeCallFolder) and
// its prompt rendered (callPrompt), handed to Runtime.TalkCall. It answers
// where you find the liaison. A PR whose calls wait on nobody is refused,
// saying why (callsWait). A TalkCall that errs with a pane is no failure, as
// a task's Talk (talkTask): only the first prompt waits.
func (e *Engine) talkPR(ctx context.Context, p TalkPayload) (string, error) {
	repo, number, err := talkRef(p.PR)
	if err != nil {
		return "", err
	}
	key := repo + "#" + strconv.Itoa(number)
	ct, ok := e.d.Runtime.(callTalker)
	switch {
	case e.d.Runtime == nil || !ok:
		return "", errors.New("this factory daemon runs no agents")
	case e.d.Magnum == nil:
		return "", errors.New("this factory daemon reads no registry of magnum's: it knows no PR's calls")
	}
	ref := PRRef{Repo: repo, Number: number}
	states, err := e.d.Magnum.PRStates(ctx, []PRRef{ref})
	if err != nil {
		return "", err
	}
	st := states[ref]
	if why, ok := callsWait(st); !ok {
		return "", fmt.Errorf("%s %s", key, why)
	}
	dir := e.d.Layout.FactoryCallDir(repo, number)
	if err := e.writeCallFolder(ctx, dir, repo, number, st); err != nil {
		return "", fmt.Errorf("the folder of %s's call liaison: %w", key, err)
	}
	prompt, err := e.callPrompt(key, cmp.Or(st.URL, "https://github.com/"+repo+"/pull/"+strconv.Itoa(number)), st.Head, dir)
	if err != nil {
		return "", err
	}
	e.log.Info("a PR's call liaison is asked for", "pr", key, "calls", len(st.Calls), "surface", p.Surface)
	pane, talkErr := ct.TalkCall(ctx, runtime.CallTalk{Repo: repo, Number: number, Dir: dir, Prompt: prompt})
	where := fmt.Sprintf("the call liaison of %s talks in pane %s of the factory's herdr session", key, pane)
	switch {
	case talkErr == nil:
		return where, nil
	case pane == "":
		return "", talkErr
	case errors.Is(talkErr, agents.ErrHumanActive):
		return where + "; its first prompt waits: you typed into its pane within human_cooldown; the next talk sends it", nil
	}
	why := textx.Clip(strings.Join(strings.Fields(scrub.Secrets(textx.FirstLine(talkErr.Error()))), " "), panicRunes)
	return where + "; its first prompt waits, and the next talk sends it: " + why, nil
}

// callPrompt is the call liaison's prompt (runtime.CallLiaisonRole's) for
// the PR key names: its link url, its head and the folder dir, with the
// magnum binary its one command runs. No text of the PR's goes in: the
// folder's files carry it.
func (e *Engine) callPrompt(key, url, head, dir string) (string, error) {
	spec, ok := e.cfg.FactoryRole(runtime.CallLiaisonRole)
	if !ok {
		return "", fmt.Errorf("the call liaison of %s: no factory role %s", key, runtime.CallLiaisonRole)
	}
	p, err := e.cfg.ResolvePrompt(spec.Prompt)
	if err != nil {
		return "", fmt.Errorf("the %s prompt: %w", spec.Name, err)
	}
	return agents.RenderPrompt(p, PromptData{CallPR: key, CallURL: url, CallHead: head, CallDir: dir,
		Magnum: execx.ShellQuote(cmp.Or(e.d.Layout.Binary(), "magnum"))})
}

// callsDoc is calls.json: the PR, the head its calls were left at, the
// head diff.patch is of ("" with no diff), the fixer's name and the open
// calls, in the card's order.
type callsDoc struct {
	PR       string     `json:"pr"`
	URL      string     `json:"url"`
	Title    string     `json:"title"`
	Head     string     `json:"head"`
	DiffHead string     `json:"diff_head,omitempty"`
	Fixer    string     `json:"fixer"`
	Calls    []callItem `json:"calls"`
}

// callItem is a call of calls.json: what its card draws, and each option
// with the reply the card posts for it (Reply); WontFix starts the reply of
// a won't fix, your reason after it. Item marks an item the fixer left you
// (FixerCall.Item): no option, no won't fix and no thread to decide in,
// yours to do.
type callItem struct {
	Thread   int64               `json:"thread"`
	URL      string              `json:"url"`
	Priority string              `json:"priority,omitempty"`
	Place    string              `json:"place"`
	Title    string              `json:"title"`
	Words    string              `json:"words,omitempty"`
	Options  []callChoice        `json:"options"`
	WontFix  string              `json:"wont_fix_reply_starts,omitempty"`
	Details  *fixwork.CallDetail `json:"details,omitempty"`
	Item     bool                `json:"item,omitempty"`
}

// callChoice is an option of a call: its label on the card and the reply it
// posts.
type callChoice struct {
	Label string `json:"label"`
	Reply string `json:"reply"`
}

// callThread is a call's thread on GitHub in threads.json: its comments,
// oldest first (More counts those GitHub did not list).
type callThread struct {
	Thread   int64         `json:"thread"`
	Path     string        `json:"path"`
	Line     int           `json:"line,omitempty"`
	Resolved bool          `json:"resolved"`
	Outdated bool          `json:"outdated"`
	Comments []callComment `json:"comments"`
	More     int           `json:"more,omitempty"`
}

// callComment is a comment of a call's thread.
type callComment struct {
	Author string    `json:"author"`
	At     time.Time `json:"at"`
	Body   string    `json:"body"`
	URL    string    `json:"url,omitempty"`
}

// writeCallFolder writes the call liaison's folder dir for PR number of
// repo, whose state in magnum's registry is st: calls.json (callCard's
// questions with the reply each option posts), report.md (the fixer's
// report, cut at callFileMax), threads.json (the calls' threads, read as
// the repository's watch's poll identity) and diff.patch (the PR's diff as
// gh reads it now, its head in calls.json). A file that cannot be read now
// is removed, never left from an earlier talk: the prompt says what a
// missing file means.
func (e *Engine) writeCallFolder(ctx context.Context, dir, repo string, number int, st PRState) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fixer := strings.TrimSuffix(filepath.Base(st.FixReport), ".md")
	doc := callsDoc{PR: repo + "#" + strconv.Itoa(number), URL: st.URL, Title: st.Title, Head: st.Head, Fixer: fixer}
	diff, diffHead := e.callDiff(ctx, repo, number)
	doc.DiffHead = diffHead
	if card := callCard(st, fixer); card != nil {
		for i, q := range card.Questions {
			item := callItem{Thread: q.Thread, URL: q.URL, Priority: st.Calls[i].Priority, Place: st.Calls[i].Place, Title: q.Text,
				Words: st.Calls[i].Words, WontFix: callWontLead, Details: st.Calls[i].Detail}
			if q.Item != "" { // yours to do: nothing to decide, no reply
				item.Item, item.WontFix = true, ""
			}
			for _, o := range q.Options {
				if !o.Own {
					item.Options = append(item.Options, callChoice{Label: o.Label, Reply: cmp.Or(strings.TrimSpace(o.Send), o.Label)})
				}
			}
			doc.Calls = append(doc.Calls, item)
		}
	}
	if err := writeCallJSON(filepath.Join(dir, callCallsFile), doc); err != nil {
		return err
	}
	var report []byte
	if strings.HasSuffix(st.FixReport, ".md") {
		report = readBounded(st.FixReport)
	}
	if err := writeOrRemove(filepath.Join(dir, callReportFile), report); err != nil {
		return err
	}
	var threads []byte
	if ts, ok := e.callThreads(ctx, repo, number, st.Calls); ok {
		b, err := json.MarshalIndent(ts, "", "  ")
		if err != nil {
			return err
		}
		b = append(b, '\n')
		threads = b
	}
	if err := writeOrRemove(filepath.Join(dir, callThreadsFile), threads); err != nil {
		return err
	}
	return writeOrRemove(filepath.Join(dir, callDiffFile), diff)
}

// writeCallJSON writes v to path as indented JSON.
func writeCallJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, append(b, '\n'), 0o600)
}

// writeOrRemove writes b to path, or removes path when b is nil.
func writeOrRemove(path string, b []byte) error {
	if b == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return fsx.WriteFileAtomic(path, b, 0o600)
}

// readBounded reads path, cut at callFileMax with a line saying so; nil
// when it cannot be read.
func readBounded(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, callFileMax+1))
	if err != nil {
		return nil
	}
	return cutAt(b)
}

// cutAt cuts b at callFileMax, with a line that says so.
func cutAt(b []byte) []byte {
	if len(b) <= callFileMax {
		return b
	}
	return append(b[:callFileMax:callFileMax], "\n[cut here: the rest is past the folder's bound]\n"...)
}

// callThreads reads the threads of calls of PR number of repo on GitHub,
// as the repository's watch's poll identity (Deps.Threads), within the fix
// lane's read bound; ok false when no reader is there or the read fails.
// Each body goes through execx.Redact.
func (e *Engine) callThreads(ctx context.Context, repo string, number int, calls []FixerCall) ([]callThread, bool) {
	watch := e.cfg.WatchFor(repo)
	if e.d.Threads == nil || watch == nil {
		return nil, false
	}
	id := cmp.Or(watch.PollIdentity, watch.Identity)
	rd, ok := e.d.Threads.Reader(id)
	if !ok {
		return nil, false
	}
	rctx, cancel := context.WithTimeout(github.WithOp(ctx, opFixThreads), e.fixReadFor())
	defer cancel()
	owner, name, _ := strings.Cut(repo, "/")
	all, _, err := rd.AllReviewThreads(rctx, owner, name, number)
	if err != nil {
		e.log.Info("a call liaison's folder: the PR's threads are not read", "pr", repo+"#"+strconv.Itoa(number), "err", err)
		return nil, false
	}
	var out []callThread
	for _, c := range calls {
		for _, t := range all {
			if len(t.Comments) == 0 || t.Comments[0].ID != c.Thread {
				continue
			}
			ct := callThread{Thread: c.Thread, Path: t.Path, Line: t.Line, Resolved: t.Resolved, Outdated: t.Outdated,
				More: max(t.CommentCount-len(t.Comments), 0)}
			for _, cm := range t.Comments {
				ct.Comments = append(ct.Comments, callComment{Author: cmp.Or(cm.AuthorLogin, "ghost"), At: cm.CreatedAt,
					Body: execx.Redact(cm.Body), URL: cm.URL})
			}
			out = append(out, ct)
			break
		}
	}
	return out, true
}

// callDiff is PR number of repo's diff as gh reads it now (prDiffer), cut
// at callFileMax, and the head it is at (GitHub.ViewPR, read before it);
// nil and "" when either read fails.
func (e *Engine) callDiff(ctx context.Context, repo string, number int) ([]byte, string) {
	pd, ok := e.d.GitHub.(prDiffer)
	if e.d.GitHub == nil || !ok {
		return nil, ""
	}
	view, err := e.d.GitHub.ViewPR(ctx, repo, number)
	if err != nil {
		e.log.Info("a call liaison's folder: the PR is not read", "pr", repo+"#"+strconv.Itoa(number), "err", err)
		return nil, ""
	}
	diff, err := pd.PRDiff(ctx, repo, number)
	if err != nil {
		e.log.Info("a call liaison's folder: the PR's diff is not read", "pr", repo+"#"+strconv.Itoa(number), "err", err)
		return nil, ""
	}
	return cutAt([]byte(diff)), view.HeadSHA
}

// parkCalls parks the call liaisons that may park (Runtime.ParkCalls), at
// most once each callParkEvery: those whose PR's calls wait on nobody now
// (callsWait, read from magnum's registry: a read that fails parks none of
// them for that), and those idle for their role's timeout.
func (e *Engine) parkCalls(ctx context.Context) {
	ct, ok := e.d.Runtime.(callTalker)
	if e.d.Runtime == nil || !ok {
		return
	}
	now := e.now()
	if !e.callsParked.IsZero() && now.Sub(e.callsParked) < callParkEvery {
		return
	}
	e.callsParked = now
	lives, err := ct.LiveCalls(ctx)
	if err != nil {
		e.log.Warn("the live call liaisons cannot be read; none parks in this pass", "err", err)
		return
	}
	if len(lives) == 0 {
		return
	}
	var states map[PRRef]PRState
	if e.d.Magnum != nil {
		refs := make([]PRRef, 0, len(lives))
		for _, c := range lives {
			refs = append(refs, PRRef{Repo: c.Repo, Number: c.Number})
		}
		if states, err = e.d.Magnum.PRStates(ctx, refs); err != nil {
			e.log.Warn("magnum's registry cannot be read: no call liaison parks for its PR in this pass", "err", err)
			states = nil
		}
	}
	owed := func(c runtime.LiveCall) bool {
		st, ok := states[PRRef{Repo: c.Repo, Number: c.Number}]
		if !ok {
			return false
		}
		_, waits := callsWait(st)
		return !waits
	}
	for _, c := range ct.ParkCalls(ctx, owed) {
		e.log.Info("parked a PR's call liaison", "pr", c.Key())
	}
}
