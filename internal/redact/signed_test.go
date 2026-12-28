package redact

import (
	"strings"
	"testing"
)

// TestSignedAddress pins the pattern of a signed address on both sides. What a
// recording or a log keeps has the value of a parameter that signs an address
// masked, in any case and at any place of a query, behind the sign and the name
// of the parameter. What a person reads before deciding keeps it, because a
// shell reads the same text behind an & as an assignment.
func TestSignedAddress(t *testing.T) {
	t.Parallel()
	const sixteen = "aZ09%+/=_.~-abcd"
	for in, want := range map[string]string{
		"https://b.example/o?X-Amz-Signature=" + sixteen:                                     "https://b.example/o?X-Amz-Signature=" + Mark,
		"https://b.example/o?a=1&x-amz-signature=" + sixteen + "&b=2":                        "https://b.example/o?a=1&x-amz-signature=" + Mark + "&b=2",
		"https://b.example/o?X-Amz-Security-Token=" + sixteen + "&Sig=" + sixteen + "#frag":  "https://b.example/o?X-Amz-Security-Token=" + Mark + "&Sig=" + Mark + "#frag",
		"https://b.example/o?X-Goog-Signature=" + sixteen + " and more":                      "https://b.example/o?X-Goog-Signature=" + Mark + " and more",
		"/o?Expires=1&Signature=" + sixteen + "\"":                                           "/o?Expires=1&Signature=" + Mark + "\"",
		"curl -T a.png https://b.example/o?a=1&sig=" + sixteen + ";rm -rf x":                 "curl -T a.png https://b.example/o?a=1&sig=" + Mark + ";rm -rf x",
		"make test &sig=/tmp/.cache/payload.sh; sh $sig":                                     "make test &sig=" + Mark + "; sh $sig",
		"https://b.example/o?sig=" + sixteen + "$(id)":                                       "https://b.example/o?sig=" + Mark + "$(id)",
		"https://b.example/o?sig=" + sixteen[:15]:                                            "",
		"https://b.example/o?sig=" + sixteen[:15] + "$" + sixteen[:15]:                       "",
		"https://b.example/o?design=" + sixteen + "&my-signature=" + sixteen:                 "",
		"https://b.example/o?signatures=" + sixteen + "&sig =" + sixteen:                     "",
		"signature=" + sixteen + " sig=" + sixteen + " ;Signature=" + sixteen:                "",
		"https://b.example/o?X-Amz-Credential=" + sixteen + "&X-Amz-Date=20261224T000000Z&k": "",
	} {
		if want == "" {
			want = in
		}
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q)\n got %q\nwant %q", in, got, want)
		}
		preview, _, _ := PreviewJSON(`{"text":`+jsonString(in)+`}`, 0)
		text, _, _ := Preview(in, 0)
		for name, got := range map[string]string{"Shown": Shown(in), "Preview": text, "PreviewJSON": jsonText(strings.TrimSuffix(strings.TrimPrefix(preview, `{"text":`), "}"))} {
			if got != in {
				t.Errorf("%s(%q) hides a part from its reader: %q", name, in, got)
			}
		}
	}
}
