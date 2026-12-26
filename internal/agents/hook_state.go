package agents

// The agents' own hooks give each session a state of their own, in shadow
// beside herdr's status (spec 09, the first step of a pane backend beside
// herdr): ready at a SessionStart, working at a UserPromptSubmit, blocked
// at a PermissionRequest, idle at a Stop, a StopFailure or a Codex
// Interrupt, or when the session's own transcript (Claude) or rollout
// (Codex) shows its turn ended after the hooks said working. Each observe
// pass compares it with herdr's status, which stays the truth: no
// decision, wait or retry reads the hooks' state. A disagreement that
// outlasts the observe interval writes one agent.hook_state_differs event
// per session and pair of states, and every reading of a pass counts, per
// agent kind and hour, as agreed or not (store.KVHookAgreement), which
// `magnum status` sums over the last 24 hours (ReadHookAgreement): the
// measure that decides whether the hooks can stand in for herdr's status.
//
// On a backend whose agents report their own status through the pane (a
// hint: herdrshim on Rex and herdr-core, HintBackend), the passes compare
// the hooks' state with that report instead (PairHooksPane), and each turn
// an observe pass or a hook's look ends counts the pane's status and the
// hooks' own state against the transcript or rollout (PairPaneTranscript,
// PairHooksTranscript): the three sources the bridge's agent truth weighs
// (ReadShadowAgreement). Those rows name the backend and the pair; herdr's
// name neither, as before. Nothing reads either tally to decide anything.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/zhuravel/magnum/internal/agenthooks"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// HookState is a session's state as its agent's own hooks tell it.
type HookState string

// The hooks' states ("" while the hooks said nothing, or after the
// session's SessionEnd).
const (
	HookReady   HookState = "ready"   // a SessionStart: the agent came up and waits
	HookWorking HookState = "working" // a UserPromptSubmit: a turn began
	HookBlocked HookState = "blocked" // a PermissionRequest: the agent waits on an approval
	HookIdle    HookState = "idle"    // the turn ended: a Stop, a StopFailure, an Interrupt, the transcript or the rollout
)

// EventHookStateDiffers is recorded (info, on the PR) once per session and
// pair of states, when herdr's status and the hooks' state agree again
// after they disagreed for longer than the observe interval
// (hookObserveEvery), or the pass can no longer compare them: data role,
// session, kind, hook, herdr, by (what last moved the hooks' state: an
// event's name, "transcript" or "rollout") and seconds, from the later of
// the two changes to the last pass that saw them differ. No PR text.
const EventHookStateDiffers = "agent.hook_state_differs"

// The tally's bounds: the passes' counts reach the registry at most once
// per hookTallyEvery, which keeps each hour's for hookTallyKeep.
const (
	hookTallyEvery = time.Minute
	hookTallyKeep  = 25 * time.Hour
)

// hookPair is a pair of states that disagree: the hooks' and herdr's.
type hookPair struct {
	hook  HookState
	herdr herdr.Status
}

// hookDiff is a disagreement the passes see: since the later of the two
// changes that made it, last seen by the pass at seen; by is what had moved
// the hooks' state to it (hookShadow.by).
type hookDiff struct {
	pair        hookPair
	since, seen time.Time
	by          string
}

// hookShadow is what the hooks said of one session (under mu): its kind,
// its state, when and by what the state was last moved, when they last
// said the agent took a prompt (workAt: a UserPromptSubmit of its own), the
// disagreement with herdr under way, and the pairs an event was written
// for.
type hookShadow struct {
	kind   string
	state  HookState
	at     time.Time
	by     string
	workAt time.Time
	diff   *hookDiff
	told   map[hookPair]bool
	ended  int // the pid of an agent its start ended, whose late hooks are dropped (dropHooksOf)
}

// The pairs of sources a hint backend's tally compares (HookAgreement.Pair;
// herdr's own compares the hooks with herdr's status and names none): at
// each observe pass the hooks' state with the pane's status, and at each
// turn end the hooks' own state and the pane's status with the transcript
// (Claude) or rollout (Codex).
const (
	PairHooksPane       = "hooks/pane"
	PairHooksTranscript = "hooks/transcript"
	PairPaneTranscript  = "pane/transcript"
)

