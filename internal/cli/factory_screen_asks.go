package cli

// The daemons' requests the factory screen draws on its rows
// (tui.FactoryRow.Asks), read once a frame, query only, from magnum's
// registry and the factory's: every pending request and the newest
// recentAsks by id of each (RecentRequests), matched to the rows by what
// they name. Magnum's by the payload's PR (its repo and number, or a ref
// resolved against daemon.default_repo), the factory's fix kinds by their
// PRRef, its task kinds by their task. A request answered askShownFor ago
// or more is no ask, and neither is a plan's dry run that a later request
// of its kind on its PR followed (its y, or another plan). The pending
// requests of both daemons, the screen's own focus reports and previews
// left out, are the chips' "N queued at the daemons". So a screen opened
// after a restart shows what the daemons hold, which its own marks lost.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/tui"
)

const (
	// recentAsks is how many of each daemon's newest requests a frame reads
	// beside every pending one.
	recentAsks = 200
	// askShownFor is how long an answered request stays on its row: as long
	// as a mark the screen's own action leaves (tui's rowNoteFor).
	askShownFor = 10 * time.Minute
	// askWordsMax bounds the daemon's words an ask carries.
	askWordsMax = 300
)

// The results the CLI fails a request with itself when no daemon answered
// its wake-up (reqClient.send for magnum's, sendFactory for the factory's):
// nothing ran it, and no daemon refused it.
const (
	withdrawnWords        = "no daemon answered, so nothing runs it"
	factoryWithdrawnWords = factory.WithdrawnResult
)

// rowAsk is a request of a row as daemonAsks reads it: the ask, the PR it
// names ("owner/name#n" in lower case; "" for a task's) or its task, and
// group, what a later request of its PR follows a plan within (its kind,
// with magnum's fix mode).
type rowAsk struct {
	tui.FactoryAsk
	pr    string
	task  int64
	group string
}

// daemonAsks gives d's rows the requests the daemons hold of them
// (FactoryRow.Asks, newest first) and counts the pending ones (d.Queued),
// from st (magnum's registry) and reg (the factory's), either nil when it
// is not there; a read that fails gives that daemon's none.
func (s *factoryScreenSource) daemonAsks(ctx context.Context, st *store.Store, reg *registry.Registry, d *tui.FactoryData) {
	var asks []rowAsk
	if st != nil {
		if qs, err := st.RecentRequests(ctx, recentAsks); err == nil {
			for _, q := range qs {
				if q.State == store.RequestPending {
					d.Queued++
				}
				if a, ok := magnumAsk(q, defaultRepo(s.c.Config)); ok {
					asks = append(asks, a)
				}
			}
		}
	}
	if reg != nil {
		if qs, err := reg.RecentRequests(ctx, recentAsks, factory.ReqFocus, factory.ReqPreview); err == nil {
			for _, q := range qs {
				if q.State == registry.RequestPending {
					d.Queued++
				}
				if a, ok := factoryAsk(q); ok {
					asks = append(asks, a)
				}
			}
		}
	}
	now := s.now()
	var shown []rowAsk
	for _, a := range asks {
		if a.shownAt(now) && !a.followedIn(asks) {
			shown = append(shown, a)
		}
	}
	slices.SortFunc(shown, func(a, b rowAsk) int { return cmp.Or(b.At.Compare(a.At), cmp.Compare(b.ID, a.ID)) })
	for i, r := range d.Rows {
		var of []tui.FactoryAsk
		for _, a := range shown {
			if a.of(r) {
				of = append(of, a.FactoryAsk)
			}
		}
		d.Rows[i].Asks = of
	}
}

// shownAt reports whether a is drawn at now: pending, or answered less
// than askShownFor before.
func (a rowAsk) shownAt(now time.Time) bool {
	return a.State == tui.RequestPending || !a.Ended.IsZero() && now.Sub(a.Ended) < askShownFor
}

// followedIn reports whether a is a plan's dry run that a later request of
// all at its daemon, of its PR and its group, followed: its y, or a newer
// plan, which speaks for it.
func (a rowAsk) followedIn(all []rowAsk) bool {
	return a.Plan != "" && slices.ContainsFunc(all, func(b rowAsk) bool {
		return b.Daemon == a.Daemon && b.ID > a.ID && b.pr == a.pr && b.group == a.group
	})
}

// of reports whether a is row r's: of its PR, or of its task (a task's row
// has the task's id, your PR's row a negative one).
func (a rowAsk) of(r tui.FactoryRow) bool {
	if a.pr != "" {
		return r.PR != nil && strings.EqualFold(r.PR.Ref, a.pr)
	}
	return a.task > 0 && r.ID == a.task
}

