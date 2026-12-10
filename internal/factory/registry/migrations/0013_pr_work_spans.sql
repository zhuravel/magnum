-- What held a PR's fix work, and for how long (DECISIONS "A PR's fix work keeps its spans"): pr_work keeps only the
-- phase it is in now (phase_at is overwritten), and the look keeps only its last verdict (open.json), so which rule
-- held a PR and for how long could only be told from timestamps and code. A span is one row from the moment its state
-- began: kind 'phase' for each move of the work's phase (written in the update's own transaction: the phase entered,
-- who the work then waits on, the head), kind 'look' for each verdict of the look whose verdict or why differs from the
-- look's last span of the work (the verdict, who from it, its why in plain words, never PR text, the head it decided
-- at). who is a closed word: '' (no one), factory (a free loop or copy, the push), fixer, local review, magnum (its
-- re-review), you, github (a read). A span lasts until the next span of its kind of the same work
-- (registry.PRWorkSpans reads that with LEAD). Applied when PRAGMA user_version < 13.
CREATE TABLE pr_work_spans (
  id      INTEGER PRIMARY KEY,
  work_id INTEGER NOT NULL REFERENCES pr_work(id),
  kind    TEXT NOT NULL CHECK (kind IN ('phase','look')),
  state   TEXT NOT NULL CHECK (state != ''),
  who     TEXT NOT NULL DEFAULT '',
  why     TEXT NOT NULL DEFAULT '',
  head    TEXT NOT NULL DEFAULT '',
  at      TEXT NOT NULL
);
CREATE INDEX pr_work_spans_work ON pr_work_spans(work_id, kind, id);
