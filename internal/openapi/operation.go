package openapi

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unsafe"

	"github.com/strazahq/straza/internal/manager"
)

// reader holds the state of one Read.
type reader struct {
	root    map[string]any
	swagger bool
	// budget is eight times the file's bytes. used counts, for good, what
	// Read keeps: the bytes in JSON of what it answers and the bytes of
	// each entry of its memos, at the moment each is stored (keep). Nothing
	// stored is given back, also when its operation ends as left out.
	budget, used int64
	// workLimit is 16 times the file's bytes. work counts, for good, each
	// element the reader visits, copies, compares or measures at the moment
	// it does (spend): a value, a key, an entry of a list, and for a text it
	// scans each 16 bytes. Nothing is given back when an operation ends as
	// left out. Once work passes workLimit, or keep finds no room, Read
	// stops.
	workLimit, work int64
	stopped         bool
	memo            map[refKey]converted
	seen            map[schemaKey]converted
	items           map[unsafe.Pointer]*pathItem
	open            map[string]bool // the references being converted, inside each other
	mode            fileMode        // where the schema that is being converted stands
	// server is the name the tool names are measured beside and checked
	// under: the Document's, or openapi when it has none, which Manifest
	// then refuses.
	server     string
	taken      map[string]bool // the tool names given so far
	serverURLs []string        // the addresses at the file's top that Read kept
	named      int             // every address the file names, the dropped ones too
	apiKeys    map[string]bool // in and name of each apiKey scheme, a header name in lower case
}

func newReader(root map[string]any, swagger bool, size int, name string) *reader {
	if name == "" {
		name = "openapi"
	}
	return &reader{root: root, swagger: swagger, budget: 8 * int64(size), used: answerJSON, workLimit: 16 * int64(size), server: name,
		memo: map[refKey]converted{}, seen: map[schemaKey]converted{}, items: map[unsafe.Pointer]*pathItem{},
		open: map[string]bool{}, taken: map[string]bool{}, apiKeys: map[string]bool{}}
}

// spend adds n elements to the work, and textWork the work of scanning the
// text s.
func (r *reader) spend(n int) { r.work = sat(r.work, int64(n)) }

func (r *reader) textWork(s string) { r.spend(len(s)/16 + 1) }

// over reports whether the work passed its limit.
func (r *reader) over() bool { return r.work > r.workLimit }

// keep charges n bytes of what Read keeps against the budget, for good, and
// reports false, charging nothing, when they do not fit.
func (r *reader) keep(n int64) bool {
	if sat(r.used, n) > r.budget {
		return false
	}
	r.used += n
	return true
}

// entryBytes is about what one entry of a map or a list that the reader
// keeps holds in memory, and memoBytes what one entry of a memo holds
// beside the maps it names.
const (
	entryBytes = 48
	memoBytes  = 64
)

// The bytes JSON writes, at most, in the route's answer: its own fields
// with the server name, and around the texts of one tool, of one
// parameter and of one operation left out.
const (
	answerJSON = 320
	toolJSON   = 176
	paramJSON  = 120
	leftJSON   = 48
)

// draft is one operation on its way to a tool.
type draft struct {
	Tool
	size      int64          // about the bytes of the tool, counted before it is written
	notes     notes          // the marks for the reviewer
	full      string         // the tool name before any cut
	bodyParam map[string]any // a Swagger 2 body parameter
	form      []map[string]any
	guessed   []string
	headers   []string
	plain     *draft // the same draft with the body that a form with a file took the place of
}

var (
	// methods are the operation keys of a path item.
	methods = map[string]bool{"get": true, "put": true, "post": true, "delete": true, "options": true, "head": true, "patch": true, "trace": true, "query": true}
	plusRe  = regexp.MustCompile(`\{\+([^{}]*)\}`)
	// braces drops the braces of a path's places, built once because a
	// Replacer allocates kilobytes when it is built.
	braces = strings.NewReplacer("{", "", "}", "")
)

// operations converts every operation of the file, in the order of its
// paths and then its methods, into a tool or a LeftOut, until the budget
// stops it. A path whose operations the file does not hold is a LeftOut
// without a method.
func (r *reader) operations(d *Document) {
	paths := mapOf(r.root["paths"])
	r.spend(len(paths))
	for _, p := range sortedKeys(paths) {
		if r.stopped {
			break
		}
		r.textWork(p)
		if strings.HasPrefix(p, "x-") {
			continue
		}
		m, why := r.deref(paths[p])
		if why == "" && m == nil {
			why = reasonNotOp
		}
		var item *pathItem
		if why == "" {
			item, why = r.pathItem(m)
		}
		if why != "" {
			r.leave(d, LeftOut{Path: p, Reason: why})
			continue
		}
		for _, o := range item.ops {
			r.operation(d, p, o.method, o.v, item)
		}
	}
	sort.SliceStable(d.Tools, func(i, j int) bool {
		a, b := d.Tools[i].Rest.Request, d.Tools[j].Rest.Request
		return a.Path < b.Path || a.Path == b.Path && a.Method < b.Method
	})
	sort.SliceStable(d.LeftOut, func(i, j int) bool {
		a, b := d.LeftOut[i], d.LeftOut[j]
		return a.Path < b.Path || a.Path == b.Path && a.Method < b.Method
	})
	d.Incomplete = r.stopped
}