// askWords are a daemon's answer as an ask carries it, in words, bounded:
// its first line, or, for an answer whose first line is JSON (a staging
// deploy's, a plan's: the answer as JSON, then its words), the first line
// of words after it, never the JSON.
func askWords(result string) string {
	first, rest, _ := strings.Cut(strings.TrimSpace(result), "\n")
	if strings.HasPrefix(strings.TrimSpace(first), "{") && json.Valid([]byte(first)) {
		first = textx.FirstLine(strings.TrimSpace(rest))
	}
	return textx.Clip(strings.TrimSpace(first), askWordsMax)
}

// magnumAskPayload is what an ask reads of a request of magnum's: the PR it
// names and what tells its noun (engine's payloads share these names).
type magnumAskPayload struct {
	engine.PRTarget
	DryRun   bool            `json:"dry_run"`
	Off      bool            `json:"off"`
	On       bool            `json:"on"`
	Done     bool            `json:"done"`
	Fresh    bool            `json:"fresh"`
	Drop     bool            `json:"drop"`
	DropPush bool            `json:"drop_push"`
	Mode     string          `json:"mode"`
	Decide   json.RawMessage `json:"decide"`
	FixRef   json.RawMessage `json:"fix_ref"`
}

// magnumAsk is q, a request of magnum's, as an ask of the PR it names
// (refs resolved against defRepo); false for a request that names none.
func magnumAsk(q store.Request, defRepo string) (rowAsk, bool) {
	var p magnumAskPayload
	if json.Unmarshal(q.Payload, &p) != nil {
		return rowAsk{}, false
	}
	full, n := p.Repo, p.Number
	if full == "" || n <= 0 {
		if strings.TrimSpace(p.Ref) == "" {
			return rowAsk{}, false
		}
		owner, name, num, err := github.ParseRef(p.Ref, defRepo)
		if err != nil {
			return rowAsk{}, false
		}
		full, n = owner+"/"+name, num
	}
	noun, plan, group := magnumNoun(q.Kind, p)
	a := rowAsk{FactoryAsk: tui.FactoryAsk{Daemon: tui.AskMagnum, ID: q.ID, Noun: noun, State: q.State, At: q.CreatedAt,
		Words: askWords(store.Deref(q.Result))}, pr: strings.ToLower(fmt.Sprintf("%s#%d", full, n)), group: group}
	if q.HandledAt != nil {
		a.Ended = *q.HandledAt
	}
	switch {
	case p.DryRun && plan != "":
		a.Plan = plan
	case p.DryRun:
		a.Noun += " dry run"
	}
	result := strings.TrimSpace(store.Deref(q.Result))
	a.Withdrawn = q.State == store.RequestFailed && result == withdrawnWords
	a.Expired = q.State == store.RequestFailed && result == engine.ExpireMessage
	a.Quiet = !magnumKeyed(q.Kind, p)
	return a, true
}

// magnumKeyed reports whether a request of magnum's of kind with payload p
// is one a key of the screens sends (E's deploy, f, F, d, P, c and a call
// card's replies, r and R, K, z, M, U, o's restore): a request no key sends
// (one the factory sends magnum, fix_attention, codex-flag, a review or an
// abort of its fix, fix_handover; one a command sends) is quiet: ! lists
// it, and it takes no row mark.
func magnumKeyed(kind string, p magnumAskPayload) bool {
	refed := len(p.FixRef) > 0 && string(p.FixRef) != "null"
	switch kind {
	case engine.ReqStagingDeploy, engine.ReqFix, engine.ReqSnooze, engine.ReqMute, engine.ReqUnmute, engine.ReqOpen:
		return true
	case engine.ReqReview, engine.ReqAbort:
		return !refed
	}
	return false
}

// magnumNoun is what a request of magnum's of kind with payload p asks, in
// the screen's words, the key that plans it (for its dry run) and the group
// a later request follows its plan within.
func magnumNoun(kind string, p magnumAskPayload) (noun, plan, group string) {
	group = kind
	refed := len(p.FixRef) > 0 && string(p.FixRef) != "null"
	switch kind {
	case engine.ReqStagingDeploy:
		return "deploy", "E", group
	case engine.ReqFix:
		group = kind + ":" + p.Mode
		switch {
		case p.Mode == engine.FixModeMerge && p.Drop:
			return "merge drop", "", group
		case p.Mode == engine.FixModeMerge:
			return "parent merge", "P", group
		case p.Mode == engine.FixModeCI:
			return "CI fix", "c", group
		case len(p.Decide) > 0 && string(p.Decide) != "null":
			return "replies", "enter", kind + ":decide"
		case p.Off:
			return "fix off", "", group
		case p.On:
			return "fix on", "", group
		case p.Done:
			return "done mark", "", group
		case p.DropPush:
			return "push drop", "", group
		}
		return "fix", "", group
	case engine.ReqReview:
		switch {
		case refed:
			return "re-review", "", group
		case p.Fresh:
			return "fresh review", "", group
		}
		return "review", "", group
	case engine.ReqAbort:
		if refed {
			return "re-review stop", "", group
		}
		return "stop", "", group
	case engine.ReqSnooze:
		if p.Off {
			return "unsnooze", "", group
		}
		return "snooze", "", group
	case engine.ReqOpen:
		return "restore", "", group
	}
	return strings.ReplaceAll(kind, "_", " "), "", group
}

