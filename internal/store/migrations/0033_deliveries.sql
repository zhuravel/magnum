-- The delivery-intent record (DECISIONS "The delivery-intent record", under Agents in panes):
-- one row per text magnum types into an agent's pane (a prompt, a continuation, a note, a command), committed in state
-- intent before the first byte, moved to sent when the backend's send returns, and settled yes (the transcript holds
-- it, or herdr's ack in shadow), no (the backend proves nothing was typed), unknown (an uncertain send, a crash with
-- no proof) or abandoned (with its run or its session). The text itself is never stored: digest is the sha256 of the
-- text as typed (its line ends made \n and its surrounding space trimmed, as a transcript records it). At most one
-- record of a session is open (intent, sent, unknown): on Rex and herdr-core it holds the session's next prompt until
-- it settles; on herdr a new prompt abandons it. It reaches magnum.db and the factory's agents.db alike. Applied when
-- PRAGMA user_version < 33. Only adds a table: no deployed table is rewritten.

CREATE TABLE deliveries (
  id           INTEGER PRIMARY KEY,
  session_id   INTEGER NOT NULL REFERENCES sessions(id),
  generation   INTEGER NOT NULL,            -- sessions.generation when typed: a relaunch makes it stale
  run_id       TEXT REFERENCES runs(id),    -- NULL for a background tell
  what         TEXT NOT NULL CHECK (what IN ('prompt','continue','tell','command')),
  backend      TEXT NOT NULL,               -- herdr | rex | herdr-core
  pane         TEXT NOT NULL,
  digest       TEXT NOT NULL,               -- sha256 of the text as typed; never the text
  bytes        INTEGER NOT NULL,
  conversation TEXT,                        -- the session id expected; NULL before the first is known
  cursor_json  TEXT NOT NULL DEFAULT '{}',  -- {"path": transcript or rollout, "size": bytes} at the intent
  state        TEXT NOT NULL CHECK (state IN ('intent','sent','yes','no','unknown','abandoned')),
  proof        TEXT CHECK (proof IN ('transcript','ack','screen','operator')),
  created_at   TEXT NOT NULL,
  sent_at      TEXT,
  settled_at   TEXT
);
CREATE UNIQUE INDEX deliveries_open ON deliveries(session_id) WHERE state IN ('intent','sent','unknown');
CREATE INDEX deliveries_run ON deliveries(run_id);
