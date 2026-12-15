package drafts

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// deepArgsApp is an App document inside every limit of ReadYAML: depth
// printable keys of 64 bytes, each inside the one before, over an args
// list of pairs of --password and x, each pair one secret.value hit.
func deepArgsApp(depth, pairs int) string {
	var b strings.Builder
	b.WriteString("kind: App\nmetadata:\n  name: srv\n")
	for i := range depth {
		b.WriteString(strings.Repeat(" ", 2*i) + fmt.Sprintf("%064d", i) + ":\n")
	}
	b.WriteString(strings.Repeat(" ", 2*depth) + "args: [" + strings.Repeat("--password, x, ", pairs-1) + "--password, x]\n")
	return b.String()
}

// TestLiveValuedAllocatesInStepWithTheDraft pins that the waiver keeps each
// argument's place by its key and writes words only for the places an
// answer names: an App put of a live server, 45,000 flagged arguments under
// 120 keys of 64 bytes, costs it under 400 bytes for each byte of the
// document. It runs serially, so no other test's allocations count.
func TestLiveValuedAllocatesInStepWithTheDraft(t *testing.T) {
	w := World{Apps: map[string]App{"srv": {Name: "srv", Manifest: "kind: App\nmetadata:\n  name: srv\n"}}}
	text := deepArgsApp(120, 45_000)
	if _, fs := ReadYAML(text); len(fs) > 0 {
		t.Fatalf("ReadYAML refused %d bytes: %+v", len(text), fs)
	}
	it := Item{Kind: KindApp, Name: "srv", Op: OpPut, Doc: text}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	waived := liveValued(w, it)
	runtime.ReadMemStats(&after)
	if len(waived) > 0 {
		t.Fatalf("liveValued waived %d values the stored manifest does not hold", len(waived))
	}
	if perByte := (after.TotalAlloc - before.TotalAlloc) / uint64(len(text)); !raceOn && perByte > 400 {
		t.Errorf("liveValued of %d bytes allocated %d bytes for each, want under 400", len(text), perByte)
	}
}

// TestWaiveKeepsItsDecisions pins what the waiver decides for a value of a
// live server: one equal to the stored value at the same place is waived,
// an argument, an env entry by its name, an env entry by its index when
// its name does not print, and one place on a path 120 keys deep, while a
// changed value stays refused. Of 21 such places the 20 an answer names
// are waived, and the one past them stays in the refused count.
func TestWaiveKeepsItsDecisions(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("X", 60) + "_API_KEY"
	deepKeys := make([]string, 120)
	for i := range deepKeys {
		deepKeys[i] = fmt.Sprintf("%064d", i)
	}
	deepJSON := `{"apiVersion":"straza.dev/v1beta1","kind":"App","metadata":{"name":"deep"},"server":{"name":"io.x/deep","version":"1.0.0","` +
		strings.Join(deepKeys, `":{"`) + `":{"args":["--auth","oauth"]` + strings.Repeat("}", 120) + `},` +
		`"straza":{"runtime":{"kind":"remote","remote":{"url":"https://x.example.com/mcp"}}}}`
	var deepDoc strings.Builder
	deepDoc.WriteString("apiVersion: straza.dev/v1beta1\nkind: App\nmetadata:\n  name: deep\nserver:\n  name: io.x/deep\n  version: \"1.0.0\"\n")
	for i, k := range deepKeys {
		deepDoc.WriteString(strings.Repeat(" ", 2*(i+1)) + k + ":\n")
	}
	deepDoc.WriteString(strings.Repeat(" ", 2*121) + "args: [--auth, oauth]\n")
	deepDoc.WriteString("straza:\n  runtime:\n    kind: remote\n    remote:\n      url: https://x.example.com/mcp\n")
	var many, manyWaived []string
	for i := range 21 {
		many = append(many, "--token", "oauth")
		if i < secretMaxFindings {
			manyWaived = append(manyWaived, fmt.Sprintf("In the server many, straza.runtime.command.args[%d] holds a value after a word that names a secret. ", 2*i+1)+
				"The server's stored manifest already holds the same value there, so the draft exposes nothing new.")
		}
	}
	w := World{Apps: map[string]App{
		"github": {Name: "github", Manifest: waiveArgs("github", "--auth", "oauth")},
		"crm":    {Name: "crm", Manifest: waiveEnv("crm", "CRM_API_KEY", "name")},
		"long":   {Name: "long", Manifest: waiveEnv("long", long, "name")},
		"deep":   {Name: "deep", Manifest: deepJSON},
		"many":   {Name: "many", Manifest: waiveArgs("many", many...)},
	}}
	env := func(name, entry, value string) Item {
		return Item{Kind: KindApp, Name: name, Op: OpPut, Doc: strings.Replace(testCommandEnv("        - name: "+entry+"\n          value: "+value+"\n").Doc, "name: github", "name: "+name, 1)}
	}
	held := "The server's stored manifest already holds the same value there, so the draft exposes nothing new."
	tests := []struct {
		name   string
		it     Item
		waived []string
	}{
		{"an argument equal to the stored one is waived", waiveApp("github", "[--auth, oauth]"),
			[]string{"In the server github, straza.runtime.command.args[1] holds a value after a word that names a secret. " + held}},
		{"an argument one byte off is refused", waiveApp("github", "[--auth, oautH]"), nil},
		{"an env entry by its name is waived", env("crm", "CRM_API_KEY", "name"),
			[]string{"In the server crm, straza.runtime.command.env[CRM_API_KEY].value holds a value, and its name marks it as a secret. " + held}},
		{"an env entry by its index is waived", env("long", long, "name"),
			[]string{"In the server long, straza.runtime.command.env[0].value holds a value, and its name marks it as a secret. " + held}},
		{"an env entry whose value changed is refused", env("crm", "CRM_API_KEY", "other"), nil},
		{"an argument 120 keys deep is waived", Item{Kind: KindApp, Name: "deep", Op: OpPut, Doc: deepDoc.String()},
			[]string{"In the server deep, server." + strings.Join(deepKeys, ".") + ".args[1] holds a value after a word that names a secret. " + held}},
		{"the 20 places named are waived and a value past them stays in the refused count", waiveApp("many", "["+strings.Join(many, ", ")+"]"), manyWaived},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := Draft{Items: []Item{tc.it}}
			fs := Intake(d, Principal{UserID: "u-kim", Username: "kim"})
			if len(fs) == 0 {
				t.Fatal("intake refused nothing, so the case tests no waiver")
			}
			var waived []string
			for i, f := range Waive(w, d, fs) {
				switch {
				case f.Class == ClassWarning:
					waived = append(waived, f.Sentence)
				case !reflect.DeepEqual(f, fs[i]):
					t.Errorf("finding %d changed from %+v to %+v", i, fs[i], f)
				}
			}
			if !reflect.DeepEqual(waived, tc.waived) {
				t.Errorf("waived\n %q\nwant\n %q", waived, tc.waived)
			}
		})
	}
}
