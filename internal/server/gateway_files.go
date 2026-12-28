package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/strazahq/straza/internal/approval"
	"github.com/strazahq/straza/internal/dpop"
	"github.com/strazahq/straza/internal/filesend"
	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/policy"
	"github.com/strazahq/straza/internal/redact"
)

// A tool of a REST API server can take a file from the agent's machine
// (spec/file-send). The client sends the call twice: first with a file object
// in place of each file, which this file checks before anybody is asked for
// an approval and answers with "send the file", and then with the files
// behind the call (gateway_upload.go). strazad keeps nothing between the two.

// The refusals of a call whose files strazad does not take, before anything
// was asked, used or sent. fileTextMsg takes the tool, for a client that sent
// no file object or did not say that it can send files. fileFormMsg takes the
// tool and what is wrong with the object, and only the two of them begin with
// "Straza:", because the agent cannot help itself there. fileMisfitMsg takes
// the file's name, type and size, the tool, and the types and the size that
// its document allows. fileArgsMsg takes what is wrong with the arguments
// around the files, in the words of a REST tool's own refusal.
const (
	fileTextMsg   = "Straza: the tool %s takes a file, and this client sent text." + fileClientTail
	fileFormMsg   = "Straza: this client describes the file for the tool %s in a form that strazad does not know (%s)." + fileClientTail
	fileMisfitMsg = "The file %s is %s with %s, and the tool %s takes %s up to %s. Nothing was sent. Give another file."
	fileArgsMsg   = fileArgsHead + "%s. Correct the arguments and call the tool again."

	fileClientTail = " Nothing was sent." + fileClientFix
	fileClientFix  = " Tell the user that sending files needs a newer Straza client on this machine."
	fileArgsHead   = "Straza did not send the call, because "
)

// sendFileMsg is the message of the answer that asks for the files of a call
// that may run (spec/file-send section 5).
const sendFileMsg = "The call may run. Send the file now."

// shownNameMax is the most bytes of a file's name that a refusal quotes. A
// name comes from the client and holds at most 255.
const shownNameMax = 64

// fileClientKey is the context key of a request whose client can send files.
type fileClientKey struct{}

// withFileClient answers r with the word of its client on files, the header
// Straza-Files with the value 1.
func withFileClient(r *http.Request) *http.Request {
	if r.Header.Get(filesend.HeaderFiles) != "1" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), fileClientKey{}, true))
}

// fileSchema answers the input schema of a tool that takes a file, and nil
// for every other tool. Only the document of a rest server marks a file,
// because a person reviewed it.
func fileSchema(kind string, t *mcp.Tool) map[string]any {
	if schema, ok := t.InputSchema.(map[string]any); ok && kind == manager.RuntimeRest && filesend.Marked(schema) {
		return schema
	}
	return nil
}

// pageMeta is the _meta of every page of tools/list. It says that a mark of a
// file on the page is strazad's word, because the marks of the MCP servers
// were taken out (spec/file-send section 8). strazad writes the page itself,
// so nothing an MCP server puts into the _meta of its own list is in it.
var pageMeta = map[string]any{filesend.ListMarksKey: true}

// sentFile is one file of a call: the argument that holds it, such as
// body.pictures[0], what the document allows there, and the file as the
// client describes it.
type sentFile struct {
	field string
	mark  filesend.Mark
	file  filesend.File
}

// fileMark begins the text of each file in the arguments that a preview is
// made of (redact.PreviewFiles). It is drawn at each start and never leaves
// this process, so no argument of an agent reads as a file.
var fileMark = "straza-file-" + strings.ToLower(rand.Text()) + "-"

// markedFile matches the beginning of such a text.
var markedFile = regexp.MustCompile(`"` + fileMark + `\d+:`)

// fileNameMax is the most bytes of a file's name that an approver reads.
const fileNameMax = 64

