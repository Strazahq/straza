package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/config"
)

// keysByArea lists the fields of one object of an answer: under "" those
// that transcripts:read opens, and under another area those that need its
// read grant as well.
type keysByArea map[string]string

// recordedAnswers lists every field of every conversations route, by the
// object it stands in. A field that is added to a payload belongs here,
// under the area whose right it needs.
var recordedAnswers = []struct {
	route, path string
	// needs is the area without which the whole route is refused.
	needs   string
	objects map[string]keysByArea
}{
	{"GET /v1/admin/conversations", "/v1/admin/conversations?limit=1", "", map[string]keysByArea{
		"":       {"": "items next_cursor counts indexing"},
		"counts": {"": "all live", "audit": "denied approval"},
		"items": {"": "id user_id username kind harness question preview first_at last_at live",
			"audit": "calls denied approvals", "sessions": "host folder"},
	}},
	{"GET /v1/admin/conversations", "/v1/admin/conversations?q=cache&limit=1", "", map[string]keysByArea{
		"": {"": "items next_cursor indexing"},
		"items": {"": "id user_id username kind harness question preview first_at last_at live hit",
			"audit": "calls denied approvals", "sessions": "host folder"},
		"items.hit": {"": "turn at kind agent_type agent_id text"},
	}},
	{"GET /v1/admin/conversations/users", "/v1/admin/conversations/users?limit=1", "", map[string]keysByArea{
		"":       {"": "items next_cursor counts conversations indexing"},
		"counts": {"": "all live", "audit": "denied approval"},
		"items": {"": "user_id username kind latest conversations last_at live",
			"audit": "denied approvals", "sessions": "host hosts", "identity": "sponsor swarm"},
	}},
	{"GET /v1/admin/conversations/groups", "/v1/admin/conversations/groups?by=sponsor", "identity", map[string]keysByArea{
		"":      {"": "items total"},
		"items": {"": "name kind users live conversations", "audit": "denied approvals"},
	}},
	{"GET /v1/admin/conversations/values", "/v1/admin/conversations/values?field=harness", "", map[string]keysByArea{
		"":      {"": "items total"},
		"items": {"": "value count"},
	}},
	{"GET /v1/admin/conversations/{id}", "/v1/admin/conversations/ses-1", "", map[string]keysByArea{
		"": {"": "id user_id username kind harness question preview first_at last_at live sessions indexing",
			"audit": "calls denied approvals", "sessions": "host folder", "identity": "sponsor swarm"},
		"sessions": {"": "id first_at last_at turns"},
	}},
	{"GET /v1/admin/conversations/{id}/turns", "/v1/admin/conversations/ses-1/turns?limit=2", "", map[string]keysByArea{
		"":      {"": "items next_cursor until"},
		"items": {"": "id session_id at kind mode content truncated content_hash agent_type agent_id answer_at body_missing"},
	}},
}

// TestConversationAnswersAreDocumented holds the fields of recordedAnswers to
// the 200 schemas of pkg/api/openapi.yaml, in both directions. A turn's
// schema is shared with the routes that send its user as well.
func TestConversationAnswersAreDocumented(t *testing.T) {
	t.Parallel()
	doc := loadOpenAPIDoc(t)
	sent, declared := map[string][]string{}, map[string]map[string]any{}
	for _, tt := range recordedAnswers {
		_, path, _ := strings.Cut(tt.route, " ")
		answer := asMap(asMap(asMap(asMap(doc["paths"])[path])["get"])["responses"])["200"]
		schema, _ := doc.jsonSchema(asMap(answer))
		for place, byArea := range tt.objects {
			at := schema
			for step := range strings.FieldsFuncSeq(place, func(r rune) bool { return r == '.' }) {
				props, _ := doc.properties(at)
				at = props[step]
			}
			key := tt.route + " " + place
			declared[key] = at
			for _, fields := range byArea {
				sent[key] = append(sent[key], strings.Fields(fields)...)
			}
		}
	}
	for key, fields := range sent {
		props, _ := doc.properties(declared[key])
		for _, field := range fields {
			if props[field] == nil {
				t.Errorf("%s: the answer sends %q, which its schema does not declare", key, field)
			}
		}
		for _, field := range fields {
			delete(props, field)
		}
		if strings.HasSuffix(key, "/turns items") {
			delete(props, "user_id")
			delete(props, "username")
		}
		for field := range props {
			t.Errorf("%s: the schema declares %q, which the answer never sends", key, field)
		}
	}
}

