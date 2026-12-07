-- One owner answer per decision round, even when the accept response was lost or delivery is uncertain.
ALTER TABLE todo_decisions ADD COLUMN IF NOT EXISTS ask_id TEXT NOT NULL DEFAULT '';

CREATE UNIQUE INDEX IF NOT EXISTS todo_decisions_todo_ask_id
    ON todo_decisions (todo_id, ask_id) WHERE ask_id <> '';