// hookTallyKey is one kind's hour (its start, UTC) in the tally, of a pane
// backend's pair of sources ("" and "": herdr's tally).
type hookTallyKey struct {
	kind        string
	panes, pair string
	hour        time.Time
}

// HookAgreement is how often the hooks' state of a kind's sessions agreed
// with herdr's status at the observe passes (ReadHookAgreement), or, of a
// hint backend (Panes, its name), how often the two sources of Pair agreed
// (ReadShadowAgreement).
type HookAgreement struct {
	Kind     string `json:"kind"`
	Panes    string `json:"panes,omitempty"`
	Pair     string `json:"pair,omitempty"`
	Agreed   int    `json:"agreed"`
	Differed int    `json:"differed"`
}

// key is a's tally key in hour.
func (a HookAgreement) key(hour time.Time) hookTallyKey {
	return hookTallyKey{kind: a.Kind, panes: a.Panes, pair: a.Pair, hour: hour}
}

// add is a with c's counts added.
func (a HookAgreement) add(c HookAgreement) HookAgreement {
	a.Agreed, a.Differed = a.Agreed+c.Agreed, a.Differed+c.Differed
	return a
}

// hintHerdr is a Herdr whose agents' status is their own report through
// the pane (herdrshim.Shim on Rex and herdr-core: OSC 7501), a hint where
// herdr's is decided: HintBackend names the backend.
type hintHerdr interface {
	HintBackend() string
}

// hintBackend is the backend whose agents' status the Manager's Herdr
// reports from the pane, "" on herdr.
func (m *Manager) hintBackend() string {
	if h, ok := m.d.Herdr.(hintHerdr); ok {
		return h.HintBackend()
	}
	return ""
}

// count adds one reading of kind to the passes' tally (under mu): of
// herdr's, or of backend panes' pair.
func (m *Manager) count(kind, panes, pair string, at time.Time, agreed bool) {
	k := hookTallyKey{kind: kind, panes: panes, pair: pair, hour: at.UTC().Truncate(time.Hour)}
	c := m.hookTallies[k]
	c.Kind, c.Panes, c.Pair = kind, panes, pair
	if agreed {
		c.Agreed++
	} else {
		c.Differed++
	}
	m.hookTallies[k] = c
}

// hookTallyRow is one kind's hour in store.KVHookAgreement.
type hookTallyRow struct {
	Hour time.Time `json:"hour"`
	HookAgreement
}

// hookStateAfter is the state event ev moves a session's hooks' state cur
// to, false when it moves nothing: a SessionStart is ready (but a
// compaction's, which leaves a known state as it was), a UserPromptSubmit
// working, a PermissionRequest blocked (a subagent's too: the pane shows
// it), a Stop, StopFailure or Interrupt idle, and a SessionEnd no state.
// A subagent's (agent_id) or a Codex helper's (CODEX_THREAD_ID not its
// session's) prompt or turn end is not the session's and moves nothing.
func hookStateAfter(cur HookState, ev agenthooks.Event) (HookState, bool) {
	own := ev.AgentID == "" && (ev.CodexThread == "" || ev.CodexThread == ev.SessionID)
	switch ev.Name {
	case agenthooks.NameSessionStart:
		if ev.Source == "compact" && cur != "" {
			return cur, false
		}
		return HookReady, true
	case agenthooks.NameUserPromptSubmit:
		return HookWorking, own
	case agenthooks.NamePermissionRequest:
		return HookBlocked, true
	case agenthooks.NameStop, agenthooks.NameStopFailure, agenthooks.NameInterrupt:
		return HookIdle, own
	case agenthooks.NameSessionEnd:
		return "", true
	}
	return cur, false
}

// hooksOf is session id's hooks' state, made when it has none (under mu).
func (m *Manager) hooksOf(id int64) *hookShadow {
	h := m.hookStates[id]
	if h == nil {
		h = &hookShadow{told: map[hookPair]bool{}}
		m.hookStates[id] = h
	}
	return h
}

// dropHooksOf has the hook events that process pid sends for session id
// dropped from now on (0: none).
func (m *Manager) dropHooksOf(id int64, pid int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hooksOf(id).ended = pid
}

