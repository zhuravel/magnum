-- A task's go-on from Slack (DECISIONS "A click in Slack lets a waiting task go on once, for the wait it was made for").
-- Applied when PRAGMA user_version < 15.
--
-- The click that let a task go on (registry.TakeGoOn), written in the transaction that moves the task: the same receipt
-- again gets its own first result and moves nothing. span_id is the wait that the click ended, the task's newest span at
-- that moment, and stage the task's stage then: one wait goes on by one click. A receipt stands here or in
-- answer_receipts, never in both.
CREATE TABLE go_on_receipts (
  receipt TEXT PRIMARY KEY CHECK (receipt != ''),
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  span_id INTEGER NOT NULL UNIQUE REFERENCES task_spans(id),
  stage   TEXT NOT NULL,
  result  TEXT NOT NULL DEFAULT '',   -- the request's answer, once everything the go-on does was done
  at      TEXT NOT NULL
);
