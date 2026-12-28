package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/strazahq/straza/internal/store"
)

// postCheckinRaw checks in under credential, the JSON key and value of the
// lane's token, with conversation as the raw JSON value of the field and ""
// leaving the field out, so a case can send bytes no JSON encoder writes.
func postCheckinRaw(t *testing.T, base, credential, conversation string) (int, map[string]any) {
	t.Helper()
	if conversation != "" {
		conversation = `,"conversation":` + conversation
	}
	body := `{` + credential + `,"harness":{"name":"claude-code","version":"2.1.0"},"attestation":{"managed":false,"hashes":{}}` + conversation + `}`
	resp, err := http.Post(base+"/v1/checkin", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("check-in answered no JSON: %v", err)
	}
	return resp.StatusCode, out
}

// TestCheckinRecordsConversation pins the conversation of a session: a
// check-in that starts a session keeps an id inside the rules, treats any
// other value as absent and starts the session all the same, and the
// sessions list and the read of one session answer what was kept. A
// refresh that names another conversation, inside the rules or not, changes
// nothing.
func TestCheckinRecordsConversation(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	user := seedIdentity(t, app)
	grantAdmin(t, app, user.ID)
	adminTok, _ := checkinToken(t, app, base)
	idToken := fmt.Sprintf(`"id_token":%q`, loginDeviceFlow(t, base, "kim", "hunter2!"))
	at256 := strings.Repeat("c", 256)

	cases := []struct {
		name, sent, want string
	}{
		{"an older client sends none", ``, ""},
		{"an id", `"0199cf12-4b1e-7a3d-9f21-8c0b1e2d3a44"`, "0199cf12-4b1e-7a3d-9f21-8c0b1e2d3a44"},
		{"an id that is not ASCII", `"rozmowa-ż"`, "rozmowa-ż"},
		{"256 bytes", `"` + at256 + `"`, at256},
		{"257 bytes", `"` + at256 + `c"`, ""},
		{"257 bytes in 256 characters", `"` + at256[1:] + `é"`, ""},
		{"a megabyte", `"` + strings.Repeat("c", 900<<10) + `"`, ""},
		{"a NUL", `"a\u0000b"`, ""},
		{"a line break", `"a\nb"`, ""},
		{"a delete character", `"a\u007fb"`, ""},
		{"a control character above ASCII", `"a\u0085b"`, ""},
		{"invalid UTF-8", "\"a\xffb\"", ""},
		{"a character cut in the middle", "\"a\xe2\x82\"", ""},
		{"an empty id", `""`, ""},
		{"null", `null`, ""},
		{"a number", `7`, ""},
		{"an object", `{"id":"a"}`, ""},
		{"a list", `["a"]`, ""},
	}
	answered := func(t *testing.T, id, want string) {
		t.Helper()
		ses, err := app.store.Sessions().GetByID(context.Background(), id)
		if err != nil || ses.Conversation != want {
			t.Fatalf("stored session holds conversation %.80q, %v; want %.80q", ses.Conversation, err, want)
		}
		var rows []map[string]any
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/sessions", adminTok, nil, &rows); code != http.StatusOK {
			t.Fatalf("sessions list = %d", code)
		}
		reads := map[string]map[string]any{"the list": nil, "the read of one session": nil}
		for _, r := range rows {
			if r["id"] == id {
				reads["the list"] = r
			}
		}
		one := map[string]any{}
		if code := adminReq(t, http.MethodGet, base+"/v1/admin/sessions/"+id, adminTok, nil, &one); code != http.StatusOK {
			t.Fatalf("read of session %s = %d", id, code)
		}
		reads["the read of one session"] = one
		for read, row := range reads {
			if row == nil {
				t.Fatalf("%s does not hold session %s", read, id)
			}
			got, present := row["conversation"]
			if want == "" && present {
				t.Errorf("%s answers conversation = %v, want the field left out", read, got)
			}
			if want != "" && got != want {
				t.Errorf("%s answers conversation = %v, want %q", read, got, want)
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := postCheckinRaw(t, base, idToken, tc.sent)
			if code != http.StatusOK {
				t.Fatalf("checkin = %d: %v, want the session started", code, resp)
			}
			answered(t, resp["session_id"].(string), tc.want)
		})
		t.Run(tc.name+", on a refresh", func(t *testing.T) {
			code, resp := postCheckinRaw(t, base, idToken, `"the-first-one"`)
			if code != http.StatusOK {
				t.Fatalf("checkin = %d: %v", code, resp)
			}
			id := resp["session_id"].(string)
			code, resp = postCheckinRaw(t, base, fmt.Sprintf(`"session_token":%q`, resp["session_token"]), tc.sent)
			if code != http.StatusOK || resp["session_id"] != id {
				t.Fatalf("refresh = %d %v, want 200 for session %s", code, resp, id)
			}
			answered(t, id, "the-first-one")
		})
	}
}

// TestCheckinOneConversationTwoPeople pins that a conversation id is kept as
// each client claimed it and joins nothing by itself: two people who claim
// one id each hold a session of their own that carries it.
func TestCheckinOneConversationTwoPeople(t *testing.T) {
	t.Parallel()
	app, base := testApp(t)
	kim := seedIdentity(t, app)
	hash, err := testPasswordHash("hunter2!")
	if err != nil {
		t.Fatal(err)
	}
	lee, err := app.store.Users().Create(context.Background(), store.User{Username: "lee", PasswordHash: hash})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, u := range []store.User{kim, lee} {
		code, resp := postCheckinRaw(t, base, fmt.Sprintf(`"id_token":%q`, loginDeviceFlow(t, base, u.Username, "hunter2!")), `"conv-7"`)
		if code != http.StatusOK || resp["user"] != u.Username {
			t.Fatalf("checkin of %s = %d: %v", u.Username, code, resp)
		}
		id := resp["session_id"].(string)
		ses, err := app.store.Sessions().GetByID(context.Background(), id)
		if err != nil || ses.UserID != u.ID || ses.Conversation != "conv-7" || seen[id] {
			t.Fatalf("session %s = user %s, conversation %q, %v; want a new session of %s in conv-7", id, ses.UserID, ses.Conversation, err, u.ID)
		}
		seen[id] = true
	}
}
