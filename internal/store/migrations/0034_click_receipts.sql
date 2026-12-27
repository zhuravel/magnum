-- Clicks in Slack that ask magnum for a review (DECISIONS "magnum takes a review from a click in Slack",
-- under Operations). Applied when PRAGMA user_version < 34. It reaches magnum.db and the factory's agents.db alike,
-- whose rows stay empty.
--
-- requests.receipt is the receipt of the click that sent the request ('' for any other request): one click is one
-- request, and its state and result are found by it.
ALTER TABLE requests ADD COLUMN receipt TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX requests_receipt ON requests(receipt) WHERE receipt <> '';

-- What each click did (store.Click), written in the transaction that compares what its button was made for with the
-- rows as they are and changes the state: the same receipt again gets its own first result and does nothing. A row
-- with no ended_at still binds the review to the head it was offered for. Prune keeps it, and its request, for 90
-- days after its end at least (store.ClickKeep).
CREATE TABLE click_receipts (
  receipt         TEXT PRIMARY KEY CHECK (receipt <> ''),
  action          TEXT NOT NULL CHECK (action IN ('review')),
  pr_id           INTEGER NOT NULL REFERENCES prs(id),
  head_sha        TEXT NOT NULL DEFAULT '',   -- the head it was offered for
  attention       TEXT NOT NULL DEFAULT '',   -- the attention's kind
  attention_since TEXT,                       -- when that attention went up
  result          TEXT NOT NULL DEFAULT '',   -- what the click was told first
  moved_to        TEXT NOT NULL DEFAULT '',   -- another head its round found
  at              TEXT NOT NULL,
  ended_at        TEXT,
  outcome         TEXT NOT NULL DEFAULT ''    -- how it ended, in plain words
);
CREATE INDEX click_receipts_open ON click_receipts(action, pr_id) WHERE ended_at IS NULL;
