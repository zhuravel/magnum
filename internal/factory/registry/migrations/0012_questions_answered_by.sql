-- Answers from your past answers (DECISIONS "A factory question your past answers decide is answered from them"): the
-- answerer (fx-answerer) answers a question of the questions gate from a cited answer you gave before, and you may
-- override it. Applied when PRAGMA user_version < 12.
--
-- questions.answered_by is who gave the answer that stands: '' you (every answer before this migration was yours),
-- 'past' the answerer, from your past answers. The take rate leaves 'past' out, and the corpus of past answers takes
-- only ''. questions.cite_id is the id of the question whose answer of yours the answerer cited (0: none); it stays
-- after your override, so a question with a cite and answered_by = '' is an answer of the answerer's that you
-- overrode: its cite is barred from later answers, and the fall back to shadow counts it.
ALTER TABLE questions ADD COLUMN answered_by TEXT NOT NULL DEFAULT '' CHECK (answered_by IN ('', 'past'));
ALTER TABLE questions ADD COLUMN cite_id INTEGER NOT NULL DEFAULT 0 CHECK (cite_id >= 0);

-- question_answers.answered_by is who gave each answer of a question's history, as questions.answered_by says it
-- (BY alone is an SQL keyword): the answerer's answer and your override both stay in the history.
ALTER TABLE question_answers ADD COLUMN answered_by TEXT NOT NULL DEFAULT '' CHECK (answered_by IN ('', 'past'));

-- What the answerer would have answered while past_answers is "shadow" (by your config, or by itself after you
-- overrode more than 1 of its last 10 answers): the open question it read, the label of the option it would have
-- taken, the cite, and when. Nothing is answered: you answer the question as before, and your answer, once given,
-- tells whether the answerer would have been right, which the fall back to shadow counts toward its way back on. A
-- table of its own, not a history row: question_answers keeps the answers a question had, and this one never was.
CREATE TABLE past_shadow (
  id          INTEGER PRIMARY KEY,
  question_id INTEGER NOT NULL REFERENCES questions(id),
  label       TEXT NOT NULL CHECK (label != ''),
  cite_id     INTEGER NOT NULL CHECK (cite_id > 0),
  at          TEXT NOT NULL
);
CREATE INDEX past_shadow_question ON past_shadow(question_id);
