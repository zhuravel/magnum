-- The factory's own mark on a PR's fix work (DECISIONS "The factory never runs Codex on a PR magnum flagged"): an agent
-- of the PR's work whose provider refused it (a Codex cybersecurity warning), as fixwork.CodexMark's JSON ('' = none),
-- kept until magnum's Codex flag of the PR is read back, so no loop, restart or tick runs that kind on the PR meanwhile.
-- A column of its own, not a field of ledger_json: the import of magnum's records replaces the ledger with magnum's,
-- and the look writes back the ledger it read at the tick's start, either of which would drop a mark written in
-- between; nothing but the mark's own writes touches this column. Applied when PRAGMA user_version < 11.

ALTER TABLE pr_work ADD COLUMN codex_mark TEXT NOT NULL DEFAULT '';
