package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// checkinTextMax is the most bytes of a harness name, a harness version, a
// client version or a host name that a check-in may carry. A straza client
// sends a few dozen, and each one rides on the session, and the harness
// also on its token and on every audit record of the session.
const checkinTextMax = 256

// checkinFolderMax is the most bytes of a folder that a check-in may carry.
// A straza client cuts a longer folder to this length and keeps its end.
const checkinFolderMax = 1024

// checkinTokenMax is the most bytes of an id_token, a session_token or a
// device_token that a check-in may carry. The JWT parser decodes a token's
// header into values before any signature check, so without the bound a
// token of 1 MB from a caller who is not signed in costs about 100 times
// its size.
const checkinTokenMax = 32 << 10

// tokenTooLongMsg refuses a check-in whose token is over checkinTokenMax
// bytes. It takes the field with its article, the length sent and the
// bound.
const tokenTooLongMsg = "This check-in carries %s of %d bytes, and strazad accepts at most %d, " +
	"because it reads a token before it can check who sent it. " +
	"A straza client sends tokens of a few thousand bytes, " +
	"so a program other than a straza client likely made this check-in. Find out what sent it, or reinstall straza."

// harnessNameMissingMsg is the refusal of a check-in that starts a session
// and whose harness.name is empty or missing.
const harnessNameMissingMsg = "This check-in names no harness. " +
	"Send the name of the harness the session runs under in harness.name, such as claude-code. " +
	"A straza client always sends it, so find out what made this check-in."

// The refusals of a check-in whose text is over checkinTextMax bytes, each
// with the length sent and the bound.
const (
	harnessNameTooLongMsg = "This check-in names a harness of %d bytes, and strazad accepts at most %d, " +
		"because policies match the harness name and every audit record of the session carries it. " +
		"A straza client sends the name of the harness it runs under, which is never that long, " +
		"so a program other than a straza client likely made this check-in. Find out what sent it, or reinstall straza."
	harnessVersionTooLongMsg = "This check-in names a harness version of %d bytes, and strazad accepts at most %d, " +
		"because every audit record of the session carries it. " +
		"A straza client passes on the version its harness reports, which is never that long, " +
		"so the harness or a program other than a straza client likely sent it. Update the harness, or find out what made this check-in."
	clientVersionTooLongMsg = "This check-in names a straza client version of %d bytes, and strazad accepts at most %d, " +
		"because the session keeps it and the console shows it. " +
		"A straza client sends its own build version, which is never that long, " +
		"so a program other than a straza client likely made this check-in. Find out what sent it, or reinstall straza."
	hostTooLongMsg = "This check-in names a machine of %d bytes, and strazad accepts at most %d, " +
		"because the session keeps the machine's name and the console shows it. " +
		"A straza client sends the host name of its machine and cuts a longer one, " +
		"so a program other than a straza client likely made this check-in. Find out what sent it, or reinstall straza."
	folderTooLongMsg = "This check-in names a folder of %d bytes, and strazad accepts at most %d, " +
		"because the session keeps the folder and the console shows it. " +
		"A straza client cuts a longer folder and keeps its end, " +
		"so a program other than a straza client likely made this check-in. Find out what sent it, or reinstall straza."
)

// checkinNULMsg is the refusal of a check-in whose text holds a NUL
// character, with the name of the field that holds it and the next step,
// nulStepStraza or nulStepHarness.
const checkinNULMsg = "The %s field of this check-in holds a NUL character (a zero byte), and strazad does not accept one. " +
	"strazad stores this field when a check-in starts a session, and a Postgres store cannot hold that character, " +
	"so strazad refuses it in every check-in. %s"

// The next steps of a NUL refusal. A straza client sets the harness name,
// its own version and commit, and the attestation hashes itself. It copies
// the harness version from the harness.
const (
	nulStepStraza = "A straza client never puts one there, so a program other than a straza client likely made this check-in. " +
		"Find out what made it, or reinstall straza."
	nulStepHarness = "A straza client passes on the version its harness reports, so the harness or a program other than a straza client likely sent it. " +
		"Update the harness, or find out what made this check-in."
)

