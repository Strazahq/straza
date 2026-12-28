package store

import (
	"context"
	"errors"
	"time"
)

// The words of ConversationFilter.Had.
const (
	HadLive     = "live"     // a session of the conversation is active
	HadDenied   = "denied"   // a call was denied
	HadApproval = "approval" // a call needed approval
)

// ConversationFilter narrows the recorded conversations. The zero value
// keeps all of them.
type ConversationFilter struct {
	Since   time.Time // the last turn is at or after it, and so is a turn that Find finds
	UserID  string
	Kind    string // one of the UserKind words
	Sponsor string // the sponsor's username
	Swarm   string
	None    string // "sponsor", "swarm" or "sponsor,swarm": the agents and services without them
	Harness string
	Host    string
	Folder  string
	Had     string // one of the Had words
	Name    string // a text in the username, whatever its case
	Display bool   // Name may stand in the display name instead
}

// Conversation is one recorded conversation: the sessions of one user,
// harness and machine that carry one conversation id, or one session that
// carries none.
type Conversation struct {
	ID       string // the id of the session that was filed first
	UserID   string
	Username string
	Kind     string // one of the UserKind words
	Sponsor  string
	Swarm    string
	Harness  string
	Host     string
	Folder   string
	Question string // the first prompt of the main agent, cut; "" when its text is not known
	Preview  string // the latest turn, cut
	FirstAt  time.Time
	LastAt   time.Time
	Live     bool
	// Calls counts the tool calls, Denied those that were denied and
	// Approvals those that needed approval.
	Calls, Denied, Approvals int
}

// ConversationSession is one session of a conversation.
type ConversationSession struct {
	ID      string
	FirstAt time.Time
	LastAt  time.Time
	Turns   int
}

// ConversationHit is a conversation with its newest turn that matches a
// search.
type ConversationHit struct {
	Conversation
	Turn ConversationTurn
}

// HadCounts says how many rows of a list each Had word would leave.
type HadCounts struct{ All, Live, Denied, Approval int }

// ConversationUser is one user with their conversations under a filter,
// summed. Host is the machine of the newest one, Hosts how many machines
// they ran on, and Latest the question of the newest one, or its preview
// when the question is not known.
type ConversationUser struct {
	UserID, Username, Kind, Sponsor, Swarm string
	Host                                   string
	Hosts                                  int
	Latest                                 string
	Conversations, Denied, Approvals       int
	LastAt                                 time.Time
	Live                                   bool
}

// UserCursor is the place a page of Users continues after: the sort value
// of its last row, that row's LastAt and its user id. Value is the username
// or the sponsor as the row holds it, a count in decimal digits, and for the
// sort last LastAt in RFC3339Nano.
type UserCursor struct {
	Value  string
	LastAt time.Time
	ID     string
}

// ConversationGroup sums the conversations of the users that share a
// sponsor or a swarm. Live counts the users with a live conversation. Name
// is empty for the users that have none, one group for each Kind.
type ConversationGroup struct {
	Name, Kind                                    string
	Users, Live, Conversations, Denied, Approvals int
}

// ValueCount is one value of a field with the conversations that hold it.
type ValueCount struct {
	Value string
	Count int
}

