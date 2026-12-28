-- Downgrade: an older server lists sessions and no conversations, so the
-- three tables and the column go. They are derived from the recorded turns
-- and the audit log, and every session, turn and record stays, so a later
-- move up fills them again.
DROP TABLE session_calls_cursor;
DROP TABLE session_calls;
DROP INDEX idx_conversation_sessions_unfiled;
DROP INDEX idx_conversation_sessions_conversation;
ALTER TABLE conversation_sessions DROP COLUMN conversation_id;
DROP TABLE conversations;