// answerKeys collects the keys of every object of an answer by its place.
func answerKeys(place string, v any, out map[string][]string) {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			answerKeys(place, e, out)
		}
	case map[string]any:
		for k, e := range v {
			if !slices.Contains(out[place], k) {
				out[place] = append(out[place], k)
			}
			answerKeys(strings.TrimPrefix(place+"."+k, "."), e, out)
		}
	}
}

// recordedCaller is one caller of the rights test and the areas it may read
// beside the transcripts.
type recordedCaller struct {
	name, bearer string
	token        bool
	areas        string
}

func recordedCallers(t *testing.T, rig *recordedRig) []recordedCaller {
	t.Helper()
	grantNamedRole(t, rig.app, mkHuman(t, rig.app, "reader").ID, "transcript-readers")
	grantNamedRole(t, rig.app, mkHuman(t, rig.app, "auditor").ID, "transcript-auditors")
	return []recordedCaller{
		{"a holder of straza-admin", rig.admin, false, "audit sessions identity"},
		{"a token with the scope full", rig.token(t, "full"), true, "audit sessions identity"},
		{"a token with transcripts:read alone", rig.token(t, "transcripts:read"), true, ""},
		{"a token with audit:read", rig.token(t, "transcripts:read,audit:read"), true, "audit"},
		{"a token with sessions:read", rig.token(t, "transcripts:read,sessions:read"), true, "sessions"},
		{"a token with identity:read", rig.token(t, "transcripts:read,identity:read"), true, "identity"},
		{"a token with a write grant of each area", rig.token(t, "transcripts:read,audit:write,sessions:write,identity:write"), true, ""},
		{"a person with transcripts:read alone", loginDeviceFlow(t, rig.base, "reader", "hunter2!"), false, ""},
		{"a person with audit:read", loginDeviceFlow(t, rig.base, "auditor", "hunter2!"), false, "audit"},
	}
}

func recordedAreas(cfg *config.Config) {
	cfg.Admin.RoleAreas = map[string][]string{
		"transcript-readers":  {"transcripts:read"},
		"transcript-auditors": {"transcripts:read", "audit:read"},
	}
}

// refusedPart is the sentence that refuses c a part of a route.
func refusedPart(c recordedCaller, part, area string) string {
	if c.token {
		return part + " the scope " + area + ":read, which this admin API token lacks. A token's scopes cannot be changed, so mint one that holds it."
	}
	return part + " the scope " + area + ":read, which your admin roles lack. Ask an administrator for a role that grants it."
}

// TestConversationRights holds every field of every conversations route to
// the right it needs. Each caller must read exactly the fields the table
// gives their areas, no key of another area may be there at all, and a route
// that is not in the table fails the test.
func TestConversationRights(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t, recordedAreas)
	covered := map[string]bool{}
	for _, tt := range recordedAnswers {
		covered[tt.route] = true
	}
	for _, rt := range rig.app.routeTable() {
		if key := rt.method + " " + rt.pattern; strings.HasPrefix(rt.pattern, "/v1/admin/conversations") && !covered[key] {
			t.Errorf("the route %s has no fields in recordedAnswers, so no test holds them to a right", key)
		}
	}
	for _, c := range recordedCallers(t, rig) {
		for _, tt := range recordedAnswers {
			t.Run(c.name+" "+tt.path, func(t *testing.T) {
				code, got := rig.get(t, c.bearer, tt.path)
				if tt.needs != "" && !slices.Contains(strings.Fields(c.areas), tt.needs) {
					want := refusedPart(c, "The groups of this list need", tt.needs)
					if code != http.StatusForbidden || got["error"] != want {
						t.Errorf("answered %d %v, want 403 %q", code, got["error"], want)
					}
					return
				}
				if code != http.StatusOK {
					t.Fatalf("answered %d %v, want 200", code, got)
				}
				keys := map[string][]string{}
				answerKeys("", got, keys)
				for place, byArea := range tt.objects {
					want := strings.Fields(byArea[""])
					for _, area := range strings.Fields(c.areas) {
						want = append(want, strings.Fields(byArea[area])...)
					}
					slices.Sort(want)
					slices.Sort(keys[place])
					if !slices.Equal(keys[place], want) {
						t.Errorf("the object %q holds the fields %v, want %v", place, keys[place], want)
					}
					delete(keys, place)
				}
				if len(keys) != 0 {
					t.Errorf("the answer holds the objects %v, which recordedAnswers does not name", keys)
				}
			})
		}
	}
}

