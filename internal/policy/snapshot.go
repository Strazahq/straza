package policy

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/fxamacker/cbor/v2"
)

// SnapshotFormat is the on-wire snapshot schema version. It changes only
// through the spec process, when the compiled shape changes.
const SnapshotFormat = 1

// Snapshot is the distributable, signed policy bundle. It is
// content-addressed by the hash of its signed bytes and carries everything a
// PDP needs to build an Engine offline. The DB is never on the decision path.
type Snapshot struct {
	Format       int      `cbor:"format"`
	Documents    [][]byte `cbor:"documents"`    // canonical YAML of each active set
	LocalDefault string   `cbor:"localDefault"` // profile default for local tools
	MaxAgeSecs   int64    `cbor:"maxAgeSecs"`   // offline grace bound
	CreatedUnix  int64    `cbor:"createdUnix"`
	// ToolNames is nil for a snapshot that carries no table, and only nil
	// leaves the field out of the bytes: omitempty never drops a type that
	// encodes itself.
	ToolNames ToolNames `cbor:"toolNames,omitzero"`
}

// SignedSnapshot wraps a CBOR-encoded Snapshot with an ed25519 signature.
type SignedSnapshot struct {
	Format    int    `cbor:"format"`
	Payload   []byte `cbor:"payload"` // CBOR(Snapshot)
	KeyID     string `cbor:"keyId"`
	Signature []byte `cbor:"sig"`
}

// CompileInput is the compiler's input: the active PolicySet documents (raw
// YAML) plus profile context.
type CompileInput struct {
	Documents    [][]byte
	LocalDefault string
	MaxAge       int64 // seconds; snapshot embeds it as the grace bound
	CreatedUnix  int64 // pass in (Date.now is unavailable in some contexts)
	ToolNames    ToolNames
}

// Compile validates every document, canonicalizes them (sorted, re-encoded),
// and returns the unsigned Snapshot. Validation failure aborts the compile:
// a snapshot never contains an unparseable set, and never a table of tool
// names with an entry that a client must drop.
func Compile(in CompileInput) (Snapshot, error) {
	if in.LocalDefault != EffectAllow && in.LocalDefault != EffectDeny {
		return Snapshot{}, fmt.Errorf("policy: compile: localDefault must be allow or deny, got %q", in.LocalDefault)
	}
	type named struct {
		name string
		raw  []byte
	}
	docs := make([]named, 0, len(in.Documents))
	seen := map[string]bool{}
	for i, raw := range in.Documents {
		doc, err := Parse(raw)
		if err != nil {
			return Snapshot{}, fmt.Errorf("policy: compile document %d: %w", i, err)
		}
		if seen[doc.Metadata.Name] {
			return Snapshot{}, fmt.Errorf("policy: compile: duplicate PolicySet name %q", doc.Metadata.Name)
		}
		seen[doc.Metadata.Name] = true
		docs = append(docs, named{name: doc.Metadata.Name, raw: raw})
	}
	// Deterministic order by set name: identical inputs → identical bytes →
	// identical content hash.
	sort.Slice(docs, func(i, j int) bool { return docs[i].name < docs[j].name })
	ordered := make([][]byte, len(docs))
	for i := range docs {
		ordered[i] = docs[i].raw
	}
	names, err := compileToolNames(in.ToolNames)
	if err != nil {
		return Snapshot{}, fmt.Errorf("policy: compile: %w", err)
	}
	return Snapshot{
		Format:       SnapshotFormat,
		Documents:    ordered,
		LocalDefault: in.LocalDefault,
		MaxAgeSecs:   in.MaxAge,
		CreatedUnix:  in.CreatedUnix,
		ToolNames:    names,
	}, nil
}

// The bounds of a snapshot's table of tool names: maxToolNames names over
// every harness, each of at most maxToolNameBytes bytes.
const (
	maxToolNames     = 512
	maxToolNameBytes = 256
)

// localKinds are the kinds a harness's own tool can be read as. mcp.call is
// told by the tool's name and other is what an unknown name is.
var localKinds = map[string]bool{
	ToolShellExec: true, ToolFileRead: true, ToolFileWrite: true,
	ToolFileEdit: true, ToolNetFetch: true, ToolTaskSpawn: true,
}

