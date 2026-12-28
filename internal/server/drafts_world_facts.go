package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/config"
	"github.com/strazahq/straza/internal/drafts"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/store"
)

// manifestFacts fills the facts of app that mf says: the credential kind
// and agents value, the OAuth provider with the scopes a person's sign-in
// asks for and where a secret is injected, a service token's token address,
// grant and identity, the runtime with the names of its environment entries and
// never their values, a rest server's facts (restFacts), the exposure
// globs, the address the verbatim server block's registry record gives,
// the pinned object type and the git block's two addresses. It is the one reading of a manifest for live
// servers and draft items alike.
func manifestFacts(app drafts.App, mf manager.Manifest) drafts.App {
	app.Credential, app.Agents = mf.CredentialKind(), mf.AgentsSource()
	app.Provider, app.InjectAs, app.Scopes, app.TokenURL, app.TokenGrant, app.TokenScopes = "", "", nil, "", "", nil
	app.TokenKeyID, app.TokenIssuer, app.TokenSubject, app.TokenAudience, app.TokenClaims = "", "", "", "", nil
	if c := mf.Straza.Credential; c != nil {
		if c.OAuth != nil {
			app.Provider, app.Scopes = c.OAuth.Provider, slices.Clone(c.OAuth.Scopes)
		}
		if c.Inject != nil {
			app.InjectAs = c.Inject.As
		}
		if st := c.ServiceToken; st != nil {
			app.TokenURL, app.TokenGrant, app.TokenScopes = st.TokenURL, st.Grant, slices.Clone(st.Scopes)
			app.TokenKeyID, app.TokenIssuer, app.TokenSubject, app.TokenAudience, app.TokenClaims = st.KeyID, st.Issuer, st.Subject, st.Audience, maps.Clone(st.Claims)
		}
	}
	rt := mf.Straza.Runtime
	app.Runtime = rt.Kind
	app.URL, app.Auth, app.Exec, app.Workdir, app.Image, app.Sandbox = "", "", "", "", "", ""
	app.Args, app.EnvNames, app.Tools, app.UndescribedParams, app.Headers, app.MaskedHeaders, app.MaskedParams = nil, nil, nil, 0, nil, nil, nil
	switch {
	case rt.Remote != nil:
		app.URL, app.Auth = rt.Remote.URL, rt.Remote.Auth
	case rt.Rest != nil:
		app = restFacts(app, rt.Rest)
	case rt.Command != nil:
		app.Exec, app.Workdir = rt.Command.Exec, rt.Command.Workdir
		app.Args, app.EnvNames = slices.Clone(rt.Command.Args), envNames(rt.Command.Env)
	case rt.OCI != nil:
		app.Image, app.Sandbox, app.EnvNames = rt.OCI.Image, rt.OCI.Sandbox, envNames(rt.OCI.Env)
	}
	app.Exposure = slices.Clone(mf.ExposedTools())
	app.RegistryURL = registryURL(mf.Server)
	app.Pinned = pinnedFacts(mf)
	app.GitURL, app.GitUpstream = "", ""
	if g := mf.Straza.Git; g != nil {
		app.GitURL, app.GitUpstream = g.URL, g.Upstream
	}
	return app
}

// restFacts fills the facts of a rest server that its runtime block r
// says: its base address, each fixed header's name with the hex sha256 of
// its value, each tool with its request words and its request key, the
// parameters with neither a fixed value nor a description, and the tools it
// offers, sorted as the manager's inventory is, with the access each
// declares as its hints. A read tool is read-only, and a write or a
// destructive tool is marked as not destructive or as destructive, so the
// warning that goes by a tool's name does not second-guess a mark a person
// reviewed.
func restFacts(app drafts.App, r *manager.RestSpec) drafts.App {
	app.URL = r.BaseURL
	for _, h := range r.Headers {
		if app.Headers == nil {
			app.Headers = make(map[string]string, len(r.Headers))
		}
		sum := sha256.Sum256([]byte(h.Value))
		app.Headers[h.Name] = hex.EncodeToString(sum[:])
	}
	app.MaskedHeaders, app.MaskedParams = maskedHeaders(r.Headers), maskedParams(r.Tools)
	app.Offered, app.ReadOnly, app.Destructive = make([]string, 0, len(r.Tools)), nil, nil
	for _, t := range r.Tools {
		app.Offered = append(app.Offered, t.Name)
		switch t.Access {
		case "read":
			app.ReadOnly = append(app.ReadOnly, t.Name)
		case "write", "destructive":
			if app.Destructive == nil {
				app.Destructive = map[string]bool{}
			}
			app.Destructive[t.Name] = t.Access == "destructive"
		}
		hosts, from := addressFacts(t)
		app.Tools = append(app.Tools, drafts.RestTool{Name: t.Name, Access: t.Access, Request: requestWords(t), Key: requestKey(t), Files: fileFacts(t.Body, "body", nil), Hosts: hosts, From: from})
		for _, p := range t.Params {
			if p.Fixed == nil && p.Description == "" {
				app.UndescribedParams++
			}
		}
	}
	sort.Strings(app.Offered)
	sort.Strings(app.ReadOnly)
	return app
}