// pathItem is what a path item gives each of its operations, worked out
// once for the item, which many paths may name by reference: its
// operations in order, whether it names servers of its own, and its
// parameters sorted out.
type pathItem struct {
	ops    []itemOp
	own    bool
	params paramSet
}

// itemOp is one operation of a path item: its method and its entry.
type itemOp struct {
	method string
	v      any
}

// pathItem answers what the path item m gives its operations, from the
// memo when another path named m before, or why its operations cannot be
// read when the budget has no room to keep it.
func (r *reader) pathItem(m map[string]any) (*pathItem, string) {
	key := reflect.ValueOf(m).UnsafePointer()
	if it, ok := r.items[key]; ok {
		return it, ""
	}
	it := &pathItem{own: r.ownServer(m["servers"])}
	r.spend(len(m))
	for _, k := range sortedKeys(m) {
		if methods[k] {
			it.ops = append(it.ops, itemOp{strings.ToUpper(k), m[k]})
		}
	}
	extra := mapOf(m["additionalOperations"])
	r.spend(len(extra))
	for _, k := range sortedKeys(extra) {
		r.textWork(k)
		it.ops = append(it.ops, itemOp{strings.ToUpper(k), extra[k]})
	}
	list, at, why := r.derefParams(m["parameters"], nil, nil)
	it.params = r.sortParams(list, at, why)
	if !r.keep(memoBytes + entryBytes*int64(len(it.ops)+len(list))) {
		return nil, reasonBudget
	}
	r.items[key] = it
	return it, ""
}

// operation adds one operation to the tools, or to LeftOut with the reason,
// unless the budget stopped Read. An operation during which the work
// passed its limit stops Read, whatever its conversion answered.
func (r *reader) operation(d *Document, path, method string, v any, item *pathItem) {
	if r.stopped {
		return
	}
	op := mapOf(v)
	why := reasonNotOp
	var dr draft
	if op != nil {
		if dr, why = r.convert(path, method, op, item); why == "" {
			why = r.admit(&dr)
		}
	}
	if r.over() {
		why = reasonBudget
	}
	if why != "" {
		r.leave(d, LeftOut{Method: method, Path: path, Reason: why, Tags: r.texts(op["tags"])})
		return
	}
	d.Tools = append(d.Tools, dr.Tool)
}

// texts is texts, counting each entry of the list.
func (r *reader) texts(v any) []string {
	r.spend(len(listOf(v)))
	return texts(v)
}

// leave adds l to LeftOut and counts its bytes against the budget. When
// they do not fit, or l is an operation that passed the budget as a tool,
// it adds l without its tags and with reasonBudget, and stops Read.
func (r *reader) leave(d *Document, l LeftOut) {
	r.textWork(l.Path)
	r.textWork(l.Reason)
	size := sat(leftJSON+jsonLen(l.Method)+jsonLen(l.Reason), sat(jsonLen(l.Path), r.tagsJSON(l.Tags)))
	if l.Reason == reasonBudget || sat(r.used, size) > r.budget {
		r.stopped = true
		l.Reason, l.Tags = reasonBudget, nil
	} else {
		r.used += size
	}
	d.LeftOut = append(d.LeftOut, l)
}

// tagsJSON answers the bytes JSON writes for the texts of a list, and
// counts their work.
func (r *reader) tagsJSON(list []string) int64 {
	n := int64(0)
	for _, s := range list {
		r.textWork(s)
		n = sat(n, jsonLen(s)+3)
	}
	return n
}

// convert drafts the tool of one operation, or answers why it stays out.
func (r *reader) convert(path, method string, op map[string]any, item *pathItem) (draft, string) {
	var dr draft
	switch {
	case !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, method):
		return dr, fmt.Sprintf(reasonMethod, method)
	case item.own || r.ownServer(op["servers"]):
		return dr, reasonServer
	}
	raw := text(op["description"])
	r.textWork(raw)
	desc := strings.TrimSpace(raw)
	if desc == "" {
		raw = text(op["summary"])
		r.textWork(raw)
		desc = strings.TrimSpace(raw)
	}
	if desc == "" {
		return dr, reasonNoText
	}
	desc = dr.cut(desc, 1024)
	if op["deprecated"] == true {
		dr.notes |= noteDeprecated
	}
	r.textWork(path)
	reqPath, slashes := placePath(path)
	access := "write"
	switch method {
	case "GET":
		access = "read"
	case "DELETE":
		access = "destructive"
	}
	dr.Tags = r.texts(op["tags"])
	dr.Rest = manager.RestTool{Access: access, Description: desc, Request: manager.RestRequest{Method: method, Path: reqPath}}
	id := text(op["operationId"])
	r.textWork(id)
	dr.full = fullName(id, method, reqPath)
	dr.size = sat(toolJSON+jsonLen(desc), sat(jsonLen(reqPath), r.tagsJSON(dr.Tags)))
	if why := r.params(&dr, op, item, slashes); why != "" {
		return dr, why
	}
	r.unsentHeaders(&dr, raw)
	return dr, r.body(&dr, op)
}

