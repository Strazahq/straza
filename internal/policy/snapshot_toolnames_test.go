package policy

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/fxamacker/cbor/v2"
)

// snapshotBeforeToolNames is the payload struct of a client that knows no
// toolNames field: its field names and order are the wire format such a
// client was built with.
type snapshotBeforeToolNames struct {
	Format       int      `cbor:"format"`
	Documents    [][]byte `cbor:"documents"`
	LocalDefault string   `cbor:"localDefault"`
	MaxAgeSecs   int64    `cbor:"maxAgeSecs"`
	CreatedUnix  int64    `cbor:"createdUnix"`
}

// codexNames is a small table with every shape an entry has: a name with
// its kind's keys, one with its own command key, one with its own path key
// and one with no keys at all.
func codexNames() ToolNames {
	return ToolNames{
		"codex": {
			Kinds: map[string]string{"Bash": ToolShellExec, "write_stdin": ToolShellExec, "webrun": ToolNetFetch, "view_image": ToolFileRead},
			Inputs: map[string]ToolInputKeys{
				"write_stdin": {Command: []string{"chars"}},
				"view_image":  {Paths: []string{"path", "file"}},
				"webrun":      {},
			},
		},
		"gemini": {Kinds: map[string]string{"invoke_agent": ToolTaskSpawn}},
	}
}

// compileNames compiles one set with names.
func compileNames(t *testing.T, names ToolNames) Snapshot {
	t.Helper()
	snap, err := Compile(CompileInput{Documents: [][]byte{[]byte(named("set-a"))}, LocalDefault: EffectDeny,
		MaxAge: 900, CreatedUnix: 1700000000, ToolNames: names})
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return snap
}

// signPayload signs payload as Sign does and answers the envelope and the
// lookup that verifies it.
func signPayload(t *testing.T, payload []byte) ([]byte, KeyLookup) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := cbor.Marshal(SignedSnapshot{Format: SnapshotFormat, Payload: payload, KeyID: "k1", Signature: ed25519.Sign(priv, payload)})
	if err != nil {
		t.Fatal(err)
	}
	return signed, func(string) (ed25519.PublicKey, bool) { return pub, true }
}

// TestSnapshotWithoutToolNamesKeepsItsBytes pins that the field costs a
// snapshot nothing until it is used: without a table, with an empty one and
// with a harness that has no names, the payload is byte for byte what a
// release before the field wrote, and the format stays 1.
func TestSnapshotWithoutToolNamesKeepsItsBytes(t *testing.T) {
	doc := []byte(named("set-a"))
	want, err := cbor.Marshal(snapshotBeforeToolNames{Format: 1, Documents: [][]byte{doc}, LocalDefault: EffectDeny, MaxAgeSecs: 900, CreatedUnix: 1700000000})
	if err != nil {
		t.Fatal(err)
	}
	for name, names := range map[string]ToolNames{
		"no table": nil, "an empty table": {}, "a harness with no names": {"codex": {}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := cbor.Marshal(compileNames(t, names))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("payload %x, want the bytes before the field %x", got, want)
			}
		})
	}
}

// TestSnapshotToolNamesRoundTrip pins that the table a snapshot was
// compiled with is the one OpenSnapshot answers, a name with an empty
// input entry included, because that entry says the name has no keys while
// a missing one says it has its kind's.
func TestSnapshotToolNamesRoundTrip(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	signed, id, err := compileNames(t, codexNames()).Sign("k1", priv)
	if err != nil {
		t.Fatal(err)
	}
	eng, snap, err := OpenSnapshot(signed, id, func(string) (ed25519.PublicKey, bool) { return pub, true })
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(snap.ToolNames, codexNames()) {
		t.Errorf("opened table %v, want %v", snap.ToolNames, codexNames())
	}
	if _, own := snap.ToolNames["codex"].Inputs["webrun"]; !own {
		t.Error("webrun lost its empty input entry, so it would be read with the keys of net.fetch")
	}
	if snap.Format != 1 {
		t.Errorf("format %d, want 1", snap.Format)
	}
	if d := eng.Evaluate(Event{Kind: EventToolPre, Tool: ToolShellExec, Command: "rm -rf /"}, Subject{User: "x"}); d.Effect != EffectDeny || d.RuleID != "block-rm" {
		t.Errorf("the policy beside the table decided %+v, want the rule's deny", d)
	}
}