// fileFacts adds to out the files that the body schema s at field marks, in
// the order of their names: a mark stands below properties and items alone,
// and a document whose mark is broken was refused before.
func fileFacts(s map[string]any, field string, out []drafts.RestFile) []drafts.RestFile {
	if v, marked := s["x-straza-file"]; marked {
		if m, err := filesend.ParseMark(v); err == nil {
			out = append(out, drafts.RestFile{Field: field, Types: m.Types, MaxBytes: m.MaxBytes})
		}
		return out
	}
	props, _ := s["properties"].(map[string]any)
	for _, name := range slices.Sorted(maps.Keys(props)) {
		p, _ := props[name].(map[string]any)
		out = fileFacts(p, field+"."+name, out)
	}
	if items, ok := s["items"].(map[string]any); ok {
		out = fileFacts(items, field+"[]", out)
	}
	return out
}

// maskedHeaders names, sorted without regard to case, the fixed headers hs
// whose value every route masks. The headers alone are rendered as
// maskedManifest renders a stored manifest, so the rule is the routes' own,
// and a header whose value the rendering does not show as stored is named.
// A rendering that fails names every header, so it fails closed.
func maskedHeaders(hs []manager.RestHeader) []string {
	if len(hs) == 0 {
		return nil
	}
	var mf, shown manager.Manifest
	mf.Straza.Runtime = manager.RuntimeSpec{Kind: manager.RuntimeRest, Rest: &manager.RestSpec{Headers: hs}}
	raw, err := json.Marshal(mf)
	if err == nil {
		err = yaml.Unmarshal([]byte(maskedManifest(string(raw))), &shown)
	}
	var out []string
	for i, h := range hs {
		if r := shown.Straza.Runtime.Rest; err != nil || r == nil || i >= len(r.Headers) || r.Headers[i].Value != h.Value {
			out = append(out, h.Name)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		return cmp.Or(strings.Compare(strings.ToLower(a), strings.ToLower(b)), strings.Compare(a, b))
	})
	return out
}

// maskedParams names, sorted by tool and parameter, the parameters of the
// rest tools ts whose fixed value every route masks, by the rule of
// maskedHeaders: the tools alone are rendered as maskedManifest renders a
// stored manifest, and a fixed value the rendering does not show as stored
// is named. A rendering that fails names every fixed value.
func maskedParams(ts []manager.RestTool) []drafts.MaskedParam {
	var mf, shown manager.Manifest
	mf.Straza.Runtime = manager.RuntimeSpec{Kind: manager.RuntimeRest, Rest: &manager.RestSpec{Tools: ts}}
	raw, err := json.Marshal(mf)
	if err == nil {
		err = yaml.Unmarshal([]byte(maskedManifest(string(raw))), &shown)
	}
	var out []drafts.MaskedParam
	for i, t := range ts {
		for key, p := range t.Params {
			if p.Fixed == nil {
				continue
			}
			var answer any
			if r := shown.Straza.Runtime.Rest; err == nil && r != nil && i < len(r.Tools) {
				answer = r.Tools[i].Params[key].Fixed
			}
			stored, _ := json.Marshal(p.Fixed)
			if answered, _ := json.Marshal(answer); err != nil || string(answered) != string(stored) {
				out = append(out, drafts.MaskedParam{Tool: t.Name, Param: key})
			}
		}
	}
	slices.SortFunc(out, func(a, b drafts.MaskedParam) int {
		return cmp.Or(strings.Compare(a.Tool, b.Tool), strings.Compare(a.Param, b.Param))
	})
	return out
}