// ToolNames is the table of harness tool names a snapshot carries, by
// harness name. A client reads it for a tool its own table does not know
// (spec/hook-profile).
type ToolNames map[string]HarnessToolNames

// HarnessToolNames is the table of one harness: the canonical kind of each
// of its own tool names, and the input keys of the names whose keys differ
// from their kind's.
type HarnessToolNames struct {
	Kinds  map[string]string        `cbor:"kinds"`
	Inputs map[string]ToolInputKeys `cbor:"inputs,omitempty"`
}

// ToolInputKeys names the keys of a tool's input that carry its command and
// its paths, each list in the order they are tried. An entry with neither
// says that the tool names no command and no path.
type ToolInputKeys struct {
	Command []string `cbor:"command,omitempty"`
	Paths   []string `cbor:"paths,omitempty"`
}

// toolNamesMode sorts map keys by their encoded bytes. The snapshot id is a
// hash of the payload, so equal tables must give equal bytes. Only the
// table is encoded in it, because it would reorder the payload's own fields
// and so change the bytes of a snapshot without a table.
var toolNamesMode = func() cbor.EncMode {
	mode, err := cbor.EncOptions{Sort: cbor.SortBytewiseLexical}.EncMode()
	if err != nil {
		panic(err)
	}
	return mode
}()

// MarshalCBOR encodes t with its keys in one fixed order.
func (t ToolNames) MarshalCBOR() ([]byte, error) {
	return toolNamesMode.Marshal(map[string]HarnessToolNames(t))
}

// UnmarshalCBOR decodes the table a snapshot carries and drops every entry
// it cannot use, because a table a newer strazad wrote must never cost the
// policy beside it. It answers no error. An entry whose input keys do not
// decode goes with its kind, since the kind alone would hide the call's
// command and paths from the rules. A table of more than maxToolNames names
// is dropped whole.
func (t *ToolNames) UnmarshalCBOR(data []byte) error {
	*t = nil
	var harnesses map[string]cbor.RawMessage
	if cbor.Unmarshal(data, &harnesses) != nil {
		return nil
	}
	out, total := ToolNames{}, 0
	for harness, raw := range harnesses {
		var table struct {
			Kinds  map[string]cbor.RawMessage `cbor:"kinds"`
			Inputs map[string]cbor.RawMessage `cbor:"inputs"`
		}
		if harness == "" || cbor.Unmarshal(raw, &table) != nil {
			continue
		}
		if total += len(table.Kinds); total > maxToolNames {
			return nil
		}
		h := HarnessToolNames{Kinds: map[string]string{}}
		for name, rawKind := range table.Kinds {
			var kind string
			if cbor.Unmarshal(rawKind, &kind) != nil || checkToolName(name, kind) != nil {
				continue
			}
			if rawKeys, ok := table.Inputs[name]; ok {
				var keys ToolInputKeys
				if cbor.Unmarshal(rawKeys, &keys) != nil {
					continue
				}
				if h.Inputs == nil {
					h.Inputs = map[string]ToolInputKeys{}
				}
				h.Inputs[name] = keys
			}
			h.Kinds[name] = kind
		}
		if len(h.Kinds) > 0 {
			out[harness] = h
		}
	}
	if len(out) > 0 {
		*t = out
	}
	return nil
}

// checkToolName refuses a name and kind that a table must not hold. A name
// with the prefix of an MCP tool is refused, because such a call is an
// mcp.call whatever a table says.
func checkToolName(name, kind string) error {
	switch {
	case name == "":
		return errors.New("the table of harness tool names holds an empty name")
	case len(name) > maxToolNameBytes:
		return fmt.Errorf("the harness tool name %.40q... has %d bytes, and the most is %d", name, len(name), maxToolNameBytes)
	case strings.HasPrefix(name, "mcp__"):
		return fmt.Errorf("the harness tool name %q starts with mcp__, which only an MCP tool's name does", name)
	case !localKinds[kind]:
		return fmt.Errorf("the harness tool %s has the kind %q, which is not a kind of a local tool", name, kind)
	}
	return nil
}

