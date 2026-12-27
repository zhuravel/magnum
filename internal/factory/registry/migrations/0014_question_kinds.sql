-- Answers from Slack (DECISIONS "The factory takes a Slack answer only to an ordinary question"): what a question is,
-- as the factory's code made it, what each of its options does, and the click that gave an answer. Applied when PRAGMA
-- user_version < 14.
--
-- questions.kind is 'ordinary' for a question whose answer only goes to the agents as words, else the decision it is
-- (registry.QuestionStop and the kinds beside it), or 'unknown' when the factory could not tell. '' is a question asked
-- before this migration, and no other. Only an 'ordinary' one takes an answer from Slack. questions.effects_json is the
-- effect of each option, by its position in options_json ('text': the label goes to the agents as an answer); it is a
-- column of its own, never a key of the options, so an agent's questions file can set neither.
-- questions.answered_via is the surface of an answer that no reader may take as a decision ('slack'), '' for any other.
ALTER TABLE questions ADD COLUMN kind TEXT NOT NULL DEFAULT '';
ALTER TABLE questions ADD COLUMN effects_json TEXT NOT NULL DEFAULT '[]';
ALTER TABLE questions ADD COLUMN answered_via TEXT NOT NULL DEFAULT '' CHECK (answered_via IN ('', 'slack'));

-- The click that gave each answer from Slack (registry.AnswerOffer), written in the transaction that stores the answer:
-- the same receipt again gets its own first result and answers nothing. It stays when the request's payload is emptied.
CREATE TABLE answer_receipts (
  receipt     TEXT PRIMARY KEY CHECK (receipt != ''),
  question_id INTEGER NOT NULL REFERENCES questions(id),
  answer      TEXT NOT NULL,
  result      TEXT NOT NULL DEFAULT '',   -- the request's answer, once everything the answer does was done
  at          TEXT NOT NULL
);

-- requests.receipt is the receipt of the click that sent the request ('' for any other request), set as the request is
-- enqueued and kept when its payload is emptied: one click is one request, and its state and result are found by it.
ALTER TABLE requests ADD COLUMN receipt TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX requests_receipt ON requests(receipt) WHERE receipt <> '';
