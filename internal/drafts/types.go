// Package drafts is the pure core of config drafts: the documents a draft
// carries, and the verdict the server computes when it checks a draft
// against live state. The package reads no store, opens no connection and
// starts no process: every input arrives as a value, so one set of checks
// serves a draft, a direct admin write and an agent's status read alike.
package drafts

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// Kind names the kind of config object a draft item carries.
type Kind string

// The kinds a draft may carry. An App is the app.yaml manifest of an MCP
// server, a Role is the spec/objects Role document with its access row and
// what it implies, and a PolicySet is the policy document.
const (
	KindApp       Kind = "App"
	KindRole      Kind = "Role"
	KindPolicySet Kind = "PolicySet"
)

// Op is what an item does to its object when the draft is published.
type Op string

// The item operations: put creates the object or replaces it with the
// item's document, remove deletes it, and off stores a PolicySet turned off
// with the item's document as its text, since turning a set off changes
// enforcement and put and remove cannot say it.
const (
	OpPut    Op = "put"
	OpRemove Op = "remove"
	OpOff    Op = "off"
)

// Fingerprint is the hex sha256 of an object's config fields as live state
// holds them. It is empty when the object does not exist.
type Fingerprint string

// Item is one object a draft creates, changes or removes. Doc is the object's
// canonical document and is empty for a removal. Base is the object's
// fingerprint when the server last checked the draft, so a publish can refuse
// when live state moved since. Number is the number ParseBundle gave the
// item's document, counted from 1 across every text, and 0 for an item that
// came in another form. It is never stored or sent.
type Item struct {
	Kind   Kind        `json:"kind"`
	Name   string      `json:"name"`
	Op     Op          `json:"op"`
	Doc    string      `json:"doc,omitempty"`
	Base   Fingerprint `json:"base,omitempty"`
	Number int         `json:"-"`
}

// Object is the item's display key, such as App/github.
func (it Item) Object() string { return string(it.Kind) + "/" + it.Name }

// Door names how a draft came in.
type Door string

// The doors. A direct admin route makes a one-item draft and publishes it in
// the same request, so its door is api.
const (
	DoorConsole   Door = "console"
	DoorStrazactl Door = "strazactl"
	DoorAgent     Door = "straza-app"
	DoorAppsDir   Door = "apps-directory"
	DoorAPI       Door = "api"
)

// Principal is who wrote a revision of a draft or publishes it, as the server
// authenticated them. Via is login, session, api-token, file or upgrade, and
// Client is the client that made the request.
type Principal struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	Agent       bool   `json:"agent"`
	Via         string `json:"via"`
	Client      string `json:"client"`
	SponsorID   string `json:"sponsor_id,omitempty"`
	SponsorName string `json:"sponsor,omitempty"`
}

// State is where a draft stands.
type State string

// The draft states. Only an open draft can be revised, checked or published.
const (
	StateOpen      State = "open"
	StatePublished State = "published"
	StateDiscarded State = "discarded"
	StateExpired   State = "expired"
)

// Draft is a set of items that publish together or not at all. Note is the
// proposer's own words and is never a check. Authors lists every principal
// that wrote a revision, oldest first. Source is the file path when the apps
// directory proposed the draft, Refusal why its file became no items, a
// sentence and, on a line after it, its fix when it has one, and Reverts is
// the id of the published draft an undo reverses.
type Draft struct {
	ID       string      `json:"id"`
	Revision int         `json:"revision"`
	State    State       `json:"state"`
	Door     Door        `json:"door"`
	Source   string      `json:"source,omitempty"`
	Refusal  string      `json:"refusal,omitempty"`
	Note     string      `json:"note,omitempty"`
	Authors  []Principal `json:"authors"`
	Items    []Item      `json:"items"`
	Reverts  string      `json:"reverts,omitempty"`
}

// Class sorts a finding of the verdict.
type Class string

// The classes. A refusal blocks publish. A risk widens access and needs the
// publisher's acknowledgment. A warning says what will not work yet. An
// unchecked line says what Straza could not check without contacting or
// starting something. Passed and info lines only inform.
const (
	ClassRefused   Class = "refused"
	ClassRisk      Class = "risk"
	ClassWarning   Class = "warning"
	ClassUnchecked Class = "unchecked"
	ClassPassed    Class = "passed"
	ClassInfo      Class = "info"
)

// Ack is how a publisher acknowledges a risk: a tick when republishing the
// old state undoes the change, the typed text when it cannot.
type Ack string

