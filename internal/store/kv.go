package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// kv keys shared by the daemon (which writes them) and the CLI (`magnum
// status`, `doctor`, `pause`, `resume`, `identities`), so neither side spells
// them as string literals, and keys that a package below the engine (agents,
// pipeline) reads. Values are never secrets. A key only the engine gives a
// meaning to stays in the engine (engine.KV*), beside the code that writes
// it, and moves here once such a package reads it.
const (
	KVDaemonStartedAt     = "daemon.started_at"     // store.FormatTime
	KVDaemonLastTick      = "daemon.last_tick"      // store.FormatTime
	KVDaemonLastPoll      = "daemon.last_poll"      // store.FormatTime
	KVDaemonLastReconcile = "daemon.last_reconcile" // store.FormatTime
	KVDaemonPid           = "daemon.pid"
	// KVDaemonTickEnded is when the daemon's last tick ended (store.FormatTime):
	// a tick that began (KVDaemonLastTick) may block inside its work, and
	// daemon-restart waits for the new daemon's first tick to end.
	KVDaemonTickEnded = "daemon.tick_ended"
	// KVDaemonPaused is "1" while automation is paused (magnum pause);
	// KVDaemonPausedReason and KVDaemonPausedUntil (optional) explain it.
	KVDaemonPaused       = "daemon.paused"
	KVDaemonPausedReason = "daemon.paused_reason"
	KVDaemonPausedUntil  = "daemon.paused_until"

	KVGHRemaining       = "gh.remaining"
	KVGHLimit           = "gh.limit"
	KVGHReset           = "gh.reset"
	KVGHPollPausedUntil = "gh.poll_paused_until"
	KVHerdrUp           = "herdr.up" // "1" or "0"
	// KVHerdrPanes is the herdr session the registry's herdr ids (the
	// sessions' workspaces, tabs and panes) belong to, a herdr.Session as
	// JSON ({"name": ..., "socket": ...}): each herdr server numbers its own
	// ids, so they are good only on the socket that gave them. The daemon
	// writes it; the App opens its panes there. Absent: they are in your
	// session ([herdr] socket), where every build before the key opened them.
	KVHerdrPanes = "herdr.panes"
	// kvRoutedPanes prefixes KVRoutedPanes.
	kvRoutedPanes = "herdr.panes."
	// KVHookAgreement is how often the agents' own hooks' state agreed with
	// herdr's status at the observe passes, per agent kind and hour, kept
	// 25 hours: a JSON list of {"hour", "kind", "agreed", "differed"} that
	// the agents' passes add to (agents.ReadHookAgreement reads it for
	// `magnum status`).
	KVHookAgreement = "agents.hook_agreement"
)

// KVToolPausedUntil holds when a tool's pause ends ("codex", "claude";
// store.FormatTime).
func KVToolPausedUntil(tool string) string { return tool + ".paused_until" }

// KVToolPausedReason holds why a tool is paused (usage_limit | login_required).
func KVToolPausedReason(tool string) string { return tool + ".paused_reason" }

// KVToolPausedDetail holds the pane line that caused a tool pause.
func KVToolPausedDetail(tool string) string { return tool + ".paused_detail" }

// KVToolPausedLogin holds the stamp of a tool's login file when a run
// proved it logged out (agents.Manager.LoginStamp); the pause holds until
// the stamp changes.
func KVToolPausedLogin(tool string) string { return tool + ".paused_login" }

// KVToolBackoff holds the last fallback pause of a tool (a Go duration).
func KVToolBackoff(tool string) string { return tool + ".backoff" }

// KVToolPauseLiftedAt holds when a tool's pause was last lifted on purpose
// (FormatTime): by `magnum resume --tool`, with or without a daemon, or, for
// a kind Codex backs, by a change of Codex login; a pause that expires
// records nothing. A reviewer's health failure from before it pauses the
// tool no more at a round's settle.
func KVToolPauseLiftedAt(tool string) string { return tool + ".pause_lifted_at" }

// KVToolSwitchedAt holds when a click in Slack switched the account of the
// tool's CLI (FormatTime): the factory lifts its own older usage-limit pause
// of that kind for it.
func KVToolSwitchedAt(tool string) string { return tool + ".switched_at" }

