-- The local rounds of a fix cycle (DECISIONS "A fix cycle's local rounds", task T5a of the fix loop's move): a round of
-- the local review now runs on a PR's fix work too, a pr_work row with no task, before the fixer's push, and magnum
-- reads it by its id (factoryread.CycleOf) when the factory's request for the re-review of the push names it. So a
-- review cycle is of a task (task_id) or of a PR's fix work (pr_work_id), exactly one of them, in one id space: the
-- request names a cycle by its id alone, whichever it is of, and the cycle's folder is its task's directory or its PR
-- work's (the readers take it from the row). n counts the rounds of the task, or of the PR work over its life. Nothing
-- else changes: the task's rounds keep their rows, ids and numbers.
--
-- SQLite cannot drop a NOT NULL, so review_cycles is rebuilt as 0025 of magnum's registry rebuilt runs: create
-- review_cycles_new with the columns, copy (ids included: the cycles are named by them), drop review_cycles, rename. No
-- table references review_cycles (review_findings names a cycle by its number, first_cycle and last_cycle, within its
-- task), so the drop clears nothing. UNIQUE (task_id, n) and UNIQUE (pr_work_id, n) number each owner's rounds; a NULL
-- never collides in SQLite's UNIQUE, so a PR work's rows never meet a task's. Applied when PRAGMA user_version < 10.

CREATE TABLE review_cycles_new (
  id          INTEGER PRIMARY KEY,
  task_id     INTEGER REFERENCES tasks(id),
  pr_work_id  INTEGER REFERENCES pr_work(id),
  n           INTEGER NOT NULL,
  head_before TEXT NOT NULL DEFAULT '',
  head_after  TEXT NOT NULL DEFAULT '',
  delta       TEXT NOT NULL DEFAULT '',
  skill_hash  TEXT NOT NULL DEFAULT '',
  started_at  TEXT NOT NULL,
  ended_at    TEXT,
  tokens      INTEGER NOT NULL DEFAULT 0,
  exit        TEXT NOT NULL DEFAULT '' CHECK (exit IN ('','clean','cap','operator','oscillation','unavailable')),
  CHECK ((task_id IS NULL) != (pr_work_id IS NULL)),
  UNIQUE (task_id, n),
  UNIQUE (pr_work_id, n)
);
INSERT INTO review_cycles_new (id, task_id, n, head_before, head_after, delta, skill_hash, started_at, ended_at, tokens, exit)
SELECT id, task_id, n, head_before, head_after, delta, skill_hash, started_at, ended_at, tokens, exit FROM review_cycles;
DROP TABLE review_cycles;
ALTER TABLE review_cycles_new RENAME TO review_cycles;
