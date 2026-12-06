package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The queries of the live sessions and the in-flight runs, which the
// observe tick runs on tables no retention prunes. Their state lists are SQL
// literals rendered from the constants (no input reaches them), in the
// partial indexes' order: SQLite uses a partial index only when the query
// names its predicate, which a list of bound parameters never does.
// LiveSessions' order by id would otherwise have SQLite read the whole table
// in rowid order rather than the few rows sessions_live_role holds; INDEXED
// BY also makes the query fail, not scan, should that index go.
var (
	liveSessionByPRRoleQuery = "SELECT " + cols("", sessionColumns) +
		" FROM sessions WHERE pr_id = ? AND role = ? AND state IN (" + sqlStrings(liveSessionStates) + ")"
	liveSessionsQuery = "SELECT " + cols("", sessionColumns) +
		" FROM sessions INDEXED BY sessions_live_role WHERE state IN (" + sqlStrings(liveSessionStates) + ") ORDER BY id"
	activeRunsQuery = "SELECT " + cols("", runColumns) +
		" FROM runs WHERE state IN (" + sqlStrings(activeRunStates) + ") ORDER BY created_at, rowid"
)

// sqlStrings renders ss as a list of SQL string literals ('a','b'), for the
// queries whose constant lists must match an index predicate as written.
func sqlStrings(ss []string) string {
	quoted := make([]string, len(ss))
	for i, s := range ss {
		quoted[i] = "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return strings.Join(quoted, ",")
}

// CreateSession inserts a session and returns it. Role is any non-empty name
// (config-defined; see RoleJudge for the defaults). Generation 0 means "next
// generation for (pr, role)"; StartedAt defaults to now; a nil Env stores {}.
// A second starting/live session for the same (pr, role) or agent name is
// ErrConflict.
func (s *Store) CreateSession(ctx context.Context, x Session) (Session, error) {
	if x.PRID == 0 || x.Role == "" || x.State == "" {
		return Session{}, fmt.Errorf("create session: pr_id, role and state are required")
	}
	started := x.StartedAt
	if started.IsZero() {
		started = s.now()
	}
	env := x.Env
	if env == nil {
		env = map[string]string{}
	}
	var id int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		gen := x.Generation
		if gen == 0 {
			if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(generation), 0) + 1 FROM sessions WHERE pr_id = ? AND role = ?",
				x.PRID, x.Role).Scan(&gen); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `
INSERT INTO sessions (pr_id, role, generation, agent_name, agent_kind, session_id, resumed_from, herdr_workspace_id,
  herdr_tab_id, herdr_pane_id, cwd, env_json, state, agent_status, agent_status_at, idle_ticks, started_at,
  last_prompt_at, closed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			x.PRID, x.Role, gen, x.AgentName, x.AgentKind, x.SessionID, x.ResumedFrom, x.HerdrWorkspaceID,
			x.HerdrTabID, x.HerdrPaneID, x.Cwd, mustDB(env), x.State, x.AgentStatus, mustDB(x.AgentStatusAt),
			x.IdleTicks, FormatTime(started), mustDB(x.LastPromptAt), mustDB(x.ClosedAt))
		if err != nil {
			return mapErr(err)
		}
		id, err = res.LastInsertId()
		return err
	})
	if err != nil {
		return Session{}, fmt.Errorf("create session pr %d %s: %w", x.PRID, x.Role, err)
	}
	return s.SessionByID(ctx, id)
}

// SessionByID looks up a session by id.
func (s *Store) SessionByID(ctx context.Context, id int64) (Session, error) {
	x, err := scanSession(s.db.QueryRowContext(ctx, "SELECT "+cols("", sessionColumns)+" FROM sessions WHERE id = ?", id))
	if err != nil {
		return Session{}, notFound(err, "session", id)
	}
	return x, nil
}

// LiveSessionByPRRole returns the starting/live session of a PR's role.
func (s *Store) LiveSessionByPRRole(ctx context.Context, prID int64, role string) (Session, error) {
	x, err := scanSession(s.db.QueryRowContext(ctx, liveSessionByPRRoleQuery, prID, role))
	if err != nil {
		return Session{}, notFound(err, "live session", fmt.Sprintf("pr %d %s", prID, role))
	}
	return x, nil
}

// SessionsByPR returns every session of a PR, oldest first.
func (s *Store) SessionsByPR(ctx context.Context, prID int64) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols("", sessionColumns)+" FROM sessions WHERE pr_id = ? ORDER BY id", prID)
	if err != nil {
		return nil, fmt.Errorf("sessions of pr %d: %w", prID, err)
	}
	return collect(rows, scanSession)
}

// LiveSessions returns every starting/live session, oldest first.
func (s *Store) LiveSessions(ctx context.Context) ([]Session, error) {
	rows, err := s.db.QueryContext(ctx, liveSessionsQuery)
	if err != nil {
		return nil, fmt.Errorf("live sessions: %w", err)
	}
	return collect(rows, scanSession)
}

// SessionsInStates returns every session in one of states, oldest first
// (none for no states): the scratch sweep's owners, the starting, live and
// lost sessions whose panes may still run (agents.Manager.SweepScratch).
func (s *Store) SessionsInStates(ctx context.Context, states ...string) ([]Session, error) {
	if len(states) == 0 {
		return nil, nil
	}
	args := make([]any, len(states))
	for i, st := range states {
		args[i] = st
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols("", sessionColumns)+" FROM sessions WHERE state IN (?"+
		strings.Repeat(",?", len(states)-1)+") ORDER BY id", args...)
	if err != nil {
		return nil, fmt.Errorf("sessions in %v: %w", states, err)
	}
	return collect(rows, scanSession)
}

// SessionIDHeld reports whether a session other than except, in any state,
// records sessionID as its session_id: the observer never gives a Codex
// session an id from a rollout that another session holds.
func (s *Store) SessionIDHeld(ctx context.Context, sessionID string, except int64) (bool, error) {
	var held bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sessions WHERE session_id = ? AND id <> ?)", sessionID, except).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("session id held: %w", err)
	}
	return held, nil
}

// PRsWithPanes returns the ids of the PRs a session of which, in any
// state, records one of panes (herdr pane ids), ascending and once each;
// none for no panes. The engine's reconcile asks it for the panes herdr
// has, to close the PRs' retired panes.
func (s *Store) PRsWithPanes(ctx context.Context, panes []string) ([]int64, error) {
	if len(panes) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT pr_id FROM sessions WHERE herdr_pane_id IN ("+placeholders(len(panes))+
		") ORDER BY pr_id", anys(panes)...)
	if err != nil {
		return nil, fmt.Errorf("prs with panes: %w", err)
	}
	return collect(rows, func(r scanner) (int64, error) {
		var id int64
		err := r.Scan(&id)
		return id, err
	})
}

// herdrIDsRecorded is the condition of a session row that records an id
// of a herdr server: a workspace, a tab or a pane.
const herdrIDsRecorded = "(herdr_workspace_id IS NOT NULL OR herdr_tab_id IS NOT NULL OR herdr_pane_id IS NOT NULL)"

// PRsWithHerdrIDs returns the ids of the PRs a session of which, in any
// state, records a herdr workspace, tab or pane, ascending and once each:
// the PRs whose sessions a move of magnum's panes to another herdr session
// parks, and whose panes it closes in the old one, before ForgetHerdrIDs.
func (s *Store) PRsWithHerdrIDs(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT pr_id FROM sessions WHERE "+herdrIDsRecorded+" ORDER BY pr_id")
	if err != nil {
		return nil, fmt.Errorf("prs with herdr ids: %w", err)
	}
	return collect(rows, func(r scanner) (int64, error) {
		var id int64
		err := r.Scan(&id)
		return id, err
	})
}

// ForgetHerdrIDs clears the herdr workspace, tab and pane of every session
// row and moves the starting and live ones to lost, in one write, and
// returns how many rows it changed. It is the last step of a move of
// magnum's panes to another herdr session: each server numbers its ids from
// w1, so an id of the old one would name someone else's pane in the new
// one. A lost row keeps its conversation (session_id) and resumes by it;
// parked, closed and lost rows keep their state. A second call changes
// nothing.
func (s *Store) ForgetHerdrIDs(ctx context.Context) (int64, error) {
	live := sqlStrings(liveSessionStates)
	res, err := s.db.ExecContext(ctx, "UPDATE sessions SET herdr_workspace_id = NULL, herdr_tab_id = NULL, herdr_pane_id = NULL,"+
		" state = CASE WHEN state IN ("+live+") THEN ? ELSE state END"+
		" WHERE "+herdrIDsRecorded+" OR state IN ("+live+")", SessionLost)
	if err != nil {
		return 0, fmt.Errorf("forget herdr ids: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("forget herdr ids: %w", err)
	}
	return n, nil
}

// HerdrIDsByPR returns, for each PR a session of which, in any state,
// records a herdr workspace, tab or pane, every such id its sessions record,
// once each and sorted: the review daemon reads which destination a PR's
// ids are of by their prefixes (terminal.Route), for a watch's move
// (bridge S13).
func (s *Store) HerdrIDsByPR(ctx context.Context) (map[int64][]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT pr_id, herdr_workspace_id, herdr_tab_id, herdr_pane_id FROM sessions WHERE "+
		herdrIDsRecorded+" ORDER BY pr_id")
	if err != nil {
		return nil, fmt.Errorf("herdr ids by pr: %w", err)
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var pr int64
		var ws, tab, pane sql.NullString
		if err := rows.Scan(&pr, &ws, &tab, &pane); err != nil {
			return nil, fmt.Errorf("herdr ids by pr: %w", err)
		}
		for _, id := range []sql.NullString{ws, tab, pane} {
			if id.Valid && id.String != "" && !slices.Contains(out[pr], id.String) {
				out[pr] = append(out[pr], id.String)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("herdr ids by pr: %w", err)
	}
	for _, ids := range out {
		slices.Sort(ids)
	}
	return out, nil
}

// ForgetHerdrIDsOf is ForgetHerdrIDs for the sessions of the PRs prIDs
// alone, in one write: a watch's move of its PRs' panes (bridge S13), which
// leaves every other PR's rows as they are. None for no PRs.
func (s *Store) ForgetHerdrIDsOf(ctx context.Context, prIDs []int64) (int64, error) {
	if len(prIDs) == 0 {
		return 0, nil
	}
	live := sqlStrings(liveSessionStates)
	args := []any{SessionLost}
	for _, id := range prIDs {
		args = append(args, id)
	}
	res, err := s.db.ExecContext(ctx, "UPDATE sessions SET herdr_workspace_id = NULL, herdr_tab_id = NULL, herdr_pane_id = NULL,"+
		" state = CASE WHEN state IN ("+live+") THEN ? ELSE state END"+
		" WHERE pr_id IN ("+placeholders(len(prIDs))+") AND ("+herdrIDsRecorded+" OR state IN ("+live+"))", args...)
	if err != nil {
		return 0, fmt.Errorf("forget herdr ids of prs %v: %w", prIDs, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("forget herdr ids of prs %v: %w", prIDs, err)
	}
	return n, nil
}

// ForgetHerdrIDsBut is ForgetHerdrIDs but for the rows whose workspace,
// tab or pane id carries one of the prefixes keep, which keep their ids and
// their state, in one write: the review daemon's own binding bound again
// forgets its own ids alone, while a watch's routed destination (bridge
// S13: "rex:", "hc:", "herdr:") keeps its rows. An empty prefix is
// refused: it would keep every row.
func (s *Store) ForgetHerdrIDsBut(ctx context.Context, keep []string) (int64, error) {
	live := sqlStrings(liveSessionStates)
	args := []any{SessionLost}
	var kept []string
	for _, p := range keep {
		if p == "" {
			return 0, errors.New("forget herdr ids but: an empty prefix keeps every row")
		}
		for _, col := range []string{"herdr_workspace_id", "herdr_tab_id", "herdr_pane_id"} {
			kept = append(kept, "substr(COALESCE("+col+", ''), 1, ?) = ?")
			args = append(args, len(p), p)
		}
	}
	where := "(" + herdrIDsRecorded + " OR state IN (" + live + "))"
	if len(kept) > 0 {
		where += " AND NOT (" + strings.Join(kept, " OR ") + ")"
	}
	res, err := s.db.ExecContext(ctx, "UPDATE sessions SET herdr_workspace_id = NULL, herdr_tab_id = NULL, herdr_pane_id = NULL,"+
		" state = CASE WHEN state IN ("+live+") THEN ? ELSE state END WHERE "+where, args...)
	if err != nil {
		return 0, fmt.Errorf("forget herdr ids but %v: %w", keep, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("forget herdr ids but %v: %w", keep, err)
	}
	return n, nil
}

// CreateRun inserts a run and returns it. Role is any non-empty name. An
// empty ID is generated as "r-<UTC yyyymmddThhmmss>-<n>"; CreatedAt defaults
// to now.
func (s *Store) CreateRun(ctx context.Context, r Run) (Run, error) {
	if r.PRID == 0 || r.Role == "" || r.Kind == "" || r.State == "" || r.TargetSHA == "" {
		return Run{}, fmt.Errorf("create run: pr_id, role, kind, state and target_sha are required")
	}
	created := r.CreatedAt
	if created.IsZero() {
		created = s.now()
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if r.ID == "" {
			var n int64
			if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(rowid), 0) + 1 FROM runs").Scan(&n); err != nil {
				return err
			}
			r.ID = fmt.Sprintf("r-%s-%d", created.UTC().Format("20060102T150405"), n)
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO runs (id, pr_id, round, role, session_id, kind, target_sha, prev_reviewed_sha, identity, reviewer_login,
  state, outcome, report_path, review_id, review_event, review_commit, review_url, result_json, prompt_text,
  created_at, submitted_at, working_seen_at, ended_at, verified_at, error)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.PRID, r.Round, r.Role, r.SessionID, r.Kind, r.TargetSHA, r.PrevReviewedSHA, r.Identity,
			r.ReviewerLogin, r.State, r.Outcome, r.ReportPath, r.ReviewID, r.ReviewEvent, r.ReviewCommit,
			r.ReviewURL, r.ResultJSON, r.PromptText, FormatTime(created), mustDB(r.SubmittedAt),
			mustDB(r.WorkingSeenAt), mustDB(r.EndedAt), mustDB(r.VerifiedAt), r.Error)
		return mapErr(err)
	})
	if err != nil {
		return Run{}, fmt.Errorf("create run pr %d %s: %w", r.PRID, r.Role, err)
	}
	return s.RunByID(ctx, r.ID)
}

// RunByID looks up a run by id.
func (s *Store) RunByID(ctx context.Context, id string) (Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, "SELECT "+cols("", runColumns)+" FROM runs WHERE id = ?", id))
	if err != nil {
		return Run{}, notFound(err, "run", id)
	}
	return r, nil
}

// RunsByPR returns every run of a PR, oldest first.
func (s *Store) RunsByPR(ctx context.Context, prID int64) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols("", runColumns)+" FROM runs WHERE pr_id = ? ORDER BY created_at, rowid", prID)
	if err != nil {
		return nil, fmt.Errorf("runs of pr %d: %w", prID, err)
	}
	return collect(rows, scanRun)
}

// RunsAfter returns the runs of run id's PR created after it (by creation,
// then insertion), oldest first; none when id names no run.
func (s *Store) RunsAfter(ctx context.Context, id string) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+cols("r", runColumns)+" FROM runs a JOIN runs r ON r.pr_id = a.pr_id"+
		" AND (r.created_at > a.created_at OR (r.created_at = a.created_at AND r.rowid > a.rowid))"+
		" WHERE a.id = ? ORDER BY r.created_at, r.rowid", id)
	if err != nil {
		return nil, fmt.Errorf("runs after %s: %w", id, err)
	}
	return collect(rows, scanRun)
}

// ActiveRuns returns runs still in flight (pending, submitted, working,
// ended-but-unverified), oldest first.
func (s *Store) ActiveRuns(ctx context.Context) ([]Run, error) {
	rows, err := s.db.QueryContext(ctx, activeRunsQuery)
	if err != nil {
		return nil, fmt.Errorf("active runs: %w", err)
	}
	return collect(rows, scanRun)
}

// LastEndedRun is the run of session sessionID (of PR prID) that ended last
// (by ended_at, whatever its state now); ErrNotFound when none has ended.
func (s *Store) LastEndedRun(ctx context.Context, prID, sessionID int64) (Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, "SELECT "+cols("", runColumns)+
		" FROM runs WHERE pr_id = ? AND session_id = ? AND ended_at IS NOT NULL ORDER BY ended_at DESC, rowid DESC LIMIT 1", prID, sessionID))
	if err != nil {
		return Run{}, notFound(err, "ended run of session", sessionID)
	}
	return r, nil
}

// RoleRanBefore reports whether a PR already has an ended or verified run of
// role, the "runs = first" test: a role configured to run once per PR is
// skipped after its first completed run. Pending, in-flight, failed and
// abandoned runs do not count.
func (s *Store) RoleRanBefore(ctx context.Context, prID int64, role string) (bool, error) {
	var ran bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM runs WHERE pr_id = ? AND role = ? AND state IN (?, ?))",
		prID, role, RunEnded, RunVerified).Scan(&ran)
	if err != nil {
		return false, fmt.Errorf("role ran before pr %d %s: %w", prID, role, err)
	}
	return ran, nil
}

// LastRoleRunHead is the head of the PR's latest completed run of role
// (ended or verified), "" when the role never completed one.
func (s *Store) LastRoleRunHead(ctx context.Context, prID int64, role string) (string, error) {
	var sha string
	err := s.db.QueryRowContext(ctx, `SELECT target_sha FROM runs WHERE pr_id = ? AND role = ? AND state IN (?, ?)
ORDER BY created_at DESC LIMIT 1`, prID, role, RunEnded, RunVerified).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("last run of %s on pr %d: %w", role, prID, err)
	}
	return sha, nil
}
