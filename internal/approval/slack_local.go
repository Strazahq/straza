package approval

import "strconv"

// slackNoContent reports whether rec holds a call of the five kinds whose
// key binds its paths and input, read from its summary. Slack is an outside
// service and file content is where secrets live, so the card of such a
// call shows its summary and no content.
func slackNoContent(rec Record) bool {
	return LocalCallKind(parseSummary(rec.Summary).Tool)
}

// slackNoContentLine is the line the card of such a call shows in the place
// of the content, so the approver knows that there is content to read and
// where to read it.
const slackNoContentLine = "The content is not shown here. Read it in the console before you decide."

// slackSizeNote is what the honesty line of such a call adds when its key
// binds an input: the size of the preview the server built from that input,
// before the preview's cut.
func slackSizeNote(rec Record) string {
	if BindingScopeForKey(rec.ArgvHash) != BindingCall {
		return ""
	}
	return " · preview of " + strconv.Itoa(rec.ArgsBytes) + " bytes"
}
