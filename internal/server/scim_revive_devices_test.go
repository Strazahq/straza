package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/strazahq/straza/internal/store"
)

// TestSCIMReviveDropsLeaversApproverDevice: an identity manager deletes a
// leaver, then provisions a newcomer under the same userName with another
// externalId. The revive hands the newcomer the leaver's row, so the
// leaver's enrolled approver phone must be gone by then and must not decide
// for the newcomer.
func TestSCIMReviveDropsLeaversApproverDevice(t *testing.T) {
	t.Parallel()
	app, base, token := scimTestSetup(t)
	ctx := context.Background()

	uid := scimCreateUser(t, base, token, `{"userName":"jsmith@x.io","externalId":"idm-leaver","active":true}`)
	_, deviceID, approverTok := enrollApprover(t, app, uid)
	if code := adminReq(t, "GET", base+"/v1/approver/pending", approverTok, nil, nil); code != http.StatusOK {
		t.Fatalf("leaver's phone before leaving = %d, want 200", code)
	}

	if code, _ := scimReq(t, "DELETE", base, token, "/scim/v2/Users/"+uid, ""); code != http.StatusNoContent {
		t.Fatalf("DELETE = %d", code)
	}
	if code := adminReq(t, "GET", base+"/v1/approver/pending", approverTok, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("leaver's phone after deactivation = %d, want 401", code)
	}

	code, out := scimReq(t, "POST", base, token, "/scim/v2/Users",
		`{"userName":"jsmith@x.io","externalId":"idm-newcomer","active":true}`)
	if code != http.StatusCreated || out["id"] != uid {
		t.Fatalf("recreate = %d %v", code, out)
	}

	if _, err := app.store.Approvers().GetDevice(ctx, deviceID); err == nil {
		t.Errorf("the leaver's approver device %s survived deactivation and revive", deviceID)
	}
	if code := adminReq(t, "GET", base+"/v1/approver/pending", approverTok, nil, nil); code != http.StatusUnauthorized {
		t.Errorf("leaver's phone after the newcomer's revive = %d, want 401", code)
	}
}

// seedKeyDevice enrolls the key of h for userID as a key enrollment leaves
// the row, signed in now, and points h at it.
func seedKeyDevice(t *testing.T, app *App, h *keyHolder, userID string) {
	t.Helper()
	pub := h.priv.Public().(ed25519.PublicKey)
	d, err := app.store.Devices().Create(context.Background(), store.Device{
		UserID: userID, Name: "leaver-laptop", Platform: "linux", Fingerprint: "sha256:leaver",
		Status: "active", ClientKind: store.DeviceClientKit,
		KeyJWK:        fmt.Sprintf(`{"crv":"Ed25519","kty":"OKP","x":%q}`, base64.RawURLEncoding.EncodeToString(pub)),
		KeyThumbprint: h.thumbprint(), Custody: `{"kind":"account","platform":"linux/amd64","version":"0.1.0"}`,
		MachineBinding: "leaver-machine", SignedInAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.device, h.counter = d.ID, 0
}

// auditActionsFor answers the straza.audit.admin records of action that
// name device.
func auditActionsFor(t *testing.T, app *App, action, device string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, ev := range adminAuditEvents(t, app) {
		if ev["action"] == action && ev["device"] == device {
			out = append(out, ev)
		}
	}
	return out
}

// TestSCIMReviveRefusesLeaversDevices pins what an identity manager's
// deactivation removes before a revive can hand the row on: a PATCH of
// active to false and a DELETE each remove the person's approver phones
// and machine keys, with one approver.revoke or device.revoke record per
// device that names the SCIM token, the user and the reason. After the
// revive, with the same externalId, another one or after a delete, the old
// phone answers 401 device_revoked and the old machine key 403 at check-in.
func TestSCIMReviveRefusesLeaversDevices(t *testing.T) {
	t.Parallel()
	app, base, token := scimTestSetup(t)
	ctx := context.Background()
	meta := apiTokenByName(t, app, "conformance")
	cases := []struct {
		name, userName, extBefore, extAfter, method string
	}{
		{"deactivate then revive with the same externalId", "rehire@x.io", "idm-1", "idm-1", "PATCH"},
		{"deactivate then create with another externalId", "reused@x.io", "idm-2", "idm-2b", "PATCH"},
		{"delete then create", "deleted@x.io", "idm-3", "idm-3b", "DELETE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			uid := scimCreateUser(t, base, token, `{"userName":"`+tc.userName+`","externalId":"`+tc.extBefore+`","active":true}`)
			_, phone, phoneTok := enrollApprover(t, app, uid)
			h := newKeyHolder(t, base)
			seedKeyDevice(t, app, h, uid)
			if code := adminReq(t, "GET", base+"/v1/approver/pending", phoneTok, nil, nil); code != http.StatusOK {
				t.Fatalf("control: the phone before leaving = %d, want 200", code)
			}
			if code, out := h.checkin(); code != http.StatusOK {
				t.Fatalf("control: the machine key before leaving = %d %v, want 200", code, out)
			}

			if tc.method == "PATCH" {
				scimPatch(t, base, token, uid, `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
					"Operations":[{"op":"replace","path":"active","value":false}]}`)
			} else if code, _ := scimReq(t, "DELETE", base, token, "/scim/v2/Users/"+uid, ""); code != http.StatusNoContent {
				t.Fatalf("DELETE = %d, want 204", code)
			}
			code, out := scimReq(t, "POST", base, token, "/scim/v2/Users",
				`{"userName":"`+tc.userName+`","externalId":"`+tc.extAfter+`","active":true}`)
			if code != http.StatusCreated || out["id"] != uid {
				t.Fatalf("revive = %d %v, want 201 with id %s", code, out, uid)
			}

			if _, err := app.store.Approvers().GetDevice(ctx, phone); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the old phone's row after the revive: err = %v, want ErrNotFound", err)
			}
			if code, _, out := callJSON(t, http.MethodGet, base+"/v1/approver/pending", phoneTok, nil); code != http.StatusUnauthorized || out["code"] != codeDeviceRevoked {
				t.Errorf("the old phone after the revive = %d %v, want 401 %s", code, out, codeDeviceRevoked)
			}
			if _, err := app.store.Devices().GetByID(ctx, h.device); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the old machine key's row after the revive: err = %v, want ErrNotFound", err)
			}
			if code, out := h.checkin(); code != http.StatusForbidden || out["error"] != unknownKeyText(app) {
				t.Errorf("the old machine key after the revive = %d %v, want 403 %q", code, out, unknownKeyText(app))
			}

			for _, rec := range []struct {
				action, device string
				want           map[string]any
			}{
				{actionApproverRevoke, phone, map[string]any{"target": phone, "user": uid, "username": tc.userName}},
				{actionDeviceRevoke, h.device, map[string]any{"target": h.device, "user": uid}},
			} {
				got := auditActionsFor(t, app, rec.action, rec.device)
				if len(got) != 1 {
					t.Errorf("%s records for %s = %d %v, want exactly one", rec.action, rec.device, len(got), got)
					continue
				}
				rec.want["reason"], rec.want["actor"], rec.want["actorId"], rec.want["actorVia"] =
					"deactivated via SCIM", "conformance", meta.ID, "api-token"
				for k, v := range rec.want {
					if got[0][k] != v {
						t.Errorf("%s record %s = %v, want %v (record %v)", rec.action, k, got[0][k], v, got[0])
					}
				}
			}
		})
	}
}

