package engine

// A staging deploy's events in magnum's registry (staging's Deps.Event):
// each step's begin, ok and fail, delivered at least once from the
// effect's outbox (also after a restart, and for an effect that ended), is
// written once, keyed by (effect, Seq, step, phase), on the PR's subject,
// as kind staging.deploy. Each effect's record (KVStagingDeploy) keeps its
// event of the newest Seq, so a late repeat of an older write never turns
// it back: the board's card and `magnum staging` read the records, every
// one in a single read, without git. The tick drops an ended effect's
// record stagingDeployKeep after its last event.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/staging"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
	"github.com/zhuravel/magnum/internal/waits"
)

// KVStagingDeploys matches every staging deploy's record (KVStagingDeploy)
// in one KVValues read.
const KVStagingDeploys = "staging.deploy.*"

// KVStagingDeploy is effect id's record: StagingDeployRecord as JSON, its
// event of the newest Seq. The review daemon alone writes it.
func KVStagingDeploy(id string) string { return "staging.deploy." + id }

// stagingDeployKeep is how long an ended deploy's record stays after its
// last event, for the card to say how it ended.
const stagingDeployKeep = 24 * time.Hour

// stagingEventWait bounds one event's write: Event has no ctx (it is
// handed on after the effect's flocks are let go).
const stagingEventWait = 10 * time.Second

// StagingDeployRecord is a staging deploy's effect as its newest event left
// it: the PR (Repo, Number, Head), the env, who started it (staging's By:
// cli, liaison, factory or auto), the step and phase of that event, the effect's
// state and why, the event's words, the merge, ci.yml's run, the Seq of the
// journal write and when the event came.
//
// A stale resolution's cleanup (staging.KindCleanup, staging_cleanup.go)
// keeps a record of the same key and shape, Kind saying so: Number is the
// PR its resolved merge deployed (0 when not known), Merge its own commit,
// Cleans the merge it cleans, Paths the paths it changes, Await that it
// waits for the operator's word, CI how ci.yml ended on it.
type StagingDeployRecord struct {
	Effect string    `json:"effect"`
	Kind   string    `json:"kind,omitempty"`
	Repo   string    `json:"repo"`
	Number int       `json:"number"`
	Head   string    `json:"head"`
	Env    string    `json:"env"`
	By     string    `json:"by,omitempty"`
	Step   string    `json:"step"`
	Phase  string    `json:"phase"`
	State  string    `json:"state"`
	Why    string    `json:"why,omitempty"`
	Text   string    `json:"text,omitempty"`
	Merge  string    `json:"merge,omitempty"`
	RunURL string    `json:"run,omitempty"`
	Seq    int       `json:"seq"`
	At     time.Time `json:"at"`
	Cleans string    `json:"cleans,omitempty"`
	Paths  []string  `json:"paths,omitempty"`
	Await  bool      `json:"await,omitempty"`
	CI     string    `json:"ci,omitempty"`
}

// Live reports whether the effect still runs: queued or running.
func (r StagingDeployRecord) Live() bool {
	return r.State == staging.EffectQueued || r.State == staging.EffectRunning
}

// Unconfirmed reports whether the effect is done without a deployment
// that holds its merge: its Why starts with staging.NotConfirmed (the
// deployments not readable, or none after ci.yml passed), or it ended as a
// fail of its step after the push. Pushed, not live for sure.
func (r StagingDeployRecord) Unconfirmed() bool {
	return r.State == staging.EffectDone && (r.Phase == staging.PhaseFail || strings.HasPrefix(r.Why, staging.NotConfirmed))
}

// parseStagingDeployRecord reads a KVStagingDeploy value; false when it
// cannot be read or names no effect.
func parseStagingDeployRecord(v string) (StagingDeployRecord, bool) {
	var r StagingDeployRecord
	if json.Unmarshal([]byte(v), &r) != nil || r.Effect == "" {
		return StagingDeployRecord{}, false
	}
	return r, true
}

// StagingDeploysOf is the deploy records of repo#number among values (a
// KVValues read of KVStagingDeploys), the live ones first, each group the
// newest first; their words made safe for a terminal. A cleanup's record
// is none of them (StagingCleanupsOf).
func StagingDeploysOf(values map[string]string, repo string, number int) []StagingDeployRecord {
	var out []StagingDeployRecord
	for _, k := range slices.Sorted(maps.Keys(values)) {
		r, ok := parseStagingDeployRecord(values[k])
		if !ok || r.Kind != "" || r.Number != number || !strings.EqualFold(r.Repo, repo) || KVStagingDeploy(r.Effect) != k {
			continue
		}
		out = append(out, cleanStagingRecord(r))
	}
	sortStagingRecords(out)
	return out
}

