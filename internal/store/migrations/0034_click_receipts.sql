-- Clicks in Slack that ask magnum for a review (DECISIONS "magnum takes a review from a click in Slack",
-- under Operations). Applied when PRAGMA user_version < 34. It reaches magnum.db and the factory's agents.db alike,
-- whose rows stay empty.
--
-- requests.receipt is the receipt of the click that sent the request ('' for any other request): one click is one
-- request, and its state and result are found by it.
ALTER TABLE requests ADD COLUMN receipt TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX requests_receipt ON requests(receipt) WHERE receipt <> '';

-- Each click that magnum took (store.Click), written in the transaction that compares what its button was made for with
-- the rows as they are and forces the review: the same receipt again gets its first result and does nothing, and one
-- attention takes one click. Prune keeps it, and its request, for 90 days at least (store.ClickKeep).
CREATE TABLE click_receipts (
  receipt         TEXT PRIMARY KEY CHECK (receipt <> ''),
  pr_id           INTEGER NOT NULL REFERENCES prs(id),
  head_sha        TEXT NOT NULL,   -- the head its button was made for
  attention       TEXT NOT NULL,   -- the attention's kind
  attention_since TEXT NOT NULL,   -- when that attention went up
  result          TEXT NOT NULL,   -- what the click was told
  at              TEXT NOT NULL,
  UNIQUE (pr_id, head_sha, attention, attention_since)
);