// noteHookEvent moves session s's hooks' state by its hook event ev (Wake);
// false for an event of a process whose hooks are dropped (dropHooksOf).
func (m *Manager) noteHookEvent(s store.Session, ev agenthooks.Event) bool {
	kind, at := m.sessionKind(s), m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.hooksOf(s.ID)
	if h.ended != 0 && slices.Contains(ev.Ancestors, h.ended) {
		return false
	}
	h.kind = kind
	if state, ok := hookStateAfter(h.state, ev); ok {
		h.state, h.at, h.by = state, at, ev.Name
		if state == HookWorking {
			h.workAt = at
		}
	}
	return true
}

// hooksWorkedSince reports whether session id's hooks say its agent works,
// or said it took a prompt at or after since (hookShadow.workAt).
func (m *Manager) hooksWorkedSince(id int64, since time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.hookStates[id]
	return h != nil && (h.state == HookWorking || !h.workAt.IsZero() && !h.workAt.Before(since))
}

// ownEnd says whether the hooks themselves said the session's turn ended:
// idle or ready by an event of theirs, never by the transcript or rollout
// (hookTurnEnded), which the turn-end tally compares them with.
func (h *hookShadow) ownEnd() bool {
	return h.state.agreesWith(HookIdle) && h.by != byTranscript && h.by != byRollout
}

// hookStateOf is session id's hooks' state ("" when they said nothing).
func (m *Manager) hookStateOf(id int64) HookState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h := m.hookStates[id]; h != nil {
		return h.state
	}
	return ""
}

// herdrHookState is herdr's status as the hooks' states compare with it:
// idle and done are idle, unknown and none are nothing to compare.
func herdrHookState(st herdr.Status) HookState {
	switch st {
	case herdr.StatusIdle, herdr.StatusDone:
		return HookIdle
	case herdr.StatusWorking:
		return HookWorking
	case herdr.StatusBlocked:
		return HookBlocked
	}
	return ""
}

// agreesWith reports whether the hooks' state s says what herdr's state
// (herdrHookState) does: ready is idle.
func (s HookState) agreesWith(h HookState) bool {
	if s == HookReady {
		s = HookIdle
	}
	return s == h
}

// shadowHookState compares, for a pass's observation o read from a
// snapshot captured at at, the hooks' state of o's session with herdr's
// status (o.Status; on a hint backend the pane's), under the observe lock.
// While the hooks say working and herdr idle, the session's transcript or
// rollout may settle it (hookTurnEnded). A reading of both counts in the
// tally (on a hint backend as PairHooksPane); a disagreement that ends
// writes its event (hookDiffEnded).
func (m *Manager) shadowHookState(ctx context.Context, o Observation, at time.Time) {
	s := o.Session
	m.mu.Lock()
	h := m.hookStates[s.ID]
	var state HookState
	var since time.Time
	if h != nil {
		state, since = h.state, h.at
	}
	m.mu.Unlock()
	if h == nil {
		return
	}
	herdrState := herdrHookState(o.paneStatus())
	if state == HookWorking && herdrState == HookIdle {
		if by := m.hookTurnEnded(s, since); by != "" {
			m.mu.Lock()
			if h.state == HookWorking && h.at.Equal(since) { // no event moved it meanwhile
				h.state, h.at, h.by = HookIdle, at, by
			}
			m.mu.Unlock()
		}
	}
	panes, pair := m.hintOf(o.Session), ""
	if panes != "" {
		pair = PairHooksPane
	}
	m.mu.Lock()
	ended, kind := m.compareHookState(h, o, herdrState, at), h.kind
	if h.state != "" && herdrState != "" {
		m.count(kind, panes, pair, at, h.state.agreesWith(herdrState))
	}
	m.mu.Unlock()
	if ended != nil {
		m.hookDiffEnded(ctx, s, kind, *ended)
	}
}

