package filesend

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestSpecText pins the values that the text of the spec shows: the code of
// the answer "send the file", the file object, and every type that the
// check of a file's type knows by name.
func TestSpecText(t *testing.T) {
	raw, err := os.ReadFile("../../spec/file-send/SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	spec := string(raw)

	var answer struct {
		Error struct {
			Code int               `json:"code"`
			Data map[string]string `json:"data"`
		} `json:"error"`
	}
	line := regexp.MustCompile(`(?m)^\{"jsonrpc".*$`).FindString(spec)
	if err := json.Unmarshal([]byte(line), &answer); err != nil || answer.Error.Code != CodeSend || answer.Error.Data["session"] == "" {
		t.Errorf("the answer of the spec is %s, %v", line, err)
	}
	var f File
	line = regexp.MustCompile(`(?m)^\{"id":"f1".*$`).FindString(spec)
	if err := json.Unmarshal([]byte(line), &f); err != nil || mustJSON(t, f) != line {
		t.Errorf("the file object of the spec is %s, %v", line, err)
	}
	for _, header := range []string{HeaderFiles, HeaderSession} {
		if !strings.Contains(spec, "`"+header+"`") {
			t.Errorf("the spec does not name the header %s", header)
		}
	}

	names := append([]string{}, zipPrefixes...)
	for name := range zipTypes {
		names = append(names, name)
	}
	for name := range textTypes {
		names = append(names, name)
	}
	for name, shows := range detected {
		if name != shows {
			names = append(names, name)
		}
	}
	for name := range readInPart {
		names = append(names, name)
	}
	_, types, found := strings.Cut(spec, "### 3.3")
	if types, _, _ = strings.Cut(types, "\n## "); !found || types == "" {
		t.Fatal("the spec has no section on the type of a file")
	}
	// The lists there leave out application/ in front of a name.
	types = strings.Join(strings.Fields(types), " ")
	for _, name := range names {
		if !strings.Contains(types, "`"+name+"`") && !strings.Contains(types, "`"+strings.TrimPrefix(name, "application/")+"`") {
			t.Errorf("the spec does not name the type %s", name)
		}
	}
}