// TestSCIMDeactivateRemovesAgentKey: an identity manager's deactivation of
// an AI agent removes the agent's assertion key as the admin delete does,
// with one nhi-key.removed record that names the SCIM token, so a revive
// under the same userName holds no key. Another agent's key stays.
func TestSCIMDeactivateRemovesAgentKey(t *testing.T) {
	t.Parallel()
	app, base, token := scimTestSetup(t)
	ctx := context.Background()
	meta := apiTokenByName(t, app, "conformance")
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keeper := seedNHIWithKey(t, app, "keeper-bot", pub)
	uid := scimCreateUser(t, base, token, `{"userName":"build-bot","externalId":"idm-bot","userType":"agent","active":true}`)
	if err := app.store.Settings().Set(ctx, nhiKeyPrefix+uid, `{"publicKey":"`+base64.StdEncoding.EncodeToString(pub)+`"}`); err != nil {
		t.Fatal(err)
	}

	if code, _ := scimReq(t, "DELETE", base, token, "/scim/v2/Users/"+uid, ""); code != http.StatusNoContent {
		t.Fatalf("DELETE = %d, want 204", code)
	}
	if code, out := scimReq(t, "POST", base, token, "/scim/v2/Users",
		`{"userName":"build-bot","externalId":"idm-bot-2","userType":"agent","active":true}`); code != http.StatusCreated || out["id"] != uid {
		t.Fatalf("revive = %d %v, want 201 with id %s", code, out, uid)
	}
	if _, err := app.store.Settings().Get(ctx, nhiKeyPrefix+uid); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the agent's key row after the revive: err = %v, want ErrNotFound", err)
	}
	if _, err := app.store.Settings().Get(ctx, nhiKeyPrefix+keeper.ID); err != nil {
		t.Errorf("the other agent's key row: %v", err)
	}
	got := keyRemoveEvents(t, app, uid)
	if len(got) != 1 {
		t.Fatalf("nhi-key.removed records = %d %v, want exactly one", len(got), got)
	}
	want := map[string]any{"target": uid, "user": uid, "reason": "deactivated via SCIM",
		"actor": "conformance", "actorId": meta.ID, "actorVia": "api-token"}
	for k, v := range want {
		if got[0][k] != v {
			t.Errorf("key record %s = %v, want %v (record %v)", k, got[0][k], v, got[0])
		}
	}
}