// requestKey is the request key of the rest tool t: the hex sha256 of the
// JSON of its method and path, or the hosts of its address, its encoding,
// each parameter's argument key, place, wire name, type, list, slashes, fixed
// value and allowed values, sorted by place and wire name, which no two
// parameters of a tool share, and its body schema as schemaShape keeps it. A
// parameter's required mark and description, the tool's description, its
// response headers and its answer limit stay out. Every value came from a
// manifest that JSON carries, so the encoding cannot fail.
func requestKey(t manager.RestTool) string {
	type param struct {
		Key, In, Name, Type, List string
		Slashes                   bool
		Fixed                     any
		Enum                      []any
	}
	params := make([]param, 0, len(t.Params))
	for key, p := range t.Params {
		params = append(params, param{Key: key, In: p.In, Name: cmp.Or(p.Name, key), Type: p.Type, List: p.List, Slashes: p.Slashes, Fixed: p.Fixed, Enum: p.Enum})
	}
	slices.SortFunc(params, func(a, b param) int { return cmp.Or(strings.Compare(a.In, b.In), strings.Compare(a.Name, b.Name)) })
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	enc.SetEscapeHTML(false)
	_ = enc.Encode([]any{requestWords(t), t.Request.Encoding, params, schemaShape(t.Body)})
	return hex.EncodeToString(sum.Sum(nil))
}

// requestWords names the request of the rest tool t: its method and its path,
// or the hosts of the address it sends to.
func requestWords(t manager.RestTool) string {
	if hosts, _ := addressFacts(t); hosts != nil {
		return t.Request.Method + " an address at " + filesend.OrWords(hosts)
	}
	return t.Request.Method + " " + t.Request.Path
}

// addressFacts answers the hosts of the request.address of the rest tool t,
// sorted, and the tools that hand the address out, sorted by tool, and none for
// a tool with a path.
func addressFacts(t manager.RestTool) (hosts []string, from []drafts.RestSource) {
	a := t.Request.Address
	if a == nil {
		return nil, nil
	}
	for _, tool := range slices.Sorted(maps.Keys(a.From)) {
		from = append(from, drafts.RestSource{Tool: tool, Place: a.From[tool]})
	}
	return slices.Sorted(slices.Values(a.Hosts)), from
}

// schemaShape answers the body schema v without the description and the
// title of each schema in it, at any depth, because they change what a
// reader is told and not what a tool may send. The names under properties
// are kept, so a property named description or title still counts.
func schemaShape(v any) any {
	s, ok := v.(map[string]any)
	if !ok || s == nil {
		return v
	}
	out := make(map[string]any, len(s))
	for k, x := range s {
		switch props, isMap := x.(map[string]any); {
		case k == "description" || k == "title":
		case k == "properties" && isMap:
			shaped := make(map[string]any, len(props))
			for name, p := range props {
				shaped[name] = schemaShape(p)
			}
			out[k] = shaped
		case k == "items" || k == "additionalProperties":
			out[k] = schemaShape(x)
		default:
			out[k] = x
		}
	}
	return out
}

// envNames answers the sorted names of env, nil when there are none.
func envNames(env []manager.EnvVar) []string {
	if len(env) == 0 {
		return nil
	}
	out := make([]string, len(env))
	for i, e := range env {
		out[i] = e.Name
	}
	sort.Strings(out)
	return out
}

// registryURL answers the address of the first streamable-http remote that
// a verbatim registry server block lists, the one the registry import
// picks, or "" when it lists none.
func registryURL(server map[string]any) string {
	remotes, _ := server["remotes"].([]any)
	for _, r := range remotes {
		remote, _ := r.(map[string]any)
		if addr, _ := remote["url"].(string); remote["type"] == "streamable-http" && addr != "" {
			return addr
		}
	}
	return ""
}

// readOnlyTools answers, sorted, the names of the tools whose upstream
// annotations say readOnlyHint.
func readOnlyTools(tools []*mcp.Tool) []string {
	var out []string
	for _, t := range tools {
		if t != nil && t.Annotations != nil && t.Annotations.ReadOnlyHint {
			out = append(out, t.Name)
		}
	}
	sort.Strings(out)
	return out
}