// checkinTextRefusal answers the refusal of req when its id_token,
// session_token or device_token is over checkinTokenMax bytes, checked
// first because a token is parsed before it is verified, when it carries no
// session token, so it starts a session, and its harness name is empty or
// missing, when its harness name, harness version, client version
// or host is over checkinTextMax bytes, its
// folder is over checkinFolderMax, or when one of them, the client commit or
// a key or value of the attestation hashes holds a NUL character, and ""
// when all fit. These are the fields the session keeps. It refuses and never
// cuts or strips, because policies match the harness name as sent, a cut name
// could match a rule the real one does not, and a stripped field would make
// the session record a value the client never sent.
func checkinTextRefusal(req checkinRequest) string {
	switch {
	case len(req.IDToken) > checkinTokenMax:
		return fmt.Sprintf(tokenTooLongMsg, "an id_token", len(req.IDToken), checkinTokenMax)
	case len(req.SessionToken) > checkinTokenMax:
		return fmt.Sprintf(tokenTooLongMsg, "a session_token", len(req.SessionToken), checkinTokenMax)
	case len(req.DeviceToken) > checkinTokenMax:
		return fmt.Sprintf(tokenTooLongMsg, "a device_token", len(req.DeviceToken), checkinTokenMax)
	case req.Harness.Name == "" && req.SessionToken == "":
		// A refresh keeps the harness its session row names, so an older
		// client may refresh without one.
		return harnessNameMissingMsg
	case len(req.Harness.Name) > checkinTextMax:
		return fmt.Sprintf(harnessNameTooLongMsg, len(req.Harness.Name), checkinTextMax)
	case len(req.Harness.Version) > checkinTextMax:
		return fmt.Sprintf(harnessVersionTooLongMsg, len(req.Harness.Version), checkinTextMax)
	case len(req.Client.Version) > checkinTextMax:
		return fmt.Sprintf(clientVersionTooLongMsg, len(req.Client.Version), checkinTextMax)
	case len(req.Host) > checkinTextMax:
		return fmt.Sprintf(hostTooLongMsg, len(req.Host), checkinTextMax)
	case len(req.Folder) > checkinFolderMax:
		return fmt.Sprintf(folderTooLongMsg, len(req.Folder), checkinFolderMax)
	case strings.Contains(req.Harness.Name, "\x00"):
		return fmt.Sprintf(checkinNULMsg, "harness.name", nulStepStraza)
	case strings.Contains(req.Harness.Version, "\x00"):
		return fmt.Sprintf(checkinNULMsg, "harness.version", nulStepHarness)
	case strings.Contains(req.Client.Version, "\x00"):
		return fmt.Sprintf(checkinNULMsg, "client.version", nulStepStraza)
	case strings.Contains(req.Client.Commit, "\x00"):
		return fmt.Sprintf(checkinNULMsg, "client.commit", nulStepStraza)
	case strings.Contains(req.Host, "\x00"):
		return fmt.Sprintf(checkinNULMsg, "host", nulStepStraza)
	case strings.Contains(req.Folder, "\x00"):
		return fmt.Sprintf(checkinNULMsg, "folder", nulStepStraza)
	}
	for artifact, hash := range req.Attestation.Hashes {
		if strings.Contains(artifact, "\x00") || strings.Contains(hash, "\x00") {
			return fmt.Sprintf(checkinNULMsg, "attestation.hashes", nulStepStraza)
		}
	}
	return ""
}

// keptConversation answers the conversation id that raw, the check-in's JSON
// value, holds, and "" when it is not a string, is over checkinTextMax
// bytes, or holds a control character or invalid UTF-8. Such a value counts
// as absent and never refuses the check-in, unlike a host or a folder,
// because the coding tool chooses the id and no person can correct it.
func keptConversation(raw json.RawMessage) string {
	var id string
	// The decoder replaces invalid UTF-8, so only raw still shows it.
	if !utf8.Valid(raw) || json.Unmarshal(raw, &id) != nil ||
		len(id) > checkinTextMax || strings.ContainsFunc(id, unicode.IsControl) {
		return ""
	}
	return id
}