// TestConversationPartsRefused holds every filter and sort that needs a
// right of its own to it, on every route that takes it.
func TestConversationPartsRefused(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t, recordedAreas)
	callers := recordedCallers(t, rig)
	type part struct{ query, part, area string }
	filters := []part{
		{"had=denied", "The filter had needs", "audit"},
		{"had=approval", "The filter had needs", "audit"},
		{"host=runner-057", "The filter host needs", "sessions"},
		{"folder=/srv", "The filter folder needs", "sessions"},
		{"sponsor=carol", "The filter sponsor needs", "identity"},
		{"swarm=night-shift", "The filter swarm needs", "identity"},
		{"none=sponsor", "The filter none needs", "identity"},
		{"none=swarm", "The filter none needs", "identity"},
		{"none=sponsor,swarm", "The filter none needs", "identity"},
	}
	open := []part{{"had=live", "", ""}, {"kind=agent", "", ""}, {"harness=codex", "", ""}, {"user=root", "", ""}, {"since=2026-12-07T09:00:00Z", "", ""}}
	routes := []struct {
		path  string
		needs string
		parts []part
	}{
		{"/v1/admin/conversations?", "", append(slices.Clone(filters), open...)},
		{"/v1/admin/conversations?q=cache&", "", filters},
		{"/v1/admin/conversations/users?", "", append(append(slices.Clone(filters), open...),
			part{"sort=denied", "The sort denied needs", "audit"}, part{"sort=approvals", "The sort approvals needs", "audit"},
			part{"sort=sponsor", "The sort sponsor needs", "identity"},
			part{"sort=last", "", ""}, part{"sort=name", "", ""}, part{"sort=conversations", "", ""})},
		{"/v1/admin/conversations/groups?by=swarm&", "identity", filters},
		{"/v1/admin/conversations/values?field=harness&", "", filters},
		{"/v1/admin/conversations/values?", "", []part{
			{"field=host", "The filter host needs", "sessions"}, {"field=folder", "The filter folder needs", "sessions"},
			{"field=sponsor", "The filter sponsor needs", "identity"}, {"field=swarm", "The filter swarm needs", "identity"},
			{"field=harness", "", ""}}},
	}
	for _, c := range callers {
		may := strings.Fields(c.areas)
		for _, rt := range routes {
			if rt.needs != "" && !slices.Contains(may, rt.needs) {
				continue
			}
			for _, p := range rt.parts {
				t.Run(c.name+" "+rt.path+p.query, func(t *testing.T) {
					code, got := rig.get(t, c.bearer, rt.path+p.query)
					if p.area == "" || slices.Contains(may, p.area) {
						if code != http.StatusOK {
							t.Errorf("answered %d %v, want 200", code, got)
						}
						return
					}
					if want := refusedPart(c, p.part, p.area); code != http.StatusForbidden || got["error"] != want {
						t.Errorf("answered %d %v, want 403 %q", code, got["error"], want)
					}
				})
			}
		}
	}
}

// TestConversationNameFilter pins that the text in name may stand in a
// display name only for a caller who may read identity. No answer of the
// users list holds a display name, and a search by its parts would tell it.
func TestConversationNameFilter(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t, recordedAreas)
	for _, c := range recordedCallers(t, rig) {
		want := "[name=alt]"
		if slices.Contains(strings.Fields(c.areas), "identity") {
			want = "[name=alt or display]"
		}
		if code, got := rig.get(t, c.bearer, "/v1/admin/conversations/users?name=alt"); code != http.StatusOK {
			t.Fatalf("%s: answered %d %v, want 200", c.name, code, got)
		}
		for _, read := range []string{"users", "usercounts"} {
			if words, _ := rig.fake.took(read); !strings.HasPrefix(words, want) {
				t.Errorf("%s: the store was asked for the %s of %q, want %q", c.name, read, words, want)
			}
		}
	}
}

// TestConversationsNeedTranscripts pins that the read grants of the other
// areas open no conversations route.
func TestConversationsNeedTranscripts(t *testing.T) {
	t.Parallel()
	rig := newRecordedRig(t)
	other := rig.token(t, "audit:read,sessions:read,identity:read")
	for _, tt := range recordedAnswers {
		code, got := rig.get(t, other, tt.path)
		if code != http.StatusForbidden || !strings.Contains(fmt.Sprint(got["error"]), "transcripts:read") {
			t.Errorf("GET %s answered %d %v, want 403 naming transcripts:read", tt.path, code, got["error"])
		}
	}
}

// TestMayReadOutsideAdmin pins that a request that did not come through
// requireAdmin may read no area.
func TestMayReadOutsideAdmin(t *testing.T) {
	t.Parallel()
	for _, ctx := range []context.Context{context.Background(), withActor(context.Background(), auditActor{Name: "alice"})} {
		for _, area := range []string{"audit", "sessions", "identity", "transcripts", ""} {
			if mayRead(ctx, area) {
				t.Errorf("mayRead(%q) = true on a context without rights, want false", area)
			}
		}
	}
}
