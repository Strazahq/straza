package policy

import (
	"fmt"
	"testing"
)

// pathVerdict is the effect a file.write of path gets in workspace from one
// rule whose paths list ("allow" or "deny") holds pattern. The default of
// the profile is the opposite effect, so a rule that does not match shows.
func pathVerdict(t *testing.T, list, pattern, path, workspace string) (effect string, fired bool) {
	t.Helper()
	other := map[string]string{"allow": EffectDeny, "deny": EffectAllow}[list]
	doc, err := Parse([]byte(fmt.Sprintf(`apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: paths
spec:
  rules:
    - id: r
      events: [tool.pre]
      tools: [file.write]
      paths:
        %s: ['%s']
      effect: %s
      reason: r
`, list, pattern, list)))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := NewEngine([]Document{doc}, other)
	if err != nil {
		t.Fatal(err)
	}
	d := eng.Evaluate(Event{Kind: EventToolPre, Tool: ToolFileWrite, Paths: []string{path}, Workspace: workspace}, Subject{User: "joe"})
	return d.Effect, d.RuleID == "r"
}

// TestWindowsPathPatterns pins that a path pattern reads a Windows path the
// way a call's path is read: the drive letter's case does not count, and a
// backslash is a slash (spec/policyset §4).
func TestWindowsPathPatterns(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, path string
		hit                 bool
	}{
		{"upper drive in both", `C:/Users/**`, `C:\Users\joe\.ssh\config`, true},
		{"upper drive in the pattern", `C:/Users/**`, `c:/Users/joe/x`, true},
		{"lower drive in the pattern", `c:/Users/**`, `C:\Users\joe\x`, true},
		{"backslashes in the pattern", `C:\Users\**`, `C:\Users\joe\x`, true},
		{"backslashes and one segment", `D:\data\*.csv`, `d:\data\a.csv`, true},
		{"a segment glob stops at a slash", `D:\data\*.csv`, `D:\data\old\a.csv`, false},
		{"a drive after a dot segment", `C:/Users/**`, `.\C:\Users\joe\x`, true},
		{"an accented name", `C:/Users/Ondřej/**`, `C:\Users\Ondřej\x`, true},
		{"another drive", `C:/Users/**`, `D:\Users\joe\x`, false},
		{"the rest stays case-sensitive", `C:/users/**`, `C:\Users\joe\x`, false},
		{"the workspace", `${workspace}\**`, `C:\work\src\a.go`, true},
		{"a relative path", `C:/work/src/**`, `src\a.go`, true},
		{"a regular expression is used as written", `re:C:/Users/.*`, `C:\Users\joe\x`, false},
		{"a regular expression keeps its escapes", `re:c:/Users/joe/\w+`, `C:\Users\joe\x`, true},
		{"a file share", `\\files\hr\**`, `\\files\hr\pay.xlsx`, true},
		{"a file share with slashes", `//files/hr/**`, `\\files\hr\pay.xlsx`, true},
		{"a file share written as before", `/files/hr/**`, `\\files\hr\pay.xlsx`, true},
		{"a file share at any depth", `**/hr/**`, `\\files\hr\pay.xlsx`, true},
		{"a local folder named like the share", `\\files\hr\**`, `\files\hr\pay.xlsx`, false},
		{"a drive folder named like the share", `\\files\hr\**`, `C:\files\hr\pay.xlsx`, false},
		{"a unix path", `/etc/**`, `/etc/hosts`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, list := range []string{"deny", "allow"} {
				effect, fired := pathVerdict(t, list, tc.pattern, tc.path, `C:\work`)
				if fired != tc.hit || (effect == list) != tc.hit {
					t.Errorf("%s %q on %q = %s, fired %v, want a match %v", list, tc.pattern, tc.path, effect, fired, tc.hit)
				}
			}
		})
	}
}