// destructiveTools answers each of tools whose upstream annotations set
// destructiveHint, with the value they set, or nil when none does. A nil
// hint is no hint, so it leaves the tool out.
func destructiveTools(tools []*mcp.Tool) map[string]bool {
	var out map[string]bool
	for _, t := range tools {
		if t == nil || t.Annotations == nil || t.Annotations.DestructiveHint == nil {
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[t.Name] = *t.Annotations.DestructiveHint
	}
	return out
}

// itemFacts answers the facts of every App d puts, by name, read from the
// item's document with manager.Parse and manifestFacts, with its manifest
// as canonical JSON and the admin role name and role prefix the store
// gives a new server. An item whose manifest does not parse has no facts,
// so Check refuses it, and the reason goes to the log.
func (a *App) itemFacts(d drafts.Draft) map[string]drafts.App {
	out := map[string]drafts.App{}
	for _, it := range d.Items {
		if it.Kind != drafts.KindApp || it.Op != drafts.OpPut {
			continue
		}
		if app, ok := a.appFacts(d.ID, it.Name, it.Doc); ok {
			out[it.Name] = app
		}
	}
	return out
}

// appFacts reads the facts of the App put named name of the draft id from
// its document doc, with the review of its objects block against the
// running server, and reports false, with the reason in the log, for a
// manifest that does not parse.
func (a *App) appFacts(id, name, doc string) (drafts.App, bool) {
	mf, err := manager.Parse([]byte(doc))
	var manifest string
	if err == nil {
		manifest, err = mf.JSON()
	}
	if err != nil {
		a.log.Warn("draft check: the manifest of an App item cannot be read", "draft", id, "app", name, "err", err)
		return drafts.App{}, false
	}
	app := manifestFacts(drafts.App{Name: name, Manifest: manifest, AdminRole: store.AppAdminRoleName(name), RolePrefix: store.OwnedRolePrefix(name)}, mf)
	app.Objects = a.objectsReview(name, mf)
	return app, true
}

// keptFacts reads again, into apps, the facts of every App put of d whose
// document sends back a mask that stands for a value of the server's
// stored manifest as w holds it (keptMasks), from the document restored,
// so the check reads the live value where the mask stands, as the publish
// writes it. An item whose masks do not all fit keeps the facts of the
// document as sent, and the waiver refuses it.
func (a *App) keptFacts(w drafts.World, d drafts.Draft, apps map[string]drafts.App) {
	for _, it := range d.Items {
		live, ok := w.Apps[it.Name]
		if it.Kind != drafts.KindApp || it.Op != drafts.OpPut || !ok {
			continue
		}
		restored, at, _ := keptMasks(it.Doc, live.Manifest)
		if restored == "" || at == "" {
			continue
		}
		if app, ok := a.appFacts(d.ID, it.Name, restored); ok {
			// A mask stands for a secret value, never for the objects
			// block, so the pinned facts worldFor read still hold.
			app.Pinned = apps[it.Name].Pinned
			apps[it.Name] = app
		}
	}
}

// readCredentialFacts fills, in w, the credential facts of every live
// server d names as an App item or as the server of a Role put's access
// row, the servers whose readiness a check reports: whether the server's
// own secret is stored, which roles hold a secret of their own, the kind
// each of those rows was stored for, and how many users hold a credential
// of their own. It reads the rows and never a value.
func (a *App) readCredentialFacts(ctx context.Context, w *drafts.World, d drafts.Draft) error {
	names := map[string]bool{}
	for _, it := range d.Items {
		switch {
		case it.Kind == drafts.KindApp:
			names[it.Name] = true
		case it.Kind == drafts.KindRole && it.Op == drafts.OpPut:
			if doc, err := drafts.ParseRole(it.Doc); err == nil {
				for _, b := range doc.Spec.Bindings {
					names[b.App] = true
				}
			}
		}
	}
	roles, _ := idNames(*w)
	for name := range names {
		app, ok := w.Apps[name]
		if !ok {
			continue
		}
		rows, err := a.store.Credentials().ListByApp(ctx, app.ID)
		if err != nil {
			return fmt.Errorf("the credential rows of %s cannot be read: %w", name, err)
		}
		users := map[string]bool{}
		app.SharedSecret, app.RoleSecrets = false, nil
		app.SharedSecretKind, app.RoleSecretKinds = "", nil
		for _, c := range rows {
			switch c.Scope {
			case store.CredScopeApp:
				app.SharedSecret, app.SharedSecretKind = true, c.Kind
			case store.CredScopeRole:
				if role, ok := roles[c.OwnerID]; ok {
					app.RoleSecrets = append(app.RoleSecrets, role)
					if app.RoleSecretKinds == nil {
						app.RoleSecretKinds = map[string]string{}
					}
					app.RoleSecretKinds[role] = c.Kind
				}
			case store.CredScopeUser:
				users[c.OwnerID] = true
			}
		}
		sort.Strings(app.RoleSecrets)
		app.UserCredentials = len(users)
		w.Apps[name] = app
	}
	return nil
}

// pushLaneConfigured reports whether the approval service builds a push
// lane from p, by the service's own test: FCM on, an allowlist of push
// hosts, a WebPush key, an APNs key, or the relay on.
func pushLaneConfigured(p config.ApprovalPush) bool {
	return p.FCM.Enabled || len(p.AllowedPushHosts) > 0 || p.WebPush.Enabled() || p.APNS.Enabled() || p.Relay.Enabled
}