// KVIdentityCheck holds "pass" or "fail" from an identity's last Check. An
// identity is healthy unless it or KVIdentityTickError says otherwise.
func KVIdentityCheck(name string) string { return "identity." + name + ".check" }

// KVIdentityError holds why an identity's Check failed.
func KVIdentityError(name string) string { return "identity." + name + ".error" }

// KVIdentityTickError holds a tick-time token refresh failure.
func KVIdentityTickError(name string) string { return "identity." + name + ".tick_error" }

// KVIdentityTokenExpiry holds when an App identity's token expires
// (store.FormatTime).
func KVIdentityTokenExpiry(name string) string { return "identity." + name + ".token_expiry" }

// KVRoutedPanes is the binding of the review daemon's routed destination on
// backend (bridge S13: a [[watch]] panes apart from [panes] backend), as
// KVHerdrPanes is of its own: a terminal.Endpoint as JSON, Rex's session by
// its full id, herdr-core's space with its core's id, whose ids the
// registry's rows of that destination carry with its prefix
// (terminal.Route). The review daemon writes it at a watch's move.
func KVRoutedPanes(backend string) string { return kvRoutedPanes + backend }

// KVWatchPaused holds the reason a watch owner's automation was paused
// (identity leak); magnum resume --watch clears it.
func KVWatchPaused(owner string) string { return "watch." + strings.ToLower(owner) + ".paused" }

// KVWatchPoll holds how a watch owner's radar calls went (engine.WatchPoll
// as JSON): when one last answered, and since when they fail and why.
func KVWatchPoll(owner string) string { return "watch." + strings.ToLower(owner) + ".poll" }

// KVPRSimplify is "1" when the PR's next round runs /simplify (magnum
// review --simplify).
func KVPRSimplify(prID int64) string { return fmt.Sprintf("pr.%d.simplify", prID) }

// KVPRRoles holds the role names (a JSON list) requested for the PR's next
// round (magnum review --role, --simplify); cleared once a review posted.
func KVPRRoles(prID int64) string { return fmt.Sprintf("pr.%d.roles", prID) }

// KVPRFresh is "1" when the PR's next round parks its sessions and starts
// new conversations (magnum review --fresh), FreshFullPass when that round
// is a full pass too (magnum review --full).
func KVPRFresh(prID int64) string { return fmt.Sprintf("pr.%d.fresh", prID) }

// FreshFullPass is the KVPRFresh value of a requested full pass.
const FreshFullPass = "full"

// KVPRSessionsIdentity is the identity the PR's live agent sessions were
// created for (their panes carry that identity's gh config); a round for
// another identity parks them and starts fresh.
func KVPRSessionsIdentity(prID int64) string { return fmt.Sprintf("pr.%d.sessions_identity", prID) }

// KVPRGate is why the daemon skipped the PR at its last dispatch (an agent
// still working, a human in its panes, an unhealthy identity, ...); cleared
// when a round starts. Shown by `magnum status` as "waiting: <reason>".
func KVPRGate(prID int64) string { return fmt.Sprintf("pr.%d.gate", prID) }

// KVPRDryRun holds the PR state a dry-run round (review request with
// dry_run) returns the PR to; while set, the next round posts nothing.
func KVPRDryRun(prID int64) string { return fmt.Sprintf("pr.%d.dry_run", prID) }

// KVPRProject records a session of agent kind kind ("codex", "claude")
// launched without the checkout's project configuration because the PR
// changes it (.codex/ and AGENTS.md; .claude/, .mcp.json, CLAUDE.md and
// AGENTS.md), e.g. pr.7.codex_project (JSON, see agents.ProjectNote); a
// launch of that kind that finds it unchanged clears it.
func KVPRProject(prID int64, kind string) string { return fmt.Sprintf("pr.%d.%s_project", prID, kind) }

// KVPRCodexFlag holds a PR's Codex flag (engine.CodexFlag as JSON): Codex
// flagged its review as a possible cybersecurity risk, and magnum never
// reviews it again nor names it to another PR's agents. Any value counts,
// one that cannot be read too.
func KVPRCodexFlag(prID int64) string { return fmt.Sprintf("pr.%d.codex_flag", prID) }

// KVPRCodexFlagCleared holds when `magnum codex-flag clear` last lifted the
// PR's Codex flag (FormatTime): the operator's word that Codex may work on
// the PR again, so the reads of the PR's Codex refusals pass over a session
// started before it (CodexFlagClearedAt).
func KVPRCodexFlagCleared(prID int64) string { return fmt.Sprintf("pr.%d.codex_flag_cleared", prID) }