// TestSnapshotToolNamesOrder pins that equal tables give equal bytes. The
// snapshot id is a hash of them, and Go walks a map in a different order
// each time, so the encoder sorts the keys.
func TestSnapshotToolNamesOrder(t *testing.T) {
	names := func(backwards bool) ToolNames {
		kinds := map[string]string{}
		inputs := map[string]ToolInputKeys{}
		for i := range 200 {
			if backwards {
				i = 199 - i
			}
			kinds[fmt.Sprintf("tool_%d", i)] = ToolFileRead
			inputs[fmt.Sprintf("tool_%d", i)] = ToolInputKeys{Paths: []string{"b", "a"}}
		}
		out := ToolNames{}
		for _, h := range []string{"codex", "claude-code", "gemini"} {
			out[h] = HarnessToolNames{Kinds: map[string]string{h: ToolFileRead}, Inputs: map[string]ToolInputKeys{}}
		}
		out["codex"] = HarnessToolNames{Kinds: kinds, Inputs: inputs}
		return out
	}
	want, err := cbor.Marshal(compileNames(t, names(false)))
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		got, err := cbor.Marshal(compileNames(t, names(true)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatal("two compiles of one table gave different bytes, so the same policy would get two snapshot ids")
		}
	}
	// The order is the bytewise order of the encoded keys, so a second
	// implementation can produce it: the shorter name comes first.
	if a, b := bytes.Index(want, []byte("ftool_9")), bytes.Index(want, []byte("gtool_10")); a < 0 || b < 0 || a > b {
		t.Errorf("tool_9 at %d and tool_10 at %d, want the shorter key first", a, b)
	}
}

// manyNames is n names of one harness.
func manyNames(n int) map[string]string {
	out := make(map[string]string, n)
	for i := range n {
		out[fmt.Sprintf("tool_%d", i)] = ToolFileRead
	}
	return out
}

// TestCompileRefusesToolNames pins every table Compile refuses, each at its
// limit and one past it, so that strazad never signs a table a client must
// drop.
func TestCompileRefusesToolNames(t *testing.T) {
	one := func(name, kind string) ToolNames {
		return ToolNames{"codex": {Kinds: map[string]string{name: kind}}}
	}
	rows := []struct {
		name  string
		names ToolNames
		want  string // a part of the refusal, empty when the table compiles
	}{
		{"every local kind", ToolNames{"codex": {Kinds: map[string]string{"a": ToolShellExec, "b": ToolFileRead, "c": ToolFileWrite,
			"d": ToolFileEdit, "e": ToolNetFetch, "f": ToolTaskSpawn}}}, ""},
		{"the kind mcp.call", one("x", ToolMCPCall), `"mcp.call"`},
		{"the kind other", one("x", ToolOther), `"other"`},
		{"an unknown kind", one("x", "shell.run"), `"shell.run"`},
		{"an empty kind", one("x", ""), `""`},
		{"an empty name", one("", ToolShellExec), "empty name"},
		{"an MCP name", one("mcp__docs__read", ToolFileRead), "mcp__"},
		{"a name of 256 bytes", one(strings.Repeat("a", 256), ToolFileRead), ""},
		{"a name of 257 bytes", one(strings.Repeat("a", 257), ToolFileRead), "256"},
		{"512 names", ToolNames{"codex": {Kinds: manyNames(500)}, "gemini": {Kinds: manyNames(12)}}, ""},
		{"513 names over two harnesses", ToolNames{"codex": {Kinds: manyNames(500)}, "gemini": {Kinds: manyNames(13)}}, "512"},
		{"an empty harness name", ToolNames{"": {Kinds: map[string]string{"x": ToolFileRead}}}, "harness"},
		{"input keys of a name with no kind", ToolNames{"codex": {Kinds: map[string]string{"x": ToolFileRead},
			Inputs: map[string]ToolInputKeys{"y": {Command: []string{"chars"}}}}}, `"y"`},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, err := Compile(CompileInput{LocalDefault: EffectDeny, ToolNames: row.names})
			switch {
			case row.want == "" && err != nil:
				t.Errorf("Compile refused the table: %v", err)
			case row.want != "" && (err == nil || !strings.Contains(err.Error(), row.want)):
				t.Errorf("Compile answered %v, want a refusal that names %s", err, row.want)
			}
		})
	}
}

