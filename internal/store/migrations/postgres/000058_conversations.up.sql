-- conversations holds one row for each recorded conversation: the sessions
-- of one user, harness and machine that carry one conversation id, or one
-- session that carries none. id is the id of the session that was filed
-- first and never changes. claimed is sessions.conversation, which the
-- client claims, so the unique key holds the user, and two people who send
-- one id never share a row. question is the first prompt of the main agent,
-- cut to one line, and question_at its time. preview is the latest turn, as
-- in conversation_sessions. calls, denied and approvals count its tool calls
-- of session_calls, and recount says they must be read again from there.
-- idx_conversations_last carries the user and two counts, so the sums of a
-- list read the index alone and not the rows with their texts.
-- idx_conversations_user carries the machine for the same reason: a list
-- counts the machines of each user it shows.
-- conversation_sessions.conversation_id names the conversation of a session
-- and is empty until strazad files it.
-- session_calls says which records of audit_log are the tool calls of a
-- session: seq is the record's. outcome is allowed, approval or denied, and
-- empty for a record that belongs to a call and is none itself. rule is the
-- policy rule that an approval request waits on, and empty once a decision
-- answered it. session_calls_cursor is the one row of the job that follows
-- the audit log, and seq is the last record it took.
-- Nothing is filled in here. strazad files the stored sessions and reads
-- their calls in the background. See the sqlite twin.
CREATE TABLE conversations (
    id text PRIMARY KEY,
    user_id text DEFAULT ''::text NOT NULL,
    harness text DEFAULT ''::text NOT NULL,
    host text DEFAULT ''::text NOT NULL,
    folder text DEFAULT ''::text NOT NULL,
    claimed text DEFAULT ''::text NOT NULL,
    question text DEFAULT ''::text NOT NULL,
    question_at timestamptz,
    preview text DEFAULT ''::text NOT NULL,
    first_at timestamptz NOT NULL,
    last_at timestamptz NOT NULL,
    calls integer DEFAULT 0 NOT NULL,
    denied integer DEFAULT 0 NOT NULL,
    approvals integer DEFAULT 0 NOT NULL,
    recount boolean DEFAULT true NOT NULL
);
CREATE UNIQUE INDEX idx_conversations_claimed ON conversations (user_id, harness, host, claimed) WHERE claimed <> '';
CREATE INDEX idx_conversations_last ON conversations (last_at DESC, id DESC) INCLUDE (user_id, denied, approvals);
CREATE INDEX idx_conversations_user ON conversations (user_id, last_at DESC, id DESC) INCLUDE (host);
CREATE INDEX idx_conversations_host ON conversations (host, last_at DESC, id DESC);
CREATE INDEX idx_conversations_folder ON conversations (folder, last_at DESC, id DESC);
CREATE INDEX idx_conversations_denied ON conversations (last_at DESC, id DESC) WHERE denied > 0;
CREATE INDEX idx_conversations_approvals ON conversations (last_at DESC, id DESC) WHERE approvals > 0;
CREATE INDEX idx_conversations_recount ON conversations (id) WHERE recount;

ALTER TABLE conversation_sessions ADD COLUMN conversation_id text DEFAULT ''::text NOT NULL;
CREATE INDEX idx_conversation_sessions_conversation ON conversation_sessions (conversation_id);
CREATE INDEX idx_conversation_sessions_unfiled ON conversation_sessions (first_at, session_id) WHERE conversation_id = '';

CREATE TABLE session_calls (
    seq bigint PRIMARY KEY,
    session_id text NOT NULL,
    at timestamptz NOT NULL,
    outcome text DEFAULT ''::text NOT NULL,
    rule text DEFAULT ''::text NOT NULL
);
CREATE INDEX idx_session_calls_session ON session_calls (session_id);
CREATE INDEX idx_session_calls_waiting ON session_calls (at) WHERE rule <> '';

CREATE TABLE session_calls_cursor (
    id integer PRIMARY KEY CHECK (id = 1),
    seq bigint NOT NULL,
    updated_at timestamptz NOT NULL
);