// CodexFlagClearedAt is when `magnum codex-flag clear` last lifted PR
// prID's Codex flag (KVPRCodexFlagCleared; zero: never, and for a time that
// cannot be read, which clears nothing). A read that fails is the error.
func (s *Store) CodexFlagClearedAt(ctx context.Context, prID int64) (time.Time, error) {
	v, ok, err := s.GetKV(ctx, KVPRCodexFlagCleared(prID))
	if err != nil || !ok {
		return time.Time{}, err
	}
	if t, err := ParseTime(v); err == nil {
		return t, nil
	}
	return time.Time{}, nil
}

// KVPRStar marks a PR the operator starred (`magnum star`, the board's *):
// a small JSON record of when and by whom ({"at": RFC 3339, "by": "the
// board" | "magnum star"}); absent while the PR is not starred, and an
// unstar deletes it. Only the CLI writes and reads it: the board lists the
// starred PRs first in their section, and the daemon never reads it.
func KVPRStar(prID int64) string { return fmt.Sprintf("pr.%d.star", prID) }

// KVSessionConversation holds, for a session whose pane is off herdr (Rex,
// herdr-core), the conversation its agent's own hooks last named from that
// pane and the process that ran it then (agents' JSON): the proof the early
// park and a quit need before their keys, which herdr's agent_session gives
// on herdr. It outlives a restart of the daemon (an idle agent sends no
// hook until its next prompt) and goes once the session is no longer
// starting or live. KVSessionConversations matches every such key.
func KVSessionConversation(sessionID int64) string {
	return fmt.Sprintf("session.%d.conversation", sessionID)
}

// KVSessionConversations is the KVKeys glob of every KVSessionConversation.
const KVSessionConversations = "session.*.conversation"

// KVSessionFormerConversations holds, for a Codex session whose agent moved
// to another conversation in its pane (a /clear or a /resume, or herdr's
// report of the pane's conversation), the conversations it ran before, as
// a JSON list of ids, oldest first: the reads of the session's Codex
// refusals read them as its own (agents' SessionRefusal). It stays as long
// as the session's row, which those reads read in any state.
func KVSessionFormerConversations(sessionID int64) string {
	return fmt.Sprintf("session.%d.former_conversations", sessionID)
}