// fileWords answers the file f as an approver reads it, for a preview: its
// name, shortened in the middle, its size, its type and the start of its
// SHA-256, behind fileMark and the bytes the name was shortened by.
func fileWords(f filesend.File) string {
	name, left := redact.Middle(redact.Neutralize(redact.Shown(f.Name)), fileNameMax)
	f.Name = name
	return fmt.Sprintf("%s%d:%s", fileMark, left, f)
}

// callFiles are the files of one call. marked are the arguments with
// fileWords in place of each file, for the approval, and without the marks
// for the schema check, which takes a string there. refusal is the sentence
// of a call whose files are refused, and unread says that an argument is no
// file object. Nobody knows what such an argument holds, a file's content
// included, so the record of that call leaves the arguments out. hides is
// where the arguments can hold an upload address, nil for a call without one
// (readAddress).
type callFiles struct {
	list    []sentFile
	marked  json.RawMessage
	refusal string
	unread  bool
	hides   hiding
}

// filesOf reads the files of the call c of the tool t and checks them
// against spec/file-send section 4. A call of a tool that takes no file is
// answered at once.
func filesOf(ctx context.Context, c gatewayCall, t gwTarget) callFiles {
	if t.files == nil && c.upload == nil {
		return callFiles{}
	}
	var out callFiles
	refuse := func(unread bool, format string, args ...any) error {
		out.refusal, out.unread = fmt.Sprintf(format, args...), unread
		return errors.New(out.refusal)
	}
	client, _ := ctx.Value(fileClientKey{}).(bool)
	marked, err := filesend.Walk(t.files, c.args, func(field string, m filesend.Mark, v any) (any, error) {
		if _, text := v.(string); text || !client {
			return nil, refuse(true, fileTextMsg, c.name)
		}
		f, err := filesend.FileOf(v)
		if want := fmt.Sprintf("f%d", len(out.list)+1); err == nil && f.ID != want {
			err = fmt.Errorf("the file %s stands where %s belongs", f.ID, want)
		}
		if err != nil {
			return nil, refuse(true, fileFormMsg, c.name, err)
		}
		if !typeAllowed(m.Types, f.MimeType) || f.Size > m.MaxBytes {
			size, limit := filesend.SizesApart(f.Size, m.MaxBytes)
			return nil, refuse(false, fileMisfitMsg, shownName(f), f.MimeType, size, c.name, filesend.TypeWords(m.Types), limit)
		}
		out.list = append(out.list, sentFile{field: field, mark: m, file: f})
		return fileWords(f), nil
	})
	switch {
	case out.refusal != "":
	case err != nil:
		_ = refuse(true, fileArgsMsg, err)
	case c.upload != nil && len(out.list) == 0:
		_ = refuse(true, fileFormMsg, c.name, "the call gives no file")
	}
	if out.refusal != "" {
		out.list = nil
	}
	out.marked = marked
	return out
}

// shownName is a file's name as a refusal quotes it, cut and in quotes.
func shownName(f filesend.File) string { return fmt.Sprintf("%q", cutQuoted(f.Name, shownNameMax)) }

// typeAllowed reports whether one of types is the type t or a wildcard over
// it. What the bytes are is checked when they come.
func typeAllowed(types []string, t string) bool {
	for _, allowed := range types {
		kind, wild := strings.CutSuffix(allowed, "*")
		if allowed == "*/*" || allowed == t || wild && strings.HasPrefix(t, kind) {
			return true
		}
	}
	return false
}

// askLane ends the rate keys of a first request that describes a file. The
// request with the file spends under the keys of every call, so a server that
// takes one call a second takes both.
const askLane = "|ask"

// lane is what the rate keys of the call c end with.
func (f callFiles) lane(c gatewayCall) string {
	if c.upload == nil && (len(f.list) > 0 || f.refusal != "") {
		return askLane
	}
	return ""
}

// args answers callArgs, the arguments the policy decided without the
// justification, with each file as text.
func (f callFiles) args(callArgs json.RawMessage) json.RawMessage {
	if len(f.list) == 0 {
		return f.preview(callArgs)
	}
	return markedFile.ReplaceAllLiteral(f.preview(callArgs), []byte(`"`))
}