// cleanStagingRecord is r with its words made safe for a terminal and its
// run only as an https page.
func cleanStagingRecord(r StagingDeployRecord) StagingDeployRecord {
	r.Env, r.Step, r.Phase, r.State, r.Why, r.Text, r.CI = stagingClean(r.Env), stagingClean(r.Step), stagingClean(r.Phase),
		stagingClean(r.State), stagingClean(r.Why), stagingClean(r.Text), stagingClean(r.CI)
	r.Paths = slices.Clone(r.Paths)
	for i, p := range r.Paths {
		r.Paths[i] = stagingClean(p)
	}
	if !strings.HasPrefix(r.RunURL, "https://") || stagingClean(r.RunURL) != r.RunURL || strings.Contains(r.RunURL, " ") {
		r.RunURL = ""
	}
	return r
}

// sortStagingRecords puts the live records first, each group the newest
// first.
func sortStagingRecords(out []StagingDeployRecord) {
	slices.SortStableFunc(out, func(a, b StagingDeployRecord) int {
		if a.Live() != b.Live() {
			if a.Live() {
				return -1
			}
			return 1
		}
		return b.At.Compare(a.At)
	})
}

// event is Deps.Event: the engine's stagingEvent once bound (dropped
// before: no effect steps before the daemon runs).
func (b *stagingBound) event(eff staging.Effect, step, phase, text string) {
	if e := b.e.Load(); e != nil {
		e.stagingEvent(eff, step, phase, text)
	}
}

// stagingEvent writes one event of a deploy's effect into the registry,
// once per (effect, Seq, step, phase), and makes it the effect's record
// when its Seq is the newest the record has seen. A repeat writes no event
// but rewrites a record missing or behind its Seq: the write after the
// event's may have failed. An event the registry refused is not delivered
// again; the tick mends its record from the journal
// (tendStagingDeploys). A cleanup's event is stagingCleanupEvent's. The
// events of a deploy the daemon started by itself (staging.ByAuto) say
// "magnum's own staging deploy".
func (e *Engine) stagingEvent(eff staging.Effect, step, phase, text string) {
	if eff.Kind == staging.KindCleanup {
		e.stagingCleanupEvent(eff, step, phase, text)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), stagingEventWait)
	defer cancel()
	subject := "pr:" + eff.Repo + "#" + strconv.Itoa(eff.PR.Number)
	text = stagingClean(text)
	level := "info"
	if phase == staging.PhaseFail {
		level = "warn"
	}
	who := ""
	if eff.By == staging.ByAuto { // the review daemon's own decision (staging_auto.go)
		who = "magnum's own "
	}
	msg := execx.Redact(fmt.Sprintf("%sstaging deploy %s of %s#%d at %s to %s: %s %s", who, eff.ID, eff.Repo, eff.PR.Number,
		textx.ShortSHA(eff.PR.Head), eff.Env.Name, step, phase))
	if text != "" {
		msg += ": " + execx.Redact(text)
	}
	e.stagingEventMu.Lock()
	defer e.stagingEventMu.Unlock()
	added, err := e.appendStagingEvent(ctx, eff, subject, "staging.deploy", level, step, phase, msg)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "staging: a deploy's event not recorded", "effect", eff.ID)
		return
	}
	if added {
		e.log.Log(ctx, execx.EventLevel(level), msg, "subject", subject, "kind", "staging.deploy")
	}
	e.keepStagingRecord(ctx, eff, step, phase, text, added)
}

