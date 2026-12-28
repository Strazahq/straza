package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/strazahq/straza/internal/manager"
	"github.com/strazahq/straza/internal/openapi"
)

// maxOpenAPIBody is the most bytes of an OpenAPI file the import route
// reads, openapiTooLargeMsg its 413, and openapiCappedMsg the 413 of a body
// over a lower server.maxBodyBytes, with that limit.
const (
	maxOpenAPIBody     = 1 << 20
	openapiTooLargeMsg = "this route reads an OpenAPI file of at most 1 MiB, and this one is larger. Pick the part you need on your machine: strazactl apps import --openapi FILE --tag TAG -o server.yaml writes the server with only those tools. Then hand it in with strazactl drafts create -f server.yaml"
	openapiCappedMsg   = "this server reads a request body of at most %s (server.maxBodyBytes), and this file is larger. Convert it on your machine with strazactl apps import --openapi"
)

// The charge of the import route for an OpenAPI file, before openapi.Read
// runs: a fixed part, also for an empty body, and a number for each byte,
// by the format openapi.IsJSON tells. Each pair is at least a tenth above
// the peak heap of Read and the encode of its answer for the worst file
// built at each size: tools, a tool for each operation of a short summary,
// or dense, a YAML flow mapping of keys without values at the mark limit.
//
//	size      JSON              YAML
//	50 KiB    -                 11.23 MiB dense
//	100 KiB    8.64 MiB tools   22.11 MiB dense
//	200 KiB   14.16 MiB tools   42.93 MiB dense
//	400 KiB   28.22 MiB tools   49.43 MiB tools
//	1 MiB     66.44 MiB tools   57.17 MiB tools
const (
	openapiJSONFixed   = 2332 << 10
	openapiJSONPerByte = 74
	openapiYAMLFixed   = 40 << 20
	openapiYAMLPerByte = 37
)

// openapiCost answers the charge of the import route for the file raw.
func openapiCost(raw []byte) int64 {
	if openapi.IsJSON(raw) {
		return openapiJSONFixed + int64(len(raw))*openapiJSONPerByte
	}
	return openapiYAMLFixed + int64(len(raw))*openapiYAMLPerByte
}

// openapiBusyMsg refuses an OpenAPI file that does not fit the memory
// budget of requests in flight, and openapiOverMsg one whose cost alone is
// above the whole budget while other requests run. The route answers
// either with HTTP 429 and Retry-After 2.
const (
	openapiBusyMsg = "Straza: this file was not read, because this Straza server is handling as many large requests as its memory allows right now. Nothing was stored. Try again in a few seconds."
	openapiOverMsg = "Straza: this file was not read, because it needs more memory than this Straza server has for one request while other requests are running. Nothing was stored. Convert it on your machine with strazactl apps import --openapi, or ask an admin to raise the server's memory limit."
)

// openapiImportAnswer is the answer of the OpenAPI import route: what
// openapi.Read drafted from the file, with every list present.
type openapiImportAnswer struct {
	Name           string                  `json:"name"`
	Title          string                  `json:"title"`
	Version        string                  `json:"version"`
	BaseURL        string                  `json:"base_url"`
	Servers        []string                `json:"servers"`
	Credential     *manager.CredentialSpec `json:"credential"`
	CredentialNote string                  `json:"credential_note"`
	Tools          []openapiToolAnswer     `json:"tools"`
	LeftOut        []openapiLeftOutAnswer  `json:"left_out"`
	Incomplete     bool                    `json:"incomplete"`
}

// openapiToolAnswer is one tool, in the manifest's own JSON form, with the
// operation's tags, the notes of its conversion and the names some notes
// are about.
type openapiToolAnswer struct {
	Tool  manager.RestTool    `json:"tool"`
	Tags  []string            `json:"tags"`
	Notes []string            `json:"notes"`
	Names map[string][]string `json:"names,omitempty"`
}

// openapiLeftOutAnswer is one operation the manifest cannot express, and
// why.
type openapiLeftOutAnswer struct {
	Method string   `json:"method"`
	Path   string   `json:"path"`
	Reason string   `json:"reason"`
	Tags   []string `json:"tags"`
}

// handleAppsImportOpenAPI reads the body as one OpenAPI file, JSON or YAML
// whatever its content type, under the server name of the query parameter
// name, and answers what openapi.Read drafts from it. It selects nothing,
// builds no manifest, stores nothing and writes no record. A name the
// manifest's rule refuses answers 422 before the body is read. A request
// that declares more than maxOpenAPIBody, or than a lower
// server.maxBodyBytes, answers 413 naming that limit before a byte of it is
// read, and one whose body passes it answers so once the read stops. The
// read is charged to the memory budget before it runs, and a charge that
// does not fit answers 429 as the drafts routes do, counted at the door
// import.
func (a *App) handleAppsImportOpenAPI(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if err := openapi.CheckName(name); err != nil {
		apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if c := a.cfg.Server.MaxBodyBytes; c > 0 && c < maxOpenAPIBody && r.ContentLength > c {
		apiError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(openapiCappedMsg, manager.SizeWords(c)))
		return
	}
	if r.ContentLength > maxOpenAPIBody {
		apiError(w, http.StatusRequestEntityTooLarge, openapiTooLargeMsg)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOpenAPIBody))
	var capped *http.MaxBytesError
	switch {
	case errors.As(err, &capped) && capped.Limit >= maxOpenAPIBody:
		apiError(w, http.StatusRequestEntityTooLarge, openapiTooLargeMsg)
		return
	case errors.As(err, &capped):
		apiError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(openapiCappedMsg, manager.SizeWords(capped.Limit)))
		return
	case err != nil:
		apiError(w, http.StatusBadRequest, "read body failed")
		return
	}
	cost := openapiCost(raw)
	lease, ok := a.mem.charge(cost)
	if !ok {
		a.mem.refuse("import")
		refuseDraftBusy(w, a.mem.refusalMsg(cost, openapiBusyMsg, openapiOverMsg))
		return
	}
	defer lease.release()
	d, err := openapi.Read(raw, openapi.RouteLimits, name)
	if err != nil {
		apiError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, importAnswer(d))
}

// importAnswer answers the route's JSON of d, with an empty list where d
// holds none.
func importAnswer(d *openapi.Document) openapiImportAnswer {
	ans := openapiImportAnswer{Name: d.Name, Title: d.Title, Version: d.Version, BaseURL: d.BaseURL, Incomplete: d.Incomplete,
		Servers: orEmpty(d.Servers), Credential: d.Credential, CredentialNote: d.CredentialNote,
		Tools: make([]openapiToolAnswer, 0, len(d.Tools)), LeftOut: make([]openapiLeftOutAnswer, 0, len(d.LeftOut))}
	for _, t := range d.Tools {
		ans.Tools = append(ans.Tools, openapiToolAnswer{Tool: t.Rest, Tags: orEmpty(t.Tags), Notes: orEmpty(t.Notes), Names: t.Names})
	}
	for _, l := range d.LeftOut {
		ans.LeftOut = append(ans.LeftOut, openapiLeftOutAnswer{Method: l.Method, Path: l.Path, Reason: l.Reason, Tags: orEmpty(l.Tags)})
	}
	return ans
}

// orEmpty answers s, or an empty list for nil, so JSON writes [] and not
// null.
func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