// preview is args for the preview of an approval, which knows the files by
// their mark. An upload address stands in it without its query.
func (f callFiles) preview(callArgs json.RawMessage) json.RawMessage {
	if len(f.list) > 0 {
		callArgs, _ = stripJustification(f.marked)
	}
	return f.hides.of(callArgs)
}

// recorded answers the arguments args for the record of the call, with an
// upload address in them without its query.
func (f callFiles) recorded(args json.RawMessage) json.RawMessage {
	if f.unread {
		return nil
	}
	return f.hides.of(args)
}

// unreadRefusal reports whether msg, the refusal of an approval_request, is
// one of a described call that sets unread, so that its record leaves the
// arguments out too. The refusal of a denied ticket ends in a person's own
// words (deniedWith), which can read like the tail of one.
func unreadRefusal(msg string) bool {
	return strings.HasPrefix(msg, fileArgsHead) && !strings.HasPrefix(msg, addressHead) || strings.HasSuffix(msg, fileClientTail) && !strings.HasPrefix(msg, ticketDeniedHead)
}

// fileRecords is the member files of the record of a call that sends files.
func fileRecords(files []sentFile) []map[string]any {
	out := make([]map[string]any, len(files))
	for i, s := range files {
		sum, _ := base64.RawURLEncoding.DecodeString(s.file.Digest.Value)
		out[i] = map[string]any{"field": s.field, "name": s.file.Name, "type": s.file.MimeType,
			"size": s.file.Size, "sha256": hex.EncodeToString(sum)}
	}
	return out
}

// answerSend asks for the files of a call that may run, with the session it
// was decided under and the approval that lets it run, if any. The answer
// carries a fresh nonce, because the wait for an approval can outlast the one
// that was set before it. It writes no record: the request with the files is
// decided again and has the record of the call.
func (a *App) answerSend(w http.ResponseWriter, id json.RawMessage, session, ref string) {
	w.Header().Set(dpop.HeaderNonce, a.proofs.Nonce(time.Now()))
	data := map[string]string{"session": session}
	if ref != "" {
		data["approval"] = ref
	}
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": filesend.CodeSend, "message": sendFileMsg, "data": data}})
}

// lookGate is the approval gate of a first request that describes a file. It
// asks and waits as the service does, and uses nothing: an approval that is
// there, or that comes while the call waits, stays for the request with the
// files.
type lookGate struct{ *approval.Service }

// ConsumeHold answers the approval that a call would use, unused.
func (g lookGate) ConsumeHold(ctx context.Context, userID, sessionID, setName, ruleID, argvHash string, spec policy.ApproveSpec, confirm bool) (approval.Record, bool, error) {
	return g.UsableHold(ctx, userID, sessionID, setName, ruleID, argvHash, spec, confirm, time.Now())
}

// ConsumeGrant is ConsumeHold for a ticket.
func (g lookGate) ConsumeGrant(ctx context.Context, userID, setName, ruleID, argvHash, _ string, spec policy.ApproveSpec, confirm bool) (approval.Record, bool, error) {
	return g.UsableGrant(ctx, userID, setName, ruleID, argvHash, spec, confirm, time.Now())
}

// ConsumeHeld reports whether the approval a call waited for can be used.
func (g lookGate) ConsumeHeld(_ context.Context, rec approval.Record) (bool, error) {
	return rec.GrantExpiresAt != nil, nil
}

// gateOf is the approval gate of the call c.
func (a *App) gateOf(c gatewayCall) approvalGate {
	if len(c.files) > 0 {
		return lookGate{a.approval}
	}
	return a.approval
}

// afterGate is afterUse for the approval ref that gate answered. Nothing was
// used when the gate only looks, so nothing is spent when the client left.
func (a *App) afterGate(ctx context.Context, gate approvalGate, ruleID, ref string) (string, bool) {
	if _, looks := gate.(lookGate); looks {
		return "", true
	}
	return a.afterUse(ctx, "gateway", ruleID, ref)
}