// appendStagingEvent appends eff's event of kind, once per (effect, Seq),
// and reports whether it was new. The caller holds stagingEventMu.
func (e *Engine) appendStagingEvent(ctx context.Context, eff staging.Effect, subject, kind, level, step, phase, msg string) (bool, error) {
	fields := map[string]any{"effect": eff.ID, "seq": eff.Seq, "env": eff.Env.Name, "state": eff.State,
		"why": stagingClean(eff.Why), "merge": eff.Merge, "run": eff.RunURL, "head": eff.PR.Head, "by": eff.By, "try": eff.Try}
	if eff.Kind != "" {
		fields["kind"], fields["number"], fields["cleans"], fields["paths"], fields["prs"], fields["ci"] = eff.Kind, eff.PR.Number,
			eff.Cleans, eff.Paths, eff.PRs, eff.CI
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	return e.st.AppendEventOnce(ctx, store.Event{Level: level, Subject: &subject, Kind: kind, Step: &step, Phase: &phase,
		Message: msg, Data: json.RawMessage(execx.Redact(string(data)))}, fmt.Sprintf("%s/%d", eff.ID, eff.Seq))
}

// keepStagingRecord makes eff's event (step, phase, text: its words made
// safe already) its effect's record, unless the record holds a newer one.
// The caller holds stagingEventMu.
func (e *Engine) keepStagingRecord(ctx context.Context, eff staging.Effect, step, phase, text string, added bool) {
	k := KVStagingDeploy(string(eff.ID))
	if v, ok := e.getKV(ctx, k); ok {
		// An older write's event leaves the newer record; a repeat also
		// leaves one of its own Seq, which may hold a later event of it.
		if prev, ok := parseStagingDeployRecord(v); ok && (prev.Seq > eff.Seq || (!added && prev.Seq == eff.Seq)) {
			return
		}
	}
	e.putStagingDeploy(ctx, k, stagingDeployRecordOf(eff, step, phase, text, e.now()))
}

// stagingDeployRecordOf is eff's record at the event step, phase and text
// (its words made safe already), which came at now when eff says not when.
func stagingDeployRecordOf(eff staging.Effect, step, phase, text string, now time.Time) StagingDeployRecord {
	return StagingDeployRecord{Effect: string(eff.ID), Kind: eff.Kind, Repo: eff.Repo, Number: eff.PR.Number, Head: eff.PR.Head, Env: eff.Env.Name,
		By: eff.By, Step: step, Phase: phase, State: eff.State, Why: stagingClean(eff.Why), Text: text, Merge: eff.Merge, RunURL: eff.RunURL,
		Seq: eff.Seq, At: cmp.Or(eff.Updated, now), Cleans: eff.Cleans, Paths: slices.Clone(eff.Paths), Await: eff.Await, CI: eff.CI}
}

// putStagingDeploy writes rec as the record k, redacted, and, for a deploy
// that ended, the PR's last deploy to its env (keepStagingLast).
func (e *Engine) putStagingDeploy(ctx context.Context, k string, rec StagingDeployRecord) {
	if b, err := json.Marshal(rec); err == nil {
		e.setKV(ctx, k, execx.Redact(string(b)))
	}
	if rec.Kind == "" && !rec.Live() {
		e.keepStagingLast(ctx, rec)
	}
}

// KVStagingLasts matches every KVStagingLast in one KVValues read.
const KVStagingLasts = "staging.last.*"

// KVStagingLast holds how PR number of repo's last deploy to env ended
// (StagingLast as JSON), past the day a deploy's record stays: who pushed
// the commit an env holds, and how a deploy of the head ended there. The
// review daemon alone writes it, and drops it once the PR is no longer
// open. One per PR and env, so another PR's deploy to the env keeps it.
func KVStagingLast(repo string, number int, env string) string {
	return fmt.Sprintf("staging.last.%s#%d.%s", strings.ToLower(repo), number, env)
}

// The classes of a deploy's end (StagingLast.Class).
const (
	// StagingLastDone: pushed, CI passed, and a deployment holds the merge.
	StagingLastDone = waits.LastDone
	// StagingLastUnconfirmed: done, but no deployment confirms the merge
	// (staging.NotConfirmed), or a fail of its step after the push.
	StagingLastUnconfirmed = waits.LastUnconfirmed
	// StagingLastFailed: it failed for another reason (Why says which):
	// CI red on the merge, a refused push, a plan or a merge that failed.
	StagingLastFailed = waits.LastFailed
	// StagingLastCancelled: someone cancelled it.
	StagingLastCancelled = waits.LastCancelled
	// StagingLastRunnerLost: ci.yml failed on the merge on lost runners
	// alone (staging.RunnerLost): a spot interruption, nobody's code.
	StagingLastRunnerLost = waits.LastRunnerLost
	// StagingLastResolverGaveUp: its merge conflicted and the resolver did
	// not merge it (staging.ResolverGaveUp: its tries, its time, its
	// failure).
	StagingLastResolverGaveUp = waits.LastResolverGaveUp
	// StagingLastNeedsYou: it stopped before its push for the operator
	// (staging.EffectNeedsYou).
	StagingLastNeedsYou = waits.LastNeedsYou
)

// StagingLast is a PR's last deploy to an env that ended: its effect, the
// head it deployed, who asked (StagingByWords), when it ended, its class
// and words, and whether it pushed its merge (Pushed: past its push step,
// or done).
type StagingLast struct {
	Repo   string    `json:"repo"`
	PR     int       `json:"pr"`
	Env    string    `json:"env"`
	Effect string    `json:"effect"`
	Head   string    `json:"head"`
	By     string    `json:"by,omitempty"`
	At     time.Time `json:"at"`
	Class  string    `json:"class"`
	Why    string    `json:"why,omitempty"`
	Pushed bool      `json:"pushed,omitempty"`
}

// parseStagingLast reads a KVStagingLast value; false when it cannot be
// read or names no head.
func parseStagingLast(v string) (StagingLast, bool) {
	var l StagingLast
	if json.Unmarshal([]byte(v), &l) != nil || l.Head == "" {
		return StagingLast{}, false
	}
	return l, true
}

// StagingByWords is who asked for a deploy as the screens say it: "you"
// for staging.ByCLI (E, `magnum staging deploy`), "magnum" for
// staging.ByAuto, staging's own word otherwise (liaison, factory).
func StagingByWords(by string) string {
	switch by {
	case staging.ByCLI:
		return "you"
	case staging.ByAuto:
		return "magnum"
	}
	return by
}

// stagingLastClass is the class of r, a deploy's record that ended; ""
// for one that runs.
func stagingLastClass(r StagingDeployRecord) string {
	switch r.State {
	case staging.EffectDone:
		if r.Unconfirmed() {
			return StagingLastUnconfirmed
		}
		return StagingLastDone
	case staging.EffectCancelled:
		return StagingLastCancelled
	case staging.EffectNeedsYou:
		return StagingLastNeedsYou
	case staging.EffectFailed:
		switch {
		case strings.Contains(r.Why, staging.RunnerLost):
			return StagingLastRunnerLost
		case strings.HasPrefix(r.Why, staging.ResolverGaveUp):
			return StagingLastResolverGaveUp
		}
		return StagingLastFailed
	}
	return ""
}

// keepStagingLast writes ended deploy rec as its PR's last deploy to its
// env, unless the record holds a deploy that ended later (a late event of
// an older effect leaves it). The caller holds stagingEventMu, or writes
// from the tick (mendStagingDeploy holds it too).
func (e *Engine) keepStagingLast(ctx context.Context, rec StagingDeployRecord) {
	class := stagingLastClass(rec)
	if class == "" || rec.Number <= 0 || rec.Head == "" {
		return
	}
	k := KVStagingLast(rec.Repo, rec.Number, rec.Env)
	if v, ok := e.getKV(ctx, k); ok {
		if prev, ok := parseStagingLast(v); ok && prev.At.After(rec.At) {
			return
		}
	}
	pushed := rec.State == staging.EffectDone || rec.Step == staging.StepWatch || rec.Step == staging.StepConfirm
	l := StagingLast{Repo: rec.Repo, PR: rec.Number, Env: rec.Env, Effect: rec.Effect, Head: rec.Head, By: StagingByWords(rec.By), At: rec.At,
		Class: class, Why: stagingClean(rec.Why), Pushed: pushed}
	if b, err := json.Marshal(l); err == nil {
		e.setKV(ctx, k, execx.Redact(string(b)))
	}
}

// stagingLastsOf are PR number of repo's last deploys among values (a
// KVValues read of KVStagingLasts), by env of envs.
func stagingLastsOf(values map[string]string, repo string, number int, envs []staging.Env) map[string]StagingLast {
	var out map[string]StagingLast
	for _, env := range envs {
		l, ok := parseStagingLast(values[KVStagingLast(repo, number, env.Name)])
		if !ok || l.PR != number || l.Env != env.Name || !strings.EqualFold(l.Repo, repo) {
			continue
		}
		if out == nil {
			out = map[string]StagingLast{}
		}
		out[env.Name] = l
	}
	return out
}

// tendStagingDeploys keeps the deploys' records true to their journals
// (the tick's): Deps.Event cannot fail, so an event the registry refused
// (busy past stagingEventWait) is never delivered again, and its record
// stays behind its effect, a lost end reading live for ever. Each live
// record whose effect's journal (s.Effects, read once per repository: files
// under mirror_dir, no git) has a newer Seq takes the journal's state; a
// live one no journal holds, and an ended one, is dropped stagingDeployKeep
// after its last event.
func (e *Engine) tendStagingDeploys(ctx context.Context, s Staging) {
	values, err := e.st.KVValues(ctx, KVStagingDeploys)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "staging: read the deploys' records")
		return
	}
	now := e.now()
	journals := map[string][]staging.Effect{} // by lower-case repository
	for _, k := range slices.Sorted(maps.Keys(values)) {
		r, ok := parseStagingDeployRecord(values[k])
		if !ok {
			continue
		}
		old := now.Sub(r.At) > stagingDeployKeep
		if !r.Live() || KVStagingDeploy(r.Effect) != k {
			if old {
				e.delKV(ctx, k)
			}
			continue
		}
		repo := strings.ToLower(r.Repo)
		effs, read := journals[repo]
		if !read {
			effs, _ = s.Effects(r.Repo) // a read that fails lists none
			journals[repo] = effs
		}
		switch i := slices.IndexFunc(effs, func(f staging.Effect) bool { return string(f.ID) == r.Effect }); {
		case i >= 0 && effs[i].Seq > r.Seq:
			e.mendStagingDeploy(ctx, k, effs[i], now)
		case i < 0 && old:
			e.delKV(ctx, k)
		}
	}
	e.recordUnseenDeploys(ctx, s, values, journals, now)
}

