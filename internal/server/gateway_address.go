package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/strazahq/straza/internal/authn"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/redact"
	"github.com/strazahq/straza/internal/store"
)

// A tool of a REST API server can send its file to an address that the API
// handed out in an earlier answer (spec/app-manifest section 9.8). The agent
// passes that address on, so it is checked here, before anybody is asked for
// an approval. Its query lets the holder write at the vendor, so no record and
// no approver gets it, while the approval counts for the real one.

// addressKeyText is the text from which the key of the marks of upload
// addresses is made, so that the key serves nothing else.
const addressKeyText = "straza upload address v1"

// loadAddressKey answers the key of the marks of upload addresses, made of the
// DPoP nonce key, which every replica shares and which goes no further.
func loadAddressKey(ctx context.Context, settings store.SettingsRepo) ([]byte, error) {
	nonceKey, err := authn.LoadOrCreateNonceKey(ctx, settings)
	if err != nil {
		return nil, fmt.Errorf("strazad did not start because the key of the upload addresses could not be made: %w", err)
	}
	mac := hmac.New(sha256.New, nonceKey)
	mac.Write([]byte(addressKeyText))
	return mac.Sum(nil), nil
}

// addressHead begins each refusal of an address that was read. Its record
// keeps the arguments, with the address as redact.URL writes it.
const addressHead = fileArgsHead + "the address is "

// hiding are the places in the arguments of a call at which no record and no
// approver gets the query of an upload address, each with how the text there is
// written.
type hiding []struct {
	path  []string
	write func(string) string
}

var (
	// sentAddress is the hiding of a call that sends to an address, whose
	// justification can quote it.
	sentAddress = hiding{{[]string{"address"}, redact.URL}, {[]string{justificationField}, redact.URLs}}
	// describedAddress is the hiding of an approval_request for such a call.
	describedAddress = hiding{{[]string{"action", "args", "address"}, redact.URL}, {[]string{"action", "args", justificationField}, redact.URLs}, {[]string{"reason"}, redact.URLs}}
)

// of answers args with the text at each place as that place writes it.
func (h hiding) of(args json.RawMessage) json.RawMessage {
	for _, p := range h {
		args = rewriteText(args, p.path, p.write)
	}
	return args
}

// words answers text, the justification of a call or the reason of an
// approval_request, for the approval.
func (h hiding) words(text string) string {
	if h == nil {
		return text
	}
	return redact.URLs(text)
}

// readAddress checks the upload address of the call c of the tool t, and notes
// in f where the arguments hold one that no record and no approver may get. A
// described call without arguments has none to check.
func (a *App) readAddress(c gatewayCall, t gwTarget, f *callFiles) {
	switch {
	case t.address:
		f.hides = sentAddress
	case t.app == nativeAppName && t.tool == nativeToolApprovalRequest:
		var in nativeApprovalRequestArgs
		_ = json.Unmarshal(c.args, &in) // what cannot be read is refused later
		f.hides = a.describedHiding(in, c.args)
		return
	default:
		return
	}
	if f.refusal != "" || c.describe != nil && c.args == nil {
		return
	}
	if refusal, read := a.manager.AddressRefusal(t.app, t.tool, c.claims.Subject, c.args); refusal != "" {
		f.refusal, f.unread, f.list = refusal, !read, nil
	}
}

// describedHiding answers the hiding of the approval_request in, whose
// arguments are args, and nil for one that has to do with no upload address. A
// mark tells one also of a server that does not run.
func (a *App) describedHiding(in nativeApprovalRequestArgs, args json.RawMessage) hiding {
	if a.manager.SendsToAddress(in.Action.App, in.Action.ToolName) || bytes.Contains(args, []byte(manager.AddressMark)) {
		return describedAddress
	}
	return nil
}

// rewriteText answers the arguments args with the text that stands at path as
// write writes it, and every other byte as it was. A name counts without regard
// to case and as often as it stands there, as the readers of arguments may take
// it. Anything else than a text at the place, or than an object above it, is
// written as redact.Mark, and null holds nothing.
func rewriteText(args json.RawMessage, path []string, write func(string) string) json.RawMessage {
	if len(args) == 0 {
		return args
	}
	hidden := json.RawMessage(strconv.Quote(redact.Mark))
	dec := json.NewDecoder(bytes.NewReader(args))
	switch tok, err := dec.Token(); {
	case err == nil && tok == nil:
		return args
	case err != nil || tok != json.Delim('{'):
		return hidden
	}
	var out []byte
	copied := 0
	for dec.More() {
		name, err := dec.Token()
		var v json.RawMessage
		if err != nil || dec.Decode(&v) != nil {
			return hidden
		}
		if key, _ := name.(string); !strings.EqualFold(key, path[0]) {
			continue
		}
		end := int(dec.InputOffset())
		out = append(out, args[copied:end-len(v)]...)
		copied = end
		var text string
		switch {
		case len(path) > 1:
			out = append(out, rewriteText(v, path[1:], write)...)
		case string(v) == "null":
			out = append(out, v...)
		case v[0] != '"' || json.Unmarshal(v, &text) != nil:
			out = append(out, hidden...)
		case write(text) == text:
			out = append(out, v...)
		default:
			out = append(out, quoteText(write(text))...)
		}
	}
	if copied == 0 {
		return args
	}
	return append(out, args[copied:]...)
}

// quoteText writes s as one JSON string, with < and & as they are.
func quoteText(s string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a Go string always encodes
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}