// shadowTurnEnd counts, on a hint backend, the turn that observation o
// (a pass's or a hook's look's, read at at) ended: did the pane's status
// (o.Status, idle or done since it ended the run) and the hooks' own state
// (ownEnd; a session the hooks said nothing of counts for the pane alone)
// say what the transcript or rollout does, that the turn ended after the
// run's prompt (promptAt)? A turn whose file cannot be found or read
// counts for nothing. Under the observe lock; on herdr it counts nothing.
func (m *Manager) shadowTurnEnd(o Observation, at time.Time) {
	panes := m.hintOf(o.Session)
	if panes == "" || o.Kind != ObsCompleted || o.Run == nil {
		return
	}
	s := o.Session
	_, ended, ok := m.turnEndShown(s, promptAt(s, *o.Run))
	if !ok {
		return
	}
	kind := m.sessionKind(s)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.count(kind, panes, PairPaneTranscript, at, ended == (herdrHookState(o.paneStatus()) == HookIdle))
	if h := m.hookStates[s.ID]; h != nil && h.state != "" {
		m.count(kind, panes, PairHooksTranscript, at, ended == h.ownEnd())
	}
}

// compareHookState moves h's disagreement by a reading (under mu): herdr's
// status o.Status (herdrState as the hooks name it) at at. A reading that
// agrees, differs in another pair or cannot be compared ends the one under
// way, which it returns when it outlasted the observe interval and its pair
// of the session was not written yet; a differing reading starts one or
// marks it seen.
func (m *Manager) compareHookState(h *hookShadow, o Observation, herdrState HookState, at time.Time) *hookDiff {
	var ended *hookDiff
	end := func() {
		if d := h.diff; d != nil && d.seen.Sub(d.since) > m.hookObserveEvery() && !h.told[d.pair] {
			h.told[d.pair] = true
			ended = d
		}
		h.diff = nil
	}
	if h.state == "" || herdrState == "" || h.state.agreesWith(herdrState) {
		end()
		return ended
	}
	pair := hookPair{hook: h.state, herdr: o.paneStatus()}
	if h.diff != nil && h.diff.pair != pair {
		end()
	}
	if h.diff == nil {
		since := h.at
		if t := o.Session.AgentStatusAt; t != nil && t.After(since) {
			since = *t // herdr's status changed last
		}
		if since.After(at) {
			since = at // a change after the snapshot was taken
		}
		h.diff = &hookDiff{pair: pair, since: since, by: h.by}
	}
	h.diff.seen = at
	return ended
}

// hookDiffEnded writes the agent.hook_state_differs event of session s
// (of kind) for disagreement d. On a hint backend the status it differed
// from is the pane's, which the message names, and data panes the backend.
func (m *Manager) hookDiffEnded(ctx context.Context, s store.Session, kind string, d hookDiff) {
	took := d.seen.Sub(d.since).Round(time.Second)
	data := map[string]any{"role": s.Role, "session": s.ID, "kind": kind, "hook": string(d.pair.hook), "herdr": string(d.pair.herdr),
		"by": d.by, "seconds": int(took.Seconds())}
	msg := fmt.Sprintf("%s (session %d): its hooks said %s while herdr said %s, for %s (herdr's status stays the truth)",
		s.Role, s.ID, d.pair.hook, d.pair.herdr, took)
	if panes := m.hintOf(s); panes != "" {
		data["panes"] = panes
		msg = fmt.Sprintf("%s (session %d): its hooks said %s while its pane (%s) said %s, for %s",
			s.Role, s.ID, d.pair.hook, panes, d.pair.herdr, took)
	}
	m.event(ctx, m.prSubject(ctx, s.PRID), "info", EventHookStateDiffers, msg, data)
}

// What moved the hooks' state besides their events (hookShadow.by).
const (
	byTranscript = "transcript"
	byRollout    = "rollout"
)

// hookTurnEnded says what shows that session s's turn ended after since
// (turnEndShown): "transcript" or "rollout"; "" when neither does, the
// session has no id yet, or the file cannot be found or read.
func (m *Manager) hookTurnEnded(s store.Session, since time.Time) string {
	if by, ended, _ := m.turnEndShown(s, since); ended {
		return by
	}
	return ""
}

