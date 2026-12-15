package drafts

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/strazahq/straza/internal/jsonlimit"
	"github.com/strazahq/straza/internal/policy"
)

// The limits of a draft's YAML beside its size: the values of every text
// and the depth of its nesting, the gateway's own, and the keys of one
// mapping. A mapping within maxMappingKeys bounds yaml.v3's comparison of
// every key with every later one, which runs whenever it decodes a mapping
// into a Go value.
const (
	maxDraftValues = jsonlimit.MaxValues
	maxDraftDepth  = jsonlimit.MaxDepth
	maxMappingKeys = 1000
	// maxExpandedBytes bounds the text of a draft's scalars and written
	// tags, counting what aliases repeat, at twice the draft's own limit.
	maxExpandedBytes = 2 * maxDraftBytes
)

// codeDraftYAML is the refusal of a draft whose YAML passes a limit.
const codeDraftYAML = "draft.yaml"

// smallMapping is the most keys a mapping compares pair by pair for a
// repeat, which allocates nothing. A larger one keeps a set of its keys.
const smallMapping = 8

// Read is the YAML of one draft read once: yaml.v3's node tree of every
// text a step of ParseBundle, Intake or Check reads, by text, and the
// policy document of every PolicySet text, so each step of a call, and a
// door's ParseBundle and Intake, take the tree or the document in place of
// reading the text again. A door makes its Read with ReadYAML. The zero
// Read holds nothing yet, a nil Read reads a text again each time a step
// asks, and a Read is not safe for concurrent use.
type Read struct {
	trees map[string]treeRead
	sets  map[string]setRead
}

// treeRead is the documents yaml.v3 read from one text, empty ones
// included, and the error it stopped at.
type treeRead struct {
	docs []*yaml.Node
	err  error
}

// setRead is what the policy parser answers for one text.
type setRead struct {
	doc policy.Document
	err error
}

// DraftSize measures a draft's text as a door holds it before reading any
// of it as YAML: every document text, the kind, name, op and document of
// every item sent as an item, and the note. It answers that size in bytes,
// and Intake's draft.size refusal when it is more than 1 MiB, or nil. A
// door asks it first, so no parse runs on a draft too large, and Intake
// measures the items again once the documents are read.
func DraftSize(documents []string, items []Item, note string) (int, []Finding) {
	size := len(note)
	for _, text := range documents {
		size += len(text)
	}
	for _, it := range items {
		size += len(it.Kind) + len(it.Name) + len(it.Op) + len(it.Doc)
	}
	if size > maxDraftBytes {
		return size, []Finding{sizeRefusal(size)}
	}
	return size, nil
}

// ReadYAML reads texts, the YAML a door holds of one draft, once into
// yaml.v3's node tree and walks every tree once, before anything decodes a
// text into a Go value, and answers the Read that keeps the trees. It
// refuses, as draft.yaml, a key that one mapping repeats, more than 100,000
// values across the texts, each alias counting what it names each time it
// appears, more than 2 MiB of text in its scalars and written tags, keys
// included, counted the same way, nesting deeper than 128 levels, and a
// mapping of more than 1,000 keys, and answers nil and the first refusal
// then. A text yaml.v3 cannot read is left to ParseBundle and Intake, which
// refuse it in their words.
func ReadYAML(texts ...string) (*Read, []Finding) {
	r := new(Read)
	var w yamlWalk
	for _, text := range texts {
		// yaml.v3 writes a %TAG directive's prefix into the tag of every
		// node that names its handle while it reads, so 55,000 nodes under
		// a 550 KB prefix cost gigabytes before the walk can count them.
		// No document of a draft needs one, so it is refused unread, and so
		// is a text yaml.v3 would read as UTF-16, which this check cannot.
		if utf16Text(text) {
			return nil, []Finding{*utf16Refusal()}
		}
		if holdsTagDirective(text) {
			return nil, []Finding{*tagDirectiveRefusal()}
		}
		docs, _ := r.documents(text)
		if f := w.documents(docs); f != nil {
			return nil, []Finding{*f}
		}
	}
	return r, nil
}

// documents answers the documents of text as a yaml.v3 Decoder reads them,
// read once for the Read r and again for each ask of a nil Read.
func (r *Read) documents(text string) ([]*yaml.Node, error) {
	if r == nil {
		return readDocuments(text)
	}
	t, ok := r.trees[text]
	if !ok {
		t.docs, t.err = readDocuments(text)
		if r.trees == nil {
			r.trees = map[string]treeRead{}
		}
		r.trees[text] = t
	}
	return t.docs, t.err
}

