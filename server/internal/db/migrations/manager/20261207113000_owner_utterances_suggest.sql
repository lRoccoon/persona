-- The owner-words triage suggests a new task instead of opening one (#22393, docs/assistant/owner-utterances.md
-- "Triage"): a line that would open a task keeps suggest:<title> until the owner confirms it on the progress card, and
-- a line about the same matter keeps joins:<the suggesting line's id>. Only the check on the column's shape changes.
ALTER TABLE owner_utterances DROP CONSTRAINT IF EXISTS owner_utterances_triage_shape;
ALTER TABLE owner_utterances ADD CONSTRAINT owner_utterances_triage_shape
    CHECK (triage ~ '^(task:.+|new:.+|suggest:.+|joins:[0-9]+|not_task|unsure)?$');
