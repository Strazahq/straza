package ctl

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ConversationTurn is one captured prompt/reply (conversation capture).
type ConversationTurn struct {
	At          time.Time `json:"at"`
	Kind        string    `json:"kind"`
	Mode        string    `json:"mode"`
	Content     string    `json:"content"`
	Truncated   bool      `json:"truncated"`
	ContentHash string    `json:"content_hash"`
	SessionID   string    `json:"session_id,omitempty"`
	UserID      string    `json:"user_id,omitempty"`
	Username    string    `json:"username,omitempty"`
	// AgentType is the class of the subagent the turn belongs to and AgentID
	// its own id, both empty for the main agent. AnswerAt is the byte offset
	// in Content at which a reply's final answer begins, 0 when not split.
	AgentType string `json:"agent_type,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`
	AnswerAt  int    `json:"answer_at,omitempty"`
}

// SessionTranscript is one session's captured conversation, in order. More
// says that the session has turns past the ones the server answered.
type SessionTranscript struct {
	SessionID string             `json:"session_id"`
	Username  string             `json:"username"`
	Turns     []ConversationTurn `json:"turns"`
	More      bool               `json:"more"`
}

// SessionTranscript fetches a session's transcript.
func (c *Client) SessionTranscript(ctx context.Context, id string) (SessionTranscript, error) {
	var out SessionTranscript
	return out, c.Do(ctx, http.MethodGet, "/v1/admin/sessions/"+url.PathEscape(id)+"/transcript", nil, &out)
}

// SearchTranscripts runs the leak hunt: substring and/or full-content hash.
func (c *Client) SearchTranscripts(ctx context.Context, q, hash, user string, limit int) ([]ConversationTurn, error) {
	params := url.Values{}
	if q != "" {
		params.Set("q", q)
	}
	if hash != "" {
		params.Set("hash", hash)
	}
	if user != "" {
		params.Set("user", user)
	}
	if limit > 0 {
		params.Set("limit", strconv.Itoa(limit))
	}
	var out []ConversationTurn
	return out, c.Do(ctx, http.MethodGet, "/v1/admin/transcripts/search?"+params.Encode(), nil, &out)
}

// RecordedTextStore answers where the server keeps recorded text: inline for
// its database, s3, or "" from a server that does not say. It takes the scope
// config:read, which a caller who may search the text can lack.
func (c *Client) RecordedTextStore(ctx context.Context) (string, error) {
	var out struct {
		Capture struct {
			BodyStore string `json:"body_store"`
		} `json:"capture"`
	}
	err := c.Do(ctx, http.MethodGet, "/v1/admin/config", nil, &out)
	return out.Capture.BodyStore, err
}

// AttestationHash is the admin API expected-measurement representation
// (the registry at /v1/admin/attestation-hashes).
type AttestationHash struct {
	ID        string    `json:"id,omitempty"`
	Artifact  string    `json:"artifact"`
	Harness   string    `json:"harness,omitempty"`
	Platform  string    `json:"platform,omitempty"`
	Hash      string    `json:"hash"`
	Note      string    `json:"note,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
}

// AttestationHashes lists the expected-hash registry.
func (c *Client) AttestationHashes(ctx context.Context) ([]AttestationHash, error) {
	var out []AttestationHash
	return out, c.Do(ctx, http.MethodGet, "/v1/admin/attestation-hashes", nil, &out)
}

// AddAttestationHash registers an expected measurement.
func (c *Client) AddAttestationHash(ctx context.Context, h AttestationHash) (AttestationHash, error) {
	var out AttestationHash
	return out, c.Do(ctx, http.MethodPost, "/v1/admin/attestation-hashes", h, &out)
}

// RemoveAttestationHash removes a measurement from the registry.
func (c *Client) RemoveAttestationHash(ctx context.Context, id string) error {
	return c.Do(ctx, http.MethodDelete, "/v1/admin/attestation-hashes/"+url.PathEscape(id), nil, nil)
}
