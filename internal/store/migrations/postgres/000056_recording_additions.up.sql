-- conversation is the coding tool's own id of the conversation a session
-- belongs to, as the client claimed it at the check-in that started the
-- session. No decision reads it. A session whose client sent none, or one
-- strazad did not take, keeps it empty.
-- agent_id is the harness's own id of the subagent that a turn belongs to,
-- which tells two subagents of one agent_type apart. answer_at is the byte
-- offset in the turn's text at which the final answer begins, and 0 when
-- the text is not split. A turn recorded before these columns keeps '' and 0.
-- body_hash is the SHA-256 of the bytes that the body store holds for a turn
-- with body_external, and names the object. content_hash is the hash of the
-- original text, which a masked and a word for word recording share, so it
-- names no object any more. An inline turn keeps body_hash empty, and so
-- does an external turn from before the column, whose object is still named
-- by content_hash. See the sqlite twin.
ALTER TABLE sessions ADD COLUMN conversation text DEFAULT ''::text NOT NULL;
ALTER TABLE conversation_turns ADD COLUMN agent_id text DEFAULT ''::text NOT NULL;
ALTER TABLE conversation_turns ADD COLUMN answer_at integer DEFAULT 0 NOT NULL;
ALTER TABLE conversation_turns ADD COLUMN body_hash text DEFAULT ''::text NOT NULL;