// first answers the first document of text as yaml.Unmarshal reads it into
// a node: an empty node when text holds no document, and the error when
// its first document does not read.
func (r *Read) first(text string) (*yaml.Node, error) {
	docs, err := r.documents(text)
	switch {
	case len(docs) > 0:
		return docs[0], nil
	case err != nil:
		return nil, err
	}
	return &yaml.Node{}, nil
}

// policy answers the PolicySet text as the policy parser reads it, parsed
// once for the Read r.
func (r *Read) policy(text string) (policy.Document, error) {
	if r == nil {
		return policy.Parse([]byte(text))
	}
	s, ok := r.sets[text]
	if !ok {
		s.doc, s.err = policy.Parse([]byte(text))
		if r.sets == nil {
			r.sets = map[string]setRead{}
		}
		r.sets[text] = s
	}
	return s.doc, s.err
}

// readDocuments reads every document of text into yaml.v3's node tree, as
// a Decoder reads them, empty ones included, and answers the documents read
// before an error with the error.
func readDocuments(text string) ([]*yaml.Node, error) {
	var docs []*yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		n := new(yaml.Node)
		err := dec.Decode(n)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return docs, err
		}
		docs = append(docs, n)
	}
}

// yamlWalk is one walk of a draft's trees against the limits of its YAML:
// the values and the bytes of text counted so far, and the shape of every
// anchored node it walked, which each alias of it adds again.
type yamlWalk struct {
	values, bytes int
	anchors       map[*yaml.Node]yamlShape
}

// yamlShape is what one node holds: its values and the bytes of text of its
// scalars, keys included, each counting what its aliases name, and the
// levels of mappings and lists it nests, itself included.
type yamlShape struct{ values, bytes, levels int }

// documents walks docs and answers the first limit they pass, or nil.
func (w *yamlWalk) documents(docs []*yaml.Node) *Finding {
	for _, doc := range docs {
		if _, f := w.node(doc, 0); f != nil {
			return f
		}
	}
	return nil
}

// node walks n, found under depth mappings and lists, and answers its
// shape, or the refusal of the first limit it passes. A mapping's own
// rules come before its keys and values are walked. An alias adds the
// shape its anchor's walk recorded, so a repeat costs no walk and no
// memory, and an alias inside the node it names, which never ends, counts
// as more values than the limit. The bytes of text pass maxExpandedBytes
// only through aliases: a door refused more than maxDraftBytes of text
// already, and an escape such as \L grows two bytes of text to three. A
// parser that writes a key or a tag into an error once for each alias of
// its node writes no more than that.
func (w *yamlWalk) node(n *yaml.Node, depth int) (yamlShape, *Finding) {
	if n.Kind == yaml.AliasNode {
		s, ok := w.anchors[n.Alias]
		if w.values += s.values; !ok || w.values > maxDraftValues {
			return s, valuesRefusal()
		}
		if w.bytes += s.bytes; w.bytes > maxExpandedBytes {
			return s, bytesRefusal()
		}
		if depth+s.levels > maxDraftDepth {
			return s, depthRefusal(n.Line)
		}
		return s, nil
	}
	var s yamlShape
	if n.Kind != yaml.DocumentNode {
		if s.values, w.values = 1, w.values+1; w.values > maxDraftValues {
			return s, valuesRefusal()
		}
	}
	// A parser writes a scalar's value and a tag written out into its
	// errors, once for each alias of the node that holds them.
	if n.Kind == yaml.ScalarNode {
		s.bytes = len(n.Value)
	}
	if n.Style&yaml.TaggedStyle != 0 {
		s.bytes += len(n.Tag)
	}
	if w.bytes += s.bytes; w.bytes > maxExpandedBytes {
		return s, bytesRefusal()
	}
	own := 0
	if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
		if own, depth = 1, depth+1; depth > maxDraftDepth {
			return s, depthRefusal(n.Line)
		}
	}
	if n.Kind == yaml.MappingNode {
		if f := mappingRefusal(n); f != nil {
			return s, f
		}
	}
	for _, c := range n.Content {
		cs, f := w.node(c, depth)
		if f != nil {
			return s, f
		}
		s.values += cs.values
		s.bytes += cs.bytes
		s.levels = max(s.levels, cs.levels)
	}
	s.levels += own
	if n.Anchor != "" {
		if w.anchors == nil {
			w.anchors = map[*yaml.Node]yamlShape{}
		}
		w.anchors[n] = s
	}
	return s, nil
}

