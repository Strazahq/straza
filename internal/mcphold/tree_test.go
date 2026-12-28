package mcphold

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

func decode(body string) (jsonrpc.Message, error) { return jsonrpc.DecodeMessage([]byte(body)) }

func encode(t *testing.T, msg jsonrpc.Message) string {
	t.Helper()
	raw, err := jsonrpc.EncodeMessage(msg)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) {
		t.Fatalf("%s is not JSON", raw)
	}
	return string(raw)
}

// sdkPath is the import path of the SDK's client and server.
const sdkPath = "github.com/modelcontextprotocol/go-sdk/mcp"

// makesPeer answers the places in the Go source src that name mcp.NewClient
// or mcp.NewServer, under whatever name the file imports the SDK. A dot
// import counts as one, since it hides the name.
func makesPeer(name string, src any) ([]string, error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, name, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	local := ""
	for _, imp := range file.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path != sdkPath {
			continue
		}
		local = "mcp"
		if imp.Name != nil {
			local = imp.Name.Name
		}
	}
	var out []string
	if local == "." {
		out = append(out, name+": a dot import of the SDK")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || local == "" {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); ok && x.Name == local && (sel.Sel.Name == "NewClient" || sel.Sel.Name == "NewServer") {
			out = append(out, fmt.Sprintf("%s: mcp.%s", files.Position(sel.Pos()), sel.Sel.Name))
		}
		return true
	})
	return out, nil
}

// TestOnlyThisPackageMakesPeers walks internal and cmd and fails on every
// file outside this package, its tests aside, that makes an SDK client or
// server itself, because such a one would speak the newest revision the SDK
// knows and repeat a call whose answer asks for input.
func TestOnlyThisPackageMakesPeers(t *testing.T) {
	t.Parallel()
	root, files := filepath.Join("..", ".."), 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && d.Name() == "mcphold":
				return filepath.SkipDir
			case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
				return nil
			}
			files++
			found, err := makesPeer(path, nil)
			for _, at := range found {
				t.Errorf("%s: use mcphold.Connect or mcphold.NewServer, which hold the MCP revision", at)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Errorf("the walk read %d files, so it did not reach the tree", files)
	}
}

// TestMakesPeer pins the walk's reading of one file.
func TestMakesPeer(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name, src string
		want      int
	}{
		{"a client", `package a; import "` + sdkPath + `"; var c = mcp.NewClient(nil, nil)`, 1},
		{"a server under another name", `package a; import sdk "` + sdkPath + `"; var s = sdk.NewServer(nil, nil)`, 1},
		{"the function handed on", `package a; import "` + sdkPath + `"; var f = mcp.NewClient`, 1},
		{"a dot import", `package a; import . "` + sdkPath + `"; var c = NewClient(nil, nil)`, 1},
		{"another package's NewClient", `package a; import "example.com/mcp"; var c = mcp.NewClient(nil, nil)`, 0},
		{"types of the SDK", `package a; import "` + sdkPath + `"; var c *mcp.Client`, 0},
	}
	for _, row := range rows {
		if got, err := makesPeer("a.go", row.src); err != nil || len(got) != row.want {
			t.Errorf("%s: %v, %v, want %d places", row.name, got, err, row.want)
		}
	}
}