// factoryAskPayload is what an ask reads of a request of the factory's:
// the PR of a fix kind (PRRef's fields), the task of a task kind, and what
// tells its noun.
type factoryAskPayload struct {
	TaskID         int64
	Repo           string
	Number         int
	DryRun         bool
	Drop           bool
	AcceptQA       bool
	AcceptDeclined bool
	Choice         string
}

// factoryAsk is q, a request of the factory's, as an ask of the PR a fix
// kind names or of the task a task kind names; false for one that names
// neither (a start, or a payload emptied once answered: the words kinds').
func factoryAsk(q registry.Request) (rowAsk, bool) {
	var p factoryAskPayload
	if json.Unmarshal(q.Payload, &p) != nil {
		return rowAsk{}, false
	}
	a := rowAsk{FactoryAsk: tui.FactoryAsk{Daemon: tui.AskFactory, ID: q.ID, State: q.State, At: q.Created, Ended: q.Handled,
		Words: askWords(q.Result)}, group: q.Kind}
	switch {
	case slices.Contains(factory.FixKinds, q.Kind):
		if p.Repo == "" || p.Number <= 0 {
			return rowAsk{}, false
		}
		a.pr = strings.ToLower(fmt.Sprintf("%s#%d", p.Repo, p.Number))
		var plan string
		a.Noun, plan = factoryFixNoun(q.Kind, p)
		switch {
		case p.DryRun && plan != "":
			a.Plan = plan
		case p.DryRun:
			a.Noun += " dry run"
		}
	case p.TaskID > 0:
		a.task, a.Noun = p.TaskID, factoryTaskNoun(q.Kind, p)
	default:
		return rowAsk{}, false
	}
	result := strings.TrimSpace(q.Result)
	a.Withdrawn = q.State == registry.RequestFailed && result == factoryWithdrawnWords
	a.Expired = q.State == registry.RequestFailed && factory.Expired(result)
	a.Quiet = !slices.Contains(factoryKeyed, q.Kind)
	return a, true
}

// factoryKeyed are the factory's request kinds a key of the screens sends:
// the fix kinds of f, F, d, P, c, K and a call card's replies, and the task
// kinds of r, x, A, S, + and -, the ready card, the questions, o's override
// and T. The others (handoff, fix_fault, let_go: a command's) are quiet:
// ! lists them, and they take no row mark.
var factoryKeyed = []string{factory.ReqFix, factory.ReqFixOff, factory.ReqFixOn, factory.ReqFixDone, factory.ReqFixDecide,
	factory.ReqFixCI, factory.ReqMergeParent, factory.ReqFixStop, factory.ReqRetry, factory.ReqStop, factory.ReqRate,
	factory.ReqFinishReview, factory.ReqAnswer, factory.ReqDecide, factory.ReqOverride, factory.ReqTalk}

// factoryFixNoun is what a fix kind of the factory's asks and the key that
// plans it (for its dry run).
func factoryFixNoun(kind string, p factoryAskPayload) (noun, plan string) {
	switch kind {
	case factory.ReqFix:
		return "fix", ""
	case factory.ReqFixOff:
		return "fix off", ""
	case factory.ReqFixOn:
		return "fix on", ""
	case factory.ReqFixDone:
		return "done mark", ""
	case factory.ReqFixDecide:
		return "replies", "enter"
	case factory.ReqFixCI:
		return "CI fix", "c"
	case factory.ReqMergeParent:
		if p.Drop {
			return "merge drop", ""
		}
		return "parent merge", "P"
	case factory.ReqFixStop:
		return "stop", ""
	case factory.ReqHandoff:
		return "hand-off", ""
	}
	return strings.ReplaceAll(kind, "_", " "), ""
}

// factoryTaskNoun is what a task kind of the factory's asks, as the
// screen's own marks name it.
func factoryTaskNoun(kind string, p factoryAskPayload) string {
	switch kind {
	case factory.ReqRetry:
		switch {
		case p.AcceptQA:
			return "QA accept"
		case p.AcceptDeclined:
			return "review accept"
		}
		return "retry"
	case factory.ReqStop:
		return "drop"
	case factory.ReqRate:
		return "rating"
	case factory.ReqFinishReview:
		return "review end"
	case factory.ReqAnswer:
		return "answers"
	case factory.ReqDecide:
		switch p.Choice {
		case tui.FactoryPush:
			return "push"
		case tui.FactorySendBack:
			return "send back"
		case tui.FactoryDrop:
			return "drop"
		}
		return "decision"
	case factory.ReqLetGo:
		return "let go"
	}
	return strings.ReplaceAll(kind, "_", " ")
}