// compileToolNames answers in without the harnesses that have no names, nil
// when nothing is left, or the refusal of the first entry a client would
// have to drop.
func compileToolNames(in ToolNames) (ToolNames, error) {
	var out ToolNames
	total := 0
	for harness, table := range in {
		for name, kind := range table.Kinds {
			if err := checkToolName(name, kind); err != nil {
				return nil, err
			}
		}
		for name := range table.Inputs {
			if _, ok := table.Kinds[name]; !ok {
				return nil, fmt.Errorf("the table of harness tool names has input keys for %q, which has no kind", name)
			}
		}
		if len(table.Kinds) == 0 {
			continue
		}
		if harness == "" {
			return nil, errors.New("the table of harness tool names holds an empty harness name")
		}
		if total += len(table.Kinds); total > maxToolNames {
			return nil, fmt.Errorf("the table of harness tool names holds more than %d names, the most a snapshot carries", maxToolNames)
		}
		if out == nil {
			out = ToolNames{}
		}
		out[harness] = table
	}
	return out, nil
}

// Sign CBOR-encodes and ed25519-signs the snapshot, returning the wire bytes
// and the content id (hex sha256 of those bytes).
func (s Snapshot) Sign(keyID string, priv ed25519.PrivateKey) (signed []byte, id string, err error) {
	payload, err := cbor.Marshal(s)
	if err != nil {
		return nil, "", fmt.Errorf("policy: encode snapshot: %w", err)
	}
	sig := ed25519.Sign(priv, payload)
	ss := SignedSnapshot{Format: SnapshotFormat, Payload: payload, KeyID: keyID, Signature: sig}
	signed, err = cbor.Marshal(ss)
	if err != nil {
		return nil, "", fmt.Errorf("policy: encode signed snapshot: %w", err)
	}
	sum := sha256.Sum256(signed)
	return signed, hex.EncodeToString(sum[:]), nil
}

// KeyLookup returns the ed25519 public key for a key id, or false if unknown.
type KeyLookup func(keyID string) (ed25519.PublicKey, bool)

// OpenSnapshot verifies signed snapshot bytes against the keys from lookup,
// checks the content id, and returns a ready Engine plus the decoded
// Snapshot. Verification failure ⇒ error, and callers fail closed.
func OpenSnapshot(signed []byte, wantID string, lookup KeyLookup) (*Engine, Snapshot, error) {
	sum := sha256.Sum256(signed)
	if got := hex.EncodeToString(sum[:]); wantID != "" && got != wantID {
		return nil, Snapshot{}, fmt.Errorf("policy: snapshot id mismatch: got %s want %s", got, wantID)
	}
	var ss SignedSnapshot
	if err := cbor.Unmarshal(signed, &ss); err != nil {
		return nil, Snapshot{}, fmt.Errorf("policy: decode signed snapshot: %w", err)
	}
	pub, ok := lookup(ss.KeyID)
	if !ok {
		return nil, Snapshot{}, fmt.Errorf("policy: unknown snapshot signing key %q", ss.KeyID)
	}
	if !ed25519.Verify(pub, ss.Payload, ss.Signature) {
		return nil, Snapshot{}, fmt.Errorf("policy: snapshot signature invalid (tampered or wrong key)")
	}
	var snap Snapshot
	if err := cbor.Unmarshal(ss.Payload, &snap); err != nil {
		return nil, Snapshot{}, fmt.Errorf("policy: decode snapshot payload: %w", err)
	}
	eng, err := snap.Engine()
	if err != nil {
		return nil, Snapshot{}, err
	}
	return eng, snap, nil
}

// Engine builds an evaluator from a decoded (already-trusted) snapshot.
func (s Snapshot) Engine() (*Engine, error) {
	docs := make([]Document, 0, len(s.Documents))
	for i, raw := range s.Documents {
		doc, err := Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("policy: snapshot document %d: %w", i, err)
		}
		docs = append(docs, doc)
	}
	def := s.LocalDefault
	if def == "" {
		def = EffectAllow
	}
	return NewEngine(docs, def)
}
