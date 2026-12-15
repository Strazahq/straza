package manager

import "strings"

// CheckRestTool answers the first problem Parse would find in the tool t
// of a rest runtime served under the server name, or "" when it finds
// none. It runs the checks Parse runs on each tool and the check that the
// tool can be stored, with no credential beside it, so a header the
// credential uses is not held against the tool. It does not check what
// belongs to a whole document, such as its size or a repeated tool name.
func CheckRestTool(server string, t RestTool) string {
	c := &restCheck{m: &Manifest{Metadata: Metadata{Name: server}}}
	c.tool(&t, toolLabel(t.Name, 0))
	if len(c.msgs) > 0 {
		return c.msgs[0]
	}
	m := Manifest{Straza: Extensions{Runtime: RuntimeSpec{Rest: &RestSpec{Tools: []RestTool{t}}}}}
	if err := storable(m); err != nil {
		return strings.TrimPrefix(err.Error(), "manifest: ")
	}
	return ""
}