// yamlKey is a mapping key as yaml.v3 compares keys for a repeat: its kind
// and its text.
type yamlKey struct {
	kind  yaml.Kind
	value string
}

// mappingRefusal refuses the mapping n for a key that repeats an earlier
// one, or for its key past maxMappingKeys, whichever comes first, and
// answers nil for a mapping within both rules. The set of keys a large
// mapping keeps holds only the keys before its first repeat.
func mappingRefusal(n *yaml.Node) *Finding {
	pairs := n.Content
	if len(pairs) <= 2*smallMapping {
		for j := 2; j < len(pairs); j += 2 {
			for i := 0; i < j; i += 2 {
				if pairs[i].Kind == pairs[j].Kind && pairs[i].Value == pairs[j].Value {
					return repeatRefusal(pairs[j], pairs[i])
				}
			}
		}
		return nil
	}
	seen := map[yamlKey]*yaml.Node{}
	for j := 0; j < len(pairs); j += 2 {
		k := yamlKey{pairs[j].Kind, pairs[j].Value}
		if first, ok := seen[k]; ok {
			return repeatRefusal(pairs[j], first)
		}
		if len(seen) == maxMappingKeys {
			f := refusal(codeDraftYAML, "", fmt.Sprintf("The mapping at line %d holds more than 1,000 keys.", n.Line), "Split it into smaller mappings.")
			return &f
		}
		seen[k] = pairs[j]
	}
	return nil
}

// repeatRefusal refuses the key again, which repeats the key first, naming
// first's line only when it is another line.
func repeatRefusal(again, first *yaml.Node) *Finding {
	sentence := fmt.Sprintf("Line %d repeats the key %q that line %d already set.", again.Line, again.Value, first.Line)
	if again.Line == first.Line {
		sentence = fmt.Sprintf("Line %d repeats the key %q, which the same line already set.", again.Line, again.Value)
	}
	f := refusal(codeDraftYAML, "", sentence, "Keep one of the two.")
	return &f
}

// valuesRefusal refuses a draft of more than 100,000 values.
func valuesRefusal() *Finding {
	f := refusal(codeDraftYAML, "", "The draft holds more than 100,000 values, counting the ones its aliases repeat.", "Split it into smaller drafts.")
	return &f
}

// bytesRefusal refuses a draft whose aliases repeat its text past 2 MiB.
func bytesRefusal() *Finding {
	f := refusal(codeDraftYAML, "", "The draft holds more than 2 MiB of text, counting what its aliases repeat.", "Split it into smaller drafts.")
	return &f
}

// depthRefusal refuses a draft that nests deeper than 128 levels at line.
func depthRefusal(line int) *Finding {
	f := refusal(codeDraftYAML, "", fmt.Sprintf("The draft nests deeper than 128 levels at line %d.", line), "Flatten that part of the document.")
	return &f
}

// holdsTagDirective reports whether text holds a %TAG directive where
// yaml.v3 reads one: at the start of the text or after any of the five line
// breaks it reads, a line feed, a carriage return, U+0085, U+2028 and
// U+2029, each start with or without the UTF-8 byte order mark yaml.v3
// skips there.
func holdsTagDirective(text string) bool {
	for at := 0; ; at++ {
		i := strings.Index(text[at:], "%TAG")
		if i < 0 {
			return false
		}
		at += i
		before := strings.TrimSuffix(text[:at], "\uFEFF")
		for _, br := range []string{"\n", "\r", "\u0085", "\u2028", "\u2029"} {
			if before == "" || strings.HasSuffix(before, br) {
				return true
			}
		}
	}
}

// utf16Text reports whether text starts with a UTF-16 byte order mark, by
// which yaml.v3 reads the text as UTF-16.
func utf16Text(text string) bool {
	return strings.HasPrefix(text, "\xFE\xFF") || strings.HasPrefix(text, "\xFF\xFE")
}

// utf16Refusal refuses a draft written in UTF-16.
func utf16Refusal() *Finding {
	f := refusal(codeDraftYAML, "", "The draft is written in UTF-16, and a draft must be UTF-8.", "Save it as UTF-8 and send it again.")
	return &f
}

// tagDirectiveRefusal refuses a draft that holds a %TAG directive.
func tagDirectiveRefusal() *Finding {
	f := refusal(codeDraftYAML, "", "The draft holds a %TAG directive, which a draft may not use.", "Write each tag out in full, or leave the directive out.")
	return &f
}
