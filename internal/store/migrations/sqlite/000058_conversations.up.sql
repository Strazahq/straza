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
-- their calls in the background. Every time in the three tables is
-- fixed-width text, so text order is time order.
CREATE TABLE conversations (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL DEFAULT '',
    harness TEXT NOT NULL DEFAULT '',
    host TEXT NOT NULL DEFAULT '',
    folder TEXT NOT NULL DEFAULT '',
    claimed TEXT NOT NULL DEFAULT '',
    question TEXT NOT NULL DEFAULT '',
    question_at TEXT,
    preview TEXT NOT NULL DEFAULT '',
    first_at TEXT NOT NULL,
    last_at TEXT NOT NULL,
    calls INTEGER NOT NULL DEFAULT 0,
    denied INTEGER NOT NULL DEFAULT 0,
    approvals INTEGER NOT NULL DEFAULT 0,
    recount INTEGER NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX idx_conversations_claimed ON conversations(user_id, harness, host, claimed) WHERE claimed <> '';
CREATE INDEX idx_conversations_last ON conversations(last_at DESC, id DESC, user_id, denied, approvals);
CREATE INDEX idx_conversations_user ON conversations(user_id, last_at DESC, id DESC, host);
CREATE INDEX idx_conversations_host ON conversations(host, last_at DESC, id DESC);
CREATE INDEX idx_conversations_folder ON conversations(folder, last_at DESC, id DESC);
CREATE INDEX idx_conversations_denied ON conversations(last_at DESC, id DESC) WHERE denied > 0;
CREATE INDEX idx_conversations_approvals ON conversations(last_at DESC, id DESC) WHERE approvals > 0;
CREATE INDEX idx_conversations_recount ON conversations(id) WHERE recount;

ALTER TABLE conversation_sessions ADD COLUMN conversation_id TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_conversation_sessions_conversation ON conversation_sessions(conversation_id);
CREATE INDEX idx_conversation_sessions_unfiled ON conversation_sessions(first_at, session_id) WHERE conversation_id = '';

CREATE TABLE session_calls (
    seq INTEGER PRIMARY KEY,
    session_id TEXT NOT NULL,
    at TEXT NOT NULL,
    outcome TEXT NOT NULL DEFAULT '',
    rule TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_session_calls_session ON session_calls(session_id);
CREATE INDEX idx_session_calls_waiting ON session_calls(at) WHERE rule <> '';

CREATE TABLE session_calls_cursor (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    seq INTEGER NOT NULL,
    updated_at TEXT NOT NULL
);