// The acknowledgment kinds.
const (
	AckTick  Ack = "tick"
	AckTyped Ack = "typed"
)

// Finding is one line of a verdict. Before and After describe a change in
// plain words. Typed is the text a publisher types for an AckTyped risk, and
// Fix says what to do about a refusal or a warning. Document is the number
// of the bundle document a refusal of reading it names, counted from 1
// across every text sent, or of the first document of a text it refuses
// whole, so a client that sent the texts can say where it sits. A warning
// that replaces such a refusal keeps its number. It is 0 for every other
// finding. Group, set on a risk only, names the risks a publisher confirms
// together, once for the whole group; a risk with no group is confirmed on
// its own, by name when it is typed. Rows, Rule, Server, Tools, Rules,
// BindsProposer, Files, Note and Lines carry as fields what some codes also
// say in words, and Key never covers them.
type Finding struct {
	Code     string `json:"code"`
	Class    Class  `json:"class"`
	Ack      Ack    `json:"ack,omitempty"`
	Object   string `json:"object,omitempty"`
	Sentence string `json:"sentence"`
	Fix      string `json:"fix,omitempty"`
	Before   string `json:"before,omitempty"`
	After    string `json:"after,omitempty"`
	Typed    string `json:"typed,omitempty"`
	Group    string `json:"group,omitempty"`
	Document int    `json:"document,omitempty"`
	// Rows are the tools a risk of who gains covers, for the role its
	// object names, in the order of the verdict's gains and each once.
	Rows []ToolRow `json:"rows,omitempty"`
	// Rule, Server and Tools name, on policy.local-allow and
	// ready.rule-names-nothing, the rule, the server it names and the tool
	// names it allows. A folded line whose parts name different ones
	// carries none of the three, and a line about a rule of a live set the
	// draft does not write carries no Tools.
	Rule   string   `json:"rule,omitempty"`
	Server string   `json:"server,omitempty"`
	Tools  []string `json:"tools,omitempty"`
	// Rules names, on a folded line whose collapsed parts each concern one
	// rule of the set the line's object names, those rules in the order
	// their parts came, each once. It is absent when nothing collapsed.
	Rules []string `json:"rules,omitempty"`
	// BindsProposer marks a policy.guardrail-changed line of a set that
	// applies to the draft's proposer, before or after the draft.
	BindsProposer bool `json:"binds_proposer,omitempty"`
	// Files are, on server.sends-files, the files that the tools send which
	// sent none before, in the order of the document, and Note is what a
	// publisher reads under that list.
	Files []FileRow `json:"files,omitempty"`
	Note  string    `json:"note,omitempty"`
	// Lines are, on server.files-wider and server.tool-changed, the sentence
	// tool by tool, so a reader can give each tool a line of its own, and on a
	// server.sends-files whose files go to several places, place by place.
	Lines []string `json:"lines,omitempty"`
	// groupSentence and ruleID are, on a part foldRisks folds, the sentence
	// of a line that collapses the parts of several rules and the rule this
	// part concerns. No line foldRisks answers carries them.
	groupSentence, ruleID string
}

// FileRow is one tool that sends files, with the types and the largest file
// in bytes that its document allows. A tool whose arguments differ in them
// has one row for each.
type FileRow struct {
	Tool     string   `json:"tool"`
	Types    []string `json:"types"`
	MaxBytes int64    `json:"max_bytes"`
}

// ToolRow is one tool of one server.
type ToolRow struct {
	Server string `json:"server"`
	Tool   string `json:"tool"`
}

// Key identifies a risk for an acknowledgment. It covers the code, the object
// and the before and after words and never a count, so a membership change
// between review and publish does not void an acknowledgment.
func (f Finding) Key() string {
	sum := sha256.Sum256([]byte(f.Code + "\n" + f.Object + "\n" + f.Before + "\n" + f.After))
	return hex.EncodeToString(sum[:])
}

// Outcome is what a call to a tool does for a holder of a role.
type Outcome string

// The outcomes, in the words the policy pages use.
const (
	OutcomeRuns         Outcome = "runs"
	OutcomeApproval     Outcome = "needs-approval"
	OutcomeDenied       Outcome = "denied"
	OutcomeNotReachable Outcome = "not-reachable"
	OutcomeUnknown      Outcome = "unknown"
)

