package manager

import "fmt"

// maxInstructionsBytes is the longest instructions text of a server that
// Straza passes on to agents.
const maxInstructionsBytes = 4096

// servedInstructions answers the instructions to pass on to agents from text,
// the server's own, and echo, the credential the listing was made with: text
// as it is, or "" and the note an administrator reads when text is longer
// than maxInstructionsBytes or holds the credential as echoes judges it. A
// long text is withheld whole and never cut, because a cut sentence can
// reverse its meaning. The length is checked first, so a long text is never
// scanned.
func servedInstructions(text string, echo []string) (served, note string) {
	switch {
	case len(text) > maxInstructionsBytes:
		return "", fmt.Sprintf("the server's instructions are %d bytes, over the limit of %d, so Straza does not pass them on to agents. Its tools work as before. "+
			"An administrator shortens the instructions on the server, then runs strazactl apps disable and strazactl apps enable for it, so that Straza connects to it again and reads them.",
			len(text), maxInstructionsBytes)
	case echoes(echo, text, nil):
		return "", "the server's instructions hold the credential Straza injects for it, so Straza does not pass them on to agents. Its tools work as before. " +
			"An administrator fixes the server so that its instructions do not hold the credential, then runs strazactl apps disable and strazactl apps enable for it."
	}
	return text, ""
}

// instructionsFor answers the instructions of inst to serve from text, as
// servedInstructions judges them, and keeps the note as the reason
// settleRunning gives the running server. A change of the note is logged
// once, as withoutEchoes logs a change of the tools it drops.
func (m *Manager) instructionsFor(inst *instance, text string, echo []string) string {
	served, note := servedInstructions(text, echo)
	inst.mu.Lock()
	changed := note != inst.instructionsNote
	inst.instructionsNote = note
	inst.mu.Unlock()
	if changed && note != "" {
		m.opts.Log.Warn(note, "app", inst.app.Name)
	}
	return served
}