// turnEndShown reads whether session s's own file shows its turn ended
// after since: the transcript (by "transcript") for a Claude turn end by
// the rule a Stop's is read by (claudeStopEnds: on herdr a turn_duration of
// the main thread stamped after since, on a hint backend the decider's end,
// one with no work after it, which an end_turn with no turn_duration makes
// too), the rollout ("rollout") for a Codex task_complete or turn_aborted
// stamped at or after it. ok is false when it cannot tell: no session id
// yet, another kind, a file it cannot find or read.
func (m *Manager) turnEndShown(s store.Session, since time.Time) (by string, ended, ok bool) {
	sid := store.Deref(s.SessionID)
	if sid == "" {
		return "", false, false
	}
	var err error
	switch m.sessionKind(s) {
	case KindClaude:
		var path string
		if path, err = m.transcriptPath(s, sid); err == nil {
			ended, err = m.claudeStopEnds(s, path, since)
		}
		return byTranscript, ended, err == nil
	case KindCodex:
		var path string
		if path, err = m.rolloutPath(s, sid); err == nil {
			ended, err = turnEndedSince(path, since)
		}
		return byRollout, ended, err == nil
	}
	return "", false, false
}

// hookObserveEvery is the observe interval a disagreement must outlast to
// be written: [daemon] observe_interval, else poll_interval (with the
// observe clock off the tick observes alone), else 5 s.
func (m *Manager) hookObserveEvery() time.Duration {
	if c := m.d.Config; c != nil {
		if d := c.Daemon.ObserveInterval.Duration; d > 0 {
			return d
		}
		if d := c.Daemon.PollInterval.Duration; d > 0 {
			return d
		}
	}
	return 5 * time.Second
}

// forgetHookStates forgets the hooks' state of every session no longer
// live, writing a disagreement still under way that outlasted the observe
// interval (its last pass's reading counts).
func (m *Manager) forgetHookStates(ctx context.Context, live []store.Session) {
	keep := make(map[int64]bool, len(live))
	for _, s := range live {
		keep[s.ID] = true
	}
	type gone struct {
		s    store.Session
		kind string
		d    hookDiff
	}
	var ended []gone
	m.mu.Lock()
	for id, h := range m.hookStates {
		if keep[id] {
			continue
		}
		if d := h.diff; d != nil && d.seen.Sub(d.since) > m.hookObserveEvery() && !h.told[d.pair] {
			ended = append(ended, gone{store.Session{ID: id}, h.kind, *d})
		}
		delete(m.hookStates, id)
	}
	m.mu.Unlock()
	for _, g := range ended {
		s, err := m.d.Store.SessionByID(ctx, g.s.ID)
		if err != nil {
			continue
		}
		m.hookDiffEnded(ctx, s, g.kind, g.d)
	}
}

// FlushHookTally adds the passes' tally to the registry's now, whenever it
// was last added: a replay's end (evalrun), whose registry goes with it.
func (m *Manager) FlushHookTally(ctx context.Context) {
	m.obsMu.Lock()
	defer m.obsMu.Unlock()
	m.mu.Lock()
	m.hookFlushed = time.Time{}
	m.mu.Unlock()
	m.flushHookTally(ctx, m.now())
}

// flushHookTally adds the passes' tally to the registry's
// (store.KVHookAgreement) at most once per hookTallyEvery, under the
// observe lock; counts a failed write kept are added at the next flush.
func (m *Manager) flushHookTally(ctx context.Context, now time.Time) {
	m.mu.Lock()
	if len(m.hookTallies) == 0 || !m.hookFlushed.IsZero() && now.Sub(m.hookFlushed) < hookTallyEvery {
		m.mu.Unlock()
		return
	}
	pending := m.hookTallies
	m.hookTallies, m.hookFlushed = map[hookTallyKey]HookAgreement{}, now
	m.mu.Unlock()
	if err := addHookTally(ctx, m.d.Store, pending, now); err != nil {
		m.logErr(ctx, err, "agents: the hooks' state tally: %v", err)
		m.mu.Lock()
		for k, c := range pending {
			n := m.hookTallies[k]
			n.Kind, n.Panes, n.Pair = c.Kind, c.Panes, c.Pair
			m.hookTallies[k] = n.add(c)
		}
		m.mu.Unlock()
	}
}