// CodexFlaggedPRs returns the ids of the PRs that hold a Codex flag
// (KVPRCodexFlag), whatever its value.
func (s *Store) CodexFlaggedPRs(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key FROM kv WHERE key GLOB 'pr.*.codex_flag'")
	if err != nil {
		return nil, fmt.Errorf("codex-flagged prs: %w", err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("codex-flagged prs: %w", err)
		}
		var id int64
		if _, err := fmt.Sscanf(key, "pr.%d.codex_flag", &id); err == nil && KVPRCodexFlag(id) == key {
			out[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("codex-flagged prs: %w", err)
	}
	return out, nil
}

// KVKeys returns the keys that match glob (SQLite GLOB: * and ? are
// wildcards, case-sensitive), in key order.
func (s *Store) KVKeys(ctx context.Context, glob string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key FROM kv WHERE key GLOB ? ORDER BY key", glob)
	if err != nil {
		return nil, fmt.Errorf("kv keys %s: %w", glob, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("kv keys %s: %w", glob, err)
		}
		out = append(out, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("kv keys %s: %w", glob, err)
	}
	return out, nil
}

// KVValues returns the keys that match glob (as KVKeys reads it) with their
// values, in one query: each load of the board reads every PR's star
// (pr.*.star) with it. A glob that matches nothing returns an empty map.
func (s *Store) KVValues(ctx context.Context, glob string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key, value FROM kv WHERE key GLOB ?", glob)
	if err != nil {
		return nil, fmt.Errorf("kv values %s: %w", glob, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, fmt.Errorf("kv values %s: %w", glob, err)
		}
		out[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("kv values %s: %w", glob, err)
	}
	return out, nil
}

// KVEntry is a key's value and when it was last changed to it (SetKV
// leaves both alone when the value stays the same).
type KVEntry struct {
	Value string
	At    time.Time
}

// KVSince is KVValues with when each key took its value: a pause's reason
// tells since when it stands.
func (s *Store) KVSince(ctx context.Context, glob string) (map[string]KVEntry, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT key, value, updated_at FROM kv WHERE key GLOB ?", glob)
	if err != nil {
		return nil, fmt.Errorf("kv since %s: %w", glob, err)
	}
	defer rows.Close()
	out := map[string]KVEntry{}
	for rows.Next() {
		var key, value, at string
		if err := rows.Scan(&key, &value, &at); err != nil {
			return nil, fmt.Errorf("kv since %s: %w", glob, err)
		}
		t, _ := ParseTime(at) // unknown when it does not read
		out[key] = KVEntry{Value: value, At: t}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("kv since %s: %w", glob, err)
	}
	return out, nil
}

// KVScreenWidths holds the column widths dragged with the mouse on a
// screen ("board", "dashboard") as a JSON object of column name to cells;
// written by the CLI's screens, absent until a column is dragged.
func KVScreenWidths(screen string) string { return "tui." + screen + ".widths" }

// GetKV returns the value for key and whether it exists.
func (s *Store) GetKV(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM kv WHERE key = ?", key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("kv %s: %w", key, err)
	}
	return v, true, nil
}

// SetKV stores value under key. A key that holds value already is left
// alone, updated_at included: the daemon sets the same keys every tick, and
// KVSince reads updated_at as when the key took its value (a heartbeat such
// as daemon.last_tick carries its time in the value, so it is written every
// time). Never store secrets here.
func (s *Store) SetKV(ctx context.Context, key, value string) error {
	return s.setKV(ctx, s.db, key, value)
}

func (s *Store) setKV(ctx context.Context, q querier, key, value string) error {
	_, err := q.ExecContext(ctx, `INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
WHERE kv.value IS NOT excluded.value`, key, value, FormatTime(s.now()))
	if err != nil {
		return fmt.Errorf("set kv %s: %w", key, err)
	}
	return nil
}

// SetKVIf replaces key's value with value only while it still holds old,
// and reports whether it did: a writer that read old learns that another
// changed or removed the key since, and changes nothing.
func (s *Store) SetKVIf(ctx context.Context, key, old, value string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "UPDATE kv SET value = ?, updated_at = ? WHERE key = ? AND value = ?", value, FormatTime(s.now()), key, old)
	if err != nil {
		return false, fmt.Errorf("set kv %s: %w", key, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ChangeKVWhile stores set and removes del in one transaction, only while key
// holds e: the value, taken at the time KVSince told. It reports whether it
// did.
func (s *Store) ChangeKVWhile(ctx context.Context, key string, e KVEntry, set map[string]string, del ...string) (bool, error) {
	did := false
	err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM kv WHERE key = ? AND value = ? AND updated_at = ?", key, e.Value, FormatTime(e.At)).Scan(&n); err != nil || n == 0 {
			return err
		}
		for k, v := range set {
			if err := s.setKV(ctx, tx, k, v); err != nil {
				return err
			}
		}
		for _, k := range del {
			if _, err := tx.ExecContext(ctx, "DELETE FROM kv WHERE key = ?", k); err != nil {
				return err
			}
		}
		did = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("change kv while %s stands: %w", key, err)
	}
	return did, nil
}

// AddKV stores value under key only while the key is absent, and reports
// whether it did: SetKVIf's compare for a writer that read no row (the
// handover of a PR's fixes writes its owner row so).
func (s *Store) AddKV(ctx context.Context, key, value string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO NOTHING",
		key, value, FormatTime(s.now()))
	if err != nil {
		return false, fmt.Errorf("add kv %s: %w", key, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeleteKVIf removes key only while it still holds value, and reports
// whether it did (SetKVIf's counterpart).
func (s *Store) DeleteKVIf(ctx context.Context, key, value string) (bool, error) {
	res, err := s.db.ExecContext(ctx, "DELETE FROM kv WHERE key = ? AND value = ?", key, value)
	if err != nil {
		return false, fmt.Errorf("delete kv %s: %w", key, err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// DeleteKV removes key (no error when absent).
func (s *Store) DeleteKV(ctx context.Context, key string) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM kv WHERE key = ?", key); err != nil {
		return fmt.Errorf("delete kv %s: %w", key, err)
	}
	return nil
}