// ConversationListRepo reads the recorded conversations. Every list comes
// from the conversations table and never from the turns or the calls,
// except Find, which reads the turns.
type ConversationListRepo interface {
	// File gives up to limit recorded sessions that belong to no
	// conversation yet their conversation, the oldest first, and answers
	// how many it filed. A session recorded before migration 58, or by an
	// older replica, waits for it.
	File(ctx context.Context, limit int) (int, error)
	// OldestTurn answers the time of the oldest recorded turn, and false
	// when nothing is recorded.
	OldestTurn(ctx context.Context) (time.Time, bool, error)
	// Page answers up to limit conversations under f, the newest activity
	// first, or the oldest first when asc is set, after the row c names,
	// whose Value is that row's LastAt in RFC3339Nano.
	Page(ctx context.Context, f ConversationFilter, asc bool, c Cursor, limit int) ([]Conversation, error)
	// Counts answers the counts of Page's list, with f.Had ignored.
	Counts(ctx context.Context, f ConversationFilter) (HadCounts, error)
	// Find answers up to limit conversations under f with a turn that
	// matches q, the newest hit first and each conversation once, and the
	// cursor of the next page, whose ID is empty on the last one. Only the
	// text and the hash of q count. A page also ends after 20 matching turns
	// for each conversation asked for, and a conversation can come again on a
	// later page with an older turn. A search by text ends its page after 10
	// seconds too, so a page can hold few conversations, or none, and still
	// name a next one.
	Find(ctx context.Context, f ConversationFilter, q ConversationSearch, c Cursor, limit int) ([]ConversationHit, Cursor, error)
	// Users answers up to limit users with a conversation under f, in the
	// order srt names: last, name, sponsor, conversations, denied or
	// approvals. Ties go to the newest activity, then to the higher id.
	Users(ctx context.Context, f ConversationFilter, srt Sort, c UserCursor, limit int) ([]ConversationUser, error)
	// UserCounts answers the counts of Users' list, with f.Had ignored, and
	// how many conversations the users that f.Had keeps have under f.
	UserCounts(ctx context.Context, f ConversationFilter) (HadCounts, int, error)
	// Groups sums the users under f by "sponsor" or "swarm", the most
	// conversations first, and answers how many groups there are.
	Groups(ctx context.Context, f ConversationFilter, by string, limit int) ([]ConversationGroup, int, error)
	// Values answers the values of field (sponsor, swarm, harness, host or
	// folder) that hold find under f, whose own filter on field is ignored,
	// the most conversations first, and how many there are.
	Values(ctx context.Context, f ConversationFilter, field, find string, limit int) ([]ValueCount, int, error)
	// Get answers the conversation with the id, or the one that the session
	// with the id belongs to, with its sessions, the oldest first.
	Get(ctx context.Context, id string) (Conversation, []ConversationSession, error)
	// Turns answers up to limit turns of a conversation after the turn c
	// names, the oldest first, the cursor of the next page, whose ID is
	// empty on the last one, and the time of the first turn after the page.
	// A page ends early once it holds ConversationPageBytes of text.
	Turns(ctx context.Context, conversationID string, c Cursor, limit int) ([]ConversationTurn, Cursor, time.Time, error)
}

// ConversationPageBytes is how much inline text one page of Turns holds.
const ConversationPageBytes = 8 << 20

// ErrCallCursorMoved is Apply's answer when the cursor of the calls is
// missing or not at the seq the page starts from. Apply wrote nothing.
var ErrCallCursorMoved = errors.New("store: the cursor of the session calls is not at the seq the page starts from")

// The outcomes of a session call, and the empty one of a record that
// belongs to a call and is none itself.
const (
	CallAllowed  = "allowed"
	CallApproval = "approval"
	CallDenied   = "denied"
)

// SessionCall is one audit record of a tool call: the decision, or the
// request or the resolution of its approval.
type SessionCall struct {
	Seq       int64
	SessionID string
	At        time.Time
	Outcome   string
	// Rule is the policy rule an approval request waits on, and empty once a
	// decision answered it and on every other record.
	Rule string
}

// SessionCallRepo keeps which audit records are the tool calls of a
// session. One job writes it, in the order of the audit log.
type SessionCallRepo interface {
	// Cursor answers the seq of the last record that Apply took, and false
	// when there is no cursor.
	Cursor(ctx context.Context) (int64, bool, error)
	// Start writes the cursor at seq when there is none.
	Start(ctx context.Context, seq int64) error
	// Stop removes the cursor.
	Stop(ctx context.Context) error
	// Stored answers the seqs after after and up to to that a call is
	// stored under, in chain order.
	Stored(ctx context.Context, after, to int64) ([]int64, error)
	// Waiting answers the approval requests made at or after since that no
	// decision answered yet, in chain order.
	Waiting(ctx context.Context, since time.Time) ([]SessionCall, error)
	// Apply stores a page of the audit log: calls, and the stored requests
	// that the page answered, by seq. It moves the cursor from from to to
	// and the counts of the conversations in the same transaction, and
	// answers ErrCallCursorMoved when another replica took the page.
	Apply(ctx context.Context, from, to int64, calls []SessionCall, answered []int64) error
	// Recount reads the counts of up to limit conversations that wait for
	// it again from the stored calls, and answers how many it did. One that
	// another transaction is changing waits for the next call. Without a
	// cursor it does nothing.
	Recount(ctx context.Context, limit int) (int, error)
	// Records answers up to limit audit records of a conversation's calls
	// with a seq after after, made from from on and before to, in chain
	// order, each with the time its call is stored under. A zero time is no
	// bound. It ends early as every audit read does once it holds
	// AuditPageBytes.
	Records(ctx context.Context, conversationID string, from, to time.Time, after int64, limit int) ([]AuditRecord, error)
	// Prune deletes the calls whose record was chained before the time and
	// asks for a recount of their conversations. It answers how many it
	// deleted.
	Prune(ctx context.Context, before time.Time) (int64, error)
}