// addHookTally adds pending to the tally store.KVHookAgreement holds,
// dropping the hours older than hookTallyKeep, by compare and set: another
// writer between the read and the write has it read again.
func addHookTally(ctx context.Context, st *store.Store, pending map[hookTallyKey]HookAgreement, now time.Time) error {
	for range 3 {
		old, ok, err := st.GetKV(ctx, store.KVHookAgreement)
		if err != nil {
			return err
		}
		sums := map[hookTallyKey]HookAgreement{}
		for _, r := range readHookTally(old) {
			sums[r.key(r.Hour)] = r.HookAgreement
		}
		for k, c := range pending {
			s := sums[k]
			s.Kind, s.Panes, s.Pair = k.kind, k.panes, k.pair
			sums[k] = s.add(c)
		}
		var rows []hookTallyRow
		for _, k := range slices.SortedFunc(maps.Keys(sums), func(a, b hookTallyKey) int {
			return cmp.Or(a.hour.Compare(b.hour), cmp.Compare(a.kind, b.kind), cmp.Compare(a.panes, b.panes), cmp.Compare(a.pair, b.pair))
		}) {
			if now.Sub(k.hour) <= hookTallyKeep {
				rows = append(rows, hookTallyRow{Hour: k.hour, HookAgreement: sums[k]})
			}
		}
		b, err := json.Marshal(rows)
		if err != nil {
			return err
		}
		if !ok {
			return st.SetKV(ctx, store.KVHookAgreement, string(b))
		}
		if done, err := st.SetKVIf(ctx, store.KVHookAgreement, old, string(b)); err != nil || done {
			return err
		}
	}
	return errors.New("the tally changed under three writes in a row")
}

// readHookTally reads store.KVHookAgreement's rows; a value that cannot be
// read holds none.
func readHookTally(v string) []hookTallyRow {
	var rows []hookTallyRow
	if v == "" || json.Unmarshal([]byte(v), &rows) != nil {
		return nil
	}
	return rows
}

// ReadHookAgreement is how often, per agent kind (by name), the hooks'
// state of a session agreed with herdr's status at the observe passes of
// the current hour and the 23 before it, as now reads them; kinds without
// a reading are left out, and so are the hint backends' pairs
// (ReadShadowAgreement).
func ReadHookAgreement(ctx context.Context, st *store.Store, now time.Time) ([]HookAgreement, error) {
	return readAgreement(ctx, st, now, false)
}

// ReadShadowAgreement is how often, per hint backend, agent kind and pair
// of sources (PairHooksPane, PairHooksTranscript, PairPaneTranscript),
// the two agreed in the current hour and the 23 before it, as now reads
// them, in that order; herdr's tally is left out (ReadHookAgreement).
func ReadShadowAgreement(ctx context.Context, st *store.Store, now time.Time) ([]HookAgreement, error) {
	return readAgreement(ctx, st, now, true)
}

// readAgreement sums the tally's rows of the last 24 hours per backend,
// kind and pair: the hint backends' (hint), else herdr's.
func readAgreement(ctx context.Context, st *store.Store, now time.Time, hint bool) ([]HookAgreement, error) {
	v, _, err := st.GetKV(ctx, store.KVHookAgreement)
	if err != nil {
		return nil, err
	}
	from := now.UTC().Truncate(time.Hour).Add(-23 * time.Hour)
	sums := map[hookTallyKey]HookAgreement{}
	for _, r := range readHookTally(v) {
		if r.Hour.Before(from) || r.Agreed+r.Differed <= 0 || (r.Pair != "") != hint {
			continue
		}
		k := r.key(time.Time{})
		s := sums[k]
		s.Kind, s.Panes, s.Pair = r.Kind, r.Panes, r.Pair
		sums[k] = s.add(r.HookAgreement)
	}
	out := make([]HookAgreement, 0, len(sums))
	for _, k := range slices.SortedFunc(maps.Keys(sums), func(a, b hookTallyKey) int {
		return cmp.Or(cmp.Compare(a.panes, b.panes), cmp.Compare(a.kind, b.kind), cmp.Compare(a.pair, b.pair))
	}) {
		out = append(out, sums[k])
	}
	return out, nil
}