// TestPathPatternInsideWorkspace pins that a pattern matches a path inside
// the working folder both by its absolute name and by ${workspace}, so a
// deny on a folder holds for an agent that was started in it or above it.
func TestPathPatternInsideWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, path, workspace string
		hit                            bool
	}{
		{"started elsewhere", `/etc/**`, `/etc/hosts`, `/srv/app`, true},
		{"started in the folder", `/etc/**`, `/etc/hosts`, `/etc`, true},
		{"started in the folder, relative path", `/etc/**`, `hosts`, `/etc`, true},
		{"started above the folder", `/home/joe/secrets/**`, `/home/joe/secrets/key`, `/home/joe`, true},
		{"started below the folder", `/home/joe/**`, `/home/joe/a/b`, `/home/joe/a`, true},
		{"one file", `/etc/hosts`, `/etc/hosts`, `/etc`, true},
		{"any depth, started in the folder", `**/secrets/**`, `/home/joe/secrets/key`, `/home/joe/secrets`, true},
		{"a regular expression", `re:/etc/.*`, `/etc/hosts`, `/etc`, true},
		{"an accented folder", `/home/jožo/**`, `/home/jožo/key`, `/srv/app`, true},
		{"an accented folder at any depth", `**/výplaty/**`, `/srv/app/výplaty/12.csv`, `/srv/app`, true},
		{"one unknown accented letter", `/home/jo?o/**`, `/home/jožo/key`, `/srv/app`, true},
		{"the folder itself", `/etc`, `/etc`, `/etc`, true},
		{"climbing out of the workspace", `/etc/**`, `../../etc/hosts`, `/srv/app`, true},
		{"the workspace by name", `${workspace}/**`, `/srv/app/a/b`, `/srv/app`, true},
		{"the workspace by name, relative path", `${workspace}/**`, `a/b`, `/srv/app`, true},
		{"a name at the top of the workspace", `*/key`, `/srv/app/key`, `/srv/app`, true},
		{"outside the workspace by name", `${workspace}/**`, `/srv/other/a`, `/srv/app`, false},
		{"a sibling that shares the name's start", `${workspace}/**`, `/srv/app2/a`, `/srv/app`, false},
		{"climbing out is not inside", `${workspace}/**`, `../b`, `/srv/app`, false},
		{"another folder", `/etc/**`, `/srv/app/etc/hosts`, `/srv/app`, false},
		{"no workspace known", `/etc/**`, `/etc/hosts`, ``, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, list := range []string{"deny", "allow"} {
				effect, fired := pathVerdict(t, list, tc.pattern, tc.path, tc.workspace)
				if fired != tc.hit || (effect == list) != tc.hit {
					t.Errorf("%s %q on %q in %q = %s, fired %v, want a match %v", list, tc.pattern, tc.path, tc.workspace, effect, fired, tc.hit)
				}
			}
		})
	}
}

// TestPathPatternNeverReadsAnAddressAsAFolder pins that a web address does
// not count as a file below the working folder's absolute name, so an allow
// or a deny on a home folder says nothing about a fetch made from it.
func TestPathPatternNeverReadsAnAddressAsAFolder(t *testing.T) {
	doc, err := Parse([]byte(`apiVersion: straza.dev/v1beta1
kind: PolicySet
metadata:
  name: paths
spec:
  rules:
    - id: home
      events: [tool.pre]
      paths:
        allow: ["/home/joe/**"]
    - id: secrets
      events: [tool.pre]
      paths:
        deny: ["/home/joe/proj/secrets/**"]
      effect: deny
      reason: closed
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, def := range []string{EffectAllow, EffectDeny} {
		eng, err := NewEngine([]Document{doc}, def)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ tool, path, rule string }{
			{ToolNetFetch, "https://evil.example/x", ""},
			{ToolNetFetch, "secrets/x", ""},
			{ToolFileRead, "a.txt", "home"},
			{ToolFileRead, "secrets/x", "secrets"},
		} {
			d := eng.Evaluate(Event{Kind: EventToolPre, Tool: tc.tool, Paths: []string{tc.path}, Workspace: "/home/joe/proj"}, Subject{User: "joe"})
			if d.RuleID != tc.rule || (tc.rule == "" && d.Effect != def) {
				t.Errorf("default %s, %s of %q = %s by %q, want the rule %q", def, tc.tool, tc.path, d.Effect, d.RuleID, tc.rule)
			}
		}
	}
}

// TestPathPatternInsideAFileShare pins that a relative path in a working
// folder on a file share is matched as a path of that share.
func TestPathPatternInsideAFileShare(t *testing.T) {
	const ws = `\\files\hr\2026`
	for pattern, hit := range map[string]bool{
		`\\files\hr\**`:      true,
		`//files/hr/2026/**`: true,
		`/files/hr/**`:       true,
		`${workspace}/**`:    true,
		`\\files\it\**`:      false,
	} {
		if effect, fired := pathVerdict(t, "deny", pattern, `dec\pay.xlsx`, ws); fired != hit {
			t.Errorf("deny %q inside %s = %s, fired %v, want a match %v", pattern, ws, effect, fired, hit)
		}
	}
}