// admit names the draft and takes it as a tool, or answers why not: the
// tool would pass the file's budget, or the manifest's rules for one tool
// refuse it. The bytes of a tool are counted from what it holds without
// writing it, so a reference bomb is never unfolded. Only a tool it takes
// counts against the budget. When the rules refuse a form with a file that
// took the place of a plain body, the tool has the plain body instead.
func (r *reader) admit(dr *draft) string {
	name, short := r.name(dr.full, dr.Rest.Request.Method, dr.Rest.Request.Path)
	if short {
		dr.notes |= noteShortened
	}
	dr.Rest.Name, dr.Notes, dr.Names = name, dr.notes.list(), dr.names()
	size := sat(dr.size, sat(int64(len(name)), sat(r.tagsJSON(dr.Notes), sat(r.tagsJSON(dr.guessed), r.tagsJSON(dr.headers)))))
	if sat(r.used, size) > r.budget {
		return reasonBudget
	}
	// The manifest's check reads every part of the tool once, about one
	// element for each 16 bytes it holds.
	r.spend(int(size/16) + 1)
	if why := manager.CheckRestTool(r.server, dr.Rest); why != "" {
		if dr.plain != nil {
			*dr = *dr.plain
			return r.admit(dr)
		}
		return fmt.Sprintf(reasonRefused, why)
	}
	r.used += size
	r.taken[name] = true
	return ""
}

// ownServer reports whether an operation or a path item names servers of
// its own, other than the file's, comparing the addresses one by one
// until the first that differs, each compare counted.
func (r *reader) ownServer(v any) bool {
	list := listOf(v)
	if len(list) == 0 {
		return false
	}
	if r.swagger {
		r.spend(len(r.serverURLs))
		return len(list) != len(r.serverURLs) || !slices.EqualFunc(list, r.serverURLs, func(s any, u string) bool { return text(mapOf(s)["url"]) == u })
	}
	top := listOf(r.root["servers"])
	if len(list) != len(top) {
		return true
	}
	for i := range list {
		r.spend(1)
		if text(mapOf(list[i])["url"]) != text(mapOf(top[i])["url"]) {
			return true
		}
	}
	return false
}

// placePath answers the path without its #fragment and with each {+name}
// written {name}, and the names that were {+name}, which take slashes.
func placePath(p string) (string, map[string]bool) {
	if i := strings.IndexByte(p, '#'); i >= 0 {
		p = p[:i]
	}
	if !strings.Contains(p, "{+") {
		return p, nil
	}
	slashes := map[string]bool{}
	for _, m := range plusRe.FindAllStringSubmatch(p, -1) {
		slashes[m[1]] = true
	}
	return plusRe.ReplaceAllString(p, "{$1}"), slashes
}

// fullName answers the operationId, or without one the method in lower
// case and the path's segments without braces, joined by underscores, with
// every character a tool name cannot hold turned into an underscore.
func fullName(id, method, path string) string {
	if id == "" {
		parts := []string{strings.ToLower(method)}
		for _, seg := range strings.Split(path, "/") {
			if seg = braces.Replace(seg); seg != "" {
				parts = append(parts, seg)
			}
		}
		id = strings.Join(parts, "_")
	}
	return strings.Map(func(c rune) rune {
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '.' || c == '-' {
			return c
		}
		return '_'
	}, id)
}

// name answers the tool name for the full name and whether it was cut. A
// name longer than the room beside the server name is cut and ends in an
// underscore and six hex digits of the SHA-256 of the full name. A name
// already given gets the same suffix, and when that is given too, one of
// the full name, the method and the path, because two operations can share
// an operationId.
func (r *reader) name(full, method, path string) (string, bool) {
	room := min(61, 62-len(r.server))
	keep := min(max(room-7, 0), len(full))
	name, short := full, false
	if len(full) > room {
		name, short = full[:keep]+"_"+hash6(full), true
	}
	for i := 0; r.taken[name]; i++ {
		seed := full
		if i > 0 {
			seed += " " + method + " " + path
		}
		if i > 1 {
			seed += " " + strconv.Itoa(i)
		}
		name = full[:keep] + "_" + hash6(seed)
	}
	return name, short
}

func hash6(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:3])
}