// TestOpenSnapshotIgnoresBadToolNames pins that a table never costs the
// policy beside it: whatever the field holds, the snapshot opens and its
// rules decide, a bad entry is dropped whole and the good ones beside it
// are kept. An entry whose input keys do not decode is dropped with its
// kind, because its kind alone would hide the command from the rules.
func TestOpenSnapshotIgnoresBadToolNames(t *testing.T) {
	good := map[string]any{"kinds": map[string]any{"write_stdin": ToolShellExec}, "inputs": map[string]any{"write_stdin": map[string]any{"command": []string{"chars"}}}}
	kept := ToolNames{"codex": {Kinds: map[string]string{"write_stdin": ToolShellExec}, Inputs: map[string]ToolInputKeys{"write_stdin": {Command: []string{"chars"}}}}}
	// with is the good table of codex with one more name in kinds, and in
	// inputs unless input is nil.
	with := func(name string, kind, input any) map[string]any {
		kinds := map[string]any{"write_stdin": ToolShellExec, name: kind}
		inputs := map[string]any{"write_stdin": map[string]any{"command": []string{"chars"}}}
		if input != nil {
			inputs[name] = input
		}
		return map[string]any{"codex": map[string]any{"kinds": kinds, "inputs": inputs}}
	}
	long := map[string]any{}
	for name, kind := range manyNames(513) {
		long[name] = kind
	}
	rows := []struct {
		name  string
		field any
		want  ToolNames
	}{
		{"the good table", map[string]any{"codex": good}, kept},
		{"a text", "codex", nil},
		{"a number", 7, nil},
		{"a list", []int{1, 2}, nil},
		{"null", nil, nil},
		{"a harness that is a list", map[string]any{"codex": good, "gemini": []int{1}}, kept},
		{"a harness with no kinds", map[string]any{"codex": good, "gemini": map[string]any{"inputs": map[string]any{}}}, kept},
		{"kinds that are a list", map[string]any{"codex": good, "gemini": map[string]any{"kinds": []int{1}}}, kept},
		{"inputs that are a list", map[string]any{"codex": good, "gemini": map[string]any{"kinds": map[string]any{"x": ToolFileRead}, "inputs": []int{1}}}, kept},
		{"an empty harness name", map[string]any{"codex": good, "": good}, kept},
		{"an unknown kind", with("x", "shell.run", nil), kept},
		{"the kind mcp.call", with("x", ToolMCPCall, nil), kept},
		{"the kind other", with("x", ToolOther, nil), kept},
		{"a kind that is a number", with("x", 7, nil), kept},
		{"an empty name", with("", ToolFileRead, nil), kept},
		{"an MCP name", with("mcp__docs__read", ToolFileRead, nil), kept},
		{"a name of 257 bytes", with(strings.Repeat("a", 257), ToolFileRead, nil), kept},
		{"input keys that are a text", with("x", ToolShellExec, "chars"), kept},
		{"a command key that is a number", with("x", ToolShellExec, map[string]any{"command": []int{7}}), kept},
		{"513 names", map[string]any{"codex": map[string]any{"kinds": long}}, nil},
		{"input keys of a name with no kind", map[string]any{"codex": map[string]any{"kinds": good["kinds"],
			"inputs": map[string]any{"write_stdin": map[string]any{"command": []string{"chars"}}, "y": map[string]any{"command": []string{"z"}}}}}, kept},
		{"a field this release does not know beside kinds", map[string]any{"codex": map[string]any{"kinds": good["kinds"], "inputs": good["inputs"], "notes": 1}}, kept},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			payload, err := cbor.Marshal(map[string]any{"format": 1, "documents": [][]byte{[]byte(named("set-a"))}, "localDefault": EffectDeny,
				"maxAgeSecs": 900, "createdUnix": 1700000000, "toolNames": row.field})
			if err != nil {
				t.Fatal(err)
			}
			signed, lookup := signPayload(t, payload)
			eng, snap, err := OpenSnapshot(signed, "", lookup)
			if err != nil {
				t.Fatalf("OpenSnapshot refused the policy for its table: %v", err)
			}
			if !reflect.DeepEqual(snap.ToolNames, row.want) {
				t.Errorf("table %v, want %v", snap.ToolNames, row.want)
			}
			if snap.MaxAgeSecs != 900 || snap.CreatedUnix != 1700000000 || snap.LocalDefault != EffectDeny {
				t.Errorf("the fields beside the table decoded to %+v", snap)
			}
			if d := eng.Evaluate(Event{Kind: EventToolPre, Tool: ToolShellExec, Command: "rm -rf /"}, Subject{User: "x"}); d.RuleID != "block-rm" {
				t.Errorf("the policy beside the table decided %+v, want the rule's deny", d)
			}
		})
	}
}

// TestOlderClientIgnoresToolNames pins the additive half: a client built
// before the field decodes a snapshot that carries it, verifies the same
// signature and reads the same policy.
func TestOlderClientIgnoresToolNames(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	signed, _, err := compileNames(t, codexNames()).Sign("k1", priv)
	if err != nil {
		t.Fatal(err)
	}
	var env SignedSnapshot
	if err := cbor.Unmarshal(signed, &env); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(env.Payload, []byte("toolNames")) {
		t.Fatal("the payload carries no toolNames, so this test proves nothing")
	}
	if !ed25519.Verify(pub, env.Payload, env.Signature) {
		t.Error("the signature does not verify")
	}
	var old snapshotBeforeToolNames
	if err := cbor.Unmarshal(env.Payload, &old); err != nil {
		t.Fatalf("a client before the field cannot decode the payload: %v", err)
	}
	want := snapshotBeforeToolNames{Format: 1, Documents: [][]byte{[]byte(named("set-a"))}, LocalDefault: EffectDeny, MaxAgeSecs: 900, CreatedUnix: 1700000000}
	if !reflect.DeepEqual(old, want) {
		t.Errorf("a client before the field decoded %+v, want %+v", old, want)
	}
}