// Gain is one row of who gains what: a role, a tool on a server, what a
// holder gets today and after publishing, and who holds the role now.
// HolderCount is how many users the row describes, and Holders names them,
// which the server answers only to a reader who may see role membership.
// BeforeWords and AfterWords carry the gate in plain words, such as "a hold,
// up to 2 minutes, decided by sec-approvers", and BeforeGate and AfterGate
// carry the same gate as fields, built from the same decision.
type Gain struct {
	Role        string    `json:"role"`
	Server      string    `json:"server"`
	Tool        string    `json:"tool"`
	Holders     []string  `json:"holders,omitempty"`
	HolderCount int       `json:"holders_count"`
	Before      Outcome   `json:"before"`
	After       Outcome   `json:"after"`
	BeforeWords string    `json:"before_words,omitempty"`
	AfterWords  string    `json:"after_words,omitempty"`
	BeforeGate  *GainGate `json:"before_gate,omitempty"`
	AfterGate   *GainGate `json:"after_gate,omitempty"`
}

// GainGate is the gate of one side of a Gain: the rule that denies a
// denied call, and the approval and the checks of a call that needs
// approval or runs after a check. Rule and Set name the rule and the set
// that decide, when the decision names them. Class is hold or ticket, and
// Seconds the hold's timeout or the ticket's life, on an approval only.
// Roles are the approver roles, sorted and never null, Sponsor says that the
// agent's sponsor decides, Requester that the requester may approve their
// own call, and Confirm that the requester confirms and nobody else
// decides. WithinSeconds is the window to use a ticket or retry a held
// call in, set only where it is not the default. AnyArguments, Classifier
// and ServerCheck say that one approval covers any arguments, that a
// classifier must allow the call, and that the server must.
type GainGate struct {
	Rule          string   `json:"rule,omitempty"`
	Set           string   `json:"set,omitempty"`
	Class         string   `json:"class,omitempty"`
	Seconds       int      `json:"seconds"`
	Roles         []string `json:"roles"`
	Sponsor       bool     `json:"sponsor"`
	Requester     bool     `json:"requester"`
	Confirm       bool     `json:"confirm"`
	WithinSeconds int      `json:"within_seconds"`
	AnyArguments  bool     `json:"any_arguments"`
	Classifier    bool     `json:"classifier"`
	ServerCheck   bool     `json:"server_check"`
}

// ObjectName is one object of a server: the id Straza resolved and the value
// a role file writes for it.
type ObjectName struct {
	ID    string `json:"id"`
	Value string `json:"value"`
}

// Coverage is what one role reaches on one server that pins an object type,
// today and after publishing, for every role the draft touches there. Type
// and Plural are the server's own words for its objects. Every means the
// role covers every object, those listed later included; otherwise Before
// and After name the covered objects. HolderCount and Holders follow Gain.
type Coverage struct {
	Role        string       `json:"role"`
	Server      string       `json:"server"`
	Type        string       `json:"type"`
	Plural      string       `json:"plural"`
	Holders     []string     `json:"holders,omitempty"`
	HolderCount int          `json:"holders_count"`
	EveryBefore bool         `json:"every_before"`
	EveryAfter  bool         `json:"every_after"`
	Before      []ObjectName `json:"before"`
	After       []ObjectName `json:"after"`
}

// LastChange is the newest publish that changed an object: the published
// draft's id, who published it and when. draft.stale names it.
type LastChange struct {
	Draft     int64
	Publisher string
	At        time.Time
}

// Need is the standing an object in the draft needs from its publisher, in
// words, such as "apps:write or the role straza-global-mcp-admin".
type Need struct {
	Object   string `json:"object"`
	Standing string `json:"standing"`
}

// Verdict is the server's reading of one revision of a draft against live
// state. Snapshot is the policy version it was checked against. RiskDigest
// covers the keys of every risk, and a publish carries it back. Objects is
// left out when it holds nothing, as on a check that stopped at a refusal.
type Verdict struct {
	Draft      string     `json:"draft"`
	Revision   int        `json:"revision"`
	Snapshot   string     `json:"snapshot"`
	CheckedAt  string     `json:"checked_at"`
	Refused    []Finding  `json:"refused"`
	Risks      []Finding  `json:"risks"`
	Warnings   []Finding  `json:"warnings"`
	Unchecked  []Finding  `json:"unchecked"`
	Passed     []Finding  `json:"passed"`
	Info       []Finding  `json:"info"`
	Gains      []Gain     `json:"gains"`
	Objects    []Coverage `json:"objects,omitempty"`
	Needs      []Need     `json:"needs"`
	RiskDigest string     `json:"risk_digest"`
}