// recordUnseenDeploys writes the record of each live deploy of the
// staging repositories that has none (values are the records), from its
// journal (journals: those tendStagingDeploys read, by lower-case
// repository; the others read here): a queued deploy announces itself in
// an event when Deploy writes it, but an event the registry refused, or a
// deploy queued by a client older than that event, left none, so no view
// would show it until its claim.
func (e *Engine) recordUnseenDeploys(ctx context.Context, s Staging, values map[string]string, journals map[string][]staging.Effect, now time.Time) {
	for _, repo := range StagingRepos(e.cfg) {
		effs, read := journals[strings.ToLower(repo)]
		if !read {
			effs, _ = s.Effects(repo) // a read that fails lists none
		}
		for _, f := range effs {
			k := KVStagingDeploy(string(f.ID))
			if f.Kind != "" || !stagingLive(f.State) || values[k] != "" {
				continue
			}
			e.recordUnseenDeploy(ctx, k, f, now)
		}
	}
}

// recordUnseenDeploy writes record k of live effect eff from its journal,
// unless an event wrote it meanwhile.
func (e *Engine) recordUnseenDeploy(ctx context.Context, k string, eff staging.Effect, now time.Time) {
	e.stagingEventMu.Lock()
	defer e.stagingEventMu.Unlock()
	if _, ok := e.getKV(ctx, k); ok {
		return
	}
	e.log.Info("staging: a live deploy had no record: written from its journal", "effect", eff.ID, "seq", eff.Seq, "state", eff.State)
	e.putStagingDeploy(ctx, k, stagingDeployRecordOf(eff, stagingClean(eff.Step), "", "", now))
}

// mendStagingDeploy rewrites the record k from its effect's journal (eff),
// unless an event made it as new meanwhile: its state, step and why, no
// event's words (the journal keeps none) nor phase.
func (e *Engine) mendStagingDeploy(ctx context.Context, k string, eff staging.Effect, now time.Time) {
	e.stagingEventMu.Lock()
	defer e.stagingEventMu.Unlock()
	v, ok := e.getKV(ctx, k)
	if !ok {
		return
	}
	if prev, ok := parseStagingDeployRecord(v); !ok || prev.Seq >= eff.Seq {
		return
	}
	e.log.Info("staging: a deploy's record caught up with its journal: an event of it was not recorded",
		"effect", eff.ID, "seq", eff.Seq, "state", eff.State)
	e.putStagingDeploy(ctx, k, stagingDeployRecordOf(eff, stagingClean(eff.Step), "", "", now))
}
