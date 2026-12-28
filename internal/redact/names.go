package redact

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// previewSecretNames are the words that mark a key of a call's arguments as
// naming a secret in an approval preview, read by previewKey. The list is
// narrower than the drafts secret scan's: key, auth, sig and signature are
// not in it, because they also name what a call acts on, such as the object
// of an S3 call, and an approver who cannot see that approves blind. So
// password, GITHUB_TOKEN, x_api_key and aws_secret_access_key count, and
// key, object_key, public_key, idempotency_key and auth do not. session_id
// is out for the same reason: it often names a browser session to act on.
var previewSecretNames = []string{"token", "apikey", "api_key", "secret", "password", "passwd", "pwd", "pass", "passphrase",
	"credential", "credentials", "access_token", "client_secret", "authorization", "private_key", "secret_key", "access_key",
	"pw", "pswd", "dbpass", "dbpwd", "userpass", "rootpw", "jwt", "bearer", "cookie", "otp", "pin"}

// previewNumberNames are the entries of previewSecretNames under which a
// number is a secret too, such as a numeric password or pin. A number under
// any other entry stays, so max_tokens: 4096 and token_count: 3 still show.
var previewNumberNames = []string{"password", "passwd", "pwd", "pw", "pswd", "dbpwd", "userpass", "rootpw", "passphrase", "secret", "otp", "pin"}

// previewQualifiers are the last words that say how a secret is written and
// not what it is, so secret_value, SecretString, password_confirmation and
// private_key_pem name the secret of the words before them.
var previewQualifiers = []string{"value", "string", "confirm", "confirmation", "pem", "base64"}

// camelRe finds where a camelCase name starts a new word.
var camelRe = regexp.MustCompile(`([a-z0-9])([A-Z])`)

// NameWords splits name into its words, lower case, at every character that
// is not a letter or a digit and where a camelCase name starts a new word,
// so apiKey, API_KEY and api-key all read as api and key.
func NameWords(name string) []string {
	return strings.FieldsFunc(strings.ToLower(camelRe.ReplaceAllString(name, "${1}_${2}")), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// SecretNamed reports whether name, read as NameWords reads it, names a
// secret by the list names: its last words spell an entry, whose words
// part at underscores, or its last word ends in an entry of one word and
// five letters or more, so PGPASSWORD counts by password.
func SecretNamed(name string, names []string) bool {
	return wordsNamed(NameWords(name), names)
}

// wordsNamed is SecretNamed for a name already split into words.
func wordsNamed(words, names []string) bool {
	for _, entry := range names {
		tail := strings.Split(entry, "_")
		if len(words) >= len(tail) && slices.Equal(words[len(words)-len(tail):], tail) {
			return true
		}
		if len(tail) == 1 && len(entry) >= 5 && len(words) > 0 && strings.HasSuffix(words[len(words)-1], entry) {
			return true
		}
	}
	return false
}

// previewKey reports whether key, a key of a call's arguments, names a
// secret for an approval preview, whose text is then masked, and whether a
// number under it is masked too. The key's words are read as NameWords
// reads them. A last word of previewQualifiers, with or without digits at
// its end, is skipped when a word stands before it. A run of digits at the
// end of the last word is dropped, and the word with it when nothing else
// is left, so password1 and password_2 count. The words are matched as
// SecretNamed matches them, as they stand and, when the last word ends in
// s, without that s, so passwords and api_keys count and passes does not.
func previewKey(key string) (text, number bool) {
	words := NameWords(key)
	if n := len(words); n > 1 && (slices.Contains(previewQualifiers, words[n-1]) || slices.Contains(previewQualifiers, strings.TrimRight(words[n-1], "0123456789"))) {
		words = words[:n-1]
	}
	if n := len(words); n > 0 {
		if w := strings.TrimRight(words[n-1], "0123456789"); w != "" {
			words[n-1] = w
		} else {
			words = words[:n-1]
		}
	}
	forms := [][]string{words}
	if n := len(words); n > 0 && len(words[n-1]) > 1 && strings.HasSuffix(words[n-1], "s") {
		single := slices.Clone(words)
		single[n-1] = strings.TrimSuffix(single[n-1], "s")
		forms = append(forms, single)
	}
	for _, f := range forms {
		text = text || wordsNamed(f, previewSecretNames)
		number = number || wordsNamed(f, previewNumberNames)
	}
	return text, number
}
